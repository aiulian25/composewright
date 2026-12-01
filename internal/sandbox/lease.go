package sandbox

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

const (
	// leasesDir holds one lease per run beside the projects; no project's
	// folder starts with a dot.
	leasesDir     = ".sandbox-leases"
	leasesDirMode = 0o700
	leaseFileMode = 0o600
	// leaseTemporary names a lease while it is being locked; it starts with
	// no run's prefix, so no janitor reads it as a run.
	leaseTemporary = ".taking-*"
)

// lease is a run's claim to be alive: the open, locked file and where it is.
type lease struct {
	file *os.File
	path string
}

// takeLease marks the run name as alive before it writes a file or asks
// Docker for anything: the run holds a lock on its lease until it ends, so
// the janitor of any process leaves it alone, and the lock goes with a
// process that dies. The lease is locked under a temporary name and only
// then linked into place, so a janitor never finds it unlocked.
func (sandbox *Sandbox) takeLease(name string) (*lease, error) {
	if err := os.MkdirAll(sandbox.leases(), leasesDirMode); err != nil {
		return nil, err
	}
	file, err := os.CreateTemp(sandbox.leases(), leaseTemporary)
	if err != nil {
		return nil, fmt.Errorf("lease for sandbox %s: %w", name, err)
	}
	path := sandbox.leasePath(name)
	err = errors.Join(lockLease(file), file.Chmod(leaseFileMode))
	if err == nil {
		err = os.Link(file.Name(), path)
	}
	if removeErr := os.Remove(file.Name()); err != nil || removeErr != nil {
		return nil, errors.Join(fmt.Errorf("lease for sandbox %s: %w", name, errors.Join(err, removeErr)), file.Close())
	}
	return &lease{file: file, path: path}, nil
}

// end lets the run go: once everything it owned is gone the lease is
// removed, else it is only unlocked, so a janitor finds the run and retries.
func (held *lease) end(removed bool) error {
	if !removed {
		return held.file.Close()
	}
	return errors.Join(os.Remove(held.path), held.file.Close())
}

// abandoned reports whether the run name has a lease no live run holds.
func (sandbox *Sandbox) abandoned(name string) bool {
	file, err := os.OpenFile(sandbox.leasePath(name), os.O_RDWR, leaseFileMode)
	if err != nil {
		return false
	}
	free := lockLease(file) == nil
	closeErr := file.Close()
	return free && closeErr == nil
}

// leased reports whether the run name has a lease at all.
func (sandbox *Sandbox) leased(name string) bool {
	_, err := os.Stat(sandbox.leasePath(name))
	return !errors.Is(err, fs.ErrNotExist)
}

// leaseNames are the runs that have a lease.
func (sandbox *Sandbox) leaseNames() []string {
	entries, _ := os.ReadDir(sandbox.leases())
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), projectPrefix) {
			names = append(names, entry.Name())
		}
	}
	return names
}

func (sandbox *Sandbox) leases() string {
	return filepath.Join(sandbox.root, leasesDir)
}

func (sandbox *Sandbox) leasePath(name string) string {
	return filepath.Join(sandbox.leases(), name)
}

// lockLease takes the lease's lock without waiting; it fails while another
// open file, in this process or any other, holds it.
func lockLease(file *os.File) error {
	return syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) //nolint:gosec // G115: a file descriptor fits an int
}
