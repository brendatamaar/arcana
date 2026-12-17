package docker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/brendatamaar/arcana/internal/runtime"
)

func always(context.Context) error { return nil }

// changes returns the requests that could change something.
func (e *startupEngine) changes() []string {
	e.callsMu.Lock()
	defer e.callsMu.Unlock()
	return slices.DeleteFunc(slices.Clone(e.calls), func(call string) bool {
		return strings.HasPrefix(call, "GET ") || strings.HasPrefix(call, "HEAD ")
	})
}

func (e *startupEngine) relabel(in map[string]map[string]string, name, label, value string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if value == "" {
		delete(in[name], label)
	} else {
		in[name][label] = value
	}
}

// D1: order, immutable IDs, no force on a volume.
func TestReclaim_OrderAndIdentity(t *testing.T) {
	engine, driver := startupFixture(t)
	engine.ids = true
	engine.add(sandboxA)
	engine.addContainer(sandboxA, "running")
	forced := ""
	inner := engine.serve()
	engine.hookRequest = func(w http.ResponseWriter, r *http.Request, path string) bool {
		if r.Method != "DELETE" {
			return false
		}
		if r.URL.Query().Get("force") == "1" {
			forced += path + " "
		}
		inner.ServeHTTP(w, r)
		return true
	}
	removed, err := driver.Reclaim(t.Context(), sandboxA, always)
	if err != nil || !slices.Equal(removed, []string{"container", "network", "volume"}) {
		t.Fatal(removed, err)
	}
	name := sandboxName(sandboxA)
	want := []string{"DELETE /containers/id-" + name, "DELETE /containers/id-" + name + "-proxy", "DELETE /networks/id-" + name + "-net", "DELETE /volumes/" + name + "-ws"}
	if got := engine.changes(); !slices.Equal(got, want) {
		t.Fatalf("deleted %q, want %q", got, want)
	}
	if strings.Contains(forced, "/volumes/") {
		t.Fatal("a volume was deleted with force")
	}
	// D8: everything is gone already.
	if removed, err = driver.Reclaim(t.Context(), sandboxA, always); err != nil || len(removed) != 0 {
		t.Fatal(removed, err)
	}
}

// D1 and D8: a delete that fails ends the sandbox's turn; one that finds nothing does not.
func TestReclaim_FailedAndMissingDeletes(t *testing.T) {
	name := sandboxName(sandboxA)
	for i, path := range []string{"/containers/" + name, "/containers/" + name + "-proxy", "/networks/" + name + "-net", "/volumes/" + name + "-ws"} {
		for _, status := range []int{500, 404} {
			t.Run(fmt.Sprint(path, status), func(t *testing.T) {
				engine, driver := startupFixture(t)
				engine.add(sandboxA)
				engine.addContainer(sandboxA, "running")
				engine.hook = func(w http.ResponseWriter, method, at string) bool {
					if method == "DELETE" && at == path {
						if status == 404 { // someone else was faster
							engine.mu.Lock()
							delete(engine.containers, strings.TrimPrefix(path, "/containers/"))
							delete(engine.networks, strings.TrimPrefix(path, "/networks/"))
							delete(engine.volumes, strings.TrimPrefix(path, "/volumes/"))
							engine.mu.Unlock()
						}
						w.WriteHeader(status)
						return true
					}
					return false
				}
				removed, err := driver.Reclaim(t.Context(), sandboxA, always)
				if status == 404 {
					if err != nil || engine.has(sandboxA) != "" || len(removed) != map[int]int{0: 2, 1: 3, 2: 2, 3: 2}[i] {
						t.Fatal(removed, err, engine.has(sandboxA))
					}
					return
				}
				if left := []string{"cpnv", "pnv", "nv", "v"}[i]; err == nil || engine.has(sandboxA) != left {
					t.Fatalf("left %q, want %q: %v", engine.has(sandboxA), left, err)
				}
			})
		}
	}
}

// D4: allow is asked before each delete, with nothing but that delete after it.
func TestReclaim_AsksBeforeEachDelete(t *testing.T) {
	refused := errors.New("refused")
	for _, test := range []struct {
		deletes int
		left    string
	}{{0, "cpnv"}, {1, "pnv"}, {2, "nv"}, {3, "v"}, {4, ""}} {
		t.Run(fmt.Sprint(test.deletes), func(t *testing.T) {
			engine, driver := startupFixture(t)
			engine.add(sandboxA)
			engine.addContainer(sandboxA, "running")
			asked := -1 // the number of calls seen by the latest question
			engine.hook = func(_ http.ResponseWriter, method, path string) bool {
				if method == "DELETE" {
					engine.callsMu.Lock()
					defer engine.callsMu.Unlock()
					if len(engine.calls) != asked+1 {
						t.Errorf("%s was not checked immediately before", path)
					}
				}
				return false
			}
			_, err := driver.Reclaim(t.Context(), sandboxA, func(context.Context) error {
				if len(engine.changes()) == test.deletes {
					return refused
				}
				engine.callsMu.Lock()
				defer engine.callsMu.Unlock()
				asked = len(engine.calls)
				return nil
			})
			if (test.deletes < 4) != errors.Is(err, refused) {
				t.Fatal(err)
			}
			expect(t, engine, map[string]string{sandboxA: test.left})
		})
	}
	_, driver := startupFixture(t)
	if _, err := driver.Reclaim(t.Context(), sandboxA, nil); err == nil {
		t.Fatal("removed without a check")
	}
	if _, err := driver.Reclaim(t.Context(), "../x", always); err == nil {
		t.Fatal("invalid ID")
	}
}

// D2: the labels are compared again before the delete, whatever the list said.
func TestReclaim_LabelsChangedSinceTheList(t *testing.T) {
	name := sandboxName(sandboxA)
	for _, test := range []struct{ resource, label, value, left string }{
		{name, "arcana.managed", "", "cpnv"},
		{name, "arcana.instance", "other", "cpnv"},
		{name, "arcana.sandbox_id", sandboxB, "cpnv"},
		{name, "arcana.run_id", "run_1", "cpnv"},
		{name, "arcana.proxy", "true", "cpnv"},
		{name + "-proxy", "arcana.proxy", "", "pnv"},
		{name + "-proxy", "arcana.instance", "other", "pnv"},
		{name + "-proxy", "arcana.sandbox_id", sandboxB, "pnv"},
		{name + "-proxy", "arcana.run_id", "run_1", "pnv"},
		{name + "-net", "arcana.managed", "", "pnv"},
		{name + "-net", "arcana.sandbox_id", sandboxB, "pnv"},
		{name + "-net", "arcana.run_id", "run_1", "pnv"},
		{name + "-ws", "arcana.instance", "other", "v"},
		{name + "-ws", "arcana.sandbox_id", sandboxB, "v"},
		{name + "-ws", "arcana.run_id", "run_1", "v"},
	} {
		t.Run(test.resource+test.label, func(t *testing.T) {
			engine, driver := startupFixture(t)
			engine.add(sandboxA)
			engine.addContainer(sandboxA, "running")
			for _, in := range []map[string]map[string]string{engine.containers, engine.networks, engine.volumes} {
				if in[test.resource] != nil {
					engine.relabel(in, test.resource, test.label, test.value)
				}
			}
			if _, err := driver.Reclaim(t.Context(), sandboxA, always); err == nil {
				t.Error("no error")
			}
			expect(t, engine, map[string]string{sandboxA: test.left})
		})
	}
}

// Destroy may remove a sandbox that a newer version created: its record owns it.
func TestDestroy_UnknownLabelDoesNotBlockTheOwner(t *testing.T) {
	engine, driver := startupFixture(t)
	engine.add(sandboxA)
	engine.addContainer(sandboxA, "running")
	engine.relabel(engine.containers, sandboxName(sandboxA), "arcana.future", "1")
	if err := driver.Destroy(t.Context(), sandboxName(sandboxA)); err != nil {
		t.Fatal(err)
	}
	expect(t, engine, map[string]string{sandboxA: ""})
}

func TestListManaged(t *testing.T) {
	engine, driver := startupFixture(t)
	const sandboxD, sandboxE, sandboxF = "sbx_dddddddddddddddddddd", "sbx_eeeeeeeeeeeeeeeeeeee", "sbx_ffffffffffffffffffff"
	engine.addContainer(sandboxA, "created")
	engine.add(sandboxB)
	engine.add(sandboxC)
	engine.relabel(engine.volumes, sandboxName(sandboxC)+"-ws", "arcana.run_id", "run_1")
	engine.add(sandboxD)
	for _, in := range []map[string]map[string]string{engine.containers, engine.networks, engine.volumes} {
		for name := range in {
			if strings.Contains(name, sandboxD) {
				engine.relabel(in, name, "arcana.instance", "other")
			}
		}
	}
	labels := func(id string) map[string]string {
		return map[string]string{"arcana.managed": "true", "arcana.instance": "test-install", "arcana.sandbox_id": id}
	}
	engine.volumes["no-id"] = labels("")
	engine.volumes["bad-id"] = labels("sbx_1")
	engine.volumes["renamed"] = labels(sandboxE)
	engine.networks[sandboxName(sandboxE)+"-ws"] = labels(sandboxE)
	engine.volumes[sandboxName(sandboxF)+"-ws"] = labels(sandboxF)
	engine.relabel(engine.volumes, sandboxName(sandboxF)+"-ws", "arcana.managed", "")
	found, err := driver.ListManaged(t.Context())
	if err != nil || found.Truncated || !slices.Equal(found.SandboxIDs, []string{sandboxA, sandboxB}) {
		t.Fatal(found, err)
	}
	if len(found.Undetermined) != 6 || strings.Contains(fmt.Sprint(found.Undetermined), sandboxD) {
		t.Fatalf("undetermined: %q", found.Undetermined)
	}
}

// T12 at this level, and D8: one failed list makes the whole result unusable; many objects do not.
func TestListManaged_ErrorsAndLargeLists(t *testing.T) {
	for _, path := range []string{"/containers/json", "/networks", "/volumes"} {
		engine, driver := startupFixture(t)
		engine.add(sandboxA)
		engine.hook = func(w http.ResponseWriter, _, at string) bool {
			if at == path {
				w.WriteHeader(500)
			}
			return at == path
		}
		if found, err := driver.ListManaged(t.Context()); err == nil || len(found.SandboxIDs) != 0 {
			t.Fatal(path, found, err)
		}
	}
	for n, truncated := range map[int]bool{maxManaged + 1: false, maxListed + 1: true} {
		engine, driver := startupFixture(t)
		const letters = "abcdefghijklmnopqrstuvwxyz"
		for i := range n {
			id := "sbx_" + strings.Repeat("a", 17) + string([]byte{letters[i/676], letters[i/26%26], letters[i%26]})
			engine.volumes[sandboxName(id)+"-ws"] = map[string]string{"arcana.managed": "true", "arcana.instance": "test-install", "arcana.sandbox_id": id}
		}
		found, err := driver.ListManaged(t.Context())
		if err != nil || found.Truncated != truncated || len(found.SandboxIDs) != min(n, maxListed) {
			t.Fatal(n, len(found.SandboxIDs), found.Truncated, err)
		}
	}
}

// A list that hangs ends on its own, because the loop of the sweep has no other limit.
func TestListManaged_HungList(t *testing.T) {
	for _, path := range []string{"/containers/json", "/networks", "/volumes"} {
		engine, driver := startupFixture(t)
		driver.limits.list = 50 * time.Millisecond
		release := make(chan struct{})
		engine.hook = func(_ http.ResponseWriter, _, at string) bool {
			if at == path {
				<-release
			}
			return at == path
		}
		done := make(chan error, 1)
		go func() { _, err := driver.ListManaged(context.WithoutCancel(t.Context())); done <- err }()
		select {
		case err := <-done:
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Error(path, err)
			}
		case <-time.After(10 * time.Second):
			t.Error("no limit for", path)
		}
		close(release)
	}
}

// D7: if Docker creates the volume again for a late container, it carries our labels.
func TestCreate_WorkspaceMountHasOurLabels(t *testing.T) {
	_, driver := startupFixture(t)
	spec := testSpec()
	spec.WorkspaceBackend = "volume"
	data, err := json.Marshal(driver.createOptions(spec).HostConfig)
	if err != nil {
		t.Fatal(err)
	}
	var host struct {
		Mounts []struct {
			Target        string
			VolumeOptions struct{ Labels map[string]string }
		}
	}
	if err = json.Unmarshal(data, &host); err != nil {
		t.Fatal(err)
	}
	for _, mount := range host.Mounts {
		if mount.Target == "/workspace" && driver.ownsResource(mount.VolumeOptions.Labels, spec.SandboxID) {
			return
		}
	}
	t.Fatal("a recreated volume could not be found again")
}

var _ runtime.Sweeper = (*Driver)(nil)
