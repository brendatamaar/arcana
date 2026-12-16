//go:build linux && integration

package integration

import (
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/brendatamaar/arcana/internal/runtime/runtimetest"
)

func TestUpload_DockerDriverLosesTheConnection(t *testing.T) {
	u := newUploadServer(t, "")
	runtimetest.CheckUploads(u.ctx, t, u.driver, u.instance)
}

// A sandbox from before the upgrade keeps its old helper. Uploads into it are refused and change
// nothing; everything else keeps working.
func TestUpload_OldHelperIsRefusedWithoutChangingAnything(t *testing.T) {
	old := filepath.Join(t.TempDir(), "sbx-exec")
	build := exec.Command("go", "build", "-o", old, "./oldhelper") // #nosec G204 -- fixed arguments, test-owned path
	build.Env = append(build.Environ(), "CGO_ENABLED=0")
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	u := newUploadServer(t, old)
	u.shell("mkdir -p /workspace/u && printf old > /workspace/u/target")
	for path, media := range map[string]string{uploadFile: "application/octet-stream", uploadArchive: "application/gzip"} {
		if status, code := u.put(path, media, tarball(t)); status != 409 || code != "sandbox_outdated" {
			t.Errorf("%s: %d %s", path, status, code)
		}
	}
	var content strings.Builder
	if err := u.service.ReadFile(u.ctx, u.owner, u.sandbox, "/workspace/u/target", &content, nil); err != nil || content.String() != "old" {
		t.Errorf("file holds %q, %v", content.String(), err)
	}
	if items, err := u.service.ListFiles(u.ctx, u.owner, u.sandbox, "/workspace/u", 1); err != nil || len(items) != 1 {
		t.Error("list", items, err)
	}
	if err := u.service.DownloadArchive(u.ctx, u.owner, u.sandbox, "/workspace/u", io.Discard); err != nil {
		t.Error("download", err)
	}
	if err := u.service.DeleteFile(u.ctx, u.owner, u.sandbox, "/workspace/u/target", false); err != nil {
		t.Error("delete", err)
	}
	if err := u.audit.Close(u.ctx); err != nil { // writes every pending event
		t.Fatal(err)
	}
	if saved := u.saved(0); saved != 0 {
		t.Errorf("%d success events", saved)
	}
}
