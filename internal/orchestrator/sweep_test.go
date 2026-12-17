package orchestrator

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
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

const leakA = "sbx_aaaaaaaaaaaaaaaaaaaa"

func orphan(n int) string { return "sbx_" + strings.Repeat("abcdefghijklmnopqrst"[n:n+1], 20) }

// leak creates an instance that nothing knows about.
func leak(t *testing.T, driver *faultDriver, id string) {
	t.Helper()
	if _, err := driver.Driver.Create(context.Background(), runtime.Spec{SandboxID: id, Image: "x"}); err != nil {
		t.Fatal(err)
	}
}

func exists(t *testing.T, driver runtime.Driver, id string) bool {
	t.Helper()
	found, err := driver.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return slices.ContainsFunc(found, func(instance runtime.Instance) bool { return instance.SandboxID == id })
}

// sweepAsync runs one pass in the background.
func sweepAsync(s *Service) <-chan error {
	done := make(chan error, 1)
	go func() { done <- s.Sweep(context.Background()) }()
	return done
}

// clean runs a pass that must complete, and removes a leak each time to show that it does something.
func clean(t *testing.T, s *Service, driver *faultDriver) {
	t.Helper()
	leak(t, driver, leakA)
	if err := waitErr(t, sweepAsync(s), "Sweep"); err != nil {
		t.Fatal(err)
	}
	if exists(t, driver, leakA) {
		t.Fatal("the leak is still there")
	}
}

// T7, T9: whatever starts or finishes while a pass runs is left alone. Each case runs just before and
// just after the pass lists the resources.
func TestSweep_WhatStartsDuringAPassIsKept(t *testing.T) {
	labels := map[string]string{"cold": "yes"}
	for name, act := range map[string]func(*Service, auth.Principal) (db.Sandbox, error){
		"cold create": func(s *Service, p auth.Principal) (db.Sandbox, error) {
			return s.Create(context.Background(), p, CreateRequest{Template: "base", Labels: labels})
		},
		"handover": func(s *Service, p auth.Principal) (db.Sandbox, error) {
			return s.Create(context.Background(), p, CreateRequest{Template: "base"})
		},
		"pool fill": func(s *Service, _ auth.Principal) (db.Sandbox, error) {
			s.cfg.Templates[0].WarmPool++
			err := s.FillPool(context.Background())
			members := s.pool["base"]
			return db.Sandbox{ID: members[len(members)-1].SandboxID}, err
		},
	} {
		for _, before := range []bool{true, false} {
			t.Run(fmt.Sprint(name, ", before the list: ", before), func(t *testing.T) {
				s, driver, owner, _, _ := auditFixture(t)
				s.cfg.Templates[0].WarmPool = 1
				if err := s.FillPool(context.Background()); err != nil {
					t.Fatal(err)
				}
				member := s.pool["base"][0].SandboxID
				var row db.Sandbox
				hook := func() {
					var err error
					if row, err = act(s, owner); err != nil {
						t.Error(err)
					}
				}
				if before {
					driver.beforeList = hook
				} else {
					driver.afterList = hook
				}
				clean(t, s, driver)
				if row.ID == "" || !exists(t, driver, row.ID) || !exists(t, driver, member) {
					t.Fatal("the sweep removed something in use")
				}
			})
		}
	}
}

// T9: the owner moves from memory to the database while the sweep reads them. Reading the database
// first would find it in neither.
func TestSweep_OwnerMovesBetweenTheTwoReads(t *testing.T) {
	s, driver, owner, _, _ := auditFixture(t)
	id := createN(t, s, owner, 1)[0].ID
	set := func(state Phase) {
		if _, err := s.store.SQL.Exec("UPDATE sandboxes SET state = ? WHERE id = ?", string(state), id); err != nil {
			t.Error(err)
		}
	}
	set(Failed) // until the handover below the only owner is the pool
	s.pool["base"] = []runtime.Instance{{ID: "fake-" + id, SandboxID: id}}
	listed := make(chan struct{})
	driver.afterList = func() {
		s.ownMu.Lock() // the memory read waits here
		close(listed)
	}
	done := sweepAsync(s)
	waitSignal(t, listed, "the list")
	time.Sleep(50 * time.Millisecond) // a pass that reads the database first has done so now
	set(Running)
	delete(s.pool, "base")
	s.ownMu.Unlock()
	if err := waitErr(t, done, "Sweep"); err != nil {
		t.Fatal(err)
	}
	if !exists(t, driver, id) {
		t.Fatal("a handover was swept")
	}
}

// T8, T10, T14: every kind of owner, each with the pass at the moment when only that one protects it.
func TestSweep_EveryOwnerProtects(t *testing.T) {
	ctx := context.Background()
	inside := func(t *testing.T, s *Service, driver *faultDriver, act func() error) {
		t.Helper()
		swept := false
		driver.created = func(id string) {
			driver.created = nil
			if err := s.Sweep(ctx); err != nil {
				t.Error(err)
			}
			if swept = exists(t, driver, id); !swept {
				t.Error("removed while it was being created")
			}
		}
		if err := act(); err != nil || !swept {
			t.Fatal(swept, err)
		}
	}
	t.Run("create", func(t *testing.T) {
		s, driver, owner, _, _ := auditFixture(t)
		inside(t, s, driver, func() error { createN(t, s, owner, 1); return nil })
	})
	t.Run("fill and member", func(t *testing.T) {
		s, driver, _, _, _ := auditFixture(t)
		s.cfg.Templates[0].WarmPool = 1
		inside(t, s, driver, func() error { return s.FillPool(ctx) })
		clean(t, s, driver)
		if s.PoolAvailable()["base"] != 1 || instances(t, driver) != 1 {
			t.Fatal("a pool member was swept")
		}
	})
	t.Run("handover before it has a record", func(t *testing.T) {
		s, driver, owner, _, _ := auditFixture(t)
		s.cfg.Templates[0].WarmPool = 1
		if err := s.FillPool(ctx); err != nil {
			t.Fatal(err)
		}
		plan, err := resolve(s.cfg, CreateRequest{Template: "base"})
		if err != nil {
			t.Fatal(err)
		}
		c, ok := s.acquirePool(plan, owner.ID)
		if !ok {
			t.Fatal("no member")
		}
		clean(t, s, driver)
		if !exists(t, driver, c.id) {
			t.Fatal("a handover was swept")
		}
	})
	t.Run("abandoned create and fill", func(t *testing.T) {
		for _, fill := range []bool{false, true} {
			s, driver, owner, _, clock := auditFixture(t)
			s.cfg.Templates[0].WarmPool = 1
			release, made := make(chan struct{}), make(chan string, 1)
			driver.created = func(id string) { made <- id; <-release }
			deadline, done := createDeadline, make(chan error, 1)
			go func() {
				if fill {
					done <- s.FillPool(ctx)
					return
				}
				_, err := s.Create(ctx, owner, CreateRequest{Template: "base", Labels: map[string]string{"a": "b"}})
				done <- err
			}()
			if fill {
				deadline = fillDeadline
			}
			id := <-made
			expire(t, clock, deadline, 1)
			if err := waitErr(t, done, "the create"); !errors.Is(err, ErrCreateTimeout) {
				t.Fatal(err)
			}
			clean(t, s, driver)
			if !exists(t, driver, id) || driver.destroyCallCount("fake-"+id) != 0 {
				t.Fatal("removed although its create has not stopped")
			}
			close(release)
			eventually(t, "the late instance removed", func() bool { return claimsLeft(s) == 0 && instances(t, driver) == 0 })
		}
	})
	t.Run("running destroys", func(t *testing.T) {
		s, driver, owner, _, _ := auditFixture(t)
		s.cfg.Templates[0].WarmPool = 1
		row := createN(t, s, owner, 1)[0]
		if err := s.FillPool(ctx); err != nil {
			t.Fatal(err)
		}
		member := s.pool["base"][0].ID
		release, hit := make(chan struct{}), make(chan struct{}, 2)
		driver.setDestroyFault(row.ContainerID.String, faultDeaf, release, hit)
		driver.setDestroyFault(member, faultDeaf, release, hit)
		done := make(chan error, 2)
		go func() { done <- s.Destroy(ctx, owner, row.ID, "api") }()
		go func() { done <- s.drainPool(ctx) }()
		waitSignal(t, hit, "the first destroy")
		waitSignal(t, hit, "the second destroy")
		clean(t, s, driver)
		if driver.destroyCallCount(row.ContainerID.String) != 1 || driver.destroyCallCount(member) != 1 {
			t.Fatal("the sweep worked beside a running destroy")
		}
		close(release)
		if err := errors.Join(waitErr(t, done, "destroy"), waitErr(t, done, "drain")); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a destroy that failed and will be retried", func(t *testing.T) {
		s, driver, owner, _, _ := auditFixture(t)
		row := createN(t, s, owner, 1)[0]
		driver.setDestroyFault(row.ContainerID.String, faultFail, nil, nil)
		if err := s.Destroy(ctx, owner, row.ID, "api"); err == nil {
			t.Fatal("fixture")
		}
		clean(t, s, driver)
		if driver.destroyCallCount(row.ContainerID.String) != 1 {
			t.Fatal("the sweep took over a destroy with a record")
		}
	})
	t.Run("the same for a pool member, which has no record", func(t *testing.T) {
		s, driver, _, _, _ := auditFixture(t)
		s.cfg.Templates[0].WarmPool = 1
		if err := s.FillPool(ctx); err != nil {
			t.Fatal(err)
		}
		member := s.pool["base"][0].ID
		driver.setDestroyFault(member, faultFail, nil, nil)
		if err := s.drainPool(ctx); err == nil {
			t.Fatal("fixture")
		}
		clean(t, s, driver)
		if driver.destroyCallCount(member) != 1 || instances(t, driver) != 1 {
			t.Fatal("the sweep took over a destroy that waits for its retry")
		}
	})
}

// sweepingHelper adds the sweep to the driver of the snapshot tests.
type sweepingHelper struct {
	*helperFake
	onList, onExec func()
}

func (d *sweepingHelper) ListManaged(ctx context.Context) (result runtime.Managed, err error) {
	if act := d.onList; act != nil {
		d.onList = nil
		act()
	}
	found, err := d.List(ctx)
	for _, instance := range found {
		result.SandboxIDs = append(result.SandboxIDs, instance.SandboxID)
	}
	return result, err
}

func (d *sweepingHelper) Reclaim(ctx context.Context, id string, allow func(context.Context) error) ([]string, error) {
	if err := allow(ctx); err != nil {
		return nil, err
	}
	return []string{"container"}, d.Destroy(ctx, "fake-"+id)
}

func (d *sweepingHelper) Exec(ctx context.Context, id string, request runtime.ExecRequest) (runtime.ExecSession, error) {
	if act := d.onExec; act != nil {
		d.onExec = nil
		act()
	}
	return d.helperFake.Exec(ctx, id, request)
}

// T15: a pass during a restore, and a restore during a pass.
func TestSweep_SnapshotRestore(t *testing.T) {
	s, d, p, _, source, _ := snapshotFixture(t)
	ctx := context.Background()
	d.script = fake.Script{Stdout: []byte("workspace-bytes")}
	snap, err := s.CreateSnapshot(ctx, p, source.ID)
	if err != nil {
		t.Fatal(err)
	}
	d.script = fake.Script{}
	swept := false
	driver := &sweepingHelper{helperFake: d}
	s.driver = driver
	driver.onExec = func() {
		if _, err := d.Create(ctx, runtime.Spec{SandboxID: leakA, Image: "x"}); err != nil {
			t.Error(err)
		}
		if err := s.Sweep(ctx); err != nil {
			t.Error(err)
		}
		swept = !exists(t, d, leakA)
	}
	row, err := s.Create(ctx, p, CreateRequest{Template: "base", FromSnapshot: snap.ID})
	if err != nil || !swept {
		t.Fatal(swept, err)
	}
	driver.onList = func() {
		second, err := s.Create(ctx, p, CreateRequest{Template: "base", FromSnapshot: snap.ID})
		if err != nil {
			t.Error(err)
		}
		source = second
	}
	if err = s.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	if !exists(t, d, row.ID) || !exists(t, d, source.ID) {
		t.Fatal("a restore was swept")
	}
}

// T11: an owner that cannot be read is not a missing owner.
func TestSweep_DatabaseErrorDeletesNothing(t *testing.T) {
	for _, when := range []string{"before", "immediately before the delete"} {
		s, driver, _, _, clock := auditFixture(t)
		flaky := withFlakyDB(t, s)
		leak(t, driver, leakA)
		fail := func() { flaky.down.Store(true) }
		if when == "before" {
			driver.afterList = fail
		} else {
			driver.beforeAllow = func(string) { fail() }
		}
		if err := s.Sweep(context.Background()); !errors.Is(err, errInjectedDB) {
			t.Fatal(when, err)
		}
		if !exists(t, driver, leakA) {
			t.Fatal(when, "removed without knowing the owner")
		}
		driver.afterList, driver.beforeAllow = nil, nil
		flaky.down.Store(false)
		clock.Advance(time.Minute)
		if err := s.Sweep(context.Background()); err != nil || exists(t, driver, leakA) {
			t.Fatal(when, err)
		}
	}
}

// The second check looks at memory and the database, immediately before the delete.
func TestSweep_OwnerFoundBeforeTheDelete(t *testing.T) {
	for _, where := range []string{"memory", "database"} {
		s, driver, owner, _, _ := auditFixture(t)
		var log bytes.Buffer
		s.WithLogger(slog.New(slog.NewTextHandler(&log, nil)))
		id := createN(t, s, owner, 1)[0].ID
		set := func(state Phase) {
			if _, err := s.store.SQL.Exec("UPDATE sandboxes SET state = ? WHERE id = ?", string(state), id); err != nil {
				t.Error(err)
			}
		}
		set(Failed)
		driver.beforeAllow = func(string) { // cannot happen; the check exists for a bug like this
			if where == "memory" {
				s.claimID(id, owner.ID)
			} else {
				set(Creating)
			}
		}
		if err := s.Sweep(context.Background()); !errors.Is(err, errOwned) {
			t.Fatal(where, err)
		}
		if !exists(t, driver, id) || !strings.Contains(log.String(), "level=ERROR") {
			t.Fatal(where, log.String())
		}
	}
}

// T12
func TestSweep_ListErrorDeletesNothing(t *testing.T) {
	s, driver, _, _, _ := auditFixture(t)
	leak(t, driver, leakA)
	driver.listErr = errors.New("injected list failure")
	driver.managed.SandboxIDs = []string{leakA}
	if err := s.Sweep(context.Background()); !errors.Is(err, driver.listErr) || !exists(t, driver, leakA) {
		t.Fatal(err)
	}
	driver.listErr = nil
	driver.managed.Truncated = true // what was listed is removed, but the pass is not complete
	if err := s.Sweep(context.Background()); err == nil || exists(t, driver, leakA) || s.sweep.dirtySince.IsZero() {
		t.Fatal(err)
	}
}

// T13
func TestSweep_UndeterminedResourcesAreReportedOnce(t *testing.T) {
	s, driver, _, _, clock := auditFixture(t)
	var log bytes.Buffer
	s.WithLogger(slog.New(slog.NewTextHandler(&log, nil)))
	unclear := orphan(1)
	leak(t, driver, unclear)
	driver.managed.Undetermined = []string{unclear}
	for range 3 {
		clean(t, s, driver)
		clock.Advance(sweepGrace)
	}
	if !exists(t, driver, unclear) || strings.Count(log.String(), unclear) != 1 || !s.Healthy() {
		t.Fatal(log.String())
	}
}

// T20, the part of the sweep.
func TestSweep_WaitsForDoctor(t *testing.T) {
	s, driver, _, _, _ := auditFixture(t)
	running := errors.New("doctor is running")
	listed := 0
	s.WithDoctorCheck(func() error {
		if driver.listCount() != listed+1 {
			t.Error("asked before the list: a test sandbox could be in it")
		}
		listed++
		return running
	})
	leak(t, driver, leakA)
	if err := s.Sweep(context.Background()); !errors.Is(err, running) || !exists(t, driver, leakA) {
		t.Fatal(err)
	}
	running = nil
	if err := s.Sweep(context.Background()); err != nil || exists(t, driver, leakA) {
		t.Fatal(err)
	}
}

// T14: four removals that hang for good give their places back after 20 seconds.
func TestSweep_FourStuckDeletesDoNotStopTheOthers(t *testing.T) {
	s, driver, owner, _, clock := auditFixture(t)
	ctx := context.Background()
	s.cfg.Limits.MaxSandboxes = 2 // lower than the number of stuck removals
	ttl := int64(10)
	expired, err := s.Create(ctx, owner, CreateRequest{Template: "base", TTLSeconds: &ttl})
	if err != nil {
		t.Fatal(err)
	}
	release, hit := make(chan struct{}), make(chan struct{}, 8)
	for i := range 4 {
		leak(t, driver, orphan(i))
		driver.setDestroyFault("fake-"+orphan(i), faultDeaf, release, hit)
	}
	leak(t, driver, orphan(4))
	done := sweepAsync(s)
	for range 4 {
		waitSignal(t, hit, "a stuck removal")
	}
	if !exists(t, driver, orphan(4)) {
		t.Fatal("more than four at once")
	}
	clock.Advance(destroyTimeout)
	if err = s.Reap(ctx); err != nil {
		t.Fatal("stuck removals hold up the reaper:", err)
	}
	waitState(t, s, expired.ID, Expired)
	if err = waitErr(t, done, "the pass"); err == nil || !strings.Contains(err.Error(), "4 of 5") {
		t.Fatal(err)
	}
	if exists(t, driver, orphan(4)) || exists(t, driver, expired.ID) {
		t.Fatal("the fifth leak or the expired sandbox is still there")
	}
	if !s.Healthy() {
		t.Fatal("unhealthy after 20 seconds instead of 4 minutes")
	}
	// The next pass finds new leaks and starts no second call for the stuck ones.
	leak(t, driver, orphan(5))
	if err = waitErr(t, sweepAsync(s), "the next pass"); err == nil || exists(t, driver, orphan(5)) {
		t.Fatal(err)
	}
	for i := range 4 {
		if n := driver.destroyCallCount("fake-" + orphan(i)); n != 1 {
			t.Fatalf("%d calls for one stuck removal", n)
		}
	}
	clock.Advance(sweepGrace)
	if s.Healthy() {
		t.Fatal("healthy although leaks stay")
	}
	close(release)
	eventually(t, "the calls returned", func() bool { return inFlight(s) == 0 })
	if err = waitErr(t, sweepAsync(s), "the last pass"); err != nil || instances(t, driver) != 0 || !s.Healthy() {
		t.Fatal(err)
	}
}

func TestSweep_LimitOnStuckDeletes(t *testing.T) {
	s, driver, _, _, _ := auditFixture(t)
	for i := range maxStuckReclaims {
		s.destroys.attempts[fmt.Sprint(i)] = &destroyAttempt{sweep: true, isLate: true, cancel: func() {}, done: make(chan struct{})}
	}
	leak(t, driver, leakA)
	if err := s.Sweep(context.Background()); !errors.Is(err, errReclaimStuck) || !exists(t, driver, leakA) {
		t.Fatal(err)
	}
	delete(s.destroys.attempts, "0")
	if err := s.Sweep(context.Background()); err != nil || exists(t, driver, leakA) {
		t.Fatal(err)
	}
}

// T18: health turns once, after four minutes, and the failed ones go last.
func TestSweep_HealthAndOrder(t *testing.T) {
	s, driver, _, _, clock := auditFixture(t)
	ctx := context.Background()
	for i := range 5 {
		leak(t, driver, orphan(i))
		driver.setDestroyFault("fake-"+orphan(i), faultFail, nil, nil)
	}
	var mu sync.Mutex
	var order []string
	full := make(chan struct{})
	// The first removals wait for each other, so these are the ones that the pass started first.
	driver.beforeAllow = func(id string) {
		mu.Lock()
		order = append(order, id)
		if len(order) == sweepWorkers {
			close(full)
		}
		wait := full
		mu.Unlock()
		<-wait
	}
	for elapsed := time.Duration(0); elapsed <= 10*time.Minute; elapsed += 20 * time.Second {
		if elapsed%time.Minute == 0 {
			order, full = nil, make(chan struct{})
			good := orphan(6 + int(elapsed/time.Minute))
			leak(t, driver, good)
			if err := s.Sweep(ctx); err == nil || exists(t, driver, good) {
				t.Fatal(elapsed, err)
			}
			if elapsed > 0 && !slices.Contains(order[:sweepWorkers], good) {
				t.Fatalf("a new leak waits behind failed ones: %q", order)
			}
		}
		if err := s.Reap(ctx); err != nil {
			t.Fatal(err)
		}
		if want := elapsed <= sweepGrace; s.Healthy() != want {
			t.Fatalf("healthy is %t after %s", !want, elapsed)
		}
		clock.Advance(20 * time.Second)
	}
	for i := range 5 {
		driver.setDestroyFault("fake-"+orphan(i), faultNone, nil, nil)
	}
	if err := s.Sweep(ctx); err != nil || !s.Healthy() || instances(t, driver) != 0 {
		t.Fatal(err)
	}
}

// A creating row that nothing creates any more, which no known path leaves behind.
func TestSweep_EndsForgottenCreatingRow(t *testing.T) {
	s, driver, owner, _, clock := auditFixture(t)
	ctx := context.Background()
	rows := createN(t, s, owner, 2)
	if _, err := s.store.SQL.Exec("UPDATE sandboxes SET state = 'creating'"); err != nil {
		t.Fatal(err)
	}
	c := s.claimID(rows[1].ID, owner.ID)
	clock.Advance(createDeadline)
	if err := s.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	assertRow(t, s, rows[0].ID, Creating, "")
	clock.Advance(time.Second)
	if err := s.Sweep(ctx); err != nil {
		t.Fatal(err)
	}
	assertRow(t, s, rows[0].ID, Failed, "create_timeout")
	assertRow(t, s, rows[1].ID, Creating, "")
	if exists(t, driver, rows[0].ID) || !exists(t, driver, rows[1].ID) {
		t.Fatal("the wrong one was removed")
	}
	s.release(c)
}

// T16: Maintain runs the sweep every minute and after a failed create, and ends it.
func TestSweep_Loop(t *testing.T) {
	s, driver, owner, _, clock := auditFixture(t)
	ctx, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { defer close(stopped); s.Maintain(ctx, slog.New(slog.DiscardHandler)) }()
	for i := range 2 {
		leak(t, driver, orphan(i))
		expire(t, clock, sweepInterval, 1)
		eventually(t, "the leak removed", func() bool { return !exists(t, driver, orphan(i)) })
	}
	driver.setCreateFault("*", faultReplyLost, nil, nil)
	if _, err := s.Create(ctx, owner, CreateRequest{Template: "base"}); err == nil {
		t.Fatal("fixture")
	}
	eventually(t, "the sweep after a failed create", func() bool { return instances(t, driver) == 0 })

	// A list that hangs holds up neither the reaper nor the end.
	driver.setCreateFault("*", faultNone, nil, nil)
	row := createN(t, s, owner, 1)[0]
	hung := make(chan struct{})
	driver.mu.Lock()
	driver.listHang = hung
	driver.mu.Unlock()
	expire(t, clock, sweepInterval, 1)
	waitSignal(t, hung, "the hung list")
	clock.Advance(time.Hour)
	expire(t, clock, time.Second, 1) // the reaper
	waitState(t, s, row.ID, Expired)
	stop()
	waitSignal(t, stopped, "Maintain")
}

// T19: nothing changes for a driver that does not opt in.
func TestSweep_OnlyForDriversThatOptIn(t *testing.T) {
	s, _, _, _, _ := auditFixture(t)
	plain := fake.New()
	s.driver = plain
	if _, err := plain.Create(context.Background(), runtime.Spec{SandboxID: leakA, Image: "x"}); err != nil {
		t.Fatal(err)
	}
	s.WithDoctorCheck(func() error { t.Error("asked"); return nil })
	if err := s.Sweep(context.Background()); err != nil || !exists(t, plain, leakA) {
		t.Fatal(err)
	}
	s.maintainSweep(context.Background(), nil) // returns at once
}

// Random creates, cancelled creates, fills, evictions, handovers and destroys beside sweeps that never
// pause. A sandbox must exist until it is destroyed, and at the end nothing may be left.
func TestSweep_RandomLoad(t *testing.T) {
	s, driver, owner, _, _ := auditFixture(t)
	seed := uint64(time.Now().UnixNano()) // #nosec G115 -- any seed will do.
	t.Logf("seed %d", seed)
	s.cfg.Limits.MaxSandboxes, s.cfg.Limits.MaxSandboxesPerKey = 8, 8
	s.cfg.Templates[0].WarmPool = 2
	ctx, stop := context.WithTimeout(context.Background(), 3*time.Second)
	defer stop()
	var background, workers sync.WaitGroup
	for _, act := range []func(context.Context) error{s.Sweep, s.Sweep, s.FillPool, s.reapPass} {
		background.Go(func() {
			for ctx.Err() == nil {
				if err := act(ctx); errors.Is(err, errOwned) {
					t.Error(err)
				}
			}
		})
	}
	var mu sync.Mutex
	made := 0
	for worker := range uint64(6) {
		random := rand.New(rand.NewPCG(seed, worker)) // #nosec G404 -- a test schedule.
		workers.Go(func() {
			for ctx.Err() == nil {
				request := CreateRequest{Template: "base"}
				if random.IntN(2) == 0 {
					request.Labels = map[string]string{"cold": "yes"}
				}
				createCtx, cancel := context.WithCancel(context.Background())
				if random.IntN(3) == 0 {
					time.AfterFunc(time.Duration(random.IntN(1000))*time.Microsecond, cancel)
				}
				row, err := s.Create(createCtx, owner, request)
				if err != nil {
					cancel()
					continue
				}
				mu.Lock()
				made++
				mu.Unlock()
				time.Sleep(time.Duration(random.IntN(5)) * time.Millisecond)
				if !exists(t, driver, row.ID) {
					t.Errorf("%s disappeared while it was running", row.ID)
				}
				_ = s.Destroy(context.Background(), owner, row.ID, "api")
				cancel()
			}
		})
	}
	workers.Wait()
	background.Wait()
	if err := errors.Join(s.drainPool(context.Background()), s.Reap(context.Background()), s.Sweep(context.Background())); err != nil {
		t.Fatal(err)
	}
	if made == 0 || instances(t, driver) != 0 || claimsLeft(s) != 0 || len(s.unrecordedDestroys()) != 0 {
		t.Fatalf("%d creates, %d instances and %d claims left", made, instances(t, driver), claimsLeft(s))
	}
	t.Logf("%d creates", made)
}
