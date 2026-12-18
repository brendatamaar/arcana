package orchestrator

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/brendatamaar/arcana/internal/auth"
	"github.com/brendatamaar/arcana/internal/runtime"
	"github.com/brendatamaar/arcana/internal/runtime/fake"
	"github.com/brendatamaar/arcana/internal/store/db"
)

var errNoDocker = runtime.NotStarted{Err: errors.New("cannot connect")}

type silentObserver struct{ started atomic.Bool }

func (o *silentObserver) Started(string, StreamControls) { o.started.Store(true) }
func (*silentObserver) Output(bool, []byte) bool         { return true }

// Whatever the operation, a command that never started closes its record and keeps the sandbox.
func TestNotStarted_KeepsTheSandbox(t *testing.T) {
	body := func() io.ReadCloser { return io.NopCloser(strings.NewReader("content")) }
	for name, run := range map[string]func(*Service, auth.Principal, string) error{
		"command": func(s *Service, p auth.Principal, id string) error {
			result, err := s.Exec(context.Background(), p, id, argv("true"))
			if result.ExitCode != -1 {
				t.Error("exit code", result.ExitCode)
			}
			return err
		},
		"stream": func(s *Service, p auth.Principal, id string) error {
			input, writer := io.Pipe()
			defer func() { _ = writer.Close() }()
			observer := &silentObserver{}
			_, err := s.StreamExec(context.Background(), p, id, argv("true"), StreamOptions{Stdin: input, Observer: observer})
			if observer.started.Load() {
				t.Error("the stream reports a start")
			}
			return err
		},
		"read": func(s *Service, p auth.Principal, id string) error {
			return s.ReadFile(context.Background(), p, id, "/workspace/a", io.Discard, func(int64) { t.Error("a header") })
		},
		"write": func(s *Service, p auth.Principal, id string) error {
			return s.WriteFile(context.Background(), p, id, "/workspace/a", body())
		},
		"list": func(s *Service, p auth.Principal, id string) error {
			_, err := s.ListFiles(context.Background(), p, id, "/workspace", 1)
			return err
		},
		"delete": func(s *Service, p auth.Principal, id string) error {
			return s.DeleteFile(context.Background(), p, id, "/workspace/a", false)
		},
		"archive upload": func(s *Service, p auth.Principal, id string) error {
			return s.UploadArchive(context.Background(), p, id, "/workspace", body())
		},
		"archive download": func(s *Service, p auth.Principal, id string) error {
			var output bytes.Buffer
			defer func() {
				if output.Len() != 0 {
					t.Error("output")
				}
			}()
			return s.DownloadArchive(context.Background(), p, id, "/workspace", &output)
		},
		"snapshot": func(s *Service, p auth.Principal, id string) error {
			_, err := s.CreateSnapshot(context.Background(), p, id)
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, driver, p, _, row, _ := snapshotFixture(t)
			driver.code = 1 // with 0 the fake ignores the script for uploads
			driver.script = fake.Script{ExecError: errNoDocker}
			if err := run(s, p, row.ID); !errors.Is(err, ErrNotStarted) || !errors.Is(err, ErrRuntime) {
				t.Fatal(err)
			}
			got, err := s.Get(context.Background(), p, row.ID)
			if err != nil || got.State != string(Running) {
				t.Fatal("the sandbox ended:", got.State, got.EndReason.String, err)
			}
			records := execRecords(t, s, row.ID)
			if len(records) != 1 || !records[0].EndedAt.Valid || records[0].ExitCode.Valid {
				t.Fatalf("%+v", records)
			}
			if snapshots, err := s.ListSnapshots(context.Background(), p, ListRequest{Limit: 10}); err != nil || len(snapshots) != 0 {
				t.Fatal("a snapshot exists", err)
			}
			if len(s.activeExecs) != 0 {
				t.Fatal("concurrency reservation leaked")
			}
		})
	}
}

// laterFake reports NotStarted only for the requests after the command itself.
type laterFake struct{ *helperFake }

func (d laterFake) Exec(ctx context.Context, id string, request runtime.ExecRequest) (runtime.ExecSession, error) {
	if len(request.Cmd) > 1 && request.Cmd[0] == helperPath && request.Cmd[1] == "status" {
		return nil, errNoDocker
	}
	return d.helperFake.Exec(ctx, id, request)
}

// The command ran, and only the request for its status did not start. Its result is unknown.
func TestNotStarted_StatusRequestIsUncertain(t *testing.T) {
	s, driver, p, _, row, _ := execFixture(t)
	s.driver = laterFake{driver}
	result, err := s.Exec(context.Background(), p, row.ID, argv("true"))
	if !errors.Is(err, ErrRuntime) || errors.Is(err, ErrNotStarted) || result.ExitCode != -1 {
		t.Fatal(result.ExitCode, err)
	}
	if got, err := s.Get(context.Background(), p, row.ID); err != nil || got.EndReason.String != "exec_uncertain" {
		t.Fatal(got.State, got.EndReason.String, err)
	}
}

// waitFake holds the start of the command until the test lets it fail.
type waitFake struct {
	*helperFake
	asked, fail chan struct{}
}

func (d waitFake) Exec(ctx context.Context, id string, request runtime.ExecRequest) (runtime.ExecSession, error) {
	if request.Cmd[1] != "run" {
		return d.helperFake.Exec(ctx, id, request)
	}
	close(d.asked)
	<-d.fail
	return nil, errNoDocker
}

// The client leaves before it is known that the command never started.
func TestNotStarted_AfterCancellation(t *testing.T) {
	s, helper, p, _, row, clock := execFixture(t)
	driver := waitFake{helper, make(chan struct{}), make(chan struct{})}
	helper.killErr = errNoDocker
	s.driver = driver
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := s.Exec(ctx, p, row.ID, argv("true")); done <- err }()
	<-driver.asked
	<-clock.timers
	cancel()
	if deadline := <-clock.timers; deadline.after != 10*time.Second {
		t.Fatal("cancellation is not bounded")
	}
	close(driver.fail)
	if err := <-done; !errors.Is(err, context.Canceled) || !errors.Is(err, ErrNotStarted) {
		t.Fatal(err)
	}
	if got, err := s.Get(context.Background(), p, row.ID); err != nil || got.State != string(Running) {
		t.Fatal(got.State, got.EndReason.String, err)
	}
}

// A sandbox whose restore never started is empty, so it must not stay.
func TestNotStarted_RestoreStillEndsTheNewSandbox(t *testing.T) {
	s, driver, p, _, row, _ := snapshotFixture(t)
	ctx := context.Background()
	driver.script = fake.Script{Stdout: []byte("archive")}
	snapshot, err := s.CreateSnapshot(ctx, p, row.ID)
	if err != nil {
		t.Fatal(err)
	}
	driver.code = 1 // with 0 the fake ignores the script for uploads
	driver.script = fake.Script{ExecError: errNoDocker}
	if _, err = s.Create(ctx, p, CreateRequest{Template: "base", FromSnapshot: snapshot.ID}); !errors.Is(err, ErrNotStarted) {
		t.Fatal(err)
	}
	rows, err := s.List(ctx, p, ListRequest{Limit: 10})
	if err != nil || len(rows) != 2 {
		t.Fatal(len(rows), err)
	}
	for _, got := range rows {
		if got.ID != row.ID && (got.State == string(Running) || got.EndReason.String != "restore_failed") {
			t.Fatal(got.State, got.EndReason.String)
		}
	}
}

// gateClock makes the supervisor wait at its first look at a timer.
type gateClock struct {
	*manualClock
	gate chan struct{}
}

type gateTimer struct {
	Timer
	gate chan struct{}
}

func (c gateClock) NewTimer(after time.Duration) Timer {
	return gateTimer{c.manualClock.NewTimer(after), c.gate}
}

func (t gateTimer) Chan() <-chan time.Time { <-t.gate; return t.Timer.Chan() }

// The proof arrives together with the deadline, and select may see the deadline first.
func TestNotStarted_AtTheDeadline(t *testing.T) {
	for range 20 {
		synctest.Test(t, func(t *testing.T) {
			s, helper, p, _, row, clock := execFixture(t)
			driver := waitFake{helper, make(chan struct{}), make(chan struct{})}
			s.driver = driver
			gate := make(chan struct{})
			s.clock = gateClock{clock, gate}
			done := make(chan error, 1)
			go func() { _, err := s.Exec(context.Background(), p, row.ID, argv("true")); done <- err }()
			<-driver.asked
			clock.fire(<-clock.timers)
			close(driver.fail)
			synctest.Wait() // the result is there, and the supervisor waits at the gate
			close(gate)
			if err := <-done; !errors.Is(err, ErrNotStarted) {
				t.Fatal(err)
			}
			if got, err := s.Get(context.Background(), p, row.ID); err != nil || got.State != string(Running) {
				t.Fatal(got.State, got.EndReason.String, err)
			}
		})
	}
}

// Startup: an open disk check is closed and keeps the sandbox, any other open work ends it.
func TestReconcile_OpenDiskCheckIsNotInterruptedWork(t *testing.T) {
	for name, test := range map[string]struct {
		kinds []execKind
		kept  bool
	}{
		"disk check":             {[]execKind{watchdogExec}, true},
		"command":                {[]execKind{userExec}, false},
		"transfer":               {[]execKind{fileTransfer}, false},
		"disk check and command": {[]execKind{watchdogExec, userExec}, false},
	} {
		t.Run(name, func(t *testing.T) {
			s, _, p, _, clock := fixture(t)
			ctx := context.Background()
			row, err := s.Create(ctx, p, CreateRequest{Template: "base"})
			if err != nil {
				t.Fatal(err)
			}
			for i, kind := range test.kinds {
				id := "exe_" + strings.Repeat(string(rune('a'+i)), 20)
				if _, err = s.store.Queries.CreateExec(ctx, db.CreateExecParams{ID: id, SandboxID: row.ID, Command: "[]", StartedAt: clock.Now(), Kind: string(kind)}); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 { // the second start finds nothing open
				if err = s.Reconcile(ctx); err != nil {
					t.Fatal(err)
				}
			}
			got, err := s.Get(ctx, p, row.ID)
			if err != nil || (got.State == string(Running)) != test.kept || !test.kept && got.EndReason.String != "lost" {
				t.Fatal(got.State, got.EndReason.String, err)
			}
			for _, record := range execRecords(t, s, row.ID) {
				if !record.EndedAt.Valid || record.ExitCode.Valid {
					t.Fatalf("%+v", record)
				}
			}
		})
	}
}
