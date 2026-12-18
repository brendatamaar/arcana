package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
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

// Reap runs one full pass and waits for its destroys. The maintenance loop uses reapPass, so a
// destroy that hangs cannot delay the next pass.
func (s *Service) Reap(ctx context.Context) error {
	attempts, err := s.startDueDestroys(ctx)
	return errors.Join(err, waitDestroys(ctx, attempts))
}

func (s *Service) reapPass(ctx context.Context) error {
	_, err := s.startDueDestroys(ctx)
	return errors.Join(err, s.destroyFailure(), s.createFailure())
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
	if err == nil {
		var settled []*destroyAttempt
		settled, err = s.retryClaims(ctx)
		attempts = append(attempts, settled...)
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

// runtimeCheck bounds the request that tells a failed check from a runtime that does not answer.
const runtimeCheck = 5 * time.Second

// maxScans is how often one check runs du while du reports errors (exit code 1). It does so when a file
// vanishes during the scan, which a busy build causes often. Such a sandbox must not end, but code that
// makes du fail on purpose does it every time. All scans share the time limit of the check: each gets
// what is left of it, because other sandboxes wait, and a longer check would also delay the next one.
const maxScans = 5

// watchState is what Watch keeps about one sandbox between rounds, in memory only.
type watchState struct {
	check diskCheck
	due   time.Time // no check before this time
}

// Watch checks volume usage sequentially, bounding scan concurrency to one. If the runtime does not
// answer, it ends this round: that says nothing about the sandboxes. It must not run twice at a time.
func (s *Service) Watch(ctx context.Context) error {
	if s.cfg.Workspace.Backend != "volume" {
		return nil
	}
	answering := true
	err := s.eachActive(ctx, func(row db.Sandbox) error {
		state := s.diskChecks[row.ID]
		if row.State != string(Running) || !answering || s.clock.Now().Before(state.due) {
			return nil
		}
		limit := checkLimits[state.check.limit]
		result, gone, took, err := s.checkWorkspace(ctx, row, limit)
		if result == checkFailed || result == checkTimedOut {
			result = s.failedCheck(ctx, row.ID, result)
			answering = result != checkNoAnswer
		}
		if ctx.Err() != nil {
			return ctx.Err() // a stopping server says nothing about the sandbox either
		}
		var reason string
		state.check, reason = checkStep(state.check, result, gone)
		if state.due = (time.Time{}); result == checkUnder {
			if wait := checkWait(took); wait > 0 {
				state.due = s.clock.Now().Add(wait)
			}
		}
		if s.diskChecks[row.ID] = state; state == (watchState{}) {
			delete(s.diskChecks, row.ID)
		}
		if err != nil {
			s.logger.WarnContext(ctx, "disk check without a result", "sandbox_id", row.ID, "failures_in_a_row", state.check.failures, "time_limit_seconds", limit, "runtime_answers", answering, "sandbox_ends", reason != "", "error", err.Error())
		}
		if reason != "" {
			err = errors.Join(err, s.Destroy(ctx, auth.Principal{Admin: true}, row.ID, reason))
		}
		return err
	})
	for id := range s.diskChecks { // only sandboxes with failures or slow checks
		if row, rowErr := s.store.Queries.GetSandbox(ctx, id); rowErr == nil && terminal(Phase(row.State)) {
			delete(s.diskChecks, id)
		}
	}
	return err
}

// checkWorkspace measures one workspace within limit seconds. gone is the reason to end the sandbox if
// its instance turns out to be stopped or missing. took is how long the check ran.
func (s *Service) checkWorkspace(ctx context.Context, row db.Sandbox, limit int64) (result checkResult, gone string, took time.Duration, err error) {
	argv := []string{"du", "-sb", "/workspace"}
	one := int64(1)
	plan, err := resolveExec(s.cfg, ExecRequest{Cmd: &argv, TimeoutSeconds: &one})
	if err != nil {
		return checkSkipped, "", 0, err
	}
	// The server's own check is not bound by limits.exec.max_timeout_seconds, which limits what callers
	// ask for. A lower cap would end healthy sandboxes whose workspace takes longer to measure.
	plan.maintenance = true
	var usage ExecResult
	began := s.clock.Now()
	scans := 0
	for scan := range maxScans {
		left := limit - int64((took+time.Second-1)/time.Second)
		if scan > 0 && left < 1 {
			break // du reported errors in every scan that fitted, so the check failed
		}
		plan.timeout, scans = left, scan+1
		usage, err = s.executePlan(ctx, auth.Principal{Admin: true}, row.ID, plan, nil, &fileIO{limit: 4096})
		if took = s.clock.Now().Sub(began); err != nil || usage.ExitCode != 1 || usage.TimedOut {
			break
		}
	}
	switch {
	case errors.Is(err, ErrExecLimit) || errors.Is(err, ErrNotRunning):
		return checkSkipped, "", took, nil
	case usage.TimedOut && scans > 1 && (err == nil || errors.Is(err, ErrRuntime)):
		// The first scan ended within the limit, so du can measure this workspace in time: a repeated scan
		// that got only the rest of the limit is an ordinary failure and gives no reason for more time.
		return checkFailed, "exec_deadline", took, errors.Join(errors.New("du reported errors, and a repeated scan did not finish in the time left"), err)
	case usage.TimedOut && (err == nil || errors.Is(err, ErrRuntime)):
		if err == nil {
			err = fmt.Errorf("the disk check did not finish within %d seconds", limit)
		}
		return checkTimedOut, "exec_deadline", took, err
	case errors.Is(err, ErrRuntime):
		return checkFailed, "exec_uncertain", took, err
	case err != nil:
		return checkSkipped, "", took, err // the database failed, or the server is stopping
	}
	fields := strings.Fields(usage.Stdout)
	if usage.ExitCode != 0 || usage.Truncated || len(fields) != 2 || fields[1] != "/workspace" {
		return checkFailed, "exec_uncertain", took, fmt.Errorf("invalid workspace usage result, exit code %d", usage.ExitCode)
	}
	size, err := strconv.ParseInt(fields[0], 10, 64)
	if err != nil || size < 0 {
		return checkFailed, "exec_uncertain", took, errors.New("invalid workspace usage size")
	}
	if size > row.DiskMb.Int64*1024*1024 {
		return checkOver, "", took, nil
	}
	return checkUnder, "", took, nil
}

// failedCheck asks the runtime for its instances, to find out why a check of this sandbox failed. A
// request with real work is needed, because a daemon may answer a ping when it can do nothing else. If
// the runtime answers and the sandbox runs, the check keeps its result.
func (s *Service) failedCheck(ctx context.Context, sandboxID string, result checkResult) checkResult {
	ctx, cancel := context.WithTimeout(ctx, runtimeCheck)
	defer cancel()
	instances, err := s.driver.List(ctx)
	if err != nil {
		return checkNoAnswer
	}
	if !slices.ContainsFunc(instances, func(instance runtime.Instance) bool {
		return instance.SandboxID == sandboxID && !instance.Stopped
	}) {
		return checkGone
	}
	return result
}

// Maintain owns the independent maintenance loops and joins them on cancellation.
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
	sweepDone := make(chan struct{})
	go func() { defer close(sweepDone); s.maintainSweep(ctx, logger) }()
	s.maintenanceLoop(ctx, time.Second, s.reapPass, logger, "reaper failed")
	<-sweepDone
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
// creates and destroys still in flight, so call it after everything that could start one has stopped.
func (s *Service) Shutdown(ctx context.Context) error {
	waitCreates := s.cancelCreates()
	defer func() {
		waitCreates(ctx)
		s.stopDestroys(ctx) // last, because a create that ends late may start one
	}()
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
