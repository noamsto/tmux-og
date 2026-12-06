#!/usr/bin/env bats
# shellcheck disable=SC2016 # the #{...} formats are literal tmux formats
# Live proof for #1422: the generated Ctrl-h/j/k/l binds against real floats on
# a config-less scratch server. A tool float (@og_tool_float) keeps focus even
# when a strip of a tile shows past its edge, and never hands off to kitty; an
# unmarked float still exits to the visible tile (#1189). Needs a tmux with
# floating panes (mkTmux) and CONF, the generated tmux.conf.

setup() {
	OG_TMUX_DIR="$(mktemp -d /tmp/og-tfn.XXXXXX)"
	export TMUX_TMPDIR="$OG_TMUX_DIR"
	export XDG_DATA_HOME="$OG_TMUX_DIR/data"
	export CLAUDE_STATUS_DIR="$OG_TMUX_DIR/claude-status"
	mkdir -p "$CLAUDE_STATUS_DIR" "$XDG_DATA_HOME" "$OG_TMUX_DIR/bin"
	unset TMUX
	OG_TEST_ISOLATED=1
	command -v tmux >/dev/null || skip "tmux not on PATH"
	[ -n "${CONF:-}" ] || skip "CONF (generated tmux.conf) not set"
	REAL_TMUX="$(command -v tmux)"

	local root
	root="$(dirname "$BATS_TEST_DIRNAME")/scripts"
	# The real nav script, so an unmarked float proves the unchanged exit path.
	sed "s|@lib_float_cover@|$root/lib-float-cover.sh|" "$root/tmux-smart-nav.sh" >"$OG_TMUX_DIR/nav.sh"
	printf '#!%s\nexec %s "%s" "$@"\n' "$(command -v bash)" "$(command -v bash)" "$OG_TMUX_DIR/nav.sh" >"$OG_TMUX_DIR/bin/tmux-smart-nav"
	printf '#!%s\nexec "%s" -L probe "$@"\n' "$(command -v bash)" "$REAL_TMUX" >"$OG_TMUX_DIR/bin/tmux"
	# A kitty hand-off is recorded, never performed.
	printf '#!%s\necho "$*" >>"%s/kitty.log"\n' "$(command -v bash)" "$OG_TMUX_DIR" >"$OG_TMUX_DIR/bin/kitty"
	chmod +x "$OG_TMUX_DIR/bin/"*
	export PATH="$OG_TMUX_DIR/bin:$PATH"
	export KITTY_LISTEN_ON=unix:/nonexistent
	# The generated conf's own is_vim line and nav binds, nothing else.
	grep -E "^is_vim=|^bind-key -N 'Navigate (left|down|up|right)' -n C-[hjkl] " "$CONF" >"$OG_TMUX_DIR/nav.conf"
	[ "$(grep -c '^bind-key' "$OG_TMUX_DIR/nav.conf")" -eq 4 ]

	t -f /dev/null new-session -d -s S -x 100 -y 40
	t source-file "$OG_TMUX_DIR/nav.conf"
	WIN="$(t display-message -p -t S '#{window_id}')"
	LEFT="$(t display-message -p -t S '#{pane_id}')"
}

teardown() {
	[[ -n ${OG_TEST_ISOLATED:-} ]] || return 0
	t kill-server 2>/dev/null || true
	[ -n "${OG_TMUX_DIR:-}" ] && rm -rf "$OG_TMUX_DIR"
	return 0
}

t() { timeout --foreground 30s "$REAL_TMUX" -L probe "$@"; }

# Side-by-side tiles (h/l) or stacked tiles (j/k), then a focused 50% float
# leaving a 25-column / 10-row strip of tile on every side.
make_float() {
	if [ "$1" = h ]; then
		RIGHT="$(t split-window -h -d -P -F '#{pane_id}' -t "$LEFT")"
	else
		RIGHT="$(t split-window -v -d -P -F '#{pane_id}' -t "$LEFT")"
	fi
	if ! FLOAT="$(t new-pane -P -F '#{pane_id}' -t "$WIN" -x 50% -y 50% -X 25% -Y 25% -B heavy 'sleep 600' 2>/dev/null)"; then
		skip "this tmux cannot create a floating pane"
	fi
	t select-pane -t "$FLOAT"
}

# press KEY: run the root-table bind's command as the focused pane.
press() {
	t list-keys -T root "$1" | sed "s/^bind-key  *-T root $1 //" >"$OG_TMUX_DIR/cmd.conf"
	t source-file "$OG_TMUX_DIR/cmd.conf"
	# run-shell is asynchronous: a move needs wait_active, a stay needs this pause.
	sleep 0.5
}

active() { t display-message -p -t "$WIN" '#{pane_id}'; }

# wait_active PANE: poll (10 s deadline) until PANE is focused.
wait_active() {
	local i
	for ((i = 0; i < 100; i++)); do
		[ "$(active)" = "$1" ] && return 0
		sleep 0.1
	done
	return 1
}

@test "a marked tool float keeps focus on every Ctrl-hjkl, no kitty hand-off" {
	make_float h
	t set-option -p -t "$FLOAT" @og_tool_float 1
	press C-h
	[ "$(active)" = "$FLOAT" ]
	press C-l
	[ "$(active)" = "$FLOAT" ]
	[ ! -e "$OG_TMUX_DIR/kitty.log" ]
	t kill-pane -t "$RIGHT"
	t kill-pane -t "$FLOAT"
	make_float v
	t set-option -p -t "$FLOAT" @og_tool_float 1
	press C-k
	[ "$(active)" = "$FLOAT" ]
	press C-j
	[ "$(active)" = "$FLOAT" ]
	[ ! -e "$OG_TMUX_DIR/kitty.log" ]
}

@test "a mirrored tool float (@bridge_tool_float only) keeps focus on every Ctrl-hjkl" {
	make_float h
	t set-option -p -t "$FLOAT" @bridge_tool_float 1
	press C-h
	[ "$(active)" = "$FLOAT" ]
	press C-l
	[ "$(active)" = "$FLOAT" ]
	[ ! -e "$OG_TMUX_DIR/kitty.log" ]
	t kill-pane -t "$RIGHT"
	t kill-pane -t "$FLOAT"
	make_float v
	t set-option -p -t "$FLOAT" @bridge_tool_float 1
	press C-k
	[ "$(active)" = "$FLOAT" ]
	press C-j
	[ "$(active)" = "$FLOAT" ]
	[ ! -e "$OG_TMUX_DIR/kitty.log" ]
}

@test "an unmarked float still exits to the tile visible beside it" {
	make_float h
	press C-h
	wait_active "$LEFT"
	t select-pane -t "$FLOAT"
	press C-l
	wait_active "$RIGHT"
}

@test "an unmarked float exits through a visible strip vertically" {
	make_float v
	press C-k
	wait_active "$LEFT"
	t select-pane -t "$FLOAT"
	press C-j
	wait_active "$RIGHT"
}

@test "a tile still enters a float, marked or not" {
	make_float h
	t set-option -p -t "$FLOAT" @og_tool_float 1
	t select-pane -t "$LEFT"
	press C-l
	wait_active "$FLOAT"
}
