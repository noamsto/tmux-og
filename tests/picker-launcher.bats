#!/usr/bin/env bats
# The picker popup can't be resized after creation, so its height is chosen at
# launch from @picker_layout: list-only opens shorter (#286). tmux is faked on
# PATH; @picker_generate@ (a Nix build placeholder) is stubbed to a marker.

bats_require_minimum_version 1.5.0

setup() {
	FAKEBIN="$BATS_TEST_TMPDIR/bin"
	mkdir -p "$FAKEBIN"
	export ARGS_LOG="$BATS_TEST_TMPDIR/popup-args"

	# Fake tmux: the pickers read border colour, layout and (for the session
	# picker) the host window id in one `display -p`, the worktree picker also
	# the session id ($FAKE_SESSION_ID); the wall still uses
	# `show -gv`; both report $FAKE_LAYOUT. display-popup records its argv and
	# exits $FAKE_POPUP_RC; list-windows reports $FAKE_WINDOWS, the window ids
	# that still exist after the popup closes. /bin/sh, not /usr/bin/env bash —
	# the nix check sandbox has no /usr/bin/env.
	cat >"$FAKEBIN/tmux" <<-'EOF'
		#!/bin/sh
		case "$1" in
		display)
			case "$*" in
			*session_id*) printf '%s\n' "#7f849c|${FAKE_LAYOUT:-}|${FAKE_HOST_WINDOW:-}|${FAKE_SESSION_ID:-}" ;;
			*window_id*) printf '%s\n' "#7f849c|${FAKE_LAYOUT:-}|${FAKE_HOST_WINDOW:-}" ;;
			*) printf '%s\n' "#7f849c|${FAKE_LAYOUT:-}" ;;
			esac
			exit 0 ;;
		show) [ "$3" = "@picker_layout" ] && printf '%s\n' "${FAKE_LAYOUT:-}"; exit 0 ;;
		list-windows) printf '%s\n' "${FAKE_WINDOWS:-}"; exit 0 ;;
		display-popup) printf '%s\n' "$*" >"$ARGS_LOG"; exit "${FAKE_POPUP_RC:-0}" ;;
		esac
		exit 0
	EOF
	chmod +x "$FAKEBIN/tmux"
	export PATH="$FAKEBIN:$PATH"
}

# @picker_generate@ is a Nix build placeholder; stub it so the raw script runs.
mk_launcher() {
	local out="$BATS_TEST_TMPDIR/$1"
	sed 's|@picker_generate@|picker-gen|g; s|@projects_config@|/reg.json|g; s|@remote_open@|/ro|g' "scripts/$1" >"$out"
	chmod +x "$out"
	printf '%s' "$out"
}

height_of() { sed -n 's/.*-h \([0-9]*%\).*/\1/p' "$ARGS_LOG"; }
width_of() { sed -n 's/.*-w \([0-9]*%\).*/\1/p' "$ARGS_LOG"; }

@test "session picker: list layout opens the short popup" {
	launcher="$(mk_launcher tmux-session-picker.sh)"
	FAKE_LAYOUT=list bash "$launcher"
	[ "$(height_of)" = "60%" ]
}

@test "session picker: preview layout keeps the tall popup" {
	launcher="$(mk_launcher tmux-session-picker.sh)"
	FAKE_LAYOUT=preview bash "$launcher"
	[ "$(height_of)" = "85%" ]
}

@test "session picker: unset layout defaults tall" {
	launcher="$(mk_launcher tmux-session-picker.sh)"
	bash "$launcher"
	[ "$(height_of)" = "85%" ]
}

@test "window picker: list layout opens the short popup" {
	launcher="$(mk_launcher tmux-window-picker.sh)"
	FAKE_LAYOUT=list bash "$launcher"
	[ "$(height_of)" = "60%" ]
}

@test "window picker: preview layout keeps the tall popup" {
	launcher="$(mk_launcher tmux-window-picker.sh)"
	FAKE_LAYOUT=preview bash "$launcher"
	[ "$(height_of)" = "85%" ]
}

@test "window wall: ignores list layout, opens fixed geometry" {
	launcher="$(mk_launcher tmux-window-wall.sh)"
	FAKE_LAYOUT=list bash "$launcher"
	[ "$(width_of)" = "100%" ]
	[ "$(height_of)" = "100%" ]
}

@test "window wall: ignores preview layout, opens fixed geometry" {
	launcher="$(mk_launcher tmux-window-wall.sh)"
	FAKE_LAYOUT=preview bash "$launcher"
	[ "$(width_of)" = "100%" ]
	[ "$(height_of)" = "100%" ]
}

# #884: the picker killing the session it was opened from destroys the popup's
# host window and display-popup exits 129. The launcher suppresses that — but
# only when the host window is really gone, so a genuine picker failure still
# reaches run-shell.
@test "session picker: a display-popup exit with the host window gone exits 0" {
	launcher="$(mk_launcher tmux-session-picker.sh)"
	run env FAKE_POPUP_RC=129 FAKE_HOST_WINDOW='@1' FAKE_WINDOWS='@2' bash "$launcher" --client foo
	[ "$status" -eq 0 ]
}

@test "session picker: a genuine picker failure still exits non-zero" {
	launcher="$(mk_launcher tmux-session-picker.sh)"
	run env FAKE_POPUP_RC=4 FAKE_HOST_WINDOW='@1' FAKE_WINDOWS='@1' bash "$launcher" --client foo
	[ "$status" -eq 4 ]
}

@test "session picker: without --client no exit is suppressed" {
	launcher="$(mk_launcher tmux-session-picker.sh)"
	run env FAKE_POPUP_RC=129 FAKE_HOST_WINDOW='@1' FAKE_WINDOWS='@2' bash "$launcher"
	[ "$status" -eq 129 ]
}

# #887: same guard for the window picker — killing the window the popup lives in
# destroys the float and display-popup exits 129. Suppress it only when the host
# window is really gone.
@test "window picker: a display-popup exit with the host window gone exits 0" {
	launcher="$(mk_launcher tmux-window-picker.sh)"
	run env FAKE_POPUP_RC=129 FAKE_HOST_WINDOW='@1' FAKE_WINDOWS='@2' bash "$launcher" --client foo
	[ "$status" -eq 0 ]
}

@test "window picker: a genuine picker failure still exits non-zero" {
	launcher="$(mk_launcher tmux-window-picker.sh)"
	run env FAKE_POPUP_RC=4 FAKE_HOST_WINDOW='@1' FAKE_WINDOWS='@1' bash "$launcher" --client foo
	[ "$status" -eq 4 ]
}

@test "window picker: without --client no exit is suppressed" {
	launcher="$(mk_launcher tmux-window-picker.sh)"
	run env FAKE_POPUP_RC=129 FAKE_HOST_WINDOW='@1' FAKE_WINDOWS='@2' bash "$launcher"
	[ "$status" -eq 129 ]
}

@test "session picker: --client foo pins the popup's client and window" {
	launcher="$(mk_launcher tmux-session-picker.sh)"
	bash "$launcher" --client foo
	grep -Eq -- '(^| )-c foo( |$)' "$ARGS_LOG"
	grep -Eq -- '(^| )-t foo:( |$)' "$ARGS_LOG"
}

@test "session picker: no --client logs no -c or -t" {
	launcher="$(mk_launcher tmux-session-picker.sh)"
	bash "$launcher"
	run ! grep -Eq -- '(^| )-c ' "$ARGS_LOG"
	run ! grep -Eq -- '(^| )-t ' "$ARGS_LOG"
}

@test "session picker: --current bar sets the popup's env" {
	launcher="$(mk_launcher tmux-session-picker.sh)"
	bash "$launcher" --current bar
	grep -Eq -- '(^| )-e OG_PICKER_CURRENT_SESSION=bar( |$)' "$ARGS_LOG"
}

@test "session picker: --client foo --current bar sets both" {
	launcher="$(mk_launcher tmux-session-picker.sh)"
	bash "$launcher" --client foo --current bar
	grep -Eq -- '(^| )-c foo( |$)' "$ARGS_LOG"
	grep -Eq -- '(^| )-t foo:( |$)' "$ARGS_LOG"
	grep -Eq -- '(^| )-e OG_PICKER_CURRENT_SESSION=bar( |$)' "$ARGS_LOG"
}

@test "session picker: no --current logs no -e OG_PICKER_CURRENT_SESSION" {
	launcher="$(mk_launcher tmux-session-picker.sh)"
	bash "$launcher"
	run ! grep -Eq -- '(^| )-e OG_PICKER_CURRENT_SESSION' "$ARGS_LOG"
}

@test "window picker: --client foo --agent pins the client and still reaches --agent" {
	launcher="$(mk_launcher tmux-window-picker.sh)"
	bash "$launcher" --client foo --agent
	grep -Eq -- '(^| )-c foo( |$)' "$ARGS_LOG"
	grep -Eq -- '(^| )-t foo:( |$)' "$ARGS_LOG"
	grep -q -- '--agent' "$ARGS_LOG"
}

@test "scratchpad: --client foo pins the client and still treats sess as the session" {
	launcher="$(mk_launcher tmux-scratchpad.sh)"
	bash "$launcher" --client foo sess
	grep -Eq -- '(^| )-c foo( |$)' "$ARGS_LOG"
	grep -Eq -- '(^| )-t foo:( |$)' "$ARGS_LOG"
	grep -F -- 'scratch: sess' "$ARGS_LOG"
	# the shape of the quoting is printf %q's business (a benign name needs
	# none) -- assert the session reaches --attach, not how it was quoted
	grep -Eq -- '--attach ([^ ]*)?sess' "$ARGS_LOG"
}

# display-popup -E hands its argument to a shell, and on a bridged session the
# name comes from the remote host, so a "'" in it used to close the quoting and
# execute the remainder. The popup command must carry it as one inert word.
@test "scratchpad: a session name with shell metacharacters cannot break out" {
	launcher="$(mk_launcher tmux-scratchpad.sh)"
	evil="x'; touch $BATS_TEST_TMPDIR/pwned; echo '"
	bash "$launcher" --client foo "$evil"
	[ ! -e "$BATS_TEST_TMPDIR/pwned" ]

	# -E hands the command to a shell, so run it that way too: the payload must
	# not fire, and the name must arrive as one argument. Standing in for the
	# launcher (the command names it) is a recorder that just echoes its $2.
	popup_cmd=$(sed -n 's/.* -S fg= //p' "$ARGS_LOG")
	cat >"$BATS_TEST_TMPDIR/tmux-scratchpad.sh" <<-'EOF'
		#!/bin/sh
		printf '%s\n' "$2" >"$SEEN"
	EOF
	chmod +x "$BATS_TEST_TMPDIR/tmux-scratchpad.sh"
	SEEN="$BATS_TEST_TMPDIR/seen" sh -c "$popup_cmd"
	[ ! -e "$BATS_TEST_TMPDIR/pwned" ]
	[ "$(cat "$BATS_TEST_TMPDIR/seen")" = "$evil" ]
}

@test "window picker: --current @3 sets the popup's env" {
	launcher="$(mk_launcher tmux-window-picker.sh)"
	bash "$launcher" --client foo --current @3 --agent
	grep -Eq -- '(^| )-e OG_PICKER_CURRENT_WINDOW=@3( |$)' "$ARGS_LOG"
	grep -q -- '--agent' "$ARGS_LOG"
}

@test "window picker: no --current logs no -e OG_PICKER_CURRENT_WINDOW" {
	launcher="$(mk_launcher tmux-window-picker.sh)"
	bash "$launcher"
	run ! grep -Eq -- '(^| )-e OG_PICKER_CURRENT_WINDOW' "$ARGS_LOG"
}

@test "link picker: the origin pane reaches the popup's env" {
	launcher="$(mk_launcher tmux-link-picker.sh)"
	TMUX_PANE=%7 bash "$launcher"
	grep -Eq -- '(^| )-e OG_PICKER_ORIGIN_PANE=%7( |$)' "$ARGS_LOG"
}

@test "link picker: no origin pane exits 1 without opening a popup" {
	launcher="$(mk_launcher tmux-link-picker.sh)"
	run env -u TMUX_PANE bash "$launcher"
	[ "$status" -eq 1 ]
	[ ! -e "$ARGS_LOG" ]
}

@test "worktree picker: opens the worktree TUI with the title" {
	launcher="$(mk_launcher tmux-worktree-picker.sh)"
	bash "$launcher"
	grep -q -- '--tui --worktrees' "$ARGS_LOG"
	grep -qF -- '-T  Worktrees ' "$ARGS_LOG"
}

@test "worktree picker: --client and --current reach the popup" {
	launcher="$(mk_launcher tmux-worktree-picker.sh)"
	bash "$launcher" --client foo --current '$3'
	grep -Eq -- '(^| )-c foo( |$)' "$ARGS_LOG"
	grep -Eq -- '(^| )-t foo:( |$)' "$ARGS_LOG"
	grep -Eq -- '(^| )-e OG_PICKER_CLIENT=foo( |$)' "$ARGS_LOG"
	# shellcheck disable=SC2016 # $3 is the literal session id
	grep -Fq -- '-e OG_PICKER_CURRENT_SESSION=$3' "$ARGS_LOG"
}

@test "worktree picker: no --client, --current or display session id logs neither -e" {
	launcher="$(mk_launcher tmux-worktree-picker.sh)"
	bash "$launcher"
	run ! grep -Eq -- '(^| )-e OG_PICKER_(CLIENT|CURRENT_SESSION)' "$ARGS_LOG"
}

@test "worktree picker: no --current takes the session id from display" {
	launcher="$(mk_launcher tmux-worktree-picker.sh)"
	FAKE_SESSION_ID='$7' bash "$launcher"
	# shellcheck disable=SC2016 # $7 is the literal session id
	grep -Eq -- '(^| )-e OG_PICKER_CURRENT_SESSION=\$7( |$)' "$ARGS_LOG"
}

@test "worktree picker: --client reads the session id of that client" {
	launcher="$(mk_launcher tmux-worktree-picker.sh)"
	FAKE_SESSION_ID='$7' FAKE_HOST_WINDOW='@2' bash "$launcher" --client foo
	# shellcheck disable=SC2016 # $7 is the literal session id
	grep -Eq -- '(^| )-e OG_PICKER_CURRENT_SESSION=\$7( |$)' "$ARGS_LOG"
	grep -Eq -- '(^| )-t foo:( |$)' "$ARGS_LOG"
}

@test "worktree picker: an explicit --current wins over display" {
	launcher="$(mk_launcher tmux-worktree-picker.sh)"
	FAKE_SESSION_ID='$7' bash "$launcher" --current '$3'
	# shellcheck disable=SC2016 # $3 is the literal session id
	grep -Fq -- '-e OG_PICKER_CURRENT_SESSION=$3' "$ARGS_LOG"
	# shellcheck disable=SC2016 # $7 is the literal session id
	run ! grep -Fq -- 'OG_PICKER_CURRENT_SESSION=$7' "$ARGS_LOG"
}

@test "worktree picker: a malformed display session id passes no -e" {
	launcher="$(mk_launcher tmux-worktree-picker.sh)"
	# shellcheck disable=SC2016 # literal session ids, never expanded
	for sid in '7' '$7x' '$' '$7 -e X=1' '$(evil)'; do
		FAKE_SESSION_ID="$sid" bash "$launcher"
		run ! grep -Fq -- 'OG_PICKER_CURRENT_SESSION' "$ARGS_LOG"
	done
}

@test "worktree picker: substituted registry and og-remote-open are pinned" {
	launcher="$(mk_launcher tmux-worktree-picker.sh)"
	bash "$launcher"
	grep -Eq -- '(^| )-e TMUX_OG_PROJECTS=/reg.json( |$)' "$ARGS_LOG"
	grep -Eq -- '(^| )-e OG_PICKER_REMOTE_OPEN=/ro( |$)' "$ARGS_LOG"
}

@test "worktree picker: unsubstituted placeholders pin nothing" {
	launcher="$BATS_TEST_TMPDIR/raw-worktree-picker.sh"
	sed 's|@picker_generate@|picker-gen|g' scripts/tmux-worktree-picker.sh >"$launcher"
	bash "$launcher"
	run ! grep -Eq -- '(^| )-e (TMUX_OG_PROJECTS|OG_PICKER_REMOTE_OPEN)' "$ARGS_LOG"
}

@test "worktree picker: a display-popup exit with the host window gone exits 0" {
	launcher="$(mk_launcher tmux-worktree-picker.sh)"
	run env FAKE_POPUP_RC=129 FAKE_HOST_WINDOW='@1' FAKE_WINDOWS='@2' bash "$launcher" --client foo
	[ "$status" -eq 0 ]
}

@test "worktree picker: a genuine picker failure still exits non-zero" {
	launcher="$(mk_launcher tmux-worktree-picker.sh)"
	run env FAKE_POPUP_RC=4 FAKE_HOST_WINDOW='@1' FAKE_WINDOWS='@1' bash "$launcher" --client foo
	[ "$status" -eq 4 ]
}
