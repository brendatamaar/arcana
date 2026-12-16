package firecracker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// refusedProcess is a running VMM that reports every time the driver checks on it, which is after
// each refused connection.
type refusedProcess struct {
	process
	refused chan struct{}
}

func (p refusedProcess) Done() <-chan struct{} {
	p.refused <- struct{}{}
	return nil
}

func TestWaitForAPI_NeedsMoreThanTheSocketFile(t *testing.T) {
	dir, err := os.MkdirTemp("", "s") // socket paths have a short limit
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	socket := filepath.Join(dir, "api")
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Close(fd) })
	// The state between bind and listen: the file exists, but nothing accepts connections.
	if err = syscall.Bind(fd, &syscall.SockaddrUnix{Name: socket}); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(socket); err != nil {
		t.Fatal(err)
	}
	vmm := refusedProcess{refused: make(chan struct{})}
	result := make(chan error, 1)
	go func() { result <- waitForAPI(t.Context(), socket, vmm, time.Minute) }()
	select {
	case <-vmm.refused:
	case err = <-result:
		t.Fatalf("ready although the socket does not accept connections: %v", err)
	}
	if err = syscall.Listen(fd, 1); err != nil {
		t.Fatal(err)
	}
	for {
		select {
		case <-vmm.refused: // a check that began before listen
			continue
		case err = <-result:
		}
		break
	}
	if err != nil {
		t.Fatal(err)
	}
}

func TestWaitForAPI_GivesUp(t *testing.T) {
	socket := filepath.Join(t.TempDir(), "missing")
	running := &sleeper{done: make(chan struct{})}
	if err := waitForAPI(t.Context(), socket, running, 20*time.Millisecond); !errors.Is(err, errNoAPI) || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("after the deadline: %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := waitForAPI(ctx, socket, running, time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled: %v", err)
	}
	close(running.done)
	if err := waitForAPI(t.Context(), socket, running, time.Minute); err == nil || errors.Is(err, errNoAPI) {
		t.Fatalf("after the VMM exited: %v", err)
	}
}
