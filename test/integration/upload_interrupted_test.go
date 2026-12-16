//go:build linux && integration

package integration

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/brendatamaar/arcana/internal/api"
	"github.com/brendatamaar/arcana/internal/auth"
	"github.com/brendatamaar/arcana/internal/config"
	"github.com/brendatamaar/arcana/internal/helper"
	"github.com/brendatamaar/arcana/internal/orchestrator"
	dockerruntime "github.com/brendatamaar/arcana/internal/runtime/docker"
	"github.com/brendatamaar/arcana/internal/store"
)

// An upload whose client disappears must leave the old file and no temporary file.
func TestUpload_InterruptedOverHTTPKeepsTheOldFile(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	dataDir := t.TempDir()
	database, err := store.Open(ctx, filepath.Join(dataDir, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	helperPath, err := helper.Install(ctx, dataDir)
	if err != nil {
		t.Fatal(err)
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
	p := auth.Principal{ID: owner.ID}
	cfg := config.Default()
	cfg.Limits.Defaults.MemoryMB, cfg.Limits.Defaults.DiskMB, cfg.Limits.Defaults.CPUs = 128, 64, .5
	service := orchestrator.New(database, driver, cfg, orchestrator.SystemClock{})
	row, err := service.Create(ctx, p, orchestrator.CreateRequest{Template: "base"})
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

	old := []byte("the old content\n")
	half := make([]byte, 600_000)
	_, _ = rand.Read(half)
	shell := func(command string) string {
		result, err := service.Exec(ctx, p, row.ID, orchestrator.ExecRequest{Shell: &command})
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(result.Stdout)
	}
	for _, test := range []struct {
		name            string
		chunked, linger bool
	}{{"content-length", false, false}, {"chunked", true, false}, {"content-length half-close", false, true}, {"chunked half-close", true, true}} {
		t.Run(test.name, func(t *testing.T) {
			for round := range 1 {
				if err := service.WriteFile(ctx, p, row.ID, "/workspace/u/target", io.NopCloser(bytes.NewReader(old))); err != nil {
					t.Fatal(err)
				}
				connection, err := net.Dial("tcp", server.Listener.Addr().String())
				if err != nil {
					t.Fatal(err)
				}
				head := "PUT /v1/sandboxes/" + row.ID + "/files?path=/workspace/u/target HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer " + secret + "\r\nContent-Type: application/octet-stream\r\n"
				if test.chunked {
					_, _ = fmt.Fprintf(connection, "%sTransfer-Encoding: chunked\r\n\r\n%x\r\n%s\r\n", head, len(half), half)
				} else {
					_, _ = fmt.Fprintf(connection, "%sContent-Length: %d\r\n\r\n%s", head, 2*len(half), half)
				}
				time.Sleep(700 * time.Millisecond) // the writer is running and has the first half
				status := ""
				if test.linger {
					_ = connection.(*net.TCPConn).CloseWrite()
					_ = connection.SetReadDeadline(time.Now().Add(15 * time.Second))
					answer, _ := io.ReadAll(connection)
					status, _, _ = strings.Cut(string(answer), "\r\n")
				}
				_ = connection.Close()
				time.Sleep(3500 * time.Millisecond)
				size := shell("stat -c %s /workspace/u/target")
				if size != fmt.Sprint(len(old)) || shell("ls -A /workspace/u") != "target" {
					t.Errorf("round %d: target has %s bytes (old %d, sent %d); directory: %q; answer %q", round, size, len(old), len(half), shell("ls -A /workspace/u"), status)
				}
			}
		})
	}

	// How tar treats archives that stop early, at different places.
	var plain bytes.Buffer
	tw := tar.NewWriter(&plain)
	for i := range 3 {
		_ = tw.WriteHeader(&tar.Header{Name: fmt.Sprintf("f%d", i), Mode: 0o644, Size: 512})
		_, _ = tw.Write(half[:512])
	}
	_ = tw.Flush()
	noEnd := plain.Len()
	_ = tw.Close()
	pack := func(data []byte) []byte {
		var out bytes.Buffer
		gz := gzip.NewWriter(&out)
		_, _ = gz.Write(data)
		_ = gz.Close()
		return out.Bytes()
	}
	full := pack(plain.Bytes())
	for name, data := range map[string][]byte{"full": full, "gzip cut": full[:len(full)/2], "gzip trailer cut": full[:len(full)-4], "tar without end, gzip valid": pack(plain.Bytes()[:noEnd]), "second gzip member missing a file": pack(plain.Bytes()[:1024])} {
		err := service.UploadArchive(ctx, p, row.ID, "/workspace/a", io.NopCloser(bytes.NewReader(data)))
		t.Logf("archive %q: %v", name, err)
	}
	partial := pack(plain.Bytes()[:1024])
	for name, body := range map[string][]byte{"complete archive, then short": full, "cut at gzip member end": partial, "cut inside": full[:len(full)/2]} {
		for _, mode := range []string{"length", "chunked"} {
			shell("rm -rf /workspace/a")
			connection, err := net.Dial("tcp", server.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			head := "PUT /v1/sandboxes/" + row.ID + "/files/archive?path=/workspace/a HTTP/1.1\r\nHost: x\r\nAuthorization: Bearer " + secret + "\r\nContent-Type: application/gzip\r\n"
			if mode == "length" {
				_, _ = fmt.Fprintf(connection, "%sContent-Length: %d\r\n\r\n%s", head, len(body)+1000, body)
			} else {
				_, _ = fmt.Fprintf(connection, "%sTransfer-Encoding: chunked\r\n\r\n%x\r\n%s\r\n", head, len(body), body)
			}
			time.Sleep(1500 * time.Millisecond)
			_ = connection.(*net.TCPConn).CloseWrite()
			_ = connection.SetReadDeadline(time.Now().Add(15 * time.Second))
			answer, _ := io.ReadAll(connection)
			_ = connection.Close()
			status, _, _ := strings.Cut(string(answer), "\r\n")
			t.Logf("HTTP archive %q %s: %q, extracted %q", name, mode, status, shell("ls /workspace/a"))
		}
	}
	t.Logf("unknown flag: %q", shell("printf new | /opt/arcana/sbx-exec write --path /workspace/u/target --framed; echo exit $?; cat /workspace/u/target; ls -A /workspace/u"))
	before := shell("sha256sum /opt/arcana/sbx-exec")
	if err := os.WriteFile(helperPath+".new", []byte("#!/bin/sh\necho replaced\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(helperPath+".new", helperPath); err != nil {
		t.Fatal(err)
	}
	t.Logf("running sandbox keeps its helper after an upgrade: %t", before == shell("sha256sum /opt/arcana/sbx-exec"))
	t.Logf("mv: %q", shell("command -v mv; readlink -f /bin/mv; tar --version | head -1"))
}
