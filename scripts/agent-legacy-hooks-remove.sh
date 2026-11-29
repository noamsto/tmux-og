#!/usr/bin/env bash
# Remove the Codex and Cursor hook entries tmux-og used to write itself, now that
# hookyard installs them. Touches only tmux-og's own entries: a Codex block is
# deleted only when it matches the exact text the old installer wrote, anything
# else is refused with "remove it by hand" and left untouched.
# Usage: agent-legacy-hooks-remove [--codex-config <file>] [--cursor-hooks <file>]
# With neither flag both default files (~/.codex/config.toml, ~/.cursor/hooks.json)
# are processed; with either flag only the file(s) named on the command line are.
# Exit 1 if any file was refused; the other file is still processed.
set -uo pipefail

codex_config=""
cursor_hooks=""
while (($#)); do
	case $1 in
	--codex-config)
		codex_config=${2:?--codex-config needs a file}
		shift 2
		;;
	--cursor-hooks)
		cursor_hooks=${2:?--cursor-hooks needs a file}
		shift 2
		;;
	*)
		echo "usage: agent-legacy-hooks-remove [--codex-config <file>] [--cursor-hooks <file>]" >&2
		exit 2
		;;
	esac
done

if [[ -z $codex_config && -z $cursor_hooks ]]; then
	codex_config="$HOME/.codex/config.toml"
	cursor_hooks="$HOME/.cursor/hooks.json"
fi

rc=0
bs=\\

refuse() {
	echo "agent-legacy-hooks-remove: refused $1: $2 - remove it by hand" >&2
	rc=1
}

# Replace $1 with $2 keeping its mode, via a same-directory rename.
write_atomic() {
	local file=$1 content=$2 tmp
	tmp=$(mktemp "$(dirname "$file")/.${file##*/}.XXXXXX") || return 1
	if ! { cp -p "$file" "$tmp" && printf '%s' "$content" >"$tmp" && mv "$tmp" "$file"; }; then
		rm -f "$tmp"
		return 1
	fi
}

# $1 marker line, $2 claude-status-update path
status_block() {
	local c=$2 e
	printf '%s\n' "$1"
	printf '[[hooks.SessionStart]]\nmatcher = "startup|resume"\n\n'
	printf '[[hooks.SessionStart.hooks]]\ntype = "command"\ncommand = "%s cleanup >/dev/null"\ntimeout = 30\n\n' "$c"
	printf '[[hooks.SessionStart.hooks]]\ntype = "command"\ncommand = "%s idle >/dev/null"\ntimeout = 30\n\n' "$c"
	printf '[[hooks.UserPromptSubmit]]\n\n[[hooks.UserPromptSubmit.hooks]]\ntype = "command"\ncommand = "%s processing --force >/dev/null"\ntimeout = 30\n\n' "$c"
	for e in "PreToolUse processing" "PostToolUse processing" "PermissionRequest waiting" "Stop done" "PreCompact compacting"; do
		printf '[[hooks.%s]]\n\n[[hooks.%s.hooks]]\ntype = "command"\ncommand = "%s %s >/dev/null"\ntimeout = 30\n\n' "${e% *}" "${e% *}" "$c" "${e#* }"
	done
	printf '[[hooks.PostCompact]]\n\n[[hooks.PostCompact.hooks]]\ntype = "command"\ncommand = "%s processing >/dev/null"\ntimeout = 30\n' "$c"
}

# $1 marker line, $2 codex-relaunch-stamp path
resume_block() {
	printf '%s\n[[hooks.SessionStart]]\nmatcher = "startup|resume"\n\n[[hooks.SessionStart.hooks]]\ntype = "command"\ncommand = "%s"\ntimeout = 30\n' "$1" "$2"
}

remove_codex() {
	local file=$1 text=""
	if [[ ! -e $file && ! -L $file ]]; then
		echo "codex: $file absent, nothing to do"
		return
	fi
	if [[ ! -f $file || ! -r $file ]]; then
		refuse "$file" "unreadable"
		return
	fi
	IFS= read -r -d '' text <"$file" || true

	local -a specs=(
		"# tmux-og-managed: codex status-line hooks|status"
		"# lazytmux-managed: codex status-line hooks|status"
		"# tmux-og-managed: codex resume-on-restore SessionStart hook|resume"
		"# lazytmux-managed: codex resume-on-restore SessionStart hook|resume"
	)
	local -A start_len=() declared=()
	local spec marker kind rest off pre pos line cmd path block expected
	for spec in "${specs[@]}"; do
		marker=${spec%|*} kind=${spec##*|}
		rest=$text off=0
		while [[ $rest == *"$marker"* ]]; do
			pre=${rest%%"$marker"*}
			pos=$((off + ${#pre}))
			rest=${rest:${#pre}+${#marker}}
			off=$((pos + ${#marker}))

			# The command path is taken from the block's first `command =` line.
			cmd=""
			while IFS= read -r line; do
				if [[ $line =~ ^command\ =\ \"(.*)\"$ ]]; then
					cmd=${BASH_REMATCH[1]}
					break
				fi
			done <<<"${text:pos}"
			path=$cmd
			if [[ $kind == status ]]; then
				[[ $cmd == *' cleanup >/dev/null' ]] && path=${cmd% cleanup >/dev/null} || path=""
			fi
			if [[ -z $path || $path == *'"'* || $path == *"$bs"* ]]; then
				refuse "$file" "block under '$marker' differs from the one tmux-og wrote"
				return
			fi
			if [[ $kind == status ]]; then
				block=$(
					status_block "$marker" "$path"
					echo x
				)
				declared[$((pos - 1))]="SessionStart UserPromptSubmit PreToolUse PostToolUse PermissionRequest Stop PreCompact PostCompact"
			else
				block=$(
					resume_block "$marker" "$path"
					echo x
				)
				declared[$((pos - 1))]="SessionStart"
			fi
			expected=$'\n'${block%x}
			if ((pos < 1)) || [[ ${text:pos-1:${#expected}} != "$expected" ]]; then
				refuse "$file" "block under '$marker' differs from the one tmux-og wrote"
				return
			fi
			start_len[$((pos - 1))]=${#expected}
		done
	done

	if ((${#start_len[@]} == 0)); then
		echo "codex: no tmux-og hook blocks in $file"
		return
	fi
	if [[ -L $file ]]; then
		refuse "$file" "is a symlink"
		return
	fi

	local -a starts
	mapfile -t starts < <(printf '%s\n' "${!start_len[@]}" | sort -n)
	local out="" cursor=0 s
	local -a out_offsets=() out_declared=()
	for s in "${starts[@]}"; do
		out+=${text:cursor:s-cursor}
		out_offsets+=("${#out}")
		out_declared+=("${declared[$s]}")
		cursor=$((s + start_len[$s]))
	done
	out+=${text:cursor}

	# What follows a removed block must not be content that only made sense
	# attached to it: a key line, or an inner hooks table whose parent array
	# lived in the block.
	local i meaningful norm ev seen
	for i in "${!out_offsets[@]}"; do
		meaningful=0 seen=" "
		while IFS= read -r line; do
			norm=${line//[[:space:]]/}
			[[ -z $norm || $norm == '#'* ]] && continue
			if [[ $norm != '['* ]]; then
				((meaningful)) || {
					refuse "$file" "content follows a tmux-og block without a table header"
					return
				}
				continue
			fi
			meaningful=1
			if [[ $norm == *"$bs"* || $norm == *'"'* || $norm == *"'"* ]]; then
				refuse "$file" "header '$norm' after a tmux-og block is not understood"
				return
			fi
			if [[ $norm =~ ^\[\[hooks\.([A-Za-z0-9_-]+)\]\] ]]; then
				seen+="${BASH_REMATCH[1]} "
			elif [[ $norm =~ ^\[\[?hooks\.([A-Za-z0-9_-]+)\.hooks\]\]? ]]; then
				ev=${BASH_REMATCH[1]}
				if [[ " ${out_declared[i]} " == *" $ev "* && $seen != *" $ev "* ]]; then
					refuse "$file" "table '$norm' after a tmux-og block belongs to the block"
					return
				fi
			fi
		done <<<"${out:out_offsets[i]}"
	done

	if ! write_atomic "$file" "$out"; then
		refuse "$file" "could not write"
		return
	fi
	echo "codex: removed ${#starts[@]} tmux-og hook block(s) from $file"
}

remove_cursor() {
	local file=$1 jq_bin out count doc
	if [[ ! -e $file && ! -L $file ]]; then
		echo "cursor: $file absent, nothing to do"
		return
	fi
	jq_bin=${TMUX_OG_JQ:-}
	[[ -n $jq_bin ]] || jq_bin=$(command -v jq 2>/dev/null || true)
	if [[ -z $jq_bin || ! -x $jq_bin ]]; then
		refuse "$file" "jq not found"
		return
	fi
	if ! "$jq_bin" -e 'type == "object" and ((.hooks // {}) | type == "object")' "$file" >/dev/null 2>&1; then
		refuse "$file" "malformed JSON or '.hooks' is not an object"
		return
	fi
	# A key that tmux-og emptied is dropped; keys that were already empty stay.
	# shellcheck disable=SC2016
	local prog='
		def mine: (if type == "object" then .command else null end) as $c
			| ($c | type) == "string"
			and ($c | test("^\\s*[^\\s;|&\"\u0027$`()<>]*/bin/(cursor-status-hook|cursor-relaunch-stamp)(\\s|$)"));
		def pruned: if type == "array" then map(select(mine | not)) else . end;
		([(.hooks // {})[] | select(type == "array") | .[] | select(mine)] | length) as $n
		| if $n == 0 then {n: 0}
		  else {n: $n, doc: (.hooks |= (to_entries
				| map(. as $e | .value |= pruned
					| select(($e.value | type) != "array" or ($e.value | length) == 0 or (.value | length) > 0))
				| from_entries))}
		  end'
	out=$("$jq_bin" "$prog" "$file" 2>/dev/null) || {
		refuse "$file" "could not process"
		return
	}
	count=$("$jq_bin" -r '.n' <<<"$out")
	if [[ $count == 0 ]]; then
		echo "cursor: no tmux-og hook entries in $file"
		return
	fi
	if [[ -L $file ]]; then
		refuse "$file" "is a symlink"
		return
	fi
	doc=$("$jq_bin" '.doc' <<<"$out" 2>/dev/null) || doc=""
	if [[ -z $doc ]]; then
		refuse "$file" "could not render the updated document"
		return
	fi
	if ! write_atomic "$file" "$doc"$'\n'; then
		refuse "$file" "could not write"
		return
	fi
	echo "cursor: removed $count tmux-og hook entries from $file"
}

[[ -z $codex_config ]] || remove_codex "$codex_config"
[[ -z $cursor_hooks ]] || remove_cursor "$cursor_hooks"
exit "$rc"
