# Plan: side-status index only while prefix is held, line 2 at the content edge, no gap row

Tier: standard. Branch: `feat/1401-side-status-show-window-index-only-on-pr`. Closes #1401.

## Goal (from WORKER_TASK.md + two dispatcher directives)

1. Draw `#{window_index}: ` in a sidebar card **only while the prefix key is held**
   (`#{client_prefix}`), otherwise draw nothing. Every budget/probe/pad that charged
   `#{w:#{window_index}: }` charges the same conditional. Row count stays a function of
   the window's stamps alone (prefix-independent).
2. A two-row card's line 2 (the title) starts at the card's **content edge**: drop the
   `#{s/./ /:#{window_index}: }` indent, and line 2's title budget becomes the full inner
   budget (`side-status-width - 7`, frame + one ellipsis cell) with no index subtraction.
3. Remove the **blank gap row** after each card's bottom border, so consecutive cards
   stack directly. Keep the leading margin column, the one-cell padding inside the card
   borders, and the blank first row above the list (dispatcher correction supersedes the
   earlier "drop the margin" scope addition).
4. Verify the redraw premise: tmux redraws the side-status area when the prefix is pressed
   and released. If it does not, stop and report via the bus instead of adding refresh hacks.

## Evidence (EVIDENCE_REVIEW)

- Behavioral renderer change with a runnable surface (Go tests expand the format through a
  scratch tmux). Regression is pinned by extending the existing `sidebar_test.go` fixture:
  a test that asserts the index is absent with prefix off and present with prefix on, with
  the right `│` column identical in both states, plus the no-gap card shape and row-count parity.
- `#{client_prefix}` is client state: in a detached `display-message -p` it is always empty
  (measured), and it is not settable (`set-option client_prefix` → `invalid option`). Two
  complementary tests cover the wiring:
  - Go (`sidebar_test.go`): the fixture expands the row with `#{client_prefix}` textually
    swapped for a probe option (`#{@og_prefix_probe}`, set `0`/`1`), and a string test asserts
    the production row still uses `#{client_prefix}` so the two cannot diverge. This pins the
    layout math in both states.
  - Bats (`sidebar-live.bats`): a real pty client, `display-message -p -c "$CLIENT"
    '#{E:side-status-format[0]}'` while `#{client_key_table}` is `prefix` returns
    `client_prefix=1` (measured: before `0`/empty format, while prefix-table `1`/`Q`). This
    exercises the real production variable end to end.
- Redraw premise **confirmed** on a scratch server: a pty-attached client (size 100×30),
  `side-status left`, a probe `side-status-format '#{?#{client_prefix},Q,}'`; sending the
  prefix key produced a redraw containing `Q` (`list-clients -F '#{client_prefix}'` read `1`),
  and releasing the prefix redrew it away. Harness reused at ship time against the built config.
- No shared producer/consumer contract changes outside this renderer; reflow stamps the same
  options. The reference conf and `docs/agents/status-bar.md` are the only non-renderer
  contracts to keep in sync.

## File list

- `generator/render/sidebar.go` — `sideRow`: conditional index, line-2 budget/edge, drop gap row, doc comment.
- `generator/render/sidebar_test.go` — fixture probe for prefix on/off, new prefix test,
  update no-gap card parsing and every index/indent/gap/width assertion.
- `config/tmux.conf.reference.nix` — replace the frozen `sideStatusRow` literal with the new Go output.
- `tests/sidebar-live.bats` — update the "one row / two rows aligned" test (no index without a
  client, no line-2 indent, no gap row) and add a real-client prefix test.
- `docs/agents/status-bar.md` — Rows bullet, "Each window is a rounded card" bullet, "Width default 40" bullet.
- `README.md` — the "Window list side bar" paragraph.
- `docs/superpowers/plans/2026-12-05-side-status-prefix-index.md` — this plan (tracked copy).
- `docs/diagrams/2026-12-05-feat-1401-side-status-show-window-index-only-on-pr-{issue,plan}.d2`
  and rendered `-dark.svg`/`.svg` — issue + plan diagrams.
- `PLAN.md` — worker-local plan of record (not committed).

## Design (exact edit)

In `sideRow` (after `p := newSideRowPieces(base)`), introduce:

```go
// The window index is drawn only while the prefix is held; every width charge
// measures the same conditional, so the right border stays in column in both states.
idx := "#{?#{client_prefix},#{window_index}: ,}"
```

- `inner` unchanged: `#{e|-:#{side-status-width},6}`.
- `used` becomes `#{e|+:#{w:` + idx + p.codenamePlain + p.repoPlain + p.hostPlain + id + `},#{w:` + suffixPlain + `}}`.
- Budgets:
  - `budgetFull := "#{e|-:#{side-status-width},7}"` (line 2: frame + ellipsis, no index).
  - `budgetIdx := "#{e|-:" + budgetFull + ",#{w:" + idx + "}}"` (line-1 base: index charged).
  - `budget1 := "#{e|-:" + budgetIdx + ",#{e|+:#{w:" + sideZoom + "},#{w:" + iconProbe + "}}}"`.
  - `title1 := titleOf(budget1)`, `title2 := titleOf(budgetFull)`.
- Remove `pad`; `line2 := base + title2`, `line2Probe := title2`.
- `one`, `oneProbe`, `line1`, `line1Probe` use `idx` where they used `"#{window_index}: "`.
- Remove `gap`; the returned card is top rule + content rows + bottom rule only.
- Update the `sideRow` doc comment: index prefix-only; line 2 at the content edge; no blank row
  below each card; `list=on` still closes the current card's bottom border.

Widths stay: margin 1 + box `side-status-width - 2` = `side-status-width - 1` cells per row;
`inner = width - 6`; rules unchanged (`#{R:─,#{e|-:#{side-status-width},4}}`).

## Steps

- [ ] **Step 1: test-first — new prefix test, then parser** (`generator/render/sidebar_test.go`).
  **1a (clean RED):** add an `@og_prefix_probe` global (default `1`, standing in for a held
  prefix so the existing index-tuned expectations stay valid) and a fixture method to set it;
  source the row with `#{client_prefix}` replaced by `#{@og_prefix_probe}`. Add
  `TestSideStatusRowIndexOnlyWithPrefix`: with the probe `0`, window 2 (plain) reads
  `<icon> <title>` and a two-row window's line 1 starts with metadata and line 2 starts at the
  content edge; with the probe `1`, `N: ` precedes line 1 / the one-row content; every row's
  right `│` is in the same column in both states; the row count of every window is equal under
  probe `0` and `1`. Keep a repo-bearing stamp on the two-row fixture window so the repo-drop
  boundary flips between states (index charged vs not), which is what makes a `used` that forgot
  `idx` fail. Re-stamp `@window_has_agent` last on that window: writing other window options
  triggers the og naming reset that clears it. Add
  `strings.Contains(sideStatusRow(sideCfg()), "#{client_prefix}")`.
  Run it against the *current* renderer/parser: `cd generator && go test ./render/ -run
  TestSideStatusRowIndexOnlyWithPrefix` — RED on an index assertion (the index is always drawn).
  **1b (target shape):** then update `entries()` validation `len(e.raw) != len(e.rows)+3` → `+2`
  and the card-boundary/row handling it needs, so the target no-gap shape parses (still red until
  Step 2).
- [ ] **Step 2: implement the renderer** (`generator/render/sidebar.go`), exactly as Design,
  including the doc comment.
  Proof: `cd generator && go test ./render/ -run TestSideStatusRowIndexOnlyWithPrefix` — GREEN.
- [ ] **Step 3: structural tests** (`generator/render/sidebar_test.go`):
  `TestSideStatusRowStructure` drops the gap-row assertion and moves the `list=on` check to the
  last row (`n == last`); `TestSideStatusRowRightBorderColumnIsConstant` iterates all rows (no
  `[:len-1]`, bottom border at `len-1`); `TestSideStatusRowCardBorderColours` iterates all rows;
  `TestSideStatusRowWidths` runs its width loops with the probe both `0` and `1` (so the 2-digit
  index charge is exercised); `TestSideStatusRowRightBorderColumnIsConstant` gets the probe
  toggled too. Proof: `cd generator && go test ./render/`.
- [ ] **Step 4: index/indent/width assertions** (`generator/render/sidebar_test.go`): every
  `"N: …"` expectation becomes the metadata/title without the index (client_prefix false); line-2
  indent expectations (`"   title"`, `lead == len(n)+2`, `"   tt"`, `"   short"`) become the
  un-indented title. Re-pin `TestSideStatusRowTypicalRowFitsDefaultWidth` with the probe **ON**
  (prefix-held worst case, so `n == innerWidth` and the width-40 claim still holds). Run
  `TestSideStatusRowNeverWiderThanSidebar` with the probe **ON** and `kept = 29` (the prefix-held
  worst case the sidebar must fit). Re-pin `TestSideStatusRowBridgedKeepsChip` with the probe
  **ON** so its deliberate `innerWidth+1` one-over-inner mirror clip at width 40 stays pinned.
  Proof: `cd generator && go test ./...` green.
- [ ] **Step 5: reference conf** (`config/tmux.conf.reference.nix`). Dump the new row with a
  throwaway test (`package render; func TestZZDump(t *testing.T){ fmt.Print(sideStatusRow(nil)) }`),
  `cd generator && go test ./render/ -run TestZZDump -v`, replace the `sideStatusRow = "…"` literal
  verbatim, delete the throwaway. Proof: `nix build .#default` then
  `nix build .#checks.$(nix eval --raw --impure --expr builtins.currentSystem).tmux-conf-extraction-assertions`
  diffs clean.
- [ ] **Step 6: bats live test** (`tests/sidebar-live.bats`): the plain-window row no longer
  carries `N: `, line 2 is not indented, and the gap row is gone; update the title/comment and the
  `line1`/`line2` expectations. Proof:
  `nix build .#checks.$(nix eval --raw --impure --expr builtins.currentSystem).sidebar-live-tests`.
- [ ] **Step 7: bats real-client prefix test** (`tests/sidebar-live.bats`): using the existing
  `attach`/`CLIENT` helpers, evaluate `t display-message -p -c "$CLIENT" '#{E:side-status-format[0]}'`
  before the prefix and again while `t list-clients -F '#{client_key_table}'` is `prefix` (press
  the prefix key via `t send-keys -K -c "$CLIENT" '`'`, as `prefixed` does). Assert the window's
  first content row has no `N: ` before and `N: ` while held, and that its right `│` column is
  identical. Proof: `nix build .#checks.$(nix eval --raw --impure --expr builtins.currentSystem).sidebar-live-tests`.
- [ ] **Step 8: docs** (`docs/agents/status-bar.md` Rows + card + "Width default 40" bullets;
  `README.md` sidebar paragraph): index prefix-only, line 2 at the content edge with budget
  `side-status-width - 7`, no gap row, cards stack. Sweep the whole "Width default 40" bullet
  (the repo-tag ~49 / mirror ~55 figures shrink by the same 3 cells when the prefix is up) and the
  stale source comments: the inline comment above the removed `budget2` ("the indent alone
  positions it"), and the `entries()` / `sideEntry` "gap row" docs. Proof: read-through +
  `nix build .#lint` green.

## Justification for files outside WORKER_TASK's touch list

`PLAN.md` is the worker-local plan of record (Resuming a killed run). Its tracked copy at
`docs/superpowers/plans/2026-12-05-side-status-prefix-index.md` and the two
`docs/diagrams/2026-12-05-feat-1401-…-{issue,plan}.{d2,svg,-dark.svg}` follow CLAUDE.md's
"A substantial change commits its plan … in the same PR" and WORKER_PLAN's standard-tier
Diagrams rule; they carry no product behaviour and are intentionally in scope.
- [ ] **Step 9: diagrams** — `docs/diagrams/2026-12-05-feat-1401-…-issue.d2` (already drafted:
  always-index, indented line 2, gap row) and `-plan.d2` (conditional index, line 2 at the content
  edge, no gap). `d2 --theme 0 … .svg`, `d2 --theme 200 … -dark.svg`.
  Proof: `d2 validate` + renders exist.
- [ ] **Step 10: tracked plan copy** — `docs/superpowers/plans/2026-12-05-side-status-prefix-index.md`
  from `PLAN.md`. Proof: file present.
- [ ] **Step 11: fast deterministic gate** — `cd generator && go test ./...`; `nix build .#default`;
  `nix flake check`; `nix build .#lint`. All green.
- [ ] **Step 12: redraw verification** on a scratch server from `./result/bin/tmux`: pty-attached
  client, prefix pressed → sidebar redraws with the index; released → without. Record the observed
  result for the PR body (AC3).
- [ ] **Step 13: code-review gate** (`WORKER_REVIEW`): pi parallel reviewer batch on the diff
  (go-reviewer + general-reviewer; `security-reviewer` only if triggered — this diff is display
  formatting, no auth/parse/network path), plus `test-runner` running the render tests. Reconcile,
  fix, post the review seam.
- [ ] **Step 14: `/deslop`, affected tests, push, PR** (`WORKER_SHIP`): deslop the diff, run
  affected tests, pre-push peek, push, `gh pr create` (Closes #1401), `pr_open` with the acceptance
  ledger, metrics, `done`.

## Acceptance checklist

- [ ] **AC1** Without prefix, a one-row card reads `<icon> <title>`; a two-row card's line 1 starts
  with metadata and line 2 with the title at the same column (content edge). Test:
  `TestSideStatusRowIndexOnlyWithPrefix` (probe `0`), `TestSideStatusRowPlainWindowIsOneRow`,
  `TestSideStatusRowIconOnlyIsOneRow` (updated).
- [ ] **AC2** With prefix, `N: ` precedes line 1 / the one-row content, and the right `│` column is
  identical on every row in both states. Test: `TestSideStatusRowIndexOnlyWithPrefix` (probe `1`)
  for both states, plus the bats real-client test (Step 7); two-state parity is also covered by
  `TestSideStatusRowWidths` running both probes.
- [ ] **AC3** Redraw-on-prefix verified on a scratch server (Step 12) and stated in the PR body.
- [ ] **AC4** Cards stack with no blank gap row; blank first row kept. Test:
  `TestSideStatusRowStructure` (updated).
- [ ] **AC5** `nix build .#default` passes.
- [ ] **AC6** `nix flake check` passes.
- [ ] **AC7** `nix build .#lint` passes.
- [ ] **AC8** `docs/agents/status-bar.md` and `README.md` describe the new behaviour; reference conf
  matches the generator (extraction check).
