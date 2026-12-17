package orchestrator

import (
	"context"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/brendatamaar/arcana/internal/events"
	"github.com/brendatamaar/arcana/internal/ids"
	"github.com/brendatamaar/arcana/internal/runtime"
)

// acquirePool accepts only exact immutable creation settings. Instances are never reused. The member
// becomes the caller's claim in the same step, so it always has an owner.
func (s *Service) acquirePool(plan resolved, keyID string) (*claim, bool) {
	baseline, err := resolve(s.cfg, CreateRequest{Template: plan.template})
	if err != nil || baseline.spec.Resources != plan.spec.Resources || baseline.spec.Workdir != plan.spec.Workdir || !slices.Equal(baseline.spec.NetworkAllow, plan.spec.NetworkAllow) || baseline.spec.NetworkMode != plan.spec.NetworkMode || !maps.Equal(baseline.spec.Env, plan.spec.Env) || len(plan.spec.Labels) != 0 {
		return nil, false
	}
	s.ownMu.Lock()
	defer s.ownMu.Unlock()
	items := s.pool[plan.template]
	if len(items) == 0 {
		return nil, false
	}
	item := items[len(items)-1]
	s.pool[plan.template] = items[:len(items)-1]
	defer s.publishPool(plan.template, len(items)-1)
	c := &claim{id: item.SandboxID, keyID: keyID, instance: item.ID}
	s.claims[c.id] = c
	return c, true
}

// publishPool announces a pool level change; the bus never blocks, so holding the pool lock is safe.
func (s *Service) publishPool(template string, available int) {
	s.events.Publish(events.PoolChanged, "", "", map[string]any{"template": template, "available": available})
}

// PoolAvailable returns a copy suitable for metrics collectors.
func (s *Service) PoolAvailable() map[string]int {
	s.ownMu.Lock()
	defer s.ownMu.Unlock()
	out := make(map[string]int, len(s.pool))
	for name, items := range s.pool {
		out[name] = len(items)
	}
	return out
}

// FillPool creates at most one member per call, bounding work and runtime admission.
func (s *Service) FillPool(ctx context.Context) error {
	select {
	case s.fillGate <- struct{}{}:
		defer func() { <-s.fillGate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case s.createGate <- struct{}{}:
		defer func() { <-s.createGate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if s.abandonedFill() {
		return nil // one at most: it still uses capacity and the driver
	}
	for _, template := range s.cfg.Templates {
		s.ownMu.Lock()
		available := len(s.pool[template.Name])
		s.ownMu.Unlock()
		if available >= template.WarmPool {
			continue
		}
		active, err := s.store.Queries.CountActiveSandboxes(ctx, "")
		if err != nil {
			return err
		}
		if held, _ := s.heldCapacity(nil, ""); int(active)+held >= s.cfg.Limits.MaxSandboxes {
			return nil
		}
		plan, err := resolve(s.cfg, CreateRequest{Template: template.Name})
		if err != nil {
			return err
		}
		plan.spec.SandboxID, err = ids.New("sbx")
		if err != nil {
			return err
		}
		plan.spec.PoolTemplate = template.Name
		instance, c, err := s.fillOne(ctx, plan.spec)
		if err != nil {
			return err
		}
		s.ownMu.Lock()
		delete(s.claims, c.id) // the pool is the owner now
		s.pool[template.Name] = append(s.pool[template.Name], instance)
		level := len(s.pool[template.Name])
		s.ownMu.Unlock()
		s.publishPool(template.Name, level)
		return nil
	}
	return nil
}

// fillOne creates one member within fillDeadline. Its claim ends when the pool has taken it.
func (s *Service) fillOne(ctx context.Context, spec runtime.Spec) (runtime.Instance, *claim, error) {
	if !s.bounded() {
		limited, cancel := context.WithTimeout(ctx, fillDeadline)
		defer cancel()
		ctx = limited
	}
	d := s.startDeadline(ctx, fillDeadline)
	defer d.stop()
	c := s.claimID(spec.SandboxID, "")
	s.ownMu.Lock()
	c.fill = true
	s.ownMu.Unlock()
	instance, err := s.runCreate(d, c, spec)
	if err != nil {
		s.releaseInstance(ctx, c) // an abandoned create keeps its claim
		_, err = d.outcome(err)
	}
	return instance, c, err
}

func (s *Service) maintainPool(ctx context.Context, logger *slog.Logger) {
	delay := time.Millisecond
	for {
		timer := s.clock.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.Chan():
			timer.Stop()
		}
		if err := s.FillPool(ctx); err != nil {
			if ctx.Err() == nil {
				logger.ErrorContext(ctx, "pool fill failed", "error", err)
			}
			delay = min(max(delay*2, time.Second), time.Minute)
		} else {
			delay = time.Second
		}
	}
}

func (s *Service) drainPool(ctx context.Context) error {
	select {
	case s.fillGate <- struct{}{}:
		defer func() { <-s.fillGate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	now := s.clock.Now()
	var attempts []*destroyAttempt
	s.ownMu.Lock()
	for _, items := range s.pool {
		for _, instance := range items {
			attempts = append(attempts, s.startInstanceDestroyAt(ctx, now, instance))
		}
	}
	s.pool = make(map[string][]runtime.Instance)
	s.ownMu.Unlock()
	return waitDestroys(ctx, attempts)
}

// makePoolRoom evicts an unused member before a cold reservation needs its slot.
// Caller holds createGate, shared with the filler and all reservations. An evicted member never
// returns to the pool: its destroy may still be running after a failure is reported.
func (s *Service) makePoolRoom(d *deadline, self *claim) error {
	ctx := d.ctx
	active, err := s.store.Queries.CountActiveSandboxes(ctx, "")
	if err != nil {
		return err
	}
	ending := s.unrecordedDestroys()
	held, _ := s.heldCapacity(self, "")
	full := int(active)+held >= s.cfg.Limits.MaxSandboxes
	now := s.clock.Now()
	var eviction *destroyAttempt
	var evictedTemplate string
	s.ownMu.Lock()
	level := 0
	if full {
		for name, items := range s.pool {
			if len(items) > 0 {
				// In one step, so the member always has an owner.
				eviction = s.startInstanceDestroyAt(ctx, now, items[len(items)-1])
				evictedTemplate = name
				s.pool[name] = items[:len(items)-1]
				level = len(items) - 1
				break
			}
		}
	}
	s.ownMu.Unlock()
	if !full {
		return nil
	}
	cleanup, cancel := context.WithTimeout(d.limit, 10*time.Second)
	defer cancel()
	if eviction != nil {
		s.publishPool(evictedTemplate, level)
		return eviction.wait(cleanup)
	}
	// Nothing to evict, but an instance that is on its way out may free the slot.
	for sandboxID, instance := range ending {
		return s.retryInstanceDestroy(ctx, sandboxID, instance).wait(cleanup)
	}
	return nil
}
