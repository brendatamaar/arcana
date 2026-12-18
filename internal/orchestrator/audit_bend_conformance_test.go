package orchestrator

import (
	"bufio"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/brendatamaar/arcana/internal/auth"
	"github.com/brendatamaar/arcana/internal/config"
	"github.com/brendatamaar/arcana/internal/events"
	"github.com/brendatamaar/arcana/internal/runtime/fake"
	"github.com/brendatamaar/arcana/internal/store"
)

func loadBendVectors(t *testing.T, prefix string) [][]string {
	t.Helper()
	f, err := os.Open(filepath.Join("..", "..", "specs", "bend", "vectors.txt"))
	if err != nil {
		t.Fatalf("open specs/bend/vectors.txt: %v", err)
	}
	defer func() { _ = f.Close() }()
	var rows [][]string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) > 0 && fields[0] == prefix {
			rows = append(rows, fields[1:])
		}
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if len(rows) == 0 {
		t.Fatalf("no %s vectors found in specs/bend/vectors.txt", prefix)
	}
	return rows
}

func TestAudit_BendConformance_Step(t *testing.T) {
	eventMap := map[string]Event{
		"created":            Created,
		"create_failed":      CreateFailed,
		"destroy_requested":  DestroyRequested,
		"destroyed_instance": DestroyedInstance,
		"expired_instance":   ExpiredInstance,
		"lost_instance":      LostInstance,
	}
	rows := loadBendVectors(t, "STEP")
	for _, r := range rows {
		phase := Phase(r[0])
		ev, ok := eventMap[r[1]]
		if !ok {
			t.Fatalf("unknown event %q", r[1])
		}
		wantNext := Phase(r[2])
		wantPersist := r[3] == "true"

		gotNext, cmds := Step(phase, ev)
		gotPersist := len(cmds) > 0
		for _, p := range cmds {
			if p.From != phase || p.To != wantNext {
				t.Errorf("Step(%s, %s): PersistTransition{From:%s,To:%s}, want {%s,%s}", phase, r[1], p.From, p.To, phase, wantNext)
			}
		}
		if gotNext != wantNext || gotPersist != wantPersist {
			t.Errorf("Step(%s, %s) = (%s, persist=%v), Bend reference = (%s, persist=%v)",
				phase, r[1], gotNext, gotPersist, wantNext, wantPersist)
		}
	}

	// Extra Go-only boundary: invalid Phase strings must not panic or emit PersistState.
	for _, bad := range []Phase{"", "unknown", "RUNNING"} {
		for name, ev := range eventMap {
			next, cmds := Step(bad, ev)
			if next != bad || len(cmds) != 0 {
				t.Errorf("Step(%q, %s) = (%q, %v), want no-op", bad, name, next, cmds)
			}
		}
	}
}

func TestAudit_BendConformance_ExecStep(t *testing.T) {
	stateMap := map[string]execState{
		"running":          execRunning{},
		"cancelling":       execCancelling{},
		"await_cancel":     execAwaitCancel{},
		"await_command":    execAwaitCommand{},
		"completed":        execCompleted{},
		"not_started":      execNotStarted{},
		"failed_uncertain": execFailed{"exec_uncertain"},
		"failed_deadline":  execFailed{"exec_deadline"},
	}
	inputMap := map[string]execInput{
		"command_completed":      commandCompleted{},
		"cancellation_completed": cancellationCompleted{},
		"client_cancelled":       clientCancelled{},
		"helper_failed":          helperFailed{},
		"never_started":          neverStarted{},
		"hard_deadline":          hardDeadline{},
	}
	encodeState := func(s execState) string {
		switch v := s.(type) {
		case execRunning:
			return "running"
		case execCancelling:
			return "cancelling"
		case execAwaitCancel:
			return "await_cancel"
		case execAwaitCommand:
			return "await_command"
		case execCompleted:
			return "completed"
		case execNotStarted:
			return "not_started"
		case execFailed:
			if v.reason == "exec_deadline" {
				return "failed_deadline"
			}
			return "failed_uncertain"
		default:
			return "unknown"
		}
	}
	encodeCmds := func(cmds []execCommand) string {
		if len(cmds) == 0 {
			return "none"
		}
		var hasCancel, hasSchedule bool
		for _, c := range cmds {
			switch v := c.(type) {
			case cancelHelper:
				hasCancel = true
			case scheduleCancelDeadline:
				hasSchedule = true
			case persistExec:
				return "persist"
			case closeExec:
				return "close"
			case destroyExecSandbox:
				if v.reason == "exec_deadline" {
					return "destroy_deadline"
				}
				return "destroy_uncertain"
			}
		}
		if hasCancel && hasSchedule {
			return "cancel_and_schedule"
		}
		return "other"
	}

	rows := loadBendVectors(t, "EXEC")
	for _, r := range rows {
		st, knownState := stateMap[r[0]]
		in, knownInput := inputMap[r[1]]
		if !knownState || !knownInput {
			t.Fatalf("unknown vector %v", r)
		}
		wantNext := r[2]
		wantCmd := r[3]
		gotNext, gotCmds := execStep(st, in)
		if encodeState(gotNext) != wantNext || encodeCmds(gotCmds) != wantCmd {
			t.Errorf("execStep(%s, %s) = (%s, %s), Bend reference = (%s, %s)",
				r[0], r[1], encodeState(gotNext), encodeCmds(gotCmds), wantNext, wantCmd)
		}
	}
}

func TestAudit_BendConformance_CheckStep(t *testing.T) {
	results := map[string]checkResult{"under": checkUnder, "over": checkOver, "failed": checkFailed, "timed_out": checkTimedOut, "no_answer": checkNoAnswer, "gone": checkGone, "skipped": checkSkipped}
	ends := map[string]string{"none": "", "quota": "disk_quota", "failed": "disk_check_failed", "gone": "reason of the check"}
	limits := map[string]int{"10": 0, "30": 1, "60": 2}
	vectors := loadBendVectors(t, "CHECK")
	if len(vectors) != 4*len(checkLimits)*7 {
		t.Fatalf("%d vectors", len(vectors))
	}
	for _, r := range vectors {
		failures, _ := strconv.Atoi(r[0])
		limit, knownLimit := limits[r[1]]
		result, known := results[r[2]]
		wantFailures, _ := strconv.Atoi(r[3])
		wantLimit, knownNext := limits[r[4]]
		end, knownEnd := ends[r[5]]
		if !known || !knownEnd || !knownLimit || !knownNext || checkLimits[limit] != int64(must(strconv.Atoi(r[1]))) {
			t.Fatalf("unknown vector %v", r)
		}
		got, reason := checkStep(diskCheck{failures: failures, limit: limit}, result, "reason of the check")
		// The reference counts up to 3, because from there each failure ends the sandbox, unless it is a
		// timeout below the last limit, which depends on the limit only.
		if min(got.failures, 3) != wantFailures || got.limit != wantLimit || reason != end {
			t.Errorf("checkStep(%v, %s) = (%+v, %q), Bend reference = (%d %d, %q)", r[:2], r[2], got, reason, wantFailures, wantLimit, end)
		}
	}
}

func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

func TestAudit_BendConformance_ReconcileDecision(t *testing.T) {
	actStr := map[reconcileAction]string{
		keepInstance:      "keep",
		removeOrphan:      "remove_orphan",
		markLost:          "mark_lost",
		resumeDestroy:     "resume_destroy",
		removeInterrupted: "remove_interrupted",
	}
	rows := loadBendVectors(t, "RECONCILE")
	for _, r := range rows {
		phase := Phase(r[0])
		present := r[1] == "true"
		interrupted := r[2] == "true"
		want := r[3]
		got := actStr[reconcileDecision(phase, present, interrupted)]
		if got != want {
			t.Errorf("reconcileDecision(%s, present=%v, interrupted=%v) = %s, Bend reference = %s",
				phase, present, interrupted, got, want)
		}
	}
}

func TestAudit_BendConformance_ExpiryReason(t *testing.T) {
	base := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	rows := loadBendVectors(t, "EXPIRY")
	for _, r := range rows {
		phase := Phase(r[0])
		nowSec, _ := strconv.Atoi(r[1])
		expSec, _ := strconv.Atoi(r[2])
		actSec, _ := strconv.Atoi(r[3])
		idleSec, _ := strconv.Atoi(r[4])
		want := r[5]
		if want == "none" {
			want = ""
		}
		got := expiryReason(base.Add(time.Duration(nowSec)*time.Second), expirySnapshot{
			phase:       phase,
			expires:     base.Add(time.Duration(expSec) * time.Second),
			activity:    base.Add(time.Duration(actSec) * time.Second),
			idleSeconds: int64(idleSec),
		})
		if got != want {
			t.Errorf("expiryReason(%s, now=%d, exp=%d, act=%d, idle=%d) = %q, Bend reference = %q",
				phase, nowSec, expSec, actSec, idleSec, got, want)
		}
	}
}

func TestAudit_BendConformance_Ownership(t *testing.T) {
	ctx := context.Background()
	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "own.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	keys := auth.New(database, auth.SystemClock{})
	k1, _, err := keys.Create(ctx, "k1", false)
	if err != nil {
		t.Fatal(err)
	}
	k2, _, err := keys.Create(ctx, "k2", false)
	if err != nil {
		t.Fatal(err)
	}
	admin, _, err := keys.Create(ctx, "admin", true)
	if err != nil {
		t.Fatal(err)
	}
	svc := New(database, fake.New(), config.Default(), SystemClock{})
	sbx1, err := svc.Create(ctx, auth.Principal{ID: k1.ID}, CreateRequest{Template: "base"})
	if err != nil {
		t.Fatal(err)
	}
	sbx2, err := svc.Create(ctx, auth.Principal{ID: k2.ID}, CreateRequest{Template: "base"})
	if err != nil {
		t.Fatal(err)
	}

	idFor := map[string]string{"1": k1.ID, "2": k2.ID}
	sbxFor := map[string]string{"1": sbx1.ID, "2": sbx2.ID}
	for _, r := range loadBendVectors(t, "ACCESS") {
		isAdmin := r[0] == "true"
		pid := idFor[r[1]]
		if isAdmin {
			pid = admin.ID
		}
		targetSbx := sbxFor[r[2]]
		wantAllow := r[3] == "allow"
		_, err := svc.Get(ctx, auth.Principal{ID: pid, Admin: isAdmin}, targetSbx)
		gotAllow := err == nil
		if gotAllow != wantAllow {
			t.Errorf("Service.Get(admin=%v, principal=%s, owner=%s) allow=%v (err=%v), Bend=%v",
				isAdmin, r[1], r[2], gotAllow, err, wantAllow)
		}
		if !wantAllow && !errors.Is(err, ErrNotFound) {
			t.Errorf("Service.Get denied with %v, want ErrNotFound", err)
		}
	}

	for _, r := range loadBendVectors(t, "EVENT") {
		isAdmin := r[0] == "true"
		pid := idFor[r[1]]
		isPool := r[2] == "true"
		ownerID := idFor[r[3]]
		want := r[4] == "true"

		ev := events.Event{Type: events.SandboxCreated, OwnerKeyID: ownerID}
		if isPool {
			ev = events.Event{Type: events.PoolChanged}
		}
		got := events.ForPrincipal(pid, isAdmin)(ev)
		if got != want {
			t.Errorf("events.ForPrincipal(admin=%v, pid=%s, pool=%v, owner=%s) = %v, Bend = %v",
				isAdmin, r[1], isPool, r[3], got, want)
		}
	}
}
