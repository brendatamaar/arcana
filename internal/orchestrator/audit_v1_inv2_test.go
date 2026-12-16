package orchestrator

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/brendatamaar/arcana/internal/audit"
	"github.com/brendatamaar/arcana/internal/auth"
	"github.com/brendatamaar/arcana/internal/config"
	"github.com/brendatamaar/arcana/internal/events"
	"github.com/brendatamaar/arcana/internal/runtime"
	"github.com/brendatamaar/arcana/internal/store"
	"github.com/brendatamaar/arcana/internal/store/db"
)

func v1Fixture(t *testing.T) (*Service, *store.Store, *faultDriver, auth.Principal, *hookClock, *audit.Writer) {
	t.Helper()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "v1.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	aud, err := audit.New(audit.SQLBackend{Store: database}, audit.SystemClock{}, 30, 32, nil)
	if err != nil {
		t.Fatal(err)
	}
	keys := auth.New(database, auth.SystemClock{}, aud)
	owner, _, err := keys.Create(ctx, "owner", false)
	if err != nil {
		t.Fatal(err)
	}
	clock := newHookClock(time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC))
	driver := newFaultDriver()
	cfg := config.Default()
	cfg.Workspace.Backend = "volume"
	bus := events.NewBus(clock, 64, 16)
	svc := New(database, driver, cfg, clock, aud).WithEvents(bus)
	return svc, database, driver, auth.Principal{ID: owner.ID}, clock, aud
}

// V1 (INV-2): Watchdog must NOT be admitted after Destroy commits 'destroying',
// must return nil quietly (no error, no exec row, no driver call, slot released),
// and must continue scanning other running sandboxes.
func TestAudit_V1_INV2_WatchdogAdmittedAfterDestroy(t *testing.T) {
	s, database, driver, owner, clock, _ := v1Fixture(t)
	ctx := context.Background()
	s1, err := s.Create(ctx, owner, CreateRequest{Template: "base"})
	if err != nil {
		t.Fatal(err)
	}
	s2, err := s.Create(ctx, owner, CreateRequest{Template: "base"})
	if err != nil {
		t.Fatal(err)
	}
	// ListActiveSandboxes orders by ID ASC; destroy whichever sorts first so Watch visits it first
	// and MUST still continue scanning the second running sandbox.
	first, second := s1, s2
	if s2.ID < s1.ID {
		first, second = s2, s1
	}

	destroyGate := make(chan struct{})
	destroyHit := make(chan struct{}, 1)
	driver.setDestroyFault(first.ContainerID.String, faultHang, destroyGate, destroyHit)

	// Track which container IDs driver.Exec is invoked on.
	execTargets := make(map[string]int)
	driver.onExecPre = func(_ context.Context, id string, _ runtime.ExecRequest) {
		execTargets[id]++
	}

	// Inside execActivity(maintenance=true), s.Get runs first, then s.clock.Now().
	// Trigger Destroy on that exact Now() call so 'destroying' is committed before CreateExec.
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
		go func() { destroyDone <- s.Destroy(ctx, owner, first.ID, "requested") }()
		waitSignal(t, destroyHit, "Destroy entered driver.Destroy")
	}
	clock.mu.Unlock()

	_ = s.Watch(ctx)

	close(destroyGate)
	_ = waitErr(t, destroyDone, "Destroy completion")

	if !triggered {
		t.Fatal("test setup error: Watchdog clock.Now hook did not fire")
	}
	if execTargets[first.ContainerID.String] > 0 {
		t.Fatalf("V1 (INV-2) VIOLATED: watchdog admitted and invoked driver.Exec (%d calls) on destroying sandbox %s", execTargets[first.ContainerID.String], first.ID)
	}
	if execTargets[second.ContainerID.String] == 0 {
		t.Fatalf("V1 (INV-2): Watch stopped scanning after skipping %s; never scanned healthy sandbox %s", first.ID, second.ID)
	}
	execs, err := database.Queries.ListExecs(ctx, db.ListExecsParams{SandboxID: first.ID, PageLimit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(execs) != 0 {
		t.Fatalf("V1 (INV-2) VIOLATED: refused watchdog left %d exec row(s) in DB for %s", len(execs), first.ID)
	}
	s.execMu.Lock()
	active := s.activeExecs[first.ID]
	s.execMu.Unlock()
	if active != 0 {
		t.Fatalf("refused watchdog leaked concurrency slot: activeExecs=%d", active)
	}
}

// V1 (INV-2): When Destroy commits between a user's activity update (TouchSandbox) and CreateExec,
// both a normal command (Exec) and a file transfer (WriteFile) MUST be refused with ErrNotRunning
// and leave nothing behind (no exec row, no audit exec.started event, no driver call, slot released).
func TestAudit_V1_INV2_DestroyBetweenActivityAndCreateExec(t *testing.T) {
	for _, kind := range []string{"command", "file_transfer"} {
		t.Run(kind, func(t *testing.T) {
			s, database, driver, owner, clock, aud := v1Fixture(t)
			ctx := context.Background()
			row, err := s.Create(ctx, owner, CreateRequest{Template: "base"})
			if err != nil {
				t.Fatal(err)
			}

			destroyGate := make(chan struct{})
			destroyHit := make(chan struct{}, 1)
			driver.setDestroyFault(row.ContainerID.String, faultHang, destroyGate, destroyHit)

			// In executePlan:
			//   1st clock.Now() is inside s.Activity (TouchSandbox).
			//   2nd clock.Now() is `started := s.clock.Now()` right BEFORE CreateExec!
			// Trigger Destroy on the 2nd clock.Now() so Destroy commits between Activity and CreateExec.
			nowCount := 0
			destroyDone := make(chan error, 1)
			clock.mu.Lock()
			clock.onNow = func(time.Time) {
				clock.mu.Lock()
				nowCount++
				n := nowCount
				if n == 2 {
					clock.onNow = nil
				}
				clock.mu.Unlock()
				if n == 2 {
					go func() { destroyDone <- s.Destroy(ctx, owner, row.ID, "requested") }()
					waitSignal(t, destroyHit, "Destroy entered driver.Destroy between Activity and CreateExec")
				}
			}
			clock.mu.Unlock()

			var opErr error
			if kind == "command" {
				cmd := []string{"echo", "hello"}
				_, opErr = s.Exec(ctx, owner, row.ID, ExecRequest{Cmd: &cmd})
			} else {
				opErr = s.WriteFile(ctx, owner, row.ID, "/workspace/a.txt", io.NopCloser(strings.NewReader("hello")))
			}

			close(destroyGate)
			_ = waitErr(t, destroyDone, "Destroy completion")

			if nowCount < 2 {
				t.Fatalf("test setup error: expected >= 2 clock.Now calls (Activity + started), got %d", nowCount)
			}
			if !errors.Is(opErr, ErrNotRunning) {
				t.Fatalf("V1 (INV-2) VIOLATED (%s): expected ErrNotRunning when Destroy committed before CreateExec, got %v", kind, opErr)
			}
			if calls := driver.execCallCount(); calls != 0 {
				t.Fatalf("V1 (INV-2) VIOLATED (%s): driver.Exec called %d time(s) after refusal", kind, calls)
			}
			execs, err := database.Queries.ListExecs(ctx, db.ListExecsParams{SandboxID: row.ID, PageLimit: 100})
			if err != nil {
				t.Fatal(err)
			}
			if len(execs) != 0 {
				t.Fatalf("V1 (INV-2) VIOLATED (%s): refused exec left %d row(s) in execs table", kind, len(execs))
			}
			s.execMu.Lock()
			active := s.activeExecs[row.ID]
			s.execMu.Unlock()
			if active != 0 {
				t.Fatalf("V1 (INV-2) VIOLATED (%s): concurrency slot leaked (activeExecs=%d)", kind, active)
			}
			page, err := aud.List(ctx, audit.Filter{Action: "exec.started", SandboxID: row.ID, Limit: 10})
			if err != nil {
				t.Fatal(err)
			}
			if len(page.Items) != 0 {
				t.Fatalf("V1 (INV-2) VIOLATED (%s): refused exec emitted %d exec.started audit event(s)", kind, len(page.Items))
			}
		})
	}
}
