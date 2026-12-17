package orchestrator

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/brendatamaar/arcana/internal/config"
	"github.com/brendatamaar/arcana/internal/store"
	"github.com/brendatamaar/arcana/internal/store/db"
)

// flakyDB is the real SQLite database behind a connection that can lose a commit's reply or fail.
type flakyDB struct {
	base driver.Driver
	dsn  string
	// loseCommit is the number of commits until one succeeds but reports an error, or zero.
	loseCommit atomic.Int32
	// downAfterLoss makes everything after that fail until down is cleared.
	downAfterLoss atomic.Bool
	down          atomic.Bool
}

var errInjectedDB = errors.New("injected database failure")

func (f *flakyDB) Driver() driver.Driver { return f.base }

func (f *flakyDB) Connect(context.Context) (driver.Conn, error) {
	conn, err := f.base.Open(f.dsn)
	return &flakyConn{conn, f}, err
}

type flakyConn struct {
	driver.Conn
	db *flakyDB
}

func (c *flakyConn) Prepare(query string) (driver.Stmt, error) {
	if c.db.down.Load() {
		return nil, errInjectedDB
	}
	return c.Conn.Prepare(query)
}

func (c *flakyConn) BeginTx(ctx context.Context, options driver.TxOptions) (driver.Tx, error) {
	if c.db.down.Load() {
		return nil, errInjectedDB
	}
	tx, err := c.Conn.(driver.ConnBeginTx).BeginTx(ctx, options)
	return flakyTx{tx, c.db}, err
}

type flakyTx struct {
	driver.Tx
	db *flakyDB
}

func (t flakyTx) Commit() error {
	err := t.Tx.Commit()
	if err == nil && t.db.loseCommit.Load() > 0 && t.db.loseCommit.Add(-1) == 0 {
		t.db.down.Store(t.db.downAfterLoss.Load())
		return errInjectedDB
	}
	return err
}

// withFlakyDB makes the service use its own database through a flakyDB.
func withFlakyDB(t *testing.T, s *Service) *flakyDB {
	t.Helper()
	var seq int
	var name, file string
	if err := s.store.SQL.QueryRow("PRAGMA database_list").Scan(&seq, &name, &file); err != nil {
		t.Fatal(err)
	}
	flaky := &flakyDB{base: s.store.SQL.Driver(), dsn: "file:" + filepath.ToSlash(file) + "?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"}
	pool := sql.OpenDB(flaky)
	pool.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = pool.Close() })
	s.store = &store.Store{SQL: pool, Queries: db.New(pool), InstallID: s.store.InstallID}
	return flaky
}

// refuseState makes every write of these states fail until the returned function is called.
func refuseState(t *testing.T, s *Service, states string) func() {
	t.Helper()
	// #nosec G202 -- constants from these tests; a trigger takes no parameters.
	if _, err := s.store.SQL.Exec("CREATE TRIGGER refuse BEFORE UPDATE OF state ON sandboxes WHEN NEW.state IN (" + states + ") BEGIN SELECT RAISE(ABORT, 'injected'); END"); err != nil {
		t.Fatal(err)
	}
	return func() {
		if _, err := s.store.SQL.Exec("DROP TRIGGER refuse"); err != nil {
			t.Fatal(err)
		}
	}
}

func onlyRow(t *testing.T, s *Service) db.Sandbox {
	t.Helper()
	rows, err := s.List(context.Background(), admin, ListRequest{Limit: 10})
	if err != nil || len(rows) != 1 {
		t.Fatalf("want one row: %+v %v", rows, err)
	}
	return rows[0]
}

func instances(t *testing.T, driver *faultDriver) int {
	t.Helper()
	found, err := driver.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return len(found)
}

// T5: the commit that makes the sandbox running succeeds, but its reply is lost.
func TestSettle_RunningCommitThatReportsAnErrorKeepsTheSandbox(t *testing.T) {
	for _, warm := range []int{0, 1} {
		s, driver, owner, _, _ := auditFixture(t)
		s.cfg.Templates[0].WarmPool = warm
		flaky := withFlakyDB(t, s)
		if err := s.FillPool(context.Background()); err != nil {
			t.Fatal(err)
		}
		flaky.loseCommit.Store(2) // the first one reserves
		row, err := s.Create(context.Background(), owner, CreateRequest{Template: "base"})
		if err != nil || row.State != string(Running) {
			t.Fatalf("warm %d: a running sandbox was reported as failed: %+v %v", warm, row, err)
		}
		assertRow(t, s, row.ID, Running, "")
		if n := instances(t, driver); n != 1 {
			t.Fatalf("warm %d: %d instances", warm, n)
		}
	}
}

// T5: the same, but the database then fails completely, so nobody can know what the row says.
func TestSettle_NothingIsDestroyedWhileTheRowIsUnknown(t *testing.T) {
	s, driver, owner, _, _ := auditFixture(t)
	ctx := context.Background()
	flaky := withFlakyDB(t, s)
	flaky.downAfterLoss.Store(true)
	flaky.loseCommit.Store(2)
	if _, err := s.Create(ctx, owner, CreateRequest{Template: "base"}); !errors.Is(err, errInjectedDB) {
		t.Fatal(err)
	}
	if err := s.Reap(ctx); err == nil {
		t.Fatal("fixture: the database works")
	}
	if n := instances(t, driver); n != 1 {
		t.Fatal("an instance was destroyed although its row may be running")
	}
	flaky.down.Store(false)
	if err := s.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	assertRow(t, s, onlyRow(t, s).ID, Running, "")
	if n := instances(t, driver); n != 1 || len(s.claims) != 0 {
		t.Fatal(n, s.claims)
	}
}

// T5: the commit succeeded, and someone destroyed the sandbox before settle read the row. That destroy
// must also record its result, so settle must not start its own for the same sandbox.
func TestSettle_LeavesADestroyToItsRow(t *testing.T) {
	s, driver, owner, _, _ := auditFixture(t)
	ctx := context.Background()
	row := createN(t, s, owner, 1)[0]
	c := s.claimID(row.ID, owner.ID)
	s.setInstance(c, row.ContainerID.String)
	if _, err := s.transition(ctx, row, DestroyRequested, "requested", ""); err != nil {
		t.Fatal(err)
	}
	settled, attempt, err := s.settleAndRelease(ctx, c, "create_failed")
	if err != nil || settled.State != string(Destroying) || attempt != nil || len(s.claims) != 0 {
		t.Fatal(settled.State, attempt, err, s.claims)
	}
	if err = s.Destroy(ctx, owner, row.ID, "requested"); err != nil {
		t.Fatal(err)
	}
	assertRow(t, s, row.ID, Destroyed, "requested")
	if n := driver.destroyCallCount(row.ContainerID.String); n != 1 {
		t.Fatalf("%d destroys", n)
	}
}

// T5: the write really fails, and so does the write that would end the row.
func TestSettle_FailedWriteEndsTheRowLater(t *testing.T) {
	for name, warm := range map[string]int{"cold": 0, "pool": 1} {
		t.Run(name, func(t *testing.T) {
			s, driver, owner, _, _ := auditFixture(t)
			ctx := context.Background()
			s.cfg.Templates[0].WarmPool = warm
			if err := s.FillPool(ctx); err != nil {
				t.Fatal(err)
			}
			repair := refuseState(t, s, "'running','failed'")
			if _, err := s.Create(ctx, owner, CreateRequest{Template: "base"}); err == nil {
				t.Fatal("fixture: the write worked")
			}
			row := onlyRow(t, s)
			assertRow(t, s, row.ID, Creating, "")
			if err := s.Reap(ctx); err == nil {
				t.Fatal("the reaper hides that it cannot end the row")
			}
			repair()
			if err := s.Reap(ctx); err != nil {
				t.Fatal(err)
			}
			assertRow(t, s, row.ID, Failed, "create_failed")
			if n := instances(t, driver); n != 0 || !s.Healthy() {
				t.Fatalf("%d instances left", n)
			}
		})
	}
}

// T5: only the running state cannot be written, so the create ends at once.
func TestSettle_FailedWriteEndsTheRowAtOnce(t *testing.T) {
	s, driver, owner, _, _ := auditFixture(t)
	defer refuseState(t, s, "'running'")()
	if _, err := s.Create(context.Background(), owner, CreateRequest{Template: "base"}); err == nil {
		t.Fatal("fixture: the write worked")
	}
	assertRow(t, s, onlyRow(t, s).ID, Failed, "create_failed")
	if n := instances(t, driver); n != 0 {
		t.Fatalf("%d instances left", n)
	}
}

// T5: the driver fails and its result cannot be written.
func TestSettle_FailedCreateWhoseRowCannotEnd(t *testing.T) {
	s, driver, owner, _, _ := auditFixture(t)
	ctx := context.Background()
	driver.setCreateFault("*", faultFail, nil, nil)
	repair := refuseState(t, s, "'failed'")
	if _, err := s.Create(ctx, owner, CreateRequest{Template: "base"}); !errors.Is(err, ErrRuntime) {
		t.Fatal(err)
	}
	repair()
	if err := s.Reap(ctx); err != nil {
		t.Fatal(err)
	}
	assertRow(t, s, onlyRow(t, s).ID, Failed, "create_failed")
}

// T5: the reservation is committed, but its reply is lost. The caller has no sandbox, so none may stay.
func TestSettle_ReservationThatReportsAnErrorLeavesNoRow(t *testing.T) {
	for name, warm := range map[string]int{"cold": 0, "pool": 1} {
		t.Run(name, func(t *testing.T) {
			s, driver, owner, _, _ := auditFixture(t)
			ctx := context.Background()
			s.cfg.Templates[0].WarmPool = warm
			flaky := withFlakyDB(t, s)
			if err := s.FillPool(ctx); err != nil {
				t.Fatal(err)
			}
			flaky.loseCommit.Store(1)
			if _, err := s.Create(ctx, owner, CreateRequest{Template: "base"}); !errors.Is(err, errInjectedDB) {
				t.Fatal(err)
			}
			assertRow(t, s, onlyRow(t, s).ID, Failed, "create_failed")
			if n := instances(t, driver); n != 0 {
				t.Fatalf("%d instances left", n)
			}
		})
	}
}

// A driver that does not opt in keeps its behaviour: one failed write destroys the instance.
func TestSettle_OnlyForDriversThatOptIn(t *testing.T) {
	s, driver, owner, _, _ := fixture(t)
	defer refuseState(t, s, "'running'")()
	if _, err := s.Create(context.Background(), owner, CreateRequest{Template: "base"}); err == nil {
		t.Fatal("fixture: the write worked")
	}
	assertRow(t, s, onlyRow(t, s).ID, Creating, "")
	if left, err := driver.List(context.Background()); err != nil || len(left) != 0 || len(s.claims) != 0 {
		t.Fatal(left, err, s.claims)
	}
}

// Every instance has an owner from before it exists until its row is running.
func TestClaims_OwnEveryStepUntilTheRowRuns(t *testing.T) {
	s, driver, owner, _, clock := auditFixture(t)
	ctx := context.Background()
	s.cfg.Templates[0].WarmPool = 1
	owned := func(id string) bool {
		s.ownMu.Lock()
		defer s.ownMu.Unlock()
		for _, member := range s.pool["base"] {
			if member.SandboxID == id {
				return true
			}
		}
		return s.claims[id] != nil
	}
	checked := 0
	driver.onCreate = func(id string) {
		checked++
		if !owned(id) {
			t.Errorf("%s is created without an owner", id)
		}
	}
	if err := s.FillPool(ctx); err != nil {
		t.Fatal(err)
	}
	member := s.pool["base"][0].SandboxID
	if len(s.claims) != 0 {
		t.Fatal("the fill still has its claim")
	}
	// The handover reads the clock while it reserves and while it makes the row running.
	clock.onNow = func(time.Time) {
		checked++
		if !owned(member) {
			t.Error("the member has no owner during its handover")
		}
	}
	plan, err := resolve(s.cfg, CreateRequest{Template: "base"})
	if err != nil {
		t.Fatal(err)
	}
	c, ok := s.acquirePool(plan, owner.ID)
	if !ok || !owned(member) {
		t.Fatal("the member lost its owner when it left the pool")
	}
	if _, err = s.reserve(ctx, owner, c, plan); err != nil {
		t.Fatal(err)
	}
	clock.onNow = nil
	driver.setCreateFault("*", faultFail, nil, nil)
	if _, err = s.Create(ctx, owner, CreateRequest{Template: "base"}); err == nil {
		t.Fatal("fixture: the create worked")
	}
	if checked < 3 {
		t.Fatal("fixture: the checks did not run", checked)
	}
}

// No path may leave a claim behind: it would use capacity until the next start.
func TestClaims_EndWithEveryCreate(t *testing.T) {
	s, driver, owner, _, _ := auditFixture(t)
	ctx := context.Background()
	s.cfg.Templates[0].WarmPool = 1
	s.cfg.Limits.MaxSandboxesPerKey = 2
	step := func(name string, err error, want error) {
		t.Helper()
		if !errors.Is(err, want) || (want == nil) != (err == nil) {
			t.Fatalf("%s: %v", name, err)
		}
		if len(s.claims) != 0 {
			t.Fatalf("%s left a claim", name)
		}
	}
	step("fill", s.FillPool(ctx), nil)
	_, err := s.Create(ctx, owner, CreateRequest{Template: "base"})
	step("handover", err, nil)
	driver.setCreateFault("*", faultFail, nil, nil)
	_, err = s.Create(ctx, owner, CreateRequest{Template: "base"})
	step("failed create", err, ErrRuntime)
	if err = s.FillPool(ctx); err == nil {
		t.Fatal("fixture: the fill worked")
	}
	step("failed fill", nil, nil)
	driver.setCreateFault("*", faultNone, nil, nil)
	_, err = s.Create(ctx, owner, CreateRequest{Template: "base"})
	step("cold", err, nil)
	_, err = s.Create(ctx, owner, CreateRequest{Template: "base"})
	step("cold refused", err, ErrQuota)
	step("fill", s.FillPool(ctx), nil)
	_, err = s.Create(ctx, owner, CreateRequest{Template: "base"})
	step("handover refused", err, ErrQuota)
	if n := instances(t, driver); n != 2 {
		t.Fatalf("%d instances for 2 sandboxes", n)
	}
}

// A claim without a row uses the capacity of the server and of its key.
func TestClaims_CountAsCapacity(t *testing.T) {
	s, driver, owner, other, _ := auditFixture(t)
	ctx := context.Background()
	s.cfg.Limits = config.Default().Limits
	s.cfg.Limits.MaxSandboxes, s.cfg.Limits.MaxSandboxesPerKey = 3, 1
	c := s.claimID("sbx_aaaaaaaaaaaaaaaaaaaa", owner.ID)
	if _, err := s.Create(ctx, owner, CreateRequest{Template: "base"}); !errors.Is(err, ErrQuota) {
		t.Fatal("the key exceeds its limit", err)
	}
	if _, err := s.Create(ctx, other, CreateRequest{Template: "base"}); err != nil {
		t.Fatal(err)
	}
	s.cfg.Templates[0].WarmPool = 2
	s.cfg.Limits.MaxSandboxesPerKey = 3
	for range 2 {
		if err := s.FillPool(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if n := s.PoolAvailable()["base"]; n != 1 {
		t.Fatalf("%d pool members beside a row and a claim, with a limit of 3", n)
	}
	// A cold create evicts the member and takes its place; the next one finds none.
	cold := CreateRequest{Template: "base", Labels: map[string]string{"task": "cold"}}
	if _, err := s.Create(ctx, other, cold); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Create(ctx, other, cold); !errors.Is(err, ErrQuota) {
		t.Fatal("the server exceeds its limit", err)
	}
	s.release(c)
	if _, err := s.Create(ctx, other, cold); err != nil {
		t.Fatal(err)
	}
	if n := instances(t, driver); n != 3 {
		t.Fatal(n)
	}
}
