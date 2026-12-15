package orchestrator

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/brendatamaar/arcana/internal/auth"
	"github.com/brendatamaar/arcana/internal/config"
	"github.com/brendatamaar/arcana/internal/runtime"
	"github.com/brendatamaar/arcana/internal/store"
)

func clockFaultFixture(t *testing.T) (*Service, *faultDriver, auth.Principal, *hookClock) {
	t.Helper()
	database, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "clock_fault.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	keys := auth.New(database, auth.SystemClock{})
	owner, _, err := keys.Create(context.Background(), "owner", false)
	if err != nil {
		t.Fatal(err)
	}
	clock := newHookClock(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
	driver := newFaultDriver()
	cfg := config.Default()
	return New(database, driver, cfg, clock), driver, auth.Principal{ID: owner.ID}, clock
}

// TestAudit_Clock_TTLAndIdleBoundaries verifies exact TTL and idle expiry boundaries
// using the injectable clock (no sleeps).
func TestAudit_Clock_TTLAndIdleBoundaries(t *testing.T) {
	s, _, owner, clock := clockFaultFixture(t)
	ctx := context.Background()

	ttl := int64(60)
	idle := int64(30)
	sbxTTL, err := s.Create(ctx, owner, CreateRequest{Template: "base", TTLSeconds: &ttl})
	if err != nil {
		t.Fatal(err)
	}
	sbxIdle, err := s.Create(ctx, owner, CreateRequest{Template: "base", TTLSeconds: &ttl, IdleTimeoutSeconds: &idle})
	if err != nil {
		t.Fatal(err)
	}

	// At t=29s: neither has expired.
	clock.Advance(29 * time.Second)
	if err := s.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	if row, _ := s.Get(ctx, owner, sbxIdle.ID); row.State != string(Running) {
		t.Fatalf("at t=29s expected sbxIdle running, got %s", row.State)
	}
	if row, _ := s.Get(ctx, owner, sbxTTL.ID); row.State != string(Running) {
		t.Fatalf("at t=29s expected sbxTTL running, got %s", row.State)
	}

	// At t=30s: sbxIdle expires with reason "idle", sbxTTL stays running.
	clock.Advance(1 * time.Second)
	if err := s.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	if row, _ := s.Get(ctx, owner, sbxIdle.ID); row.State != string(Expired) || row.EndReason.String != "idle" {
		t.Fatalf("at t=30s expected sbxIdle expired/idle, got state=%s reason=%q", row.State, row.EndReason.String)
	}
	if row, _ := s.Get(ctx, owner, sbxTTL.ID); row.State != string(Running) {
		t.Fatalf("at t=30s expected sbxTTL still running, got %s", row.State)
	}

	// At t=59s: sbxTTL still running.
	clock.Advance(29 * time.Second)
	if err := s.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	if row, _ := s.Get(ctx, owner, sbxTTL.ID); row.State != string(Running) {
		t.Fatalf("at t=59s expected sbxTTL running, got %s", row.State)
	}

	// At t=60s: sbxTTL expires with reason "ttl".
	clock.Advance(1 * time.Second)
	if err := s.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	if row, _ := s.Get(ctx, owner, sbxTTL.ID); row.State != string(Expired) || row.EndReason.String != "ttl" {
		t.Fatalf("at t=60s expected sbxTTL expired/ttl, got state=%s reason=%q", row.State, row.EndReason.String)
	}
}

// TestAudit_Fault_DestroyFailAndReplyLostRecovery verifies that when Docker fails or loses
// the reply on Destroy, Arcana keeps the sandbox in 'destroying' (never falsely marks it gone)
// and finishes cleanup on the next Reap once Docker recovers.
func TestAudit_Fault_DestroyFailAndReplyLostRecovery(t *testing.T) {
	for _, mode := range []faultMode{faultFail, faultReplyLost} {
		name := "fail"
		if mode == faultReplyLost {
			name = "reply_lost"
		}
		t.Run(name, func(t *testing.T) {
			s, driver, owner, clock := clockFaultFixture(t)
			ctx := context.Background()
			ttl := int64(30)
			sbx, err := s.Create(ctx, owner, CreateRequest{Template: "base", TTLSeconds: &ttl})
			if err != nil {
				t.Fatal(err)
			}

			driver.setDestroyFault(sbx.ContainerID.String, mode, nil, nil)
			clock.Advance(30 * time.Second)

			// First Reap fails on driver.Destroy: row MUST be in 'destroying', NOT 'expired'.
			if err := s.Reap(ctx); err == nil {
				t.Fatalf("expected Reap error under destroy fault %s", name)
			}
			row, err := s.Get(ctx, owner, sbx.ID)
			if err != nil {
				t.Fatal(err)
			}
			if row.State != string(Destroying) {
				t.Fatalf("expected state=destroying after %s fault, got %s", name, row.State)
			}

			// Under reply_lost, container is already gone in fake driver; under fail, container is still alive.
			list, _ := driver.List(ctx)
			if mode == faultReplyLost && len(list) != 0 {
				t.Fatalf("reply_lost should have removed container in runtime, found %d", len(list))
			}
			if mode == faultFail && len(list) != 1 {
				t.Fatalf("fail should leave container in runtime, found %d", len(list))
			}

			// Clear fault and re-run Reap: both modes must finish cleanly and reach 'expired'.
			driver.setDestroyFault(sbx.ContainerID.String, faultNone, nil, nil)
			if err := s.Reap(ctx); err != nil {
				t.Fatalf("retry Reap failed after %s fault cleared: %v", name, err)
			}
			row, err = s.Get(ctx, owner, sbx.ID)
			if err != nil {
				t.Fatal(err)
			}
			if row.State != string(Expired) {
				t.Fatalf("expected state=expired after retry Reap, got %s", row.State)
			}
			list, _ = driver.List(ctx)
			if len(list) != 0 {
				t.Fatalf("expected 0 containers after retry Reap, got %d", len(list))
			}
		})
	}
}

// TestAudit_Fault_StartupReconcilePrunesOrphansAndFixesStaleRows verifies INV-1 and INV-4
// behavior that DOES work today on startup Reconcile.
func TestAudit_Fault_StartupReconcilePrunesOrphansAndFixesStaleRows(t *testing.T) {
	s, driver, owner, _ := clockFaultFixture(t)
	ctx := context.Background()

	// Create one normal running sandbox and one orphan container directly in the runtime.
	sbx, err := s.Create(ctx, owner, CreateRequest{Template: "base"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := driver.Driver.Create(ctx, runtime.Spec{SandboxID: "sbx_orphan00000000000001", Image: "arcana-base:local"}); err != nil {
		t.Fatal(err)
	}

	// Simulate the running sandbox's container dying externally.
	if err := driver.Driver.Destroy(ctx, sbx.ContainerID.String); err != nil {
		t.Fatal(err)
	}

	if err := s.Reconcile(ctx); err != nil {
		t.Fatalf("Reconcile failed: %v", err)
	}

	row, err := s.Get(ctx, owner, sbx.ID)
	if err != nil {
		t.Fatal(err)
	}
	if row.State != string(Failed) {
		t.Fatalf("expected missing-container sandbox to be marked failed, got %s", row.State)
	}
	list, _ := driver.List(ctx)
	if len(list) != 0 {
		t.Fatalf("expected startup Reconcile to prune orphan container, found %d", len(list))
	}
}
