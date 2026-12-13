package project

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func tmuxEnv(tmux string) func(string) string {
	return func(k string) string {
		if k == "TMUX" {
			return tmux
		}
		return ""
	}
}

func TestViewLockPath(t *testing.T) {
	if got := viewLockPath(tmuxEnv("/tmp/x/tmux-1000/default,123,4"), "$7"); got != "/tmp/x/tmux-1000/og-view-default-7.lock" {
		t.Errorf("viewLockPath = %q", got)
	}
	if got := viewLockPath(tmuxEnv(""), "$7"); got != "" {
		t.Errorf("viewLockPath without TMUX = %q, want none", got)
	}
}

func TestViewLockExclusive(t *testing.T) {
	dir := t.TempDir()
	getenv := tmuxEnv(dir + "/default,123,4")
	ctx := context.Background()
	unlock, err := lockView(ctx, getenv, "$7", time.Second)
	if err != nil {
		t.Fatalf("first lockView: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "og-view-default-7.lock")); err != nil {
		t.Fatalf("lock file: %v", err)
	}
	if _, err := lockView(ctx, getenv, "$7", 200*time.Millisecond); err == nil || !strings.Contains(err.Error(), "view busy") {
		t.Fatalf("second lockView err = %v, want view busy", err)
	}
	other, err := lockView(ctx, getenv, "$8", 200*time.Millisecond)
	if err != nil {
		t.Fatalf("another hub's lockView: %v", err)
	}
	other()
	unlock()
	again, err := lockView(ctx, getenv, "$7", 200*time.Millisecond)
	if err != nil {
		t.Fatalf("lockView after release: %v", err)
	}
	again()
}

func TestViewLockNoTmux(t *testing.T) {
	unlock, err := lockView(context.Background(), tmuxEnv(""), "$7", time.Second)
	if err != nil {
		t.Fatalf("lockView without TMUX: %v", err)
	}
	unlock()
}
