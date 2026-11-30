#!/usr/bin/env bash
# hookyard handler for the Codex and Cursor status hooks: reads the hookyard
# envelope on stdin and maps (engine, native_event) to claude-status-update.
# Stdout and stderr stay empty and the exit is always 0: both engines parse hook
# stdout (Cursor injects it into the model's context, Codex flags non-JSON as a
# failed hook), and a failed status update must never block the agent.
set -uo pipefail

csu=${TMUX_OG_CSU:-}
[[ -n $csu ]] || csu=$(command -v claude-status-update 2>/dev/null || true)
[[ -n $csu && -x $csu ]] || exit 0

jq_bin=${TMUX_OG_JQ:-}
[[ -n $jq_bin ]] || jq_bin=$(command -v jq 2>/dev/null || true)
[[ -n $jq_bin && -x $jq_bin ]] || exit 0

input=$(cat) || exit 0
engine="" event="" source=""
{
	IFS= read -r engine
	IFS= read -r event
	IFS= read -r source
} < <("$jq_bin" -r '.engine // "", .native_event // "", (.native.source? // "" | tostring)' <<<"$input" 2>/dev/null)

# Hookyard may report a canonical event or an engine-prefixed native one.
event=${event#*:}

csu_run() {
	"$csu" "$@" >/dev/null 2>&1 || true
}

case $engine in
codex)
	case $event in
	SessionStart | session_start)
		# clear/compact re-fire SessionStart mid-session; idle would clobber the live state.
		[[ -z $source || $source == startup || $source == resume ]] || exit 0
		csu_run cleanup
		csu_run idle
		;;
	UserPromptSubmit | prompt_submit) csu_run processing --force ;;
	PreToolUse | PostToolUse | pre_tool | post_tool | PostCompact) csu_run processing ;;
	PermissionRequest) csu_run waiting ;;
	Stop | turn_end) csu_run "done" ;;
	PreCompact | pre_compact) csu_run compacting ;;
	esac
	;;
cursor)
	case $event in
	sessionStart | session_start)
		csu_run cleanup
		csu_run idle
		;;
	beforeSubmitPrompt | prompt_submit) csu_run processing --force ;;
	preToolUse | postToolUse | postToolUseFailure | subagentStart | pre_tool | post_tool) csu_run processing ;;
	preCompact | pre_compact) csu_run compacting ;;
	stop | turn_end) csu_run "done" ;;
	esac
	;;
esac
exit 0
