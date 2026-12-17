//go:build linux && integration

package integration

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/brendatamaar/arcana/internal/orchestrator"
)

// shortClock lets the two minutes of a create pass in three seconds, and nothing else faster.
type shortClock struct{ orchestrator.SystemClock }

func (c shortClock) NewTimer(d time.Duration) orchestrator.Timer {
	if d == 2*time.Minute {
		d = 3 * time.Second
	}
	return c.SystemClock.NewTimer(d)
}

// A Docker that does not answer a create: the caller gets an error in time, the request to Docker is
// cancelled, and what the create had made before is gone.
func TestCreate_DeadlineOnRealDocker(t *testing.T) {
	s := newStartup(t)
	_, driver := s.serve("arcana:local")
	service := orchestrator.New(s.database, driver, s.cfg, shortClock{})
	sandbox, cancelled := "", make(chan struct{})
	s.proxy.set(func(_ http.ResponseWriter, r *http.Request, path string) bool {
		name := r.URL.Query().Get("name")
		if path != "/containers/create" || strings.HasSuffix(name, "-proxy") {
			return false
		}
		sandbox = strings.TrimPrefix(name, "sbx-")
		_, _ = io.Copy(io.Discard, r.Body) // the server notices a closed connection only after the body
		<-r.Context().Done()
		close(cancelled)
		return true
	})
	request := orchestrator.CreateRequest{Template: "base", NetworkMode: "allowlist", NetworkAllow: []string{"example.com"}}
	done := make(chan error, 1)
	go func() {
		_, err := service.Create(s.ctx, s.principal, request)
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, orchestrator.ErrCreateTimeout) {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the create has no deadline")
	}
	select {
	case <-cancelled:
	case <-time.After(10 * time.Second):
		t.Fatal("the request to Docker was not cancelled")
	}
	s.state(sandbox, "failed", "create_timeout")
	// The driver removes the volume, network and proxy after the caller has its answer.
	for end := time.Now().Add(45 * time.Second); len(s.resources(sandbox)) > 0; time.Sleep(200 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("left in Docker: %q", s.resources(sandbox))
		}
	}
	s.proxy.set(func(http.ResponseWriter, *http.Request, string) bool { return false })
	service = orchestrator.New(s.database, driver, s.cfg, orchestrator.SystemClock{})
	row, err := service.Create(s.ctx, s.principal, request)
	if err != nil {
		t.Fatal("the driver does not create again", err)
	}
	s.state(row.ID, "running", "")
}
