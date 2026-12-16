//go:build audit

package orchestrator

import (
	"context"
	"testing"
	"time"
)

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
