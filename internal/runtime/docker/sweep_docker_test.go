package docker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/brendatamaar/arcana/internal/auth"
	"github.com/brendatamaar/arcana/internal/config"
	"github.com/brendatamaar/arcana/internal/orchestrator"
	"github.com/brendatamaar/arcana/internal/store"
	"github.com/brendatamaar/arcana/internal/store/db"
)

// V4 (INV-4, Severity: High), from the audit: when ContainerStart fails AND the best-effort VolumeRemove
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

	// 3. Docker recovers; run the sweep.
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

// server is a service with its own database on the fake Engine.
func server(t *testing.T, driver *Driver) (*orchestrator.Service, *store.Store, auth.Principal) {
	t.Helper()
	database, err := store.Open(t.Context(), filepath.Join(t.TempDir(), "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	key, _, err := auth.New(database, auth.SystemClock{}).Create(t.Context(), "owner", false)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Templates = []config.Template{{Name: "base", Image: "test-image"}}
	return orchestrator.New(database, driver, cfg, orchestrator.SystemClock{}), database, auth.Principal{ID: key.ID}
}

// record writes the row of a sandbox that the Engine already has.
func record(t *testing.T, database *store.Store, owner auth.Principal, id, state string) {
	t.Helper()
	now := time.Now().UTC()
	if _, err := database.Queries.CreateSandbox(t.Context(), db.CreateSandboxParams{ID: id, OwnerKeyID: owner.ID, Template: "base", Runtime: "docker", State: state, Source: "cold", NetworkMode: "allowlist", CreatedAt: now, ExpiresAt: now.Add(time.Hour), IdleTimeoutSeconds: 3600, LastActivityAt: now}); err != nil {
		t.Fatal(err)
	}
}

// At startup too, one resource with an unexpected label or name protects everything of its sandbox.
func TestStartup_UnclearResourceProtectsItsSandbox(t *testing.T) {
	name := sandboxName(sandboxA)
	for kind, mark := range map[string]func(*startupEngine){
		"container": func(e *startupEngine) { e.relabel(e.containers, name, "arcana.run_id", "run_1") },
		"proxy":     func(e *startupEngine) { e.relabel(e.containers, name+"-proxy", "arcana.run_id", "run_1") },
		"network":   func(e *startupEngine) { e.relabel(e.networks, name+"-net", "arcana.run_id", "run_1") },
		"volume":    func(e *startupEngine) { e.relabel(e.volumes, name+"-ws", "arcana.run_id", "run_1") },
		"list": func(e *startupEngine) {
			e.hook = func(w http.ResponseWriter, _, path string) bool {
				if path == "/volumes" {
					w.WriteHeader(500)
				}
				return path == "/volumes"
			}
		},
	} {
		t.Run(kind, func(t *testing.T) {
			engine, driver := startupFixture(t)
			for _, id := range []string{sandboxA, sandboxB} {
				engine.add(id)
				engine.addContainer(id, "running")
			}
			mark(engine)
			service, _, _ := server(t, driver)
			if err := service.Reconcile(t.Context()); err != nil {
				t.Fatal(err)
			}
			want := map[bool]string{true: "cpnv", false: ""}[kind == "list"]
			if engine.has(sandboxA) != "cpnv" || engine.has(sandboxB) != want {
				t.Fatalf("left %q and %q", engine.has(sandboxA), engine.has(sandboxB))
			}
		})
	}
}

// D3 and S1: a sweep sends no change for a sandbox with an owner, whether it runs or is being destroyed.
func TestSweep_OwnedSandboxIsNotTouched(t *testing.T) {
	engine, driver := startupFixture(t)
	driver.restartProxy = func(_ context.Context, id string, _ netip.Prefix, _ []string) error {
		t.Error("restarted the proxy of", id)
		return nil
	}
	service, database, owner := server(t, driver)
	for _, id := range []string{sandboxA, sandboxB, sandboxC} {
		engine.add(id)
		engine.addContainer(id, "running")
	}
	record(t, database, owner, sandboxA, "running")
	record(t, database, owner, sandboxB, "destroying")
	record(t, database, owner, sandboxC, "failed")
	if err := service.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	expect(t, engine, map[string]string{sandboxA: "cpnv", sandboxB: "cpnv", sandboxC: ""})
	for _, call := range engine.changes() {
		if !strings.Contains(call, sandboxC) {
			t.Fatal("changed something in use:", call)
		}
	}
}

// S2 and N1 to N4: a refused or unsafe delete stops its own sandbox only, at startup and later.
func TestSweep_OneRefusedDeleteDoesNotStopTheOthers(t *testing.T) {
	for i, refused := range []string{"/containers/" + sandboxName(sandboxA), "/containers/" + sandboxName(sandboxA) + "-proxy", "/networks/" + sandboxName(sandboxA) + "-net", "/volumes/" + sandboxName(sandboxA) + "-ws"} {
		t.Run(refused, func(t *testing.T) {
			engine, driver := startupFixture(t)
			service, _, _ := server(t, driver)
			for _, id := range []string{sandboxA, sandboxB, sandboxC} {
				engine.add(id)
			}
			if i == 0 {
				engine.addContainer(sandboxA, "created")
			}
			engine.hook = func(w http.ResponseWriter, method, path string) bool {
				if method == "DELETE" && path == refused {
					w.WriteHeader(409)
					return true
				}
				return false
			}
			if err := service.Reconcile(t.Context()); err != nil {
				t.Fatal("leftovers must not stop startup:", err)
			}
			// A container that startup found belongs to the retried destroys, which report it themselves.
			if err := service.Sweep(t.Context()); err == nil && service.Healthy() {
				t.Fatal("nothing reports the leftover")
			}
			if engine.has(sandboxA) == "" {
				t.Fatal("fixture: nothing was refused")
			}
			expect(t, engine, map[string]string{sandboxB: "", sandboxC: ""})
		})
	}
}

// D5 and D6: containers that appear although their create failed, at once or long after it.
func TestSweep_LateContainers(t *testing.T) {
	engine, driver := startupFixture(t)
	service, database, owner := server(t, driver)
	inner := engine.serve()
	late := ""
	engine.hookRequest = func(w http.ResponseWriter, r *http.Request, path string) bool {
		if r.Method != "POST" || path != "/containers/create" {
			return false
		}
		if late == "" { // the first one is created, but the reply is an error
			inner.ServeHTTP(httptest.NewRecorder(), r)
		}
		late = strings.TrimPrefix(r.URL.Query().Get("name"), "sbx-")
		w.WriteHeader(500)
		return true
	}
	fail := func() string {
		t.Helper()
		if _, err := service.Create(t.Context(), owner, orchestrator.CreateRequest{Template: "base"}); err == nil {
			t.Fatal("fixture")
		}
		row, err := database.Queries.GetSandbox(t.Context(), late)
		if err != nil || row.State != "failed" {
			t.Fatal(row.State, err)
		}
		return late
	}
	first := fail()
	if !strings.HasPrefix(engine.has(first), "c") {
		t.Fatal("fixture: no container")
	}
	second := fail()
	if err := service.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	expect(t, engine, map[string]string{first: "", second: ""})
	engine.addContainer(second, "created")
	if err := service.Sweep(t.Context()); err != nil {
		t.Fatal(err)
	}
	expect(t, engine, map[string]string{second: ""})
}
