# CI: shard the per-system build across parallel runners (#1481)

## Problem

PR CI waits on `build (aarch64-darwin, macos-15)`. Over the last 22 PR runs
(run ids 47692590396 … 48040818769) the darwin job averaged 21.3 min (max
31.1), Linux 9.0 min (max 12.8) and lint 1.0 min.

Measured from the job steps API and the nix-fast-build logs (`✔ <attr> (Ns)`
lines):

- Setup is small. Checkout takes 3 s, the nix install 37–42 s, cachix 3 s, and
  `nix flake check --no-build` 16–40 s. The nix-fast-build step is about 95% of
  the job. Queue time averages 1.5 min on darwin, with occasional 5–10 min
  waits on the macOS concurrency limit.
- The build step is CPU-bound on few cores. macos-15 runs at most 3 builds at
  once (`⏵ 3 building:` in every status line). On a typical code PR the summed
  per-check build time is 38–84 min on darwin and 21–46 min on Linux. Of the
  145 darwin checks plus 3 packages, 58–96 rebuild on a given PR.
- The heavy tail is a handful of live-tmux integration checks. Darwin medians:
  float-drag-integration-tests 343 s (up to 620 s), menu-bind 243 s,
  mirror-session-name 184 s, remote-tests 178 s, agent-repaint-integration
  163 s, and the four remote-m2 shards at 135–159 s each.

Cache-miss findings (why a PR rebuilds checks it did not touch). These are
structural to the product build. Fixing them means changing
`picker/default.nix` or `config/tmux.conf.nix`, which is out of scope here
(product code), so they are reported, not fixed:

1. `picker/default.nix` builds go-tools from `lib.cleanSource ./.` (all of
   picker/, `_test.go` and testdata included) plus `../controlmode`. Any edit
   there, a comment included, changes go-tools.
2. go-tools is embedded in the generated `tmux.conf` and in the wrapper's PATH
   (`picker-generate`, `tmux-pr-enrich-go`, `ogDispatchBin`, `wrapperBinPkgs`),
   so every check that uses `tmuxConfig`/`testTmuxConfig` rebuilds. A Go
   comment edit (#1478) rebuilt 94 of 148 darwin targets.
3. `tmux-wrapped` symlink-joins every script, so any script edit also rebuilds
   every wrapped-tmux check.
4. The aeye input feeds the conf and the wrapper (carousel), so an aeye bump
   rebuilt about 60 checks. A tmux-remux bump touches no check: 4 min darwin
   run.
5. `mkTmux` itself is cached unless nixpkgs, the tmux pin or the patch file
   changes. #1478 edited a comment in the patch, so that PR also compiled tmux.
   That cache miss is legitimate, not churn.

Pushing PR-built paths to cachix is rejected. The push would give unreviewed
PR code (passwordless sudo on the runner) write access to a cache that
installers substitute from. Today only reviewed main commits can write to it,
and this change keeps it that way. The gain would also be small: a follow-up
commit usually changes the same inputs again.

## Goal

The darwin build's PR wall clock, from the first darwin shard job's start to
the last darwin shard job's end (the ubuntu gate job excluded), is ≤ 12 min on a typical code PR. The same checks run on each
platform, runners stay GitHub-hosted, and the required check names stay.

## Design

Split each system's build target set into shards, each shard on its own runner:
darwin 3 shards, Linux 2 shards. A simulation over the 21 measured darwin runs
(list scheduling, 3 slots per runner; each run's actually-rebuilt targets
placed by the one static partition the script computes from full-set median
weights, not re-balanced per run) estimated the build-step makespan as
follows. Darwin: 4.8–10.3 min with 3 shards, against 12.7–28.0 min for one job.
A 4th shard buys almost nothing, because the longest single check bounds the
makespan, and it adds one more macOS slot per run. Linux: 3.0–6.3 min with 2
shards, against 5.4–11.6 min. Without the Linux split, Linux becomes the PR's
long pole.

### Target set and shard assignment: `.github/shard-checks.sh`

`shard-checks.sh <system> <shard> <count>` prints the nix-fast-build
`--select` expression for that shard.

- **Target set**: `attrNames checks.<system>` (via `nix eval`) plus the three
  packages the job builds today (`pkg-default`, `pkg-go-tools`,
  `pkg-tmux-remux`). It is the same set as today's `--select`, defined in one
  place.
- **Weights**: `.github/check-weights.json`, `{system: {attr: seconds}}`, the
  per-attr median of the measured runs above. An attr missing from the file
  (a new check) gets that system's median weight. A stale entry is ignored.
- **Assignment**: greedy LPT. Sort by weight descending, then by name, and give
  each target to the least-loaded shard (ties go to the lowest index). The three
  `pkg-*` targets are pinned to shard 1, which owns the package push on main.
  Shard 1 starts LPT with a fixed load of 90 s for its
  `nix flake check --no-build` (about 30 s of wall time across 3 build slots),
  so the balance and the load report account for that step.
  The assignment depends only on the target names, the weights file and the
  count, so every shard of a run computes the same partition. The script
  computes all shards, asserts that every target lands in exactly one shard,
  prints each shard's load and members to stderr, and emits only its own
  shard's expression.
- The weights come from `.github/check-weights.sh <run-id>…`. It fetches each
  build or shard job log of the given runs with `gh`, matches the job to its
  system by the system name in the job name, parses the `✔`/`✘ <attr> (NmSs)`
  lines, and writes the per-system median to `.github/check-weights.json`. A
  log that recompiled tmux (the `tmux-next-3.9-man` install lines) is
  included: the median absorbs that one-off cost.
- Attr names are validated against `^[A-Za-z0-9_-]+$` before they are inlined
  into the Nix expression.

### Workflow shape

- New reusable workflow `.github/workflows/build-shards.yml`
  (`on: workflow_call`). Inputs: `system`, `runner`, `shards` (a JSON list
  `[1..n]`; the shard count is its length, so no separate count can disagree
  with it), `eval-workers`, `docs-filter`. Secret: `CACHIX_AUTH_TOKEN`.
  One matrix job per shard, named `shard <i> (<system>)`. The matrix sets
  `fail-fast: false`, so a failing check in one shard never cancels its
  siblings. Each shard still runs every target it owns, and on main each one
  still reaches its push step (today's "one flaky check must not leave PRs
  rebuilding from scratch" contract). Its steps are today's build
  steps:
  - checkout with `fetch-depth: 0` (the scope diff needs the merge base) and
    the docs-only scope step, which runs only when `docs-filter`
    is set, on PRs;
  - nix install and read-only cachix;
  - `nix flake check --no-build`, on shard 1 only;
  - nix-fast-build with `--select "$(bash .github/shard-checks.sh …)"`;
  - the main-only push. Each shard pushes its own built paths through
    `cache-built-paths.sh`. Only shard 1 adds the package closures.
- `ci.yml` keeps `lint`. It replaces the `build` matrix with two callers:
  - `linux` (x86_64-linux, ubuntu-latest, shards `[1,2]`, eval-workers 4);
  - `darwin` (aarch64-darwin, macos-15, shards `[1,2,3]`, eval-workers 2,
    docs-filter on).
- Two gate jobs on ubuntu-latest carry the required names,
  `build (x86_64-linux, ubuntu-latest)` and `build (aarch64-darwin, macos-15)`.
  The darwin gate runs on ubuntu even though its name says macos-15. Each gate
  `needs:` its caller and runs `if: ${{ !cancelled() }}`. It passes only when
  `needs.<caller>.result == 'success'`, so a failed or skipped caller fails the
  gate. The ruleset needs no change.
- Unchanged: the `concurrency:` block and cancel-in-progress. They stay only
  at the top of ci.yml and are not copied into build-shards.yml: inside a
  called workflow `github.workflow` is the caller's name, so a copy would put
  the linux and darwin calls in one group, and one would cancel the other.
  Also unchanged: matrix `fail-fast: false`, `timeout-minutes: 60`,
  `NIX_CONFIG`, the docs-only rule (darwin, PR only: a docs-only PR skips every
  shard's build steps and the gate still passes), and read-only cachix on PRs.

### Docs

The CLAUDE.md line "CI mirrors the split: a `lint` job, and a `build` job on
…" is updated to describe the shards and gates, in the same PR.

## Coverage invariant

Every target that today's job builds is built by exactly one shard of the same
platform. The assertion in the script and a local partition check over all
shards (union = target set, pairwise disjoint) settle it.
`nix flake check --no-build` still runs once per platform.

## Costs and risks

- A docs-only PR now starts 3 macOS runners that each skip in seconds (1
  today). An ubuntu scope job feeding the darwin call would avoid that, but it
  would add its latency to every code PR. Docs-only PRs are the rarer case.

- More runner-minutes. Setup (about 1.5 min) is paid per shard, and shared
  intermediates (go-tools, tmux.conf, pickerChecked) can build on more than one
  shard. Estimated darwin slot-minutes per run go from about 21 to 25–30. The
  macOS limit of 5 concurrent jobs means a PR run plus a main push can now queue
  briefly.
- The weights drift as checks change. An unknown check gets the median weight,
  so balance degrades gracefully. Regenerating the weights is a data-only edit.
- The margin is thin. The simulated darwin makespan tops out at 10.3 min. The
  wall clock adds setup (about 1.5 min) and the script's `nix eval`. Shared
  intermediates also build once per shard: the single-job `✔` times charge
  them to whichever check built them first, so the simulation likely
  underestimates. Macos shard queueing counts too. If the probe runs exceed
  12 min, first split the overage into queue, setup and build from the step
  timings:
  - build-bound: raise the darwin shard count to 4. That helps only when the
    load is spread, not when one check dominates, and it is a one-line change.
    Then re-measure.
  - still over, or queue-bound: block on the dispatcher with the numbers. The
    PR does not ship over the target silently.

## Proof

Push one measurement-only probe commit that forces a typical code-PR rebuild,
like #1478's. It adds a comment line in a core script and a comment in a picker
Go file.

Cite at least two darwin wall clocks ≤ 12 min, from run ids on this PR (the
probe run and a re-run of it). For each probe run, record whether a main run overlapped
it, since macOS queueing counts against the wall clock. Then revert the probes
before merge.

The PR body's per-check measurements table gives, for darwin and Linux, the
before median (`check-weights.json`) and the after duration from the probe
runs, parsed the same way. Linux
before/after comes from the same runs. List the per-platform target set before
and after: the same `nix eval` names plus the 3 packages.
