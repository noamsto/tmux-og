# Picker: pinned super-agent row (#1437)

## Problem

The dispatcher's super agent is one long-lived tmux session on a home host. From another machine it is reachable only by finding its row among the remote sessions. Pin a **super** row first in the session picker (`prefix + s`) on every host that configures it.

## Mechanism (today)

- `recombine()` (`picker/tui.go`) builds `allItems` = `sessionItems` (column header first, then local rows) + `remoteItems` + `zoxideItems`; host scopes go through `scopedItems`.
- Enter on a remote row runs `activateCurrent` → `beginAttach` → `og-remote-open <host> <sess>`; a launcher "session gone" result sets `attachResult.gone` and `finishAttach` evicts through `forgetRemoteRows` (#1434).
- Liveness cache: `readRemoteSessionCache(host)` (`picker/remote.go`), expiry via `probekit.SavedAtExpired`/`SavedAtStale`; no ssh needed.

## Design

New file `picker/superrow.go` (+ `superrow_test.go`); small hooks in `tui.go`.

1. **Config** `resolveSuper(tmuxOpts, cfg) (superTarget, bool)`. `@og_super_host` / `@og_super_session` are read synchronously from `m.tmuxOpts` (no fork). When either is missing, `dispatchConfigFn` (seam: `exec.LookPath("dispatch-config")` missing, non-zero exit, bad JSON or null `superAgent` = not configured; 2 s timeout) runs from a `tea.Cmd` returned by `Init`, session mode only (not window/wall/emit), never in `initialModel` (picker.md first-paint fork invariant). It delivers `superMsg{cfg}`; the handler sets `m.super` and runs `recombine().withFilter()`. Options win per field. No session name = no row. Empty host = local.
2. **Local vs remote** `superTarget.local()`: host empty, `local`, or equal (case-insensitive, short name) to `os.Hostname()`.
3. **Liveness** `superLiveness(t superTarget, sessionItems []listItem, mirrors []bridgeMirror, now time.Time)` returns live | absent | unknown. Local: a non-header `sessionItems` row with `session == name`. Remote: a `bridgeMirror` with `host == t.host && sess == t.sess` is live (even with no cache); else the host cache: `!SavedAtStale` (5 min) and lists the name = live, `!SavedAtStale` and lacks it = absent, missing/stale/expired = unknown (open is attempted; the launcher decides). Computed once per `remoteMsg`/refresh tick and on `superMsg`, stored in `m.superState`, never inside `recombine` (no file read per 1 s refresh); no ssh.
4. **Row** `superRowItem`: `listItem{isSuper: true, target: "super:<host>:<sess>", searchText: "super <host> <sess>"}`, deliberately with **no** `remoteHost`/`remoteSess`/`isRemoteRow`/`session`, so `restoreCursor` (matches by `target`), `remoteMatches.prefix`, `isKillableRemoteSession` and marking never see it. Display `★ super  <host>/<sess>  live|absent|…`. `recombine` wraps the existing body (renamed `recombineBase`) and inserts the row after the leading column header, or at index 0 when there is none (host scope drops it). Inserted only in session mode with `m.mode == modeList` and no emit path; `withFilter` also drops `isSuper` when `m.mode != modeList` so wall tiles never get it. `itemVisible` exempts `isSuper` from agent-only/scratch filters. `matchRank` ranks it with sessions. `^x` and `^t` are no-ops on `isSuper`.
5. **Open** `activateCurrent`: `isSuper` branch first (before the `target`/`remoteHost` checks).
   - local live: `switchClient(name)` then `tea.Quit`; local absent: create offer.
   - remote live/unknown: `beginAttach(listItem{remoteHost, remoteSess, target})` (the existing `og-remote-open <host> <sess>`); set `m.attach.super = true` after `beginAttach` returns (`startAttach` replaces `m.attach`; same pattern as `beginAttachPlaced`). Known-absent: create offer, no ssh.
   - `finishAttach` gone branch: when `att.super`, evict as today and set the create offer instead of the plain message.
6. **Create offer** `m.superOffer *superTarget`: hint `super session <sess> is gone on <host> — create it?  (y/N)` (`visibleWidth`-sized), gated at the top of `handleKey` like `killConfirm`; only `y`/`Y` via `printableKeyText` acts, anything else cancels. Local: `createSession(name, $HOME)` then `tea.Quit`. Remote: `beginAttach` with `remoteDirPath: "~"` (existing `OG_REMOTE_NEW_DIR` path). The launcher single-quotes the dir, so the remote shell does not expand `~`; tmux falls back to `$HOME` for an unusable `-c`. This relies on that fallback: a test asserts the built env, and the launcher's `hasSession` early return makes a stale offer harmless.

## Revision 2 (critic pass 2)

- `superMsg` handler: `keep := m.currentTarget(); m.super = …; m = m.recombine().withFilter(); m = m.restoreCursor(keep)` (same as `remoteMsg`). Test: cursor on the first local session, deliver `superMsg`, `currentTarget()` unchanged.
- No `m.mode` gate in `recombine`/`withFilter` (toggles never recompute). Instead `relayable()` excludes `isSuper`, so the row never becomes a wall tile. Test: start in list, toggle wall, `tileItems()` has no super row.
- `loadPreviewCmd`: `isSuper` branch near the top. Local live: session card as for a local session; remote: the remote preview with the matching mirror target, or a short static card showing liveness; never a capture of the `super:` target. Test: no capture runs for the super target.
- Default cursor: `firstSelectable` skips `isSuper` when no query is typed, so Enter on a fresh open still opens the first session, not an ssh; the super row is one `↑` away.
- Liveness refresh: remote liveness on `remoteMsg`/`superMsg` only; local liveness on `refreshMsg` (no file read). `newPickerModel` resolves `m.super` from the options so the row is in first paint; async `dispatch-config` only when an option is missing.
- `activateCurrent` super branch reuses the host row's `remoteInert`/`remoteTailscaleCheck`/`remoteNeedsAuth` guards via `m.remoteItems` lookup for `t.host`.
- Notes in picker.md: `homeHost` must match the configured host alias (else liveness stays unknown); a `--wall`-launched picker reads no `dispatch-config`.

## Steps

1. `picker/superrow.go`: types, `resolveSuper`, `dispatchConfigFn`, `superCmd`/`superMsg`, `superLiveness`, `superRowItem`, `insertSuperRow`, offer prompt.
2. `tui.go`: `listItem.isSuper`; `tuiModel.super`/`superState`/`superOffer`; `Init` cmd; `Update` handles `superMsg` and refreshes liveness on `remoteMsg`/refresh tick; `recombine` wrapper; `withFilter` wall drop; `itemVisible`; `matchRank`; `handleKey` offer gate and `^x`/`^t` no-ops; `renderHints` prompt; `activateCurrent` branch; `attachState.super` + `finishAttach`.
3. `picker/superrow_test.go`.
4. `docs/agents/picker.md`: bullet for the row (config precedence, async dispatch-config, liveness, open, offer).

## Acceptance (tests)

- row renders first (right after the column header, no query, in `recombine().withFilter()`) when configured, absent when not (no `dispatch-config`, null `superAgent`, no session name); first in session and host scope; dropped in wall mode;
- tmux-option override wins over dispatch-config (per field); `initialModel` never calls `dispatchConfigFn`;
- open: local → `switchClient`; remote → attach spec `og-remote-open <host> <sess>`;
- absent session yields the create offer (local; remote via fresh cache without it; remote via launcher gone); `y` creates, other key cancels, nothing created; remote create builds `OG_REMOTE_NEW_DIR=~`;
- liveness: cache present / absent / unknown / stale; mirror present with no cache = live; a stubbed probe/ssh fails the test if called;
- cursor stays on the real local session row across `recombine().withFilter()`; a query matching the super row leaves the host tree intact; `^x` on it does nothing.
- Gates: `nix build .#lint --accept-flake-config`, `nix flake check --no-build`, x86_64-linux checks via nix-fast-build.
