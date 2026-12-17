package orchestrator

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/brendatamaar/arcana/internal/auth"
	"github.com/brendatamaar/arcana/internal/runtime"
	"github.com/brendatamaar/arcana/internal/store/db"
)

// expire lets the timers of this length pass, once there are n.
func expire(t *testing.T, clock *hookClock, after time.Duration, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		clock.mu.Lock()
		found := 0
		for _, timer := range clock.timers {
			if timer.after == after {
				found++
			}
		}
		clock.mu.Unlock()
		if found >= n {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d of %d timers of %s: nothing limits this create", found, n, after)
		}
		time.Sleep(time.Millisecond)
	}
	clock.Advance(after)
	clock.fireDue(after)
}

type created struct {
	row db.Sandbox
	err error
}

func createAsync(s *Service, p auth.Principal, request CreateRequest) <-chan created {
	done := make(chan created, 1)
	go func() {
		row, err := s.Create(context.Background(), p, request)
		done <- created{row, err}
	}()
	return done
}

func waitCreated(t *testing.T, done <-chan created) (db.Sandbox, error) {
	t.Helper()
	select {
	case result := <-done:
		return result.row, result.err
	case <-time.After(5 * time.Second):
		t.Fatal("the create did not return")
		return db.Sandbox{}, nil
	}
}

func timedOut(t *testing.T, done <-chan created) {
	t.Helper()
	if _, err := waitCreated(t, done); !errors.Is(err, ErrCreateTimeout) || !errors.Is(err, ErrRuntime) {
		t.Fatalf("want a create timeout, got %v", err)
	}
}

func claimsLeft(s *Service) int {
	s.ownMu.Lock()
	defer s.ownMu.Unlock()
	return len(s.claims)
}

// V4b (INV-4, Severity: High), from the audit: a hung create never ended.
func TestAudit_V4b_INV4_NoTwoMinuteCreateDeadline(t *testing.T) {
	s, driver, owner, _, clock := auditFixture(t)
	hit := make(chan struct{}, 1)
	driver.setCreateFault("*", faultHang, make(chan struct{}), hit)
	done := createAsync(s, owner, CreateRequest{Template: "base"})
	waitSignal(t, hit, "Create entered driver.Create")
	expire(t, clock, 2*time.Minute, 1)
	timedOut(t, done)
	assertRow(t, s, onlyRow(t, s).ID, Failed, "create_timeout")
	if claimsLeft(s) != 0 || !s.Healthy() {
		t.Fatal("a create that stopped leaves nothing")
	}
}

// T1: waiting for another create counts too.
func TestDeadline_WhileWaitingForTheCreateGate(t *testing.T) {
	s, _, owner, _, clock := auditFixture(t)
	s.createGate <- struct{}{}
	done := createAsync(s, owner, CreateRequest{Template: "base"})
	expire(t, clock, 2*time.Minute, 1)
	timedOut(t, done)
	if rows, err := s.List(context.Background(), admin, ListRequest{Limit: 10}); err != nil || len(rows) != 0 || claimsLeft(s) != 0 {
		t.Fatal("nothing was reserved, so nothing may be left", rows, err)
	}
}

// gatedDriver admits one create at a time, as the Docker driver does.
type gatedDriver struct {
	*faultDriver
	gate, asked chan struct{}
}

func (d *gatedDriver) Create(ctx context.Context, spec runtime.Spec) (runtime.Instance, error) {
	d.asked <- struct{}{}
	select {
	case d.gate <- struct{}{}:
	case <-ctx.Done():
		return runtime.Instance{}, ctx.Err()
	}
	defer func() { <-d.gate }()
	return d.faultDriver.Create(ctx, spec)
}

// T2: so does waiting inside the driver. The create ahead keeps the driver's gate.
func TestDeadline_WhileWaitingForTheDriver(t *testing.T) {
	s, driver, owner, _, clock := auditFixture(t)
	asked := make(chan struct{}, 2)
	s.driver = &gatedDriver{driver, make(chan struct{}, 1), asked}
	release, hit := make(chan struct{}), make(chan struct{}, 1)
	driver.setCreateFault("*", faultDeaf, release, hit)
	first := createAsync(s, owner, CreateRequest{Template: "base"})
	waitSignal(t, hit, "the first create")
	second := createAsync(s, owner, CreateRequest{Template: "base"})
	waitSignal(t, asked, "the first create in the driver")
	waitSignal(t, asked, "the second create in the driver")
	expire(t, clock, 2*time.Minute, 2)
	timedOut(t, first)
	timedOut(t, second)
	rows, err := s.List(context.Background(), admin, ListRequest{Limit: 10})
	if err != nil || len(rows) != 2 {
		t.Fatal(rows, err)
	}
	for _, row := range rows {
		assertRow(t, s, row.ID, Failed, "create_timeout")
	}
	eventually(t, "only the first create keeping its claim", func() bool { return claimsLeft(s) == 1 })
	close(release)
	eventually(t, "both creates gone", func() bool { return claimsLeft(s) == 0 && instances(t, driver) == 0 })
}

// T3: the driver ignores its cancellation.
func TestDeadline_DriverThatDoesNotStop(t *testing.T) {
	s, driver, owner, other, clock := auditFixture(t)
	ctx := context.Background()
	s.cfg.Limits.MaxSandboxes, s.cfg.Limits.MaxSandboxesPerKey = 2, 1
	release, hit := make(chan struct{}), make(chan struct{}, 1)
	driver.setCreateFault("*", faultDeaf, release, hit)
	done := createAsync(s, owner, CreateRequest{Template: "base"})
	waitSignal(t, hit, "the create")
	expire(t, clock, 2*time.Minute, 1)
	timedOut(t, done)
	stuck := onlyRow(t, s).ID
	assertRow(t, s, stuck, Failed, "create_timeout")

	// The reaper must not end the claim of a call that still runs.
	if err := s.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	if claimsLeft(s) != 1 || driver.destroyCallCount("fake-"+stuck) != 0 {
		t.Fatal("the create lost its claim before it stopped")
	}
	driver.setCreateFault("*", faultNone, nil, nil)
	if _, err := s.Create(ctx, owner, CreateRequest{Template: "base"}); !errors.Is(err, ErrQuota) {
		t.Fatal("a key can exceed its limit by repeating a create that hangs", err)
	}
	if _, err := s.Create(ctx, other, CreateRequest{Template: "base"}); err != nil {
		t.Fatal("the create gate is not free", err)
	}
	s.cfg.Limits.MaxSandboxesPerKey = 2
	if _, err := s.Create(ctx, other, CreateRequest{Template: "base"}); !errors.Is(err, ErrQuota) {
		t.Fatal("the server exceeds its limit", err)
	}

	clock.Advance(createStopGrace - time.Second)
	if !s.Healthy() {
		t.Fatal("unhealthy before the grace period ended")
	}
	clock.Advance(time.Second)
	if s.Healthy() {
		t.Fatal("healthy although a create does not stop")
	}
	if err := s.reapPass(ctx); err == nil || !strings.Contains(err.Error(), "do not stop") {
		t.Fatal("the log does not say why it is unhealthy", err)
	}

	// The call succeeds after all. Nobody may get this sandbox.
	close(release)
	eventually(t, "the late instance removed", func() bool { return claimsLeft(s) == 0 && instances(t, driver) == 1 })
	assertRow(t, s, stuck, Failed, "create_timeout")
	if !s.Healthy() {
		t.Fatal("not healthy after the create stopped")
	}
	if _, err := s.Create(ctx, owner, CreateRequest{Template: "base"}); err != nil {
		t.Fatal("the capacity did not come back", err)
	}
}

// T4: the result and the deadline arrive together. Both orders have one outcome.
func TestDeadline_ResultAtTheDeadline(t *testing.T) {
	for range 40 {
		s, driver, owner, _, _ := auditFixture(t)
		clock := s.clock.(*hookClock)
		release, hit := make(chan struct{}), make(chan struct{}, 1)
		driver.setCreateFault("*", faultDeaf, release, hit)
		done := createAsync(s, owner, CreateRequest{Template: "base"})
		waitSignal(t, hit, "the create")
		go close(release)
		expire(t, clock, 2*time.Minute, 1)
		row, err := waitCreated(t, done)
		eventually(t, "the claim ended", func() bool { return claimsLeft(s) == 0 })
		if err == nil {
			assertRow(t, s, row.ID, Running, "")
			if n := instances(t, driver); n != 1 {
				t.Fatalf("%d instances for a running sandbox", n)
			}
			continue
		}
		if !errors.Is(err, ErrCreateTimeout) {
			t.Fatal(err)
		}
		assertRow(t, s, onlyRow(t, s).ID, Failed, "create_timeout")
		eventually(t, "the late instance removed", func() bool { return instances(t, driver) == 0 })
	}
}

// T4: after the deadline both sides may end the row. Whoever is first gives the same reason, and the
// late instance uses capacity until it is gone.
func TestDeadline_LateResultBeforeTheRowEnds(t *testing.T) {
	s, driver, owner, _, clock := auditFixture(t)
	release, hit := make(chan struct{}), make(chan struct{}, 1)
	destroyed, destroying := make(chan struct{}), make(chan struct{}, 1)
	driver.setCreateFault("*", faultDeaf, release, hit)
	driver.setDestroyFault("*", faultDeaf, destroyed, destroying)
	done := createAsync(s, owner, CreateRequest{Template: "base"})
	waitSignal(t, hit, "the create")
	// Let the driver return as soon as the caller has given up, which is before the caller's own write.
	var once sync.Once
	clock.onNow = func(time.Time) {
		s.ownMu.Lock()
		defer s.ownMu.Unlock()
		for _, c := range s.claims {
			if !c.abandonedAt.IsZero() {
				once.Do(func() { close(release) })
			}
		}
	}
	expire(t, clock, 2*time.Minute, 1)
	timedOut(t, done)
	waitSignal(t, destroying, "the destroy of the late instance")
	if held, _ := s.heldCapacity(nil, ""); held != 1 {
		t.Fatalf("the late instance counts %d times", held)
	}
	assertRow(t, s, onlyRow(t, s).ID, Failed, "create_timeout")
	close(destroyed)
	eventually(t, "everything gone", func() bool { held, _ := s.heldCapacity(nil, ""); return held == 0 && instances(t, driver) == 0 })
}

// The row cannot be written at the deadline. The reaper ends it, also while the driver still runs.
func TestDeadline_RowThatCannotEndYet(t *testing.T) {
	s, driver, owner, _, clock := auditFixture(t)
	ctx := context.Background()
	release, hit := make(chan struct{}), make(chan struct{}, 1)
	driver.setCreateFault("*", faultDeaf, release, hit)
	done := createAsync(s, owner, CreateRequest{Template: "base"})
	waitSignal(t, hit, "the create")
	repair := refuseState(t, s, "'failed'")
	expire(t, clock, 2*time.Minute, 1)
	timedOut(t, done)
	assertRow(t, s, onlyRow(t, s).ID, Creating, "")
	repair()
	if err := s.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	assertRow(t, s, onlyRow(t, s).ID, Failed, "create_timeout")
	if claimsLeft(s) != 1 {
		t.Fatal("the claim ended before the driver returned")
	}
	close(release)
	eventually(t, "everything gone", func() bool { return claimsLeft(s) == 0 && instances(t, driver) == 0 })
}

// T6: a cold create waits for an eviction that hangs.
func TestDeadline_WhileEvictingAPoolMember(t *testing.T) {
	s, driver, owner, _, clock := auditFixture(t)
	s.cfg.Limits.MaxSandboxes = 1
	s.cfg.Templates[0].WarmPool = 1
	if err := s.FillPool(context.Background()); err != nil {
		t.Fatal(err)
	}
	release, hit := make(chan struct{}), make(chan struct{}, 1)
	defer close(release)
	driver.setDestroyFault("*", faultDeaf, release, hit)
	started := time.Now()
	done := createAsync(s, owner, CreateRequest{Template: "base", Labels: map[string]string{"task": "cold"}})
	waitSignal(t, hit, "the eviction")
	expire(t, clock, 2*time.Minute, 1)
	timedOut(t, done)
	if took := time.Since(started); took > 5*time.Second {
		t.Fatalf("the create waited %s after its deadline", took)
	}
	if len(s.createGate) != 0 || claimsLeft(s) != 0 {
		t.Fatal("the create left its gate or claim")
	}
}

// A fill that does not stop frees the create gate, and no second one starts beside it.
func TestDeadline_PoolFillThatDoesNotStop(t *testing.T) {
	s, driver, owner, _, clock := auditFixture(t)
	ctx := context.Background()
	s.cfg.Templates[0].WarmPool = 2
	release, hit := make(chan struct{}), make(chan struct{}, 2)
	driver.setCreateFault("*", faultDeaf, release, hit)
	filled := make(chan error, 1)
	go func() { filled <- s.FillPool(ctx) }()
	waitSignal(t, hit, "the fill")
	expire(t, clock, 30*time.Second, 1)
	if err := waitErr(t, filled, "FillPool"); !errors.Is(err, ErrCreateTimeout) {
		t.Fatal(err)
	}
	if err := s.FillPool(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-hit:
		t.Fatal("a second fill started")
	default:
	}
	if err := s.Reap(ctx); err != nil || claimsLeft(s) != 1 {
		t.Fatal("the fill lost its claim before it stopped", err)
	}
	driver.setCreateFault("*", faultNone, nil, nil)
	if _, err := s.Create(ctx, owner, CreateRequest{Template: "base"}); err != nil {
		t.Fatal("the create gate is not free", err)
	}
	close(release)
	eventually(t, "the late member removed", func() bool { return claimsLeft(s) == 0 && instances(t, driver) == 1 })
	if err := s.FillPool(ctx); err != nil || s.PoolAvailable()["base"] != 1 {
		t.Fatal("the pool does not fill again", err)
	}
}

// A client that disconnects does not end the limit, and a result after that still counts.
func TestDeadline_AppliesAfterTheClientLeft(t *testing.T) {
	s, driver, owner, _, clock := auditFixture(t)
	release, hit := make(chan struct{}), make(chan struct{}, 1)
	defer close(release)
	driver.setCreateFault("*", faultDeaf, release, hit)
	ctx, leave := context.WithCancel(context.Background())
	done := make(chan created, 1)
	go func() {
		_, err := s.Create(ctx, owner, CreateRequest{Template: "base"})
		done <- created{err: err}
	}()
	waitSignal(t, hit, "the create")
	leave()
	select {
	case result := <-done:
		t.Fatal("the create returned before the driver or the deadline", result.err)
	case <-time.After(50 * time.Millisecond):
	}
	expire(t, clock, 2*time.Minute, 1)
	timedOut(t, done)
	assertRow(t, s, onlyRow(t, s).ID, Failed, "create_timeout")
}

// Shutdown cancels creates and waits for them, but not longer than it may.
func TestShutdown_WaitsForCreates(t *testing.T) {
	s, driver, owner, _, _ := auditFixture(t)
	hit := make(chan struct{}, 1)
	driver.setCreateFault("*", faultHang, make(chan struct{}), hit)
	done := createAsync(s, owner, CreateRequest{Template: "base"})
	waitSignal(t, hit, "the create")
	if err := s.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := waitCreated(t, done); !errors.Is(err, ErrRuntime) || errors.Is(err, ErrCreateTimeout) {
		t.Fatal(err)
	}

	release := make(chan struct{})
	driver.setCreateFault("*", faultDeaf, release, hit)
	done = createAsync(s, owner, CreateRequest{Template: "base"})
	waitSignal(t, hit, "the second create")
	limited, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	stopped := make(chan error, 1)
	go func() { stopped <- s.Shutdown(limited) }()
	if err := waitErr(t, stopped, "Shutdown"); err != nil {
		t.Fatal(err)
	}
	close(release)
	_, _ = waitCreated(t, done) // before the database closes
}

// The driver without the capability has no limit: its test clock would panic on a timer.
func TestDeadline_OnlyForDriversThatOptIn(t *testing.T) {
	s, _, owner, _, _ := fixture(t)
	s.cfg.Templates[0].WarmPool = 1
	if err := s.FillPool(context.Background()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if _, err := s.Create(context.Background(), owner, CreateRequest{Template: "base"}); err != nil {
			t.Fatal(err)
		}
	}
}
