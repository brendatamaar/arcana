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
	poolMu      sync.Mutex
	poolFillMu  sync.Mutex
	pool        map[string][]runtime.Instance
	store       *store.Store
	driver      runtime.Driver
	cfg         config.Config
	clock       Clock
	createGate  chan struct{}
	execMu      sync.Mutex
	activeExecs map[string]int
	snaps       snapshotState
	destroys    destroyRegistry
	events      *events.Bus
	tails       *events.Tails
	startup     startupLimits
	logger      *slog.Logger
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
	return &Service{audit: recorder, store: database, driver: driver, cfg: cfg, clock: clock, createGate: make(chan struct{}, 1), activeExecs: make(map[string]int), pool: make(map[string][]runtime.Instance), snaps: snapshotState{pendingOwner: make(map[string]int)}, destroys: newDestroyRegistry(), startup: defaultStartupLimits, logger: slog.New(slog.DiscardHandler)}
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
	select {
	case s.createGate <- struct{}{}:
	case <-ctx.Done():
		return db.Sandbox{}, ctx.Err()
	}
	// Restores need a fresh instance whose provenance is recorded, so they bypass the pool.
	var pooled runtime.Instance
	available := false
	if plan.snapshot == "" {
		pooled, available = s.acquirePool(plan)
	}
	if available {
		id = pooled.SandboxID
	}
	plan.spec.SandboxID = id
	plan.source = "cold"
	if available {
		plan.source = "pool"
	}
	if plan.snapshot != "" {
		plan.source = "snapshot"
	}
	if !available {
		if err := s.makePoolRoom(ctx); err != nil {
			<-s.createGate
			return db.Sandbox{}, err
		}
	}
	row, err := s.reserve(ctx, principal, id, plan)
	var rejected *destroyAttempt
	if err != nil && available {
		rejected = s.startInstanceDestroy(ctx, pooled) // before the gate opens, so it keeps counting as capacity
	}
	<-s.createGate
	if err != nil {
		if rejected != nil {
			cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			cleanupErr := rejected.wait(cleanupCtx)
			cancel()
			err = errors.Join(err, cleanupErr)
		}
		return db.Sandbox{}, err
	}
	var instance runtime.Instance
	var createErr error
	if available {
		instance = pooled
	} else {
		instance, createErr = s.driver.Create(ctx, plan.spec)
	}
	// Cancellation must not discard an already-created instance or leave a stale reservation.
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if createErr != nil {
		_, persistErr := s.transition(finishCtx, row, CreateFailed, "create_failed", "")
		return db.Sandbox{}, errors.Join(fmt.Errorf("%w: creating instance: %w", ErrRuntime, createErr), persistErr)
	}
	result, err := s.transition(finishCtx, row, Created, "", instance.ID)
	if err != nil {
		cleanupErr := s.startInstanceDestroy(ctx, runtime.Instance{ID: instance.ID, SandboxID: id}).wait(finishCtx)
		return db.Sandbox{}, errors.Join(err, cleanupErr)
	}
	return result, nil
}

func (s *Service) reserve(ctx context.Context, p auth.Principal, id string, plan resolved) (db.Sandbox, error) {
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
	row, err := q.CreateSandbox(ctx, db.CreateSandboxParams{ID: id, OwnerKeyID: p.ID, Template: plan.template, Runtime: s.cfg.Runtime.Label(), State: string(Creating), Source: plan.source, Cpus: sql.NullFloat64{Float64: r.CPUs, Valid: true}, MemoryMb: sql.NullInt64{Int64: r.MemoryMB, Valid: true}, DiskMb: sql.NullInt64{Int64: r.DiskMB, Valid: true}, Pids: sql.NullInt64{Int64: r.PIDs, Valid: true}, NetworkMode: plan.spec.NetworkMode, NetworkAllow: sql.NullString{String: string(networkAllow), Valid: true}, EnvKeys: sql.NullString{String: string(envKeys), Valid: true}, Labels: sql.NullString{String: string(labelData), Valid: true}, CreatedAt: now, ExpiresAt: now.Add(time.Duration(plan.ttl) * time.Second), IdleTimeoutSeconds: plan.idle, LastActivityAt: now, FromSnapshotID: sql.NullString{String: plan.snapshot, Valid: plan.snapshot != ""}})
	if err != nil {
		return db.Sandbox{}, fmt.Errorf("reserving sandbox: %w", err)
	}
	if err = q.RecordSandboxTransition(ctx, db.RecordSandboxTransitionParams{SandboxID: id, State: string(Creating), At: now}); err != nil {
		return db.Sandbox{}, err
	}
	if err = tx.Commit(); err != nil {
		return db.Sandbox{}, err
	}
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
	return row, nil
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
