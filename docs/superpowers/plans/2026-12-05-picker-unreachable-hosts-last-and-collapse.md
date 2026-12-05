# Plan: unreachable hosts last and collapsed in the picker Remote section (#1399)

Facts established by reading the code:
- `collectRemoteItems` (`picker/remote.go`) probes every configured host concurrently, then emits `results` in config order: header, host row, live sessions, restore rows, cached rows. `collectRemoteWindowItems` (`picker/remote_wins.go`) is the window-mode twin and emits the same shape.
- A host whose probe resolved to `remoteProbeUnreachable` gets `remoteHostRowForState`'s `(unreachable — open default)` row and then `cachedRemoteSessionRows(…, stale=true, unreachable=true, …)`, one dimmed cached row per cached session. A down host with three cached sessions therefore takes four rows ahead of any later live host.
- `pendingRemoteItems` / `pendingRemoteWindowItems` build the first paint from config + cache alone, when reachability is unknown; they must stay in config order.
- `scopedItems` (`picker/tui.go`) rebuilds the Remote section for all-hosts scope by iterating `configuredHosts` and pulling each host's block out of `m.remoteItems` via `remoteHostBlock`. So `collectRemoteItems`'s order fixes local scope, but all-hosts scope re-imposes config order and needs its own ordering.
- `withFilter` (`picker/tui.go`) turns `m.allItems` into `m.visible`. `remoteItems` is the unscoped source that `remoteHostBlock` reads; the query path (`newRemoteMatches.prefix`) pulls a matching child's host row in with it. Collapsing therefore cannot drop rows from `remoteItems` (that would break queries and host scope) — it must filter the no-query `visible` view.
- Arrow keys: list mode handles only `down`/`up`; `left`/`right` fall through to `printableKeyText` and do nothing. Wall mode owns `h`/`l`/`left`/`right`. `h`/`l` are printable and belong to the query in list mode.
- `remoteUnreachable` also withholds a host's remote-zoxide section (`remote_zoxide.go`), which is independent of collapse.

## File list
- `picker/remote.go`: `remoteProbeGroup` + stable sort of probe results in `collectRemoteItems`; set `remoteCachedCount` on an unreachable host row; `collapsedRemoteHostRow` rebuild helper.
- `picker/remote_wins.go`: same ordering in `collectRemoteWindowItems`; set `remoteCachedCount`.
- `picker/tui.go`: `listItem` fields `remoteCachedCount`/`remoteCollapsed`; `tuiModel.remoteExpanded`; collapse pass in `withFilter`; `left`/`right` handling + expand/collapse helpers; order the all-hosts host loop in `scopedItems` by `m.remoteItems`.
- `picker/remote_test.go`, `picker/remote_cache_test.go`, `picker/tui_test.go`, `picker/scope_test.go`: ordering, collapse, arrow-key, first-paint and all-hosts-scope tests.
- `picker/remote_wins_test.go`: window-mode ordering test.
- `docs/agents/picker.md`: the Remote ordering + collapse key.
- `docs/diagrams/2026-12-05-feat-1399-picker-unreachable-hosts-last-and-collap-{issue,plan}.d2` + light/dark SVGs.
- `docs/superpowers/plans/2026-12-05-picker-unreachable-hosts-last-and-collapse.md`: this plan (committed per CLAUDE.md).

## Design

### Ordering
`remoteProbeGroup(state)`: `remoteProbeOK`/`remoteProbeNoServer` → 0; `remoteProbeNeedsAuth`/`remoteProbeTailscaleCheck`/`remoteProbeHostKeyChanged` → 1; `remoteProbeUnreachable` → 2. After `wg.Wait()` in both collectors, `sort.SliceStable(results, …)` by the group; a stable sort keeps config order within a group. Dropped hosts (`r.drop`, self-aliases) carry the zero `remoteProbeOK` state and are skipped when emitting, so their position is inert. `pendingRemoteItems`/`pendingRemoteWindowItems` are untouched — reachability is unknown.

All-hosts scope: replace the `for _, host := range configuredHosts(...)` host loop in `scopedItems` with a walk over the distinct host rows in `m.remoteItems`, still gated by `hostMatches`. The block order becomes the collector's order. The set is not simply "hosts in remoteItems": a self-alias host that probes unreachable stays in the collector's output while `configuredHosts` drops it, so the `hostMatches` gate is load-bearing — keep it. Single-host scope is unaffected (one host). This keeps one ordering source of truth and no second sort.

### Collapse
Model: `remoteExpanded map[string]bool` keyed by host, nil = all collapsed. It survives `remoteMsg` (`m.remoteItems = …` never touches it), so a new probe result keeps expansion state.

Marking: `collectRemoteItems`/`collectRemoteWindowItems` set `hostRow.remoteCachedCount = len(r.cached)` when the host resolved unreachable (else 0). This is the only row-level fact the key handlers need; the collector still emits every cached row into `remoteItems`.

Filtering: a new `collapseRemoteHosts(items)` in `tui.go`, called from `withFilter`'s empty-query branch only (`q != ""` must not collapse — a matching cached row has to surface under its host, requirement 4). It returns `items` unchanged when `m.scope.kind == scopeHost` (host scope always shows children, requirement 5) or `m.mode != modeList` (the wall's grid keys own `left`/`right`, so its too-small fallback list must not show a collapsed row the wall cannot expand; the wall has no remote rows to reorder anyway). Otherwise, for each `remoteHost != "" && remoteSess == ""` row with `remoteUnreachable && remoteCachedCount > 0` and `!m.remoteExpanded[host]`, it counts and skips only the *consecutive `remoteUnreachable` child rows* of that host (the cached rows; N = that count), replaces the host row with `collapsedRemoteHostRow` (note `(unreachable — N cached, → expand)`; `remoteCollapsed = true`; count/ids/created copied) and continues after them. Counting by `remoteUnreachable` — not merely `remoteSess != ""` — is what keeps all-hosts scope's synthesized `(mirrored)` rows (`remoteUnreachable` false) visible after a collapsed host instead of hiding them. A zero-child unreachable host keeps `(unreachable — open default)`. `visible = markRemoteTreeEnds(pruneOrphanHeaders(collapseRemoteHosts(out)))`.

`allItems`/`remoteItems` are never mutated, so `remoteHostBlock`, the query path, marks and `restoreCursor` keep their full row set.

### Keys
`handleKey` gains `case "right": return m.expandRemoteScopeRow()` and `case "left": return m.collapseRemoteScopeRow()` (wall mode never reaches the switch: `handleWallKey` claims both). `h`/`l` stay query text.
- Expand: cursor row is a `remoteCollapsed` host row → set `remoteExpanded[host] = true`, `withFilter()`, `restoreCursor(item.target)` (the host row keeps target `remote:<host>`), reload preview. A non-collapsed row is a no-op.
- Collapse: a no-query guard; a host row needs `remoteUnreachable && remoteCachedCount > 0`, a child row needs `remoteUnreachable`; require `remoteExpanded[host]`, then clear it, `withFilter()`, `restoreCursor("remote:<host>")`, reload preview.

## Steps
- [ ] **Step 1: failing ordering tests** (`picker/remote_test.go`, `picker/remote_wins_test.go`): seed three unreachable hosts' caches so they emit cached rows, plus live/auth/tailscale/host-key hosts, probe them, and assert the host-row order in `collectRemoteItems` output is OK/NoServer → auth/tailscale/host-key → unreachable and config order within each group; same for `collectRemoteWindowItems`. Assert `pendingRemoteItems`/`pendingRemoteWindowItems` keep config order. Run `cd picker && go test -run 'CollectRemote.*Order|PendingRemote.*Order' .`: fails.
- [ ] **Step 2: declare the model fields and implement ordering** (`picker/remote.go`, `picker/remote_wins.go`, `picker/tui.go`): add `remoteCachedCount int` and `remoteCollapsed bool` to `listItem`'s remote block and `remoteExpanded map[string]bool` to `tuiModel` (so later steps compile and their red runs fail on behaviour, not the build); add `remoteProbeGroup` and the stable sort; set `remoteCachedCount` in both collectors. `go test ./...` in `picker`: passes.
- [ ] **Step 3: failing collapse/view tests** (`picker/remote_cache_test.go`, `picker/tui_test.go`): build a model with an unreachable host over cached rows and a live host, `withFilter` with no query → the cached rows are hidden, the host row's plain carries `(unreachable — 3 cached, → expand)`, and no query means `remoteItems` still holds all rows; an unreachable host with no cache keeps `(unreachable — open default)`. Set `m.query` to a cached session's name → that row and its host row are visible again while collapsed. Set `m.scope = {kind: scopeHost, host: …}` and recombine+filter → the cached rows are visible uncollapsed. Set `remoteExpanded[host] = true` → rows visible.
- [ ] **Step 4: failing arrow-key tests** (`picker/tui_test.go`): with the cursor on the collapsed host row, `handleKey("right")` expands (children visible, cursor still on the host row) and a second `right` is a no-op; from a child row `handleKey("left")` collapses and moves the cursor to the host row; from the expanded host row `left` collapses. `handleKey("h")`/`("l")` append to the query instead. Run `cd picker && go test -run 'RemoteExpand|RemoteCollapse' .`: fails.
- [ ] **Step 5: implement collapse** (`picker/tui.go`, `picker/remote.go`): `listItem` fields, `tuiModel.remoteExpanded`, `collapsedRemoteHostRow`, `collapseRemoteHosts`, the `left`/`right` cases and helpers. `go test -race ./...` in `picker`: passes, including `TestScopedItemsHostScope` (the host loop change must not shift single-host output) and the existing window tests.
- [ ] **Step 6: all-hosts ordering test** (`picker/scope_test.go`): with remoteItems sorted live-then-unreachable, `scopeAll` emits the live host's block before the unreachable host's, and a collapsed unreachable host keeps its `(mirrored)` rows visible. Implement the `scopedItems` host-loop change in the same step as Step 5 if the test fails there. `go test -race ./...` in `picker`: passes.
- [ ] **Step 7: docs** (`docs/agents/picker.md`): add the ordering rule and the collapse/`left`/`right` behaviour to the Tab/host-scope bullet; note window mode got the same ordering and collapse (and repeat which in the PR body).
- [ ] **Step 8: capture** (primary: golden test): the headless `--dump-first-frame` path runs no `tea.Cmd`, so it prints pending config-order, uncollapsed rows and cannot show the collapse — it is not the primary proof. Add a small golden test that builds the post-probe model (one live host, one unreachable host over cached rows), runs `recombine().withFilter()` and `renderList`, and saves the ANSI-stripped frame under the artifacts dir for the PR body. Optional supplement: a scratch tmux server per CLAUDE.md's repro rule with a seedable cache.
- [ ] **Step 9: gates**: `nix build .#default`, `cd picker && go test -race ./...`, `nix flake check`, `nix build .#lint`, plus `d2 validate` on both diagrams.

## Test-first and evidence
This is a behavioural ordering change; the regression rides the production entry points `collectRemoteItems`/`collectRemoteWindowItems` (ordering) and `withFilter` + `handleKey` (collapse). New tests are Go unit tests in the existing files; no helper-only test. The deterministic gate is `cd picker && go test -race ./...`, then `nix flake check`.

Consumer map (full copy: Agent ledger at PR time):
- `collectRemoteItems` ← `tui.go` `remoteCmd` → `m.remoteItems` ← `recombine` (local scope), `remoteHostBlock`/`scopedItems` (host + all scope), `withFilter`, `filterForgottenRemoteRows`, `remote_zoxide.go` `wantsRemoteZoxide`. Ordering change: local scope renders new order; all scope renders new order via the `scopedItems` host-loop change; `remoteHostBlock` is per-host and order-neutral; zoxide keyed by host.
- `collectRemoteWindowItems` ← same path in window mode; `remote_wins_test.go` asserts per-host content, not cross-host order (verified in Step 1/5).
- `withFilter` callers: `newPickerModel`, `Update` (`remoteMsg`, `zoxideMsg`, `remoteZoxideMsg`), `recombine` consumers, and the wall paths — all already tolerate a filtered `visible` smaller than `allItems`; the collapse is gated to `modeList` so the wall is unaffected.
- `markedRemoteItems` (batch open) and the kill-target collectors walk `m.remoteItems` in order: batch-open/kill order follows the new stable sort. Intended and order-insensitive (each row carries its own target/id); disposition: compatible.

## Acceptance
- [ ] Probed order OK/NoServer → auth/tailscale/host-key → unreachable, stable within group (`collectRemoteItems` test; all-hosts scope test).
- [ ] Collapsed by default, host row shows `(unreachable — N cached, → expand)`; no cache keeps `(unreachable — open default)`.
- [ ] `right` expands; `left` collapses from the host row and from a child row (cursor to host row).
- [ ] Non-empty query surfaces a matching cached row of a collapsed host.
- [ ] Host scope shows cached rows uncollapsed.
- [ ] First paint keeps config order.
- [ ] `cd picker && go test -race ./...` passes.
- [ ] `nix build .#default` passes.
- [ ] `nix flake check` passes.
- [ ] `nix build .#lint` passes.
- [ ] PR body carries a picker capture with a collapsed unreachable host below a live one.
