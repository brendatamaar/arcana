//go:build linux && integration

package integration

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/brendatamaar/arcana/internal/filelock"
	"github.com/brendatamaar/arcana/internal/orchestrator"
	"github.com/brendatamaar/arcana/internal/store"
)

var allowlist = orchestrator.CreateRequest{Template: "base", NetworkMode: "allowlist", NetworkAllow: []string{"example.com"}}

func (s *startup) sweep(service *orchestrator.Service) {
	s.t.Helper()
	if err := service.Sweep(s.ctx); err != nil {
		s.t.Fatal(err)
	}
}

// leak creates one resource that nothing knows about, as an interrupted create would leave it.
func (s *startup) leak(id, kind string) {
	s.t.Helper()
	name := "sbx-" + id
	switch kind {
	case "volume":
		docker(s.t, s.ctx, append(append([]string{"volume", "create"}, s.labels(id)...), name+"-ws")...)
	case "network":
		docker(s.t, s.ctx, append(append([]string{"network", "create", "--internal"}, s.labels(id)...), name+"-net")...)
	case "proxy":
		docker(s.t, s.ctx, append(append([]string{"create", "--network=none", "--label=arcana.proxy=true", "--name=" + name + "-proxy"}, s.labels(id)...), "arcana-base:local", "true")...)
	case "container":
		docker(s.t, s.ctx, append(append([]string{"run", "-d", "--runtime=runsc", "--network=none", "--name=" + name}, s.labels(id)...), "arcana-base:local", "sleep", "infinity")...)
	}
}

func sameLetter(letter string) string { return "sbx_" + strings.Repeat(letter, 20) }

func writeMarker(ctx context.Context, service *orchestrator.Service, s *startup, id string) error {
	return service.WriteFile(ctx, s.principal, id, "/workspace/marker", io.NopCloser(strings.NewReader(id)))
}

func readMarker(ctx context.Context, service *orchestrator.Service, s *startup, id string) error {
	var content bytes.Buffer
	if err := service.ReadFile(ctx, s.principal, id, "/workspace/marker", &content, func(int64) {}); err != nil {
		return err
	}
	if content.String() != id {
		return fmt.Errorf("the marker of %s says %q", id, content.String())
	}
	return nil
}

// I1: every kind of leak goes, and everything in use stays and works.
func TestSweep_RemovesLeaksAndNothingInUse(t *testing.T) {
	s := newStartup(t)
	s.cfg.Templates[0].WarmPool = 1
	service, driver := s.serve("arcana:local")
	plain, err := service.Create(s.ctx, s.principal, orchestrator.CreateRequest{Template: "base"})
	if err != nil {
		t.Fatal(err)
	}
	connected := s.create(service, 1)[0]
	for _, id := range []string{plain.ID, connected.ID} {
		if err = writeMarker(s.ctx, service, s, id); err != nil {
			t.Fatal(err)
		}
	}
	proxy := s.proxyID(connected.ID)
	if err = service.FillPool(s.ctx); err != nil || service.PoolAvailable()["base"] != 1 {
		t.Fatal(err)
	}

	// A create in progress: everything exists, and Docker has not started the container yet.
	held, proceed := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(proceed) })
	defer release()
	var creating atomic.Pointer[string]
	var once sync.Once
	s.proxy.set(func(_ http.ResponseWriter, r *http.Request, path string) bool {
		if name := r.URL.Query().Get("name"); path == "/containers/create" && !strings.HasSuffix(name, "-proxy") {
			id := strings.TrimPrefix(name, "sbx-")
			creating.Store(&id)
		}
		if id := creating.Load(); id != nil && strings.HasSuffix(path, "/start") {
			once.Do(func() { close(held); <-proceed })
		}
		return false
	})
	created := make(chan error, 1)
	go func() {
		_, err := service.Create(s.ctx, s.principal, allowlist)
		created <- err
	}()
	select {
	case <-held:
	case err = <-created:
		t.Fatal("the create was not held", err)
	}

	leaks := map[string]string{"a": "volume", "b": "network", "c": "proxy", "d": "container"}
	for letter, kind := range leaks {
		s.leak(sameLetter(letter), kind)
	}
	for _, kind := range []string{"volume", "network", "proxy", "container"} {
		s.leak(sameLetter("e"), kind)
	}
	unclear := "sbx_not-an-id"
	docker(t, s.ctx, append(append([]string{"volume", "create"}, s.labels(unclear)...), "sbx-"+unclear+"-ws")...)

	s.sweep(service)
	for _, letter := range []string{"a", "b", "c", "d", "e"} {
		s.expect(sameLetter(letter))
	}
	s.expect(unclear, "-ws")
	s.expect(*creating.Load(), "", "-net", "-proxy", "-ws")
	release()
	if err = <-created; err != nil {
		t.Fatal("the sweep broke a create in progress:", err)
	}
	for _, id := range []string{plain.ID, connected.ID} {
		if err = readMarker(s.ctx, service, s, id); err != nil {
			t.Fatal("the sweep broke a running sandbox:", err)
		}
	}
	if s.proxyID(connected.ID) != proxy {
		t.Fatal("the proxy of a running sandbox was replaced")
	}
	if err = driver.DrainDecisions(s.ctx); err != nil {
		t.Fatal("the proxies do not answer:", err)
	}
	row, err := service.Create(s.ctx, s.principal, orchestrator.CreateRequest{Template: "base"})
	if err != nil || row.Source != "pool" {
		t.Fatal("the pool member is gone", row.Source, err)
	}
	if err = writeMarker(s.ctx, service, s, row.ID); err != nil {
		t.Fatal(err)
	}
}

// direct sends a request to the real Docker, for replies that arrive late or never.
func direct(r *http.Request, body []byte) (int, error) {
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", "/var/run/docker.sock")
	}}
	request, err := http.NewRequest(r.Method, "http://docker"+r.URL.RequestURI(), bytes.NewReader(body)) // #nosec G704 -- the local Docker socket.
	if err != nil {
		return 0, err
	}
	request.Header = r.Header.Clone()
	response, err := transport.RoundTrip(request)
	if err != nil {
		return 0, err
	}
	_, err = io.Copy(io.Discard, response.Body)
	return response.StatusCode, errors.Join(err, response.Body.Close())
}

// isSandboxCreate matches the request that creates the sandbox container, not its proxy.
func isSandboxCreate(r *http.Request, path string) (string, bool) {
	name := r.URL.Query().Get("name")
	return strings.TrimPrefix(name, "sbx-"), path == "/containers/create" && !strings.HasSuffix(name, "-proxy")
}

// I2: the client leaves or the deadline passes while Docker is working, the create cleans up, and only
// then Docker finishes. The container is back, and with it a new volume.
func TestSweep_ContainerThatAppearsAfterItsCreate(t *testing.T) {
	for _, end := range []struct {
		name, reason string
		clock        orchestrator.Clock
		leaves       bool
	}{
		{"client left", "create_failed", orchestrator.SystemClock{}, true},
		{"deadline", "create_timeout", shortClock{}, false},
	} {
		t.Run(end.name, func(t *testing.T) {
			s := newStartup(t)
			_, driver := s.serve("arcana:local")
			service := orchestrator.New(s.database, driver, s.cfg, end.clock)
			ctx, leave := context.WithCancel(s.ctx)
			defer leave()
			sandbox, finish := "", make(chan func() (int, error), 1)
			s.proxy.set(func(_ http.ResponseWriter, r *http.Request, path string) bool {
				id, ok := isSandboxCreate(r, path)
				if !ok {
					return false
				}
				sandbox = id
				body, _ := io.ReadAll(r.Body)
				finish <- func() (int, error) { return direct(r, body) }
				if end.leaves {
					leave()
				}
				<-r.Context().Done()
				return true
			})
			if _, err := service.Create(ctx, s.principal, orchestrator.CreateRequest{Template: "base"}); err == nil {
				t.Fatal("fixture: the create succeeded")
			}
			create := <-finish // the hook has written sandbox before it sent this
			s.state(sandbox, "failed", end.reason)
			for limit := time.Now().Add(45 * time.Second); len(s.resources(sandbox)) > 0; time.Sleep(200 * time.Millisecond) {
				if time.Now().After(limit) {
					t.Fatal("the create did not clean up")
				}
			}
			if status, err := create(); err != nil || status != http.StatusCreated {
				t.Fatal(status, err)
			}
			s.expect(sandbox, "", "-ws")
			s.sweep(service)
			s.expect(sandbox)
		})
	}
}

// I4: Docker creates the container, but its reply is lost.
func TestSweep_LostCreateReply(t *testing.T) {
	s := newStartup(t)
	service, _ := s.serve("arcana:local")
	sandbox := ""
	s.proxy.set(func(_ http.ResponseWriter, r *http.Request, path string) bool {
		id, ok := isSandboxCreate(r, path)
		if !ok {
			return false
		}
		sandbox = id
		body, _ := io.ReadAll(r.Body)
		if status, err := direct(r, body); err != nil || status != http.StatusCreated {
			t.Error(status, err)
		}
		panic(http.ErrAbortHandler)
	})
	if _, err := service.Create(s.ctx, s.principal, allowlist); err == nil {
		t.Fatal("fixture: the create succeeded")
	}
	if !slices.Contains(s.resources(sandbox), "") {
		t.Fatal("fixture: no container")
	}
	s.sweep(service)
	s.expect(sandbox)
}

// I3: Docker protects a volume in use, because the delete is never forced.
func TestSweep_VolumeInUseStays(t *testing.T) {
	for _, state := range []string{"created", "exited", "running"} {
		t.Run(state, func(t *testing.T) {
			s := newStartup(t)
			_, driver := s.serve("arcana:local")
			id := sameLetter("a")
			s.leak(id, "volume")
			run := map[string][]string{"created": {"create"}, "exited": {"run"}, "running": {"run", "-d"}}[state]
			user := strings.TrimSpace(docker(t, s.ctx, append(run, "--network=none", "--label=arcana.instance="+s.database.InstallID, "-v", "sbx-"+id+"-ws:/data", "arcana-base:local", "sleep", map[bool]string{true: "600", false: "0"}[state == "running"])...))
			allow := func(context.Context) error { return nil }
			if removed, err := driver.Reclaim(s.ctx, id, allow); err == nil || len(removed) != 0 {
				t.Fatal("removed a volume in use", removed)
			}
			s.expect(id, "-ws")
			if state == "running" {
				docker(t, s.ctx, "rm", "-f", user)
				if _, err := driver.Reclaim(s.ctx, id, allow); err != nil {
					t.Fatal(err)
				}
				s.expect(id)
			}
		})
	}
}

// I5 and T20 with a real server process: it is killed in the middle of a create, and Docker finishes that
// create only after the restart. While doctor is running, nothing is removed.
func TestSweep_RunningServerAfterAKill(t *testing.T) {
	s := newStartup(t)
	dir := t.TempDir()
	data := filepath.Join(dir, "data")
	binary := buildArcana(t, s.ctx, dir)
	file := filepath.Join(dir, "config.yaml")
	address := writeConfig(t, file, data)
	text, err := os.ReadFile(file) // #nosec G304 -- written by this test.
	if err == nil {
		err = os.WriteFile(file, append(text, "runtime:\n  docker:\n    host: "+s.proxy.host+"\n"...), 0o600) // #nosec G703 -- as above.
	}
	if err != nil {
		t.Fatal(err)
	}
	var logMu sync.Mutex
	var log bytes.Buffer
	logged := func() string {
		logMu.Lock()
		defer logMu.Unlock()
		return log.String()
	}
	serve := func() *exec.Cmd {
		cmd := exec.CommandContext(s.ctx, binary, "serve", "--config", file) // #nosec G204 -- binary built by this test.
		cmd.Stderr = lockedWriter{&logMu, &log}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		waitHealth(t, s.ctx, address, logged)
		return cmd
	}
	first := serve()
	database, err := store.Open(s.ctx, filepath.Join(data, "arcana.db"))
	if err != nil {
		t.Fatal(err)
	}
	s.database = database // its installation ID and rows from here on
	t.Cleanup(func() {
		for _, kind := range [][2][]string{{{"ps", "-aq"}, {"rm", "-f"}}, {{"volume", "ls", "-q"}, {"volume", "rm"}}} {
			cleanup, done := context.WithTimeout(context.Background(), time.Minute)
			if found := strings.Fields(docker(t, cleanup, append(kind[0], "--filter", "label=arcana.instance="+database.InstallID)...)); len(found) > 0 {
				docker(t, cleanup, append(kind[1], found...)...)
			}
			done()
		}
		_ = database.Close()
	})
	key, err := os.ReadFile(filepath.Join(data, "admin.key")) // #nosec G304 -- as above.
	if err != nil {
		t.Fatal(err)
	}
	sandbox, finish := "", make(chan func() (int, error), 1)
	s.proxy.set(func(_ http.ResponseWriter, r *http.Request, path string) bool {
		id, ok := isSandboxCreate(r, path)
		if !ok || sandbox != "" {
			return false
		}
		sandbox = id
		body, _ := io.ReadAll(r.Body)
		finish <- func() (int, error) { return direct(r, body) }
		<-r.Context().Done()
		return true
	})
	create := func() {
		request, _ := http.NewRequestWithContext(s.ctx, "POST", "http://"+address+"/v1/sandboxes", strings.NewReader(`{"template":"base"}`))
		request.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(key)))
		request.Header.Set("Content-Type", "application/json")
		if response, err := http.DefaultClient.Do(request); err == nil { // #nosec G704 -- loopback address of this test.
			_ = response.Body.Close()
		}
	}
	go create()
	var late func() (int, error)
	select {
	case late = <-finish:
	case <-time.After(30 * time.Second):
		t.Fatal("the create did not reach Docker")
	}
	if err = first.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = first.Wait()
	serve()
	s.state(sandbox, "failed", "lost")
	s.expect(sandbox)

	releaseDoctor, err := filelock.Doctor(s.ctx, data)
	if err != nil {
		t.Fatal(err)
	}
	defer releaseDoctor()
	if status, err := late(); err != nil || status != http.StatusCreated {
		t.Fatal(status, err)
	}
	s.expect(sandbox, "", "-ws")
	// A create that fails asks for a pass at once.
	s.proxy.set(func(w http.ResponseWriter, r *http.Request, path string) bool {
		_, ok := isSandboxCreate(r, path)
		if ok {
			http.Error(w, `{"message":"injected"}`, 500)
		}
		return ok
	})
	create()
	for end := time.Now().Add(20 * time.Second); !strings.Contains(logged(), "arcana doctor is running"); time.Sleep(100 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("no pass after a failed create", logged())
		}
	}
	s.expect(sandbox, "", "-ws")
	releaseDoctor()
	for end := time.Now().Add(80 * time.Second); len(s.resources(sandbox)) > 0; time.Sleep(time.Second) {
		if time.Now().After(end) {
			t.Fatalf("the running server did not remove %q", s.resources(sandbox))
		}
	}
}

// stressClock runs the sweep every second and lets some creates reach their deadline early.
type stressClock struct {
	orchestrator.SystemClock
	mu     sync.Mutex
	random *rand.Rand
}

func (c *stressClock) NewTimer(d time.Duration) orchestrator.Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case d == time.Minute:
		d = time.Second
	case d == 2*time.Minute && c.random.IntN(6) == 0, d == 30*time.Second && c.random.IntN(6) == 0:
		d = time.Duration(c.random.IntN(800)) * time.Millisecond
	}
	return c.SystemClock.NewTimer(d)
}

// The stress test: random creates, pool fills, handovers, destroys, clients that leave and creates that
// reach their deadline, with a sweep every second. Every sandbox has a marker file that must stay
// readable until the sandbox is destroyed on purpose.
func TestSweep_Stress(t *testing.T) {
	duration, seed := 45*time.Second, uint64(20261217)
	if value := os.Getenv("ARCANA_STRESS_DURATION"); value != "" {
		var err error
		if duration, err = time.ParseDuration(value); err != nil {
			t.Fatal(err)
		}
	}
	if value := os.Getenv("ARCANA_STRESS_SEED"); value != "" {
		var err error
		if seed, err = strconv.ParseUint(value, 10, 64); err != nil {
			t.Fatal(err)
		}
	}
	t.Logf("seed %d, duration %s", seed, duration)
	s := newStartup(t)
	var cancel context.CancelFunc
	s.ctx, cancel = context.WithTimeout(context.Background(), duration+4*time.Minute)
	t.Cleanup(cancel)
	s.cfg.Limits.MaxSandboxes, s.cfg.Limits.MaxSandboxesPerKey = 4, 4
	s.cfg.Templates[0].WarmPool = 1
	s.cfg.Server.DestroyOnShutdown = true
	_, driver := s.serve("arcana:local")
	service := orchestrator.New(s.database, driver, s.cfg, &stressClock{random: rand.New(rand.NewPCG(seed, 0))}) // #nosec G404 -- a test schedule.
	var logMu sync.Mutex
	var log bytes.Buffer
	logger := slog.New(slog.NewTextHandler(lockedWriter{&logMu, &log}, nil))
	service.WithLogger(logger)
	maintenance, stop := context.WithCancel(s.ctx)
	maintained := make(chan struct{})
	go func() { defer close(maintained); service.Maintain(maintenance, logger) }()

	var asked, left, made, pooled, timedOut, checks atomic.Int64
	end := time.Now().Add(duration)
	var workers sync.WaitGroup
	for worker := range uint64(3) {
		random := rand.New(rand.NewPCG(seed, worker+1)) // #nosec G404 -- a test schedule.
		workers.Go(func() {
			for time.Now().Before(end) && !t.Failed() {
				request := orchestrator.CreateRequest{Template: "base"}
				switch random.IntN(4) {
				case 0:
					request = allowlist
				case 1:
					request.Labels = map[string]string{"cold": "yes"}
				}
				ctx, leave := context.WithCancel(s.ctx)
				if random.IntN(3) == 0 {
					time.AfterFunc(time.Duration(random.IntN(1000))*time.Millisecond, leave)
				}
				asked.Add(1)
				row, err := service.Create(ctx, s.principal, request)
				clientLeft := ctx.Err() != nil
				leave()
				if err != nil {
					if errors.Is(err, orchestrator.ErrCreateTimeout) {
						timedOut.Add(1)
					} else if clientLeft {
						left.Add(1)
					}
					time.Sleep(time.Duration(random.IntN(300)) * time.Millisecond)
					continue
				}
				made.Add(1)
				if row.Source == "pool" {
					pooled.Add(1)
				}
				proxy := ""
				if row.NetworkMode == "allowlist" {
					proxy = s.proxyID(row.ID)
				}
				if err = writeMarker(s.ctx, service, s, row.ID); err != nil {
					t.Errorf("%s cannot be used after its create: %v", row.ID, err)
					return
				}
				for range 1 + random.IntN(4) {
					time.Sleep(time.Duration(random.IntN(500)) * time.Millisecond)
					if err = readMarker(s.ctx, service, s, row.ID); err != nil {
						t.Errorf("%s lost its marker before it was destroyed: %v", row.ID, err)
						return
					}
					checks.Add(1)
				}
				if proxy != "" && s.proxyID(row.ID) != proxy {
					t.Errorf("%s lost its proxy", row.ID)
				}
				if err = service.Destroy(s.ctx, s.principal, row.ID, "api"); err != nil {
					t.Logf("destroying %s: %v", row.ID, err)
				}
			}
		})
	}
	workers.Wait()
	t.Logf("seed %d: %d creates asked for, %d made (%d from the pool), %d clients left, %d reached the deadline; %d marker checks", seed, asked.Load(), made.Load(), pooled.Load(), left.Load(), timedOut.Load(), checks.Load())
	stop()
	<-maintained
	if err := service.Shutdown(s.ctx); err != nil {
		t.Error(err)
	}
	if err := service.Reap(s.ctx); err != nil {
		t.Error(err)
	}
	s.sweep(service)
	filter := "label=arcana.instance=" + s.database.InstallID
	for _, list := range [][]string{{"ps", "-a", "--format", "{{.Names}}"}, {"network", "ls", "--format", "{{.Name}}"}, {"volume", "ls", "--format", "{{.Name}}"}} {
		if found := strings.Fields(docker(t, s.ctx, append(list, "--filter", filter)...)); len(found) > 0 {
			t.Errorf("without an owner at the end: %q", found)
		}
	}
	logMu.Lock()
	for line := range strings.Lines(log.String()) {
		if strings.Contains(line, "got an owner") || strings.Contains(line, "still creating") {
			t.Error(line)
		}
	}
	logMu.Unlock()
	if !service.Healthy() {
		t.Error("unhealthy at the end")
	}
	if made.Load() == 0 || pooled.Load() == 0 || left.Load()+timedOut.Load() == 0 {
		t.Error("the schedule did not cover creates, handovers and cancelled creates")
	}
	if t.Failed() {
		return
	}
	// A claim that is left behind uses capacity, so all four places must be free.
	for range 4 {
		if _, err := service.Create(s.ctx, s.principal, orchestrator.CreateRequest{Template: "base"}); errors.Is(err, orchestrator.ErrQuota) {
			t.Fatal("a claim was left behind")
		} else if err != nil && !errors.Is(err, orchestrator.ErrCreateTimeout) {
			t.Fatal(err)
		}
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	to io.Writer
}

func (w lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.to.Write(p)
}
