# Plan: og project ghost chips, silent offline refresh, opaque timeout (#1338)

## Bug 1 design choice (sketched both)

(a) Tick deletes/marks unreachable caches of unconfigured hosts: destructive in a background hook, still leaves a
window where the picker draws the ghost until the next tick (5s/60s), and a manual `--host` seed would be deleted.
(b) Picker ignores caches of hosts outside `{LocalHost} ∪ cfg.RemoteHosts()`: fixes it at the reader, instant,
no deletion, tick untouched. Cost: one `project.LoadConfig()` (small JSON file read) per picker load, already done
by `wtModelFromEnv`; only executed when `len(keys) > 0`.

Chosen: (b). A configured-but-stale host stays in RemoteHosts, so keeps its dim chip. Config load error → treat as
empty config (only local chips), same fallback as `wtModelFromEnv`.

## Steps

1. `picker/projectrows.go`: add `var loadProjectConfig = project.LoadConfig` (test seam). In `loadProjectViews`,
   after `readProjectCaches()`, load config once and skip any cache whose `Host` is neither `project.LocalHost`
   nor in `cfg.RemoteHosts()`. Skipped caches neither add a chip nor set `reachable`.
2. `picker/project/refresh.go`: in the offline loop, track `wrote` per host; after the write, if `!opt.Tick`,
   print `og project: <host>: offline (Tailscale), not probed` to stderr (via `clean`), set exit code 1; if a
   cache existed and was written, verify with `ReadCache` (`CheckedAt`-style check: compare `SavedAt`/`Offline`
   since CheckedAt is unchanged: verify `got.Offline`) and print `cache not written` + exit 1 on mismatch.
   `code` must be declared before this loop. Tick stays silent.
3. `picker/project/open.go`: add helper `remoteTimeoutErr(ctx, host, stderr string, timeout time.Duration, err error) error`
   (or inline) : if `ctx.Err() != nil` return `fmt.Errorf("ssh %s: no answer within %s: %s", host, timeout, clean(stderr))`.
   Use in `(*opener).remote` (ssh prefix) and `runApprovalScript` (its own `host: ` prefix wording preserved on the
   non-timeout path; the timeout message for approvals reads `ssh <host>: no answer within 8s` per the task, for
   LocalHost use `<host>` without ssh). Use in `runNewScript` too with `newScriptTimeout` (same pattern present).
   Duration formatted from the constant via `timeout.String()` (8s).
4. Tests: `picker/projectrows_test.go` (unconfigured ghost: no chip, project with only-down configured hosts reads
   unreachable, configured stale host draws dim chip); `picker/project/refresh_test.go` (offline non-tick: stderr
   text, exit 1; tick silent, exit 0); `open_test.go` / `approvals_test.go` / `newwt_test.go` (blocking runner that
   waits on ctx.Done and returns a "signal: killed" error: error contains `no answer within`, not `signal: killed`).
5. Docs: `docs/agents/projects.md` lines 99/100/102: picker ignores unconfigured caches; offline non-tick prints and
   exits 1; timeout wording.
6. Gates: `cd picker && go test -race ./...`, `nix build .#lint`, `nix flake check --no-build`, picker-go-lint/tests.

## Risks

- A hub-only user with no config loses nothing: their remote chips already required a configured host.
- Existing tests that seed caches for unconfigured hosts in picker tests must set the config seam.
