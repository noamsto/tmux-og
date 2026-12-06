package focus

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

var errNoClient = errors.New("og focus: not inside tmux ($TMUX is unset)")

// ProjectSession returns the id of the tmux session rooted at repoPath, creating a detached one when
// none exists.
func ProjectSession(ctx context.Context, d Deps, repoPath string) (string, error) {
	out, stderr, err := d.Run(ctx, "", nil, "tmux", "list-sessions", "-F", "#{session_id}|#{session_path}|#{session_name}")
	if err != nil {
		return "", fmt.Errorf("og focus: tmux list-sessions: %w: %s", err, strings.TrimSpace(stderr))
	}
	want := realPath(repoPath)
	names := map[string]bool{}
	for line := range strings.SplitSeq(out, "\n") {
		parts := strings.SplitN(line, "|", 3)
		if len(parts) != 3 {
			continue
		}
		if realPath(parts[1]) == want {
			return parts[0], nil
		}
		names[parts[2]] = true
	}
	name := sessionName(filepath.Base(repoPath))
	for n := 2; names[name]; n++ {
		name = fmt.Sprintf("%s-%d", sessionName(filepath.Base(repoPath)), n)
	}
	out, stderr, err = d.Run(ctx, "", nil, "tmux", "new-session", "-d", "-P", "-F", "#{session_id}", "-s", name, "-c", repoPath)
	if err != nil {
		return "", fmt.Errorf("og focus: tmux new-session: %w: %s", err, strings.TrimSpace(stderr))
	}
	return strings.TrimSpace(out), nil
}

// Place puts worktree's window in repo's project session. It returns "here" when pane already lives
// in that session, else opens a window there, focuses it and returns "placed".
func Place(ctx context.Context, d Deps, repo, worktree, pane string) (string, error) {
	if !d.InTmux {
		return "", errNoClient
	}
	sess, err := ProjectSession(ctx, d, repo)
	if err != nil {
		return "", err
	}
	out, stderr, err := d.Run(ctx, "", nil, "tmux", "display-message", "-p", "-t", pane, "#{session_id}")
	if err != nil {
		return "", fmt.Errorf("og focus: tmux display-message %s: %w: %s", pane, err, strings.TrimSpace(stderr))
	}
	if strings.TrimSpace(out) == sess {
		return "here", nil
	}
	out, stderr, err = d.Run(ctx, "", nil, "tmux", "new-window", "-P", "-F", "#{window_id}", "-t", sess+":", "-c", worktree)
	if err != nil {
		return "", fmt.Errorf("og focus: tmux new-window: %w: %s", err, strings.TrimSpace(stderr))
	}
	// The window exists now, so a failed switch (no client to move) must not make the
	// caller fall back and open a second one.
	_ = tmuxOK(ctx, d, "switch-client", "-t", strings.TrimSpace(out))
	return "placed", nil
}

// sessionName applies tmux's own rewrite of characters it refuses in a session name.
func sessionName(s string) string {
	return strings.NewReplacer(".", "_", ":", "_").Replace(s)
}

func realPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

func tmuxOK(ctx context.Context, d Deps, verb string, args ...string) error {
	_, stderr, err := d.Run(ctx, "", nil, append([]string{"tmux", verb}, args...)...)
	if err != nil {
		return fmt.Errorf("og focus: tmux %s: %w: %s", verb, err, strings.TrimSpace(stderr))
	}
	return nil
}
