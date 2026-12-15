//go:build audit

package docker

import (
	"context"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/brendatamaar/arcana/internal/auth"
	"github.com/brendatamaar/arcana/internal/config"
	"github.com/brendatamaar/arcana/internal/orchestrator"
	"github.com/brendatamaar/arcana/internal/store"
)

// V4 (INV-4, Severity: High): When ContainerStart fails AND the best-effort VolumeRemove
// during Create fails, the named workspace volume stays leaked in Docker Engine.
// After Docker recovers, running the periodic sweep MUST remove the leaked volume while
// keeping an owned sandbox's container and volume intact.
func TestAudit_V4_Docker_PartialCreateCleanupFailureLeaksVolume(t *testing.T) {
	ctx := context.Background()
	engine := newAuditEngine()
	srv := httptest.NewServer(engine.serve())
	defer srv.Close()

	dcfg := testConfig(t)
	dcfg.Host = srv.URL
	dcfg.OCIRuntime = "runsc"
	driver, err := New(dcfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = driver.Close() }()

	database, err := store.Open(ctx, filepath.Join(t.TempDir(), "v4_docker.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	keys := auth.New(database, auth.SystemClock{})
	owner, _, err := keys.Create(ctx, "owner", false)
	if err != nil {
		t.Fatal(err)
	}

	ocfg := config.Default()
	ocfg.Workspace.Backend = "volume"
	ocfg.Templates = []config.Template{{Name: "base", Image: "test-image"}}
	svc := orchestrator.New(database, driver, ocfg, orchestrator.SystemClock{})

	// 1. Create an owned sandbox whose container and volume MUST survive the sweep.
	owned, err := svc.Create(ctx, auth.Principal{ID: owner.ID}, orchestrator.CreateRequest{Template: "base"})
	if err != nil {
		t.Fatalf("creating owned sandbox: %v", err)
	}
	ownedVol := sandboxName(owned.ID) + "-ws"
	ownedContainer := sandboxName(owned.ID)

	// 2. Fail a second Create on ContainerStart AND fail its best-effort VolumeRemove.
	engine.mu.Lock()
	engine.startFailure = true
	engine.volumeRemoveFail = true
	engine.mu.Unlock()
	if _, err := svc.Create(ctx, auth.Principal{ID: owner.ID}, orchestrator.CreateRequest{Template: "base"}); err == nil {
		t.Fatal("expected Create to fail on injected start failure")
	}

	// 3. Docker recovers; run the running sweep (currently no running sweep exists on Service).
	engine.mu.Lock()
	engine.startFailure = false
	engine.volumeRemoveFail = false
	engine.mu.Unlock()

	if sweeper, ok := any(svc).(interface{ Sweep(context.Context) error }); ok {
		if err := sweeper.Sweep(ctx); err != nil {
			t.Fatalf("Sweep failed: %v", err)
		}
	}
	if err := svc.Reap(ctx); err != nil {
		t.Fatalf("Reap failed: %v", err)
	}

	// 4. Assert: leaked volume is gone AND owned sandbox's volume + container remain.
	engine.mu.Lock()
	defer engine.mu.Unlock()
	if _, ok := engine.volumes[ownedVol]; !ok {
		t.Fatalf("owned sandbox volume %s was wrongly removed", ownedVol)
	}
	if _, ok := engine.containers[ownedContainer]; !ok {
		t.Fatalf("owned sandbox container %s was wrongly removed", ownedContainer)
	}
	if len(engine.volumes) != 1 {
		t.Fatalf("V4 (INV-4) VIOLATED: %d managed volume(s) remain after sweep (want 1 owned volume %s; %d leaked volume(s))",
			len(engine.volumes), ownedVol, len(engine.volumes)-1)
	}
}
