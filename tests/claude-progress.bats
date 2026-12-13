#!/usr/bin/env bats

load helper

setup() {
	export CLAUDE_STATUS_DIR="$BATS_TEST_TMPDIR/claude-status"
	unset TMUX TMUX_PANE
	# Every tmux call this file makes, the script's included, stays on a private
	# socket dir; /tmp keeps the AF_UNIX socket path short.
	ISOLATE_DIR=$(mktemp -d /tmp/og.XXXXXX)
	export TMUX_TMPDIR="$ISOLATE_DIR"
	export XDG_DATA_HOME="$ISOLATE_DIR/data"
	mkdir -p "$XDG_DATA_HOME"
	export PROGRESS_LOG="$BATS_TEST_TMPDIR/progress.log"
	: >"$PROGRESS_LOG"

	local stub="$BATS_TEST_TMPDIR/lib-claude.sh"
	# Source the real lib first -- claude_status_dir_ensure et al. live there,
	# and claude-status-update.sh now calls it before writing any state -- then
	# override just the progress emitter.
	cat >"$stub" <<EOF
source "$PWD/scripts/lib-claude.sh"
claude_progress_emit() {
	printf '%s %s\n' "\$1" "\$2" >>"\$PROGRESS_LOG"
}
EOF
	CSU="$BATS_TEST_TMPDIR/claude-status-update.sh"
	sed -e "s|@lib_claude@|$stub|g" scripts/claude-status-update.sh >"$CSU"
}

@test "csu: processing emits processing" {
	bash "$CSU" processing --pane %7
	grep -qx '%7 processing' "$PROGRESS_LOG"
}

@test "csu: every state is passed through to the emitter" {
	local st
	for st in processing compacting idle "done" waiting denied error; do
		: >"$PROGRESS_LOG"
		bash "$CSU" "$st" --pane %7
		grep -qx "%7 $st" "$PROGRESS_LOG"
	done
}

@test "csu: clear verb emits clear" {
	bash "$CSU" processing --pane %7
	: >"$PROGRESS_LOG"
	bash "$CSU" clear --pane %7
	grep -qx '%7 clear' "$PROGRESS_LOG"
	[ ! -e "$CLAUDE_STATUS_DIR/panes/7" ]
}

@test "csu: every tmux call stays inside the test's TMUX_TMPDIR" {
	local shim="$BATS_TEST_TMPDIR/shim" log="$BATS_TEST_TMPDIR/tmux-calls.log"
	mkdir -p "$shim"
	# shellcheck disable=SC2016  # the shim body is literal: it expands ${TMUX_TMPDIR} there
	printf '#!%s\nprintf "%%s\\n" "${TMUX_TMPDIR:-<unset>}" >>"%s"\nexit 1\n' \
		"$(command -v bash)" "$log" >"$shim/tmux"
	chmod +x "$shim/tmux"
	PATH="$shim:$PATH" bash "$CSU" processing --pane %7
	[ -s "$log" ]
	while IFS= read -r dir; do
		[ "$dir" = "$ISOLATE_DIR" ]
	done <"$log"
}

# Real emitter against a scratch tmux. A PATH shim routes the library's bare
# `tmux` at this test's -L socket; TMUX_TMPDIR is short because of the
# AF_UNIX path limit.
scratch_start() {
	REAL_TMUX=$(command -v tmux)
	SCRATCH_DIR=$(mktemp -d /tmp/og.XXXXXX)
	export TMUX_TMPDIR="$SCRATCH_DIR"
	export XDG_DATA_HOME="$SCRATCH_DIR/data"
	export CLAUDE_STATUS_DIR="$SCRATCH_DIR/status"
	mkdir -p "$SCRATCH_DIR/shim" "$XDG_DATA_HOME"
	cat >"$SCRATCH_DIR/shim/tmux" <<-SHIMEOF
		#!$(command -v bash)
		exec "$REAL_TMUX" -L probe "\$@"
	SHIMEOF
	chmod +x "$SCRATCH_DIR/shim/tmux"
	PATH="$SCRATCH_DIR/shim:$PATH"
	tmux -f /dev/null new-session -d -x 80 -y 24 'cat'
	PANE=$(tmux list-panes -F '#{pane_id}')
	# shellcheck source=/dev/null
	source scripts/lib-claude.sh
}

teardown() {
	if [ -n "${SCRATCH_DIR:-}" ]; then
		"$REAL_TMUX" -L probe kill-server 2>/dev/null || true
		rm -rf "$SCRATCH_DIR"
	fi
	[ -n "${ISOLATE_DIR:-}" ] || return 0
	# scratch_start put its shim dir on PATH for this whole shell and the branch
	# above just deleted it, so a bare `tmux` here would not resolve.
	TMUX_TMPDIR="$ISOLATE_DIR" "${REAL_TMUX:-tmux}" kill-server 2>/dev/null || true
	rm -rf "$ISOLATE_DIR"
}

# pane_fmt FORMAT WANT: poll, tmux parses pane output asynchronously.
pane_fmt() {
	local got
	for _ in $(seq 1 50); do
		got=$(tmux display-message -p -t "$PANE" "$1")
		[ "$got" = "$2" ] && return 0
		sleep 0.1
	done
	echo "pane format $1: want '$2', got '$got'" >&2
	return 1
}

@test "emit: each state sets pane_program_state per the mapping, app=agent" {
	scratch_start
	local pair st want
	for pair in processing:working compacting:working idle:idle done:done \
		waiting:blocked denied:blocked error:error; do
		st=${pair%%:*} want=${pair##*:}
		# Reset first: a row whose want equals the previous row's value would
		# otherwise pass on the stale state before tmux parses the new emit.
		claude_progress_emit "$PANE" clear
		pane_fmt '#{pane_program_state}' ''
		claude_progress_emit "$PANE" "$st"
		pane_fmt '#{pane_program_state}' "$want"
		pane_fmt '#{pane_program_name}' agent
	done
}

@test "emit: clear empties program state and name" {
	scratch_start
	claude_progress_emit "$PANE" waiting
	pane_fmt '#{pane_program_state}' blocked
	claude_progress_emit "$PANE" clear
	pane_fmt '#{pane_program_state}#{pane_program_name}' ''
}

@test "emit: OSC 9;4 still follows processing and clears on other states" {
	scratch_start
	claude_progress_emit "$PANE" processing
	pane_fmt '#{pane_pb_state}' indeterminate
	claude_progress_emit "$PANE" 'done'
	pane_fmt '#{pane_pb_state}' hidden
}

@test "emit: silent success when tmux is unavailable" {
	run env PATH=/nonexistent "$BASH" -c 'source scripts/lib-claude.sh; claude_progress_emit %1 "done"'
	[ "$status" -eq 0 ]
	[ -z "$output" ]
}
