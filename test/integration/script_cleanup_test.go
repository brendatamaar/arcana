//go:build integration

package integration

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/brendatamaar/arcana/internal/ids"
	"github.com/brendatamaar/arcana/internal/store"
)

// fakeKind stands in for kind: "create cluster" puts the database of the test into the data_dir of the
// script, as the server in the cluster would, and then fails, so that the script runs its real exit cleanup.
const fakeKind = `#!/bin/sh
[ "$1" = create ] || exit 0
while [ "$1" != --config ]; do shift; done
data=$(sed -n 's/.*hostPath: \(\/tmp\/arcana-kind-[A-Za-z0-9]*\),.*/\1/p' "$2")
echo "$data" >"$FAKE_DIR/data"
cp "$FAKE_DIR/arcana.db" "$data/arcana.db"
exit 1
`

// installationResources is what one installation has in Docker: a running container, a network and a volume.
type installationResources struct{ id, container, network, volume string }

func createInstallation(t *testing.T, ctx context.Context, id string) installationResources {
	t.Helper()
	sandbox, err := ids.New("sbx")
	if err != nil {
		t.Fatal(err)
	}
	r := installationResources{id: id, container: "sbx-" + sandbox, network: "sbx-" + sandbox + "-net", volume: "sbx-" + sandbox + "-ws"}
	t.Cleanup(func() { removeInstallation(t, id) })
	labels := []string{"--label=arcana.managed=true", "--label=arcana.instance=" + id, "--label=arcana.sandbox_id=" + sandbox}
	docker(t, ctx, append(append([]string{"network", "create", "--internal"}, labels...), r.network)...)
	docker(t, ctx, append(append([]string{"volume", "create"}, labels...), r.volume)...)
	docker(t, ctx, append(append([]string{"run", "-d", "--name=" + r.container, "--network=" + r.network, "-v", r.volume + ":/workspace"}, labels...), "arcana-base:local", "sleep", "600")...)
	return r
}

// left lists what Docker still has of an installation. A container counts only while it runs.
func (r installationResources) left(t *testing.T, ctx context.Context) string {
	t.Helper()
	label := "label=arcana.instance=" + r.id
	var found []string
	for _, list := range [][]string{{"ps", "--format", "{{.Names}}"}, {"network", "ls", "--format", "{{.Name}}"}, {"volume", "ls", "--format", "{{.Name}}"}} {
		found = append(found, strings.Fields(docker(t, ctx, append(list, "--filter", label)...))...)
	}
	return strings.Join(found, " ")
}

func (r installationResources) all() string {
	return strings.Join([]string{r.container, r.network, r.volume}, " ")
}

// A script that installs Arcana for a test must not remove the sandboxes of another Arcana on the host.
func TestKindScript_CleanupRemovesOnlyItsOwnInstallation(t *testing.T) {
	for _, test := range []struct {
		name     string
		readable bool // the installation ID can be read
		inUse    bool // a container that is not Arcana's uses the volume
	}{
		{"own resources are removed", true, false},
		{"without an installation ID nothing is removed", false, false},
		{"a volume in use is reported", true, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
			defer cancel()
			dir := t.TempDir()
			database, err := store.Open(ctx, filepath.Join(dir, "arcana.db"))
			if err != nil {
				t.Fatal(err)
			}
			installation := database.InstallID
			if err = database.Close(); err != nil {
				t.Fatal(err)
			}
			if !test.readable {
				if err = os.WriteFile(filepath.Join(dir, "arcana.db"), []byte("not a database"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			otherID, err := ids.New("sbx")
			if err != nil {
				t.Fatal(err)
			}
			own, other := createInstallation(t, ctx, installation), createInstallation(t, ctx, otherID)
			if test.inUse {
				user := docker(t, ctx, "run", "-d", "--network=none", "-v", own.volume+":/data", "arcana-base:local", "sleep", "600")
				t.Cleanup(func() { docker(t, context.Background(), "rm", "-f", user) })
			}

			for name, content := range map[string]string{"kind": fakeKind, "kubectl": "#!/bin/sh\n", "helm": "#!/bin/sh\n"} {
				if err = os.WriteFile(filepath.Join(dir, name), []byte(content), 0o700); err != nil { // #nosec G306 -- an executable of this test.
					t.Fatal(err)
				}
			}
			script := exec.CommandContext(ctx, "../../scripts/kind-helm-e2e.sh")
			script.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "FAKE_DIR="+dir)
			out, err := script.CombinedOutput()
			output := string(out)
			copied, readErr := os.ReadFile(filepath.Join(dir, "data")) // #nosec G304 -- written by the fake of this test.
			data := strings.TrimSpace(string(copied))
			if err == nil || readErr != nil || !strings.HasPrefix(data, "/tmp/arcana-kind-") {
				t.Fatalf("the script did not reach the creation of the cluster: %v %v\n%s", err, readErr, output)
			}
			t.Cleanup(func() { _ = os.RemoveAll(data) })

			if left := other.left(t, ctx); left != other.all() {
				t.Errorf("the other installation has %q left, want %q\n%s", left, other.all(), output)
			}
			warning, cleanup, _ := strings.Cut(output, "runtime=")
			for _, name := range strings.Fields(other.all()) {
				if !strings.Contains(warning, name) {
					t.Errorf("no warning before the start names %s\n%s", name, output)
				}
			}
			want, kept := "", true
			switch {
			case !test.readable:
				want = own.all()
			case test.inUse:
				want = own.volume
			default:
				kept = false
			}
			if left := own.left(t, ctx); left != want {
				t.Errorf("the run's own installation has %q left, want %q\n%s", left, want, output)
			}
			for _, name := range strings.Fields(want) {
				if !strings.Contains(cleanup, name) {
					t.Errorf("%s is left but not reported\n%s", name, output)
				}
			}
			if _, err = os.Stat(data); (err == nil) != kept {
				t.Errorf("data_dir kept: %v, want %v\n%s", err == nil, kept, output)
			}
		})
	}
}
