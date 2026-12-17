package orchestrator

import (
	"context"
	"errors"
	"io"
	"slices"
	"testing"

	"github.com/brendatamaar/arcana/internal/helper/protocol"
	"github.com/brendatamaar/arcana/internal/runtime"
	"github.com/brendatamaar/arcana/internal/runtime/fake"
	"github.com/brendatamaar/arcana/internal/store/db"
)

// listFake answers List like a runtime on which instances have stopped.
type listFake struct {
	*helperFake
	stopped, missing bool
}

func (d *listFake) List(ctx context.Context) ([]runtime.Instance, error) {
	instances, err := d.helperFake.List(ctx)
	if d.missing {
		return nil, err
	}
	for i := range instances {
		instances[i].Stopped = d.stopped
	}
	return instances, err
}

// The letters are disk checks in a row: p passes, o is over the limit, f breaks, e reports errors of du, u has
// no usable size, n breaks while the runtime does not answer, s finds a stopped and m a missing instance.
func TestWatch_FailedChecks(t *testing.T) {
	for _, test := range []struct{ checks, reason string }{
		{"f", ""},
		{"ff", ""},
		{"fff", "exec_uncertain"},
		{"eee", "exec_uncertain"},
		{"uuu", "exec_uncertain"},
		{"feu", "exec_uncertain"},
		{"ffpff", ""},
		{"ffpfff", "exec_uncertain"},
		{"nnnnnnnn", ""},
		{"fnfnnn", ""},
		{"fnfnf", "exec_uncertain"},
		{"o", "disk_quota"},
		{"ffo", "disk_quota"},
		{"pnfo", "disk_quota"},
		{"s", "exec_uncertain"},
		{"m", "exec_uncertain"},
	} {
		t.Run(test.checks, func(t *testing.T) {
			s, helper, p, _, row, _ := execFixture(t)
			driver := &listFake{helperFake: helper}
			s.driver = driver
			ctx := context.Background()
			for i, check := range test.checks {
				if got, err := s.Get(ctx, p, row.ID); err != nil || got.State != string(Running) {
					t.Fatalf("ended before check %d: %s %s %v", i, got.State, got.EndReason.String, err)
				}
				helper.SetFailures(fake.Failures{})
				helper.code = 0
				helper.script = fake.Script{ExecError: io.ErrUnexpectedEOF}
				driver.stopped, driver.missing = check == 's', check == 'm'
				switch check {
				case 'p':
					helper.script = fake.Script{Stdout: []byte("1\t/workspace\n")}
				case 'o':
					helper.script = fake.Script{Stdout: []byte("999999999999\t/workspace\n")}
				case 'e': // du could not read everything
					helper.script = fake.Script{Stdout: []byte("1\t/workspace\n"), Exit: runtime.ExitInfo{ExitCode: protocol.TransportExit(1)}}
					helper.code = 1
				case 'u':
					helper.script = fake.Script{Stdout: []byte("-1\t/workspace\n")}
				case 'n':
					helper.SetFailures(fake.Failures{List: errors.New("no answer")})
				}
				_ = s.Watch(ctx)
				drainStarted(helper)
			}
			helper.SetFailures(fake.Failures{})
			got, err := s.Get(ctx, p, row.ID)
			if err != nil || got.EndReason.String != test.reason || (got.State == string(Running)) != (test.reason == "") {
				t.Fatalf("%s %q %v, want %q", got.State, got.EndReason.String, err, test.reason)
			}
			for _, record := range execRecords(t, s, row.ID) {
				if !record.EndedAt.Valid {
					t.Fatalf("a check is still open: %+v", record)
				}
			}
		})
	}
}

// A check that the runtime never finishes ends at its host deadline, without a result.
func TestWatch_HostDeadline(t *testing.T) {
	s, driver, p, _, row, clock := execFixture(t)
	ctx := context.Background()
	for i := range maxCheckFailures {
		driver.script = fake.Script{ExitGate: make(chan struct{})}
		done := make(chan error, 1)
		go func() { done <- s.Watch(ctx) }()
		<-driver.started
		clock.fire(<-clock.timers)
		if err := <-done; err == nil {
			t.Fatal("no error")
		}
		got, err := s.Get(ctx, p, row.ID)
		if last := i == maxCheckFailures-1; err != nil || (got.State != string(Running)) != last || last && got.EndReason.String != "exec_deadline" {
			t.Fatalf("after %d: %s %s %v", i+1, got.State, got.EndReason.String, err)
		}
		records := execRecords(t, s, row.ID)
		if record := records[len(records)-1]; len(records) != i+1 || !record.EndedAt.Valid || record.ExitCode.Valid || record.TimedOut.Int64 != 1 {
			t.Fatalf("%+v", record)
		}
	}
	if len(s.checkFailures) != 0 {
		t.Fatal("the counter of an ended sandbox stays")
	}
}

// One sandbox whose check fails because the runtime is gone ends the round for all.
func TestWatch_NoAnswerEndsTheRound(t *testing.T) {
	s, driver, p, _, first, _ := execFixture(t)
	ctx := context.Background()
	second, err := s.Create(ctx, p, CreateRequest{Template: "base"})
	if err != nil {
		t.Fatal(err)
	}
	driver.script = fake.Script{ExecError: io.ErrUnexpectedEOF}
	driver.SetFailures(fake.Failures{List: errors.New("no answer")})
	checks := func() int { return len(execRecords(t, s, first.ID)) + len(execRecords(t, s, second.ID)) }
	if err = s.Watch(ctx); err == nil || checks() != 1 {
		t.Fatal("checks in this round:", checks(), err)
	}
	driver.SetFailures(fake.Failures{})
	if err = s.Watch(ctx); err == nil || checks() != 3 {
		t.Fatal("checks in both rounds:", checks(), err)
	}
}

// vanishFake reports errors of du for a number of scans, as when files vanish during them.
type vanishFake struct {
	*helperFake
	errors int
}

func (d *vanishFake) Exec(ctx context.Context, id string, request runtime.ExecRequest) (runtime.ExecSession, error) {
	if request.Cmd[1] == "run" {
		d.code = 0
		d.script = fake.Script{Stdout: []byte("1\t/workspace\n")}
		if d.errors > 0 {
			d.errors--
			d.code = 1
			d.script.Exit.ExitCode = protocol.TransportExit(1)
		}
	}
	return d.helperFake.Exec(ctx, id, request)
}

// Files that vanish during a scan do not fail a check, unless every scan of it reports errors.
func TestWatch_RepeatsScansWithErrors(t *testing.T) {
	s, helper, _, _, row, _ := execFixture(t)
	driver := &vanishFake{helperFake: helper}
	s.driver = driver
	for _, test := range []struct{ errors, failures, scans int }{
		{maxScans - 1, 0, maxScans},
		{maxScans, 1, maxScans},
		{1, 0, 2},
	} {
		before := len(execRecords(t, s, row.ID))
		driver.errors = test.errors
		if err := s.Watch(context.Background()); (err != nil) != (test.failures > 0) {
			t.Fatal(err)
		}
		if scans := len(execRecords(t, s, row.ID)) - before; s.checkFailures[row.ID] != test.failures || scans != test.scans {
			t.Fatalf("%+v: %d failures, %d scans", test, s.checkFailures[row.ID], scans)
		}
		drainStarted(helper)
	}
}

// Commands at the limit leave no room for a check. That is neither a failure nor a success.
func TestWatch_SkippedCheckDoesNotCount(t *testing.T) {
	s, driver, p, _, row, _ := execFixture(t)
	ctx := context.Background()
	driver.script = fake.Script{ExecError: io.ErrUnexpectedEOF}
	_, _ = s.Watch(ctx), s.Watch(ctx)
	s.activeExecs[row.ID] = s.cfg.Limits.Exec.MaxConcurrentPerSandbox
	for range 3 {
		if err := s.Watch(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := s.Get(ctx, p, row.ID); err != nil || got.State != string(Running) {
		t.Fatal("a skipped check counted", got.State, err)
	}
	s.activeExecs[row.ID] = 0
	_ = s.Watch(ctx)
	if got, err := s.Get(ctx, p, row.ID); err != nil || got.State == string(Running) {
		t.Fatal("a skipped check reset the counter", err)
	}
}

func execRecords(t *testing.T, s *Service, id string) []db.Exec {
	t.Helper()
	rows, err := s.store.Queries.ListExecs(context.Background(), db.ListExecsParams{SandboxID: id, PageLimit: 1000})
	if err != nil {
		t.Fatal(err)
	}
	slices.SortStableFunc(rows, func(a, b db.Exec) int { return a.StartedAt.Compare(b.StartedAt) })
	return rows
}
