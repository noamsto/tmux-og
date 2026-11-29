#!/usr/bin/env bats
# agent-legacy-hooks-remove deletes only the exact blocks/entries tmux-og used to
# write. Fixtures are the literal text the old home-manager installers produced.

setup() {
	REMOVE="$BATS_TEST_DIRNAME/../scripts/agent-legacy-hooks-remove.sh"
	CODEX="$BATS_TEST_TMPDIR/config.toml"
	CURSOR="$BATS_TEST_TMPDIR/hooks.json"
	NOCURSOR="$BATS_TEST_TMPDIR/absent-hooks.json"
	CSU=/home/u/.nix-profile/bin/claude-status-update
	STAMP=/home/u/.nix-profile/bin/codex-relaunch-stamp
	TMUX_OG_JQ="$(command -v jq)"
	export TMUX_OG_JQ
}

# status_block [marker]: the block provisionCodexStatusHooks appended (after a blank line).
status_block() {
	local marker=${1:-'# tmux-og-managed: codex status-line hooks'}
	sed -e "s|@CSU@|$CSU|" -e "s|@MARKER@|$marker|" <<'EOS'
@MARKER@
[[hooks.SessionStart]]
matcher = "startup|resume"

[[hooks.SessionStart.hooks]]
type = "command"
command = "@CSU@ cleanup >/dev/null"
timeout = 30

[[hooks.SessionStart.hooks]]
type = "command"
command = "@CSU@ idle >/dev/null"
timeout = 30

[[hooks.UserPromptSubmit]]

[[hooks.UserPromptSubmit.hooks]]
type = "command"
command = "@CSU@ processing --force >/dev/null"
timeout = 30

[[hooks.PreToolUse]]

[[hooks.PreToolUse.hooks]]
type = "command"
command = "@CSU@ processing >/dev/null"
timeout = 30

[[hooks.PostToolUse]]

[[hooks.PostToolUse.hooks]]
type = "command"
command = "@CSU@ processing >/dev/null"
timeout = 30

[[hooks.PermissionRequest]]

[[hooks.PermissionRequest.hooks]]
type = "command"
command = "@CSU@ waiting >/dev/null"
timeout = 30

[[hooks.Stop]]

[[hooks.Stop.hooks]]
type = "command"
command = "@CSU@ done >/dev/null"
timeout = 30

[[hooks.PreCompact]]

[[hooks.PreCompact.hooks]]
type = "command"
command = "@CSU@ compacting >/dev/null"
timeout = 30

[[hooks.PostCompact]]

[[hooks.PostCompact.hooks]]
type = "command"
command = "@CSU@ processing >/dev/null"
timeout = 30
EOS
}

# resume_block [marker]: the block provisionCodexResumeHook appended via echo lines.
resume_block() {
	local marker=${1:-'# tmux-og-managed: codex resume-on-restore SessionStart hook'}
	echo ""
	echo "$marker"
	echo '[[hooks.SessionStart]]'
	echo 'matcher = "startup|resume"'
	echo ""
	echo '[[hooks.SessionStart.hooks]]'
	echo 'type = "command"'
	echo "command = \"$STAMP\""
	echo 'timeout = 30'
}

# Write $CODEX: user content, then the old installers' appends.
user_content() {
	printf 'model = "gpt-5"\n\n[mcp_servers.x]\ncommand = "x"\n'
}

run_remove() {
	run bash "$REMOVE" --codex-config "$CODEX" --cursor-hooks "$NOCURSOR"
}

@test "removes the status block and leaves user content byte-identical" {
	{
		user_content
		printf '\n'
		status_block
	} >"$CODEX"
	run_remove
	[ "$status" -eq 0 ]
	[[ $output == *"removed 1"* ]]
	[ "$(cat "$CODEX")" = "$(user_content)" ]
	[ "$(wc -c <"$CODEX")" -eq "$(user_content | wc -c)" ]
}

@test "removes the resume block" {
	{
		user_content
		resume_block
	} >"$CODEX"
	run_remove
	[ "$status" -eq 0 ]
	[ "$(cat "$CODEX")" = "$(user_content)" ]
}

@test "removes both blocks together, in either order" {
	{
		user_content
		printf '\n'
		status_block
		resume_block
	} >"$CODEX"
	run_remove
	[ "$status" -eq 0 ]
	[[ $output == *"removed 2"* ]]
	[ "$(cat "$CODEX")" = "$(user_content)" ]

	{
		user_content
		resume_block
		printf '\n'
		status_block
	} >"$CODEX"
	run_remove
	[ "$status" -eq 0 ]
	[ "$(cat "$CODEX")" = "$(user_content)" ]
}

@test "removes the lazytmux spelling" {
	{
		user_content
		printf '\n'
		status_block '# lazytmux-managed: codex status-line hooks'
		resume_block '# lazytmux-managed: codex resume-on-restore SessionStart hook'
	} >"$CODEX"
	run_remove
	[ "$status" -eq 0 ]
	[ "$(cat "$CODEX")" = "$(user_content)" ]
}

@test "second run is a no-op" {
	{
		user_content
		printf '\n'
		status_block
	} >"$CODEX"
	run_remove
	[ "$status" -eq 0 ]
	cp "$CODEX" "$BATS_TEST_TMPDIR/after"
	run_remove
	[ "$status" -eq 0 ]
	[[ $output == *"no tmux-og hook blocks"* ]]
	cmp "$CODEX" "$BATS_TEST_TMPDIR/after"
}

@test "keeps the file mode" {
	{
		user_content
		printf '\n'
		status_block
	} >"$CODEX"
	chmod 640 "$CODEX"
	run_remove
	[ "$status" -eq 0 ]
	[ "$(stat -c %a "$CODEX")" = 640 ]
}

@test "rows hookyard appended after the block do not block removal" {
	{
		user_content
		printf '\n'
		status_block
		printf '\n# hookyard\n[[hooks.PreToolUse]]\nmatcher = "*"\n\n[[hooks.PreToolUse.hooks]]\ntype = "command"\ncommand = "hookyard-router"\ntimeout = 30\n'
	} >"$CODEX"
	run_remove
	[ "$status" -eq 0 ]
	run cat "$CODEX"
	[[ $output == *'command = "hookyard-router"'* ]]
	[[ $output != *'tmux-og-managed'* ]]
	[[ $output != *'claude-status-update'* ]]
}

@test "an orphan [[hooks.PreToolUse.hooks]] after the block is refused" {
	{
		user_content
		printf '\n'
		status_block
		printf '\n[[hooks.PreToolUse.hooks]]\ntype = "command"\ncommand = "mine"\ntimeout = 30\n'
	} >"$CODEX"
	cp "$CODEX" "$BATS_TEST_TMPDIR/before"
	run_remove
	[ "$status" -eq 1 ]
	[[ $output == *"remove it by hand"* ]]
	cmp "$CODEX" "$BATS_TEST_TMPDIR/before"
}

@test "a hand-edited block is refused and left untouched" {
	{
		user_content
		printf '\n'
		status_block | sed 's/timeout = 30/timeout = 45/'
	} >"$CODEX"
	cp "$CODEX" "$BATS_TEST_TMPDIR/before"
	run_remove
	[ "$status" -eq 1 ]
	[[ $output == *"remove it by hand"* ]]
	cmp "$CODEX" "$BATS_TEST_TMPDIR/before"
}

@test "a stale [[hooks.Notification]] block is refused" {
	{
		user_content
		printf '\n'
		status_block | sed 's/PermissionRequest/Notification/g'
	} >"$CODEX"
	cp "$CODEX" "$BATS_TEST_TMPDIR/before"
	run_remove
	[ "$status" -eq 1 ]
	[[ $output == *"remove it by hand"* ]]
	cmp "$CODEX" "$BATS_TEST_TMPDIR/before"
}

@test "a block at the very start of the file has no installer-written blank line and is refused" {
	status_block >"$CODEX"
	cp "$CODEX" "$BATS_TEST_TMPDIR/before"
	run_remove
	[ "$status" -eq 1 ]
	cmp "$CODEX" "$BATS_TEST_TMPDIR/before"
}

@test "a config that lacked a trailing newline round-trips exactly" {
	printf 'model = "gpt-5"' >"$CODEX"
	printf '\n' >>"$CODEX"
	status_block >>"$CODEX"
	run_remove
	[ "$status" -eq 0 ]
	[ "$(cat "$CODEX")" = 'model = "gpt-5"' ]
}

@test "a key line attached after the block is refused" {
	{
		user_content
		printf '\n'
		status_block
		printf 'extra = 1\n'
	} >"$CODEX"
	cp "$CODEX" "$BATS_TEST_TMPDIR/before"
	run_remove
	[ "$status" -eq 1 ]
	cmp "$CODEX" "$BATS_TEST_TMPDIR/before"
}

@test "a header containing a backslash after the block is refused" {
	{
		user_content
		printf '\n'
		status_block
		printf '\n[["hooks"."Pre\\u0054oolUse"]]\n'
	} >"$CODEX"
	cp "$CODEX" "$BATS_TEST_TMPDIR/before"
	run_remove
	[ "$status" -eq 1 ]
	cmp "$CODEX" "$BATS_TEST_TMPDIR/before"
}

@test "a quoted-key header after the block is refused" {
	{
		user_content
		printf '\n'
		status_block
		printf '\n[[hooks."SessionStart".hooks]]\ntype = "command"\n'
	} >"$CODEX"
	cp "$CODEX" "$BATS_TEST_TMPDIR/before"
	run_remove
	[ "$status" -eq 1 ]
	cmp "$CODEX" "$BATS_TEST_TMPDIR/before"
}

@test "an unreadable codex config is refused and the cursor file is still processed" {
	[ "$(id -u)" -ne 0 ] || skip "root reads everything"
	printf 'x = 1\n' >"$CODEX"
	chmod 000 "$CODEX"
	printf '{"hooks":{"stop":[{"command":"/x/bin/cursor-status-hook done"}]}}' >"$CURSOR"
	run bash "$REMOVE" --codex-config "$CODEX" --cursor-hooks "$CURSOR"
	chmod 600 "$CODEX"
	[ "$status" -eq 1 ]
	[[ $output == *"unreadable"* ]]
	[ "$(jq -c '.hooks' "$CURSOR")" = '{}' ]
}

@test "a symlinked config is refused" {
	{
		user_content
		printf '\n'
		status_block
	} >"$BATS_TEST_TMPDIR/real.toml"
	ln -s "$BATS_TEST_TMPDIR/real.toml" "$CODEX"
	cp "$BATS_TEST_TMPDIR/real.toml" "$BATS_TEST_TMPDIR/before"
	run_remove
	[ "$status" -eq 1 ]
	[[ $output == *"symlink"* ]]
	[ -L "$CODEX" ]
	cmp "$BATS_TEST_TMPDIR/real.toml" "$BATS_TEST_TMPDIR/before"
}

@test "a refused codex file does not stop the cursor file" {
	{
		user_content
		printf '\n'
		status_block | sed 's/timeout = 30/timeout = 45/'
	} >"$CODEX"
	printf '{"version":1,"hooks":{"stop":[{"command":"/x/bin/cursor-status-hook done"}]}}' >"$CURSOR"
	run bash "$REMOVE" --codex-config "$CODEX" --cursor-hooks "$CURSOR"
	[ "$status" -eq 1 ]
	[ "$(jq -c '.hooks' "$CURSOR")" = '{}' ]
}

@test "absent files and files without markers are a no-op" {
	run bash "$REMOVE" --codex-config "$BATS_TEST_TMPDIR/none.toml" --cursor-hooks "$NOCURSOR"
	[ "$status" -eq 0 ]
	user_content >"$CODEX"
	run_remove
	[ "$status" -eq 0 ]
	[ "$(cat "$CODEX")" = "$(user_content)" ]
}

@test "cursor: removes only tmux-og entries and keeps the others" {
	cat >"$CURSOR" <<'EOS'
{
  "version": 1,
  "hooks": {
    "sessionStart": [
      {"command": "/nix/store/a/bin/cursor-status-hook cleanup", "timeout": 15},
      {"command": "/nix/store/b/bin/aeye-cursor-hook", "timeout": 5},
      {"command": "/home/u/.nix-profile/bin/cursor-relaunch-stamp", "timeout": 15},
      {"command": "hookyard-router"}
    ],
    "stop": [
      {"command": "/nix/store/a/bin/cursor-status-hook done", "timeout": 15}
    ],
    "preToolUse": [{"command": "mine"}]
  }
}
EOS
	run bash "$REMOVE" --codex-config "$BATS_TEST_TMPDIR/none.toml" --cursor-hooks "$CURSOR"
	[ "$status" -eq 0 ]
	[[ $output == *"removed 3"* ]]
	[ "$(jq -c '.hooks.sessionStart | map(.command)' "$CURSOR")" = '["/nix/store/b/bin/aeye-cursor-hook","hookyard-router"]' ]
	[ "$(jq -c '.hooks.preToolUse' "$CURSOR")" = '[{"command":"mine"}]' ]
	[ "$(jq -c 'has("version"), (.hooks | has("stop"))' "$CURSOR" | tr '\n' ' ')" = "true false " ]
}

@test "cursor: a command ending exactly at the binary name is removed" {
	printf '{"hooks":{"sessionStart":[{"command":"/x/bin/cursor-relaunch-stamp"},{"command":"/x/bin/other"}]}}' >"$CURSOR"
	run bash "$REMOVE" --codex-config "$BATS_TEST_TMPDIR/none.toml" --cursor-hooks "$CURSOR"
	[ "$status" -eq 0 ]
	[ "$(jq -c '.hooks.sessionStart' "$CURSOR")" = '[{"command":"/x/bin/other"}]' ]
}

@test "cursor: second run is a no-op" {
	printf '{"hooks":{"stop":[{"command":"/x/bin/cursor-status-hook done"}]}}' >"$CURSOR"
	run bash "$REMOVE" --codex-config "$BATS_TEST_TMPDIR/none.toml" --cursor-hooks "$CURSOR"
	[ "$status" -eq 0 ]
	cp "$CURSOR" "$BATS_TEST_TMPDIR/after"
	run bash "$REMOVE" --codex-config "$BATS_TEST_TMPDIR/none.toml" --cursor-hooks "$CURSOR"
	[ "$status" -eq 0 ]
	[[ $output == *"no tmux-og hook entries"* ]]
	cmp "$CURSOR" "$BATS_TEST_TMPDIR/after"
}

@test "cursor: malformed JSON is refused and untouched" {
	printf '{"hooks": ' >"$CURSOR"
	cp "$CURSOR" "$BATS_TEST_TMPDIR/before"
	run bash "$REMOVE" --codex-config "$BATS_TEST_TMPDIR/none.toml" --cursor-hooks "$CURSOR"
	[ "$status" -eq 1 ]
	cmp "$CURSOR" "$BATS_TEST_TMPDIR/before"
}

@test "cursor: a non-object .hooks is refused" {
	printf '{"hooks":[]}' >"$CURSOR"
	run bash "$REMOVE" --codex-config "$BATS_TEST_TMPDIR/none.toml" --cursor-hooks "$CURSOR"
	[ "$status" -eq 1 ]
}

@test "cursor: a symlinked hooks.json is refused" {
	printf '{"hooks":{"stop":[{"command":"/x/bin/cursor-status-hook done"}]}}' >"$BATS_TEST_TMPDIR/real.json"
	ln -s "$BATS_TEST_TMPDIR/real.json" "$CURSOR"
	run bash "$REMOVE" --codex-config "$BATS_TEST_TMPDIR/none.toml" --cursor-hooks "$CURSOR"
	[ "$status" -eq 1 ]
	[ -L "$CURSOR" ]
	[ "$(jq -c '.hooks.stop | length' "$BATS_TEST_TMPDIR/real.json")" = 1 ]
}

@test "cursor: look-alike executables survive" {
	printf '{"hooks":{"stop":[{"command":"/home/u/bin/cursor-status-hook-mine done"},{"command":"/home/u/bin/cursor-relaunch-stamp.sh"},{"command":"/x/bin/cursor-status-hook done"}]}}' >"$CURSOR"
	run bash "$REMOVE" --codex-config "$BATS_TEST_TMPDIR/none.toml" --cursor-hooks "$CURSOR"
	[ "$status" -eq 0 ]
	[ "$(jq -c '.hooks.stop | map(.command)' "$CURSOR")" = '["/home/u/bin/cursor-status-hook-mine done","/home/u/bin/cursor-relaunch-stamp.sh"]' ]
}

@test "cursor: a failing jq on render leaves hooks.json untouched" {
	printf '{"hooks":{"stop":[{"command":"/x/bin/cursor-status-hook done"}]}}' >"$CURSOR"
	cp "$CURSOR" "$BATS_TEST_TMPDIR/before"
	real=$(command -v jq)
	cat >"$BATS_TEST_TMPDIR/jq-stub" <<EOS
#!/usr/bin/env bash
[[ \$1 == .doc ]] && exit 1
exec "$real" "\$@"
EOS
	chmod +x "$BATS_TEST_TMPDIR/jq-stub"
	TMUX_OG_JQ="$BATS_TEST_TMPDIR/jq-stub" run bash "$REMOVE" --codex-config "$BATS_TEST_TMPDIR/none.toml" --cursor-hooks "$CURSOR"
	[ "$status" -eq 1 ]
	cmp "$CURSOR" "$BATS_TEST_TMPDIR/before"
}

@test "only --cursor-hooks leaves the default codex config untouched" {
	mkdir -p "$BATS_TEST_TMPDIR/home/.codex"
	{
		printf 'model = "x"\n'
		printf '\n'
		status_block
	} >"$BATS_TEST_TMPDIR/home/.codex/config.toml"
	cp "$BATS_TEST_TMPDIR/home/.codex/config.toml" "$BATS_TEST_TMPDIR/before.toml"
	printf '{"hooks":{"stop":[{"command":"/x/bin/cursor-status-hook done"}]}}' >"$CURSOR"
	HOME="$BATS_TEST_TMPDIR/home" run bash "$REMOVE" --cursor-hooks "$CURSOR"
	[ "$status" -eq 0 ]
	cmp "$BATS_TEST_TMPDIR/home/.codex/config.toml" "$BATS_TEST_TMPDIR/before.toml"
	[ "$(jq -c '.hooks.stop' "$CURSOR")" = null ]
}

@test "only --codex-config leaves the default cursor hooks untouched" {
	mkdir -p "$BATS_TEST_TMPDIR/home/.cursor"
	printf '{"hooks":{"stop":[{"command":"/x/bin/cursor-status-hook done"}]}}' >"$BATS_TEST_TMPDIR/home/.cursor/hooks.json"
	cp "$BATS_TEST_TMPDIR/home/.cursor/hooks.json" "$BATS_TEST_TMPDIR/before.json"
	HOME="$BATS_TEST_TMPDIR/home" run bash "$REMOVE" --codex-config "$BATS_TEST_TMPDIR/none.toml"
	[ "$status" -eq 0 ]
	cmp "$BATS_TEST_TMPDIR/home/.cursor/hooks.json" "$BATS_TEST_TMPDIR/before.json"
}

@test "cursor: commands with shell metacharacters before the binary survive" {
	printf '%s' '{"hooks":{"stop":[{"command":"x|/y/bin/cursor-status-hook done"},{"command":"a;/x/bin/cursor-relaunch-stamp"},{"command":"/x/bin/cursor-status-hook cleanup"},{"command":"/x/bin/cursor-relaunch-stamp"}]}}' >"$CURSOR"
	run bash "$REMOVE" --codex-config "$BATS_TEST_TMPDIR/none.toml" --cursor-hooks "$CURSOR"
	[ "$status" -eq 0 ]
	[ "$(jq -c '.hooks.stop | map(.command)' "$CURSOR")" = '["x|/y/bin/cursor-status-hook done","a;/x/bin/cursor-relaunch-stamp"]' ]
}
