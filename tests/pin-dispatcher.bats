#!/usr/bin/env bats
# Live proof for #1470: the gated [50] window hooks of the real generated config
# keep the stamped dispatcher window first. The test writes what the crew
# launcher writes (pane option @crew_role) and waits for the client-independent
# tmux-update-icons sweep to stamp @window_dispatcher_role; every move after
# that is the hooks' doing.

setup() {
	TMUX_BIN="${TMUX_BIN:?set TMUX_BIN to the built wrapper}"

	TEST_HOME="$BATS_TEST_TMPDIR/home"
	mkdir -p "$TEST_HOME"
	export HOME="$TEST_HOME"
	export XDG_CACHE_HOME="$TEST_HOME/.cache"
	export XDG_CONFIG_HOME="$TEST_HOME/.config"
	export XDG_STATE_HOME="$TEST_HOME/.local/state"
	export XDG_DATA_HOME="$TEST_HOME/.local/share"
	export TERM=xterm-256color
	unset TMUX

	# The server's other monitor hooks write under these dirs, whose defaults
	# are the real /tmp trees.
	export CLAUDE_STATUS_DIR="$BATS_TEST_TMPDIR/claude-status"
	export OG_ENRICH_CACHE_DIR="$BATS_TEST_TMPDIR/og-pr"
	export OG_ENRICH_LOCK_DIR="$BATS_TEST_TMPDIR/og-enrich-lock"
	# shellcheck disable=SC2174  # only the root itself must be owner-only
	mkdir -p -m 700 "$CLAUDE_STATUS_DIR"
	mkdir -p "$CLAUDE_STATUS_DIR"/{panes,screen,interrupt,tasks,issues,watchers}

	TMPDIR_PD="$(mktemp -d /tmp/ogpd.XXXXXX)"
	export TMPDIR="$TMPDIR_PD"
}

teardown() {
	tm kill-server 2>/dev/null || true
	[ -n "${TMPDIR_PD:-}" ] && rm -rf "$TMPDIR_PD"
	return 0
}

tm() {
	TMUX_TMPDIR="$TMPDIR_PD" timeout --foreground 30s "$TMUX_BIN" -L pd "$@"
}

wait_for() {
	local deadline=$((SECONDS + $1))
	shift
	while :; do
		"$@" && return 0
		((SECONDS < deadline)) || return 1
		sleep 0.1
	done
}

# first_is WINDOW-ID -- the window at the session's base-index is WINDOW-ID.
first_is() {
	[ "$(tm list-windows -t main -F '#{window_id}' | head -n 1)" = "$1" ]
}
# contiguous -- the session's window indices run base-index, base-index+1, ...
contiguous() {
	local base i=0 idx
	base="$(tm show-options -gqv base-index)"
	while read -r idx; do
		[ "$idx" -eq $((base + i)) ] || return 1
		i=$((i + 1))
	done < <(tm list-windows -t main -F '#{window_index}')
}
cur_id() { tm display-message -p -t main '#{window_id}'; }
stamped() { [ -n "$(tm show-options -wqv -t "$DISP" @window_dispatcher_role 2>/dev/null)" ]; }

start() {
	tm new-session -d -s main -x 80 -y 24
	DISP="$(tm display-message -p -t main '#{window_id}')"
	tm set-option -p -t "$DISP" @crew_role super
	wait_for 30 stamped
}

@test "a worker created before the dispatcher is overtaken by the dispatcher" {
	start
	local w
	for _ in 1 2 3; do
		w="$(tm new-window -d -b -P -F '#{window_id}' -t "$DISP")"
		wait_for 10 first_is "$DISP"
	done
	first_is "$DISP"
	[ "$(cur_id)" = "$DISP" ]
	wait_for 10 contiguous
	contiguous
	[ "$(tm list-windows -t main | wc -l)" -eq 4 ]
	[ -n "$w" ]
}

@test "killing a worker with renumber-windows on keeps the dispatcher first" {
	start
	local w other
	tm set-option -g @og_pin_dispatcher off
	w="$(tm new-window -d -b -P -F '#{window_id}' -t "$DISP")"
	other="$(tm new-window -d -P -F '#{window_id}' -t main)"
	tm set-option -gu @og_pin_dispatcher
	first_is "$w"
	tm kill-window -t "$other"
	wait_for 10 first_is "$DISP"
	first_is "$DISP"
	wait_for 10 contiguous
	contiguous
}

@test "moving a worker before the dispatcher re-pins it" {
	start
	local w cur
	w="$(tm new-window -d -P -F '#{window_id}' -t main)"
	cur="$(tm new-window -d -P -F '#{window_id}' -t main)"
	tm select-window -t "$cur"
	tm move-window -d -b -s "$w" -t "$DISP"
	wait_for 10 first_is "$DISP"
	first_is "$DISP"
	[ "$(cur_id)" = "$cur" ]
	wait_for 10 contiguous
	contiguous
}

@test "swapping the dispatcher away re-pins it" {
	start
	local w
	w="$(tm new-window -d -P -F '#{window_id}' -t main)"
	tm swap-window -d -s "$w" -t "$DISP"
	wait_for 10 first_is "$DISP"
	first_is "$DISP"
}

@test "@og_pin_dispatcher off leaves the dispatcher where it is" {
	start
	tm set-option -g @og_pin_dispatcher off
	local w
	w="$(tm new-window -d -b -P -F '#{window_id}' -t "$DISP")"
	sleep 2
	first_is "$w"
	tm set-option -gu @og_pin_dispatcher
}
