package docker

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/brendatamaar/arcana/internal/runtime"
)

// NotStarted needs proof: no answer from Docker, and the start request was never sent.
func TestExec_NotStartedOnlyWithProof(t *testing.T) {
	for _, test := range []struct {
		stage, fault string
		want         bool
	}{
		{"inspect", "refused", true},
		{"inspect", "cut", true},
		{"inspect", "silent", true},
		{"inspect", "error", false},
		{"create", "refused", true},
		{"create", "cut", true},
		{"create", "silent", true},
		{"create", "error", false},
		{"start", "refused", true}, // cannot connect, so the request was not sent
		{"start", "cut", false},
		{"start", "silent", false},
		{"start", "error", false},
	} {
		t.Run(test.stage+" "+test.fault, func(t *testing.T) {
			engine := &fakeEngine{container: true}
			serve := engine.serve(t)
			var server *httptest.Server
			var active atomic.Bool
			previous := map[string]string{"create": "inspect", "start": "create"}[test.stage]
			server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				stage := map[bool]string{true: "inspect"}[r.Method == "GET" && strings.Contains(r.URL.Path, "/containers/")]
				if strings.HasSuffix(r.URL.Path, "/exec") {
					stage = "create"
				}
				if strings.HasSuffix(r.URL.Path, "/start") {
					stage = "start"
				}
				if test.fault == "refused" && stage == previous && stage != "" && active.Load() {
					_ = server.Listener.Close()
					w.Header().Set("Connection", "close")
				}
				if stage != test.stage || !active.Load() {
					serve.ServeHTTP(w, r)
					return
				}
				switch test.fault {
				case "cut":
					panic(http.ErrAbortHandler)
				case "silent":
					_, _ = io.Copy(io.Discard, r.Body) // only then the server notices that the client is gone
					<-r.Context().Done()
				case "error":
					http.Error(w, `{"message":"injected"}`, http.StatusInternalServerError)
				}
			}))
			t.Cleanup(server.Close)
			config := testConfig(t)
			config.Host = strings.Replace(server.URL, "http://", "tcp://", 1)
			driver, err := New(config)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = driver.Close() })
			id := sandboxName(testSpec().SandboxID)
			if _, err = driver.inspect(context.Background(), id); err != nil { // also settles the API version
				t.Fatal("fixture:", err)
			}
			driver.limits.start = 200 * time.Millisecond
			active.Store(true)
			if test.stage == "inspect" && test.fault == "refused" {
				server.CloseClientConnections()
				_ = server.Listener.Close()
			}
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			began := time.Now()
			_, err = driver.Exec(ctx, id, runtime.ExecRequest{Cmd: []string{"true"}, Cwd: "/workspace"})
			if err == nil {
				t.Fatal("no error")
			}
			var notStarted runtime.NotStarted
			if got := errors.As(err, &notStarted); got != test.want {
				t.Fatalf("not started: %t, want %t: %v", got, test.want, err)
			}
			// The limit ends only what comes before the start request.
			if took := time.Since(began); test.fault == "silent" && (took < 900*time.Millisecond) != test.want {
				t.Fatal("ended after", took)
			}
		})
	}
}
