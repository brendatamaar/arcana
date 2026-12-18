//go:build linux && integration

package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/brendatamaar/arcana/internal/store"
)

// serverProcess is one data_dir and the `arcana serve` processes that use it, one after the other.
type serverProcess struct {
	*startup         // only its Docker helpers and, after open, its database
	data, file       string
	address, metrics string
	key              string
	cmd              *exec.Cmd
	log              func() string
	binary           string       // set by outageServer, like exited
	exited           <-chan error // the result of the process that outageServer started
}

// newServerProcess writes the configuration. extra is added to it and must not repeat a section.
func newServerProcess(t *testing.T, ctx context.Context, extra string) *serverProcess {
	t.Helper()
	dir := t.TempDir()
	p := &serverProcess{startup: &startup{t: t, ctx: ctx}, data: filepath.Join(dir, "data"), file: filepath.Join(dir, "config.yaml"), address: freeAddress(t), metrics: freeAddress(t)}
	p.configure(extra)
	return p
}

func (p *serverProcess) configure(extra string) {
	p.t.Helper()
	text := fmt.Sprintf("data_dir: %s\nserver:\n  listen: %s\n  metrics_listen: %s\n%s", p.data, p.address, p.metrics, extra)
	if err := os.WriteFile(p.file, []byte(text), 0o600); err != nil {
		p.t.Fatal(err)
	}
}

// launch starts the binary and does not wait for it.
func (p *serverProcess) launch(binary string) (exited <-chan error) {
	p.t.Helper()
	var mu sync.Mutex
	var log bytes.Buffer
	p.log = func() string {
		mu.Lock()
		defer mu.Unlock()
		return log.String()
	}
	cmd := exec.CommandContext(p.ctx, binary, "serve", "--config", p.file) // #nosec G204 -- a binary chosen by this test.
	cmd.Stderr = lockedWriter{&mu, &log}
	if err := cmd.Start(); err != nil {
		p.t.Fatal(err)
	}
	p.cmd = cmd
	done := make(chan error, 1)
	go func() { done <- cmd.Wait(); close(done) }()
	p.t.Cleanup(func() { _ = cmd.Process.Kill(); <-done })
	return done
}

// start waits for the API. The first start also opens the database, for its installation ID and rows.
func (p *serverProcess) start(binary string) (exited <-chan error) {
	p.t.Helper()
	exited = p.launch(binary)
	waitHealth(p.t, p.ctx, p.address, p.log)
	if p.key != "" {
		return exited
	}
	key, err := os.ReadFile(filepath.Join(p.data, "admin.key"))
	if err != nil {
		p.t.Fatal(err)
	}
	p.key = strings.TrimSpace(string(key))
	return exited
}

// open gives the test the database. Opening it applies the migrations of this version.
func (p *serverProcess) open() {
	p.t.Helper()
	database, err := store.Open(p.ctx, filepath.Join(p.data, "arcana.db"))
	if err != nil {
		p.t.Fatal(err)
	}
	p.database = database
	p.t.Cleanup(func() { _ = database.Close() })
}

// end sends the signal and waits for the process.
func (p *serverProcess) end(exited <-chan error, signal syscall.Signal) {
	p.t.Helper()
	if err := p.cmd.Process.Signal(signal); err != nil {
		p.t.Fatal(err)
	}
	select {
	case err := <-exited:
		if err != nil && signal != syscall.SIGKILL {
			p.t.Fatalf("the server did not stop cleanly: %v: %s", err, p.log())
		}
	case <-time.After(90 * time.Second):
		p.t.Fatal("the server does not stop")
	}
}

// removeInstallation deletes what is left of one installation in Docker.
func removeInstallation(t *testing.T, installation string) {
	ctx, done := context.WithTimeout(context.Background(), time.Minute)
	defer done()
	label := "label=arcana.instance=" + installation
	for _, kind := range [][2][]string{
		{{"ps", "-aq", "--filter", label}, {"rm", "-f"}},
		{{"network", "ls", "-q", "--filter", label}, {"network", "rm"}},
		{{"volume", "ls", "-q", "--filter", label}, {"volume", "rm"}},
	} {
		if found := strings.Fields(docker(t, ctx, kind[0]...)); len(found) > 0 {
			docker(t, ctx, append(kind[1], found...)...)
		}
	}
}

// request calls the API and returns the status and the body.
func (p *serverProcess) request(method, path string, body io.Reader) (int, string, error) {
	ctx, cancel := context.WithTimeout(p.ctx, 2*time.Minute)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, method, "http://"+p.address+"/v1"+path, body)
	if err != nil {
		return 0, "", err
	}
	request.Header.Set("Authorization", "Bearer "+p.key)
	request.Header.Set("Content-Type", "application/json")
	if strings.Contains(path, "/files") {
		request.Header.Set("Content-Type", "application/octet-stream")
	}
	if strings.Contains(path, "/files/archive") {
		request.Header.Set("Content-Type", "application/gzip")
	}
	response, err := http.DefaultClient.Do(request) // #nosec G704 -- loopback address of this test.
	if err != nil {
		return 0, "", err
	}
	defer func() { _ = response.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
	return response.StatusCode, string(data), err
}

// call fails the test unless the API answers with this status, and returns the body.
func (p *serverProcess) call(want int, method, path, body string) string {
	p.t.Helper()
	status, answer, err := p.request(method, path, strings.NewReader(body))
	if err != nil || status != want {
		p.t.Fatalf("%s %s: %d %s %v, want %d\n%s", method, path, status, answer, err, want, p.log())
	}
	return answer
}

// id creates something and returns its ID.
func (p *serverProcess) id(path, body string) string {
	p.t.Helper()
	var created struct{ ID string }
	if err := json.Unmarshal([]byte(p.call(http.StatusCreated, "POST", path, body)), &created); err != nil || created.ID == "" {
		p.t.Fatal(path, err)
	}
	return created.ID
}

func (p *serverProcess) sandboxState(id string) string {
	p.t.Helper()
	var sandbox struct{ State string }
	if err := json.Unmarshal([]byte(p.call(http.StatusOK, "GET", "/sandboxes/"+id, "")), &sandbox); err != nil {
		p.t.Fatal(err)
	}
	return sandbox.State
}

// exec runs a command in a sandbox and returns its output.
func (p *serverProcess) exec(id string, cmd ...string) (output string, code int) {
	p.t.Helper()
	body, err := json.Marshal(map[string]any{"cmd": cmd})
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

func filePath(id, path string) string {
	return "/sandboxes/" + id + "/files?path=" + url.QueryEscape(path)
}

// within waits for a condition and says how long it took.
func (p *serverProcess) within(limit time.Duration, what string, done func() bool) time.Duration {
	p.t.Helper()
	began := time.Now()
	for !done() {
		if time.Since(began) > limit {
			p.t.Fatalf("not within %s: %s\n%s", limit, what, p.log())
		}
		time.Sleep(200 * time.Millisecond)
	}
	return time.Since(began).Round(100 * time.Millisecond)
}
