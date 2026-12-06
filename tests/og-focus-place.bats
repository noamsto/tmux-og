#!/usr/bin/env bats
# shellcheck disable=SC2030,SC2031 # bats @test blocks run in subshells; the reassignments are intentional
# `og-focus-bin place` against a real, private tmux server: where a new worktree
# window lands. A pty-backed non-control client is attached to `caller`, since
# place answers `here` when only control-mode (bridge) clients are attached.

setup() {
	[[ -n ${OG_FOCUS_BIN:-} ]] || {
		echo "OG_FOCUS_BIN must name the branch's og-focus-bin" >&2
		return 1
	}
	TMPD=$(cd -P "$BATS_TEST_TMPDIR" && pwd)
	export HOME="$TMPD/home" XDG_CACHE_HOME="$TMPD/cache" TMUX_TMPDIR="$TMPD/tmux"
	mkdir -p "$HOME" "$XDG_CACHE_HOME" "$TMUX_TMPDIR"
	unset TMUX
	REPO="$TMPD/proj"
	WT="$TMPD/proj-wt"
	mkdir -p "$REPO" "$WT" "$TMPD/other"
	T=(tmux -L og-focus-place)
	"${T[@]}" -f /dev/null new-session -d -s caller -c "$TMPD/other"
	SOCK=$("${T[@]}" display-message -p '#{socket_path}')
	PANE=$("${T[@]}" display-message -p -t caller '#{pane_id}')
	export TMUX="$SOCK,0,0"
	# script exits on stdin EOF, so keep stdin open for the life of the test
	(
		exec 3>&-
		sleep 30 | TMUX="" TERM=xterm script -qc "tmux -L og-focus-place attach -t caller" /dev/null
	) >/dev/null 2>&1 &
	CLIENT_PID=$!
	for _ in $(seq 50); do
		[[ -n $("${T[@]}" list-clients -F '#{client_control_mode}' 2>/dev/null) ]] && break
		sleep 0.1
	done
	[[ -n $("${T[@]}" list-clients -F x) ]] || {
		echo "client never attached" >&2
		return 1
	}
}

teardown() {
	for pid in ${CLIENT_PID:-} ${CTL_PID:-}; do
		pkill -P "$pid" 2>/dev/null || true
		kill "$pid" 2>/dev/null || true
	done
	"${T[@]}" kill-server 2>/dev/null || true
}

sessions() { "${T[@]}" list-sessions -F '#{session_name}|#{session_path}'; }

@test "creates the missing project session on the main checkout and lands there" {
	run "$OG_FOCUS_BIN" place --repo "$REPO" --worktree "$WT" --pane "$PANE"
	[ "$status" -eq 0 ]
	[ "$output" = placed ]
	sessions | grep -qxF "proj|$REPO"
	# the new window is in the project session, not the caller's
	[ "$("${T[@]}" list-windows -t caller | wc -l)" -eq 1 ]
	"${T[@]}" list-panes -s -t proj -F '#{pane_current_path}' | grep -qxF "$WT"
}

@test "reuses an existing project session instead of creating another" {
	"${T[@]}" new-session -d -s proj -c "$REPO"
	run "$OG_FOCUS_BIN" place --repo "$REPO" --worktree "$WT" --pane "$PANE"
	[ "$output" = placed ]
	[ "$(sessions | grep -c "$REPO")" -eq 1 ]
	[ "$("${T[@]}" list-windows -t proj | wc -l)" -eq 2 ]
}

@test "a non-project session holding the name gets the project a suffixed one" {
	"${T[@]}" new-session -d -s proj -c "$TMPD/other"
	run "$OG_FOCUS_BIN" place --repo "$REPO" --worktree "$WT" --pane "$PANE"
	[ "$output" = placed ]
	sessions | grep -qxF "proj-2|$REPO"
	[ "$("${T[@]}" list-windows -t proj | wc -l)" -eq 1 ]
}

@test "the caller already in the project session is left to the hook" {
	"${T[@]}" new-session -d -s proj -c "$REPO"
	PANE=$("${T[@]}" display-message -p -t proj '#{pane_id}')
	run "$OG_FOCUS_BIN" place --repo "$REPO" --worktree "$WT" --pane "$PANE"
	[ "$status" -eq 0 ]
	[ "$output" = here ]
	[ "$("${T[@]}" list-windows -t proj | wc -l)" -eq 1 ]
}

@test "worktree == repo creates the session without a second window" {
	run "$OG_FOCUS_BIN" place --repo "$REPO" --worktree "$REPO" --pane "$PANE"
	[ "$status" -eq 0 ]
	[ "$output" = placed ]
	sessions | grep -qxF "proj|$REPO"
	[ "$("${T[@]}" list-windows -t proj | wc -l)" -eq 1 ]
}

@test "a leaf-stamped session rooted at the repo is skipped" {
	"${T[@]}" new-session -d -s leafy -c "$REPO"
	"${T[@]}" set-option -t leafy @og_project_leaf k
	run "$OG_FOCUS_BIN" place --repo "$REPO" --worktree "$WT" --pane "$PANE"
	[ "$output" = placed ]
	sessions | grep -qxF "proj|$REPO"
	[ "$("${T[@]}" list-windows -t leafy | wc -l)" -eq 1 ]
}

@test "a caller in a different session rooted at the repo gets here" {
	"${T[@]}" new-session -d -s elsewhere -c "$REPO"
	PANE=$("${T[@]}" display-message -p -t elsewhere '#{pane_id}')
	run "$OG_FOCUS_BIN" place --repo "$REPO" --worktree "$WT" --pane "$PANE"
	[ "$status" -eq 0 ]
	[ "$output" = here ]
	[ "$(sessions | wc -l)" -eq 2 ]
}

@test "a caller session with only a control client gets here, creating nothing" {
	"${T[@]}" detach-client -s caller
	"${T[@]}" new-session -d -s ctl -c "$TMPD/other"
	PANE=$("${T[@]}" display-message -p -t ctl '#{pane_id}')
	(
		exec 3>&-
		sleep 5 | "${T[@]}" -C attach -t ctl
	) >/dev/null 2>&1 &
	CTL_PID=$!
	for _ in $(seq 50); do
		[[ $("${T[@]}" list-clients -t ctl -F '#{client_control_mode}') == 1 ]] && break
		sleep 0.1
	done
	run "$OG_FOCUS_BIN" place --repo "$REPO" --worktree "$WT" --pane "$PANE"
	[ "$status" -eq 0 ]
	[ "$output" = here ]
	[ "$(sessions | wc -l)" -eq 2 ]
}
