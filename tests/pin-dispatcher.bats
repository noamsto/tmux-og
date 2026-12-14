#!/usr/bin/env bats
# Live proof for #1470: the gated [50] window hooks of the real generated config
# keep the stamped dispatcher window first. The test writes what the crew
# launcher writes (pane option @crew_role) and waits for the client-independent
# tmux-update-icons sweep to stamp @window_dispatcher_role; every move after
# that is the hooks' doing. #1486 adds tmux-group-windows (grouping by repo) and
# the @og_disp_session stamp; the script runs here both from the sweep (the real
# config substitutes it) and directly through a tmux shim on PATH.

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

	# The scripts call a bare tmux; point it at the scratch server.
	SHIM="$BATS_TEST_TMPDIR/shim"
	mkdir -p "$SHIM"
	printf '#!/bin/sh\nTMUX_TMPDIR="%s" exec "%s" -L pd "$@"\n' "$TMPDIR_PD" "$TMUX_BIN" >"$SHIM/tmux"
	chmod +x "$SHIM/tmux"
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

# settle -- the hook and sweep jobs in the server's process group have exited.
# The foreground run-shell queues behind the hooks' run-shell -b items, so every
# earlier job is spawned (and visible to ps) before the poll starts.
settle() {
	local pid pgid
	pid="$(tm display-message -p '#{pid}')"
	pgid="$(ps -o pgid= -p "$pid" 2>/dev/null | tr -d ' ')"
	tm run-shell true
	wait_for 10 jobs_done "$pid" "$pgid"
}
# -ww: BSD ps cuts piped lines at 79 columns, hiding the script name behind the
# interpreter's store path. Requiring the server's own row makes a failed ps a
# timeout instead of a false "settled". Jobs are matched by the pgid the server's
# row reports, never by ppid: the sweep spawns them with & disown, so they are
# re-parented to 1 while staying in that group. An unreadable pgid keeps polling
# rather than claiming "settled".
jobs_done() {
	local out
	out="$(ps -A -ww -o pid= -o pgid= -o args=)" || return 2
	[[ $2 =~ ^[0-9]+$ ]] || return 2
	awk -v pid="$1" -v pgid="$2" '$1 == pid { seen = 1 } $1 != pid && $2 == pgid && /tmux-(pin-dispatcher|group-windows|update-icons)/ { busy = 1 } END { exit !(seen && !busy) }' <<<"$out"
}

# jobs_busy -- jobs_done reports the group still busy. A function, not a bare
# `! jobs_done` in a test body, which bats discards (shellcheck SC2314).
jobs_busy() { ! jobs_done "$@"; }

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
	settle
	first_is "$w"
	tm set-option -gu @og_pin_dispatcher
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

# group -- run tmux-group-windows by hand against the scratch server.
group() {
	PATH="$SHIM:$PATH" bash "$BATS_TEST_DIRNAME/../scripts/tmux-group-windows.sh" "$(tm display-message -p -t main '#{session_id}')"
}
order() { tm list-windows -t main -F '#{window_id}' | paste -sd ' ' -; }
# order_is IDS -- the session's windows are IDS (space separated), in order.
order_is() { [ "$(order)" = "$1" ]; }
# mkw REPO -- append a window with @crew_repo REPO (none when empty); sets W.
mkw() {
	W="$(tm new-window -d -P -F '#{window_id}' -t main)"
	[ -z "$1" ] || tm set-option -w -t "$W" @crew_repo "$1"
}
# mkmirror KEY VALUE REPO -- append a window carrying mirror option KEY.
mkmirror() {
	W="$(tm new-window -d -P -F '#{window_id}' -t main)"
	tm set-option -w -t "$W" "$1" "$2"
	tm set-option -w -t "$W" @bridge_repo "$3"
}
disp_session_set() { [ -n "$(tm show-options -qv -t main @og_disp_session)" ]; }
disp_session_unset() { [ -z "$(tm show-options -qv -t main @og_disp_session)" ]; }
# sess_stamp_set / sess_stamp_unset SESSION -- the @og_disp_session stamp of SESSION.
sess_stamp_set() { [ -n "$(tm show-options -qv -t "$1" @og_disp_session)" ]; }
sess_stamp_unset() { [ -z "$(tm show-options -qv -t "$1" @og_disp_session)" ]; }
# count_swaps -- log every swap-window on the scratch server to $SWAPS.
count_swaps() {
	SWAPS="$BATS_TEST_TMPDIR/swaps"
	: >"$SWAPS"
	tm set-hook -g 'after-swap-window[90]' "run-shell \"echo x >>'$SWAPS'\""
}

@test "windows are grouped by @crew_repo in first-seen order" {
	start
	wait_for 10 disp_session_set
	local w1 w2 w3 w4 w5
	mkw a && w1=$W
	mkw b && w2=$W
	mkw a && w3=$W
	mkw c && w4=$W
	mkw b && w5=$W
	group
	wait_for 10 order_is "$DISP $w1 $w3 $w2 $w5 $w4"
}

@test "repo-less windows keep their place as their own group" {
	start
	wait_for 10 disp_session_set
	local w1 w2 w3 w4 w5
	mkw a && w1=$W
	mkw "" && w2=$W
	mkw b && w3=$W
	mkw a && w4=$W
	mkw "" && w5=$W
	group
	wait_for 10 order_is "$DISP $w1 $w4 $w2 $w3 $w5"
}

@test "mirror windows group with local ones by the @bridge_repo basename" {
	start
	wait_for 10 disp_session_set
	local w1 w2 w3 w4
	mkw foo && w1=$W
	mkw bar && w2=$W
	mkmirror @bridge_win 1 /home/x/foo && w3=$W
	mkmirror @bridge_placed 1 /srv/y/bar && w4=$W
	group
	wait_for 10 order_is "$DISP $w1 $w3 $w2 $w4"
}

@test "a grouped session is left alone by a second run" {
	start
	wait_for 10 disp_session_set
	local w1 w2 w3
	mkw a && w1=$W
	mkw b && w2=$W
	mkw a && w3=$W
	group
	wait_for 10 order_is "$DISP $w1 $w3 $w2"
	count_swaps
	group
	group
	sleep 0.5
	[ ! -s "$SWAPS" ]
	order_is "$DISP $w1 $w3 $w2"
}

@test "the sweep alone groups a dispatcher session" {
	start
	wait_for 10 disp_session_set
	local w1 w2 w3 w4
	mkw a && w1=$W
	mkw b && w2=$W
	mkw a && w3=$W
	mkw b && w4=$W
	wait_for 20 order_is "$DISP $w1 $w3 $w2 $w4"
	order_is "$DISP $w1 $w3 $w2 $w4"
}

@test "a missing @og_disp_session stamp is set for a dispatcher already first" {
	start
	wait_for 10 disp_session_set
	tm set-option -u -t main @og_disp_session
	group
	wait_for 10 disp_session_set
	disp_session_set
}

@test "a stamped, grouped dispatcher session is not re-stamped" {
	start
	wait_for 10 disp_session_set
	local w1 w2 w3
	mkw a && w1=$W
	mkw b && w2=$W
	mkw a && w3=$W
	group
	wait_for 10 order_is "$DISP $w1 $w3 $w2"
	local log="$BATS_TEST_TMPDIR/setopt" real="$SHIM/tmux"
	mkdir -p "$BATS_TEST_TMPDIR/logshim"
	# shellcheck disable=SC2016  # $1 and $@ expand in the generated shim
	printf '#!/bin/sh\n[ "$1" = set-option ] && echo "$*" >>"%s"\nexec "%s" "$@"\n' "$log" "$real" >"$BATS_TEST_TMPDIR/logshim/tmux"
	chmod +x "$BATS_TEST_TMPDIR/logshim/tmux"
	: >"$log"
	PATH="$BATS_TEST_TMPDIR/logshim:$PATH" bash "$BATS_TEST_DIRNAME/../scripts/tmux-group-windows.sh" "$(tm display-message -p -t main '#{session_id}')"
	[ ! -s "$log" ]
}

@test "grouping keeps the client on its window" {
	start
	wait_for 10 disp_session_set
	local w1 w2 w3
	mkw a && w1=$W
	mkw b && w2=$W
	mkw a && w3=$W
	tm select-window -t "$w2"
	group
	wait_for 10 order_is "$DISP $w1 $w3 $w2"
	[ "$(cur_id)" = "$w2" ]
}

@test "@og_pin_dispatcher off opts out of grouping" {
	start
	wait_for 10 disp_session_set
	tm set-option -g @og_pin_dispatcher off
	local w1 w2 w3
	mkw a && w1=$W
	mkw b && w2=$W
	mkw a && w3=$W
	group
	sleep 1
	[ "$(order)" = "$DISP $w1 $w2 $w3" ]
	tm set-option -gu @og_pin_dispatcher
}

@test "no dispatcher window means no grouping and no stamp" {
	tm new-session -d -s main -x 80 -y 24
	local w0 w1 w2 w3
	w0="$(cur_id)"
	mkw a && w1=$W
	mkw b && w2=$W
	mkw a && w3=$W
	group
	sleep 1
	[ "$(order)" = "$w0 $w1 $w2 $w3" ]
	disp_session_unset
}

@test "@og_disp_session is stamped with a dispatcher window and cleared when it dies" {
	start
	wait_for 10 disp_session_set
	local w
	w="$(tm new-window -d -P -F '#{window_id}' -t main)"
	tm kill-window -t "$DISP"
	wait_for 10 disp_session_unset
	disp_session_unset
	[ -n "$w" ]
}

@test "@og_disp_session is cleared on window-unlinked under the pin opt-out" {
	start
	wait_for 10 disp_session_set
	tm set-option -g @og_pin_dispatcher off
	tm new-window -d -P -F '#{window_id}' -t main >/dev/null
	tm kill-window -t "$DISP"
	wait_for 10 disp_session_unset
	disp_session_unset
	tm set-option -gu @og_pin_dispatcher
}

# window-unlinked fires with tmux's fallback (most recently active) session as
# format context, not the session that lost the window (#1510).
@test "closing a dispatcher window clears its own session's stamp, not the fallback's" {
	start
	wait_for 30 sess_stamp_set main
	tm new-session -d -s other -x 80 -y 24
	local odisp
	odisp="$(tm display-message -p -t other '#{window_id}')"
	tm set-option -p -t "$odisp" @crew_role super
	wait_for 30 sess_stamp_set other
	local w
	w="$(tm new-window -d -P -F '#{window_id}' -t main)"
	[ "$(tm display-message -p '#{session_name}')" = other ]
	tm kill-window -t "$DISP"
	wait_for 10 sess_stamp_unset main
	sess_stamp_unset main
	sess_stamp_set other
	[ -n "$w" ]
}

# labels -- the status-format[1] tab indices of main, styles stripped.
labels() {
	tm display-message -p -t main "$(tm show-options -gv 'status-format[1]')" |
		sed 's/#\[[^]]*\]//g' | grep -oE '(^| )[S0-9]+: ' | tr -d ' :' | paste -sd ' ' -
}

@test "the status line labels the dispatcher S and the workers 1..n" {
	start
	wait_for 10 disp_session_set
	local i
	for i in 1 2 3; do mkw "" >/dev/null; done
	[ "$(labels)" = "S 1 2 3" ]
}

@test "a session without a dispatcher keeps the raw indices" {
	tm new-session -d -s main -x 80 -y 24
	local i
	for i in 1 2 3; do tm new-window -d -t main; done
	[ "$(labels)" = "1 2 3 4" ]
}

@test "digit keys select the displayed window, shifted while a dispatcher holds the first slot" {
	tm new-session -d -s main -x 80 -y 24
	local keys n
	keys="$(tm list-keys -T prefix)"
	for n in 1 5 9; do
		grep -qE "prefix +$n +if-shell -F \"#\{@og_disp_session\}\" \{ select-window -t :=$((n + 1)) \} \{ select-window -t :=$n \}" <<<"$keys"
	done
}

# The helper's discriminating case: nothing else in this file tells the pgid
# match apart from the old ppid one, so a revert of jobs_done would stay green.
@test "the settle helper counts a re-parented sweep job as busy" {
	tm new-session -d -s probe -x 80 -y 24
	local pid pgid
	pid="$(tm display-message -p '#{pid}')"
	pgid="$(ps -o pgid= -p "$pid" 2>/dev/null | tr -d ' ')"
	# An unreadable group would make jobs_done return 2 forever and jobs_busy
	# report busy for the wrong reason, so require a real group first.
	[[ $pgid =~ ^[0-9]+$ ]]
	# Drain first: a sweep job already in the group, and the sh run-shell forks
	# below, are direct children of the server and must not supply the busy.
	wait_for 10 jobs_done "$pid" "$pgid"
	printf '#!/bin/sh\nsleep 2\n' >"$SHIM/tmux-pin-dispatcher"
	chmod +x "$SHIM/tmux-pin-dispatcher"
	# The sh exits right after backgrounding the job, so by the time it is
	# asserted only a re-parented job in the server's group can be busy.
	tm run-shell -b "$SHIM/tmux-pin-dispatcher &"
	sleep 0.2
	jobs_busy "$pid" "$pgid"
	wait_for 10 jobs_done "$pid" "$pgid"
}
