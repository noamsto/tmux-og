# Plan: session picker host scope on the left (#1388)

Facts established by reading the code:
- The "Sessions" frame title is tmux popup chrome (`scripts/tmux-session-picker.sh` `display-popup -T`), not picker output, so the scope cannot ride in it. The scope goes in a chip leading the search row.
- `collectRemoteItems` / `cachedRemoteSessionRows` already omit sessions that have a live mirror (`bridgeSessionPresent`). The `(mirrored)` rows come only from the synthesis loop in `scopedItems` (`m.mirrors`), and they duplicate the local mirror rows already listed above. The synthesis is dropped only in scopeHost; scopeAll keeps one `(mirrored)` row per mirrored session as its remote-kill/switch action surface.
- Local rows are built in one builder (`picker/tui.go` ~3150-3345) whose `maxName` / `hostCol` are local variables; the scoped list has no column header row in session mode.
- `remoteSessionID` / `remoteSessionCreated` on real child rows are set directly in `collectRemoteItems`. Only the synthesized mirror rows took them from `block[0]`, so removing them removes that dependency.
- Host row flags drive Enter (needs-auth runs og-remote-auth, no-server starts one, unreachable opens default), so a host row in a non-OK state must stay selectable.

## File list
- `picker/render_list.go`: replace `withScopeBadge` with a leading scope chip in `renderSearch`.
- `picker/tui.go`: `scopedItems` rework (drop mirror synthesis, scopeHost flat layout), `listItem` fields (`remoteNote`, `remoteDim`, `remoteHostOK`, `nameW`, `hostW`), set `nameW`/`hostW` on the column-header item, keep `remoteMirrorTarget` for scopeAll.
- `picker/remote.go`: `remoteSessionRowItem` / `remoteHostRowItem` record note and dim; `remoteHostRowForState` sets `remoteHostOK`; add `remoteDividerItem(opts, label)` generalising `remoteHeaderItem`.
- `picker/scope_test.go`, `picker/render_list_test.go`, `picker/tui_test.go`: update and extend.
- `docs/agents/picker.md`: rewrite the Tab host scope bullets (#733, #1099, window mode).
- `docs/superpowers/plans/2026-12-04-session-picker-host-scope-left.md`: copy of this plan.

## Design
Scope chip: `renderSearch` row = `icon + chip + dim(" │ ") + queryStr`. chip = host name in `hostColorFunc` colour (scopeHost) or `all hosts` in Highlight (scopeAll); empty for scopeLocal (row byte-identical). Chip is dropped when the full row would exceed `m.width` (the old drop-when-narrow rule). Nothing scope-related is right-aligned. `withHostBadge` (emit mode) is untouched: emit mode disables Tab, so scope is always local there and the two cannot collide.

scopeHost, session mode, list order: local mirror rows; then, if any rows follow, one divider "Not attached" (`isRemoteHeader`, so `withFilter` still reinserts it); then the host row only when the probe was not OK (`!remoteHostOK`: pending, unreachable, needs-auth, host-key-changed, tailscale, no-server), then the host's children (unmirrored live, cached, restore rows); then the existing "New session" zoxide section. A live OK host with all sessions mirrored emits no divider. No "Remote" header, no host group row for an OK host, no tree glyphs, no `(mirrored)` rows. The host row's probe note stays visible and actionable.

The package keeps `remoteMirrorTarget` machinery for scopeAll, so that field, its Enter/preview/markable branches and `remoteHostSessionIDs/Created` stay; only the synthesis is conditioned on `scope.kind == scopeAll`. Window mode synthesis is still skipped.

Row alignment: children and the non-OK host row are re-rendered flat: name padded to `nameW`, two spaces, host cell (host colour, padded to `hostW`), two spaces, dim note. `nameW`/`hostW` come from the column-header item of `m.sessionItems`. Flat rows set `displayEnd`/`plainEnd` to the same flat strings so `markRemoteTreeEnds` cannot swap a tree glyph back in (asserted in the golden frame). When `hostW` is 0 (no local mirror rows for the host) the host cell is sized to `visibleWidth(host)`; widths use `visibleWidth`. Effective nameW is max(nameW, longest child name), so a long name never truncates. Host row: host name in host colour at the name column, then dim note. CPU/mem/path stay blank. Target, flags, `remoteSessionID` and `remoteSessionCreated` are untouched, so Enter, `^t`, `^x` and the kill staging resolve exactly as before.

scopeAll: unchanged, `(mirrored)` rows kept. Decision after critic revision 1: the synthesized mirror row is the only row in the picker whose `^x` is a confirmed remote kill (`remoteSessionID`/`remoteSessionCreated` taken from the host row; `TestCtrlXOnMirrorRowUsesHostRowID`), whereas `^x` on the local mirror row is an unconfirmed local kill-session that leaves the remote session alive. Dropping them in scopeAll would remove every remote-kill path for a mirrored session. scopeHost drops them as the task mandates; the consequence (remote-killing a mirrored session is reachable only from all-hosts scope) is stated in the PR body and the docs as a flagged owner decision. scopeLocal: unchanged. Window mode: block verbatim as before; it shares only the chip.

Dividers: both the remaining dividers render through `renderHeaderItem` (same indent/rule/accent style); a golden test asserts "Not attached" and "New session" dividers share indent and style.

## Steps
- [ ] **Step 1: failing tests for the chip** (`picker/render_list_test.go`): replace the `withScopeBadge` tests with `renderSearch` tests: scopeHost row starts with icon then host name, no right-aligned text, width unchanged; scopeAll shows `all hosts`; scopeLocal row equals the pre-change row; narrow width drops the chip. Run `cd picker && go test -run 'Search|Scope' ./...`: fails.
- [ ] **Step 2: implement the chip** (`picker/render_list.go`): delete `withScopeBadge`, add `scopeChip()`, wire into `renderSearch`. Same command passes.
- [ ] **Step 3: failing tests for the list** (`picker/scope_test.go`, `picker/tui_test.go`): scopeHost has no `isRemoteHeader` titled "Remote", no row with `remoteSess == ""` for an OK host, no `(mirrored)`; the unmirrored session rows sit under one "Not attached" divider; Enter on such a row resolves `attachSpec`; `^t` marks it; `^x` stages with `remoteSessionID`/`remoteSessionCreated`; unreachable, needs-auth and no-server hosts keep a selectable host row with its note; a golden frame for the host-scoped list (`renderList`, ANSI stripped) pins alignment of name/host columns and divider style; scopeAll keeps per-host grouping, each mirrored session appears exactly once as a `(mirrored)` row under its host, and `^x` on it stages with the host row's `remoteSessionID`/`remoteSessionCreated`; `TestMirroredRowNeverMarkableInScope` moves to scopeAll; `TestScopedItemsHostScope` is rewritten to [alpha-build, Not attached divider, remote:alpha:live]; `TestScopedItemsExcludesZoxideRows` keeps its host-scope half (dir section follows the last unmirrored child/divider) and the mirror-adjacency check moves to scopeAll. `TestScopedItemsExcludesZoxideRows`, `TestActivateCurrentSwitchesToMirrorTarget` and `TestCtrlXOnMirrorRowUsesHostRowID` move to scopeAll (host scope asserts no mirror rows); add a test that the cursor recovers via `restoreCursor` when the pending host row disappears on probe OK. Run `go test ./...` in `picker`: fails.
- [ ] **Step 4: implement** (`picker/remote.go`, `picker/tui.go`): add fields, `remoteDividerItem`, `remoteHostOK`, record note/dim, `nameW`/`hostW` on the column header, rework `scopedItems`, scope the mirror synthesis to scopeAll. `go test -race ./...` in `picker`, then `golangci-lint run` if available: passes.
- [ ] **Step 5: docs** (`docs/agents/picker.md`, plan copy): update the #733, #1099 and window-mode bullets and the `^t` bullet's mirror-row sentences.
- [ ] **Step 6: captures**: on a scratch tmux server (own `TMUX_TMPDIR`, `CLAUDE_STATUS_DIR`, `XDG_DATA_HOME`, `-L probe`) with a built picker, capture the Tab-scoped session picker before (main build) and after (this branch) with `capture-pane`; save under the artifacts dir for the PR body.
- [ ] **Step 7: gates**: `nix build .#default`, `nix flake check`, `nix build .#lint` from the devshell.

## Acceptance
- [ ] host name left, host colour, nothing right-aligned: Step 1/2 chip tests plus the golden frame.
- [ ] no Remote header / host row / `(mirrored)` row in scopeHost; unmirrored sessions under one divider and actionable (Enter, `^t`, `^x` tests): Step 3 tests.
- [ ] unreachable / needs-auth keeps its state: Step 3 host-state tests.
- [ ] scopeAll/scopeLocal behaviour: scopeAll test, unchanged-local-row test, PR body text.
- [ ] before/after captures: Step 6.
- [ ] nix build / flake check / lint: Step 7.
