#!/usr/bin/env bash
# Keep a dispatcher session's windows grouped by repo (#1486). Usage:
# tmux-group-windows <session_id>. Run by tmux-update-icons' 5s sweep for every
# session, because @crew_repo is stamped after new-window, so no window hook
# sees it in time. Order: the dispatcher first, then repo groups in first-seen
# order (a group sits where its first member is, members keep their relative
# order); a repo-less window is its own group. The dispatcher is found by its
# stamped window, and a session whose @og_disp_session is unset gets it set here.
# No-op without a dispatcher window, under @og_pin_dispatcher off, or while the
# dispatcher is not first (tmux-pin-dispatcher moves it first). Idempotent: a
# settled session costs the opt-out check and one list-windows, no swap.
set -uo pipefail

sid="${1:-}"
[[ -n $sid ]] || exit 0
[[ $(tmux show-options -gqv @og_pin_dispatcher 2>/dev/null) == off ]] && exit 0

# '|' delimited (CLAUDE.md): window_id is the canary; the repo fields come last
# so a stray '|' in one lands in the final variable. Sets cur (window ids in
# order) and want (the grouped order), or fails when there is nothing to do.
# Also sets disp (the dispatcher window id, if any), disp_first and stamp (its
# session's @og_disp_session).
scan() {
	local wid bridge placed role s crepo brepo key
	local -A members=()
	local -a groups=()
	cur=() want=() disp="" disp_first=0 stamp=""
	while IFS='|' read -r wid bridge placed role s crepo brepo; do
		[[ -n $s ]] && stamp=$s
		[[ $wid =~ ^@[0-9]+$ ]] || continue
		cur+=("$wid")
		if [[ -z $disp && -z $bridge && -n $role ]]; then
			disp="$wid"
			[[ ${#cur[@]} -eq 1 ]] || return 1
			disp_first=1
			continue
		fi
		if [[ -n $bridge || -n $placed ]]; then
			key="${brepo##*/}"
		else
			key="$crepo"
		fi
		[[ -n $key ]] && key="r:$key" || key="w:$wid"
		[[ -n ${members[$key]+x} ]] || groups+=("$key")
		members[$key]+="$wid "
	done < <(tmux list-windows -t "$sid" -F '#{window_id}|#{@bridge_win}|#{@bridge_placed}|#{@window_dispatcher_role}|#{@og_disp_session}|#{@crew_repo}|#{@bridge_repo}' 2>/dev/null)
	[[ -n $disp ]] || return 1
	want=("$disp")
	for key in "${groups[@]}"; do
		# shellcheck disable=SC2206  # ids are space-free tokens
		want+=(${members[$key]})
	done
	[[ ${cur[*]} != "${want[*]}" ]]
}

cur=() want=()
if ! scan; then
	# Settled or nothing to do; a session whose pin script never ran still
	# gets its stamp (S label, shifted numbering).
	[[ $disp_first -eq 1 && -z $stamp ]] && tmux set-option -q -t "$sid" @og_disp_session 1 2>/dev/null
	exit 0
fi
[[ -n $stamp ]] || tmux set-option -q -t "$sid" @og_disp_session 1 2>/dev/null

# Per-session, per-server lock around the swaps, same shape as the pin lock.
lock="${TMPDIR:-/tmp}/og-group-windows-${UID}-$(tmux display-message -p '#{pid}' 2>/dev/null)-${sid#\$}.lock"
[[ -z $(find "$lock" -maxdepth 0 -mmin +1 2>/dev/null) ]] || rmdir "$lock" 2>/dev/null

for _ in 1 2 3; do
	scan || exit 0
	mkdir "$lock" 2>/dev/null || exit 0
	# The lock may have been won after another run already finished the job.
	if scan; then
		# Selection sort by swap: put want[i] at position i. -d keeps the
		# client's current window.
		for i in "${!want[@]}"; do
			[[ ${cur[i]} == "${want[i]}" ]] && continue
			tmux swap-window -d -s "${cur[i]}" -t "${want[i]}" 2>/dev/null || break
			for j in "${!cur[@]}"; do
				[[ ${cur[j]} == "${want[i]}" ]] && cur[j]="${cur[i]}"
			done
			cur[i]="${want[i]}"
		done
	fi
	rmdir "$lock" 2>/dev/null
done
exit 0
