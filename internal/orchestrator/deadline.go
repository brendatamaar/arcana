package orchestrator

import (
	"context"
	"fmt"
	"time"

	"github.com/brendatamaar/arcana/internal/runtime"
)

const (
	// createDeadline covers a whole create, waiting for other creates included (INV-4).
	createDeadline = 2 * time.Minute
	// fillDeadline is shorter, because a fill holds createGate.
	fillDeadline = 30 * time.Second
	// createStopGrace is how long a cancelled create may take to stop before it is unhealthy.
	createStopGrace = 30 * time.Second
)

// ErrCreateTimeout means that a create was given up at its deadline. The API reports ErrRuntime.
var ErrCreateTimeout = fmt.Errorf("%w: the sandbox was not created in time", ErrRuntime)

// deadline limits one create for drivers that opt in. Others get a deadline that never passes.
type deadline struct {
	// ctx ends with the caller or at the deadline.
	ctx context.Context
	// limit ends only at the deadline, for steps that go on without the caller.
	limit  context.Context
	cancel context.CancelCauseFunc // ends ctx
	stop   func()
}

func (s *Service) startDeadline(ctx context.Context, after time.Duration) *deadline {
	if !s.bounded() {
		return &deadline{ctx: ctx, limit: context.WithoutCancel(ctx), stop: func() {}}
	}
	limit, expire := context.WithCancelCause(context.WithoutCancel(ctx))
	both, cancel := context.WithCancelCause(ctx)
	timer := s.clock.NewTimer(after)
	stopped := make(chan struct{})
	go func() {
		defer timer.Stop()
		select {
		case <-timer.Chan():
			expire(ErrCreateTimeout)
			cancel(ErrCreateTimeout)
		case <-stopped:
		}
	}()
	return &deadline{ctx: both, limit: limit, cancel: cancel, stop: func() {
		close(stopped)
		cancel(nil)
	}}
}

func (d *deadline) expired() bool { return d.limit.Err() != nil }

// outcome returns the end reason and the error of a create that failed with err.
func (d *deadline) outcome(err error) (string, error) {
	if d.expired() {
		return "create_timeout", ErrCreateTimeout
	}
	return "create_failed", err
}

// runCreate calls the driver for a claim. At the deadline it returns without the driver, whose call
// keeps the claim until it returns. Exactly one side takes the result: deliver or abandon decides.
func (s *Service) runCreate(d *deadline, c *claim, spec runtime.Spec) (runtime.Instance, error) {
	if !s.bounded() {
		return s.driver.Create(d.ctx, spec)
	}
	type result struct {
		instance runtime.Instance
		err      error
	}
	done := make(chan result, 1)
	returned := make(chan struct{})
	s.ownMu.Lock()
	c.running, c.cancel, c.returned = true, d.cancel, returned
	s.ownMu.Unlock()
	go func() {
		defer close(returned)
		instance, err := s.driver.Create(d.ctx, spec)
		if err != nil {
			instance = runtime.Instance{}
		}
		if s.deliver(c, instance.ID) {
			done <- result{instance, err}
			return
		}
		// The caller is gone. An instance that came too late is destroyed like any other.
		if _, _, err = s.settleAndRelease(d.limit, c, "create_timeout"); err != nil {
			s.logger.WarnContext(d.limit, "a create that ended late is not recorded yet; retrying", "sandbox_id", c.id, "error", err)
		}
	}()
	select {
	case r := <-done:
		return r.instance, r.err
	case <-d.limit.Done():
	}
	if s.abandon(c) {
		return runtime.Instance{}, ErrCreateTimeout
	}
	r := <-done
	return r.instance, r.err
}

// deliver records that the driver has returned. It is false if the caller has given up.
func (s *Service) deliver(c *claim, instance string) bool {
	s.ownMu.Lock()
	defer s.ownMu.Unlock()
	c.running, c.instance = false, instance
	return c.abandonedAt.IsZero()
}

// abandon gives up on a driver call that is still running. It is false if the result came first.
// Both sides then end the row with the same reason, so it does not matter who is first.
func (s *Service) abandon(c *claim) bool {
	now := s.clock.Now()
	s.ownMu.Lock()
	defer s.ownMu.Unlock()
	if !c.running {
		return false
	}
	c.abandonedAt = now
	return true
}

// abandonedFill reports whether an earlier fill is still running past its deadline.
func (s *Service) abandonedFill() bool {
	s.ownMu.Lock()
	defer s.ownMu.Unlock()
	for _, c := range s.claims {
		if c.fill && !c.abandonedAt.IsZero() {
			return true
		}
	}
	return false
}

// createFailure reports creates that were cancelled and do not stop, or returns nil.
func (s *Service) createFailure() error {
	now := s.clock.Now()
	s.ownMu.Lock()
	defer s.ownMu.Unlock()
	stuck := 0
	for _, c := range s.claims {
		if c.running && !c.abandonedAt.IsZero() && now.Sub(c.abandonedAt) >= createStopGrace {
			stuck++
		}
	}
	if stuck == 0 {
		return nil
	}
	return fmt.Errorf("%w: creates that do not stop after their deadline: %d", ErrRuntime, stuck)
}

// cancelCreates ends the driver calls that are still running and returns a function that waits for
// them. One that does not return is left for the next start.
func (s *Service) cancelCreates() (wait func(context.Context)) {
	s.ownMu.Lock()
	defer s.ownMu.Unlock()
	var running []<-chan struct{}
	for _, c := range s.claims {
		if c.returned != nil {
			c.cancel(context.Canceled)
			running = append(running, c.returned)
		}
	}
	return func(ctx context.Context) {
		for _, returned := range running {
			select {
			case <-returned:
			case <-ctx.Done():
				return
			}
		}
	}
}
