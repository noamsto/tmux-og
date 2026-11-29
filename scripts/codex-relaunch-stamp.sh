#!/usr/bin/env bash
# Codex SessionStart hook: stamp this pane's @remux_relaunch so tmux-remux resumes
# the Codex session (not a bare shell) on restore. Reads the hook's JSON payload
# from stdin (session_id) and the pane from $TMUX_PANE. No-ops outside tmux.
# stdin is either the raw payload or a hookyard envelope; the envelope carries
# the payload under "native", so that scope is searched first.
#
# Note: in the interactive TUI this hook fires only after the first user turn
# completes, so the stamp lags pane creation — acceptable (nothing to resume
# before then).
set -euo pipefail

[[ -n ${TMUX_PANE:-} ]] || exit 0
command -v tmux >/dev/null 2>&1 || exit 0

# Fork-free slurp + regex (no jq dependency), mirroring the transcript_path
# parse in claude-plugin/scripts/status.sh.
input=""
IFS= read -r -d '' input || true
scope=$input
[[ $input == *'"native"'* ]] && scope=${input#*'"native"'}

# SessionStart also fires for clear/compact/fork, where the id is not the
# resumable session; hookyard has no matcher, so the old matcher is applied here.
if [[ $scope =~ \"source\"[[:space:]]*:[[:space:]]*\"([^\"]*)\" ]]; then
	[[ ${BASH_REMATCH[1]} == startup || ${BASH_REMATCH[1]} == resume ]] || exit 0
fi

session_id=""
if [[ $scope =~ \"session_id\"[[:space:]]*:[[:space:]]*\"([^\"]*)\" ]]; then
	session_id="${BASH_REMATCH[1]}"
elif [[ $input =~ \"session_id\"[[:space:]]*:[[:space:]]*\"([^\"]*)\" ]]; then
	session_id="${BASH_REMATCH[1]}"
fi

[[ -n $session_id ]] || exit 0
# @remux_relaunch is exec'd verbatim via /bin/sh -c by tmux-remux on a future
# restore, so a session id carrying shell metacharacters (spaces, ;, $,
# backticks) must never reach it. Codex's own ids are UUIDs in practice;
# reject anything else rather than stamp an exploitable command.
[[ $session_id =~ ^[A-Za-z0-9._-]+$ ]] || exit 0
tmux set-option -p -t "$TMUX_PANE" @remux_relaunch "codex resume $session_id"
