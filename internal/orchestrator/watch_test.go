package orchestrator

import (
	"context"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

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
		{"fff", "disk_check_failed"},
		{"eee", "disk_check_failed"},
		{"uuu", "disk_check_failed"},
		{"feu", "disk_check_failed"},
		{"ffpff", ""},
		{"ffpfff", "disk_check_failed"},
		{"nnnnnnnn", ""},
		{"fnfnnn", ""},
		{"fnfnf", "disk_check_failed"},
		{"o", "disk_quota"},
		{"ffo", "disk_quota"},
		{"pnfo", "disk_quota"},
		{"s", "exec_uncertain"},
		{"m", "exec_uncertain"},
		// t times out: the next check gets more time, and only a timeout at the last limit ends the sandbox.
		{"t", ""},
		{"tt", ""},
		{"ttt", "disk_check_failed"},
		{"tptt", "disk_check_failed"}, // a success keeps the limit
		{"tff", "disk_check_failed"},  // timeouts count as failures
		{"fft", ""},
		{"fftt", ""},
		{"ffttf", "disk_check_failed"},
		{"ffttt", "disk_check_failed"},
		{"tftf", "disk_check_failed"},
		{"tnntnnt", "disk_check_failed"},
		{"ttnnnn", ""},
		{"tto", "disk_quota"},
		{"ttm", "exec_deadline"}, // a missing instance keeps the reason of its check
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
				helper.code, helper.timedOut = 0, false
				helper.script = fake.Script{ExecError: io.ErrUnexpectedEOF}
				if strings.HasSuffix(test.checks[:i], "t") && check == 'm' { // the instance vanished during a timeout
					helper.code, helper.timedOut = 124, true
					helper.script = fake.Script{Exit: runtime.ExitInfo{ExitCode: protocol.TransportExit(124)}}
				}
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
				case 't':
					helper.code, helper.timedOut = 124, true
					helper.script = fake.Script{Exit: runtime.ExitInfo{ExitCode: protocol.TransportExit(124)}}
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

// A check that the runtime never finishes ends at its host deadline, without a result. Each such check
// gets more time, and the one at the last limit ends the sandbox.
func TestWatch_HostDeadline(t *testing.T) {
	s, driver, p, _, row, clock := execFixture(t)
	ctx := context.Background()
	for i, limit := range checkLimits {
		driver.script = fake.Script{ExitGate: make(chan struct{})}
		done := make(chan error, 1)
		go func() { done <- s.Watch(ctx) }()
		request := <-driver.started
		if got := request.Cmd[slices.Index(request.Cmd, "--timeout")+1]; got != strconv.FormatInt(limit, 10) {
			t.Fatalf("check %d has a limit of %s seconds", i+1, got)
		}
		timer := <-clock.timers
		if timer.after != time.Duration(limit+10)*time.Second {
			t.Fatalf("host deadline after %s", timer.after)
		}
		clock.fire(timer)
		if err := <-done; err == nil {
			t.Fatal("no error")
		}
		got, err := s.Get(ctx, p, row.ID)
		if last := i == len(checkLimits)-1; err != nil || (got.State != string(Running)) != last || last && got.EndReason.String != "disk_check_failed" {
			t.Fatalf("after %d: %s %s %v", i+1, got.State, got.EndReason.String, err)
		}
		records := execRecords(t, s, row.ID)
		if record := records[len(records)-1]; len(records) != i+1 || !record.EndedAt.Valid || record.ExitCode.Valid || record.TimedOut.Int64 != 1 {
			t.Fatalf("%+v", record)
		}
	}
	if len(s.diskChecks) != 0 {
		t.Fatal("the state of an ended sandbox stays")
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
		if scans, failures := len(execRecords(t, s, row.ID))-before, s.diskChecks[row.ID].check.failures; failures != test.failures || scans != test.scans {
			t.Fatalf("%+v: %d failures, %d scans", test, failures, scans)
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

// slowFake measures each workspace in the time it needs: a check whose limit is shorter times out after
// that limit. A workspace that needs a negative time is never measured.
type slowFake struct {
	*helperFake
	clock  *manualClock
	needs  map[string]time.Duration // by container
	limits []int64                  // of each check, in order
	exit   int                      // of du when it finishes
}

func (d *slowFake) Exec(ctx context.Context, id string, request runtime.ExecRequest) (runtime.ExecSession, error) {
	if request.Cmd[1] == "run" {
		limit, err := strconv.ParseInt(request.Cmd[slices.Index(request.Cmd, "--timeout")+1], 10, 64)
		if err != nil {
			return nil, err
		}
		d.limits = append(d.limits, limit)
		took, need := time.Duration(limit)*time.Second, d.needs[id]
		d.code, d.timedOut = 124, true
		d.script = fake.Script{Exit: runtime.ExitInfo{ExitCode: protocol.TransportExit(124)}}
		if need >= 0 && need <= took {
			took, d.code, d.timedOut = need, d.exit, false
			d.script = fake.Script{Stdout: []byte("1\t/workspace\n"), Exit: runtime.ExitInfo{ExitCode: protocol.TransportExit(d.exit)}}
		}
		d.clock.advance(took)
	}
	return d.helperFake.Exec(ctx, id, request)
}

func (c *manualClock) advance(by time.Duration) {
	c.mu.Lock()
	c.at = c.at.Add(by)
	c.mu.Unlock()
	for { // nothing fires the host deadlines of these checks, which end before them
		select {
		case <-c.timers:
		default:
			return
		}
	}
}

func slowFixture(t *testing.T, needs ...time.Duration) (*Service, *slowFake, []db.Sandbox, *manualClock) {
	t.Helper()
	s, helper, p, _, row, clock := execFixture(t)
	driver := &slowFake{helperFake: helper, clock: clock, needs: map[string]time.Duration{}}
	s.driver = driver
	rows := []db.Sandbox{row}
	for range needs[1:] {
		next, err := s.Create(context.Background(), p, CreateRequest{Template: "base"})
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, next)
	}
	for i, need := range needs {
		driver.needs[rows[i].ContainerID.String] = need
	}
	// The checks take minutes of the fake clock, more than the template's TTL.
	if _, err := s.store.SQL.ExecContext(context.Background(), "UPDATE sandboxes SET expires_at = ?", clock.Now().Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	return s, driver, rows, clock
}

func (d *slowFake) round(t *testing.T, s *Service) []int64 {
	t.Helper()
	d.limits = nil
	if err := s.Watch(context.Background()); err != nil {
		t.Log(err)
	}
	drainStarted(d.helperFake)
	return d.limits
}

// A large workspace takes long to measure. Its check gets more time instead of ending the sandbox, and
// keeps that time. After a slow check the sandbox waits four times as long for the next one.
func TestWatch_TimeLimits(t *testing.T) {
	for _, test := range []struct {
		need   time.Duration
		limits []int64 // of the checks in the first rounds, without the waits
	}{
		{2 * time.Second, []int64{10, 10, 10, 10}},
		{20 * time.Second, []int64{10, 30, 30, 30}},
		{50 * time.Second, []int64{10, 30, 60, 60}},
	} {
		t.Run(test.need.String(), func(t *testing.T) {
			s, driver, rows, clock := slowFixture(t, test.need)
			var limits []int64
			var passed []time.Time // when each good check ended
			skipped := 0
			for len(limits) < len(test.limits) {
				round := driver.round(t, s)
				if len(round) == 0 {
					skipped++
					clock.advance(time.Second)
					continue
				}
				limits = append(limits, round...)
				if got := s.diskChecks[rows[0].ID]; got.check.failures == 0 {
					passed = append(passed, clock.Now())
					if wait := got.due.Sub(clock.Now()); test.need > 10*time.Second && wait != 4*test.need || test.need <= 10*time.Second && len(s.diskChecks) != 0 {
						t.Fatalf("after a check of %s: %+v, next one due in %s", test.need, got, wait)
					}
				}
			}
			if !slices.Equal(limits, test.limits) {
				t.Fatalf("limits %v, want %v", limits, test.limits)
			}
			if (skipped > 0) != (test.need > 10*time.Second) {
				t.Fatalf("%d rounds skipped the sandbox", skipped)
			}
			for i := 1; i < len(passed); i++ {
				if between := passed[i].Sub(passed[i-1]); test.need > 10*time.Second && between < 5*test.need {
					t.Fatalf("good checks only %s apart", between)
				}
			}
			if got, err := s.store.Queries.GetSandbox(context.Background(), rows[0].ID); err != nil || got.State != string(Running) {
				t.Fatalf("%s %s %v", got.State, got.EndReason.String, err)
			}
		})
	}
}

// Repeated scans share the time limit of their check, so they cannot make it longer.
func TestWatch_ScansShareTheLimit(t *testing.T) {
	for _, test := range []struct {
		scan   time.Duration
		limits []int64
	}{
		{4 * time.Second, []int64{10, 6, 2}},    // the third times out
		{3 * time.Second, []int64{10, 7, 4, 1}}, // and so does the fourth here
		{2 * time.Second, []int64{10, 8, 6, 4, 2}},
		{3500 * time.Millisecond, []int64{10, 6, 3}}, // a started second counts
	} {
		t.Run(test.scan.String(), func(t *testing.T) {
			s, slow, rows, clock := slowFixture(t, test.scan)
			slow.exit = 1 // du reports errors, as when files vanish
			began := clock.Now()
			if limits := slow.round(t, s); !slices.Equal(limits, test.limits) {
				t.Fatalf("scans with limits %v, want %v", limits, test.limits)
			}
			if took := clock.Now().Sub(began); took > 10*time.Second {
				t.Fatal("the check took", took)
			}
			// A repeated scan that runs out of the rest of the time is an ordinary failure: it neither
			// raises the limit nor ends the sandbox at the last one.
			if got := s.diskChecks[rows[0].ID].check; got != (diskCheck{failures: 1}) {
				t.Fatalf("%+v", got)
			}
		})
	}
}

// A workspace that is never measured ends after its check at the last limit timed out, and the other
// sandboxes are still checked in every round.
func TestWatch_CheckThatNeverFinishes(t *testing.T) {
	s, driver, rows, _ := slowFixture(t, -1, time.Second)
	for i, want := range checkLimits {
		round := driver.round(t, s)
		if len(round) != 2 || !slices.Contains(round, want) || !slices.Contains(round, 10) {
			t.Fatalf("round %d checked with limits %v", i+1, round)
		}
		got, err := s.store.Queries.GetSandbox(context.Background(), rows[0].ID)
		if last := i == len(checkLimits)-1; err != nil || (got.State == string(Running)) == last || last && got.EndReason.String != "disk_check_failed" {
			t.Fatalf("after %d checks: %s %q %v", i+1, got.State, got.EndReason.String, err)
		}
	}
	if round := driver.round(t, s); !slices.Equal(round, []int64{10}) {
		t.Fatal("the other sandbox is not checked:", round)
	}
	if got, err := s.store.Queries.GetSandbox(context.Background(), rows[1].ID); err != nil || got.State != string(Running) {
		t.Fatalf("the other sandbox: %s %v", got.State, err)
	}
}

// The check is the server's own, so the limit of user commands does not shorten it.
func TestWatch_CommandLimitDoesNotCapTheCheck(t *testing.T) {
	s, driver, rows, _ := slowFixture(t, 20*time.Second)
	s.cfg.Limits.Exec.MaxTimeoutSeconds = 5
	if limits := slices.Concat(driver.round(t, s), driver.round(t, s)); !slices.Equal(limits, []int64{10, 30}) {
		t.Fatal(limits)
	}
	if got, err := s.store.Queries.GetSandbox(context.Background(), rows[0].ID); err != nil || got.State != string(Running) {
		t.Fatalf("%s %v", got.State, err)
	}
}

// Mixing timeouts, other failures and successes never keeps a sandbox alive through more than four
// failures in a row, and only a success lowers the count.
func TestCheckStep_MixedFailuresEnd(t *testing.T) {
	results := []checkResult{checkUnder, checkFailed, checkTimedOut}
	var walk func(state diskCheck, inRow, depth int, trail []checkResult)
	walk = func(state diskCheck, inRow, depth int, trail []checkResult) {
		if depth == 9 {
			return
		}
		for _, result := range results {
			next, reason := checkStep(state, result, "gone")
			row := inRow + 1
			switch {
			case result == checkUnder:
				row = 0
				if next.failures != 0 || next.limit != state.limit || reason != "" {
					t.Fatalf("%v then a success: %+v %q", trail, next, reason)
				}
			case next.failures != state.failures+1 || next.limit < state.limit:
				t.Fatalf("%v then %d: %+v", trail, result, next)
			case reason != "":
				if reason != "disk_check_failed" || row > 5 {
					t.Fatalf("%v then %d: %q after %d", trail, result, reason, row)
				}
				continue
			case row >= 5:
				t.Fatalf("%v then %d: still running after %d failures in a row", trail, result, row)
			}
			walk(next, row, depth+1, append(slices.Clip(trail), result))
		}
	}
	walk(diskCheck{}, 0, 0, nil)
}

// At the last limit, a workspace whose first scan reports errors is not ended by its shorter second scan.
func TestWatch_RepeatedScanAtTheLastLimit(t *testing.T) {
	s, slow, rows, _ := slowFixture(t, 35*time.Second)
	slow.exit = 1
	s.diskChecks[rows[0].ID] = watchState{check: diskCheck{limit: len(checkLimits) - 1}}
	if limits := slow.round(t, s); !slices.Equal(limits, []int64{60, 25}) {
		t.Fatal(limits)
	}
	got, err := s.store.Queries.GetSandbox(context.Background(), rows[0].ID)
	if err != nil || got.State != string(Running) || s.diskChecks[rows[0].ID].check != (diskCheck{failures: 1, limit: len(checkLimits) - 1}) {
		t.Fatalf("%s %q %+v %v", got.State, got.EndReason.String, s.diskChecks[rows[0].ID], err)
	}
}
