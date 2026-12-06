# Side-status row: real headroom under tmux's 100 ms format budget (#1453)

## Measured cause

tmux abandons a format expansion past `FORMAT_TIME_LIMIT` (100 ms) and the rest
of the row expands to nothing (#1446). #1448 cut the cost 3-4x; #1441 and #1439
added cost back and darwin CI is red again at 68b1955c.

Raw `tmux-next-3.9`, Linux (halo, pinned to one core, min of 7 runs of 300
`#{E:@og_row}` expansions in one `source-file`; harness from #1448 in the
artifacts dir: `cost2.sh`, `bytes.sh`, `optcost.sh`, `micro.sh`):

| row | us / expansion | `expanding format:` bytes |
| --- | --- | --- |
| main 68b1955c, crew fixture | 2295 | 418 KB |
| main, same fixture without crew stamps | 1742 | 337 KB |
| main, 10 plain windows | 5292 | n/a |
| prototype: line/probe texts moved into `#{E:}` options | 1433 (1.6x) | 190 KB |
| + `#{?@x,..}` instead of `#{?#{@x},..}` | 1381 | 182 KB |
| + cheaper nameGate | 1346 (1.7x) | n/a |
| prototype, 10 plain windows | 2411 (2.2x) | n/a |

What the numbers say (do not re-derive):

- Bytes are not the cost driver once ancestors stop re-scanning; the number of
  `format_expand1` calls is, at about 1 us each (~1250 per 3-window row).
  Outlining `newCrewStatus` branches by size cut bytes 190 -> 168 KB and moved
  time by 0%: dropped, not part of this plan.
- Primitive costs (ns each, `micro.sh`): `#{@set}` 283, `#{@unset}` 555,
  `#{?@x,a,b}` 384 vs `#{?#{@x},a,b}` 958, mirror-select
  `#{?@bridge_win,#{@bridge_x},#{@x}}` 1054, `#{w:}` 654, `#{e|+:1,2}` 532,
  `#{side-status-width}` 602, `#{s/x/y/:}` 846. `e|op` also expands the operator
  and each literal operand as a call.
- Where the calls go on the crew fixture: nameGate 37 uses (~240 calls), mirror
  selects 114, `#{e|-:#{side-status-width},N}` ~35 uses (~140 calls), the card
  border (frame chain) 25 uses, `used` (a `#{w:}` over two long probe strings)
  evaluated 2-3x per line. Crew card lines cost ~520 us of the 1350.
- `#{?@x,a,b}` and `#{?#{@x},a,b}` agree for unset, "0", "", set, and a value
  holding `#{...}` (checked in tmux).

## Approach (design twice)

A. Split the row into several `#{E:@option}` pieces so ancestors stop re-scanning
   (the step #1448 held back), then cut expand calls inside the pieces.
B. Cut expand calls only, no split. Rejected: the split alone is 1.6x on the
   fixture and 2.2x on a plain-window list, the largest single cut, and the only
   one that shrinks the card template the budget test and darwin pay for.

Chose A. Semantics of the split: moving a whole argument of a `#{?}`, a `#{&&:}`
or a `#{==:}` into an option and naming it with `#{E:@o}` expands the same text
once at the same level (escapes such as `#,` are consumed once either way), so
output is unchanged. Pieces stay one per card variant (`_cur` for the current
window) because the text embeds the variant's `base` style.

## Files

- `generator/render/sidebar.go`: `rowParts.ref`, `sideStatusFormat` (row plus
  option pieces), `sideRowSets`, `SideStatusBlock` emits the `set -g` lines of the
  pieces before `side-status-format`; later cuts in `sideRow`.
- `generator/render/sidebar_crew.go`: gate cuts (shared widths); nameGate is a local of `newSideRowPieces` in `sidebar.go`.
- `generator/render/sidebar_test.go`, `sidebar_crew_test.go`: fixture sources the
  pieces too; budget constant and message; a test that every `#{E:@og_side_row_*}`
  reference has a set line and no set line is unreferenced.
- `config/tmux.conf.reference.nix`: mirror the pieces (frozen-reference diff).
- `tests/sidebar-live.bats`: line 49 asserts `#{W:` and `@window_label_id` in
  `side-status-format`; the label moves into a piece, so assert the piece options
  exist and expand (line 395's `#{E:side-status-format[0]}` keeps working).
- `docs/agents/status-bar.md` (row paragraph, budget, call-count rule and the
  primitive costs); `docs/agents/performance.md` one line pointing to it.

## Steps

Evidence rule for every behaviour-preserving step: `cd generator && OG_REQUIRE_TMUX=1
go test ./render -count=1` green AND the differential harness reports 0 diffs.
Harness (scratch, not committed; `zz_diff_test.go.txt` + `dump.sh` in the artifacts
dir): sources main's row (`base-row.conf`, dumped from 68b1955c) as `@og_row_old`,
compares `#{E:@og_row}` over random option states on 14 windows (local and mirror,
active chip, zoom, 2 windows zoomed, worker/non-worker repo, PR chip, alert,
summary), widths 10-60 plus 80, 120, 200, seeds 1-5 x 25 rounds. Extend its option
pool with the states #1441 and #1439 added: `@crew_repo`/`@bridge_repo` values equal
to the session basename (`tmux-og`, `o/tmux-og`) so the hide-when-equal arm runs,
`@window_repo_color`, `@bridge_placed` both set and unset on mirrors (an unplaced
mirror still reads `@crew_repo`), and the current window moved every round.

- [ ] **Step 1: baseline.** Leave `sideRowExpansionBudget` at 450_000 on the branch
  (every later step must keep `go test ./render` green). Record main's byte sum
  (418 KB, from `TestSideStatusRowExpansionBudget` with a `t.Logf` in a scratch
  `git worktree add <tmp> main`, deleted by name afterwards). The red/green proof
  of the final constant is Step 6.
- [ ] **Step 2: split into options.** `git apply <artifacts>/split-trimmed.patch`
  (`prototype-split.patch` minus the `outline` experiment and the `sidebar_crew.go`
  change, builds as is; `ref` also panics when a name arrives with two texts).
  Then fix the tests that read the row as one string, in `sidebar_test.go`:
  (1) `TestSideStatusBlockSide` builds `want` from `sideStatusFormat`/`sideRowSets`
  with the piece lines between the `side-status-style` and `side-status-format`
  lines; (2) `TestSideStatusRowIsConfigStringSafe` and the line-463
  `#{client_prefix}` check run over the row and every piece text; (3)
  `TestSideStatusBlockSources` also reads back each `@og_side_row_*` option and
  compares it with its piece text, and a new check that every `#{E:@og_side_row_X}`
  in the row and pieces has a set line and no set line is unreferenced.
  Proof: evidence rule; `bytes.sh` ~190 KB; `cost2.sh` <= 1500 us.
- [ ] **Step 3: direct-variable conditions.** A post-pass inside `sideStatusFormat` over the row and every
  piece rewriting `#{?#{@name},` to `#{?@name,` (regexp, `@name` = `@[A-Za-z0-9_]+`
  only; `bridgeOpts` and the top bar are untouched). Proof: evidence rule; `cost2.sh`.
- [ ] **Step 4: cheaper gates.** In `sidebar.go`/`status.go` consumers within the
  sidebar only: nameGate to `#{?@bridge_win,#{@bridge_crew_name},#{&&:#{@window_has_agent},#{@crew_name}}}`
  (same boolean); then, measured one at a time, keep a cut only if it gains >= 3%
  on `cost2.sh` and the harness stays at 0: (a) hoist `@bridge_win` once per line
  so a mirror line reads `@bridge_*` and a local line `@crew_*` directly;
  (b) evaluate `used` once per line by a decision tree on `used > inner` instead
  of twice; (c) fewer frame-chain evaluations in `border`. Each cut is one commit.
- [ ] **Step 5: measure and stop rule.** Linux: `cost2.sh $(command -v tmux)
  <conf> 1 300` (the devShell's raw `tmux-next-3.9`; `tmux -V` says so) with
  `base-row.conf` (main) and a `dump.sh` conf of the head, same session, `taskset
  -c 2`, min of 7. mbp: `uptime` first, `scp` `cost2.sh` and both confs, run
  `ssh mbp "bash -c '...'"` with its store `tmux-next-3.9` (found under
  `/nix/store/*-tmux-next-3.9/bin/tmux`, checked with `-V`); the measurement
  needs the confs, not a push. If the crew fixture is < 2.0x lower after Step 4, do not widen scope:
  `crew status blocked` with the table and ask the dispatcher.
- [ ] **Step 6: budget.** Set `sideRowExpansionBudget` to the final byte count plus
  ~25% and rewrite its comment (cost per call, why bytes proxy calls and bytes,
  the numbers). Test green on the head; then run that exact constant on the scratch
  worktree of main: it must FAIL (418 KB). Record both runs in `## Testing`.
- [ ] **Step 7: reference mirror.** Dump the block (`dump.sh` style) into
  `config/tmux.conf.reference.nix`: the pieces and `sideStatusRow`, matching
  `SideStatusBlock` line for line. `nix build .#default`,
  `nix build .#checks.x86_64-linux.tmux-conf-extraction-assertions`.
- [ ] **Step 8: bats and docs.** Update `tests/sidebar-live.bats` line 49 and the
  docs above.
- [ ] **Step 9: gates.** Commit this plan file with the work (CLAUDE.md). `cd generator && OG_REQUIRE_TMUX=1 go test ./... -count=1`,
  `nix build .#lint --accept-flake-config`, `nix flake check --no-build`,
  `nix run --inputs-from . nixpkgs#nix-fast-build -- --no-nom --skip-cached --flake .# --select 'f: f.checks.x86_64-linux'`,
  then push and `ssh mbp nix build --no-link -L 'github:noamsto/tmux-og/<sha>#checks.aarch64-darwin.generator-go-lint'`.

## Consumer map (shared contract: the side-status format and its options)

- `sideStatusFormat` -> `SideStatusBlock` -> `config/tmux.conf.tmpl:378` ->
  generated conf: new `@og_side_row_*` globals plus `side-status-format`.
  Changed. Placement `top` emits none of them (compatible, covered by
  `TestSideStatusBlockTop`).
- `config/tmux.conf.reference.nix` and `tmux-conf-extraction-assertions`: changed.
- `tests/sidebar-live.bats` lines 49, 395, 458, 473: line 49 changes, the others
  expand `side-status-format[0]` and stay compatible.
- `tmux-reflow-windows` reads `@og_side_status`, not the row: unchanged.
- No script reads `side-status-format` (`rg` checked). A resident older server
  never sees the block (`%if "#{side-status}"`): unchanged.
- Option namespace: `@og_side_row_*` is new, read only by the row.
- Remote bridge mirrors are windows with `@bridge_*` stamps and render through the
  same row: covered by the harness mirror states.

## Acceptance

- [ ] Crew-fixture cost per expansion >= 2x lower than main: Step 5 table in the
  PR, Linux and mbp.
- [ ] Budget test lowered and green: Steps 1, 6.
- [ ] Differential harness 0 diffs vs main: seeds and rounds in the PR `## Testing`.
- [ ] `cd generator && OG_REQUIRE_TMUX=1 go test ./... -count=1`: Step 9.
- [ ] `nix build .#lint --accept-flake-config`: Step 9.
- [ ] `nix flake check --no-build`: Step 9.
- [ ] nix-fast-build x86_64-linux checks: Step 9.
- [ ] PR CI green on both build jobs: after push.
