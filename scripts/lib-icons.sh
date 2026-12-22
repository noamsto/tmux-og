#!/usr/bin/env bash
# Shared icon utilities for tmux scripts.
# Sourced (not executed) — provides constants and functions.
# Nix build time substitution provides ICON_MAP and FALLBACK_ICON.

# shellcheck disable=SC2034,SC2190  # REPLY_DW used by callers; icon map entries are Nix-generated
declare -A ICON_MAP=(
	@ICON_MAP@
)
FALLBACK_ICON="@FALLBACK_ICON@"

# _icon_cell_width CHAR
# Determines display width of a single icon character to match tmux's measurement.
# Sets _ICW to integer width (avoids clobbering REPLY used by callers).
#
# Rules (mirrors picker/main.go runeCellWidth, which delegates to go-runewidth):
# - Nerd Font PUA → 1 cell
# - Supplementary-plane emoji (U+1F000+) → 2 cells
# - BMP characters with Emoji_Presentation=Yes (Unicode TR51) → 2 cells
# - Everything else → 1 cell
#
# Without the BMP list, symbols like ⚙ (U+2699), ❄ (U+2744), ↯ (U+21AF) would be
# miscounted as 2 cells, breaking icon-column padding for windows whose process
# icons fall outside the supplementary-plane emoji range.
_icon_cell_width() {
	local -i cp
	printf -v cp '%d' "'${1:0:1}"
	if ((cp == 0)); then
		_ICW=2 # unrecognized → assume wide
	elif ((cp >= 0xE000 && cp <= 0xF8FF)) || ((cp >= 0xF0000)); then
		_ICW=1 # Nerd Font PUA
	elif ((cp >= 0x1F000)); then
		_ICW=2 # supplementary-plane emoji
	elif ((cp >= 0x231A && cp <= 0x231B)) ||
		((cp >= 0x23E9 && cp <= 0x23EC)) ||
		((cp == 0x23F0 || cp == 0x23F3)) ||
		((cp >= 0x25FD && cp <= 0x25FE)) ||
		((cp >= 0x2614 && cp <= 0x2615)) ||
		((cp >= 0x2648 && cp <= 0x2653)) ||
		((cp == 0x267F || cp == 0x2693 || cp == 0x26A1)) ||
		((cp >= 0x26AA && cp <= 0x26AB)) ||
		((cp >= 0x26BD && cp <= 0x26BE)) ||
		((cp >= 0x26C4 && cp <= 0x26C5)) ||
		((cp == 0x26CE || cp == 0x26D4 || cp == 0x26EA)) ||
		((cp >= 0x26F2 && cp <= 0x26F3)) ||
		((cp == 0x26F5 || cp == 0x26FA || cp == 0x26FD)) ||
		((cp == 0x2705)) ||
		((cp >= 0x270A && cp <= 0x270B)) ||
		((cp == 0x2728 || cp == 0x274C || cp == 0x274E)) ||
		((cp >= 0x2753 && cp <= 0x2755)) ||
		((cp == 0x2757)) ||
		((cp >= 0x2795 && cp <= 0x2797)) ||
		((cp == 0x27B0 || cp == 0x27BF)) ||
		((cp >= 0x2B1B && cp <= 0x2B1C)) ||
		((cp == 0x2B50 || cp == 0x2B55)); then
		_ICW=2 # BMP emoji-presentation defaults
	else
		_ICW=1
	fi
}

# build_proc_icons "proc1 proc2 ..." MAX_COUNT
# Builds space-separated icon string from process names, capped at MAX_COUNT.
# Sets REPLY to the icon string (trailing space per icon).
# Sets REPLY_DW to display width (per-icon width varies: nerd font=1, emoji=2, +1 space each).
build_proc_icons() {
	local procs="$1" max="$2"
	REPLY=""
	REPLY_DW=0
	local count=0
	local -A written=()
	# shellcheck disable=SC2086  # intentional word splitting
	for proc in $procs; do
		((count >= max)) && break
		# nix makeWrapper exposes the real binary as `.foo-wrapped` (what
		# pane_current_command reports on macOS); map it back for the lookup.
		[[ $proc == .*-wrapped ]] && proc="${proc#.}" && proc="${proc%-wrapped}"
		# agent-host-<version>-<os>-<arch> is the versioned agent-host binary.
		[[ $proc == agent-host-* ]] && proc="agent-host"
		local icon="${ICON_MAP[$proc]:-$FALLBACK_ICON}"
		[[ -z $icon || -n ${written[$icon]:-} ]] && continue
		written[$icon]=1
		REPLY+="$icon "
		_icon_cell_width "$icon"
		((REPLY_DW += _ICW + 1)) # icon width + 1 space
		((count++)) || true
	done
}

# Decoration for windows with no coding agent. A process kind picks the icon
# colour; names not listed here keep the default foreground.
declare -A PROC_KIND=(
	["vi"]=editor ["vim"]=editor ["nvim"]=editor ["emacs"]=editor ["hx"]=editor ["lvim"]=editor ["nano"]=editor
	["ssh"]=remote ["scp"]=remote ["mosh"]=remote ["mosh-client"]=remote
	["cargo"]=build ["make"]=build ["gmake"]=build ["just"]=build ["cmake"]=build ["ninja"]=build
	["gradle"]=build ["bazel"]=build ["gcc"]=build ["rustc"]=build ["nix"]=build ["nh"]=build
	["python"]=repl ["python3"]=repl ["Python"]=repl ["node"]=repl ["irb"]=repl ["ipython"]=repl ["ghci"]=repl
	["iex"]=repl ["lua"]=repl ["ruby"]=repl ["deno"]=repl ["psql"]=repl ["mysql"]=repl ["sqlite"]=repl
	["sqlite3"]=repl ["redis"]=repl ["mongo"]=repl
	["git"]=vcs ["gh"]=vcs ["lazygit"]=vcs ["lazyjj"]=vcs ["gitui"]=vcs ["jj"]=vcs ["tig"]=vcs
)
# A shell is the idle state of a pane, so it never gets the generic process glyph.
IDLE_SHELLS=" sh bash dash zsh fish nu tcsh csh ksh mksh xonsh elvish pwsh "
CTX_ICON_PROC=$'\xef\x80\x93'   # nerd: nf-fa-cog (U+F013)
CTX_ICON_DIR=$'\xef\x81\xbb'    # nerd: nf-fa-folder (U+F07B)
CTX_ICON_GIT=$'\xee\x9c\xa5'    # nerd: nf-dev-git_branch (U+E725)
CTX_ICON_GITHUB=$'\xef\x82\x9b' # nerd: nf-fa-github (U+F09B)

# folder_context PATH
# Sets REPLY to github (a git checkout whose origin is on github.com), git or
# dir, reading .git and its config directly. Those files belong to whatever
# checkout a pane sits in, so every read is capped and stops at a NUL: bash
# drops NULs without counting them against -n.
folder_context() {
	local d="$1" gitdir common config line origin=0
	REPLY=dir
	[[ $d == /* ]] || return 0
	while [[ ! -e $d/.git ]]; do
		[[ $d == / ]] && return 0
		d="${d%/*}"
		d="${d:-/}"
	done
	if [[ -d $d/.git ]]; then
		gitdir="$d/.git"
	else
		# Linked worktree or submodule: .git is a "gitdir: <path>" file.
		[[ -f $d/.git ]] || return 0
		IFS= read -r -d '' -n 4096 line <"$d/.git" || [[ -n $line ]] || return 0
		line="${line%%$'\n'*}"
		[[ $line == "gitdir: "* ]] || return 0
		gitdir="${line#gitdir: }"
		[[ $gitdir == /* ]] || gitdir="$d/$gitdir"
	fi
	REPLY=git
	common="$gitdir"
	if [[ -f $gitdir/commondir ]]; then
		IFS= read -r -d '' -n 4096 line <"$gitdir/commondir" || [[ -n $line ]] || return 0
		line="${line%%$'\n'*}"
		[[ $line == /* ]] && common="$line" || common="$gitdir/$line"
	fi
	[[ -f $common/config ]] || return 0
	IFS= read -r -d '' -n 65536 config <"$common/config" || [[ -n $config ]] || return 0
	while read -r line || [[ -n $line ]]; do
		if [[ $line == "["* ]]; then
			origin=0
			[[ $line == '[remote "origin"]'* ]] && origin=1
		elif ((origin)) && [[ $line =~ ^url[[:space:]]*=.*(@|//)(www\.)?github\.com[:/] ]]; then
			REPLY=github
			return 0
		fi
	done <<<"$config"
}

# probe_folder_context PATH — folder_context in a child with a deadline, so a
# path on a stalled mount cannot wedge the caller. Sets REPLY.
probe_folder_context() {
	# shellcheck disable=SC2016  # expands in the child
	REPLY=$(timeout 2 "$BASH" -c "$(declare -f folder_context)"'
folder_context "$1"
printf %s "$REPLY"' _ "$1" 2>/dev/null) || REPLY=dir
	[[ -n $REPLY ]] || REPLY=dir
}

# _decor_add ICON COLOR — appends one icon to REPLY/REPLY_PLAIN/REPLY_DW.
_decor_add() {
	if [[ -n $2 ]]; then
		REPLY+="#[fg=$2]$1#[fg=default] "
	else
		REPLY+="$1 "
	fi
	REPLY_PLAIN+="$1 "
	_icon_cell_width "$1"
	((REPLY_DW += _ICW + 1))
}

# decorate_window_icons "proc1 proc2 ..." MAX_COUNT
# build_proc_icons for a window with no coding agent: icons are tinted by
# process kind and a long-running process with no icon gets a generic one. A
# window running only shells comes back empty, for append_context_icon.
# Colours are lib-claude's
# H_* (setup_claude_colors must have run). Sets REPLY, REPLY_PLAIN (the same
# icons without colour codes, for window_name) and REPLY_DW.
decorate_window_icons() {
	local procs="$1" max="$2" proc icon color count=0
	local -A written=()
	REPLY=""
	REPLY_PLAIN=""
	REPLY_DW=0
	# shellcheck disable=SC2086  # intentional word splitting
	for proc in $procs; do
		((count >= max)) && break
		[[ $proc == .*-wrapped ]] && proc="${proc#.}" && proc="${proc%-wrapped}"
		[[ $proc == agent-host-* ]] && proc="agent-host"
		icon="${ICON_MAP[$proc]:-$FALLBACK_ICON}"
		color=""
		case "${PROC_KIND[$proc]:-}" in
		editor) color="$H_D" ;;
		remote) color="$H_K" ;;
		build) color="$H_DN" ;;
		repl) color="$H_P" ;;
		vcs) color="$H_W" ;;
		esac
		if [[ -z $icon ]]; then
			[[ $IDLE_SHELLS == *" $proc "* ]] && continue
			icon="$CTX_ICON_PROC"
			color="${color:-$H_I}"
		fi
		[[ -n ${written[$icon]:-} ]] && continue
		written[$icon]=1
		_decor_add "$icon" "$color"
		((count++)) || true
	done
}

# append_context_icon KIND — adds folder_context's KIND to decorate_window_icons'
# result.
append_context_icon() {
	case "$1" in
	github) _decor_add "$CTX_ICON_GITHUB" "$H_SB" ;;
	git) _decor_add "$CTX_ICON_GIT" "$H_W" ;;
	*) _decor_add "$CTX_ICON_DIR" "$H_I" ;;
	esac
}

# Task runners run their recipes in their own process group, so tmux's
# pane_current_command reports the runner for the whole recipe.
# resolve_runner_child swaps it for the command the runner is executing.
RUNNER_CMDS=" just make gmake "
SHELL_CMDS=" sh bash dash zsh fish "

# is_runner NAME — true for a task runner (after .foo-wrapped unwrapping).
is_runner() {
	local n="$1"
	[[ $n == .*-wrapped ]] && n="${n#.}" && n="${n%-wrapped}"
	[[ $RUNNER_CMDS == *" $n "* ]]
}

# load_proc_table — reads `pid ppid args` rows on stdin (ps -wwAo pid=,ppid=,args=)
# into _pt_kids[ppid] (space-joined pids) and _pt_comm[pid]. The name is argv[0]'s
# basename (a login shell's leading `-` dropped), which is what tmux reports as
# pane_current_command; ps `comm` is cut to 15 chars on Linux, which would defeat
# the `.foo-wrapped` unwrap. Non-numeric pid rows (a header) are skipped.
load_proc_table() {
	declare -gA _pt_kids=() _pt_comm=()
	local pid ppid args a
	while read -r pid ppid args; do
		[[ $pid =~ ^[0-9]+$ && $ppid =~ ^[0-9]+$ ]] || continue
		a="${args%% *}"
		a="${a##*/}"
		_pt_comm[$pid]="${a#-}"
		_pt_kids[$ppid]+="$pid "
	done
}

# resolve_runner_child PID FALLBACK — PID is a pane's pane_pid (the shell, or
# the runner itself). Finds the first runner at or below it, then the first
# descendant of that runner (breadth-first) that is neither a shell nor a
# runner. Sets REPLY to its name (.foo-wrapped unwrapped), or FALLBACK when the
# runner has no such descendant. Needs load_proc_table first.
resolve_runner_child() {
	local start="$1" fallback="$2" runner="" cur n k
	local -A seen=()
	local -a queue=("$start")
	local -i i=0
	while ((i < ${#queue[@]})); do
		cur="${queue[i++]}"
		[[ -n ${seen[$cur]:-} ]] && continue
		seen[$cur]=1
		if is_runner "${_pt_comm[$cur]:-}"; then
			runner="$cur"
			break
		fi
		# shellcheck disable=SC2206  # space-joined pid list
		queue+=(${_pt_kids[$cur]:-})
	done
	REPLY="$fallback"
	[[ -n $runner ]] || return 0
	seen=()
	queue=("$runner")
	i=0
	while ((i < ${#queue[@]})); do
		cur="${queue[i++]}"
		[[ -n ${seen[$cur]:-} ]] && continue
		seen[$cur]=1
		if ((i > 1)); then
			n="${_pt_comm[$cur]:-}"
			[[ $n == .*-wrapped ]] && n="${n#.}" && n="${n%-wrapped}"
			if [[ -n $n && $SHELL_CMDS != *" $n "* ]] && ! is_runner "$n"; then
				REPLY="$n"
				return 0
			fi
		fi
		# shellcheck disable=SC2206  # space-joined pid list
		queue+=(${_pt_kids[$cur]:-})
	done
}

# pad_to_width STRING CURRENT_WIDTH TARGET_WIDTH
# Pads STRING with spaces to reach TARGET_WIDTH.
# Sets REPLY to padded string.
pad_to_width() {
	local str="$1" current="$2" target="$3"
	local pad_needed=$((target - current))
	((pad_needed < 0)) && pad_needed=0
	local pad=""
	printf -v pad '%*s' "$pad_needed" ''
	REPLY="${str}${pad}"
}

# measure_display_width STRING
# Computes the terminal display width of STRING: ASCII = 1 cell, non-ASCII via
# _icon_cell_width (matches tmux's measurement of nerd/emoji glyphs).
# Sets REPLY_DW to the integer width.
# Requires a UTF-8 locale so per-char indexing classifies multibyte codepoints.
measure_display_width() {
	local str="$1" ch
	local -i i cp w=0
	for ((i = 0; i < ${#str}; i++)); do
		ch="${str:i:1}"
		printf -v cp '%d' "'$ch"
		if ((cp < 128)); then
			((w += 1))
		else
			_icon_cell_width "$ch"
			((w += _ICW))
		fi
	done
	REPLY_DW=$w
}

# truncate_to_width STRING MAXW
# Truncates STRING to at most MAXW display cells, appending "…" (1 cell) when it
# had to cut. Glyph-aware (uses _icon_cell_width). Sets REPLY.
# Requires a UTF-8 locale (same as measure_display_width).
truncate_to_width() {
	local str="$1" ch out=""
	local -i i cp w=0 cw maxw="$2"
	measure_display_width "$str"
	if ((REPLY_DW <= maxw)); then
		REPLY="$str"
		return
	fi
	# Reserve one cell for the ellipsis.
	for ((i = 0; i < ${#str}; i++)); do
		ch="${str:i:1}"
		printf -v cp '%d' "'$ch"
		if ((cp < 128)); then
			cw=1
		else
			_icon_cell_width "$ch"
			cw=$_ICW
		fi
		((w + cw > maxw - 1)) && break
		out+="$ch"
		((w += cw))
	done
	REPLY="${out}…"
}
