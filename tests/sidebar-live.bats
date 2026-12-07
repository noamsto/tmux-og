#!/usr/bin/env bats
# Live proof that the SHIPPED wrapper (default window-list placement, left)
# loads the %if-gated side-status block on a real server. Asserts the value of
# each global option the block sets (width, style, format), so an upstream
# rename of any of them, which would reject its `set -g` line while the %if on
# side-status itself still passed, fails here. tmux-next ships a non-empty
# stock default, so the format is matched on its @og_side_row_ references and
# @window_label_id on the pieces.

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
	[ -n "${HOLD_PID:-}" ] && kill "$HOLD_PID" 2>/dev/null
	[ -n "${RECORDER_PID:-}" ] && kill "$RECORDER_PID" 2>/dev/null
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
	[ "$(t show -gv side-status-width)" = 40 ]
	[ "$(t show -gv side-status-style)" = 'fg=#{@thm_mauve},bg=#{@thm_bg}' ]
	[[ $(t show -gv side-status-format) == *'#{W:'*'#{E:@og_side_row_'* ]]
	# The row names its pieces; the window label lives in one of them.
	[[ $(t show -gv @og_side_row_identity) == *'@window_label_id'* ]]
	[[ $(t show -gv @og_side_row_line1) == *'@window_label_id'* ]]
	[[ $(t display-message -p -t s: '#{E:side-status-format[0]}') == *'┏'* ]]

	reflow=$(t show -gv @reflow_bin)
	t set-option -u -t s side-status
	[ -z "$(t show -v -t s side-status)" ]
	t run-shell "$reflow s 100 --force"
	[ "$(t show -v -t s side-status)" = left ]
}

# attach <cols> <rows> -- a pty client of that size on session s, so the binds
# see a real client_width and tmux reserves the sidebar columns. A client's
# stdin must stay open: EOF makes `script` type ^D into the pane.
attach() {
	script --version 2>/dev/null | grep -q util-linux || skip "no GNU-style script(1) for a pty"
	mkfifo "$BATS_TEST_TMPDIR/hold"
	sleep 120 >"$BATS_TEST_TMPDIR/hold" &
	HOLD_PID=$!
	script -qfc "stty cols $1 rows $2; exec $TMUX_BIN -L $SOCKET attach -t s" /dev/null \
		<"$BATS_TEST_TMPDIR/hold" >/dev/null 2>&1 &
	for _ in {1..50}; do
		CLIENT=$(t list-clients -F '#{client_name}' 2>/dev/null | head -n1)
		[ -n "$CLIENT" ] && [ -n "$(t show -gv @reflow_bin 2>/dev/null)" ] && break
		sleep 0.1
	done
	[ -n "$CLIENT" ]
	settle
}

# settle -- wait for the attach-time reflow and size negotiation to finish;
# fails when the state never stops changing.
settle() {
	local prev cur
	prev=
	for _ in {1..30}; do
		cur=$(t display-message -p -t s: '#{client_width}x#{window_width}|#{side-status}|#{side-status-width}')
		[ "$cur" = "$prev" ] && return 0
		prev=$cur
		sleep 0.2
	done
	return 1
}

# press <key> -- feed one key to the client through its key tables, as typed.
press() {
	t send-keys -K -c "$CLIENT" "$1"
	sleep 0.4
}

# prefixed <key> -- the prefix key, then <key>. A client's first prefix press
# is dropped, so the prefix is resent until the client sits in the prefix table.
prefixed() {
	for _ in {1..5}; do
		t send-keys -K -c "$CLIENT" '`'
		sleep 0.2
		[ "$(t list-clients -F '#{client_key_table}')" = prefix ] && break
	done
	press "$1"
}

# await <fn> <want> -- poll until <fn> prints <want>; fails when it never does.
await() {
	for _ in {1..25}; do
		[ "$("$1")" = "$2" ] && return 0
		sleep 0.1
	done
	[ "$("$1")" = "$2" ]
}

# base -- the global width: the shipped default until a key press rewrites it
# (and clears every session-scoped override).
base() { t show-options -gv side-status-width; }
width() { t display-message -p -t s: '#{side-status-width}'; }
wnum() { t display-message -p -t s: '#{window_index}'; }
# win_w -- the window's columns, which shrink by the sidebar width.
win_w() { t display-message -p -t s: '#{window_width}'; }

@test "M-J / M-K step to the next / previous window (wrapping) while the sidebar is shown" {
	t new-window -d -t s
	t new-window -d -t s
	attach 120 40
	t select-window -t s:1
	# A grid row jump of 2 would land elsewhere: the sidebar ignores @window_per.
	t set-option -t s @window_per 2
	press M-J
	await wnum 2
	press M-J
	await wnum 3
	press M-J
	await wnum 1
	press M-K
	await wnum 3
	press M-K
	await wnum 2
}

@test "M-J / M-K keep the grid row movement when no sidebar is drawn" {
	t new-window -d -t s
	t new-window -d -t s
	t new-window -d -t s
	# A client exactly as wide as the sidebar: tmux draws no sidebar for it.
	attach "$(base)" 40
	t select-window -t s:1
	[ "$(t display-message -p -t s: '#{e|>:#{client_width},#{side-status-width}}')" = 0 ]
	# Each press re-stamps the per-row count: a reflow after a window change rewrites it.
	t set-option -t s @window_per 2
	press M-J
	await wnum 3
	t set-option -t s @window_per 2
	press M-K
	await wnum 1
}

@test "prefix + M-Left / M-Right on the left sidebar's edge pane narrow / widen it by 5" {
	attach 120 40
	b=$(base)
	await width "$b"
	await win_w $((120 - b))
	prefixed M-Left
	await width $((b - 5))
	await win_w $((120 - b + 5))
	prefixed M-Right
	prefixed M-Right
	await width $((b + 5))
	await win_w $((115 - b))
}

@test "the sidebar width clamps at 10, at 200 and below the client width" {
	attach 250 40
	t set-option -t s side-status-width 12
	prefixed M-Left
	await width 10
	prefixed M-Left
	await width 10
	t set-option -t s side-status-width 198
	prefixed M-Right
	await width 200
	prefixed M-Right
	await width 200
}

@test "the sidebar width stops one column short of the client width" {
	cols=$(($(base) + 3))
	attach "$cols" 20
	prefixed M-Right
	await width $((cols - 1))
	prefixed M-Right
	await width $((cols - 1))
	await win_w 1
}

@test "a right sidebar mirrors the keys: its edge pane's M-Right narrows, M-Left widens" {
	t split-window -d -h -t s:1
	attach 120 40
	# Reflow re-derives the session's side-status from the global marker.
	t set-option -g @og_side_status right
	t set-option -t s side-status right
	settle
	t select-pane -t "$(t list-panes -t s:1 -F '#{pane_id} #{pane_left}' | sort -k2 -n | tail -n1 | cut -d' ' -f1)"
	b=$(base)
	prefixed M-Right
	await width $((b - 5))
	prefixed M-Left
	prefixed M-Left
	await width $((b + 5))
	# The leftmost pane is not the right sidebar's edge: M-Left is a plain resize.
	left=$(t list-panes -t s:1 -F '#{pane_id} #{pane_left}' | sort -k2 -n | head -n1 | cut -d' ' -f1)
	t select-pane -t "$left"
	before=$(t display-message -p -t "$left" '#{pane_width}')
	prefixed M-Left
	[ "$(width)" = $((b + 5)) ]
	[ "$(t display-message -p -t "$left" '#{pane_width}')" != "$before" ]
}

@test "a pane off the sidebar's edge resizes as the stock bind does" {
	t split-window -d -h -t s:1
	attach 120 40
	right=$(t list-panes -t s:1 -F '#{pane_id} #{pane_left}' | sort -k2 -n | tail -n1 | cut -d' ' -f1)
	t select-pane -t "$right"
	before=$(t display-message -p -t "$right" '#{pane_width}')
	prefixed M-Left
	await width "$(base)"
	[ "$(t display-message -p -t "$right" '#{pane_width}')" = $((before + 5)) ]
	# The left sidebar's far edge is not the right pane's: M-Right is a plain resize too.
	prefixed M-Right
	await width "$(base)"
}

@test "a floating pane at the sidebar's edge is not resized as the sidebar" {
	attach 120 40
	float=$(t new-pane -d -P -F '#{pane_id}' -t s:1 -x 50% -y 50% -X 0 -Y 0 'sleep 600') ||
		skip "this tmux cannot create a floating pane"
	t select-pane -t "$float"
	prefixed M-Left
	prefixed M-Right
	await width "$(base)"
}

# start_recorder -- a socat stub standing in for the bridge daemon on
# @bridge_sock: it records each ctl request's payload under $REC_DIR and answers
# the ack byte frame ctl waits for.
start_recorder() {
	command -v socat >/dev/null || skip "no socat for the bridge recorder"
	SOCK="$BATS_TEST_TMPDIR/d.sock"
	REC_DIR="$BATS_TEST_TMPDIR/rec"
	REC_WORK="$BATS_TEST_TMPDIR/rec-work"
	mkdir -p "$REC_DIR" "$REC_WORK"
	local rec="$BATS_TEST_TMPDIR/recorder.sh"
	cat >"$rec" <<-'EOF'
		set -uo pipefail
		w="$(mktemp -d "$REC_WORK/w.XXXXXX")"
		dd bs=1 count=5 status=none of="$w/hdr" || exit 0
		[[ $(stat -c %s "$w/hdr") -eq 5 ]] || exit 0
		read -r -a b < <(od -An -tu1 -N5 "$w/hdr")
		n=$((b[1] * 16777216 + b[2] * 65536 + b[3] * 256 + b[4]))
		: >"$w/payload"
		if ((n > 0)); then
			dd bs=1 count="$n" status=none of="$w/payload" || exit 0
		fi
		mv "$w" "$REC_DIR/frame.${w##*/}"
		printf '\007'
		head -c 4 /dev/zero
	EOF
	export REC_DIR REC_WORK
	socat "UNIX-LISTEN:$SOCK,fork" "EXEC:bash $rec" &
	RECORDER_PID=$!
	for _ in {1..50}; do
		[ -S "$SOCK" ] && break
		sleep 0.1
	done
	[ -S "$SOCK" ]
	t set-option -t s @bridge_sock "$SOCK"
}

# frames -- every recorded ctl payload, NULs shown as spaces, one per line.
frames() {
	local f
	for f in "$REC_DIR"/frame.*/payload; do
		[ -e "$f" ] && tr '\0' ' ' <"$f" && echo
	done
}

# await_frame <text> -- poll until some recorded payload contains <text>.
await_frame() {
	for _ in {1..30}; do
		[[ $(frames) == *"$1"* ]] && return 0
		sleep 0.2
	done
	[[ $(frames) == *"$1"* ]]
}

@test "a floating pane at the sidebar's edge of a mirror window forwards, not the sidebar" {
	start_recorder
	float=$(t new-pane -d -P -F '#{pane_id}' -t s:1 -x 50% -y 50% -X 0 -Y 0 'sleep 600') ||
		skip "this tmux cannot create a floating pane"
	t set-option -w -t s:1 @bridge_win 1
	t set-option -p -t "$float" @bridge_pane %9
	t select-pane -t "$float"
	attach 120 40
	[ "$(t display-message -p -t s:1 '#{pane_id}')" = "$float" ]
	b=$(base)
	prefixed M-Left
	await_frame "resize %9 L 5"
	[ "$(base)" = "$b" ]
	[ "$(width)" = "$b" ]
}

@test "a mirror window's edge pane resizes the sidebar, a non-edge pane forwards to the bridge" {
	start_recorder
	t split-window -d -h -t s:1
	attach 120 40
	t set-option -w -t s:1 @bridge_win 1
	left=$(t list-panes -t s:1 -F '#{pane_id} #{pane_left}' | sort -k2 -n | head -n1 | cut -d' ' -f1)
	right=$(t list-panes -t s:1 -F '#{pane_id} #{pane_left}' | sort -k2 -n | tail -n1 | cut -d' ' -f1)
	t set-option -p -t "$left" @bridge_pane %8
	t set-option -p -t "$right" @bridge_pane %9
	b=$(base)
	pw=$(t display-message -p -t "$right" '#{pane_width}')

	# Non-edge (the right pane of a left sidebar): forwarded, nothing local moves.
	t select-pane -t "$right"
	prefixed M-Left
	await_frame "resize %9 L 5"
	[ "$(base)" = "$b" ]
	[ "$(t display-message -p -t "$right" '#{pane_width}')" = "$pw" ]

	# Edge pane: the sidebar moves globally, and nothing more is forwarded.
	t select-pane -t "$left"
	prefixed M-Left
	await width $((b - 5))
	[ "$(base)" = $((b - 5)) ]
	[[ $(frames) != *"resize %8"* ]]
}

@test "a mouse edge drag's session-scoped width is promoted to the global one at drag end" {
	t new-session -d -s other -x 100 -y 40 -c "$PWD"
	t new-session -d -s mirror -x 100 -y 40 -c "$PWD"
	t set-option -w -t "$(t list-windows -t mirror -F '#{window_id}' | head -n1)" @bridge_win 1
	# Attach last: a command without a client runs in the most recently used
	# session, as a real drag-end runs in the dragging client's.
	attach 120 40
	b=$(base)
	# The shipped drag-end bind exists in the root table and runs the promoter.
	cmd=$(t list-keys -T root MouseDragEnd1SideStatusBorder | sed -E 's/^.*MouseDragEnd1SideStatusBorder +//')
	[[ $cmd == *'tmux-sidebar-resize'*' promote '* ]]
	# What upstream's MouseDrag1SideStatusBorder does on every drag event.
	new=$((b + 7))
	t set-option -t s side-status-width "$new"
	[ "$(t show-options -gv side-status-width)" = "$b" ]
	[ "$(t display-message -p -t other '#{side-status-width}')" = "$b" ]
	t if-shell -F 1 "$cmd"
	await base "$new"
	[ -z "$(t show-options -v -t s side-status-width)" ]
	[ "$(t display-message -p -t s '#{side-status-width}')" = "$new" ]
	[ "$(t display-message -p -t other '#{side-status-width}')" = "$new" ]
	[ "$(t display-message -p -t mirror '#{side-status-width}')" = "$new" ]
}

@test "a reflow keeps the keyboard width; a config reload returns to the default" {
	attach 120 40
	b=$(base)
	prefixed M-Left
	await width $((b - 5))
	[ "$(base)" = $((b - 5)) ]
	reflow=$(t show -gv @reflow_bin)
	t run-shell "$reflow s 120 --force"
	await width $((b - 5))
	t source-file "$(t display-message -p '#{config_files}' | cut -d, -f1)"
	[ "$(base)" = "$b" ]
	await width "$b"
}

@test "a resize writes one global width that every session and a mirror follow" {
	attach 120 40
	b=$(base)
	t new-session -d -s other -x 100 -y 40 -c "$PWD"
	t new-session -d -s mirror -x 100 -y 40 -c "$PWD"
	t set-option -w -t "$(t list-windows -t mirror -F '#{window_id}' | head -n1)" @bridge_win 1
	prefixed M-Left
	new=$((b - 5))
	await width "$new"
	[ "$(base)" = "$new" ]
	[ -z "$(t show-options -v -t s side-status-width)" ]
	[ -z "$(t show-options -v -t other side-status-width)" ]
	[ -z "$(t show-options -v -t mirror side-status-width)" ]
	[ "$(t display-message -p -t other '#{side-status-width}')" = "$new" ]
	[ "$(t display-message -p -t mirror '#{side-status-width}')" = "$new" ]
}

@test "a resize clears a pre-existing session override so the global value wins" {
	attach 120 40
	t new-session -d -s other -x 100 -y 40 -c "$PWD"
	# The pressing session carries an override at the clamp floor; the press must
	# rewrite the global and clear both overrides, leaving one shared 10.
	t set-option -t s side-status-width 10
	t set-option -t other side-status-width 12
	prefixed M-Left
	await width 10
	[ "$(base)" = 10 ]
	[ -z "$(t show-options -v -t s side-status-width)" ]
	[ -z "$(t show-options -v -t other side-status-width)" ]
	[ "$(t display-message -p -t other '#{side-status-width}')" = 10 ]
}

# strip_styles <row> -- <row> without its #[...] style markers, in REPLY.
strip_styles() {
	local s=$1 pre rest
	while [[ $s == *'#['*']'* ]]; do
		pre=${s%%'#['*}
		rest=${s#*'#['}
		s=$pre${rest#*']'}
	done
	REPLY=$s
}

# window_opt <index> <option> -- the window's own option value.
window_opt() { t show-options -wv -t "s:$1" "$2" 2>/dev/null; }

# first_content_row <format> <index> -- print "<cells>\t<row>" for that window's
# first content row (styles stripped, frame removed), where <cells> is the full
# rendered row's cell count; print nothing when the window has no content row.
# The current card frames its content "▌┃ <content> ┃"; every other card
# " │ <content> │".
first_content_row() {
	local row n re='range=window[|]([0-9]+)' cells
	while IFS= read -r row; do
		[[ $row =~ $re ]] || continue
		n=${BASH_REMATCH[1]}
		[ "$n" = "$2" ] || continue
		strip_styles "$row"
		# The full rendered row's cell count, margin included.
		cells=${#REPLY}
		# Normalise the active card's leading ▌ margin cell to a space before
		# cutting the frame.
		[[ $REPLY == '▌'* ]] && REPLY=${REPLY/▌/ }
		[[ $REPLY == ' ┃ '*' ┃' || $REPLY == ' │ '*' │' ]] || continue
		if [[ $REPLY == ' ┃ '* ]]; then
			REPLY=${REPLY#' ┃ '}
			REPLY=${REPLY%' ┃'}
		else
			REPLY=${REPLY#' │ '}
			REPLY=${REPLY%' │'}
		fi
		REPLY=${REPLY%"${REPLY##*[! ]}"}
		printf '%s\t%s\n' "$cells" "$REPLY"
		return 0
	done <<<"${1//'#[nl]'/$'\n'}"
	return 1
}

# first_border_row <format> <index> -- print "<cells>\t<row>" for that window's
# top rule (styles stripped), where <cells> is the full rendered row's cell
# count; print nothing when the window has no top rule.
first_border_row() {
	local row n re='range=window[|]([0-9]+)' cells
	while IFS= read -r row; do
		[[ $row =~ $re ]] || continue
		n=${BASH_REMATCH[1]}
		[ "$n" = "$2" ] || continue
		strip_styles "$row"
		[[ $REPLY == ' ╭'* || $REPLY == '▌┏'* ]] || continue
		cells=${#REPLY}
		printf '%s\t%s\n' "$cells" "$REPLY"
		return 0
	done <<<"${1//'#[nl]'/$'\n'}"
	return 1
}

@test "the sidebar draws a plain window as one row and a tagged window as two rows, line 2 at the content edge" {
	for n in {2..10}; do
		t new-window -d -t "s:$n" -c "$BATS_TEST_TMPDIR"
	done
	for _ in {1..50}; do
		[ -n "$(t show -gv @reflow_bin 2>/dev/null)" ] && break
		sleep 0.1
	done
	# Without a client reflow exits on an empty width, hence the forced width.
	t run-shell "$(t show -gv @reflow_bin) s 100 --force"
	# Window 1 stays out of the assertions: setup() opened it in the caller's
	# directory, so its title and git state depend on where bats runs.
	for n in {2..10}; do
		for _ in {1..100}; do
			[ -n "$(window_opt "$n" @window_label_rest_long)" ] && break
			sleep 0.1
		done
		[ -n "$(window_opt "$n" @window_label_rest_long)" ]
	done
	# No local script writes these, and no second reflow runs after them.
	t set-option -w -t s:9 @crew_repo zz-repo
	t set-option -w -t s:10 @bridge_win 1
	t set-option -w -t s:10 @bridge_crew_name zz-crew
	# An icon alone keeps window 2 on one row, the icon before its title.
	t set-option -w -t s:2 @window_icon_display ICON

	local fmt row n re='range=window[|]([0-9]+)'
	local -A rows line1 line2
	# E: expands the option in place: the format is too long for a client argument.
	fmt=$(t display-message -p -t s: '#{E:side-status-format[0]}')
	while IFS= read -r row; do
		[[ $row =~ $re ]] || continue
		n=${BASH_REMATCH[1]}
		strip_styles "$row"
		# A card's border rows hold no content; its content rows are framed
		# " │ <content><pad> │".
		[[ $REPLY == ' │ '*' │' ]] || continue
		REPLY=${REPLY#' │ '}
		REPLY=${REPLY%' │'}
		REPLY=${REPLY%"${REPLY##*[! ]}"}
		rows[$n]=$((${rows[$n]:-0} + 1))
		if [ "${rows[$n]}" = 1 ]; then line1[$n]=$REPLY; else line2[$n]=$REPLY; fi
	done <<<"${fmt//'#[nl]'/$'\n'}"

	local want ones=0 title icon
	for n in {2..10}; do
		title=$(window_opt "$n" @window_label_rest_long)
		strip_styles "$(window_opt "$n" @window_icon_display)"
		icon=$REPLY
		want=2
		if [ "$n" -lt 9 ] &&
			[ -z "$(window_opt "$n" @window_label_id)$(window_opt "$n" @window_claude_ago)" ]; then
			want=1
			ones=$((ones + 1))
		fi
		[ "${rows[$n]:-0}" = "$want" ]
		# The index rides the top border, never a content row: line 1 starts with
		# its metadata (or, on a one-row card, the icon/title), never with "N: ".
		[[ ${line1[$n]} != "$n: "* ]]
		if [ "$want" = 1 ]; then
			# The icon is no metadata: it sits before the title.
			[ "${line1[$n]}" = "${icon:+$icon }$title" ]
			continue
		fi
		# Line 2 starts at the card's content edge, with no indent.
		[ -z "${line2[$n]%%[! ]*}" ]
		[ "${line2[$n]}" = "$title" ]
	done
	[ "$ones" -ge 1 ]
	[[ ${line1[2]} == "ICON "* ]]
	[[ ${line1[9]} == "zz-repo"* ]]
	[[ ${line1[10]} == "zz-crew"* ]]
}

# The window index rides the top border whether or not the prefix key is held.
# This drives a real pty client and evaluates the production format in that
# client's context, so the prefix state is the server's own value, not a
# stand-in.
@test "the sidebar draws the window index on the top border with the prefix released and held" {
	for _ in {1..50}; do
		[ -n "$(t show -gv @reflow_bin 2>/dev/null)" ] && break
		sleep 0.1
	done
	# Without a client reflow exits on an empty width, hence the forced width.
	t run-shell "$(t show -gv @reflow_bin) s 100 --force"
	attach 120 40

	local n fmt off off_cells on on_cells rec off_content on_content sw
	n=$(t list-windows -t s -F '#{window_index}' | head -n1)
	sw=$(t display-message -p -t s: '#{side-status-width}')
	# The client is not in the prefix table yet: #{client_prefix} is false.
	[ "$(t list-clients -F '#{client_key_table}')" != prefix ]
	fmt=$(t display-message -p -c "$CLIENT" '#{E:side-status-format[0]}')
	rec=$(first_border_row "$fmt" "$n")
	off_cells=${rec%%$'\t'*}
	off=${rec#*$'\t'}
	# Prefix released: the index is on the top rule too.
	[[ $off == *" $n "* ]]
	off_content=$(first_content_row "$fmt" "$n")

	# Hold the prefix: the first press is dropped, so resend as `prefixed` does.
	for _ in {1..5}; do
		t send-keys -K -c "$CLIENT" '`'
		sleep 0.2
		[ "$(t list-clients -F '#{client_key_table}')" = prefix ] && break
	done
	[ "$(t list-clients -F '#{client_key_table}')" = prefix ]
	fmt=$(t display-message -p -c "$CLIENT" '#{E:side-status-format[0]}')
	rec=$(first_border_row "$fmt" "$n")
	on_cells=${rec%%$'\t'*}
	on=${rec#*$'\t'}
	# Prefix held: the index is still on the top border.
	[[ $on == *" $n "* ]]
	on_content=$(first_content_row "$fmt" "$n")

	# The index is on the top rule only: the rule is identical in both states,
	# width-1 cells, so the right corner column is identical, and the content
	# rows are unchanged.
	[ "$off_cells" = "$((sw - 1))" ]
	[ "$on_cells" = "$((sw - 1))" ]
	[ "$off" = "$on" ]
	[ "$off_content" = "$on_content" ]
}

# pill_fmt -- status-format[0] as the client's own prefix state expands it, with
# the statusline #() job dropped. A job's output reaches the line only when the
# job next completes (up to ~1s after the key), so the pill's colour must be
# native format text ahead of the job (#1468).
pill_fmt() {
	local fmt
	fmt=$(t show-options -gv 'status-format[0]')
	t display-message -p -c "$CLIENT" "${fmt%%#(*}"
}

# prefix_pill -- on the current window, the pill is red+bold with the prefix held and not
# red without it.
prefix_pill() {
	local red
	attach 120 40
	red=$(t show-options -gv @thm_red)
	[ "$(t list-clients -F '#{client_key_table}')" != prefix ]
	[[ $(pill_fmt) != *"fg=$red"* ]]
	for _ in {1..5}; do
		t send-keys -K -c "$CLIENT" '`'
		sleep 0.2
		[ "$(t list-clients -F '#{client_key_table}')" = prefix ] && break
	done
	[ "$(t list-clients -F '#{client_key_table}')" = prefix ]
	[[ $(pill_fmt) == *"fg=$red,bold"* ]]
}

@test "the session pill turns red from the status format on the prefix, local window" {
	prefix_pill
}

@test "the session pill turns red from the status format on the prefix, mirror window" {
	t set-option -w -t s: @bridge_win 1
	t set-option -w -t s: @bridge_host tp-g6
	prefix_pill
}
