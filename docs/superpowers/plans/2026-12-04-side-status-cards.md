# Side-status window list as rounded cards (#1387)

## Verified on a scratch server (built `tmux`)

- `#{p<N>:…}` takes a literal N only (`#{p#{@n}:x}` prints `p12:x`), so it cannot pad to a width that follows `side-status-width` (live-resizable by `tmux-sidebar-resize`).
- `#{R:<str>,<count>}` expands its count, so `#{R: ,#{e|-:I,#{w:content}}}` pads by display width. A non-positive count draws nothing. `#{w:}` ignores `#[..]` styles and counts Nerd Font glyphs as measured.

## Geometry (W = `side-status-width`)

The old usable row width is W-1 (the separator takes the last cell). A card row is `" " + box`, box width B = W-2, so the line is W-1 cells:

| row | text | cells |
| --- | --- | --- |
| top | ` ╭` + `R(─, W-4)` + `╮` | W-1 |
| content | ` │ ` + content + `R(' ', I - w:content)` + ` │` | W-1 |
| bottom | ` ╰` + `R(─, W-4)` + `╯` | W-1 |
| gap | one blank row | — |

Inner width I = W-6. Title budgets fall by 5 (`W-2` → `W-7`), the repo-drop threshold is `used > I` (was `> W-1`).

## Steps

1. `generator/render/sidebar.go`: split `sideRow` so the one/line1/line2 contents carry no range, `#[nl]` or `list=` markers; add a frame helper wrapping each content in border cells and the pad. Top border opens the range (current: `list=focus`), bottom border closes it (current: `list=on`), a gap row keeps `range=window|N`. Border style: mauve (current) or `@og_c_dim` (others).
2. Update the sidebar budgets/threshold as above.
3. `config/tmux.conf.reference.nix` `sideStatusRow`: regenerate from the Go output.
4. `generator/render/sidebar_test.go`: adjust width/structure tests; add tests for constant right-border column within a card, top/bottom rows at W-1, current card mauve vs dim others, and range/list markers on every row.
5. Re-measure the typical fixture (34 cells of content → W = 40) and the bridge row (42 → 48); update `windowListWidthDefault`, the Nix default, the README, and `docs/agents/status-bar.md`.
6. Verify on a scratch server with the built tmux (`capture-pane -e`) with three windows, attach to the PR; run `nix build .#default`, `nix flake check`, `nix build .#lint`.

## Revision 1 (plan-critic: revise)

- **Ranges are per row.** Every row (top, each content row, bottom, gap) opens `#[range=window|#{window_index}]` and ends `#[norange]#[nl]`. On the current card the top border's open carries `list=focus` and the bottom border ends `#[norange list=on]`; no content row carries a list marker.
- **Padding probe** is `#{w:}` of the drawn content (`#{w:}` ignores `#[..]`, verified above); the content expression is repeated per row, roughly doubling the format. Right border re-applies the border style after the content. On a sidebar too narrow for the always-kept segments the pad count goes negative and draws nothing, so the right `│` shifts; documented in `status-bar.md`, the border-column test uses fixtures that fit.
- **Dim role** `@og_c_dim` (the age tint already used in the row; `docs/agents/theme.md` gives Latte a darker pair for the same role).
- **Width default sites** (35 → 40): `generator/config/config.go` `windowListWidthDefault`, `config/tmux.conf.nix:100`, `modules/home-manager.nix:916`, README `width = 35` and the 43 bridge advice (→ 48), `cfgWidth` in `sidebar_test.go`, `tests/sidebar-live.bats:47`. `flake.nix` render-matrix entries 13 and 15 set `windowListWidth = 40` to move off the default: change them to 45 so entry 13 still proves the option reaches the conf.
- **Tests, `sidebar_test.go`:** `entries()` groups a card's raw rows (top, content…, bottom, gap); a content view drops border and gap rows and strips the frame so `rows()/titles()/lines()` and the content tests stay; `TestSideStatusRowStructure` is rewritten for card markers; width pins become whole rows ≤ W-1 and content ≤ W-6 (kept 29 → 34; narrowest width in `TestSideStatusRowWidths` raised); bridged-chip fixture re-measured at 40.
- **`tests/sidebar-live.bats`** (outside the listed scope but required): width assertion → 40; the row parser skips border/gap rows and strips the frame before its row-count, line-1-prefix and line-2-alignment checks.
- **Reference conf:** regenerate `sideStatusRow` with a throwaway go test printing `quoteConfigString(sideStatusRow(...))`, check Nix `''` escaping, confirm via the `nix flake check` conf diff.

## Revision 2 (plan-critic: revise)

- `generator/config/config_test.go` pins 35 (the "absent" case and `TestWindowListDefaultsFunc`): compare against `windowListWidthDefault`; the explicit case at width 40 moves to 45 so it still overrides the default.
- The test content view also trims the trailing pad before the right border, so measured content widths (typical = I, zoom, bridged chip at I+1) stay meaningful; bridged figure re-measured, not assumed. The whole-row ≤ W-1 pin excludes narrow widths whose always-kept segments overflow (`max(width-1, kept)` as today).
