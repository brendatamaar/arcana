package orchestrator

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/brendatamaar/arcana/internal/auth"
	"github.com/brendatamaar/arcana/internal/runtime"
	"github.com/brendatamaar/arcana/internal/store/db"
)

// recordTimeout bounds the database writes that end a create. They do not use the caller's context:
// a disconnected client must not leave a sandbox without an outcome.
const recordTimeout = 10 * time.Second

// claim is the in-memory owner of a sandbox ID, from before any runtime resource can exist for it
// until its row or the destroy registry has taken over. Ownership only moves from memory to the
// database, never back, and an ID is never used again.
//
// A claim ends only by an explicit call. A bug then leaves one behind, which is a visible leak,
// instead of ending one too early. All fields are guarded by Service.ownMu.
type claim struct {
	id, keyID string
	// rowCounted is true while an active row counts this ID towards the limits.
	rowCounted bool
	// instance must be destroyed when the claim ends without a running row.
	instance string
	// unsettled is the end reason still to be written because the database did not confirm the row.
	unsettled string
	fill      bool

	// running is true while the driver creates this ID. The claim cannot end before it has returned.
	running     bool
	abandonedAt time.Time // when the caller gave up on it, or zero
	cancel      context.CancelCauseFunc
	returned    <-chan struct{} // closes when the driver call and its record have finished
}

// claimID registers the owner of an ID. Call it before anything can create a resource for the ID.
func (s *Service) claimID(id, keyID string) *claim {
	s.ownMu.Lock()
	defer s.ownMu.Unlock()
	c := &claim{id: id, keyID: keyID}
	s.claims[id] = c
	return c
}

// release ends a claim whose ID has another owner now, or no resources. It reports whether the claim
// was still there.
func (s *Service) release(c *claim) bool {
	s.ownMu.Lock()
	defer s.ownMu.Unlock()
	held := s.claims[c.id] == c
	if held {
		delete(s.claims, c.id)
	}
	return held
}

// releaseInstance ends a claim and destroys its instance, if it has one. While the driver still
// creates it, the claim stays; the driver's return ends it. The instance counts as
// unrecorded before the claim goes, so it never drops out of the capacity. nil means nothing to do.
func (s *Service) releaseInstance(ctx context.Context, c *claim) *destroyAttempt {
	now := s.clock.Now()
	s.ownMu.Lock()
	defer s.ownMu.Unlock()
	if s.claims[c.id] != c || c.running {
		return nil // already ended by someone else, or the driver still works on it
	}
	var attempt *destroyAttempt
	if c.instance != "" {
		attempt = s.startInstanceDestroyAt(ctx, now, runtime.Instance{ID: c.instance, SandboxID: c.id})
	}
	delete(s.claims, c.id)
	if c.returned != nil {
		s.wakeSweep() // the driver was called and the create failed, so it may have left something
	}
	return attempt
}

func (s *Service) setInstance(c *claim, instance string) {
	s.ownMu.Lock()
	defer s.ownMu.Unlock()
	c.instance = instance
}

func (s *Service) setRowCounted(c *claim, counted bool) {
	s.ownMu.Lock()
	defer s.ownMu.Unlock()
	c.rowCounted = counted
}

// heldCapacity counts what uses capacity without an active row: pool members, instances on their way
// out and claims, except the caller's own. ofKey is the part that belongs to one key. Read the rows
// first: an ID that moves in between is then counted twice, never missed.
func (s *Service) heldCapacity(self *claim, keyID string) (total, ofKey int) {
	s.ownMu.Lock()
	defer s.ownMu.Unlock()
	for _, items := range s.pool {
		total += len(items)
	}
	for _, c := range s.claims {
		if c == self || c.rowCounted {
			continue
		}
		total++
		if keyID != "" && c.keyID == keyID {
			ofKey++
		}
	}
	return total + len(s.unrecordedDestroys()), ofKey
}

// admit refuses a create that would exceed a limit because of capacity that has no row. reserve
// checks the rows again in its transaction. The caller holds createGate.
func (s *Service) admit(ctx context.Context, p auth.Principal, c *claim) error {
	global, err := s.store.Queries.CountActiveSandboxes(ctx, "")
	if err != nil {
		return err
	}
	own, err := s.store.Queries.CountActiveSandboxes(ctx, p.ID)
	if err != nil {
		return err
	}
	held, ofKey := s.heldCapacity(c, p.ID)
	if int(global)+held >= s.cfg.Limits.MaxSandboxes || int(own)+ofKey >= s.cfg.Limits.MaxSandboxesPerKey {
		return ErrQuota
	}
	return nil
}

// settle decides by the row itself what a failed or uncertain write has done, because a commit can
// succeed and still report an error. A creating row becomes failed with this reason. It returns the
// row as it is afterwards, with an empty ID if there is none. After an error the claim stays and
// retryClaims tries again; nothing may be destroyed until then.
func (s *Service) settle(ctx context.Context, c *claim, reason string) (db.Sandbox, error) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	s.ownMu.Lock()
	if c.unsettled == "" {
		c.unsettled = reason
	}
	reason = c.unsettled
	c.rowCounted = false // before the row ends, so the ID is never missing from the count
	s.ownMu.Unlock()
	row, err := s.store.Queries.GetSandbox(ctx, c.id)
	if err == nil && row.State == string(Creating) {
		var failed db.Sandbox
		if failed, err = s.transition(ctx, row, CreateFailed, reason, ""); errors.Is(err, ErrNotRunning) {
			row, err = s.store.Queries.GetSandbox(ctx, c.id) // someone else was first
		} else if err == nil {
			row = failed
		}
	}
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return db.Sandbox{}, fmt.Errorf("sandbox %s has no confirmed outcome yet: %w", c.id, err)
	}
	s.ownMu.Lock()
	c.unsettled = ""
	s.ownMu.Unlock()
	return row, nil
}

// settleAndRelease ends a claim by its row. A row that knows its instance owns it: it is running, or
// its own destroy removes the instance and records that. Otherwise the instance is destroyed here.
// The attempt is nil if there was nothing to destroy.
func (s *Service) settleAndRelease(ctx context.Context, c *claim, reason string) (db.Sandbox, *destroyAttempt, error) {
	row, err := s.settle(ctx, c, reason)
	if err != nil {
		return db.Sandbox{}, nil, err
	}
	if row.ContainerID.Valid {
		if s.release(c) && row.State == string(Running) {
			s.announce(ctx, row, "") // the write that reported an error did not
		}
		return row, nil, nil
	}
	return row, s.releaseInstance(ctx, c), nil
}

// retryClaims settles again what the database did not confirm. It returns the destroys it started.
func (s *Service) retryClaims(ctx context.Context) ([]*destroyAttempt, error) {
	s.ownMu.Lock()
	var unsettled []*claim
	for _, c := range s.claims {
		if c.unsettled != "" {
			unsettled = append(unsettled, c)
		}
	}
	s.ownMu.Unlock()
	var attempts []*destroyAttempt
	for _, c := range unsettled {
		_, attempt, err := s.settleAndRelease(ctx, c, "")
		if err != nil {
			return attempts, err // the database is the cause, so the others would fail too
		}
		if attempt != nil {
			attempts = append(attempts, attempt)
		}
	}
	return attempts, nil
}
