package orchestrator

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/brendatamaar/arcana/internal/runtime"
	"github.com/brendatamaar/arcana/internal/store/db"
)

// startupLimits bound the runtime calls of Reconcile. They use the wall clock and never decide what
// is deleted. The Helm startup probe is computed from them.
type startupLimits struct{ list, destroys, prune, sweep time.Duration }

var defaultStartupLimits = startupLimits{list: 15 * time.Second, destroys: 20 * time.Second, prune: time.Minute, sweep: 20 * time.Second}

// proxyRestorer is implemented by drivers whose egress proxies are restarted before any decision is
// recorded. failed holds the sandboxes whose proxy does not work after a second try although the
// runtime answers. An error has a shared cause, so it must not end any sandbox.
type proxyRestorer interface {
	RestoreProxies(ctx context.Context, keep map[string]bool) (tried int, failed map[string]error, err error)
}

// orphanPruner is the cleanup of drivers without a sweep. It removes resources that no sandbox owns. It
// must not touch a busy sandbox, whose own destroy removes the rest. An error stops startup.
type orphanPruner interface {
	PruneOrphans(ctx context.Context, keep, busy map[string]bool) error
}

// reconcilePlan is every decision of one startup, made before anything is changed.
type reconcilePlan struct {
	keep map[string]bool
	end  []rowDecision
}

type rowDecision struct {
	row    db.Sandbox
	action reconcileAction
}

// startupDestroy is one destroy that Reconcile waits for. start may run again after errDestroyBusy.
type startupDestroy struct {
	sandboxID string
	start     func() *destroyAttempt
	attempt   *destroyAttempt
}

// Reconcile must finish before admitting requests. Unsupervised execs fail closed. It writes every
// decision before it destroys anything, so a crash at any point is finished by the next start, and a
// runtime call that hangs cannot keep the API closed.
func (s *Service) Reconcile(ctx context.Context) error {
	listCtx, cancel := context.WithTimeout(ctx, s.startup.list)
	defer cancel()
	instances, err := s.driver.List(listCtx)
	if err != nil {
		return fmt.Errorf("listing existing sandboxes: %w", err)
	}
	removable := s.removableAtStartup(listCtx)
	cancel()
	byID := make(map[string]runtime.Instance, len(instances))
	for _, instance := range instances {
		byID[instance.SandboxID] = instance
	}
	plan, err := s.planReconcile(ctx, byID)
	if err != nil {
		return fmt.Errorf("reading records: %w", err)
	}
	if err = s.restoreProxies(ctx, &plan); err != nil {
		return err
	}
	destroying, err := s.recordPlan(ctx, plan, byID)
	if err != nil {
		return fmt.Errorf("reconciling records: %w", err)
	}
	var destroys []*startupDestroy
	for _, row := range destroying {
		destroys = append(destroys, &startupDestroy{sandboxID: row.ID, start: func() *destroyAttempt { return s.startRowDestroy(ctx, row) }})
		delete(byID, row.ID)
	}
	unowned, err := s.unownedInstances(ctx, byID, removable)
	if err != nil {
		return fmt.Errorf("reading records: %w", err)
	}
	for _, instance := range unowned {
		delete(byID, instance.SandboxID)
		destroys = append(destroys, &startupDestroy{sandboxID: instance.SandboxID, start: func() *destroyAttempt { return s.startInstanceDestroy(ctx, instance) }})
	}
	busy := s.finishDestroys(ctx, destroys)
	if err = ctx.Err(); err != nil {
		return err
	}
	for _, instance := range instances {
		if _, left := byID[instance.SandboxID]; !left {
			detail := map[string]any{"kind": "container"}
			if busy[instance.SandboxID] {
				detail["pending"] = true // not removed yet
			}
			s.audit.Record("reconcile.orphan", "", instance.SandboxID, detail)
		}
	}
	if err = s.pruneSnapshots(ctx); err != nil {
		return fmt.Errorf("pruning snapshot files: %w", err)
	}
	if err = s.pruneOrphans(ctx, plan.keep, busy); err != nil {
		return err
	}
	s.startupSweep(ctx)
	return ctx.Err()
}

// removableAtStartup returns a check for the sandboxes that startup may destroy because they have no
// record. With a driver that has a sweep it follows the sweep's rules: nothing while doctor runs, because
// one may be its test sandbox, nothing if the resources could not all be listed, and no sandbox with a
// resource that has unexpected labels. startupSweep reports the reason and the running sweep tries again.
func (s *Service) removableAtStartup(ctx context.Context) func(id string) bool {
	driver, ok := s.driver.(runtime.Sweeper)
	if !ok {
		return func(string) bool { return true }
	}
	found, err := driver.ListManaged(ctx)
	if err != nil || found.Truncated || s.sweep.doctorIdle() != nil {
		return func(string) bool { return false }
	}
	return func(id string) bool { return slices.Contains(found.SandboxIDs, id) }
}

// unownedInstances returns the removable instances without an active record.
func (s *Service) unownedInstances(ctx context.Context, instances map[string]runtime.Instance, removable func(id string) bool) ([]runtime.Instance, error) {
	var result []runtime.Instance
	for id, instance := range instances {
		owned, err := s.hasOwner(ctx, id)
		if err != nil {
			return nil, err
		}
		if !owned && removable(id) {
			result = append(result, instance)
		}
	}
	return result, nil
}

func (s *Service) planReconcile(ctx context.Context, instances map[string]runtime.Instance) (reconcilePlan, error) {
	plan := reconcilePlan{keep: make(map[string]bool)}
	err := s.eachActive(ctx, func(row db.Sandbox) error {
		instance, present := instances[row.ID]
		interrupted, err := s.store.Queries.HasInterruptedWork(ctx, row.ID)
		if err != nil {
			return err
		}
		action := reconcileDecision(Phase(row.State), present && !instance.Stopped, interrupted)
		if action == keepInstance {
			plan.keep[row.ID] = true
		}
		plan.end = append(plan.end, rowDecision{row, action})
		return nil
	})
	return plan, err
}

// restoreProxies restarts the egress proxy of every kept sandbox and ends the few that failed.
func (s *Service) restoreProxies(ctx context.Context, plan *reconcilePlan) error {
	restorer, ok := s.driver.(proxyRestorer)
	if !ok {
		return nil
	}
	tried, failed, err := restorer.RestoreProxies(ctx, plan.keep)
	if err != nil {
		return fmt.Errorf("restarting egress proxies: %w", err)
	}
	// A stopping server makes restarts fail too. That says nothing about the sandboxes.
	if err = ctx.Err(); err != nil {
		return err
	}
	lost, err := proxyDecision(tried, failed)
	if err != nil {
		return err
	}
	for _, id := range lost {
		s.logger.ErrorContext(ctx, "egress proxy could not be restarted; the sandbox ends", "sandbox_id", id, "error", failed[id])
		delete(plan.keep, id)
		for i := range plan.end {
			if plan.end[i].row.ID == id {
				plan.end[i].action = removeInterrupted
			}
		}
	}
	return nil
}

// recordPlan writes every decision and returns the rows whose instance must now be destroyed.
func (s *Service) recordPlan(ctx context.Context, plan reconcilePlan, instances map[string]runtime.Instance) ([]db.Sandbox, error) {
	var destroying []db.Sandbox
	for _, decision := range plan.end {
		row := decision.row
		if decision.action == keepInstance {
			// Only a disk check can still be open, because other open work ends the sandbox.
			if err := s.closeExecs(ctx, row.ID); err != nil {
				return nil, err
			}
			continue
		}
		if instance, present := instances[row.ID]; present && !row.ContainerID.Valid {
			row.ContainerID = sql.NullString{String: instance.ID, Valid: true}
		}
		// A running row must end before its exec records are closed: without open records the next
		// start would keep it. All others are decided by their state, so their records come first.
		var err error
		if row.State == string(Running) && row.ContainerID.Valid {
			if row, err = s.transition(ctx, row, DestroyRequested, "lost", ""); err != nil {
				return nil, err
			}
		}
		if err = s.closeExecs(ctx, row.ID); err != nil {
			return nil, err
		}
		if row.State == string(Destroying) && row.ContainerID.Valid {
			destroying = append(destroying, row)
			continue
		}
		// Nothing to destroy by this row: a create that never finished, or no known instance. What
		// it left behind is an orphan.
		event, reason := LostInstance, "lost"
		if row.State == string(Destroying) {
			event, reason = endEvent(row.EndReason.String), row.EndReason.String
		}
		if _, err = s.transition(ctx, row, event, reason, ""); err != nil {
			return nil, err
		}
	}
	return destroying, nil
}

// closeExecs records that the open execs of a sandbox ended without a result.
func (s *Service) closeExecs(ctx context.Context, sandboxID string) error {
	return s.store.Queries.FailUnfinishedExecs(ctx, db.FailUnfinishedExecsParams{EndedAt: sql.NullTime{Time: s.clock.Now(), Valid: true}, SandboxID: sandboxID})
}

// finishDestroys runs all destroys within one limit and returns the sandboxes whose destroy has not
// succeeded. Those stay with the reaper, which retries them.
func (s *Service) finishDestroys(ctx context.Context, destroys []*startupDestroy) map[string]bool {
	waitCtx, cancel := context.WithTimeout(ctx, s.startup.destroys)
	defer cancel()
	pending := destroys
	for {
		for _, destroy := range pending {
			destroy.attempt = destroy.start()
		}
		var refused []*startupDestroy
		for _, destroy := range pending {
			if errors.Is(destroy.attempt.wait(waitCtx), errDestroyBusy) {
				refused = append(refused, destroy)
			}
		}
		// No progress means that running destroys hold every place until the limit, or the cap is zero.
		if len(refused) == 0 || len(refused) == len(pending) || waitCtx.Err() != nil {
			break
		}
		pending = refused
	}
	busy := make(map[string]bool)
	for _, destroy := range destroys {
		if err := destroy.attempt.result(); err != nil {
			busy[destroy.sandboxID] = true
			s.logger.WarnContext(ctx, "sandbox not removed at startup; retrying in the background", "sandbox_id", destroy.sandboxID, "error", err)
		}
	}
	// The reaper, which normally gives up on late attempts, starts only after the startup checks.
	s.giveUpDestroys(func(*destroyAttempt) bool { return true })
	return busy
}

func (s *Service) pruneOrphans(ctx context.Context, keep, busy map[string]bool) error {
	pruner, ok := s.driver.(orphanPruner)
	if !ok {
		return nil
	}
	pruneCtx, cancel := context.WithTimeout(ctx, s.startup.prune)
	defer cancel()
	return pruner.PruneOrphans(pruneCtx, keep, busy)
}
