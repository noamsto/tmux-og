# Mirrored tool floats keep focus on Ctrl-hjkl (#1436)

## Findings

- The local renderer of a remote float IS a floating pane locally
  (`floatgeom.go` creates it with `new-pane`), so `pane_floating_flag` is 1
  there; only the `@og_tool_float` marker is missing, so the bind falls through
  to `tmux-smart-nav` and exits the tool.
- `list-panes -s` (the `agentStatusFormat` poll and `%*` subscription) covers
  float panes. `stamp` skips a row whose remote pane has no local mapping yet,
  and `flush` has already cleared `pending`; the registry generation only moves
  on mirror-window add/remove, not on a float renderer. The remote value never
  changes again, so without a retry the stamp waits for the 30s backstop.
- A tool float opened through the mirror's own bind (`tool` ctl verb,
  `floatToolCommand`) is created on the remote WITHOUT `@og_tool_float` (only
  `@pane_label`). Floats opened by the remote's own binds carry it (mkFloat).

## Steps

1. `agentstatus.go`: append `#{@og_tool_float}` to `agentStatusFormat` before the
   free-form task (`agentStatusFields` 12 -> 13, task moves to field 12);
   `paneStatus.toolFloat bool` set only for the exact value `1`;
   `bridgePaneOptions` gains `@bridge_tool_float` (value `1`, else unset).
   `agentstatus_test.go`: parser (`1` kept; `yes`, `0`, `1 ` dropped), stamp/unset
   through `stampPaneOptions`, fixtures for the new field count. Format reduces
   the value to a bit at the source: `#{?#{==:#{@og_tool_float},1},1,}`.
   Bounded retry: `stamp` records rows with no local mapping; `flush` re-queues
   them into `pending` for at most ~2s per pane (then drops to the backstop).
   Go test: queue a row, flush with no mapping, add the mapping, flush again,
   expect `@bridge_tool_float 1`; a never-mapped pane stops retrying.
2. `ctl.go`: `floatToolCommand` create branch also runs
   `set -p -t <win> @og_tool_float 1` (the remote's own marker, so a tool opened
   from a mirror is marked on the remote exactly as a local press marks it);
   replace the "does not stamp" comment; update the ctl_test expectations.
3. `config/tmux.conf.tmpl` (the gate lives there, not in keys.go) and `config/tmux.conf.reference.nix`
   (byte-identical): gate becomes
   `#{&&:#{pane_floating_flag},#{||:#{@og_tool_float},#{@bridge_tool_float}}}`
   (zero forks).
4. `tests/tool-float-nav-live.bats`: a float carrying only
   `@bridge_tool_float 1` keeps focus on C-h/l/j/k; red on origin/main.
5. Docs: `floats.md` drops the mirror limitation; `bridge-shipped-state.md`
   documents `@bridge_tool_float`.

## Gates

`cd picker && go test -race ./...`, `nix build .#default`, `nix flake check`,
`nix build .#lint`.

PR notes: ctl.go change is code, not only comment; keys.go needs no change; `prdash-handoff` floats stay unmarked (one-shots, state why); red run is the bats test against origin/main's built conf.
