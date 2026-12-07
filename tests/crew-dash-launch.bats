#!/usr/bin/env bats
# Tests scripts/tmux-crew-dash.sh (#1139, #1186): open `crew dash` in a labelled floating
# pane, restore a hidden one, or dismiss a visible one (a float is hidden, a tile closed).
#
# Runs the real script against a private, config-less tmux server (like
# tests/float-group.bats), with `crew` stubbed and OG_FLOAT_GROUP_BIN pointing at
# the sibling tmux-float-group (the build substitutes its store path). Needs the pinned next-3.9 tmux (mkTmux in flake.nix's check):
# the stock tmux has no floating panes and no break-pane -W.

setup() {
	OG_TMUX_DIR="/tmp/og-cd-$$-${BATS_TEST_NUMBER}"
	export TMUX_TMPDIR="$OG_TMUX_DIR"
	export XDG_DATA_HOME="$BATS_TEST_TMPDIR/data"
	rm -rf "$OG_TMUX_DIR"
	mkdir -p "$TMUX_TMPDIR"
	unset TMUX TMUX_PANE CREW_SUPER
	export CLAUDE_STATUS_DIR="$TMUX_TMPDIR/claude-status"
	mkdir -p "$CLAUDE_STATUS_DIR"

	OG_TEST_ISOLATED=1
	command -v tmux >/dev/null || skip "tmux not on PATH"
	REAL_TMUX="$(command -v tmux)"
	export REAL_TMUX
	export OG_SHIM_LOG="$BATS_TEST_TMPDIR/shim.log"
	: >"$OG_SHIM_LOG"

	# crew goes on PATH before the server starts: the dash pane runs `exec crew
	# dash` with the server's environment, not the script's.
	BIN_DIR="$BATS_TEST_TMPDIR/bin"
	mkdir -p "$BIN_DIR"
	# `crew dash --help` answers at once (the --side probe), listing --narrow unless
	# STUB_NO_NARROW is set; any other call is the long-lived dash. exec -a on bash
	# (coreutils' sleep is a multicall binary that reads argv0): ps shows
	# `crew dash`/`crew await` for a tiled pane, as the real binary does.
	cat >"$BIN_DIR/crew" <<STUB
#!$BASH
if [[ "\$*" == "dash --help" ]]; then
	echo "usage: crew dash"
	[[ -n \${STUB_NO_NARROW:-} ]] || echo "  --narrow"
	exit 0
fi
exec -a "crew \$*" "$BASH" -c "sleep 3600; true"
STUB
	printf '#!%s\nexec bash "%s/scripts/tmux-float-group.sh" "$@"\n' "$BASH" "$PWD" >"$BIN_DIR/tmux-float-group"
	chmod +x "$BIN_DIR/crew" "$BIN_DIR/tmux-float-group"
	PATH="$BIN_DIR:$PATH"
	export OG_FLOAT_GROUP_BIN="$BIN_DIR/tmux-float-group"

	# -f /dev/null: the real config would arm hooks that move floats behind the
	# assertions below.
	tmux -f /dev/null new-session -d -s S -x 200 -y 50 -c "$BATS_TEST_TMPDIR"
	WIN="$(tmux display-message -p -t S '#{window_id}')"
	TILE="$(tmux display-message -p -t "$WIN" '#{pane_id}')"
	tmux split-window -d -t "$WIN" -c "$BATS_TEST_TMPDIR"

	# A tmux in front of the real one that logs notifications and new-pane calls.
	SHIM_DIR="$BATS_TEST_TMPDIR/shim"
	mkdir -p "$SHIM_DIR"
	printf '#!%s\n' "$BASH" >"$SHIM_DIR/tmux"
	cat >>"$SHIM_DIR/tmux" <<'EOF'
if [[ ${1:-} == display-message && ${2:-} != -p ]] || [[ ${1:-} == new-pane || ${1:-} == split-window ]]; then
	printf '%s\n' "$*" >>"$OG_SHIM_LOG"
fi
# OG_PROBE_FAIL=1 makes tmux-crew-dash's window-size probe fail (no output, exit 1).
if [[ ${OG_PROBE_FAIL:-} == 1 && $* == *window_width* ]]; then
	exit 1
fi
exec "$REAL_TMUX" "$@"
EOF
	chmod +x "$SHIM_DIR/tmux"
	PATH="$SHIM_DIR:$PATH"
}

teardown() {
	# bats runs teardown even after a skip in setup: only kill a server setup isolated.
	[[ -n ${OG_TEST_ISOLATED:-} ]] || return 0
	# The real binary, not the PATH shim: a broken shim must not leak the server.
	"$REAL_TMUX" kill-server 2>/dev/null || true
	rm -rf "${OG_TMUX_DIR:-}"
}

crew_dash() { bash scripts/tmux-crew-dash.sh "$@"; }
float_group() { bash scripts/tmux-float-group.sh "$@"; }
messages() { cat "$OG_SHIM_LOG"; }

# dash_panes [window]: ids of crew-dash floats in a window; with no window, every
# crew-dash pane of the server, a stashed one (a tile) included.
dash_panes() {
	local scope=(-a) floating=0
	[[ -z ${1:-} ]] || scope=(-t "$1") floating=1
	tmux list-panes "${scope[@]}" -F '#{pane_id}|#{pane_floating_flag}|#{@pane_label}' |
		awk -F'|' -v f="$floating" '(!f || $2 == 1) && $3 == "crew-dash" { print $1 }'
}

# has_pane id: 1 if the pane is in $WIN, else 0.
has_pane() { tmux list-panes -t "$WIN" -F '#{pane_id}' | grep -cx "$1" || true; }
pane_count() { tmux list-panes -t "$1" | wc -l; }
active_pane() { tmux display-message -p -t "$1" '#{pane_id}'; }

snap() {
	tmux display-message -p -t "$1" \
		'#{pane_floating_flag}|#{pane_width}x#{pane_height}+#{pane_left}+#{pane_top}|#{@float_geom}|#{pane_border_lines}'
}

# first_dash: press once from the tile and echo the dash id.
first_dash() {
	crew_dash "$TILE"
	local id
	id="$(dash_panes "$WIN")"
	[[ $id == %* ]] || skip "this tmux cannot create a floating pane"
	echo "$id"
}

@test "first press creates one labelled float with the stamps and focuses it" {
	local id
	id="$(first_dash)"
	[ "$(dash_panes "$WIN" | wc -l)" -eq 1 ]
	[ "$(pane_count "$WIN")" -eq 3 ]
	[ "$(tmux display-message -p -t "$id" '#{@float_geom}|#{@float_group}|#{@pane_label}')" = "96% 94% 2% 3%|crew|crew-dash" ]
	[ "$(tmux show-options -pv -t "$id" pane-border-lines)" = "heavy" ]
	[ "$(tmux show-options -pv -t "$id" remain-on-exit)" = "off" ]
	[ "$(active_pane "$WIN")" = "$id" ]
}

@test "the dash runs crew dash from the pressed pane's directory" {
	local id
	id="$(first_dash)"
	[ "$(tmux display-message -p -t "$id" '#{pane_current_path}')" = "$BATS_TEST_TMPDIR" ]
	[ "$(tmux display-message -p -t "$id" '#{pane_start_command}')" = '"exec crew dash"' ]
}

@test "TMUX_PANE is the fallback when no pane id is given" {
	run env TMUX_PANE="$TILE" bash scripts/tmux-crew-dash.sh
	[ "$status" -eq 0 ]
	[ "$(dash_panes "$WIN" | wc -l)" -eq 1 ]
}

@test "a pane id from another window targets that pane's window" {
	local w2 p2 id
	w2="$(tmux new-window -d -P -F '#{window_id}' -t S: -c "$BATS_TEST_TMPDIR")"
	p2="$(tmux display-message -p -t "$w2" '#{pane_id}')"
	[ "$(active_pane "$WIN")" = "$(tmux display-message -p -t S '#{pane_id}')" ]

	run env -u TMUX_PANE bash scripts/tmux-crew-dash.sh "$p2"
	[ "$status" -eq 0 ]
	id="$(dash_panes "$w2")"
	[[ $id == %* ]]
	[ "$(dash_panes "$WIN" | wc -l)" -eq 0 ]
	[ "$(pane_count "$WIN")" -eq 2 ]
}

@test "each window gets its own dash" {
	local w2 p2
	first_dash >/dev/null
	w2="$(tmux new-window -d -P -F '#{window_id}' -t S: -c "$BATS_TEST_TMPDIR")"
	p2="$(tmux display-message -p -t "$w2" '#{pane_id}')"

	crew_dash "$p2"
	[ "$(dash_panes "$w2" | wc -l)" -eq 1 ]
	[ "$(dash_panes "$WIN" | wc -l)" -eq 1 ]
}

@test "a press after tmux-float-group hide restores the dash instead of duplicating" {
	local id before
	id="$(first_dash)"
	before="$(snap "$id")"
	float_group hide crew "$TILE"
	[ "$(dash_panes "$WIN" | wc -l)" -eq 0 ]
	[ "$(dash_panes | wc -l)" -eq 1 ]

	run crew_dash "$TILE"
	[ "$status" -eq 0 ]
	[ "$(dash_panes | wc -l)" -eq 1 ]
	[ "$(dash_panes "$WIN")" = "$id" ]
	[ "$(snap "$id")" = "$before" ]
	[ "$(active_pane "$WIN")" = "$id" ]
}

@test "--detached creates the dash without taking focus" {
	local before id
	before="$(active_pane "$WIN")"
	run crew_dash --detached "$TILE"
	[ "$status" -eq 0 ]
	id="$(dash_panes "$WIN")"
	[[ $id == %* ]] || skip "this tmux cannot create a floating pane"
	[ "$(active_pane "$WIN")" = "$before" ]
	[ "$(tmux display-message -p -t "$id" '#{@pane_label}|#{@float_group}')" = "crew-dash|crew" ]
}

@test "--detached on a visible dash leaves it and focus alone" {
	local id
	id="$(first_dash)"
	tmux select-pane -t "$TILE"

	run crew_dash --detached "$TILE"
	[ "$status" -eq 0 ]
	[ "$(active_pane "$WIN")" = "$TILE" ]
	[ "$(dash_panes "$WIN")" = "$id" ]
}

@test "a press on a visible focused dash hides it, and the next press restores it" {
	local id
	id="$(first_dash)"
	[ "$(active_pane "$WIN")" = "$id" ]

	run crew_dash "$TILE"
	[ "$status" -eq 0 ]
	[ "$(dash_panes "$WIN" | wc -l)" -eq 0 ]
	[ "$(dash_panes | wc -l)" -eq 1 ]

	run crew_dash "$TILE"
	[ "$status" -eq 0 ]
	[ "$(dash_panes "$WIN")" = "$id" ]
}

@test "a press on a visible unfocused dash hides it" {
	first_dash >/dev/null
	tmux select-pane -t "$TILE"

	run crew_dash "$TILE"
	[ "$status" -eq 0 ]
	[ "$(dash_panes "$WIN" | wc -l)" -eq 0 ]
	[ "$(dash_panes | wc -l)" -eq 1 ]
}

@test "a visible dash re-tagged to another group is tagged back to crew and hidden" {
	local id
	id="$(first_dash)"
	tmux set-option -p -t "$id" @float_group review

	run crew_dash "$TILE"
	[ "$status" -eq 0 ]
	[ "$(dash_panes "$WIN" | wc -l)" -eq 0 ]
	[ "$(tmux display-message -p -t "$id" '#{@float_group}')" = crew ]
}

@test "a visible dash with no executable tmux-float-group reports and keeps the float" {
	first_dash >/dev/null
	run env OG_FLOAT_GROUP_BIN="$BATS_TEST_TMPDIR/missing" bash scripts/tmux-crew-dash.sh "$TILE"
	[ "$status" -eq 0 ]
	[ "$(dash_panes "$WIN" | wc -l)" -eq 1 ]
	messages | grep -q 'tmux-float-group is not installed'
}

# tile_running CMD PATTERN: split a tiled pane running the given command and echo its id,
# once ps shows the exec'd argv0 (the pane shell execs it a moment after creation).
tile_running() {
	local id
	id="$(tmux split-window -d -P -F '#{pane_id}' -t "$WIN" -c "$BATS_TEST_TMPDIR" "$1")"
	for _ in $(seq 100); do
		# shellcheck disable=SC2009 # no pgrep: it matches by process, not by tty
		ps -ww -t "$(tmux display-message -p -t "$id" '#{pane_tty}' | sed 's|^/dev/||')" -o args= 2>/dev/null | grep -q "$2" && break
		sleep 0.05
	done
	# shellcheck disable=SC2009
	ps -ww -t "$(tmux display-message -p -t "$id" '#{pane_tty}' | sed 's|^/dev/||')" -o args= 2>/dev/null | grep -q "$2" || {
		echo "tile_running: $2 never appeared" >&2
		return 1
	}
	echo "$id"
}

@test "the crew stub shows its subcommand in ps" {
	local id
	id="$(tile_running 'exec crew dash' 'crew dash')"
	# shellcheck disable=SC2009 # no pgrep: it matches by process, not by tty
	ps -ww -t "$(tmux display-message -p -t "$id" '#{pane_tty}' | sed 's|^/dev/||')" -o stat=,args= | grep -q '+.*crew dash'
}

@test "a press closes a tiled crew dash pane and creates nothing" {
	local id
	id="$(tile_running 'exec crew dash' 'crew dash')"
	run crew_dash "$TILE"
	[ "$status" -eq 0 ]
	[ "$(has_pane "$id")" -eq 0 ]
	[ "$(dash_panes | wc -l)" -eq 0 ]
}

@test "a tiled crew dash with flags and a store-path argv0 is closed too" {
	local id
	printf '#!%s\nexec -a "/x/bin/.crew-wrapped dash --foo" "%s" -c "sleep 3600; true"\n' "$BASH" "$BASH" >"$BIN_DIR/wrapped"
	chmod +x "$BIN_DIR/wrapped"
	id="$(tile_running 'exec wrapped' 'crew-wrapped dash')"
	crew_dash "$TILE"
	[ "$(has_pane "$id")" -eq 0 ]
}

@test "a tiled pane running another crew subcommand is ignored and a float opens" {
	local id
	id="$(tile_running 'exec crew await' 'crew await')"
	run crew_dash "$TILE"
	[ "$status" -eq 0 ]
	[ "$(has_pane "$id")" -eq 1 ]
	[ "$(dash_panes "$WIN" | wc -l)" -eq 1 ]
}

@test "a pane whose arguments merely contain a path ending in /crew and dash is not closed" {
	local id
	printf '#!%s\nexec -a "grep x/crew dash" "%s" -c "sleep 3600; true"\n' "$BASH" "$BASH" >"$BIN_DIR/decoy"
	chmod +x "$BIN_DIR/decoy"
	id="$(tile_running 'exec decoy' 'x/crew dash')"
	run crew_dash "$TILE"
	[ "$(has_pane "$id")" -eq 1 ]
}

@test "--detached never closes a tiled crew dash pane" {
	local id
	id="$(tile_running 'exec crew dash' 'crew dash')"
	run crew_dash --detached "$TILE"
	[ "$status" -eq 0 ]
	[ "$(has_pane "$id")" -eq 1 ]
}

@test "--detached on a stashed dash restores it without taking focus" {
	local id
	id="$(first_dash)"
	float_group hide crew "$TILE"
	tmux select-pane -t "$TILE"

	run crew_dash --detached "$TILE"
	[ "$status" -eq 0 ]
	[ "$(dash_panes "$WIN")" = "$id" ]
	[ "$(dash_panes | wc -l)" -eq 1 ]
	[ "$(active_pane "$WIN")" = "$TILE" ]
}

@test "a stashed dash with no executable tmux-float-group reports and creates nothing" {
	first_dash >/dev/null
	float_group hide crew "$TILE"

	run env OG_FLOAT_GROUP_BIN="$BATS_TEST_TMPDIR/missing" bash scripts/tmux-crew-dash.sh "$TILE"
	[ "$status" -eq 0 ]
	[ "$(dash_panes | wc -l)" -eq 1 ]
	[ "$(dash_panes "$WIN" | wc -l)" -eq 0 ]
	messages | grep -q 'tmux-float-group is not installed'
}

@test "the raw script's unsubstituted placeholder is not executable and never reaches PATH" {
	first_dash >/dev/null
	float_group hide crew "$TILE"

	# tmux-float-group is on PATH here (setup), yet the launcher must not use it.
	run env -u OG_FLOAT_GROUP_BIN bash scripts/tmux-crew-dash.sh "$TILE"
	[ "$status" -eq 0 ]
	[ "$(dash_panes "$WIN" | wc -l)" -eq 0 ]
	messages | grep -q 'tmux-float-group is not installed'
}

@test "a stashed dash re-tagged to another group is not restored; a fresh dash opens" {
	local old id
	old="$(first_dash)"
	float_group hide crew "$TILE"
	tmux set-option -p -t "$old" @float_group review

	run crew_dash "$TILE"
	[ "$status" -eq 0 ]
	id="$(dash_panes "$WIN")"
	[[ $id == %* ]]
	[ "$id" != "$old" ]
	[ "$(tmux display-message -p -t "$old" '#{@float_group_home}')" = "$WIN" ]
}

@test "a normal window passes -c with the pressed pane's directory" {
	first_dash >/dev/null
	grep -q -- "^new-pane .* -c $BATS_TEST_TMPDIR " "$OG_SHIM_LOG"
}

@test "a directory name with tmux format syntax is passed through literally" {
	local dir w2 p2 id
	dir="$BATS_TEST_TMPDIR/x#{session_name}y#(false)z"
	mkdir -p "$dir"
	# -c is format-expanded here too, so the test escapes it as the script must.
	w2="$(tmux new-window -d -P -F '#{window_id}' -t S: -c "${dir//#/##}")"
	p2="$(tmux display-message -p -t "$w2" '#{pane_id}')"
	[ "$(tmux display-message -p -t "$p2" '#{pane_current_path}')" = "$dir" ]

	run crew_dash "$p2"
	[ "$status" -eq 0 ]
	id="$(dash_panes "$w2")"
	[[ $id == %* ]]
	[ "$(tmux display-message -p -t "$id" '#{pane_current_path}')" = "$dir" ]
}

# mirror_window MODE: mark the window a bridge mirror and stub the ctl, logging its
# argv one word per line, every call appended. MODE: ok (exit 0); fail (a generic
# error); old (a daemon predating crew-dash-side: that tool is `unknown tool`, the
# rest succeed).
mirror_window() {
	MIRROR_LOG="$BATS_TEST_TMPDIR/ctl.log"
	: >"$MIRROR_LOG"
	cat >"$BIN_DIR/ctl" <<STUB
#!$BASH
printf '%s\n' "\$@" >>"$MIRROR_LOG"
case "${1:-ok}" in
ok) exit 0 ;;
fail) echo "boom" >&2; exit 1 ;;
old)
	if [[ " \$* " == *" crew-dash-side "* ]]; then
		echo 'tool: unknown tool "crew-dash-side"' >&2
		exit 1
	fi
	exit 0
	;;
esac
STUB
	chmod +x "$BIN_DIR/ctl"
	tmux set-option -w -t "$WIN" @bridge_win 1
	tmux set-option -w -t "$WIN" @bridge_pane '%9'
	tmux set-option -w -t "$WIN" @bridge_sock '/run/og|x/bridge.sock'
	tmux set-option -w -t "$WIN" @bridge_dir '/home/u/proj'
}

# ctl_argv SPEC: the argv one call to the ctl logs. SPEC is TOOL, or TOOL+toggle
# for a call carrying the trailing toggle argument.
ctl_argv() {
	printf '%s\n' --sock '/run/og|x/bridge.sock' tool '%9' "${1%+toggle}" /home/u/proj
	[[ $1 != *+toggle ]] || echo toggle
}

# assert_ctl_argv SPEC...: the log holds exactly one call per SPEC, in order
# (no SPEC: one plain crew-dash call).
assert_ctl_argv() {
	local want="" t
	for t in "${@:-crew-dash}"; do want+="$(ctl_argv "$t")"$'\n'; done
	[ "$(cat "$MIRROR_LOG")" = "${want%$'\n'}" ]
}

ctl_calls() { grep -c '^--sock$' "$MIRROR_LOG"; }

@test "a mirror window runs the dash on the remote through the bridge ctl" {
	mirror_window ok
	run env OG_BRIDGE_CTL_BIN="$BIN_DIR/ctl" bash scripts/tmux-crew-dash.sh "$TILE"
	[ "$status" -eq 0 ]
	assert_ctl_argv crew-dash+toggle
	[ "$(pane_count "$WIN")" -eq 2 ]
	[ "$(grep -c '^new-pane ' "$OG_SHIM_LOG")" -eq 0 ]
}

@test "--detached in a mirror window routes through the bridge ctl too" {
	mirror_window ok
	run env OG_BRIDGE_CTL_BIN="$BIN_DIR/ctl" bash scripts/tmux-crew-dash.sh --detached "$TILE"
	[ "$status" -eq 0 ]
	assert_ctl_argv
	[ "$(pane_count "$WIN")" -eq 2 ]
	[ "$(grep -c '^new-pane ' "$OG_SHIM_LOG")" -eq 0 ]
}

@test "a failing bridge ctl reports and opens nothing locally" {
	mirror_window fail
	run env OG_BRIDGE_CTL_BIN="$BIN_DIR/ctl" bash scripts/tmux-crew-dash.sh "$TILE"
	[ "$status" -eq 0 ]
	messages | grep -q 'could not open crew dash on the remote host: boom'
	[ "$(grep -c '^new-pane ' "$OG_SHIM_LOG")" -eq 0 ]
	[ "$(pane_count "$WIN")" -eq 2 ]
}

@test "a mirror window with no bridge ctl reports and opens nothing locally" {
	mirror_window ok
	run env -u OG_BRIDGE_CTL_BIN bash scripts/tmux-crew-dash.sh "$TILE"
	[ "$status" -eq 0 ]
	messages | grep -q 'bridge ctl is not installed'
	[ "$(grep -c '^new-pane ' "$OG_SHIM_LOG")" -eq 0 ]
	[ ! -s "$MIRROR_LOG" ]
}

@test "a @bridge_win window without @bridge_pane and @bridge_sock keeps the local float" {
	tmux set-option -w -t "$WIN" @bridge_win 1
	run crew_dash "$TILE"
	[ "$status" -eq 0 ]
	[ "$(dash_panes "$WIN" | wc -l)" -eq 1 ]
	grep -q '^new-pane ' "$OG_SHIM_LOG"
	[ "$(grep -c -- ' -c ' "$OG_SHIM_LOG")" -eq 0 ]
}

@test "crew missing from PATH reports and creates no pane" {
	# bash alone on PATH next to the shim: the stub dir (and any real crew) is out.
	run env PATH="$SHIM_DIR:$(dirname "$(command -v bash)")" bash scripts/tmux-crew-dash.sh "$TILE"
	[ "$status" -eq 0 ]
	[ "$(pane_count "$WIN")" -eq 2 ]
	[ "$(dash_panes | wc -l)" -eq 0 ]
	messages | grep -q 'crew is not on PATH'
}

# side_panes [window]: ids of tiled crew-dash-side panes in a window.
side_panes() {
	tmux list-panes -t "${1:-$WIN}" -F '#{pane_id}|#{pane_floating_flag}|#{@pane_label}' |
		awk -F'|' '$2 != 1 && $3 == "crew-dash-side" { print $1 }'
}

@test "--side opens one tiled labelled pane right of the target and focuses it" {
	run crew_dash --side "$TILE"
	[ "$status" -eq 0 ]
	local id
	id="$(side_panes)"
	[[ $id == %* ]]
	[ "$(side_panes | wc -l)" -eq 1 ]
	[ "$(pane_count "$WIN")" -eq 3 ]
	[ "$(tmux display-message -p -t "$id" '#{pane_floating_flag}')" = 0 ]
	local w
	w="$(tmux display-message -p -t "$id" '#{pane_width}')"
	[ "$w" -ge 50 ] && [ "$w" -le 80 ]
	[ "$(tmux display-message -p -t "$id" '#{pane_left}')" -gt "$(tmux display-message -p -t "$TILE" '#{pane_left}')" ]
	[ "$(tmux display-message -p -t "$TILE" '#{pane_width}')" -ge 80 ]
	[ "$(tmux display-message -p -t "$id" '#{pane_start_command}')" = '"exec crew dash --narrow"' ]
	[ "$(active_pane "$WIN")" = "$id" ]
	# shellcheck disable=SC2016 # the relaunch stores a literal "$TMUX_PANE"
	[ "$(tmux display-message -p -t "$id" '#{@remux_relaunch}')" = 'tmux set -p @pane_label crew-dash-side; tmux set -p @pane_pref_width 32,50,80,80; tmux set-hook -R -t "$TMUX_PANE" window-layout-changed; exec crew dash --narrow' ]
}

@test "--side sizes the pane to 32% of the window" {
	crew_dash --side "$TILE"
	[ "$(tmux display-message -p -t "$(side_panes)" '#{pane_width}')" -eq 64 ]
}

@test "--side stamps @pane_pref_width 32,50,80,80" {
	crew_dash --side "$TILE"
	[ "$(tmux display-message -p -t "$(side_panes)" '#{@pane_pref_width}')" = 32,50,80,80 ]
}

@test "--side runs plain crew dash when crew lacks --narrow" {
	run env STUB_NO_NARROW=1 bash scripts/tmux-crew-dash.sh --side "$TILE"
	[ "$status" -eq 0 ]
	local id
	id="$(side_panes)"
	[ "$(tmux display-message -p -t "$id" '#{pane_start_command}')" = '"exec crew dash"' ]
	# shellcheck disable=SC2016 # the relaunch stores a literal "$TMUX_PANE"
	[ "$(tmux display-message -p -t "$id" '#{@remux_relaunch}')" = 'tmux set -p @pane_label crew-dash-side; tmux set -p @pane_pref_width 32,50,80,80; tmux set-hook -R -t "$TMUX_PANE" window-layout-changed; exec crew dash' ]
}

@test "CREW_SUPER reaches the side pane as -e and is carried into its @remux_relaunch" {
	run env CREW_SUPER=halo bash scripts/tmux-crew-dash.sh --side "$TILE"
	[ "$status" -eq 0 ]
	grep -q '^split-window .* -e CREW_SUPER=halo exec crew dash --narrow' "$OG_SHIM_LOG"
	# shellcheck disable=SC2016 # the relaunch stores a literal "$TMUX_PANE"
	[ "$(tmux display-message -p -t "$(side_panes)" '#{@remux_relaunch}')" = 'tmux set -p @pane_label crew-dash-side; tmux set -p @pane_pref_width 32,50,80,80; tmux set-hook -R -t "$TMUX_PANE" window-layout-changed; exec env CREW_SUPER=halo crew dash --narrow' ]
}

@test "CREW_SUPER reaches the float as -e" {
	run env CREW_SUPER=halo bash scripts/tmux-crew-dash.sh "$TILE"
	[ "$status" -eq 0 ]
	grep -q '^new-pane .* -e CREW_SUPER=halo exec crew dash' "$OG_SHIM_LOG"
}

@test "no CREW_SUPER means no -e flag and no env prefix on either dash pane" {
	run env -u CREW_SUPER bash scripts/tmux-crew-dash.sh --side "$TILE"
	[ "$status" -eq 0 ]
	run env -u CREW_SUPER bash scripts/tmux-crew-dash.sh "$TILE"
	[ "$status" -eq 0 ]
	[ "$(grep -c -- '-e CREW_SUPER' "$OG_SHIM_LOG")" -eq 0 ]
	[[ $(tmux display-message -p -t "$(side_panes)" '#{@remux_relaunch}') != *CREW_SUPER* ]]
}

@test "a CREW_SUPER that is not a plain name stays out of @remux_relaunch" {
	run env CREW_SUPER='ha lo' bash scripts/tmux-crew-dash.sh --side "$TILE"
	[ "$status" -eq 0 ]
	# shellcheck disable=SC2016 # the relaunch stores a literal "$TMUX_PANE"
	[ "$(tmux display-message -p -t "$(side_panes)" '#{@remux_relaunch}')" = 'tmux set -p @pane_label crew-dash-side; tmux set -p @pane_pref_width 32,50,80,80; tmux set-hook -R -t "$TMUX_PANE" window-layout-changed; exec crew dash --narrow' ]
}

@test "a second --side focuses the existing pane and creates nothing" {
	crew_dash --side "$TILE"
	local id
	id="$(side_panes)"
	tmux select-pane -t "$TILE"

	run crew_dash --side "$TILE"
	[ "$status" -eq 0 ]
	[ "$(side_panes | wc -l)" -eq 1 ]
	[ "$(pane_count "$WIN")" -eq 3 ]
	[ "$(active_pane "$WIN")" = "$id" ]
}

@test "--side --detached keeps focus on the target" {
	tmux select-pane -t "$TILE"
	run crew_dash --side --detached "$TILE"
	[ "$status" -eq 0 ]
	[[ $(side_panes) == %* ]]
	[ "$(active_pane "$WIN")" = "$TILE" ]

	run crew_dash --side --detached "$TILE"
	[ "$(side_panes | wc -l)" -eq 1 ]
	[ "$(active_pane "$WIN")" = "$TILE" ]
}

@test "--side in a window too narrow to keep the target at 80 columns falls back to the float" {
	tmux resize-window -t "$WIN" -x 120
	run crew_dash --side "$TILE"
	[ "$status" -eq 0 ]
	[ -z "$(side_panes)" ]
	messages | grep -q 'window too narrow for a side dash'
	[[ $(dash_panes "$WIN") == %* ]] || skip "this tmux cannot create a floating pane"
}

@test "--side in a crew grid window falls back to the float" {
	tmux set-option -w -t "$WIN" @crew_grid 1
	run crew_dash --side "$TILE"
	[ "$status" -eq 0 ]
	[ -z "$(side_panes)" ]
	messages | grep -q 'grid window re-tiles'
	[[ $(dash_panes "$WIN") == %* ]] || skip "this tmux cannot create a floating pane"
}

@test "--side in a zoomed window creates no split and falls back to the float" {
	tmux resize-pane -Z -t "$TILE"
	run crew_dash --side "$TILE"
	[ "$status" -eq 0 ]
	[ -z "$(side_panes)" ]
	messages | grep -q 'window is zoomed'
	[[ $(dash_panes "$WIN") == %* ]] || skip "this tmux cannot create a floating pane"
}

@test "--side --detached in a window too narrow opens nothing and reports" {
	tmux resize-window -t "$WIN" -x 120
	tmux select-pane -t "$TILE"
	local before
	before="$(pane_count "$WIN")"
	run crew_dash --side --detached "$TILE"
	[ "$status" -eq 0 ]
	[ -z "$(side_panes)" ]
	[ -z "$(dash_panes "$WIN")" ]
	[ "$(pane_count "$WIN")" -eq "$before" ]
	[ "$(active_pane "$WIN")" = "$TILE" ]
	messages | grep -q 'window too narrow for a side dash, opened no side dash'
}

@test "--side --detached in a crew grid window opens nothing and reports" {
	tmux set-option -w -t "$WIN" @crew_grid 1
	tmux select-pane -t "$TILE"
	local before
	before="$(pane_count "$WIN")"
	run crew_dash --side --detached "$TILE"
	[ "$status" -eq 0 ]
	[ -z "$(side_panes)" ]
	[ -z "$(dash_panes "$WIN")" ]
	[ "$(pane_count "$WIN")" -eq "$before" ]
	[ "$(active_pane "$WIN")" = "$TILE" ]
	messages | grep -q 'grid window re-tiles every pane, opened no side dash'
}

@test "--side --detached in a zoomed window opens nothing and reports" {
	tmux resize-pane -Z -t "$TILE"
	tmux select-pane -t "$TILE"
	local before
	before="$(pane_count "$WIN")"
	run crew_dash --side --detached "$TILE"
	[ "$status" -eq 0 ]
	[ -z "$(side_panes)" ]
	[ -z "$(dash_panes "$WIN")" ]
	[ "$(pane_count "$WIN")" -eq "$before" ]
	[ "$(active_pane "$WIN")" = "$TILE" ]
	messages | grep -q 'window is zoomed, opened no side dash'
}

@test "--side --detached on a floating target opens nothing and reports" {
	local f before
	f="$(first_dash)"
	tmux select-pane -t "$TILE"
	before="$(pane_count "$WIN")"
	run crew_dash --side --detached "$f"
	[ "$status" -eq 0 ]
	[ -z "$(side_panes)" ]
	[ "$(dash_panes "$WIN")" = "$f" ]
	[ "$(pane_count "$WIN")" -eq "$before" ]
	[ "$(active_pane "$WIN")" = "$TILE" ]
	messages | grep -q 'target is a floating pane, opened no side dash'
}

@test "--side --detached with an unreadable window size opens nothing and reports" {
	tmux resize-window -t "$WIN" -x 120
	tmux select-pane -t "$TILE"
	local before
	before="$(pane_count "$WIN")"
	run env OG_PROBE_FAIL=1 bash scripts/tmux-crew-dash.sh --side --detached "$TILE"
	[ "$status" -eq 0 ]
	[ -z "$(side_panes)" ]
	[ -z "$(dash_panes "$WIN")" ]
	[ "$(pane_count "$WIN")" -eq "$before" ]
	[ "$(active_pane "$WIN")" = "$TILE" ]
	messages | grep -q 'could not read the window size, opened no side dash'
}

@test "--side with an unreadable window size still falls back to the float" {
	tmux resize-window -t "$WIN" -x 120
	run env OG_PROBE_FAIL=1 bash scripts/tmux-crew-dash.sh --side "$TILE"
	[ "$status" -eq 0 ]
	[ -z "$(side_panes)" ]
	[[ $(dash_panes "$WIN") == %* ]] || skip "this tmux cannot create a floating pane"
}

@test "a detached --side too narrow opens the split once the window fits" {
	tmux resize-window -t "$WIN" -x 120
	run crew_dash --side --detached "$TILE"
	[ "$status" -eq 0 ]
	[ -z "$(side_panes)" ]
	[ -z "$(dash_panes "$WIN")" ]
	messages | grep -q 'window too narrow for a side dash, opened no side dash'

	tmux resize-window -t "$WIN" -x 200
	run crew_dash --side --detached "$TILE"
	[ "$status" -eq 0 ]
	[[ $(side_panes) == %* ]]
	[ "$(side_panes | wc -l)" -eq 1 ]
}

@test "a press hides the float that --side fell back to in a zoomed window" {
	tmux resize-pane -Z -t "$TILE"
	run crew_dash --side "$TILE"
	[ "$status" -eq 0 ]
	[[ $(dash_panes "$WIN") == %* ]] || skip "this tmux cannot create a floating pane"

	run crew_dash "$TILE"
	[ "$status" -eq 0 ]
	[ "$(dash_panes "$WIN" | wc -l)" -eq 0 ]
	[ "$(dash_panes | wc -l)" -eq 1 ]
}

@test "a float and a side dash coexist and neither touches the other" {
	local f
	f="$(first_dash)"
	crew_dash --side "$TILE"
	local s
	s="$(side_panes)"
	[[ $s == %* ]]
	[ "$(dash_panes "$WIN")" = "$f" ]
	[ "$(pane_count "$WIN")" -eq 4 ]

	# A plain press hides the float (not killed) and leaves the side pane.
	tmux select-pane -t "$TILE"
	crew_dash "$TILE"
	[ -z "$(dash_panes "$WIN")" ]
	[ "$(side_panes)" = "$s" ]
	[ "$(pane_count "$WIN")" -eq 3 ]
}

@test "a press with a visible side dash and no float opens the float and leaves the side pane" {
	crew_dash --side "$TILE"
	local id
	id="$(side_panes)"
	[[ $id == %* ]]
	run crew_dash "$TILE"
	[ "$status" -eq 0 ]
	[ "$(has_pane "$id")" -eq 1 ]
	[ "$(side_panes)" = "$id" ]
	[ "$(dash_panes "$WIN" | wc -l)" -eq 1 ]
}

@test "a second press hides the float and still leaves the side pane" {
	crew_dash --side "$TILE"
	local id
	id="$(side_panes)"
	crew_dash "$TILE"
	run crew_dash "$TILE"
	[ "$status" -eq 0 ]
	[ "$(has_pane "$id")" -eq 1 ]
	[ "$(side_panes)" = "$id" ]
	[ "$(dash_panes "$WIN" | wc -l)" -eq 0 ]
	[ "$(dash_panes | wc -l)" -eq 1 ]
}

@test "a labelled side pane running crew dash is not closed by a plain press" {
	crew_dash --side "$TILE"
	local id
	id="$(side_panes)"
	for _ in $(seq 100); do
		# shellcheck disable=SC2009 # no pgrep: it matches by process, not by tty
		ps -ww -t "$(tmux display-message -p -t "$id" '#{pane_tty}' | sed 's|^/dev/||')" -o stat=,args= | grep -q '+.*crew dash' && break
		sleep 0.05
	done
	run crew_dash "$TILE"
	[ "$status" -eq 0 ]
	[ "$(has_pane "$id")" -eq 1 ]
}

@test "--side --toggle closes the side pane that a plain press leaves alone" {
	crew_dash --side "$TILE"
	local id
	id="$(side_panes)"
	crew_dash "$TILE"
	[ "$(has_pane "$id")" -eq 1 ]
	run crew_dash --side --toggle "$TILE"
	[ "$status" -eq 0 ]
	[ "$(has_pane "$id")" -eq 0 ]
	[ -z "$(side_panes)" ]
}

@test "--side --toggle opens a side pane when none is visible" {
	run crew_dash --side --toggle "$TILE"
	[ "$status" -eq 0 ]
	[ "$(side_panes | wc -l)" -eq 1 ]
	[[ $(side_panes) == %* ]]
}

@test "--side --toggle closes a visible side pane and leaves the float alone" {
	crew_dash "$TILE"
	crew_dash --side "$TILE"
	local id
	id="$(side_panes)"
	run crew_dash --side --toggle "$TILE"
	[ "$status" -eq 0 ]
	[ "$(has_pane "$id")" -eq 0 ]
	[ -z "$(side_panes)" ]
	[ "$(dash_panes "$WIN" | wc -l)" -eq 1 ]
}

@test "--side --detached never closes a visible side pane, even with --toggle" {
	crew_dash --side "$TILE"
	local id
	id="$(side_panes)"
	run crew_dash --side --detached "$TILE"
	[ "$(has_pane "$id")" -eq 1 ]
	run crew_dash --side --toggle --detached "$TILE"
	[ "$(has_pane "$id")" -eq 1 ]
}

@test "--detached never closes a crew-dash-side pane" {
	crew_dash --side "$TILE"
	local id
	id="$(side_panes)"
	run crew_dash --detached "$TILE"
	[ "$(has_pane "$id")" -eq 1 ]
}

@test "a repeat --side focuses a visible side pane and never closes it" {
	crew_dash --side "$TILE"
	local id
	id="$(side_panes)"
	crew_dash --side "$TILE"
	[ "$(has_pane "$id")" -eq 1 ]
	[ "$(active_pane "$WIN")" = "$id" ]
}

@test "--side in a mirror window sends crew-dash-side and opens nothing locally" {
	mirror_window ok
	run env OG_BRIDGE_CTL_BIN="$BIN_DIR/ctl" bash scripts/tmux-crew-dash.sh --side "$TILE"
	[ "$status" -eq 0 ]
	assert_ctl_argv crew-dash-side
	[ "$(pane_count "$WIN")" -eq 2 ]
	[ -z "$(side_panes)" ]
	[ "$(grep -c '^new-pane ' "$OG_SHIM_LOG")" -eq 0 ]
	[ "$(messages | grep -c 'no remote side panel')" -eq 0 ]
}

@test "--side --toggle in a mirror window sends crew-dash-side with toggle and opens nothing locally" {
	mirror_window ok
	run env OG_BRIDGE_CTL_BIN="$BIN_DIR/ctl" bash scripts/tmux-crew-dash.sh --side --toggle "$TILE"
	[ "$status" -eq 0 ]
	assert_ctl_argv crew-dash-side+toggle
	[ -z "$(side_panes)" ]
	[ "$(grep -c '^new-pane ' "$OG_SHIM_LOG")" -eq 0 ]
}

@test "--side --toggle --detached in a mirror window never sends toggle" {
	mirror_window ok
	run env OG_BRIDGE_CTL_BIN="$BIN_DIR/ctl" bash scripts/tmux-crew-dash.sh --side --toggle --detached "$TILE"
	[ "$status" -eq 0 ]
	assert_ctl_argv crew-dash-side
}

@test "--side in a mirror window on an older daemon opens nothing and says why" {
	mirror_window old
	run env OG_BRIDGE_CTL_BIN="$BIN_DIR/ctl" bash scripts/tmux-crew-dash.sh --side "$TILE"
	[ "$status" -eq 0 ]
	assert_ctl_argv crew-dash-side
	[ "$(pane_count "$WIN")" -eq 2 ]
	[ -z "$(side_panes)" ]
	[ "$(grep -c '^new-pane ' "$OG_SHIM_LOG")" -eq 0 ]
	[ "$(messages | grep -c 'no remote side panel: the mirror daemon predates crew-dash-side, reopen the bridge; opened nothing')" -eq 1 ]
	[ "$(messages | grep -c 'could not open crew dash')" -eq 0 ]
}

@test "--side twice in a mirror window on an older daemon never opens a float" {
	mirror_window old
	run env OG_BRIDGE_CTL_BIN="$BIN_DIR/ctl" bash scripts/tmux-crew-dash.sh --side "$TILE"
	[ "$status" -eq 0 ]
	run env OG_BRIDGE_CTL_BIN="$BIN_DIR/ctl" bash scripts/tmux-crew-dash.sh --side "$TILE"
	[ "$status" -eq 0 ]
	assert_ctl_argv crew-dash-side crew-dash-side
	[ "$(pane_count "$WIN")" -eq 2 ]
	[ "$(grep -c '^new-pane ' "$OG_SHIM_LOG")" -eq 0 ]
	[ "$(messages | grep -c 'no remote side panel')" -eq 2 ]
}

@test "--side twice in a mirror window on a capable daemon sends crew-dash-side twice and never the float" {
	mirror_window ok
	run env OG_BRIDGE_CTL_BIN="$BIN_DIR/ctl" bash scripts/tmux-crew-dash.sh --side "$TILE"
	[ "$status" -eq 0 ]
	run env OG_BRIDGE_CTL_BIN="$BIN_DIR/ctl" bash scripts/tmux-crew-dash.sh --side "$TILE"
	[ "$status" -eq 0 ]
	assert_ctl_argv crew-dash-side crew-dash-side
	[ "$(pane_count "$WIN")" -eq 2 ]
	[ "$(grep -c '^new-pane ' "$OG_SHIM_LOG")" -eq 0 ]
}

@test "--side in a mirror window with a failing ctl reports it and does not retry" {
	mirror_window fail
	run env OG_BRIDGE_CTL_BIN="$BIN_DIR/ctl" bash scripts/tmux-crew-dash.sh --side "$TILE"
	[ "$status" -eq 0 ]
	[ "$(ctl_calls)" -eq 1 ]
	assert_ctl_argv crew-dash-side
	messages | grep -q 'could not open crew dash on the remote host: boom'
	[ "$(messages | grep -c 'no remote side panel')" -eq 0 ]
}

@test "--side clamps the width to 80 on a very wide window and to 50 on a modest one" {
	tmux resize-window -t "$WIN" -x 300
	crew_dash --side --detached "$TILE"
	[ "$(tmux display-message -p -t "$(side_panes)" '#{pane_width}')" -eq 80 ]
	tmux kill-pane -t "$(side_panes)"

	tmux resize-window -t "$WIN" -x 140
	crew_dash --side --detached "$TILE"
	[ "$(tmux display-message -p -t "$(side_panes)" '#{pane_width}')" -eq 50 ]
	[ "$(tmux display-message -p -t "$TILE" '#{pane_width}')" -ge 80 ]
}

@test "--side from a floating target falls back to the float and never stacks side panes" {
	local f
	f="$(first_dash)"
	run crew_dash --side "$f"
	[ "$status" -eq 0 ]
	run crew_dash --side "$f"
	[ -z "$(side_panes)" ]
	[ "$(pane_count "$WIN")" -eq 3 ]
	messages | grep -q 'target is a floating pane'
}

@test "--side in a @bridge_win window without bridge options opens no local tiled pane" {
	tmux set-option -w -t "$WIN" @bridge_win 1
	run crew_dash --side "$TILE"
	[ "$status" -eq 0 ]
	[ -z "$(side_panes)" ]
	[ "$(pane_count "$WIN")" -eq 2 ]
	[ "$(grep -c '^new-pane ' "$OG_SHIM_LOG")" -eq 0 ]
	[ "$(messages | grep -c 'no side dash in a mirror window')" -eq 1 ]
}

@test "--detached stamps the float dash as a child of the target pane" {
	local id
	run crew_dash --detached "$TILE"
	[ "$status" -eq 0 ]
	id="$(dash_panes "$WIN")"
	[[ $id == %* ]] || skip "this tmux cannot create a floating pane"
	[ "$(tmux display-message -p -t "$id" '#{@pane_parent}')" = "$TILE" ]
}

@test "--side --detached stamps the side dash as a child of the target pane" {
	run crew_dash --side --detached "$TILE"
	[ "$status" -eq 0 ]
	[ "$(tmux display-message -p -t "$(side_panes)" '#{@pane_parent}')" = "$TILE" ]
}

@test "a plain press stamps no @pane_parent on the float or the side dash" {
	local id
	id="$(first_dash)"
	[ -z "$(tmux display-message -p -t "$id" '#{@pane_parent}')" ]
	crew_dash --side "$TILE"
	[ -z "$(tmux display-message -p -t "$(side_panes)" '#{@pane_parent}')" ]
}
