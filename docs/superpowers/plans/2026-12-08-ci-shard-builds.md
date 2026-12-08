# Plan: shard the per-system CI build (#1481)

Spec: `docs/superpowers/specs/2026-12-08-ci-shard-builds-design.md`.

## File list

- `.github/check-weights.sh` (new): regenerates the weights from CI run ids.
  It reads each build or shard job log with `gh` and writes per-system medians
  of the nix-fast-build `✔`/`✘ <attr> (NmSs)` durations as JSON to stdout.
- `.github/check-weights.json` (new): the committed output of
  `check-weights.sh` over the 21 measured PR runs.
- `.github/shard-checks.sh` (new): `<system> <shard> <count>`. Takes the
  target set (`attrNames checks.<system>` plus 3 packages) and partitions it
  with LPT. Asserts the partition, logs every shard's load and members to
  stderr, and prints this shard's `--select` expression.
- `.github/workflows/build-shards.yml` (new): reusable `workflow_call`
  workflow, one matrix job per shard, carrying today's build steps.
- `.github/workflows/ci.yml` (modify): replaces the `build` matrix with
  `linux`/`darwin` calls and two gate jobs that carry the required check names.
- `CLAUDE.md` (modify): the one "CI mirrors the split" sentence.
- `docs/superpowers/specs/2026-12-08-ci-shard-builds-design.md`, this plan
  (new, tracked per CLAUDE.md).

Nothing else changes. No product code, no `flake.nix`, no test files.

## Steps

- [ ] **Step 1: write `.github/check-weights.sh`.**
  - Header: `#!/usr/bin/env bash`, `set -euo pipefail`, plus a comment saying
    what it reads and how to rerun it.
  - Usage `check-weights.sh RUN_ID...`. Repo from
    `gh repo view --json nameWithOwner -q .nameWithOwner`.
  - Per run, list the jobs with
    `gh api "repos/$repo/actions/runs/$id/jobs" --paginate --jq '.jobs[] | [.id, .name] | @tsv'`.
    Keep the jobs whose name contains `aarch64-darwin` or `x86_64-linux` (the
    old `build (…)` names and the new `shard i (system)` names both contain the
    system). The new gate jobs carry no `✔` lines, so they contribute nothing.
  - Per job, read the log with
    `gh api --allow-escape-sequences "repos/$repo/actions/jobs/$jid/logs"`
    (the local gh refuses escape-laden output without that flag),
    strip ANSI with `sed 's/\x1b\[[0-9;]*[a-zA-Z]//g'`, and match
    `{ grep -oE '\[group\](✔|✘) +[^ ]+ \(([0-9]+m)?[0-9]+s\)' || true; }`.
    The `|| true` matters: a gate job, or a shard whose targets were all
    cached, has no match, and under `pipefail` grep's exit 1 would abort the
    script. Turn each match into a `system<TAB>attr<TAB>seconds` row with awk
    (`NmSs` → `N*60+S`).
  - Feed all rows to one `jq -Rn` program. It groups by system and attr and
    takes the lower median, `sort | .[(length - 1) / 2 | floor]`. Print sorted,
    pretty JSON `{system: {attr: seconds}}`.
  - Proof: `shellcheck .github/check-weights.sh` and `shfmt -d .github/check-weights.sh`
    print nothing.

- [ ] **Step 2: generate `.github/check-weights.json`.**
  - Run `bash .github/check-weights.sh 48040818769 48007311842 48002704751 47983714786 47978935498 47975333795 47973333613 47921260926 47911836384 47904844232 47903987608 47863849103 47859750905 47854434314 47821966811 47812087311 47811927723 47807684560 47805302228 47696048673 47692590396 > .github/check-weights.json`.
  - Proof: `jq '.["aarch64-darwin"] | length' .github/check-weights.json` gives
    about 130, and `jq '.["x86_64-linux"] | length'` about 131.
  - Proof: `jq '.["aarch64-darwin"]["float-drag-integration-tests"]'` is in
    the 300–360 range (the scratch analysis found a median of 343).
  - Proof (zero-match path): `bash .github/check-weights.sh 47784333179` (the
    tmux-remux bump: one `✔` per job) exits 0. Feeding the script's row
    builder a job with no `✔` lines, from the gate jobs of the Step 10 wiring
    run (`bash .github/check-weights.sh <wiring-run-id>`), also exits 0 and
    prints `{}` or only the shard rows. Rerun it in Step 10.

- [ ] **Step 3: write the failing partition probe** (scratch, not committed).
  - `$SCRATCH/partition-probe.sh` runs for `sys in x86_64-linux aarch64-darwin`
    and `n in 2 3 4`. For each shard `i` it runs
    `bash .github/shard-checks.sh "$sys" "$i" "$n" 2>"$SCRATCH/err-$sys-$n-$i"`
    and scrapes the attr names out of the printed expression with
    `grep -oE '"[A-Za-z0-9_-]+"'`.
  - It asserts:
    - the concatenation over all `i`, sorted, equals
      `nix eval --json ".#checks.$sys" --apply builtins.attrNames` plus
      `pkg-default pkg-go-tools pkg-tmux-remux`, sorted (`diff` prints
      nothing);
    - `sort | uniq -d` prints nothing (the shards are disjoint);
    - all 3 `pkg-*` names come from shard 1;
    - `bash .github/shard-checks.sh "$sys" 0 3` and
      `bash .github/shard-checks.sh "$sys" 4 3` exit non-zero.
  - Proof: running it now fails, because `shard-checks.sh` does not exist.

- [ ] **Step 4: write `.github/shard-checks.sh`.**
  - `set -euo pipefail`. Usage `shard-checks.sh SYSTEM SHARD COUNT`. The
    weights path resolves from the script's own directory
    (`"$(dirname "${BASH_SOURCE[0]}")/check-weights.json"`). The `nix eval` of
    `.#checks` runs from the repo root, as CI and the probe do. The jq program
    goes in single quotes, so bash never expands the Nix `${n}`. Validate
    that SYSTEM matches `^[a-z0-9_]+-[a-z0-9_]+$` and that SHARD and COUNT are
    integers with `1 <= SHARD <= COUNT`. Otherwise print usage to stderr and
    exit 2.
  - `names=$(nix eval --json ".#checks.$system" --apply builtins.attrNames)`.
  - One `jq -n` program over `--argjson names`,
    `--slurpfile w .github/check-weights.json`, `--arg sys`, `--argjson count`,
    `--argjson shard`. It produces `{loads, shards: [[names…]…], expr}`:
    - `ws = $w[0][$sys] // {}`. `median` = lower median of its values, or 1
      when it is empty.
    - Error out unless every target matches `^[A-Za-z0-9_-]+$`.
    - The `pkg-*` targets seed shard index 0. Shard index 0's load starts at
      90 (`nix flake check --no-build`), the others at 0.
    - The remaining targets are sorted by `[-(ws[n] // median), n]`, then
      `reduce` gives each one to `(.load | index(min))`.
    - Assert that the union of the shard lists, sorted, equals the targets,
      sorted, and that the lengths match (no duplicates). Otherwise error.
    - `expr` is
      `f: let t = f.checks.SYS // { pkg-default = f.packages.SYS.default; pkg-go-tools = f.packages.SYS.go-tools; pkg-tmux-remux = f.packages.SYS.tmux-remux; }; in builtins.listToAttrs (map (n: { name = n; value = t.${n}; }) [ "a" "b" … ])`
      for shard `$shard`.
  - Log `shard i/n: load Ns, K targets: a b c …` for every shard to stderr.
    Print `expr` to stdout.
  - Proof: `bash $SCRATCH/partition-probe.sh` exits 0.
  - Proof: `shellcheck` and `shfmt -d` on the file print nothing.

- [ ] **Step 5: prove a shard's expression selects real derivations.**
  - For `aarch64-darwin` 1/3 and `x86_64-linux` 2/2, run
    `sel=$(bash .github/shard-checks.sh …)` and then
    `nix eval --impure --json --expr "let f = builtins.getFlake (toString ./.); in builtins.attrNames (($sel) f)"`.
    (`getFlake` reads the git index, so `git add` the new files first.)
  - Proof: the printed names equal that shard's stderr member list.
  - Proof: `nix eval --impure --raw --expr "let f = builtins.getFlake (toString ./.); in (($sel) f).pkg-default.drvPath"`
    (on shard 1) prints a `.drv` path.

- [ ] **Step 6: write `.github/workflows/build-shards.yml`.**
  - `on: workflow_call` with these inputs:
    - `system`, `runner` (string);
    - `shards` (string, JSON list such as `'[1,2,3]'`);
    - `eval-workers` (number);
    - `docs-filter` (boolean, default false).

    It takes the secret `CACHIX_AUTH_TOKEN` (`required: false`). It has no
    `concurrency:` block.
  - One job, `shard`:
    - `name: shard ${{ matrix.shard }} (${{ inputs.system }})`;
    - `strategy: { fail-fast: false, matrix: { shard: ${{ fromJSON(inputs.shards) }} } }`;
    - `runs-on: ${{ inputs.runner }}`, `timeout-minutes: 60` (keep the
      existing comment), `env: NIX_CONFIG: accept-flake-config = true`.
  - Steps, copied from today's `build` job with the existing comments kept:
    1. checkout with `fetch-depth: 0`;
    2. the `scope` step, with `if: inputs.docs-filter && github.event_name == 'pull_request'`
       and its body unchanged;
    3. determinate-nix and read-only cachix, each
       `if: steps.scope.outputs.docs_only != 'true'` (unchanged from today);
    4. `nix flake check --no-build`, with
       `if: steps.scope.outputs.docs_only != 'true' && matrix.shard == 1`;
    5. new `id: select` step (same docs-only `if`). Pass `SHARDS`, `SHARD` and
       `SYSTEM` through `env:`, never `${{ }}` inside `run:`. It runs
       `count=$(jq length <<<"$SHARDS")` and
       `jq -e '. == [range(1; length + 1)]' <<<"$SHARDS" >/dev/null`, so the
       matrix is exactly 1..n and no shard is dropped. Then it runs
       `expr=$(bash .github/shard-checks.sh "$SYSTEM" "$SHARD" "$count")` and
       writes `expr` to `$GITHUB_OUTPUT` with a heredoc delimiter;
    6. the `fast-build` step, unchanged except
       `--eval-workers ${{ inputs.eval-workers }}` and `--select "$SELECT"`,
       with `env: SELECT: ${{ steps.select.outputs.expr }}`;
    7. the push step: same `if` and `continue-on-error`,
       `env: CACHIX_AUTH_TOKEN: ${{ secrets.CACHIX_AUTH_TOKEN }}`, `SHARD`,
       `SYSTEM`. The `nix build` of the three packages is wrapped in
       `if [ "$SHARD" = 1 ]; then … fi` (shard 1 owns them). Its comment says
       each shard pushes what it built.
  - Proof: `nix develop -c nix run --inputs-from . nixpkgs#actionlint -- .github/workflows/build-shards.yml`
    prints nothing (inside the devShell, shellcheck is on PATH, so actionlint
    also lints the `run:` scripts).

- [ ] **Step 7: rewrite the build part of `.github/workflows/ci.yml`.**
  - Keep `on`, `concurrency` and `lint` byte-for-byte. Replace `build` with:
    - `linux`: `uses: ./.github/workflows/build-shards.yml`, `with:` system
      `x86_64-linux`, runner `ubuntu-latest`, shards `'[1,2]'`,
      eval-workers 4, `secrets: CACHIX_AUTH_TOKEN: ${{ secrets.CACHIX_AUTH_TOKEN }}`.
    - `darwin`: the same with `aarch64-darwin`, `macos-15`, `'[1,2,3]'`,
      eval-workers 2, `docs-filter: true`.
    - `linux-gate` (`name: build (x86_64-linux, ubuntu-latest)`) and
      `darwin-gate` (`name: build (aarch64-darwin, macos-15)`):
      `needs: <caller>`, `if: ${{ !cancelled() }}`, `runs-on: ubuntu-latest`,
      `timeout-minutes: 5`, one step `test "$RESULT" = success` with
      `env: RESULT: ${{ needs.<caller>.result }}`.
  - Above the gates, a comment says why they exist: the names match the
    ruleset's required checks, and the darwin gate runs on ubuntu because it
    only reads the shard result.
  - Move the docs-only comment into `build-shards.yml`. Keep a one-line
    pointer in ci.yml.
  - Proof: `nix develop -c nix run --inputs-from . nixpkgs#actionlint -- .github/workflows/ci.yml`
    prints nothing.
  - Proof:
    `grep -c 'build (x86_64-linux, ubuntu-latest)\|build (aarch64-darwin, macos-15)' .github/workflows/ci.yml`
    gives ≥ 2.

- [ ] **Step 8: update CLAUDE.md.**
  - Replace "CI mirrors the split: a `lint` job, and a `build` job on
    `x86_64-linux` + `aarch64-darwin`." with one sentence. It says the build
    runs as parallel shards per system (`.github/workflows/build-shards.yml`:
    Linux 2, darwin 3, balanced by `.github/check-weights.json`, which
    `.github/check-weights.sh <run-id>…` regenerates). It also says gate jobs
    carry the required `build (…)` names.
  - Proof: `rg -n 'build-shards' CLAUDE.md` matches once.

- [ ] **Step 9: local gate.** First `git add` every new or changed file
  (both scripts, `check-weights.json`, `build-shards.yml`, `ci.yml`,
  `CLAUDE.md`, the spec and the plan). `nix build .#lint` sees only indexed
  files.
  - Proof: `nix build .#lint --accept-flake-config` succeeds (shellcheck,
    shfmt, typos and trailing-whitespace over the new files).
  - Proof: `nix flake check --no-build --accept-flake-config` succeeds.
  - Proof: `bash $SCRATCH/partition-probe.sh` exits 0 again.

- [ ] **Step 10: CI proof on this PR.**
  - Commit the work and open the PR.
  - First run: the workflow-only diff changes no derivation, so every shard
    skips its targets as cached. This proves the wiring: 5 shard jobs, gate
    names present, all green.
  - Then push one probe commit `ci: probe — force a typical rebuild (revert before merge)`.
    It adds a trailing comment line to `scripts/lib-icons.sh` (a core script)
    and a comment line to one picker Go file.
  - Record the darwin wall clock: min `started_at` to max `completed_at` over
    the `shard i (aarch64-darwin)` jobs, from the jobs API. Report queue time
    (`started_at - created_at` per job) next to it, and the same pair for
    Linux. For the rerun, read `runs/<id>/attempts/2/jobs`, because the plain
    jobs endpoint returns only the latest attempt. Rerun the same run
    once (`gh run rerun <id>`) for the second sample. Note whether a main run
    overlapped either one.
  - If darwin is > 12 min, take the spec's escalation path: split the overage
    into queue, setup and build. If it is build-bound, set darwin shards to
    `'[1,2,3,4]'` and re-probe. Otherwise block on the dispatcher.
  - Parse the per-check after-durations from the probe runs with the same
    `✔` parsing (`check-weights.sh <probe-run-id>`) for the PR measurements
    table.
  - Gate failure path: no probe breaks a check, since that would change test
    logic. The PR argues the gate instead: `test "$RESULT" = success` under
    `!cancelled()` fails on `failure` and on `skipped`. Any probe run that
    hits a flaky check shows a red shard reaching the gate, which turns red.
    The docs-only path keeps today's scope step verbatim.
  - Revert the probe commit, and confirm the final run is green.
  - PR body `## Review notes` consumer map, all compatible:
    - the ruleset's required checks (gate names);
    - `cascade-notify.yml` (`workflow_run` of `CI`, success on main: the
      workflow name is unchanged, and it concludes after every shard's push);
    - bump-tmux and cascade-bump PRs (same required checks);
    - the cachix push-on-main contract (per shard, with packages on shard 1).
  - Spec deviation, noted in the PR: the count derives from the `shards` list
    (no separate `shard-count` input, so the two cannot disagree), and jobs are
    named `shard <i> (<system>)`.

## Acceptance

- [ ] Measurements table plus cache-miss findings with run ids → PR body,
  built from `check-weights.json` (before), the `check-weights.sh` output for
  the probe runs (after), and the spec's findings with their run ids:
  47975333795 (Go-comment PR, 94 of 148 rebuilt), 48007311842/48002704751
  (aeye bump, about 60), 47784333179 (tmux-remux bump, 4 min).
- [ ] Darwin wall clock ≤ 12 min on 2 runs → Step 10 jobs-API timings,
  cited by run id.
- [ ] Same check set per platform → the Step 3/9 probe (union equals
  `attrNames checks.<sys>` plus 3 packages, disjoint). The PR body lists the
  per-platform names, which equal today's `--select` set.
- [ ] `nix build .#lint --accept-flake-config` and
  `nix flake check --no-build` pass → Step 9.
- [ ] PR CI green → final run after the revert.
