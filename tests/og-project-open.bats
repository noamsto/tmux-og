#!/usr/bin/env bats
# shellcheck disable=SC2030,SC2031,SC2016 # bats @test blocks run in subshells; export is intentional; tmux formats and '$N' targets sit in single quotes
# `og project open` end to end: the og-project shim and binary, the og-remote-open
# shim and launcher, a scratch local server and a scratch "remote" server reached
# through a fake ssh, and a fake bridge daemon/ctl. Every tmux call goes through a
# shim pinned to `-f /dev/null -S <socket under $D>`, and every runtime dir the code
# under test writes (locks, daemon sockets and pidfiles) resolves under $D.

bats_require_minimum_version 1.5.0 # run --separate-stderr

KEY=github.com/o/demo

setup() {
	# bats runs teardown even when this returns early; it must not trust an inherited D or DAEMON_LOG.
	D='' DAEMON_LOG=''
	# Both shims fall back to a binary on PATH, which would test an installed copy.
	[[ -n ${OG_PROJECT_BIN:-} && -n ${OG_REMOTE_LAUNCHER:-} ]] || {
		echo "OG_PROJECT_BIN and OG_REMOTE_LAUNCHER must name the branch's builds" >&2
		return 1
	}
	REAL_TMUX=$(command -v tmux) || {
		echo "no tmux on PATH" >&2
		return 1
	}
	# A wrapper script (tmux-og's own) adds its config with its own -f, which
	# -f /dev/null does not cancel: the scratch servers would run its hooks.
	if [[ $(head -c 2 "$REAL_TMUX") == '#!' ]]; then
		echo "$REAL_TMUX is a wrapper script; put a raw tmux first on PATH" >&2
		return 1
	fi

	# Short for the unix socket limit, and physical: on darwin /tmp is a symlink,
	# and the probe's cd -P and git's worktree paths must equal the declared path.
	local tmp
	tmp=$(mktemp -d /tmp/og-pj.XXXXXX) || return 1
	D=$(cd -P "$tmp" && pwd) || return 1
	export D
	LT=$D/l
	RT=$D/r
	FAKEBIN=$D/bin
	export REMOTEBIN=$D/rbin
	export TMUX_TMPDIR=$D/rt
	export CLAUDE_STATUS_DIR=$D/status
	export XDG_DATA_HOME=$D/data
	export XDG_RUNTIME_DIR=$D/xrt
	export HOME=$D/home
	export XDG_CONFIG_HOME=$D/config
	mkdir -p "$LT" "$RT" "$FAKEBIN" "$REMOTEBIN" "$TMUX_TMPDIR" "$CLAUDE_STATUS_DIR" "$XDG_DATA_HOME" "$XDG_RUNTIME_DIR" "$HOME" "$XDG_CONFIG_HOME"
	export DAEMON_LOG=$D/daemon.log CTL_LOG=$D/ctl.log SSH_LOG=$D/ssh.log
	: >"$DAEMON_LOG"
	: >"$CTL_LOG"
	: >"$SSH_LOG"
	export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_TERMINAL_PROMPT=0
	# The panes both servers start run this, never the developer's login shell.
	export SHELL=/bin/sh
	unset TMUX TMUX_PANE TMUX_OG_PROJECTS OG_DAEMON_REMOTE_OPEN
	export OG_REMOTE_TMPDIR=$RT

	printf '#!/bin/sh\nexec "%s" -f /dev/null -S "%s/sock" "$@"\n' "$REAL_TMUX" "$LT" >"$FAKEBIN/tmux"
	printf '#!/bin/sh\nexec "%s" -f /dev/null -S "%s/sock" "$@"\n' "$REAL_TMUX" "$RT" >"$REMOTEBIN/tmux"

	# The remote side is this machine with the remote tmux first on PATH. The
	# routing probe's I row is rewritten so lab never folds into local as the
	# same machine.
	cat >"$FAKEBIN/ssh" <<-'EOF'
		#!/bin/sh
		printf '%s\n' "$*" >>"$SSH_LOG"
		while [ $# -gt 0 ]; do
			case $1 in
			-o) shift 2 ;;
			-T) shift ;;
			-G)
				printf 'hostname %s\n' "$2"
				exit 0
				;;
			*) break ;;
			esac
		done
		shift
		[ "${1-}" = -- ] && shift
		case "$*" in
		"sh -s" | "bash -s") PATH="$REMOTEBIN:$PATH" exec "${1%% *}" -s ;;
		esac
		out=$(PATH="$REMOTEBIN:$PATH" sh -c "$*")
		rc=$?
		printf '%s\n' "$out" | sed 's/^I|.*/I|remote-lab|u/'
		exit "$rc"
	EOF
	cat >"$FAKEBIN/og-remote-open" <<-EOF
		#!/bin/sh
		exec bash "$BATS_TEST_DIRNAME/../scripts/og-remote-open.sh" "\$@"
	EOF
	# Mirrors each pane of the remote session (or of the --window it was given)
	# as one window of the placed session, stamped the way the scan reads a
	# placed mirror. No @bridge_dir, so a repeat open goes through the leaf
	# inspect and its @git_root identity stamp.
	cat >"$FAKEBIN/og-remote-bridge-daemon" <<-'EOF'
		#!/bin/sh
		printf '%s\n' "$$" >>"$DAEMON_LOG"
		trap 'exit 0' TERM
		printf '%s\n' "$$" >"$OG_DAEMON_SOCK.pid"
		: >"$OG_DAEMON_SOCK.live"
		seen=' '
		while :; do
			"$REMOTEBIN/tmux" list-panes -s -t "=$OG_BRIDGE_SESSION:" -F '#{window_id} #{pane_id}' >"$OG_DAEMON_SOCK.panes" 2>/dev/null
			while read -r w p; do
				case ${OG_DAEMON_SELECT-} in @*) [ "$w" = "$OG_DAEMON_SELECT" ] || continue ;; esac
				case $seen in *" $p "*) continue ;; esac
				out=$(tmux new-window -d -t "$OG_DAEMON_INTO:" -P -F '#{window_id} #{pane_id}') || continue
				seen="$seen$p "
				lw=${out% *}
				tmux set-option -w -t "$lw" @bridge_sock "$OG_DAEMON_SOCK" \; \
					set-option -w -t "$lw" @bridge_host "$OG_BRIDGE_HOST" \; \
					set-option -w -t "$lw" @bridge_session "$OG_BRIDGE_SESSION" \; \
					set-option -w -t "$lw" @bridge_placed 1 \; \
					set-option -p -t "${out#* }" @bridge_pane "$p"
			done <"$OG_DAEMON_SOCK.panes"
			sleep 0.1
		done
	EOF
	cat >"$FAKEBIN/og-remote-bridge-ctl" <<-'EOF'
		#!/bin/sh
		echo "$*" >>"$CTL_LOG"
		sock="$2"
		[ -e "$sock.live" ] && kill -0 "$(cat "$sock.pid" 2>/dev/null)" 2>/dev/null && exit 0
		echo "og-remote-bridge-ctl: bridge daemon unreachable: connect: no such file or directory" >&2
		exit 1
	EOF
	for stub in og-remote-bridge-renderer tmux-reflow-windows zoxide; do
		printf '#!/bin/sh\nexit 0\n' >"$FAKEBIN/$stub"
	done
	chmod +x "$FAKEBIN"/* "$REMOTEBIN"/*
	export PATH="$FAKEBIN:$PATH"

	git init -q -b main "$D/repo"
	git -C "$D/repo" config user.email t@t
	git -C "$D/repo" config user.name t
	git -C "$D/repo" config commit.gpgsign false
	git -C "$D/repo" remote add origin git@github.com:o/demo.git
	git -C "$D/repo" commit -q --allow-empty -m one
	git -C "$D/repo" worktree add -q -b feat/x "$D/wt-x"

	cat >"$D/projects.json" <<-EOF
		{"bridgeHosts": ["lab"], "tailscale": false,
		 "projects": {"demo": {"remote": "$KEY", "hosts": {"lab": {"path": "$D/repo"}}}}}
	EOF
	export TMUX_OG_PROJECTS=$D/projects.json

	SHIM="$BATS_TEST_DIRNAME/../scripts/og-project.sh"
	tmux new-session -d -s home
	"$REMOTEBIN/tmux" new-session -d -s keep
}

# Every fake daemon a case launched: TERM, then KILL whatever outlives 2s.
reap_into_daemons() {
	[[ -f ${DAEMON_LOG:-} ]] || return 0
	local pid pids=() i
	while IFS= read -r pid; do
		[[ $pid =~ ^[0-9]+$ ]] && kill "$pid" 2>/dev/null && pids+=("$pid")
	done <"$DAEMON_LOG"
	for ((i = 0; i < 20; i++)); do
		local alive=0
		for pid in "${pids[@]}"; do
			kill -0 "$pid" 2>/dev/null && alive=1
		done
		((alive)) || return 0
		sleep 0.1
	done
	for pid in "${pids[@]}"; do
		kill -KILL "$pid" 2>/dev/null
	done
	return 0
}

teardown() {
	[[ -n ${D:-} ]] || return 0
	reap_into_daemons
	"$REAL_TMUX" -f /dev/null -S "$LT/sock" kill-server 2>/dev/null || true
	"$REAL_TMUX" -f /dev/null -S "$RT/sock" kill-server 2>/dev/null || true
	# Only ever a scratch dir this file made: never rm anything else.
	case $D in
	/tmp/og-pj.* | /private/tmp/og-pj.*) rm -rf -- "$D" ;;
	esac
}

remote_tmux() { "$REMOTEBIN/tmux" "$@"; }

# The remote session stamped as this project's leaf.
leaf_name() {
	remote_tmux list-sessions -F '#{session_name}|#{@og_project_leaf}' | awk -F'|' -v k="$KEY" '$2 == k { print $1 }'
}

# Local sessions stamped as this project's hub, one id per line.
hub_ids() {
	tmux list-sessions -F '#{session_id}|#{@og_project}' | awk -F'|' -v k="$KEY" '$2 == k { print $1 }'
}

lines() { grep -c . "$1" || true; }

# attach does not wait for its mirror: the daemon places the window after the launcher returns.
# Polls up to 5 s, the product's own mirrorWait.
wait_hub_mirrors() {
	local i
	for ((i = 0; i < 50; i++)); do
		[ "$(tmux list-windows -t "$1" -F '#{@bridge_host}' | grep -c '^lab$')" -ge 1 ] && return 0
		sleep 0.1
	done
	return 1
}

@test "open twice: one leaf window, one hub mirror, one daemon" {
	run bash "$SHIM" open feat/x --project demo
	[ "$status" -eq 0 ]

	local leaf hub
	leaf=$(leaf_name)
	[[ $leaf =~ ^og-demo-[0-9a-f]{8}$ ]]
	[ "$(remote_tmux list-windows -t "=$leaf:" -F '#{@git_root}')" = "$D/wt-x" ]
	hub=$(hub_ids)
	[[ $hub =~ ^\$[0-9]+$ ]]
	[ "$(tmux list-windows -t "$hub" -F '#{@bridge_host}' | grep -c '^lab$')" -eq 1 ]
	[ "$(lines "$DAEMON_LOG")" -eq 1 ]

	run bash "$SHIM" open feat/x --project demo
	[ "$status" -eq 0 ]
	[ "$(leaf_name)" = "$leaf" ]
	[ "$(remote_tmux list-windows -t "=$leaf:" -F '#{@git_root}')" = "$D/wt-x" ]
	[ "$(hub_ids)" = "$hub" ]
	[ "$(tmux list-windows -t "$hub" -F '#{@bridge_host}' | grep -c '^lab$')" -eq 1 ]
	[ "$(lines "$DAEMON_LOG")" -eq 1 ]
}

@test "open from a second local session reuses the hub and its daemon" {
	run bash "$SHIM" open feat/x --project demo
	[ "$status" -eq 0 ]

	tmux new-session -d -s other
	TMUX_PANE=$(tmux display-message -p -t '=other:' '#{pane_id}')
	export TMUX_PANE
	run bash "$SHIM" open feat/x --project demo
	[ "$status" -eq 0 ]

	[ "$(lines "$DAEMON_LOG")" -eq 1 ]
	[[ $(hub_ids) =~ ^\$[0-9]+$ ]]
}

@test "og-remote-open refuses a project leaf, dedicated or placed" {
	run bash "$SHIM" open feat/x --project demo
	[ "$status" -eq 0 ]
	local leaf sessions
	leaf=$(leaf_name)
	[ -n "$leaf" ]
	sessions=$(tmux list-sessions -F '#{session_id}')

	run --separate-stderr og-remote-open lab "$leaf"
	[ "$status" -eq 1 ]
	[[ $stderr == *"lab/$leaf is a project leaf — use og project open"* ]]

	run --separate-stderr og-remote-open lab "$leaf" --into home
	[ "$status" -eq 1 ]
	[[ $stderr == *"lab/$leaf is a project leaf — use og project open"* ]]

	[ "$(lines "$DAEMON_LOG")" -eq 1 ]
	[ "$(tmux list-sessions -F '#{session_id}')" = "$sessions" ]
}

@test "og-remote-open places only a native window of a project hub" {
	local ids sid native mirror
	ids=$(remote_tmux new-session -d -s hubby -P -F '#{session_id} #{window_id}')
	sid=${ids% *}
	native=${ids#* }
	remote_tmux set-option -t "$sid" @og_project "$KEY"
	mirror=$(remote_tmux new-window -d -t "$sid:" -P -F '#{window_id}')
	remote_tmux set-option -w -t "$mirror" @bridge_win 1

	run --separate-stderr og-remote-open lab hubby --into home
	[ "$status" -eq 1 ]
	[[ $stderr == *"lab/hubby is a project hub"* ]]

	run --separate-stderr og-remote-open lab hubby --into home --window "$mirror"
	[ "$status" -eq 1 ]
	[[ $stderr == *"window $mirror of lab/hubby is a bridge mirror"* ]]
	[ "$(lines "$DAEMON_LOG")" -eq 0 ]

	run og-remote-open lab hubby --into home --window "$native"
	[ "$status" -eq 0 ]
	[ "$(lines "$DAEMON_LOG")" -eq 1 ]
}

@test "detach drops the host's mirrors and daemon, attach picks the leaf up again" {
	run bash "$SHIM" open feat/x --project demo
	[ "$status" -eq 0 ]
	local leaf hub pid remote_windows
	leaf=$(leaf_name)
	hub=$(hub_ids)
	pid=$(head -n1 "$DAEMON_LOG")
	remote_windows=$(remote_tmux list-windows -t "=$leaf:" -F '#{window_id}')

	run --separate-stderr bash "$SHIM" detach demo lab
	[ "$status" -eq 0 ]
	run ! kill -0 "$pid"
	[ "$(tmux list-windows -a -F '#{@bridge_host}' | grep -c '^lab$')" -eq 0 ]
	tmux has-session -t '=home'
	[ "$(hub_ids)" = "$hub" ]
	[ "$(leaf_name)" = "$leaf" ]
	[ "$(remote_tmux list-windows -t "=$leaf:" -F '#{window_id}')" = "$remote_windows" ]

	run bash "$SHIM" attach demo lab
	[ "$status" -eq 0 ]
	[ "$(lines "$DAEMON_LOG")" -eq 2 ]
	wait_hub_mirrors "$hub"
	[ "$(tmux list-windows -t "$hub" -F '#{@bridge_host}' | grep -c '^lab$')" -eq 1 ]
	[ "$(remote_tmux list-windows -t "=$leaf:" -F '#{window_id}')" = "$remote_windows" ]
}
