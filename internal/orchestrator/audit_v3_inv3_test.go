package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/brendatamaar/arcana/internal/audit"
	"github.com/brendatamaar/arcana/internal/auth"
	"github.com/brendatamaar/arcana/internal/events"
	"github.com/brendatamaar/arcana/internal/helper/protocol"
	"github.com/brendatamaar/arcana/internal/runtime"
	"github.com/brendatamaar/arcana/internal/runtime/fake"
	"github.com/brendatamaar/arcana/internal/store/db"
)

// V3a (INV-3, Severity: Medium): Activity recorded between Reap's idle decision (ListActiveSandboxes
// read + expiryReason) and Destroy's commit is ignored; active sandbox is falsely destroyed as "idle".
// Uses a single sandbox and clock.onNow — zero reliance on sequential reaping.
func TestAudit_V3a_INV3_FalseIdleDestroyOnConcurrentActivity(t *testing.T) {
	s, _, owner, _, clock := auditFixture(t)
	ctx := context.Background()
	ttl := int64(600)
	idle := int64(30)
	sbx, err := s.Create(ctx, owner, CreateRequest{Template: "base", TTLSeconds: &ttl, IdleTimeoutSeconds: &idle})
	if err != nil {
		t.Fatal(err)
	}

	// Advance clock to t0 + 35s: ListActiveSandboxes reads last_activity_at=t0 (appears idle).
	clock.Advance(35 * time.Second)

	// Hook Reap's s.clock.Now() call (between ListActiveSandboxes read and Destroy commit)
	// to record fresh user activity on the SAME sandbox right before Destroy commits.
	activityRecorded := false
	clock.mu.Lock()
	clock.onNow = func(time.Time) {
		clock.mu.Lock()
		if activityRecorded {
			clock.mu.Unlock()
			return
		}
		activityRecorded = true
		clock.onNow = nil
		clock.mu.Unlock()
		if _, err := s.Activity(ctx, owner, sbx.ID); err != nil {
			t.Errorf("Activity on %s failed: %v", sbx.ID, err)
		}
	}
	clock.mu.Unlock()

	if err := s.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	if !activityRecorded {
		t.Fatal("test setup error: Reap clock.Now hook for concurrent Activity did not fire")
	}

	got, err := s.Get(ctx, owner, sbx.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != string(Running) {
		t.Fatalf("V3a (INV-3) VIOLATED: sandbox %s had activity recorded at %v between idle decision and commit, yet was destroyed with state=%q reason=%q", sbx.ID, clock.Now(), got.State, got.EndReason.String)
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
	driver.onExecPre = func(_ context.Context, _ string, req runtime.ExecRequest) {
		// Confirm the command's completion, or INV-5 destroys the sandbox for an unrelated reason.
		if req.Cmd[1] == "status" {
			data, err := json.Marshal(protocol.Status{ID: req.Cmd[3], CleanupComplete: true})
			if err != nil {
				t.Error(err)
			}
			if err = driver.QueueExec(fake.Script{Stdout: data}); err != nil {
				t.Error(err)
			}
			return
		}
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
	waitSignal(t, execStarted, "user Exec entered driver.Exec")

	// Advance clock past idle timeout (35s > 30s) while still well under TTL (600s) and exec timeout (120s).
	clock.Advance(35 * time.Second)
	_ = s.Reap(ctx)

	close(execGate)
	_ = waitErr(t, execDone, "user Exec completion")

	got, err := s.Get(ctx, owner, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != string(Running) {
		t.Fatalf("V3b (INV-3) VIOLATED: sandbox %s was destroyed (state=%q reason=%q) while a user exec was actively running", row.ID, got.State, got.EndReason.String)
	}
}

func idleSandbox(t *testing.T, s *Service, owner auth.Principal, ttl, idle int64) db.Sandbox {
	t.Helper()
	row, err := s.Create(context.Background(), owner, CreateRequest{Template: "base", TTLSeconds: &ttl, IdleTimeoutSeconds: &idle})
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func unfinishedExec(t *testing.T, s *Service, sandboxID string, kind execKind) {
	t.Helper()
	if _, err := s.store.Queries.CreateExec(context.Background(), db.CreateExecParams{ID: "exe_" + string(kind), SandboxID: sandboxID, Command: "[]", StartedAt: s.clock.Now(), Kind: string(kind)}); err != nil {
		t.Fatal(err)
	}
}

// Running file and snapshot transfers, through the real service calls, hold off idle expiry, and the
// idle clock restarts when they end.
func TestReap_RunningTransfersHoldOffIdleExpiry(t *testing.T) {
	for name, transfer := range map[string]func(*Service, auth.Principal, string) error{
		"file": func(s *Service, p auth.Principal, id string) error {
			return s.WriteFile(context.Background(), p, id, "/workspace/a.txt", io.NopCloser(strings.NewReader("hello")))
		},
		"archive": func(s *Service, p auth.Principal, id string) error {
			return s.DownloadArchive(context.Background(), p, id, "/workspace", io.Discard)
		},
		"snapshot": func(s *Service, p auth.Principal, id string) error {
			_, err := s.CreateSnapshot(context.Background(), p, id)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, driver, owner, _, _, clock := snapshotFixture(t)
			ctx := context.Background()
			row := idleSandbox(t, s, owner, 600, 30)
			advance := func(d time.Duration) {
				clock.mu.Lock()
				clock.at = clock.at.Add(d)
				clock.mu.Unlock()
			}
			gate := make(chan struct{})
			driver.script = fake.Script{ExitGate: gate}
			done := make(chan error, 1)
			go func() { done <- transfer(s, owner, row.ID) }()
			select {
			case <-driver.started:
			case err := <-done:
				t.Fatalf("transfer ended early: %v", err)
			case <-time.After(5 * time.Second):
				t.Fatal("transfer did not start")
			}
			advance(35 * time.Second)
			if err := s.Reap(ctx); err != nil {
				t.Fatal(err)
			}
			if got, err := s.Get(ctx, owner, row.ID); err != nil || got.State != string(Running) {
				t.Fatalf("sandbox destroyed during a %s transfer: %s %v", name, got.State, err)
			}
			close(gate)
			if err := waitErr(t, done, "transfer"); err != nil {
				t.Fatal(err)
			}
			advance(29 * time.Second)
			if err := s.Reap(ctx); err != nil {
				t.Fatal(err)
			}
			if got, err := s.Get(ctx, owner, row.ID); err != nil || got.State != string(Running) {
				t.Fatalf("idle clock did not restart after the transfer: %s %v", got.State, err)
			}
			advance(time.Second)
			if err := s.Reap(ctx); err != nil {
				t.Fatal(err)
			}
			if got, err := s.Get(ctx, owner, row.ID); err != nil || got.State != string(Expired) || got.EndReason.String != "idle" {
				t.Fatalf("finished transfer still blocks idle expiry: %s %v", got.State, err)
			}
		})
	}
}

// Unfinished user and file work blocks idle expiry but never the TTL, even if its row is stuck for
// good. A watchdog scan blocks neither.
func TestReap_UnfinishedExecKinds(t *testing.T) {
	for _, tc := range []struct {
		kind       execKind
		idleExpiry bool
	}{{userExec, false}, {fileTransfer, false}, {watchdogExec, true}} {
		t.Run(string(tc.kind), func(t *testing.T) {
			s, _, owner, _, clock := auditFixture(t)
			ctx := context.Background()
			row := idleSandbox(t, s, owner, 60, 30)
			unfinishedExec(t, s, row.ID, tc.kind)
			clock.Advance(59 * time.Second)
			if err := s.Reap(ctx); err != nil {
				t.Fatal(err)
			}
			got, err := s.Get(ctx, owner, row.ID)
			if err != nil {
				t.Fatal(err)
			}
			if tc.idleExpiry {
				if got.State != string(Expired) || got.EndReason.String != "idle" {
					t.Fatalf("watchdog scan kept an idle sandbox alive: %s %q", got.State, got.EndReason.String)
				}
				return
			}
			if got.State != string(Running) {
				t.Fatalf("destroyed with unfinished %s work: %q", tc.kind, got.EndReason.String)
			}
			clock.Advance(time.Second)
			if err = s.Reap(ctx); err != nil {
				t.Fatal(err)
			}
			got, err = s.Get(ctx, owner, row.ID)
			if err != nil || got.State != string(Expired) || got.EndReason.String != "ttl" {
				t.Fatalf("stuck %s row extended the sandbox past its TTL: %s %q %v", tc.kind, got.State, got.EndReason.String, err)
			}
		})
	}
}

// A refused idle expiry leaves no trace: no error, transition, event or audit entry.
func TestReap_RefusedIdleExpiryIsQuiet(t *testing.T) {
	s, database, driver, owner, clock, aud := v1Fixture(t)
	ctx := context.Background()
	row := idleSandbox(t, s, owner, 600, 30)
	unfinishedExec(t, s, row.ID, userExec)
	driver.onDestroyPre = func(context.Context, string) { t.Error("runtime destroy called") }
	sub, err := s.events.Subscribe(events.ForPrincipal("admin", true), false, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer sub.Close()
	before, err := database.Queries.ListSandboxTransitions(ctx, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	clock.Advance(35 * time.Second)
	if err = s.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	after, err := database.Queries.ListSandboxTransitions(ctx, row.ID)
	if err != nil || len(after) != len(before) {
		t.Fatalf("refused expiry recorded a transition: %v %v", after, err)
	}
	if got := collect(sub); len(got) != 0 {
		t.Fatalf("refused expiry published %v", types(got))
	}
	page, err := aud.List(ctx, audit.Filter{Action: "sandbox.destroyed", SandboxID: row.ID, Limit: 10})
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("refused expiry was audited: %v %v", page.Items, err)
	}
	if got, err := s.Get(ctx, owner, row.ID); err != nil || got.State != string(Running) || got.EndReason.Valid {
		t.Fatal(got, err)
	}
}

// An exec row must not close before its activity is recorded: in between, the sandbox would have
// neither unfinished work nor recent activity. The trigger looks at the exact moment of closing.
func TestExec_RecordsActivityBeforeClosingItsRow(t *testing.T) {
	s, driver, owner, _, row, clock := execFixture(t)
	ctx := context.Background()
	if _, err := s.store.SQL.ExecContext(ctx, `CREATE TABLE closing(idle_at_close INTEGER);
CREATE TRIGGER exec_closing AFTER UPDATE OF ended_at ON execs BEGIN
 INSERT INTO closing SELECT last_activity_at <> NEW.ended_at FROM sandboxes WHERE id = NEW.sandbox_id;
END`); err != nil {
		t.Fatal(err)
	}
	gate := make(chan struct{})
	driver.script = fake.Script{ExitGate: gate}
	done := make(chan error, 1)
	go func() {
		_, err := s.Exec(ctx, owner, row.ID, argv("sleep", "60"))
		done <- err
	}()
	<-driver.started
	clock.mu.Lock()
	clock.at = clock.at.Add(35 * time.Second)
	clock.mu.Unlock()
	close(gate)
	if err := waitErr(t, done, "exec"); err != nil {
		t.Fatal(err)
	}
	var rows, stale int
	if err := s.store.SQL.QueryRowContext(ctx, "SELECT count(*), sum(idle_at_close) FROM closing").Scan(&rows, &stale); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || stale != 0 {
		t.Fatalf("exec row closed before its activity was recorded: rows=%d stale=%d", rows, stale)
	}
}

// The statement compares stored timestamps as text, so check it around fractions of a second.
func TestExpireIdle_BoundaryIsExact(t *testing.T) {
	for _, tc := range []struct {
		offset time.Duration
		want   bool
	}{{-time.Nanosecond, false}, {0, true}, {time.Nanosecond, true}, {100 * time.Millisecond, true}, {-100 * time.Millisecond, false}, {-time.Second, false}, {time.Hour, true}} {
		s, _, owner, _, clock := auditFixture(t)
		clock.Advance(120 * time.Millisecond)
		row := idleSandbox(t, s, owner, 86400, 30)
		_, err := s.expireIdle(context.Background(), row, row.LastActivityAt.Add(30*time.Second+tc.offset))
		if tc.want && err != nil || !tc.want && !errors.Is(err, ErrNotRunning) {
			t.Fatalf("offset %v: %v", tc.offset, err)
		}
	}
}

// The idle clock starts when the sandbox is running, not when its slow create began.
func TestCreate_SlowCreateDoesNotUseUpIdleTime(t *testing.T) {
	s, driver, owner, _, clock := auditFixture(t)
	ctx := context.Background()
	gate, hit := make(chan struct{}), make(chan struct{}, 1)
	driver.setCreateFault("*", faultHang, gate, hit)
	ttl, idle := int64(600), int64(30)
	type outcome struct {
		row db.Sandbox
		err error
	}
	created := make(chan outcome, 1)
	go func() {
		row, err := s.Create(ctx, owner, CreateRequest{Template: "base", TTLSeconds: &ttl, IdleTimeoutSeconds: &idle})
		created <- outcome{row, err}
	}()
	waitSignal(t, hit, "Create entered driver.Create")
	clock.Advance(35 * time.Second)
	close(gate)
	result := <-created
	if result.err != nil {
		t.Fatal(result.err)
	}
	for _, step := range []struct {
		advance time.Duration
		want    Phase
	}{{0, Running}, {29 * time.Second, Running}, {time.Second, Expired}} {
		clock.Advance(step.advance)
		if err := s.Reap(ctx); err != nil {
			t.Fatal(err)
		}
		if got, err := s.Get(ctx, owner, result.row.ID); err != nil || got.State != string(step.want) {
			t.Fatalf("after %v: %s, want %s (%v)", step.advance, got.State, step.want, err)
		}
	}
}

// A restore hashes its archive before the transfer has an exec row. That time is part of the
// transfer, but it still ends at the TTL.
func TestReap_RestoreBeforeItsTransferIsNotIdle(t *testing.T) {
	s, _, owner, _, clock := auditFixture(t)
	ctx := context.Background()
	ttl, idle := int64(120), int64(30)
	restoring := func() db.Sandbox {
		// create returns at the point where restore starts hashing.
		row, err := s.create(ctx, owner, CreateRequest{Template: "base", TTLSeconds: &ttl, IdleTimeoutSeconds: &idle, FromSnapshot: "snp_a"})
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	stuck, finished := restoring(), restoring()
	// A scan in between must not look like the transfer.
	unfinishedExec(t, s, stuck.ID, watchdogExec)
	clock.Advance(35 * time.Second)
	if err := s.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	for _, row := range []db.Sandbox{stuck, finished} {
		if got, err := s.Get(ctx, owner, row.ID); err != nil || got.State != string(Running) {
			t.Fatalf("destroyed while restoring: %s %q %v", got.State, got.EndReason.String, err)
		}
	}
	unfinishedExec(t, s, finished.ID, fileTransfer)
	if err := s.store.Queries.FailUnfinishedExecs(ctx, db.FailUnfinishedExecsParams{EndedAt: sql.NullTime{Time: clock.Now(), Valid: true}, SandboxID: finished.ID}); err != nil {
		t.Fatal(err)
	}
	if err := s.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get(ctx, owner, finished.ID); err != nil || got.EndReason.String != "idle" {
		t.Fatalf("restored sandbox never idles out: %s %q %v", got.State, got.EndReason.String, err)
	}
	clock.Advance(85 * time.Second)
	if err := s.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := s.Get(ctx, owner, stuck.ID); err != nil || got.EndReason.String != "ttl" {
		t.Fatalf("stuck restore outlived its TTL: %s %q %v", got.State, got.EndReason.String, err)
	}
}

// A restart in the middle of a restore removes the half-restored sandbox, so it can neither be used
// nor hold off idle expiry. A finished restore survives, also one recorded before migration 00006.
func TestReconcile_RemovesInterruptedRestore(t *testing.T) {
	for name, tc := range map[string]struct {
		recorded execKind
		result   sql.NullInt64
		want     Phase
	}{
		"not started":           {"", sql.NullInt64{}, Failed},
		"only a scan":           {watchdogExec, sql.NullInt64{Valid: true}, Failed},
		"finished":              {fileTransfer, sql.NullInt64{Valid: true}, Running},
		"finished before 00006": {userExec, sql.NullInt64{Valid: true}, Running},
		// The server was killed before it could destroy the sandbox of a restore that had failed.
		"failed":           {fileTransfer, sql.NullInt64{Int64: 1, Valid: true}, Failed},
		"without a result": {fileTransfer, sql.NullInt64{}, Failed},
	} {
		t.Run(name, func(t *testing.T) {
			s, driver, owner, _, clock := auditFixture(t)
			ctx := context.Background()
			row, err := s.create(ctx, owner, CreateRequest{Template: "base", FromSnapshot: "snp_a"})
			if err != nil {
				t.Fatal(err)
			}
			if tc.recorded != "" {
				unfinishedExec(t, s, row.ID, tc.recorded)
				if _, err = s.store.Queries.FinishExec(ctx, db.FinishExecParams{ID: "exe_" + string(tc.recorded), EndedAt: sql.NullTime{Time: clock.Now(), Valid: true}, ExitCode: tc.result}); err != nil {
					t.Fatal(err)
				}
			}
			if err = s.Reconcile(ctx); err != nil {
				t.Fatal(err)
			}
			got, err := s.Get(ctx, owner, row.ID)
			if err != nil || got.State != string(tc.want) {
				t.Fatalf("state %s, want %s (%v)", got.State, tc.want, err)
			}
			instances, err := driver.List(ctx)
			if err != nil || (len(instances) == 1) != (tc.want == Running) {
				t.Fatalf("instances %v %v", instances, err)
			}
		})
	}
}
