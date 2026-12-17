package docker

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/moby/moby/client"

	"github.com/brendatamaar/arcana/internal/runtime"
)

// startGuard observes the requests of one Exec, to prove that its command never started. The client calls
// the hooks immediately before it sends a request and after it has an answer.
type startGuard struct {
	mu       sync.Mutex
	timer    *time.Timer
	seen     bool // the hooks work
	sent     bool // the request that starts the command may have been sent
	answered bool // Docker answered the latest request
}

type startGuardKey struct{}

// guardStart returns a context for the requests of one Exec. It ends after the limit, unless the start
// request was sent before. The caller must always call the returned function.
func guardStart(ctx context.Context, limit time.Duration) (context.Context, *startGuard, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	guard := &startGuard{}
	guard.timer = time.AfterFunc(limit, cancel)
	return context.WithValue(ctx, startGuardKey{}, guard), guard, func() { guard.timer.Stop(); cancel() }
}

// guardHooks connect the guard to the client. Requests without a guard are not affected.
func guardHooks() []client.Opt {
	return []client.Opt{
		client.WithHTTPRequestHook(func(r *http.Request) error {
			guard, ok := r.Context().Value(startGuardKey{}).(*startGuard)
			if !ok {
				return nil
			}
			guard.mu.Lock()
			defer guard.mu.Unlock()
			guard.seen, guard.answered = true, false
			if !strings.HasSuffix(r.URL.Path, "/start") {
				return nil
			}
			if !guard.timer.Stop() {
				return context.DeadlineExceeded // the limit has passed, so it is not sent
			}
			guard.sent = true
			return nil
		}),
		client.WithHTTPResponseHook(func(r *http.Response) {
			if r.Request == nil {
				return
			}
			if guard, ok := r.Request.Context().Value(startGuardKey{}).(*startGuard); ok {
				guard.mu.Lock()
				defer guard.mu.Unlock()
				guard.answered = true
			}
		}),
	}
}

// next says that the latest request succeeded. The client connects before it calls the hook of a start
// request, so without this a refused connection would look like an answer.
func (g *startGuard) next() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.answered = false
}

// failure marks an error as NotStarted if that is proven.
func (g *startGuard) failure(err error) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.seen && !g.sent && !g.answered {
		return runtime.NotStarted{Err: err}
	}
	return err
}
