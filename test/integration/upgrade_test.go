//go:build linux && integration && upgrade

package integration

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/brendatamaar/arcana/internal/store/db"
)

// TestUpgrade starts a released version, leaves it with sandboxes, and continues with this version on
// the same data_dir. Run it with `make test-upgrade` before every release.
func TestUpgrade(t *testing.T) {
	oldBinary, oldImage := os.Getenv("ARCANA_OLD_BINARY"), os.Getenv("ARCANA_OLD_PROXY_IMAGE")
	if oldBinary == "" || oldImage == "" {
		t.Fatal("ARCANA_OLD_BINARY and ARCANA_OLD_PROXY_IMAGE are required; use make test-upgrade")
	}
	dir := t.TempDir()
	build, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	newBinary := buildArcana(t, build, dir)
	for _, test := range []struct {
		name    string
		signal  syscall.Signal
		noImage bool
	}{
		{"stopped", syscall.SIGTERM, false},
		{"proxy image missing at first", syscall.SIGTERM, true},
		{"killed", syscall.SIGKILL, false},
	} {
		t.Run(test.name, func(t *testing.T) { upgrade(t, oldBinary, oldImage, newBinary, test.signal, test.noImage) })
	}
}

func upgrade(t *testing.T, oldBinary, oldImage, newBinary string, signal syscall.Signal, noImage bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	const rest = `  subnet_pool: 10.207.0.0/16
templates:
  - name: base
    image: arcana-python:local
    resources: {memory_mb: 256}
  - name: pooled
    image: arcana-python:local
    resources: {memory_mb: 256}
    warm_pool: 1
`
	p := newServerProcess(t, ctx, "network:\n  proxy_image: "+oldImage+"\n"+rest)
	exited := p.start(oldBinary)
	// The old database is opened only for its installation ID, without the migrations of this version.
	label := ""
	managed := func(args ...string) []string {
		return strings.Fields(docker(t, ctx, append(args, "--filter", label)...))
	}

	// What the old version leaves behind.
	plain := p.id("/sandboxes", `{"template":"base"}`)
	installation := strings.TrimSpace(docker(t, ctx, "inspect", "--format", `{{index .Config.Labels "arcana.instance"}}`, "sbx-"+plain))
	label = "label=arcana.instance=" + installation
	t.Cleanup(func() { removeInstallation(t, installation) })
	connected := p.id("/sandboxes", `{"template":"base","network":{"mode":"allowlist","allow":["example.com"]}}`)
	old := []string{plain, connected}
	const checksum = `cd /workspace && find . -type f | sort | xargs sha256sum`
	files := map[string]string{}
	for _, id := range old {
		p.call(http.StatusNoContent, "PUT", filePath(id, "/workspace/marker"), id)
		if out, code := p.exec(id, "sh", "-c", "mkdir -p /workspace/a/b && head -c 3000000 /dev/urandom > /workspace/a/b/data"); code != 0 {
			t.Fatal(out)
		}
		files[id], _ = p.exec(id, "sh", "-c", checksum)
		if strings.Count(files[id], "\n") != 2 {
			t.Fatal("fixture:", files[id])
		}
	}
	allowlist := func(when, id string) {
		t.Helper()
		if out, code := p.exec(id, "python", "-c", "import urllib.request; print(urllib.request.urlopen('https://example.com', timeout=20).status)"); code != 0 || !strings.Contains(out, "200") {
			t.Fatal(when, "the allowed host is not reachable:", out)
		}
		if out, code := p.exec(id, "python", "-c", "import urllib.request,urllib.error\ntry: urllib.request.urlopen('http://example.org',timeout=20); print('reached')\nexcept urllib.error.HTTPError as e: print('refused', e.code)"); code != 0 || !strings.Contains(out, "refused 403") {
			t.Fatal(when, "the blocked host is not refused:", out)
		}
		if out, code := p.exec(id, "python", "-c", "import socket\ns=socket.socket();s.settimeout(3)\ntry: s.connect(('1.1.1.1',443)); print('reached')\nexcept OSError: print('no route')"); code != 0 || !strings.Contains(out, "no route") {
			t.Fatal(when, "there is a way around the proxy:", out)
		}
	}
	allowlist("before the upgrade", connected)
	snapshot := p.id("/sandboxes/"+plain+"/snapshots", "")
	// Startup keeps a restored sandbox only if its restore is recorded as a success, also one restored by
	// the old version.
	restored := p.id("/sandboxes", `{"template":"base","from_snapshot":"`+snapshot+`"}`)
	if now, _ := p.exec(restored, "sh", "-c", checksum); now != files[plain] {
		t.Fatalf("the old version did not restore the snapshot: %s\n%s", files[plain], now)
	}
	p.call(http.StatusNoContent, "PUT", filePath(restored, "/workspace/marker"), restored)
	files[restored], _ = p.exec(restored, "sh", "-c", checksum)
	old = append(old, restored)
	// So many files that the first disk check of this version runs out of its 10 seconds.
	// 256 MB of memory are not enough for so many files in gVisor: the container is killed.
	many := p.id("/sandboxes", `{"template":"base","resources":{"memory_mb":1024}}`)
	p.call(http.StatusNoContent, "PUT", filePath(many, "/workspace/marker"), many)
	for part := range 10 { // each request must end within the 2 minutes of the client
		if out, code := p.long(many, 110, "python", "-c", manyFiles, strconv.Itoa(part*50)); code != 0 {
			t.Fatal(out)
		}
	}
	const listing = `cd /workspace && find . -type f | wc -l && find . -type f | sort | sha256sum`
	manyFilesBefore, _ := p.long(many, 300, "sh", "-c", listing)
	if !strings.HasPrefix(manyFilesBefore, "500001\n") {
		t.Fatal("fixture:", manyFilesBefore)
	}
	var member string
	p.within(time.Minute, "a pool member", func() bool {
		for _, id := range managed("ps", "-q", "--no-trunc", "--filter", "label=arcana.pool") {
			member = id
		}
		return member != ""
	})
	containers := map[string]string{}
	for _, id := range append(old, many) {
		containers[id] = p.containerID("sbx-" + id)
	}
	t.Logf("old version: 4 sandboxes, one restored and one with 500,000 files, snapshot %s, pool member %.12s", snapshot, member)
	p.end(exited, signal)
	t.Log("pool member still there after the old server ended:", slices.Contains(managed("ps", "-q", "--no-trunc"), member))

	same := func(when string) {
		t.Helper()
		for _, id := range append(old, many) {
			if state := docker(t, ctx, "inspect", "--format", "{{.Id}} {{.State.Running}}", "sbx-"+id); state != containers[id]+" true" {
				t.Fatalf("%s: OLD SANDBOX LOST: %s is %q", when, id, state)
			}
		}
	}
	same("after the old server ended")

	// This version.
	image := "arcana-upgrade-test:" + strings.ToLower(filepath.Base(t.TempDir()))
	tag := func() { docker(t, ctx, "tag", "arcana:local", image) }
	if !noImage {
		tag()
	}
	defer func() { _ = exec.Command("docker", "image", "rm", image).Run() }() // #nosec G204 -- only the tag of this test.
	p.configure("network:\n  proxy_image: " + image + "\n" + rest)
	if noImage {
		select {
		case err := <-p.launch(newBinary):
			if err == nil || !strings.Contains(p.log(), image) {
				t.Fatalf("want a refused start that names the image: %v\n%s", err, p.log())
			}
		case <-time.After(3 * time.Minute):
			t.Fatal("the server runs without its proxy image")
		}
		same("after the refused start")
		if status := docker(t, ctx, "inspect", "--format", "{{.State.Running}}", "sbx-"+connected+"-proxy"); status != "true" {
			t.Fatal("the refused start stopped the old proxy")
		}
		t.Log("refused without the image; both sandboxes and the old proxy still run")
		tag()
	}
	began := time.Now()
	exited = p.start(newBinary)
	t.Log("new version answers after", time.Since(began).Round(100*time.Millisecond))
	p.open()
	if p.database.InstallID != installation {
		t.Fatal("the installation ID changed")
	}
	if slices.Contains(managed("ps", "-aq", "--no-trunc"), member) {
		t.Fatal("the old pool member is still there")
	}

	// Three passes: each of these leftovers is there only until the next one.
	for i, letter := range []string{"a", "b", "c"} {
		p.leak(sameLetter(letter), "volume")
		took := p.within(80*time.Second, "a sweep pass", func() bool { return len(p.resources(sameLetter(letter))) == 0 })
		t.Logf("sweep pass %d after %s", i+1, took)
	}

	same("after three passes")
	for _, id := range old {
		if state := p.sandboxState(id); state != "running" {
			t.Fatal("OLD SANDBOX LOST:", id, state)
		}
		if marker := p.call(http.StatusOK, "GET", filePath(id, "/workspace/marker"), ""); marker != id {
			t.Fatalf("OLD FILE LOST: the marker of %s says %q", id, marker)
		}
		if now, _ := p.exec(id, "sh", "-c", checksum); now != files[id] {
			t.Fatalf("OLD FILE LOST: %s\n%s", files[id], now)
		}
	}
	allowlist("after the upgrade", connected)

	// The first check of the large workspace times out, the next one gets 30 seconds and succeeds.
	var slow []db.Exec
	took := p.within(4*time.Minute, "a timed-out and then a good disk check of "+many, func() bool {
		slow = slow[:0]
		for _, row := range p.execs(many) {
			if row.Kind == "watchdog" && row.StartedAt.After(began) && row.EndedAt.Valid {
				slow = append(slow, row)
			}
		}
		slices.SortFunc(slow, func(a, b db.Exec) int { return a.StartedAt.Compare(b.StartedAt) })
		return len(slow) >= 2 && slow[0].TimedOut.Int64 == 1 && slices.ContainsFunc(slow[1:], func(row db.Exec) bool { return row.ExitCode.Valid && row.ExitCode.Int64 == 0 })
	})
	for _, row := range slow {
		t.Logf("disk check of the large workspace: %s, exit code %v, timed out %d", row.EndedAt.Time.Sub(row.StartedAt).Round(time.Second), row.ExitCode, row.TimedOut.Int64)
	}
	t.Log("the large workspace was measured after", took)
	if state := p.sandboxState(many); state != "running" {
		t.Fatal("OLD SANDBOX LOST:", many, state, p.row(many).EndReason.String)
	}
	if marker := p.call(http.StatusOK, "GET", filePath(many, "/workspace/marker"), ""); marker != many {
		t.Fatalf("OLD FILE LOST: the marker of %s says %q", many, marker)
	}
	if now, _ := p.long(many, 300, "sh", "-c", listing); now != manyFilesBefore {
		t.Fatalf("OLD FILE LOST: %s\n%s", manyFilesBefore, now)
	}

	for _, id := range old {
		for _, path := range []string{filePath(id, "/workspace/marker"), "/sandboxes/" + id + "/files/archive?path=/workspace/new"} {
			body := p.call(http.StatusConflict, "PUT", path, "new")
			var refused struct{ Error struct{ Code string } }
			if err := json.Unmarshal([]byte(body), &refused); err != nil || refused.Error.Code != "sandbox_outdated" {
				t.Fatal(path, body)
			}
		}
		if now, _ := p.exec(id, "sh", "-c", checksum); now != files[id] {
			t.Fatalf("a refused upload changed a file: %s\n%s", files[id], now)
		}
	}

	fresh := p.id("/sandboxes", `{"template":"base","from_snapshot":"`+snapshot+`"}`)
	if now, _ := p.exec(fresh, "sh", "-c", checksum); now != files[plain] {
		t.Fatalf("the snapshot was not restored completely: %s\n%s", files[plain], now)
	}
	p.call(http.StatusNoContent, "PUT", filePath(fresh, "/workspace/marker"), "new")

	for _, id := range append(old, many, fresh) {
		p.call(http.StatusNoContent, "DELETE", "/sandboxes/"+id, "")
		p.expect(id)
	}
	p.end(exited, syscall.SIGTERM)
	// A stopped server leaves its sandboxes, also its own pool member. Nothing else may be left.
	owner := `{{index .Labels "arcana.sandbox_id"}}`
	inspect := `{{.Label "arcana.sandbox_id"}}`
	pool := managed("ps", "-a", "--filter", "label=arcana.pool", "--format", inspect)
	left := managed("ps", "-a", "--format", inspect)
	for _, kind := range []string{"network", "volume"} {
		for _, name := range managed(kind, "ls", "-q") {
			left = append(left, docker(t, ctx, kind, "inspect", "--format", owner, name))
		}
	}
	if len(pool) != 1 || slices.ContainsFunc(left, func(id string) bool { return id != pool[0] }) {
		t.Fatalf("left in Docker at the end: %q, pool member %q", left, pool)
	}
	t.Log("all checks passed; only the new pool member is left")
}

// manyFiles writes 50,000 empty files in 50 directories, from the one numbered in its argument.
const manyFiles = `import os, sys
first = int(sys.argv[1])
for d in range(first, first + 50):
    os.mkdir("/workspace/m%d" % d)
    for f in range(1000):
        open("/workspace/m%d/%d" % (d, f), "w").close()`

// long runs a command in a sandbox with its own timeout and returns its output.
func (p *serverProcess) long(id string, timeout int, cmd ...string) (output string, code int) {
	p.t.Helper()
	body, err := json.Marshal(map[string]any{"cmd": cmd, "timeout_seconds": timeout})
	if err != nil {
		p.t.Fatal(err)
	}
	var result struct {
		Stdout, Stderr string
		ExitCode       int `json:"exit_code"`
	}
	if err = json.Unmarshal([]byte(p.call(http.StatusOK, "POST", "/sandboxes/"+id+"/exec", string(body))), &result); err != nil {
		p.t.Fatal(err)
	}
	return result.Stdout + result.Stderr, result.ExitCode
}
