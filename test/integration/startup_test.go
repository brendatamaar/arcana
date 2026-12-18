//go:build linux && integration

package integration

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/brendatamaar/arcana/internal/auth"
	"github.com/brendatamaar/arcana/internal/config"
	"github.com/brendatamaar/arcana/internal/helper"
	"github.com/brendatamaar/arcana/internal/ids"
	"github.com/brendatamaar/arcana/internal/orchestrator"
	dockerruntime "github.com/brendatamaar/arcana/internal/runtime/docker"
	"github.com/brendatamaar/arcana/internal/store"
	"github.com/brendatamaar/arcana/internal/store/db"
)

// dockerProxy passes requests to the real Docker. Its hook sees each one first and may hold or answer
// it, so the daemon itself is never paused.
type dockerProxy struct {
	host string
	// refuse makes new connections fail with "connection refused" and ends idle ones. With cut it also ends
	// those in use, like a daemon that stops. accept undoes it.
	refuse func(cut bool)
	accept func()
	hook   atomic.Pointer[func(w http.ResponseWriter, r *http.Request, path string) bool]

	mu     sync.Mutex
	inside int       // requests that Docker is answering
	last   time.Time // when the latest of them ended
}

// idle reports whether Docker has had nothing to do for this long.
func (p *dockerProxy) idle(d time.Duration) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.inside == 0 && time.Since(p.last) > d
}

func (p *dockerProxy) count(change int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.inside += change
	p.last = time.Now()
}

var dockerAPIVersion = regexp.MustCompile(`^/v[0-9.]+`)

func (p *dockerProxy) set(hook func(w http.ResponseWriter, r *http.Request, path string) bool) {
	p.hook.Store(&hook)
}

func newDockerProxy(t *testing.T) *dockerProxy {
	t.Helper()
	target := &url.URL{Scheme: "http", Host: "docker"}
	proxy := httputil.NewSingleHostReverseProxy(target)
	var connections sync.Map
	proxy.Transport = &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		connection, err := (&net.Dialer{}).DialContext(ctx, "unix", "/var/run/docker.sock")
		if err == nil {
			connections.Store(connection, true)
		}
		return connection, err
	}}
	proxy.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)
	result := &dockerProxy{}
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if hook := result.hook.Load(); hook != nil && (*hook)(w, r, dockerAPIVersion.ReplaceAllString(r.URL.Path, "")) {
			return
		}
		result.count(1)
		defer result.count(-1)
		proxy.ServeHTTP(w, r)
	}))
	socketDir, err := os.MkdirTemp("", "arcana-docker-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(socketDir) })
	socket := filepath.Join(socketDir, "docker.sock")
	if server.Listener, err = net.Listen("unix", socket); err != nil {
		t.Fatal(err)
	}
	server.Start()
	t.Cleanup(server.Close)
	result.host = "unix://" + socket
	result.refuse = func(cut bool) {
		// A socket file that nobody listens on refuses connections. It replaces the real one in one step.
		dead, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket + ".dead", Net: "unix"})
		if err == nil {
			dead.SetUnlinkOnClose(false)
			err = errors.Join(dead.Close(), os.Link(socket, socket+".live"), os.Rename(socket+".dead", socket))
		}
		if err != nil {
			t.Error("refusing connections:", err)
		}
		if !cut {
			server.Config.SetKeepAlivesEnabled(false) // ends idle connections only
			return
		}
		go server.CloseClientConnections() // it waits for the request that this may run in
		connections.Range(func(connection, _ any) bool {
			_ = connection.(net.Conn).Close()
			connections.Delete(connection)
			return true
		})
	}
	result.accept = func() {
		server.Config.SetKeepAlivesEnabled(true)
		if err := os.Rename(socket+".live", socket); err != nil {
			t.Error("accepting connections:", err)
		}
	}
	return result
}

// startup is one data directory with real sandboxes, whose server can be restarted.
type startup struct {
	t         *testing.T
	ctx       context.Context
	proxy     *dockerProxy
	database  *store.Store
	helper    string
	cfg       config.Config
	principal auth.Principal
}

func newStartup(t *testing.T) *startup {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	t.Cleanup(cancel)
	dir := t.TempDir()
	database, err := store.Open(ctx, filepath.Join(dir, "arcana.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	helperPath, err := helper.Install(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	key, _, err := auth.New(database, auth.SystemClock{}).Create(ctx, "startup", false)
	if err != nil {
		t.Fatal(err)
	}
	s := &startup{t: t, ctx: ctx, proxy: newDockerProxy(t), database: database, helper: helperPath, cfg: config.Default(), principal: auth.Principal{ID: key.ID}}
	s.cfg.Limits.Defaults.MemoryMB = 128
	t.Cleanup(func() {
		ctx, done := context.WithTimeout(context.Background(), time.Minute)
		defer done()
		label := "label=arcana.instance=" + database.InstallID
		for _, kind := range [][2][]string{
			{{"ps", "-aq", "--filter", label}, {"rm", "-f"}},
			{{"network", "ls", "-q", "--filter", label}, {"network", "rm"}},
			{{"volume", "ls", "-q", "--filter", label}, {"volume", "rm"}},
		} {
			if found := strings.Fields(docker(t, ctx, kind[0]...)); len(found) > 0 {
				docker(t, ctx, append(kind[1], found...)...)
			}
		}
	})
	return s
}

// serve returns what a newly started server would use.
func (s *startup) serve(proxyImage string) (*orchestrator.Service, *dockerruntime.Driver) {
	s.t.Helper()
	driver, err := dockerruntime.New(dockerruntime.Config{Host: s.proxy.host, OCIRuntime: "runsc", InstallID: s.database.InstallID, HelperPath: s.helper, Network: &dockerruntime.NetworkConfig{SubnetPool: "10.203.0.0/16", SubnetPrefix: 28, ProxyImage: proxyImage, ProxyDNS: []string{"1.1.1.1"}}})
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { _ = driver.Close() })
	return orchestrator.New(s.database, driver, s.cfg, orchestrator.SystemClock{}), driver
}

func (s *startup) create(service *orchestrator.Service, n int) []db.Sandbox {
	s.t.Helper()
	rows := make([]db.Sandbox, n)
	for i := range rows {
		var err error
		if rows[i], err = service.Create(s.ctx, s.principal, orchestrator.CreateRequest{Template: "base", NetworkMode: "allowlist", NetworkAllow: []string{"example.com"}}); err != nil {
			s.t.Fatal(err)
		}
	}
	return rows
}

// interrupt leaves an exec record open, as a crash does, so the next start ends the sandbox.
func (s *startup) interrupt(id string) {
	s.t.Helper()
	exec, err := ids.New("exe")
	if err == nil {
		_, err = s.database.Queries.CreateExec(s.ctx, db.CreateExecParams{ID: exec, SandboxID: id, Command: "[]", StartedAt: time.Now().UTC(), Kind: "user"})
	}
	if err != nil {
		s.t.Fatal(err)
	}
}

// reconcile fails the test if startup takes longer than it may.
func (s *startup) reconcile(service *orchestrator.Service) error {
	s.t.Helper()
	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- service.Reconcile(ctx) }()
	select {
	case err := <-done:
		return err
	case <-time.After(90 * time.Second):
		s.t.Fatal("startup is still waiting for Docker after 90 s")
		return nil
	}
}

func (s *startup) state(id, want, reason string) {
	s.t.Helper()
	row, err := s.database.Queries.GetSandbox(s.ctx, id)
	if err != nil || row.State != want || row.EndReason.String != reason {
		s.t.Fatalf("%s is %s/%q (%v), want %s/%q", id, row.State, row.EndReason.String, err, want, reason)
	}
}

// resources lists what exists in Docker for one sandbox.
func (s *startup) resources(id string) []string {
	s.t.Helper()
	label := "label=arcana.sandbox_id=" + id
	found := strings.Fields(docker(s.t, s.ctx, "ps", "-a", "--filter", label, "--format", "{{.Names}}"))
	found = append(found, strings.Fields(docker(s.t, s.ctx, "network", "ls", "--filter", label, "--format", "{{.Name}}"))...)
	found = append(found, strings.Fields(docker(s.t, s.ctx, "volume", "ls", "--filter", label, "--format", "{{.Name}}"))...)
	for i, name := range found {
		found[i] = strings.TrimPrefix(name, "sbx-"+id)
	}
	slices.Sort(found)
	return found
}

func (s *startup) expect(id string, want ...string) {
	s.t.Helper()
	if got := s.resources(id); !slices.Equal(got, want) {
		s.t.Fatalf("%s has %q in Docker, want %q", id, got, want)
	}
}

func (s *startup) proxyID(id string) string { return s.containerID("sbx-" + id + "-proxy") }

func (s *startup) containerID(name string) string {
	s.t.Helper()
	return strings.TrimSpace(docker(s.t, s.ctx, "inspect", "--format", "{{.Id}}", name))
}

// S1 on real Docker.
func TestStartup_HungDestroyKeepsItsResourcesAndTheOthersGo(t *testing.T) {
	s := newStartup(t)
	first, _ := s.serve("arcana:local")
	rows := s.create(first, 3)
	s.interrupt(rows[0].ID)
	s.interrupt(rows[1].ID)
	release := make(chan struct{})
	defer sync.OnceFunc(func() { close(release) })()
	hung := s.containerID("sbx-" + rows[0].ID)
	s.proxy.set(func(_ http.ResponseWriter, r *http.Request, path string) bool {
		if r.Method == "DELETE" && path == "/containers/"+hung {
			select {
			case <-release:
			case <-r.Context().Done():
			}
			return true
		}
		return false
	})
	service, _ := s.serve("arcana:local")
	if err := s.reconcile(service); err != nil {
		t.Fatal(err)
	}
	s.state(rows[0].ID, "destroying", "lost")
	s.state(rows[1].ID, "failed", "lost")
	s.state(rows[2].ID, "running", "")
	s.expect(rows[0].ID, "", "-net", "-proxy", "-ws")
	s.expect(rows[1].ID)
	s.expect(rows[2].ID, "", "-net", "-proxy", "-ws")
	if service.Healthy() {
		t.Fatal("a hung destroy must be unhealthy")
	}
	s.proxy.set(func(http.ResponseWriter, *http.Request, string) bool { return false })
	if err := service.Reap(s.ctx); err != nil {
		t.Fatal(err)
	}
	s.state(rows[0].ID, "failed", "lost")
	s.expect(rows[0].ID)
	if !service.Healthy() {
		t.Fatal("not healthy after the retry")
	}
}

// S2 on real Docker: a container appears after the cleanup looked for it, so Docker refuses the volume.
func TestStartup_LateContainerDoesNotStopStartup(t *testing.T) {
	s := newStartup(t)
	late, other := "sbx_aaaaaaaaaaaaaaaaaaaa", "sbx_bbbbbbbbbbbbbbbbbbbb"
	for _, id := range []string{late, other} {
		docker(t, s.ctx, append(append([]string{"volume", "create"}, s.labels(id)...), "sbx-"+id+"-ws")...)
	}
	var once sync.Once
	s.proxy.set(func(_ http.ResponseWriter, r *http.Request, path string) bool {
		if r.Method == "GET" && path == "/volumes/sbx-"+late+"-ws" {
			once.Do(func() {
				docker(t, s.ctx, append(append([]string{"create", "--network=none", "--name=sbx-" + late, "-v", "sbx-" + late + "-ws:/workspace"}, s.labels(late)...), "arcana-base:local", "true")...)
			})
		}
		return false
	})
	service, _ := s.serve("arcana:local")
	if err := s.reconcile(service); err != nil {
		t.Fatal(err)
	}
	s.expect(late, "", "-ws")
	s.expect(other)
	// The running sweep finds the container and removes both.
	if err := service.Sweep(s.ctx); err != nil {
		t.Fatal(err)
	}
	s.expect(late)
}

func (s *startup) labels(id string) []string {
	return []string{"--label=arcana.managed=true", "--label=arcana.instance=" + s.database.InstallID, "--label=arcana.sandbox_id=" + id}
}

// N1 and N2 on real Docker, which would delete the network of both containers.
func TestNetwork_ContainerThatIsNotRunningKeepsIt(t *testing.T) {
	for _, state := range []string{"created", "exited"} {
		t.Run(state, func(t *testing.T) {
			s := newStartup(t)
			service, driver := s.serve("arcana:local")
			row := s.create(service, 1)[0]
			var once sync.Once
			s.proxy.set(func(_ http.ResponseWriter, r *http.Request, path string) bool {
				// The sandbox container is gone by now; a late one takes its place.
				if r.Method == "GET" && path == "/networks/sbx-"+row.ID+"-net" {
					once.Do(func() {
						verb := []string{"create"}
						if state == "exited" {
							verb = []string{"run"}
						}
						docker(t, s.ctx, append(append(append(verb, "--name=sbx-"+row.ID, "--network=sbx-"+row.ID+"-net"), s.labels(row.ID)...), "arcana-base:local", "true")...)
					})
				}
				return false
			})
			if err := driver.Destroy(s.ctx, "sbx-"+row.ID); err == nil {
				t.Fatal("Destroy reported success with a container left")
			}
			if found := s.resources(row.ID); !slices.Contains(found, "") || !slices.Contains(found, "-net") {
				t.Fatalf("the container lost its network: %q", found)
			}
			if err := driver.Destroy(s.ctx, "sbx-"+row.ID); err != nil {
				t.Fatal(err)
			}
			s.expect(row.ID)
		})
	}
}

// N5: a failed create removes its own network, although the container it could not remove is still there.
func TestNetwork_FailedCreateRemovesItsOwn(t *testing.T) {
	s := newStartup(t)
	service, _ := s.serve("arcana:local")
	sandbox, proxy := "", ""
	s.proxy.set(func(w http.ResponseWriter, r *http.Request, path string) bool {
		if name := r.URL.Query().Get("name"); path == "/containers/create" && !strings.HasSuffix(name, "-proxy") {
			sandbox = strings.TrimPrefix(name, "sbx-")
			proxy = s.proxyID(sandbox)
			return false
		}
		// From here on only the sandbox container is started or removed, until its proxy goes.
		if sandbox == "" || path == "/containers/"+proxy || strings.HasSuffix(path, "-proxy") || r.Method != "DELETE" && !strings.HasSuffix(path, "/start") || !strings.HasPrefix(path, "/containers/") {
			return false
		}
		http.Error(w, `{"message":"injected"}`, 500)
		return true
	})
	if _, err := service.Create(s.ctx, s.principal, orchestrator.CreateRequest{Template: "base", NetworkMode: "allowlist", NetworkAllow: []string{"example.com"}}); err == nil {
		t.Fatal("the injected failure had no effect")
	}
	if found := s.resources(sandbox); !slices.Contains(found, "") || slices.Contains(found, "-net") || slices.Contains(found, "-proxy") {
		t.Fatalf("want the container without its network: %q", found)
	}
}

// P1 to P4 on real Docker.
func TestStartup_ProxyProblemsNeverEndEverySandbox(t *testing.T) {
	s := newStartup(t)
	first, _ := s.serve("arcana:local")
	rows := s.create(first, 3)
	unchanged := func() {
		t.Helper()
		for _, row := range rows {
			s.state(row.ID, "running", "")
			if found := s.resources(row.ID); !slices.Contains(found, "") || !slices.Contains(found, "-net") || !slices.Contains(found, "-ws") {
				t.Fatalf("%s lost something: %q", row.ID, found)
			}
		}
	}
	before := []string{s.proxyID(rows[0].ID), s.proxyID(rows[1].ID), s.proxyID(rows[2].ID)}

	// P1: the image is missing.
	service, _ := s.serve("arcana-missing:local")
	if err := s.reconcile(service); err == nil || !strings.Contains(err.Error(), "arcana-missing:local") {
		t.Fatal(err)
	}
	unchanged()
	for i, row := range rows {
		if s.proxyID(row.ID) != before[i] {
			t.Fatal("a proxy was replaced although no new one can start")
		}
	}

	// P2: the image exists but cannot run the proxy.
	service, _ = s.serve("arcana-base:local")
	err := s.reconcile(service)
	if err == nil {
		t.Fatal("startup continued without any proxy")
	}
	for _, row := range rows {
		if !strings.Contains(err.Error(), row.ID) {
			t.Fatalf("%v does not name %s", err, row.ID)
		}
	}
	unchanged()

	// P4: each proxy fails once and then works.
	var mu sync.Mutex
	failed := map[string]bool{}
	s.proxy.set(func(w http.ResponseWriter, r *http.Request, path string) bool {
		name := r.URL.Query().Get("name")
		mu.Lock()
		defer mu.Unlock()
		if path != "/containers/create" || !strings.HasSuffix(name, "-proxy") || failed[name] {
			return false
		}
		failed[name] = true
		http.Error(w, `{"message":"injected"}`, 500)
		return true
	})
	service, _ = s.serve("arcana:local")
	if err = s.reconcile(service); err != nil {
		t.Fatal(err)
	}
	if len(failed) != 3 {
		t.Fatal("fixture: not every proxy failed once", failed)
	}
	unchanged()

	// P3: one of three fails every time.
	s.proxy.set(func(w http.ResponseWriter, r *http.Request, path string) bool {
		if path != "/containers/create" || r.URL.Query().Get("name") != "sbx-"+rows[1].ID+"-proxy" {
			return false
		}
		http.Error(w, `{"message":"injected"}`, 500)
		return true
	})
	service, _ = s.serve("arcana:local")
	if err = s.reconcile(service); err != nil {
		t.Fatal(err)
	}
	s.state(rows[0].ID, "running", "")
	s.state(rows[1].ID, "failed", "lost")
	s.state(rows[2].ID, "running", "")
	s.expect(rows[0].ID, "", "-net", "-proxy", "-ws")
	s.expect(rows[1].ID)
	s.expect(rows[2].ID, "", "-net", "-proxy", "-ws")
	cmd := []string{"true"}
	if result, err := service.Exec(s.ctx, s.principal, rows[0].ID, orchestrator.ExecRequest{Cmd: &cmd}); err != nil || result.ExitCode != 0 {
		t.Fatal(result, err)
	}
}

// Docker stops answering while the proxies restart. That is nobody's fault, so nobody ends. The daemon
// itself keeps running: only this server loses it.
func TestStartup_DockerStopsAnsweringWhileProxiesRestart(t *testing.T) {
	s := newStartup(t)
	first, _ := s.serve("arcana:local")
	rows := s.create(first, 3)
	proxyOf := func(r *http.Request, path string) int {
		for i, row := range rows {
			if name := "sbx-" + row.ID + "-proxy"; strings.HasPrefix(path, "/containers/"+name) || path == "/containers/create" && r.URL.Query().Get("name") == name {
				return i
			}
		}
		return -1
	}
	unchanged := func(t *testing.T) {
		t.Helper()
		for _, row := range rows {
			s.state(row.ID, "running", "")
			if found := s.resources(row.ID); !slices.Contains(found, "") || !slices.Contains(found, "-net") || !slices.Contains(found, "-ws") {
				t.Fatalf("%s lost something: %q", row.ID, found)
			}
		}
	}
	stopped := func(t *testing.T, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "Docker stopped answering") || !strings.Contains(err.Error(), "no sandbox was ended") {
			t.Error(err)
		}
		unchanged(t)
	}
	refuse := func(*http.Request) { panic(http.ErrAbortHandler) }
	hang := func(r *http.Request) { <-r.Context().Done() }

	// subtest lets the helpers of s stop the subtest instead of its parent.
	subtest := func(name string, run func(t *testing.T)) {
		t.Run(name, func(t *testing.T) {
			s.t = t
			run(t)
		})
		s.t = t
	}
	// afterFirst returns a function that holds requests for the other proxies until the first one is
	// ready. Until then that one is asked every 50 ms, so a longer pause without any request means
	// that it is. A slow request is not a pause.
	afterFirst := func() func(r *http.Request, which int) {
		var seen atomic.Bool
		return func(r *http.Request, which int) {
			if which == 0 {
				seen.Store(true)
			}
			for which > 0 && r.Context().Err() == nil && (!seen.Load() || !s.proxy.idle(2*time.Second)) {
				time.Sleep(20 * time.Millisecond)
			}
		}
	}

	for name, fail := range map[string]func(*http.Request){"refuses": refuse, "hangs": hang} {
		subtest(name, func(t *testing.T) {
			before := s.proxyID(rows[0].ID)
			wait := afterFirst()
			var down atomic.Bool
			s.proxy.set(func(_ http.ResponseWriter, r *http.Request, path string) bool {
				which := proxyOf(r, path)
				if !down.Load() {
					wait(r, which)
				}
				if which > 0 {
					down.Store(true)
				}
				if down.Load() {
					fail(r)
					return true
				}
				return false
			})
			service, _ := s.serve("arcana:local")
			stopped(t, s.reconcile(service))
			if now := s.proxyID(rows[0].ID); now == before || strings.TrimSpace(docker(t, s.ctx, "inspect", "--format", "{{.State.Running}}", now)) != "true" {
				t.Fatal("fixture: the first proxy did not restart")
			}
		})
	}

	subtest("in round 1 only", func(t *testing.T) {
		// The outage starts with the second sandbox and ends with the third, half a second later.
		began := make(chan struct{})
		var begin, end sync.Once
		var out atomic.Bool
		s.proxy.set(func(_ http.ResponseWriter, r *http.Request, path string) bool {
			refused := false
			switch proxyOf(r, path) {
			case 1:
				begin.Do(func() {
					out.Store(true)
					close(began)
				})
				refused = out.Load()
			case 2:
				end.Do(func() {
					select {
					case <-began:
					case <-r.Context().Done():
					}
					time.Sleep(500 * time.Millisecond)
					out.Store(false)
					refused = true
				})
			}
			if refused {
				refuse(r)
			}
			return false
		})
		service, _ := s.serve("arcana:local")
		if err := s.reconcile(service); err != nil {
			t.Error(err)
		}
		unchanged(t)
	})

	subtest("in round 2", func(t *testing.T) {
		var mu sync.Mutex
		creates := map[int]int{}
		down := false
		wait := afterFirst()
		s.proxy.set(func(w http.ResponseWriter, r *http.Request, path string) bool {
			which := proxyOf(r, path)
			mu.Lock()
			out := down
			mu.Unlock()
			if !out {
				wait(r, which)
			}
			mu.Lock()
			if path == "/containers/create" && which > 0 {
				creates[which]++
				down = down || creates[which] == 2
			}
			stop, broken := down, path == "/containers/create" && which > 0
			mu.Unlock()
			if stop {
				refuse(r)
			}
			if broken {
				http.Error(w, `{"message":"injected"}`, 500)
			}
			return broken
		})
		service, _ := s.serve("arcana:local")
		stopped(t, s.reconcile(service))
	})

	s.proxy.set(func(http.ResponseWriter, *http.Request, string) bool { return false })
	service, _ := s.serve("arcana:local")
	if err := s.reconcile(service); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		s.state(row.ID, "running", "")
		s.expect(row.ID, "", "-net", "-proxy", "-ws")
	}
}

func buildArcana(t *testing.T, ctx context.Context, dir string) string {
	t.Helper()
	binary := filepath.Join(dir, "arcana")
	build := exec.CommandContext(ctx, "go", "build", "-o", binary, "../../cmd/arcana") // #nosec G204 -- fixed compiler and arguments.
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("building arcana: %v: %s", err, output)
	}
	return binary
}

func freeAddress(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	return listener.Addr().String()
}

func writeConfig(t *testing.T, file, dataDir string) (address string) {
	t.Helper()
	address = freeAddress(t)
	text := fmt.Sprintf("data_dir: %s\nserver:\n  listen: %s\n  metrics_listen: %s\nnetwork:\n  proxy_image: arcana:local\n", dataDir, address, freeAddress(t))
	if err := os.WriteFile(file, []byte(text), 0o644); err != nil { // #nosec G306 -- no secrets, and another user reads it.
		t.Fatal(err)
	}
	return address
}

func waitHealth(t *testing.T, ctx context.Context, address string, log func() string) {
	t.Helper()
	for {
		response, err := http.Get("http://" + address + "/v1/health") // #nosec G107 -- loopback address of this test.
		if err == nil {
			_ = response.Body.Close()
			if response.StatusCode == 200 {
				return
			}
		}
		select {
		case <-ctx.Done():
			t.Fatalf("the server did not start: %s", log())
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// T17 with real processes.
func TestServe_SecondServerOnTheSameDataDirIsRefused(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	binary := buildArcana(t, ctx, dir)
	start := func(name string) (*exec.Cmd, *bytes.Buffer, string) {
		file := filepath.Join(dir, name+".yaml")
		address := writeConfig(t, file, data)
		output := &bytes.Buffer{}
		cmd := exec.CommandContext(ctx, binary, "serve", "--config", file) // #nosec G204 -- binary built by this test.
		cmd.Stderr = output
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		return cmd, output, address
	}
	first, _, address := start("first")
	waitHealth(t, ctx, address, func() string { return "first server" })

	second, output, _ := start("second")
	exited := make(chan error, 1)
	go func() { exited <- second.Wait() }()
	var exit *exec.ExitError
	select {
	case err := <-exited:
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			t.Fatal(err)
		}
	case <-time.After(60 * time.Second):
		t.Fatal("two servers run on one data_dir")
	}
	if want := "another arcana serve is already using data_dir " + data; !strings.Contains(output.String(), want) || strings.Contains(output.String(), "runtime driver ready") {
		t.Fatalf("unexpected output: %s", output)
	}
	// Commands that only use the database still work.
	if out, err := exec.CommandContext(ctx, binary, "keys", "list", "--config", filepath.Join(dir, "first.yaml")).CombinedOutput(); err != nil { // #nosec G204 -- as above.
		t.Fatalf("%v: %s", err, out)
	}
	waitHealth(t, ctx, address, func() string { return "the first server stopped" })

	if err := first.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = first.Wait()
	_, output, address = start("third")
	waitHealth(t, ctx, address, func() string { return "a killed server left its lock behind" })
}

// L1: doctor as root and the server as UID 1000, as real processes, in both orders.
func TestDoctorLock_DoctorAsRootServerAsUser(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	socket, err := os.Stat("/var/run/docker.sock")
	if err != nil {
		t.Fatal(err)
	}
	group := strings.TrimSpace(docker(t, ctx, "run", "--rm", "--network=none", "-v", "/var/run/docker.sock:/var/run/docker.sock", "--user=0", "--entrypoint=stat", "arcana-python:local", "-c", "%g", "/var/run/docker.sock"))
	t.Log("socket mode", socket.Mode(), "group", group)
	for _, order := range []string{"server first", "doctor first"} {
		t.Run(order, func(t *testing.T) {
			dir, err := os.MkdirTemp("", "arcana-lock-")
			if err != nil {
				t.Fatal(err)
			}
			data := filepath.Join(dir, "data")
			binary := buildArcana(t, ctx, dir)
			address := writeConfig(t, filepath.Join(dir, "config.yaml"), data)
			if err = os.Chmod(dir, 0o755); err != nil { // #nosec G302 -- the other user must reach the binary.
				t.Fatal(err)
			}
			name := "arcana-lock-" + filepath.Base(dir)
			arcana := func(user string, flags []string, args ...string) []string {
				run := []string{"run", "--user=" + user, "--group-add=" + group, "--network=host", "-v", dir + ":" + dir, "-v", "/var/run/docker.sock:/var/run/docker.sock", "--entrypoint=" + binary}
				return append(append(append(run, flags...), "arcana-python:local"), append(args, "--config", filepath.Join(dir, "config.yaml"))...)
			}
			shell := func(script string) string {
				return strings.TrimSpace(docker(t, ctx, "run", "--rm", "--user=0", "--network=none", "-v", dir+":"+dir, "--entrypoint=sh", "arcana-python:local", "-c", script, "sh", data))
			}
			t.Cleanup(func() {
				_ = exec.Command("docker", "rm", "-f", name).Run() // #nosec G204 -- container of this test.
				shell(`rm -rf "$1"`)
				_ = os.RemoveAll(dir)
			})
			shell(`mkdir -m 700 "$1" && chown 1000:1000 "$1"`)
			serve := func() {
				t.Helper()
				docker(t, ctx, arcana("1000:1000", []string{"-d", "--name=" + name}, "serve")...)
				waitCtx, done := context.WithTimeout(ctx, 90*time.Second)
				defer done()
				waitHealth(t, waitCtx, address, func() string {
					out, _ := exec.Command("docker", "logs", name).CombinedOutput() // #nosec G204 -- as above.
					return string(out)
				})
			}
			doctor := func() {
				t.Helper()
				if out := docker(t, ctx, arcana("0:0", []string{"--rm"}, "doctor")...); !strings.Contains(out, "runsc registered; hardened container and helper cleanup passed") {
					t.Fatalf("the runtime check did not pass: %s", out)
				}
			}
			if order == "server first" {
				serve()
				doctor()
			} else {
				// As after an upgrade: the server's user owns what is in data_dir, but no server with a
				// lock has run yet. (On an empty data_dir, root would own the database and the helper
				// directory, and the server could not open those either.)
				docker(t, ctx, arcana("1000:1000", []string{"--rm"}, "doctor")...)
				doctor()
				if found := shell(`ls "$1"`); strings.Contains(found, "doctor.lock") {
					t.Fatal("doctor created the lock file:", found)
				}
				serve()
				doctor()
			}
			if owner := shell(`stat -c "%u %a" "$1/doctor.lock"`); owner != "1000 600" {
				t.Fatal("doctor.lock belongs to", owner)
			}
		})
	}
}
