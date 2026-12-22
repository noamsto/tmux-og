# A terminal base with bidi: Tern or something else

Research for [#1570](https://github.com/noamsto/tmux-og/issues/1570), done
2026-12-22. It follows the
[hands-on trial of Tern and Rex](2026-12-agent-terminals-trial.md). The
question: can Tern gain right-to-left text, and is another open-source
project a better base for the same kind of agent-aware workspace?

## Answer

**Keep tmux-og as the base. Use Tern, if you want it, as a window around
tmux-og, and send Tern small patches instead of forking it.**

- Tern's terminal grid has no bidi on purpose: it forces left to right. The
  rest of Tern (chats, editor, inputs) goes through a full Unicode bidi
  implementation.
- That makes Tern an "explicit mode" terminal, which is what tmux-og's
  FriBidi patch needs. One tmux setting should make Hebrew read correctly in
  tmux panes inside Tern. **Not yet seen on screen.**
- No project surveyed is a better base overall. kitty (unreleased master),
  `zellij terminal` (unreleased), the Herdr desktop app and cmux (macOS only)
  have bidi of their own, but each needs its own client on screen and gives up
  part of what tmux-og does today.

## How to read the claims

Everything below comes from reading source and docs, or from GitHub API
reads. **Nothing was built or run**, so no claim about what appears on screen
has been observed. **(U)** marks a claim I could not check even in source,
or that is an inference. Source pins:

| Project | Commit read |
|---|---|
| [Tern](https://github.com/stencil-hq/tern) | `5469cf783` (main, just after 1.0.2) |
| kitty / WezTerm / Ghostty | `73261078` / `d3ea91de` / `8bb0aac1` |
| Zellij / tmux | `53cc56c6` / `b4bdc782` |
| Herdr TUI / Herdr app / herdr-core / TUIOS | `fc0f99a5` / `31788417` / `fae26f20` / `f04d2649` |

## Comparison

| Base | License | Bidi in terminal text | Scripting and plugins | Agent status | Remote and persistence | Maturity | NixOS / macOS |
|---|---|---|---|---|---|---|---|
| **tmux + tmux-og** | ISC (tmux) | **Yes**, carried FriBidi patch; upstream has none | CLI, formats, hooks, control mode | tmux-og's Claude Code layer | ssh + the tmux-og bridge; tmux-remux | built from upstream master (`next-3.9`) | this flake / yes |
| **Tern** | MIT | No in the grid; yes in Tern's own UI text | CLI, JSON events, Luau plugins, SDK | Agent chats, alerts, OSC 7501 | Own daemon, QUIC, phones, browser; programs die with the daemon | 2 weeks public, very active | no flake; needs packaging / yes |
| **kitty** | GPL-3.0 | Yes, **master only**; a program opts in (`CSI 8 h`) | `kitten @`, kittens, watchers | OSC 7501 | New "domains" daemon, master only; kitty client required | mature; 0.51.1 released | nixpkgs 0.51.1 has no bidi / yes |
| **WezTerm** | MIT | Experimental, incomplete | Richest: `wezterm cli`, Lua, plugins | none found (U) | Mux over unix, SSH, TLS | active commits, no tagged release since 2024-02 | nixpkgs, flake / yes |
| **Ghostty / libghostty** | MIT | None, forced left to right | small CLI; `libghostty-vt` library | none in the app | none in the app | 1.4.0; large and active | nixpkgs, flake / yes |
| **Zellij** | MIT | Only in `zellij terminal`, unreleased | `zellij action`, `events`, WASM plugins | OSC 7501, inbox | HTTPS attach, not ssh | mature; 0.46.1 released | nixpkgs, no flake / yes (bidi there U) |
| **Herdr TUI** | Apache-2.0 | None; server-side PR open | Socket API with `agent.wait` | screen manifests, hooks | ssh to many machines | 0.9.5; merges slowed to 2 in 30 days | nixpkgs, flake / yes |
| **Herdr app** | Apache-2.0 | Yes, opt-in, app only | `herdr-core` CLI and events | OSC 7501 only | ssh machines | 2 months old | Linux x86-64 and ARM64 binaries, no Nix package found (U) / Apple silicon |
| **cmux** | GPL-3.0-or-later (server parts BUSL) | Yes, right-to-left shaping in its Ghostty fork; cursor and selection unchecked (U) | CLI, Unix socket | notifications and agent hooks | `cmux ssh` | 29k stars, very active | none (macOS app) / yes |
| **TUIOS** | MIT | None found (text search) | JSON control, `wait-for` | inbox, OSC 7501 | own daemon, other machines | 0.13.3 | nixpkgs, flake / yes (U) |

## Tern

### Where text is shaped and drawn

- `lib/text` is Tern's text stack (HarfBuzz-compatible shaping through
  `harfrust`). `lib/text/src/bidi.rs` implements UAX #9 on `unicode-bidi`,
  with directions `Ltr`, `Rtl`, `Auto` and `LtrOverride`.
- The terminal core is `lib/term`. `Screen::runs` (`src/screen.rs:1179`) turns
  a row into runs of equally styled cells, in logical order.
- `lib/termview` draws them. `src/paint.rs:647-650` says "Cells hold text in
  logical order: no bidi reordering on the grid" and sets
  `direction: text::Direction::LtrOverride`. Each run is shaped on its own
  and every glyph is then pinned to its cell (`pin`).
- UI text outside the grid takes its direction from a `dir` attribute and
  defaults to `Ltr` (`lib/ui/src/style/mod.rs`, `direction`), so Hebrew runs
  there are reordered. A paragraph that starts in Hebrew keeps a
  left-to-right base unless the view sets `dir`. This includes, as far as I
  read it, the native Claude Code chat (ACP) view (U: not seen).

### The cheap route: tmux inside Tern

tmux-og's patch asks the outer terminal `CSI 8 $ p` and lays panes out only
if the answer is 1, 2 or 4. Tern answers 0, "unknown"
(`lib/term/src/screen/reports.rs:198`), so by default tmux writes logical
order and Hebrew shows reversed. Either of these should fix it:

- tmux: `set -as terminal-features ',xterm-kitty:bidi'` (Tern reports
  `TERM=xterm-kitty`; so does kitty, which needs `force_ltr yes` anyway).
- Tern: answer mode 8 with 4, "permanently reset". That is true today, is a
  few lines in `mode_status`, and needs no tmux setting.

tmux then writes visual order and Tern draws cells left to right as given.
Cursor, mouse and copy mode are handled by tmux, as today. So is the choice
of panes: tmux-og already switches agent panes to `bidi-layout on`, because
agent TUIs never send `CSI 8 h` (`scripts/tmux-update-icons.sh`). What you
lose inside tmux, per Tern's `docs/src/guides/tmux.md`:

- Kitty and iTerm2 images from programs in tmux do not show, which includes
  tmux-og's image features.
- No prompt marks, command blocks or native prompt for shells in tmux.
- Tern draws its own version of the tmux status line. Set `"tmux_status": false`
  to keep tmux-og's status bar.
- **`tmux -CC` (tmux windows as Tern tabs) bypasses tmux's drawing**, so the
  bidi patch never runs there. Use plain `tmux`.
- A selection made by Tern itself, not by tmux, would copy visual order (U).

### What native grid bidi would take

| Piece | Work | Where |
|---|---|---|
| Rendering | Reorder each row into visual order, keeping a logical↔visual column map; mirror brackets | between `Screen::runs` and `lib/termview/src/paint.rs`; `unicode-bidi` is already a dependency |
| Arabic shaping | Shape right-to-left runs as such, or use presentation forms; today's pinning assumes left to right (U) | `paint.rs` |
| Cursor and IME | Draw at the visual column | `termview/src/cursor.rs` |
| Mouse and selection | Map the pointer's visual column back to logical, for selection, links and mouse reports; keep copy logical | `termview/src/pointer.rs`, `copy.rs`, `touchsel.rs` |
| Overlays | Search hits, link hover, underlines, predictive local echo, accessibility | `paint.rs`, `predict.rs`, `a11y.rs` |
| Input | Keys and Hebrew typing need no change; arrows stay logical | none |
| Policy | BDSM / SCP / `?2501` modes, their replies, and a default for agent TUIs that send nothing | `lib/term` |

Wrapped lines also need a decision: one paragraph per row (what tmux-og does)
or per wrapped line.

Estimate, with AI agents writing and you reviewing on screen: **1–2 weeks**
for Hebrew display, cursor, mouse and selection; **3–6 weeks** for all of the
table. Low confidence: nobody has built or run this code here.

### Size, contributions, speed of change

- About 2.46 million lines of Rust under `lib/` and `app/`, tests included;
  `lib/term`, `lib/termview` and `lib/text` are about 139,000 of them. 1,051
  crates in `Cargo.lock`, one from git.
- **Outside PRs are accepted.** 150 merged PRs, 124 of them from people
  GitHub does not mark as collaborators; 16 closed unmerged; 138 open.
  Contributor rules are light: `AGENTS.md`, `just ci`, a changelog line,
  screenshots for UI changes.
- No issue or PR mentioning bidi, Hebrew, Arabic or RTL turned up in a
  GitHub search, so the maintainers' view is unknown (U).
- 4,972 commits, mostly by one author. A long-lived fork would be rebasing
  onto a fast target.

### What phones home, and can a source build drop it

| Traffic | Official build | Source build |
|---|---|---|
| Crash reports to `build.stencil.so` | on by default | **off** with `--release`: needs `--cfg=stencil_shipping`, set only by the `ci` profile (what releases ship) and `wasm-player`; `TERN_CRASH_REPORTS=0` forces it off |
| Window updater (`build.stencil.so`) | hourly, on by default | a Nix store install is read-only, so the updater reports itself unsupported; also `auto_update: false` |
| omp and helper downloads | `update_tools` on by default | same setting; turn it off |
| Relay and STUN (`tern remote serve`) | on by default | same; `--relay none --no-stun --no-portmap` |
| Account and phone push | only when signed in or paired | the same: compiled in, idle until then |
| Send to cloud | hidden in releases | `--no-default-features --features devtools` hides it too |

Source: `app/tern/src/crash.rs`, `update.rs`, `settings.rs`, `Cargo.toml`.
The trial saw no connections from the daemon or CLI. A source build's window
traffic is unmeasured (U).

### Building it with Nix

Medium difficulty, **1–3 days** (the prebuilt binary with `autoPatchelfHook`
is under a day, and keeps the official defaults above):

- No flake upstream. A pinned nightly toolchain (`nightly-2026-12-13`), so
  `rust-overlay` or `fenix`.
- `cargoLock` needs a hash for the one git dependency (`omp-voice`).
- Vendored C and C++ builds (Luau, SQLite, zstd, mimalloc, libopus via
  cmake).
- Vulkan, Wayland, X11 and xkbcommon are loaded at run time, so the binary
  needs a wrapper. `tools/linux/Dockerfile` lists the environment.
- Test fixtures come from a CDN; the build itself appears not to need them
  (U).

## Alternatives

### kitty

The strongest "other base" for bidi. The implementation is yours:
[kitty#10907](https://github.com/kovidgoyal/kitty/pull/10907), merged by hand
on 2026-11-24. Buffer stays logical; cursor is visual; selection and copy are
logical (`docs/misc-protocol.rst`, `bidi_support`).

- Unreleased: 0.51.1 has no `CSI 8 h`. It answers the tmux patch's probe with
  "unknown", so there the patch needs the forced `terminal-features` line.
- With `force_ltr no` (the default) HarfBuzz still reverses right-to-left
  words, which undoes tmux's visual order. Keep `force_ltr yes` under tmux.
- A program has to opt in. The maintainer declined default-on
  (PR 11138), so agent TUIs get nothing without a wrapper.
- "Domains" give persistence and SSH, but need a kitty client and offer no
  send-text or get-text for a detached pane. Landed the day of this survey.

### tmux

Upstream does not reorder. Its maintainer
[wrote in 2022](https://github.com/tmux/tmux/issues/3262) that no further
bidi work was planned. The patch stays ours to carry.

### WezTerm

Bidi is resolved per style cluster, not per line
(`wezterm-surface/src/cellcluster.rs:157-184`), so a multicoloured
right-to-left line cannot be ordered correctly (U: not seen). Cursor and
selection use logical columns. Fixing that is multi-week work (U).

### Ghostty and libghostty

No bidi: the shaper forces left to right
(`src/font/shaper/harfbuzz.zig`). cmux ships a fork that adds right-to-left
shaping (`docs/ghostty-fork.md` in cmux, built on the closed PR below); cmux
is a macOS app. Upstream, outside RTL PRs were closed, with the core
team saying it will design RTL itself in the new year
([#11079](https://github.com/ghostty-org/ghostty/pull/11079)); no design
exists yet. `libghostty-vt` renders nothing, so anything built on it writes
its own bidi.

### Zellij and Herdr

`zellij terminal` reorders per pane
(`zellij-terminal/src/render/scene/bidi.rs`,
[#6115](https://github.com/zellij-org/zellij/pull/6115), after 0.46.1). The
server does not, so other terminals get nothing. Herdr's TUI has no bidi
([PR 5500](https://github.com/herdrdev/herdr/pull/5500) is open); its
separate desktop app has opt-in bidi. Under either client renderer, tmux-og's
patch would reorder a second time, so one layer must be off.

### Ruled out

| Project | Why |
|---|---|
| Supacode, muxy, Bento | GUI apps on libghostty; no grid bidi found by text search (U) |
| Warp, Wave, Emdash, Superset (Paradev) | GUI apps; RTL missing or open requests and PRs |
| xterm.js and ghostty-web workspaces | No bidi in either renderer (xterm.js DOM renderer untested, U) |
| VTE, Konsole, mlterm | Real bidi, but no workspace layer at all |
| foot, Alacritty | No bidi |
| agent-deck, agent-manager, claude-squad | Run on top of tmux; add-ons, not a base |
| zmx, shpool, dtach, rmux | Session persistence or a tmux clone; no bidi |
| Rex | Proprietary; see the trial note |

## Recommendation

**Stay on tmux-og and try Tern as its window.** Order of work:

| Step | What | Effort | Who decides or checks |
|---|---|---|---|
| 1 | Run the official Tern build (`TERN_CRASH_REPORTS=0`, `auto_update` and `update_tools` off), plain `tmux` inside it, with the `terminal-features` line and `tmux_status` off. Check Hebrew in an agent pane: text, cursor, mouse and copy. Also open a Claude Code chat block and check Hebrew there. | 0.5–1 day | you, on screen |
| 2 | If you keep it: package from source in Nix | 1–3 days | you: is losing images and prompt marks inside tmux acceptable? |
| 3 | Offer Tern the mode-8 reply patch | under half a day, plus review | you open it |
| 4 | Only if you then want Tern-native panes: open an upstream issue on grid bidi before writing code | 1–6 weeks, as above | the maintainers' answer |

**Runner-up: build on Tern itself** (contribute grid bidi, move the workspace
into Tern's panes, agent chats and daemon). Effort: the 1–6 weeks of grid work
plus roughly 1–3 months to rebuild the parts of tmux-og you want to keep (U:
a guess, not scoped). It is the only route to all of
what you like about Tern, and the project takes outside work. It lost
because:

- the grid work is weeks, against a setting for the route above;
- the workspace would have to be rebuilt on Tern: remote mirroring, status
  bar, pickers and enrichment;
- Tern is two weeks public and changes by the hour, so both a fork and an
  unmerged PR are expensive to keep.

kitty master is the other candidate, and is worth revisiting at its 1.0: it
has bidi already, but its persistence needs a kitty client and detached panes
cannot be scripted, which is how tmux-og drives agents.

What would change the answer: step 1 failing on screen (then stay with
tmux-og in kitty and drop Tern); Tern merging grid bidi; or your wanting
agents mainly in Tern's chat view and on phones, which argues for the
runner-up.
