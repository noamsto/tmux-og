package focus

import (
	"context"
	"fmt"
	"regexp"
	"strings"
)

// Agent guards in worktrunk's hook would otherwise swallow an explicit focus.
var agentEnv = []string{"CLAUDECODE", "CURSOR_AGENT", "PI_CODING_AGENT"}

var jumpLine = regexp.MustCompile(`jump: ! tmux switch-client -t (%\d+)$`)

// Focus brings ref (a branch, "pr:N", or "" for the project session) of the checkout into view.
func Focus(ctx context.Context, d Deps, checkout, ref string) error {
	if ref == "" {
		if !d.InTmux {
			return errNoClient
		}
		sess, err := ProjectSession(ctx, d, checkout)
		if err != nil {
			return err
		}
		return tmuxOK(ctx, d, "switch-client", "-t", sess)
	}
	if !strings.HasPrefix(ref, "pr:") {
		if pane := workerPane(ctx, d, checkout, ref); pane != "" {
			if !d.InTmux {
				return errNoClient
			}
			return focusPane(ctx, d, pane)
		}
	}
	if err := d.Foreground(ctx, "", agentEnv, "wt", "-C", checkout, "switch", "--no-cd", ref); err != nil {
		return fmt.Errorf("og focus: wt switch %s: %w", ref, err)
	}
	return nil
}

// workerPane is the live pane of branch's crew worker, or "" when there is none.
func workerPane(ctx context.Context, d Deps, checkout, branch string) string {
	out, _, err := d.Run(ctx, checkout, nil, "crew", "where", branch)
	if err != nil {
		return ""
	}
	pane := ""
	for line := range strings.SplitSeq(out, "\n") {
		if m := jumpLine.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
			pane = m[1]
			break
		}
	}
	if pane == "" {
		return ""
	}
	if _, _, err := d.Run(ctx, "", nil, "tmux", "display-message", "-p", "-t", pane, "#{pane_id}"); err != nil {
		return ""
	}
	return pane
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
