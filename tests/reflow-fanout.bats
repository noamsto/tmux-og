#!/usr/bin/env bats
# Fan-out reflow correctness (issue #150): when the dispatcher opens worker
# windows and stamps @crew_name/@crew_color on them, the crew badge must appear
# and the grid must realign WITHOUT waiting for an unrelated structural event
# (a window close) to bust the win_count:WIDTH reflow cache.
#
# Runs the real scripts against a private, config-less tmux server so bare
# `tmux` calls inside the scripts resolve to it (via TMUX_TMPDIR), never the
# developer's own server.
#
# Run it through nix (`nix build .#checks.<system>.reflow-fanout-tests`, which
# `nix flake check` covers), not a bare `bats tests/reflow-fanout.bats`. The
# tests address the session's first window as S:0, which holds under the plain
# tmux the check pins — but tmux-og's own wrapper bakes in `-f <conf>` ahead of
# the `-f /dev/null` below, and that conf sets base-index 1, so with the wrapper
# on PATH the window is S:1 and half the file fails with "no such window: S:0".

setup() {
	TDIR="$BATS_TEST_TMPDIR"
	export TMUX_TMPDIR="$TDIR/tmux"
	export XDG_DATA_HOME="$BATS_TEST_TMPDIR/data"
	mkdir -p "$TMUX_TMPDIR"
	unset TMUX
	# Isolated Claude state root so update-icons' pane/task/name scans find nothing.
	export CLAUDE_STATUS_DIR="$TDIR/claude-status"
	# shellcheck disable=SC2174  # only the root itself must be owner-only
	mkdir -p -m 700 "$CLAUDE_STATUS_DIR"
	# Pin TMPDIR so the reflow lock lands where the test can find it.
	export TMPDIR="$TDIR"

	# Fake reflow: records each invocation's argv so we can assert it fired.
	REFLOW_LOG="$TDIR/reflow.log"
	FAKE_REFLOW="$TDIR/fake-reflow"
	cat >"$FAKE_REFLOW" <<-EOF
		#!/bin/sh
		echo "\$*" >>"$REFLOW_LOG"
	EOF
	chmod +x "$FAKE_REFLOW"

	# Runnable update-icons with Nix placeholders resolved.
	UPDATE_ICONS="$TDIR/update-icons.sh"
	local licons
	licons="$TDIR/lib-icons.sh"
	sed -e 's/@ICON_MAP@//' -e 's/@FALLBACK_ICON@//' scripts/lib-icons.sh >"$licons"
	sed \
		-e "s|@lib_icons@|$licons|g" \
		-e "s|@lib_claude@|$PWD/scripts/lib-claude.sh|g" \
		-e "s|@lib_log@|$PWD/scripts/lib-log.sh|g" \
		-e "s|@reflow@|$FAKE_REFLOW|g" \
		-e 's|@MAX_ICONS@|5|g' \
		scripts/tmux-update-icons.sh >"$UPDATE_ICONS"

	# Runnable reflow with Nix placeholders resolved.
	REFLOW="$TDIR/reflow.sh"
	local lenrich
	lenrich="$TDIR/lib-enrich.sh"
	sed \
		-e 's/@providers@/linear github/g' \
		-e 's/@enrich_icon_linear@/L/g' -e 's/@enrich_icon_github@/G/g' -e 's/@enrich_icon_pr@/R/g' \
		-e 's/@enrich_icon_pending@/P/g' -e 's/@enrich_icon_success@/S/g' \
		-e 's/@enrich_icon_failure@/F/g' -e 's/@enrich_icon_merged@/M/g' \
		-e 's/@enrich_icon_closed@/X/g' -e 's/@enrich_icon_conflict@/C/g' \
		scripts/lib-enrich.sh >"$lenrich"
	sed \
		-e "s|@lib_icons@|$licons|g" \
		-e "s|@lib_enrich@|$lenrich|g" \
		-e "s|@lib_log@|$PWD/scripts/lib-log.sh|g" \
		-e "s|@lib_reflow@|$PWD/scripts/lib-reflow.sh|g" \
		-e 's|@MAX_ICONS@|5|g' \
		-e "1s|.*|#!$BASH|" \
		scripts/tmux-reflow-windows.sh >"$REFLOW"
	# Executable, with a sandbox-resolvable shebang: a lock-starved reflow
	# re-execs itself ($0) as a detached waiter.
	chmod +x "$REFLOW"

	OG_TEST_ISOLATED=1
	command -v tmux >/dev/null || skip "tmux not on PATH"

	tmux -f /dev/null new-session -d -s S -x 200 -y 50
	tmux set -g base-index 0
	local v
	for v in thm_bg thm_mauve thm_subtext_0 thm_fg thm_overlay_0 thm_overlay_1 thm_peach thm_green thm_red; do
		tmux set -g "@$v" "#000000"
	done
}

teardown() {
	# bats runs teardown even after a skip in setup: only kill a server setup isolated.
	[[ -n ${OG_TEST_ISOLATED:-} ]] || return 0
	tmux kill-server 2>/dev/null || true
	tmux -L og1038 kill-server 2>/dev/null || true
	# The debounce tests plant a legacy /tmp stamp; remove it only if this test
	# created it (LEGACY_STAMP stays empty otherwise), never another user's.
	if [[ -n ${LEGACY_STAMP:-} ]]; then
		rm -f -- "$LEGACY_STAMP"
	fi
}

run_update_icons() {
	: >"$REFLOW_LOG"
	# `|| true`: update-icons fires the reflow with `… & disown`; our fake reflow
	# is instant, so it can be reaped before `disown` runs and make disown (the
	# last command) exit non-zero. tmux ignores this #() callback's exit code, and
	# the reflow log is written before disown regardless — so assert on the log,
	# not the exit status.
	bash "$UPDATE_ICONS" S >/dev/null 2>&1 || true
	# update-icons backgrounds the reflow (`& disown`); wait briefly for the log.
	for _ in $(seq 1 40); do
		[[ -s $REFLOW_LOG ]] && return 0
		sleep 0.05
	done
	return 0
}

@test "crew stamp triggers a forced reflow" {
	run_update_icons # baseline tick seeds window state
	tmux set -wq -t S:0 @crew_name "atlas"
	tmux set -wq -t S:0 @crew_color "#ff0000"

	run_update_icons
	grep -q -- '--force' "$REFLOW_LOG"
}

@test "an unchanged crew name does not re-fire the reflow" {
	tmux set -wq -t S:0 @crew_name "atlas"
	run_update_icons # detects atlas -> fires (and records the seen value)

	run_update_icons # nothing changed
	[ ! -s "$REFLOW_LOG" ]
}

@test "a held reflow lock defers a concurrent reflow's write (no lost update)" {
	tmux new-window -d
	tmux new-window -d # 3 windows -> reflow computes key 3:200:0 (no client height)
	local lock="$TDIR/og-reflow.lock.S"
	mkdir "$lock" # simulate an in-flight reflow holding the lock
	tmux set -q @reflow_key "sentinel"

	bash "$REFLOW" S 200 --force >/dev/null 2>&1 &
	local rpid=$!

	sleep 0.3
	# blocked on the lock -> must not have clobbered anything yet
	[ "$(tmux show -v @reflow_key)" = "sentinel" ]

	rmdir "$lock" # holder finishes
	wait "$rpid"
	# now it acquired, recomputed against fresh state, and stamped the real key
	[ "$(tmux show -v @reflow_key)" = "3:200:0" ]
}

@test "a window count change during a held lock stamps the count it rendered, not its pre-lock snapshot (#614)" {
	tmux new-window -d
	tmux new-window -d
	local ids
	ids=$(tmux list-windows -t S -F '#{window_id}' | tail -n +2)
	local lock="$TDIR/og-reflow.lock.S"
	mkdir "$lock"
	tmux set -q @reflow_key "sentinel"

	bash "$REFLOW" S 200 --force >/dev/null 2>&1 &
	local rpid=$!

	# Close windows while it waits on the lock, after it read win_count=3.
	# On a very slow runner this can pass without racing, never fail wrongly.
	sleep 1
	local id
	for id in $ids; do tmux kill-window -t "$id"; done

	rmdir "$lock"
	wait "$rpid"
	# Stamps the count it rendered (1), not its pre-lock snapshot (3). Poll: a
	# runner slow enough to overrun the foreground budget hands off to the waiter.
	local key=""
	for _ in $(seq 1 50); do
		key=$(tmux show -v @reflow_key)
		[ "$key" = "1:200:0" ] && break
		sleep 0.1
	done
	[ "$key" = "1:200:0" ]
}

@test "a lock held past the foreground budget never writes unlocked, and a detached waiter renders once it frees (#614)" {
	# The foreground gives up after ~2s without writing (writing unlocked would
	# tear), but the render is still owed: a detached waiter picks it up.
	local lock="$TDIR/og-reflow.lock.S"
	mkdir "$lock"
	tmux set -q @reflow_key "sentinel"
	# The timeout only catches a hang; startup on a slow runner is not the budget.
	timeout 15 bash "$REFLOW" S 200 --force >/dev/null 2>&1
	local rstatus=$?
	[ "$rstatus" -eq 0 ]
	[ "$(tmux show -v @reflow_key)" = "sentinel" ]
	rmdir "$lock"
	local key=""
	for _ in $(seq 1 50); do
		key=$(tmux show -v @reflow_key)
		[ "$key" = "1:200:0" ] && break
		sleep 0.1
	done
	[ "$key" = "1:200:0" ]
}

@test "a dead holder's lock is stolen by the detached waiter (#614)" {
	# A SIGKILLed holder never releases its lock dir; the waiter outlasts the
	# stale window and steals it. Staleness is whole-second and a slow runner's
	# startup adds to the ~2s foreground budget, so keep the window well clear
	# of both or the foreground steals it itself.
	export OG_LOCK_STALE_SECONDS=10
	local lock="$TDIR/og-reflow.lock.S"
	mkdir "$lock"
	tmux set -q @reflow_key "sentinel"
	timeout 15 bash "$REFLOW" S 200 --force >/dev/null 2>&1
	local rstatus=$?
	[ "$rstatus" -eq 0 ]
	[ "$(tmux show -v @reflow_key)" = "sentinel" ]
	local key=""
	for _ in $(seq 1 250); do
		key=$(tmux show -v @reflow_key)
		[ "$key" = "1:200:0" ] && break
		sleep 0.1
	done
	[ "$key" = "1:200:0" ]
}

@test "empty or non-numeric WIDTH exits without poisoning @reflow_key" {
	# Prior good key must survive a reflow that has nothing to measure (no
	# attached client → #{client_width} empty) or an explicit junk width.
	tmux set -q @reflow_key "3:200"

	run bash "$REFLOW" S --force
	[ "$status" -eq 0 ]
	[ "$(tmux show -v @reflow_key)" = "3:200" ]

	run bash "$REFLOW" S "0" --force
	[ "$status" -eq 0 ]
	[ "$(tmux show -v @reflow_key)" = "3:200" ]

	run bash "$REFLOW" S "bogus" --force
	[ "$status" -eq 0 ]
	[ "$(tmux show -v @reflow_key)" = "3:200" ]
}

@test "zoom marker is carved from the label so the grid slot stays uniform" {
	# The inline " 󰁌" marker (LABEL_Z) is 2 cells; a zoomed window must reserve
	# them from its own label budget, or its grid slot renders 2 cells wide and
	# shoves that row's icons/PR/separator right (issue #150 follow-up).
	tmux set -wq -t S:0 @branch "aaa"
	tmux new-window -d # S:1 -> the zoomed twin
	tmux set -wq -t S:1 @branch "aaa"
	tmux new-window -d # S:2 -> long branch drives colw so the twins pad, not clip
	tmux set -wq -t S:2 @branch "a-very-long-branch-name-here"

	tmux split-window -d -t S:1
	tmux resize-pane -Z -t S:1
	[ "$(tmux display -t S:1 -p '#{window_zoomed_flag}')" = "1" ]

	# Narrow enough to force the multi-line grid (where the carve matters).
	bash "$REFLOW" S 80 --force >/dev/null 2>&1

	# shellcheck source=/dev/null
	source "$TDIR/lib-icons.sh"
	dw() { measure_display_width "$1"; }
	dw "$(tmux show -wv -t S:0 @window_label_disp)"
	local plain=$REPLY_DW
	dw "$(tmux show -wv -t S:1 @window_label_disp)"
	local zoomed=$REPLY_DW
	# Same content + same colw; the zoomed twin's remainder is exactly 2 shorter.
	[ "$plain" -eq "$((zoomed + 2))" ]
}

@test "a bridge window labels from @window_bridge_name, not the clobbered window_name" {
	# Simulate the real-config clobber: window_name is the wrong cwd-derived
	# name, but the daemon-owned @window_bridge_name holds the remote name.
	tmux set -wq -t S:0 @bridge_win 1
	tmux set-window-option -t S:0 automatic-rename off
	tmux rename-window -t S:0 tmux-og             # the wrong name
	tmux set -wq -t S:0 @window_bridge_name shell # the remote name

	bash "$REFLOW" S 200 --force >/dev/null 2>&1

	[ "$(tmux show -wv -t S:0 @window_label_short)" = "shell" ]
}

# Bridge label carry (#462): the daemon stamps the remote window's own label
# state under @bridge_*. Reflow must feed those through the same width math as a
# local window's, or a mirror renders no badge and no identity.
stamp_mirror() {
	local w=$1 id=$2 rest=$3 crew=$4
	tmux set -wq -t "S:$w" @bridge_win 1
	tmux set-window-option -t "S:$w" automatic-rename off
	tmux set -wq -t "S:$w" @bridge_label_id "$id"
	tmux set -wq -t "S:$w" @bridge_label_rest_long "$rest"
	tmux set -wq -t "S:$w" @bridge_crew_name "$crew"
}

@test "a mirror window renders the bridge crew badge and identity" {
	stamp_mirror 0 "G #460" " land the fix" "atlas"
	tmux set -wq -t S:0 @bridge_crew_color "#ff0000"
	tmux set -wq -t S:0 @bridge_pr_plain " S #12"

	bash "$REFLOW" S 200 --force >/dev/null 2>&1

	[ "$(tmux show -wv -t S:0 @window_crew_disp)" = "atlas " ]
	[ "$(tmux show -wv -t S:0 @window_label_id_disp)" = "G #460" ]
	[ "$(tmux show -wv -t S:0 @window_label_id)" = "G #460" ]
	[ "$(tmux show -wv -t S:0 @window_label_rest_long)" = " land the fix" ]
	# Short mode drops the remainder for an id-bearing window, as the local
	# build_window_label does — otherwise total_short == total_long.
	[ -z "$(tmux show -wv -t S:0 @window_label_rest_short)" ]
	[ "$(tmux show -wv -t S:0 @window_pr_plain)" = " S #12" ]
}

@test "a bare mirror renders the remote name and adds no badge or id column" {
	tmux set -wq -t S:0 @bridge_win 1
	tmux set-window-option -t S:0 automatic-rename off
	tmux rename-window -t S:0 tmux-og
	tmux set -wq -t S:0 @window_bridge_name shell

	bash "$REFLOW" S 200 --force >/dev/null 2>&1

	[ "$(tmux show -wv -t S:0 @window_label_short)" = "shell" ]
	[ -z "$(tmux show -wv -t S:0 @window_crew_disp)" ]
	[ -z "$(tmux show -wv -t S:0 @window_label_id)" ]
}

@test "a narrow mirror grid drops the badge before the id and keeps columns exact" {
	for _ in 1 2 3; do tmux new-window -d; done
	# Uneven id widths, so the column's padding has to compensate for a real
	# difference rather than for nothing.
	stamp_mirror 0 "G #4" " a remote branch title" "atlas"
	stamp_mirror 1 "G #4601" " another title" "atlas"
	stamp_mirror 2 "G #460000" " a remote branch title" "atlas"
	stamp_mirror 3 "G #46" " yet another" "atlas"

	bash "$REFLOW" S 80 --force >/dev/null 2>&1

	local per
	per=$(tmux show -v @window_per)
	[ "$per" -lt 4 ] # multiline, or there are no columns to be exact about

	# The widest id overruns its column with the badge attached: the badge is
	# decoration and goes first, the ticket id is identity and survives whole.
	[ -z "$(tmux show -wv -t "S:$per" @window_crew_disp)" ]
	[ "$(tmux show -wv -t "S:$per" @window_label_id_disp)" = "G #460000" ]
	# ... while its column neighbour still has room for its own badge, which is
	# what keeps the equality below from being a tautology.
	[ -n "$(tmux show -wv -t S:0 @window_crew_disp)" ]

	# shellcheck source=/dev/null
	source "$TDIR/lib-icons.sh"
	# S:0 and S:$per sit in the same grid column. Everything the slot renders off
	# the window's own label — badge, id, padded remainder — must add up to the
	# same width in both, or every slot to the right on one row shifts.
	slot_dw() {
		measure_display_width "$(tmux show -wv -t "S:$1" @window_crew_disp)$(tmux show -wv -t "S:$1" @window_label_id_disp)$(tmux show -wv -t "S:$1" @window_label_disp)"
	}
	slot_dw 0
	local first=$REPLY_DW
	slot_dw "$per"
	local below=$REPLY_DW
	[ "$first" -eq "$below" ]
}

# Host badge on a placed mirror: a mirror window placed into a local session
# carries @bridge_placed, and reflow stamps "<@icon_remote> <host> " into
# @window_host_disp for it alone, charging that width wherever the crew badge is.
stamp_placed() {
	local w=$1 host=$2
	tmux set -wq -t "S:$w" @bridge_win 1
	tmux set -wq -t "S:$w" @bridge_placed 1
	tmux set -wq -t "S:$w" @bridge_host "$host"
	tmux set -wq -t "S:$w" @bridge_label_id x
	tmux set-window-option -t "S:$w" automatic-rename off
}

@test "a placed window gets the host badge, a local one none" {
	tmux set -g @icon_remote "R"
	tmux new-window -d
	stamp_placed 1 lab

	bash "$REFLOW" S 200 --force >/dev/null 2>&1

	[ "$(tmux show -wv -t S:1 @window_host_disp)" = "R lab " ]
	[ -z "$(tmux show -wv -t S:0 @window_host_disp)" ]
}

@test "the host badge is charged to the placed window's row" {
	tmux set -g @icon_remote "R"
	tmux new-window -d
	stamp_mirror 0 aaaa "" ""
	stamp_mirror 1 x "" ""

	# Control: the two ids are exactly 50 cells of slots plus separator, which is
	# all a 55-wide client leaves after the 5-cell tree prefix.
	bash "$REFLOW" S 55 --force >/dev/null 2>&1
	[ "$(tmux show -v @reflow_lines)" -eq 2 ]
	[ "$(tmux show -v @window_per)" -eq 2 ]

	# The 6-cell badge ("R lab ") no longer fits the same row.
	stamp_placed 1 lab
	bash "$REFLOW" S 55 --force >/dev/null 2>&1
	[ "$(tmux show -v @window_per)" -lt 2 ]
}

@test "a placed mirror's @bridge_repo short name is charged to its row" {
	tmux set -g @icon_remote "R"
	tmux new-window -d
	stamp_mirror 0 aaaa "" ""
	stamp_placed 1 lab

	# Control: "R lab " plus the two ids fills the 61-wide row exactly.
	bash "$REFLOW" S 61 --force >/dev/null 2>&1
	[ "$(tmux show -v @reflow_lines)" -eq 2 ]
	[ "$(tmux show -v @window_per)" -eq 2 ]

	# "nix-config " (the short name of owner/name) no longer fits it.
	tmux set -wq -t S:1 @bridge_repo noamsto/nix-config
	bash "$REFLOW" S 61 --force >/dev/null 2>&1
	[ "$(tmux show -v @window_per)" -lt 2 ]
}

@test "a placed mirror draws its @bridge_repo short name in the grid, unless it is the session's repo" {
	local i own
	tmux set -g @icon_remote "R"
	for i in 1 2 3 4 5; do tmux new-window -d; done
	for i in 0 1 2 3 4 5; do
		tmux set -wq -t "S:$i" @branch "feat/a-long-branch-name-number-$i-with-plenty-of-room-to-clip-here"
	done
	own="$(tmux display-message -t S:0 -p '#{b:session_path}')"
	stamp_placed 1 lab
	tmux set -wq -t S:1 @bridge_repo noamsto/nix-config
	stamp_placed 2 lab
	tmux set -wq -t S:2 @bridge_repo "noamsto/$own"
	stamp_placed 3 lab
	# A placed window never takes @crew_repo, and without @bridge_repo has no tag.
	tmux set -wq -t S:3 @crew_repo foreignrepo

	bash "$REFLOW" S 140 --force >/dev/null 2>&1

	[ "$(tmux show-options -t S -qv status)" -ge 3 ]
	[ "$(tmux show -wv -t S:1 @window_repo_disp)" = "nix-config " ]
	[ -z "$(tmux show -wv -t S:2 @window_repo_disp)" ]
	[ -z "$(tmux show -wv -t S:3 @window_repo_disp)" ]
}

@test "a dedicated mirror window gets no host badge" {
	tmux set -g @icon_remote "R"
	tmux set -wq -t S:0 @bridge_win 1
	tmux set -wq -t S:0 @bridge_host lab
	tmux set -wq -t S:0 @bridge_label_id x

	bash "$REFLOW" S 200 --force >/dev/null 2>&1

	[ -z "$(tmux show -wv -t S:0 @window_host_disp)" ]
}

@test "a '|' in a non-placed window's @bridge_host does not shift the row" {
	tmux set -g @icon_remote "R"
	stamp_mirror 0 "G #4" " title" ""
	tmux set -wq -t S:0 @bridge_host 'a|b|c'

	bash "$REFLOW" S 200 --force >/dev/null 2>&1

	[ "$(tmux show -wv -t S:0 @window_label_id)" = "G #4" ]
	[ "$(tmux show -wv -t S:0 @window_label_rest_long)" = " title" ]
	[ -z "$(tmux show -wv -t S:0 @window_host_disp)" ]
}

@test "an unset @issue_branch does not suppress the stamp" {
	tmux new-window -d
	tmux set -wq -t S:1 @branch feat/123-a-thing
	tmux set -wq -t S:1 @issue_id "#123"
	tmux set -wq -t S:1 @issue_title "A thing"
	tmux set -wq -t S:1 @pr_number 5
	tmux set -wq -t S:1 @pr_state open
	tmux set -wq -t S:1 @pr_check_state pending

	bash "$REFLOW" S 200 --force >/dev/null 2>&1

	# No recorded branch is not evidence of a move, so the stamp — and the PR
	# segment that rode it — still renders.
	[ "$(tmux show -wv -t S:1 @window_label_id)" = "G #123" ]
	[ "$(tmux show -wv -t S:1 @window_pr_num)" = "R5" ]
}

@test "a stamp naming a different branch is still suppressed" {
	tmux new-window -d
	tmux set -wq -t S:1 @branch feat/123-a-thing
	tmux set -wq -t S:1 @issue_id "#123"
	tmux set -wq -t S:1 @issue_title "A thing"
	tmux set -wq -t S:1 @pr_number 5
	tmux set -wq -t S:1 @pr_state open
	tmux set -wq -t S:1 @pr_check_state pending
	tmux set -wq -t S:1 @issue_branch feat/999-left-behind

	bash "$REFLOW" S 200 --force >/dev/null 2>&1

	# The stamp belonged to the branch the pane left: the label falls back to the
	# window's own branch (bare number, no '#') and the PR goes with it.
	[ "$(tmux show -wv -t S:1 @window_label_id)" = "G 123" ]
	[ -z "$(tmux show -wv -t S:1 @window_pr_num)" ]
}

@test "an empty @branch does not drop the issue stamp (worktree-named pane path)" {
	# update-icons leaves @branch empty when git fails for the pane path; the
	# label must keep the id instead of falling back to the worktree directory's
	# basename.
	mkdir -p "$TDIR/wt/feat-99-x"
	tmux new-window -d -c "$TDIR/wt/feat-99-x"
	tmux set -wq -t S:1 @issue_id "#99"
	tmux set -wq -t S:1 @issue_title "Ninety nine"
	tmux set -wq -t S:1 @issue_branch feat/99-x
	[ -z "$(tmux show -wv -t S:1 @branch)" ]

	bash "$REFLOW" S 200 --force >/dev/null 2>&1

	[ "$(tmux show -wv -t S:1 @window_label_id)" = "G #99" ]
	[ "$(tmux show -wv -t S:1 @window_label_rest_long)" = " Ninety nine" ]
}

@test "a pane that moves out of its repo (@branch goes empty) keeps its issue stamp" {
	mkdir -p "$TDIR/plain"
	tmux new-window -d -c "$TDIR/plain"
	tmux set -wq -t S:1 @issue_id "#99"
	tmux set -wq -t S:1 @issue_title "Ninety nine"
	tmux set -wq -t S:1 @issue_branch feat/99-x
	tmux set -wq -t S:1 @branch feat/99-x

	bash "$REFLOW" S 200 --force >/dev/null 2>&1
	[ "$(tmux show -wv -t S:1 @window_label_id)" = "G #99" ]

	# The pane leaves the repo: update-icons writes an empty @branch.
	tmux set -wq -t S:1 @branch ""
	bash "$REFLOW" S 200 --force >/dev/null 2>&1

	[ "$(tmux show -wv -t S:1 @window_label_id)" = "G #99" ]
}

@test "a PR badge appearing clips the widest label instead of adding a row" {
	# #686: the single-line fit charges every window its own PR segment, so a
	# badge arriving on one window used to tip a full row into the multi-line
	# grid — a whole status line, and every label capped at its column on top.
	tmux set -wq -t S:0 @branch "feat/a-long-branch-name-with-room-to-clip"
	tmux new-window -d
	tmux set -wq -t S:1 @branch "feat/another-branch"
	tmux new-window -d
	tmux set -wq -t S:2 @branch "feat/third-branch"

	row_is_whole() {
		[ "$(tmux show-options -t S -qv status)" = 2 ] || return 1
		local w
		for w in 0 1 2; do
			case "$(tmux show -wv -t "S:$w" @window_label_disp)" in
			*…) return 1 ;;
			esac
		done
	}

	# Narrowest width that renders one row with every label whole — i.e. the row
	# is exactly full, which is where a badge's 6 cells decide the layout.
	local lo=40 hi=200 mid full=0
	while ((lo <= hi)); do
		mid=$(((lo + hi) / 2))
		bash "$REFLOW" S "$mid" --force >/dev/null 2>&1
		if row_is_whole; then
			full=$mid
			hi=$((mid - 1))
		else
			lo=$((mid + 1))
		fi
	done
	[ "$full" -gt 0 ]

	tmux set -wq -t S:0 @pr_number 12
	tmux set -wq -t S:0 @pr_state open
	tmux set -wq -t S:0 @pr_check_state success
	tmux set -wq -t S:0 @pr_glyph S
	bash "$REFLOW" S "$full" --force >/dev/null 2>&1

	[ "$(tmux show -wv -t S:0 @window_pr_plain)" = " S #12" ]
	[ "$(tmux show-options -t S -qv status)" = 2 ]
	# The widest label pays for it, and only its display copy — the pickers and
	# the bridge read @window_label_rest_long for the full identity.
	[[ "$(tmux show -wv -t S:0 @window_label_disp)" == *… ]]
	[[ "$(tmux show -wv -t S:0 @window_label_rest_long)" != *… ]]
}

@test "a PR badge pads only the grid column it sits in" {
	# #688: pr_colw used to be the widest badge in the session, charged to every
	# column through OVERHEAD and padded onto every window. One badge in column
	# 0 must cost column 1 nothing.
	tmux set -wq -t S:0 @branch "feat/alpha-branch"
	local i
	for i in 1 2 3; do
		tmux new-window -d
		tmux set -wq -t "S:$i" @branch "feat/branch-number-$i"
	done
	tmux set -wq -t S:0 @pr_number 12
	tmux set -wq -t S:0 @pr_state open
	tmux set -wq -t S:0 @pr_check_state success
	tmux set -wq -t S:0 @pr_glyph S

	bash "$REFLOW" S 100 --force >/dev/null 2>&1

	[ "$(tmux show -v -t S @window_per)" = 2 ]
	[ "$(tmux show -wv -t S:0 @window_pr_plain)" = " S #12" ]
	# S:2 shares the badge's column and pads to it; S:1 and S:3 are the column
	# that holds no PR at all.
	[ "$(tmux show -wv -t S:2 @window_pr_pad)" = "      " ]
	[ -z "$(tmux show -wv -t S:1 @window_pr_pad)" ]
	[ -z "$(tmux show -wv -t S:3 @window_pr_pad)" ]
}

@test "a multi-cell PR icon is charged to its column at the drawn width" {
	# The badge is drawn as " <glyph> " + ENRICH_ICON_PR + "<n>", not with the
	# '#' the stored badge carries: a user-set icon wider than one cell must
	# widen the column, or it pushes every slot to its right.
	sed -i 's/^ENRICH_ICON_PR=.*/ENRICH_ICON_PR="PR"/' "$TDIR/lib-enrich.sh"
	tmux set -wq -t S:0 @branch "feat/alpha-branch"
	local i
	for i in 1 2 3; do
		tmux new-window -d
		tmux set -wq -t "S:$i" @branch "feat/branch-number-$i"
	done
	tmux set -wq -t S:0 @pr_number 12
	tmux set -wq -t S:0 @pr_state open
	tmux set -wq -t S:0 @pr_check_state success
	tmux set -wq -t S:0 @pr_glyph S

	bash "$REFLOW" S 100 --force >/dev/null 2>&1

	[ "$(tmux show -wv -t S:0 @window_pr_num)" = "PR12" ]
	# " S " + "PR12" is 7 cells; S:2 shares the column and pads the whole width.
	[ "$(tmux show -wv -t S:2 @window_pr_pad)" = "       " ]
}

@test "a grid with cells to spare renders past the label cap" {
	# #688: a want is capped at MAX_REST_WIDTH so one long name cannot stretch
	# the grid, but the cap used to survive a row that had cells left over —
	# titles ellipsised at 40 beside idle columns.
	local long="feat/a-very-long-branch-name-that-runs-well-past-the-forty-cell-cap"
	tmux set -wq -t S:0 @branch "$long-0"
	local i
	for i in 1 2 3 4 5; do
		tmux new-window -d
		tmux set -wq -t "S:$i" @branch "$long-$i"
	done
	tmux set -wq -t S:2 @branch "feat/short"

	bash "$REFLOW" S 160 --force >/dev/null 2>&1

	[ "$(tmux show -v -t S @window_per)" = 2 ]
	# shellcheck source=/dev/null
	source "$TDIR/lib-icons.sh"
	measure_display_width "$(tmux show -wv -t S:0 @window_label_disp)"
	local wide=$REPLY_DW
	[ "$wide" -gt 40 ]
	# S:2 shares that column with a much shorter branch: the widened column
	# still pads down its length, so the row stays aligned.
	measure_display_width "$(tmux show -wv -t S:2 @window_label_disp)"
	[ "$REPLY_DW" -eq "$wide" ]
}

# @window_label_clipped (#885): the pane border repeats the title only when the
# status label is trimmed. The border is resolved through the real theme script
# and the real reflow; @issue_title is set directly, so these tests do not
# cover the stamp-time title cap.
#
# This check runs stock pkgs.tmux, where #{pane_floating_flag} expands empty, so
# the border's ANCHOR condition still holds for the lone pane.
#
# Width arithmetic (MAX_ICONS=5 -> slot_overhead 21; id "G #885" = 6 cells;
# the 130-char title plus its leading space = 131): S:0 = 6+131+21 = 158 cells.
# Each extra window with a 60-char branch = 81 cells, plus 3 per separator. A
# single-line row has width-5 cells available. At 400 (395 available) S:0 alone
# fits whole; S:0 plus three extras needs 158+3*81+3*3 = 410 and cannot.
TITLE130="w001-w002-w003-w004-w005-w006-w007-w008-w009-w010-w011-w012-w013-w014-w015-w016-w017-w018-w019-w020-w021-w022-w023-w024-w025-w026-"
BRANCH60="feat/aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

# The border text S:0 draws, with #[...] style directives stripped.
border_text() {
	tmux -u display-message -p -t S:0 -F "$BORDER_FMT" | sed -e 's/#\[[^]]*\]//g'
}

setup_border_title() {
	local v
	for v in thm_crust thm_teal thm_yellow thm_surface_1; do
		tmux set -g "@$v" "#000000"
	done
	bash scripts/tmux-apply-theme-colors.sh
	BORDER_FMT=$(tmux -u show -gv pane-border-format)
	[ -n "$BORDER_FMT" ]
}

@test "the border carries the title only while the status label is clipped" {
	[ "${#TITLE130}" -eq 130 ]
	[ "${#BRANCH60}" -eq 60 ]
	setup_border_title
	tmux set -wq -t S:0 @branch feat/885-x
	tmux set -wq -t S:0 @issue_branch feat/885-x
	tmux set -wq -t S:0 @issue_provider github
	tmux set -wq -t S:0 @issue_id "#885"
	tmux set -wq -t S:0 @issue_title "$TITLE130"

	# (a) the row fits whole: no stamp, no border label.
	bash "$REFLOW" S 400 --force >/dev/null 2>&1
	[ -z "$(tmux -u show -wv -t S:0 @window_label_clipped)" ]
	[ "$(border_text)" = "" ]

	# (b) same title, narrower row: clipped, and the border holds the whole
	# title, past the 50 chars the status label can keep here.
	bash "$REFLOW" S 90 --force >/dev/null 2>&1
	[ "$(tmux -u show -wv -t S:0 @window_label_clipped)" = 1 ]
	local border disp
	border=$(border_text)
	disp=$(tmux -u show -wv -t S:0 @window_label_disp)
	[[ $border == *"${TITLE130:50}"* ]]
	[ "${#border}" -gt "${#disp}" ]

	# (c) back to a fitting width: stamp removed, no border label again.
	bash "$REFLOW" S 400 --force >/dev/null 2>&1
	[ -z "$(tmux -u show -wv -t S:0 @window_label_clipped)" ]
	[ "$(border_text)" = "" ]

	# (d) window-count flip at a constant width.
	local i
	for i in 1 2 3; do
		tmux new-window -d
		tmux set -wq -t "S:$i" @branch "$BRANCH60-$i"
	done
	bash "$REFLOW" S 400 --force >/dev/null 2>&1
	[ "$(tmux -u show -wv -t S:0 @window_label_clipped)" = 1 ]
	for i in 1 2 3; do tmux kill-window -t "S:$i"; done
	bash "$REFLOW" S 400 --force >/dev/null 2>&1
	[ -z "$(tmux -u show -wv -t S:0 @window_label_clipped)" ]
}

@test "a mirror window's clipped stamp follows the width" {
	stamp_mirror 0 "G #9" " $TITLE130" ""

	bash "$REFLOW" S 60 --force >/dev/null 2>&1
	[ "$(tmux -u show -wv -t S:0 @window_label_clipped)" = 1 ]

	bash "$REFLOW" S 400 --force >/dev/null 2>&1
	[ -z "$(tmux -u show -wv -t S:0 @window_label_clipped)" ]
}

@test "the grid stamps the clipped window only when its column cuts the label" {
	tmux set -wq -t S:0 @branch feat/885-x
	tmux set -wq -t S:0 @issue_branch feat/885-x
	tmux set -wq -t S:0 @issue_provider github
	tmux set -wq -t S:0 @issue_id "#885"
	tmux set -wq -t S:0 @issue_title "$TITLE130"
	local i
	for i in 1 2 3 4 5 6; do
		tmux new-window -d
		tmux set -wq -t "S:$i" @branch "feat/s$i"
	done
	# Wider than the column the grid gives it, so the column cuts it.
	tmux set -wq -t S:3 @branch "${BRANCH60}z"

	bash "$REFLOW" S 160 --force >/dev/null 2>&1

	# Long-mode multi-row grid: a short label is never clipped here (short mode
	# always is), and the split proves the second row exists.
	[ "$(tmux show -v -t S @labels_mode)" = long ]
	[ "$(tmux show -v -t S @window_split)" != 999 ]
	# Title cut by its column, and branch cut by its column.
	[ "$(tmux -u show -wv -t S:0 @window_label_clipped)" = 1 ]
	[ "$(tmux -u show -wv -t S:3 @window_label_clipped)" = 1 ]
	# Full label fits its column.
	for i in 1 2 4 5 6; do
		[ -z "$(tmux -u show -wv -t "S:$i" @window_label_clipped)" ]
	done
}

@test "the grid stamps a window whose identity alone is clipped by its column" {
	# No title and no branch: the rest is empty, so only the clipped id differs
	# from the full label. Columns floor at the id width, so this is reachable
	# only in the short-mode grid.
	tmux set -wq -t S:0 @branch x
	tmux set -wq -t S:0 @issue_branch x
	tmux set -wq -t S:0 @issue_provider github
	tmux set -wq -t S:0 @issue_id "#1234567890123456789012345"
	local i
	for i in 1 2 3 4 5 6 7 8 9 10 11; do
		tmux new-window -d
		tmux set -wq -t "S:$i" @branch "feat/some-long-branch-name-number-$i-aaaaaaaaaaaaaaaaaaaaaaaa"
	done

	bash "$REFLOW" S 120 --force >/dev/null 2>&1
	[ "$(tmux show -v -t S @labels_mode)" = short ]
	[ "$(tmux show -v -t S @window_split)" != 999 ]
	[ "$(tmux -u show -wv -t S:0 @window_label_id_disp)" != "$(tmux -u show -wv -t S:0 @window_label_id)" ]
	[ "$(tmux -u show -wv -t S:0 @window_label_clipped)" = 1 ]

	bash "$REFLOW" S 160 --force >/dev/null 2>&1
	[ "$(tmux -u show -wv -t S:0 @window_label_id_disp)" = "$(tmux -u show -wv -t S:0 @window_label_id)" ]
	[ -z "$(tmux -u show -wv -t S:0 @window_label_clipped)" ]
}

# @crew_dispatcher_host: a worker owned by a dispatcher on another machine shows
# "<codename> ⇄<host>" in the crew badge; the width math counts the suffix.
@test "a crew window with @crew_dispatcher_host renders the host after the codename" {
	tmux set -wq -t S:0 @window_has_agent 1
	tmux set -wq -t S:0 @crew_name blush
	tmux set -wq -t S:0 @crew_color "#ff0000"
	tmux set -wq -t S:0 @crew_dispatcher_host halo

	bash "$REFLOW" S 200 --force >/dev/null 2>&1

	[ "$(tmux show -wv -t S:0 @window_crew_disp)" = "blush ⇄halo " ]
	# The width counts the suffix.
	# shellcheck source=/dev/null
	source "$TDIR/lib-icons.sh"
	measure_display_width "$(tmux show -wv -t S:0 @window_crew_disp)"
	[ "$REPLY_DW" -eq 12 ]
}

@test "a crew window without @crew_dispatcher_host renders exactly as before" {
	tmux set -wq -t S:0 @window_has_agent 1
	tmux set -wq -t S:0 @crew_name blush
	tmux set -wq -t S:0 @crew_color "#ff0000"

	bash "$REFLOW" S 200 --force >/dev/null 2>&1

	[ "$(tmux show -wv -t S:0 @window_crew_disp)" = "blush " ]
	# shellcheck source=/dev/null
	source "$TDIR/lib-icons.sh"
	measure_display_width "$(tmux show -wv -t S:0 @window_crew_disp)"
	[ "$REPLY_DW" -eq 6 ]
}

@test "setting @crew_dispatcher_host after the first render re-fires the reflow" {
	tmux set -wq -t S:0 @crew_name blush
	run_update_icons # seeds @crew_seen=blush
	: >"$REFLOW_LOG"
	run_update_icons # unchanged
	[ ! -s "$REFLOW_LOG" ]

	tmux set -wq -t S:0 @crew_dispatcher_host halo
	run_update_icons
	grep -q -- '--force' "$REFLOW_LOG"
	[ "$(tmux show -wv -t S:0 @crew_seen)" = "blush halo" ]
}

@test "the grid sizes for the narrowest attached client, ignoring control clients" {
	# Two real clients attach through a second private server (-L og1038) whose
	# panes run `tmux attach`; a control client at the default 80 columns must
	# never set the layout.
	tmux -f /dev/null -L og1038 new-session -d -s wide -x 200 -y 40 "env -u TMUX tmux attach -t S"
	tmux -L og1038 new-session -d -s narrow -x 120 -y 40 "env -u TMUX tmux attach -t S"
	mkfifo "$TDIR/ctl-in"
	tmux -C attach -t S <"$TDIR/ctl-in" >/dev/null 2>&1 &
	exec 9>"$TDIR/ctl-in"

	local i
	for i in $(seq 100); do
		[ "$(tmux list-clients -t S | wc -l)" -eq 3 ] && break
		sleep 0.1
	done
	[ "$(tmux list-clients -t S | wc -l)" -eq 3 ]

	bash "$REFLOW" S 200 --force
	[[ "$(tmux show -v -t S @reflow_key)" == 1:120:* ]]
	# A hook fired by the control client passes its 80: it must not win.
	bash "$REFLOW" S 80 --force
	[[ "$(tmux show -v -t S @reflow_key)" == 1:120:* ]]

	tmux -L og1038 kill-session -t narrow
	for i in $(seq 100); do
		[ "$(tmux list-clients -t S | wc -l)" -eq 2 ] && break
		sleep 0.1
	done
	[ "$(tmux list-clients -t S | wc -l)" -eq 2 ]

	bash "$REFLOW" S 80 --force
	[[ "$(tmux show -v -t S @reflow_key)" == 1:200:* ]]
	exec 9>&-
}

@test "a window killed between the list read and the write does not drop other windows' option writes (#1118)" {
	tmux new-window -d
	tmux new-window -d
	tmux new-window -d # 4 windows; the second one dies mid-pass
	local victim real
	victim=$(tmux list-windows -t S -F '#{window_id}' | sed -n 2p)
	real=$(command -v tmux)
	mkdir -p "$TDIR/shim"
	# The first per-window `set -w` kills the victim, once, then runs for real:
	# the list read is already done, so the batch still names the dead window.
	cat >"$TDIR/shim/tmux" <<-EOF
		#!/bin/sh
		if [ "\$1" = set ] && [ "\$2" = -w ] && [ ! -e "$TDIR/killed" ]; then
			: >"$TDIR/killed"
			"$real" kill-window -t "$victim"
		fi
		exec "$real" "\$@"
	EOF
	chmod +x "$TDIR/shim/tmux"

	PATH="$TDIR/shim:$PATH" bash "$REFLOW" S 200 --force >/dev/null 2>&1
	[ -e "$TDIR/killed" ]
	[ "$(tmux list-windows -t S | wc -l)" -eq 3 ]
	local id n=0
	for id in $(tmux list-windows -t S -F '#{window_id}'); do
		[ -n "$(tmux show -wv -t "$id" @window_label_id_disp 2>/dev/null)$(tmux show -wv -t "$id" @window_label_short 2>/dev/null)" ]
		n=$((n + 1))
	done
	[ "$n" -eq 3 ]
}

# Window naming (#1157): tabs render reflow's @window_label_*, so a `cd` between
# plain dirs and a typed rename must each request a reflow, and a manual name
# must reach the label.
cd_pane() {
	tmux respawn-pane -k -t S:0 -c "$1"
}

@test "a plain window's cd requests a reflow and memoizes the new cwd (#1157)" {
	local dir1="$TDIR/dir-one" dir2="$TDIR/dir-two"
	mkdir -p "$dir1" "$dir2"
	cd_pane "$dir1"
	run_update_icons # stamps the memo; its reflow has logged (or the wait expired) before the next line
	run_update_icons # settled

	cd_pane "$dir2"
	run_update_icons
	grep -q -- '^S' "$REFLOW_LOG"
	[ "$(tmux show -wv -t S:0 @window_label_seen)" = "p:$(tmux display -t S:0 -p '#{pane_current_path}')" ]

	run_update_icons # no change: run_update_icons waits up to 2s for a log line
	[ ! -s "$REFLOW_LOG" ]
}

@test "a cd in the active pane of a split window requests a reflow (#1157)" {
	local dir1="$TDIR/dir-one" dir2="$TDIR/dir-two"
	mkdir -p "$dir1" "$dir2"
	cd_pane "$dir1"
	local pane2
	pane2=$(tmux split-window -P -F '#{pane_id}' -t S:0 -c "$dir1") # the new pane is active
	[ "$(tmux display -t "$pane2" -p '#{pane_active}')" = 1 ]
	run_update_icons
	run_update_icons # settled

	# Reflow labels from the active pane; the first pane's cwd is unchanged.
	tmux respawn-pane -k -t "$pane2" -c "$dir2"
	run_update_icons
	grep -q -- '^S' "$REFLOW_LOG"
	[ "$(tmux show -wv -t S:0 @window_label_seen)" = "p:$dir2" ]
}

@test "a manual rename requests a reflow and memoizes the typed name (#1157)" {
	tmux set -wq -t S:0 @window_manual_name 1
	tmux rename-window -t S:0 typed # also turns automatic-rename off
	run_update_icons
	[ "$(tmux show -wv -t S:0 @window_label_seen)" = "n:typed" ]

	tmux rename-window -t S:0 typed2
	run_update_icons
	grep -q -- '^S' "$REFLOW_LOG"
	[ "$(tmux show -wv -t S:0 @window_label_seen)" = "n:typed2" ]
}

@test "a non-manual window's rename does not key the label memo on the name (#1157)" {
	local dir1="$TDIR/dir-one"
	mkdir -p "$dir1"
	cd_pane "$dir1"
	run_update_icons

	tmux rename-window -t S:0 typed
	run_update_icons # no cd, no manual name: nothing to reflow
	[ ! -s "$REFLOW_LOG" ]
	[[ $(tmux show -wv -t S:0 @window_label_seen) != n:* ]]
}

# Stamp a manual-named window in $TDIR/d, run the real reflow, leave the label
# options for the caller to assert.
reflow_manual_window() {
	local name=$1 autorename=${2:-off}
	mkdir -p "$TDIR/d"
	cd_pane "$TDIR/d"
	tmux set -wq -t S:0 @window_manual_name 1
	tmux rename-window -t S:0 "$name"
	# Before automatic-rename goes on: once it does, tmux may re-derive the name.
	[ "$(tmux display -t S:0 -p '#{window_name}')" = "$name" ]
	tmux set-window-option -t S:0 automatic-rename "$autorename"
	bash "$REFLOW" S 200 --force >/dev/null 2>&1
}

@test "a manual-named window's label is the typed name, with no id column (#1157)" {
	reflow_manual_window typed
	[ "$(tmux show -wv -t S:0 @window_label_short)" = "typed" ]
	[ "$(tmux show -wv -t S:0 @window_label_rest_long)" = "typed" ]
	[ -z "$(tmux show -wv -t S:0 @window_label_id)" ]
}

@test "a manual name stores '#' unchanged and a '|' as a space (#1157)" {
	reflow_manual_window 'a#b'
	[ "$(tmux show -wv -t S:0 @window_label_rest_long)" = 'a#b' ]
	reflow_manual_window 'api | web'
	[ "$(tmux show -wv -t S:0 @window_label_rest_long)" = 'api   web' ]
}

@test "a manual-flagged window with automatic-rename on keeps the derived label (#1157)" {
	reflow_manual_window typed on
	[ "$(tmux show -wv -t S:0 @window_label_short)" = "d" ]
	[ "$(tmux show -wv -t S:0 @window_label_rest_long)" = "d" ]
}

# ---------------------------------------------------------------------------
# debounce stamp (#1266)
#
# A debounced reflow's stamp is keyed per user and tmux server, and a stamp it
# cannot write (or a symlinked one) fails OPEN. A foreign stamp at the old fixed
# /tmp/og-reflow-debounce.<session> used to bail every debounced reflow before
# its `touch -- "$NUDGE"` (the bridge's resize nudge, #433).
#
# Each case drives the real script through `tmux run-shell` (synchronous, so
# TMUX is set exactly as the client-resized hook sets it) against the private
# server, with @bridge_nudge pointing at a fresh file. The reflow touches the
# nudge only after the debounce read-back, so a touched file means the debounce
# did not bail.
#
# A stamp is made unwritable with mode 444. Root can write a 444 file anyway,
# so assert `! -w` and skip with a reason when the check cannot hold.
LEGACY_STAMP=""

# The stamp path the script computes for the current server and session.
reflow_stamp_path() {
	local sess=$1 sock
	sock=$(tmux display-message -p '#{socket_path}')
	printf '%s/og-reflow-debounce.%s.%s.%s' "${TMPDIR:-/tmp}" "$UID" "${sock//\//_}" "${sess//\//_}"
}

@test "debounce stamp: a stale legacy /tmp stamp does not silence the reflow (#1266)" {
	local sess="dbc-a$$"
	tmux new-session -d -s "$sess"
	local nudge="$TDIR/nudge-a"
	# The path the old script used. It is shared with every other build user on
	# the host, so create it exclusively and never follow (or clobber) a symlink.
	local legacy="/tmp/og-reflow-debounce.$sess"
	if ! (
		set -o noclobber
		printf 'stale' >"$legacy"
	) 2>/dev/null; then
		skip "cannot create $legacy exclusively"
	fi
	LEGACY_STAMP="$legacy" # ours now; teardown may remove it
	chmod 444 "$legacy"
	[[ -w $legacy ]] && skip "legacy stamp $legacy is writable (running as root?)"

	rm -f "$nudge"
	tmux set -q -t "$sess" @bridge_nudge "$nudge"
	tmux run-shell "$REFLOW --debounce $sess 200" >/dev/null 2>&1
	[ -e "$nudge" ]
}

@test "debounce stamp: an unwritable new stamp fails open and still nudges (#1266)" {
	local sess="dbc-b$$"
	tmux new-session -d -s "$sess"
	local nudge="$TDIR/nudge-b"
	local stamp
	stamp="$(reflow_stamp_path "$sess")"
	rm -f "$stamp"
	if ! (
		set -o noclobber
		printf 'stale' >"$stamp"
	) 2>/dev/null; then
		skip "cannot create $stamp exclusively"
	fi
	chmod 444 "$stamp"
	[[ -w $stamp ]] && skip "new stamp $stamp is writable (running as root?)"

	rm -f "$nudge"
	tmux set -q -t "$sess" @bridge_nudge "$nudge"
	tmux run-shell "$REFLOW --debounce $sess 200" >/dev/null 2>&1
	[ -e "$nudge" ]
}

@test "debounce stamp: a writable stamp still debounces a burst (#1266)" {
	local sess="dbc-c$$"
	tmux new-session -d -s "$sess"
	local nudge="$TDIR/nudge-c"
	local stamp
	stamp="$(reflow_stamp_path "$sess")"
	rm -f "$stamp" "$nudge"
	tmux set -q -t "$sess" @bridge_nudge "$nudge"

	# A fake `sleep` the reflow's `sleep 0.12` resolves to: it clobbers the stamp
	# with a foreign token while the reflow sleeps, so its read-back sees the
	# foreign token and it exits before touching the nudge. The real sleep's
	# absolute path is baked in so the exec cannot recurse.
	local real_sleep
	real_sleep="$(command -v sleep)"
	mkdir -p "$TDIR/fakebin"
	cat >"$TDIR/fakebin/sleep" <<-EOF
		#!/bin/sh
		printf 'not-its-token' >"\$OG_TEST_CLOBBER_STAMP"
		exec "$real_sleep" "\$@"
	EOF
	chmod +x "$TDIR/fakebin/sleep"
	# A run-shell job takes its environment from the server's global environment.
	local orig_path="$PATH"
	tmux set-environment -g PATH "$TDIR/fakebin:$orig_path"
	tmux set-environment -g OG_TEST_CLOBBER_STAMP "$stamp"
	tmux run-shell "$REFLOW --debounce $sess 200" >/dev/null 2>&1
	[ ! -e "$nudge" ]

	# Restore the real PATH (unsetting it would leave the reflow unable to
	# resolve tmux) and drop the clobber target: a lone run now survives and
	# nudges.
	tmux set-environment -g PATH "$orig_path"
	tmux set-environment -gu OG_TEST_CLOBBER_STAMP
	tmux run-shell "$REFLOW --debounce $sess 200" >/dev/null 2>&1
	[ -e "$nudge" ]
}

@test "debounce stamp: a symlinked stamp is not followed (#1266)" {
	local sess="dbc-d$$"
	tmux new-session -d -s "$sess"
	local nudge="$TDIR/nudge-d"
	local stamp
	stamp="$(reflow_stamp_path "$sess")"
	local victim="$TDIR/victim"
	printf 'known-content' >"$victim"
	rm -f "$stamp"
	ln -s "$victim" "$stamp"

	rm -f "$nudge"
	tmux set -q -t "$sess" @bridge_nudge "$nudge"
	tmux run-shell "$REFLOW --debounce $sess 200" >/dev/null 2>&1
	local got
	got=$(<"$victim")
	[ "$got" = "known-content" ]
	[ -e "$nudge" ]
}
