//go:build linux && integration

package integration

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/brendatamaar/arcana/internal/api"
	"github.com/brendatamaar/arcana/internal/audit"
	"github.com/brendatamaar/arcana/internal/auth"
	"github.com/brendatamaar/arcana/internal/config"
	"github.com/brendatamaar/arcana/internal/helper"
	"github.com/brendatamaar/arcana/internal/orchestrator"
	dockerruntime "github.com/brendatamaar/arcana/internal/runtime/docker"
	"github.com/brendatamaar/arcana/internal/store"
)

// uploadServer is an API server with one sandbox on Docker and runsc.
type uploadServer struct {
	t        *testing.T
	ctx      context.Context
	database *store.Store
	service  *orchestrator.Service
	driver   *dockerruntime.Driver
	owner    auth.Principal
	secret   string
	server   *httptest.Server
	sandbox  string
	instance string
	audit    *audit.Writer
}

const uploadLimit = 1_000_000

func newUploadServer(t *testing.T, helperPath string) *uploadServer {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	t.Cleanup(cancel)
	dataDir := t.TempDir()
	database, err := store.Open(ctx, filepath.Join(dataDir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if helperPath == "" {
		if helperPath, err = helper.Install(ctx, dataDir); err != nil {
			t.Fatal(err)
		}
	}
	driver, err := dockerruntime.New(dockerruntime.Config{OCIRuntime: "runsc", InstallID: database.InstallID, HelperPath: helperPath})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = driver.Close() })
	keys := auth.New(database, auth.SystemClock{})
	owner, secret, err := keys.Create(ctx, "owner", false)
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	cfg.Limits.Defaults.MemoryMB, cfg.Limits.Defaults.DiskMB, cfg.Limits.Defaults.CPUs = 128, 64, .5
	cfg.Limits.Files.MaxFileBytes, cfg.Limits.Files.MaxArchiveBytes = uploadLimit, uploadLimit
	recorder, err := audit.New(audit.SQLBackend{Store: database}, audit.SystemClock{}, 30, 256, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = recorder.Close(context.Background()) })
	service := orchestrator.New(database, driver, cfg, orchestrator.SystemClock{}, recorder)
	row, err := service.Create(ctx, auth.Principal{ID: owner.ID}, orchestrator.CreateRequest{Template: "base"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, done := context.WithTimeout(context.Background(), 30*time.Second)
		defer done()
		if err := driver.Destroy(cleanup, row.ContainerID.String); err != nil {
			t.Error(err)
		}
	})
	server := httptest.NewServer(api.New(keys, slog.New(slog.DiscardHandler), cfg.Limits.Files, service, api.Options{CreatePerMinute: 100, MaxFork: 2, Version: "test"}))
	t.Cleanup(server.Close)
	return &uploadServer{t: t, ctx: ctx, database: database, service: service, driver: driver, owner: auth.Principal{ID: owner.ID}, secret: secret, server: server, sandbox: row.ID, instance: row.ContainerID.String, audit: recorder}
}

func (u *uploadServer) shell(command string) string {
	u.t.Helper()
	result, err := u.service.Exec(u.ctx, u.owner, u.sandbox, orchestrator.ExecRequest{Shell: &command})
	if err != nil {
		u.t.Fatal(err)
	}
	return strings.TrimSpace(result.Stdout)
}

// settle waits until no helper command is running any more.
func (u *uploadServer) settle() {
	u.t.Helper()
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		var open int
		if err := u.database.SQL.QueryRowContext(u.ctx, "SELECT COUNT(*) FROM execs WHERE ended_at IS NULL").Scan(&open); err != nil {
			u.t.Fatal(err)
		}
		if open == 0 {
			return
		}
	}
	u.t.Fatal("a helper command is still running")
}

// saved counts the audit events of successful uploads, after waiting for as many as are expected.
func (u *uploadServer) saved(expected int) int {
	u.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		count := 0
		for _, action := range []string{"file.written", "archive.uploaded"} {
			page, err := u.audit.List(u.ctx, audit.Filter{Action: action, SandboxID: u.sandbox, Limit: 100})
			if err != nil {
				u.t.Fatal(err)
			}
			count += len(page.Items)
		}
		if count >= expected || time.Now().After(deadline) {
			return count
		}
	}
}

// put sends a whole upload and returns the status code and the error code.
func (u *uploadServer) put(path, media string, body []byte) (int, string) {
	u.t.Helper()
	request, err := http.NewRequestWithContext(u.ctx, http.MethodPut, u.server.URL+"/v1/sandboxes/"+u.sandbox+path, bytes.NewReader(body))
	if err != nil {
		u.t.Fatal(err)
	}
	request.Header.Set("Content-Type", media)
	request.Header.Set("Authorization", "Bearer "+u.secret)
	response, err := u.server.Client().Do(request)
	if err != nil {
		u.t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	var envelope struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	_ = json.NewDecoder(response.Body).Decode(&envelope)
	return response.StatusCode, envelope.Error.Code
}

// cut sends the first part of an upload and then goes away. With listen set it only stops sending,
// and the status line of the answer is returned.
func (u *uploadServer) cut(path, media string, part []byte, chunked, listen bool) string {
	u.t.Helper()
	connection, err := net.Dial("tcp", u.server.Listener.Addr().String())
	if err != nil {
		u.t.Fatal(err)
	}
	defer func() { _ = connection.Close() }()
	head := "PUT /v1/sandboxes/" + u.sandbox + path + " HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer " + u.secret + "\r\nContent-Type: " + media + "\r\n"
	if chunked {
		_, err = fmt.Fprintf(connection, "%sTransfer-Encoding: chunked\r\n\r\n%x\r\n%s\r\n", head, len(part), part)
	} else {
		_, err = fmt.Fprintf(connection, "%sContent-Length: %d\r\n\r\n%s", head, len(part)+1000, part)
	}
	if err != nil {
		u.t.Fatal(err)
	}
	time.Sleep(700 * time.Millisecond) // the helper is running and has received this part
	if !listen {
		return ""
	}
	_ = connection.(*net.TCPConn).CloseWrite()
	_ = connection.SetReadDeadline(time.Now().Add(30 * time.Second))
	answer, _ := io.ReadAll(connection)
	status, _, _ := strings.Cut(string(answer), "\r\n")
	return status
}

func tarball(t *testing.T) []byte {
	t.Helper()
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	tw := tar.NewWriter(gz)
	for _, name := range []string{"a", "b"} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o644, Size: 4}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write([]byte("data"))
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return out.Bytes()
}

const (
	uploadFile    = "/files?path=/workspace/u/target"
	uploadArchive = "/files/archive?path=/workspace/a"
)

// An upload whose client disappears halfway keeps the old file, leaves no temporary file and is never
// recorded as a success.
func TestUpload_InterruptedOverHTTPKeepsTheOldFile(t *testing.T) {
	u := newUploadServer(t, "")
	half := bytes.Repeat([]byte("partial\n"), 75_000)
	archive := tarball(t)
	for _, listen := range []bool{false, true} {
		for _, chunked := range []bool{false, true} {
			name := fmt.Sprintf("chunked=%t listen=%t", chunked, listen)
			t.Run("file "+name, func(t *testing.T) {
				u.t = t
				if status, _ := u.put(uploadFile, "application/octet-stream", []byte("old")); status != http.StatusNoContent {
					t.Fatal("initial upload", status)
				}
				status := u.cut(uploadFile, "application/octet-stream", half, chunked, listen)
				u.settle()
				if size, names := u.shell("stat -c %s /workspace/u/target"), u.shell("ls -A /workspace/u"); size != "3" || names != "target" {
					t.Errorf("the old file has 3 bytes, now %s; directory holds %q", size, names)
				}
				if listen && !strings.HasPrefix(status, "HTTP/1.1 4") {
					t.Errorf("answer %q", status)
				}
			})
			// The archive itself is whole, so tar succeeds; only the request is cut short.
			t.Run("archive "+name, func(t *testing.T) {
				u.t = t
				status := u.cut(uploadArchive, "application/gzip", archive, chunked, listen)
				u.settle()
				if listen && !strings.HasPrefix(status, "HTTP/1.1 4") {
					t.Errorf("answer %q", status)
				}
			})
		}
	}
	u.t = t
	// Events are written in order, so once this last one is there, all earlier ones are too.
	if status, _ := u.put(uploadFile, "application/octet-stream", []byte("last")); status != http.StatusNoContent {
		t.Fatal("last upload", status)
	}
	if saved := u.saved(5); saved != 5 {
		t.Errorf("%d success events, want 5: none of them for an interrupted upload", saved)
	}
}

func TestUpload_CompleteUploadsUpToTheLimit(t *testing.T) {
	u := newUploadServer(t, "")
	for _, tc := range []struct{ size, status, saved int }{{0, 204, 0}, {1, 204, 1}, {uploadLimit, 204, uploadLimit}, {uploadLimit + 1, 413, uploadLimit}} {
		if status, code := u.put(uploadFile, "application/octet-stream", make([]byte, tc.size)); status != tc.status {
			t.Fatalf("%d bytes: %d %s", tc.size, status, code)
		}
		if size, names := u.shell("stat -c %s /workspace/u/target"), u.shell("ls -A /workspace/u"); size != fmt.Sprint(tc.saved) || names != "target" {
			t.Fatalf("%d bytes: file holds %s; directory holds %q", tc.size, size, names)
		}
	}
	if status, code := u.put(uploadArchive, "application/gzip", tarball(t)); status != 204 || u.shell("cat /workspace/a/a /workspace/a/b") != "datadata" {
		t.Fatal("archive", status, code)
	}
	if status, _ := u.put(uploadArchive, "application/gzip", tarball(t)[:60]); status != 400 {
		t.Fatal("broken archive", status)
	}
	if saved := u.saved(4); saved != 4 {
		t.Fatalf("%d success events, want 4", saved)
	}
}
