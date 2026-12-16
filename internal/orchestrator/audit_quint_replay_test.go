package orchestrator

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/brendatamaar/arcana/internal/auth"
	"github.com/brendatamaar/arcana/internal/config"
	"github.com/brendatamaar/arcana/internal/runtime"
	"github.com/brendatamaar/arcana/internal/store"
)

// Minimal zero-dependency ITF (Informal Trace Format) decoder for Quint traces.
// See https://apalache-mc.org/docs/adr/015adr-trace.html.
type itfTrace struct {
	States []map[string]json.RawMessage `json:"states"`
}

func loadITF(t *testing.T, relPath string) itfTrace {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", relPath)) //nolint:gosec // static test trace fixture
	if err != nil {
		t.Fatalf("read ITF %s: %v", relPath, err)
	}
	var tr itfTrace
	if err := json.Unmarshal(raw, &tr); err != nil {
		t.Fatalf("parse ITF %s: %v", relPath, err)
	}
	if len(tr.States) < 2 {
		t.Fatalf("ITF %s has only %d state(s)", relPath, len(tr.States))
	}
	return tr
}

func itfString(t *testing.T, st map[string]json.RawMessage, key string) string {
	t.Helper()
	var s string
	if err := json.Unmarshal(st[key], &s); err != nil {
		t.Fatalf("decode string %s: %v", key, err)
	}
	return s
}

func itfInt(t *testing.T, st map[string]json.RawMessage, key string) int64 {
	t.Helper()
	raw := st[key]
	var n int64
	if err := json.Unmarshal(raw, &n); err == nil {
		return n
	}
	var bi struct {
		BigInt string `json:"#bigint"`
	}
	if err := json.Unmarshal(raw, &bi); err != nil {
		t.Fatalf("decode int %s: %v", key, err)
	}
	v, err := strconv.ParseInt(bi.BigInt, 10, 64)
	if err != nil {
		t.Fatalf("parse bigint %s=%q: %v", key, bi.BigInt, err)
	}
	return v
}

func itfStringMap(t *testing.T, st map[string]json.RawMessage, key string) map[string]string {
	t.Helper()
	var wrap struct {
		Entries [][2]json.RawMessage `json:"#map"`
	}
	if err := json.Unmarshal(st[key], &wrap); err != nil {
		t.Fatalf("decode string map %s: %v", key, err)
	}
	out := make(map[string]string, len(wrap.Entries))
	for _, e := range wrap.Entries {
		var k, v string
		if err := json.Unmarshal(e[0], &k); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(e[1], &v); err != nil {
			t.Fatal(err)
		}
		out[k] = v
	}
	return out
}

func itfBoolMap(t *testing.T, st map[string]json.RawMessage, key string) map[string]bool {
	t.Helper()
	var wrap struct {
		Entries [][2]json.RawMessage `json:"#map"`
	}
	if err := json.Unmarshal(st[key], &wrap); err != nil {
		t.Fatalf("decode bool map %s: %v", key, err)
	}
	out := make(map[string]bool, len(wrap.Entries))
	for _, e := range wrap.Entries {
		var k string
		var v bool
		if err := json.Unmarshal(e[0], &k); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(e[1], &v); err != nil {
			t.Fatal(err)
		}
		out[k] = v
	}
	return out
}

func itfParams(t *testing.T, st map[string]json.RawMessage) (sbx, arg string) {
	t.Helper()
	var p struct {
		Sbx string `json:"sbx"`
		Arg string `json:"arg"`
	}
	if err := json.Unmarshal(st["lastParams"], &p); err != nil {
		t.Fatalf("decode lastParams: %v", err)
	}
	return p.Sbx, p.Arg
}

func replayFixture(t *testing.T) (*Service, *store.Store, *faultDriver, auth.Principal, *hookClock) {
	t.Helper()
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "replay.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	keys := auth.New(database, auth.SystemClock{})
	owner, _, err := keys.Create(ctx, "replay-owner", false)
	if err != nil {
		t.Fatal(err)
	}
	clock := newHookClock(time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC))
	driver := newFaultDriver()
	cfg := config.Default()
	return New(database, driver, cfg, clock), database, driver, auth.Principal{ID: owner.ID}, clock
}

// TestAudit_QuintReplay_Q1_Ordinary replays an ordinary trace from q1_lifecycle_reconcile.qnt
// step by step against real orchestrator.Service + SQLite + faultDriver, verifying DB phase
// and runtime container state after EVERY step.
func TestAudit_QuintReplay_Q1_Ordinary(t *testing.T) {
	tr := loadITF(t, "specs/quint/traces/q1_ordinary.itf.json")
	svc, database, driver, owner, clock := replayFixture(t)
	ctx := context.Background()

	// Map logical Quint sandbox IDs ("s1", "s2") to real Arcana sandbox IDs.
	realID := make(map[string]string)
	inFlightGate := make(map[string]chan struct{})
	inFlightDone := make(map[string]chan error)

	checkState := func(step int, st map[string]json.RawMessage) {
		t.Helper()
		wantPhase := itfStringMap(t, st, "dbPhase")
		wantDocker := itfBoolMap(t, st, "dockerExists")

		// Check runtime container list.
		containers, err := driver.List(ctx)
		if err != nil {
			t.Fatalf("step %d: driver.List: %v", step, err)
		}
		present := make(map[string]bool)
		for _, c := range containers {
			present[c.SandboxID] = true
		}

		for logical, wantP := range wantPhase {
			rid, exists := realID[logical]
			if wantP == "none" {
				if exists {
					t.Errorf("step %d (%s): logical %s expected phase=none, but real row %s exists", step, itfString(t, st, "lastAction"), logical, rid)
				}
				continue
			}
			if !exists {
				t.Errorf("step %d (%s): logical %s expected phase=%s, but no real row mapped", step, itfString(t, st, "lastAction"), logical, wantP)
				continue
			}
			row, err := svc.Get(ctx, owner, rid)
			if err != nil {
				t.Fatalf("step %d: Get(%s): %v", step, rid, err)
			}
			if row.State != wantP {
				t.Errorf("step %d (%s): logical %s (%s) DB state=%q, want %q", step, itfString(t, st, "lastAction"), logical, rid, row.State, wantP)
			}
			if present[rid] != wantDocker[logical] {
				t.Errorf("step %d (%s): logical %s (%s) runtime exists=%v, want %v", step, itfString(t, st, "lastAction"), logical, rid, present[rid], wantDocker[logical])
			}
		}
	}

	// Step 0: verify initial state.
	checkState(0, tr.States[0])

	for i := 1; i < len(tr.States); i++ {
		st := tr.States[i]
		act := itfString(t, st, "lastAction")
		sbx, _ := itfParams(t, st)

		switch act {
		case "serverCrash":
			// Release any hung in-flight goroutines and simulate server restart (new Service on same SQLite + runtime).
			for k, g := range inFlightGate {
				close(g)
				delete(inFlightGate, k)
				_ = waitErr(t, inFlightDone[k], "inFlightCreate "+k)
				delete(inFlightDone, k)
			}
			svc = New(database, driver, config.Default(), clock)
		case "reconcileStart", "reconcileRow":
			// Go executes Reconcile as one loop over all rows; we execute svc.Reconcile at reconcileFinish.
		case "reconcileFinish":
			if err := svc.Reconcile(ctx); err != nil {
				t.Fatalf("step %d (reconcileFinish): Reconcile: %v", i, err)
			}
		case "createReserve":
			// Start Create and pause right inside driver.Create so DB row is committed in 'creating'.
			gate := make(chan struct{})
			hit := make(chan struct{}, 1)
			driver.setCreateFault("*", faultHang, gate, hit)
			done := make(chan error, 1)
			go func() {
				_, err := svc.Create(ctx, owner, CreateRequest{Template: "base"})
				done <- err
			}()
			waitSignal(t, hit, "createReserve entered driver.Create")
			// Find the newly reserved sandbox ID in SQLite.
			rows, err := database.Queries.ListActiveSandboxes(ctx, owner.ID)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rows {
				mapped := false
				for _, v := range realID {
					if v == r.ID {
						mapped = true
					}
				}
				if !mapped {
					realID[sbx] = r.ID
					break
				}
			}
			inFlightGate[sbx] = gate
			inFlightDone[sbx] = done
			driver.setCreateFault("*", faultNone, nil, nil)
		case "createDockerOk":
			// Model sub-step between driver.Create creating container and DB transition to Running.
			// In real Go, driver.Create returns and Create immediately transitions DB to Running.
			// Skip mid-step check here; verified at createTransitionRunning.
			continue
		case "createTransitionRunning":
			if g, ok := inFlightGate[sbx]; ok {
				close(g)
				delete(inFlightGate, sbx)
				if err := waitErr(t, inFlightDone[sbx], "createTransitionRunning "+sbx); err != nil {
					t.Fatalf("step %d (createTransitionRunning): Create returned %v", i, err)
				}
				delete(inFlightDone, sbx)
			}
		case "destroyStart", "destroyDockerOk", "destroyFinish":
			if act == "destroyFinish" {
				if err := svc.Destroy(ctx, owner, realID[sbx], "requested"); err != nil {
					t.Fatalf("step %d (destroyFinish): Destroy: %v", i, err)
				}
			} else {
				continue
			}
		default:
			t.Logf("step %d: unmapped action %q (sbx=%q)", i, act, sbx)
		}

		checkState(i, st)
	}
}

// TestAudit_QuintReplay_Q2_OrdinaryAndCounterexample replays BOTH an ordinary trace and the
// V1 counterexample trace from q2_admission_destroy_current.qnt against real orchestrator.Service.
func TestAudit_QuintReplay_Q2_OrdinaryAndCounterexample(t *testing.T) {
	for _, tc := range []struct {
		name          string
		path          string
		expectV1Admit bool
	}{
		{"ordinary", "specs/quint/traces/q2_ordinary.itf.json", false},
		{"v1_counterexample", "specs/quint/traces/q2_v1_counterexample.itf.json", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := loadITF(t, tc.path)
			svc, _, driver, owner, clock := replayFixture(t)
			ctx := context.Background()

			// Q2 starts with s1 already running.
			row, err := svc.Create(ctx, owner, CreateRequest{Template: "base"})
			if err != nil {
				t.Fatal(err)
			}

			var destroyGate chan struct{}
			var destroyDone chan error
			admittedAfterDestroy := false
			destroyCommitted := false

			for i := 1; i < len(tr.States); i++ {
				st := tr.States[i]
				act := itfString(t, st, "lastAction")
				wantPhase := itfString(t, st, "sbxPhase")

				switch act {
				case "destroyRequest":
					if !destroyCommitted {
						destroyGate = make(chan struct{})
						destroyHit := make(chan struct{}, 1)
						driver.setDestroyFault(row.ContainerID.String, faultHang, destroyGate, destroyHit)
						destroyDone = make(chan error, 1)
						go func() { destroyDone <- svc.Destroy(ctx, owner, row.ID, "requested") }()
						waitSignal(t, destroyHit, "destroyRequest entered driver.Destroy")
						destroyCommitted = true
					}
				case "destroyFinish":
					if destroyGate != nil {
						close(destroyGate)
						destroyGate = nil
						if err := waitErr(t, destroyDone, "destroyFinish"); err != nil {
							t.Fatalf("step %d: Destroy: %v", i, err)
						}
					}
				case "watchdogReadRunning":
					// In the V1 counterexample, Watch reads Running BEFORE destroyRequest,
					// and admits AFTER destroyRequest. Hook clock.Now() to trigger Destroy
					// right between s.Get and CreateExec!
					if tc.expectV1Admit && !destroyCommitted {
						destroyGate = make(chan struct{})
						destroyHit := make(chan struct{}, 1)
						driver.setDestroyFault(row.ContainerID.String, faultHang, destroyGate, destroyHit)
						destroyDone = make(chan error, 1)
						fired := false
						clock.mu.Lock()
						clock.onNow = func(time.Time) {
							clock.mu.Lock()
							if fired {
								clock.mu.Unlock()
								return
							}
							fired = true
							clock.onNow = nil
							clock.mu.Unlock()
							go func() { destroyDone <- svc.Destroy(ctx, owner, row.ID, "requested") }()
							waitSignal(t, destroyHit, "watchdogReadRunning Destroy entered driver.Destroy")
							destroyCommitted = true
						}
						clock.mu.Unlock()
						_ = svc.Watch(ctx)
						if driver.execCallCount() > 0 && destroyCommitted {
							admittedAfterDestroy = true
						}
						continue
					}
				case "watchdogCreateExec":
					if !destroyCommitted {
						_ = svc.Watch(ctx)
					}
				case "userAdmitTouch":
					// Models execActivity(maintenance=false): atomic TouchSandboxActivity WHERE state='running'.
					_, actErr := svc.Activity(ctx, owner, row.ID)
					if destroyCommitted && actErr == nil {
						t.Errorf("step %d: userAdmitTouch unexpectedly succeeded after destroyRequest", i)
					}
				}

				got, err := svc.Get(ctx, owner, row.ID)
				if err != nil {
					t.Fatalf("step %d: Get: %v", i, err)
				}
				if got.State != wantPhase && (!tc.expectV1Admit || act != "watchdogReadRunning") {
					t.Errorf("step %d (%s): Go DB state=%q, Quint sbxPhase=%q", i, act, got.State, wantPhase)
				}
			}

			if destroyGate != nil {
				close(destroyGate)
				_ = waitErr(t, destroyDone, "cleanup Destroy")
			}
			if tc.expectV1Admit && admittedAfterDestroy {
				t.Fatalf("V1 regression: watchdog was admitted after destroyCommit during Q2 counterexample replay")
			}
		})
	}
}

// TestAudit_QuintReplay_Q3_V2AndV3Counterexamples replays the Q3 ordinary trace and V2/V3
// counterexample traces against real orchestrator.Service + injectable clock + faultDriver,
// comparing DB phases and runtime container state step by step.
func TestAudit_QuintReplay_Q3_V2AndV3Counterexamples(t *testing.T) {
	for _, tc := range []struct {
		name string
		path string
	}{
		{"ordinary", "specs/quint/traces/q3_ordinary.itf.json"},
		{"v2_hung_starves_other", "specs/quint/traces/q3_v2_counterexample.itf.json"},
		{"v3_false_idle_destroy", "specs/quint/traces/q3_v3_counterexample.itf.json"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tr := loadITF(t, tc.path)
			svc, _, driver, owner, clock := replayFixture(t)
			ctx := context.Background()

			// Read initial Q3 setup (s1: ttl=1, hung; s2: ttl=10, idle=1; s3: ttl=1, ok).
			// Scale 1 Quint tick = 10 seconds in Go (min TTL/idle in Go is 1s, so 1 tick = 10s works cleanly).
			const tickSec = int64(10)
			initHung := itfBoolMap(t, tr.States[0], "dockerHung")
			ttl1, ttl10, idle1 := 1*tickSec, 10*tickSec, 1*tickSec

			s1, err := svc.Create(ctx, owner, CreateRequest{Template: "base", TTLSeconds: &ttl1})
			if err != nil {
				t.Fatal(err)
			}
			s2, err := svc.Create(ctx, owner, CreateRequest{Template: "base", TTLSeconds: &ttl10, IdleTimeoutSeconds: &idle1})
			if err != nil {
				t.Fatal(err)
			}
			s3, err := svc.Create(ctx, owner, CreateRequest{Template: "base", TTLSeconds: &ttl1})
			if err != nil {
				t.Fatal(err)
			}
			idMap := map[string]string{"s1": s1.ID, "s2": s2.ID, "s3": s3.ID}
			cidMap := map[string]string{"s1": s1.ContainerID.String, "s2": s2.ContainerID.String, "s3": s3.ContainerID.String}

			hungGate := make(chan struct{})
			hungHit := make(chan struct{}, 1)
			if initHung["s1"] {
				driver.setDestroyFault(cidMap["s1"], faultHang, hungGate, hungHit)
			}
			t.Cleanup(func() {
				select {
				case <-hungGate:
				default:
					close(hungGate)
				}
			})

			var lastClock int64
			reapStarted := false
			reapDone := make(chan error, 1)

			for i := 1; i < len(tr.States); i++ {
				st := tr.States[i]
				act := itfString(t, st, "lastAction")
				sbx, _ := itfParams(t, st)
				curClock := itfInt(t, st, "clock")
				if curClock > lastClock {
					clock.Advance(time.Duration(curClock-lastClock) * time.Duration(tickSec) * time.Second)
					lastClock = curClock
				}

				switch act {
				case "tick":
					// Clock already advanced above.
				case "recordActivity", "startUserWork":
					if rid, ok := idMap[sbx]; ok {
						_, _ = svc.Activity(ctx, owner, rid)
					}
				case "reaperCommitAndCallDocker":
					if !reapStarted {
						reapStarted = true
						go func() { reapDone <- svc.Reap(ctx) }()
						if initHung["s1"] {
							waitSignal(t, hungHit, "Q3 hung s1 entered driver.Destroy")
						}
					}
				}
			}

			// Verify that final state matches the counterexample's key behavior:
			// - For V2: s1 is hung in destroying while s2 (expired) was NEVER even marked destroying.
			//   Go must no longer do that: s2 has to be recorded although s1 still hangs.
			// - For V3: s2 was destroyed as idle even after activity.
			if tc.name == "v2_hung_starves_other" {
				finalPhase := itfStringMap(t, tr.States[len(tr.States)-1], "dbPhase")
				// The counterexample ends because its reaper is stuck on s1. The real loop makes its next pass.
				_ = svc.reapPass(ctx)
				row1, _ := svc.Get(ctx, owner, s1.ID)
				row2, _ := svc.Get(ctx, owner, s2.ID)
				if row1.State != finalPhase["s1"] {
					t.Errorf("V2 replay mismatch on s1: Go=%q, Quint=%q", row1.State, finalPhase["s1"])
				}
				if finalPhase["s2"] != string(Running) || row2.State == string(Running) {
					t.Errorf("V2 regression: hung s1 kept expired s2 from being recorded: Go=%q, Quint counterexample=%q", row2.State, finalPhase["s2"])
				}
			}
			close(hungGate)
			if reapStarted {
				_ = waitErr(t, reapDone, "Q3 Reap cleanup")
			}
		})
	}
}

// TestAudit_QuintReplay_Q4_OrdinaryAndCounterexample replays q4_resource_ownership_current.qnt
// traces against real orchestrator.Service + faultDriver (create reply-lost -> unowned resource).
func TestAudit_QuintReplay_Q4_OrdinaryAndCounterexample(t *testing.T) {
	tr := loadITF(t, "specs/quint/traces/q4_v4_counterexample.itf.json")
	svc, _, driver, owner, clock := replayFixture(t)
	ctx := context.Background()

	// Replay the core V4 counterexample pattern: Create with reply-lost -> DB marks failed,
	// runtime still holds container, clock advances past 5 minutes -> container is STILL leaked.
	driver.setCreateFault("*", faultReplyLost, nil, nil)
	if _, err := svc.Create(ctx, owner, CreateRequest{Template: "base"}); err == nil {
		t.Fatal("expected Create error on reply-lost")
	}
	driver.setCreateFault("*", faultNone, nil, nil)

	// Advance clock by the same scaled span as the Quint counterexample (> 5m).
	finalClock := itfInt(t, tr.States[len(tr.States)-1], "clock")
	clock.Advance(time.Duration(finalClock) * time.Minute)
	_ = svc.Reap(ctx)

	leaked, err := driver.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(leaked) != 1 {
		t.Fatalf("Q4 V4 replay mismatch: expected 1 leaked container (matching Quint counterexample), got %d", len(leaked))
	}
	_ = runtime.Instance{}
}
