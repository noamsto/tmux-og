# Plan: pending-CI refresh via `forged watch` instead of a clock

Task: `WORKER_TASK.md` (tier standard, `plan: required`), Closes #1357.

## Problem

`picker/prenrich` (the `tmux-pr-enrich-go` poller, run every 5s by the
`@og-pr-tick` monitor hook) already reads PR state through `forged`, but a PR
whose last rollup was `pending` keeps a `<sha1>.checks-pending<srv>` marker and
the 5s tick gate re-dispatches a `--tick-run-pending` checks-only pass on a
stepped clock (`pendingClocks`, `cache.go`): 30s for the first 10 min, 60s from
10–30 min, then `prCheckRefreshSeconds`, capped at `pendingMaxSeconds` (30 min).
Every one of those is a GraphQL read of the shared 5000/hr bucket, and the badge
only flips on the next tick after the clock fires. Replace the clock with
`forged watch` events (`checks.completed`, `state.changed`, `head.changed`):
hold one watch per pending repo, re-read on each event with `--max-age 0`, and
keep the timed clock only when `forged` is not installed.

## Design

### Event source

`forged watch [--pr N] --event checks.completed,state.changed,head.changed`
prints one JSON line per event (`{seq,type,number,old,new}`) and blocks until
interrupted. The repo resolves from the watch's cwd (forged defaults to
`GH_REPO` or the git remote; verified from both the worktree and the git common
dir — command in `## Testing`), so no `owner/repo` parser is added. One repo
watch when several PRs in the repo are pending, `--pr N` when exactly one is
(task doc). Reconnect contract (forged skill) — classify on stderr text, not exit
code alone (`forged watch -R bad/repo` also exits 1):

- `stream ended after seq N; reconnect with --since N` → rerun with `--since N`.
- `stream ended before any event` → rerun without `--since` **after** a backoff
  (else a daemon that keeps exiting before an event loops watch+read with no
  delay).
- a `resync` event line → cursor fell out of the buffer, re-read with
  `--max-age 0`.
- any other error (bad repo, dial failure) → unusable daemon for now: back off,
  retry up to the cap; the repo's marker is left to the normal 300s full pass.

### Watcher process (new mode `--watch-pending`)

The 5s gate already knows a pending marker exists (`hasPendingMarker`, a cheap
readdir). With `forged` on PATH it starts **one** detached watcher process
(not a pending pass) and leaves it running; without forged the existing clock
path is untouched. One process multiplexes all pending repos with one goroutine
per repo, capped at `maxPassEntries` (30).

`pendingGroups()` derives the pending set from the **window listing** (the marker
content is only `firstSeen\nsha1Fingerprint`, so it cannot name branches/PRs):
read `tmux list-windows` with the existing format, group non-mirror rows by git
common dir, keep rows whose `@pr_check_state == "pending"` and whose
`@pr_number` is neither empty nor `none`, and collect `dir`, the branch set, the
sorted `@pr_number` set and the windows. A repo with a marker but no live
pending row is dropped, and `sweepMarkers(live)` removes its orphan marker
(window closed).

```
runPendingWatch():
  clear a dead pidfile, write .pending-watch.pid<srv> (own pid + start epoch); defer remove
  deadline = now + pendingMaxSeconds
  handles = map[watchKey]*watchHandle{}          # survives re-check ticks
  ticker = time.NewTicker(clamp(e.watchRecheck, 30s))   # clamp: NewTicker(0) panics
  loop:
      groups  = pendingGroups()                  # list-windows grouping, no gh
      sweepMarkers(live)
      wanted  = map[watchKey]pendingGroup{}      # key = sha1(dir) + "|" + join(sortedPRs, ",")
      start a watchHandle for each wanted key not running
      cancel every running handle whose key is not wanted   # PR set change re-keys -> restart
      if no wanted and no handles: return
      if now >= deadline: cancel all; return
      select { <-ticker.C; <-ctx.Done(): cancel all; return }
```

A `watchHandle` runs `watchRepo(ctx, g)` once and is **kept alive** across
re-check ticks: the 30s tick starts/cancels handles and re-derives the wanted
set; it never forces a re-read. A repo whose pending PR set changes gets a new
key, so its handle is cancelled and restarted (a new watch incarnation, whose
one `onStart` read is allowed). `watchRepo`:

1. `e.r.watch(ctx, dir, "forged", watchArgs(g.prs, since), onStart, onLine)`.
   `runner.watch` starts the process, then calls `onStart` **before** reading
   lines, then feeds lines to `onLine`; `onLine == false` kills the child.
   `onStart` is `refreshPendingRepo(g, fresh=true)` — the forged skill's required
   **watch-then-read** order, so no event is lost between read and registration.
2. `onLine` parses the event, updates `since`, runs
   `refreshPendingRepo(g, fresh=true)`, and returns "still pending" (derived
   from the cache it just wrote). A false return is **terminal**: `watchRepo`
   returns a `settled` result, not a reconnect, so a cleared repo ends its
   handle instead of spawning another incarnation + read.
3. On return: `settled` or ctx cancelled → return; else reconnect per the
   stderr classification above, then re-read (`onStart` runs again) and continue.

`refreshPendingRepo(g, fresh)` re-runs the existing repo-group refresh with
`--max-age 0` (identity batch + checks batch), then `applyCache` for each window
and `armPendingMarker`/`os.Remove` — i.e. reuse `enrichRepoGroup` with a new
`fresh` flag rather than a second enrichment path. It runs exactly once per
watch incarnation (`onStart`) and once per event/reconnect, never on a timer.
With forged present, `runFullPass` **also** suppresses the pending clock: the
`due` computed from `pendingClocks`/the marker mtime (pass.go) is forced false
while `forgedCLI()` is true, so a pending repo's checks refresh only on the
`prCheckRefreshSeconds` (300s) `.last-check-tick` tick (plus the normal
`prRefreshSeconds` 120s pass) and on watch events — never on the 30s/60s pending
clock. No forged ⇒ byte-for-byte current behaviour.

### Anti-leak / bounds

- pidfile `.pending-watch.pid<srv>` holds the watcher pid + start epoch; the
  gate starts a watcher only when no live pid is recorded (dead pid cleared and
  replaced). The child writes it immediately at startup; a stale-pid test covers
  the dead-pid path. Removed on every graceful exit (defer).
- `execRunner.watch` sets a process-death signal via a build-tagged helper
  (`pdeathsig_linux.go` / `pdeathsig_other.go`, mirroring
  `picker/attach_linux.go` / `attach_other.go`, so the darwin build stays
  green); a SIGKILLed watcher's `forged` child also exits when its stdout pipe
  closes, so it self-reaps; a dead pidfile is cleared by the next gate. A killed
  watcher's child is the only residue, and it is short-lived.
- gate-side cap: the gate starts a watcher only while the marker's first-seen
  age `< pendingMaxSeconds`; past that the normal 300s full pass owns checks (the
  existing `.last-pending-tick` push-ahead already encodes this cap).
- the watcher exits when the pending set empties (PR settles, or `sweepMarkers`
  drops a closed window's orphan marker) and at `pendingMaxSeconds`.
- goroutines are cancelled via `context.Context` and joined with a
  `sync.WaitGroup`; no goroutine outlives `runPendingWatch`.

### Runner seam

Add to `runner` (runner.go):

```go
// watch execs name in dir and calls onStart once the process is running, then
// onLine for each stdout line until the process exits or onLine returns false
// (which kills the process); returns nil or a watchExitError carrying the last
// stderr line.
watch(ctx context.Context, dir, name string, args []string,
      onStart func(), onLine func(line string) bool) error
```

`execRunner.watch`: `exec.CommandContext` (kill on ctx cancel), start, `onStart`,
`bufio.Scanner` over stdout (large-buffer); a non-zero exit returns
`watchExitError{line: lastStderrLine}`.

### Fallback and TTL decision

- `runTickGate`: `forged` on PATH + pending marker + marker age < cap ⇒
  `ensurePendingWatcher` (idempotent via pidfile); otherwise the existing
  `.last-pending-tick` clock path. No forged ⇒ byte-for-byte current behaviour
  (existing gate tests stay green).
- `fetch.go` TTLs (`ttl` 60s / `ttlNone` 15s / `ttlTerminal` 3600s) stay. They
  encode the poller's own policy (a merged/closed PR is terminal for an hour, a
  "no PR" is cheap) and are read on every path, event-driven or not; forged's
  default freshness is only 30s and says nothing about terminality. Trimming
  them would change the full pass's call budget, not just the pending path, so
  the task's "trim only if tests show identical behaviour" is not met. Recorded
  in `docs/agents/enrichment.md`.

## Consumer / contract map (EVIDENCE_REVIEW.md)

Producer: `forged` daemon `watch` stream (external). Transformation:
`watchRepo`/`refreshPendingRepo` (new, `picker/prenrich/watch.go`) drive
`enrichRepoGroup` (pass.go) with `fresh=true`. Persistence:
`<sha1>.checks-pending<srv>` marker + branch caches (unchanged shape), new
`.pending-watch.pid<srv>`. Consumers: `runTickGate` (start/stop watcher),
`runFullPass`/`applyCache` (unchanged window writes; `fresh=false`),
`sweepMarkers` (unchanged sweep), `tests/enrich-budget.bats` (pins the no-forged
gate/clock path; forged is absent from the flake sandbox, so it stays green),
`scripts/tmux-pr-enrich.sh` mode doc. Edge dispositions: forged absent → clock
path (compatible, existing tests); watch dial/permanent error → in-process
backoff, no hot loop, marker left to the 300s full pass; reconnect after seq
loss → `--since` / bare rerun / `resync` re-read (new, tested); pending PR set
changes mid-watch → handle re-keyed, old cancelled, new argv (new, tested);
empty pending set → exit (new, tested); >30 pending repos → cap
(`maxPassEntries`); window closed mid-watch → `sweepMarkers` drops the marker,
watcher exits (new, tested); event between read and watch start → eliminated by
watch-then-read ordering (new, tested).

## Files

| file | purpose |
| --- | --- |
| `picker/prenrich/runner.go` | `watch` streaming method on `runner` + `execRunner` impl + `watchExitError` |
| `picker/prenrich/pdeathsig_linux.go` / `pdeathsig_other.go` (new) | build-tagged process-death signal for the watch child |
| `picker/prenrich/fake_test.go` | `fakeRunner.watch` scripted via a `watchFn` field |
| `picker/prenrich/watch.go` (new) | `runPendingWatch`, `watchRepo`, `watchHandle`, `watchKey`, `ensurePendingWatcher`, `refreshPendingRepo` (calls `pendingGroups`, pass.go), pidfile, event parse, reconnect, intervals |
| `picker/prenrich/watch_test.go` (new) | red-first unit tests (see steps) |
| `picker/prenrich/main.go` | `--watch-pending` dispatch; gate chooses watcher vs clock |
| `picker/prenrich/args.go` | `--watch-pending` mode flag |
| `picker/prenrich/pass.go` | `pendingGroups` helper + `fresh` param on `enrichRepoGroup`/`refreshRepoChecks` (`--max-age 0`) + `runFullPass` call sites |
| `picker/prenrich/pass_test.go` | update `TestPRReaders_UseForgedWhenPresent` call sites with `fresh=false` |
| `picker/prenrich/gh.go` | `forgedCLI()` (lookPath forged) |
| `picker/prenrich/fetch.go` | `enricher` watch intervals (`watchRecheck`, `watchBackoff`); clamp non-positive at use |
| `picker/prenrich/main_test.go` | gate: forged ⇒ watcher, no forged ⇒ clock |
| `picker/prenrich/args_test.go` | extend the mode table with `--watch-pending` |
| `docs/agents/enrichment.md` | forged-first refresh behaviour + TTL note |
| `docs/agents/scripts.md` | `tmux-pr-enrich` row: watcher mode |
| `scripts/tmux-pr-enrich.sh` | watcher mode (`--watch-pending`) comment |
| `modules/home-manager.nix` | `prCheckRefreshSeconds` description: clock is the no-forged fallback |
| `docs/diagrams/2026-12-01-feat-1357-pending-ci-refresh-via-forged-watch-inst-{issue,plan}.d2` | diagrams |
| `docs/superpowers/plans/2026-12-01-pending-ci-forged-watch.md` | this plan |

## Steps

- [ ] **Step 1: land the compiling seam + stubs (test infra)** — `runner.go`:
  `watch` on the interface, `execRunner.watch`, `watchExitError`. `fake_test.go`:
  `watchFn` + `fakeRunner.watch`. `watch.go`: declared stubs `runPendingWatch`,
  `watchRepo`, `watchHandle`, `watchKey`, `watchArgs`, `ensurePendingWatcher`,
  `refreshPendingRepo`, `pidPath` that compile and no-op/return-empty
  (`pendingGroups` is implemented in pass.go per the Files table, so it is a
  call, not a stub). `args.go`: `--watch-pending`. `fetch.go`:
  `watchRecheck`/`watchBackoff` fields set in `newEnricher`.
  Prove: `cd picker && go build ./prenrich/ && go vet ./prenrich/` → clean.
- [ ] **Step 2: red watcher tests** — `watch_test.go`:
  `TestWatch_EventTriggersFreshReads`: marker + pending cache + window armed;
  `watchFn` records an order log, calls `onStart`, then emits
  `{"seq":1,"type":"checks.completed","number":7}` and blocks. Assert the watch
  argv names the three events, `onStart` ran **before** the first line was
  consumed, **two** `--max-age 0` checks-batch calls (one `onStart`, one event),
  and `@pr_check_state` written `success` after the event;
  `TestWatch_NoTimedReread`: drive `e.watchRecheck` tiny, let a re-check tick
  pass with no events, assert still two fresh calls (no third);
  `TestWatch_ExitsWhenPendingClears`: the event's response settles the PR; assert
  `runPendingWatch` returns, pidfile removed, no second incarnation;
  `TestWatch_RekeysOnNewPendingPR`: one pending PR starts `--pr 7`; arm a second
  pending PR in the same repo; on the next tick the old handle is cancelled and
  the new argv covers both (no `--pr`, or `--pr 7 --pr 8` if the CLI allows —
  assert whichever the implementation chooses), with exactly one new `onStart`
  read; `TestWatch_StalePidIsReplaced`; `TestWatch_ClassifiesReconnect` (stderr
  `stream ended after seq 5` → argv has `--since 5`; `before any event` → no
  `--since`, with the backoff observed).
  Record the concrete assertion failure (first red must compile): e.g.
  `cd picker && go test ./prenrich/ -run 'TestWatch'` →
  `--- FAIL: TestWatch_EventTriggersFreshReads ... want 2 checks reads, got 0`.
- [ ] **Step 3: implement the watcher** — `watch.go` (supervisor keeping
  handles across ticks + re-keying, `watchRepo`, event parse, reconnect,
  terminal `settled`, cap, ctx+WaitGroup), `main.go` (`--watch-pending`
  dispatch), `pass.go` (`pendingGroups`, `fresh` plumbing with `--max-age 0`,
  `runFullPass` passes `false`), `pass_test.go` (two call sites `fresh=false`).
  Prove: `cd picker && go test ./prenrich/ -run 'TestWatch' -race` → pass.
- [ ] **Step 4: red gate test, then gate change** — `main_test.go`:
  `TestGate_ForgedStartsWatcher` (forged on PATH, `.last-tick` **fresh**,
  pending marker with first-seen `< cap`, `.last-pending-tick` stale/absent ⇒
  exactly one detach `--watch-pending`, `.last-pending-tick` untouched) and
  `TestGate_PastCapDoesNotStartWatcher`. Keep
  `TestGate_PendingMarkerStalePendingTickDispatchesPending` (no forged) green.
  Red first, then `main.go` `runTickGate` + `ensurePendingWatcher` in watch.go.
  Prove: `cd picker && go test ./prenrich/ -run 'TestGate'` → pass.
- [ ] **Step 5: prove the normal pass is untouched (no forged) and suppressed (forged)** —
  add `TestPass_ForgedSuppressesPendingClock` (forged on PATH, fresh
  `.last-check-tick`, due pending marker ⇒ the full pass runs no checks batch)
  and keep `TestPass_ChecksBatchGate/fresh tick with due marker runs` (no forged)
  green; assert `--max-age` appears only on the `fresh` path and the exact-argv
  tests (`TestPRReaders_UseForgedWhenPresent`, `TestPass_PendingOnlyRunsOnlyDueRepos`,
  `TestPass_GroupsByCommonDirAndRetriesGitRoot`) still pass.
  Prove: `cd picker && go test ./prenrich/... -race` → ok.
- [ ] **Step 6: fallback + bounded-error test** — `TestWatch_DialFailureBacksOff`
  (fake `watchFn` returns a dial error; with `e.watchBackoff`/`e.watchRecheck`
  tiny, assert it retries and does not busy-loop or leak a goroutine; `-race`).
  Prove: `cd picker && go test ./prenrich/... -race -count=1` → ok.
- [ ] **Step 7: docs** — `docs/agents/enrichment.md` (Refresh bullet: forged
  present ⇒ watcher, `--max-age 0` on event, exit conditions, clock only without
  forged, full pass unchanged; TTL rationale), `docs/agents/scripts.md`
  (`tmux-pr-enrich` row: new `--watch-pending` mode + pidfile),
  `scripts/tmux-pr-enrich.sh` mode comment.
  Prove: `nix build .#lint --accept-flake-config` → pass.
- [ ] **Step 8: diagrams** — write `issue.d2` + `plan.d2` under `docs/diagrams/`;
  `command -v d2` absent here ⇒ commit the `.d2` sources and put fenced `d2`
  blocks in the PR body with a one-line note.
- [ ] **Step 9: acceptance gate** — `nix build .#lint --accept-flake-config` and
  `nix flake check --no-build` pass; PR CI green (actions/runs URL in the
  ledger). Commit this plan as
  `docs/superpowers/plans/2026-12-01-pending-ci-forged-watch.md`.

## Testing (external-contract verifications to record)

```
forged watch --pr 1357 --event checks.completed   # cwd worktree + git common dir: no repo error (repo inferred)
forged pr list -R noamsto/tmux-og --state open --limit 3 --json number --max-age 0   # accepted (exit 0)
forged watch -R no/such/repo --pr 1                # exit 1, stderr "unsupported forge or host"
```

## Escalations (plan-critic cap)

The plan loop hit its 2-revision cap; the round-3 blocking findings are carried
verbatim in `## Escalated` in the PR body (also
`<crew_dir>/artifacts/<branch>/escalations.md`). Both were folded into this plan
as fixes: `runFullPass` forces `due=false` while forged is on PATH, and the
`Pdeathsig` field moves behind build-tagged `pdeathsig_{linux,other}.go` files.
The independent code-review gate verifies them.

## Acceptance checklist (task doc `## Acceptance`)

- [ ] Go tests with a fake forged watch: `checks.completed` triggers one
  enrichment pass for the PR; no timed re-poll while forged present; watcher
  exits when pending clears; fallback to the clock without forged — red first.
  → Steps 2–6, `go test ./prenrich/... -race`.
- [ ] `nix build .#lint --accept-flake-config` passes. → Step 7/9.
- [ ] `nix flake check --no-build` passes. → Step 9 (and CI).
- [ ] CI green on the PR (actions/runs URL). → Step 9, `gh pr checks`.
