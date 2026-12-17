package docker

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moby/moby/client"

	"github.com/brendatamaar/arcana/internal/runtime"
)

const (
	sandboxA = "sbx_aaaaaaaaaaaaaaaaaaaa"
	sandboxB = "sbx_bbbbbbbbbbbbbbbbbbbb"
	sandboxC = "sbx_cccccccccccccccccccc"
)

// startupEngine is auditEngine plus container states, the proxy image and a hook
// that sees each request first and may answer it.
type startupEngine struct {
	*auditEngine
	states  map[string]string
	noImage bool
	hook    func(w http.ResponseWriter, method, path string) bool
	// hookRequest is hook for a test that needs the whole request.
	hookRequest func(w http.ResponseWriter, r *http.Request, path string) bool
	outage      atomic.Int32 // 0 answers, 1 refuses every request, 2 hangs
	callsMu     sync.Mutex
	calls       []string
}

var apiVersion = regexp.MustCompile(`^/v[0-9.]+`)

func startupFixture(t *testing.T) (*startupEngine, *Driver) {
	t.Helper()
	engine := &startupEngine{auditEngine: newAuditEngine(), states: map[string]string{}}
	inner := engine.serve()
	reply := func(w http.ResponseWriter, status int, value any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(value)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := apiVersion.ReplaceAllString(r.URL.Path, "")
		engine.callsMu.Lock()
		engine.calls = append(engine.calls, r.Method+" "+path)
		engine.callsMu.Unlock()
		switch engine.outage.Load() {
		case 1:
			panic(http.ErrAbortHandler)
		case 2:
			<-r.Context().Done()
			return
		}
		if engine.hook != nil && engine.hook(w, r.Method, path) || engine.hookRequest != nil && engine.hookRequest(w, r, path) {
			return
		}
		switch {
		case r.Method == "GET" && path == "/images/proxy-image/json":
			if engine.noImage {
				reply(w, 404, map[string]string{"message": "no such image"})
			} else {
				reply(w, 200, map[string]any{"Id": "img-proxy"})
			}
		case r.Method == "GET" && path == "/containers/json":
			// Docker omits stopped and created containers unless all=1.
			engine.mu.Lock()
			items := []any{}
			for name, labels := range engine.containers {
				state := engine.states[name]
				if state == "" {
					state = "running"
				}
				if state == "running" || r.URL.Query().Get("all") == "1" {
					items = append(items, map[string]any{"Id": engine.objectID(name), "Names": []string{"/" + name}, "Labels": labels, "State": state})
				}
			}
			engine.mu.Unlock()
			reply(w, 200, items)
		default:
			inner.ServeHTTP(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	cfg := testConfig(t)
	cfg.Host = srv.URL
	cfg.Network = &NetworkConfig{ProxyImage: "proxy-image"}
	driver, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = driver.Close() })
	return engine, driver
}

// add puts every resource of one sandbox in the engine.
func (e *startupEngine) add(id string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	labels := func(extra ...string) map[string]string {
		result := map[string]string{"arcana.managed": "true", "arcana.instance": "test-install", "arcana.sandbox_id": id}
		for i := 0; i < len(extra); i += 2 {
			result[extra[i]] = extra[i+1]
		}
		return result
	}
	e.volumes[sandboxName(id)+"-ws"] = labels()
	e.networks[sandboxName(id)+"-net"] = labels("arcana.subnet", "10.1.0.0/28", "arcana.allow", "[]")
	e.containers[sandboxName(id)+"-proxy"] = labels("arcana.proxy", "true")
}

func (e *startupEngine) addContainer(id, state string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.containers[sandboxName(id)] = map[string]string{"arcana.managed": "true", "arcana.instance": "test-install", "arcana.sandbox_id": id}
	e.states[sandboxName(id)] = state
}

// has reports which of the sandbox's resources exist, as "cpnv" for container, proxy, network, volume.
func (e *startupEngine) has(id string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	result := ""
	for _, item := range []struct {
		code string
		in   map[string]map[string]string
		name string
	}{{"c", e.containers, ""}, {"p", e.containers, "-proxy"}, {"n", e.networks, "-net"}, {"v", e.volumes, "-ws"}} {
		if _, ok := item.in[sandboxName(id)+item.name]; ok {
			result += item.code
		}
	}
	return result
}

func expect(t *testing.T, e *startupEngine, want map[string]string) {
	t.Helper()
	for id, resources := range want {
		if got := e.has(id); got != resources {
			t.Errorf("%s has %q, want %q", id, got, resources)
		}
	}
}

// N1 and N2: the container appears after Destroy has looked for it.
func TestNetworkCheck_LateContainerKeepsItsNetwork(t *testing.T) {
	for _, state := range []string{"created", "exited", "running"} {
		t.Run(state, func(t *testing.T) {
			engine, driver := startupFixture(t)
			engine.add(sandboxA)
			var late sync.Once
			engine.hook = func(_ http.ResponseWriter, _, path string) bool {
				if path == "/containers/"+sandboxName(sandboxA)+"-proxy/json" {
					late.Do(func() { engine.addContainer(sandboxA, state) })
				}
				return false
			}
			if err := driver.Destroy(t.Context(), sandboxName(sandboxA)); err == nil {
				t.Fatal("Destroy reported success with a container left")
			}
			expect(t, engine, map[string]string{sandboxA: "cnv"})
			if err := driver.Destroy(t.Context(), sandboxName(sandboxA)); err != nil {
				t.Fatal(err)
			}
			expect(t, engine, map[string]string{sandboxA: ""})
		})
	}
}

// N3
func TestNetworkCheck_ProxyDoesNotBlock(t *testing.T) {
	engine, driver := startupFixture(t)
	engine.add(sandboxA)
	// Another sandbox's container says nothing about this network.
	engine.add(sandboxB)
	engine.addContainer(sandboxB, "running")
	if err := driver.Destroy(t.Context(), sandboxName(sandboxA)); err != nil {
		t.Fatal(err)
	}
	expect(t, engine, map[string]string{sandboxA: "", sandboxB: "cpnv"})
}

// N4
func TestNetworkCheck_ListErrorDeletesNothing(t *testing.T) {
	engine, driver := startupFixture(t)
	engine.add(sandboxA)
	failing := true
	engine.hook = func(w http.ResponseWriter, _, path string) bool {
		if path == "/containers/json" && failing {
			w.WriteHeader(500)
			return true
		}
		return false
	}
	if err := driver.Destroy(t.Context(), sandboxName(sandboxA)); err == nil {
		t.Fatal("Destroy reported success")
	}
	expect(t, engine, map[string]string{sandboxA: "pnv"})
	failing = false
	if err := driver.Destroy(t.Context(), sandboxName(sandboxA)); err != nil {
		t.Fatal(err)
	}
	expect(t, engine, map[string]string{sandboxA: ""})
}

// N1 to N4 in the startup cleanup, where the proxy stays as well.
func TestPruneOrphans_NetworkCheck(t *testing.T) {
	engine, driver := startupFixture(t)
	engine.add(sandboxA)
	engine.add(sandboxB)
	engine.addContainer(sandboxA, "created")
	engine.hook = func(w http.ResponseWriter, method, path string) bool {
		if method == "DELETE" && path == "/volumes/"+sandboxName(sandboxA)+"-ws" {
			w.WriteHeader(409)
			return true
		}
		return false
	}
	err := driver.PruneOrphans(t.Context(), nil, nil)
	var leftovers runtime.Leftovers
	if !errors.As(err, &leftovers) || !strings.Contains(err.Error(), sandboxA) {
		t.Fatal(err)
	}
	expect(t, engine, map[string]string{sandboxA: "cpnv", sandboxB: ""})
	engine.hook = func(w http.ResponseWriter, _, path string) bool {
		if path == "/containers/json" {
			w.WriteHeader(500)
			return true
		}
		return false
	}
	engine.add(sandboxB)
	if err = driver.PruneOrphans(t.Context(), nil, nil); !errors.As(err, &leftovers) {
		t.Fatal(err)
	}
	expect(t, engine, map[string]string{sandboxA: "cpnv", sandboxB: "pnv"})
}

// S1
func TestPruneOrphans_BusyIsSkippedCompletely(t *testing.T) {
	engine, driver := startupFixture(t)
	for _, id := range []string{sandboxA, sandboxB, sandboxC} {
		engine.add(id)
	}
	if err := driver.PruneOrphans(t.Context(), map[string]bool{sandboxC: true}, map[string]bool{sandboxA: true}); err != nil {
		t.Fatal(err)
	}
	expect(t, engine, map[string]string{sandboxA: "pnv", sandboxB: "", sandboxC: "pnv"})
	for _, call := range engine.calls {
		if strings.HasPrefix(call, "POST") {
			t.Fatal("cleanup must not restart a proxy:", call)
		}
	}
}

// S2
func TestPruneOrphans_OneRefusedDeleteDoesNotStopTheOthers(t *testing.T) {
	for _, refused := range []string{"/volumes/" + sandboxName(sandboxA) + "-ws", "/networks/" + sandboxName(sandboxA) + "-net", "/containers/" + sandboxName(sandboxA) + "-proxy"} {
		t.Run(refused, func(t *testing.T) {
			engine, driver := startupFixture(t)
			for _, id := range []string{sandboxA, sandboxB, sandboxC} {
				engine.add(id)
			}
			engine.hook = func(w http.ResponseWriter, method, path string) bool {
				if method == "DELETE" && path == refused {
					w.WriteHeader(409)
					return true
				}
				return false
			}
			var leftovers runtime.Leftovers
			if err := driver.PruneOrphans(t.Context(), nil, nil); !errors.As(err, &leftovers) || !strings.Contains(err.Error(), sandboxA) {
				t.Fatal(err)
			}
			if engine.has(sandboxA) == "" {
				t.Fatal("fixture: nothing was refused")
			}
			expect(t, engine, map[string]string{sandboxB: "", sandboxC: ""})
		})
	}
}

// S3: each sandbox has its own limit, several run at once and the whole call has a limit too.
func TestPruneOrphans_HungDeletesEndWithinTheLimit(t *testing.T) {
	engine, driver := startupFixture(t)
	if driver.limits != defaultLimits || defaultLimits != (limits{list: 15 * time.Second, proxy: 20 * time.Second, check: 5 * time.Second, pruneAll: 20 * time.Second, pruneOne: 10 * time.Second}) {
		t.Fatalf("the Helm startup probe is computed from these limits: %+v", driver.limits)
	}
	driver.limits.pruneOne, driver.limits.pruneAll = 200*time.Millisecond, 10*time.Second
	ids := []string{sandboxA, sandboxB, sandboxC, "sbx_dddddddddddddddddddd", "sbx_eeeeeeeeeeeeeeeeeeee"}
	for _, id := range ids {
		engine.add(id)
	}
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	var hung atomic.Int32
	hung.Store(1)
	engine.hook = func(_ http.ResponseWriter, method, path string) bool {
		for _, id := range ids[:hung.Load()] {
			if method == "DELETE" && path == "/volumes/"+sandboxName(id)+"-ws" {
				<-release
				return true
			}
		}
		return false
	}
	var leftovers runtime.Leftovers
	started := time.Now()
	if err := driver.PruneOrphans(t.Context(), nil, nil); !errors.As(err, &leftovers) {
		t.Fatal(err)
	}
	if took := time.Since(started); took > 5*time.Second {
		t.Fatalf("one hung delete used the time of all: %s", took)
	}
	expect(t, engine, map[string]string{ids[0]: "v", ids[1]: "", ids[2]: "", ids[3]: "", ids[4]: ""})

	hung.Store(int32(len(ids))) // #nosec G115 -- five
	for _, id := range ids {
		engine.add(id)
	}
	driver.limits.pruneOne, driver.limits.pruneAll = 10*time.Second, 200*time.Millisecond
	started = time.Now()
	if err := driver.PruneOrphans(t.Context(), nil, nil); !errors.As(err, &leftovers) {
		t.Fatal(err)
	}
	if took := time.Since(started); took > 5*time.Second {
		t.Fatalf("took %s", took)
	}
}

// P1: nothing is touched before the image is known to exist.
func TestRestoreProxies_MissingImageChangesNothing(t *testing.T) {
	engine, driver := startupFixture(t)
	engine.add(sandboxA)
	engine.addContainer(sandboxA, "running")
	engine.noImage = true
	tried, failed, err := driver.RestoreProxies(t.Context(), map[string]bool{sandboxA: true})
	if err == nil || !strings.Contains(err.Error(), "proxy-image") || tried != 0 || len(failed) != 0 {
		t.Fatal(tried, failed, err)
	}
	expect(t, engine, map[string]string{sandboxA: "cpnv"})
	for _, call := range engine.calls {
		if !strings.HasPrefix(call, "GET") && !strings.HasPrefix(call, "HEAD") {
			t.Fatal("changed something:", call)
		}
	}
	// Without a kept allowlist sandbox the image is not needed.
	if _, _, err = driver.RestoreProxies(t.Context(), map[string]bool{sandboxB: true}); err != nil {
		t.Fatal(err)
	}
	driver.config.Network = nil
	if _, _, err = driver.RestoreProxies(t.Context(), map[string]bool{sandboxA: true}); err == nil {
		t.Fatal("proxies cannot be restored without their configuration")
	}
	expect(t, engine, map[string]string{sandboxA: "cpnv"})
}

// P2 to P4 at driver level: one more try, every result reported, each try limited.
func TestRestoreProxies_RetriesOnceAndReportsEach(t *testing.T) {
	engine, driver := startupFixture(t)
	ids := []string{sandboxA, sandboxB, sandboxC}
	keep := map[string]bool{}
	for _, id := range ids {
		engine.add(id)
		keep[id] = true
	}
	engine.add("sbx_dddddddddddddddddddd") // not kept
	driver.limits.proxy = 100 * time.Millisecond
	var mu sync.Mutex
	tries := map[string]int{}
	driver.restartProxy = func(ctx context.Context, id string, subnet netip.Prefix, _ []string) error {
		mu.Lock()
		tries[id]++
		try := tries[id]
		mu.Unlock()
		if subnet.String() != "10.1.0.0/28" {
			t.Error(subnet)
		}
		switch {
		case id == sandboxA: // hangs every time
			<-ctx.Done()
			return ctx.Err()
		case id == sandboxB && try == 1:
			return errors.New("once")
		}
		return nil
	}
	tried, failed, err := driver.RestoreProxies(t.Context(), keep)
	if err != nil || tried != 3 || len(failed) != 1 || failed[sandboxA] == nil {
		t.Fatal(tried, failed, err)
	}
	if tries[sandboxA] != 2 || tries[sandboxB] != 2 || tries[sandboxC] != 1 || len(tries) != 3 {
		t.Fatal(tries)
	}
}

// A Docker that stops answering must never end a sandbox, also when some proxies restarted before it.
func TestRestoreProxies_DockerStopsAnswering(t *testing.T) {
	ids := []string{sandboxA, sandboxB, sandboxC}
	setup := func(t *testing.T) (*Driver, *atomic.Int32, map[string]bool) {
		engine, driver := startupFixture(t)
		keep := map[string]bool{}
		for _, id := range ids {
			engine.add(id)
			keep[id] = true
		}
		driver.limits.proxy, driver.limits.check = 200*time.Millisecond, 200*time.Millisecond
		return driver, &engine.outage, keep
	}
	ask := func(ctx context.Context, driver *Driver, id string) error {
		_, err := driver.client.NetworkInspect(ctx, sandboxName(id)+"-net", client.NetworkInspectOptions{})
		return err
	}
	stopped := func(t *testing.T, tried int, failed map[string]error, err error) {
		t.Helper()
		if err == nil || tried != 0 || len(failed) != 0 {
			t.Fatalf("a shared problem was blamed on single sandboxes: tried %d, failed %v, error %v", tried, failed, err)
		}
		if !strings.Contains(err.Error(), "Docker stopped answering") || !strings.Contains(err.Error(), "no sandbox was ended") {
			t.Fatal(err)
		}
	}

	for name, kind := range map[string]int32{"refuses": 1, "hangs": 2} {
		t.Run("after the first proxy, Docker "+name, func(t *testing.T) {
			driver, outage, keep := setup(t)
			first := make(chan struct{})
			var tries atomic.Int32
			driver.restartProxy = func(ctx context.Context, id string, _ netip.Prefix, _ []string) error {
				tries.Add(1)
				if id == sandboxA {
					err := ask(ctx, driver, id)
					outage.Store(kind)
					close(first)
					return err
				}
				<-first
				return ask(ctx, driver, id)
			}
			tried, failed, err := driver.RestoreProxies(t.Context(), keep)
			stopped(t, tried, failed, err)
			if tries.Load() != 3 {
				t.Fatal("round 2 started although Docker did not answer")
			}
		})
	}

	t.Run("in round 1 only", func(t *testing.T) {
		driver, outage, keep := setup(t)
		var start sync.Once
		var mu sync.Mutex
		tries := map[string]int{}
		driver.restartProxy = func(ctx context.Context, id string, _ netip.Prefix, _ []string) error {
			start.Do(func() { outage.Store(1) })
			mu.Lock()
			tries[id]++
			try := tries[id]
			mu.Unlock()
			err := ask(ctx, driver, id)
			if id == sandboxC && try == 1 {
				time.Sleep(100 * time.Millisecond) // the last one to fail; a retry before this is too early
				outage.Store(0)
			}
			return err
		}
		tried, failed, err := driver.RestoreProxies(t.Context(), keep)
		if err != nil || tried != 3 || len(failed) != 0 {
			t.Fatal(tried, failed, err)
		}
	})

	t.Run("in round 2", func(t *testing.T) {
		driver, outage, keep := setup(t)
		var mu sync.Mutex
		tries := map[string]int{}
		again := make(chan struct{})
		driver.restartProxy = func(ctx context.Context, id string, _ netip.Prefix, _ []string) error {
			mu.Lock()
			tries[id]++
			try := tries[id]
			mu.Unlock()
			switch {
			case id == sandboxA:
				return ask(ctx, driver, id)
			case try == 1:
				return errors.New("injected")
			case id == sandboxB:
				err := ask(ctx, driver, id)
				outage.Store(1)
				close(again)
				return err
			}
			<-again
			return ask(ctx, driver, id)
		}
		tried, failed, err := driver.RestoreProxies(t.Context(), keep)
		stopped(t, tried, failed, err)
		if tries[sandboxA] != 1 || tries[sandboxB] != 2 || tries[sandboxC] != 2 {
			t.Fatal(tries)
		}
	})

	t.Run("the server is stopping", func(t *testing.T) {
		driver, _, keep := setup(t)
		driver.limits.proxy = time.Minute
		ctx, cancel := context.WithCancel(t.Context())
		var once sync.Once
		driver.restartProxy = func(ctx context.Context, _ string, _ netip.Prefix, _ []string) error {
			once.Do(cancel)
			<-ctx.Done()
			return ctx.Err()
		}
		if _, _, err := driver.RestoreProxies(ctx, keep); !errors.Is(err, context.Canceled) || strings.Contains(err.Error(), "stopped answering") {
			t.Fatal(err)
		}
	})
}

// At most four proxies restart at once, and round 2 starts only after the whole of round 1.
func TestRestoreProxies_Rounds(t *testing.T) {
	engine, driver := startupFixture(t)
	keep := map[string]bool{}
	for _, c := range "abcdefghi" {
		id := "sbx_" + strings.Repeat(string(c), 20)
		engine.add(id)
		keep[id] = true
	}
	var mu sync.Mutex
	tries := map[string]int{}
	running, most, finished := 0, 0, 0
	four := make(chan struct{})
	driver.restartProxy = func(_ context.Context, id string, _ netip.Prefix, _ []string) error {
		mu.Lock()
		tries[id]++
		try := tries[id]
		if try == 2 && finished < len(keep) {
			t.Errorf("round 2 started after %d of %d first tries", finished, len(keep))
		}
		running++
		if running > most {
			if most = running; most == startupWorkers {
				close(four)
			}
		}
		mu.Unlock()
		select { // until four run at once
		case <-four:
			time.Sleep(5 * time.Millisecond) // a fifth one would show up now
		case <-time.After(5 * time.Second):
		}
		mu.Lock()
		defer mu.Unlock()
		running--
		finished++
		if try == 1 && id != sandboxA {
			return errors.New("once")
		}
		return nil
	}
	tried, failed, err := driver.RestoreProxies(t.Context(), keep)
	if err != nil || tried != 9 || len(failed) != 0 || tries[sandboxA] != 1 || most != startupWorkers {
		t.Fatal(tried, failed, err, tries, most)
	}
}

// A proxy that disappears between inspect and remove is gone, which is what was asked for.
func TestRemoveProxy_AlreadyGone(t *testing.T) {
	engine, driver := startupFixture(t)
	engine.add(sandboxA)
	engine.hook = func(w http.ResponseWriter, method, path string) bool {
		if method == "DELETE" && strings.HasSuffix(path, "-proxy") {
			w.WriteHeader(404)
			return true
		}
		return false
	}
	if err := driver.removeProxy(t.Context(), sandboxA, nil); err != nil {
		t.Fatal(err)
	}
}
