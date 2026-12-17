//go:build linux || darwin

package filelock

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestServe_OnePerDataDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new", "data")
	first, err := AcquireServe(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, err = AcquireServe(dir)
	if err == nil || !strings.Contains(err.Error(), "another arcana serve is already using data_dir "+dir+" (lock file "+dir+"/serve.lock). Stop it first") {
		t.Fatal(err)
	}
	if err = first.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := AcquireServe(dir)
	if err != nil {
		t.Fatal("the lock outlived its owner:", err)
	}
	defer func() { _ = second.Close() }()
	for _, name := range []string{serveFile, doctorFile} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatal(name, info, err)
		}
	}
}

// L2: a lock file that cannot be opened stops startup and is named. A directory fails for root too.
func TestServe_UnusableLockFileIsNamed(t *testing.T) {
	for _, name := range []string{serveFile, doctorFile} {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, name), 0o700); err != nil {
			t.Fatal(err)
		}
		if _, err := AcquireServe(dir); err == nil || !strings.Contains(err.Error(), filepath.Join(dir, name)) {
			t.Fatalf("%s: %v", name, err)
		}
		// The failed start must not keep the server lock.
		if err := os.Remove(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
		held, err := AcquireServe(dir)
		if err != nil {
			t.Fatal(err)
		}
		_ = held.Close()
	}
}

func TestDoctor_SharedAndNeverCreated(t *testing.T) {
	dir := t.TempDir()
	release, err := Doctor(t.Context(), dir)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatal("doctor created a file")
	}
	serve, err := AcquireServe(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = serve.Close() }()
	first, err := Doctor(t.Context(), dir)
	if err != nil {
		t.Fatal("the running server blocks doctor:", err)
	}
	second, err := Doctor(t.Context(), dir)
	if err != nil {
		t.Fatal("two doctors block each other:", err)
	}
	first()
	if err = lock(serve.doctor, true); !errors.Is(err, ErrHeld) {
		t.Fatal("the server cannot see the second doctor", err)
	}
	second()
	if err = lock(serve.doctor, true); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 120*time.Millisecond)
	defer cancel()
	if _, err = Doctor(ctx, dir); !errors.Is(err, ErrHeld) || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if err = os.Remove(filepath.Join(dir, doctorFile)); err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(filepath.Join(dir, doctorFile), 0o000); err != nil {
		t.Fatal(err)
	}
	if os.Getuid() != 0 {
		if _, err = Doctor(t.Context(), dir); err == nil {
			t.Fatal("an unreadable lock file must fail the check")
		}
	}
}

// The sweep asks this before it removes anything.
func TestServe_DoctorIdle(t *testing.T) {
	dir := t.TempDir()
	serve, err := AcquireServe(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = serve.DoctorIdle(); err != nil {
		t.Fatal(err)
	}
	// The question leaves no lock behind, so doctor gets it at once.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	release, err := Doctor(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err = serve.DoctorIdle(); err == nil || !strings.Contains(err.Error(), "doctor is running") {
		t.Fatal(err)
	}
	release()
	if err = serve.DoctorIdle(); err != nil {
		t.Fatal(err)
	}
	if err = serve.Close(); err != nil {
		t.Fatal(err)
	}
	if err = serve.DoctorIdle(); err == nil {
		t.Fatal("an unusable lock counts as idle")
	}
}
