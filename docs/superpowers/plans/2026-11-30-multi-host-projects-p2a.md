# Multi-host projects P2a: snapshot cache, tick, session-picker host strip (#1333)

Refines the "P2a" section of `2026-11-18-multi-host-projects.md` against current
main (P1a merged). Design: spec 5.1/5.2 and P0 finding 8. Gate, every step that
touches Go: `cd picker && go test -race ./project/... .` first; the acceptance
gate is `nix build .#default`, `nix flake check`, `nix build .#lint` (all with
`--accept-flake-config`).

## Decisions (where the old plan is stale or silent)

- **Cache holds post-`Merge` snapshots per host.** `og-project-bin refresh`
  probes, runs `Merge(cfg, probes)`, and writes for each probed host the
  snapshots whose `Host` is that host (including `Err` rows). The picker needs
  no registry: it filters cached snapshots by the hub's `@og_project` key.
  `Snapshot.Err` is an `error`, so the file stores `ErrText string`
  (sanitized with `probekit.SanitizeStatusText` at write time and again on read).
- **Wire shape.** `Snapshot.Err` is an `error` and cannot unmarshal, so the
  file uses its own struct (`cacheSnapshot`, `ErrText string`), converted at the
  edges. `HostCache{Host, SavedAt int64 (unix ms), CheckedAt int64, State string,
  Offline bool, Snapshots}`; `State` is `"ok"` or the `probeState`-style text of
  the classified failure (`"unreachable — ..."`, `"needs a Tailscale SSH check"`,
  ...), `"ok"` meaning the host answered; the picker's `unreachable` rule is
  `State != "ok"`. Display uses `Snapshot.DriftChip()` (a method).
- **Unreachable keeps rows.** A failed probe rewrites the host file with the
  previous `Snapshots` and `SavedAt` untouched and sets `State` to the
  classified failure; only a successful probe advances `SavedAt`. Stale dimming
  is `probekit.SavedAtStale(SavedAt, now)`.
- **Tick = snapshot only; manual `refresh` = snapshot + heads.** `--tick` skips
  the `git ls-remote` call (spec 5.1 / `projects.md`: "so a tick can skip the
  network"); the drift chip is a pure local read, so it renders either way. A
  tick's rows keep `Drift.Stale=true`; the chip never shows a note.
- **Hosts a `--tick` probes** (spec 5.1: "only hosts of known projects, never
  every configured host"): `LocalHost`, plus the declared hosts (keys of
  `cfg.Projects[*].Hosts`), plus cached hosts whose file holds at least one
  snapshot without `ErrText`; minus hosts Tailscale reports `Online=false`. A
  bridge host that is neither declared nor cached with a checkout is **not**
  probed by a tick. A manual `refresh` (no `--tick`) probes `LocalHost` plus
  `Config.RemoteHosts()` and is what seeds discovery on bridge hosts. No project known (empty
  `cfg.Projects`) **and** no `@og_project` session = exit 0 before any probe,
  cache write, `tailscale` exec or ssh. The only cost of an unconfigured user is
  the 60 s hook spawn, which is measured and recorded (Step 7).
- **`--tick` writes nothing to stdout or stderr in any case** (`run-shell -b`
  output lands in a pane's view mode every 60 s): `Merge` declaration errors,
  probe errors and a `tmux list-sessions` failure (`TMUX` unset, no server =
  "no hubs") are swallowed on a tick; a manual `refresh` prints them to stderr
  like `status`. A folded alias host (identity merge) gets a successful, empty
  cache file and is not counted toward `unreachable`.
- **Hub detection** in Go: `tmux list-sessions -F "#{session_id}|#{@og_project}"`
  through the `Runner` seam (argv `tmux ...`), keys re-validated with
  `NormalizeKey` (`ok` and `== value`); anything else ignored.
- **Tailscale in the tick:** only when `cfg.Tailscale`. The tick finishes
  `TailscalePeers` + `MatchPeers` (which runs `ssh -G <alias>` per alias, a local
  resolve, not a probe) **before** probing, so it can skip offline hosts (unlike
  `Status`, which runs them concurrently). They give `offline`; an offline host is not probed, its existing cache
  file is rewritten with `Offline=true` (rows and `SavedAt` kept); an online
  probe writes `Offline=false`. `Online=true` is never read as reachable: the
  probe result alone sets `State`. No tailscale source or no match = unaffected.
- **The picker never executes anything on the hot path.** `buildSessionItems`
  reads the cache dir only when some session carries `@og_project`; with none,
  output is byte-identical to today and no file is touched.
- **Row shape.** The hub row stays one row (spec 5.2). A new `Hosts` column is
  added only when at least one project row exists: per host a chip (name in
  `hostColorFunc` colour, `local` in the mauve session colour, dim when the
  host's cache is stale, unreachable or Tailscale-offline), then that host's
  `project.DriftChip` when non-empty, then the project state word at the end:
  `unreachable` when every host with a cache entry is unreachable, else `live`
  when any worktree on any host has a window, else `idle`. Widths via
  `visibleWidth`; the strip clamps to a budget (chips beyond it fold into `+N`).
- **`panesSnapshotArgv` gets a 13th trailing field `#{@og_project}`**
  (positional rule in the comment above it). Consumer map, each moved to 13 in
  lockstep: `sessions()` (`picker/main.go:240`), **`paneMap()`
  (`picker/main.go:1076`, whose stale count would silently drop every pane and
  empty agent state picker-wide) and its comment**, the field-count assertion
  `picker/main_test.go:655` and `TestPanesSnapshotArgvEndsWithBridgePlaced`
  (`main_test.go:652`: suffix check moves to `|#{@og_project}`, test renamed,
  comment updated), plus the `collectPanesSnapshot` doc comment
  (`main.go:197-207`) that names `@bridge_placed` as the last field, and every 12-field fixture: `main_test.go`,
  `render_frame_test.go`, `tui_bench_test.go`, `agent_panes_test.go`,
  `startup_test.go`, `remote_resources_test.go` (found by grepping `|` fixtures
  and `!= 12`). `parseTmuxData` (`startup.go`) splits on the separator, not field
  count: compatible, no change. A regression test pins that `paneMap()` keeps
  panes from a 13-field row. Fixtures go through one helper.
- **Do not touch** `picker/remote.go` `remoteSessionRowsFormat`, `picker/remote_wins.go`
  (P1b owns them). `cmd/project/main.go` gains exactly one `case "refresh":` line;
  the verb's body and tests live in `cmd/project/refresh.go` / `refresh_test.go`.
- **Spec 5.1's in-picker async probe** ("kicks one probe per host off the Update
  goroutine") is out of scope for P2a (first paint is cache-only, the tick keeps
  the cache fresh) and is left to P2b, which owns the worktree picker; recorded
  in `picker.md`.
- **Human decisions to flag in the PR:** (1) an unconfigured user pays a shim +
  binary + `tmux list-sessions` spawn every 60 s (spec 5.1 says "pays nothing"):
  accepted so discovery-only hubs work, priced in Step 7; fallback in Risks.
  (2) `performance.md` has no project-tick budget; this PR sets one from the
  measurement.

## File list

- Create `picker/project/cache.go`, `cache_test.go`: `HostCache`, `CacheDir`, `WriteCache`, `ReadCache`, `ReadAllCaches`.
- Create `picker/project/refresh.go`, `refresh_test.go`: `Refresh(ctx, w, cfg, r, RefreshOptions)`, hub detection, tick gating.
- Create `picker/project/cmd/project/refresh.go`, `refresh_test.go`: the `refresh [--host H] [--tick]` verb; modify `picker/project/cmd/project/main.go` (one `case` line) and `picker/project/usage.go` (usage text).
- Create `picker/projectrows.go`, `projectrows_test.go`, `testdata` golden frames if the repo's golden idiom uses files (read `render_list_test.go` first): cache → `projectView`, strip rendering.
- Modify `picker/main.go` (`panesSnapshotArgv`, `parsePanesSnapshot`/`sessions`, `sessionData.project`), `picker/tui.go` (`buildSessionItems` Hosts column), fixtures in `picker/main_test.go`, `render_frame_test.go`, `tui_bench_test.go` as needed.
- Modify `picker/session_card.go`, `session_card_test.go`: host column for placed windows (`@bridge_host` is already field 28 of `windowsFormat`, so `cardWindow.w.bridgeHost` is populated; no new field unless placement needs one).
- Modify `generator/render/status.go`, `status_test.go`, `generator/paths/paths.go` (`RequiredScripts` += `og-project`), `config/tmux.conf.reference.nix` (frozen oracle, edited together), `flake.nix` (`tick-floor-conf-assertions` and `tick-floor-disabled-conf-assertions`, edits listed in Step 4), `tests/tick-floor.bats`, `tests/tmux-next38-readiness.bats` (name lists), `CLAUDE.md` (the `-B` bullet in "Who runs what", titled "every 5s": reword to say the project tick runs every 60 s).
- Create `tests/perf/project-tick-cost.sh`; modify `docs/agents/performance.md`, `picker.md`, `projects.md`, `tmux-gotchas.md` (hook list line only).
- Commit this plan and the diagrams: `docs/diagrams/2026-11-30-feat-1333-multi-host-projects-p2a-snapshot-cache-t-{issue,plan}{.d2,.svg,-dark.svg}`, sources `issue.d2`/`plan.d2` from the crew artifacts dir (`d2` is not on PATH here: commit the `.d2` only and say so in the PR).

## Steps

- [ ] **Step 1 (test first): cache trust rules.** `cache_test.go` mirroring `picker/remote_cache_test.go`: round trip (0700 dir, 0600-ish file via temp+rename); a symlink at the entry is ignored; "wrong owner" is covered by the non-owner-only dir case (chmod 0770, as `TestRemoteSessionCacheIgnoresUntrustedDir`) since a foreign uid cannot be set up unprivileged (the uid predicate is already tested in `picker/ownerdir/ownerdir_test.go`), and no root-only skip is written; `ReadAllCaches` skips `.tmp-*`, non-`.json` entries and symlinks and requires `HostFileName(c.Host)+".json"` to equal the entry name; `host` field mismatch (file `lab.json` holding `other`) is ignored; non-owner-only dir never written; `HostFileName` collisions (`a/b` vs `a_b`) resolved by the host check; stale at `RemoteCacheStaleAfter+1ms`, fresh at the boundary; unreachable write keeps prior `Snapshots` and `SavedAt`; a hostile `ErrText`/worktree branch with ESC/`#(`/`|` is sanitized on write and read. Tests use `t.Setenv("XDG_CACHE_HOME", t.TempDir())`; every Refresh and `cmd/project` test that can write a cache does the same, and `picker/project` gets a package `TestMain` pointing `XDG_CACHE_HOME` at a regular file (as `picker/remote_cache_test.go` does) so no test can write `~/.cache`. `ReadAllCaches` returns `[]HostCache` whose `Snapshots` are `project.Snapshot` with `Err` rebuilt from `ErrText`. Run `cd picker && go test ./project -run Cache` → FAIL (undefined). Then implement `cache.go` over `probekit.ReadOwnerOnlyJSON`/`WriteOwnerOnlyJSON`, dir `$XDG_CACHE_HOME/tmux-og/projects` (same absolute-base fallback as `remoteSessionCacheDir`). Expect PASS.
- [ ] **Step 2 (test first): `Refresh`.** `refresh_test.go` with a recording fake `Runner` and a seeded `Config`:
  - no projects, hub probe returns no keys: zero `Run` calls beyond the one tmux hub call, no cache dir created;
  - no projects, a hub key present: probes `local` + cached hosts only;
  - declared hosts: one `ProbeHost` per host, files written per host from `Merge` output;
  - `--tick`: a bridge host that is neither declared nor cached with a checkout gets no probe argv; a cached host with checkouts does; a cache file with zero snapshots does not keep its host probed; `--tick` writes nothing to stdout/stderr even with a `Merge` error and a failing `tmux list-sessions`; a folded alias host gets an empty successful cache file and is not counted as unreachable;
  - `--tick` issues no heads call, manual refresh issues one per host with displayed checkouts;
  - failed probe keeps rows/`SavedAt`, sets `State`; Tailscale: `Online=false` alias not probed (assert no probe argv `ssh ... -- <ProbeRemoteCommand>` is recorded for it; `ssh -G` resolves are allowed) and cache `Offline=true`, `Online=true` alias still probed and a timeout still marks it unreachable; tailscale disabled → no `tailscale` argv at all;
  - `--host H` probes only H; unknown/invalid alias refused before any exec.
  FAIL, then implement `refresh.go` reusing `ProbeHost`, `Merge`, `FetchHeads`/`ApplyHeads`, `TailscalePeers`/`MatchPeers`, the `fold` identity merge for the full-tick case. PASS.
- [ ] **Step 3: wire the verb.** `refresh_test.go`: `refresh --tick` with `TMUX_OG_PROJECTS` unset and a fake PATH `tmux` listing no hubs exits 0 with empty stdout/stderr (also with a bad registry file: a `LoadConfig` error is swallowed on a tick, printed to stderr on a manual refresh) and creates no cache dir; `refresh --bogus` exit 2; help text lists the verb. Implement the verb in the new `cmd/project/refresh.go` (same shape as `status`), a single `case "refresh":` line in `main.go`, and `usage.go`; tests go in `refresh_test.go`, not `main_test.go`. Update the `status` doc comment only if wrong. `go test ./project/...` PASS.
- [ ] **Step 4 (test first): the `@og-project-tick` hook.** Extend `generator/render/status_test.go` to expect the clear pair for `@og-project-tick` in `tickHookNames` (appended last, before setters) and a setter `set-hook -g -B '@og-project-tick::#{e|/|:#{T:@og_tick},60}' 'run-shell -b "<og-project> refresh --tick"'` (`@og_tick` is epoch seconds, so the divisor is the period in seconds: 5 gives today's 5 s, 60 gives 60 s; `tick()` hard-codes 5 in the generator, the reference and `flake.nix`, so it gets a per-hook divisor parameter; no tmux format in the command). FAIL. Implement in `status.go`, add `og-project` to `paths.RequiredScripts`, mirror the same text in `config/tmux.conf.reference.nix` (`hookNames`, `setters`), the `flake.nix` `tick-floor-conf-assertions` (add `PROJECT_CLEAR_B/OPT`, `PROJECT_SETTER` to the loops), and add `@og-project-tick` to the name lists in `tests/tick-floor.bats` and `tests/tmux-next38-readiness.bats`. `flake.nix` `tick-floor-conf-assertions` edits, all of them: the `PROJECT_CLEAR_B/OPT` and `PROJECT_SETTER` env literals (with divisor 60) and the presence loop; the `clear_max` list; the `setter_min` list; the hook-command count `-eq 4` to `-eq 5` and its comment; the header comment ("four `-B` session monitors"). Add the same clears and the unconditional `PROJECT_SETTER` to `tick-floor-disabled-conf-assertions`, its setter built from `disabledTmuxConfig.script.og-project` (the shim's store path can differ with `enrichEnable`), updating its "All ten clears" and "Still 4, not 10" comments; run that check in this step, not only at Step 9. Retitle `tests/tick-floor.bats:105` "all five tick hooks register". Reword `docs/agents/performance.md`'s "5 jobs per 5 s" line (Step 8). Update the pre-3.8 fallback `display-message` text only if the extraction check requires both copies identical (edit both). Run `cd generator && go test ./render/...` then `nix build .#checks.x86_64-linux.tick-floor-conf-assertions --accept-flake-config` (find the real attr via `nix flake show`) and the extraction-check derivation. PASS.
- [ ] **Step 5 (test first): session rows.** `projectrows_test.go` + golden frames in the style of `render_list_test.go`/`render_frame_test.go`:
  - with a seeded cache (`t.Setenv("XDG_CACHE_HOME", ...)` + `project.WriteCache`) and fixture sessions (one hub `@og_project=github.com/o/r`, plain sessions) the hub row carries chips for `local` and `lab`, `lab`'s `main ↓3` chip and the state word; column alignment uses the column-start-offset idiom of `TestSessionHeaderLabelsAndAlignment` (`main_test.go:89`), not equal line widths (Path is an unpadded trailing column); every cell is sized with `visibleWidth`;
  - stale cache, unreachable host, Tailscale-offline host render dim variants (assert the SGR dim sequence on exactly those chips);
  - hub key absent from every cache → row renders with no chips and state `idle`;
  - no hub session: `buildSessionItems` output identical to a pre-change golden (the existing `main_test.go`/`render_frame_test.go` fixtures keep passing unchanged except the 13th field) and the cache is never read: swap `readProjectCaches` for a counter and assert zero calls when no session carries `@og_project`;
  - **no ssh**: put fake `ssh` and `tailscale` scripts that write a marker file first on `PATH`; after building and rendering rows assert the marker file does not exist.
  FAIL. Implement: field 13 in `panesSnapshotArgv`/`sessions()`, `sessionData.project`, `projectrows.go` (`loadProjectViews(keys)` via a package-level `readProjectCaches = project.ReadAllCaches` seam; strip builder), the `Hosts` column in `buildSessionItems` guarded by "any project row", placed immediately after the existing `Host` (bridge) column, header label `Hosts` with the existing host icon omitted so it reads differently from `Host`. Also `paneMap()` 13-field lockstep and its regression test (Decisions). Search text of a project row also contains its host names. PASS under `go test -race ./...`.
- [ ] **Step 6 (test first): preview card host column.** Read `picker/session_card.go`; `cardWindow.w.bridgeHost` already carries `@bridge_host` (field 28 of `windowsFormat`), so no duplicate field; if placement cannot be derived from `w.bridgeWin`, append `@bridge_placed` only to `sessionCardArgv` (index 40) and bump `cardRowFields` 40 to 41 in the same edit; never add it to `windowsFormat` (`parseWindowPaneRows` requires exactly 38 fields). Add a host cell for placed windows only. `session_card_test.go`: a card with one placed window on `lab` renders the host in its column using `visibleWidth`; a card with no placed windows is byte-identical to today. FAIL → implement → PASS.
- [ ] **Step 7: measure the tick and record it.** Create `tests/perf/project-tick-cost.sh` modelled on `tests/perf/update-icons-cost.sh` (strace execs per call, wall ms, K/REPS env): a scratch server (own `TMUX_TMPDIR`/`-L`, scratch `XDG_CACHE_HOME`, `CLAUDE_STATUS_DIR`, `XDG_DATA_HOME`), a fake `ssh` that answers a canned probe, and three cases: unconfigured (no registry, no hub), hub only, declared project with two hosts. Report execs and ssh invocations per tick, counting `ssh -G` resolves separately from probe ssh. The built `og-project` shim exports its baked (empty) registry over `TMUX_OG_PROJECTS`, so the declared-project case runs `og-project-bin` directly (or the unsubstituted shim with `OG_PROJECT_BIN`). Run it against the built binary (`nix build .#default` first) and write the measured numbers and the host/date caveats into `docs/agents/performance.md` as a new "Project tick cost (#1333)" section with the budget it holds; the unconfigured case must be the cheapest and spawn at most the `run-shell` `sh -c`, the bash shim, the binary and one `tmux list-sessions` (the PATH `tmux` is a makeWrapper bash wrapper: count it). Run `shellcheck` and `shfmt -d` on the script.
- [ ] **Step 8: docs.** `projects.md`: replace "Scope shipped (P1a)" paragraph pieces that say the cache/tick are not built with a new "Snapshot cache and tick (P2a)" subsection of its own (cache file shape, trust rules, tick gating, tick vs manual refresh, Tailscale handling, `Known limits` edit for the `og project status` uncached line); `picker.md`: the Hosts column, chip rules, search text, preview-card host column, 13-field snapshot; `performance.md`: Step 7 section and a hook-list mention; `tmux-gotchas.md` and `CLAUDE.md`: add `@og-project-tick` to the `-B` hook lists. No edit to the P1b-owned sections.
- [ ] **Step 9: rebase and gate.** `git fetch origin && git rebase origin/main` (re-check cited names after P1b may have merged), then `nix build .#default --accept-flake-config`, `nix flake check --accept-flake-config`, `nix build .#lint --accept-flake-config` from inside the devshell.

## Acceptance (task `## Acceptance` → evidence)

- Cache trust-rule tests (wrong owner, symlink, host mismatch, stale dimming, unreachable keeps rows) → `go test ./project -run Cache` (Step 1).
- Populated cache renders a project row with chips and drift with no ssh → Step 5 golden frames plus the marker-file `ssh`/`tailscale` test.
- `@og-project-tick` 60 s `-B` hook running `og-project refresh --tick`, no-op unconfigured; Tailscale `Online=false` skipped/dimmed, `Online=true` never reachable → Steps 2, 3, 4 tests and `tick-floor-conf-assertions`.
- Tick cost measured with the harness and recorded; `picker.md`, `performance.md`, `projects.md` updated → Steps 7, 8.
- `nix build .#default`, `nix flake check`, `nix build .#lint` → Step 9.

## Risks

- P1b (parallel) edits `docs/agents/projects.md`: keep to one new subsection to avoid a conflict; rebase last.
- Changing `panesSnapshotArgv` field count is positional: any other picker consumer of `parsePanesSnapshot` rows breaks silently; Step 5 greps every `len(parts) != 12` before editing.
- `og-project` shim and `og-project-bin` start cost every 60 s even unconfigured; Step 7 prices it. If it exceeds the performance.md budget, gate the hook command in Nix on `projects != {}` and document the discovery-only gap.
