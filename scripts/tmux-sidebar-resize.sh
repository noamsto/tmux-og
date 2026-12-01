#!/usr/bin/env bash
# tmux-sidebar-resize: resize the side-status window list from the keyboard.
#
#   tmux-sidebar-resize.sh <pane-id> <L|R> <step> <client-width> <session-id>
#
# The M-Left/M-Right bind (prefix table) hands a tiled pane here only when the
# sidebar is drawn and the pane touches its edge, so the key moves the sidebar's
# edge instead of a pane border that has nowhere to go. L/R is the pressed key:
# with a left sidebar L narrows and R widens, a right sidebar is mirrored.
#
# The width is clamped to 10..200 (the config's range) and below the client width,
# since a sidebar as wide as the client is not drawn at all. It is written
# globally so every session, local and mirrored, shares one value, and every
# session-scoped override is cleared so no stale per-session value shadows it.
set -uo pipefail

pane=${1:-}
dir=${2:-}
step=${3:-5}
client_w=${4:-}
sess=${5:-}

[[ $pane == %* && $sess == \$* ]] || exit 0
[[ $dir == L || $dir == R ]] || exit 0
[[ $step =~ ^[0-9]+$ && $client_w =~ ^[0-9]+$ ]] || exit 0

read -r side width <<<"$(tmux display-message -p -t "$sess" '#{side-status} #{side-status-width}' 2>/dev/null)"
[[ $width =~ ^[0-9]+$ ]] || exit 0

case "$side:$dir" in
left:L | right:R) new=$((width - step)) ;;
left:R | right:L) new=$((width + step)) ;;
*) exit 0 ;;
esac

((new < 10)) && new=10
((new > 200)) && new=200
((new > client_w - 1)) && new=$((client_w - 1))

# Write the shared value globally, then drop the session-scoped override on every
# session. A stale override (e.g. written by an older build) would outrank the
# global, so the press always heals it, not only when the width changes. One
# write invocation (no per-session tmux fork), so press latency does not grow
# with the session count on this synchronous run-shell path. `set-option -u` on
# an unset option is a clean no-op.
args=(set-option -g side-status-width "$new")
while IFS= read -r sid; do
	args+=(\; set-option -u -t "$sid" side-status-width)
done < <(tmux list-sessions -F '#{session_id}' 2>/dev/null)
tmux "${args[@]}"
