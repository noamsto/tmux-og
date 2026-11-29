#!/usr/bin/env bats
# agent-status-hook maps a hookyard envelope to claude-status-update calls.

setup() {
	HOOK="$BATS_TEST_DIRNAME/../scripts/agent-status-hook.sh"
	export CSU_LOG="$BATS_TEST_TMPDIR/csu.log"
	CSU="$BATS_TEST_TMPDIR/bin/claude-status-update"
	mkdir -p "$BATS_TEST_TMPDIR/bin"
	# /bin/sh, not /usr/bin/env: the Nix flake-check sandbox has no /usr/bin.
	cat >"$CSU" <<'EOS'
#!/bin/sh
printf '%s\n' "$*" >>"$CSU_LOG"
echo "stray stdout"
echo "stray stderr" >&2
EOS
	chmod +x "$CSU"
	export TMUX_OG_CSU="$CSU"
	TMUX_OG_JQ="$(command -v jq)"
	export TMUX_OG_JQ
}

# envelope <engine> <native_event> [native-json]
envelope() {
	printf '{"engine":"%s","native_event":"%s","native":%s}' "$1" "$2" "${3:-{\}}"
}

fire() {
	run bash "$HOOK" < <(envelope "$@")
	[ "$status" -eq 0 ]
	[ -z "$output" ]
}

calls() {
	cat "$CSU_LOG"
}

@test "codex events map to claude-status-update states" {
	local ev
	for ev in UserPromptSubmit PreToolUse PostToolUse PermissionRequest Stop PreCompact PostCompact; do
		fire codex "$ev"
	done
	[ "$(calls)" = "$(printf '%s\n' 'processing --force' processing processing waiting "done" compacting processing)" ]
}

@test "codex SessionStart runs cleanup then idle for startup, resume and no source" {
	fire codex SessionStart '{"source":"startup"}'
	fire codex SessionStart '{"source":"resume"}'
	fire codex SessionStart
	[ "$(calls)" = "$(printf '%s\n' cleanup idle cleanup idle cleanup idle)" ]
}

@test "codex SessionStart with source clear or compact is skipped" {
	fire codex SessionStart '{"source":"clear"}'
	fire codex SessionStart '{"source":"compact"}'
	[ ! -f "$CSU_LOG" ]
}

@test "cursor events map to claude-status-update states" {
	local ev
	for ev in beforeSubmitPrompt preToolUse postToolUse postToolUseFailure subagentStart preCompact stop; do
		fire cursor "$ev"
	done
	[ "$(calls)" = "$(printf '%s\n' 'processing --force' processing processing processing processing compacting "done")" ]
}

@test "cursor sessionStart runs cleanup then idle regardless of source" {
	fire cursor sessionStart '{"source":"clear"}'
	[ "$(calls)" = "$(printf '%s\n' cleanup idle)" ]
}

@test "unknown engine or event is a silent no-op" {
	fire claude Stop
	fire codex SomethingNew
	fire cursor SomethingNew
	[ ! -f "$CSU_LOG" ]
}

@test "malformed or empty stdin exits 0 silently" {
	run bash "$HOOK" <<<'not json'
	[ "$status" -eq 0 ]
	[ -z "$output" ]
	run bash "$HOOK" </dev/null
	[ "$status" -eq 0 ]
	[ -z "$output" ]
	[ ! -f "$CSU_LOG" ]
}

@test "csu failure never surfaces" {
	printf '#!/bin/sh\nexit 3\n' >"$CSU"
	fire codex Stop
}

@test "falls back to PATH lookup when TMUX_OG_CSU and TMUX_OG_JQ are unset" {
	unset TMUX_OG_CSU TMUX_OG_JQ
	run env PATH="$BATS_TEST_TMPDIR/bin:$(dirname "$(command -v jq)"):$PATH" bash "$HOOK" < <(envelope codex Stop)
	[ "$status" -eq 0 ]
	[ "$(calls)" = "done" ]
}

@test "missing claude-status-update is a silent no-op" {
	export TMUX_OG_CSU="$BATS_TEST_TMPDIR/nope"
	fire codex Stop
	[ ! -f "$CSU_LOG" ]
}
