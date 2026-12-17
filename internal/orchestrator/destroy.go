package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/brendatamaar/arcana/internal/auth"
	"github.com/brendatamaar/arcana/internal/runtime"
	"github.com/brendatamaar/arcana/internal/store/db"
)

// destroyTimeout bounds one runtime call. It is longer than a slow but healthy removal and leaves
// room for retries within the 60 seconds of INV-3.
const destroyTimeout = 20 * time.Second

// destroyStopGrace lets cancelled attempts return at shutdown before the store and driver close,
// even when the shutdown limit is already used up.
const destroyStopGrace = 2 * time.Second

var (
	errDestroyTimeout = errors.New("runtime did not finish in time")
	errDestroyBusy    = errors.New("too many destroys in flight")
)

// destroyAttempt is one runtime destroy in flight. It outlives the callers waiting for it.
type destroyAttempt struct {
	started time.Time
	cancel  context.CancelFunc
	// done closes when the runtime call and its record have finished; err is set before that.
	done chan struct{}
	err  error
	// late closes when the attempt passes its timeout. Waiters stop there, but a call that ignores
	// its cancellation keeps its slot until it returns.
	late   chan struct{}
	isLate bool
	// sweep marks the removal of a sandbox without an owner. It has its own limits and its own part in
	// Healthy, so leaks cannot hold up the destroys of expired sandboxes.
	sweep bool
}

// destroyRegistry allows one attempt per sandbox. There is no queue: an attempt either starts or is
// tried again by the next reaper pass, so a stuck one never holds up another.
type destroyRegistry struct {
	mu       sync.Mutex
	attempts map[string]*destroyAttempt // by sandbox ID
	failing  map[string]error           // last failure, until an attempt succeeds
	// unrecorded maps sandbox to instance for destroys that no database row will resume, such as
	// evicted pool members. An entry stays until its instance is gone.
	unrecorded map[string]string
}

func newDestroyRegistry() destroyRegistry {
	return destroyRegistry{attempts: make(map[string]*destroyAttempt), failing: make(map[string]error), unrecorded: make(map[string]string)}
}

// startDestroy joins the attempt in flight for this sandbox or starts one, and never blocks.
// The attempt keeps the caller's context values, such as the audit principal, not its cancellation.
func (s *Service) startDestroy(ctx context.Context, sandboxID, instance string, finish func(context.Context) error) *destroyAttempt {
	now := s.clock.Now()
	s.destroys.mu.Lock()
	defer s.destroys.mu.Unlock()
	return s.startDestroyLocked(ctx, now, sandboxID, instance, finish)
}

// startDestroyLocked is startDestroy for a caller that holds destroys.mu.
func (s *Service) startDestroyLocked(ctx context.Context, now time.Time, sandboxID, instance string, finish func(context.Context) error) *destroyAttempt {
	r := &s.destroys
	if current := r.attempts[sandboxID]; current != nil {
		return current
	}
	running := 0
	for _, attempt := range r.attempts {
		if !attempt.sweep {
			running++
		}
	}
	// Active sandboxes and pool members already fit in this limit; it only bites if it was lowered.
	if running >= s.cfg.Limits.MaxSandboxes {
		return endedAttempt(fmt.Errorf("%w: %w", ErrRuntime, errDestroyBusy))
	}
	return s.runAttempt(ctx, sandboxID, &destroyAttempt{started: now}, func(ctx context.Context) (err, cause error) {
		if cause = s.driver.Destroy(ctx, instance); cause != nil {
			return fmt.Errorf("%w: destroying instance", ErrRuntime), cause
		}
		if finish != nil {
			err = finish(ctx)
		}
		return err, err
	})
}

// startReclaim removes a sandbox without an owner. The owner is checked again before each delete. It
// joins an attempt in flight and, like startDestroy, never blocks.
func (s *Service) startReclaim(ctx context.Context, driver runtime.Sweeper, sandboxID string) *destroyAttempt {
	now := s.clock.Now()
	r := &s.destroys
	r.mu.Lock()
	defer r.mu.Unlock()
	if current := r.attempts[sandboxID]; current != nil {
		return current
	}
	stuck := 0
	for _, attempt := range r.attempts {
		if attempt.sweep && attempt.isLate {
			stuck++
		}
	}
	if stuck >= maxStuckReclaims {
		return endedAttempt(errReclaimStuck)
	}
	return s.runAttempt(ctx, sandboxID, &destroyAttempt{started: now, sweep: true}, func(ctx context.Context) (err, cause error) {
		removed, err := driver.Reclaim(ctx, sandboxID, func(ctx context.Context) error { return s.confirmUnowned(ctx, sandboxID) })
		for _, kind := range removed {
			s.audit.Record("reconcile.orphan", "", sandboxID, map[string]any{"kind": kind})
		}
		return err, err
	})
}

func endedAttempt(err error) *destroyAttempt {
	attempt := &destroyAttempt{done: make(chan struct{}), err: err}
	close(attempt.done)
	return attempt
}

// runAttempt registers an attempt and runs it. work returns the error for the waiters and its cause
// for the log. The caller holds destroys.mu.
func (s *Service) runAttempt(ctx context.Context, sandboxID string, attempt *destroyAttempt, work func(context.Context) (err, cause error)) *destroyAttempt {
	r := &s.destroys
	owned, cancel := context.WithCancel(context.WithoutCancel(ctx))
	attempt.cancel, attempt.done, attempt.late = cancel, make(chan struct{}), make(chan struct{})
	r.attempts[sandboxID] = attempt
	go func() {
		defer cancel()
		err, cause := work(owned)
		r.mu.Lock()
		defer r.mu.Unlock()
		delete(r.attempts, sandboxID)
		switch {
		case err == nil:
			delete(r.failing, sandboxID)
			delete(r.unrecorded, sandboxID)
		case !attempt.sweep:
			if attempt.isLate {
				cause = errDestroyTimeout // clearer than the cancellation it led to
			}
			r.failing[sandboxID] = cause
		}
		attempt.err = err
		close(attempt.done)
	}()
	return attempt
}

// wait returns the attempt's result, or an error once the caller or the timeout gives up on it.
func (a *destroyAttempt) wait(ctx context.Context) error {
	select {
	case <-a.done:
		return a.err
	default:
	}
	select {
	case <-a.done:
		return a.err
	case <-a.late:
		return fmt.Errorf("%w: destroying instance: %w", ErrRuntime, errDestroyTimeout)
	case <-ctx.Done():
		return fmt.Errorf("%w: destroy continues in the background: %w", ErrRuntime, ctx.Err())
	}
}

// result returns the outcome so far; an attempt still running has not succeeded.
func (a *destroyAttempt) result() error {
	select {
	case <-a.done:
		return a.err
	default:
		return errDestroyTimeout
	}
}

func waitDestroys(ctx context.Context, attempts []*destroyAttempt) error {
	var result error
	for _, attempt := range attempts {
		result = errors.Join(result, attempt.wait(ctx))
	}
	return result
}

// startRowDestroy destroys a sandbox whose row is already destroying and records the outcome.
func (s *Service) startRowDestroy(ctx context.Context, row db.Sandbox) *destroyAttempt {
	return s.startDestroy(ctx, row.ID, row.ContainerID.String, func(ctx context.Context) error {
		finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_, err := s.transition(finishCtx, row, endEvent(row.EndReason.String), row.EndReason.String, "")
		if errors.Is(err, ErrNotRunning) {
			current, getErr := s.Get(finishCtx, auth.Principal{Admin: true}, row.ID)
			if getErr == nil && terminal(Phase(current.State)) {
				return nil
			}
		}
		return err
	})
}

// startInstanceDestroy destroys an instance that no row will resume. The reaper retries it until it
// is gone, and the instance must not be used again.
func (s *Service) startInstanceDestroy(ctx context.Context, instance runtime.Instance) *destroyAttempt {
	return s.startInstanceDestroyAt(ctx, s.clock.Now(), instance)
}

// startInstanceDestroyAt is startInstanceDestroy for a caller that holds ownMu and has read the clock.
func (s *Service) startInstanceDestroyAt(ctx context.Context, now time.Time, instance runtime.Instance) *destroyAttempt {
	s.destroys.mu.Lock()
	defer s.destroys.mu.Unlock()
	s.destroys.unrecorded[instance.SandboxID] = instance.ID
	return s.startDestroyLocked(ctx, now, instance.SandboxID, instance.ID, nil)
}

// retryInstanceDestroy continues a destroy listed by unrecordedDestroys, unless it ended since then.
func (s *Service) retryInstanceDestroy(ctx context.Context, sandboxID, instance string) *destroyAttempt {
	now := s.clock.Now()
	s.destroys.mu.Lock()
	defer s.destroys.mu.Unlock()
	if _, pending := s.destroys.unrecorded[sandboxID]; !pending {
		return endedAttempt(nil)
	}
	return s.startDestroyLocked(ctx, now, sandboxID, instance, nil)
}

// unrecordedDestroys returns a copy; these instances still use capacity.
func (s *Service) unrecordedDestroys() map[string]string {
	s.destroys.mu.Lock()
	defer s.destroys.mu.Unlock()
	return maps.Clone(s.destroys.unrecorded)
}

// cancelLateDestroys gives up on attempts past their timeout. A cancelled call that returns frees
// its slot for a retry; one that does not return keeps it.
func (s *Service) cancelLateDestroys(now time.Time) {
	s.giveUpDestroys(func(attempt *destroyAttempt) bool { return now.Sub(attempt.started) >= destroyTimeout })
}

func (s *Service) giveUpDestroys(late func(*destroyAttempt) bool) {
	r := &s.destroys
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, attempt := range r.attempts {
		if !attempt.isLate && late(attempt) {
			attempt.isLate = true
			if !attempt.sweep {
				r.failing[id] = errDestroyTimeout
			}
			close(attempt.late)
			attempt.cancel()
		}
	}
}

// Healthy is false while the last destroy of any sandbox failed or is past its timeout, while a create
// does not stop after its deadline, or when leftovers could not be removed for minutes. It says nothing about liveness: restarting Arcana does not repair the runtime.
func (s *Service) Healthy() bool {
	if s.createFailure() != nil || s.sweepFailure() != nil {
		return false
	}
	now := s.clock.Now()
	r := &s.destroys
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.failing) > 0 {
		return false
	}
	for _, attempt := range r.attempts {
		if !attempt.sweep && now.Sub(attempt.started) >= destroyTimeout {
			return false
		}
	}
	return true
}

func (s *Service) failingDestroys() []string {
	s.destroys.mu.Lock()
	defer s.destroys.mu.Unlock()
	return slices.Collect(maps.Keys(s.destroys.failing))
}

// destroyFailure summarizes the failing destroys for the log, or returns nil.
func (s *Service) destroyFailure() error {
	s.destroys.mu.Lock()
	defer s.destroys.mu.Unlock()
	for _, err := range s.destroys.failing {
		return fmt.Errorf("sandbox destroys failing: %d, one with: %w", len(s.destroys.failing), err)
	}
	return nil
}

// forgetFailures drops failures of sandboxes that ended anyway, for example because a commit
// succeeded but reported an error. Nothing would retry them, so health would never recover.
func (s *Service) forgetFailures(candidates []string, due []db.Sandbox) {
	r := &s.destroys
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, id := range candidates {
		_, pending := r.unrecorded[id]
		if !pending && r.attempts[id] == nil && !slices.ContainsFunc(due, func(row db.Sandbox) bool { return row.ID == id }) {
			delete(r.failing, id)
		}
	}
}

// StopDestroys ends the destroys that Reconcile left running, for a server that stops before it
// served. Shutdown does the same for one that did.
func (s *Service) StopDestroys(ctx context.Context) {
	s.destroys.mu.Lock()
	running := len(s.destroys.attempts)
	s.destroys.mu.Unlock()
	if running > 0 {
		s.logger.WarnContext(ctx, "stopping with unfinished sandbox destroys; the next start resumes them", "count", running)
	}
	s.stopDestroys(ctx)
}

// stopDestroys cancels every attempt and gives them a short time to return. Their rows stay
// destroying, so the next start resumes them.
func (s *Service) stopDestroys(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), destroyStopGrace)
	defer cancel()
	s.destroys.mu.Lock()
	attempts := slices.Collect(maps.Values(s.destroys.attempts))
	s.destroys.mu.Unlock()
	for _, attempt := range attempts {
		attempt.cancel()
	}
	for _, attempt := range attempts {
		select {
		case <-attempt.done:
		case <-ctx.Done():
			return
		}
	}
}
