package project

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
)

const (
	lockWait = 90 * time.Second
	lockPoll = 100 * time.Millisecond
)

// ErrLockTimeout means another og project run held the key's lock for the whole wait.
var ErrLockTimeout = errors.New("timed out waiting for the project lock")

// Lock is a held flock(2) on a per-key lock file. The kernel releases it on any exit.
type Lock struct{ f *os.File }

// LockPath is the lock file for key, in the first non-empty of TMUX_TMPDIR and
// XDG_RUNTIME_DIR, else /tmp.
func LockPath(key string, getenv func(string) string) string {
	dir := getenv("TMUX_TMPDIR")
	if dir == "" {
		dir = getenv("XDG_RUNTIME_DIR")
	}
	if dir == "" {
		dir = "/tmp"
	}
	sum := sha256.Sum256([]byte(key))
	return dir + "/og-project-" + hex.EncodeToString(sum[:])[:16] + ".lock"
}

// AcquireLock takes the exclusive lock at path, polling every poll for at most wait.
// O_CLOEXEC keeps og-remote-open and the daemon from inheriting the lock. The lock dir may be the
// shared /tmp, so O_NOFOLLOW and the owner check refuse a file another user planted there.
func AcquireLock(ctx context.Context, path string, wait, poll time.Duration) (*Lock, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0o600) //nolint:gosec // G304: path is LockPath's derived lock file, never user input
	if err != nil {
		return nil, fmt.Errorf("open lock: %w", err)
	}
	fi, err := f.Stat()
	if err == nil {
		err = checkLockFile(fi, os.Getuid())
	}
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	deadline := time.Now().Add(wait)
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return &Lock{f: f}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			_ = f.Close()
			return nil, fmt.Errorf("flock: %w", err)
		}
		if !time.Now().Add(poll).Before(deadline) {
			_ = f.Close()
			return nil, ErrLockTimeout
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, ctx.Err()
		case <-time.After(poll):
		}
	}
}

// checkLockFile refuses a lock file that is not a regular file owned by uid.
func checkLockFile(fi os.FileInfo, uid int) error {
	if !fi.Mode().IsRegular() {
		return fmt.Errorf("not a regular file (%s)", fi.Mode().Type())
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("no owner in its stat")
	}
	if int(st.Uid) != uid {
		return fmt.Errorf("owned by uid %d, not %d", st.Uid, uid)
	}
	return nil
}

// Release unlocks and closes the lock file.
func (l *Lock) Release() error {
	return l.f.Close()
}
