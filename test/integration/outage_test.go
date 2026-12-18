//go:build linux && integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/brendatamaar/arcana/internal/store/db"
)

// Issue #9 (INV-3) with a real server and real sandboxes. First one sandbox cannot be deleted, then Docker
// does not answer at all while sandboxes expire, then it comes back. The daemon itself is never paused.
func TestServer_DockerStopsAnswering(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
	defer cancel()
	p, docker := outageServer(t, ctx, 15)

	var expiry []time.Time
	create := func(ttl time.Duration) string {
		t.Helper()
		id := p.id("/sandboxes", fmt.Sprintf(`{"template":"base","ttl_seconds":%d}`, int(ttl.Seconds())))
		expiry = append(expiry, p.row(id).ExpiresAt)
		return id
	}
	running := []string{p.id("/sandboxes", `{"template":"base"}`), p.id("/sandboxes", `{"template":"base","network":{"mode":"allowlist","allow":["example.com"]}}`)}
	for _, id := range running {
		p.call(http.StatusNoContent, "PUT", filePath(id, "/workspace/marker"), id)
	}
	// recorded waits until an expired sandbox has its record. INV-3 allows 5 seconds.
	recorded := func(id string, expires time.Time) {
		t.Helper()
		p.within(time.Until(expires)+5*time.Second, "the record of the expired "+id, func() bool { return p.row(id).State != "running" })
		if took := time.Since(expires); took > 5*time.Second {
			t.Fatal("recorded only after", took)
		}
	}
	// gone waits until Docker has nothing of an expired sandbox. INV-3 allows 60 seconds.
	gone := func(id string, from time.Time) {
		t.Helper()
		p.within(time.Until(from)+60*time.Second, "the end of "+id, func() bool { return p.row(id).State == "expired" })
		p.expect(id)
	}

	// Phase 1: only the delete of one container hangs.
	stuck, other := create(20*time.Second), create(20*time.Second)
	var hung atomic.Int32
	deletes := []string{"/containers/sbx-" + stuck, "/containers/" + p.containerID("sbx-"+stuck)}
	docker.set(func(_ http.ResponseWriter, r *http.Request, path string) bool {
		if r.Method != "DELETE" || !slices.Contains(deletes, path) {
			return false
		}
		hung.Add(1)
		<-r.Context().Done()
		return true
	})
	recorded(stuck, expiry[0])
	recorded(other, expiry[1])
	gone(other, expiry[1])
	p.within(30*time.Second, "arcana_healthy 0", func() bool { return p.healthy() == "0" })
	if hung.Load() == 0 || !slices.Contains(p.resources(stuck), "") {
		t.Fatal("fixture: the delete did not hang")
	}
	t.Log("phase 1: the other sandbox is gone while one delete hangs")

	// Phase 2: nothing answers any more. Two sandboxes expire in the middle of it.
	docker.set(func(http.ResponseWriter, *http.Request, string) bool { return false })
	gone(stuck, time.Now())
	p.within(90*time.Second, "arcana_healthy 1", func() bool { return p.healthy() == "1" })
	expired := []string{create(20 * time.Second), create(20 * time.Second)}
	back := make(chan struct{})
	docker.set(func(_ http.ResponseWriter, r *http.Request, _ string) bool {
		select {
		case <-back:
			return false
		case <-r.Context().Done():
			return true
		}
	})
	outage := time.Now()
	answers := func() {
		t.Helper()
		client := http.Client{Timeout: 2 * time.Second}
		response, err := client.Get("http://" + p.address + "/v1/health") // #nosec G107 -- loopback address of this test.
		if err != nil || response.StatusCode != http.StatusOK {
			t.Fatal("/v1/health during the outage:", err)
		}
		_ = response.Body.Close()
		began := time.Now()
		if list := p.call(http.StatusOK, "GET", "/sandboxes", ""); !strings.Contains(list, running[0]) {
			t.Fatal("the API lost a sandbox:", list)
		}
		if took := time.Since(began); took > 2*time.Second {
			t.Fatal("the API needed", took)
		}
	}
	answers()
	for i, id := range expired {
		recorded(id, expiry[2+i])
	}
	p.within(45*time.Second, "arcana_healthy 0", func() bool { answers(); return p.healthy() == "0" })
	for time.Since(outage) < 75*time.Second { // long enough for a sweep pass too
		answers()
		time.Sleep(time.Second)
	}
	if p.healthy() != "0" {
		t.Fatal("healthy although Docker does not answer")
	}
	t.Log("phase 2: no answer from Docker for", time.Since(outage).Round(time.Second))

	// Phase 3: Docker is back, and the server was never restarted.
	close(back)
	returned := time.Now()
	for _, id := range expired {
		gone(id, returned)
	}
	took := p.within(90*time.Second, "arcana_healthy 1", func() bool { return p.healthy() == "1" })
	t.Log("phase 3: healthy again after", took)
	for _, id := range running {
		if state := p.sandboxState(id); state != "running" {
			t.Fatal("a running sandbox was lost:", id, state)
		}
		if marker := p.call(http.StatusOK, "GET", filePath(id, "/workspace/marker"), ""); marker != id {
			t.Fatalf("the marker of %s says %q", id, marker)
		}
	}
	p.expect(running[0], "", "-ws")
	p.expect(running[1], "", "-net", "-proxy", "-ws")
}

// outageServer starts a server that reaches Docker through a proxy and checks workspaces this often.
func outageServer(t *testing.T, ctx context.Context, checkSeconds int) (*serverProcess, *dockerProxy) {
	t.Helper()
	docker := newDockerProxy(t)
	p := newServerProcess(t, ctx, fmt.Sprintf("network:\n  proxy_image: arcana:local\n  subnet_pool: 10.206.0.0/16\nruntime:\n  docker:\n    host: %s\nlimits:\n  defaults:\n    memory_mb: 128\nworkspace:\n  check_interval_seconds: %d\n", docker.host, checkSeconds))
	p.binary = buildArcana(t, ctx, filepath.Dir(p.file))
	p.exited = p.start(p.binary)
	p.open()
	t.Cleanup(func() { removeInstallation(t, p.database.InstallID) })
	return p, docker
}

func (p *serverProcess) row(id string) db.Sandbox {
	p.t.Helper()
	row, err := p.database.Queries.GetSandbox(p.ctx, id)
	if err != nil {
		p.t.Fatal(err)
	}
	return row
}

var healthyMetric = regexp.MustCompile(`(?m)^arcana_healthy ([01])$`)

// healthy returns the value of the metric arcana_healthy.
func (p *serverProcess) healthy() string {
	p.t.Helper()
	client := http.Client{Timeout: 5 * time.Second}
	response, err := client.Get("http://" + p.metrics + "/metrics")
	if err != nil {
		p.t.Fatal("the metrics do not answer: ", err)
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(response.Body)
	found := healthyMetric.FindSubmatch(data)
	if err != nil || found == nil {
		p.t.Fatal("no arcana_healthy", err)
	}
	return string(found[1])
}

// marked creates idle sandboxes with a marker file.
func (p *serverProcess) marked(count int) []string {
	p.t.Helper()
	var result []string
	for range count {
		id := p.id("/sandboxes", `{"template":"base"}`)
		p.call(http.StatusNoContent, "PUT", filePath(id, "/workspace/marker"), id)
		result = append(result, id)
	}
	return result
}

// kept fails the test unless the sandbox runs and its marker can be read.
func (p *serverProcess) kept(id string) {
	p.t.Helper()
	if row := p.row(id); row.State != "running" {
		p.t.Fatalf("sandbox %s was lost: %s %s\n%s", id, row.State, row.EndReason.String, p.log())
	}
	if marker := p.call(http.StatusOK, "GET", filePath(id, "/workspace/marker"), ""); marker != id {
		p.t.Fatalf("the marker of %s says %q", id, marker)
	}
}

func (p *serverProcess) execs(id string) []db.Exec {
	p.t.Helper()
	rows, err := p.database.Queries.ListExecs(p.ctx, db.ListExecsParams{SandboxID: id, PageLimit: 1000})
	if err != nil {
		p.t.Fatal(err)
	}
	return rows
}

// checked waits until every sandbox has had a disk check that started after this call and succeeded. A
// sandbox that ended needs none; kept reports it.
func (p *serverProcess) checked(sandboxes []string) {
	p.t.Helper()
	from := time.Now()
	for _, id := range sandboxes {
		p.within(90*time.Second, "a good disk check of "+id, func() bool {
			return p.row(id).State != "running" || slices.ContainsFunc(p.execs(id), func(row db.Exec) bool {
				return row.Kind == "watchdog" && row.StartedAt.After(from) && row.ExitCode.Valid && row.ExitCode.Int64 == 0
			})
		})
	}
}

// failedChecks counts the disk checks without a result.
func (p *serverProcess) failedChecks(sandboxes []string) (count int) {
	p.t.Helper()
	for _, id := range sandboxes {
		for _, row := range p.execs(id) {
			if row.Kind == "watchdog" && row.EndedAt.Valid && !row.ExitCode.Valid {
				count++
			}
		}
	}
	return count
}

// during calls begin in the first request that matches, which waits for it.
func (p *dockerProxy) during(match func(r *http.Request, path string) bool, begin func()) <-chan struct{} {
	began := make(chan struct{})
	var once sync.Once
	p.set(func(_ http.ResponseWriter, r *http.Request, path string) bool {
		if match(r, path) {
			once.Do(func() { close(began); begin() })
		}
		return false
	})
	return began
}

// A disk check fails, but Docker answers again before Arcana reacts.
func TestOutage_ShortDuringDiskCheck(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	p, docker := outageServer(t, ctx, 2)
	for name, match := range map[string]func(r *http.Request, path string) bool{
		"before the check starts": func(_ *http.Request, path string) bool { return strings.HasPrefix(path, "/containers/sbx-") },
		"while the check runs": func(r *http.Request, path string) bool {
			return r.Method == "POST" && strings.HasPrefix(path, "/exec/") && strings.HasSuffix(path, "/start")
		},
	} {
		id := p.marked(1)[0]
		p.checked([]string{id})
		began := docker.during(match, func() {
			docker.refuse(true)
			time.AfterFunc(500*time.Millisecond, docker.accept)
		})
		select {
		case <-began:
		case <-time.After(30 * time.Second):
			t.Fatal("fixture: no disk check")
		}
		time.Sleep(time.Second)
		p.checked([]string{id})
		row := p.row(id)
		t.Logf("%s: %s %s", name, row.State, row.EndReason.String)
		if row.State != "running" {
			t.Errorf("%s: the sandbox was lost", name)
			continue
		}
		p.kept(id)
	}
}

// Requests that arrive while Docker refuses connections never start anything.
func TestOutage_RequestsThatNeverStart(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Minute)
	defer cancel()
	p, docker := outageServer(t, ctx, 3600) // no disk check interferes
	for _, request := range []struct{ name, method, path, body string }{
		{"command", "POST", "/exec", `{"cmd":["touch","/workspace/started"]}`},
		{"read", "GET", "/files?path=/workspace/marker", ""},
		{"upload", "PUT", "/files?path=/workspace/marker", "new content"},
		{"archive upload", "PUT", "/files/archive?path=/workspace", "any"},
		{"archive download", "GET", "/files/archive?path=/workspace", ""},
		{"snapshot", "POST", "/snapshots", ""},
	} {
		id := p.marked(1)[0]
		docker.refuse(true)
		status, body, err := p.request(request.method, "/sandboxes/"+id+request.path, strings.NewReader(request.body))
		docker.accept()
		row := p.row(id)
		t.Logf("%s: %d %s, sandbox %s %s", request.name, status, strings.TrimSpace(body), row.State, row.EndReason.String)
		if err != nil || status != http.StatusServiceUnavailable || !strings.Contains(body, "runtime_unavailable") {
			t.Errorf("%s: %d %s %v", request.name, status, body, err)
		}
		if row.State != "running" {
			t.Errorf("%s: the sandbox was lost", request.name)
			continue
		}
		for _, exec := range p.execs(id) {
			if !exec.EndedAt.Valid {
				t.Errorf("%s: an open record: %+v", request.name, exec)
			}
		}
		p.kept(id)
		if output, _ := p.exec(id, "ls", "/workspace"); output != "marker\n" {
			t.Errorf("%s: the workspace has %q", request.name, output)
		}
		p.call(http.StatusNoContent, "DELETE", "/sandboxes/"+id, "")
	}
}

// A server that is killed during a disk check must not end the sandbox at its next start.
func TestOutage_KilledDuringDiskCheck(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	p, docker := outageServer(t, ctx, 2)
	idle := p.marked(1)[0]
	p.checked([]string{idle})
	checking := docker.during(func(r *http.Request, path string) bool {
		return r.Method == "POST" && strings.HasPrefix(path, "/exec/") && strings.HasSuffix(path, "/start")
	}, func() { time.Sleep(5 * time.Second) }) // longer than the server lives
	<-checking
	p.end(p.exited, syscall.SIGKILL)
	open := func(id, kind string) bool {
		return slices.ContainsFunc(p.execs(id), func(row db.Exec) bool { return row.Kind == kind && !row.EndedAt.Valid })
	}
	if !open(idle, "watchdog") {
		t.Fatal("fixture: no open disk check")
	}
	docker.set(func(http.ResponseWriter, *http.Request, string) bool { return false })
	p.exited = p.start(p.binary)
	p.kept(idle)
	if open(idle, "watchdog") {
		t.Fatal("the disk check is still open")
	}

	// The same with a command of the user: the sandbox ends.
	go func() {
		_, _, _ = p.request("POST", "/sandboxes/"+idle+"/exec", strings.NewReader(`{"cmd":["sleep","60"]}`))
	}()
	p.within(20*time.Second, "the command", func() bool { return open(idle, "user") })
	p.end(p.exited, syscall.SIGKILL)
	p.exited = p.start(p.binary)
	if row := p.row(idle); row.State == "running" || row.EndReason.String != "lost" {
		t.Fatal("kept with interrupted work:", row.State, row.EndReason.String)
	}
}

// silence makes Docker accept requests and not answer them until the returned function is called.
func (p *dockerProxy) silence() (end func()) {
	back := make(chan struct{})
	p.set(func(_ http.ResponseWriter, r *http.Request, _ string) bool {
		select {
		case <-back:
			return false
		case <-r.Context().Done():
			return true
		}
	})
	return func() { close(back); p.set(func(http.ResponseWriter, *http.Request, string) bool { return false }) }
}

func TestOutage_IdleSandboxes(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	p, docker := outageServer(t, ctx, 3)
	for _, outage := range []time.Duration{5 * time.Second, 15 * time.Second, 45 * time.Second} {
		for _, kind := range []string{"refused", "silent"} {
			sandboxes := p.marked(3)
			p.checked(sandboxes)
			end := docker.accept
			if kind == "refused" {
				docker.refuse(true)
			} else {
				end = docker.silence()
			}
			time.Sleep(outage)
			end()
			p.checked(sandboxes)
			lost := 0
			for _, id := range sandboxes {
				if row := p.row(id); row.State != "running" {
					lost++
					t.Logf("%s %s: lost with %s", kind, outage, row.EndReason.String)
					continue
				}
				p.kept(id)
				p.call(http.StatusNoContent, "DELETE", "/sandboxes/"+id, "")
			}
			failed := p.failedChecks(sandboxes)
			t.Logf("%s %s: %d of 3 lost, %d checks without a result", kind, outage, lost, failed)
			if failed == 0 && (kind == "refused" || outage > 30*time.Second) { // a short silence only delays a check
				t.Error("fixture: the outage hit no check")
			}
			if lost > 0 {
				t.Errorf("%s %s: sandboxes were lost", kind, outage)
			}
		}
	}
}

// A command that runs when Docker disappears has an unknown result.
func TestOutage_RunningCommandEndsTheSandbox(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	p, docker := outageServer(t, ctx, 3600)
	id := p.marked(1)[0]
	type answer struct {
		status int
		body   string
	}
	result := make(chan answer, 1)
	started := docker.during(func(_ *http.Request, path string) bool { return strings.HasSuffix(path, "/start") }, func() {})
	go func() {
		status, body, _ := p.request("POST", "/sandboxes/"+id+"/exec", strings.NewReader(`{"cmd":["sleep","20"]}`))
		result <- answer{status, body}
	}()
	<-started
	time.Sleep(2 * time.Second)
	docker.refuse(true)
	time.Sleep(500 * time.Millisecond)
	docker.accept()
	if got := <-result; got.status != http.StatusServiceUnavailable {
		t.Fatal("an uncertain command:", got)
	}
	p.within(60*time.Second, "the end", func() bool { return p.row(id).State == "destroyed" })
	if reason := p.row(id).EndReason.String; reason != "exec_uncertain" {
		t.Fatal(reason)
	}
	for _, row := range p.execs(id) {
		if row.Kind == "user" && (row.ExitCode.Valid || !row.EndedAt.Valid) {
			t.Fatalf("%+v", row)
		}
	}
}

// Docker fails at random moments, in random ways, for random times.
func TestOutage_Random(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	p, docker := outageServer(t, ctx, 1)
	sandboxes := p.marked(3)
	seed := uint64(time.Now().UnixNano()) // #nosec G115 -- any value will do.
	if value := os.Getenv("ARCANA_OUTAGE_SEED"); value != "" {
		seed, _ = strconv.ParseUint(value, 10, 64)
	}
	random := rand.New(rand.NewPCG(seed, 0)) // #nosec G404 -- a repeatable test.
	t.Log("ARCANA_OUTAGE_SEED:", seed)
	kinds := make(map[string]int)
	for range 30 {
		// Three failures in a row would end a sandbox, so each outage follows a good check.
		p.checked(sandboxes)
		time.Sleep(time.Duration(random.IntN(2500)) * time.Millisecond)
		kind := []string{"refused", "refused and cut", "silent"}[random.IntN(3)]
		kinds[kind]++
		end := docker.accept
		switch kind {
		case "refused":
			docker.refuse(false)
		case "refused and cut":
			docker.refuse(true)
		case "silent":
			end = docker.silence()
		}
		time.Sleep(time.Duration(50+random.IntN(4000)) * time.Millisecond)
		end()
		for _, id := range sandboxes {
			p.kept(id)
		}
	}
	p.checked(sandboxes)
	for _, id := range sandboxes {
		p.kept(id)
	}
	t.Logf("30 outages %v, %d checks without a result, no sandbox lost", kinds, p.failedChecks(sandboxes))
	if p.failedChecks(sandboxes) == 0 {
		t.Fatal("fixture: no outage hit a check")
	}
}

// Code in a sandbox that breaks every disk check does not escape the limit: the sandbox ends after three
// failures, or after its check at the last time limit timed out.
func TestDiskCheck_BrokenByUserCode(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Minute)
	defer cancel()
	p, _ := outageServer(t, ctx, 2)
	// The files make du slow enough to be caught. read drops the zero bytes between the arguments. The
	// pattern does not match itself, so the hunter and its own helper live on.
	hunt := func(pattern, signal string) string {
		return `cd /workspace; i=0; while [ $i -lt 3000 ]; do : >f$i; i=$((i+1)); done
while :; do for p in /proc/[0-9]*; do c=; read -r c <$p/cmdline; case "$c" in ` + pattern + `) kill -` + signal + ` ${p#/proc/};; esac; done; done 2>/dev/null`
	}
	for _, test := range []struct {
		name, shell string
		records     int
		least       time.Duration
	}{
		{"a directory that du cannot read", "mkdir /workspace/hidden && chmod 000 /workspace/hidden", 15, 0}, // 5 scans per check
		{"du is killed", hunt(`d[u]-sb/workspace*`, "9"), 3, 0},
		{"the helper is killed", hunt(`/opt/arcana/sbx-exec*d[u]-sb/workspace*`, "9"), 3, 0},
		{"du is stopped", hunt(`d[u]-sb/workspace*`, "STOP"), 3, 100 * time.Second}, // checks of 10, 30 and 60 seconds time out
	} {
		id := p.marked(1)[0]
		p.checked([]string{id})
		body, err := json.Marshal(map[string]any{"shell": test.shell, "timeout_seconds": 300})
		if err != nil {
			t.Fatal(err)
		}
		go func() { _, _, _ = p.request("POST", "/sandboxes/"+id+"/exec", bytes.NewReader(body)) }()
		took := p.within(200*time.Second, "the end: "+test.name, func() bool { return p.row(id).State == "destroyed" })
		failed := 0
		for _, row := range p.execs(id) {
			if row.Kind == "watchdog" && (!row.ExitCode.Valid || row.ExitCode.Int64 != 0) {
				failed++
			}
		}
		t.Logf("%s: %s after %s, %d failed records", test.name, p.row(id).EndReason.String, took, failed)
		if reason := p.row(id).EndReason.String; reason != "disk_check_failed" || failed != test.records || took < test.least {
			t.Errorf("%s: %s after %d failed checks", test.name, reason, failed)
		}
	}
}
