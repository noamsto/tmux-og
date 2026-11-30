package project

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"
)

func TestLockSecondAcquireTimesOutThenSucceedsAfterRelease(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.lock")
	ctx := context.Background()

	first, err := AcquireLock(ctx, path, time.Second, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("first acquire: %v", err)
	}
	if _, err := AcquireLock(ctx, path, 50*time.Millisecond, 5*time.Millisecond); !errors.Is(err, ErrLockTimeout) {
		t.Fatalf("second acquire err = %v, want ErrLockTimeout", err)
	}
	if err := first.Release(); err != nil {
		t.Fatalf("release: %v", err)
	}
	second, err := AcquireLock(ctx, path, time.Second, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("acquire after release: %v", err)
	}
	if err := second.Release(); err != nil {
		t.Fatalf("release second: %v", err)
	}
}

func TestLockCancelledContext(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.lock")
	held, err := AcquireLock(context.Background(), path, time.Second, 5*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = held.Release() }()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := AcquireLock(ctx, path, time.Second, 5*time.Millisecond); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestLockPathEnvOrder(t *testing.T) {
	env := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	cases := []struct {
		name string
		env  map[string]string
		dir  string
	}{
		{"tmux tmpdir wins", map[string]string{"TMUX_TMPDIR": "/a", "XDG_RUNTIME_DIR": "/b"}, "/a"},
		{"xdg runtime next", map[string]string{"XDG_RUNTIME_DIR": "/b"}, "/b"},
		{"tmp fallback", map[string]string{}, "/tmp"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := LockPath("github.com/o/r", env(tc.env))
			if filepath.Dir(got) != tc.dir {
				t.Fatalf("LockPath dir = %q, want %q", filepath.Dir(got), tc.dir)
			}
		})
	}

	getenv := env(map[string]string{"TMUX_TMPDIR": "/a"})
	p1, p2 := LockPath("k1", getenv), LockPath("k2", getenv)
	if p1 == p2 {
		t.Fatalf("two keys share a lock path %q", p1)
	}
	if p1 != LockPath("k1", getenv) {
		t.Fatal("LockPath is not deterministic")
	}
}

func TestLockRefusesSymlink(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "k.lock")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if l, err := AcquireLock(context.Background(), path, time.Second, 5*time.Millisecond); err == nil {
		_ = l.Release()
		t.Fatal("AcquireLock followed a symlink at the lock path")
	}
}

func TestLockAcceptsExistingRegularFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "k.lock")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	l, err := AcquireLock(context.Background(), path, time.Second, 5*time.Millisecond)
	if err != nil {
		t.Fatalf("AcquireLock on a regular file: %v", err)
	}
	if err := l.Release(); err != nil {
		t.Fatalf("release: %v", err)
	}
}

// fakeStat is an os.FileInfo carrying a chosen mode and owner.
type fakeStat struct {
	os.FileInfo
	mode os.FileMode
	uid  uint32
}

func (f fakeStat) Mode() os.FileMode { return f.mode }
func (f fakeStat) Sys() any          { return &syscall.Stat_t{Uid: f.uid} }

func TestLockCheckFileOwnerAndType(t *testing.T) {
	cases := []struct {
		name string
		fi   fakeStat
		ok   bool
	}{
		{"own regular file", fakeStat{mode: 0o600, uid: 1000}, true},
		{"other owner", fakeStat{mode: 0o600, uid: 1001}, false},
		{"root owner", fakeStat{mode: 0o600, uid: 0}, false},
		{"directory", fakeStat{mode: os.ModeDir | 0o700, uid: 1000}, false},
		{"fifo", fakeStat{mode: os.ModeNamedPipe | 0o600, uid: 1000}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := checkLockFile(tc.fi, 1000); (err == nil) != tc.ok {
				t.Errorf("checkLockFile = %v, want ok %v", err, tc.ok)
			}
		})
	}
}

func TestAcquireLockRefusesNonRegularFile(t *testing.T) {
	// O_RDWR on a FIFO does not block on Linux; other kernels leave it undefined.
	if runtime.GOOS != "linux" {
		t.Skip("O_RDWR open of a FIFO is only defined not to block on Linux")
	}
	path := filepath.Join(t.TempDir(), "k.lock")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := AcquireLock(context.Background(), path, 50*time.Millisecond, 5*time.Millisecond); err == nil {
		t.Fatal("AcquireLock on a FIFO succeeded, want a not-a-regular-file error")
	}
}
