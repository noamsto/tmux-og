package focus

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

var errNoClient = errors.New("og focus: not inside tmux ($TMUX is unset)")

// ProjectSession returns the id of the tmux session rooted at repoPath, creating a detached one when
// none exists; created reports whether it did. A session stamped with @og_project_leaf is a leaf
// view, not the project session.
func ProjectSession(ctx context.Context, d Deps, repoPath string) (id string, created bool, err error) {
	want := realPath(repoPath)
	id, names, err := findSession(ctx, d, want)
	if err != nil || id != "" {
		return id, false, err
	}
	name := sessionName(filepath.Base(repoPath))
	for n := 2; names[name]; n++ {
		name = fmt.Sprintf("%s-%d", sessionName(filepath.Base(repoPath)), n)
	}
	out, stderr, err := d.Run(ctx, "", nil, "tmux", "new-session", "-d", "-P", "-F", "#{session_id}", "-s", fmtEscape(name), "-c", fmtEscape(repoPath))
	if err != nil {
		// A concurrent placement may have created it between the list and the create.
		if id, _, lerr := findSession(ctx, d, want); lerr == nil && id != "" {
			return id, false, nil
		}
		return "", false, fmt.Errorf("og focus: tmux new-session: %w: %s", err, strings.TrimSpace(stderr))
	}
	return strings.TrimSpace(out), true, nil
}

// findSession returns the id of the non-leaf session whose path is want, or "" with the names in use.
func findSession(ctx context.Context, d Deps, want string) (string, map[string]bool, error) {
	out, stderr, err := d.Run(ctx, "", nil, "tmux", "list-sessions", "-F", "#{session_id}|#{session_path}|#{@og_project_leaf}|#{session_name}")
	if err != nil {
		return "", nil, fmt.Errorf("og focus: tmux list-sessions: %w: %s", err, strings.TrimSpace(stderr))
	}
	names := map[string]bool{}
	for line := range strings.SplitSeq(out, "\n") {
		parts := strings.SplitN(line, "|", 4)
		if len(parts) != 4 {
			continue
		}
		names[parts[3]] = true
		if parts[2] == "" && realPath(parts[1]) == want {
			return parts[0], names, nil
		}
	}
	return "", names, nil
}

// Place puts worktree's window in repo's project session. It returns "here" when the caller already
// lives in a repo-rooted session, else opens a window there, focuses it and returns "placed". "here"
// also covers no non-control client attached (none, or only a remote-bridge control client): a
// caller in a detached session keeps its window in its own session.
func Place(ctx context.Context, d Deps, repo, worktree, pane string) (string, error) {
	if !d.InTmux {
		return "", errNoClient
	}
	out, stderr, err := d.Run(ctx, "", nil, "tmux", "display-message", "-p", "-t", pane, "#{session_id}|#{session_path}")
	if err != nil {
		return "", fmt.Errorf("og focus: tmux display-message %s: %w: %s", pane, err, strings.TrimSpace(stderr))
	}
	callerSess, callerPath, _ := strings.Cut(strings.TrimSpace(out), "|")
	if realPath(callerPath) == realPath(repo) {
		return "here", nil
	}
	client, err := requireLocalClient(ctx, d, callerSess)
	if err != nil {
		if errors.Is(err, errNoLocalClient) {
			return "here", nil
		}
		return "", err
	}
	sess, created, err := ProjectSession(ctx, d, repo)
	if err != nil {
		return "", err
	}
	if callerSess == sess {
		return "here", nil
	}
	if created && realPath(worktree) == realPath(repo) {
		// The new session's first window already shows the checkout.
		_ = tmuxOK(ctx, d, "switch-client", "-c", client, "-t", sess)
		return "placed", nil
	}
	out, stderr, err = d.Run(ctx, "", nil, "tmux", "new-window", "-P", "-F", "#{window_id}", "-t", sess+":", "-c", fmtEscape(worktree))
	if err != nil {
		return "", fmt.Errorf("og focus: tmux new-window: %w: %s", err, strings.TrimSpace(stderr))
	}
	// The window exists now, so a failed switch (no client to move) must not make the
	// caller fall back and open a second one.
	_ = tmuxOK(ctx, d, "switch-client", "-c", client, "-t", strings.TrimSpace(out))
	return "placed", nil
}

var errNoLocalClient = errors.New("no local client")

// requireLocalClient returns the name of the most recently active non-control client attached to
// sess, or errNoLocalClient when there is none: a remote-bridge control client renders the window
// the hook opens, so moving it would strand it.
func requireLocalClient(ctx context.Context, d Deps, sess string) (string, error) {
	out, stderr, err := d.Run(ctx, "", nil, "tmux", "list-clients", "-t", sess, "-F", "#{client_name}|#{client_control_mode}|#{client_activity}")
	if err != nil {
		return "", fmt.Errorf("og focus: tmux list-clients %s: %w: %s", sess, err, strings.TrimSpace(stderr))
	}
	var best string
	var bestAct int64 = -1
	for line := range strings.SplitSeq(out, "\n") {
		name, rest, _ := strings.Cut(strings.TrimSpace(line), "|")
		ctl, act, _ := strings.Cut(rest, "|")
		if ctl != "0" {
			continue
		}
		n, _ := strconv.ParseInt(act, 10, 64)
		if n > bestAct {
			best, bestAct = name, n
		}
	}
	if bestAct < 0 {
		return "", errNoLocalClient
	}
	return best, nil
}

// fmtEscape protects a value tmux format-expands (new-session -s/-c, new-window -c).
func fmtEscape(s string) string { return strings.ReplaceAll(s, "#", "##") }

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
