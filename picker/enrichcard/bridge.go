package main

// resolve picks the effective winState for a window: the local values
// unchanged, or — in a mirror — the bridge values with NO fallback to the
// local names.
//
// The missing fallback is the point, not an omission. A mirror window's
// @issue_*/@pr_*/@branch/@worktree/@git_root were stamped by the local
// after-new-window hook against whatever cwd launched the bridge, so they can
// describe an entirely different repo on a different host. A remote that
// stamps nothing therefore resolves to an empty winState, which renders as
// "no issue / no PR". Same semantics as bridgeOpt in config/tmux.conf.nix.
func resolve(o winOpts) winState {
	if !o.mirror {
		return o.local
	}
	w := o.bridge
	// Always local, in both modes: the agent's task, age and status icon come
	// from the claude-status files and the @window_* stamps agentShipper
	// writes under the LOCAL pane id. Crew and repo are bridge-shipped.
	w.task, w.claudeAgo, w.agentIcon = o.local.task, o.local.claudeAgo, o.local.agentIcon
	return w
}
