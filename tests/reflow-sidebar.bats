#!/usr/bin/env bats
# shellcheck disable=SC2016 # the #{...} formats are literal tmux formats
# Sidebar mode of tmux-reflow-windows: with the generator's global
# @og_side_status marker set to left|right the window list lives in side-status,
# so reflow keeps the bar at one line and owns the session's side-status; marker
# `off` and an unset marker keep the multi-row bar. Runs the real reflow and
# autofold scripts on a private, config-less server of a tmux that has
# side-status and floating panes (mkTmux), like status-autofold.bats.

setup() {
	TDIR="$BATS_TEST_TMPDIR"
	OUT="og-reflow-sidebar-out-${BATS_TEST_NUMBER}-$$"
	# Short and fixed: `tmux -L $OUT` resolves to "$TMUX_TMPDIR/tmux-<uid>/$OUT",
	# and $BATS_TEST_TMPDIR pushes that past the ~104-byte AF_UNIX socket path
	# limit (darwin build tmpdir), "File name too long".
	SOCKDIR="/tmp/og1361-$$-${BATS_TEST_NUMBER}"
	rm -rf "$SOCKDIR"
	mkdir -p "$SOCKDIR"
	export TMUX_TMPDIR="$SOCKDIR"
	export XDG_DATA_HOME="$TDIR/data"
	unset TMUX KITTY_LISTEN_ON
	export CLAUDE_STATUS_DIR="$TDIR/claude-status"
	# shellcheck disable=SC2174  # only the root itself must be owner-only
	mkdir -p -m 700 "$CLAUDE_STATUS_DIR"
	export TMPDIR="$TDIR"

	REFLOW="$TDIR/reflow.sh"
	local licons lenrich
	licons="$TDIR/lib-icons.sh"
	lenrich="$TDIR/lib-enrich.sh"
	sed -e 's/@ICON_MAP@//' -e 's/@FALLBACK_ICON@//' scripts/lib-icons.sh >"$licons"
	sed \
		-e 's/@providers@/linear github/g' \
		-e 's/@enrich_icon_linear@/L/g' -e 's/@enrich_icon_github@/G/g' -e 's/@enrich_icon_pr@/R/g' \
		-e 's/@enrich_icon_pending@/P/g' -e 's/@enrich_icon_success@/S/g' \
		-e 's/@enrich_icon_failure@/F/g' -e 's/@enrich_icon_merged@/M/g' \
		-e 's/@enrich_icon_closed@/X/g' -e 's/@enrich_icon_conflict@/C/g' \
		scripts/lib-enrich.sh >"$lenrich"
	sed \
		-e "s|@lib_icons@|$licons|g" \
		-e "s|@lib_enrich@|$lenrich|g" \
		-e "s|@lib_log@|$PWD/scripts/lib-log.sh|g" \
		-e "s|@lib_reflow@|$PWD/scripts/lib-reflow.sh|g" \
		-e 's|@MAX_ICONS@|5|g' \
		-e "1s|.*|#!$BASH|" \
		scripts/tmux-reflow-windows.sh >"$REFLOW"
	chmod +x "$REFLOW"

	AUTOFOLD="$TDIR/autofold.sh"
	sed \
		-e "s|@lib_float_cover@|$PWD/scripts/lib-float-cover.sh|" \
		-e "s|@reflow@|$REFLOW|g" \
		-e "1s|.*|#!$BASH|" \
		scripts/tmux-status-autofold.sh >"$AUTOFOLD"
	chmod +x "$AUTOFOLD"

	OG_TEST_ISOLATED=1
	command -v tmux >/dev/null || skip "tmux not on PATH"

	tmux -f /dev/null new-session -d -s S -x 100 -y 40
	[[ -n $(tmux display-message -p '#{side-status}') ]] || skip "this tmux has no side-status"
	tmux set -g base-index 0
	local v
	for v in thm_bg thm_mauve thm_subtext_0 thm_fg thm_overlay_0 thm_overlay_1 thm_peach thm_green thm_red; do
		tmux set -g "@$v" "#000000"
	done
	for _ in 1 2 3 4 5 6 7; do
		tmux new-window -d
	done
	tmux select-window -t S:0
	SID=$(tmux display-message -p -t S '#{session_id}')
	WIN=$(tmux display-message -p -t S:0 '#{window_id}')
}

teardown() {
	# bats runs teardown even after a skip in setup: only kill a server setup isolated.
	[[ -n ${OG_TEST_ISOLATED:-} ]] || return 0
	tmux -L "$OUT" kill-server 2>/dev/null || true
	tmux kill-server 2>/dev/null || true
	rm -rf "$SOCKDIR"
}

# A narrow width makes the unfolded grid need several lines.
reflow() { bash "$REFLOW" S 30 "$@" >/dev/null 2>&1; }
status_val() { tmux show -v -t S status; }
side_val() { tmux show -v -t S side-status 2>/dev/null || true; }
# The session-level override of status-format, empty when only the global applies.
session_format() { tmux show -t S status-format 2>/dev/null || true; }
key() { tmux show -v -t S @reflow_key; }
sopt() { tmux show -v -t S "$1" 2>/dev/null || true; }

# An outer server whose pane runs a real `tmux attach` so S has an attached
# client (its width gates whether tmux draws the sidebar).
outer() { tmux -L "$OUT" "$@"; }
attach_client() {
	outer new-session -d -x 200 -y 50 "env -u TMUX tmux attach -t S"
	local d=$((SECONDS + 10))
	while ((SECONDS < d)); do
		[ -n "$(tmux list-clients -t S -F '#{client_name}' 2>/dev/null)" ] && return 0
		sleep 0.1
	done
	return 1
}

@test "unset marker: multi-row bar, key is exactly N:W:H, side-status never named" {
	reflow --force
	[ "$(key)" = "8:30:0" ]
	[ "$(sopt @reflow_lines)" -ge 3 ]
	[ "$(status_val)" = "$(sopt @reflow_lines)" ]
	[ -n "$(session_format)" ]
	[ -z "$(side_val)" ]
}

@test "marker left: one status line, no session status-format, side-status left" {
	tmux set -g @og_side_status left
	reflow --force
	[ "$(status_val)" = on ]
	[ -z "$(session_format)" ]
	[ "$(sopt @reflow_lines)" = 1 ]
	[ "$(side_val)" = left ]
	[ "$(key)" = "8:30:0:left:1" ]
	# The label pipeline still runs.
	[ -n "$(tmux show -wv -t "$WIN" @window_label_short 2>/dev/null)" ]
}

@test "marker right is applied as right" {
	tmux set -g @og_side_status right
	reflow --force
	[ "$(side_val)" = right ]
	[ "$(status_val)" = on ]
}

@test "fold hides the sidebar and shows the strip; unfold restores both" {
	tmux set -g @og_side_status left
	reflow --force
	tmux set -t S @og_status_folded 1
	reflow --force
	[ "$(side_val)" = off ]
	[ "$(status_val)" = on ]
	session_format | grep -q 'status-format\[0\]'
	[ "$(sopt @reflow_lines)" = 1 ]
	tmux set -t S @og_status_folded 0
	reflow --force
	[ "$(side_val)" = left ]
	[ -z "$(session_format)" ]
}

@test "marker flipped to off: a non-forced reflow unsets side-status and restores the grid" {
	reflow --force
	want=$(status_val)
	tmux set -g @og_side_status left
	reflow
	[ "$(side_val)" = left ]
	[ "$(status_val)" = on ]
	tmux set -g @og_side_status off
	reflow
	[ -z "$(side_val)" ]
	[ "$(status_val)" = "$want" ]
	[ -n "$(session_format)" ]
	[ "$(key)" = "8:30:0:off" ]
}

@test "a marker/session divergence keeps the sidebar and clears a stale grid" {
	tmux set -g @og_side_status left
	reflow --force
	[ "$(side_val)" = left ]
	tmux set -g -u @og_side_status
	# The state an older grid pass leaves behind: the marker is gone but the
	# session still draws the sidebar, with a stale grid format and key. The
	# next non-forced reflow must miss the cache and reconcile them.
	tmux set -t S status 5
	tmux set -t S 'status-format[1]' '#[align=left] ╰─ #{W:#{window_index}}'
	tmux set -t S @reflow_key "8:30:0"
	reflow
	[ "$(side_val)" = left ]
	[ "$(status_val)" = on ]
	[ -z "$(session_format)" ]
}

@test "a client narrower than the sidebar falls back to the grid" {
	tmux set -g @og_side_status left
	tmux set -g side-status-width 250
	attach_client
	reflow --force
	[[ "$(key)" == 8:200:*:left:0 ]]
	[ "$(status_val)" != on ]
	{ [ -z "$(side_val)" ] || [ "$(side_val)" = off ]; }
}

@test "a client wider than the sidebar keeps the sidebar" {
	tmux set -g @og_side_status left
	tmux set -g side-status-width 36
	attach_client
	reflow --force
	[ "$(status_val)" = on ]
	[ "$(side_val)" = left ]
	[ -z "$(session_format)" ]
}

@test "setting the marker re-runs a non-forced reflow (key includes it)" {
	reflow --force
	[ "$(key)" = "8:30:0" ]
	[ "$(status_val)" != on ]
	tmux set -g @og_side_status left
	reflow
	[ "$(status_val)" = on ]
	[ "$(side_val)" = left ]
}

@test "an auto-owned fold is cleared in sidebar mode, a manual one stands" {
	tmux set -g @og_side_status left
	tmux set -t S @og_status_folded 1
	tmux set -t S @og_status_autofolded 1
	reflow --force
	[ -z "$(sopt @og_status_folded)" ]
	[ -z "$(sopt @og_status_autofolded)" ]
	[ "$(side_val)" = left ]

	tmux set -t S @og_status_folded 1
	tmux set -t S @og_status_autofolded 0
	reflow --force
	[ "$(sopt @og_status_folded)" = 1 ]
	[ "$(side_val)" = off ]
}

# A floating pane the size of the window; skips when this tmux cannot make one.
cover_window() {
	local w h
	w=$(tmux display-message -p -t "$WIN" '#{window_width}')
	h=$(tmux display-message -p -t "$WIN" '#{window_height}')
	if ! tmux new-pane -P -F '#{pane_id}' -t "$WIN" -x "$w" -y "$h" -X 0 -Y 0 'sleep 600' >/dev/null 2>&1; then
		skip "this tmux cannot create a floating pane"
	fi
}

@test "autofold under a sidebar is a no-op: no fold, no reflow, no oscillation" {
	tmux set -g @og_side_status left
	tmux set -g side-status-width 36
	reflow --force
	cover_window
	# Without the early exit autofold folds and then forces a reflow, whose own
	# auto-fold clear would undo the fold before any marker assertion: the spy
	# catches the attempt itself. The client (100) is wider than side-status-width,
	# so tmux draws the sidebar and autofold must skip.
	printf '#!%s\ntouch "%s/spy-ran"\n' "$BASH" "$TDIR" >"$TDIR/spy.sh"
	chmod +x "$TDIR/spy.sh"
	for _ in 1 2 3; do
		OG_AUTOFOLD_REFLOW="$TDIR/spy.sh" "$AUTOFOLD" "$SID" "$WIN" 100
		[ -z "$(sopt @og_status_folded)" ]
		[ -z "$(sopt @og_status_autofolded)" ]
		[ "$(status_val)" = on ]
		[ "$(side_val)" = left ]
		[ ! -e "$TDIR/spy-ran" ]
	done
}

@test "autofold folds a covering float when the sidebar is requested but too narrow to draw" {
	tmux set -g @og_side_status left
	tmux set -g side-status-width 250
	cover_window
	# The invoking client (30) is no wider than side-status-width, so tmux refuses
	# the sidebar and reflow shows the grid: the float must fold the bar. The spy
	# stands in for the forced reflow the fold triggers, so the assertion sees the
	# fold itself rather than a later reflow's view of it.
	printf '#!%s\ntouch "%s/spy-ran"\n' "$BASH" "$TDIR" >"$TDIR/spy.sh"
	chmod +x "$TDIR/spy.sh"
	OG_AUTOFOLD_REFLOW="$TDIR/spy.sh" "$AUTOFOLD" "$SID" "$WIN" 30
	[ "$(sopt @og_status_folded)" = 1 ]
}

@test "autofold in sidebar mode releases a manual marker without folding" {
	tmux set -g @og_side_status left
	# A covering float keeps the base script's release branch out of reach.
	cover_window
	tmux set -t S @og_status_autofolded 0
	"$AUTOFOLD" "$SID" "$WIN" 30
	[ -z "$(sopt @og_status_autofolded)" ]
	[ -z "$(sopt @og_status_folded)" ]
}
