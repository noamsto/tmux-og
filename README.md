<div align="center">

# tmux-og

*tmux, the original gangster — still the OG multiplexer, now batteries-included.*

**A batteries-included tmux distribution: live status for Claude Code, Codex, Cursor, Pi and OpenCode, remote sessions mirrored as native windows, issue/PR enrichment, persistence, and fast pickers.**

Provides a fully configured tmux binary via a Nix flake — no dotfile management required.

`nix run github:noamsto/tmux-og` drops you into a ready-to-use tmux environment.

[![Nix Flake](https://img.shields.io/badge/nix-flake-blue?logo=nixos)](https://nixos.org)
[![tmux next-3.9](https://img.shields.io/badge/tmux-next--3.9-green)](https://github.com/tmux/tmux)
[![Catppuccin Mocha](https://img.shields.io/badge/theme-catppuccin%20mocha-mauve?logo=data:image/svg+xml;base64,PHN2ZyB3aWR0aD0iMjQiIGhlaWdodD0iMjQiIHZpZXdCb3g9IjAgMCAyNCAyNCIgZmlsbD0ibm9uZSIgeG1sbnM9Imh0dHA6Ly93d3cudzMub3JnLzIwMDAvc3ZnIj48Y2lyY2xlIGN4PSIxMiIgY3k9IjEyIiByPSIxMiIgZmlsbD0iI2NiYTZmNyIvPjwvc3ZnPg==)](https://github.com/catppuccin/tmux)

</div>

---

![tmux-og: agent status in the status bar, window switching and the session picker](docs/media/hero.gif)

**Contents** — [Quick start](#quick-start) · [Install](#installation) · [Binary cache](#binary-cache) · [Features](#features) · [Screenshots](#screenshots) · [The window grid](#the-window-grid) · [Keybindings](#keybindings) · [Worktrees](#git-worktree-integration) · [Remote bridge](#remote-tmux-bridge) · [Agent status](#ai-agent-status-integration) · [Claude Code plugin](#claude-code-plugin)

## Quick Start

```bash
# Run directly (no install)
nix run github:noamsto/tmux-og

# If a tmux server is already running with your old config, kill it first:
tmux kill-server && nix run github:noamsto/tmux-og
```

> **First run:** Nix needs to fetch and evaluate nixpkgs on first use, which can
> download a few hundred MB. The tmux-og closure itself is roughly 770 MiB on
> x86_64-linux — most of it the optional tools on its `PATH` (yazi, and
> ffmpeg/imagemagick for the image carousel). Subsequent runs use the local
> cache and start instantly.

## Installation

```bash
# Install to your Nix profile
nix profile install github:noamsto/tmux-og
```

This installs a `tmux` wrapper that automatically loads the configuration. Your existing
`~/.tmux.conf` is ignored — the config is baked into the wrapper.

### The `og` CLI

Nix generates `tmux.conf` for you, but the same generator is also exposed as a
plain `og` command for a non-Nix install: `og init` writes a commented
`config.toml` with detected defaults, `og generate` renders it (plus a store
prefix or install dir) into `tmux.conf`, and `og doctor` reports what's
missing on `PATH` — locally and on each configured remote. A Homebrew tap and
shell installer that call these on your behalf are landing in a follow-up PR;
for now they're reachable through the Nix-built `og` wrapper.

The Nix-built `og` also ships fish completions (`og <TAB>` lists the nouns,
`og notify <TAB>` its subverbs, `og remote open --<TAB>` its flags, each with
its summary), emitted by the `og` binary from the same verb table it
dispatches on, so they cannot drift. fish keeps the summaries because its
script is static; for bash and zsh, source `og completion bash -c` or
`og completion zsh -c` for dynamic, name-only completion. Past the verb, fish
falls back to files. Home Manager links the fish file into your profile; on
NixOS, per-user profile completions load only with `programs.fish.enable = true`.

## Binary cache

Prebuilt artifacts are pushed to a [Cachix](https://cachix.org) cache, so you can pull the
closure instead of building it locally. The flake declares the substituter via `nixConfig`,
so `nix run`/`nix profile install github:noamsto/tmux-og` uses it automatically once you
accept the prompt (or run as a trusted user).

To add it globally instead, put this in your Nix config:

```nix
nix.settings = {
  substituters = ["https://lazytmux.cachix.org"];
  trusted-public-keys = ["lazytmux.cachix.org-1:8P28D3LZAKqPlkEGKzRRU9gon3rgBv4u8/4VWRn6TCg="];
};
```

Or, with the Cachix CLI:

```bash
cachix use lazytmux
```

## Features

| Feature | Description |
|---------|-------------|
| **Catppuccin theme** | Consistent Mocha/Latte colors across status bar and pane borders, following your light/dark theme |
| **Window grid** | Windows live in a multi-column, multi-row grid on status lines 1–4, with per-window issue/agent/PR labels that reflow as the terminal narrows |
| **Nerd font window icons** | Per-process icons (fish, nvim, nix, Claude Code, Pi, OpenCode, etc.) |
| **AI agent status** | Real-time spinner/icon in status bar for Claude Code, Codex, Cursor, Pi, and OpenCode |
| **Remote tmux bridge** | Open a session on another host as native local windows over SSH, with agent status, labels, zoom, floats, image paste and auto-reconnect carried across |
| **Bubbletea pickers** | Go session/window pickers with AI status per entry, zoxide suggestions, remote-bridge hosts, issue/PR badges, and a live window wall (`prefix + W`) |
| **Which-key popup** | `prefix + ?` lists every binding, grouped by key table and filterable as you type |
| **Notifications** | Agent `waiting`/`denied`/`error` transitions and PR changes toast on the status line when they happen in the current, attached window; everything lands in a history popup (`prefix + n`) |
| **Issue / PR enrichment** | Per-worktree Linear/GitHub issue identity and PR check-state in the status line (`prefix + i`) |
| **Git branch display** | Current branch shown in the top status line |
| **Smart pane navigation** | Seamless `Ctrl-h/j/k/l` between vim splits and tmux panes (zoom-aware) |
| **tmux-fingers** | Smart copy with hints for URLs, hashes, file paths, JIRA tickets |
| **tmux-remux persistence** | Periodic snapshots, undo for closed windows, optional smart auto-restore |
| **Welcome splash** | Animated braille-cat welcome buffer with a keybind cheatsheet, once per server |
| **Image carousel** | View a Claude session's images/diagrams in a split (`prefix + I`) |
| **Mouse + vi mode** | Mouse support, vi copy mode, pane dimming for inactive panes |

## Screenshots

Rendered from `docs/media/tapes/` with [vhs](https://github.com/charmbracelet/vhs);
`nix run .#demo` from the repo root regenerates them.

**The window grid** — every window in a multi-column, multi-row list; labels
truncate as the client narrows and return when it widens.

![The window grid reflowing as the terminal narrows and widens](docs/media/grid.gif)

**AI agent status** — processing, waiting on a permission, and done, per window.

![Agent status across windows: processing, waiting and done](docs/media/agents.gif)

**Pickers** — session picker (`prefix + s`), then window picker (`prefix + w`).

![Session picker, then window picker](docs/media/pickers.gif)

**Window wall** — live previews of every window (`prefix + W`).

![Window wall](docs/media/wall.gif)

## The window grid

The window list is a grid on status lines 1–4, not a single scrolling row. Every
cell carries the window's identity — issue id, agent badge, PR badge, branch or
title — with the active window highlighted and continuation rows prefixed
`├─`/`╰─`. Each column is sized to the windows actually stacked in it, so one
long branch name can't squeeze the others out; as the client narrows the labels
give way (the agent badge first, the issue id only as a last resort) and come
back when there is room.

<kbd>M-H</kbd>/<kbd>M-L</kbd> step through windows in order, and
<kbd>M-J</kbd>/<kbd>M-K</kbd> move down/up a row — in a three-column layout,
1 → 4 → 7 walks the first column. With the sidebar window list drawn they step
to the next/previous window instead.

## Dwindle auto-tiling

When a tiled pane closes, the remaining panes of the split group it left even
out; other groups keep their sizes. It is on by default;
`programs.tmux-og.dwindle.enable = false;` turns it off (off-Nix:
`[dwindle] enable = false` in `config.toml`), and <kbd>prefix</kbd> <kbd>A</kbd>
toggles it per window (in a mirror window it flips the remote window's flag
and reports the result in the status line). It is skipped for dispatcher grid windows, float closes,
zoomed windows and mirror windows (the remote balances), and tmux-remux
restores keep their saved sizes.

## Window list side bar

On a tmux with `side-status` (the pinned next-3.9 has it) the window list is a
sidebar. A plain window takes one row (`title`); a codename, repo, host,
issue id, age or PR chip makes two. A window with an identity item (codename,
repo, host, issue id or PR chip) **and** a status item (state icon, age or
zoom marker) takes three — line 1 identity, line 2 icons/age/zoom, line 3 the
title at the card's content edge. Each window is a card stacked directly
against the next, with no blank row between cards: rounded and dim (mauve for
the current one), or drawn in the window's crew colour when it has one, and
the current card is heavy (`┏━┓`) with a `▌` mark. The window index rides the
card's top border, right-aligned, only while the prefix key is held. Clicking
a card selects the window. The top bar keeps the
session/host/repo/branch/model line. <kbd>prefix</kbd> <kbd>Z</kbd> hides and
shows the sidebar.

```nix
programs.tmux-og.windowList = {
  placement = "side"; # or "top": keep the window list in the top bar
  side = "left";      # or "right"
  width = 40;         # columns, 10-200
};
```

Off-Nix, the same keys live under `[window_list]` in `config.toml`
(`placement`, `side`, `width`). A tmux without `side-status` ignores the
setting and keeps the multi-row top bar.

Mirror (remote bridge) rows carry a host tag: a mirror row's identity line is
about 26 cells for a short host name like `tp-g6`, inside the card's 34-cell
inner width at the default 40, so no wider sidebar is needed; a long host name
is clipped rather than overflowing the card.

## Requirements

- **Nerd Font terminal** — any terminal with a Nerd Font renders window icons correctly (Kitty, Alacritty, WezTerm, etc.)
- Nothing else — the Nix package bundles tmux (upstream, pinned at next-3.9); your own `~/.tmux.conf` and system tmux are not used

---

## Keybindings

The prefix defaults to <kbd>`</kbd> (backtick); set it via `programs.tmux-og.prefix`.
Press <kbd>prefix</kbd> then <kbd>C-Space</kbd> for the in-terminal cheatsheet.

### Prefix bindings

| Key | Action |
|-----|--------|
| <kbd>r</kbd> | Reload config |
| <kbd>\|</kbd> / <kbd>_</kbd> | Split pane horizontal / vertical |
| <kbd>Enter</kbd> | Split by shape — wide pane side by side, tall pane stacked |
| <kbd>c</kbd> | New window |
| <kbd>N</kbd> | New session (prompts for name) |
| <kbd>x</kbd> | Kill pane — instant on an idle shell, confirm otherwise |
| <kbd>&</kbd> | Kill window (confirm) |
| <kbd>M-Up/Down/Left/Right</kbd> | Resize pane (repeatable); <kbd>M-Left</kbd>/<kbd>M-Right</kbd> from the pane touching the sidebar window list resize the sidebar by 5 columns, in a mirror session too; dragging the sidebar edge with the mouse sets the same global width |
| <kbd>s</kbd> | Session picker |
| <kbd>w</kbd> | Window picker |
| <kbd>W</kbd> | Window wall — tiled live-preview grid of the same window list |
| <kbd>a</kbd> | Claude-window picker (only windows with a running agent) |
| <kbd>?</kbd> | Which-key popup — every binding, grouped and filterable |
| <kbd>O</kbd> | Link picker — URLs and paths in the pane, hard-wrapped ones rejoined |
| <kbd>n</kbd> | Notification history |
| <kbd>i</kbd> | Issue / PR enrich card (Linear/GitHub + PR state) |
| <kbd>p</kbd> | PR dashboard (prdash) |
| <kbd>b</kbd> | btop popup |
| <kbd>y</kbd> | yazi file manager (floating pane) |
| <kbd>S</kbd> | Scratchpad session |
| <kbd>Y</kbd> | Yank pane's cwd to clipboard |
| <kbd>I</kbd> | Toggle the image/diagram carousel |
| <kbd>z</kbd> | Toggle pane zoom |
| <kbd>Z</kbd> | Fold the status bar to one line, or unfold it (animated) |
| <kbd>C-Space</kbd> | Welcome splash + cheatsheet |
| <kbd>u</kbd> / <kbd>U</kbd> | Undo close / close-event picker |
| <kbd>R</kbd> | Snapshot picker |
| <kbd>C-s</kbd> | Save snapshot now |
| <kbd>F</kbd> / <kbd>J</kbd> | tmux-fingers copy / jump mode |
| <kbd>A</kbd> | Toggle dwindle auto-balance for this window (in a mirror: the remote window) |
| <kbd>D</kbd> | Toggle debug logging |

<kbd>u</kbd>/<kbd>U</kbd>/<kbd>R</kbd>/<kbd>C-s</kbd> require `persist.enable` (on by default);
<kbd>i</kbd> requires `enrich.enable`; <kbd>I</kbd> requires the image carousel.

### No-prefix bindings

| Key | Action |
|-----|--------|
| <kbd>Ctrl-h/j/k/l</kbd> | Navigate panes, falling through to vim splits (zoom-aware) |
| <kbd>M-H</kbd> / <kbd>M-L</kbd> | Previous / next window |
| <kbd>M-J</kbd> / <kbd>M-K</kbd> | Move down / up a row in the reflowed window grid (next / previous window while the sidebar list is drawn) |
| <kbd>M-l</kbd> | Clear screen |
| <kbd>S-Enter</kbd> | Newline in Claude Code / Amp / OpenCode |

### Copy mode (vi)

| Key | Action |
|-----|--------|
| <kbd>v</kbd> | Begin selection |
| <kbd>C-v</kbd> | Toggle rectangle selection |
| <kbd>y</kbd> | Copy selection to clipboard |

---

## Git Worktree Integration

tmux-og integrates with [worktrunk](https://worktrunk.dev/) (`wt`) so
each git worktree maps to its own tmux window, and each repository to a session. Enable
it and the `post-switch` navigation hook via the home-manager module:

```nix
programs.tmux-og.worktrunk.enable = true;
```

```bash
wt switch <branch>      # switch to a worktree (creates it if the branch exists)
wt switch -c <branch>   # create branch + worktree, then switch
wt switch               # interactive picker
wt list                 # list worktrees
wt remove               # remove the current worktree
wt merge                # merge the current branch into its target
```

**Model:** one tmux session per repository, one window per worktree/branch. See the
[worktrunk docs](https://worktrunk.dev/) for the full command set.

---

## Startup session

`programs.tmux-og.startupSession.enable` starts a tmux session at login
(`name`, `directory`). Add `openPicker = true` and every terminal that attaches
to that session opens the session picker (the `prefix + s` one) right away:
pick a session to switch to it, or dismiss the picker to stay in a plain shell
in the startup session. Attaching to any other session never opens it. The
startup session is kept as the landing spot, so give it a neutral
`name`/`directory`, e.g. `name = "home"; directory = "~";`. Off by default,
and then the generated config is unchanged.

```nix
programs.tmux-og.startupSession = {
  enable = true;
  name = "home";
  directory = "~";
  openPicker = true;
};
```

---

## Remote tmux bridge

Open a remote host's tmux session as **native local windows** (one per remote
window) over outbound SSH — no reverse socket, no nested status bar.

```nix
programs.tmux-og.remote.hosts = [ "tp-g6" "lab" ];
```

`prefix + s` then shows a **Remote** section: one row per host, with its
not-yet-open sessions listed under it as a tree. Enter runs `og-remote-open`
(or call it directly: `og-remote-open <host> [<sess>]`) — on a host row it
opens that host's most-recent session. A bridged session moves up into the
session list, tagged with its host in the **Host** column. Live window
add/close/rename sync through the control-mode daemon; structural keybinds and
tmux's own menus (right-click, `prefix <` / `prefix >`) inside a mirror window
act on the remote.

`prefix + d` inside a mirror detaches the **bridge** rather than the client:
the daemon exits, the mirror session goes, and the remote — which only ever
had a control-mode client attached — keeps running untouched, so `prefix + s`
reopens it. The plain `detach-client` is one keystroke further out: the client
lands on another local session, where `d` means what it always did.

In the window picker (`prefix + w`), Enter on a remote window row places that
one window into your current session as a mirrored window (tinted per host, so
remote and local windows sit side by side); `ctrl+e` opens the whole remote
session as its own mirror session instead.

A host that answers SSH but has **no tmux server** shows as
`<host>  (no server — Enter starts one)`. Enter starts the remote's own
`tmux-startup.service`, then re-probes and bridges whatever session that
produced — so the session name and directory come from the remote's
`programs.tmux-og.startupSession`, never guessed locally. Two host
requirements for this to work:

- `programs.tmux-og.startupSession.enable` on the remote, with
  `startupSession.headless = true` if the host has no graphical session (the
  unit is otherwise gated on `graphical-session.target`, so a host sitting at
  the login greeter never starts one).
- Lingering for the user, so the cold-started server survives the SSH session
  that started it. Without it the systemd user manager — and the tmux server
  with it — is torn down when that session ends, so the server dies the moment
  the bridge disconnects. `startupSession.linger` is **on by default** and
  handles this; set it false only to manage lingering yourself (e.g. NixOS
  `users.users.<name>.linger = true`).

A host that needs an answer ssh can only get from a terminal — an unknown host
key, a password, a 2FA code — shows as
`<host>  (auth needed — Enter to connect)`. Enter hands the picker's popup to
ssh, which prompts for itself; tmux-og never sees the secret. That one
handshake opens a shared connection (`ControlMaster`), and the picker's probe
and the launcher reuse it without asking again — for `remote.authPersistSeconds`
of idle time (default 4h). If your ssh config has no `ControlPath` set (the
OpenSSH default), sharing is off entirely and the message says so; you'll be
asked again on the next connection regardless of this setting.

The remote-bridge daemon does **not** ride that connection — it opens its own
`ssh` with its own `-o ControlPath`, so it authenticates independently. If the
`ssh-copy-id` offer below is declined, the daemon has no terminal to answer a
password prompt with, and bridging a session to that host will fail (visibly,
in the popup, at decline time) until a key is installed.

If a key is not installed, the same prompt offers to run `ssh-copy-id`, which
rides the connection just opened and so needs no second password. Accepting it
means the host never asks again — including the daemon.

A host whose key has *changed* since it was accepted shows as
`<host>  (host key changed — verify manually)` and Enter does nothing. That is
what a reinstalled host looks like, and also what an interception looks like;
resolving it means comparing the fingerprint out of band and editing
`known_hosts` yourself.

A host running Tailscale SSH under an ACL rule that requires a periodic
interactive re-check (`"action": "check"`) shows as
`<host>  (tailscale check — run: ssh <host>)` and Enter does nothing — this
is not ssh's own auth prompt, so the `ssh-copy-id`/`ControlMaster` remedy
above cannot clear it, and it re-arms on the ACL's `checkPeriod` regardless
of keys or multiplexing. Run `ssh <host>` yourself in a terminal; tailscaled
prints a login URL there and the session completes once you finish the check
in a browser.

macOS hosts work as bridge targets too: the launcher finds the server at
tmux's default `/tmp/tmux-<uid>` socket dir, and cold-starts via
`launchctl kickstart` of the `org.nix-community.home.tmux-startup` agent
(the launchd mirror of `tmux-startup.service`). Neither `headless` nor
`linger` applies there — the agent starts at login and launchd keeps it
alive across SSH sessions.

Agent status crosses the bridge too: a Claude running on the remote shows its
state icon, task and issue ids on the mirror window, in the session tint and in
both pickers, exactly as a local one does. It needs tmux-og on the remote as
well — that side stamps the state on the pane, since a control-mode client
renders no status line for the usual pollers to run in.

### `^o` — the remote's own picker

The Remote section is built locally, so it can only offer what a bounded SSH
probe saw: sessions not already bridged, and nothing at all from a host that
answered slowly. `^o` on a Remote row is the escape hatch. It opens a local
**floating pane** running that host's *own* session picker over SSH — the
remote's live sessions **and** its top zoxide directories — and hands the pick
back to `og-remote-open`, so the result is an ordinary mirror. Enter picks,
`esc`/`q` cancels and opens nothing. The hint appears only while the cursor is
on a Remote row.

Picking a directory rather than a session creates the session on the remote
first, in that directory, and then bridges it — which needs the same
**lingering** precondition as a cold start above, or the new session dies with
the SSH connection that made it.

The remote host needs `og-remote-picker` on its per-user profile PATH —
i.e. a remote rebuilt from this revision, the same requirement as
`tmux-claude-images`/`resvg` for bridge graphics. `remote.exposePickOnPath` is
on by default and puts it there; a host that answers SSH without it reports
`remote tmux-og too old — rebuild <host>` rather than hanging.

Two honest limitations of this view, both consequences of it being the *remote's*
picker rather than the local one:

- The local Remote section's `(restore — saved …)` rows come from a
  `tmux-remux` snapshot read locally; the remote's own picker builds none for
  itself. So for a host with no running server, `^o` trades those restore rows
  for the remote's zoxide directories. Both views stay reachable — pick whichever
  the situation wants.
- A remote session named `scratch-*` is still hidden by default, because the
  remote picker inherits the same scratch split as the local one. `^s` reveals
  it.

**Known limitations** (documented, not solved here):

- Remote copy-mode / scrollback is not pre-seeded locally yet (M2.4).
- Root-table `M-H`/`M-J`/`M-K`/`M-L` window nav has no remote counterpart;
  `prefix ;` does not fire `after-select-pane`.
- OSC 52 clipboard / focus-event passthrough unprobed; kitty graphics won't
  render (remote tmux consumes the DCS).
- Exclusive-attach sizing is the supported case; no auto-reconnect after link
  drop (e.g. laptop sleep).

The older arch-C reverse-socket promotion (`remote.enable` /
`remote.trustedHosts` / `nixosModules.default`) was retired; rebuilds that
still set those options fail loudly via `mkRemovedOptionModule`.

---

## AI Agent Status Integration

The status bar and pickers show the AI agent state for each pane, window, and session
in real time. Claude Code, Codex, Cursor, and OpenCode are supported via `claude-status-update`
(bundled in the wrapper's PATH), which writes state files the status bar reads every second. Pi
is detected by the screen scraper (`agent-detect`), which watches a Pi pane's TUI and derives
`processing` / `idle` from its border spinner and footer.

### Status Indicators

<!-- TODO: Replace this table with a screenshot showing the actual status icons -->

| Indicator | Meaning |
|-----------|---------|
| Spinner animation | **Processing** — agent is actively working |
| Clock icon (orange) | **Waiting** — permission prompt needs your input |
| Clock icon (yellow) | **Denied** — auto mode denied a command |
| Compress icon | **Compacting** — context compaction in progress |
| Checkmark | **Done** — agent finished the last task |
| X icon (red) | **Error** — tool or stop failure |
| Sleep icon | **Idle** — waiting for your next prompt |

When multiple panes have agents running, the window and session indicators show the
highest-priority state (waiting > denied > compacting > processing > done > idle).

### Claude Code Hooks

The easiest path is the [Claude Code plugin](#claude-code-plugin) — install it and these
hooks register automatically, with no `settings.json` editing.

To wire them up manually (e.g. you use the tmux integration without the plugin), mirror
the canonical definitions in
[`claude-plugin/hooks/hooks.json`](claude-plugin/hooks/hooks.json) into
`~/.claude/settings.json`, replacing each
`"${CLAUDE_PLUGIN_ROOT}"/scripts/status.sh <state>` with `claude-status-update <state>`
(the bare name is on PATH via the tmux wrapper). The full event → state mapping:

| Hook event (matcher)                        | Status                 |
| ------------------------------------------- | ---------------------- |
| `SessionStart` (`startup`/`resume`/`clear`) | cleanup + idle         |
| `SessionStart` (`compact`)                  | cleanup + processing   |
| `UserPromptSubmit`                          | processing (`--force`) |
| `PreToolUse` / `PostToolUse`                | processing             |
| `PostToolUseFailure`                        | processing             |
| `Notification` (`permission_prompt`)        | waiting                |
| `Notification` (`idle_prompt`)              | idle                   |
| `Stop`                                      | done                   |
| `StopFailure`                               | error                  |
| `PreCompact`                                | compacting             |
| `PostCompact`                               | processing             |
| `PermissionDenied`                          | denied                 |
| `Elicitation`                               | waiting                |
| `ElicitationResult`                         | processing             |
| `SessionEnd`                                | clear                  |

### Codex and Cursor Hooks (hookyard)

Codex and Cursor hooks install through [hookyard](https://github.com/noamsto/hookyard);
tmux-og no longer writes `~/.codex/config.toml` or `~/.cursor/hooks.json` itself.
The manifest is [`hookyard-agents.json`](hookyard-agents.json). It holds four handlers:
Codex status, Cursor status, Codex relaunch stamp and Cursor relaunch stamp. The status
handlers write processing, waiting (Codex only), done, compacting and idle state for the
current `$TMUX_PANE` through `claude-status-update`. The screen scraper stays the fallback,
and Cursor's `waiting` still comes from it. A Cursor `postToolUseFailure` maps to
`processing`, not `error`: it fires on any tool that exits non-zero, and `error` is
protected until the next prompt.

**Nix / Home Manager.** Import hookyard's module next to tmux-og's and turn the features on:

```nix
imports = [inputs.hookyard.homeModules.default inputs.tmux-og.homeManagerModules.default];
programs.hookyard.enable = true;
programs.tmux-og = {
  codexStatus.enable = true;   # Codex status hooks
  cursorStatus.enable = true;  # Cursor status hooks
  persist.resumeCodex = true;  # Codex relaunch stamp
  persist.resumeCursor = true; # Cursor relaunch stamp
};
```

tmux-og contributes its manifest, with store-path execs, to `programs.hookyard.manifests`;
hookyard's own activation step is the only `hookyard install`. Without hookyard's module (or
with `programs.hookyard.enable = false`) these four options warn and install nothing.

**Without Nix.** Install the [release binary](https://github.com/noamsto/hookyard/releases)
(v1.0.0 or later), then copy `hookyard-agents.json`, replace the placeholder execs with
absolute paths to this repo's scripts (`/TMUX_OG_AGENT_STATUS_HOOK` →
`scripts/agent-status-hook.sh`, `/TMUX_OG_CODEX_RELAUNCH_STAMP` →
`scripts/codex-relaunch-stamp.sh`, `/TMUX_OG_CURSOR_RELAUNCH_STAMP` →
`scripts/cursor-relaunch-stamp.sh`; `claude-status-update`, `jq` and `tmux` must be on the
agent's `PATH`), drop the handlers you don't want, and run
`hookyard install --manifest <path>`.

**Legacy cleanup.** Earlier tmux-og versions appended hook blocks to `~/.codex/config.toml`
and entries to `~/.cursor/hooks.json`; left in place they fire beside hookyard's. Home Manager
runs `agent-legacy-hooks-remove` on every switch when hookyard is active; others run
`agent-legacy-hooks-remove` once by hand (`scripts/agent-legacy-hooks-remove.sh`, with
`--codex-config` / `--cursor-hooks` to point at other files; naming either flag processes only
the file(s) you name, no flag processes both defaults). It removes only tmux-og's own
entries (the exact marker-tagged Codex blocks, Cursor commands whose executable is `…/bin/cursor-status-hook`
or `…/bin/cursor-relaunch-stamp`) and refuses, naming the file, anything it cannot prove
is tmux-og's. tmux-remux's own hookyard manifest also stamps Codex relaunch; the duplicate
writes the same value.

**Trust.** Codex runs hooks only after a one-time approval: start `codex`, open `/hooks`,
choose **Trust all**. Cursor asks for workspace trust the first time it loads a workspace's
hooks. Native hooks cannot provide error, denied or interrupted state.

### OpenCode Plugin

OpenCode uses a [plugin system](https://opencode.ai/docs/plugins/) instead of JSON hooks.
tmux-og ships a plugin at `plugins/opencode-status.ts` that maps OpenCode events to
`claude-status-update` calls.

**With home-manager** (automatic): the plugin is installed to `~/.config/opencode/plugin/`
by default. Disable with `programs.tmux-og.opencode.enable = false`.

**Manual install**: symlink or copy the plugin file:

```bash
mkdir -p ~/.config/opencode/plugin
cp plugins/opencode-status.ts ~/.config/opencode/plugin/
```

The plugin maps OpenCode events as follows:

| OpenCode Event | Status |
|----------------|--------|
| `session.created` | cleanup + idle |
| `session.idle` | done |
| `session.error` | error |
| `session.deleted` | clear |
| `session.compacted` | processing |
| `tool.execute.before/after` | processing |
| `permission.asked` | waiting |
| `permission.replied` | processing |
| `message.updated` | processing |

### State Files

State files are written to `${CLAUDE_STATUS_DIR:-/tmp/claude-status-$(id -u)}/` and cleaned up automatically.
Stale states (e.g. a `processing` state older than 15 seconds) are resolved automatically
if a hook fails to fire.

## Claude Code plugin

The CC-side integration (status-bar hooks + issue-tracking skill) ships as a
Claude Code plugin in this repo. For an agent-oriented setup walkthrough
(install, verify, troubleshoot), see
[`claude-plugin/README.md`](claude-plugin/README.md).

Nix (recommended — pins plugin and tmux scripts to the same revision):

```nix
# in your claude wrapper
claude --plugin-dir "${inputs.tmux-og}/claude-plugin"
```

Marketplace:

```bash
claude plugin marketplace add noamsto/tmux-og
claude plugin install tmux-og@tmux-og
```

With the plugin installed, the tmux status bar tracks Claude state with zero
manual hook wiring, and Claude can stamp the issues it works on
(`claude-status-update issue add ENG-123`) so orchestrator sessions on `main`
show what they're actually doing.
