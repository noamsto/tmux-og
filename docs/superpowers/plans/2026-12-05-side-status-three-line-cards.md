# Side-status cards: three-line layout, crew-coloured borders, active mark, index on the top border, no border overflow (#1402)

Closes #1402. Builds on #1401 (merged: cards stack with no gap row, line 2 at the card's
content edge). Scope addition (dispatcher directive, owner): the prefix-held window index
moves out of the content rows into the card's top border, right-aligned.

## Mechanism (current → intended)

`sideStatusRow` (`generator/render/sidebar.go`) is the global `side-status-format` value: a
blank pad row, tmux's list header, then `#{W:<other>,<current>}` — one card per window.
Today each card is a rounded frame (`╭─╮ │ ╰─╯`, one dim/mauve colour for every card)
around one or two content rows; the index is the first content segment while
`#{client_prefix}` is held, every width charge measures it, and the pad count
`#{e|-:I,#{w:content}}` goes **negative** when the always-kept segments exceed
`I = side-status-width - 6`, so the right `│` shifts out of column.

This change:

1. **Three content rows** when a window has both an identity item and a status item:
   line 1 identity + references (crew name, repo tag, host, issue id, PR chip), line 2
   status (icons, age, zoom marker), line 3 title. Row count stays a function of which
   options are set — never of width or the prefix.
2. **Clipping instead of a negative pad.** Every content row (drawn and probe) is wrapped
   in `#{=/L/…:…}` with `L = #{e|-:#{side-status-width},7}` (= `I - 1`), so the drawn row
   is at most `L` cells plus the one-cell `…`, and the pad is never negative.
3. **Crew-coloured frames.** A card whose window has a crew colour draws its frame in it;
   others keep `@og_c_dim` (non-current) / `@thm_mauve` (current).
4. **Active card mark.** The current card uses the heavy frame `┏━┓ ┃ ┗━┛`, and every row
   of it carries a `▌` in the leading margin cell (`@thm_mauve`).
5. **Index on the top border.** With the prefix held the top rule reads
   `╭──────── 3 ─╮` (`┏━━━━━━━━ 3 ━┓` on the active card): the rule is shortened by the
   cell width of ` N ` so the row stays exactly `side-status-width - 1` cells and the
   corner stays in its column. Without the prefix it is the plain rule. Content rows never
   carry the index in either state, so no content budget, pad or probe charges it.

### Row-count predicate (state-only)

- `identity` = `codenamePlain + repoPlain + hostPlain + id + chipPlain`
- `status`   = `#{@window_icon_display}` + `ageProbe` + `sideZoom`
  (`ageProbe` = `#{?#{@window_claude_ago}, #{@window_claude_ago},}`)
- `legacy`   = today's `meta` = `codenamePlain + repoPlain + hostPlain + id + ageProbe + chipPlain`

```
rows = #{?#{&&:<identity>,<status>}, <three>, #{?#{==:<legacy>,}, <one>, <two>}}
```

`identity && status` → three rows. Otherwise today's rule is untouched: `legacy` non-empty
→ two rows, empty → one row. So an icon-only or zoom-only window stays one row, an
age-only window stays two (age is in `legacy`). The zoom marker is a status item per the
task, so zooming a window that has identity does add a row — that is a live flag, not an
option, and the rewritten doc paragraph must say so rather than claim "state-only".

### Content rows

| layout | line 1 | line 2 | line 3 |
| --- | --- | --- | --- |
| one (no identity, no age) | `base + iconDrawn + title1 + sideZoom` | — | — |
| two (legacy, unchanged but index-free) | `base + codename + repoOf(repo) + host + idStyle + id + tail + suffix` | `base + title2` | — |
| three (new) | `base + codename + repoOf3(repo) + host + idStyle + id + tail + idGap + chip` | `base + #{@window_icon_display} + age + sideZoom` | `base + title2` |

Line 2 of a three-row card has no index and starts at the content edge. It carries `base`
because the style in force at that point is the frame's, and the raw
`#{@window_icon_display}` (no trailing space), like `suffix` does: the leading space of
`age`/`sideZoom` separates the pieces, so `ICO 12m` and `ICO 󰁌` are single-spaced and an
age-only line 2 is indented one cell.

`idx` is gone from `line1`, `line1Probe`, `one`, `oneProbe` and `used`; `budgetIdx` is
gone (`budgetFull1 = budgetFull - 1`, then `budget1 = budgetFull1 - (zoom + icon)` — the
one-row title keeps one more cell because its own ellipsis lands beyond its budget and the
row clip would otherwise eat the zoom marker). `suffix`, `title1`, `title2`, `repoOf`,
`otherMeta`, `titleOf`, `budgetFull` (`W - 7`) are otherwise unchanged. The three-row
line 1 uses `chipGap` before the chip, drawing the space only when both id and chip are
present, so `#1999 P 430` keeps its space with the fixture's unpadded glyph and an id-only
line 1 does not end in a stray separator. `line1Probe3` mirrors it: `codenamePlain +
repoOf3(repoPlain) + hostPlain + id + chipGap + chipPlain`.

**`repoOf3` (line-1-only segments).** The three-row line 1 no longer carries the icon or
age, so the repo-drop test must not be satisfied by a segment that moved to line 2, or a
repo-only card would drop its repo and draw a bare line 1 (today's "line 1 is never a bare
index" invariant). `repoOf3` keeps the shared `used` charge (over-charging the status items
is safe: it drops the repo earlier, never later, so the chip stays whole) and tests the
"another segment remains" arm against line 1's own segments:

```go
otherMeta3 := p.codenamePlain + p.hostPlain + id + p.chipPlain
repoOf3 := func(tag string) string {
    return "#{?#{&&:#{e|>:" + used + "," + inner + "},#{!=:" + otherMeta3 + ",}},," + tag + "}"
}
```

So a repo+icon card keeps its repo (`otherMeta3` empty) and a repo+codename+icon card drops
it on overflow, exactly as the two-row rule does today.

### Frame, margin, index, clip

```go
crewColor := "#{?@bridge_crew_color,#{@bridge_crew_color},#{?@window_has_agent,#{@crew_color},}}"
fallback  := "#{@og_c_dim}"        // current: "#{@thm_mauve}"
border    := "#{?" + crewColor + ",#[fg=" + crewColor + "#,bg=#{@thm_bg}#,nobold]," +
              "#[fg=" + fallback + "#,bg=#{@thm_bg}#,nobold]}"
margin    := " "                   // current: "#[fg=#{@thm_mauve}#,bg=#{@thm_bg}#,nobold]▌" + border
side      := "│"                   // current: "┃"
l, r, dash := "╭","╮","─"          // current: "┏","┓","━"   (bottom: "╰","╯" / "┗","┛")
clip      := "#{=/#{e|-:#{side-status-width},7}/…:"
idxSeg    := "#{?#{client_prefix}, #{window_index} ,}"
idxW      := "#{w:" + idxSeg + "}"
```

- top rule: `open + border + margin + l +
  "#{R:<dash>,#{e|-:#{e|-:#{side-status-width},5},idxW}}" + idxSeg + dash + r + end + "#[nl]"`
- bottom rule: `open + border + margin + l2 + "#{R:<dash>,#{e|-:#{side-status-width},4}}" + r2 + end + "#[nl]"`
- content row: built from the existing `content()` closure's shape (it already ends
  `border + " " + side + "#[norange]#[nl]"`; there is no `end` parameter). Only the pad
  argument changes:

```go
content := func(c string) string {
    return rangeOpen + border + margin + side + " " +
        clip + c + "}" +
        "#{R: ,#{e|-:" + inner + ",#{w:" + clip + c + "}}}}" +
        border + " " + side + "#[norange]#[nl]"
}
```

  The four closing braces close, in order, the `clip` (`#{=/`), `#{w:`, `#{e|-:` and
  `#{R:` — one more than the terse sketch above suggests, because `clip` itself opens a
  nested `#{=/#{e|-:…}`.
- `list=focus` stays on the current card's top rule, `list=on` on its bottom rule, and every
  row keeps its own `range=window|#{window_index}`.

Top-rule width in both prefix states: `margin(1) + l(1) + D + idxW + dash(1) + r(1)` with
`D = W - 5 - idxW` → `W - 1` cells, so the corner column never moves. `#{w:}` ignores
`#[…]`, and `format_trim_left` skips `#[…]` too, so the pad measures the clipped **drawn**
content, not a plain probe: `#{=/L/…:}` also appends its ellipsis when the visible width is
exactly `L` and the value ends in a style directive, so a plain probe would undercount by
one cell and shift the right `│`. `…` is appended beyond `L`, so the row is at most `I` cells
and the pad is at least 0. Verified on the pinned tmux.

Sub-clamp note (document, do not guard): below `side-status-width` 8, `L ≤ 0` and `#{=/L/…:}`
is no longer a left clip (a negative limit keeps the tail); the supported range is the
config's 10..200 and the keyboard clamp is 10, so no shipped path reaches it. The existing
width-6 case in `TestSideStatusRowTitleClips` stays valid: it asserts only that the title is
hidden, which `titleOf`'s `budget < 2` guard still does.

## Files

- `generator/render/sidebar.go` — `sideRow`/`sideRowPieces` rework.
- `generator/render/sidebar_test.go` — fixture, helpers, frame/index assertions, new tests.
- `tests/sidebar-live.bats` — `first_content_row` heavy-frame support, a top-border helper,
  the index-on-the-top-border test.
- `config/tmux.conf.reference.nix` — frozen `sideStatusRow` string, regenerated byte-identically.
- `docs/agents/status-bar.md` — "Rows" paragraph and the width/measurement paragraph.
- `README.md` — "Window list side bar".
- `docs/diagrams/2026-12-05-feat-1402-side-status-cards-three-line-layout-crew-{issue,plan}.{d2,svg,svg-dark}`.
- `docs/superpowers/plans/2026-12-05-side-status-three-line-cards.md` — this plan.
- `REVIEW_NOTES.md` (worktree root, never committed) — the contract map and finding ledger.

## Steps

- [ ] **Step 0: contract map (before coding).** Write `REVIEW_NOTES.md`: producer
  `sideStatusRow` (`generator/render/sidebar.go`); transport `render.Build` →
  `config/tmux.conf.tmpl`/`config/tmux.conf.nix` (`generatedConf`, `config/tmux.conf.tmpl:378`);
  consumers `config/tmux.conf.reference.nix` (byte-diff, `tmux-conf-extraction-assertions`),
  `generator/render/sidebar_test.go` (scratch-tmux expansion), `tests/sidebar-live.bats`
  (real wrapper + pty client), `docs/agents/status-bar.md` + `README.md` (prose). No script
  reads the format. Mark each edge changed/compatible. Append the red/green line in Step 1
  and the re-review result later. `--add`-free; no secrets.

- [ ] **Step 1: tests first (red).** `generator/render/sidebar_test.go` and
  `tests/sidebar-live.bats`.
  - `newSideFixture`: drop the `@window_icon_display`/`@window_claude_ago` defaults
    (`ICO0`/`ago0`), so the base 3-window fixture is identity-only and keeps today's
    two-row shape; tests that need status items stamp them explicitly. Keep the
    `#{client_prefix}` → `@og_prefix_probe` replacement.
  - `entries()`: allow 1..3 content rows (`len(e.rows) < 1 || len(e.rows) > 3`) **and
    change its content-row detector**: `plain(row)` starts `" │ "` for a non-current card
    but `" ▌┃ "` for the current one, so the guard becomes
    `strings.HasPrefix(plain(row), " │ ") || strings.HasPrefix(plain(row), " ▌┃ ")`; the
    new-card heuristic at line 147 becomes
    `strings.HasPrefix(plain(row), " ╭") || strings.HasPrefix(plain(row), " ▌┏")`.
    Without this every `entry`/`rows`/`lines`/`titles` call meets the current card (the
    fixture selects window 0) and `t.Fatalf`s in `entries`' own `len(e.raw) != len(e.rows)+2`
    check before any assertion runs.
  - `frameContent`: handle both frames. Drop a leading `▌` from the raw row, then cut the
    left frame on `" │ "` or `"┃ "` and the right frame on `" │#[norange]"` or
    `" ┃#[norange]"` (the current card's row has no `" │ "` substring at all).
  - Drop every content-row index expectation (the index is no longer in content): the
    `"N: "` prefixes and `noIndex`/bare-index regexes in `TestSideStatusRowPlainWindowIsOneRow`,
    `TestSideStatusRowLine2StartsAtContentEdge`, `TestSideStatusRowAgentWindowTwoRows`,
    `TestSideStatusRowTags`, `TestSideStatusRowPRChip`, `TestSideStatusRowPRChipSpaceIsCharged`,
    `TestSideStatusRowNoIssueIDHasNoDoubleSpace`, `TestSideStatusRowIconOnlyIsOneRow`,
    `TestSideStatusRowRepoBesideIconDrops`, `TestSideStatusRowIconOnlyWidths`,
    `TestSideStatusRowPRChipSpacesIconFromNumber`, `TestSideStatusRowPRChipIconEdgeCases`,
    `TestSideStatusRowRepoOnlyKeepsTag`, `TestSideStatusRowTitleClips`,
    `TestSideStatusRowKeepsTagsBeforeRepo`, `TestSideStatusRowShorterTagsKeepRepoAndTitle`,
    `TestSideStatusRowMirror` (`"1: title1"` → `"title1"`), `TestSideStatusRowStructure`.
    This list is a floor, not an exhaustive one: with the fixture change plus the three-row
    split, several of these tests move icon/age off line 1, so `l[0]`/`l[1]` are no longer
    line 1/title — reassign each expectation per the layout table above, then run the
    command below to confirm none was left behind.
  - Rewrite `TestSideStatusRowIndexOnlyWithPrefix` around the top border: with the prefix
    off the top rule is the plain rule and every content row is byte-identical to the
    prefix-on state; with it on the top rule carries ` N ` and the content rows are still
    identical (the repo-drop boundary no longer depends on the prefix).
  - Update the tests that assert the old frame/shape:
    `TestSideStatusRowCardBorderColours` (accept `┃` on the right),
    `TestSideStatusRowRightBorderColumnIsConstant` (accept `┏┓┗┛` and `▌`; add widths 10,
    20, 35, 60), `TestSideStatusRowNoIssueIDHasNoDoubleSpace`,
    `TestSideStatusRowTypicalRowFitsDefaultWidth` (line 1 identity only),
    `TestSideStatusRowKeepsTagsBeforeRepo`, `TestSideStatusRowShorterTagsKeepRepoAndTitle`,
    `TestSideStatusRowBridgedKeepsChip` (now clipped to `I`, not `I+1`),
    `TestSideStatusRowNeverWiderThanSidebar`, `TestSideStatusRowTitleClips`,
    `TestSideStatusRowPRChipSpaceIsCharged`, `TestSideStatusRowIconOnlyIsOneRow` (its second
    half — icon + codename — now draws **three** rows: line 1 `ghost`, line 2 `ICOX`,
    line 3 the title), `TestSideStatusRowRepoBesideIconDrops` (repo+icon is now three rows:
    line 1 keeps the repo, line 2 carries the icon), `TestSideStatusRowWidths` (its
    "line 1 is never clipped" comment is now false; expectations unchanged).
  - New tests:
    - `TestSideStatusRowThreeRows` — a window with crew name + repo + host + issue + chip +
      icon + age draws three rows: line 1 identity (no icon/age), line 2 icons+age, line 3
      title; clearing the status items drops it to two rows and clearing everything to one.
    - `TestSideStatusRowCrewFrameColour` — `@crew_color` on a local agent window
      (`@window_has_agent 1`) and `@bridge_crew_color` on a mirror colour the whole frame
      (top, both sides of every content row, bottom); a window without either keeps
      `@og_c_dim` (non-current) / `@thm_mauve` (current).
    - `TestSideStatusRowActiveCardMark` — only the current card draws `┏━┓ ┃ ┗━┛` and a `▌`
      in the leading margin of every row, in `@thm_mauve`.
    - `TestSideStatusRowNoRowOverflowsBorder` — widths 10, 20, 35, 60 × prefix on/off for a
      card with crew name + repo + host + issue + PR chip + icons + age: every row of every
      card is exactly `side-status-width - 1` cells and the last cell is the right frame
      char in one column.
    - `TestSideStatusRowIndexOnTopBorder` — both prefix states at widths 10, 20, 35, 60:
      the top rule is `side-status-width - 1` cells with its right corner in the same
      column as the content rows; with the prefix on it carries ` N ` right-aligned and
      with it off it carries no digit; the content rows are identical in both states.
  - `tests/sidebar-live.bats`: `first_content_row` must match the current card's content row
    too — `plain(row)` starts `" │ "` for a non-current card and `" ▌┃ "` for the current
    one (the test's window is the current one), so accept both and strip the `▌` margin
    before cutting `" │ "`/`"┃ "` and `" │"`/`" ┃"`. Add a `first_border_row`-style helper
    and rewrite "the sidebar draws the window index only while the prefix key is held" to
    assert the index on the **top border** (present while the prefix is held, absent
    otherwise) and the top border's cell count in both states. The one/two-row test keeps
    its expectations and its `line1[$n] != "$n: "*` check (now true by construction).
  - Command: `cd generator && go test ./render/ -run TestSideStatusRow -count=1`
    (expected: FAIL on the new/updated assertions — red — but compiling). The bats file is
    only syntax-checked by `bats` itself in Step 4 (`bash -n` does not parse bats syntax).

- [ ] **Step 2: implement the renderer (green).** `generator/render/sidebar.go`.
  - Hoist `ageProbe`; add `crewColor`, `border` (per current), `margin`, `side`, corners,
    dash, `clip`, `idxSeg`, `idxW`; wrap every content row in `clip` (drawn and probe);
    move the index into the top rule.
  - Add the `identity`/`status` predicates, `otherMeta3`/`repoOf3` and the three-row content,
    selected by `#{?#{&&:identity,status},…,{?#{==:legacy,},one,two}}`; drop `idx`/`budgetIdx`
    from the content and from `used`; leave the one- and two-row shapes (minus the index),
    `repoOf`/`used`/`otherMeta`, `titleOf` and `budgetFull` otherwise unchanged.
  - Update the `sideRow` doc comment (row rules, clip, frames, margin, top-border index).
  - Command: `cd generator && go test ./render/ -run TestSideStatusRow -count=1` and
    `go vet ./render/`. Expected: PASS.

- [ ] **Step 3: frozen reference.** `config/tmux.conf.reference.nix`.
  - Extract the new row from the built renderer and substitute it into the
    `sideStatusRow = "…"` line (line 431), leaving every other byte untouched: a temporary
    `generator/cmd-dump-row/main.go` printing `render.SideStatusBlock(cfg)` with
    `config.Defaults()`, take the text between `side-status-format "` and the closing `"`,
    then `python3` rewrites that one line (`"`/`\`/`$` are absent from the row). Delete the
    temporary program.
  - Command: `nix build .#default` and
    `nix build .#checks.$(nix eval --raw --impure --expr builtins.currentSystem).tmux-conf-extraction-assertions`
    (the extraction assertion diffs the generated conf against the reference). Expected:
    PASS. The full `nix flake check` waits for Step 4.

- [ ] **Step 4: docs.**
  - `docs/agents/status-bar.md` "Rows": rewrite the one/two-row description into the
    three-line rule, the top-border index (no content budget charges it), the clip
    (`L = W - 7`, `…` beyond, sub-clamp note), the crew-coloured frame and the heavy active
    frame + `▌` margin. State three things the reader would otherwise read as bugs: the
    frame predicate is the window arm of the pane-border chain only
    (`@bridge_crew_color`, else `@crew_color` while `@window_has_agent`) and ignores the
    per-pane role colours; the zoom marker counts as a status item per the task, so zooming
    a window that has identity does add a row (it is a live flag, not an option); and
    `repoOf3`'s charge. Replace the now-false "The icon is not metadata, so a foreground
    process setting or losing one never changes the row count" and "on two-row windows the
    icon and zoom stay on line 1" sentences with the new rule (icon and age are status
    items: they add a row only when identity is present, and live on line 2 then), and drop
    the now-false "the repo-drop boundary follows the prefix" and "the pad goes negative"
    sentences. Rewrite the "Width default 40" paragraph from the
    re-measured new card — take the figures from a scratch-tmux expansion of the new format,
    and pin them by updating `TestSideStatusRowTypicalRowFitsDefaultWidth` (line 1 identity
    only) and `TestSideStatusRowBridgedKeepsChip` (now clipped to `I`).
  - `README.md` "Window list side bar": three-line cards, crew-coloured/active card, the
    index on the top border while the prefix is held, the mirror-width note re-measured the
    same way.
  - Command: `nix flake check`. Expected: PASS (includes `sidebar-live-tests`).

- [ ] **Step 5a: plan diagram.** Author
  `docs/diagrams/2026-12-05-feat-1402-side-status-cards-three-line-layout-crew-plan.d2`
  (direction: down, ≤3 nodes side by side) showing the mechanism applied: the
  identity/status three-row predicate, the row clip, the crew-coloured/heavy frame and
  margin, the top-border index. `d2 validate` it.

- [ ] **Step 5b: render the diagrams.** `d2 --theme 0` and `d2 --theme 200` for both
  `docs/diagrams/2026-12-05-feat-1402-side-status-cards-three-line-layout-crew-{issue,plan}.d2`
  into `<name>.svg` and `<name>-dark.svg` (the `.d2` sources are committed with the work;
  the PR body pins the pushed SHA).

- [ ] **Step 6: gates.** `nix build .#default`; `nix flake check`; `nix build .#lint`.
  Expected: all PASS.

## Acceptance

- [ ] three-line card for a window with status items — `TestSideStatusRowThreeRows`
- [ ] one/two-row cards unchanged otherwise — `TestSideStatusRowPlainWindowIsOneRow`,
      `TestSideStatusRowAgentWindowTwoRows`, `TestSideStatusRowEachMetadataMakesTwoRows`,
      `TestSideStatusRowZoomKeepsOneRow`
- [ ] issue id and PR chip on line 1 — `TestSideStatusRowPRChip`, `TestSideStatusRowThreeRows`
- [ ] same display width, right border in one column, widths 10/20/35/60, prefix on and off —
      `TestSideStatusRowNoRowOverflowsBorder`
- [ ] crew-colour frame on an agent card, dim on others — `TestSideStatusRowCrewFrameColour`
- [ ] heavy frame + `▌` margin on the active card only — `TestSideStatusRowActiveCardMark`
- [ ] index on the top border in both prefix states, corner column constant —
      `TestSideStatusRowIndexOnTopBorder`, `TestSideStatusRowIndexOnlyWithPrefix`, live bats
- [ ] `docs/agents/status-bar.md` and `README.md` updated — Step 4
- [ ] `nix build .#default` — Step 3 + Step 6
- [ ] `nix flake check` — Step 4 + Step 6
- [ ] `nix build .#lint` — Step 6
