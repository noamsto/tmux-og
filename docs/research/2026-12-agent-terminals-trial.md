# Trial: Tern and Rex as agent-control terminals

Hands-on trial for [#1562](https://github.com/noamsto/tmux-og/issues/1562),
run on 2026-12-21 on one NixOS host (x86-64, glibc 2.44, nix-ld enabled,
Tailscale up). The question: is either tool worth adopting as a backend or
companion for driving AI coding agents in persistent and remote sessions,
next to tmux + tmux-og?

| Tool | Version tried | Source | Linux build |
|---|---|---|---|
| [Tern](https://github.com/stencil-hq/tern) (Stencil Labs) | 1.0.1 (`5803524`) | MIT, Rust | GUI + daemon + CLI, one 386 MB binary |
| Rex (Superlogical) | 1.0.1 (`fd6318a`) | proprietary ("unfree" in its own flake), Go | **server + CLI only**; the Linux desktop client is listed as "Coming soon" |

**Bottom line:** Tern is the more interesting of the two for agent control.
`tern wait --until idle|prompt|exit` and a JSON event stream go beyond what
tmux offers natively. It serves remote sessions over the Tailscale address
with the relay disabled (tested on one host), and its daemon made no
outbound connections. Against that, its window auto-updates by default,
every Tern process uploads crash reports on a panic by default, and neither
tool does bidi. Rex has a clean, documented CLI and no telemetry,
but it can't be used as a terminal on Linux yet. Recommendations are at the
[end](#recommendation).

## Legend and method

- **verified**: I ran it here; the command and trimmed output follow.
- **unverified**: from docs, source or strings, not observed running.
  Each says why it couldn't be run.

Isolation. Nothing was piped to a shell, nothing needed sudo, and nothing
was installed system-wide:

- **Tern.** I read `install.sh` in full, then repeated its steps by hand.
  Build API → signed manifest → `openssl dgst -sha256 -verify` with the
  release key the installer pins (`Verified OK`) → archive download →
  sha256 matches the manifest → `tar -x`. I skipped the installer's
  `~/.local/bin/tern` link and its `tern register` step, which writes
  desktop entries.
- **Rex.** The tarball on the download page answers `303 → /login`. The
  official Nix flake at `pkgs.superlogical.com/rex/nix/stable.tar.gz`,
  readable without a login, pins the same tarball by URL and sha256 in
  `sources.json`. I fetched it with curl and checked the sha256 (match).
  The flake's own derivation does the patchelf work described in Q5.
- **Every run** set `HOME`, `XDG_{CONFIG,DATA,CACHE,STATE}_HOME`,
  `TERN_CONFIG_DIR` and Rex's `--state-dir` to folders under
  `artifacts-trial/` in the worktree. That folder is gitignored and was
  removed at the end. Unix sockets don't fit a path that long, so sockets
  and the runtime dir went in `~/.cache/{tern,rex}-trial/`.
- **Network** was captured with
  `strace -f -tt -e trace=connect,sendto,sendmsg,bind,listen` around each
  daemon, server, client and CLI, plus `ss -tunlp`. `strace` and
  `patchelf` came from `nix build nixpkgs#…`.
- **Stand-in agent.** Instead of a paid agent, a bash loop played the part:
  it prints `agent> `, reads a task, prints `working on: …`, goes silent
  for 3 s, prints `done: …`, and exits 7 on `quit`.

This shell had no Wayland session, and `/dev/dri/renderD128` refused to
open (`vulkaninfo` itself failed with `VK_ERROR_OUT_OF_HOST_MEMORY`). So no
GUI window could be opened for either tool, and every window-only claim
below is marked unverified.

## Tern

### Q1 Scriptability: verified

Everything below ran against a headless `tern daemon`, with no window:

```text
$ tern new session agent --json -- fake-agent.sh
{ "session": 4294967297, "tab": 4294967298, "block": 4294967299 }
$ tern capture B
fake-agent ready
agent>
$ tern send B text "write tests"; tern send B keys Enter      # rc=0
$ tern wait B --until idle=1500 --timeout 20 --json
{ "block": 4294967299, "status": null }                        # rc=0
$ tern run B refactor                  # "types COMMAND and Enter"
$ tern send B text quit; tern send B keys Enter
$ tern wait B --until exit --timeout 10                        # rc=7
```

- **Idle.** `--until idle=MS` means "no output for MS". It returned
  during the agent's silent 3 s `sleep`, so it is a quiet-pane detector,
  not a done detector. It works best for agents that draw a spinner while
  they work. `idle=4000` returned after 7011 ms, once the reply had been
  printed.
- **Prompt.** `--until prompt` needs OSC 133 shell integration. In a bash
  pane it returned when `sleep 3; echo finished` ended (rc 0, 3093 ms).
  For the stand-in agent, which emits no OSC 133, it timed out with rc 124.
  Tern installs integration scripts for
  bash/zsh/fish/nu/xonsh/powershell/ssh into its cache dir.
- **Events.** `tern events` streams JSON lines. The kinds observed were
  `pane_spawned`, `pane_exited {status}`, `cwd_changed`, `title_changed`,
  `layout_changed` and `client_connected/left`:

  ```text
  {"event":"pane_exited","pane":4294967299,"status":7}
  ```

  The docs also list `command_started/finished` (OSC 133). Those reach
  Luau plugins; I didn't see them on the CLI stream. Agent "waiting for
  you" alerts exist (`alert waiting`, phone notifications), but I found no
  CLI event for them (unverified).
- **Bulk listing.** `tern ls --json` and `tern inspect` give sessions,
  tabs, blocks, program, args, cwd, size and exit status.
- **Remote.** The scripting commands act on the local daemon only.
  `tern ls|send|capture` has no host flag; on a remote host you would run
  `tern` there over ssh.

### Q2 Persistence and remote

| Claim | Status |
|---|---|
| Programs outlive CLI clients: sessions persisted across dozens of `tern` invocations, with a counter still ticking. | verified |
| Programs survive closing the window. | unverified: no window could open. `tern serve` (a headless window) didn't register with the daemon as a client, so killing it proved nothing. |
| `tern daemon stop` → `Stops 2 programs.`, and the counter process was gone. After a restart, `tern ls` showed the same sessions and block ids, and `tern capture --scrollback` returned the old `tick 1 … tick 25` lines. Each program came back as a **fresh shell** in its cwd; the program itself was not restored. | verified |
| `kill -9` of the daemon → its pane programs died with it (`c2 program died with daemon`). The CLI does not restart a daemon on its own (`tern ls: no Tern is running`). | verified |
| "On macOS and Linux the daemon upgrades in place without ending a shell." | unverified |

**Remote over Tailscale, relay disabled: verified on one host.** Client
and server both ran on halo, through its own tailnet IP, so the UDP never
crossed the tailnet; cross-device behaviour is untested. The server listened on
the Tailscale IP with no relay, no STUN and no port mapping, and an
`access.toml` admitting one Tailscale login:

```text
$ tailscale ip -4
100.x.y.z
$ tern remote serve --user --listen 100.x.y.z:8376 --state-dir … \
    --access …/access.toml --relay none --no-stun --no-portmap
tern remote serve: listening on 100.x.y.z:8376, host key SHA256:…
  (no relay)
tern remote serve: clients need UDP 8376 reachable here (e.g. over a
  tailnet); SSH and TCP tunnels don't carry it
```

From a second config dir, standing in for a second device:

```text
$ tern remote trust 100.x.y.z:8376 SHA256:…            # rc=0
$ tern remote windows 100.x.y.z
1  4 panes  no window open  <worktree>
# server log: "<login> via tailscale from halo (100.x.y.z) as
#   noams@halo logged in"
```

- **Relay off.** The relay can be turned off outright with
  `--relay none` (a flag); the server's JSON reports `"relay":null`.
- **Without `access.toml`.** The first attempt was refused: `no SSH key
  offered`. The default policy accepts only keys from `authorized_keys`.
  A Tailscale identity needs `tailscale = true` plus an `[[allow]]` rule.
- **Strace.** The client's only inet connect was to the tailnet IP. The
  server's only inet traffic was `sendmsg` to that peer; it also used the
  local daemon socket and `tailscaled.sock`, which identifies the caller.
- **Transport.** QUIC over UDP. It can't be carried over an SSH tunnel.
- **Untested.** `tern remote attach` (GUI only) and the relay path itself;
  by design, the relay stayed unused.

### Q3 Privacy

| Claim | Status |
|---|---|
| `tern daemon`, three runs: 09:03:26–09:07:16, 09:07:18–09:07:35 (the SIGKILL test), and 09:07:52–09:22:12, idle after 09:09 (about 13 idle minutes). No `AF_INET`/`AF_INET6` connects; only its own socket, nscd and the D-Bus session bus. | verified |
| The daemon in use (`new`/`send`/`capture`/`wait`/`events`) and `tern remote serve` with `--relay none --no-stun --no-portmap`: no connections beyond the tailnet peer. | verified |
| A headless window (`tern serve`, 75 s) and `tern shot`: no inet connections. | verified |
| The window's updater **is on by default**: `auto_update: bool = true` in `app/tern/src/settings.rs` at `v1.0.1`. The docs say it "checks every hour, downloads new builds in the background and installs them when you quit". It can be turned off with Settings › General › Update automatically (`"auto_update": false`). `update_tools` (it downloads omp, ovnfs and ABKit) also defaults to `true` and is turned off separately (`"update_tools": false`). | unverified at runtime (needs a GUI window); source read |
| **Crash reports are on by default, in every shipped Tern process with a log file**: the daemon and `remote serve` included, not just the window. Only the harness roles `tern-shot`, `tern-serve` and `tern-audit` are exempt (`qa_role` in `crash.rs`). On a panic, the process starts a detached `tern crash-report send`. Default `crash_reports: bool = true`; the source comment: "A shipped Tern sends crash and freeze reports from the logs folder to build.stencil.so". "None seen" above only means nothing panicked during the trial. They go by `POST {build_url}/api/products/tern/crashes`, with a stack trace, recent log lines and system and GPU details. Reports carry the account's access token when a window has one. To turn them off, set `TERN_CRASH_REPORTS=0` (needed for headless processes too) or `"crash_reports": false`. | unverified at runtime; source read |
| No usage telemetry switch exists in settings. The only "Telemetry" strings are examples in the UI-kit docs. Background profiling is local (`perf.db`) and off by default. | unverified (strings + source) |
| A default `remote serve` (relay on) uses Stencil's relay and asks public STUN servers (Cloudflare, Google, Twilio) about every five minutes. | unverified (docs; deliberately not run) |
| The binary names `auth.stencil.so`, `build.stencil.so`, `cloud.stencil.so` and `push.stencil.so` (phone push). The account is optional ("Tern works and updates itself without an account"). | unverified (strings + docs) |

### Q4 Hebrew and bidi: verified

**No bidi: logical order, left to right.** Rendered offscreen with
`tern shot` on Mesa's software Vulkan (lavapipe). The input file held
`L1: אבגד`, `L2: abc אבגד 123 def` and `L3: שלום עולם hello`. Telling the
order apart by eye was unreliable, so I measured it:

- I cropped L1's first and last Hebrew cells and compared them with
  reference cells for א and ד from the same render
  (ImageMagick `compare -metric RMSE`).
- First cell: 0.14 against א, 0.36 against ד. Last cell: 0.21 against ד,
  0.33 against א.
- So `אבגד` is drawn א…ד from left to right, which a Hebrew reader sees
  reversed.
- Glyph shaping and widths were fine, with one character per cell.
- Tern's interface has RTL locales (`dir: "rtl"`), but its docs never
  mention bidi for terminal text.

`tern capture` returns text in logical order, as any terminal's screen
model does. The screenshot was not committed; it went with the trial artifacts at
cleanup.

### Q5 NixOS fit

| Claim | Status |
|---|---|
| A dynamic PIE with interpreter `/lib64/ld-linux-x86-64.so.2`. NEEDED: `libstdc++.so.6 libgcc_s.so.1 libdl libutil librt libpthread libm libc`. `ldd`: `libstdc++.so.6 => not found`. | verified |
| It ran here (`tern --version` → `tern 1.0.1 (5803524)`) only because this host has nix-ld; `/lib64/ld-linux-x86-64.so.2` is the nix-ld shim. | verified |
| The GUI stack is loaded with dlopen. strace showed `libvulkan.so.1` (from nix-ld's lib dir), the Mesa ICDs, `libwayland-client.so.0`, `libxcb*`, `libX11-xcb`, `libdrm` and `libEGL` (not found). The GPU stayed out of reach here, but `VK_DRIVER_FILES=…/lvp_icd.x86_64.json` gave working CPU rendering ("software rendering on llvmpipe"). | verified |
| A Nix package needs: `fetchurl` of the signed archive, `autoPatchelfHook` with `stdenv.cc.cc.lib`, and runtime deps `vulkan-loader wayland libxkbcommon libxcb xorg.libX11 libdrm libGL fontconfig` (`runtimeDependencies`/`LD_LIBRARY_PATH` for the dlopen set). It also needs `"auto_update": false` and `"update_tools": false`, so the updaters don't rewrite the store copy, and `"crash_reports": false` / `TERN_CRASH_REPORTS=0` to stop crash uploads. Don't point `TERN_BUILD_URL` at an unreachable host instead: crash reports go to the same URL. An optional WPE WebKit dependency would enable the browser blocks. | unverified (sketch) |

## Rex

### Q1 Scriptability: verified (server and CLI)

Everything ran against `rex server run --state-dir …` in the foreground,
with every CLI call made as `rex --autostart=false …`:

```text
$ rex new agent --json -- fake-agent.sh
{ "session_id": "session:01a29771-…", "initial_windows": [ { "block_ids":
  [ "block:01a29771-…" ] } ] }
$ rex capture -s agent --trim
fake-agent ready
agent>
$ rex send -s agent "write tests"; rex send-key -s agent enter    # rc=0
$ rex wait --for 15s --json BLOCK        # after sending "quit"
{"exit_code":7,"error":"exit status 7"}                             # rc=7
$ rex run -s agent --wait --json -- sh -c 'sleep 2; exit 5'         # rc=5
```

- **`--submit`.** The online CLI reference documents `rex send --submit`,
  but the 1.0.1 binary rejects it with `unknown flag: --submit`. Use
  `send` plus `send-key enter`.
- **`wait`** waits only for an exit or close. It has no idle or prompt
  condition, and a target that is already gone returns 3, so start
  `wait` before triggering the exit.
- **`capture`** offers `--format text|html|vt`, `--trim` and `--unwrap`.
- **Events.** `rex events --all --json` streams `session_created`,
  `block_created/closed`, `window_*`, `client_*` and `block_event`
  entries. The `block_event` ones carry `child_exited {exit_code}` and
  `process_changed`, which reports the foreground process's pid, name and
  path, a useful "is the agent still running" signal. I saw no idle, bell
  or prompt event.
- **Lua and agents.** `rex do` runs Lua actions, and `rex skill setup`
  installs a Rex skill and hook into Claude Code, Codex, OpenCode and Pi.
  Not run, to keep agent configs untouched.

### Q2 Persistence and remote

| Claim | Status |
|---|---|
| Sessions outlive CLI clients. | verified |
| `rex server stop` → the counter process was gone. A restart logs `restored saved sessions … sessions=5 … clean_shutdown=true` and restores the session list, but each block comes back as a fresh login shell (fish) **in `~`**, with **no old scrollback** in `capture`. | verified |
| `kill -9` of the server → the pane program died with it (`c2 died with server`). The restart after it still restored the session list (`sessions=6 … clean_shutdown=false`). With `--autostart` on (the default), the next CLI call would start a new server. | verified |
| Programs can register a resume command with OSC 7577. | unverified (docs) |
| Window and client kill. | n/a on Linux: there is no client to kill |

**Remote over Tailscale: partly verified.**

- `--extra-listen tailnet://:7297` bound `100.x.y.z:7297` and the
  tailnet IPv6 address. Callers are identified through the host's own
  `tailscaled.sock`, not through any Superlogical service.
- Connecting from halo to its own Tailscale IP was refused **by design**:

  ```text
  $ rex -S http://100.x.y.z:7297 ls
  Error: server refused the connection: connection was not classified by
    its listener
  # server log: could not identify connection; its requests will be refused
  #   err="connection from this host's own tailnet address"
  ```

- A full remote attach therefore needs a second machine, which the trial's
  halo-only rule excluded. The other routes:
  - `-S ssh://user@host`, which needs `rex` on the remote PATH;
  - `--extra-listen http://ADDR:PORT --allow-anonymous`, where every
    caller gets full access;
  - built-in tsnet (`--tailscale`), which joins the tailnet as a new
    device.

  I tried none of them, since each is either a sign-in or an exposure
  without auth.
- The pairing relay (`relays.superlogical.com` → Tailscale's DERP servers)
  is used only after the owner asks to pair. It can be disabled outright
  with a device policy: `allow_pairing: false`, or
  `allow_remote_access: false` for every remote endpoint. Unverified
  (docs).

### Q3 Privacy

| Claim | Status |
|---|---|
| Idle and busy `rex server run`, three runs: 09:11:46–09:12:49, 09:12:51–09:13:02 (the SIGKILL test), and 09:13:25–09:22:12 with the tailnet listener. Results: no `AF_INET`/`AF_INET6` connects; only nscd, its own sockets and `tailscaled.sock`. `rex version` and `rex ls`: only the local socket. | verified |
| "Rex doesn't collect telemetry. It has no usage analytics, no crash reporting of its own, and no account or license checks." "With default settings, the Rex server and the `rex` CLI make no outbound connections." "The server never checks for updates itself." Updates on Linux come from the package manager or the flake. | first two verified by strace for the server and CLI; quotes from the privacy page |
| Rex for Mac checks for updates about once a day, and "can't be turned off". | unverified (docs; Mac not used) |

### Q4 Hebrew and bidi

| Claim | Status |
|---|---|
| `rex capture` returns the text in logical order. `od -c` of `L1: אבגד` starts `327 220` (א, U+05D0). | verified |
| On-screen rendering: no Linux client exists to render it. No mention of RTL, bidi or Hebrew in the docs I read. | unverified |

### Q5 NixOS fit

| Claim | Status |
|---|---|
| A Go binary, 53 MB, dynamic, interpreter `/lib64/ld-linux-x86-64.so.2`. NEEDED: only `libc libresolv libpthread libdl librt`. It runs here through nix-ld. | verified |
| An official flake (`pkgs.superlogical.com/rex/nix/<channel>.tar.gz`) ships the package, a NixOS module (`services.rex.enable` / `loginServer.enable`, socket activation, Tailscale Serve) and a Home Manager module. It patchelfs the interpreter and sets an rpath of glibc + pam, because PAM is dlopened at login. Its `meta.license` is `unfree`. | verified by reading `flake.nix`; modules not evaluated |
| "rex server install" writes a systemd user unit; the docs' `--user` install also runs it. | unverified; I didn't run it, and no unit was created |

## Comparison

| | tmux + tmux-og | Tern 1.0.1 | Rex 1.0.1 |
|---|---|---|---|
| **Scriptability** | `send-keys`, `capture-pane`, formats, hooks, control mode; tmux-og adds Claude status from plugin hooks. No built-in "wait for idle/prompt" (needs `monitor-silence` or hooks). | **Best of the three**: `new/send/run/capture/wait --until exit\|prompt\|idle=MS/events` (JSON), `ls --json`; Luau plugins. | Clean JSON CLI: `new/run --wait/send/send-key/capture --format/wait/events --json`, `process_changed` events, Lua. Waits for exit only. |
| **Persistence** | The server outlives clients; dies on server kill; tmux-remux restores layouts. | The daemon outlives clients. A restart restores layout + scrollback, not programs; SIGKILL kills programs. | The server outlives clients. A restart restores the session list as fresh shells in `~`, without scrollback; SIGKILL kills programs. |
| **Remote over Tailscale** | `og-remote-open` control-mode bridge over ssh; no third party. | **Verified on one host** (client and server on the same machine, via its tailnet IP; cross-device untested): `remote serve --listen <ts-ip> --relay none --no-stun --no-portmap`, QUIC/UDP, Tailscale-identity or SSH-key auth. No CLI scripting of a remote host. | `tailnet://` listener binds and identifies callers via tailscaled; refuses own-address connections, so it was not proven end to end here. |
| **Relay / telemetry** | None. | Daemon/remote/CLI: none seen. **Crash reports on panic are on by default in every process** (daemon included); the window's **auto-update (hourly)** is on by default; all switchable. Relay on unless `--relay none`. | None seen; documented no telemetry; pairing relay only on request, and a policy disables it. Mac app update checks can't be disabled. |
| **Hebrew / bidi** | Logical order; rendering is the outer terminal's job. | Logical order, no bidi (pixel-verified). | Logical order in capture; rendering untestable on Linux. |
| **NixOS** | Native flake (this repo). | Prebuilt, needs libstdc++ + Vulkan/Wayland dlopen set; runs via nix-ld; GPU or lavapipe. Needs a custom package. | Official flake + NixOS/HM modules; tiny dependency set. Unfree. |

## Recommendation

| Tool | Verdict | Best next step | Effort |
|---|---|---|---|
| **Tern** | **trial further, narrowly.** Don't adopt it as a backend: it replaces the terminal *and* the multiplexer, is 13 days old (repo created 2026-12-08), ships a 386 MB binary, and phones home by default (window updates; crash reports from every process). | Package it in a scratch flake (autoPatchelf + runtime libs, `auto_update`/`update_tools`/`crash_reports` off, `TERN_CRASH_REPORTS=0`). Test `remote serve` across two tailnet devices. Run one real Claude Code session in a desktop window. Measure the GUI's outbound traffic, the window-close persistence claim and `wait --until idle` against a real spinner. Then decide whether to borrow the idea (an `og wait --until idle\|prompt` on top of tmux `monitor-silence` + OSC 133) rather than the tool. | 1–2 days for the trial; 0.5–1 day more to prototype the tmux-og `wait` borrow |
| **Rex** | **watch.** No Linux terminal client yet, closed source, and the restore after a restart is weaker than tmux-remux's. Its CLI and privacy story are good. | When the Linux client ships, or if the Mac app becomes relevant: a two-host tailnet test with the official flake and `tailnet://` listener, and run `rex skill` in a throwaway agent profile. | 0.5–1 day, gated on the Linux client |

Humans decide whether a GUI terminal is in scope at all, since tmux-og is a
tmux configuration. AI speeds up the packaging and protocol-reading parts
of both next steps.

## Paths written

The audit took a timestamp before the first run and ran
`find ~ -newer stamp` with no name filter, pruning the worktree, nix,
browser and agent dirs. A write-only strace (`openat/mkdir/rename/unlink`)
covered the real-`HOME` `--version`/`--help` runs of both binaries.

- **Outside the worktree**
  - Tern: `~/.cache/tern-trial/` (`d.sock*`, `d.sock.state`,
    `d.sock.panes/<id>`, `d.prompt/<id>`, `ctl.sock`, `ctl2.sock`, `run/`).
  - Tern also wrote to `$TMPDIR`: `stencil-home-<pid>-*`
    (`.bashrc`/`.bash_profile`/`.zshrc` shims for shell integration),
    `tern-<pid>-*/open.sock.lock` and `tern-prompt-<pid>-0/`.
  - Rex: `~/.cache/rex-trial/run/rex/` (`server.sock`,
    `login-server.sock`, `servers/<id>/runtime.json`, `start.lock`,
    `agent/`).
  - The real-`HOME` `--version`/`--help` runs of both wrote nothing.
- **Inside the worktree (redirected)**
  - Tern:
    - `xdg/cache/stencil-term/{terminfo,shell-integration/*}`
    - `xdg/cache/tern/blobs`
    - `xdg/cache/mesa_shader_cache` (Mesa)
    - `xdg/state/tern/logs/tern-{daemon,shot,serve,remote}.log`
    - `state/plugins`
    - `remote-state/{host_key_v2,access.toml,authorized_keys}`
    - `client-state/known_hosts`
  - Rex:
    - `state/{machine-owner,host-id}`
    - `state/servers/<id>/snapshot/snapshot.db*`
    - `state/terminal/<pid>-*/<uuid>.snap`
    - `state/uploads/.locks`
    - `xdg/state/rex/{machine-owner,host-id}`
    - fish wrote `xdg/{config,data,cache}/fish/` when Rex started a
      login shell
- **Nothing** in `~/.local/share/{tern,rex}`, `~/.config/{tern,rex}`,
  `~/.local/state`, `~/.config/systemd/user`, `~/.config/autostart` or
  `~/.local/share/applications` (checked before and after).

## Cleanup

Removed at the end of the trial:

- **Stopped processes.** For Tern: three `tern daemon` instances (one at
  a time; a fourth failed to start on a too-long socket path), two
  `tern remote serve` runs, two `tern serve` runs and the background
  `tern events` stream. For Rex: three `rex server run` instances and the
  `rex events` stream. Every pid I started was recorded
  and checked gone afterwards, so `ps` shows no tern or rex process of
  mine.
- **Deleted, via `gtrash put`:** `~/.cache/tern-trial/`,
  `~/.cache/rex-trial/`, the six `$TMPDIR` entries above, and the whole
  `artifacts-trial/` folder. That folder held the downloads, binaries,
  redirected `HOME`/XDG/state dirs, logs, straces and screenshots.
- **Never created** (so nothing to remove): no systemd user unit,
  autostart entry, desktop file, `~/.local/bin` link, crontab entry or
  Tailscale node. `tern register`, `tern remote install`,
  `rex server install`/`start` and `rex skill setup` were not run.
- **Never done:** no account, sign-in, phone pairing, `tern report` or
  feedback.
