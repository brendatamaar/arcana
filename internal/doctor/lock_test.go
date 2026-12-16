//go:build linux

package doctor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/brendatamaar/arcana/internal/config"
	"github.com/brendatamaar/arcana/internal/filelock"
	"github.com/brendatamaar/arcana/internal/runtime"
	"github.com/brendatamaar/arcana/internal/runtime/fake"
)

// lockedDriver records whether a server could take the doctor lock when the test sandbox changes.
type lockedDriver struct {
	*fake.Driver
	dir  string
	free []bool
}

func (d *lockedDriver) look() {
	file, err := os.Open(filepath.Join(d.dir, "doctor.lock"))
	if err == nil {
		defer func() { _ = file.Close() }()
		err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	}
	d.free = append(d.free, err == nil)
}

func (d *lockedDriver) Create(ctx context.Context, spec runtime.Spec) (runtime.Instance, error) {
	d.look()
	return d.Driver.Create(ctx, spec)
}

func (d *lockedDriver) Destroy(ctx context.Context, id string) error {
	err := d.Driver.Destroy(ctx, id)
	d.look()
	return err
}

// T20, lock part: the lock covers the test sandbox from before it exists until after it is gone.
func TestSandboxProbe_HoldsTheDoctorLock(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	serve, err := filelock.AcquireServe(cfg.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = serve.Close() }()
	driver := &lockedDriver{Driver: fake.New(), dir: cfg.DataDir}
	_, _ = Live{Config: cfg}.sandboxProbe(t.Context(), driver, "test") // the fake fails later steps
	if len(driver.free) != 2 || driver.free[0] || driver.free[1] {
		t.Fatalf("a server could take the lock: %v", driver.free)
	}
	driver.look()
	if !driver.free[2] {
		t.Fatal("the lock was not released")
	}
}

func TestSandboxProbe_UnusableLockCreatesNoSandbox(t *testing.T) {
	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	path := filepath.Join(cfg.DataDir, "doctor.lock")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path) // #nosec G304 -- test-owned file.
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	if err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	driver := &lockedDriver{Driver: fake.New(), dir: cfg.DataDir}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err = (Live{Config: cfg}).sandboxProbe(ctx, driver, "test"); !errors.Is(err, filelock.ErrHeld) || len(driver.free) != 0 {
		t.Fatal(err, driver.free)
	}
}
