# Crew window list in the tmux side status line (#1353)

Move the window list into tmux's `side-status` sidebar when the running tmux supports it, one
row per window, and fix the window-tag bugs in the sidebar and the fallback bar.

## Findings that shape the plan (measured on the live next-3.9 server)

- `#{side-status}` expands to `off`/`left`/`right` on next-3.9 and to the empty string on a tmux
  without the option. `%if "#{side-status}"` is therefore a fork-free, live-server feature test
  (same family as the `%if "#{==:#{version},…}"` blocks in `generator/render/menus.go`). A
  build-time check would be wrong: the generator cross-compiles and a resident server can predate
  the binary (#407).
- tmux's own default `side-status-format` is the working pattern: a `#[list=on]#[list=left-marker]…#[nl]
  #[list=right-marker]…#[nl]` header pair, then `#{W:<other row>,<current row with list=focus>}` with
  each row ending `#[nl]` and wrapped in `#[range=window|#{window_index}]`.
- The default root binding `MouseDown1SideStatus` is `switch-client -t =`; `=` resolves the clicked
  `range=window|N`. No new bind should be needed (verified in the manual check, step 14).
- Window tag facts (live): local workers carry `@crew_repo`, `@crew_name`, `@issue_id`; a placed mirror
  carries `@bridge_placed 1`, `@bridge_host tp-g6`, `@bridge_repo noamsto/nix-config` (owner/name),
  `@bridge_crew_name`, `@bridge_crew_color`, `@bridge_label_*`. `#{b:@bridge_repo}` is the short name.
- **Why the issue-stamped name lands only sometimes.** Two separate facts, one of them a tmux-og bug.
  (1) The dispatcher creates worker windows with `new-window -n <worktree-dir>`, which turns
  `automatic-rename` OFF, so `window_name` stays the dir basename forever (live: windows 3-10 are `auto=0`).
  The bar never draws `window_name` (status-bar.md "Tabs render @window_label_*"), and `@window_manual_name`
  is unset on every live worker window, so (1) only affects surfaces outside the bar (pickers, terminal
  title): dispatcher-side follow-up. (2) In-repo cause that matches the symptom: `tmux-reflow-windows.sh:273`
  drops the issue id whenever `@issue_branch` is set and differs from `@branch`, **including when `@branch`
  is still empty**. A freshly created worker window has `@issue_branch` stamped (issue-stamp/dispatcher)
  before `tmux-update-icons` stamps `@branch`, and until then the label is built from `pane_current_path`,
  i.e. the worktree dir basename, with no id. An empty `@branch` is no evidence of a branch change. Step 6b
  pins it red/green through the production path (`tmux-reflow-windows`) and fixes it there; the sidebar is
  built only from window options, so every worker row then reads the same.
- **Mirror border `⇄ halo`.** Could not be reproduced: the live placed mirror's anchor border renders
  `⇄ tp-g6` (`tmux-apply-theme-colors` gates on `@bridge_win` and reads `@bridge_host`, #1168). The only
  `⇄ halo` source in the stack is the dispatcher's window-level `pane-border-format`
  (`dispatch.sh:6722`, `dispatch-resume.sh:1481`: ` #{@crew_name} · ⇄ #{@crew_dispatcher_host}`), where the
  host is the dispatcher's origin, not the worker's. That is dispatcher-side: report as a follow-up; tmux-og
  pins the correct behaviour with a test (step 11).

## Design

Two approaches for the placement switch. (A) the generator emits the sidebar block and reflow reads a
global marker option to decide status height; (B) reflow alone sets `side-status` per session at runtime.
Choose **A**: the format and its feature gate live once in the generator (testable by Go tests through a
scratch tmux, like `crewRepoTag`), reflow stays the only owner of per-session `status`/fold state, and an
unsupported tmux never sees an unknown option because the whole block sits inside `%if "#{side-status}"`.

- New config group `windowList`: `placement` (`side` default | `top`), `side` (`left` default | `right`),
  `width` (int, default 36). Nix `programs.tmux-og.windowList.{placement,side,width}`; off-Nix
  `[window_list]` `placement`/`side`/`width`.
- Generated block (tmpl `{{.SideStatusBlock}}`, after the `status 2` / `status-format` section), always
  present but a no-op on old tmux:

  ```
  %if "#{side-status}"
  set -g @og_side_status <left|right|off>     # off when placement=top; read by reflow
  set -g side-status-width <width>
  set -g side-status-style "bg=#{@thm_bg}"
  set -g side-status-format "<row format>"
  %endif
  ```
  `side-status-format` is a plain STRING option on next-3.9 (measured: `side-status-format[0]` is rejected as "not an array"); Step 8 reads it back with
  `show -gv side-status-format`. `@og_side_status` is never set on an unsupported tmux, so "unset or off" = today's bar, byte for byte
  (the existing `status-format[1]` is untouched except the repo tag, below).
- `tmux-reflow-windows` reads `@og_side_status` in its fast-path `display-message` (no extra fork) and adds
  it to `cache_key` and `applied_key`: the home-manager activation reflows every session WITHOUT `--force`
  (`modules/home-manager.nix:1315`), so a marker that is not part of the key would cache-hit and a placement
  change would not show until a structural event. The key becomes `win_count:WIDTH:HEIGHT:<marker>`. Sidebar active
  (`left|right`): it still stamps every `@window_label_*` option (unchanged pipeline), then instead of the
  grid sets `status on`, unsets the session `status-format`, sets `@reflow_lines 1`, and sets the session
  `side-status` to the marker value. Marker `off` (placement switched to `top` on a running server) is handled
  too: reflow unsets the session `side-status` option and restores the multi-row path, gated on the marker being
  non-empty so an unsupported tmux never sees the option; the writes ride the existing `source -` batch. Top
  line = `status-format[0]` header (session/host/repo/branch/model), which already carries no window columns.
- Fold in sidebar mode: `prefix + Z` (manual) hides/shows the sidebar: `FOLDED==1` makes the session
  `side-status` off plus the existing folded `status-format[0]` strip; unfold restores it. **Auto-fold (#1191)
  is a no-op in sidebar mode**: it exists to win HEIGHT back from a covering float, a fold here frees width, and
  judging coverage against a width that flips with the fold would reproduce the documented ~2 forks/s
  fold/unfold loop on the width axis. `tmux-status-autofold` reads `@og_side_status` in its existing
  `display-message` and exits when it is `left|right`. Reflow's sidebar path also clears an auto-owned fold
  (`@og_status_autofolded 1`: marker cleared, `@og_status_folded` unset) so a session left auto-folded before
  the placement switch is not stuck folded with its sidebar hidden. Known gap, documented: `@window_label_clipped` still
  follows the top-bar fit, so the anchor border's title gate does not track the sidebar's own truncation.
- Existing live-conf integration checks: ~16 checks in `flake.nix` import `tmux.conf.nix` with `mkTmux`
  (next-3.9), where `%if "#{side-status}"` is true, so the default sidebar would change their geometry
  (`float-drag-integration` SGR x coordinates, `menu-bind-integration` row-2 clicks, window widths). They pass
  one shared arg set `testConfArgs = {windowListPlacement = "top";}` through a separate
  `testTmuxConfig = import ./config/tmux.conf.nix ({…same args as tmuxConfig…} // testConfArgs)` in
  `flake.nix`; the default `tmuxConfig` (line 98: `packages.default`, extraction matrix entry `01-defaults`
  at `mkEntry` line 1337, static-grep checks at 1281/2211) is left unpinned so the shipped default and its
  extraction diff really are the sidebar. Live checks that use the default wrapper (`tmuxConfig.tmux-wrapped`
  / `.tmuxConf`) are audited one by one and repointed at `testTmuxConfig` when they depend on status height or
  window width: `float-nudge-drag-tests` (its `sgr` helper has no left offset: must be repointed),
  `reflow-mirror-attach-tests`, `tmux-next38-readiness`, the tick-floor live check, `reap-pane-hook`,
  `osc-133-dead-agent`, `client-theme`, `multi-client-env`, `conf-shell-quoting-integration`,
  `titles-conf-assertions`, plus the separate imports `fingers-prune` (~3488) and `wrapper-bin-path` (~3808).
  The remote-m2 shards only grep `TMUX_OG_CONF` for the dwindle hook (compatible). One dedicated
  `reflow-sidebar-tests` check covers the sidebar on `mkTmux`.
- Sidebar row (one `#{W:}` per window), order: `range` + index, codename (`@crew_name`, or
  `@bridge_crew_name` for a mirror, in its `…_color`), repo tag, remote host tag (`@bridge_host` when
  `@bridge_placed`), issue id (`@window_label_id`, keeps `#`), title (`@window_label_rest_long`,
  truncated first), state icon (`@window_icon_display`), zoom marker, age (`@window_claude_ago`), PR chip.
  The PR chip renders **reflow's stamps** (`@window_pr_glyph`, the same state/review tint conditionals as the
  bar, `@window_pr_num`): they already handle the `none` sentinel, draft marker, mirrors (via
  `@bridge_pr_plain`) and state colour, and keep one composition path for both bars.
  Title budget `N = side-status-width - 1 - w(prefix segments) - w(suffix segments)`, floored at 1
  (`#{=/N/…:}`: 0 means no clip, negative keeps the tail), widths via `#{w:}` which ignores `#[…]` styles.
  Current window: mauve bold + `list=focus`; others subtext0, ending `#[norange list=on]`.
- Repo tag (both bars): shown when the name is non-empty and differs from `#{b:session_path}`, where name =
  `#{?#{@bridge_placed},#{?#{@bridge_repo},#{b:@bridge_repo},},#{@crew_repo}}` (guard the `b:` of an empty
  value: `basename("")` is `.`). Same colours as today (`@window_repo_color`, peach fallback). The tag is no
  longer suppressed on placed mirrors. The same predicate is repeated in reflow's `FMT` repo field (it charges
  the tag's width in the grid fit), in `tmux.conf.reference.nix`, and documented.
- PR chip glyph: `#` before the PR number becomes `nf-oct-git_pull_request` (U+F407) in both bars. New icon
  key `pr` in the enrich icon table (Go `enrichIconDefaults`, Nix `enrichIconDefaults` and its doubled
  dialect, `lib-enrich.sh` `ENRICH_ICON_PR`, comment `# nerd: nf-oct-git_pull_request`), so a user override
  `enrich.icons.pr` reaches the shell reflow like every other key; the Go sidebar consumes the stamped
  `@window_pr_num`, so Go and shell cannot drift. `split_pr_badge` composes `REPLY_NUM` as glyph + number; `@window_pr_plain` (pickers, bridge
  `@bridge_pr_plain`, rename format) keeps `#<n>`: it is a plain-text contract with consumers outside the
  status bar. Both glyphs are 1 cell, so width math is unchanged. Issue ids keep `#`.

## Contract / consumer map (EVIDENCE_REVIEW: shared contract + behavioural fix)

| edge | status |
| --- | --- |
| producer `@crew_repo` (dispatcher) → `crewRepoTag` (status-format[1]) | changed: predicate widens to `@bridge_repo` on placed windows; `TestCrewRepoTagEvaluates` placed case inverted |
| producer `@bridge_repo` (daemon `windowlabels.go`, window-scoped, validated owner/name) → new repo expr | new consumer; absent/empty → no tag |
| `crewRepoTag` ↔ reflow `FMT` repo field (`tmux-reflow-windows.sh:217`) ↔ `config/tmux.conf.reference.nix` | changed together; bats case in `tests/reflow-fanout.bats` for a placed mirror; reference diff check covers the conf |
| grid `ENTRY` repo/host/crew (`@window_repo_disp` …) | compatible (stamps unchanged), covered by existing reflow-fanout + new mirror-repo case |
| `split_pr_badge` → `@window_pr_num` → status-format[1] + grid `ENTRY` | changed (glyph). Consumers: `tests/enrich.bats`; `tests/reflow-fanout.bats:443` (`@window_pr_num` `#5`) and `tests/reflow-host-colour.bats:288` (`#12`) updated to the substituted test letter; every suite that sed-substitutes enrich placeholders gains an `@enrich_icon_pr@` rule (`rg -l enrich_icon_github tests`: `helper.bash`, `reflow-fanout`, `reflow-host-colour`, `status-fold`, `status-autofold`, `pane-border-format`, `issue-stamp`, `issue-stamp-linear-provider`, `issue-backfill`). |
| `@window_pr_plain`/`@bridge_pr_plain`/pickers/`automatic-rename-format` | compatible (still `#<n>`), asserted unchanged |
| `status`, `@reflow_lines`, fold (`tmux-status-fold`) | changed in sidebar mode only (see Design); `status-fold-tests` (config-less `pkgs.tmux`, no `side-status`) stays on the non-sidebar path and must stay green; sidebar fold cases live in `reflow-sidebar-tests` |
| auto-fold (`scripts/tmux-status-autofold.sh`) vs sidebar width | changed: no-op when `@og_side_status` is `left` or `right`; `reflow-sidebar-tests` case: a covering float does not oscillate and the bar stays unfolded |
| marker `off` / placement switch on a running server | changed: reflow unsets the session `side-status` when the marker is `off`; test in `reflow-sidebar-tests` |
| live-conf integration checks with their own `mkTmux` import (menu-bind, float-drag, rename-bind, agent-repaint, dwindle, popup-float, float-tool, picker-kill, mirror-name, enter-bind, fingers-prune, wrapper-bin-path) | changed by default; pinned through `testConfArgs`/`testTmuxConfig` (explicit sites, not every `tmuxPkg = mkTmux` hit) |
| live checks on the default wrapper/conf (`float-nudge-drag`, `reflow-mirror-attach`, `tmux-next38-readiness`, tick-floor live, `reap-pane-hook`, `osc-133-dead-agent`, `client-theme`, `multi-client-env`, `conf-shell-quoting-integration`, `titles-conf-assertions`) | audited per check in step 9, each recorded as compatible or repointed at `testTmuxConfig`; remote-m2 shards compatible (grep only) |
| extraction matrix `01-defaults` and `packages.default` | unpinned: they render and ship the sidebar default |
| `@window_label_clipped` → anchor border title gate | known gap (follows top-bar fit in sidebar mode), documented in status-bar.md |
| reflow cache key `win_count:WIDTH:HEIGHT` and the activation reflow (no `--force`, `home-manager.nix:1315`) | changed: marker joins `cache_key`/`applied_key`; non-forced reflow test; `status-bar.md` line stating activation forces a reflow is corrected |
| sidebar PR chip vs `@pr_number none` sentinel, drafts, mirrors | reuses reflow's stamps (already gated); sidebar test sets `none`, unset and a real PR |
| `@og_status_autofolded 1` left over when autofold becomes a no-op | reflow's sidebar path clears an auto-owned fold; case in `reflow-sidebar-tests` |
| `reflow` line 273 (`@issue_branch` vs empty `@branch`) → label id dropped → dir basename | changed (bug fix), step 6b |
| #1157 manual-name path (`tmux-reflow-windows.sh:290`) copies `window_name` into `@window_label_rest_long` (the sidebar title) | compatible by design (a typed rename IS the label); `@window_manual_name` is unset on every live worker window (measured), so it does not explain the dir-basename rows; test 7(f) also covers a manual-name window showing the typed name |
| `tmux.conf.tmpl` ↔ `tmux.conf.reference.nix` byte identity across the flake matrix entries | new block + new args mirrored; add matrix entries for `placement=top` and `side=right,width=40` |
| Nix → `configToml` → `generator/config` → `initcfg` | new keys threaded, `config_test.go` + initcfg tests |
| unsupported tmux | `%if "#{side-status}"` false: no unknown option set, `@og_side_status` unset → reflow unchanged |
| absent: no other reader of `side-status`; `scripts/tmux-crew-dash.sh` untouched (out of scope) | absent |

## File list

- `generator/config/config.go`, `config_test.go` — `WindowList{Placement,Side,Width}`: enum validation like `splashRemote`; the integer default via its own `md.IsDefined("window_list","width")` branch in `applyDefaults` (like Dwindle) and a range check in `validate()` (no int handling exists to reuse).
- `generator/initcfg/render.go` (+ test) — `[window_list]` block with descriptions.
- `generator/render/sidebar.go` (new), `sidebar_test.go` (new), `status.go`, `status_test.go`, `render.go`, `keys.go` — block, row format, repo expr, `pr` icon.
- `config/tmux.conf.tmpl`, `config/tmux.conf.reference.nix`, `config/tmux.conf.nix`, `modules/home-manager.nix`, `flake.nix` — plumbing, mirrored text, matrix entries.
- `scripts/lib-enrich.sh`, `scripts/tmux-reflow-windows.sh` — PR glyph, repo predicate, sidebar mode.
- `tests/enrich.bats`, `tests/reflow-fanout.bats`, `tests/reflow-host-colour.bats`, the placeholder-table suites named in the consumer map, `tests/pane-border-format.bats` — regressions.
- `tests/reflow-sidebar.bats` (new) + a `reflow-sidebar-tests` check in `flake.nix` (nativeBuildInputs `(mkTmux pkgs)`, copies `coreScripts` plus that file, following `status-autofold-tests`) — sidebar reflow, fold, marker `off`, autofold no-op.
- `scripts/tmux-status-autofold.sh` — no-op in sidebar mode (the `reflow-sidebar-tests` check copies it and `lib-float-cover.sh`, as `status-autofold-tests` does).
- `docs/agents/status-bar.md` (also correct its line saying activation forces a reflow), `docs/agents/scripts.md` (reflow row: writes `side-status`/`status on`; autofold row: no-op in sidebar mode), `README.md`, `docs/agents/bridge-shipped-state.md` (only the repo-tag sentence if it states the old rule) — docs.
- `docs/superpowers/plans/…` (this file), `docs/diagrams/…` (issue/plan diagrams at ship).

## Steps

- [ ] **Step 1: red tests for the repo tag.** `generator/render/status_test.go`: invert the placed-mirror assertion in `TestCrewRepoTagEvaluates` (placed + `@bridge_repo noamsto/nix-config` + session dir `tmux-og` → tag contains `nix-config `; placed + `@bridge_repo noamsto/tmux-og` → empty; placed with no `@bridge_repo` and no `@crew_repo` → empty, not `.`). Run `cd generator && go test ./render -run TestCrewRepoTagEvaluates` → fails on the placed cases (red evidence, record it).
- [ ] **Step 2: implement the repo expr.** `status.go`: `crewRepoName` expr const + `crewRepoTag` built from it; update the doc comment (placed windows now show it). Same command → green.
- [ ] **Step 3: mirror the predicate in reflow + reference.** `scripts/tmux-reflow-windows.sh` `FMT` repo field and its comment, `config/tmux.conf.reference.nix` `crewRepoTag`; `tests/reflow-fanout.bats`: a placed mirror with `@bridge_repo` gets `@window_repo_disp` and is charged. The case forces the grid (narrow width) or asserts the width charge through label clipping, as `reflow-host-colour.bats:244` does, because `@window_repo_disp` is empty in single-line mode. `config/tmux.conf.reference.nix` has no `crewRepoTag` symbol: the predicate is inlined in its `status-format[1]` line (~1084), edit it there. Run the reflow-fanout check (find the name with `rg -n reflow-fanout flake.nix`) → green.
- [ ] **Step 4: PR glyph, test first.** `tests/enrich.bats`: `split_pr_badge " D S #247"` → `REPLY_NUM` is the substituted `ENRICH_ICON_PR` test letter followed by `247` (the harness sed-substitutes placeholders; the U+F407 default is pinned in a Go table test and the Nix table), issue label tests keep `#`. Update the `reflow-fanout.bats:443` / `reflow-host-colour.bats:288` assertions and add the `@enrich_icon_pr@` rule to every placeholder table in the consumer map. Red, then add `pr` to `enrichIconDefaults` (Go keys.go, Nix tmux.conf.nix) with `# nerd: nf-oct-git_pull_request (U+F407)`, `ENRICH_ICON_PR="@enrich_icon_pr@"` and the substitution wherever `@enrich_icon_github@` is replaced, `split_pr_badge` composes glyph+number. Green gate: the enrich, reflow-fanout, reflow-host-colour, status-fold, status-autofold, pane-border-format, issue-stamp* and issue-backfill checks + `cd generator && go test -race ./...` (not only enrich.bats). Also fix the icon-key lists in docs/comments (`generator/initcfg/render.go:64`, `modules/home-manager.nix:726`, `config/tmux.conf.nix:133-134` and the "nine defaults" comment near :981). Note in the PR that the glyph is kept in a named variable.
- [ ] **Step 5: config group, test first.** `generator/config/config_test.go`: defaults (`side`,`left`,36), explicit values, invalid placement/side/width (≤0 or > 200) rejected. Red → add `WindowList`, `enumField` entries (follow `splashRemote`), the width default and range check described in the file list. Green.
- [ ] **Step 6: Nix plumbing.** `modules/home-manager.nix` `windowList` options with descriptions (placement/side/width), `config/tmux.conf.nix` args + `configToml` keys, `generator/initcfg/render.go` `[window_list]` (test the rendered TOML round-trips), `config/tmux.conf.reference.nix` arg list. Check: `nix flake check --no-build --accept-flake-config`.
- [ ] **Step 6b: issue-stamp drop, red/green (Required 4, third bullet).** First, evidence on the live server for the windows that showed the basename: read `@window_label_id`, `_id_disp`, `_rest_long`, `_disp`, `@branch`, `@issue_branch`, `@issue_id`, `@issue_title`, `@window_manual_name`, `automatic-rename` and the rendered session `status-format[1..4]`; record them in the PR. Then `tests/reflow-fanout.bats`: a window with `@issue_id #99`, `@issue_branch feat/99-x`, empty `@branch` and a worktree-named `pane_current_path` must keep `@window_label_id` (red today: line 273 drops it and the label is the dir basename); a window whose non-empty `@branch` differs from `@issue_branch` still drops the stale id (existing behaviour kept). Fix `tmux-reflow-windows.sh:273`: only a non-empty `$branch` counts as evidence of a branch change. Run the red test against the unfixed script first and record the assertion failure, then green.
- [ ] **Step 7: sidebar format, test first.** `generator/render/sidebar_test.go` (scratch tmux, same harness as `TestCrewRepoTagEvaluates`, factored into a shared helper): evaluate the row format with `display-message -p` over a 3-window session and assert, after stripping `#[…]`: (a) one `#[nl]` per window and `range=window|<index>` per row; (b) current window row carries `list=focus`; (c) codename + repo tag + `@bridge_host` + `#N` appear for local and placed-mirror windows, mirror uses `@bridge_crew_name` and `@bridge_crew_color`; (d) the PR chip renders the stamps: with `@window_pr_glyph " X "` and `@window_pr_num "<U+F407>430"` the stripped row contains `X <U+F407>430` and no `#430`, while the issue id keeps `#1999`; with `@pr_number none` and empty stamps no chip, no `none` and no stray glyph appear; a mirror row works from stamps alone (a Go test also pins `enrichIconDefaults["pr"]` = U+F407); (e) with `@window_label_rest_long` of 200 chars and width 36 the stripped row is ≤ 35 cells and the title ends in `…` while index/icon/age/PR chip are intact; (f) `window_name` never appears (sentinel); a typed-rename label is just `@window_label_rest_long` stamped directly (reflow's #1157 path is covered in bats, the Go sandbox cannot run reflow). Red (no function yet) → implement `sidebar.go`: `sideStatusRow(cfg)` and `SideStatusBlock(cfg, p)`; wire `Data.SideStatusBlock`; green.
- [ ] **Step 8: block gating test.** In `sidebar_test.go`: block for `placement=side` is `%if "#{side-status}"` … `%endif` with `@og_side_status left`, width, style, format; `placement=top` sets `@og_side_status off` and no format; running the rendered block through a scratch tmux whose `side-status` is unsupported is not possible, so assert statically that every `side-status*` line is inside the `%if` and that the block is the only emitter (grep the rendered conf). `tmux source-file` of the block on the live-version scratch server succeeds, `show -gv @og_side_status` reads back, and `show -gv side-status-format` equals the generated row (a bare unindexed set on an array option must not be what is emitted).
- [ ] **Step 9: template + reference.** Add `{{.SideStatusBlock}}` to `config/tmux.conf.tmpl` after the `status 2` section, the identical literal text to `tmux.conf.reference.nix`, plus flake matrix entries `14-side-top` (`windowListPlacement = "top"`) and `15-side-right` (side right; width 40 also goes into the existing `13-leaf-values`, which exists for non-default leaf values); name the args once (`windowListPlacement`, `windowListSide`, `windowListWidth`; TOML `[window_list] placement/side/width`; module `programs.tmux-og.windowList.*`); add `testConfArgs`/`testTmuxConfig` and audit and repoint the live checks exactly as listed in the Design bullet (record each disposition in the PR); update the "Five of the eleven" comment in `13-leaf-values` when width is added; `nix flake check` extraction diff stays green (`01-defaults` unpinned).
- [ ] **Step 10: reflow sidebar mode, test first.** New `tests/reflow-sidebar.bats` with its own `reflow-sidebar-tests` flake check on `(mkTmux pkgs)` (copy only the files read, per the repo rule; `status-fold-tests` stays on `pkgs.tmux`): with `@og_side_status left` set globally, after reflow the session has `status on`, no session `status-format` override, `@reflow_lines` 1, `side-status left`; `prefix + Z` fold (`@og_status_folded 1` + `--force`) gives `side-status off` and the folded `status-format[0]`; unfold restores `side-status left` and unsets `status-format`; marker flipped to `off` plus a **non-forced** `reflow` at the same width (cache key includes the marker) unsets the session `side-status` and restores the old `status N`; `tmux-status-autofold` with a covering float under the sidebar stays a no-op (no fold, no oscillation over repeated runs); with `@og_side_status` unset the existing multi-row behaviour and `status N` are unchanged (assert the existing `tests/reflow*.bats` still pass). Red → implement in `tmux-reflow-windows.sh` (read the marker in the fast-path `display-message`, add it to the `IFS` read, gate the `status_lines`/`status-format` writes and the `side-status` set/unset; `@reflow_lines`) and `tmux-status-autofold.sh` (marker in its existing `display-message`, early exit). Green; `shellcheck` + `shfmt`.
- [ ] **Step 11: border host regression.** `tests/pane-border-format.bats`: placed mirror with `@bridge_win 1`, `@bridge_host tp-g6`, `@crew_dispatcher_host halo` → anchor border expansion contains `⇄ tp-g6` and not `halo`; a window-level dispatcher `pane-border-format` override still wins (existing precedence test) so the test documents where `⇄ halo` can come from. Green already (no production change): record that the bug could not be reproduced, and the dispatcher-side lines.
- [ ] **Step 12: docs.** `docs/agents/status-bar.md` (new "Side status window list" section, fold behaviour, the `automatic-rename` finding, repo tag rule update for #1165/#1267 text, PR glyph), `README.md` option table for `windowList`, option descriptions already in the module. `rg` the old rule ("not a `@bridge_placed` mirror") and fix every statement.
- [ ] **Step 13: full local gate.** `nix build .#default`, `nix build .#lint --accept-flake-config`, `nix flake check --no-build --accept-flake-config`, then `nix flake check` (or `nix run --inputs-from . nixpkgs#nix-fast-build -- --no-nom --skip-cached --flake .# --select …`, selecting every touched check including `reflow-sidebar-tests` and the 16 live-conf integration checks): generator go tests/lint, bats checks above, conf assertions, extraction diff. Fix findings at the source.
- [ ] **Step 14: live manual check (private socket).** Scratch server per the CLAUDE.md pattern (`TMUX_TMPDIR`, `CLAUDE_STATUS_DIR`, `XDG_DATA_HOME`, `-L probe`), loading the built conf: 14 windows including a placed-mirror window, 24-row pty attached via a python `pty` harness (`python3 -I`, script in the scratchpad). Capture with `tmux capture-pane` (client pane via the harness' screen dump) showing one row per window, current window scrolled into view when windows > rows (select window 14, then window 1), and click-to-select by sending an SGR mouse press (`ESC[<0;5;R M`) on a row and reading `display -p '#{window_index}'`. Paste the capture in the PR. If the default `MouseDown1SideStatus` does not select, add an explicit `bind -N '<note>' -T root MouseDown1SideStatus` (`-N` is required by `bind-note-assertions`) to the block (and the reference) and re-run.

## Acceptance map

| item | evidence |
| --- | --- |
| Go renderer tests (sidebar only when supported, fallback unchanged, repo tag shown/hidden, bridged row, title truncates first, PR glyph vs `#`) | steps 1, 2, 7, 8; `cd generator && go test -race ./...` |
| Mirror host fix covered | step 11 test + documented dispatcher-side follow-up |
| Live next-3.9 check with capture | step 14, capture in the PR |
| `nix build .#lint --accept-flake-config` | step 13 |
| `nix flake check --no-build` | step 13 |
| Go tests pass, CI checks build | step 13 |

## Post-cap amendments (escalated: the critic's third verdict was `revise`; the revision cap was spent, so these were verified against the code and folded in without another critic pass)

1. **`@reflow_key` format.** The marker is appended to `cache_key` (line ~131) and `applied_key` (~381) **only when non-empty**, so a tmux without `side-status` keeps `N:W:H` byte for byte (no trailing empty field, honouring the rule at `tmux-reflow-windows.sh:101-104`). Consumers pinned to the old key: `tests/reflow-fanout.bats:149` (`3:200:0`, config-less, marker unset: unchanged) and `tests/tmux-next38-readiness.bats:141`/`:558` (`10:36:0`) plus its line-65 regex: step 9 updates them to the key of whichever conf the check ends up on (`10:36:0:off` on `testTmuxConfig`) and checks the regex. Note the key in `docs/agents/performance.md` and `status-bar.md`. The marker field goes before `@bridge_nudge` in reflow's fast-path `display-message`, which must stay last.
2. **Bridge mirror sizing.** Three Go sites size a mirror from `client_width x (client_height - status lines)` and ignore side-status columns: `picker/remotebridge/cmd/daemon/main.go` `readClients`, `picker/remotebridge/daemon/reveal.go` `clientViewsFormat` (-> `clientGeoms`), `picker/remoteopen/local.go` `parseMirrorArea`. With the sidebar on, the visible width is `client_width - side-status-width`, so mirrors would be pinned too wide and clipped. Decision: subtract the sidebar width (the marker-gated expression `#{?#{||:#{==:#{side-status},left},#{==:#{side-status},right}},#{side-status-width},0}` appended to each format, subtracted in the parsers), Go table tests for the three parsers, one live case on `mkTmux` (mirror window width = client_width - side-status-width), and `docs/agents/bridge-daemon.md` updated. Added to the consumer map and file list.
3. Step 6b live evidence must also record why `@branch` stays empty on an affected window (`tmux-issue-stamp.sh` writes `@branch` before `@issue_branch`, and `tmux-update-icons.sh:874-889` re-polls an empty `@branch` every tick, so the dropped-id state is persistent only when git fails in `pane_path` or the pane is outside the worktree); add a case showing the new rule keeps a stale id when a pane `cd`s into a non-git dir, or justify it in the PR.
4. Sidebar codename uses the bar's gate: a local window's `@crew_name` only while `@window_has_agent`, mirrors unconditionally.
5. Step 9 audit list adds `sidebar-tests`, `grid-refit-tests`, `pane-pref-width-tests` (grep-only on `TMUX_OG_CONF`: compatible) and records `titles-conf-assertions` as compatible (no client, reflow never runs). Add one float drag under the left sidebar to step 14's manual check, since every live drag check is pinned to `top`.
6. `scripts/tmux-default-size.sh` ignores the sidebar when sizing new detached sessions: cosmetic, documented in `status-bar.md`.
