// Package runtimetest holds checks that every real runtime driver has to pass.
package runtimetest

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/brendatamaar/arcana/internal/helper/protocol"
	"github.com/brendatamaar/arcana/internal/ids"
	"github.com/brendatamaar/arcana/internal/runtime"
)

// CheckUploads streams framed uploads to the helper in a running sandbox. An upload that breaks off,
// by closing its input or by losing the whole connection, must leave the old file alone.
func CheckUploads(ctx context.Context, t testing.TB, driver runtime.Driver, instance string) {
	t.Helper()
	const target = "/workspace/uploads/target"
	run := func(input []byte, argv ...string) (string, int) {
		t.Helper()
		session, err := driver.Exec(ctx, instance, runtime.ExecRequest{Cmd: argv, Cwd: "/workspace"})
		if err != nil {
			t.Fatal(err)
		}
		go func() { _, _ = session.Stdin().Write(input); _ = session.Stdin().Close() }()
		go func() { _, _ = io.Copy(io.Discard, session.Stderr()) }()
		output, _ := io.ReadAll(session.Stdout())
		exit, err := session.Wait(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return string(output), exit.ExitCode
	}
	frames := func(content []byte) []byte {
		var out bytes.Buffer
		w := protocol.FrameWriter{Writer: &out}
		_, _ = w.Write(content)
		_ = w.Finish()
		return out.Bytes()
	}
	unchanged := func(after string) {
		t.Helper()
		if content, _ := run(nil, "/bin/cat", target); content != "old" {
			t.Fatalf("%s: the file holds %d bytes", after, len(content))
		}
		if names, _ := run(nil, "/bin/ls", "-A", "/workspace/uploads"); names != "target\n" {
			t.Fatalf("%s: directory holds %q", after, names)
		}
	}
	put := []string{"/opt/arcana/sbx-exec", "put", "--path", target}
	if _, code := run(frames([]byte("old")), put...); code != 0 {
		t.Fatalf("upload: exit %d", code)
	}
	whole := frames(bytes.Repeat([]byte("new"), 100_000))
	if _, code := run(whole[:len(whole)-1], put...); code != protocol.FileIncomplete {
		t.Fatalf("cut upload: exit %d", code)
	}
	unchanged("cut upload")

	// A client that goes away: Arcana asks the supervising helper to stop the upload.
	execID, err := ids.New("exe")
	if err != nil {
		t.Fatal(err)
	}
	supervised := append([]string{"/opt/arcana/sbx-exec", "run", "--id", execID, "--timeout", "60", "--cwd", "/workspace", "--"}, put...)
	cancelled, err := driver.Exec(ctx, instance, runtime.ExecRequest{Cmd: supervised, Cwd: "/workspace"})
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = io.Copy(io.Discard, cancelled.Stdout()) }()
	go func() { _, _ = io.Copy(io.Discard, cancelled.Stderr()) }()
	if _, err = cancelled.Stdin().Write(whole[:len(whole)/2]); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond) // the writer has its first half
	if _, code := run(nil, "/opt/arcana/sbx-exec", "kill", "--id", execID, "--grace", "2s"); code != 0 {
		t.Fatalf("kill: exit %d", code)
	}
	if _, err = cancelled.Wait(ctx); err != nil {
		t.Fatal(err)
	}
	unchanged("cancelled upload")

	// Losing the connection itself. Only the Docker driver leaves the writer running, so that it
	// cleans up; the others kill it outright, which may leave its temporary file.
	lost, cancel := context.WithCancel(ctx)
	defer cancel()
	session, err := driver.Exec(lost, instance, runtime.ExecRequest{Cmd: put, Cwd: "/workspace"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = session.Stdin().Write(whole[:len(whole)/2]); err != nil {
		t.Fatal(err)
	}
	time.Sleep(500 * time.Millisecond) // the writer has its first half
	cancel()
	if !strings.HasPrefix(driver.Name(), "docker/") {
		_, _ = session.Wait(lost)
		if _, code := run(nil, "/bin/sh", "-c", "rm -f /workspace/uploads/.arcana-write-*"); code != 0 {
			t.Fatalf("cleanup: exit %d", code)
		}
	}
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(200 * time.Millisecond) {
		if names, _ := run(nil, "/bin/ls", "-A", "/workspace/uploads"); names == "target\n" {
			break
		}
	}
	unchanged("lost connection")

	if _, code := run(whole, put...); code != 0 {
		t.Fatalf("complete upload: exit %d", code)
	}
	if size, _ := run(nil, "/usr/bin/stat", "-c", "%s", target); size != "300000\n" {
		t.Fatalf("complete upload saved %q bytes", size)
	}
}
