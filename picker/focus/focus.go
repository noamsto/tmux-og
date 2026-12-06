package focus

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

// Agent guards in worktrunk's hook would otherwise swallow an explicit focus.
var agentEnv = []string{"CLAUDECODE", "CURSOR_AGENT", "PI_CODING_AGENT"}

var (
	jumpLine       = regexp.MustCompile(`jump: ! tmux switch-client -t (%\d+)$`)
	remoteJumpLine = regexp.MustCompile(`jump: ! tmux switch-client -t (%\d+) \[host ([^\]]+)\]$`)
)

// Focus brings ref (a branch, "pr:N", or "" for the project session) of the checkout into view.
func Focus(ctx context.Context, d Deps, checkout, ref string) error {
	if strings.HasPrefix(ref, "-") {
		return fmt.Errorf("og focus: invalid ref %q", ref)
	}
	if !d.InTmux {
		return errNoClient
	}
	if ref == "" {
		sess, _, err := ProjectSession(ctx, d, checkout)
		if err != nil {
			return err
		}
		return tmuxOK(ctx, d, "switch-client", "-t", sess)
	}
	if !strings.HasPrefix(ref, "pr:") {
		pane, err := workerPane(ctx, d, checkout, ref)
		if err != nil {
			return err
		}
		if pane != "" {
			return focusPane(ctx, d, pane)
		}
	}
	if err := d.Foreground(ctx, "", agentEnv, "wt", "-C", checkout, "switch", "--no-cd", ref); err != nil {
		return fmt.Errorf("og focus: wt switch %s: %w", ref, err)
	}
	return nil
}

// crewTarget is the pane (and host, for a remote worker) `crew where` points at, or "" for none.
func crewTarget(ctx context.Context, d Deps, checkout, branch string) (pane, host string) {
	out, _, err := d.Run(ctx, checkout, nil, "crew", "where", branch)
	if err != nil {
		return "", ""
	}
	for line := range strings.SplitSeq(out, "\n") {
		line = strings.TrimSpace(line)
		if m := jumpLine.FindStringSubmatch(line); m != nil {
			return m[1], ""
		}
		if m := remoteJumpLine.FindStringSubmatch(line); m != nil {
			return m[1], m[2]
		}
	}
	return "", ""
}

// workerPane is the live pane of branch's crew worker, or "" when there is none. A worker on another
// host counts only through its local mirror window; without one it is an error, not a wt fallthrough.
func workerPane(ctx context.Context, d Deps, checkout, branch string) (string, error) {
	pane, host := crewTarget(ctx, d, checkout, branch)
	if pane == "" {
		return "", nil
	}
	live, _, err := d.Run(ctx, "", nil, "tmux", "display-message", "-p", "-t", pane, "#{pane_id}|#{@bridge_win}|#{@bridge_host}|#{@bridge_crew_branch}")
	_, bridgeWin, bridgeHost, crewBranch := splitMirror(live)
	switch {
	case host != "" && (err != nil || bridgeWin == "" || bridgeHost != host || crewBranch != branch):
		return "", fmt.Errorf("og focus: %s runs on host %s with no local mirror window", branch, host)
	case err != nil:
		pane = ""
	}
	return pane, nil
}

func splitMirror(s string) (id, win, host, branch string) {
	parts := strings.SplitN(strings.TrimSpace(s), "|", 4)
	if len(parts) != 4 {
		return "", "", "", ""
	}
	return parts[0], parts[1], parts[2], parts[3]
}

func focusPane(ctx context.Context, d Deps, pane string) error {
	out, stderr, err := d.Run(ctx, "", nil, "tmux", "display-message", "-p", "-t", pane, "#{session_id}|#{window_id}")
	if err != nil {
		return fmt.Errorf("og focus: tmux display-message %s: %w: %s", pane, err, strings.TrimSpace(stderr))
	}
	sess, win, ok := strings.Cut(strings.TrimSpace(out), "|")
	if !ok {
		return fmt.Errorf("og focus: unexpected tmux answer %q for %s", out, pane)
	}
	for _, args := range [][]string{
		{"switch-client", "-t", sess},
		{"select-window", "-t", win},
		{"select-pane", "-t", pane},
	} {
		if err := tmuxOK(ctx, d, args[0], args[1:]...); err != nil {
			return err
		}
	}
	return nil
}
