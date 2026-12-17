// Package filelock holds advisory locks on files in data_dir. The kernel releases them when the
// process ends, so there are no stale locks. Lock files are never deleted: two processes could then
// hold locks on two different files with the same name.
package filelock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// ErrHeld means another process holds the lock.
var ErrHeld = errors.New("lock is held")

const (
	serveFile  = "serve.lock"
	doctorFile = "doctor.lock"
	retryDelay = 50 * time.Millisecond
)

// Serve is what a running server holds: the exclusive right to data_dir, and the doctor lock file,
// which is open but not locked.
type Serve struct{ serve, doctor *os.File }

// AcquireServe creates data_dir if needed, takes its server lock and creates the doctor lock file.
// Call it before opening anything else in data_dir.
func AcquireServe(dataDir string) (_ *Serve, err error) {
	if err = os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, fmt.Errorf("creating data_dir: %w", err)
	}
	path := filepath.Join(dataDir, serveFile)
	serve, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600) // #nosec G304 -- fixed name in the operator's data_dir.
	if err != nil {
		return nil, fmt.Errorf("opening the server lock file: %w", err)
	}
	defer func() {
		if err != nil {
			_ = serve.Close()
		}
	}()
	if err = lock(serve, true); errors.Is(err, ErrHeld) {
		return nil, fmt.Errorf("another arcana serve is already using data_dir %s (lock file %s). Stop it first, or give this server its own data_dir", dataDir, path)
	} else if err != nil {
		return nil, fmt.Errorf("locking %s: %w", path, err)
	}
	// The content is only for a person who looks at the file.
	host, _ := os.Hostname()
	if err = serve.Truncate(0); err == nil {
		_, err = serve.WriteAt(fmt.Appendf(nil, "pid %d on %s\n", os.Getpid(), host), 0)
	}
	if err != nil {
		return nil, fmt.Errorf("writing the server lock file: %w", err)
	}
	// Doctor may run as root and the server may not. Only the server creates this file, so it can
	// always open it.
	doctor, err := os.OpenFile(filepath.Join(dataDir, doctorFile), os.O_RDWR|os.O_CREATE, 0o600) // #nosec G304 -- as above.
	if err != nil {
		return nil, fmt.Errorf("opening the doctor lock file: %w", err)
	}
	return &Serve{serve, doctor}, nil
}

// DoctorIdle returns an error while `arcana doctor` may have a test sandbox. It does not wait. It takes
// the lock exclusively for a moment; a doctor that starts just then waits for it.
func (s *Serve) DoctorIdle() error {
	if err := lock(s.doctor, true); errors.Is(err, ErrHeld) {
		return errors.New("arcana doctor is running")
	} else if err != nil {
		return fmt.Errorf("checking for a running arcana doctor: %w", err)
	}
	if err := unlock(s.doctor); err != nil {
		return fmt.Errorf("releasing the doctor lock: %w", err)
	}
	return nil
}

// Close releases the locks.
func (s *Serve) Close() error { return errors.Join(s.doctor.Close(), s.serve.Close()) }

// Doctor takes the shared lock that tells a running server about a test sandbox, and returns its
// release. It never creates the file. Without one, no server that removes unowned sandboxes has used
// this data_dir, so there is nothing to tell. It waits until ctx ends.
func Doctor(ctx context.Context, dataDir string) (release func(), err error) {
	file, err := os.Open(filepath.Join(dataDir, doctorFile)) // #nosec G304 -- fixed name in the operator's data_dir.
	if errors.Is(err, os.ErrNotExist) {
		return func() {}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("opening the doctor lock file: %w", err)
	}
	for {
		if err = lock(file, false); err == nil {
			return func() { _ = file.Close() }, nil
		}
		if errors.Is(err, ErrHeld) {
			select {
			case <-time.After(retryDelay):
				continue
			case <-ctx.Done():
				err = errors.Join(err, ctx.Err())
			}
		}
		_ = file.Close()
		return nil, fmt.Errorf("locking %s: %w", file.Name(), err)
	}
}
