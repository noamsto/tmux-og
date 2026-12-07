# Sidebar: decorated dispatcher card, pinned first (#1470)

## Design

Key on the **pane** option `@crew_role` (`super|dispatcher|overseer`), not `@crew_name`/`@crew_color`
(the launcher stamps those once on the window and a pane move loses them; there is no model stamp).

**Stamp.** The client-independent sweep (`tmux-update-icons`, `arm_agent_detect force`, every 5 s,
already `list-panes -a`) reads `#{s/[|]/ /:@crew_role}` per pane (launcher-written, so '|'-wrapped like its neighbours) and writes two
tmux-og-owned window options, non-mirror windows only, only on change:

- `@window_dispatcher_role` = the first role found in the window (`super` > `dispatcher` > `overseer`), else unset.
- `@window_dispatcher_label` = `<glyph> <role>`: `◆ super`, `◇ dispatcher`, `◈ overseer` (plain Unicode, width 1).

Never writes `@crew_*`. A role change forces a sidebar redraw via the existing reflow request.

**Card.** Reuses the crew anatomy (#1460/#1466) with the dispatcher's slots filled:

```
╭─ ◆ super ─ opus·std ──── 1 ─╮   top-left: role label (own colour) + dim model·tier; top-right: index
│ ● 5 agents · 1 blocked · c… │   line 1: icons, then @crew_summary (existing summary slot)
│ <window title>              │   line 2: title (wraps on a tall pane as today)
╰─ <repo> ──────────── 3m ────╯   bottom-left: repo[@host]; bottom-right: age
```

- Codename slot: local arm becomes `#{||:#{&&:@window_has_agent,@crew_name},@window_dispatcher_role}`; the name text is
  `@window_dispatcher_label` when the role is set, else `@crew_name`. A mirror still reads `@bridge_crew_name`.
- Frame and label colour: new status role `@og_c_dispatcher` (`StatusDispatcher`, lavender, with a light-theme value, added to
  `picker/palette/palette.go` `StatusRoles` and its tests; `tmux-apply-theme-colors.sh` stamps every role, so no script edit).
  The label's colour chain puts it ahead of `@crew_color` when the role is set. Workers stamp `colourNNN` values, so no collision. It is first in the window arm of the
  frame chain, so it also beats the launcher's stale `@crew_color`.
- Status row: the existing `crewSummaryOpt` already replaces gauge/word/AC; `crewAny` (which already includes the summary) additionally becomes true when the role is set — the only new case is a role with no summary yet —
  so a dispatcher with no summary yet still takes the crew card (icons only on line 1).
- Repo: the dispatcher card uses `@crew_repo` when present, else falls back to the non-worker rule (`crewRepoName`/session path).
- Model: rendered from `@crew_model_short`/`@crew_tier` through the existing model·tier slot. **No model stamp exists on
  the dispatcher window; that is a launcher change** (dispatcher repo) — noted as a follow-up in the PR body.
- Host when remote: a placed mirror keeps the existing bottom-left `@host`. A mirror's own role stamp is out of scope.
- Narrow widths: unchanged drop order (model·tier before the name clips, summary clipped by the row clip).
- Perf: adds ~3 expansions per window; `TestSideStatusRowExpansionBudget` re-measured and its limits adjusted only if exceeded.

**Pin.** New script `tmux-pin-dispatcher <session>`; runs under a `mkdir` lock, no-op unless
`@og_pin_dispatcher` is not `off` (global opt-out; the cheap answer to "user moved it on purpose"). It finds the session's
first non-mirror window carrying `@window_dispatcher_role`; if it is not at the first index it runs
`tmux move-window -b -s <@dispatcher> -t <@first-window>` (ids, never indices; `renumber-windows` closes the gap). Idempotent,
so the hooks its own move fires re-enter as no-ops. With two dispatcher-role windows the gate stays non-empty and the script no-ops after pinning the first; accepted, documented.

Triggers, gated in-process (no fork unless misordered): `after-new-window`, `window-linked`, `window-unlinked`, `after-swap-window` (swap fires none of the first three; move-window fires the link hooks) run
`if -F '#{W:#{?#{&&:#{@window_dispatcher_role},#{!=:#{window_index},#{base-index}}},x,}}' run-shell -b "<pin> #{q:session_id}"`; with `renumber-windows` off the first index may differ from `base-index`, so the script is then a cheap no-op on each event (accepted, documented) (non-empty only when
a stamped dispatcher window is not first). The sweep calls the script directly after stamping a role (covers a pane move
that creates the window before the stamp exists).

## Files

- `generator/render/sidebar.go`, `sidebar_crew.go`: codename gate/text, frame chain, `crewAny`, worker-repo gate.
- `config/tmux.conf.reference.nix`: mirror of the row/pieces, the four gated hooks and their `set-hook -gu` clears (flake diffs generated conf against it).
- `config/tmux.conf.nix`: add `tmux-pin-dispatcher` to `scriptNames` and `ogInternal` (else `ogPartitionOk` fails at eval); `@pin_dispatcher@` store-path placeholder in `mkScriptIcons`.
- `generator/paths/paths.go`: add `tmux-pin-dispatcher` to `RequiredScripts` (else the template's `index .Paths.Scripts` renders empty silently).
- `picker/palette/palette.go` + `palette_test.go`: `dispatcher` status role.
- `scripts/tmux-update-icons.sh`: role column + two stamps + pin call via `PIN_BIN="${PIN_BIN:-@pin_dispatcher@}"` (skipped while unsubstituted).
- `scripts/tmux-pin-dispatcher.sh` (new), `config/tmux.conf.tmpl` (4 gated hooks at explicit index `[50]`: `after-new-window[50]`, `window-linked[50]`, `window-unlinked[50]`, `after-swap-window[50]`, set below the `-gu` block; add bare `set-hook -gu after-swap-window` to the clear block; [0]/[10]/[30]/[60] belong to reflow/reconcile/float, never replaced), `flake.nix` (bats checks for pin-dispatcher.bats and update-icons use `scriptsSrc (coreScripts ++ ["tmux-pin-dispatcher.sh"])`, not a `coreScripts` edit).
- Tests: `generator/render/sidebar_dispatcher_test.go` (+ `testdata/sidebar-dispatcher-card.txt` golden),
  `tests/pin-dispatcher.bats` (live, scratch server per CLAUDE.md), `tests/update-icons-dispatcher.bats` (append stamp cases to the existing file; `OG_TICK_SWEEP=1` plus stub `PIN_BIN`).
- Docs: `docs/agents/scripts.md` (new row + update-icons row), `docs/agents/status-bar.md` (card), `docs/agents/agent-state.md`, `docs/agents/performance.md` (hook gates).

## Steps

- [ ] **Step 1: failing Go tests** — `sidebar_dispatcher_test.go`: fixture window 0 with `@window_dispatcher_role/label`, summary,
  model; super and plain dispatcher; widths 40 and 22; assert top-left label, summary row, frame colour `@og_c_dispatcher`,
  every row `width-1` cells; golden file. Run `cd generator && go test ./render/ -run Dispatcher` → FAIL.
- [ ] **Step 2: renderer** — edit `sidebar.go`/`sidebar_crew.go` as above, mirror in `config/tmux.conf.reference.nix`.
  `go test ./render/...` → PASS incl. budget test and reference-parity tests.
- [ ] **Step 3: palette role** — add `StatusDispatcher` to `picker/palette/palette.go` + `StatusRoles`, update `palette_test.go` tables; `cd picker && go test ./palette/...` → PASS.
- [ ] **Step 4: failing bats `pin-dispatcher.bats`** — loads the real generated config like `client-theme.bats` (`TMUX_CONF`, `TMUX_BIN` set by the flake check) so the hooks, not manual calls, do the move; polls for it. The test sets what the launcher really writes — pane option `@crew_role super` — and waits for the sweep to stamp `@window_dispatcher_role` (so it stays valid once Step 6's sweep derives and clears the stamp). Scratch server (`-L`, private `TMUX_TMPDIR`, `CLAUDE_STATUS_DIR`,
  `XDG_DATA_HOME`); dispatcher window stamped with `@window_dispatcher_role`; (a) add 3 worker windows, (b) kill one with
  `renumber-windows on`, (c) `move-window` another before it, (c2) `swap-window` it away, (d) `@og_pin_dispatcher off` leaves it alone; assert the
  dispatcher window id is index `base-index` each time. Run → FAIL.
- [ ] **Step 5: `tmux-pin-dispatcher.sh` + hooks + flake/`tmux.conf.nix`/reference.nix/`paths.go` wiring** (also `cd generator && go test ./paths/... .`) — Step 5 checks only shellcheck, the paths tests and that `nix build .#default` evaluates; `pin-dispatcher.bats` cannot pass before Step 6 supplies the stamp → `shellcheck` clean (bats goes green at Step 6).
- [ ] **Step 6 — `pin-dispatcher.bats` → PASS here: sweep stamps** — `tmux-update-icons.sh` role column/stamps/pin call; stamp cases in `update-icons-dispatcher.bats`
  (super, dispatcher, role removed clears, mirror skipped). → PASS; `shellcheck`, `shfmt`.
- [ ] **Step 7: docs** updated (all four docs above).
- [ ] **Step 8: gates** — `nix build .#default --accept-flake-config`, `nix build .#lint --accept-flake-config`,
  `nix flake check --no-build`; capture the sidebar text of the dispatcher card for the PR body.

## Acceptance

- Golden/unit tests (super, plain dispatcher, narrow, wide) → Step 1/2 `go test`.
- Live bats (new workers, close with renumber, move-before) → Step 4/5.
- Build/lint/flake check exit 0, shellcheck clean → Step 8.
- Text capture of the card in the PR body → Step 8 (rendered via the Go fixture).
