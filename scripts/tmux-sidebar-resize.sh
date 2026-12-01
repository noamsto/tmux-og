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
# since a sidebar as wide as the client is not drawn at all. It is written to the
# session (by id: a numeric name also resolves as a pane index), which outranks the
# global default, so neither a reflow nor a config reload resets it.
set -uo pipefail

pane=${1:-}
dir=${2:-}
step=${3:-5}
client_w=${4:-}
sess=${5:-}

[[ $pane == %* && $sess == \$* ]] || exit 0
[[ $dir == L || $dir == R ]] || exit 0
[[ $step =~ ^[0-9]+$ && $client_w =~ ^[0-9]+$ ]] || exit 0

read -r side width <<<"$(tmux display-message -p -t "$pane" '#{side-status} #{side-status-width}' 2>/dev/null)"
[[ $width =~ ^[0-9]+$ ]] || exit 0

case "$side:$dir" in
left:L | right:R) new=$((width - step)) ;;
left:R | right:L) new=$((width + step)) ;;
*) exit 0 ;;
esac

((new < 10)) && new=10
((new > 200)) && new=200
((new > client_w - 1)) && new=$((client_w - 1))
((new == width)) && exit 0

tmux set-option -t "$sess" side-status-width "$new"
