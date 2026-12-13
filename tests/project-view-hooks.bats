#!/usr/bin/env bats
# Live proof for the project-view hooks of the real generated config: the gated
# window-unlinked reflow, window-linked[70] (a hidden host's new window goes to
# the holding session), session-closed[97] (the hub's close takes its holding
# session along) and the @og-view-batch-tick expiry of a batch flag whose writer
# died. Every tmux here is the wrapped test tmux on a private -L server; the
# `tmux` shim on PATH points the scripts and og-project at it. The server starts
# AFTER PATH is set: a run-shell job inherits the server's PATH, not the test's.
bats_require_minimum_version 1.5.0 # run !

# Bounded polls (0.1 s sleeps): a hook job has to fork, queue behind tmux's
# single server thread and finish, which a loaded sandbox stretches.
POLL_TRIES=50

setup() {
	TMUX_BIN="${TMUX_BIN:?set TMUX_BIN to the built wrapper}"
	OG_PROJECT="${OG_PROJECT:?set OG_PROJECT to the built og-project}"
	UPDATE_ICONS="${UPDATE_ICONS:?set UPDATE_ICONS to the built tmux-update-icons}"

	TEST_HOME="$BATS_TEST_TMPDIR/home"
	mkdir -p "$TEST_HOME"
	export HOME="$TEST_HOME"
	export XDG_CACHE_HOME="$TEST_HOME/.cache"
	export XDG_CONFIG_HOME="$TEST_HOME/.config"
	export XDG_STATE_HOME="$TEST_HOME/.local/state"
	export XDG_DATA_HOME="$TEST_HOME/.local/share"
	export TERM=xterm-256color
	unset TMUX TMUX_PANE

	# The server's other monitor hooks write under these dirs, whose defaults
	# are the real /tmp trees.
	export CLAUDE_STATUS_DIR="$BATS_TEST_TMPDIR/claude-status"
	export OG_ENRICH_CACHE_DIR="$BATS_TEST_TMPDIR/og-pr"
	export OG_ENRICH_LOCK_DIR="$BATS_TEST_TMPDIR/og-enrich-lock"
	# shellcheck disable=SC2174  # only the root itself must be owner-only
	mkdir -p -m 700 "$CLAUDE_STATUS_DIR"
	mkdir -p "$CLAUDE_STATUS_DIR"/{panes,screen,interrupt,tasks,issues,watchers}

	# Short path: the socket and og-project's view lock live beside it.
	TMPDIR_PVH="$(mktemp -d /tmp/ogpvh.XXXXXX)"
	export TMPDIR="$TMPDIR_PVH"

	# The scripts call a bare tmux; point it at the scratch server.
	SHIM="$BATS_TEST_TMPDIR/shim"
	mkdir -p "$SHIM"
	printf '#!/bin/sh\nTMUX_TMPDIR="%s" exec "%s" -L pvh "$@"\n' "$TMPDIR_PVH" "$TMUX_BIN" >"$SHIM/tmux"
	chmod +x "$SHIM/tmux"
	export PATH="$SHIM:$PATH"

	LOGDIR="$BATS_TEST_TMPDIR/vlog"
	PARKED="$BATS_TEST_TMPDIR/parked"
	RV_PID=""
}

teardown() {
	local pid
	# The parked shim is its own session leader: stop it by its recorded pid.
	if [ -s "$PARKED" ]; then
		pid="$(sed -n 2p "$PARKED")"
		[[ $pid =~ ^[0-9]+$ ]] && kill "$pid" 2>/dev/null
	fi
	[[ $RV_PID =~ ^[0-9]+$ ]] && kill "$RV_PID" 2>/dev/null
	tm kill-server 2>/dev/null || true
	[ -n "${TMPDIR_PVH:-}" ] && rm -rf "$TMPDIR_PVH"
	return 0
}

tm() {
	TMUX_TMPDIR="$TMPDIR_PVH" timeout --foreground 30s "$TMUX_BIN" -L pvh "$@"
}

wait_for() {
	local tries=$1 i
	shift
	for ((i = 0; i < tries; i++)); do
		"$@" && return 0
		sleep 0.1
	done
	return 1
}

# start_server -- the server starts under -v (verbose mode is start-time only)
# from LOGDIR, so tmux-server-<pid>.log there records every job.
start_server() {
	mkdir -p "$LOGDIR"
	(cd "$LOGDIR" && tmux -v new-session -d -s sentinel -x 200 -y 50 3>&-)
}

# job_count PATTERN -- forked jobs whose command matches PATTERN (job.c logs
# job_run twice per job, so compare deltas, never absolutes).
job_count() {
	cat "$LOGDIR"/tmux-server-*.log 2>/dev/null | grep -c -- "job_run: cmd=.*$1" || true
}
reflows_gt() {
	[ "$(job_count 'tmux-reflow-windows')" -gt "$1" ]
}
log_lines_ge() {
	[ "$(wc -l <"$1")" -ge "$2" ]
}
job_total() {
	cat "$LOGDIR"/tmux-server-*.log 2>/dev/null | grep -c -- "job_run: cmd=" || true
}

# settle -- no new job has been forked for 0.5 s, after the queue drained.
settle() {
	local prev cur stable=0 i
	tm run-shell true
	prev="$(job_total)"
	for ((i = 0; i < 100; i++)); do
		sleep 0.1
		cur="$(job_total)"
		if [ "$cur" = "$prev" ]; then
			stable=$((stable + 1))
			[ "$stable" -ge 5 ] && return 0
		else
			stable=0
			prev="$cur"
		fi
	done
	return 1
}

# mk_mirror SESSION HOST -- the bridge daemon's shape: one invocation creates
# the window detached after the last one and stamps it. Prints the window id.
mk_mirror() {
	tm new-window -d -P -F '#{window_id}' -a -t "$1:{end}" \; \
		set-option -w -t "$1:{end}" @bridge_host "$2" \; \
		set-option -w -t "$1:{end}" @bridge_scope stamp
}

sess_of() { tm display-message -p -t "$1" '#{session_id}'; }
hold_id() { tm show-options -qv -t hub @og_hold_id; }
holds() { tm list-sessions -F '#{session_name}' | grep '^og-hold-' || true; }
batch_flag() { tm show-options -qv -t hub @og_view_batch; }
in_hold() { [ "$(sess_of "$1")" = "$(hold_id)" ]; }
in_hub() { [ "$(sess_of "$1")" = "$(sess_of hub)" ]; }
batch_cleared() { [ -z "$(batch_flag)" ]; }
no_bridge_windows() { [ -z "$(tm list-windows -a -F '#{@bridge_host}' | tr -d '[:space:]')" ]; }
no_holds() { [ -z "$(holds)" ]; }
one_hold() { [ "$(holds | wc -l)" -eq 1 ]; }
three_in_hold() {
	local w
	for w in "$@"; do in_hold "$w" || return 1; done
}

# mk_hub -- a project hub (session hub, project key proj) with a local window
# and two h1 mirrors, h1 the active host. The substituted og-project carries
# the test config's own registry (no remote hosts), so HostOrder is local, then
# the bridge hosts on rows: index 1 is h1.
mk_hub() {
	tm new-session -d -s hub -x 100 -y 30
	tm set-option -t hub @og_project proj
	tm set-option -t hub @og_active_host h1
	HUB_PANE="$(tm display-message -p -t hub '#{pane_id}')"
	W1="$(mk_mirror hub h1)"
	W2="$(mk_mirror hub h1)"
}

# run_view ARGS -- og project view ARGS as the hub's pane runs it: $TMUX names
# the private server's socket.
run_view() {
	local sock pid
	sock="$(tm display-message -p '#{socket_path}')"
	pid="$(tm display-message -p '#{pid}')"
	TMUX="$sock,$pid,0" TMUX_PANE="$HUB_PANE" "$OG_PROJECT" view "$@"
}

# park_toggle -- run `view toggle` (a hide) in the background with a tmux that,
# on the first move-window, records its parent (og-project-bin) and its own pid
# in PARKED and sleeps. The sleeper is exec'd, so the recorded pid is the one to
# stop. Leaves the og-project-bin pid in OGPID, with the batch flag already set.
park_toggle() {
	local park="$BATS_TEST_TMPDIR/park"
	mkdir -p "$park"
	cat >"$park/tmux" <<PARK
#!/bin/sh
for a in "\$@"; do
	if [ "\$a" = move-window ] && [ ! -e "$PARKED" ]; then
		printf '%s\n%s\n' "\$PPID" "\$\$" >"$PARKED.tmp"
		mv "$PARKED.tmp" "$PARKED"
		exec sleep 60
	fi
done
exec "$SHIM/tmux" "\$@"
PARK
	chmod +x "$park/tmux"
	PATH="$park:$PATH" run_view toggle >/dev/null 2>&1 3>&- &
	RV_PID=$!
	wait_for 100 test -s "$PARKED"
	OGPID="$(sed -n 1p "$PARKED")"
	[[ $OGPID =~ ^[0-9]+$ ]]
	[ -n "$(batch_flag)" ]
}

@test "zero forks without @og_project" {
	start_server
	plain_sequence() {
		local a="$1" b="$2" w
		tm new-session -d -s "$a" -x 80 -y 24
		tm new-session -d -s "$b" -x 80 -y 24
		settle
		SYNC0="$(job_count 'view sync')"
		BATCH0="$(job_count 'OG_TICK_SWEEP=view-batch')"
		REFLOW0="$(job_count 'tmux-reflow-windows')"
		w="$(mk_mirror "$a" h1)"
		tm move-window -d -s "$w" -t "$b:"
		tm kill-window -t "$w"
		tm kill-session -t "$b"
		settle
		D_SYNC=$(($(job_count 'view sync') - SYNC0))
		D_BATCH=$(($(job_count 'OG_TICK_SWEEP=view-batch') - BATCH0))
		D_REFLOW=$(($(job_count 'tmux-reflow-windows') - REFLOW0))
	}

	plain_sequence p1 p2
	[ "$D_SYNC" -eq 0 ]
	[ "$D_BATCH" -eq 0 ]
	local gated="$D_REFLOW"
	[ "$gated" -gt 0 ]

	# The pre-change ungated hook on the same server: it also forks for the
	# window unlinked by kill-session, whose session is gone, so the live-session
	# gate runs one job fewer (two job_run lines).
	local reflow
	reflow="$(tm show-hooks -g window-unlinked | grep -o '/nix/store/[^ "]*tmux-reflow-windows' | head -n 1)"
	[ -n "$reflow" ]
	tm set-hook -g window-unlinked "run-shell -b \"$reflow #{qs:session_name} #{q:client_width}\""
	plain_sequence p3 p4
	[ "$D_SYNC" -eq 0 ]
	[ "$D_BATCH" -eq 0 ]
	[ "$D_REFLOW" -eq $((gated + 2)) ]
}

# A bare name given to a pane-target command (display-message -t, set -t) is
# looked up in the job's current (most recently active) session first, as a
# pane, then as a window index, exact name, unique prefix or glob, and only then
# as a session name. The window-unlinked reflow passes the session that lost the
# window, so a background session "1" resolved to window 1 of the current
# session, and "dev" to its window "dev-tools" (#1510). The script appends ":".
# TMUX_PANE only makes the current session deterministic for the test.
@test "the reflow targets the named session, not a window of the job's current session" {
	start_server
	local reflow pane name form env sid main_key
	reflow="$(tm show-hooks -g window-unlinked | grep -o '/nix/store/[^ "]*tmux-reflow-windows' | head -n 1)"
	[ -n "$reflow" ]
	tm new-session -d -s main -x 100 -y 30
	tm new-window -d -t main:
	tm new-window -d -t main:
	tm rename-window -t main:3 dev-tools
	pane="$(tm display-message -p -t main: '#{pane_id}')"
	tm run-shell -t main "TMUX_PANE=$pane $reflow main 80"
	main_key="$(tm show-options -qv -t main @reflow_key)"
	[[ $main_key == 3:80:* ]]
	for name in 1 dev; do
		tm new-session -d -s "$name" -x 100 -y 30
		tm new-window -d -t "$name:"
		sid="$(tm display-message -p -t "$name:" '#{session_id}')"
		for form in "$name" "$name:"; do
			for env in "TMUX_PANE=$pane" "TMUX_PANE="; do
				tm set-option -u -t "$sid" @reflow_key
				tm run-shell -t main "$env $reflow $form 80"
				[[ "$(tm show-options -qv -t "$sid" @reflow_key)" == 2:80:* ]]
				[ "$(tm show-options -qv -t main @reflow_key)" = "$main_key" ]
			done
		done
	done
}

@test "new window of a hidden host goes to the hold" {
	start_server
	mk_hub
	run_view toggle
	[ -n "$(hold_id)" ]
	local w
	w="$(mk_mirror hub h1)"
	in_hold "$w"
	[ "$(holds | wc -l)" -eq 1 ]
}

@test "show is not undone; a shown host's new window stays" {
	start_server
	mk_hub
	run_view toggle
	in_hold "$W1"
	in_hold "$W2"
	run_view 1
	in_hub "$W1"
	in_hub "$W2"
	local w
	w="$(mk_mirror hub h1)"
	settle
	in_hub "$W1"
	in_hub "$W2"
	in_hub "$w"
}

@test "deleted hold is recreated" {
	start_server
	mk_hub
	run_view toggle
	tm kill-session -t "$(hold_id)"
	local a b c
	a="$(mk_mirror hub h1)"
	b="$(mk_mirror hub h1)"
	c="$(mk_mirror hub h1)"
	wait_for $((POLL_TRIES * 2)) one_hold
	wait_for $((POLL_TRIES * 2)) three_in_hold "$a" "$b" "$c"
	settle
	[ "$(holds | wc -l)" -eq 1 ]
	[ "$(tm list-sessions -F '#{session_id}' -f "#{==:#{session_name},$(holds)}")" = "$(hold_id)" ]
	three_in_hold "$a" "$b" "$c"

	# A fresh toggle cycle after another manual delete recreates it again: show
	# (windows died with the hold, new ones stay in the hub), then hide.
	tm kill-session -t "$(hold_id)"
	run_view toggle
	local w
	w="$(mk_mirror hub h1)"
	settle
	in_hub "$w"
	run_view toggle
	one_hold
	in_hold "$w"
}

@test "hub killed while hidden" {
	start_server
	mk_hub
	run_view toggle
	in_hold "$W1"
	tm kill-session -t hub
	wait_for $((POLL_TRIES * 3 / 5)) no_bridge_windows
	no_bridge_windows
	no_holds
}

@test "toggle killed mid-batch" {
	start_server
	mk_hub
	park_toggle
	kill -KILL "$OGPID"
	wait "$RV_PID" || true
	local flag
	flag="$(batch_flag)"
	[ -n "$flag" ]
	settle
	local before after
	before="$(job_count 'tmux-reflow-windows')"
	tm kill-window -t "$W1"
	settle
	after="$(job_count 'tmux-reflow-windows')"
	[ "$after" -eq "$before" ]

	# wait_for is only a hang guard; the bound is 10 s of staleness plus one
	# 5 s tick plus 1 s slack, measured from the flag's own start time.
	wait_for 200 batch_cleared
	batch_cleared
	(($(date +%s) - flag <= 16))
	settle
	before="$(job_count 'tmux-reflow-windows')"
	tm kill-window -t "$W2"
	wait_for $POLL_TRIES reflows_gt "$before"
}

@test "SIGTERM mid-batch clears at once" {
	start_server
	mk_hub
	park_toggle
	kill -TERM "$OGPID"
	wait_for 20 batch_cleared
	batch_cleared
	wait "$RV_PID" || true
}

@test "expire_view_batch clears stale and malformed flags, keeps fresh ones" {
	start_server
	# The real tick would race this direct call over the same flags.
	tm set-hook -g -u -B '@og-view-batch-tick'
	local now stub log calls
	now="$(date +%s)"
	stub="$BATS_TEST_TMPDIR/reflow-stub"
	log="$BATS_TEST_TMPDIR/reflow.log"
	calls="$BATS_TEST_TMPDIR/tmux-calls"
	printf '#!/bin/sh\necho "$*" >>"%s"\n' "$log" >"$stub"
	chmod +x "$stub"
	: >"$log"

	# A logging shim ahead of the plain one counts the function's tmux calls.
	local logshim="$BATS_TEST_TMPDIR/logshim"
	mkdir -p "$logshim"
	# shellcheck disable=SC2016  # $1 and "$@" belong to the generated shim
	printf '#!/bin/sh\necho "$1" >>"%s"\nexec "%s/tmux" "$@"\n' "$calls" "$SHIM" >"$logshim/tmux"
	chmod +x "$logshim/tmux"

	tm new-session -d -s idle
	: >"$calls"
	(
		# shellcheck disable=SC2030,SC2031  # the subshell keeps the overrides local
		export PATH="$logshim:$PATH" CLAUDE_NOW="$now" REFLOW_BIN="$stub"
		# shellcheck disable=SC1090
		# The file's last line, the BASH_SOURCE guard, returns 1 when sourced.
		source "$UPDATE_ICONS" || true
		expire_view_batch
	)
	[ "$(cat "$calls")" = list-sessions ]

	tm new-session -d -s stale
	tm new-session -d -s fresh
	tm new-session -d -s junk
	tm set-option -t stale @og_view_batch $((now - 11))
	tm set-option -t fresh @og_view_batch $((now - 5))
	tm set-option -t junk @og_view_batch abc
	tm new-session -d -s zeropad
	tm new-session -d -s future
	tm set-option -t zeropad @og_view_batch 08
	tm set-option -t future @og_view_batch $((now + 60))
	(
		# shellcheck disable=SC2030,SC2031
		export PATH="$SHIM:$PATH" CLAUDE_NOW="$now" REFLOW_BIN="$stub"
		# shellcheck disable=SC1090
		# The file's last line, the BASH_SOURCE guard, returns 1 when sourced.
		source "$UPDATE_ICONS" || true
		expire_view_batch
	)
	[ -z "$(tm show-options -qv -t stale @og_view_batch)" ]
	[ -z "$(tm show-options -qv -t junk @og_view_batch)" ]
	[ -z "$(tm show-options -qv -t zeropad @og_view_batch)" ]
	[ -z "$(tm show-options -qv -t future @og_view_batch)" ]
	[ "$(tm show-options -qv -t fresh @og_view_batch)" = "$((now - 5))" ]
	# The reflow is backgrounded: poll for all four lines.
	wait_for $POLL_TRIES log_lines_ge "$log" 4
	grep -qx 'stale --force' "$log"
	grep -qx 'junk --force' "$log"
	grep -qx 'zeropad --force' "$log"
	grep -qx 'future --force' "$log"
	run ! grep -q fresh "$log"
}

@test "an existing holding session is adopted when the hub lost @og_hold_id" {
	start_server
	mk_hub
	run_view toggle
	local held
	held="$(hold_id)"
	[ -n "$held" ]
	run_view 1
	in_hub "$W1"
	tm set-option -u -t hub @og_hold_id
	[ -z "$(hold_id)" ]
	run_view toggle
	one_hold
	in_hold "$W1"
	in_hold "$W2"
	[ "$(hold_id)" = "$held" ]
}
