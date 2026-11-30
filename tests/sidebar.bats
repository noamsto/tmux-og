#!/usr/bin/env bats
# shellcheck disable=SC2016 # the #{...} fixtures are literal tmux formats
# Tests scripts/tmux-sidebar.sh (#1305): one sidebar slot per window that holds the
# crew dash or the aeye image carousel, switched in place, hidden and restored.
#
# Runs the real script against a private, config-less tmux server (like
# tests/crew-dash-launch.bats) with `crew`, aeye's toggle (OG_CAROUSEL_TOGGLE_BIN),
# tmux-crew-dash (OG_CREW_DASH_BIN) and the bridge ctl (OG_BRIDGE_CTL_BIN) stubbed.
# The toggle stub follows aeye's launch_tmux: a session pane whose @claude_img_src is
# the key is killed and the stub returns, else it splits beside $TMUX_PANE and stamps
# the viewer. Needs the pinned next-3.9 tmux (mkTmux in flake.nix's check).
#
# A tmux bind's run-shell exports TMUX, which aeye's toggle reads for the manifest
# key, so the helper below exports it to the script too.

setup() {
	OG_TMUX_DIR="/tmp/og-sb-$$-${BATS_TEST_NUMBER}"
	export TMUX_TMPDIR="$OG_TMUX_DIR"
	export XDG_DATA_HOME="$BATS_TEST_TMPDIR/data"
	rm -rf "$OG_TMUX_DIR"
	mkdir -p "$TMUX_TMPDIR"
	unset TMUX TMUX_PANE
	export CLAUDE_STATUS_DIR="$TMUX_TMPDIR/claude-status"
	# shellcheck disable=SC2174  # only the root itself must be owner-only
	mkdir -p -m 700 "$CLAUDE_STATUS_DIR"

	OG_TEST_ISOLATED=1
	command -v tmux >/dev/null || skip "tmux not on PATH"
	REAL_TMUX="$(command -v tmux)"
	export REAL_TMUX
	export OG_SHIM_LOG="$BATS_TEST_TMPDIR/shim.log"
	: >"$OG_SHIM_LOG"

	CREW_DIR="$BATS_TEST_TMPDIR/crewbin"
	BIN_DIR="$BATS_TEST_TMPDIR/bin"
	mkdir -p "$CREW_DIR" "$BIN_DIR"
	# `crew dash --help` answers at once (the --narrow probe); any other call is the
	# long-lived dash. exec -a on bash: coreutils' sleep is a multicall binary.
	cat >"$CREW_DIR/crew" <<STUB
#!$BASH
if [[ "\$*" == "dash --help" ]]; then
	echo "usage: crew dash"
	echo "  --narrow"
	exit 0
fi
exec -a "crew \$*" "$BASH" -c "sleep 3600; true"
STUB

	export MANIFESTS="$BATS_TEST_TMPDIR/manifests"
	export TOGGLE_LOG="$BATS_TEST_TMPDIR/toggle.log"
	export CREW_DASH_LOG="$BATS_TEST_TMPDIR/crew-dash.log"
	export CTL_LOG="$BATS_TEST_TMPDIR/ctl.log"
	mkdir -p "$MANIFESTS"
	: >"$TOGGLE_LOG"
	: >"$CREW_DASH_LOG"
	: >"$CTL_LOG"

	cat >"$BIN_DIR/toggle" <<STUB
#!$BASH
srv=""
IFS=, read -r _ srv _ <<<"\${TMUX:-}"
key="\$srv-\${TMUX_PANE#%}"
if [[ \${1:-} == --resolve ]]; then
	printf '%s\t%s\t%s\n' "\${STUB_MODE:-tmux}" "\$key" "\$MANIFESTS/\$key.jsonl"
	exit 0
fi
printf 'AEYE_SPLIT=%s AEYE_FLOAT=%s AEYE_BRIDGED=%s TMUX_PANE=%s\n' \\
	"\${AEYE_SPLIT:-}" "\${AEYE_FLOAT:-}" "\${AEYE_BRIDGED:-}" "\$TMUX_PANE" >>"\$TOGGLE_LOG"
[[ \${STUB_MODE:-tmux} == tmux ]] || exit 0
existing="\$(tmux list-panes -s -F '#{pane_id} #{@claude_img_src}' | awk -v s="\$key" '\$2 == s {print \$1; exit}')"
if [[ -n \$existing ]]; then
	tmux kill-pane -t "\$existing"
	exit 0
fi
[[ -z \${STUB_NO_VIEWER:-} ]] || exit 0
flag=-h
axis=side
[[ \${AEYE_SPLIT:-} == bottom ]] && flag=-v axis=bottom
viewer="\$(tmux split-window "\$flag" -t "\$TMUX_PANE" -P -F '#{pane_id}' 'sleep 3600')"
tmux set-option -p -t "\$viewer" @claude_img_src "\$key"
tmux set-option -p -t "\$viewer" @claude_img_axis "\$axis"
STUB
	printf '#!%s\nprintf "%%s\\n" "$*" >>"$CREW_DASH_LOG"\n' "$BASH" >"$BIN_DIR/crew-dash"
	cat >"$BIN_DIR/ctl" <<STUB
#!$BASH
printf '%s\n' "\$*" >>"\$CTL_LOG"
if [[ -n \${STUB_CTL_ERR:-} && " \$* " == *" sidebar "* ]]; then
	printf '%s\n' "\$STUB_CTL_ERR" >&2
	exit 1
fi
STUB
	chmod +x "$CREW_DIR/crew" "$BIN_DIR/toggle" "$BIN_DIR/crew-dash" "$BIN_DIR/ctl"
	PATH="$CREW_DIR:$PATH"
	export OG_CAROUSEL_TOGGLE_BIN="$BIN_DIR/toggle"
	export OG_CREW_DASH_BIN="$BIN_DIR/crew-dash"
	export OG_BRIDGE_CTL_BIN="$BIN_DIR/ctl"

	# -f /dev/null: the real config would arm hooks that move panes behind the assertions.
	tmux -f /dev/null new-session -d -s S -x 200 -y 50 -c "$BATS_TEST_TMPDIR" 'sleep 3600'
	SRV="$(tmux display-message -p '#{pid}')"
	SOCK="$(tmux display-message -p '#{socket_path}')"
	WIN="$(tmux display-message -p -t S '#{window_id}')"
	OWNER="$(tmux display-message -p -t "$WIN" '#{pane_id}')"
	# A wrapped tmux on PATH loads its baked-in conf alongside -f /dev/null; start from no layout hooks.
	tmux set-hook -gu window-layout-changed
	tmux set-hook -gu window-resized
	tmux set-hook -gu after-resize-pane

	SHIM_DIR="$BATS_TEST_TMPDIR/shim"
	mkdir -p "$SHIM_DIR"
	printf '#!%s\n' "$BASH" >"$SHIM_DIR/tmux"
	cat >>"$SHIM_DIR/tmux" <<'EOF'
if [[ ${1:-} == display-message && ${2:-} != -p ]]; then
	printf '%s\n' "$*" >>"$OG_SHIM_LOG"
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

# sb <args>: the script as a bind's run-shell runs it, with TMUX exported.
sb() { TMUX="$SOCK,$SRV,0" bash scripts/tmux-sidebar.sh "$@"; }

opt() { tmux display-message -p -t "$1" "#{$2}"; }
tiled_panes() { tmux list-panes -t "$WIN" -F '#{pane_floating_flag}' | grep -c '^0' || true; }
slot_id() { tmux list-panes -t "$WIN" -F '#{pane_id}|#{@og_sidebar}' | awk -F'|' '$2 != "" { print $1 }'; }
msg_logged() { grep -qF "tmux-sidebar: $1" "$OG_SHIM_LOG"; }
no_messages() { [ ! -s "$OG_SHIM_LOG" ]; }
width_of() { tmux display-message -p -t "$1" '#{pane_width}'; }

# manifest <pane>: a non-empty manifest for the pane's key.
manifest() { echo '{}' >"$MANIFESTS/$SRV-${1#%}.jsonl"; }

# no_crew: PATH without any crew, the stub or one on the host's own PATH.
no_crew() {
	local dir kept=()
	local IFS=:
	for dir in $PATH; do
		[[ -x $dir/crew ]] || kept+=("$dir")
	done
	PATH="${kept[*]}"
}

# side_pane <label|key> <owner> <axis>: a hand-made tiled side pane.
hand_dash() {
	local id
	id="$(tmux split-window -h -d -l 64 -t "$1" -P -F '#{pane_id}' 'sleep 3600')"
	tmux set-option -p -t "$id" @pane_label crew-dash-side
	echo "$id"
}

hand_carousel() { # <owner> <axis>
	local id flag=-h
	[[ $2 == bottom ]] && flag=-v
	id="$(tmux split-window "$flag" -d -t "$1" -P -F '#{pane_id}' 'sleep 3600')"
	tmux set-option -p -t "$id" @claude_img_src "$SRV-${1#%}"
	tmux set-option -p -t "$id" @claude_img_axis "$2"
	echo "$id"
}

@test "H opens a dash slot right of the pressed pane" {
	sb dash "$OWNER"
	[ "$(tiled_panes)" -eq 2 ]
	local s
	s="$(slot_id)"
	[[ $s == %* ]]
	[ "$s" != "$OWNER" ]
	[ "$(opt "$s" @og_sidebar)" = dash ]
	[ "$(opt "$s" @pane_label)" = crew-dash-side ]
	[ "$(opt "$s" @og_sidebar_owner)" = "$OWNER" ]
	[ "$(opt "$s" @pane_pref_width)" = 32,50,80,80 ]
	[ "$(opt "$s" @remux_relaunch)" != "" ]
	[ "$(opt "$OWNER" @og_sidebar)" = "" ]
	[ "$(width_of "$s")" -eq 64 ]
	[ "$(opt "$WIN" @og_sidebar_view)" = dash ]
	[ "$(opt "$s" pane_left)" -eq $(($(opt "$OWNER" pane_left) + $(width_of "$OWNER") + 1)) ]
}

@test "H twice hides the slot and remembers the dash" {
	sb dash "$OWNER"
	sb dash "$OWNER"
	[ "$(tiled_panes)" -eq 1 ]
	[ "$(opt "$WIN" @og_sidebar_view)" = dash ]
}

@test "I switches a dash slot to images in place" {
	manifest "$OWNER"
	sb dash "$OWNER"
	local left
	left="$(opt "$(slot_id)" pane_left)"
	sb images "$OWNER"
	[ "$(tiled_panes)" -eq 2 ]
	local s
	s="$(slot_id)"
	[ "$(opt "$s" @og_sidebar)" = images ]
	[ "$(opt "$s" @og_sidebar_owner)" = "$OWNER" ]
	[ "$(width_of "$s")" -eq 64 ]
	[ "$(opt "$s" @pane_pref_width)" = 32,50,80,80 ]
	[ "$(opt "$s" pane_left)" -eq "$left" ]
	[ "$(opt "$WIN" @og_sidebar_view)" = images ]
	[ "$(cat "$TOGGLE_LOG")" = "AEYE_SPLIT=side AEYE_FLOAT=never AEYE_BRIDGED= TMUX_PANE=$OWNER" ]
}

@test "H after I keeps the carousel width and carries its preference" {
	manifest "$OWNER"
	sb images "$OWNER"
	local w
	w="$(width_of "$(slot_id)")"
	sb dash "$OWNER"
	[ "$(tiled_panes)" -eq 2 ]
	local s
	s="$(slot_id)"
	[ "$(opt "$s" @og_sidebar)" = dash ]
	[ "$(opt "$s" @pane_label)" = crew-dash-side ]
	[ "$(width_of "$s")" -eq "$w" ]
	[ "$(opt "$s" @pane_pref_width)" = 40,20,0,40 ]
}

@test "I pressed inside a dash slot targets the owner's images" {
	manifest "$OWNER"
	sb dash "$OWNER"
	sb images "$(slot_id)"
	[ "$(slot_id | wc -l)" -eq 1 ]
	[ "$(opt "$(slot_id)" @og_sidebar)" = images ]
	[ "$(cat "$TOGGLE_LOG")" = "AEYE_SPLIT=side AEYE_FLOAT=never AEYE_BRIDGED= TMUX_PANE=$OWNER" ]
}

@test "B hides an open slot and the next B restores the last view" {
	manifest "$OWNER"
	sb images "$OWNER"
	sb toggle "$OWNER"
	[ "$(tiled_panes)" -eq 1 ]
	[ "$(opt "$WIN" @og_sidebar_view)" = images ]
	sb toggle "$OWNER"
	[ "$(tiled_panes)" -eq 2 ]
	[ "$(opt "$(slot_id)" @og_sidebar)" = images ]
}

@test "B with nothing recorded opens the dash for a crew window and images otherwise" {
	manifest "$OWNER"
	tmux set-option -w -t "$WIN" @crew_name x
	sb toggle "$OWNER"
	[ "$(opt "$(slot_id)" @og_sidebar)" = dash ]
	sb toggle "$OWNER"
	tmux set-option -w -t "$WIN" -u @og_sidebar_view
	tmux set-option -w -t "$WIN" -u @crew_name
	sb toggle "$OWNER"
	[ "$(opt "$(slot_id)" @og_sidebar)" = images ]
}

@test "B opens images when crew is not on PATH" {
	manifest "$OWNER"
	tmux set-option -w -t "$WIN" @crew_name x
	no_crew
	sb toggle "$OWNER"
	[ "$(opt "$(slot_id)" @og_sidebar)" = images ]
}

@test "an unavailable view leaves the slot alone: no images" {
	sb dash "$OWNER"
	sb images "$OWNER"
	msg_logged "no images yet for this pane"
	[ "$(tiled_panes)" -eq 2 ]
	[ "$(opt "$(slot_id)" @og_sidebar)" = dash ]
}

@test "an unavailable view leaves the slot alone: no crew" {
	no_crew
	sb dash "$OWNER"
	msg_logged "crew is not on PATH"
	[ "$(tiled_panes)" -eq 1 ]
}

@test "an unavailable view leaves the slot alone: no carousel installed" {
	manifest "$OWNER"
	sb dash "$OWNER"
	OG_CAROUSEL_TOGGLE_BIN='@carousel_toggle@' sb images "$OWNER"
	msg_logged "image carousel is not installed"
	[ "$(opt "$(slot_id)" @og_sidebar)" = dash ]
}

@test "a kitty carousel runs the plain launcher and leaves the slot untouched" {
	manifest "$OWNER"
	sb dash "$OWNER"
	local s
	s="$(slot_id)"
	STUB_MODE=kitty sb images "$OWNER"
	[ "$(cat "$TOGGLE_LOG")" = "AEYE_SPLIT= AEYE_FLOAT= AEYE_BRIDGED= TMUX_PANE=$OWNER" ]
	[ "$(tiled_panes)" -eq 2 ]
	[ "$(slot_id)" = "$s" ]
	[ "$(opt "$s" @og_sidebar)" = dash ]
}

@test "a bottom viewer for the owner is replaced by the slot" {
	manifest "$OWNER"
	local b
	b="$(hand_carousel "$OWNER" bottom)"
	sb images "$OWNER"
	tmux list-panes -t "$WIN" -F '#{pane_id}' >"$BATS_TEST_TMPDIR/panes"
	run grep -qx "$b" "$BATS_TEST_TMPDIR/panes"
	[ "$status" -ne 0 ]
	[ "$(tiled_panes)" -eq 2 ]
	[ "$(opt "$(slot_id)" @og_sidebar)" = images ]
}

@test "a launch that yields no viewer reports it" {
	manifest "$OWNER"
	STUB_NO_VIEWER=1 sb images "$OWNER"
	msg_logged "could not open the image carousel"
	[ "$(tiled_panes)" -eq 1 ]
}

@test "a switch with no pane beside the lone slot leaves the window alone" {
	sb dash "$OWNER"
	local s
	s="$(slot_id)"
	tmux kill-pane -t "$OWNER"
	manifest "$s"
	: >"$OG_SHIM_LOG"
	sb images "$s"
	tmux list-windows -F '#{window_id}' | grep -qx "$WIN"
	[ "$(tiled_panes)" -eq 1 ]
	[ "$(slot_id)" = "$s" ]
	[ "$(opt "$s" @og_sidebar)" = dash ]
	msg_logged "no pane beside the sidebar to hold the other view"
}

# float_pane: a floating pane in the window, printed by id.
float_pane() { tmux new-pane -d -t "$WIN" -P -F '#{pane_id}' 'sleep 3600'; }

@test "a float pressed beside an adopted dash does not own the slot: images open tiled" {
	local other f
	other="$(tmux split-window -h -d -t "$OWNER" -P -F '#{pane_id}' 'sleep 3600')"
	tmux set-option -p -t "$other" @pane_label crew-dash-side
	f="$(float_pane)"
	manifest "$OWNER"
	manifest "$f"
	sb images "$f"
	[ "$(tiled_panes)" -eq 2 ]
	local s
	s="$(slot_id)"
	[ "$(opt "$s" @og_sidebar)" = images ]
	[ "$(opt "$s" pane_floating_flag)" -eq 0 ]
	[ "$(opt "$s" @og_sidebar_owner)" = "$OWNER" ]
	[ "$s" != "$other" ]
	[ "$(opt "$other" @og_sidebar)" = "" ]
}

@test "a switch pressed in a float with no tiled pane beside the slot leaves the window alone" {
	sb dash "$OWNER"
	local s f
	s="$(slot_id)"
	tmux kill-pane -t "$OWNER"
	f="$(float_pane)"
	manifest "$f"
	: >"$OG_SHIM_LOG"
	sb images "$f"
	[ "$(tiled_panes)" -eq 1 ]
	[ "$(slot_id)" = "$s" ]
	[ "$(opt "$s" @og_sidebar)" = dash ]
	msg_logged "no pane beside the sidebar to hold the other view"
}

@test "a switch pressed in a float with no live owner picks the slot's left neighbour, not the first pane" {
	# Layout A|B|dash: A is the first tiled pane, B is the one beside the slot.
	local dash b f
	dash="$(tmux split-window -h -d -l 64 -t "$OWNER" -P -F '#{pane_id}' 'sleep 3600')"
	tmux set-option -p -t "$dash" @pane_label crew-dash-side
	b="$(tmux split-window -h -d -l 84 -t "$OWNER" -P -F '#{pane_id}' 'sleep 3600')"
	f="$(float_pane)"
	manifest "$b"
	sb images "$f"
	[ "$(cat "$TOGGLE_LOG")" = "AEYE_SPLIT=side AEYE_FLOAT=never AEYE_BRIDGED= TMUX_PANE=$b" ]
}

@test "adoption: a hand-made side dash becomes the images slot" {
	manifest "$OWNER"
	hand_dash "$OWNER" >/dev/null
	sb images "$OWNER"
	[ "$(tiled_panes)" -eq 2 ]
	local s
	s="$(slot_id)"
	[ "$(opt "$s" @og_sidebar)" = images ]
	[ "$(width_of "$s")" -eq 64 ]
}

@test "adoption: a hand-stamped side carousel is switched to the dash" {
	hand_carousel "$OWNER" side >/dev/null
	sb dash "$OWNER"
	[ "$(tiled_panes)" -eq 2 ]
	[ "$(opt "$(slot_id)" @og_sidebar)" = dash ]
	[ "$(opt "$(slot_id)" @og_sidebar_owner)" = "$OWNER" ]
}

@test "adoption: a bottom carousel is not adopted" {
	hand_carousel "$OWNER" bottom >/dev/null
	sb dash "$OWNER"
	[ "$(tiled_panes)" -eq 3 ]
	[ "$(opt "$(slot_id)" @og_sidebar)" = dash ]
}

@test "a grid window falls back to today's float dash and plain carousel" {
	manifest "$OWNER"
	tmux set-option -w -t "$WIN" @crew_grid 1
	sb dash "$OWNER"
	[ "$(cat "$CREW_DASH_LOG")" = "$OWNER" ]
	[ -z "$(slot_id)" ]
	sb images "$OWNER"
	[ "$(cat "$TOGGLE_LOG")" = "AEYE_SPLIT= AEYE_FLOAT= AEYE_BRIDGED= TMUX_PANE=$OWNER" ]
	[ -z "$(slot_id)" ]
}

@test "a zoomed window falls back to the float dash" {
	local p2
	p2="$(tmux split-window -h -d -t "$OWNER" -P -F '#{pane_id}' 'sleep 3600')"
	tmux resize-pane -Z -t "$OWNER"
	[ "$(opt "$OWNER" window_zoomed_flag)" = 1 ]
	sb dash "$OWNER"
	[ "$(cat "$CREW_DASH_LOG")" = "$OWNER" ]
	[ "$(tiled_panes)" -eq 2 ]
	[ -z "$(slot_id)" ]
	[[ $p2 == %* ]]
}

@test "a 120-column window falls back to the float dash" {
	tmux resize-window -t "$WIN" -x 120 -y 50
	sb dash "$OWNER"
	[ "$(cat "$CREW_DASH_LOG")" = "$OWNER" ]
	[ "$(tiled_panes)" -eq 1 ]
}

mirror_window() {
	tmux set-option -w -t "$WIN" @bridge_win 1
	tmux set-option -w -t "$WIN" @bridge_pane %9
	tmux set-option -w -t "$WIN" @bridge_sock "$SOCK.remote"
	tmux set-option -w -t "$WIN" @bridge_dir /d
}

@test "mirror: no @bridge_pane builds no local slot" {
	tmux set-option -w -t "$WIN" @bridge_win 1
	sb dash "$OWNER"
	[ "$(tiled_panes)" -eq 1 ]
	[ "$(cat "$CREW_DASH_LOG")" = "$OWNER" ]
	sb toggle "$OWNER"
	[ "$(tiled_panes)" -eq 1 ]
	msg_logged "sidebar is not available in this mirror window yet"
}

@test "a pipe in a free-form option cannot shift the numeric fields" {
	tmux set-option -w -t "$WIN" @crew_name 'a|b'
	sb toggle "$OWNER"
	[ "$(tiled_panes)" -eq 2 ]
	[ "$(opt "$(slot_id)" @og_sidebar)" = dash ]
	[ "$(width_of "$(slot_id)")" -eq 64 ]
}

@test "mirror: H, I and B send the sidebar verb to the remote pane" {
	mirror_window
	sb dash "$OWNER"
	sb images "$OWNER"
	sb toggle "$OWNER"
	[ "$(cat "$CTL_LOG")" = "--sock $SOCK.remote sidebar %9 dash /d
--sock $SOCK.remote sidebar %9 images /d
--sock $SOCK.remote sidebar %9 toggle /d" ]
	[ "$(tiled_panes)" -eq 1 ]
	no_messages
}

@test "mirror: no @bridge_dir sends no trailing directory argument" {
	mirror_window
	tmux set-option -w -u -t "$WIN" @bridge_dir
	sb dash "$OWNER"
	[ "$(cat "$CTL_LOG")" = "--sock $SOCK.remote sidebar %9 dash" ]
}

@test "mirror: a daemon without the verb falls back to today's H and I" {
	mirror_window
	local unknown='og-remote-bridge-ctl: unknown verb "sidebar"'
	STUB_CTL_ERR=$unknown sb dash "$OWNER"
	[ "$(cat "$CREW_DASH_LOG")" = "$OWNER" ]
	STUB_CTL_ERR=$unknown sb images "$OWNER"
	grep -qxF -- "--sock $SOCK.remote carousel %9" "$CTL_LOG"
	no_messages
}

@test "mirror: B against a daemon without the verb says so" {
	mirror_window
	STUB_CTL_ERR='og-remote-bridge-ctl: unknown verb "sidebar"' sb toggle "$OWNER"
	msg_logged "this bridge predates the sidebar — reopen it"
}

@test "mirror: another ctl error is shown with # doubled" {
	mirror_window
	STUB_CTL_ERR='boom #1' sb dash "$OWNER"
	msg_logged "boom ##1"
	[ ! -s "$CREW_DASH_LOG" ]
}

@test "bridged: a successful open stamps ok on the target pane and shows nothing" {
	manifest "$OWNER"
	sb --bridged images "$OWNER"
	[ "$(opt "$OWNER" @og_carousel)" = ok ]
	no_messages
	[ "$(cat "$TOGGLE_LOG")" = "AEYE_SPLIT=side AEYE_FLOAT=never AEYE_BRIDGED=1 TMUX_PANE=$OWNER" ]
	[ "$(opt "$(slot_id)" @og_sidebar)" = images ]
}

@test "bridged: verdicts for no images, no toggle and no crew" {
	sb --bridged images "$OWNER"
	[ "$(opt "$OWNER" @og_carousel)" = noimages ]
	manifest "$OWNER"
	OG_CAROUSEL_TOGGLE_BIN='@carousel_toggle@' sb --bridged images "$OWNER"
	[ "$(opt "$OWNER" @og_carousel)" = nobin ]
	no_crew
	sb --bridged dash "$OWNER"
	[ "$(opt "$OWNER" @og_carousel)" = nocrew ]
	no_messages
}

@test "bridged: a launch with no viewer stamps noslot" {
	manifest "$OWNER"
	STUB_NO_VIEWER=1 sb --bridged images "$OWNER"
	[ "$(opt "$OWNER" @og_carousel)" = noslot ]
}

@test "bridged: a toggle on a non-tmux carousel host stamps nopane" {
	manifest "$OWNER"
	no_crew
	STUB_MODE=kitty sb --bridged toggle "$OWNER"
	[ "$(opt "$OWNER" @og_carousel)" = nopane ]
}

@test "bridged: the verdict is cleared on entry" {
	tmux set-option -p -t "$OWNER" @og_carousel noimages
	sb --bridged dash "$OWNER"
	[ "$(opt "$OWNER" @og_carousel)" = ok ]
}

# --- width survives a switch with the production guard armed (#1221) ---

# guard_hook_lines: the production [30] gates and the hold hook, guard path replaced
# by a recorder (same as tests/pane-pref-width.bats).
guard_hook_lines() {
	local pat='^[[:space:]]*set-hook -g (window-layout-changed\[30\]|window-resized\[30\]|after-resize-pane\[10\])'
	if [[ -n ${TMUX_OG_CONF:-} ]]; then
		grep -E "$pat" "$TMUX_OG_CONF" |
			sed -E "s|/nix/store/[^ \"]*/bin/tmux-pane-pref-width|$RECORDER|g"
		return
	fi
	local placeholder='{{index .Paths.Scripts "tmux-pane-pref-width"}}' line
	while IFS= read -r line; do
		printf '%s\n' "${line//"$placeholder"/$RECORDER}"
	done < <(grep -E "$pat" config/tmux.conf.tmpl)
}

arm_guard_hooks() {
	GUARD="$PWD/scripts/tmux-pane-pref-width.sh"
	FORKS="$BATS_TEST_TMPDIR/forks.log"
	: >"$FORKS"
	RECORDER="$BATS_TEST_TMPDIR/pane-pref-recorder"
	cat >"$RECORDER" <<EOF
#!$BASH
printf '%s\n' "\$*" >>'$FORKS'
exec '$BASH' '$GUARD' "\$@"
EOF
	chmod +x "$RECORDER"
	local hooks="$BATS_TEST_TMPDIR/guard-hooks.conf"
	guard_hook_lines >"$hooks"
	[ "$(grep -c . "$hooks")" -eq 3 ]
	[ "$(grep -cF "$RECORDER #{q:window_id}" "$hooks")" -eq 2 ]
	if grep -q 'tmux-pane-pref-width' "$hooks"; then return 1; fi
	tmux source-file "$hooks"
}

# settle <pane>: wait until the pane's width and the guard's fork count have
# not changed for 0.5 s (cap 5 s).
settle() {
	local tries=0 stable=0 last="" now
	while ((tries < 50 && stable < 5)); do
		now="$(width_of "$1")/$(grep -c . "$FORKS" || true)"
		if [[ $now == "$last" ]]; then stable=$((stable + 1)); else stable=0 last=$now; fi
		sleep 0.1
		tries=$((tries + 1))
	done
}

# guarded_wide_window: 250 columns, the guard armed and proven armed by an
# unstamped crew-dash-side tile of 120 columns being pulled into 50..80.
guarded_wide_window() {
	tmux resize-window -t "$WIN" -x 250 -y 50
	local ctrl
	ctrl="$(hand_dash "$OWNER")"
	tmux resize-pane -t "$ctrl" -x 120
	[ "$(width_of "$ctrl")" -eq 120 ]
	arm_guard_hooks
	tmux select-layout -t "$WIN" "$(opt "$WIN" window_layout)"
	settle "$ctrl"
	[ "$(width_of "$ctrl")" -le 80 ]
	[ "$(width_of "$ctrl")" -ge 50 ]
	tmux kill-pane -t "$ctrl"
	: >"$FORKS"
}

@test "width survives I -> H -> I with the production guard armed" {
	manifest "$OWNER"
	guarded_wide_window
	sb images "$OWNER"
	settle "$(slot_id)"
	local w
	w="$(width_of "$(slot_id)")"
	[ "$w" -gt 80 ]
	sb dash "$OWNER"
	settle "$(slot_id)"
	[ "$(opt "$(slot_id)" @og_sidebar)" = dash ]
	[ "$(width_of "$(slot_id)")" -eq "$w" ]
	[ "$(opt "$(slot_id)" @pane_pref_width)" = 40,20,0,40 ]
	sb images "$OWNER"
	settle "$(slot_id)"
	[ "$(opt "$(slot_id)" @og_sidebar)" = images ]
	[ "$(width_of "$(slot_id)")" -eq "$w" ]
	[ "$(opt "$(slot_id)" @pane_pref_width)" = 40,20,0,40 ]
}

@test "width survives H -> I with the production guard armed" {
	manifest "$OWNER"
	guarded_wide_window
	sb dash "$OWNER"
	settle "$(slot_id)"
	local w
	w="$(width_of "$(slot_id)")"
	[ "$w" -eq 80 ]
	[ "$(opt "$(slot_id)" @pane_pref_width)" = 32,50,80,80 ]
	sb images "$OWNER"
	settle "$(slot_id)"
	[ "$(opt "$(slot_id)" @og_sidebar)" = images ]
	[ "$(width_of "$(slot_id)")" -eq "$w" ]
	[ "$(opt "$(slot_id)" @pane_pref_width)" = 32,50,80,80 ]
}
