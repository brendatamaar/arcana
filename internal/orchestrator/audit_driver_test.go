package orchestrator

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync"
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

func waitSignal(t *testing.T, ch <-chan struct{}, label string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatalf("hook %q did not fire within 5s (test refuses to hang)", label)
	}
}

func waitErr(t *testing.T, ch <-chan error, label string) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(5 * time.Second):
		t.Fatalf("operation %q did not finish within 5s (test refuses to hang)", label)
		return nil
	}
}

// faultMode controls injected runtime.Driver behavior for audit and trace-replay tests.
type faultMode uint8

const (
	faultNone faultMode = iota
	faultFail
	faultReplyLost
	faultHang
	// faultDeaf hangs like faultHang but ignores cancellation.
	faultDeaf
)

// faultDriver wraps *fake.Driver with deterministic hang, fail, and reply-lost injection
// for Create and Destroy, plus optional hooks for concurrency synchronization (no sleeps).
type faultDriver struct {
	*fake.Driver
	mu           sync.Mutex
	createMode   map[string]faultMode
	destroyMode  map[string]faultMode
	createGate   map[string]chan struct{}
	destroyGate  map[string]chan struct{}
	createHit    map[string]chan struct{}
	destroyHit   map[string]chan struct{}
	onDestroyPre func(ctx context.Context, id string)
	onCreate     func(id string)
	onExecPre    func(ctx context.Context, id string, req runtime.ExecRequest)
	execCalls    int
	destroyCalls map[string]int

	// created runs inside Create when the instance exists and before anyone knows about it.
	created func(id string)
	// For the sweep: what ListManaged adds or returns, and hooks before and after the list and before
	// each ownership check.
	managed     runtime.Managed
	listErr     error
	lists       int
	beforeList  func()
	afterList   func()
	listHang    chan struct{} // if set, ListManaged signals it and waits for its context
	beforeAllow func(sandboxID string)
}

// ListManaged and Reclaim opt in to the create deadline and the sweep, like the Docker driver.
func (d *faultDriver) ListManaged(ctx context.Context) (runtime.Managed, error) {
	d.mu.Lock()
	result, err, before, after := d.managed, d.listErr, d.beforeList, d.afterList
	hang := d.listHang
	d.lists++
	d.mu.Unlock()
	if hang != nil {
		hang <- struct{}{}
		<-ctx.Done()
		return runtime.Managed{}, ctx.Err()
	}
	if before != nil {
		before()
	}
	found, listErr := d.List(ctx)
	if err = errors.Join(err, listErr); err != nil {
		return runtime.Managed{}, err
	}
	for _, instance := range found {
		if !slices.Contains(result.Undetermined, instance.SandboxID) {
			result.SandboxIDs = append(result.SandboxIDs, instance.SandboxID)
		}
	}
	if after != nil {
		after()
	}
	return result, nil
}

func (d *faultDriver) Reclaim(ctx context.Context, sandboxID string, allow func(context.Context) error) ([]string, error) {
	d.mu.Lock()
	before := d.beforeAllow
	d.mu.Unlock()
	if before != nil {
		before(sandboxID)
	}
	if err := allow(ctx); err != nil {
		return nil, err
	}
	if err := d.Destroy(ctx, "fake-"+sandboxID); err != nil {
		return nil, err
	}
	return []string{"container"}, nil
}

func (d *faultDriver) listCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.lists
}

func newFaultDriver() *faultDriver {
	return &faultDriver{
		Driver:      fake.New(),
		createMode:  make(map[string]faultMode),
		destroyMode: make(map[string]faultMode),
		createGate:  make(map[string]chan struct{}),
		destroyGate: make(map[string]chan struct{}),
		createHit:   make(map[string]chan struct{}),
		destroyHit:  make(map[string]chan struct{}),

		destroyCalls: make(map[string]int),
	}
}

func (d *faultDriver) setCreateFault(sandboxID string, mode faultMode, gate, hit chan struct{}) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.createMode[sandboxID] = mode
	if gate != nil {
		d.createGate[sandboxID] = gate
	}
	if hit != nil {
		d.createHit[sandboxID] = hit
	}
}

func (d *faultDriver) setDestroyFault(instanceID string, mode faultMode, gate, hit chan struct{}) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.destroyMode[instanceID] = mode
	if gate != nil {
		d.destroyGate[instanceID] = gate
	}
	if hit != nil {
		d.destroyHit[instanceID] = hit
	}
}

func (d *faultDriver) Create(ctx context.Context, spec runtime.Spec) (runtime.Instance, error) {
	d.mu.Lock()
	mode := d.createMode[spec.SandboxID]
	if mode == faultNone {
		mode = d.createMode["*"]
	}
	gate := d.createGate[spec.SandboxID]
	if gate == nil {
		gate = d.createGate["*"]
	}
	hit := d.createHit[spec.SandboxID]
	if hit == nil {
		hit = d.createHit["*"]
	}
	pre := d.onCreate
	d.mu.Unlock()

	if pre != nil {
		pre(spec.SandboxID)
	}

	if hit != nil {
		select {
		case hit <- struct{}{}:
		default:
		}
	}

	switch mode {
	case faultFail:
		return runtime.Instance{}, errors.New("injected create failure")
	case faultReplyLost:
		if _, err := d.Driver.Create(ctx, spec); err != nil {
			return runtime.Instance{}, err
		}
		return runtime.Instance{}, errors.New("injected create reply lost")
	case faultHang:
		select {
		case <-ctx.Done():
			return runtime.Instance{}, ctx.Err()
		case <-gate:
			return d.Driver.Create(ctx, spec)
		}
	case faultDeaf:
		<-gate
		return d.Driver.Create(context.WithoutCancel(ctx), spec)
	default:
		instance, err := d.Driver.Create(ctx, spec)
		d.mu.Lock()
		made := d.created
		d.mu.Unlock()
		if err == nil && made != nil {
			made(spec.SandboxID)
		}
		return instance, err
	}
}

func (d *faultDriver) Destroy(ctx context.Context, id string) error {
	d.mu.Lock()
	mode := d.destroyMode[id]
	if mode == faultNone {
		mode = d.destroyMode["*"]
	}
	gate := d.destroyGate[id]
	if gate == nil {
		gate = d.destroyGate["*"]
	}
	hit := d.destroyHit[id]
	if hit == nil {
		hit = d.destroyHit["*"]
	}
	pre := d.onDestroyPre
	d.destroyCalls[id]++
	d.mu.Unlock()

	if pre != nil {
		pre(ctx, id)
	}
	if hit != nil {
		select {
		case hit <- struct{}{}:
		default:
		}
	}

	switch mode {
	case faultFail:
		return errors.New("injected destroy failure")
	case faultReplyLost:
		if err := d.Driver.Destroy(ctx, id); err != nil {
			return err
		}
		return errors.New("injected destroy reply lost")
	case faultHang:
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-gate:
			return d.Driver.Destroy(ctx, id)
		}
	case faultDeaf:
		<-gate
		return d.Driver.Destroy(context.WithoutCancel(ctx), id)
	default:
		return d.Driver.Destroy(ctx, id)
	}
}

func (d *faultDriver) Exec(ctx context.Context, id string, req runtime.ExecRequest) (runtime.ExecSession, error) {
	d.mu.Lock()
	d.execCalls++
	pre := d.onExecPre
	d.mu.Unlock()
	if pre != nil {
		pre(ctx, id, req)
	}
	return d.Driver.Exec(ctx, id, req)
}

func (d *faultDriver) destroyCallCount(id string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.destroyCalls[id]
}

func (d *faultDriver) execCallCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.execCalls
}

// hookClock is an injectable Clock that supports deterministic Now() callbacks and timer control.
type hookClock struct {
	mu     sync.Mutex
	at     time.Time
	onNow  func(time.Time)
	timers []*auditTimer
}

type auditTimer struct {
	ch    chan time.Time
	after time.Duration
}

func (t *auditTimer) Chan() <-chan time.Time { return t.ch }
func (t *auditTimer) Stop()                  {}

func newHookClock(start time.Time) *hookClock {
	return &hookClock{at: start}
}

func (c *hookClock) Now() time.Time {
	c.mu.Lock()
	t := c.at
	fn := c.onNow
	c.mu.Unlock()
	if fn != nil {
		fn(t)
	}
	return t
}

func (c *hookClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.at = c.at.Add(d)
	c.mu.Unlock()
}

func (c *hookClock) NewTimer(d time.Duration) Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &auditTimer{ch: make(chan time.Time, 1), after: d}
	c.timers = append(c.timers, t)
	return t
}

// fireDue fires the pending timers of one interval; their loops then register new ones.
func (c *hookClock) fireDue(after time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.timers = slices.DeleteFunc(c.timers, func(timer *auditTimer) bool {
		if timer.after != after {
			return false
		}
		timer.ch <- c.at
		return true
	})
}
