#!/usr/bin/env bats
# shellcheck disable=SC2030,SC2031 # bats @test blocks run in subshells
# #1569: a window with no coding agent still gets an icon and colour from its
# folder and running process. Drives tmux-update-icons on a private server.

setup() {
	# Glyphs are compared as characters.
	export LANG=C.UTF-8 LC_ALL=C.UTF-8
	TDIR="$BATS_TEST_TMPDIR"
	export TMUX_TMPDIR="$TDIR/tmux"
	export XDG_DATA_HOME="$TDIR/data"
	export CLAUDE_STATUS_DIR="$TDIR/claude-status"
	export TMPDIR="$TDIR"
	mkdir -p "$TMUX_TMPDIR" "$TDIR/bin" "$TDIR/plain"
	# shellcheck disable=SC2174
	mkdir -p -m 700 "$CLAUDE_STATUS_DIR"
	mkdir -p "$CLAUDE_STATUS_DIR"/{panes,screen,tasks,names}
	unset TMUX
	export CLAUDE_NOW=$(($(date +%s) / 5 * 5)) AGENT_COMMANDS="claude"

	printf '#!/bin/sh\nexit 0\n' >"$TDIR/fake-reflow"
	chmod +x "$TDIR/fake-reflow"
	sed -e 's/@ICON_MAP@/["nvim"]="V" ["ssh"]="R" ["claude"]="C" ["bash"]="" ["nu"]=""/' \
		-e 's/@FALLBACK_ICON@//' scripts/lib-icons.sh >"$TDIR/lib-icons.sh"
	sed \
		-e "s|@lib_icons@|$TDIR/lib-icons.sh|g" \
		-e "s|@lib_claude@|$PWD/scripts/lib-claude.sh|g" \
		-e "s|@lib_log@|$PWD/scripts/lib-log.sh|g" \
		-e "s|@reflow@|$TDIR/fake-reflow|g" \
		-e "s|@MAX_ICONS@|2|g" \
		scripts/tmux-update-icons.sh >"$TDIR/update-icons.sh"

	# pane_current_command is the executable basename: bash copied per process.
	local name
	for name in bash nu nvim ssh mytool claude; do
		cp -L "$(command -v bash)" "$TDIR/bin/$name"
		chmod +x "$TDIR/bin/$name"
	done

	git init -q -b main "$TDIR/repo"
	git init -q -b main "$TDIR/hub"
	git -C "$TDIR/hub" remote add origin git@github.com:o/r.git

	OG_TEST_ISOLATED=1
	command -v tmux >/dev/null || skip "tmux not on PATH"
	tmux -f /dev/null new-session -d -s S -c "$TDIR/plain" -x 200 -y 50 -- "$TDIR/bin/bash" --norc
}

teardown() {
	[[ -n ${OG_TEST_ISOLATED:-} ]] || return 0
	tmux kill-server 2>/dev/null || true
}

# win DIR COMMAND — a window running COMMAND (idle in a builtin) in DIR.
win() {
	local id
	id=$(tmux new-window -d -P -F '#{window_id}' -c "$1" -- "$TDIR/bin/$2" --norc -c 'read -r x')
	local tries=50
	while ((tries-- > 0)); do
		[[ $(tmux display-message -p -t "$id" '#{pane_current_command}') == "$2" ]] && break
		sleep 0.1
	done
	printf '%s' "$id"
}

# linked_worktree NAME — a checkout of hub laid out as `git worktree add` leaves
# it: .git names the private gitdir, whose commondir points back at hub/.git.
linked_worktree() {
	local gitdir="$TDIR/hub/.git/worktrees/$1"
	mkdir -p "$gitdir" "$TDIR/$1/sub"
	echo ../.. >"$gitdir/commondir"
	echo "gitdir: $gitdir" >"$TDIR/$1/.git"
}

opt() { tmux show -wv -t "$1" "$2" 2>/dev/null || true; }

tick() { run bash "$TDIR/update-icons.sh" S; }

# icon_is WINDOW GLYPH COLOUR — display is GLYPH in COLOUR, name icon uncoloured.
icon_is() {
	local display name
	display=$(opt "$1" @window_icon_display)
	name=$(opt "$1" @window_icon_name)
	echo "display [$display] name [$name]"
	[[ $display == "#[fg=$3]$2#[fg=default]" && $name == "$2" ]]
}

# Dark-theme lib-claude colours.
DIM='#6c7086' PEACH='#fab387' LAVENDER='#b4befe' GREEN='#a6e3a1' SKY='#89dceb'

@test "shell windows show what their folder is" {
	local plain repo hub tree nush
	plain=$(tmux display-message -p -t S '#{window_id}')
	repo=$(win "$TDIR/repo" bash)
	hub=$(win "$TDIR/hub" bash)
	linked_worktree tree
	tree=$(win "$TDIR/tree/sub" bash)
	nush=$(win "$TDIR/plain" nu)
	tick
	[ "$status" -eq 0 ]
	icon_is "$plain" $'\uf07b' "$DIM"
	icon_is "$repo" $'\ue725' "$PEACH"
	icon_is "$hub" $'\uf09b' "$LAVENDER"
	icon_is "$tree" $'\uf09b' "$LAVENDER"
	icon_is "$nush" $'\uf07b' "$DIM"
}

@test "a github remote other than origin is a plain git checkout" {
	git -C "$TDIR/repo" remote add origin https://example.com/github.com/r.git
	git -C "$TDIR/repo" remote add upstream git@github.com:o/r.git
	local repo
	repo=$(win "$TDIR/repo" bash)
	tick
	icon_is "$repo" $'\ue725' "$PEACH"
}

@test "process windows are tinted by kind, unknown processes get the generic glyph" {
	local editor remote other
	editor=$(win "$TDIR/repo" nvim)
	remote=$(win "$TDIR/plain" ssh)
	other=$(win "$TDIR/plain" mytool)
	tick
	[ "$status" -eq 0 ]
	icon_is "$editor" V "$GREEN"
	icon_is "$remote" R "$SKY"
	icon_is "$other" $'\uf013' "$DIM"
}

@test "an agent window keeps the plain icons" {
	local agent
	agent=$(win "$TDIR/repo" claude)
	tick
	[ "$status" -eq 0 ]
	[ "$(opt "$agent" @window_icon_display)" = "C" ]
	[ "$(opt "$agent" @window_icon_name)" = "C" ]
}

@test "a bridge mirror window is not decorated" {
	local mirror
	mirror=$(win "$TDIR/repo" bash)
	tmux set -w -t "$mirror" @bridge_win 1
	tick
	[ -z "$(opt "$mirror" @window_icon_display)" ]
}

@test "a second tick with nothing changed leaves the options alone" {
	local repo before
	repo=$(win "$TDIR/repo" bash)
	tick
	before="$(opt "$repo" @window_icon_display)$(opt "$repo" @window_icon_padded)"
	tick
	[ "$status" -eq 0 ]
	[ "$(opt "$repo" @window_icon_display)$(opt "$repo" @window_icon_padded)" = "$before" ]
}

@test "the folder probe runs once per folder, until the folder changes" {
	local repo
	repo=$(win "$TDIR/repo" bash)
	# The first tick seeds @branch, so the folder is keyed with it from the second.
	tick
	tick
	[[ $(opt "$repo" @window_ctx) == "git main:"* ]]
	git -C "$TDIR/repo" remote add origin https://www.github.com/o/r.git
	tick
	icon_is "$repo" $'\ue725' "$PEACH"
	tmux set -w -u -t "$repo" @window_ctx
	tick
	icon_is "$repo" $'\uf09b' "$LAVENDER"
}

@test "a huge sparse git config does not stall the tick" {
	local repo
	truncate -s 1T "$TDIR/repo/.git/config"
	repo=$(win "$TDIR/repo" bash)
	run timeout 20 bash "$TDIR/update-icons.sh" S
	[ "$status" -eq 0 ]
	icon_is "$repo" $'\ue725' "$PEACH"
}
