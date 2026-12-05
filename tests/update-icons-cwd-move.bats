#!/usr/bin/env bats
# Tests the cwd-move re-stamp (#596) and the in-place checkout re-stamp (#1404)
# in tmux-update-icons.sh.
#
# #596: a window whose first non-floating pane cd's into a different worktree
# fires the reconciler once and memoizes the move via @window_cwd_seen, so a
# settled window (or one still inside the same worktree) never forks anything on
# a later tick. Driven by the per-tick status-format caller.
#
# #1404: a `git checkout`/`switch` in place (HEAD moves, cwd does not) fires the
# reconciler via the client-independent sweep (OG_TICK_SWEEP=1) and memoizes the
# new HEAD via @window_head_seen. No git fork on the no-change path.
#
# Runs the real script against a private, config-less tmux server (like
# update-icons-enrich-trigger.bats) so bare `tmux`/`git` calls inside it see
# real windows/panes, not fakes.

setup() {
	TDIR="$BATS_TEST_TMPDIR"
	export TMUX_TMPDIR="$TDIR/tmux"
	export XDG_DATA_HOME="$BATS_TEST_TMPDIR/data"
	mkdir -p "$TMUX_TMPDIR"
	unset TMUX
	export CLAUDE_STATUS_DIR="$TDIR/claude-status"
	# shellcheck disable=SC2174  # only the root itself must be owner-only
	mkdir -p -m 700 "$CLAUDE_STATUS_DIR"
	export TMPDIR="$TDIR"

	# Fake reflow: update-icons kicks it on every relevant change; a no-op is
	# fine here, this file only asserts on the reconcile trigger.
	FAKE_REFLOW="$TDIR/fake-reflow"
	cat >"$FAKE_REFLOW" <<-EOF
		#!/bin/sh
		exit 0
	EOF
	chmod +x "$FAKE_REFLOW"

	# Fake reconciler: records its argv so we can assert whether/how it fired.
	RECONCILE_LOG="$TDIR/reconcile.log"
	FAKE_RECONCILE="$TDIR/fake-reconcile"
	cat >"$FAKE_RECONCILE" <<-EOF
		#!/bin/sh
		echo "\$*" >>"$RECONCILE_LOG"
	EOF
	chmod +x "$FAKE_RECONCILE"
	export RECONCILE_BIN="$FAKE_RECONCILE"

	# Real reconciler with its placeholders resolved, for the end-to-end
	# integration test (proves @branch/@pr_* are re-derived by the real script,
	# not just that the trigger fired). The issue stamp and reflow are fakes, as
	# in tests/reconcile.bats.
	FAKE_ISSUE_STAMP="$TDIR/fake-issue-stamp"
	cat >"$FAKE_ISSUE_STAMP" <<-EOF
		#!/bin/sh
		exit 0
	EOF
	chmod +x "$FAKE_ISSUE_STAMP"
	REAL_RECONCILE="$TDIR/reconcile.sh"
	sed \
		-e "1s|^#!.*|#!$(command -v bash)|" \
		-e "s|@issue_stamp@|$FAKE_ISSUE_STAMP|" \
		-e "s|@reflow@|$FAKE_REFLOW|" \
		scripts/tmux-reconcile-window.sh >"$REAL_RECONCILE"
	chmod +x "$REAL_RECONCILE"

	# Runnable update-icons with Nix placeholders resolved; @reconcile@ (and
	# @issue_stamp@) are left raw (unsubstituted) on purpose — RECONCILE_BIN
	# above wins per the ${RECONCILE_BIN:-@reconcile@} pattern (same as
	# AGENT_DETECT_BIN / ISSUE_STAMP_BIN in the enrich-trigger test).
	UPDATE_ICONS="$TDIR/update-icons.sh"
	licons="$TDIR/lib-icons.sh"
	sed -e 's/@ICON_MAP@//' -e 's/@FALLBACK_ICON@//' scripts/lib-icons.sh >"$licons"
	sed \
		-e "s|@lib_icons@|$licons|g" \
		-e "s|@lib_claude@|$PWD/scripts/lib-claude.sh|g" \
		-e "s|@lib_log@|$PWD/scripts/lib-log.sh|g" \
		-e "s|@reflow@|$FAKE_REFLOW|g" \
		-e 's|@MAX_ICONS@|5|g' \
		scripts/tmux-update-icons.sh >"$UPDATE_ICONS"

	REPO_A="$TDIR/repo-a"
	REPO_B="$TDIR/repo-b"
	mkrepo "$REPO_A"
	mkrepo "$REPO_B"
	NONGIT="$TDIR/nongit"
	mkdir -p "$NONGIT"

	OG_TEST_ISOLATED=1
	command -v tmux >/dev/null || skip "tmux not on PATH"

	tmux -f /dev/null new-session -d -s S -c "$REPO_A" -x 200 -y 50
	tmux set -g base-index 0
	# Address the window by id, never "S:0": base-index is only pinned after the
	# session exists, and a tmux whose config sets base-index 1 (this repo's own
	# wrapper, which a local `bats` run picks up off PATH) numbers that first
	# window 1. WIN is stable either way.
	WIN=$(tmux display-message -p -t S '#{window_id}')
	local v
	for v in thm_bg thm_mauve thm_subtext_0 thm_fg thm_overlay_0 thm_overlay_1 thm_peach thm_green thm_red; do
		tmux set -g "@$v" "#000000"
	done
}

teardown() {
	# bats runs teardown even after a skip in setup: only kill a server setup isolated.
	[[ -n ${OG_TEST_ISOLATED:-} ]] || return 0
	tmux kill-server 2>/dev/null || true
}

mkrepo() {
	mkdir -p "$1"
	git -C "$1" init -q
	git -C "$1" config user.email t@t
	git -C "$1" config user.name t
	git -C "$1" config commit.gpgsign false
	git -C "$1" commit -q --allow-empty -m init
	git -C "$1" branch -q -M main
}

# Canonicalized path, the same way tmux reports pane_current_path (and the way
# tmux-worktree-match derives w_phys) — a plain string compare against a
# possibly-symlinked tmp dir (e.g. macOS /tmp -> /private/tmp) would flake.
physical() {
	(cd -P -- "$1" 2>/dev/null && pwd -P)
}

run_update_icons() {
	bash "$UPDATE_ICONS" S >/dev/null 2>&1 || true
}

# Drive the client-independent 5s sweep path (`@og-sweep-tick`).
sweep_tick() {
	OG_TICK_SWEEP=1 bash "$UPDATE_ICONS" >/dev/null 2>&1 || true
}

wait_for() {
	for _ in $(seq 1 40); do
		[[ -s $1 ]] && return 0
		sleep 0.05
	done
	return 1
}

@test "moves repo: fires once, memoizes the new cwd" {
	local top_a top_b pane_id
	top_a="$(git -C "$REPO_A" rev-parse --show-toplevel)"
	# Pre-stamp the settled state, as if the window's creation-time reconcile
	# already ran for repo A.
	tmux set -w -t "$WIN" @worktree "$top_a"
	tmux set -w -t "$WIN" @window_cwd_seen "$top_a"
	run_update_icons
	[ ! -s "$RECONCILE_LOG" ]

	pane_id="$(tmux display -t "$WIN" -p '#{pane_id}')"
	tmux respawn-pane -k -t "$WIN" -c "$REPO_B"
	run_update_icons
	wait_for "$RECONCILE_LOG"

	top_b="$(git -C "$REPO_B" rev-parse --show-toplevel)"
	[ "$(cat "$RECONCILE_LOG")" = "$pane_id --cwd-move" ]
	[ "$(tmux show -wv -t "$WIN" @window_cwd_seen)" = "$top_b" ]

	# Settles: no re-fire on a later tick over the same (now-seen) cwd.
	run_update_icons
	sleep 0.2
	[ "$(wc -l <"$RECONCILE_LOG")" -eq 1 ]
}

@test "does not move: several ticks fire zero times, cwd_seen stays unset" {
	local top_a
	top_a="$(git -C "$REPO_A" rev-parse --show-toplevel)"
	tmux set -w -t "$WIN" @worktree "$top_a"

	run_update_icons
	run_update_icons
	run_update_icons
	sleep 0.2

	[ ! -s "$RECONCILE_LOG" ]
	[ -z "$(tmux show -wv -t "$WIN" @window_cwd_seen 2>/dev/null)" ]
}

@test "already stale: fires once on the first tick, then settles" {
	local top_a pane_id
	top_a="$(git -C "$REPO_A" rev-parse --show-toplevel)"
	# @worktree names an unrelated directory — as if it outlived a cd, never
	# reconciled since.
	tmux set -w -t "$WIN" @worktree "$TDIR/unrelated"

	pane_id="$(tmux display -t "$WIN" -p '#{pane_id}')"
	run_update_icons
	wait_for "$RECONCILE_LOG"
	[ "$(cat "$RECONCILE_LOG")" = "$pane_id --cwd-move" ]
	[ "$(tmux show -wv -t "$WIN" @window_cwd_seen)" = "$top_a" ]

	run_update_icons
	sleep 0.2
	[ "$(wc -l <"$RECONCILE_LOG")" -eq 1 ]
}

@test "subdirectory cd stays under the worktree: fires zero times" {
	local top_a sub
	top_a="$(git -C "$REPO_A" rev-parse --show-toplevel)"
	sub="$REPO_A/sub"
	mkdir -p "$sub"
	tmux set -w -t "$WIN" @worktree "$top_a"
	tmux respawn-pane -k -t "$WIN" -c "$sub"

	run_update_icons
	run_update_icons
	sleep 0.2

	[ ! -s "$RECONCILE_LOG" ]
}

@test "bridge mirror window: fires zero times even outside its worktree" {
	tmux set -w -t "$WIN" @bridge_win 1
	tmux set -w -t "$WIN" @worktree "$TDIR/unrelated"

	run_update_icons
	run_update_icons
	sleep 0.2

	[ ! -s "$RECONCILE_LOG" ]
}

@test "non-git cwd: fires once, then settles rather than forking every tick" {
	local pane_id
	pane_id="$(tmux display -t "$WIN" -p '#{pane_id}')"
	tmux respawn-pane -k -t "$WIN" -c "$NONGIT"

	run_update_icons
	wait_for "$RECONCILE_LOG"
	[ "$(cat "$RECONCILE_LOG")" = "$pane_id --cwd-move" ]
	[ "$(tmux show -wv -t "$WIN" @window_cwd_seen)" = "$(physical "$NONGIT")" ]

	run_update_icons
	sleep 0.2
	[ "$(wc -l <"$RECONCILE_LOG")" -eq 1 ]
}

@test ".worktrees boundary: a nested checkout is not inside its parent" {
	local top_a wtdir
	top_a="$(git -C "$REPO_A" rev-parse --show-toplevel)"
	wtdir="$REPO_A/.worktrees/x"
	mkdir -p "$wtdir"
	tmux set -w -t "$WIN" @worktree "$top_a"
	tmux respawn-pane -k -t "$WIN" -c "$wtdir"

	run_update_icons
	wait_for "$RECONCILE_LOG"

	[ -s "$RECONCILE_LOG" ]
}

@test "floating pane in another repo is not the window's cwd" {
	if ! tmux new-pane -t "$WIN" -x 30 -y 10 -X 10 -Y 10 -c "$REPO_B" 2>/dev/null; then
		skip "this tmux cannot create a floating pane"
	fi
	local floating
	floating="$(tmux list-panes -t "$WIN" -F '#{pane_floating_flag}' | tr -d '\n')"
	case "$floating" in
	*1*) ;;
	*)
		skip "this tmux does not report pane_floating_flag"
		;;
	esac

	local top_a
	top_a="$(git -C "$REPO_A" rev-parse --show-toplevel)"
	tmux set -w -t "$WIN" @worktree "$top_a"

	run_update_icons
	run_update_icons
	sleep 0.2

	[ ! -s "$RECONCILE_LOG" ]
}

@test "pane focus: selecting a non-floating pane in another repo fires zero times" {
	tmux split-window -t "$WIN" -c "$REPO_B"

	local top_a
	top_a="$(git -C "$REPO_A" rev-parse --show-toplevel)"
	tmux set -w -t "$WIN" @worktree "$top_a"
	tmux set -w -t "$WIN" @window_cwd_seen "$top_a"

	# The window's authority stays the first non-floating pane (repo A), so
	# switching the active pane to the second one (repo B) must not fire —
	# only the FIRST pane in list-panes order decides the window's cwd.
	tmux select-pane -t "$WIN".1

	run_update_icons
	run_update_icons
	sleep 0.2

	[ ! -s "$RECONCILE_LOG" ]
}

# --- In-place checkout re-stamp (#1404): the client-independent sweep ---

@test "in-place checkout: sweep fires once and memoizes the new HEAD" {
	local top_a pane_id
	top_a="$(git -C "$REPO_A" rev-parse --show-toplevel)"
	pane_id="$(tmux display -t "$WIN" -p '#{pane_id}')"
	tmux set -w -t "$WIN" @worktree "$top_a"
	tmux set -w -t "$WIN" @git_root "$top_a"
	tmux set -w -t "$WIN" @branch main
	tmux set -w -t "$WIN" @window_head_seen main

	git -C "$REPO_A" checkout -q -b feat/other
	sweep_tick
	wait_for "$RECONCILE_LOG"
	[ "$(cat "$RECONCILE_LOG")" = "$pane_id --cwd-move" ]
	[ "$(tmux show -wv -t "$WIN" @window_head_seen)" = "feat/other" ]

	# Settles: the memo now matches HEAD, so a later sweep fires nothing.
	sweep_tick
	sleep 0.2
	[ "$(wc -l <"$RECONCILE_LOG")" -eq 1 ]
}

@test "settled window runs no git on the sweep (no-change path)" {
	local top_a shimdir
	top_a="$(git -C "$REPO_A" rev-parse --show-toplevel)"
	tmux set -w -t "$WIN" @worktree "$top_a"
	tmux set -w -t "$WIN" @git_root "$top_a"
	tmux set -w -t "$WIN" @branch main
	tmux set -w -t "$WIN" @window_head_seen main

	# HEAD == @branch == memo: the HEAD read must be pure bash, so any git the
	# sweep forks lands in this log. It must stay empty.
	shimdir="$TDIR/git-shim"
	mkdir -p "$shimdir"
	cat >"$shimdir/git" <<-EOF
		#!/bin/sh
		echo "\$*" >>"$TDIR/git.log"
		exit 1
	EOF
	chmod +x "$shimdir/git"

	PATH="$shimdir:$PATH" sweep_tick
	sleep 0.2
	[ ! -s "$TDIR/git.log" ]
	[ ! -s "$RECONCILE_LOG" ]
}

@test "in-place checkout on a bridge mirror: sweep fires zero times" {
	local top_a
	top_a="$(git -C "$REPO_A" rev-parse --show-toplevel)"
	tmux set -w -t "$WIN" @bridge_win 1
	tmux set -w -t "$WIN" @worktree "$top_a"
	tmux set -w -t "$WIN" @git_root "$top_a"
	tmux set -w -t "$WIN" @branch main
	tmux set -w -t "$WIN" @window_head_seen main

	git -C "$REPO_A" checkout -q -b feat/mirror
	sweep_tick
	sleep 0.2

	[ ! -s "$RECONCILE_LOG" ]
	[ "$(tmux show -wv -t "$WIN" @window_head_seen)" = "main" ]
}

@test "detached HEAD: sweep fires once with the sentinel memo, then settles" {
	local top_a pane_id
	top_a="$(git -C "$REPO_A" rev-parse --show-toplevel)"
	pane_id="$(tmux display -t "$WIN" -p '#{pane_id}')"
	tmux set -w -t "$WIN" @worktree "$top_a"
	tmux set -w -t "$WIN" @git_root "$top_a"
	tmux set -w -t "$WIN" @branch main
	tmux set -w -t "$WIN" @window_head_seen main

	git -C "$REPO_A" checkout -q --detach
	sweep_tick
	wait_for "$RECONCILE_LOG"
	[ "$(cat "$RECONCILE_LOG")" = "$pane_id --cwd-move" ]
	[ "$(tmux show -wv -t "$WIN" @window_head_seen)" = "detached:HEAD" ]

	sweep_tick
	sleep 0.2
	[ "$(wc -l <"$RECONCILE_LOG")" -eq 1 ]
}

@test "symlinked .git/HEAD: sweep fires zero times and writes no memo" {
	local symroot
	symroot="$TDIR/symroot"
	mkdir -p "$symroot/.git"
	# A real target so the symlink is resolvable: were `! -L` dropped, the guard
	# would read this branch instead of rejecting the symlinked HEAD.
	printf 'ref: refs/heads/other\n' >"$TDIR/realhead"
	ln -s "$TDIR/realhead" "$symroot/.git/HEAD"
	symroot="$(physical "$symroot")"
	tmux respawn-pane -k -t "$WIN" -c "$symroot"
	tmux set -w -t "$WIN" @worktree "$symroot"
	tmux set -w -t "$WIN" @git_root "$symroot"
	tmux set -w -t "$WIN" @branch main

	# read_head_branch Lstat-rejects a symlinked HEAD (rather than reading
	# whatever it points at) like gitbranch.go, so the sweep skips the window
	# and leaves the memo unset.
	sweep_tick
	sleep 0.2

	[ ! -s "$RECONCILE_LOG" ]
	[ -z "$(tmux show -wv -t "$WIN" @window_head_seen 2>/dev/null)" ]
}

@test "sentinel collision: 'detached|HEAD' switching to detached HEAD fires once" {
	git check-ref-format --branch 'detached|HEAD' >/dev/null 2>&1 ||
		skip "this git rejects a '|' in a branch name"
	local top_a pane_id
	top_a="$(git -C "$REPO_A" rev-parse --show-toplevel)"
	pane_id="$(tmux display -t "$WIN" -p '#{pane_id}')"
	git -C "$REPO_A" checkout -q -b 'detached|HEAD'
	tmux set -w -t "$WIN" @worktree "$top_a"
	tmux set -w -t "$WIN" @git_root "$top_a"
	tmux set -w -t "$WIN" @branch 'detached|HEAD'
	# The squashed form tmux's row yields for the branch 'detached|HEAD', and
	# exactly what a space sentinel produced for a detached HEAD: identical, so
	# the old sentinel never fired on the switch and @branch/@pr_* stayed stale.
	tmux set -w -t "$WIN" @window_head_seen 'detached HEAD'

	git -C "$REPO_A" checkout -q --detach
	sweep_tick
	wait_for "$RECONCILE_LOG"
	[ "$(cat "$RECONCILE_LOG")" = "$pane_id --cwd-move" ]
	[ "$(wc -l <"$RECONCILE_LOG")" -eq 1 ]
	[ "$(tmux show -wv -t "$WIN" @window_head_seen)" = "detached:HEAD" ]
}

@test "linked worktree in-place checkout: gitdir: resolution fires once" {
	local top_a wt pane_id
	top_a="$(git -C "$REPO_A" rev-parse --show-toplevel)"
	wt="$TDIR/wt"
	git -C "$REPO_A" worktree add -q -b wt-branch "$wt"
	wt="$(physical "$wt")"
	pane_id="$(tmux display -t "$WIN" -p '#{pane_id}')"
	tmux respawn-pane -k -t "$WIN" -c "$wt"
	tmux set -w -t "$WIN" @worktree "$wt"
	tmux set -w -t "$WIN" @git_root "$wt"
	tmux set -w -t "$WIN" @branch wt-branch
	tmux set -w -t "$WIN" @window_head_seen wt-branch

	git -C "$wt" checkout -q -b wt-other
	sweep_tick
	wait_for "$RECONCILE_LOG"
	[ "$(cat "$RECONCILE_LOG")" = "$pane_id --cwd-move" ]
	[ "$(tmux show -wv -t "$WIN" @window_head_seen)" = "wt-other" ]
}

@test "linked worktree cd: per-tick move gate fires once" {
	local wt pane_id
	wt="$TDIR/wt"
	git -C "$REPO_A" worktree add -q -b cd-branch "$wt"
	wt="$(physical "$wt")"
	pane_id="$(tmux display -t "$WIN" -p '#{pane_id}')"
	tmux set -w -t "$WIN" @worktree "$wt"
	# The main checkout is not under the linked worktree, so the #596 per-tick
	# gate fires once the pane sits back in it.
	tmux respawn-pane -k -t "$WIN" -c "$REPO_A"

	run_update_icons
	wait_for "$RECONCILE_LOG"
	[ "$(cat "$RECONCILE_LOG")" = "$pane_id --cwd-move" ]
}

@test "real reconcile: in-place checkout re-derives @branch and clears stale @pr_*" {
	local top_a
	top_a="$(git -C "$REPO_A" rev-parse --show-toplevel)"
	tmux set -w -t "$WIN" @worktree "$top_a"
	tmux set -w -t "$WIN" @git_root "$top_a"
	tmux set -w -t "$WIN" @branch main
	tmux set -w -t "$WIN" @window_head_seen main
	tmux set -w -t "$WIN" @pr_number 999

	export RECONCILE_BIN="$REAL_RECONCILE"
	git -C "$REPO_A" checkout -q -b feat/other
	sweep_tick

	# The real reconciler runs in the background; wait for it to re-tag.
	for _ in $(seq 1 40); do
		[ "$(tmux show -wv -t "$WIN" @branch 2>/dev/null)" = "feat/other" ] && break
		sleep 0.05
	done
	[ "$(tmux show -wv -t "$WIN" @branch)" = "feat/other" ]
	[ -z "$(tmux show -wv -t "$WIN" @pr_number 2>/dev/null)" ]
}

@test "pipe branch: memo is squashed like the row, so the sweep fires zero times" {
	local top_a
	git check-ref-format --branch 'feat/a|b' >/dev/null 2>&1 ||
		skip "this git rejects a '|' in a branch name"
	top_a="$(git -C "$REPO_A" rev-parse --show-toplevel)"
	tmux set -w -t "$WIN" @worktree "$top_a"
	tmux set -w -t "$WIN" @git_root "$top_a"
	tmux set -w -t "$WIN" @branch 'feat/a|b'
	# The squashed form tmux's list-panes row yields for @window_head_seen: the
	# raw '|' must not survive into the memo or the compare would never match.
	tmux set -w -t "$WIN" @window_head_seen 'feat/a b'

	git -C "$REPO_A" checkout -q -b 'feat/a|b'
	sweep_tick
	sleep 0.2

	[ ! -s "$RECONCILE_LOG" ]
	[ "$(tmux show -wv -t "$WIN" @window_head_seen)" = "feat/a b" ]
}

@test "no memo: falls back to @branch, settles, then fires once on checkout" {
	local top_a pane_id
	top_a="$(git -C "$REPO_A" rev-parse --show-toplevel)"
	pane_id="$(tmux display -t "$WIN" -p '#{pane_id}')"
	tmux set -w -t "$WIN" @worktree "$top_a"
	tmux set -w -t "$WIN" @git_root "$top_a"
	tmux set -w -t "$WIN" @branch main

	# No @window_head_seen yet: the memo falls back to @branch, which matches
	# HEAD (main), so the sweep fires nothing and writes no memo.
	sweep_tick
	sleep 0.2
	[ ! -s "$RECONCILE_LOG" ]
	[ -z "$(tmux show -wv -t "$WIN" @window_head_seen 2>/dev/null)" ]

	git -C "$REPO_A" checkout -q -b feat/fallback
	sweep_tick
	wait_for "$RECONCILE_LOG"
	[ "$(cat "$RECONCILE_LOG")" = "$pane_id --cwd-move" ]
	[ "$(tmux show -wv -t "$WIN" @window_head_seen)" = "feat/fallback" ]
}
