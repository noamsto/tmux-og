#!/usr/bin/env bash
# Worktree picker — the bubbletea TUI over the current project's worktrees on
# every host, in a tmux popup. Popup pinning, height and the 129 guard are the
# window picker's (tmux-window-picker.sh carries the rationale).
set -euo pipefail

CLIENT=""
CURRENT=""
while [[ $# -gt 0 ]]; do
	case "$1" in
	--client)
		CLIENT=${2:-}
		shift 2 || shift
		;;
	--current)
		CURRENT=${2:-}
		shift 2 || shift
		;;
	*)
		break
		;;
	esac
done

ARGS="--tui --worktrees"
TITLE=" Worktrees "

HOST_ARGS=()
[[ -n $CLIENT ]] && HOST_ARGS=(-t "$CLIENT")
OPTS=$(tmux display -p "${HOST_ARGS[@]}" '#{@thm_overlay_1}|#{@picker_layout}|#{window_id}|#{session_id}' 2>/dev/null || true)
BORDER_FG=${OPTS%%|*}
[[ -n $BORDER_FG ]] || BORDER_FG="#7f849c"
REST=${OPTS#*|}
HEIGHT=85%
[[ ${REST%%|*} == list ]] && HEIGHT=60%
IDS=${REST#*|}
[[ $IDS == "$REST" ]] && IDS=""
HOST_WINDOW=""
[[ -n $CLIENT ]] && HOST_WINDOW=${IDS%%|*}
SESSION_ID=${IDS#*|}
[[ $SESSION_ID == "$IDS" ]] && SESSION_ID=""
# `og pick worktrees` passes no --current: the session the launcher runs in is
# the current project's.
[[ -z $CURRENT && $SESSION_ID =~ ^\$[0-9]+$ ]] && CURRENT=$SESSION_ID
POPUP_CLIENT=()
[[ -n $CLIENT ]] && POPUP_CLIENT=(-c "$CLIENT" -t "$CLIENT:")
# $CURRENT is a session id ($N), so the picker's `show-options -t` cannot read
# a numeric session name as a pane index. The registry and og-remote-open are
# pinned by store path: the tmux server's PATH is frozen until a restart, so a
# bare og-remote-open could be a stale launcher without --window/--expect-root.
POPUP_ENV=()
[[ -n $CURRENT ]] && POPUP_ENV+=(-e "OG_PICKER_CURRENT_SESSION=$CURRENT")
[[ -n $CLIENT ]] && POPUP_ENV+=(-e "OG_PICKER_CLIENT=$CLIENT")
registry="@projects_config@"
[[ $registry != @* ]] && POPUP_ENV+=(-e "TMUX_OG_PROJECTS=$registry")
remote_open="@remote_open@"
[[ $remote_open != @* ]] && POPUP_ENV+=(-e "OG_PICKER_REMOTE_OPEN=$remote_open")
set +e
tmux display-popup "${POPUP_CLIENT[@]}" "${POPUP_ENV[@]}" -E -w 90% -h "$HEIGHT" -b rounded -T "$TITLE" \
	-S "fg=$BORDER_FG" "@picker_generate@ $ARGS"
rc=$?
set -e

# 129 means the host window was destroyed from under the popup (#887).
if [[ -n $HOST_WINDOW ]] && ((rc != 0)) &&
	! tmux list-windows -a -F '#{window_id}' 2>/dev/null | grep -Fqx "$HOST_WINDOW"; then
	exit 0
fi
exit "$rc"
