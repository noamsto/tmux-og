#!/usr/bin/env bats
# Live proof for #1353: the SHIPPED wrapper (default window-list placement, left)
# loads the %if-gated side-status block on a real server. Asserts the value of
# each global option the block sets (width, style, format), so an upstream
# rename of any of them, which would reject its `set -g` line while the %if on
# side-status itself still passed, fails here. The format is matched on
# @window_label_id because tmux-next ships a non-empty stock default.

setup() {
	TMUX_BIN="${TMUX_BIN:?set TMUX_BIN to the built wrapper}"
	SOCKET="og-sidebar-${BATS_TEST_NUMBER}-$$"
	TEST_HOME="$BATS_TEST_TMPDIR/home"
	mkdir -p "$TEST_HOME"
	export HOME="$TEST_HOME"
	export XDG_CACHE_HOME="$TEST_HOME/.cache"
	export XDG_CONFIG_HOME="$TEST_HOME/.config"
	export XDG_STATE_HOME="$TEST_HOME/.local/state"
	export XDG_DATA_HOME="$TEST_HOME/.local/share"
	export TERM=xterm-256color
	# The monitor hooks and reflow fire inside this server and reach functions
	# that delete files under these dirs, whose defaults are real /tmp trees (#603).
	export CLAUDE_STATUS_DIR="$BATS_TEST_TMPDIR/claude-status"
	export OG_ENRICH_CACHE_DIR="$BATS_TEST_TMPDIR/og-pr"
	export OG_ENRICH_LOCK_DIR="$BATS_TEST_TMPDIR/og-enrich-lock"
	# shellcheck disable=SC2174  # only the root itself must be owner-only
	mkdir -p -m 700 "$CLAUDE_STATUS_DIR"
	unset TMUX

	t new-session -d -s s -x 100 -y 40 -c "$PWD"
}

teardown() {
	t kill-server 2>/dev/null || true
}

t() {
	timeout --foreground 30s "$TMUX_BIN" -L "$SOCKET" "$@"
}

@test "the shipped config's sidebar block is accepted, and reflow applies it" {
	for _ in {1..50}; do
		[ -n "$(t show -gv @reflow_bin 2>/dev/null)" ] && break
		sleep 0.1
	done
	[ "$(t show -gv @og_side_status)" = left ]
	[ "$(t show -gv side-status-width)" = 36 ]
	[ "$(t show -gv side-status-style)" = 'bg=#{@thm_bg}' ]
	[[ $(t show -gv side-status-format) == *'#{W:'*'@window_label_id'* ]]

	reflow=$(t show -gv @reflow_bin)
	t set-option -u -t s side-status
	[ -z "$(t show -v -t s side-status)" ]
	t run-shell "$reflow s 100 --force"
	[ "$(t show -v -t s side-status)" = left ]
}
