#!/usr/bin/env bash
# Keep a session's dispatcher window first (#1470). Usage: tmux-pin-dispatcher
# <session_id>. Fired by the four gated [50] window hooks and by
# tmux-update-icons after it stamps @window_dispatcher_role. Idempotent: the
# move it makes re-fires those hooks, which find the dispatcher first and exit.
# It also stamps the session option @og_disp_session while the session has a
# dispatcher window (read by tmux-group-windows) and unsets it otherwise.
# @og_pin_dispatcher off is the global opt-out.
set -uo pipefail

sid="${1:-}"
[[ -n $sid ]] || exit 0

# '|' delimited (CLAUDE.md): window_id is the canary, role the closed token.
# Sets first (the first window), disp (the dispatcher to pin, else empty) and
# keep: -d so the client stays on its window, except when the dispatcher is the
# current one (a -d move would switch the client away from it).
scan() {
	local wid bridge role active
	first="" disp="" keep=-d
	while IFS='|' read -r wid active bridge role; do
		[[ $wid =~ ^@[0-9]+$ ]] || continue
		[[ -n $first ]] || first="$wid"
		[[ -z $bridge && -n $role && -z $disp ]] && {
			disp="$wid"
			[[ $active == 1 ]] && keep=
		}
	done < <(tmux list-windows -t "$sid" -F '#{window_id}|#{window_active}|#{@bridge_win}|#{@window_dispatcher_role}' 2>/dev/null)
	[[ -n $disp && $disp != "$first" ]]
}

# Per-session, per-server lock around the move only. A loser exits because the
# holder re-lists after releasing, so it sees the loser's event. A lock left by
# a killed holder is reaped once it is over a minute old.
lock="${TMPDIR:-/tmp}/og-pin-dispatcher-${UID}-$(tmux display-message -p '#{pid}' 2>/dev/null)-${sid#\$}.lock"
[[ -z $(find "$lock" -maxdepth 0 -mmin +1 2>/dev/null) ]] || rmdir "$lock" 2>/dev/null

first="" disp=""
scan && need=1 || need=0
# Stamped even under the opt-out: it describes the session, not the pin.
if [[ -n $disp ]]; then
	tmux set-option -q -t "$sid" @og_disp_session 1 2>/dev/null
else
	tmux set-option -qu -t "$sid" @og_disp_session 2>/dev/null
fi
[[ $(tmux show-options -gqv @og_pin_dispatcher 2>/dev/null) == off ]] && exit 0
((need)) || exit 0
for _ in 1 2 3; do
	scan || exit 0
	mkdir "$lock" 2>/dev/null || exit 0
	if scan; then
		tmux move-window $keep -b -s "$disp" -t "$first" 2>/dev/null
		tmux move-window -r -t "$sid" 2>/dev/null
	fi
	rmdir "$lock" 2>/dev/null
done
exit 0
