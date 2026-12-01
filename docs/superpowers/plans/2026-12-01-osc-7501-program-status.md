# OSC 7501 program status for agent panes (#1348)

Upstream tmux `434ab3a2` (in our pin `ce276a1`): a pane program reports
`OSC 7501 ; state=<s>[:app=<name>][:msg=<base64>] ST`. `s` is one of `idle`,
`working`, `done`, `blocked`, `error`, `clear`; `clear` unsets state, name and
message. tmux exposes `#{pane_program_state}`, `#{pane_program_name}`,
`#{pane_program_message}` (empty when unset). A pane's OSC 133;A (shell prompt)
and RIS also clear it. Unknown states and keys are ignored (older tmux ignores
the whole OSC).

## Mapping (agent state file value to OSC 7501 state)

| state file / `claude-status-update` state | OSC 7501 |
|---|---|
| processing, compacting | working |
| idle | idle |
| done | done |
| waiting, denied | blocked |
| error | error |
| clear | clear |

`app=agent` on every non-clear emit (non-Claude engines route through `claude-status-update` too); no `msg` (state files stay the carrier). Interrupt/prune/reap callers pass `clear`, so an interrupted pane gets `clear`, not `idle`: deliberate, documented.

## Steps

1. `scripts/lib-claude.sh` `claude_progress_emit`: build the OSC 7501 sequence
   from the mapping and write it in the **same** tty write as the existing
   OSC 9;4 (no extra fork: one `display-message`, one write). OSC 9;4 behaviour
   is unchanged (processing/compacting set, everything else clears).
2. `scripts/claude-status-update.sh` (~line 695): pass the real `$state` for every
   state instead of `clear` for non-processing ones; the helper maps it. The
   `clear` callers (reap, prompt clear, sweep) already pass `clear`.
3. Tests. `tests/claude-progress.bats`: update the csu tests (`done` now emits
   `done`; add idle/waiting/denied/error/compacting). Add a scratch-server test
   that runs the real `claude_progress_emit` against a `cat` pane for every csu
   state and asserts `#{pane_program_state}` (polled up to a short deadline, tmux
   parses pane output asynchronously) matches the mapping table, plus `app`, and
   that clear empties it. Isolation: own `TMUX_TMPDIR`, `-L` socket,
   `XDG_DATA_HOME`, `CLAUDE_STATUS_DIR`; a PATH `tmux` shim execing the pinned
   binary with `-L "$SOCKET"` (pattern: `tests/pane-shell-prompt.bats` setup) so
   the library's bare `tmux` reaches the scratch server. Add `(mkTmux pkgs)` to
   `claude-progress-tests` `nativeBuildInputs` (flake.nix ~599; pinned build, not
   `pkgs.tmux`, not the wrapped config) and export no skip: an empty state after
   an emit fails the test (tmux expands unknown formats to empty, and `#{version}`
   is `next-3.9`, so no version gate can detect the feature). Also assert OSC 9;4
   still goes out unchanged (pane `#{pane_pb_state}`), and that the emitter stays
   silent when tmux is unavailable.
4. Consumers: none switched. `read_pane_state` layers staleness, interrupt
   detection and the dead-agent floor on top of the file state, and the state
   files must serve older servers, the bridge and pickers, so
   `#{pane_program_state}` is not behaviour-identical to any current reader.
   Document that in `docs/agents/agent-state.md` (mapping, emit point, the
   133;A auto-clear, why no consumer is switched). The OSC `?` query is not used.
5. PR notes the follow-up: `picker/remotebridge` forwarding OSC 7501 to mirrors.

## Gate

`nix build .#default`, `nix flake check`, `nix build .#lint`.
