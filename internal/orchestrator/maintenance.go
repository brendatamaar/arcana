package orchestrator

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/brendatamaar/arcana/internal/auth"
	"github.com/brendatamaar/arcana/internal/runtime"
	"github.com/brendatamaar/arcana/internal/store/db"
)

func (s *Service) execActivity(ctx context.Context, p auth.Principal, id string, maintenance bool) (db.Sandbox, error) {
	if !maintenance {
		return s.Activity(ctx, p, id)
	}
	row, err := s.Get(ctx, p, id)
	if err == nil && (row.State != string(Running) || !s.clock.Now().Before(row.ExpiresAt)) {
		err = ErrNotRunning
	}
	return row, err
}

func (s *Service) eachActive(ctx context.Context, visit func(db.Sandbox) error) error {
	cursor := ""
	var firstErr error
	for {
		rows, err := s.store.Queries.ListActiveSandboxes(ctx, cursor)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if err = visit(row); err != nil && firstErr == nil {
				firstErr = err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			cursor = row.ID
		}
		if len(rows) < 1000 {
			return firstErr
		}
	}
}

// Reconcile must finish before admitting requests. Unsupervised execs fail closed.
func (s *Service) Reconcile(ctx context.Context) error {
	instances, err := s.driver.List(ctx)
	if err != nil {
		return err
	}
	byID := make(map[string]runtime.Instance, len(instances))
	for _, instance := range instances {
		byID[instance.SandboxID] = instance
	}
	keep := make(map[string]bool)
	err = s.eachActive(ctx, func(row db.Sandbox) error {
		instance, present := byID[row.ID]
		interrupted, err := s.store.Queries.HasInterruptedWork(ctx, row.ID)
		if err != nil {
			return err
		}
		action := reconcileDecision(Phase(row.State), present && !instance.Stopped, interrupted)
		if action == keepInstance {
			keep[row.ID] = true
			return nil
		}
		if present {
			if err = s.driver.Destroy(ctx, instance.ID); err != nil {
				return err
			}
		} else if row.ContainerID.Valid {
			if err = s.driver.Destroy(ctx, row.ContainerID.String); err != nil {
				return err
			}
		}
		// Close records only after cleanup, before the terminal transition. A
		// crash between these writes leaves an active row for the next retry.
		if err = s.store.Queries.FailUnfinishedExecs(ctx, db.FailUnfinishedExecsParams{EndedAt: sql.NullTime{Time: s.clock.Now(), Valid: true}, SandboxID: row.ID}); err != nil {
			return err
		}
		if action == resumeDestroy {
			event := DestroyedInstance
			if row.EndReason.String == "ttl" || row.EndReason.String == "idle" {
				event = ExpiredInstance
			}
			_, err = s.transition(ctx, row, event, row.EndReason.String, "")
		} else {
			_, err = s.transition(ctx, row, LostInstance, "lost", "")
		}
		if err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("reconciling records: %w", err)
	}
	for _, instance := range instances {
		if !keep[instance.SandboxID] {
			if err = s.driver.Destroy(ctx, instance.ID); err != nil {
				return err
			}
			s.audit.Record("reconcile.orphan", "", instance.SandboxID, map[string]any{"kind": "container"})
		}
	}
	if err = s.pruneSnapshots(ctx); err != nil {
		return fmt.Errorf("pruning snapshot files: %w", err)
	}
	if pruner, ok := s.driver.(interface {
		PruneOrphans(context.Context, map[string]bool) error
	}); ok {
		return pruner.PruneOrphans(ctx, keep)
	}
	return nil
}

// Reap runs one full pass and waits for its destroys. The maintenance loop uses reapPass, so a
// destroy that hangs cannot delay the next pass.
func (s *Service) Reap(ctx context.Context) error {
	attempts, err := s.startDueDestroys(ctx)
	return errors.Join(err, waitDestroys(ctx, attempts))
}

func (s *Service) reapPass(ctx context.Context) error {
	_, err := s.startDueDestroys(ctx)
	return errors.Join(err, s.destroyFailure())
}

// startDueDestroys records every due destroy before it starts any, and never waits for the runtime.
// It also retries destroys whose last attempt failed.
func (s *Service) startDueDestroys(ctx context.Context) ([]*destroyAttempt, error) {
	s.cancelLateDestroys(s.clock.Now())
	failing := s.failingDestroys()
	var due []db.Sandbox
	err := s.eachActive(ctx, func(row db.Sandbox) error {
		row, err := s.recordExpiry(ctx, row)
		if err == nil && row.State == string(Destroying) {
			due = append(due, row)
		}
		return err
	})
	if err == nil {
		s.forgetFailures(failing, due)
	}
	var attempts []*destroyAttempt
	for _, row := range due {
		attempts = append(attempts, s.startRowDestroy(ctx, row))
	}
	for sandboxID, instance := range s.unrecordedDestroys() {
		attempts = append(attempts, s.retryInstanceDestroy(ctx, sandboxID, instance))
	}
	return attempts, err
}

// recordExpiry checks absolute TTL before idle expiry and returns the row as it is afterwards. The
// given row may be stale, so an idle expiry is decided again by the statement that records it.
func (s *Service) recordExpiry(ctx context.Context, row db.Sandbox) (db.Sandbox, error) {
	now := s.clock.Now()
	var recorded db.Sandbox
	var err error
	switch reason := expiryReason(now, expirySnapshot{Phase(row.State), row.ExpiresAt, row.LastActivityAt, row.IdleTimeoutSeconds}); reason {
	case "":
		return row, nil
	case "idle":
		recorded, err = s.expireIdle(ctx, row, now)
	default:
		recorded, err = s.transition(ctx, row, DestroyRequested, reason, "")
	}
	if errors.Is(err, ErrNotRunning) {
		// Still in use, or someone else recorded a destroy first; the next pass sees which.
		return row, nil
	}
	return recorded, err
}

// Watch checks volume usage sequentially, bounding scan concurrency to one.
func (s *Service) Watch(ctx context.Context) error {
	if s.cfg.Workspace.Backend != "volume" {
		return nil
	}
	return s.eachActive(ctx, func(row db.Sandbox) error {
		if row.State != string(Running) {
			return nil
		}
		argv := []string{"du", "-sb", "/workspace"}
		timeout := int64(min(10, s.cfg.Limits.Exec.MaxTimeoutSeconds))
		plan, err := resolveExec(s.cfg, ExecRequest{Cmd: &argv, TimeoutSeconds: &timeout})
		if err != nil {
			return err
		}
		plan.maintenance = true
		result, err := s.executePlan(ctx, auth.Principal{Admin: true}, row.ID, plan, nil, &fileIO{limit: 4096})
		if errors.Is(err, ErrExecLimit) || errors.Is(err, ErrNotRunning) {
			return nil
		}
		if err != nil {
			return err
		}
		fields := strings.Fields(result.Stdout)
		if result.ExitCode != 0 || result.Truncated || len(fields) != 2 || fields[1] != "/workspace" {
			return fmt.Errorf("invalid workspace usage result")
		}
		size, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil || size < 0 {
			return fmt.Errorf("invalid workspace usage size")
		}
		if size > row.DiskMb.Int64*1024*1024 {
			return s.Destroy(ctx, auth.Principal{Admin: true}, row.ID, "disk_quota")
		}
		return nil
	})
}

// Maintain owns independent reaper and watchdog loops and joins both on cancellation.
func (s *Service) Maintain(ctx context.Context, logger *slog.Logger) {
	networkDone := make(chan struct{})
	go func() {
		defer close(networkDone)
		if driver, ok := s.driver.(interface{ DrainDecisions(context.Context) error }); ok {
			s.maintenanceLoop(ctx, time.Second, driver.DrainDecisions, logger, "proxy decision drain failed")
		}
	}()
	poolDone := make(chan struct{})
	go func() { defer close(poolDone); s.maintainPool(ctx, logger) }()
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		s.maintenanceLoop(ctx, time.Duration(s.cfg.Workspace.CheckIntervalSeconds)*time.Second, s.Watch, logger, "workspace watchdog failed")
	}()
	s.maintenanceLoop(ctx, time.Second, s.reapPass, logger, "reaper failed")
	<-watchDone
	<-poolDone
	<-networkDone
}

func (s *Service) maintenanceLoop(ctx context.Context, interval time.Duration, action func(context.Context) error, logger *slog.Logger, message string) {
	for {
		timer := s.clock.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.Chan():
			timer.Stop()
		}
		if err := action(ctx); err != nil && ctx.Err() == nil {
			logger.ErrorContext(ctx, message, "error", err)
		}
	}
}

// Shutdown preserves healthy instances unless explicitly configured otherwise. It also ends the
// destroys still in flight, so call it after everything that could start one has stopped.
func (s *Service) Shutdown(ctx context.Context) error {
	defer s.stopDestroys(ctx)
	if !s.cfg.Server.DestroyOnShutdown {
		return nil
	}
	var requested []db.Sandbox
	err := s.eachActive(ctx, func(row db.Sandbox) error {
		row, err := s.requestDestroy(ctx, auth.Principal{Admin: true}, row.ID, "shutdown")
		if err == nil && !terminal(Phase(row.State)) {
			requested = append(requested, row)
		}
		return err
	})
	attempts := make([]*destroyAttempt, 0, len(requested))
	for _, row := range requested {
		attempts = append(attempts, s.startRowDestroy(ctx, row))
	}
	return errors.Join(err, s.drainPool(ctx), waitDestroys(ctx, attempts))
}
