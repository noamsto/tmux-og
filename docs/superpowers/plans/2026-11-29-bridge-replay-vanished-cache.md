# Plan: re-localise a retained kitty store whose cache file vanished (#1304)

Spec: `docs/superpowers/specs/2026-11-29-bridge-replay-vanished-cache-design.md`.
All paths below are relative to `picker/remotebridge/` unless they start with
`docs/`.

Gate for every step (run in `picker/remotebridge`, inside the devShell):
`go test -race ./graphics/... ./daemon/...` and `golangci-lint run ./...`.
Step 0 is exempt from the test gate: its new subtest is red by design, fails on
assertion (a) through Step 1, and must be green from Step 2 on. Step 1 runs its
`./daemon/...` gate with `-skip 'TestReseedRevealedReplaysBeforeSeed/vanished'`. `golangci-lint` still applies to it.

## Step 0: regression test first, red on main

File: `daemon/reveal_test.go`. Add a subtest to `TestReseedRevealedReplaysBeforeSeed`,
"a retained store whose cache file vanished while hidden replays an existing
file":

- Build a real `graphics.SSHFetcher` (`Host: "fake"`, `CacheDir: t.TempDir()`,
  `MaxBytes: 1<<20`). Its fake `Run` reads the cached key from
  `args[len(args)-2]`. When the key is `''` (no cached copy), it returns
  `"1700000000 9\n" + png`. Otherwise it returns the header only,
  `"1700000000 9\n"` (the remote's "unchanged"). This is the real `remoteFetch`
  contract.
- `sink := newOutputSink(local, graphics.New(f, nil))`, write
  `testKittyStore("9")`, read the store frame from `peer`, then delete every
  file in the cache dir. This stands in for `prune()` or a tmp cleaner.
- Register the sink and a mirror window exactly as the first subtest does,
  queue `@7`, use the same `scriptedRT`, and call `reseedRevealed`.
- Read the replay and seed frames (`replayThenSeedFrames`). Parse the replayed
  store: strip the `\x1bPtmux;` wrapper and its doubled ESCs, or feed the
  payload through `graphics.NewScanner().Feed` and take the chunk's `Seq`.
  Base64-decode its payload into the local path. Assert:
  (a) `os.ReadFile(path)` succeeds and equals `png`;
  (b) the seed frame still follows.

Run it on the unmodified tree:
`go test -race -run 'TestReseedRevealedReplaysBeforeSeed' ./daemon/`. It must
fail on assertion (a), not on compilation. Record the exact failure line for
the PR's `## Testing`. Commit the test alone (`test(bridge): …`) so the red
revision is a real commit.

## Step 1: fetcher, same-call refetch and the definitive-failure sentinel (R3, R4)

File: `graphics/fetch.go`, tests in `graphics/fetch_test.go`.

1. Add `var errUnfetchable = errors.New("remote file cannot be fetched")`
   (unexported; the proxy is in the same package).
2. In `fetch`, classify the `f.Run` error. If `errors.As(err, &ec)` holds for
   `ec interface{ ExitCode() int }` and the code is 1 (the remote file is
   unreadable or gone: `stat` failed, or `cat` failed after it) or 3 (over `MaxBytes`), return
   `fmt.Errorf("fetch %s: %w: %w", remote, errUnfetchable, err)`. Any other
   error stays transient and unchanged: exit 255 (ssh's own failure), a signal
   kill (`ExitCode()` -1), or a context error. "no header in reply" and
   "bad header" also wrap `errUnfetchable`.
3. Gone branch (`len(body) == 0` and the local copy is missing or unknown):
   delete the key as today. Then:
   - `key != ""`: unlock and `return f.fetch(ctx, remote, "")`, one retry
     with an empty key.
   - `key == ""`: return a **transient** error (no `errUnfetchable`). With an
     empty key the remote sent an empty body, because the file is zero bytes,
     most likely caught mid-rewrite. Never retry from this branch: an
     unconditional retry recurses forever on a zero-byte file.
   The `defer f.mu.Unlock()` in that branch must be restructured so the lock
   is not held across the recursive call (never hold `f.mu` across `Run`).
4. Tests:
   - Rewrite `TestFetcherRecoversWhenTheCachedCopyIsGone`. After `os.Remove`
     of the cached file, the next `Localize` succeeds in the same call. Its
     fake `Run` answers header-only for a non-empty key and full bytes for
     `''`. The returned file exists with the bytes, and `Run` ran twice for
     that call (header-only, then the transfer).
   - `TestFetcherZeroByteFileDoesNotLoop`: `Run` always returns
     `"1700000000 0\n"`. A first `Localize` (empty key) returns an error
     after exactly 1 `Run` call, and the error is not `errUnfetchable`.
   - `TestFetcherClassifiesDefinitiveFailures`: table-driven with a fake error
     type `exitErr{code int}` implementing `ExitCode() int` and `Error()`.
     Codes 1 and 3 give `errors.Is(err, errUnfetchable)`. Code 255, code -1,
     `context.DeadlineExceeded` and a plain `errors.New` do not. A reply with
     no header line and a malformed header are definitive.

## Step 2: proxy, revalidate retained stores before replay (R1, R2, R3, R5)

File: `graphics/proxy.go`, tests in `graphics/proxy_test.go`. Depends on Step 1.

1. Replace `retain map[string][]byte` with `map[string]*retained`:
   ```go
   type retained struct {
       remote  string // remote path the store was localised from; "" when not file-backed (t=d)
       local   string // local path the wrapped bytes name; "" when not file-backed
       seq     Seq    // the localised sequence, Keys/Payload deep-copied
       wrapped []byte
   }
   ```
   `Close`, the bulk-delete branch, `evict`, `retainStore` and `Retained` keep
   their semantics over the new value type. `order` is unchanged.
2. In `Filter`, have the `rewrite` callback record the batch outcome it used
   (`remote` and `oc.local`) in locals scoped to that chunk. When `isStore(q)`,
   call `retainStore(id, remote, local, q, wrapped)`. For a non-`t=f/t=t`
   store both are `""`. Deep-copy `q.Keys` and `q.Payload` into the entry,
   because the scanner's buffers must not be aliased.
3. Refactor `fetchBatch` into `localizePaths(ctx, paths []string)
   map[string]fetchOutcome` (the BatchLocalizer and sequential bodies as
   today) plus the chunk-walking path collection. `Filter`'s behaviour is
   unchanged.
4. `Replay()`:
   - Collect the distinct `remote` of every retained entry with `local != ""`
     whose `os.Stat(local)` fails. None → emit as today. No fetch, no context.
   - Otherwise one `context.WithTimeout(context.Background(), p.timeout)` and
     one `localizePaths` call for all of them.
   - Per missing entry:
     - On success, `cp := e.seq` with `Payload = base64(newLocal)`, then
       `e.wrapped = cp.EncodeWrapped()`, `e.local = newLocal`, `e.seq = cp`.
     - On `errors.Is(err, errUnfetchable)`, `evict(id)`, log
       `graphics: replay dropped i=%s: %v`.
     - On any other error, keep the entry, skip it in this replay's output and
       log `graphics: replay deferred i=%s: %v`.
   - Emit in `order`, oldest first. Skip the deferred ids.
   - `p.loc == nil` (relay-only) retains nothing, so this is unreachable there.
     Guard anyway by treating a nil `loc` as "emit as today".
   - Update the `Replay` doc comment. It may now block for at most
     `p.timeout`, like `Filter`, and only when a retained file vanished.
5. Tests (use real files under `t.TempDir()` where a file must exist):
   - `TestProxyReplayRelocalisesAVanishedFile`: the localizer returns
     `dir/a1` (created). Filter a store, remove `dir/a1`, then switch the
     localizer to return `dir/a2` (created). Replay names `dir/a2`. A second
     Replay makes no localizer call (count calls) and still names `dir/a2`.
   - `TestProxyReplayNoFetchWhenFilesPresent`: file exists, so Replay makes
     no localizer call and its bytes equal the stored output.
   - `TestProxyReplayEvictsADefinitivelyGoneStore`: the localizer error wraps
     `errUnfetchable`. Replay is empty, `Retained()` is false, and the next
     Replay makes no call.
   - `TestProxyReplayDefersATransientMiss`: the first re-localise returns
     `context.DeadlineExceeded`. Replay is empty and `Retained()` stays true.
     Then the localizer returns a created file, and the next Replay carries
     that store.
   - `TestProxyReplayLeavesDirectDataStoresAlone`: a `t=d` store
     (`a=T,i=5,f=100,t=d;<base64 bytes>`) replays byte-identically, with no
     localizer call.
   - Existing tests whose fakes return nonexistent paths (`/local/a.bin`) stay
     green: the re-localise returns the same path and the payload assertions
     still hold. Do not weaken any existing assertion. If one fails, fix the
     fake to use a real temp file instead.

## Step 3: pump refreshes `hasImages` after the replay

File: `daemon/daemon.go`, `case wire.FrameSeed:` in the sink pump. Directly
after the `gfx.Replay()` block (inside `if gfx != nil`), add
`s.hasImages.Store(gfx.Retained())`, since a definitive eviction can empty
retain. Depends on Step 2. The Step 0 test now passes. Run
`go test -race ./daemon/ -run 'Reveal|Graphics|Replay|Seed'` and then the
full gate.

## Step 4: docs (parallel-safe with Step 3)

File: `docs/agents/bridge-graphics-paste.md`.

- In the #731 reveal bullet, replace the residual "a replayed store whose
  cache file was pruned stays blank" with the invariant (#1304). `Replay`
  stats each retained file-backed store's local copy and re-localises a
  vanished one from its remote path in one batch under `fetchTimeout`. Name
  the causes: the shared `/tmp/og-gfx` is pruned by every pane's fetcher,
  oldest *write* first (a cache hit never refreshes mtime), and OS tmp
  cleaners. A definitive failure (remote exit 1/3, bad header) evicts. A
  transient one (deadline, ssh 255) keeps the store and skips this replay.
  New residual: after a transient miss nothing re-triggers the replay until
  the next reveal or reseed, even once the background fetch has warmed the
  cache.
- In the **Fetches** bullet: a header-only reply for a key whose local copy is
  gone refetches in the same call.

## Ordering

0 → 1 → 2 → (3 ∥ 4). Each step's subagent gets only its step, its files and
the gate command.
