package orchestrator

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/brendatamaar/arcana/internal/runtime"
	"github.com/brendatamaar/arcana/internal/store/db"
)

const (
	sweepInterval = time.Minute
	// sweepWorkers is how many sandboxes the sweep removes at once. A removal past destroyTimeout
	// gives its place back, also if its call does not return.
	sweepWorkers = 4
	// maxStuckReclaims bounds the removals that ignore their cancellation.
	maxStuckReclaims = 64
	// sweepGrace is how long the sweep may stay incomplete before Arcana is unhealthy. INV-4 allows
	// five minutes for a leak.
	sweepGrace = 4 * time.Minute
)

var (
	errOwned        = errors.New("the sandbox has an owner")
	errReclaimStuck = errors.New("too many removals do not return")
)

// sweepState belongs to the sweep. gate lets one pass run at a time and guards failed and reported.
type sweepState struct {
	gate chan struct{}
	wake chan struct{} // holds at most one request for a pass
	// failed orders the sandboxes whose last removal failed: the longest ago comes first.
	failed map[string]uint64
	count  uint64
	// reported holds the undetermined resources that the log has already named.
	reported map[string]bool
	// doctorIdle returns an error while `arcana doctor` may have a test sandbox.
	doctorIdle func() error

	mu         sync.Mutex
	dirtySince time.Time // start of the first incomplete pass since the last complete one, or zero
}

func newSweepState() sweepState {
	return sweepState{gate: make(chan struct{}, 1), wake: make(chan struct{}, 1), failed: make(map[string]uint64), reported: make(map[string]bool), doctorIdle: func() error { return nil }}
}

// WithDoctorCheck sets how to find out that `arcana doctor` is running on this data_dir. Its test
// sandboxes have no record here, so nothing unowned is removed until it has ended. Call it before
// Reconcile.
func (s *Service) WithDoctorCheck(idle func() error) { s.sweep.doctorIdle = idle }

// Sweep removes the resources of every sandbox that has no owner (INV-4). Owners are active rows,
// claims, pool members and running destroys.
//
// It first lists the resources and then reads the owners. Every ID has an owner before its first
// resource exists, and an ID that has lost its owner never gets one again. So what has no owner after
// the list is a leftover for good. An error means that something may be left; nothing is removed when
// an owner could not be read.
func (s *Service) Sweep(ctx context.Context) error {
	driver, ok := s.driver.(runtime.Sweeper)
	if !ok {
		return nil
	}
	select {
	case s.sweep.gate <- struct{}{}:
		defer func() { <-s.sweep.gate }()
	case <-ctx.Done():
		return ctx.Err()
	}
	now := s.clock.Now()
	s.sweep.mu.Lock()
	if s.sweep.dirtySince.IsZero() {
		s.sweep.dirtySince = now
	}
	s.sweep.mu.Unlock()
	if err := s.sweepPass(ctx, driver); err != nil {
		return err
	}
	s.sweep.mu.Lock()
	s.sweep.dirtySince = time.Time{}
	s.sweep.mu.Unlock()
	return nil
}

// startupSweep is the first pass, before the API opens. Like everything at startup it has a limit. What
// it could not remove is left to the running sweep.
func (s *Service) startupSweep(ctx context.Context) {
	limited, cancel := context.WithTimeout(ctx, s.startup.sweep)
	defer cancel()
	if err := s.Sweep(limited); err != nil && ctx.Err() == nil {
		s.logger.WarnContext(ctx, "startup cleanup is incomplete; it continues while the server runs", "error", err.Error())
		s.wakeSweep()
	}
	// The reaper, which normally gives up on late attempts, starts only after the startup checks.
	s.giveUpDestroys(func(attempt *destroyAttempt) bool { return attempt.sweep })
}

// wakeSweep asks for a pass without waiting for the next minute.
func (s *Service) wakeSweep() {
	select {
	case s.sweep.wake <- struct{}{}:
	default: // one is waiting already
	}
}

// maintainSweep is its own loop, so that a Docker call that hangs cannot delay the reaper. It logs errors
// as text, because the server's logger hides error values.
func (s *Service) maintainSweep(ctx context.Context, logger *slog.Logger) {
	if _, ok := s.driver.(runtime.Sweeper); !ok {
		return
	}
	for {
		timer := s.clock.NewTimer(sweepInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.Chan():
		case <-s.sweep.wake:
		}
		timer.Stop()
		err := s.Sweep(ctx)
		if err == nil || ctx.Err() != nil {
			continue
		}
		if failure := s.sweepFailure(); failure != nil {
			logger.ErrorContext(ctx, "cleanup of leftover sandboxes keeps failing; the server is unhealthy", "error", errors.Join(failure, err).Error())
		} else {
			logger.WarnContext(ctx, "cleanup of leftover sandboxes is incomplete; trying again", "error", err.Error())
		}
	}
}

func (s *Service) sweepPass(ctx context.Context, driver runtime.Sweeper) error {
	rowErr := s.failForgottenCreates(ctx)
	found, err := driver.ListManaged(ctx)
	if err != nil {
		return errors.Join(rowErr, fmt.Errorf("listing resources: %w", err))
	}
	s.reportUndetermined(ctx, found.Undetermined)
	// After the list: a test sandbox that doctor creates from now on is not in it.
	if err = s.sweep.doctorIdle(); err != nil {
		return errors.Join(rowErr, fmt.Errorf("nothing was removed: %w", err))
	}
	var unowned []string
	for _, id := range found.SandboxIDs {
		owned, err := s.hasOwner(ctx, id)
		if err != nil {
			return errors.Join(rowErr, fmt.Errorf("nothing was removed, because the owners are not known: %w", err))
		}
		if !owned {
			unowned = append(unowned, id)
		}
	}
	err = s.reclaimAll(ctx, driver, unowned)
	if found.Truncated {
		err = errors.Join(err, errors.New("there are too many resources to list them all"))
	}
	return errors.Join(rowErr, err)
}

// hasOwner reads memory first and then the database, because ownership only moves in that direction:
// the other order could miss a sandbox whose record is written in between. With an error the answer
// is not known.
func (s *Service) hasOwner(ctx context.Context, id string) (bool, error) {
	if s.ownedInMemory(id) {
		return true, nil
	}
	row, err := s.store.Queries.GetSandbox(ctx, id)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	return !terminal(Phase(row.State)), nil
}

func (s *Service) ownedInMemory(id string) bool {
	s.ownMu.Lock()
	defer s.ownMu.Unlock()
	if s.claims[id] != nil {
		return true
	}
	for _, members := range s.pool {
		if slices.ContainsFunc(members, func(member runtime.Instance) bool { return member.SandboxID == id }) {
			return true
		}
	}
	s.destroys.mu.Lock()
	defer s.destroys.mu.Unlock()
	_, pending := s.destroys.unrecorded[id]
	attempt := s.destroys.attempts[id]
	return pending || attempt != nil && !attempt.sweep
}

// confirmUnowned is asked immediately before every single delete.
func (s *Service) confirmUnowned(ctx context.Context, id string) error {
	owned, err := s.hasOwner(ctx, id)
	if err != nil {
		return fmt.Errorf("its owner is not known: %w", err)
	}
	if owned {
		// The pass found no owner before, and none can appear. This is a bug in the bookkeeping.
		s.logger.ErrorContext(ctx, "a sandbox got an owner while it was being removed as a leftover; stopped", "sandbox_id", id)
		return errOwned
	}
	return nil
}

// reclaimAll removes these sandboxes, at most sweepWorkers at once. One that fails or hangs does not
// stop the others, and goes last in the next pass.
func (s *Service) reclaimAll(ctx context.Context, driver runtime.Sweeper, unowned []string) error {
	slices.SortStableFunc(unowned, func(a, b string) int {
		return cmp.Compare(s.sweep.failed[a], s.sweep.failed[b])
	})
	var mu sync.Mutex
	var firstErr error
	failed := make(map[string]uint64)
	var group errgroup.Group
	group.SetLimit(sweepWorkers)
	for _, id := range unowned {
		group.Go(func() error {
			err := ctx.Err() // a pass that was stopped starts nothing new
			if err == nil {
				err = s.startReclaim(ctx, driver, id).wait(ctx)
			}
			if err != nil {
				mu.Lock()
				defer mu.Unlock()
				s.sweep.count++
				failed[id] = s.sweep.count
				if firstErr == nil {
					firstErr = fmt.Errorf("sandbox %s: %w", id, err)
				}
			}
			return nil
		})
	}
	_ = group.Wait()
	s.sweep.failed = failed
	if firstErr != nil {
		return fmt.Errorf("%d of %d unowned sandboxes not removed, one with: %w", len(failed), len(unowned), firstErr)
	}
	return nil
}

// failForgottenCreates ends creating rows whose create no longer exists. No known path leaves one.
func (s *Service) failForgottenCreates(ctx context.Context) error {
	now := s.clock.Now()
	return s.eachActive(ctx, func(row db.Sandbox) error {
		if row.State != string(Creating) || now.Sub(row.CreatedAt) <= createDeadline || s.ownedInMemory(row.ID) {
			return nil
		}
		// A create that ended since the row was read has changed its state, so this does nothing.
		_, err := s.transition(ctx, row, CreateFailed, "create_timeout", "")
		if errors.Is(err, ErrNotRunning) {
			return nil
		}
		if err == nil {
			s.logger.ErrorContext(ctx, "a sandbox was still creating although nothing creates it; it is failed now", "sandbox_id", row.ID)
		}
		return err
	})
}

// reportUndetermined logs each resource with an unclear owner once. Nothing removes them.
func (s *Service) reportUndetermined(ctx context.Context, found []string) {
	reported := make(map[string]bool, len(found))
	for _, resource := range found {
		reported[resource] = true
		if !s.sweep.reported[resource] {
			s.logger.WarnContext(ctx, "a resource of this installation has missing or unexpected labels; it is not removed", "resource", resource)
		}
	}
	s.sweep.reported = reported
}

// sweepFailure says that leftovers could not be removed for too long, or returns nil.
func (s *Service) sweepFailure() error {
	now := s.clock.Now()
	s.sweep.mu.Lock()
	defer s.sweep.mu.Unlock()
	if s.sweep.dirtySince.IsZero() || now.Sub(s.sweep.dirtySince) <= sweepGrace {
		return nil
	}
	return fmt.Errorf("leftover sandboxes could not be removed since %s", s.sweep.dirtySince.Format(time.RFC3339))
}
