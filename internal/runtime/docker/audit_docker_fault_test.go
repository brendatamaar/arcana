package docker

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
)

// auditEngine extends the fake Docker Engine concept from docker_test.go with volume,
// network, and proxy container tracking + injected failures (error / reply lost).
type auditEngine struct {
	mu                   sync.Mutex
	volumes              map[string]map[string]string
	networks             map[string]map[string]string
	containers           map[string]map[string]string
	startFailure         bool
	volumeRemoveFail     bool
	networkRemoveFail    bool
	containerRemoveReply bool // deletes container then returns 500 (reply lost)
	ids                  bool // containers and networks have IDs that differ from their names
}

func (e *auditEngine) objectID(name string) string {
	if e.ids {
		return "id-" + name
	}
	return name
}

func newAuditEngine() *auditEngine {
	return &auditEngine{
		volumes:    make(map[string]map[string]string),
		networks:   make(map[string]map[string]string),
		containers: make(map[string]map[string]string),
	}
}

func (e *auditEngine) serve() http.Handler {
	version := regexp.MustCompile(`^/v[0-9.]+`)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := version.ReplaceAllString(r.URL.Path, "")
		if p == "/_ping" {
			w.Header().Set("API-Version", "1.56")
			w.Header().Set("OSType", "linux")
			w.WriteHeader(200)
			return
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		send := func(status int, v any) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			if v != nil {
				_ = json.NewEncoder(w).Encode(v)
			}
		}
		switch {
		case r.Method == "GET" && p == "/images/test-image/json":
			send(200, map[string]any{"Id": "img-1", "Config": map[string]any{"Volumes": map[string]any{}}})
		case r.Method == "GET" && strings.HasPrefix(p, "/volumes/"):
			name := strings.TrimPrefix(p, "/volumes/")
			if labels, ok := e.volumes[name]; ok {
				send(200, map[string]any{"Name": name, "Labels": labels})
				return
			}
			send(404, map[string]string{"message": "missing"})
		case r.Method == "POST" && p == "/volumes/create":
			var req struct {
				Name   string            `json:"Name"`
				Labels map[string]string `json:"Labels"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			e.volumes[req.Name] = req.Labels
			send(201, map[string]any{"Name": req.Name, "Labels": req.Labels})
		case r.Method == "DELETE" && strings.HasPrefix(p, "/volumes/"):
			if e.volumeRemoveFail {
				send(500, map[string]string{"message": "injected volume remove failure"})
				return
			}
			name := strings.TrimPrefix(p, "/volumes/")
			if _, ok := e.volumes[name]; !ok {
				send(404, map[string]string{"message": "not found"})
				return
			}
			delete(e.volumes, name)
			send(204, nil)
		case r.Method == "GET" && p == "/volumes":
			items := make([]any, 0, len(e.volumes))
			for name, labels := range e.volumes {
				items = append(items, map[string]any{"Name": name, "Labels": labels})
			}
			send(200, map[string]any{"Volumes": items})
		case r.Method == "POST" && p == "/containers/create":
			name := r.URL.Query().Get("name")
			var req struct {
				Labels map[string]string `json:"Labels"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			e.containers[name] = req.Labels
			send(201, map[string]any{"Id": e.objectID(name), "Warnings": []string{}})
		case r.Method == "GET" && p == "/containers/json":
			items := make([]any, 0, len(e.containers))
			for name, labels := range e.containers {
				items = append(items, map[string]any{"Id": e.objectID(name), "Names": []string{"/" + name}, "Labels": labels, "State": "running"})
			}
			send(200, items)
		case r.Method == "GET" && strings.HasSuffix(p, "/json") && strings.HasPrefix(p, "/containers/"):
			id := strings.TrimPrefix(strings.TrimSuffix(strings.TrimPrefix(p, "/containers/"), "/json"), "id-")
			if labels, ok := e.containers[id]; ok {
				send(200, map[string]any{
					"Id":     e.objectID(id),
					"Config": map[string]any{"Labels": labels},
					"State":  map[string]any{"Running": true},
				})
				return
			}
			send(404, map[string]string{"message": "not found"})
		case r.Method == "POST" && strings.HasSuffix(p, "/start") && strings.HasPrefix(p, "/containers/"):
			if e.startFailure {
				send(500, map[string]string{"message": "injected start failure"})
				return
			}
			send(204, nil)
		case r.Method == "DELETE" && strings.HasPrefix(p, "/containers/"):
			id := strings.TrimPrefix(strings.TrimPrefix(p, "/containers/"), "id-")
			if _, ok := e.containers[id]; !ok {
				send(404, map[string]string{"message": "not found"})
				return
			}
			delete(e.containers, id)
			if e.containerRemoveReply {
				send(500, map[string]string{"message": "injected reply lost after remove"})
				return
			}
			send(204, nil)
		case r.Method == "GET" && p == "/networks":
			items := make([]any, 0, len(e.networks))
			for name, labels := range e.networks {
				items = append(items, map[string]any{"Id": e.objectID(name), "Name": name, "Labels": labels})
			}
			send(200, items)
		case r.Method == "GET" && strings.HasPrefix(p, "/networks/"):
			name := strings.TrimPrefix(strings.TrimPrefix(p, "/networks/"), "id-")
			if labels, ok := e.networks[name]; ok {
				send(200, map[string]any{"Id": e.objectID(name), "Name": name, "Labels": labels})
				return
			}
			send(404, map[string]string{"message": "not found"})
		case r.Method == "DELETE" && strings.HasPrefix(p, "/networks/"):
			if e.networkRemoveFail {
				send(500, map[string]string{"message": "injected network remove failure"})
				return
			}
			name := strings.TrimPrefix(strings.TrimPrefix(p, "/networks/"), "id-")
			if _, ok := e.networks[name]; !ok {
				send(404, map[string]string{"message": "not found"})
				return
			}
			delete(e.networks, name)
			send(204, nil)
		default:
			send(404, map[string]string{"message": "unhandled " + r.Method + " " + p})
		}
	})
}

func TestAudit_Docker_FailedCreateCleansUpVolumeWhenEngineHealthy(t *testing.T) {
	engine := newAuditEngine()
	engine.startFailure = true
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
	engine.mu.Lock()
	defer engine.mu.Unlock()
	if len(engine.containers) != 0 || len(engine.volumes) != 0 || len(engine.networks) != 0 {
		t.Fatalf("expected clean rollback on healthy Engine, got containers=%d volumes=%d networks=%d",
			len(engine.containers), len(engine.volumes), len(engine.networks))
	}
}

func TestAudit_Docker_PruneOrphansCleansUnownedVolumeNetworkProxy(t *testing.T) {
	engine := newAuditEngine()
	cfg := testConfig(t)
	ownedID := "sbx_owned222222222222222"
	orphanID := "sbx_orphan22222222222222"

	ownedVol := sandboxName(ownedID) + "-ws"
	orphanVol := sandboxName(orphanID) + "-ws"
	orphanNet := sandboxName(orphanID) + "-net"
	ownedProxy := sandboxName(ownedID) + "-proxy"
	orphanProxy := sandboxName(orphanID) + "-proxy"

	engine.volumes[ownedVol] = map[string]string{"arcana.managed": "true", "arcana.instance": cfg.InstallID, "arcana.sandbox_id": ownedID}
	engine.volumes[orphanVol] = map[string]string{"arcana.managed": "true", "arcana.instance": cfg.InstallID, "arcana.sandbox_id": orphanID}
	engine.networks[orphanNet] = map[string]string{"arcana.managed": "true", "arcana.instance": cfg.InstallID, "arcana.sandbox_id": orphanID}
	engine.containers[ownedProxy] = map[string]string{"arcana.managed": "true", "arcana.instance": cfg.InstallID, "arcana.proxy": "true", "arcana.sandbox_id": ownedID}
	engine.containers[orphanProxy] = map[string]string{"arcana.managed": "true", "arcana.instance": cfg.InstallID, "arcana.proxy": "true", "arcana.sandbox_id": orphanID}

	srv := httptest.NewServer(engine.serve())
	defer srv.Close()

	cfg.Host = srv.URL
	cfg.OCIRuntime = "runsc"
	cfg.Network = &NetworkConfig{ProxyImage: "arcana-proxy:local"}
	driver, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = driver.Close() }()

	if err := driver.PruneOrphans(context.Background(), map[string]bool{ownedID: true}, nil); err != nil {
		t.Fatalf("PruneOrphans failed: %v", err)
	}

	engine.mu.Lock()
	defer engine.mu.Unlock()
	if _, ok := engine.volumes[orphanVol]; ok {
		t.Errorf("orphan volume was not pruned")
	}
	if _, ok := engine.networks[orphanNet]; ok {
		t.Errorf("orphan network was not pruned")
	}
	if _, ok := engine.containers[orphanProxy]; ok {
		t.Errorf("orphan proxy container was not pruned")
	}
	if _, ok := engine.volumes[ownedVol]; !ok {
		t.Errorf("owned volume was wrongly pruned")
	}
	if _, ok := engine.containers[ownedProxy]; !ok {
		t.Errorf("owned proxy container was wrongly pruned")
	}
}

func TestAudit_Docker_DestroyReplyLostRecoversOnRetry(t *testing.T) {
	engine := newAuditEngine()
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
	inst, err := driver.Create(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}

	// Inject reply-lost on ContainerRemove: Docker deletes container, then returns 500.
	engine.mu.Lock()
	engine.containerRemoveReply = true
	engine.mu.Unlock()
	if err := driver.Destroy(context.Background(), inst.ID); err == nil {
		t.Fatal("expected Destroy error on reply-lost 500")
	}

	// Retry once Docker recovers: Destroy must treat 404 on container as already gone and clean up volume.
	engine.mu.Lock()
	engine.containerRemoveReply = false
	engine.mu.Unlock()
	if err := driver.Destroy(context.Background(), inst.ID); err != nil {
		t.Fatalf("retry Destroy failed after reply-lost: %v", err)
	}
	engine.mu.Lock()
	defer engine.mu.Unlock()
	if len(engine.containers) != 0 {
		t.Fatalf("expected 0 containers after retry Destroy, got %d", len(engine.containers))
	}
	if _, ok := engine.volumes[inst.ID+"-ws"]; ok || len(engine.volumes) != 0 {
		t.Fatalf("expected workspace volume %s-ws to be removed after retry Destroy, got %d volume(s)", inst.ID, len(engine.volumes))
	}
}
