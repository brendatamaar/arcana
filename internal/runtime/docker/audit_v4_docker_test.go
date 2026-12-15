//go:build audit

package docker

import (
	"context"
	"net/http/httptest"
	"testing"
)

// V4 (INV-4, Severity: High): When ContainerStart fails AND the best-effort VolumeRemove
// during Create fails, the named workspace volume stays leaked in Docker Engine (no running
// sweep exists; only a full server restart calling PruneOrphans cleans it up).
func TestAudit_V4_Docker_PartialCreateCleanupFailureLeaksVolume(t *testing.T) {
	engine := newAuditEngine()
	engine.startFailure = true
	engine.volumeRemoveFail = true
	srv := httptest.NewServer(engine.serve())
	defer srv.Close()

	cfg := testConfig(t)
	cfg.Host = srv.URL
	cfg.OCIRuntime = "runsc"
	driver, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = driver.Close() }()

	spec := testSpec()
	spec.WorkspaceBackend = "volume"
	if _, err := driver.Create(context.Background(), spec); err == nil {
		t.Fatal("expected Create to fail on injected start failure")
	}

	// Docker recovers after the transient cleanup failure, but no running sweep exists in Driver/Service.
	engine.mu.Lock()
	engine.volumeRemoveFail = false
	leakedVolumes := len(engine.volumes)
	engine.mu.Unlock()

	if leakedVolumes > 0 {
		t.Fatalf("V4 (INV-4) VIOLATED: %d managed volume(s) leaked in Docker Engine after failed Create cleanup (no running sweep reclaims it without restart)", leakedVolumes)
	}
}
