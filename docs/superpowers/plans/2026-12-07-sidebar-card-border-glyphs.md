# Sidebar cards: glyphs on the borders and adaptive spacing (#1460)

The cards are the side-status rows built by `sideRow` in `generator/render/sidebar.go`
(line 2 by `newCrewStatus` in `sidebar_crew.go`), expanded by tmux itself from format
strings. Everything below is format text under the 100 ms / bytes / expansions budget
(`TestSideStatusRowExpansionBudget`: 200 KB, 1050 expansions; head 159 KB, 821).

## Target card (SUPERSEDED by "Owner design update" below; kept for history)

```
╭ ash opus·deep ───────── #3029 ─ 2 ╮   top rule: name+model·tier left, issue/PR chip + index right
│ myrepo 🧠 ◐ ●○○○○○ spec            │   line 1: repo + live state (icons, gauge, word, AC / alert / summary)
│ Feature draft: parent-owned voi…  │   line 2: title, full width
╰────────────────────── 12m ───────╯   bottom rule: age right
```

- 4 rows (was 5): not taller. Plus a 1-row gap when everything fits (stride stays 5).
- Two-row and one-row cards (no identity+status pair) keep today's shape, content rules
  and their index-only top rule and plain bottom rule; they gain only the gap row. In
  `sideRow` `topRule`/`bottomRule` are today emitted once outside the `three`
  conditional, so they move INSIDE it: the three-row arm uses new pieces
  `parts.ref("top3"+variant, …)` / `parts.ref("bottom3"+variant, …)`, the other arms
  keep the old rules (also as pieces, `top`/`bottom`+variant, so the shared predicate is
  expanded once, not twice). The pre-crew golden `testdata/sidebar-row-pre-crew.txt`
  is NOT refrozen: the new border anatomy applies only to three-row cards that have a crew
  identity (`nameGate` codename or model·tier set; the owner's "crew/agent cards"). A
  three-row card without one (id/icon/zoom only, as in the frozen golden fixture) keeps
  today's top/bottom rules and `line1x`/`line2x`, so
  `TestSideStatusRowNoCrewOptionsIsUnchanged` and the golden hold unchanged, with the test
  pinning a gap=0 height (5 windows at 24 rows) via the Step 1b helper. The new
  `top3`/`bottom3` arm is selected by `status && identity && crewIdentity`.
- ~~Badge = issue id + chipGap + PR chip, dropped as one unit. Host moves to line 1 after the repo tag; line 1 is `repo host status…`; drop order name+model·tier, then badge.~~ SUPERSEDED: the badge is clipped, never dropped; host and repo ride the bottom rule; line 1 is state only (see below).
- Selected card: same rows, heavy frame and colour only (already true; kept by test).

## Gap row and wrap, exactly

- **Gap row** = `#{?GAP,#[nl],}` emitted after `bottomEnd` (after `list=on` on the current
  card), with no range: not clickable, outside every card, never inside `list=focus…list=on`.
  GAP is a registered piece `gap` (same text both variants). No gap after the last card is
  not attempted (tmux has no last-card test in `#{W:}`; `#{W:}` has separator arg, so the
  gap is the `#{W:}` separator argument instead if the spike shows it works: preferred,
  gives no trailing row). Test helper `entries` counts gap rows separately and asserts at
  most one per card.
- **Wrap** applies to three-row cards only (two-row and one-row cards never wrap, so their
  bytes stay stable). Title line A = `#{=/L/…:title}` today. With wrap on and
  `#{w:title} > L`: line A = title (after the same `s/^ //` strip `titleOf` uses) cut at L = width-7 cells
  (`#{=/L:title}`, no ellipsis) and line B = `#{=/-K:title}` with `K = #{w:title} - L`, then
  clipped by the row's `#{=/L/…:}`; a test puts a 2-cell glyph at position L; line B is
  emitted by a `#{?WRAP,content(titleB),}` arm. Pieces: `wrap` (condition), `titleA`,
  `titleB` + `_cur` twins. Title expanded at most once more.
- Quota assumption is also stated in the PR summary, not only `## Assumptions`.

## Decisions

1. ~~**Border text is a format, not a probe.**~~ (priority list below SUPERSEDED by Revision 1; the format-not-probe idea stands) Top rule = `l` + ` `+left+` ` + `─`fill +
   ` `+badge+` ─` + idx + `r`. Priority when width runs out: index (never drops) >
   badge (dropped whole when it does not fit beside the index) > name+model·tier
   (clipped with `#{=/N/…:}` to what is left, hidden under 2 cells). Fill is always >=1
   dash so the corners never move; every row stays exactly `side-status-width - 1` cells.
2. ~~**Quota.**~~ SUPERSEDED (age bottom-right, no quota stamp; see Owner design update). The only quota text the stamps carry is inside `@crew_summary`
   (`2 agents · cursor 88%`, dispatcher window); there is no separate quota option, and
   splitting a free-text stamp in a format is brittle. So the bottom-right border carries
   the age; the summary stays on line 1 whole. Recorded in the PR body under
   `## Assumptions` (the owner's `5s · cursor 88%` split needs a dispatcher-side stamp).
3. **Adaptive gap and title wrap**: row count = f(stamps, height, title), never of
   selection or width. Inputs: `#{window_height}` (spike in Step 1 proves it equals the
   sidebar's drawn height in the `#{W:}` context; fall back to `#{client_height}` /
   `#{pane_height}` only if the spike shows otherwise) and `#{session_windows}`.
   - gap = 1 iff `session_windows * 6 + 2 <= height` (tallest card, 5 rows, + gap + pad/header rows),
     else 0. Decided once per row via a registered piece, not per card.
   - title wraps to a second content row iff `session_windows * 6 + 2 <= height` and the
     title is longer than the inner width. A wrapped card is 5 rows, a function of
     height and title only, never of selection.
4. **Inner padding fixed at 1 column** each side: already ` │ ` / ` │`; kept and pinned by
   a test (no change to `inner = width - 6`).
5. `config/tmux.conf.reference.nix` mirrors `sideStatusRow`/`sideStatusRowPieces`
   byte-for-byte; regenerate and update it in the same change (golden-style conf check).

## File list

- `generator/render/sidebar.go` — new top rule, bottom rule, gap/wrap pieces, line 1/2 contents.
- `generator/render/sidebar_crew.go` — status line loses the age on three-row cards
  (`wBase`, `ageFits`, the alert's age-first drop rewritten, not an empty age passed;
  `ageProbe` stays in `statusProbe`/`meta` so row-count predicates are unchanged).
- `tests/sidebar-live.bats` — row-count loop (~401-413), `first_border_row`/`first_content_row`
  and the `line1[10]` mirror assertion updated for the gap row and new anatomy.
- `generator/render/sidebar_test.go`, `sidebar_crew_test.go` — updated expectations + new tests.
- `generator/render/testdata/sidebar-row-pre-crew.txt` — unchanged (see above).
- `config/tmux.conf.reference.nix` — regenerated mirror.
- `docs/agents/status-bar.md` — card anatomy, border rules, gap/wrap rule, budget numbers.
- `docs/superpowers/plans/2026-12-07-sidebar-card-border-glyphs.md` — this plan.

## Steps

- [ ] **Step 1: spike height variable and gap mechanism.** Decide the gap as the `#{W:}` separator argument if the spike shows two `#[nl]` rows blank, else the per-card `#[nl]` after `bottomEnd`; drop the other branch from the plan. In a scratch server
  (`TMUX_TMPDIR=<mktemp -d> tmux -L probe`, own state dirs), set a `side-status-format`
  that prints `#{window_height}|#{session_windows}` and read it with `display-message -p`
  and a `#{W:}` template. Command: the probe itself; expected: window rows of the
  session, count of windows. Pick the variable and note it in the plan.
- [ ] **Step 1b: fixture.** Update `(*sideFixture).entries` (`sidebar_test.go` ~158-185)
  to count the unranged gap rows separately (<=1 per card) and accept 4/5-row cards; add a
  helper to force pane height (`resize-window -y N` / `default-size`) so overflow can go
  red. Command: `go test ./render` still compiles.
- [ ] **Step 2: failing tests first** (`sidebar_test.go`, reusing the existing scratch-tmux
  fixture helpers): (a) all cards fit: a gap row between cards, none after the pane
  height is too small (overflow → gap 0); (b) border text truncation order at widths
  40/32/24/16: index always present, badge dropped before the index, name clipped last
  and every row exactly `cfgWidth-1` cells with corners in column; (c) selected vs
  unselected card: identical row count; (d) wrap on a tall pane / truncation on a short one;
  (e) every row still `cfgWidth-1` cells (extend `TestSideStatusRowNoRowOverflowsBorder`).
  Add also: ~~badge (id+chip) drops as a unit, host on line 1~~ (superseded: badge clipped, host on the bottom rule), two-row mirror card unchanged.
  Command: `cd generator && go test ./render -run SideStatus` ; expected: new tests FAIL.
- [ ] **Step 3: top rule** (priority superseded by Revision 1). In `sideRow` build left (`codename` + `mtDrawn`), right
  (chip + idx) with the priority above; remove codename/model·tier/chip from line 1 and
  the idx special-case from `topRule`. Command: Step 2 tests (a)(b)(c) pass.
- [ ] **Step 4: line 1/2 contents.** Line 1 = ~~repo +~~ status only (`crew.drawn` minus age; repo and host moved to the bottom rule);
  line 2 = title; `bottomRule` carries `age`. Update `newCrewStatus` callers/probes so
  the drop gates charge what is drawn. Command: `go test ./render` all green except
  expectations rewritten in Step 6.
- [ ] **Step 5: gap + wrap pieces** per Decision 3, registered with `parts.ref` so
  they expand once. Command: tests (a)(d).
- [ ] **Step 6: update expectations** (the default 80x24 fixture with 3 windows fires gap and wrap, so old-layout tests pin a height via the Step 1b helper): existing row tests that assert the old
  three-line layout (`TestSideStatusRowThreeRows`, `…Structure`, `…TypicalRowFitsDefaultWidth`,
  `…IndexOnTopBorder`, crew tests) are rewritten for the new anatomy; fix
  `TestSideStatusRowNoCrewOptionsIsUnchanged` as above (no golden change). Command: `go test ./render`.
- [ ] **Step 7: budget.** Run `TestSideStatusRowExpansionBudget`; stay under
  200 KB / 1050 expansions (move new gates into pieces; the new `top3`/`bottom3`/`gap`/`wrap`/`titleB` pieces add ~10 expansions per card, expect ~+150 total); if truly impossible raise the
  numbers in the test with the measured figures in the commit message.
- [ ] **Step 8: reference mirror.** Use the `delta` output of the generated-vs-reference
  conf check (flake.nix ~1616, `nix build` of that check; `--no-build` does not run it) to
  regenerate `sideStatusRow`/`sideStatusRowPieces` in
  `config/tmux.conf.reference.nix` from the generator output. Command:
  `nix flake check --no-build` and the conf-assertion checks.
- [ ] **Step 9: docs.** Update `docs/agents/status-bar.md` (Rows paragraph, piece count,
  budget figures, new gap/wrap rules, quota assumption).
- [ ] **Step 10: renders for the PR.** Expand the row at widths 40, 32, 28 with the
  fixture (script in scratchpad, not committed) and paste before/after in the PR body.
- [ ] **Step 11: gate.** `nix build .#default`, `nix flake check`,
  `nix build .#lint --accept-flake-config`; all exit 0.

## Acceptance

- [ ] Border glyphs + adaptive spacing with tests for fit (gap 1), overflow (gap 0),
  narrow truncation order, selected card height → Steps 2–6 (`go test ./render`).
- [ ] `nix build .#default` exit 0 → Step 11.
- [ ] `nix flake check --no-build` and `nix flake check` exit 0 → Steps 8, 11.
- [ ] `nix build .#lint --accept-flake-config` exit 0 → Step 11.
- [ ] PR body: before screenshot + after renders at 3 widths → Step 10.

- Step 1 spike (done): `#{window_height}` and `#{session_windows}` expand per window inside `#{W:}` (24 and 3 on an 80x24 detached session); `#{client_height}` is empty detached. `#{W:}` has no separator argument in this tmux (`#{W:A,B|:SEP}` renders the separator text literally), so the gap is a per-card `#[nl]` after `bottomEnd` and the last card also has one.


## Owner design update (supersedes the Target card, Decision 1-2 and the badge/host/age bullets above)

Received from the dispatcher after steps 1-7 were implemented; applies to the crew-identity
(three-row, `crewAny`) arm only. Everything about gap, wrap, shape gating, golden handling and
the budget stays.

```
╭ ash opus·deep ──────────── #3029 ─ 2 ╮   top-left: codename, model·tier (dim); top-right: badge (id + PR chip with the GitHub glyph) + index
│ 🧠 ◐ ●○○○○○ spec                      │   line 1: live state only (icons, gauge, phase word, AC / alert / summary)
│ Feature draft: parent-owned voice c…  │   line 2: title (wraps on a tall pane)
╰ myrepo@host2 ────────── 12m · cursor 88% ╯   bottom-left: repo (repo colour) + @host only when remote; bottom-right: timing, quota last
```

- Labels are dim (`@og_c_dim`) except the repo text, which keeps its repo colour. No icons in the
  borders: the remote icon is dropped from the host label (`@bridge_host` plain, shown only for
  `@bridge_placed`, i.e. not the local host); the GitHub glyph on the badge stays.
- Line 1 loses the repo tag and host (they move to the bottom-left). The repo tag's
  width-driven drop on line 1 disappears with it.
- Bottom-right timing: the data we render from carries no stage start and no total elapsed.
  The only timing stamp is `@window_claude_ago` (the card's agent age), so show it. A
  `@crew_stage_since` / `@crew_started` pair of epoch stamps from the dispatcher's
  `crew roster-render`, plus a "now" the format can read, would provide `spec 3m · 42m`;
  say this in the PR body. Engine quota has no stamp either: it stays inside `@crew_summary`
  on line 1 for the dispatcher window (PR body).
- Truncation, drop order first to last: quota (n/a: no separate stamp), total time (n/a),
  model·tier, stage time (the age). Never dropped: index, badge, repo, host. The repo text is
  clipped with `…` before the repo is dropped; the codename is clipped after model·tier is gone
  and never hidden while there is room for 2 cells. Every row stays `side-status-width - 1`
  cells, corners in column.
- Tests: top-rule order (index, badge never drop; model·tier drops first, then the name clips),
  bottom-left (repo colour, `repo@host` only when `@bridge_placed`, clipped before dropped, host
  never dropped), no icon in either border except the GitHub glyph, line 1 holds only status
  items. Existing card tests are rewritten accordingly; budget test unchanged limits.

### Revision 1 of the design update (critic findings, verified against the code)

- **Last resort per rule** (nothing else is invented): *Top rule*: the index is never
  clipped. The badge is clipped with `#{=/N/…:}` to the free cells beside the index (id
  first, then chip) rather than dropped; the name+model·tier region gets what is left and is
  hidden under 2 cells. *Bottom rule*: the age drops first; then the repo is clipped with
  `…` down to 1 cell + `…`; the host stays whole while it fits and is clipped with `…`
  when `@host` alone exceeds the room (clipped, not dropped). So "never dropped" means
  "always shows at least a clipped form". `TestSideStatusCardBorderTruncationOrder`'s width
  table (24/20/14) is rewritten to assert exactly these shapes and the `width-1` cell count.
- **Glyphs**: the badge keeps the whole PR chip unchanged (`@window_pr_glyph` state glyph
  + the PR icon + number; the state glyph carries the draft/pending/merged signal). The
  "no icons in the borders" test excludes the chip's glyphs and asserts none from the
  window icon, `@icon_remote`, effort or gauge appear on either rule.
- **Colours**: codename keeps its crew colour (an identity, not a "label"); model·tier, host
  and the timing are dim; the repo keeps its repo colour. The repo and host pieces end in the
  border style (not `crewRepoTail`) so the fill dashes keep the frame colour; the host piece
  is a new icon-free dim variant (`@bridge_host` only; `p.host`'s icon and peach stay for the
  non-crew arms).
- **Host rule**: shown only for `@bridge_placed` (today's behaviour); an unplaced mirror in
  its own session intentionally shows none.
- **Model·tier gate**: drawn only when `w(name + mt) <= k - 1`, measured through a
  `parts.ref` piece; otherwise the name alone is drawn (so model·tier drops whole before
  the name clips).
- **Line 1 (crew arm)**: `statusLimit` becomes `budgetFull` (no repo/host to subtract);
  `line1x`/`seg3` for the non-crew three-row arm are untouched. Update the doc comments of
  `newCrewStatus` and `sideRow`.
- **Budget**: after steps 1-7 the head is 170,470 B / 983 expansions; limits stay
  200 KB / 1050 unless the new pieces force otherwise, in which case raise them with the
  measured figures (Step 7's fallback stands).
- **Tests to rewrite**: `TestSideStatusCardBorderTruncationOrder`,
  `TestSideStatusCardBottomRuleCarriesAge`, `TestSideStatusCardHostOnLineOne`; check
  `tests/sidebar-live.bats` line1 mirror assertion; regenerate `config/tmux.conf.reference.nix`;
  docs anatomy and timing/quota assumption.

### Implementation notes (Revision 1 applied)

- Budget: the crew borders measure the badge, repo and host widths, so the head is now
  183,557 B / 1,204 expansions (was 170,470 / 983). Bytes stay under 200 KB; the expansion
  limit is raised 1,050 to 1,250 (~1 ms per row at the previous 983, ~100x under tmux's
  100 ms format limit).
- One simplification vs the text above: the repo and host clips use `#{=/N/…:}`, which cuts
  a text exactly one cell over N, so a repo or host exactly at its limit loses one cell to
  the ellipsis; the host is cut to `room - 4` cells so the repo keeps its two-cell floor,
  even when no repo is shown.

- **Final budget**: the test fixture became the true worst case (every window a crew card, one a placed mirror, height 40). Measured 366 KB / 3832 expansions (about 1280 per crew card against about 309 for a plain card); limits are 385 KB / 4050. The earlier 183-191 KB / 1204-1494 figures covered one crew card among three.
