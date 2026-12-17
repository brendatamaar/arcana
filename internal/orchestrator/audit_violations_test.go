package orchestrator

import (
	"context"
	"testing"
	"time"
)

// V4a (INV-4, Severity: High), from the audit: Docker did the work of a create but the reply was lost.
// The row is failed, and without a running sweep the container leaked past 5 minutes.
func TestAudit_V4a_INV4_ReplyLostCreateLeaksPast5Minutes(t *testing.T) {
	s, driver, owner, _, clock := auditFixture(t)
	ctx := context.Background()
	driver.setCreateFault("*", faultReplyLost, nil, nil)

	if _, err := s.Create(ctx, owner, CreateRequest{Template: "base"}); err == nil {
		t.Fatal("expected create error on reply lost")
	}

	// Advance clock past INV-4's 5-minute orphan deadline and run periodic maintenance (Reap, Watch and Sweep).
	clock.Advance(6 * time.Minute)
	_ = s.Reap(ctx)
	_ = s.Watch(ctx)
	_ = s.Sweep(ctx)

	instances, err := driver.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(instances) != 0 {
		t.Fatalf("V4a (INV-4) VIOLATED: %d unowned container(s) still leaked after 6 minutes (> 5m deadline): %+v", len(instances), instances)
	}
}
