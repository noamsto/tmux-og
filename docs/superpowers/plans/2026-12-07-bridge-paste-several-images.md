# Bridge paste: several images in one ctrl+v (#1461)

Goal: a `ctrl+v` in a mirror pane uploads every image on the local clipboard
(several copied files, Finder or Files) and types all remote paths, in order.
A single image keeps today's bytes, latency and messages.

## Decisions

- **Model.** `clipboardProbe` becomes `{items []clipboardImage; skipped int}`;
  `clipboardImage{ext string; extract func() (data []byte, ext string, err error)}`
  is today's probe, one per image: `ext` is the static hint (clipboard-tool
  items; empty for file items), the `ext` extract returns is the one used
  (file items return the sniffed one). `paste` runs `pasteExtRe` and `newPath`
  on the post-extract ext; the early bmp refusal stays for static hints, and a
  post-extract unsupported ext is a per-item failure. A probe may also carry
  `expand func() ([]clipboardImage, error)` (macOS pasteboard items, below),
  run in the paste goroutine. `skipped` counts non-image entries in a file list.
  A single-image probe is `items` of length 1, so the existing path is the
  N=1 case, not a separate branch.
- **Sources.**
  - macOS: when `clipboard info` lists `«class furl»`, a JXA one-liner
    (`osascript -l JavaScript`, `NSPasteboard.generalPasteboard.readObjectsForClasses`
    with `[NSURL]`, file URLs only) prints one POSIX path per line. Image files
    become items. File URLs go first on macOS because Finder can attach the
    file's icon as TIFF, which today's probe would paste instead of the files.
    The JXA call *failing* (error, timeout) falls through to today's
    image-class probe. The call *succeeding* with zero image files never falls
    through: the byte is forwarded with a notice
    (`pasteForwardedMsg + "no image among N copied file(s)"`), so a copied PDF
    never pastes its icon. The same notice for a Linux `text/uri-list` that has `file://` entries but
    zero image files and no image MIME target. A uri-list with no `file://`
    entry at all (a copied link) is text: `ok=false`, silent, as today.
  - macOS several image items (no file URLs, e.g. several photos copied from
    Preview/Photos): `clipboard info` stays first and unchanged. Only when it
    lists an image class and no `«class furl»` does the probe return today's
    one-item probe plus an `expand`, which runs *in the paste goroutine*
    (reading phase, bounded by `clipTimeout`): a JXA call counts
    `NSPasteboard.generalPasteboard.pasteboardItems` carrying
    `public.png`/`public.tiff`/`public.jpeg`; with ≥2, item i is extracted by
    running the script with index i, printing the item as base64 PNG
    (`NSBitmapImageRep` for TIFF/JPEG). Count of 1 or JXA failure → the
    one-item probe extracts exactly as today. So a text paste and a lone
    screenshot make exactly one osascript call, as now (a probe test with an
    argv-dispatching stub asserts it). The `«class furl»` JXA is the only
    extra synchronous fork, and only when files are on the pasteboard.
  - The `«class furl»` JXA and the Linux `text/uri-list` read run inside the
    synchronous probe on the pump: each bounded by `clipTimeout`, stdout by
    `io.LimitReader` (list: 64 KiB; per-item extract: base64 of
    `pasteMaxBytes`, as `extractClipboardImage` does).
  - Linux (xclip, wl-paste): an `image/*` target wins exactly as today. Else a
    `text/uri-list` target is read (`xclip -t text/uri-list -o`,
    `wl-paste --type text/uri-list`) and parsed.
  - File items are read locally in the async goroutine: `os.Stat` must be a
    regular file, size ≤ `pasteMaxBytes`, content must sniff as `image/*`
    (`http.DetectContentType`), read via `io.LimitReader`. Extension (png, jpg,
    jpeg, gif, webp, case-insensitive, via `pasteExtRe`) is the gate before the
    file is touched; anything else is skipped and counted.
- **Caps** (constants, documented): `pasteMaxImages = 10`, per-image
  `pasteMaxBytes` (8 MiB, unchanged), `pasteMaxTotalBytes = 32 MiB`. More than
  10 images, or a running total past 32 MiB while reading → refuse the whole
  paste before any path is inserted, with a message naming the cap.
- **Goroutine flow** (`paste`): read items sequentially in clipboard order
  (single item: same concurrent client lookup + extract as today) → drop
  items whose read failed or exceeded the per-image cap (collect reasons) →
  if none left, say the reasons, final with no insert → pick one path per
  remaining item → post `ready{paths}` (all paths, insert is one send, ≤ 10 ×
  57 bytes ≪ `InputChunkBytes` 2048) → upload sequentially, each under its
  own `pasteTimeout` child of one cancelable parent → final.
- **Partial failure.** The final result carries `okPaths` and a message
  summarising failures (`3 of 4 images pasted; image 2 upload failed: …`,
  plus `skipped N unsupported file(s)`; only `file://` entries count). `settle`: when the final has failures
  and the insert went in whole and nothing passed since, erase the whole
  insert (`0x7f` × `insertLen`) and, if `okPaths` is non-empty, send the
  insert for just those — synchronously on the pump, before the held-input
  replay, exactly like today's erase. A refused erase or reinsert send shows
  `pasteDroppedMsg` and appends `(path left in the prompt)`. The handler's
  `path string` becomes `paths []string` (Steps 1 and 8 use that name; settle
  also reads its length for the done message). If something passed, leave the insert
  and append `(failed paths left in the prompt)`. A single failed image
  behaves as today (`okPaths` empty).
- **Insert** = concatenation of `pasteInsert(mode, path)` per path (path +
  one space each), in clipboard order. `pasteInsert` itself is unchanged, so N=1
  is byte-identical.
- **Messages.** Reading label `reading clipboard image` (N=1, unchanged) /
  `reading N clipboard images`; upload label `uploading image (SIZE)` (N=1) /
  `uploading image i/N (SIZE)`. Success: `tmux-og: image pasted` (N=1) /
  `tmux-og: N images pasted`; a non-zero `skipped` appends `, skipped K
  unsupported file(s)` and uses the failure TTL so it stays readable.
- **Back-to-back pastes.** No new mechanism: a second `ctrl+v` during a paste
  is held (`submitHold` holds `0x16`, `splitFree` holds it while reading) and
  re-intercepted when the final replays through `handle`, which starts the next
  paste after the first's inserts. A test pins the order for two multi-image
  pastes.
- **Extension.** The path extension is lowercased from the file name
  (`.PNG` → `png`) and `jpeg` kept as is (`pastePathRe` allows both); when the
  sniffed type disagrees with the extension (JPEG named `x.png`) the sniffed
  type wins (`image/png|jpeg|gif|webp` → ext), and an unsupported sniffed type
  (bmp, tiff, heic) is a per-item failure reported at the final.
- **Latency worst case.** Uploads are sequential, each under its own
  `pasteTimeout`: a held Enter can wait up to N × 5 s (≈50 s at 10 images).
  Documented. Step 8 updates the close-drain comment in `daemon.go` (≈3780,
  "`clipTimeout` plus `pasteTimeout`") and the doc's matching sentence to the
  real bound, N × (`clipTimeout` + `pasteTimeout`).
- **Out of scope:** parallel uploads; per-image progress bars. macOS JXA
  paths cannot be run on this (Linux) host: the parse and fallback logic is
  tested, the JXA itself is covered by the owner's manual check.

## Files

- `picker/remotebridge/daemon/paste.go`: probe model, caps, multi-item `paste`,
  `settle` partial-failure rewrite, uri-list parse, file extract, macOS JXA tool.
- `picker/remotebridge/daemon/pasteprogress.go`: pluralised done message helper.
- `picker/remotebridge/daemon/paste_test.go`, `paste_progress_test.go`,
  `paste_agents_test.go`, `pumpinput_test.go` (literal at :984): migrate `clipboardProbe{ext, extract}` literals to
  `items`; add the new tests (new `paste_multi_test.go` for the new ones).
- `docs/agents/bridge-graphics-paste.md`: new "Several images" bullet; amend the
  macOS/Linux listing bullet and "Failures are visible".
- `docs/agents/bridge-daemon.md`: the remote-requirements row names `text/uri-list`.

## Steps

- [ ] **Step 1: reshape the probe, no behaviour change** (`paste.go`, tests).
  Add `clipboardImage`, change `clipboardProbe` to `items`/`skipped`, make
  `probeClipboardImage` return a one-item probe, `paste` iterate `items`
  (still single-item behaviour via the N=1 code path), migrate test literals
  (`probe.ext` → compare `len(probe.items)` and `items[0].ext` only when non-empty, so the ok=false cases of `TestProbeClipboardImage` cannot panic; `rg -n 'clipboardProbe\{' picker` finds nothing unmigrated). `extractClipboardImage` returns the new `(data, ext, err)` shape (static ext),
  `TestExtractOsascriptPNG` (`paste_test.go:1025`) changes to
  `items[0].extract()` with three results, and `paste`'s early `pasteExtRe`
  refusal skips an empty static ext. Proof: `cd picker && go test -race ./remotebridge/daemon/...`
  green with the existing tests unchanged except those migrations.
- [ ] **Step 2: failing tests for the parsers** (`paste_multi_test.go`).
  `TestParseURIList` (CRLF and LF, `#` comments, `file://host-less` and
  `localhost`, percent-decoded spaces/UTF-8, non-`file` schemes and
  non-image extensions skipped and counted, order preserved, uppercase `.PNG`
  accepted, `.bmp`/`.heic` skipped); `TestParseOsascriptFileList` (JXA output
  lines: image paths kept in order, blank lines and non-image dropped,
  skipped count; `.PNG` → `png`). Proof: `go test -run 'TestParseURIList|TestParseOsascriptFileList' ./remotebridge/daemon/` fails to compile/red.
- [ ] **Step 3: implement the parsers** (`paste.go`): `parseURIList(string) (paths []string, skipped int)`,
  `parseFileList(string) (paths []string, skipped int)` (shared
  extension filter `imagePathExt`). Proof: Step 2 tests green.
- [ ] **Step 4: failing tests for file items** (`paste_multi_test.go`).
  `TestFileImageExtract` in `t.TempDir()`: valid PNG bytes read; a JPEG named
  `x.png` returns ext `jpg` from `extract`'s second result; a bmp-bytes file errors; directory,
  symlink-to-nothing, a file named `x.png` whose bytes are text (sniff fails),
  and an over-`pasteMaxBytes` file (sparse via `Truncate`) each error.
  Proof: red.
- [ ] **Step 5: implement `fileImage(path) clipboardImage`** (`paste.go`).
  Proof: Step 4 green.
- [ ] **Step 6: wire the sources into the probe** (`paste.go`, `paste_multi_test.go`).
  Add `text/uri-list` to the `xclip`/`wl-paste` tools (extract by tool args),
  and for `osascript` a `furl` path: list contains `«class furl»` → run the JXA
  script, parse, build file items; empty/failed → image-class path. Probe
  tests use an argv-dispatching stub (like `TestExtractOsascriptPNG`,
  `paste_test.go:1008`; `writeClipStub` prints one body for any argv) the way `TestProbeClipboardImage` (`paste_test.go:908`)
  does; add cases: uri-list only → N items; MIME + uri-list → MIME wins
  (one item); uri-list with only non-image files and no image MIME → err
  `no image among N copied file(s)`; osascript furl ok; furl listing that also
  lists `TIFF picture` with JXA printing only `/x/a.pdf` → same err, no
  image-class item; furl JXA *failure* → falls back to PNG class; two
  pasteboard image items → the probe returns ONE item with `expand != nil`, the
  stub's argv log shows exactly one osascript call, and `probe.expand()` with a
  count-2 stub returns 2 items (count 1 or JXA failure → `expand` errors or
  returns <2 and the original item is used). Implement `clipboardProbe.expand`
  and the count/index JXA calls (base64 PNG, `io.LimitReader`, `clipTimeout`)
  in this step; shared argv-logging, argv-dispatching stub helper in
  `paste_multi_test.go`. Proof: `go test -race -run TestProbe ./remotebridge/daemon/`.
- [ ] **Step 7: failing handler tests** (`paste_multi_test.go`, using
  `newPasteFixture` with a multi-item `probeClipboard` and a recording upload):
  order of uploaded paths and of the inserted paths in one send-keys;
  `TestMultiPastePartialFailure` (image 2 of 3 fails → insert of all three
  erased, then paths 1 and 3 inserted, message names the failure;
  with `passed` set → no erase, message ends `(failed paths left in the
  prompt)`); `TestMultiPasteCapRefused` (11 items → no ready, no insert, message
  names the cap; total-bytes overflow likewise); `TestMultiPasteSkippedNotice`; the fixture's `newPath` returns a constant, so
  these tests override it with distinct per-call paths (else order cannot fail);
  `TestTwoBackToBackMultiPastes` (second `\x16` delivered mid-upload is held
  and, at final, starts a second paste whose insert follows the first's, in order);
  `TestSingleImageUnchanged` (one item: exactly one send-keys equal to
  `sendKeysCmd(path+" ")`, pasteDoneMsg, unchanged labels; failure path:
  exact `tmux-og: image upload to remote failed: …`, erase of `insertLen`
  bytes, `(path left in the prompt)` when something passed). Proof: red.
- [ ] **Step 8: implement multi-item `paste` and `settle`** (`paste.go`,
  `pasteprogress.go`): `paste` calls `probe.expand` first when non-nil (inside
  the reading progress), falls back to `items` on error or fewer than 2 items,
  and applies `pasteMaxImages` to the expanded list (Step 7 adds a handler
  test: an `expand` probe yielding 2 items → 2 uploads, 2 inserted paths; the
  multi-image tests raise the fixture's `notified` buffer); caps, sequential read, ready with `paths`, sequential
  uploads, `okPaths`, erase-and-reinsert, pluralised messages/labels. Proof:
  Step 7 and all earlier daemon tests green under `-race`.
- [ ] **Step 9: docs** (`docs/agents/bridge-graphics-paste.md`, `bridge-daemon.md`; carry the N × (`clipTimeout`+`pasteTimeout`) drain bound into any doc stating the old one).
  Document sources and precedence, caps, partial-failure rewrite, back-to-back
  behaviour, the N × 5 s worst-case hold, the macOS JXA paths (unmeasured on this host: the worker has no
  macOS), the new `text/uri-list` requirement. Proof: `rg -n 'pasteMaxImages' docs/agents/bridge-graphics-paste.md` finds it.
- [ ] **Step 10: gate.** `nix build .#default`, `nix flake check`,
  `nix build .#lint --accept-flake-config`, all exit 0.

## Acceptance

- [ ] Unit tests: macOS listing parse (Step 2), uri-list mixed/ordered (Step 2),
  order preserved, partial failure, cap refusal, two back-to-back pastes,
  single-image unchanged (Step 7) → `go test -race ./remotebridge/daemon/...`.
- [ ] `nix build .#default` exits 0 (Step 10).
- [ ] `nix flake check` exits 0 (Step 10).
- [ ] `nix build .#lint --accept-flake-config` exits 0 (Step 10).
- [ ] `docs/agents/bridge-graphics-paste.md` updated (Step 9).
- [ ] PR body carries the mbp → halo manual check steps (copy 3 images in
  Finder + 1 PDF → ctrl+v in a halo claude mirror → three paths and a
  skipped notice; a lone PDF → forwarded with the no-image notice; screenshot
  copy still pastes one; several Preview thumbnails paste several; paste twice
  quickly). A per-file read error under ~/Desktop, ~/Documents or ~/Downloads is
  macOS TCC denying the daemon, not a bug: grant the terminal Files access.
