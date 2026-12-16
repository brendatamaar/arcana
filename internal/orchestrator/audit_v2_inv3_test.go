package orchestrator

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/brendatamaar/arcana/internal/auth"
	"github.com/brendatamaar/arcana/internal/runtime"
	"github.com/brendatamaar/arcana/internal/runtime/fake"
	"github.com/brendatamaar/arcana/internal/store/db"
)

// eventually polls with a limit, for results of destroys that run in the background.
func eventually(t *testing.T, what string, check func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		if check() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("%s did not happen within 5s", what)
}

func waitState(t *testing.T, s *Service, id string, want Phase) {
	t.Helper()
	eventually(t, id+" reaching "+string(want), func() bool {
		row, err := s.Get(context.Background(), auth.Principal{Admin: true}, id)
		return err == nil && row.State == string(want)
	})
}

func inFlight(s *Service) int {
	s.destroys.mu.Lock()
	defer s.destroys.mu.Unlock()
	return len(s.destroys.attempts)
}

type healthChecker interface {
	Healthy() bool
}

// V2 (INV-3, Severity: High): Sequential Reap with no per-call Docker deadline.
// Several hung sandboxes at once must NOT block another expired sandbox from being recorded
// destroying (<= 5s) and removed from runtime (<= 60s), and the server must report unhealthy
// while retries are failing and healthy again after recovery.
func TestAudit_V2_INV3_HungDestroyStarvesOtherExpiredSandboxes(t *testing.T) {
	s, driver, owner, _, clock := auditFixture(t)
	ctx := context.Background()
	ttl := int64(60)

	// Create 4 sandboxes: 3 will hang on Destroy, 1 (the highest ID so sequential Reap hits it last) stays responsive.
	sandboxes := make([]string, 0, 4)
	cids := make(map[string]string, 4)
	for range 4 {
		row, err := s.Create(ctx, owner, CreateRequest{Template: "base", TTLSeconds: &ttl})
		if err != nil {
			t.Fatal(err)
		}
		sandboxes = append(sandboxes, row.ID)
		cids[row.ID] = row.ContainerID.String
	}
	// Pick the lexicographically largest ID as the responsive sandbox; the other 3 hang.
	responsiveIdx := 0
	for i := 1; i < len(sandboxes); i++ {
		if sandboxes[i] > sandboxes[responsiveIdx] {
			responsiveIdx = i
		}
	}
	responsiveID := sandboxes[responsiveIdx]
	hungIDs := make([]string, 0, 3)
	hangGates := make([]chan struct{}, 0, 3)
	anyHangHit := make(chan struct{}, 3)
	for i, id := range sandboxes {
		if i == responsiveIdx {
			continue
		}
		hungIDs = append(hungIDs, id)
		g := make(chan struct{})
		hangGates = append(hangGates, g)
		driver.setDestroyFault(cids[id], faultHang, g, anyHangHit)
	}
	t.Cleanup(func() {
		for _, g := range hangGates {
			select {
			case <-g:
			default:
				close(g)
			}
		}
	})

	// Advance clock past TTL + 60s (exceeding both 5s record and 60s runtime deadlines).
	clock.Advance(120 * time.Second)

	reapCtx, cancelReap := context.WithCancel(ctx)
	reapDone := make(chan error, 1)
	go func() { reapDone <- s.Reap(reapCtx) }()

	// Wait with bounded timeout for a hung sandbox to enter driver.Destroy.
	waitSignal(t, anyHangHit, "hung sandbox entered driver.Destroy")

	// 1. Responsive sandbox MUST be recorded destroying/expired (<= 5s) AND gone from runtime (<= 60s).
	// Its destroy runs beside the hung ones, so wait for it, with a limit.
	waitState(t, s, responsiveID, Expired)
	gotResp, err := s.Get(ctx, owner, responsiveID)
	if err != nil {
		t.Fatal(err)
	}
	containers, err := driver.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	respRuntimeAlive := false
	for _, c := range containers {
		if c.SandboxID == responsiveID {
			respRuntimeAlive = true
		}
	}

	// 2. All 3 hung sandboxes MUST be recorded 'destroying' (not starved behind the first hung one).
	unrecordedHung := 0
	for _, id := range hungIDs {
		row, err := s.Get(ctx, owner, id)
		if err != nil {
			t.Fatal(err)
		}
		if row.State == string(Running) {
			unrecordedHung++
		}
	}

	// 3. Server MUST report unhealthy while hung destroys are retrying: here, once they pass the timeout.
	clock.Advance(destroyTimeout)
	hc, hasHealth := any(s).(healthChecker)
	unhealthyWhileRetrying := hasHealth && !hc.Healthy()

	// Release all hung destroys and verify recovery.
	cancelReap()
	for i, g := range hangGates {
		driver.setDestroyFault(cids[hungIDs[i]], faultNone, nil, nil)
		close(g)
	}
	_ = waitErr(t, reapDone, "Reap after releasing hung destroys")
	// The released calls finish on their own. Let them, or the next Reap may cancel one halfway as late.
	for _, id := range hungIDs {
		waitState(t, s, id, Expired)
	}

	if gotResp.State == string(Running) || respRuntimeAlive {
		t.Fatalf("V2 (INV-3) VIOLATED: responsive expired sandbox %s still state=%q runtimeAlive=%v while 3 hung sandboxes blocked Reap (unrecordedHung=%d, unhealthyWhileRetrying=%v)",
			responsiveID, gotResp.State, respRuntimeAlive, unrecordedHung, unhealthyWhileRetrying)
	}
	if unrecordedHung > 0 {
		t.Fatalf("V2 (INV-3) VIOLATED: %d of 3 hung sandboxes were never recorded 'destroying'", unrecordedHung)
	}
	if !unhealthyWhileRetrying {
		t.Fatalf("V2 (INV-3) VIOLATED: service did not report unhealthy while 3 hung destroys were retrying (hasHealth=%v)", hasHealth)
	}

	// 4. After recovery, Reap finishes remaining hung destroys and health recovers.
	if err := s.Reap(ctx); err != nil {
		t.Fatalf("recovery Reap failed: %v", err)
	}
	if !hc.Healthy() {
		t.Fatalf("V2 (INV-3) VIOLATED: service remained unhealthy after all hung destroys recovered")
	}
}

func createN(t *testing.T, s *Service, owner auth.Principal, n int) []db.Sandbox {
	t.Helper()
	ttl := int64(60)
	rows := make([]db.Sandbox, n)
	for i := range rows {
		row, err := s.Create(context.Background(), owner, CreateRequest{Template: "base", TTLSeconds: &ttl})
		if err != nil {
			t.Fatal(err)
		}
		rows[i] = row
	}
	return rows
}

// Every due destroy is in the database before the runtime hears about the first one.
func TestReap_RecordsAllDueDestroysBeforeCallingTheRuntime(t *testing.T) {
	s, driver, owner, _, clock := auditFixture(t)
	rows := createN(t, s, owner, 5)
	var mu sync.Mutex
	var early []string
	driver.onDestroyPre = func(ctx context.Context, _ string) {
		for _, row := range rows {
			got, err := s.Get(ctx, auth.Principal{Admin: true}, row.ID)
			if err != nil || got.State == string(Running) {
				mu.Lock()
				early = append(early, row.ID)
				mu.Unlock()
			}
		}
	}
	clock.Advance(time.Minute)
	if err := s.Reap(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(early) != 0 {
		t.Fatalf("runtime called while still unrecorded: %v", early)
	}
}

// The real maintenance loop keeps passing while a destroy hangs: a sandbox that expires later still
// goes, and the hung call still reaches its timeout.
func TestMaintain_HungDestroyDoesNotStopTheLoop(t *testing.T) {
	s, driver, owner, _, clock := auditFixture(t)
	hung := createN(t, s, owner, 1)[0]
	hit := make(chan struct{}, 1)
	driver.setDestroyFault(hung.ContainerID.String, faultDeaf, make(chan struct{}), hit)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); s.Maintain(ctx, slog.New(slog.DiscardHandler)) }()
	defer func() { cancel(); waitSignal(t, done, "maintenance loop ending") }()
	clock.Advance(time.Minute)
	eventually(t, "hung destroy", func() bool { clock.fireDue(time.Second); return len(hit) == 1 })

	later := createN(t, s, owner, 1)[0]
	clock.Advance(time.Minute)
	eventually(t, "later sandbox expiring", func() bool {
		clock.fireDue(time.Second)
		row, err := s.Get(context.Background(), auth.Principal{Admin: true}, later.ID)
		return err == nil && row.State == string(Expired)
	})
	eventually(t, "timeout being reported", func() bool {
		clock.fireDue(time.Second)
		return errors.Is(s.destroyFailure(), errDestroyTimeout)
	})
}

// A call that honours its cancellation is cancelled at the timeout and tried again.
func TestDestroy_TimedOutCallIsRetriedAndHealthRecovers(t *testing.T) {
	s, driver, owner, _, clock := auditFixture(t)
	ctx := context.Background()
	row := createN(t, s, owner, 1)[0]
	cid := row.ContainerID.String
	driver.setDestroyFault(cid, faultHang, make(chan struct{}), nil)
	clock.Advance(time.Minute)
	_ = s.reapPass(ctx)
	eventually(t, "first call", func() bool { return driver.destroyCallCount(cid) == 1 })
	clock.Advance(destroyTimeout - time.Nanosecond)
	if err := s.reapPass(ctx); err != nil || !s.Healthy() {
		t.Fatalf("unhealthy before the timeout: %v", err)
	}
	clock.Advance(time.Nanosecond)
	if err := s.reapPass(ctx); !errors.Is(err, errDestroyTimeout) || s.Healthy() {
		t.Fatalf("timeout not reported: %v healthy=%v", err, s.Healthy())
	}
	if err := s.reapPass(ctx); strings.Contains(err.Error(), row.ID) {
		t.Fatalf("health summary exposes a sandbox ID: %v", err)
	}
	eventually(t, "cancelled call returning", func() bool { _ = s.reapPass(ctx); return driver.destroyCallCount(cid) >= 2 })
	if s.Healthy() {
		t.Fatal("healthy while the retry still hangs")
	}
	driver.setDestroyFault(cid, faultNone, nil, nil)
	clock.Advance(destroyTimeout)
	eventually(t, "recovery", func() bool { _ = s.reapPass(ctx); return s.Healthy() && inFlight(s) == 0 })
	waitState(t, s, row.ID, Expired)
}

// A call that ignores cancellation keeps its slot: no second call, no extra goroutine, however long
// it lasts. Callers are still released.
func TestDestroy_CallIgnoringCancellationKeepsItsSlot(t *testing.T) {
	s, driver, owner, _, clock := auditFixture(t)
	ctx := context.Background()
	row := createN(t, s, owner, 1)[0]
	cid := row.ContainerID.String
	gate, hit := make(chan struct{}), make(chan struct{}, 1)
	driver.setDestroyFault(cid, faultDeaf, gate, hit)
	caller := make(chan error, 1)
	go func() { caller <- s.Destroy(ctx, owner, row.ID, "requested") }()
	waitSignal(t, hit, "destroy")
	for range 50 {
		clock.Advance(destroyTimeout)
		_ = s.reapPass(ctx)
	}
	if err := waitErr(t, caller, "caller of a stuck destroy"); !errors.Is(err, ErrRuntime) {
		t.Fatal(err)
	}
	if err := s.Destroy(ctx, owner, row.ID, "requested"); !errors.Is(err, ErrRuntime) {
		t.Fatalf("a late caller must not wait for a stuck call: %v", err)
	}
	if calls, flights := driver.destroyCallCount(cid), inFlight(s); calls != 1 || flights != 1 {
		t.Fatalf("stuck call was doubled: calls=%d in flight=%d", calls, flights)
	}
	if s.Healthy() {
		t.Fatal("healthy with a stuck destroy")
	}
	close(gate)
	waitState(t, s, row.ID, Destroyed)
	eventually(t, "health recovering", s.Healthy)
}

// A second caller joins, and a caller that gives up does not stop the destroy.
func TestDestroy_CallersJoinAndMayLeave(t *testing.T) {
	s, driver, owner, _, _ := auditFixture(t)
	row := createN(t, s, owner, 1)[0]
	cid := row.ContainerID.String
	gate, hit := make(chan struct{}), make(chan struct{}, 1)
	driver.setDestroyFault(cid, faultHang, gate, hit)
	leaving, leave := context.WithCancel(context.Background())
	left, stayed := make(chan error, 1), make(chan error, 1)
	go func() { left <- s.Destroy(leaving, owner, row.ID, "requested") }()
	waitSignal(t, hit, "destroy")
	go func() { stayed <- s.Destroy(context.Background(), owner, row.ID, "other") }()
	leave()
	if err := waitErr(t, left, "leaving caller"); !errors.Is(err, ErrRuntime) || !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	close(gate)
	if err := waitErr(t, stayed, "joined caller"); err != nil {
		t.Fatalf("joined caller did not get the result: %v", err)
	}
	if calls := driver.destroyCallCount(cid); calls != 1 {
		t.Fatalf("%d runtime calls for one sandbox", calls)
	}
	got, err := s.Get(context.Background(), owner, row.ID)
	if err != nil || got.State != string(Destroyed) || got.EndReason.String != "requested" {
		t.Fatal(got, err)
	}
}

// Every internal caller joins the attempt in flight instead of calling the runtime itself, and is
// released when that attempt times out.
func TestDestroy_InternalCallersUseTheSharedPath(t *testing.T) {
	for name, tc := range map[string]struct {
		fault  func(*helperFake)
		run    func(*Service, auth.Principal, db.Sandbox) error
		reason string
	}{
		"exec cleanup": {
			func(d *helperFake) { d.raw = []byte("{}") },
			func(s *Service, p auth.Principal, row db.Sandbox) error {
				_, err := s.Exec(context.Background(), p, row.ID, argv("true"))
				return err
			}, "cleanup_failed",
		},
		"disk quota": {
			func(d *helperFake) { d.script = fake.Script{Stdout: []byte("999999999999\t/workspace\n")} },
			func(s *Service, _ auth.Principal, _ db.Sandbox) error { return s.Watch(context.Background()) }, "disk_quota",
		},
		"failed restore": {
			func(*helperFake) {},
			func(s *Service, p auth.Principal, row db.Sandbox) error {
				_, err := s.restore(context.Background(), p, row, db.Snapshot{ID: "snp_a", Path: "snp_a.tar.gz"})
				return err
			}, "restore_failed",
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, helper, owner, _, row, clock := snapshotFixture(t)
			ctx := context.Background()
			tc.fault(helper)
			faults := newFaultDriver()
			faults.Driver = helper.Driver
			gate, hit := make(chan struct{}), make(chan struct{}, 1)
			faults.setDestroyFault("*", faultDeaf, gate, hit)
			s.driver = execThrough{faults, helper}
			done := make(chan error, 1)
			go func() { done <- tc.run(s, owner, row) }()
			waitSignal(t, hit, "destroy")
			got, err := s.Get(ctx, owner, row.ID)
			if err != nil || got.State != string(Destroying) || got.EndReason.String == "" || !strings.HasPrefix(got.EndReason.String, strings.Split(tc.reason, "_")[0]) && tc.reason != "cleanup_failed" {
				t.Fatalf("not recorded: %s %q %v", got.State, got.EndReason.String, err)
			}
			_ = s.reapPass(ctx)
			clock.mu.Lock()
			clock.at = clock.at.Add(destroyTimeout)
			clock.mu.Unlock()
			_ = s.reapPass(ctx)
			if err := waitErr(t, done, name); err == nil {
				t.Fatal("stuck destroy reported as success")
			}
			close(gate)
			waitState(t, s, row.ID, Destroyed)
			if calls := faults.destroyCallCount(row.ContainerID.String); calls != 1 {
				t.Fatalf("%d runtime calls, want 1 shared by %s and the reaper", calls, name)
			}
		})
	}
}

// execThrough sends execs to the helper fake and everything else to the fault driver.
type execThrough struct {
	*faultDriver
	helper *helperFake
}

func (d execThrough) Exec(ctx context.Context, id string, request runtime.ExecRequest) (runtime.ExecSession, error) {
	return d.helper.Exec(ctx, id, request)
}

// The limit is a hard cap even when more sandboxes are due, for example after it was lowered. The
// rest are recorded at once and follow when slots free up.
func TestReap_DestroysInFlightAreBounded(t *testing.T) {
	s, driver, owner, _, clock := auditFixture(t)
	ctx := context.Background()
	rows := createN(t, s, owner, 5)
	s.cfg.Limits.MaxSandboxes = 2
	gate := make(chan struct{})
	driver.setDestroyFault("*", faultDeaf, gate, nil)
	clock.Advance(time.Minute)
	_ = s.reapPass(ctx)
	_ = s.reapPass(ctx)
	if n := inFlight(s); n != 2 {
		t.Fatalf("%d destroys in flight, limit 2", n)
	}
	for _, row := range rows {
		if got, err := s.Get(ctx, owner, row.ID); err != nil || got.State != string(Destroying) {
			t.Fatalf("not recorded: %s %v", got.State, err)
		}
	}
	close(gate)
	eventually(t, "the rest following", func() bool { _ = s.reapPass(ctx); left, err := driver.List(ctx); return err == nil && len(left) == 0 })
}

// An evicted member whose destroy fails must never be handed to a user. It keeps using capacity
// until the reaper has removed it.
func TestPool_FailedEvictionNeverReturnsToThePool(t *testing.T) {
	s, driver, owner, _, _ := auditFixture(t)
	ctx := context.Background()
	s.cfg.Limits.MaxSandboxes = 1
	s.cfg.Templates[0].WarmPool = 1
	if err := s.FillPool(ctx); err != nil {
		t.Fatal(err)
	}
	member := s.pool["base"][0]
	driver.setDestroyFault(member.ID, faultFail, nil, nil)
	cold := CreateRequest{Template: "base", Labels: map[string]string{"task": "cold"}}
	for range 2 {
		if _, err := s.Create(ctx, owner, cold); !errors.Is(err, ErrRuntime) {
			t.Fatalf("create admitted over capacity: %v", err)
		}
	}
	if err := s.FillPool(ctx); err != nil || s.PoolAvailable()["base"] != 0 {
		t.Fatalf("pool refilled or got its member back: %v %v", s.PoolAvailable(), err)
	}
	if s.Healthy() {
		t.Fatal("healthy with a failing eviction")
	}
	driver.setDestroyFault(member.ID, faultNone, nil, nil)
	if err := s.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	if left, err := driver.List(ctx); err != nil || len(left) != 0 || !s.Healthy() {
		t.Fatalf("reaper did not finish the eviction: %v %v", left, err)
	}
	if _, err := s.Create(ctx, owner, cold); err != nil {
		t.Fatal(err)
	}
}

// A pool member taken for a create that is then refused counts as capacity until it is gone.
// Otherwise another create could pass the gate and exceed the limit.
func TestPool_RefusedCreateKeepsItsMemberCounted(t *testing.T) {
	s, driver, owner, _, clock := auditFixture(t)
	s.cfg.Limits.MaxSandboxesPerKey = 1
	s.cfg.Templates[0].WarmPool = 1
	createN(t, s, owner, 1)
	if err := s.FillPool(context.Background()); err != nil {
		t.Fatal(err)
	}
	member := s.pool["base"][0]
	// Registering the member reads the clock, and is the last thing this create does that reads it.
	var gateHeld bool
	clock.onNow = func(time.Time) { gateHeld = len(s.createGate) == 1 }
	counted := make(chan bool, 1)
	driver.onDestroyPre = func(context.Context, string) {
		counted <- s.unrecordedDestroys()[member.SandboxID] == member.ID
	}
	if _, err := s.Create(context.Background(), owner, CreateRequest{Template: "base"}); !errors.Is(err, ErrQuota) {
		t.Fatalf("want a quota refusal, got %v", err)
	}
	if !gateHeld {
		t.Fatal("member registered after the create gate opened")
	}
	if n := driver.destroyCallCount(member.ID); n != 1 || !<-counted {
		t.Fatalf("refused member destroyed %d times, or not counted as capacity meanwhile", n)
	}
}

// The reaper and a create work from a copy of the list, which may be out of date by then.
func TestRetryInstanceDestroy_SkipsWhatHasEnded(t *testing.T) {
	s, driver, _, _, _ := auditFixture(t)
	if err := s.retryInstanceDestroy(context.Background(), "sbx_gone", "gone").wait(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := driver.destroyCallCount("gone"); n != 0 {
		t.Fatalf("%d calls for an instance that is already gone", n)
	}
}

// Shutdown records every sandbox, is not held up past its limit by a hung one, and leaves no
// destroy running if the runtime honours cancellation.
func TestShutdown_HungDestroyDoesNotHoldUpTheOthers(t *testing.T) {
	s, driver, owner, _, _ := auditFixture(t)
	s.cfg.Server.DestroyOnShutdown = true
	rows := createN(t, s, owner, 3)
	slices.SortFunc(rows, func(a, b db.Sandbox) int { return strings.Compare(a.ID, b.ID) })
	hit := make(chan struct{}, 1)
	hung := rows[0].ContainerID.String
	driver.setDestroyFault(hung, faultHang, make(chan struct{}), nil)
	driver.onDestroyPre = func(ctx context.Context, id string) {
		if id == hung {
			hit <- struct{}{}
			<-ctx.Done()
			time.Sleep(50 * time.Millisecond) // a cancelled call needs a moment to return
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Shutdown(ctx) }()
	waitSignal(t, hit, "hung destroy")
	waitState(t, s, rows[1].ID, Destroyed)
	waitState(t, s, rows[2].ID, Destroyed)
	cancel()
	if err := waitErr(t, done, "Shutdown"); err == nil {
		t.Fatal("unfinished destroy reported as success")
	}
	// The store and the driver close right after Shutdown, so this must hold at once.
	if n := inFlight(s); n != 0 {
		t.Fatalf("%d destroys still running after Shutdown", n)
	}
	if got, err := s.Get(context.Background(), owner, rows[0].ID); err != nil || got.State != string(Destroying) {
		t.Fatalf("hung sandbox must stay destroying for the next start: %s %v", got.State, err)
	}
}

// A failure whose sandbox ended anyway must not keep the server unhealthy forever.
func TestHealth_ForgetsFailuresOfEndedSandboxes(t *testing.T) {
	s, _, _, _, _ := auditFixture(t)
	s.destroys.failing["sbx_gone"] = errors.New("commit reported an error")
	if s.Healthy() {
		t.Fatal("failure ignored")
	}
	if err := s.reapPass(context.Background()); err != nil || !s.Healthy() {
		t.Fatalf("health never recovers: %v", err)
	}
}
