# Side-status row: stay inside tmux's 100 ms format budget (#1446)

## Cause (measured, not hypothesised)

tmux abandons a format expansion that runs longer than `FORMAT_TIME_LIMIT`
(100 ms wall clock, `format.c`, checked at the top of every `format_expand1`
and inside loops). The budget is shared by the whole top-level expansion,
including every window of a `#{W:}`. When it trips, the rest of the template
expands to the empty string, so the row stops mid-card, right before the next
`#{window_index}` inside `#[range=window|`. `-vv` logs
`format_check_time: reached time limit (N)` at that moment.

It is not a size, nesting (`FORMAT_LOOP_LIMIT` is 100) or parse limit: a
184 KB option expands fine. It is time, so it is machine dependent.

Evidence (linux, raw `tmux-next-3.9`, 3-window `newSideFixture` + `crewWorker`
stamps, server-side ms per `#{E:@og_row}`, 300 expansions in one `source-file`):

| row | ms / expansion |
| --- | --- |
| pre-crew frozen row (testdata) | ~1.7 |
| 7260b45a (last darwin-green) | ~5.9 |
| f97d6b06 / main (darwin red) | ~7.8 |

Darwin CI therefore runs roughly 13-17x slower than this box. Reproduced the
exact truncation on linux by making the expansion slow (CPU contention with
`-vv`): output ends in `#[range=window|`. On `mbp` (idle) main passes, with
`go test ./render` green, so the failure is load dependent, not
platform-semantic. A real user with many windows on a busy machine can hit the
same cliff, so this is a product bug, not only a CI one.

## Approach (design twice)

A. Cut the work per window until the CI headroom is >= ~2.5x. Keep every
   rendered string identical (differential-tested against main's row).
B. Split the row into several global options referenced with `#{E:@x}` so the
   ancestors of the big pieces stop re-scanning them. Needs a multi-line config
   block, a fixture change and doc churn; the expanded bytes do not shrink, only
   the scanning of ancestors. Held back unless A is not enough.

Chose A. Two cuts, in order of measured payoff:

1. **Pad without a second expansion.** `content()` measured the pad with
   `#{w:#{=/B/…:c}}`, expanding every content row `c` twice (55% of the cost).
   Replace with `#{=/inner:#{=/B/…:c}#{R: ,inner}}`: append `inner` spaces and
   cut to `inner` cells. tmux's `=` keeps every `#[..]` before the cut, counts
   cells like `#{w:}`, and adds no marker when none is given. Output is
   identical for every width in the supported 10-200 range (`window_list.width`
   is validated 10-200). Measured: 7.8 -> 4.2 ms.
2. **Linear crew width gating.** `newCrewStatus` nests each cumulative width in
   the next (`w3` holds `w2` twice, `w2` holds `w1` twice, ...), so the card's
   line 2 is ~30 KB of format and costs ~2.7 of the remaining 4.2 ms. Rewrite
   the cumulative widths as flat sums of per-item terms with a single
   first-gap correction (a separator is charged only when something precedes
   it), and split the alert case from the no-alert case so the common case
   carries no `ageOn` machinery. Same rendered output; target <= 2.5 ms.

Tradeoff: option 1 alone buys ~1.9x, which is inside the estimated CI
slowdown band; option 2 is a rewrite of delicate width logic, protected by the
differential harness and the existing boundary tests. Splitting into options
(B) is the fallback if the numbers say so.

## Files

- `generator/render/sidebar.go` - `content()` pad (done in spike).
- `generator/render/sidebar_crew.go` - flat width gating.
- `generator/render/sidebar_test.go` / `sidebar_crew_test.go` - cost guard test
  (below) and any new boundary row.
- `config/tmux.conf.reference.nix` - `sideStatusRow` mirror regenerated (the
  frozen-reference diff check fails otherwise).
- `docs/agents/status-bar.md` - rewrite the sentence saying the pad is measured
  from the clipped drawn content, and record the 100 ms budget, the pad idiom, the
  cost numbers and the "never `#{w:}` a content row" rule.

## Steps

- [ ] **Step 1: red cost guard.** Wall time cannot be asserted
  deterministically, so the guard is a work proxy. In `sidebar_test.go` add
  `TestSideStatusRowExpansionBudget`: on the `newSideFixture` server with crew
  stamps on window 0 (`f.crewWorker()`), run `display-message -v -p -t side:
  '#{E:@og_row}'` (`-v` returns tmux's own `expanding format:` log lines on
  stdout) and sum the byte length of every `expanding format:` line; assert it is
  under a budget constant. Measured: main 1.66 MB, pad fix only 0.84 MB; the
  budget is fixed after Step 3 at ~1.3x the final value, and the test must still
  FAIL on main and after Step 2 alone only if the budget sits below 0.84 MB.
  The failure message explains the 100 ms limit and the "never `#{w:}` a content
  row" rule. Red evidence: copy the test into a scratch `git worktree add <tmp>
  main`, run `cd generator && OG_REQUIRE_TMUX=1 go test ./render -run
  ExpansionBudget` there (FAIL, record the observed sum), then on the fix (PASS).
  If `-v` output is unreachable, fall back to `len(sideStatusRow)` and say so.
- [ ] **Step 2: single-expansion pad** in `sidebar.go` `content()` (spike code
  kept). Proof: `go test ./render` green and the differential harness (scratch,
  not committed: main's row vs mine over random option states, 22 widths in
  10-60, local and mirror windows) reports zero differences.
- [ ] **Step 3: flat crew width gating** in `sidebar_crew.go` per the approach.
  Proof: `go test ./render` green, differential harness zero differences over
  several seeds, `TestSideStatusRowExpansionBudget` green.
- [ ] **Step 4: regenerate the reference mirror.** Dump `sideStatusRow` with a
  throwaway test, replace the `sideStatusRow = "..."` literal at
  `config/tmux.conf.reference.nix:431` verbatim, then `nix build .#default` and
  `nix build .#checks.x86_64-linux.tmux-conf-extraction-assertions` (the real
  frozen-reference diff; `nix flake check --no-build` alone cannot fail on it).
- [ ] **Step 5: docs** in `docs/agents/status-bar.md`.
- [ ] **Step 6: gates.** `nix build .#lint --accept-flake-config`,
  `nix flake check --no-build`, x86_64-linux checks via nix-fast-build, then push
  and build `checks.aarch64-darwin.generator-go-lint` on `mbp` at the PR head.

## Consumer map (shared contract: the row text)

- `sideStatusRow` producer -> `SideStatusBlock` -> generated tmux.conf ->
  tmux `side-status-format`: only the string changes, not the options.
- `config/tmux.conf.reference.nix`: frozen mirror, changed (Step 4).
- `generator/render` tests (`TestSideStatusRow*`, 40+): behaviour pinned at
  widths 14-60; unchanged expectations.
- `testdata/sidebar-row-pre-crew.txt` frozen old row: untouched.
- `tests/sidebar-live.bats` (sidebar-live-tests): expands the shipped format on a
  real tmux; compatible (output unchanged), covered by nix-fast-build.
- `tmux-conf-extraction-assertions` (flake.nix ~1613): the actual frozen-reference
  diff; changed with the mirror.
- `tmux-reflow-windows` reads only the `@og_side_status` marker, not the row.

## Acceptance

- [ ] Three named tests pass on aarch64-darwin:
  `ssh mbp nix build --no-link -L github:noamsto/tmux-og/<sha>#checks.aarch64-darwin.generator-go-lint`.
- [ ] `nix build .#lint --accept-flake-config`.
- [ ] `nix flake check --no-build`.
- [ ] x86_64-linux checks via nix-fast-build.
- [ ] PR CI `build (aarch64-darwin, macos-15)` green.

## Measurement and equivalence tooling (scratch, not committed)

Scratch scripts in the worker scratchpad: `cost.sh <raw tmux> <row.conf> <crew> 300`
(server-side ms per expansion via one `source-file` of 300 `if -F '#{E:@og_row}' ''`
lines) and `diff.sh <rounds> <seed>` (differential harness: main's row sourced as
`@og_row_old` vs the current row, exact-string equal over random option states,
local and mirror windows, widths 10-60). Their invocations and seeds go in the PR's
`## Testing`. The `sideRow` and `newCrewStatus` doc comments and the `status-bar.md`
pad sentence are rewritten in Steps 2, 3 and 5. The "identical for every width in
10-200" claim rests on the mechanism (clip at inner-1 never reaches the outer cut),
with the harness covering 10-60 and a few widths up to 200 added.
