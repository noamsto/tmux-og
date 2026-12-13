package project

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"time"
)

var viewLockWait = 5 * time.Second

// viewLockPath is the per-server, per-hub view lock beside the tmux socket; ""
// outside tmux. $TMUX is "socket,pid,session".
func viewLockPath(getenv func(string) string, hub string) string {
	sock, _, _ := strings.Cut(getenv("TMUX"), ",")
	if sock == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(sock), "og-view-"+filepath.Base(sock)+"-"+strings.TrimPrefix(hub, "$")+".lock")
}

// lockView takes hub's view lock, waiting at most wait. The returned unlock is
// a no-op when there is no lock path.
func lockView(ctx context.Context, getenv func(string) string, hub string, wait time.Duration) (func(), error) {
	path := viewLockPath(getenv, hub)
	if path == "" {
		return func() {}, nil
	}
	l, err := AcquireLock(ctx, path, wait, 50*time.Millisecond)
	if errors.Is(err, ErrLockTimeout) {
		return nil, errors.New("og project: view busy")
	}
	if err != nil {
		return nil, err
	}
	return func() { _ = l.Release() }, nil
}
