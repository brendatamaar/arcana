package orchestrator

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/brendatamaar/arcana/internal/audit"
	"github.com/brendatamaar/arcana/internal/auth"
	"github.com/brendatamaar/arcana/internal/config"
	"github.com/brendatamaar/arcana/internal/events"
	"github.com/brendatamaar/arcana/internal/ids"
	"github.com/brendatamaar/arcana/internal/runtime"
	"github.com/brendatamaar/arcana/internal/store"
	"github.com/brendatamaar/arcana/internal/store/db"
)

// Domain failures are mapped to wire errors only by the API boundary.
var (
	ErrInvalid    = errors.New("invalid sandbox request")
	ErrTemplate   = errors.New("invalid template")
	ErrNotFound   = errors.New("sandbox not found")
	ErrNotRunning = errors.New("sandbox not running")
	ErrQuota      = errors.New("sandbox quota exceeded")
	ErrRuntime    = errors.New("runtime unavailable")
	ErrExecLimit  = errors.New("exec concurrency limit reached")
	ErrPath       = errors.New("invalid sandbox path")
	// ErrNotStarted means that the runtime did not answer before the command was started, so it never
	// ran and the sandbox stays. Callers may repeat it.
	ErrNotStarted = fmt.Errorf("%w: the command did not start", ErrRuntime)
)

// Clock supplies timestamps to the orchestration shell.
type Clock interface {
	Now() time.Time
	NewTimer(time.Duration) Timer
}

// Timer is owned and stopped by the operation that creates it.
type Timer interface {
	Chan() <-chan time.Time
	Stop()
}
type systemTimer struct{ timer *time.Timer }

func (t systemTimer) Chan() <-chan time.Time { return t.timer.C }
func (t systemTimer) Stop()                  { t.timer.Stop() }

// SystemClock uses UTC wall time.
type SystemClock struct{}

// Now returns UTC wall time.
func (SystemClock) Now() time.Time { return time.Now().UTC() }

// NewTimer schedules a monotonic production deadline.
func (SystemClock) NewTimer(d time.Duration) Timer { return systemTimer{time.NewTimer(d)} }

// Service owns persistence and runtime effects; reservations are atomic in SQLite.
type Service struct {
	audit       *audit.Writer
	ownMu       sync.Mutex // guards pool and claims, so an instance can move between them in one step
	fillGate    chan struct{}
	pool        map[string][]runtime.Instance
	claims      map[string]*claim
	store       *store.Store
	driver      runtime.Driver
	cfg         config.Config
	clock       Clock
	createGate  chan struct{}
	execMu      sync.Mutex
	activeExecs map[string]int
	// diskChecks holds the failures, time limit and next time of the disk checks of each sandbox that
	// has any. Only Watch uses it.
	diskChecks map[string]watchState
	snaps      snapshotState
	destroys   destroyRegistry
	sweep      sweepState
	events     *events.Bus
	tails      *events.Tails
	startup    startupLimits
	logger     *slog.Logger
}

// New constructs an orchestrator with independent operator configuration.
func New(database *store.Store, driver runtime.Driver, cfg config.Config, clock Clock, writers ...*audit.Writer) *Service {
	cfg.Network.ProxyDNS = slices.Clone(cfg.Network.ProxyDNS)
	cfg.Network.Presets = maps.Clone(cfg.Network.Presets)
	for name, hosts := range cfg.Network.Presets {
		cfg.Network.Presets[name] = slices.Clone(hosts)
	}
	cfg.Templates = slices.Clone(cfg.Templates)
	for i := range cfg.Templates {
		cfg.Templates[i].Env = maps.Clone(cfg.Templates[i].Env)
	}
	cfg.Limits.Files.AllowedRoots = slices.Clone(cfg.Limits.Files.AllowedRoots)
	var recorder *audit.Writer
	if len(writers) > 0 {
		recorder = writers[0]
	}
	return &Service{audit: recorder, store: database, driver: driver, cfg: cfg, clock: clock, createGate: make(chan struct{}, 1), fillGate: make(chan struct{}, 1), activeExecs: make(map[string]int), diskChecks: make(map[string]watchState), pool: make(map[string][]runtime.Instance), claims: make(map[string]*claim), snaps: snapshotState{pendingOwner: make(map[string]int)}, destroys: newDestroyRegistry(), sweep: newSweepState(), startup: defaultStartupLimits, logger: slog.New(slog.DiscardHandler)}
}

// WithLogger sets where startup reports what it could not finish. Call it before Reconcile.
func (s *Service) WithLogger(logger *slog.Logger) { s.logger = logger }

// Create reserves quota before starting the instance and persists every outcome.
// With FromSnapshot set it also restores the snapshot into /workspace; a failed restore
// destroys the sandbox instead of returning a partially populated one.
func (s *Service) Create(ctx context.Context, principal auth.Principal, request CreateRequest) (db.Sandbox, error) {
	if request.FromSnapshot == "" {
		return s.create(ctx, principal, request)
	}
	snap, err := s.GetSnapshot(ctx, principal, request.FromSnapshot)
	if err != nil {
		return db.Sandbox{}, err
	}
	merged, err := fromSnapshot(request, snap)
	if err != nil {
		return db.Sandbox{}, err
	}
	row, err := s.create(ctx, principal, merged)
	if err != nil {
		return db.Sandbox{}, err
	}
	return s.restore(ctx, principal, row, snap)
}

func (s *Service) create(ctx context.Context, principal auth.Principal, request CreateRequest) (db.Sandbox, error) {
	plan, err := resolve(s.cfg, request)
	if err != nil {
		return db.Sandbox{}, err
	}
	id, err := ids.New("sbx")
	if err != nil {
		return db.Sandbox{}, fmt.Errorf("generating sandbox ID: %w", err)
	}
	d := s.startDeadline(ctx, createDeadline)
	defer d.stop()
	select {
	case s.createGate <- struct{}{}:
	case <-d.ctx.Done():
		_, err = d.outcome(d.ctx.Err())
		return db.Sandbox{}, err
	}
	// Restores need a fresh instance whose provenance is recorded, so they bypass the pool.
	var c *claim
	pooled := false
	if plan.snapshot == "" {
		c, pooled = s.acquirePool(plan, principal.ID)
	}
	if !pooled {
		c = s.claimID(id, principal.ID)
	}
	plan.spec.SandboxID = c.id
	plan.source = "cold"
	if pooled {
		plan.source = "pool"
	}
	if plan.snapshot != "" {
		plan.source = "snapshot"
	}
	if !pooled {
		if err := s.makePoolRoom(d, c); err != nil {
			s.release(c)
			<-s.createGate
			_, err = d.outcome(err)
			return db.Sandbox{}, err
		}
	}
	row, err := s.reserve(d.ctx, principal, c, plan)
	if err != nil {
		// Before the gate opens, so a refused member keeps counting as capacity.
		reason, err := d.outcome(err)
		rejected, settleErr := s.refuse(ctx, c, err, reason)
		<-s.createGate
		if rejected != nil {
			cleanupCtx, cancel := context.WithTimeout(d.limit, recordTimeout)
			defer cancel()
			settleErr = rejected.wait(cleanupCtx)
		}
		return db.Sandbox{}, errors.Join(err, settleErr)
	}
	<-s.createGate
	instance := c.instance
	if !pooled {
		created, err := s.runCreate(d, c, plan.spec)
		if err != nil {
			reason, err := d.outcome(fmt.Errorf("%w: creating instance: %w", ErrRuntime, err))
			return db.Sandbox{}, errors.Join(err, s.failCreate(ctx, c, row, reason))
		}
		instance = created.ID
		s.setInstance(c, instance)
	}
	// Cancellation must not discard an already-created instance or leave a stale reservation.
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	result, err := s.transition(finishCtx, row, Created, "", instance)
	if err == nil {
		s.release(c)
		return result, nil
	}
	var attempt *destroyAttempt
	if !s.bounded() {
		attempt = s.releaseInstance(ctx, c)
	} else {
		var settled db.Sandbox
		var settleErr error
		settled, attempt, settleErr = s.settleAndRelease(ctx, c, "create_failed")
		if settled.State == string(Running) {
			return settled, nil // the write did succeed
		}
		err = errors.Join(err, settleErr)
	}
	if attempt != nil {
		err = errors.Join(err, attempt.wait(finishCtx))
	}
	return db.Sandbox{}, err
}

// bounded reports whether the driver opts in to the create deadline and to settling failed database
// writes. Other drivers keep the behaviour they had before.
func (s *Service) bounded() bool {
	_, ok := s.driver.(runtime.Sweeper)
	return ok
}

// refuse ends the claim of a create that got no reservation. A commit that only reported an error
// leaves a row, which must end first. The attempt is nil if there is no instance to destroy yet.
func (s *Service) refuse(ctx context.Context, c *claim, cause error, reason string) (*destroyAttempt, error) {
	if !s.bounded() || errors.Is(cause, ErrQuota) {
		return s.releaseInstance(ctx, c), nil
	}
	_, attempt, err := s.settleAndRelease(ctx, c, reason)
	return attempt, err
}

// failCreate ends a row whose create left no instance, or was abandoned.
func (s *Service) failCreate(ctx context.Context, c *claim, row db.Sandbox, reason string) error {
	if s.bounded() {
		_, _, err := s.settleAndRelease(ctx, c, reason)
		return err
	}
	defer s.release(c)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	_, err := s.transition(ctx, row, CreateFailed, reason, "")
	return err
}

// reserve inserts the creating row, which counts the claim's ID from then on.
func (s *Service) reserve(ctx context.Context, p auth.Principal, c *claim, plan resolved) (db.Sandbox, error) {
	if err := s.admit(ctx, p, c); err != nil {
		return db.Sandbox{}, err
	}
	tx, err := s.store.SQL.BeginTx(ctx, nil)
	if err != nil {
		return db.Sandbox{}, err
	}
	defer func() { _ = tx.Rollback() }()
	q := s.store.Queries.WithTx(tx)
	global, err := q.CountActiveSandboxes(ctx, "")
	if err != nil {
		return db.Sandbox{}, err
	}
	own, err := q.CountActiveSandboxes(ctx, p.ID)
	if err != nil {
		return db.Sandbox{}, err
	}
	if global >= int64(s.cfg.Limits.MaxSandboxes) || own >= int64(s.cfg.Limits.MaxSandboxesPerKey) {
		return db.Sandbox{}, ErrQuota
	}
	now := s.clock.Now()
	keys := make([]string, 0, len(plan.spec.Env))
	for key := range plan.spec.Env {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	envKeys, _ := json.Marshal(keys)
	labels := plan.spec.Labels
	if labels == nil {
		labels = map[string]string{}
	}
	labelData, _ := json.Marshal(labels)
	networkAllow, _ := json.Marshal(plan.spec.NetworkAllow)
	r := plan.spec.Resources
	row, err := q.CreateSandbox(ctx, db.CreateSandboxParams{ID: c.id, OwnerKeyID: p.ID, Template: plan.template, Runtime: s.cfg.Runtime.Label(), State: string(Creating), Source: plan.source, Cpus: sql.NullFloat64{Float64: r.CPUs, Valid: true}, MemoryMb: sql.NullInt64{Int64: r.MemoryMB, Valid: true}, DiskMb: sql.NullInt64{Int64: r.DiskMB, Valid: true}, Pids: sql.NullInt64{Int64: r.PIDs, Valid: true}, NetworkMode: plan.spec.NetworkMode, NetworkAllow: sql.NullString{String: string(networkAllow), Valid: true}, EnvKeys: sql.NullString{String: string(envKeys), Valid: true}, Labels: sql.NullString{String: string(labelData), Valid: true}, CreatedAt: now, ExpiresAt: now.Add(time.Duration(plan.ttl) * time.Second), IdleTimeoutSeconds: plan.idle, LastActivityAt: now, FromSnapshotID: sql.NullString{String: plan.snapshot, Valid: plan.snapshot != ""}})
	if err != nil {
		return db.Sandbox{}, fmt.Errorf("reserving sandbox: %w", err)
	}
	if err = q.RecordSandboxTransition(ctx, db.RecordSandboxTransitionParams{SandboxID: c.id, State: string(Creating), At: now}); err != nil {
		return db.Sandbox{}, err
	}
	if err = tx.Commit(); err != nil {
		return db.Sandbox{}, err
	}
	s.setRowCounted(c, true)
	return row, nil
}

func (s *Service) transition(ctx context.Context, row db.Sandbox, event Event, reason, instance string) (db.Sandbox, error) {
	return s.transitionWith(ctx, row, event, reason, instance, nil)
}

// expireIdle records an idle destroy only if the sandbox is still idle when the write happens:
// ErrNotRunning means it had activity or unfinished work after the caller read the row.
func (s *Service) expireIdle(ctx context.Context, row db.Sandbox, now time.Time) (db.Sandbox, error) {
	since := now.Add(-time.Duration(row.IdleTimeoutSeconds) * time.Second)
	return s.transitionWith(ctx, row, DestroyRequested, "idle", "", func(q *db.Queries) (int64, error) {
		return q.ExpireIdleSandbox(ctx, db.ExpireIdleSandboxParams{ID: row.ID, IdleSince: since})
	})
}

// transitionWith persists one transition. A nil update uses the plain compare-and-set on the
// previous state; a custom one may add conditions, and changing no row means ErrNotRunning.
func (s *Service) transitionWith(ctx context.Context, row db.Sandbox, event Event, reason, instance string, update func(*db.Queries) (int64, error)) (db.Sandbox, error) {
	next, commands := Step(Phase(row.State), event)
	if len(commands) == 0 {
		return db.Sandbox{}, ErrNotRunning
	}
	now := s.clock.Now()
	ended := sql.NullTime{Time: now, Valid: terminal(next)}
	container := row.ContainerID
	if instance != "" {
		container = sql.NullString{String: instance, Valid: true}
	}
	endReason := sql.NullString{String: reason, Valid: reason != ""}
	tx, err := s.store.SQL.BeginTx(ctx, nil)
	if err != nil {
		return db.Sandbox{}, err
	}
	defer func() { _ = tx.Rollback() }()
	q := s.store.Queries.WithTx(tx)
	if update == nil {
		update = func(q *db.Queries) (int64, error) {
			return q.UpdateSandboxState(ctx, db.UpdateSandboxStateParams{State: string(next), ContainerID: container, EndedAt: ended, EndReason: endReason, ID: row.ID, PreviousState: row.State})
		}
	}
	n, err := update(q)
	if err != nil {
		return db.Sandbox{}, err
	}
	if n != 1 {
		return db.Sandbox{}, ErrNotRunning
	}
	// The idle clock starts when the sandbox becomes usable, so a slow create cannot use it up.
	if next == Running {
		if _, err = q.TouchSandbox(ctx, db.TouchSandboxParams{ID: row.ID, LastActivityAt: now}); err != nil {
			return db.Sandbox{}, err
		}
	}
	if err = q.RecordSandboxTransition(ctx, db.RecordSandboxTransitionParams{SandboxID: row.ID, State: string(next), At: now, Reason: endReason}); err != nil {
		return db.Sandbox{}, err
	}
	row, err = q.GetSandbox(ctx, row.ID)
	if err != nil {
		return db.Sandbox{}, err
	}
	if err = tx.Commit(); err != nil {
		return db.Sandbox{}, err
	}
	s.announce(ctx, row, reason)
	return row, nil
}

// announce publishes and audits the state that a row has just reached.
func (s *Service) announce(ctx context.Context, row db.Sandbox, reason string) {
	next := Phase(row.State)
	s.events.Publish(events.SandboxState, row.OwnerKeyID, row.ID, map[string]any{"state": row.State, "reason": row.EndReason.String, "template": row.Template})
	if terminal(next) {
		s.events.Publish(events.SandboxEnded, row.OwnerKeyID, row.ID, map[string]any{"state": row.State, "reason": row.EndReason.String, "template": row.Template})
	}
	actor := row.OwnerKeyID
	if principal, ok := auth.FromContext(ctx); ok {
		actor = principal.ID
	}
	// Snapshot restores record their own event once the workspace is populated, so the
	// duration includes the restore.
	if next == Running && row.Source != "snapshot" {
		s.events.Publish(events.SandboxCreated, row.OwnerKeyID, row.ID, map[string]any{"template": row.Template, "runtime": row.Runtime, "source": row.Source})
		s.audit.Record("sandbox.created", actor, row.ID, map[string]any{"template": row.Template, "runtime": row.Runtime, "source": row.Source, "duration_seconds": max(0, s.clock.Now().Sub(row.CreatedAt).Seconds())})
	} else if terminal(next) {
		s.audit.Record("sandbox.destroyed", actor, row.ID, map[string]any{"template": row.Template, "runtime": row.Runtime, "reason": reason})
	}
}

// Get checks ownership before exposing a record or its state.
func (s *Service) Get(ctx context.Context, p auth.Principal, id string) (db.Sandbox, error) {
	row, err := s.store.Queries.GetSandbox(ctx, id)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !p.Admin && row.OwnerKeyID != p.ID {
		return db.Sandbox{}, ErrNotFound
	}
	if err != nil {
		return db.Sandbox{}, fmt.Errorf("getting sandbox: %w", err)
	}
	return row, nil
}

// ListRequest bounds a page and optional state/label filters.
type ListRequest struct {
	Cursor, State, Label string
	Limit                int64
}

// List returns only records visible to the caller, with filtering before pagination.
func (s *Service) List(ctx context.Context, p auth.Principal, request ListRequest) ([]db.Sandbox, error) {
	if request.Limit < 1 || request.Limit > 1000 || len(request.Cursor) > 128 || request.State != "" && !Phase(request.State).Valid() || len(request.Label) > 4225 {
		return nil, ErrInvalid
	}
	key, value := "", ""
	if request.Label != "" {
		var ok bool
		key, value, ok = strings.Cut(request.Label, ":")
		if !ok || key == "" {
			return nil, ErrInvalid
		}
	}
	owner := p.ID
	if p.Admin {
		owner = ""
	}
	rows, err := s.store.Queries.ListSandboxes(ctx, db.ListSandboxesParams{ID: request.Cursor, Owner: owner, State: request.State, PageLimit: request.Limit, LabelKey: key, LabelValue: sql.NullString{String: value, Valid: true}})
	if err != nil {
		return nil, fmt.Errorf("listing sandboxes: %w", err)
	}
	return rows, nil
}

// Destroy removes a running instance; repeated calls on ended records succeed. The request is
// recorded first. If the caller stops waiting, the runtime destroy continues without it.
func (s *Service) Destroy(ctx context.Context, p auth.Principal, id, reason string) error {
	row, err := s.requestDestroy(ctx, p, id, reason)
	if err != nil || terminal(Phase(row.State)) {
		return err
	}
	return s.startRowDestroy(ctx, row).wait(ctx)
}

// requestDestroy records that a sandbox must go, without touching the runtime. It returns the row
// as destroying, or as ended if there is nothing left to do.
func (s *Service) requestDestroy(ctx context.Context, p auth.Principal, id, reason string) (db.Sandbox, error) {
	row, err := s.Get(ctx, p, id)
	if err != nil {
		return db.Sandbox{}, err
	}
	if row.State == string(Running) {
		requested, err := s.transition(ctx, row, DestroyRequested, reason, "")
		if errors.Is(err, ErrNotRunning) {
			requested, err = s.Get(ctx, p, id)
		}
		if err != nil {
			return db.Sandbox{}, err
		}
		row = requested
	}
	if terminal(Phase(row.State)) {
		return row, nil
	}
	if row.State != string(Destroying) {
		return db.Sandbox{}, ErrNotRunning
	}
	if !row.ContainerID.Valid {
		return db.Sandbox{}, fmt.Errorf("%w: missing runtime handle", ErrRuntime)
	}
	return row, nil
}

// Activity resets the idle clock without extending the absolute expiry.
func (s *Service) Activity(ctx context.Context, p auth.Principal, id string) (db.Sandbox, error) {
	row, err := s.Get(ctx, p, id)
	if err != nil {
		return db.Sandbox{}, err
	}
	now := s.clock.Now()
	if row.State != string(Running) || !now.Before(row.ExpiresAt) {
		return db.Sandbox{}, ErrNotRunning
	}
	// Do not move activity backwards if calls race with a previously observed time.
	now = maxTime(now, row.LastActivityAt)
	n, err := s.store.Queries.TouchSandbox(ctx, db.TouchSandboxParams{ID: id, LastActivityAt: now})
	if err != nil {
		return db.Sandbox{}, err
	}
	if n != 1 {
		return db.Sandbox{}, ErrNotRunning
	}
	return s.Get(ctx, p, id)
}

func maxTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return b
	}
	return a
}
