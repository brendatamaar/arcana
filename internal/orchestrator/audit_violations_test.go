//go:build audit

package orchestrator

import (
	"context"
	"testing"
	"time"
)

type healthChecker interface {
	Healthy() bool
}

// V2 (INV-3, Severity: High): Sequential Reap with no per-call Docker deadline.
// Several hung sandboxes at once must NOT block another expired sandbox from being recorded
// destroying (<= 5s) and removed from runtime (<= 60s), and the server must report unhealthy
// while retries are failing and healthy again after recovery.
func TestAudit_V2_INV3_HungDestroyStarvesOtherExpiredSandboxes(t *testing.T) {
	s, driver, owner, _, clock := auditFixture(t)
	ctx := context.Background()
	ttl := int64(60)

	// Create 4 sandboxes: 3 will hang on Destroy, 1 (the highest ID so sequential Reap hits it last) stays responsive.
	sandboxes := make([]string, 0, 4)
	cids := make(map[string]string, 4)
	for range 4 {
		row, err := s.Create(ctx, owner, CreateRequest{Template: "base", TTLSeconds: &ttl})
		if err != nil {
			t.Fatal(err)
		}
		sandboxes = append(sandboxes, row.ID)
		cids[row.ID] = row.ContainerID.String
	}
	// Pick the lexicographically largest ID as the responsive sandbox; the other 3 hang.
	responsiveIdx := 0
	for i := 1; i < len(sandboxes); i++ {
		if sandboxes[i] > sandboxes[responsiveIdx] {
			responsiveIdx = i
		}
	}
	responsiveID := sandboxes[responsiveIdx]
	hungIDs := make([]string, 0, 3)
	hangGates := make([]chan struct{}, 0, 3)
	anyHangHit := make(chan struct{}, 3)
	for i, id := range sandboxes {
		if i == responsiveIdx {
			continue
		}
		hungIDs = append(hungIDs, id)
		g := make(chan struct{})
		hangGates = append(hangGates, g)
		driver.setDestroyFault(cids[id], faultHang, g, anyHangHit)
	}
	t.Cleanup(func() {
		for _, g := range hangGates {
			select {
			case <-g:
			default:
				close(g)
			}
		}
	})

	// Advance clock past TTL + 60s (exceeding both 5s record and 60s runtime deadlines).
	clock.Advance(120 * time.Second)

	reapCtx, cancelReap := context.WithCancel(ctx)
	reapDone := make(chan error, 1)
	go func() { reapDone <- s.Reap(reapCtx) }()

	// Wait with bounded timeout for a hung sandbox to enter driver.Destroy.
	waitSignal(t, anyHangHit, "hung sandbox entered driver.Destroy")

	// 1. Responsive sandbox MUST be recorded destroying/expired (<= 5s) AND gone from runtime (<= 60s).
	gotResp, err := s.Get(ctx, owner, responsiveID)
	if err != nil {
		t.Fatal(err)
	}
	containers, err := driver.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	respRuntimeAlive := false
	for _, c := range containers {
		if c.SandboxID == responsiveID {
			respRuntimeAlive = true
		}
	}

	// 2. All 3 hung sandboxes MUST be recorded 'destroying' (not starved behind the first hung one).
	unrecordedHung := 0
	for _, id := range hungIDs {
		row, err := s.Get(ctx, owner, id)
		if err != nil {
			t.Fatal(err)
		}
		if row.State == string(Running) {
			unrecordedHung++
		}
	}

	// 3. Server MUST report unhealthy while hung destroys are retrying.
	hc, hasHealth := any(s).(healthChecker)
	unhealthyWhileRetrying := hasHealth && !hc.Healthy()

	// Release all hung destroys and verify recovery.
	cancelReap()
	for i, g := range hangGates {
		driver.setDestroyFault(cids[hungIDs[i]], faultNone, nil, nil)
		close(g)
	}
	_ = waitErr(t, reapDone, "Reap after releasing hung destroys")

	if gotResp.State == string(Running) || respRuntimeAlive {
		t.Fatalf("V2 (INV-3) VIOLATED: responsive expired sandbox %s still state=%q runtimeAlive=%v while 3 hung sandboxes blocked Reap (unrecordedHung=%d, unhealthyWhileRetrying=%v)",
			responsiveID, gotResp.State, respRuntimeAlive, unrecordedHung, unhealthyWhileRetrying)
	}
	if unrecordedHung > 0 {
		t.Fatalf("V2 (INV-3) VIOLATED: %d of 3 hung sandboxes were never recorded 'destroying'", unrecordedHung)
	}
	if !unhealthyWhileRetrying {
		t.Fatalf("V2 (INV-3) VIOLATED: service did not report unhealthy while 3 hung destroys were retrying (hasHealth=%v)", hasHealth)
	}

	// 4. After recovery, Reap finishes remaining hung destroys and health recovers.
	if err := s.Reap(ctx); err != nil {
		t.Fatalf("recovery Reap failed: %v", err)
	}
	if !hc.Healthy() {
		t.Fatalf("V2 (INV-3) VIOLATED: service remained unhealthy after all hung destroys recovered")
	}
}

// V4a (INV-4, Severity: High): Docker create did the work but the reply was lost;
// DB row is marked failed, and with no running orphan sweep the container leaks past 5 minutes.
func TestAudit_V4a_INV4_ReplyLostCreateLeaksPast5Minutes(t *testing.T) {
	s, driver, owner, _, clock := auditFixture(t)
	ctx := context.Background()
	driver.setCreateFault("*", faultReplyLost, nil, nil)

	if _, err := s.Create(ctx, owner, CreateRequest{Template: "base"}); err == nil {
		t.Fatal("expected create error on reply lost")
	}

	// Advance clock past INV-4's 5-minute orphan deadline and run periodic maintenance (Reap + Watch).
	clock.Advance(6 * time.Minute)
	_ = s.Reap(ctx)
	_ = s.Watch(ctx)

	instances, err := driver.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(instances) != 0 {
		t.Fatalf("V4a (INV-4) VIOLATED: %d unowned container(s) still leaked after 6 minutes (> 5m deadline): %+v", len(instances), instances)
	}
}

// V4b (INV-4, Severity: High): No 2-minute create deadline in orchestrator.Create.
// A hung driver.Create holds ownership indefinitely without timing out or cancelling.
func TestAudit_V4b_INV4_NoTwoMinuteCreateDeadline(t *testing.T) {
	s, driver, owner, _, clock := auditFixture(t)
	ctx := context.Background()
	hangGate := make(chan struct{})
	hangHit := make(chan struct{}, 1)
	driver.setCreateFault("*", faultHang, hangGate, hangHit)

	createDone := make(chan error, 1)
	go func() {
		_, err := s.Create(ctx, owner, CreateRequest{Template: "base"})
		createDone <- err
	}()
	waitSignal(t, hangHit, "Create entered driver.Create")

	// Advance clock past INV-4's 2-minute create deadline and fire any scheduled timers.
	clock.Advance(3 * time.Minute)
	clock.mu.Lock()
	for _, tm := range clock.timers {
		select {
		case tm.ch <- clock.at:
		default:
		}
	}
	timerCount := len(clock.timers)
	clock.mu.Unlock()

	select {
	case err := <-createDone:
		if err == nil {
			t.Fatal("hung create unexpectedly succeeded")
		}
	default:
		close(hangGate)
		_ = waitErr(t, createDone, "Create after releasing hangGate")
		t.Fatalf("V4b (INV-4) VIOLATED: Create scheduled %d deadline timers and remained hung past 2-minute create deadline", timerCount)
	}
}
