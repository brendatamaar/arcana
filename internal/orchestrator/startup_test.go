package orchestrator

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/brendatamaar/arcana/internal/auth"
	"github.com/brendatamaar/arcana/internal/runtime"
	"github.com/brendatamaar/arcana/internal/store/db"
)

var admin = auth.Principal{Admin: true}

// startupDriver adds the optional startup capabilities of the Docker driver to faultDriver.
type startupDriver struct {
	*faultDriver
	mu       sync.Mutex
	restore  func(keep map[string]bool) (int, map[string]error, error)
	prune    func(ctx context.Context) error
	kept     map[string]bool
	busy     map[string]bool
	pruned   int
	listHang bool
}

func (d *startupDriver) List(ctx context.Context) ([]runtime.Instance, error) {
	if d.listHang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return d.faultDriver.List(ctx)
}

func (d *startupDriver) RestoreProxies(_ context.Context, keep map[string]bool) (int, map[string]error, error) {
	if d.restore == nil {
		return 0, nil, nil
	}
	return d.restore(keep)
}

func (d *startupDriver) PruneOrphans(ctx context.Context, keep, busy map[string]bool) error {
	d.mu.Lock()
	d.kept, d.busy = maps.Clone(keep), maps.Clone(busy)
	d.pruned++
	d.mu.Unlock()
	if d.prune != nil {
		return d.prune(ctx)
	}
	return nil
}

// startupFixture returns a service with n running sandboxes and a function that restarts it.
func startupFixture(t *testing.T, n int) (*startupDriver, []db.Sandbox, func() *Service) {
	t.Helper()
	first, faults, owner, _, clock := auditFixture(t)
	driver := &startupDriver{faultDriver: faults}
	rows := createN(t, first, owner, n)
	return driver, rows, func() *Service {
		s := New(first.store, driver, first.cfg, clock)
		s.startup.list = 100 * time.Millisecond
		s.startup.destroys = 300 * time.Millisecond
		t.Cleanup(func() { s.StopDestroys(context.Background()) })
		return s
	}
}

func interrupt(t *testing.T, s *Service, row db.Sandbox) string {
	t.Helper()
	id := "exe_" + strings.TrimPrefix(row.ID, "sbx_")
	if _, err := s.store.Queries.CreateExec(context.Background(), db.CreateExecParams{ID: id, SandboxID: row.ID, Command: "[]", StartedAt: s.clock.Now(), Kind: string(userExec)}); err != nil {
		t.Fatal(err)
	}
	return id
}

func assertRow(t *testing.T, s *Service, id string, state Phase, reason string) {
	t.Helper()
	row, err := s.Get(context.Background(), admin, id)
	if err != nil || row.State != string(state) || row.EndReason.String != reason {
		t.Fatalf("%s is %s/%q (%v), want %s/%q", id, row.State, row.EndReason.String, err, state, reason)
	}
}

// reconcile fails the test instead of hanging when Reconcile does not return.
func reconcile(t *testing.T, s *Service) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- s.Reconcile(context.Background()) }()
	return waitErr(t, done, "Reconcile")
}

func TestStartup_DefaultLimits(t *testing.T) {
	s, _, _, _, _ := auditFixture(t)
	if want := (startupLimits{list: 15 * time.Second, destroys: 20 * time.Second, prune: time.Minute, sweep: 20 * time.Second}); s.startup != want {
		t.Fatalf("the Helm startup probe is computed from these limits: %+v", s.startup)
	}
}

// R1
func TestStartup_HungDestroyDoesNotKeepTheAPIClosed(t *testing.T) {
	driver, rows, restart := startupFixture(t, 3)
	s := restart()
	for _, row := range rows {
		interrupt(t, s, row)
	}
	gate := make(chan struct{})
	hung := rows[1]
	driver.setDestroyFault(hung.ContainerID.String, faultDeaf, gate, nil)
	if err := reconcile(t, s); err != nil {
		t.Fatal(err)
	}
	assertRow(t, s, rows[0].ID, Failed, "lost")
	assertRow(t, s, rows[2].ID, Failed, "lost")
	assertRow(t, s, hung.ID, Destroying, "lost")
	if s.Healthy() {
		t.Fatal("a destroy past its limit must be unhealthy")
	}
	if _, err := s.Exec(context.Background(), admin, hung.ID, ExecRequest{Cmd: &[]string{"true"}}); !errors.Is(err, ErrNotRunning) {
		t.Fatal("exec admitted", err)
	}
	if !driver.busy[hung.ID] || len(driver.busy) != 1 || len(driver.kept) != 0 {
		t.Fatalf("busy=%v kept=%v", driver.busy, driver.kept)
	}
	close(gate)
	waitState(t, s, hung.ID, Failed)
	assertRow(t, s, hung.ID, Failed, "lost")
	eventually(t, "health", s.Healthy)
}

// R2
func TestStartup_HungOrphanIsCountedAndRemovedLater(t *testing.T) {
	driver, _, restart := startupFixture(t, 0)
	s := restart()
	orphan, err := driver.Create(context.Background(), runtime.Spec{SandboxID: "sbx_aaaaaaaaaaaaaaaaaaaa", Image: "x"})
	if err != nil {
		t.Fatal(err)
	}
	gate := make(chan struct{})
	driver.setDestroyFault(orphan.ID, faultHang, gate, nil)
	if err = reconcile(t, s); err != nil {
		t.Fatal(err)
	}
	if !driver.busy[orphan.SandboxID] {
		t.Fatal("orphan with a running destroy must be busy")
	}
	if pending := s.unrecordedDestroys(); pending[orphan.SandboxID] != orphan.ID {
		t.Fatalf("not counted as capacity: %v", pending)
	}
	close(gate)
	eventually(t, "cancelled attempt", func() bool { return inFlight(s) == 0 })
	if err = s.Reap(context.Background()); err != nil {
		t.Fatal(err)
	}
	if instances, err := driver.List(context.Background()); err != nil || len(instances) != 0 || len(s.unrecordedDestroys()) != 0 {
		t.Fatal(instances, err)
	}
}

// R5: failed and never started destroys are busy too, not only running ones.
func TestStartup_EveryUnfinishedDestroyIsBusy(t *testing.T) {
	driver, rows, restart := startupFixture(t, 4)
	s := restart()
	s.cfg.Limits.MaxSandboxes = 2
	// Destroys start in ID order, so the first two take both places.
	slices.SortFunc(rows, func(a, b db.Sandbox) int { return strings.Compare(a.ID, b.ID) })
	for _, row := range rows {
		interrupt(t, s, row)
	}
	gate := make(chan struct{})
	defer close(gate)
	driver.setDestroyFault(rows[0].ContainerID.String, faultHang, gate, nil)
	driver.setDestroyFault(rows[1].ContainerID.String, faultHang, gate, nil)
	if err := reconcile(t, s); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		assertRow(t, s, row.ID, Destroying, "lost")
		if !driver.busy[row.ID] {
			t.Fatalf("%s is not busy: %v", row.ID, driver.busy)
		}
	}
	s = restart()
	driver.setDestroyFault(rows[0].ContainerID.String, faultFail, nil, nil)
	driver.setDestroyFault(rows[1].ContainerID.String, faultNone, nil, nil)
	if err := reconcile(t, s); err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(driver.busy, map[string]bool{rows[0].ID: true}) {
		t.Fatalf("only the failed one is busy: %v", driver.busy)
	}
}

// Leftovers above the cap of concurrent destroys are still removed before the API opens.
func TestStartup_MoreLeftoversThanTheDestroyCap(t *testing.T) {
	driver, rows, restart := startupFixture(t, 7)
	s := restart()
	s.cfg.Limits.MaxSandboxes = 2
	for _, row := range rows {
		interrupt(t, s, row)
	}
	if err := reconcile(t, s); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		assertRow(t, s, row.ID, Failed, "lost")
	}
	if len(driver.busy) != 0 {
		t.Fatal(driver.busy)
	}
}

// crashOnUpdate makes the next write to one table fail, as if the process had ended just before it.
func crashOnUpdate(table string) func(*testing.T, *startupDriver, *Service) func() {
	return func(t *testing.T, _ *startupDriver, s *Service) func() {
		run := func(q string) {
			if _, err := s.store.SQL.ExecContext(context.Background(), q); err != nil {
				t.Fatal(err)
			}
		}
		run("CREATE TRIGGER crash BEFORE UPDATE ON " + table + " BEGIN SELECT RAISE(ABORT, 'crash'); END")
		return func() { run("DROP TRIGGER crash") }
	}
}

// R3: a crash after any step leads to the same end state at the next start.
func TestStartup_CrashAfterAnyStep(t *testing.T) {
	crash := errors.New("crash")
	for _, test := range []struct {
		name  string
		crash func(*testing.T, *startupDriver, *Service) (repair func())
		// changed is whether the interrupted row may already be recorded.
		changed bool
	}{
		{"proxies", func(_ *testing.T, d *startupDriver, _ *Service) func() {
			d.restore = func(map[string]bool) (int, map[string]error, error) { return 0, nil, crash }
			return func() { d.restore = nil }
		}, false},
		{"decision not written", crashOnUpdate("sandboxes"), false},
		{"decision written, execs open", crashOnUpdate("execs"), true},
		{"destroys", func(_ *testing.T, d *startupDriver, _ *Service) func() {
			d.setDestroyFault("*", faultFail, nil, nil)
			return func() { d.setDestroyFault("*", faultNone, nil, nil) }
		}, true},
		{"prune", func(_ *testing.T, d *startupDriver, _ *Service) func() {
			d.prune = func(context.Context) error { return crash }
			return func() { d.prune = nil }
		}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			driver, rows, restart := startupFixture(t, 3)
			ctx := context.Background()
			s := restart()
			healthy, interrupted, expired := rows[0], rows[1], rows[2]
			exec := interrupt(t, s, interrupted)
			if _, err := s.transition(ctx, expired, DestroyRequested, "ttl", ""); err != nil {
				t.Fatal(err)
			}
			repair := test.crash(t, driver, s)
			if err := reconcile(t, s); err == nil && test.name != "destroys" {
				t.Fatal("the injected crash did not stop startup")
			}
			if !test.changed {
				assertRow(t, s, interrupted.ID, Running, "")
			}
			repair()
			s = restart()
			if err := reconcile(t, s); err != nil {
				t.Fatal(err)
			}
			assertRow(t, s, healthy.ID, Running, "")
			assertRow(t, s, interrupted.ID, Failed, "lost")
			assertRow(t, s, expired.ID, Expired, "ttl")
			if row, err := s.store.Queries.GetExec(ctx, exec); err != nil || !row.EndedAt.Valid {
				t.Fatal("exec left open", row, err)
			}
			if instances, err := driver.List(ctx); err != nil || len(instances) != 1 {
				t.Fatal(instances, err)
			}
		})
	}
}

// R4
func TestStartup_HungListFails(t *testing.T) {
	driver, rows, restart := startupFixture(t, 1)
	driver.listHang = true
	s := restart()
	if err := reconcile(t, s); err == nil || !strings.Contains(err.Error(), "listing") {
		t.Fatalf("want a clear error, got %v", err)
	}
	assertRow(t, s, rows[0].ID, Running, "")
}

// R7: what startup left running has ended before the caller closes the driver and the store.
func TestStartup_StopDestroysEndsWhatReconcileLeft(t *testing.T) {
	driver, rows, restart := startupFixture(t, 1)
	s := restart()
	var log bytes.Buffer
	s.WithLogger(slog.New(slog.NewTextHandler(&log, nil)))
	interrupt(t, s, rows[0])
	returned := make(chan struct{})
	driver.onDestroyPre = func(ctx context.Context, _ string) {
		<-ctx.Done()
		time.Sleep(50 * time.Millisecond) // a call that needs a moment to return
		close(returned)
	}
	s.startup.destroys = time.Millisecond
	if err := reconcile(t, s); err != nil {
		t.Fatal(err)
	}
	s.StopDestroys(context.Background())
	select {
	case <-returned:
	default:
		t.Fatal("the destroy was still running")
	}
}

func TestProxyDecision(t *testing.T) {
	bad := errors.New("bad")
	fail := func(ids ...string) map[string]error {
		failed := map[string]error{}
		for _, id := range ids {
			failed[id] = bad
		}
		return failed
	}
	for _, test := range []struct {
		tried int
		fail  []string
		lost  []string
		stop  bool
	}{
		{0, nil, nil, false},
		{3, nil, nil, false},
		{3, []string{"b"}, []string{"b"}, false},
		{3, []string{"c", "a"}, []string{"a", "c"}, false},
		{3, []string{"a", "b", "c"}, nil, true},
		{1, []string{"a"}, nil, true},
	} {
		lost, err := proxyDecision(test.tried, fail(test.fail...))
		if !slices.Equal(lost, test.lost) || (err != nil) != test.stop {
			t.Errorf("%+v: lost=%v err=%v", test, lost, err)
		}
		if err != nil {
			for _, id := range test.fail {
				if !strings.Contains(err.Error(), id) {
					t.Errorf("%v does not name %s", err, id)
				}
			}
		}
	}
}

// P2 and P3: what Reconcile does with the results.
func TestStartup_ProxyResults(t *testing.T) {
	for _, test := range []struct {
		sandboxes, failed int
		stops             bool
	}{{1, 1, true}, {3, 3, true}, {3, 1, false}, {3, 0, false}} {
		t.Run(fmt.Sprintf("%d of %d fail", test.failed, test.sandboxes), func(t *testing.T) {
			driver, rows, restart := startupFixture(t, test.sandboxes)
			s := restart()
			driver.restore = func(keep map[string]bool) (int, map[string]error, error) {
				failed := map[string]error{}
				for _, row := range rows[:test.failed] {
					failed[row.ID] = errors.New("no proxy")
				}
				for _, row := range rows {
					assertRow(t, s, row.ID, Running, "")
				}
				return len(keep), failed, nil
			}
			err := reconcile(t, s)
			if (err != nil) != test.stops {
				t.Fatal(err)
			}
			for i, row := range rows {
				switch {
				case i < test.failed && test.stops:
					assertRow(t, s, row.ID, Running, "")
					if !strings.Contains(err.Error(), row.ID) {
						t.Fatalf("%v does not name %s", err, row.ID)
					}
				case i < test.failed:
					assertRow(t, s, row.ID, Failed, "lost")
					if driver.kept[row.ID] {
						t.Fatal("ended sandbox is still kept")
					}
				default:
					assertRow(t, s, row.ID, Running, "")
				}
			}
			if test.stops {
				if instances, err := driver.List(context.Background()); err != nil || len(instances) != test.sandboxes || driver.pruned != 0 {
					t.Fatal(instances, err, driver.pruned)
				}
			}
		})
	}
}

// A signal during the proxy step makes the remaining restarts fail; that must not end a sandbox.
func TestStartup_CancelledProxyStepEndsNothing(t *testing.T) {
	driver, rows, restart := startupFixture(t, 2)
	s := restart()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	driver.restore = func(map[string]bool) (int, map[string]error, error) {
		cancel()
		return 2, map[string]error{rows[0].ID: context.Canceled}, nil
	}
	if err := s.Reconcile(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	for _, row := range rows {
		assertRow(t, s, row.ID, Running, "")
	}
}

// A cleanup of a driver without a sweep that fails stops startup.
func TestStartup_PruneErrorStops(t *testing.T) {
	driver, _, restart := startupFixture(t, 0)
	driver.prune = func(context.Context) error { return errors.New("broken") }
	if err := reconcile(t, restart()); err == nil {
		t.Fatal("other cleanup errors must stop startup")
	}
}

// S2 and S3 at this level: leftovers that fail or hang are logged, startup continues within its limit,
// and the running sweep tries again without waiting for the next minute.
func TestStartup_IncompleteSweepDoesNotStopIt(t *testing.T) {
	for _, mode := range []faultMode{faultFail, faultHang, faultDeaf} {
		driver, _, restart := startupFixture(t, 0)
		s := restart()
		s.startup.sweep = 300 * time.Millisecond
		var log bytes.Buffer
		s.WithLogger(slog.New(slog.NewTextHandler(&log, nil)))
		release := make(chan struct{})
		for i := range 5 {
			driver.setDestroyFault("fake-"+orphan(i), mode, release, nil)
		}
		driver.beforeList = func() { // after startup has looked for containers, so only the sweep finds them
			driver.beforeList = nil
			for i := range 6 {
				leak(t, driver.faultDriver, orphan(i))
			}
		}
		if err := reconcile(t, s); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(log.String(), "startup cleanup is incomplete") || !strings.Contains(log.String(), "sbx_") {
			t.Fatalf("not logged: %s", log.String())
		}
		if mode == faultFail && instances(t, driver.faultDriver) != 5 {
			t.Fatal("one leftover that cannot be removed stopped the others")
		}
		for i := range 5 {
			driver.setDestroyFault("fake-"+orphan(i), faultNone, nil, nil)
		}
		close(release)
		eventually(t, "the cancelled removals", func() bool { return inFlight(s) == 0 })
		ctx, stop := context.WithCancel(context.Background())
		stopped := make(chan struct{})
		go func() { defer close(stopped); s.Maintain(ctx, slog.New(slog.DiscardHandler)) }()
		eventually(t, "the running sweep", func() bool { return instances(t, driver.faultDriver) == 0 })
		stop()
		waitSignal(t, stopped, "Maintain")
	}
}

// T20 and T13 at startup: what doctor may be using and what has unexpected labels stays.
func TestStartup_FollowsTheRulesOfTheSweep(t *testing.T) {
	driver, rows, restart := startupFixture(t, 2)
	s := restart()
	interrupt(t, s, rows[0])
	leak(t, driver.faultDriver, leakA)
	running := errors.New("doctor is running")
	s.WithDoctorCheck(func() error { return running })
	if err := reconcile(t, s); err != nil {
		t.Fatal(err)
	}
	if !exists(t, driver, leakA) || exists(t, driver, rows[0].ID) || !exists(t, driver, rows[1].ID) {
		t.Fatal("want the unowned instance to stay, the interrupted one gone and the running one kept")
	}
	running = nil
	driver.managed.Undetermined = []string{leakA}
	s = restart()
	if err := reconcile(t, s); err != nil {
		t.Fatal(err)
	}
	if !exists(t, driver, leakA) || len(s.unrecordedDestroys()) != 0 {
		t.Fatal("removed although its labels are unexpected")
	}
	driver.managed.Undetermined = nil
	if err := reconcile(t, restart()); err != nil {
		t.Fatal(err)
	}
	if exists(t, driver, leakA) || !exists(t, driver, rows[1].ID) {
		t.Fatal("the leftover is still there")
	}
}

// With more resources than one list returns, one with unexpected labels could be missing from it.
func TestStartup_IncompleteListRemovesNothing(t *testing.T) {
	driver, _, restart := startupFixture(t, 0)
	leak(t, driver.faultDriver, leakA)
	for _, truncated := range []bool{false, true} {
		driver.managed.Truncated = truncated
		if removable := restart().removableAtStartup(t.Context()); removable(leakA) == truncated {
			t.Fatal("truncated", truncated)
		}
	}
}

// A creating row has no owner after a restart: its record ends at once and its container is an orphan.
func TestStartup_CreatingRowEndsAtOnce(t *testing.T) {
	driver, _, restart := startupFixture(t, 0)
	s := restart()
	ctx := context.Background()
	key, _, err := auth.New(s.store, auth.SystemClock{}).Create(ctx, "creator", false)
	if err != nil {
		t.Fatal(err)
	}
	driver.setCreateFault("*", faultHang, make(chan struct{}), nil)
	createCtx, cancel := context.WithCancel(ctx)
	created := make(chan struct{})
	go func() {
		defer close(created)
		_, _ = s.Create(createCtx, auth.Principal{ID: key.ID}, CreateRequest{Template: "base"})
	}()
	var row db.Sandbox
	eventually(t, "the creating row", func() bool {
		rows, err := s.store.Queries.ListActiveSandboxes(ctx, "")
		if err != nil || len(rows) != 1 {
			return false
		}
		row = rows[0]
		return true
	})
	instance, err := driver.Driver.Create(ctx, runtime.Spec{SandboxID: row.ID, Image: "x"})
	if err != nil {
		t.Fatal(err)
	}
	gate := make(chan struct{})
	driver.setDestroyFault(instance.ID, faultHang, gate, nil)
	restarted := restart()
	if err = reconcile(t, restarted); err != nil {
		t.Fatal(err)
	}
	assertRow(t, restarted, row.ID, Failed, "lost")
	if !driver.busy[row.ID] {
		t.Fatal("its container is still being removed")
	}
	cancel()
	<-created
}
