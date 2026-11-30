package project

import (
	"context"
	"errors"
	"path/filepath"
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
