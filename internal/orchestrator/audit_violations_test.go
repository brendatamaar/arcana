//go:build audit

package orchestrator

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/brendatamaar/arcana/internal/auth"
	"github.com/brendatamaar/arcana/internal/config"
	"github.com/brendatamaar/arcana/internal/runtime"
	"github.com/brendatamaar/arcana/internal/runtime/fake"
	"github.com/brendatamaar/arcana/internal/store"
)

func auditFixture(t *testing.T) (*Service, *faultDriver, auth.Principal, auth.Principal, *hookClock) {
	t.Helper()
	database, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	keys := auth.New(database, auth.SystemClock{})
	owner, _, err := keys.Create(context.Background(), "owner", false)
	if err != nil {
		t.Fatal(err)
	}
	other, _, err := keys.Create(context.Background(), "other", false)
	if err != nil {
		t.Fatal(err)
	}
	clock := newHookClock(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
	driver := newFaultDriver()
	cfg := config.Default()
	cfg.Workspace.Backend = "volume"
	return New(database, driver, cfg, clock), driver, auth.Principal{ID: owner.ID}, auth.Principal{ID: other.ID}, clock
}

// V1 (INV-2, Severity: Low): Watchdog uses non-atomic s.Get in execActivity(maintenance=true).
// When Destroy commits Destroying between s.Get and CreateExec, Watch STILL admits the scan
// (inserts an exec row and invokes driver.Exec) after destroy was requested.
func TestAudit_V1_INV2_WatchdogAdmittedAfterDestroy(t *testing.T) {
	s, driver, owner, _, clock := auditFixture(t)
	ctx := context.Background()
	row, err := s.Create(ctx, owner, CreateRequest{Template: "base"})
	if err != nil {
		t.Fatal(err)
	}

	// Pause driver.Destroy so Destroy commits state='destroying' in SQLite while container stays alive.
	destroyGate := make(chan struct{})
	destroyHit := make(chan struct{}, 1)
	driver.setDestroyFault(row.ContainerID.String, faultHang, destroyGate, destroyHit)

	// Inside execActivity(maintenance=true), s.Get runs first, then s.clock.Now() runs on line 23
	// of maintenance.go. Trigger Destroy on that exact Now() call (deterministic, zero sleeps).
	triggered := false
	destroyDone := make(chan error, 1)
	clock.mu.Lock()
	clock.onNow = func(time.Time) {
		clock.mu.Lock()
		if triggered {
			clock.mu.Unlock()
			return
		}
		triggered = true
		clock.onNow = nil
		clock.mu.Unlock()
		go func() { destroyDone <- s.Destroy(ctx, owner, row.ID, "requested") }()
		<-destroyHit // Destroy has committed 'destroying' in SQLite and entered driver.Destroy!
	}
	clock.mu.Unlock()

	// Run Watch: it reads Running via s.Get, Destroy commits Destroying during Now(),
	// and Watch STILL proceeds to CreateExec and driver.Exec!
	_ = s.Watch(ctx)

	close(destroyGate)
	<-destroyDone

	// INV-2: no exec should have been admitted (recorded or launched) after destroy was requested.
	if calls := driver.execCallCount(); calls > 0 {
		t.Fatalf("V1 (INV-2) VIOLATED: watchdog admitted and invoked driver.Exec (%d calls) after Destroy committed 'destroying'", calls)
	}
}

// V2 (INV-3, Severity: High): Sequential Reap with no per-call Docker deadline.
// One hung sandbox destroy starves another expired sandbox past both 5s record and 60s runtime deadlines.
func TestAudit_V2_INV3_HungDestroyStarvesOtherExpiredSandboxes(t *testing.T) {
	s, driver, owner, _, clock := auditFixture(t)
	ctx := context.Background()
	ttl := int64(60)
	s1, err := s.Create(ctx, owner, CreateRequest{Template: "base", TTLSeconds: &ttl})
	if err != nil {
		t.Fatal(err)
	}
	s2, err := s.Create(ctx, owner, CreateRequest{Template: "base", TTLSeconds: &ttl})
	if err != nil {
		t.Fatal(err)
	}
	// ListActiveSandboxes orders by ID ASC; hang whichever sorts first so it blocks the second.
	first, second := s1, s2
	if s2.ID < s1.ID {
		first, second = s2, s1
	}

	hangGate := make(chan struct{})
	hangHit := make(chan struct{}, 1)
	driver.setDestroyFault(first.ContainerID.String, faultHang, hangGate, hangHit)

	// Advance clock past TTL + 65s (exceeding both 5s record deadline and 60s runtime deadline).
	clock.Advance(125 * time.Second)

	reapCtx, cancelReap := context.WithCancel(ctx)
	reapDone := make(chan error, 1)
	go func() { reapDone <- s.Reap(reapCtx) }()

	// Wait deterministically until Reap is blocked inside the hung Destroy of `first`.
	<-hangHit

	// Check `second` while `first` is hung: INV-3 requires `second` to be recorded 'destroying' within 5s
	// and destroyed within 60s regardless of `first` hanging.
	gotSecond, err := s.Get(ctx, owner, second.ID)
	if err != nil {
		t.Fatal(err)
	}

	cancelReap()
	close(hangGate)
	<-reapDone

	if gotSecond.State == string(Running) {
		t.Fatalf("V2 (INV-3) VIOLATED: expired sandbox %s is still %q (destroy never recorded, runtime still alive) because %s hung in sequential Reap", second.ID, gotSecond.State, first.ID)
	}
}

// V3a (INV-3, Severity: Medium): Activity recorded between Reap's ListActiveSandboxes read
// and Destroy's commit is ignored; active sandbox is falsely destroyed as "idle".
func TestAudit_V3a_INV3_FalseIdleDestroyOnConcurrentActivity(t *testing.T) {
	s, driver, owner, _, clock := auditFixture(t)
	ctx := context.Background()
	ttlShort := int64(30)
	ttlLong := int64(600)
	idle := int64(30)
	s1, err := s.Create(ctx, owner, CreateRequest{Template: "base", TTLSeconds: &ttlShort})
	if err != nil {
		t.Fatal(err)
	}
	s2, err := s.Create(ctx, owner, CreateRequest{Template: "base", TTLSeconds: &ttlLong, IdleTimeoutSeconds: &idle})
	if err != nil {
		t.Fatal(err)
	}
	// Ensure s1 sorts before s2 in ListActiveSandboxes; if not, swap their roles by setting both idle/TTL.
	if s2.ID < s1.ID {
		// Create a third sandbox until we have one with ID > s1.ID.
		for range 16 {
			cand, err := s.Create(ctx, owner, CreateRequest{Template: "base", TTLSeconds: &ttlLong, IdleTimeoutSeconds: &idle})
			if err != nil {
				t.Fatal(err)
			}
			if cand.ID > s1.ID {
				s2 = cand
				break
			}
		}
		if s2.ID <= s1.ID {
			t.Fatal("could not generate sandbox with ID > s1.ID")
		}
	}

	// Advance clock to t0 + 35s: s1 is TTL-expired, s2 is idle-expired at ListActiveSandboxes read time.
	clock.Advance(35 * time.Second)

	// When Reap destroys s1, record fresh activity on s2 BEFORE Reap reaches s2's Destroy!
	activityRecorded := false
	driver.onDestroyPre = func(dctx context.Context, id string) {
		if id == s1.ContainerID.String && !activityRecorded {
			activityRecorded = true
			if _, err := s.Activity(dctx, owner, s2.ID); err != nil {
				t.Errorf("Activity on s2 failed: %v", err)
			}
		}
	}

	if err := s.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	if !activityRecorded {
		t.Fatal("test setup error: Activity hook never fired")
	}

	gotS2, err := s.Get(ctx, owner, s2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if gotS2.State != string(Running) {
		t.Fatalf("V3a (INV-3) VIOLATED: sandbox %s had activity recorded at %v before destroy committed, yet was destroyed with state=%q reason=%q", s2.ID, clock.Now(), gotS2.State, gotS2.EndReason.String)
	}
}

// V3b (INV-3, Severity: Medium): A running user command counts as activity (owner decision),
// yet Reap destroys the sandbox as "idle" while the user command is still running.
func TestAudit_V3b_INV3_IdleDestroyDuringRunningUserExec(t *testing.T) {
	s, driver, owner, _, clock := auditFixture(t)
	ctx := context.Background()
	ttl := int64(600)
	idle := int64(30)
	row, err := s.Create(ctx, owner, CreateRequest{Template: "base", TTLSeconds: &ttl, IdleTimeoutSeconds: &idle})
	if err != nil {
		t.Fatal(err)
	}

	execGate := make(chan struct{})
	execStarted := make(chan struct{}, 1)
	if err := driver.QueueExec(fake.Script{ExitGate: execGate}); err != nil {
		t.Fatal(err)
	}
	driver.onExecPre = func(context.Context, string, runtime.ExecRequest) {
		select {
		case execStarted <- struct{}{}:
		default:
		}
	}

	cmd := []string{"sleep", "60"}
	execDone := make(chan error, 1)
	go func() {
		_, err := s.Exec(ctx, owner, row.ID, ExecRequest{Cmd: &cmd})
		execDone <- err
	}()
	<-execStarted

	// Advance clock past idle timeout (35s > 30s) while still well under TTL (600s) and exec timeout (120s).
	clock.Advance(35 * time.Second)
	_ = s.Reap(ctx)

	close(execGate)
	<-execDone

	got, err := s.Get(ctx, owner, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != string(Running) {
		t.Fatalf("V3b (INV-3) VIOLATED: sandbox %s was destroyed (state=%q reason=%q) while a user exec was actively running", row.ID, got.State, got.EndReason.String)
	}
}

// V4a (INV-4, Severity: High): Docker create did the work but the reply was lost;
// DB row is marked failed, and with no running orphan sweep the container leaks past 5 minutes.
func TestAudit_V4a_INV4_ReplyLostCreateLeaksPast5Minutes(t *testing.T) {
	s, driver, owner, _, clock := auditFixture(t)
	ctx := context.Background()
	driver.setCreateFault("*", faultReplyLost, nil, nil)

	if _, err := s.Create(ctx, owner, CreateRequest{Template: "base"}); err == nil {
		t.Fatal("expected create error on reply lost")
	}

	// Advance clock past INV-4's 5-minute orphan deadline and run periodic maintenance (Reap + Watch).
	clock.Advance(6 * time.Minute)
	_ = s.Reap(ctx)
	_ = s.Watch(ctx)

	instances, err := driver.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(instances) != 0 {
		t.Fatalf("V4a (INV-4) VIOLATED: %d unowned container(s) still leaked after 6 minutes (> 5m deadline): %+v", len(instances), instances)
	}
}

// V4b (INV-4, Severity: High): No 2-minute create deadline in orchestrator.Create.
// A hung driver.Create holds ownership indefinitely without timing out or cancelling.
func TestAudit_V4b_INV4_NoTwoMinuteCreateDeadline(t *testing.T) {
	s, driver, owner, _, clock := auditFixture(t)
	ctx := context.Background()
	hangGate := make(chan struct{})
	hangHit := make(chan struct{}, 1)
	driver.setCreateFault("*", faultHang, hangGate, hangHit)

	createDone := make(chan error, 1)
	go func() {
		_, err := s.Create(ctx, owner, CreateRequest{Template: "base"})
		createDone <- err
	}()
	<-hangHit

	// Advance clock past INV-4's 2-minute create deadline and fire any scheduled timers.
	clock.Advance(3 * time.Minute)
	clock.mu.Lock()
	for _, tm := range clock.timers {
		select {
		case tm.ch <- clock.at:
		default:
		}
	}
	timerCount := len(clock.timers)
	clock.mu.Unlock()

	select {
	case err := <-createDone:
		if err == nil {
			t.Fatal("hung create unexpectedly succeeded")
		}
	default:
		// Create is still blocked with zero timers scheduled!
		close(hangGate)
		<-createDone
		t.Fatalf("V4b (INV-4) VIOLATED: Create scheduled %d deadline timers and remained hung past 2-minute create deadline", timerCount)
	}
}
