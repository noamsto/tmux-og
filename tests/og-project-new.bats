#!/usr/bin/env bats
# shellcheck disable=SC2030,SC2031,SC2016 # bats @test blocks run in subshells; export is intentional; tmux formats and '$N' targets sit in single quotes
# `og project new` end to end: the og-project shim and binary, the og-remote-open
# shim and launcher, a scratch local server and a scratch "remote" server reached
# through a fake ssh, and a fake bridge daemon/ctl. The host's checkout is a real
# throwaway repo whose origin is a local bare repo: origin/main has moved on while
# the host's local main (and its origin/main) is stale, so the case proves the new
# worktree was created from the freshly fetched remote default. Every tmux call goes
# through a shim pinned to `-f /dev/null -S <socket under $D>`, and every runtime dir
# the code under test writes (locks, daemon sockets and pidfiles) resolves under $D.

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
	tmp=$(mktemp -d /tmp/og-pn.XXXXXX) || return 1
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
	# routing probe is answered with a canned fixture, so the repo's local-path
	# origin never matters.
	cat >"$FAKEBIN/ssh" <<-'EOF'
		#!/bin/sh
		printf '%s\n' "$*" >>"$SSH_LOG"
		while [ $# -gt 0 ]; do
			case $1 in
			-o) shift 2 ;;
			-T) shift ;;
			-G) printf 'hostname %s\n' "$2"; exit 0 ;;
			*) break ;;
			esac
		done
		host=$1
		shift
		[ "${1-}" = -- ] && shift
		case "$*" in
		"sh -s" | "bash -s") PATH="$REMOTEBIN:$PATH" exec "${1%% *}" -s ;;
		esac
		# The probe for lab: the canned fixture, so the repo's local-path origin never matters.
		cat "$FIX/$host.probe"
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

	# Stub `wt`: answers the approvals pre-check from $WT_APPROVAL_JSON (logged to
	# WT_CFG_LOG, so WT_LOG holds only switch calls), records its argv and creates
	# the branch from --base through git worktree add. ${branch##*/} keeps the
	# worktree path flat.
	cat >"$FAKEBIN/wt" <<-'EOF'
		#!/bin/sh
		if [ "$1 $2 $3" = "config approvals list" ]; then
			printf '%s\n' "$*" >>"$WT_CFG_LOG"
			if [ -n "${WT_APPROVAL_JSON:-}" ]; then
				printf '%s\n' "$WT_APPROVAL_JSON"
			else
				printf '%s\n' '{"state": "no_commands", "commands": [], "stale": []}'
			fi
			exit 0
		fi
		printf '%s\n' "$*" >>"$WT_LOG"
		printf 'TMUX=%s|PANE=%s\n' "${TMUX:-}" "${TMUX_PANE:-}" >>"$WT_ENV_LOG"
		[ "$1" = switch ] || exit 1
		shift
		branch= base=
		while [ $# -gt 0 ]; do
			case $1 in
			-c) shift; branch=$1 ;;
			--base) shift; base=$1 ;;
			--base=*) base=${1#--base=} ;;
			esac
			shift
		done
		[ -n "$branch" ] && [ -n "$base" ] || exit 1
		exec git worktree add -b "$branch" "$D/repo.worktree-${branch##*/}" "$base"
	EOF

	chmod +x "$FAKEBIN"/* "$REMOTEBIN"/*
	export PATH="$FAKEBIN:$PATH"

	export WT_LOG=$D/wt.log
	: >"$WT_LOG"
	export WT_CFG_LOG=$D/wt-cfg.log
	: >"$WT_CFG_LOG"
	export WT_ENV_LOG=$D/wt-env.log
	: >"$WT_ENV_LOG"
	# origin has tip2; the host's clone is at tip1 (local main and origin/main stale).
	git init -q --bare -b main "$D/origin.git"
	git init -q -b main "$D/seed"
	git -C "$D/seed" config user.email t@t
	git -C "$D/seed" config user.name t
	git -C "$D/seed" config commit.gpgsign false
	git -C "$D/seed" commit -q --allow-empty -m one
	git -C "$D/seed" remote add origin "$D/origin.git"
	git -C "$D/seed" push -q origin main
	git clone -q "$D/origin.git" "$D/repo"
	git -C "$D/repo" config user.email t@t
	git -C "$D/repo" config user.name t
	git -C "$D/repo" config commit.gpgsign false
	git -C "$D/repo" symbolic-ref refs/remotes/origin/HEAD refs/remotes/origin/main
	git -C "$D/seed" commit -q --allow-empty -m two
	git -C "$D/seed" push -q origin main
	SHA=$(git -C "$D/repo" rev-parse HEAD)

	export FIX=$D/fix
	mkdir -p "$FIX"
	cat >"$FIX/lab.probe" <<-EOF
		I|id-lab|alice
		R|$D/repo/.git|main|https://github.com/o/demo.git
		W|$D/repo/.git|$SHA|$D/repo|main
		D|$D/repo/.git|0|0|$SHA
	EOF

	cat >"$D/projects.json" <<-EOF
		{"bridgeHosts": ["lab"], "tailscale": false,
		 "projects": {"demo": {"remote": "https://github.com/o/demo.git", "hosts": {"lab": {"path": "$D/repo"}}}}}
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
	/tmp/og-pn.* | /private/tmp/og-pn.*) rm -rf -- "$D" ;;
	esac
}

remote_tmux() { "$REMOTEBIN/tmux" "$@"; }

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

@test "new creates the worktree from the freshly fetched origin default" {
	run bash "$SHIM" new feat/y --project demo --host lab
	[ "$status" -eq 0 ]
	local tip
	tip=$(git -C "$D/origin.git" rev-parse main)
	# The host's local main is genuinely stale, so a create from it would miss the tip.
	[ "$(git -C "$D/repo" rev-parse main)" != "$tip" ]
	# Created from the fetched origin/main, not the stale local main.
	[ "$(git -C "$D/repo" merge-base feat/y origin/main)" = "$tip" ]
	[ "$(git -C "$D/repo" rev-parse origin/main)" = "$tip" ]
	[ -d "$D/repo.worktree-y" ]
	# the stub was asked for exactly the fetched base
	grep -q -- '--base origin/main' "$WT_LOG"
	run ! grep -q -- 'origin/origin/main' "$WT_LOG"
	# and the created worktree was opened through the leaf (a hub mirror exists)
	local hub
	hub=$(hub_ids)
	[ -n "$hub" ]
	wait_hub_mirrors "$hub"
}

@test "new runs wt hooks with TMUX unset and without --no-hooks" {
	TMUX=/tmp/host-tmux TMUX_PANE=%7 run bash "$SHIM" new feat/hooked --project demo --host lab
	[ "$status" -eq 0 ]
	# the caller had TMUX set, but the create script unset it before wt
	grep -qx 'TMUX=|PANE=' "$WT_ENV_LOG"
	# hooks are no longer skipped
	run ! grep -q -- '--no-hooks' "$WT_LOG"
	run ! grep -q -- '--yes' "$WT_LOG"
	grep -q -- '--base origin/main' "$WT_LOG"
}

@test "new refuses a repo with unapproved project hooks before any switch" {
	WT_APPROVAL_JSON='{"state": "approval_required", "commands": [{"phase": "pre-start", "name": "setup", "template": "true", "approved": false}], "stale": []}' \
		run bash "$SHIM" new feat/unapproved --project demo --host lab
	[ "$status" -eq 1 ]
	[[ $output == *"has unapproved worktrunk project hooks"* ]]
	grep -q -- 'config approvals list --format=json' "$WT_CFG_LOG"
	run ! grep -q switch "$WT_LOG"
	[ ! -e "$D/repo.worktree-unapproved" ]
	run ! git -C "$D/repo" rev-parse --verify -q refs/heads/feat/unapproved
}
