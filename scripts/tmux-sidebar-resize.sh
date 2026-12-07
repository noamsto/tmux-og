#!/usr/bin/env bash
# tmux-sidebar-resize: resize the side-status window list from the keyboard.
#
#   tmux-sidebar-resize.sh <pane-id> <L|R> <step> <client-width> <session-id>
#   tmux-sidebar-resize.sh promote <session-id>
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
# `promote` is the mouse path's drag-end: tmux's own edge drag writes the width
# to the dragged session only, so the value that session now reads becomes the
# global one, with the same override clearing as a key press.
set -uo pipefail

# Write the shared value globally, then clear the session-scoped override on every
# session so no stale per-session value shadows it. One tmux invocation, so the
# press does not fork per session. `set-option -u` on an unset option is a clean
# no-op.
set_global_width() {
	local sid
	local -a args=(set-option -g side-status-width "$1")
	while IFS= read -r sid; do
		args+=(\; set-option -u -t "$sid" side-status-width)
	done < <(tmux list-sessions -F '#{session_id}' 2>/dev/null)
	tmux "${args[@]}"
}

if [[ ${1:-} == promote ]]; then
	sess=${2:-}
	[[ $sess == \$* ]] || exit 0
	width=$(tmux display-message -p -t "$sess" '#{side-status-width}' 2>/dev/null)
	[[ $width =~ ^[0-9]+$ ]] || exit 0
	((width < 10)) && width=10
	((width > 200)) && width=200
	set_global_width "$width"
	exit 0
fi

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

set_global_width "$new"
