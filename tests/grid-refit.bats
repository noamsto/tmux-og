#!/usr/bin/env bats
# Tests scripts/tmux-grid-refit.sh (#749): the responsive dispatcher grid
# layout. The script reads only the dispatcher-published hints (window
# @crew_grid / @crew_grid_main_pct, pane @crew_role), keeps the lead pane as the
# main pane, and chooses main-vertical vs main-horizontal from the window's
# size — no-op on a non-grid or zoomed window. Runs the real script against a
# private, config-less tmux server (like tests/float-refit.bats), so its bare
# `tmux` calls hit real windows and panes, not fakes.
#
# The hook-coexistence case needs the pinned mkTmux (the grid-refit-tests
# check): it creates a real floating pane, which nixpkgs' stock tmux advertises
# via `list-commands new-pane` and then rejects at parse time. The #760
# layout-change regression likewise only reproduces on the pinned next-3.9.
#
# Retry budget for the "poll until <condition>" loops below (0.1s sleeps, so
# POLL_TRIES * 0.1 is the wall-clock bound in seconds): a backgrounded refit
# job has to fork, take its turn on tmux's single server thread, run its round
# trips, and (the lock holder) finish, all inside the budget. 3s covered a
# quiet dev box but not CI's CPU contention (#827) — a different case timed
# out each run there, never on the same condition twice.
POLL_TRIES=300

setup() {
	ORIG_PATH="$PATH"

	REPO_ROOT="$(cd "$(dirname "$BATS_TEST_FILENAME")/.." && pwd)"
	GRID="$REPO_ROOT/scripts/tmux-grid-refit.sh"
	FLOAT_SCRIPT="$REPO_ROOT/scripts/tmux-float-refit.sh"

	OG_TMUX_DIR="/tmp/og-gr-$$-${BATS_TEST_NUMBER}"
	export TMUX_TMPDIR="$OG_TMUX_DIR"
	export XDG_DATA_HOME="$BATS_TEST_TMPDIR/data"
	rm -rf "$OG_TMUX_DIR"
	mkdir -p "$TMUX_TMPDIR"
	unset TMUX
	# A private TMUX_TMPDIR does not isolate CLAUDE_STATUS_DIR (CLAUDE.md: it
	# defaults to a bare /tmp path shared by every tmux server on the machine)
	# — isolate it anyway rather than assume this script never grows a read.
	export CLAUDE_STATUS_DIR="$TMUX_TMPDIR/claude-status"
	# shellcheck disable=SC2174  # only the root itself must be owner-only
	mkdir -p -m 700 "$CLAUDE_STATUS_DIR"
	# The script's lock dir lives under TMPDIR and a direct call (no $TMUX)
	# names it after server "0", so parallel bats runs on one machine would
	# share it and a setup apply could lose the lock. The server inherits this
	# too, so hook-run jobs agree with the lock-loser test's formula.
	export TMPDIR="$TMUX_TMPDIR"

	OG_TEST_ISOLATED=1
	command -v tmux >/dev/null || skip "tmux not on PATH"

	# -f /dev/null: a real config would arm the window-resized hooks that run
	# these very scripts, invalidating the before/after comparisons below.
	# Four panes: one lead plus three roles, the shape a live grid has.
	tmux -f /dev/null new-session -d -s S -c "$TMUX_TMPDIR" -x 200 -y 50 3>&-
	WIN="$(tmux display-message -p -t S '#{window_id}')"
	tmux split-window -t "$WIN"
	tmux split-window -t "$WIN"
	tmux split-window -t "$WIN"
	LEAD=""
	ROLE_PANES=()
}

teardown() {
	# bats runs teardown even after a skip in setup: only kill a server setup isolated.
	[[ -n ${OG_TEST_ISOLATED:-} ]] || return 0
	# A test that put a tmux wrapper on PATH must not leave it in front of the
	# real tmux: a broken wrapper would make the kill-server below a silent
	# no-op, leaving a server that holds bats' output fd open forever.
	[[ -n ${ORIG_PATH:-} ]] && PATH="$ORIG_PATH"
	[[ -n ${LOCKDIR:-} ]] && rmdir "$LOCKDIR" 2>/dev/null || true
	# A job parked by install_hold_wrapper must not outlive its test.
	[[ -n ${HOLD:-} ]] && rm -f "$HOLD" || true
	tmux kill-server 2>/dev/null || true
	rm -rf "${OG_TMUX_DIR:-}"
}

# make_grid <lead_position>: tag the pane at the 1-based position
# <lead_position> as the lead and the rest as roles, and set @crew_grid=1.
# Leaves the lead pane id in LEAD and the rest in ROLE_PANES.
make_grid() {
	local lead_pos=$1 id i
	mapfile -t _ids < <(tmux list-panes -t "$WIN" -F '#{pane_id}')
	LEAD="${_ids[$((lead_pos - 1))]}"
	ROLE_PANES=()
	for i in "${!_ids[@]}"; do
		id="${_ids[$i]}"
		if [[ $id == "$LEAD" ]]; then
			tmux set-option -p -t "$id" @crew_role lead
		else
			tmux set-option -p -t "$id" @crew_role reviewer
			ROLE_PANES+=("$id")
		fi
	done
	tmux set-option -w -t "$WIN" @crew_grid 1
}

first_pane() { tmux list-panes -t "$WIN" -F '#{pane_id}' | head -1; }

# arm_grid_hooks — source the *production* grid-refit hook lines out of the
# rendered conf. That is what makes the #760 regression exercise the real
# `window-layout-changed` wiring rather than a hand-rolled copy. It only
# requires TMUX_OG_CONF to be set: on a pre-fix conf (no layout-change setter)
# it still sources the window-resized[10] line, and the caller's behavioral
# assertion then fails — that red is the regression's whole point.
arm_grid_hooks() {
	[ -n "${TMUX_OG_CONF:-}" ] || return 1
	[ -f "$TMUX_OG_CONF" ] || return 1
	HOOKS_FILE="$BATS_TEST_TMPDIR/grid-hooks.conf"
	grep -E '^[[:space:]]*set-hook .*tmux-grid-refit' "$TMUX_OG_CONF" >"$HOOKS_FILE"
	tmux source-file "$HOOKS_FILE"
}

# arm_refit_hooks — like arm_grid_hooks but sources both the float-refit and
# grid-refit production hook lines (window-resized, window-resized[10],
# window-layout-changed), so a resize storm exercises the shipped wiring
# rather than a hand-rolled copy (#793).
arm_refit_hooks() {
	[ -n "${TMUX_OG_CONF:-}" ] || return 1
	[ -f "$TMUX_OG_CONF" ] || return 1
	HOOKS_FILE="$BATS_TEST_TMPDIR/refit-hooks.conf"
	grep -E '^[[:space:]]*set-hook .*tmux-(grid|float)-refit' "$TMUX_OG_CONF" >"$HOOKS_FILE"
	tmux source-file "$HOOKS_FILE"
}

# start_logged_server — replace setup's server with one started under
# `tmux -v` (verbose mode can only be set at server start), writing
# tmux-server-<pid>.log into the cwd where it was launched. Re-creates the
# same 4-pane shape setup left, so make_grid and the rest of this file's
# helpers keep working against it.
start_logged_server() {
	tmux kill-server 2>/dev/null || true
	# kill-server returns before the old server has actually unbound the
	# socket; a new-session racing that teardown intermittently fails with
	# "server exited unexpectedly" (observed empirically). A fixed pause
	# clears it reliably; polling for the socket's disappearance does not,
	# since the stale socket can linger well past the old process's death.
	sleep 0.2
	mkdir -p "$BATS_TEST_TMPDIR/vlog"
	(cd "$BATS_TEST_TMPDIR/vlog" && tmux -v -f /dev/null new-session -d -s S -c "$TMUX_TMPDIR" -x 200 -y 50 3>&-)
	WIN="$(tmux display-message -p -t S '#{window_id}')"
	tmux split-window -t "$WIN"
	tmux split-window -t "$WIN"
	tmux split-window -t "$WIN"
	LEAD=""
	ROLE_PANES=()
}

# start_wrapped_server — like start_logged_server, but for a caller that has
# already put a `tmux` wrapper ahead of the real one on $PATH: a run-shell -b
# job inherits the server's own PATH from when it was launched, not the
# caller's PATH at fork time, so the wrapper only reaches a hook-forked peer
# if the server is (re)started after PATH is set. Re-creates the same 4-pane
# shape setup left.
start_wrapped_server() {
	tmux kill-server 2>/dev/null || true
	sleep 0.2
	tmux -f /dev/null new-session -d -s S -c "$TMUX_TMPDIR" -x 200 -y 50 3>&-
	WIN="$(tmux display-message -p -t S '#{window_id}')"
	tmux split-window -t "$WIN"
	tmux split-window -t "$WIN"
	tmux split-window -t "$WIN"
	LEAD=""
	ROLE_PANES=()
}

# install_hold_wrapper — put a `tmux` wrapper ahead of the real one on PATH
# that parks a hook-run job at its first tmux call while "$HOLD" exists. A job
# is told apart from the test shell by $TMUX (the server sets it for run-shell
# jobs; setup unsets it here). Call it before start_logged_server: a job
# inherits the server's PATH, not the test's. The wait is bounded (60s) so a
# parked job exits even if nothing releases it.
#
# Why: the first tmux call is the job's pending-marker clear. Until it runs,
# every event of a burst fails the hook gate (pending == signature) and forks
# nothing; once it has run, an event landing before the job's stamp forks a
# harmless follow-up run. Parking the job makes "one run per burst" exact
# instead of a race between the storm sender and the job's startup (#1451).
install_hold_wrapper() {
	local real_tmux wrapdir
	real_tmux="$(command -v tmux)"
	wrapdir="$BATS_TEST_TMPDIR/tmux-hold-wrap"
	HOLD="$BATS_TEST_TMPDIR/refit-hold"
	mkdir -p "$wrapdir"
	cat >"$wrapdir/tmux" <<WRAP
#!$BASH
if [[ -n \${TMUX:-} && -e "$HOLD" ]]; then
	: >"$HOLD.blocked"
	n=0
	while [[ -e "$HOLD" ]] && ((n++ < 3000)); do sleep 0.02; done
fi
exec "$real_tmux" "\$@"
WRAP
	chmod +x "$wrapdir/tmux"
	PATH="$wrapdir:$PATH"
}

# hold_refit_jobs / wait_job_held / release_held_jobs — park the next
# hook-run job, wait until one is parked, let it go. Never call settle()
# between hold and release: it waits for every job to finish.
hold_refit_jobs() {
	rm -f "$HOLD.blocked"
	: >"$HOLD"
}
wait_job_held() {
	local tries=0
	while ((tries < POLL_TRIES)); do
		[ -e "$HOLD.blocked" ] && return 0
		sleep 0.1
		((tries++)) || true
	done
	return 1
}
release_held_jobs() { rm -f "$HOLD"; }

# wait_no_clients — the storm's control client has exited from the test's
# side; wait until the server has processed its loss too, so no late event
# can land after the release.
wait_no_clients() {
	local tries=0
	while ((tries < POLL_TRIES)); do
		[ -z "$(tmux list-clients 2>/dev/null)" ] && return 0
		sleep 0.1
		((tries++)) || true
	done
	return 1
}

# refit_jobs <basename> — count job_run lines for a script by basename (job.c
# logs "job_run: cmd=..." twice per forked job — once from the parent, once
# from the child — both at fork time, so callers compare counts across a
# storm, never treat this as an absolute job count, and never as a
# completion signal: see settle() below for that). Prints 0 and never fails
# the test when the log has no matching job yet.
refit_jobs() {
	cat "$BATS_TEST_TMPDIR"/vlog/tmux-server-*.log 2>/dev/null | grep -c "job_run: cmd=.*/$1 " || true
}

# storm — a same-size resize storm shaped like the bridge daemon's: a
# refresh-client to the observer's own current size, then one
# refresh-client -C @N:<WxH> per window at ITS OWN current size (nothing
# actually changes size). tmux-next's refresh-client -C recalculates every
# window on the server and re-fires window-resized/window-layout-changed
# regardless (docs/agents/performance.md), which is the fork storm under test.
storm() {
	local win w h cmds
	cmds=""
	while IFS= read -r win; do
		read -r w h <<<"$(tmux display-message -p -t "$win" '#{window_width} #{window_height}')"
		cmds+="refresh-client -C ${win}:${w}x${h}"$'\n'
	done < <(tmux list-windows -a -F '#{window_id}')
	{
		printf 'refresh-client -C 200x50\n'
		printf '%s' "$cmds"
		sleep 0.5
	} | tmux -C attach -t S >/dev/null 2>&1
}

# settle — lets any backgrounded refit job start and log before the next
# count read. The flat 1s quiet window stays: callers use it to prove a second
# quiet interval forks nothing, which no observable can shorten into a poll.
#
# Under a -v logged server it then waits (bounded) until every forked job has
# finished, by matching job.c's once-per-job "run job" and "job died" log lines
# ("job_run: cmd=" fires twice at fork time and cannot mark completion). Unlike
# the script's lock, this also covers the in-process fast path.
settle() {
	sleep 1
	[ -d "$BATS_TEST_TMPDIR/vlog" ] || return 0
	local started died tries
	tries=0
	while ((tries < POLL_TRIES)); do
		started=$(cat "$BATS_TEST_TMPDIR"/vlog/tmux-server-*.log 2>/dev/null | grep -c '^[0-9.]* run job ' || true)
		died=$(cat "$BATS_TEST_TMPDIR"/vlog/tmux-server-*.log 2>/dev/null | grep -c '^[0-9.]* job died ' || true)
		[ "$started" = "$died" ] && return 0
		sleep 0.1
		((tries++)) || true
	done
	echo "settle: $started refit job(s) started, $died finished" >&2
	return 1
}

# wait_stable_refit <script_basename> [quiet_tries]
# Polls refit_jobs until the count stays unchanged for quiet_tries consecutive
# polls (0.1s apart).  Returns the stable count.  Use after settle() to let a
# refit job that hasn't forked yet (its job_run not yet in the log) finish
# before taking the pre-storm baseline, so a late job does not inflate the
# post-storm count.  quiet_tries defaults to 30 = ~3s quiet window.  Bounded
# by POLL_TRIES total tries (~30s); on exhaustion prints the last count and
# lets the caller's assertion catch any instability.
wait_stable_refit() {
	local name="$1" quiet="${2:-30}" prev="" cur tries stable
	prev=""
	stable=0
	tries=0
	while ((tries < POLL_TRIES)); do
		cur="$(refit_jobs "$name")"
		if [ "$cur" = "$prev" ]; then
			((stable++)) || true
			[ "$stable" -ge "$quiet" ] && {
				echo "$cur"
				return 0
			}
		else
			stable=0
		fi
		prev="$cur"
		sleep 0.1
		((tries++)) || true
	done
	echo "$cur"
}

# dump_refit_state <delta> — prints the refit gate's state to stderr just before
# a test fails with @grid_refit_layout still "stale". A pending marker still
# set means the job's snapshot call never ran; unset means it exited later.
# Every command tolerates failure so the dump never replaces the assertion.
dump_refit_state() {
	local pending live
	pending="$(tmux show-options -wqv -t "$WIN" @grid_refit_pending 2>/dev/null || true)"
	live="$(tmux display-message -p -t "$WIN" '#{window_width}x#{window_height}:#{@crew_grid_main_pct}:#{@grid_refit_min_role_cols}:#{@grid_refit_aspect}:#{P:#{?pane_floating_flag,,#{pane_id}.#{pane_left}.#{pane_top}.#{pane_width}.#{pane_height}.#{@crew_role} }}' 2>/dev/null || true)"
	{
		echo "dump_refit_state: delta=$1 grid_refit_jobs=$(refit_jobs tmux-grid-refit)"
		if [ -z "$pending" ]; then
			echo "dump_refit_state: pending=unset"
		elif [ "$pending" = "$live" ]; then
			echo "dump_refit_state: pending=$pending (== live signature)"
		else
			echo "dump_refit_state: pending=$pending (!= live signature)"
		fi
		echo "dump_refit_state: live_signature=$live"
		echo "dump_refit_state: @grid_refit_sig=$(tmux show-options -wqv -t "$WIN" @grid_refit_sig 2>/dev/null || true)"
		echo "dump_refit_state: @grid_refit_layout=$(tmux show-options -wqv -t "$WIN" @grid_refit_layout 2>/dev/null || true)"
		echo "dump_refit_state: window size: $(tmux display-message -p -t "$WIN" '#{window_width}x#{window_height}' 2>/dev/null || true)"
		echo "dump_refit_state: panes:"
		tmux list-panes -t "$WIN" -F '#{pane_id} #{pane_left} #{pane_top} #{pane_width}x#{pane_height} #{@crew_role}' 2>&1 || true
		echo "dump_refit_state: jobs started: $(cat "$BATS_TEST_TMPDIR"/vlog/tmux-server-*.log 2>/dev/null | grep -c '^[0-9.]* run job ' || true)"
		echo "dump_refit_state: jobs died: $(cat "$BATS_TEST_TMPDIR"/vlog/tmux-server-*.log 2>/dev/null | grep -c '^[0-9.]* job died ' || true)"
		# The hook's own `set -wF @grid_refit_pending` is not logged (commands run
		# from a hook fire no after-hooks): a `-uw @grid_refit_pending` line means
		# the script's snapshot call ran.
		echo "dump_refit_state: last refit job lifecycle and script @grid_refit writes in the server log:"
		cat "$BATS_TEST_TMPDIR"/vlog/tmux-server-*.log 2>/dev/null | grep -E 'run job .*tmux-grid-refit|job died .*tmux-grid-refit|hook_arguments=-(uw|w) .*@grid_refit' | cut -c1-200 | tail -40 || true
	} >&2 || true
}

# dump_demoted_lead_state — prints the restore path's state to stderr when the
# #793 demoted-lead restore poll gives up (#1181). One hypothesis (unreproduced): a lock loser
# exiting in the instant between the holder's apply returning and its EXIT-trap
# rmdir. That race leaves no pending marker, a stale @grid_refit_sig naming the
# lead and no lock dir (the holder's rmdir follows within microseconds); a lock
# dir still present means a hung or crashed holder inside the 60s stale window.
# The lock dir records no owner pid, so its age stands in. Every command
# tolerates failure so the dump never replaces the assertion.
dump_demoted_lead_state() {
	local f
	{
		echo "dump_demoted_lead_state: lead=$LEAD first_pane=$(first_pane)"
		echo "dump_demoted_lead_state: @grid_refit_pending=$(tmux show-options -wqv -t "$WIN" @grid_refit_pending 2>/dev/null || true)"
		echo "dump_demoted_lead_state: @grid_refit_sig=$(tmux show-options -wqv -t "$WIN" @grid_refit_sig 2>/dev/null || true)"
		echo "dump_demoted_lead_state: @grid_refit_layout=$(tmux show-options -wqv -t "$WIN" @grid_refit_layout 2>/dev/null || true)"
		echo "dump_demoted_lead_state: window size: $(tmux display-message -p -t "$WIN" '#{window_width}x#{window_height}' 2>/dev/null || true)"
		echo "dump_demoted_lead_state: panes:"
		tmux list-panes -t "$WIN" -F '#{pane_id} #{pane_index} #{pane_left} #{pane_top} #{pane_width}x#{pane_height} #{@crew_role}' 2>&1 || true
		echo "dump_demoted_lead_state: lock dirs (name, mtime; no owner pid is recorded):"
		for f in "$TMUX_TMPDIR"/og-grid-refit.lock.*; do
			[ -e "$f" ] || continue
			echo "  ${f##*/} mtime=$(stat -c %Y "$f" 2>/dev/null || stat -f %m "$f" 2>/dev/null || true) now=$(date +%s)"
		done
		echo "dump_demoted_lead_state: jobs started: $(cat "$BATS_TEST_TMPDIR"/vlog/tmux-server-*.log 2>/dev/null | grep -c '^[0-9.]* run job ' || true)"
		echo "dump_demoted_lead_state: jobs died: $(cat "$BATS_TEST_TMPDIR"/vlog/tmux-server-*.log 2>/dev/null | grep -c '^[0-9.]* job died ' || true)"
		echo "dump_demoted_lead_state: refit job lifecycle, layout commands and script @grid_refit writes in the server log:"
		cat "$BATS_TEST_TMPDIR"/vlog/tmux-server-*.log 2>/dev/null | grep -E 'run job .*tmux-grid-refit|job died .*tmux-grid-refit|hook_arguments=-(uw|w) .*@grid_refit|message: client-[0-9]* command: (swap-pane|select-layout)' | cut -c1-200 | tail -60 || true
	} >&2 || true
}

# #760 reproduces only on the pinned next-3.9: upstream <=3.7c already collapses
# the freed cells back to the pre-split sibling, so on such a tmux the behavior
# assertions below hold with no fix at all. Skip rather than report a green that
# proves nothing (gate on the live server's version, never `tmux -V`, per CLAUDE.md).
layout_bug_reproduces() {
	case "$(tmux display-message -p '#{version}')" in
	next-3.9*) return 0 ;;
	*) return 1 ;;
	esac
}

@test "wide window: main-vertical at the configured share, lead promoted to first" {
	# Lead is the LAST pane, so the swap path is exercised, not just the order.
	make_grid 4

	run bash "$GRID" "$WIN"
	[ "$status" -eq 0 ]

	[ "$(first_pane)" = "$LEAD" ]
	[ "$(tmux show-options -w -v -t "$WIN" main-pane-width)" = "60%" ]

	local lead_w role_w
	lead_w="$(tmux display-message -p -t "$LEAD" '#{pane_width}')"
	# ~60% of 200; slack for the layout's border accounting.
	[ "$lead_w" -ge 115 ]
	for role in "${ROLE_PANES[@]}"; do
		role_w="$(tmux display-message -p -t "$role" '#{pane_width}')"
		[ "$lead_w" -gt "$role_w" ]
	done
}

@test "narrow/tall window: main-horizontal at the configured share" {
	tmux resize-window -t "$WIN" -x 60 -y 40
	make_grid 3

	run bash "$GRID" "$WIN"
	[ "$status" -eq 0 ]

	[ "$(first_pane)" = "$LEAD" ]
	[ "$(tmux show-options -w -v -t "$WIN" main-pane-height)" = "60%" ]

	local lead_top role_top
	lead_top="$(tmux display-message -p -t "$LEAD" '#{pane_top}')"
	# The lead spans the window width and the roles sit in a row below it.
	[ "$(tmux display-message -p -t "$LEAD" '#{pane_width}')" -eq 60 ]
	for role in "${ROLE_PANES[@]}"; do
		role_top="$(tmux display-message -p -t "$role" '#{pane_top}')"
		[ "$role_top" -gt "$lead_top" ]
	done
}

@test "window without @crew_grid is untouched" {
	make_grid 3
	tmux set-option -w -u -t "$WIN" @crew_grid

	local before after
	before="$(tmux display-message -p -t "$WIN" '#{window_layout}')"

	run bash "$GRID" "$WIN"
	[ "$status" -eq 0 ]

	after="$(tmux display-message -p -t "$WIN" '#{window_layout}')"
	[ "$before" = "$after" ]
	# No signature write either: the script returned before claiming.
	run tmux show-options -w -v -t "$WIN" @grid_refit_sig
	[ "$status" -ne 0 ]
}

@test "zoomed grid window is untouched" {
	make_grid 3
	tmux resize-pane -t "$WIN" -Z
	[ "$(tmux display-message -p -t "$WIN" '#{window_zoomed_flag}')" = 1 ]

	local before after
	before="$(tmux display-message -p -t "$WIN" '#{window_layout}')"

	run bash "$GRID" "$WIN"
	[ "$status" -eq 0 ]

	after="$(tmux display-message -p -t "$WIN" '#{window_layout}')"
	[ "$before" = "$after" ]
	run tmux show-options -w -v -t "$WIN" @grid_refit_sig
	[ "$status" -ne 0 ]

	tmux resize-pane -t "$WIN" -Z
}

@test "idempotent: repeated calls converge and never re-notify" {
	make_grid 3

	bash "$GRID" "$WIN"
	local one sig
	one="$(tmux display-message -p -t "$WIN" '#{window_layout}')"
	sig="$(tmux show-options -w -v -t "$WIN" @grid_refit_sig)"
	[ -n "$sig" ]

	local i
	for i in 1 2 3; do
		bash "$GRID" "$WIN"
		[ "$(tmux display-message -p -t "$WIN" '#{window_layout}')" = "$one" ]
	done
	[ "$(tmux show-options -w -v -t "$WIN" @grid_refit_sig)" = "$sig" ]
}

@test "a peer's stale @grid_refit_sig read cannot outrun this run's own write (#827)" {
	# make_grid 1 puts the lead first, so select-layout is the only
	# layout-mutating command and its window-layout-changed hook forks a peer
	# while this run is still applying. The tmux wrapper below stalls any
	# standalone @grid_refit_sig write (the pre-fix apply issued one), so the
	# peer's stale read lands first every time; the fixed apply bundles the
	# write with select-layout and is never stalled. Without the fix the peer
	# takes the apply branch, which never stamps @grid_refit_layout.
	arm_grid_hooks || skip "TMUX_OG_CONF unset (run via the grid-refit-tests derivation)"
	# That call already armed setup()'s server, but the server below is a
	# fresh one (started under the delaying wrapper) that needs its own.

	# Put the delaying wrapper on PATH *before* starting the server it will
	# run under: a run-shell -b job inherits the server process's own PATH,
	# not this test's PATH at fork time, so the wrapper only reaches the
	# hook-forked peer if the server was launched with it already in place.
	local real_tmux wrapdir
	real_tmux="$(command -v tmux)"
	wrapdir="$BATS_TEST_TMPDIR/tmux-delay-wrap"
	mkdir -p "$wrapdir"
	cat >"$wrapdir/tmux" <<WRAP
#!$BASH
sig=0 layout=0
for a in "\$@"; do
	[[ \$a == "@grid_refit_sig" ]] && sig=1
	[[ \$a == "select-layout" ]] && layout=1
done
((sig && !layout)) && sleep 2
exec "$real_tmux" "\$@"
WRAP
	chmod +x "$wrapdir/tmux"
	PATH="$wrapdir:$PATH"
	start_wrapped_server

	make_grid 1
	arm_grid_hooks
	bash "$GRID" "$WIN"

	local tries stamp
	tries=0
	stamp=""
	while ((tries < POLL_TRIES)); do
		stamp="$(tmux show-options -wqv -t "$WIN" @grid_refit_layout 2>/dev/null || true)"
		[ -n "$stamp" ] && break
		sleep 0.1
		((tries++)) || true
	done
	[ -n "$stamp" ]
}

@test "concurrent refits cannot demote the lead" {
	make_grid 4

	local last i p1 p2
	for i in 1 2 3 4 5; do
		# Re-arm: move the lead away from first and clear the signature so
		# both invocations decide to lay the window out.
		last="$(tmux list-panes -t "$WIN" -F '#{pane_id}' | tail -1)"
		[ "$last" = "$LEAD" ] || tmux swap-pane -d -s "$LEAD" -t "$last"
		tmux set-option -w -u -t "$WIN" @grid_refit_sig

		bash "$GRID" "$WIN" &
		p1=$!
		bash "$GRID" "$WIN" &
		p2=$!
		wait "$p1" "$p2"

		# Assert before the next re-arm and before any healing run: a final
		# serial call would re-apply a demoted lead (the signature carries
		# $lead and the skip needs lead==first), masking a broken lock.
		[ "$(first_pane)" = "$LEAD" ]
	done

	# The mkdir lock serializes the non-idempotent swap, so no racing pair
	# leaves the lead demoted to a role column (#749's exact symptom).
	bash "$GRID" "$WIN"
	[ "$(tmux show-options -w -v -t "$WIN" main-pane-width)" = "60%" ]
}

@test "no target argument: no-op, exits 0" {
	run bash "$GRID"
	[ "$status" -eq 0 ]

	run bash "$GRID" ""
	[ "$status" -eq 0 ]
}

@test "resize fires both indexed window-resized hooks" {
	# Grow the window: upstream's float clamp only ever shrinks, so a float
	# that grows is proof tmux-float-refit's hook actually ran.
	tmux resize-window -t "$WIN" -x 100 -y 30
	make_grid 3

	if ! tmux new-pane -t "$WIN" -x 90% -y 90% -X 5% -Y 5% -B heavy 2>/dev/null; then
		skip "this tmux cannot create a floating pane"
	fi
	local floating
	floating="$(tmux list-panes -t "$WIN" -F '#{pane_floating_flag}' | tr -d '\n')"
	case "$floating" in
	*1*) ;;
	*) skip "this tmux does not report pane_floating_flag" ;;
	esac
	FLOAT="$(tmux list-panes -t "$WIN" -f '#{pane_floating_flag}' -F '#{pane_id}')"
	tmux set-option -p -t "$FLOAT" @float_geom '90% 90% 5% 5%'

	# Index 0 = float refit, index 10 = grid refit: neither clobbers the other.
	tmux set-hook -g window-resized "run-shell -b 'bash $FLOAT_SCRIPT #{q:window_id}'"
	tmux set-hook -g window-resized[10] "run-shell -b 'bash $GRID #{q:window_id}'"

	tmux resize-window -t "$WIN" -x 200 -y 50

	local gw fw tries
	gw=""
	fw=0
	tries=0
	while ((tries < POLL_TRIES)); do
		gw="$(tmux show-options -w -v -t "$WIN" main-pane-width 2>/dev/null || true)"
		fw="$(tmux display-message -p -t "$FLOAT" '#{pane_width}' 2>/dev/null || true)"
		[[ $gw == "60%" && ${fw:-0} -ge 170 ]] && break
		sleep 0.1
		((tries++)) || true
	done
	# grid-refit fired (layout applied) and float-refit fired (float grew to
	# its 90% creation width against the larger window).
	[ "$gw" = "60%" ]
	[ "${fw:-0}" -ge 170 ]
}

@test "carousel split then kill re-normalises the grid via the production hook (#760)" {
	arm_grid_hooks || skip "TMUX_OG_CONF unset (run via the grid-refit-tests derivation)"
	layout_bug_reproduces || skip "#760 reproduces only on the pinned next-3.9 tmux this server is not"

	# make_grid 1 puts the lead first, so the split below is the aeye shape:
	# a carousel-like pane split off the lead, then killed. No resize fires.
	make_grid 1
	bash "$GRID" "$WIN"

	local before carousel lead_now tries
	before="$(tmux display-message -p -t "$LEAD" '#{pane_width}')"
	[ "$before" -ge 115 ]

	tmux split-window -h -t "$LEAD"
	carousel="$(tmux list-panes -t "$WIN" -F '#{pane_id}' | tail -1)"

	tries=0
	lead_now=0
	while ((tries < POLL_TRIES)); do
		lead_now="$(tmux display-message -p -t "$LEAD" '#{pane_width}' 2>/dev/null || echo 0)"
		[ "$lead_now" -ge 115 ] && break
		sleep 0.1
		((tries++)) || true
	done
	# While the carousel is open the lead keeps its share (the carousel joins
	# the role column) — not the ~59 the raw redistribution left.
	[ "$lead_now" -ge 115 ]

	tmux kill-pane -t "$carousel"

	tries=0
	lead_now=0
	while ((tries < POLL_TRIES)); do
		lead_now="$(tmux display-message -p -t "$LEAD" '#{pane_width}' 2>/dev/null || echo 0)"
		[ "$lead_now" = "$before" ] && break
		sleep 0.1
		((tries++)) || true
	done
	# Closing the carousel restores exactly the grid the window had before.
	[ "$lead_now" = "$before" ]
}

@test "a floating pane does not churn the grid layout (#760 float filter)" {
	arm_grid_hooks || skip "TMUX_OG_CONF unset (run via the grid-refit-tests derivation)"
	grep -q 'window-layout-changed' "$HOOKS_FILE" || skip "rendered conf carries no window-layout-changed grid hook"

	tmux resize-window -t "$WIN" -x 200 -y 50
	make_grid 3
	bash "$GRID" "$WIN"

	local sig lead_before float
	sig="$(tmux show-options -w -v -t "$WIN" @grid_refit_sig)"
	[ -n "$sig" ]
	lead_before="$(tmux display-message -p -t "$LEAD" '#{pane_width}')"

	if ! tmux new-pane -t "$WIN" -x 90% -y 90% -X 5% -Y 5% -B heavy 2>/dev/null; then
		skip "this tmux cannot create a floating pane"
	fi
	float="$(tmux list-panes -t "$WIN" -f '#{pane_floating_flag}' -F '#{pane_id}')"
	[ -n "$float" ]
	sleep 0.5
	# window-layout-changed fires on the float, but the float is excluded from
	# the tiled set, so the signature and the lead width are untouched.
	[ "$(tmux show-options -w -v -t "$WIN" @grid_refit_sig)" = "$sig" ]
	[ "$(tmux display-message -p -t "$LEAD" '#{pane_width}')" = "$lead_before" ]

	tmux kill-pane -t "$float"
	sleep 0.5
	[ "$(tmux show-options -w -v -t "$WIN" @grid_refit_sig)" = "$sig" ]
	[ "$(tmux display-message -p -t "$LEAD" '#{pane_width}')" = "$lead_before" ]
}

@test "a same-size resize storm forks no refit job on plain windows (#793)" {
	arm_refit_hooks || skip "TMUX_OG_CONF unset (run via the grid-refit-tests derivation)"
	start_logged_server
	tmux new-window -d -t S:
	tmux new-window -d -t S:
	tmux new-window -d -t S:
	arm_refit_hooks
	settle

	local g0 f0
	g0="$(wait_stable_refit tmux-grid-refit)"
	f0="$(wait_stable_refit tmux-float-refit)"
	storm
	settle
	# Plain windows: neither script could have done anything, so the
	# in-process gates must not fork either one.
	[ "$(refit_jobs tmux-grid-refit)" = "$g0" ]
	[ "$(refit_jobs tmux-float-refit)" = "$f0" ]
}

@test "an already laid-out grid forks no refit on a same-size storm, and settles (#793)" {
	arm_refit_hooks || skip "TMUX_OG_CONF unset (run via the grid-refit-tests derivation)"
	start_logged_server
	make_grid 1
	arm_refit_hooks
	bash "$GRID" "$WIN"

	# Poll for the post-apply window-layout-changed run to stamp
	# @grid_refit_layout. On a pre-#793 conf nothing stamps it; only the
	# count assertions below are the signal.
	local tries stamp
	tries=0
	stamp=""
	while ((tries < POLL_TRIES)); do
		stamp="$(tmux show-options -wqv -t "$WIN" @grid_refit_layout 2>/dev/null || true)"
		[ -n "$stamp" ] && break
		sleep 0.1
		((tries++)) || true
	done

	settle
	local g0
	g0="$(wait_stable_refit tmux-grid-refit)"
	storm
	settle
	# A same-size storm against a grid the script already verified must fork
	# nothing further...
	[ "$(refit_jobs tmux-grid-refit)" = "$g0" ]
	# ...and a second quiet interval (the settle case) must not either: a
	# stamp write is itself a set-option, which runs recalculate_sizes, and
	# the gate must cut that off after one pass.
	settle
	[ "$(refit_jobs tmux-grid-refit)" = "$g0" ]
}

@test "production hooks: a real resize still refits the grid and a stamped float (#793)" {
	arm_refit_hooks || skip "TMUX_OG_CONF unset (run via the grid-refit-tests derivation)"

	# Grow the window: upstream's float clamp only ever shrinks, so a float
	# that grows is proof tmux-float-refit's hook actually ran.
	tmux resize-window -t "$WIN" -x 100 -y 30
	make_grid 3

	if ! tmux new-pane -t "$WIN" -x 90% -y 90% -X 5% -Y 5% -B heavy 2>/dev/null; then
		skip "this tmux cannot create a floating pane"
	fi
	local floating
	floating="$(tmux list-panes -t "$WIN" -F '#{pane_floating_flag}' | tr -d '\n')"
	case "$floating" in
	*1*) ;;
	*) skip "this tmux does not report pane_floating_flag" ;;
	esac
	FLOAT="$(tmux list-panes -t "$WIN" -f '#{pane_floating_flag}' -F '#{pane_id}')"
	tmux set-option -p -t "$FLOAT" @float_geom '90% 90% 5% 5%'

	# The shipped production lines, not a hand-rolled set-hook copy.
	arm_refit_hooks

	tmux resize-window -t "$WIN" -x 200 -y 50

	local gw fw tries
	gw=""
	fw=0
	tries=0
	while ((tries < POLL_TRIES)); do
		gw="$(tmux show-options -w -v -t "$WIN" main-pane-width 2>/dev/null || true)"
		fw="$(tmux display-message -p -t "$FLOAT" '#{pane_width}' 2>/dev/null || true)"
		[[ $gw == "60%" && ${fw:-0} -ge 170 ]] && break
		sleep 0.1
		((tries++)) || true
	done
	# grid-refit fired (layout applied) and float-refit fired (float grew to
	# its 90% creation width against the larger window).
	[ "$gw" = "60%" ]
	[ "${fw:-0}" -ge 170 ]
}

@test "a float opened after a shrink is refit when the window grows back (#793)" {
	arm_refit_hooks || skip "TMUX_OG_CONF unset (run via the grid-refit-tests derivation)"

	tmux resize-window -t "$WIN" -x 200 -y 50
	arm_refit_hooks

	if ! tmux new-pane -t "$WIN" -x 90% -y 90% -X 5% -Y 5% -B heavy 2>/dev/null; then
		skip "this tmux cannot create a floating pane"
	fi
	local float
	float="$(tmux list-panes -t "$WIN" -f '#{pane_floating_flag}' -F '#{pane_id}')"
	tmux set-option -p -t "$float" @float_geom '90% 90% 5% 5%'

	tmux resize-window -t "$WIN" -x 100 -y 30
	tmux resize-window -t "$WIN" -x 200 -y 50

	local fw tries
	fw=0
	tries=0
	while ((tries < POLL_TRIES)); do
		fw="$(tmux display-message -p -t "$float" '#{pane_width}' 2>/dev/null || true)"
		[ "${fw:-0}" -ge 170 ] && break
		sleep 0.1
		((tries++)) || true
	done
	# First refit ran: the float regrew across the shrink/grow.
	[ "${fw:-0}" -ge 170 ]

	tmux kill-pane -t "$float"
	tmux resize-window -t "$WIN" -x 100 -y 30

	if ! tmux new-pane -t "$WIN" -x 90% -y 90% -X 5% -Y 5% -B heavy 2>/dev/null; then
		skip "this tmux cannot create a floating pane"
	fi
	local float2
	float2="$(tmux list-panes -t "$WIN" -f '#{pane_floating_flag}' -F '#{pane_id}')"
	tmux set-option -p -t "$float2" @float_geom '90% 90% 5% 5%'

	tmux resize-window -t "$WIN" -x 200 -y 50

	fw=0
	tries=0
	while ((tries < POLL_TRIES)); do
		fw="$(tmux display-message -p -t "$float2" '#{pane_width}' 2>/dev/null || true)"
		[ "${fw:-0}" -ge 170 ] && break
		sleep 0.1
		((tries++)) || true
	done
	# The new float (opened after the shrink, with no stamp of its own) is
	# refit when the window grows back, same as the first one.
	[ "${fw:-0}" -ge 170 ]
}

@test "a stamped float forks no refit on a same-size storm (#793)" {
	arm_refit_hooks || skip "TMUX_OG_CONF unset (run via the grid-refit-tests derivation)"
	start_logged_server

	tmux resize-window -t "$WIN" -x 100 -y 30
	if ! tmux new-pane -t "$WIN" -x 90% -y 90% -X 5% -Y 5% -B heavy 2>/dev/null; then
		skip "this tmux cannot create a floating pane"
	fi
	local float
	float="$(tmux list-panes -t "$WIN" -f '#{pane_floating_flag}' -F '#{pane_id}')"
	tmux set-option -p -t "$float" @float_geom '90% 90% 5% 5%'

	arm_refit_hooks
	tmux resize-window -t "$WIN" -x 200 -y 50

	local fw tries
	fw=0
	tries=0
	while ((tries < POLL_TRIES)); do
		fw="$(tmux display-message -p -t "$float" '#{pane_width}' 2>/dev/null || true)"
		[ "${fw:-0}" -ge 170 ] && break
		sleep 0.1
		((tries++)) || true
	done
	[ "${fw:-0}" -ge 170 ]

	settle
	local f0
	f0="$(wait_stable_refit tmux-float-refit)"
	storm
	settle
	# A same-size storm against a float the script already stamped must fork
	# no further float-refit job.
	[ "$(refit_jobs tmux-float-refit)" = "$f0" ]
}

@test "a zoomed grid forks no refit on a same-size storm (#793)" {
	arm_refit_hooks || skip "TMUX_OG_CONF unset (run via the grid-refit-tests derivation)"
	start_logged_server
	make_grid 1
	arm_refit_hooks
	bash "$GRID" "$WIN"

	# Poll for the post-apply window-layout-changed run to stamp
	# @grid_refit_layout. On a pre-#793 conf nothing stamps it; only the
	# count assertions below are the signal.
	local tries stamp
	tries=0
	stamp=""
	while ((tries < POLL_TRIES)); do
		stamp="$(tmux show-options -wqv -t "$WIN" @grid_refit_layout 2>/dev/null || true)"
		[ -n "$stamp" ] && break
		sleep 0.1
		((tries++)) || true
	done

	tmux resize-pane -Z -t "$LEAD"
	settle
	local g0
	g0="$(wait_stable_refit tmux-grid-refit)"
	storm
	settle
	# Without the zoom conjunct in the gate, the zoomed pane's geometry (it
	# fills the window) differs from the pre-zoom stamp, so a same-size storm
	# would fork on every event even though the script always exits on zoom.
	[ "$(refit_jobs tmux-grid-refit)" = "$g0" ]

	# Change the lead share while still zoomed: tmux itself would restore the
	# pre-zoom (60%) layout on unzoom with no refit at all, so asserting the
	# new 40% share below only passes if a refit actually ran after unzoom.
	tmux set-option -w -t "$WIN" @crew_grid_main_pct 40

	tmux resize-pane -Z -t "$LEAD"

	local gw lw first ok tries2
	ok=0
	tries2=0
	while ((tries2 < POLL_TRIES)); do
		gw="$(tmux show-options -w -v -t "$WIN" main-pane-width 2>/dev/null || true)"
		first="$(first_pane)"
		lw="$(tmux display-message -p -t "$LEAD" '#{pane_width}' 2>/dev/null || true)"
		if [[ $gw == "40%" && $first == "$LEAD" && ${lw:-0} -le 85 ]]; then
			ok=1
			break
		fi
		sleep 0.1
		((tries2++)) || true
	done
	# Unzooming triggered a fresh refit onto the changed share, not tmux
	# restoring the pre-zoom layout on its own.
	[ "$ok" -eq 1 ]
}

@test "a changed lead share is applied on the next event (#793)" {
	arm_refit_hooks || skip "TMUX_OG_CONF unset (run via the grid-refit-tests derivation)"
	start_logged_server
	make_grid 1
	arm_refit_hooks
	bash "$GRID" "$WIN"

	# Poll for the post-apply window-layout-changed run to stamp
	# @grid_refit_layout. On a pre-#793 conf nothing stamps it; only the
	# lead-width assertion below is the signal.
	local tries stamp
	tries=0
	stamp=""
	while ((tries < POLL_TRIES)); do
		stamp="$(tmux show-options -wqv -t "$WIN" @grid_refit_layout 2>/dev/null || true)"
		[ -n "$stamp" ] && break
		sleep 0.1
		((tries++)) || true
	done

	# A geometry-only gate signature never notices this option change, so the
	# storm below skips the event and the lead share never shrinks — the
	# regression the extended signature (fix A) covers.
	tmux set-option -w -t "$WIN" @crew_grid_main_pct 40

	storm

	local lw tries2 shrunk
	shrunk=0
	tries2=0
	while ((tries2 < POLL_TRIES)); do
		lw="$(tmux display-message -p -t "$LEAD" '#{pane_width}' 2>/dev/null || true)"
		if [[ -n $lw && $lw -le 85 ]]; then
			shrunk=1
			break
		fi
		sleep 0.1
		((tries2++)) || true
	done
	[ "$shrunk" -eq 1 ]
}

@test "a demoted lead is restored even when it has the lowest pane id (#793)" {
	arm_refit_hooks || skip "TMUX_OG_CONF unset (run via the grid-refit-tests derivation)"
	start_logged_server
	make_grid 1
	arm_refit_hooks
	bash "$GRID" "$WIN"

	# Poll for the initial fast-path apply to land before demoting the lead.
	local tries stamp
	tries=0
	stamp=""
	while ((tries < POLL_TRIES)); do
		stamp="$(tmux show-options -wqv -t "$WIN" @grid_refit_layout 2>/dev/null || true)"
		[ -n "$stamp" ] && break
		sleep 0.1
		((tries++)) || true
	done

	# Demote the lead by swapping it with the second tiled pane. $LEAD keeps
	# the lowest pane id throughout: #{P:} lists ids regardless of layout, so
	# on the buggy build the snapshot's first=${ids[0]} is still $LEAD even
	# though it is no longer first in layout order, and the fast path
	# wrongly re-stamps the broken layout instead of restoring it.
	local second
	second="$(tmux list-panes -t "$WIN" -F '#{pane_id}' | sed -n '2p')"
	tmux swap-pane -d -s "$LEAD" -t "$second"

	local first lw ok tries2
	ok=0
	tries2=0
	while ((tries2 < POLL_TRIES)); do
		first="$(first_pane)"
		lw="$(tmux display-message -p -t "$LEAD" '#{pane_width}' 2>/dev/null || true)"
		if [[ $first == "$LEAD" && ${lw:-0} -ge 115 ]]; then
			ok=1
			break
		fi
		sleep 0.1
		((tries2++)) || true
	done
	[ "$ok" -eq 1 ] || dump_demoted_lead_state
	[ "$ok" -eq 1 ]
}

@test "a lead that is not the lowest pane id is stamped and forks nothing on a storm (#793)" {
	arm_refit_hooks || skip "TMUX_OG_CONF unset (run via the grid-refit-tests derivation)"
	start_logged_server
	make_grid 2
	arm_refit_hooks
	bash "$GRID" "$WIN"

	# On the buggy build, #{P:}'s id order never puts this lead first (its id
	# is not the lowest), so the fast path never matches and every later
	# event forks a full apply instead. The stamp landing at all is the
	# fast-path signal.
	local tries stamp
	tries=0
	stamp=""
	while ((tries < POLL_TRIES)); do
		stamp="$(tmux show-options -wqv -t "$WIN" @grid_refit_layout 2>/dev/null || true)"
		[ -n "$stamp" ] && break
		sleep 0.1
		((tries++)) || true
	done
	[ -n "$stamp" ]

	settle
	local g0
	g0="$(wait_stable_refit tmux-grid-refit)"
	storm
	settle
	[ "$(refit_jobs tmux-grid-refit)" = "$g0" ]
}

@test "a burst of events on an unverified grid forks one refit (#810)" {
	arm_refit_hooks || skip "TMUX_OG_CONF unset (run via the grid-refit-tests derivation)"
	install_hold_wrapper
	start_logged_server
	# More windows means more events per storm.
	tmux new-window -d -t S:
	tmux new-window -d -t S:
	tmux new-window -d -t S:
	make_grid 1
	arm_refit_hooks
	bash "$GRID" "$WIN"

	local tries stamp
	tries=0
	stamp=""
	while ((tries < POLL_TRIES)); do
		stamp="$(tmux show-options -wqv -t "$WIN" @grid_refit_layout 2>/dev/null || true)"
		[ -n "$stamp" ] && break
		sleep 0.1
		((tries++)) || true
	done
	[ -n "$stamp" ]
	settle

	# Knock the stamp out of date: the grid is laid out, but the gate no
	# longer knows it, so every event of the storm would fork without the
	# pending marker to coalesce them into one run.
	tmux set-option -w -t "$WIN" @grid_refit_layout stale
	settle

	local g0 delta
	g0="$(refit_jobs tmux-grid-refit)"
	# Park the first job at its first tmux call so the marker it would clear
	# stays set for the whole storm (see install_hold_wrapper).
	hold_refit_jobs
	storm
	wait_job_held
	wait_no_clients
	release_held_jobs
	settle
	delta=$(($(refit_jobs tmux-grid-refit) - g0))
	# One forked job logs two job_run lines, so "exactly one job" is delta >
	# 0 and <= 2.
	[ "$delta" -gt 0 ]
	[ "$delta" -le 2 ]

	local layout
	tries=0
	layout="stale"
	while ((tries < POLL_TRIES)); do
		layout="$(tmux show-options -wqv -t "$WIN" @grid_refit_layout 2>/dev/null || true)"
		[ "$layout" != "stale" ] && break
		sleep 0.1
		((tries++)) || true
	done
	if [ "$layout" = "stale" ]; then
		dump_refit_state "$delta"
	fi
	[ "$layout" != "stale" ]
}

@test "a burst of events on a stale stamped float forks one refit (#810)" {
	arm_refit_hooks || skip "TMUX_OG_CONF unset (run via the grid-refit-tests derivation)"
	install_hold_wrapper
	start_logged_server
	tmux new-window -d -t S:
	tmux new-window -d -t S:
	tmux new-window -d -t S:

	tmux resize-window -t "$WIN" -x 100 -y 30
	if ! tmux new-pane -t "$WIN" -x 90% -y 90% -X 5% -Y 5% -B heavy 2>/dev/null; then
		skip "this tmux cannot create a floating pane"
	fi
	local float
	float="$(tmux list-panes -t "$WIN" -f '#{pane_floating_flag}' -F '#{pane_id}')"
	tmux set-option -p -t "$float" @float_geom '90% 90% 5% 5%'

	arm_refit_hooks
	tmux resize-window -t "$WIN" -x 200 -y 50

	local fw tries
	fw=0
	tries=0
	while ((tries < POLL_TRIES)); do
		fw="$(tmux display-message -p -t "$float" '#{pane_width}' 2>/dev/null || true)"
		[ "${fw:-0}" -ge 170 ] && break
		sleep 0.1
		((tries++)) || true
	done
	[ "${fw:-0}" -ge 170 ]
	settle

	# Knock the stamp out of date, same as the grid case above: the pending
	# marker is what should coalesce the storm, not the (now wrong) stamp.
	tmux set-option -p -t "$float" @float_refit_size stale
	settle

	local f0 delta
	f0="$(refit_jobs tmux-float-refit)"
	hold_refit_jobs
	storm
	wait_job_held
	wait_no_clients
	release_held_jobs
	settle
	delta=$(($(refit_jobs tmux-float-refit) - f0))
	[ "$delta" -gt 0 ]
	[ "$delta" -le 2 ]

	local fsize
	tries=0
	fsize=""
	while ((tries < POLL_TRIES)); do
		fsize="$(tmux show-options -pqv -t "$float" @float_refit_size 2>/dev/null || true)"
		[ "$fsize" = "200x50" ] && break
		sleep 0.1
		((tries++)) || true
	done
	[ "$fsize" = "200x50" ]
}

@test "a lock loser leaves no pending marker behind (#810)" {
	arm_refit_hooks || skip "TMUX_OG_CONF unset (run via the grid-refit-tests derivation)"
	start_logged_server
	make_grid 1
	arm_refit_hooks
	bash "$GRID" "$WIN"

	local tries stamp
	tries=0
	stamp=""
	while ((tries < POLL_TRIES)); do
		stamp="$(tmux show-options -wqv -t "$WIN" @grid_refit_layout 2>/dev/null || true)"
		[ -n "$stamp" ] && break
		sleep 0.1
		((tries++)) || true
	done
	[ -n "$stamp" ]
	settle

	# Hold a live lock throughout the storm, as a peer run would (same
	# formula as scripts/tmux-grid-refit.sh: a hook-run job's $TMUX carries
	# the server pid).
	local srv
	srv="$(tmux display-message -p '#{pid}')"
	LOCKDIR="${TMPDIR:-/tmp}/og-grid-refit.lock.${srv}.${WIN//[^A-Za-z0-9]/_}"
	mkdir "$LOCKDIR"

	# The decision now needs an apply.
	tmux set-option -w -t "$WIN" @crew_grid_main_pct 40

	local g0 delta lw
	g0="$(refit_jobs tmux-grid-refit)"
	storm
	settle
	delta=$(($(refit_jobs tmux-grid-refit) - g0))
	# A run forked for the changed signature...
	[ "$delta" -gt 0 ]
	# ...lost the lock and applied nothing, and its first tmux call cleared
	# the marker the hook set before forking it.
	local pending
	tries=0
	pending="unset"
	while ((tries < POLL_TRIES)); do
		pending="$(tmux show-options -wqv -t "$WIN" @grid_refit_pending 2>/dev/null || true)"
		[ -z "$pending" ] && break
		sleep 0.1
		((tries++)) || true
	done
	[ -z "$pending" ]
	lw="$(tmux display-message -p -t "$LEAD" '#{pane_width}')"
	[ "$lw" -gt 85 ]

	rmdir "$LOCKDIR"
	LOCKDIR=""

	# Same signature as the loser's storm: a pending marker the loser left
	# behind would make the gate skip this one too, and the share would
	# never apply.
	storm
	local tries2 ok
	tries2=0
	ok=0
	while ((tries2 < POLL_TRIES)); do
		lw="$(tmux display-message -p -t "$LEAD" '#{pane_width}' 2>/dev/null || true)"
		if [[ -n $lw && $lw -le 85 ]]; then
			ok=1
			break
		fi
		sleep 0.1
		((tries2++)) || true
	done
	[ "$ok" -eq 1 ]
}

@test "a pending marker left behind does not block a different signature (#810)" {
	arm_refit_hooks || skip "TMUX_OG_CONF unset (run via the grid-refit-tests derivation)"
	make_grid 1
	arm_refit_hooks
	bash "$GRID" "$WIN"

	local tries stamp
	tries=0
	stamp=""
	while ((tries < POLL_TRIES)); do
		stamp="$(tmux show-options -wqv -t "$WIN" @grid_refit_layout 2>/dev/null || true)"
		[ -n "$stamp" ] && break
		sleep 0.1
		((tries++)) || true
	done
	[ -n "$stamp" ]

	# A marker at the current signature, as a run killed before its first
	# tmux call would leave behind.
	tmux set-option -w -t "$WIN" @grid_refit_pending "$stamp"
	tmux set-option -w -t "$WIN" @crew_grid_main_pct 40

	storm

	local lw tries2 shrunk
	shrunk=0
	tries2=0
	while ((tries2 < POLL_TRIES)); do
		lw="$(tmux display-message -p -t "$LEAD" '#{pane_width}' 2>/dev/null || true)"
		if [[ -n $lw && $lw -le 85 ]]; then
			shrunk=1
			break
		fi
		sleep 0.1
		((tries2++)) || true
	done
	[ "$shrunk" -eq 1 ]
}

@test "a run that finds the grid zoomed clears the marker, and unzoom refits (#810)" {
	arm_refit_hooks || skip "TMUX_OG_CONF unset (run via the grid-refit-tests derivation)"
	make_grid 1
	arm_refit_hooks
	bash "$GRID" "$WIN"

	local tries stamp
	tries=0
	stamp=""
	while ((tries < POLL_TRIES)); do
		stamp="$(tmux show-options -wqv -t "$WIN" @grid_refit_layout 2>/dev/null || true)"
		[ -n "$stamp" ] && break
		sleep 0.1
		((tries++)) || true
	done
	[ -n "$stamp" ]

	# A set-option fires no refit hook, so nothing applies this change yet.
	tmux set-option -w -t "$WIN" @crew_grid_main_pct 40

	local fmt post
	fmt="$(sed -n "s/^grid_sig_fmt='\(.*\)'\$/\1/p" "$GRID")"
	[ -n "$fmt" ]
	# The signature unzoom restores.
	post="$(tmux display-message -p -t "$WIN" "$fmt")"

	tmux resize-pane -Z -t "$LEAD"
	settle

	# A run forked for that state, which finds the window zoomed by the time
	# it reads it, must still clear the marker: unzoom restores exactly this
	# signature, and a marker left at it would make the gate skip the unzoom.
	tmux set-option -w -t "$WIN" @grid_refit_pending "$post"
	bash "$GRID" "$WIN"
	[ -z "$(tmux show-options -wqv -t "$WIN" @grid_refit_pending 2>/dev/null || true)" ]

	tmux resize-pane -Z -t "$LEAD"

	local gw lw first ok tries2
	ok=0
	tries2=0
	while ((tries2 < POLL_TRIES)); do
		gw="$(tmux show-options -w -v -t "$WIN" main-pane-width 2>/dev/null || true)"
		first="$(first_pane)"
		lw="$(tmux display-message -p -t "$LEAD" '#{pane_width}' 2>/dev/null || true)"
		if [[ $gw == "40%" && $first == "$LEAD" && ${lw:-0} -le 85 ]]; then
			ok=1
			break
		fi
		sleep 0.1
		((tries2++)) || true
	done
	[ "$ok" -eq 1 ]
}
