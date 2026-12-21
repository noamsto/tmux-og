# Build-vs-Buy Audit: Personal AI-Agent Tooling Stack

Audit date: **2026-12**. Scope: 15 components in the personal AI-agent tooling
stack under `github.com/noamsto` (plus one already-adopted third-party recall
tool), evaluated against third-party alternatives available as of December 2026.

## Method & Legend

- **LOC counting:** Non-vendored source lines across `.go`, `.rs`, `.sh`,
  `.bash`, `.fish`, `.nix`, `.ts`, `.tsx`, `.js`, `.cjs`, `.mjs`, `.py`,
  `.qml`, `.jq`, `.sql`, `.bats`, `.c`, `.h`, `.patch`, `.css`, and `.html`,
  excluding `vendor/`, `node_modules/`, `testdata/`, lockfiles, generated
  assets, and Markdown docs. Total LOC is split into **prod** and **test**
  (`*_test.go`, `*.test.ts`, `*.test.tsx`, `*.bats`, `tests/`).
- **Churn:** Measured via `git log --since=60.days` for `tmux-og` (this repo).
  Other components were audited from static read-only exports without `.git`,
  so churn is marked `n/a (static export)`. `priors` lives inside the
  `hookyard` repository (`cmd/priors/` + `nix/checks/priors-pinned.nix`) with
  zero imports of `hookyard/internal/` and is partitioned cleanly from
  `hookyard`.
- **Claim verification:**
  - **verified** — confirmed directly from primary repo/docs, the existing
    hands-on terminal trial (`docs/research/2026-12-agent-terminals-trial.md`),
    or the existing recall benchmark
    (`github.com/noamsto/hookyard`: `docs/design/fixtures/recall/alternatives/measurements.json`).
  - **unverified** — gathered from web search summaries or secondary sources
    without reading the full upstream repo or running the tool hands-on.
- **Verdicts:** **keep** (unique and worth the cost), **replace** (good-enough
  off-the-shelf alternative exists; includes migration effort range), or
  **borrow** (keep ours, adopt a specific idea from an alternative).

## Summary Overview

| Component | Total LOC (prod / test) | Status | Verdict | Primary alternative |
| --- | --- | --- | --- | --- |
| `dispatcher` | 469,382 (199,015 / 270,367) | Archiving ~Dec 2026 | **replace** | Claude Code Agent Teams + Worktrunk + Vibe Kanban |
| `tmux-og` | 237,802 (89,066 / 148,736) | Active (325 commits / 60d) | **borrow** | Tern (borrow `wait --until idle\|prompt`) |
| `houston` | 178,493 (74,925 / 103,568) | Active | **replace** | Claude Code Remote Control + VibeTunnel / Happier |
| `prdash` | 57,332 (20,782 / 36,550) | Active | **replace** | `gh-dash` + `wt switch pr:<N>` |
| `hookyard` | 47,181 (21,538 / 25,643) | Archiving ~Dec 2026 | **replace** | Native engine hooks + `rulesync` |
| `priors` | 44,777 (20,458 / 24,319) | Inside `hookyard` repo | **borrow** | `claude-mem` / `claude-memory-compiler` |
| `aeye` | 42,762 (18,300 / 24,462) | Active | **keep** | `yazi` / `timg` / `chafa` (manual viewers only) |
| `forged` | 27,548 (10,855 / 16,693) | Active | **keep** | `gh` CLI / `gh-notify` (no shared daemon) |
| `tmux-remux` | 27,539 (11,198 / 16,341) | Active (0.x) | **keep** | `tmux-resurrect` + `tmux-continuum`, Zellij |
| `agent-smith` | 11,664 (5,295 / 6,369) | Archiving ~Dec 2026 | **replace** | `claude-md-improver` + `claude-code-log-analyzer` |
| `resolved` | 5,513 (2,918 / 2,595) | Active | **keep** | `todocheck`, `todo_or_die` |
| `aegis-lock` | 2,855 (2,855 / 0) | Active | **replace** | `hyprlock`, Noctalia Shell built-in lockscreen |
| `wtc` | 2,584 (1,746 / 838) | Active | **replace** | Worktrunk (`wt`) |
| `zr` | 456 (456 / 0) | Active | **keep** | `zoxide query` + `zoxide add --score` script |
| `deja-vu` | n/a (third-party MIT) | Adopted (v0.21.4) | **keep** | `remem`, `claude-mem` |

---

## Component-by-Component Audit

### 1. `dispatcher`

| Field | Detail |
| --- | --- |
| **What it does** | Multi-engine agent fan-out orchestrator (Claude Code, Codex, Cursor, Pi, Antigravity) with tier/model/effort/engine routing, append-only `.git/crew/` bus, `crew verify`-gated ledgers, standing policies, process watchdogs, and a local-model lane. README carries an archival notice (~Dec 2026). |
| **Size & churn** | 469,382 LOC (199,015 prod / 270,367 test; mostly Go, Bats, Bash). Churn: n/a (static export); slated for archival. |
| **Alternatives** | 1. **Claude Code Agent Teams** ([claude.com](https://claude.com)) — native multi-agent coordination, shared task lists, and subagent delegation; mature/first-party (**unverified**). 2. **Worktrunk (`wt`)** ([github.com/max-sixty/worktrunk](https://github.com/max-sixty/worktrunk)) — Rust worktree manager with lifecycle hooks and parallel agent support; mature (**unverified**). 3. **Vibe Kanban** (by Bloop) — open-source visual Kanban board running agents in isolated worktrees; actively growing (**unverified**). 4. **Superset / Paradev** ([paradev.com](https://paradev.com)) — open-source multi-agent workspace supporting Claude Code and Codex; early-to-mid maturity (**unverified**). |
| **Verdict** | **replace** — adopt **Claude Code Agent Teams** + **Worktrunk (`wt`)** for daily fan-out (optionally Vibe Kanban for visual tracking), and port the high-value discipline (runnable acceptance criteria, pre-PR verification, standing-policy checklists) into lightweight repo rules/scripts. |
| **Effort** | 2–5 days to migrate workflows and retire custom orchestrator scripts (AI accelerates porting templates/hooks; human decides which engines stay in scope). |

### 2. `hookyard`

| Field | Detail |
| --- | --- |
| **What it does** | Cross-engine hook router (Claude Code, Codex, Cursor, Pi) normalizing hook payloads into one JSON envelope with deny-wins verdict folding, a 4.5s shared deadline, and a local event log. README carries an archival notice (~Dec 2026). |
| **Size & churn** | 47,181 LOC excluding `priors` (21,538 prod / 25,643 test; Go, TS, MJS, Nix). Churn: n/a (static export); slated for archival. |
| **Alternatives** | 1. **Native per-engine hooks** (Claude Code settings hooks, Codex hooks, Cursor `hooks.json`) — first-party, mature (**unverified**). 2. **`rulesync`** ([github.com/dyoshikawa/rulesync](https://github.com/dyoshikawa/rulesync)) — CLI syncing rules, instructions, and hooks across Claude Code, Codex, Cursor, and Copilot; mid maturity (**unverified**). 3. **`ai-agent-rules`** ([github.com/wpfleger96/ai-agent-rules](https://github.com/wpfleger96/ai-agent-rules)) — cross-engine config and hook sync; early maturity (**unverified**). |
| **Verdict** | **replace** — use native hooks directly on the primary engine (plus `rulesync` if syncing across 2+ engines). Loses unified deny-wins folding and the 4.5s router deadline, which is acceptable once standardizing on fewer engines. |
| **Effort** | 1–2 days to move existing guard scripts to native hook configs. |

### 3. `agent-smith`

| Field | Detail |
| --- | --- |
| **What it does** | Mines past Claude Code JSONL session logs with DuckDB for repeated tool errors, retries, and user corrections, audits stale file-path references in instruction files, and opens PRs to fix `CLAUDE.md`/skills or escalate prose rules to hooks. README carries an archival notice (~Dec 2026). |
| **Size & churn** | 11,664 LOC (5,295 prod / 6,369 test; Go, Bash, Nix). Churn: n/a (static export); slated for archival. |
| **Alternatives** | 1. **`claude-md-improver`** (in `anthropics/claude-plugins-official`) — official Anthropic skill auditing and updating `CLAUDE.md` files against a rubric; first-party, early-to-mid maturity (**unverified**). 2. **`claude-code-log-analyzer`** ([github.com/mrothroc/claude-code-log-analyzer](https://github.com/mrothroc/claude-code-log-analyzer)) & **`ccdiag`** ([github.com/kolkov/ccdiag](https://github.com/kolkov/ccdiag)) — parse local Claude JSONL logs for stuck tools, errors, and patterns; early maturity (**unverified**). 3. **`claude-md-optimizer`** ([github.com/wrsmith108/claude-md-optimizer](https://github.com/wrsmith108/claude-md-optimizer)) — compresses and structures oversized instruction files; early maturity (**unverified**). |
| **Verdict** | **replace** — use `claude-md-improver` for periodic instruction hygiene and `ccdiag` / `claude-code-log-analyzer` for ad-hoc log audits. Loses the automated DuckDB-to-PR loop, which is already archived. |
| **Effort** | 0.5–1 day to adopt off-the-shelf plugins and drop the custom pipeline. |

### 4. `deja-vu`

| Field | Detail |
| --- | --- |
| **What it does** | Already-adopted third-party MIT past-session recall tool ([github.com/vshulcz/deja-vu](https://github.com/vshulcz/deja-vu), Go, v0.21.4) that indexes local agent transcripts (Claude Code, Codex, Pi, Cursor) for fast CLI/hook/MCP search without cloud or LLM calls. |
| **Size & churn** | n/a (adopted third-party repo; no checkout in `refs`). Existing local benchmark (`hookyard`: `docs/design/fixtures/recall/alternatives/measurements.json`) confirms 21.3 MB Go binary, 2.25s cold index, 31–41ms query latency, 10/10 top-1 session hits (**verified**). |
| **Alternatives** | 1. **`remem`** ([github.com/majiayu000/remem](https://github.com/majiayu000/remem)) — Rust + SQLCipher memory tool with LLM distillation (v0.6.98, 45.6 MB binary, 27–28ms raw search); requires an LLM call for curated summaries (**verified** via `hookyard` `measurements.json`). 2. **`claude-mem`** ([github.com/thedotmack/claude-mem](https://github.com/thedotmack/claude-mem)) — lifecycle-hook context capture compressed by an LLM; growing adoption (**unverified**). |
| **Verdict** | **keep** — already third-party ("buy"), zero-cloud, fast, model-free, and covers all four local engines cleanly. |
| **Effort** | 0 days (already adopted; periodic upstream version bumps only). |

### 5. `priors`

| Field | Detail |
| --- | --- |
| **What it does** | Plain-Markdown facts store (living in `hookyard/cmd/priors/` as an isolated `exec` handler) separating personal and work git checkouts behind a root-owned `/etc/priors/trust.toml`, pinned helper binaries (`git`, `ssh`, `rg`, `betterleaks`), and optional UID filesystem boundary. |
| **Size & churn** | 44,777 LOC (20,458 prod / 24,319 test; Go + 139-line Nix check). Churn: n/a (static export). |
| **Alternatives** | 1. **Native Claude Code memory / `CLAUDE.md`** ([claude.com](https://claude.com)) — built-in project/user Markdown memory; mature (**unverified**). 2. **`claude-mem`** ([github.com/thedotmack/claude-mem](https://github.com/thedotmack/claude-mem)) — automated session-end distillation into persistent memory; mid maturity (**unverified**). 3. **`claude-memory-compiler`** ([github.com/coleam00/claude-memory-compiler](https://github.com/coleam00/claude-memory-compiler)) — compiles session logs into structured Markdown knowledge articles; early maturity (**unverified**). 4. **Mem0** ([github.com/mem0ai/mem0](https://github.com/mem0ai/mem0)) — general LLM memory layer; mature, but lacks local git/UID trust boundaries (**unverified**). |
| **Verdict** | **borrow** — keep `priors` if strict cryptographic/UID isolation between work and personal fact stores is required (no third-party tool enforces root-owned trust pinning + secret-scanned git pushes); **borrow** automated session-end distillation ideas from `claude-mem` / `claude-memory-compiler`. (If the dual-store security boundary is not needed on a given machine, replace with native Claude Code memory.) |
| **Effort** | 1–2 days to prototype optional auto-distillation on top of `priors` (or < 0.5 day to drop in favor of native `CLAUDE.md` memory where no work/personal boundary is needed). |

### 6. `houston`

| Field | Detail |
| --- | --- |
| **What it does** | Mobile-friendly Go + React/TSX web dashboard for monitoring agent fleets, answering permission/multi-question wizards, driving tmux panes via xterm.js, Gemini TTS/dictation, dispatcher/crew control, and multi-host federation. |
| **Size & churn** | 178,493 LOC (74,925 prod / 103,568 test; Go, TSX, TS, CJS). Churn: n/a (static export). |
| **Alternatives** | 1. **Claude Code Remote Control** ([claude.com](https://claude.com)) — official `/remote-control` bridging local CLI sessions to `claude.ai/code` and iOS/Android apps; first-party, mature (**unverified**). 2. **VibeTunnel** ([vibetunnel.sh](https://vibetunnel.sh) / [github.com/amantus-ai/vibetunnel](https://github.com/amantus-ai/vibetunnel)) — proxies any terminal (`vt claude`) to a mobile-friendly web UI over Tailscale/SSH; mature (**unverified**). 3. **Happier (formerly Happy Coder)** ([github.com/happier-dev/happier](https://github.com/happier-dev/happier)) — MIT E2E-encrypted mobile/web client for Claude Code, Codex, and OpenCode with inbox, diffs, push alerts, and voice; mid-to-high maturity (**unverified**). 4. **Omnara** ([github.com/omnara-ai/omnara](https://github.com/omnara-ai/omnara)) — Apache-2.0 managed agent platform with permission dashboards; mid maturity (**unverified**). |
| **Verdict** | **replace** — adopt **Claude Code Remote Control** (for single-engine simplicity) or **VibeTunnel** / **Happier** (for multi-engine self-hosted mobile access over Tailscale). Retiring 178k LOC of full-stack Go+React UI saves substantial maintenance. |
| **Effort** | 1–3 days to configure VibeTunnel/Happier over Tailscale and retire `houston`. |

### 7. `tmux-og`

| Field | Detail |
| --- | --- |
| **What it does** | Batteries-included Nix tmux distribution (pinned upstream `next-3.9` + FriBidi terminal bidi patches) with an SSH control-mode remote mirror bridge, Bubbletea session/window/worktree pickers, multi-row reflowing side/top status grid with live agent/PR enrichment, and notifications. |
| **Size & churn** | 237,802 LOC (89,066 prod / 148,736 test; Go, Bats, Bash, Nix). Churn (last 60 days): **325 commits** (259 human, 66 bot), +138,391 / -20,055 lines. |
| **Alternatives** | 1. **Tern** ([github.com/stencil-hq/tern](https://github.com/stencil-hq/tern)) — MIT Rust GUI+daemon+CLI terminal with `wait --until exit\|prompt\|idle=MS`, JSON events, and Tailscale QUIC remote; **13 days old** at trial, 386 MB binary, **no bidi** (**verified** via `2026-12-agent-terminals-trial.md`), crash reports/auto-update on by default (source-read, runtime-**unverified**). 2. **Rex** (Superlogical) — proprietary Go server+CLI with clean JSON events and official Nix flake; **no Linux GUI client yet** and weaker restart restore (**verified** via `2026-12-agent-terminals-trial.md`), on-screen bidi **unverified** (no Linux client to render; no RTL/bidi mention in docs read). 3. **Zellij** ([zellij.dev](https://zellij.dev)) — mature Rust multiplexer with built-in resurrection, but no SSH control-mode mirror bridge or FriBidi layout (**unverified**). 4. **`sesh`** ([github.com/joshmedeski/sesh](https://github.com/joshmedeski/sesh)) — mature Go tmux session switcher; covers only the session picker subset (**unverified**). |
| **Verdict** | **borrow** — keep `tmux-og` (its remote mirror bridge, FriBidi bidi patches, and multi-engine status grid have no equivalent); **borrow** Tern's `wait --until idle\|prompt` CLI primitive on top of tmux `monitor-silence` + OSC 133 (per `2026-12-agent-terminals-trial.md`). |
| **Effort** | 0.5–1 day to prototype `og wait --until idle\|prompt` (AI accelerates implementation; human decides if/when to re-trial Tern/Rex). |

### 8. `tmux-remux`

| Field | Detail |
| --- | --- |
| **What it does** | Single-binary Go replacement for `tmux-resurrect`/`tmux-continuum` backed by pure-Go SQLite and content-addressed scrollback: ~70ms batched saves, smart auto-restore filtering (skips stale/idle/running), and `prefix + u` undo for accidentally closed panes/windows/sessions. |
| **Size & churn** | 27,539 LOC (11,198 prod / 16,341 test; Go, Nix, SQL). Churn: n/a (static export). |
| **Alternatives** | 1. **`tmux-resurrect`** ([github.com/tmux-plugins/tmux-resurrect](https://github.com/tmux-plugins/tmux-resurrect)) + **`tmux-continuum`** ([github.com/tmux-plugins/tmux-continuum](https://github.com/tmux-plugins/tmux-continuum)) — classic Bash plugins; mature but stalled (~2020), ~3–5s save times, no smart restore filter, no close-undo (**unverified** beyond `tmux-remux` README comparison). 2. **Zellij** ([zellij.dev](https://zellij.dev)) — built-in session resurrection; mature, but requires leaving tmux (**unverified**). |
| **Verdict** | **keep** — directly solves real pain (`tmux-resurrect`'s slow saves and noisy all-or-nothing restores) plus `prefix + u` undo with no tmux-native equivalent. |
| **Effort** | Ongoing low maintenance (0.x Go binary, pure-Go SQLite, no CGO). |

### 9. `aeye`

| Field | Detail |
| --- | --- |
| **What it does** | Terminal image and D2 diagram carousel for coding agents: PostToolUse hooks auto-capture every image an agent reads/writes/screenshots into a per-pane manifest, and a live preview+filmstrip viewer renders in a tmux/kitty/wezterm/ghostty split (Kitty graphics protocol + `chafa` fallback) with D2 group drill-down. |
| **Size & churn** | 42,762 LOC (18,300 prod / 24,462 test; Go, Bats, Bash). Churn: n/a (static export). |
| **Alternatives** | 1. **`yazi`** ([github.com/sxyazi/yazi](https://github.com/sxyazi/yazi)) — mature Rust terminal file manager with Kitty/Sixel/Chafa previews; manual browsing, no agent hook capture or D2 drill-down (**unverified**). 2. **`timg`** ([github.com/hzeller/timg](https://github.com/hzeller/timg)) & **`viu`** ([github.com/atanasiy/viu](https://github.com/atanasiy/viu)) — mature CLI image viewers supporting Kitty graphics; one-shot display, no live agent filmstrip (**unverified**). 3. **`chafa`** ([github.com/hpjansson/chafa](https://github.com/hpjansson/chafa)) — mature C library/CLI (already used by `aeye` as its fallback) (**verified** via `aeye` README; capabilities **unverified**). |
| **Verdict** | **keep** — no third-party tool pairs agent-hook auto-capture with a live split-pane filmstrip and interactive D2 vector drill-down. |
| **Effort** | Ongoing low-to-moderate maintenance (mostly agent plugin adapters). |

### 10. `forged`

| Field | Detail |
| --- | --- |
| **What it does** | Socket-activated local Go daemon caching GitHub PR and Actions state across shells, tmux, editors, and agents with request coalescing, lease-based hot/warm/cold polling, conditional requests, and provider-wide rate-limit pausing. |
| **Size & churn** | 27,548 LOC (10,855 prod / 16,693 test; Go, Nix). Churn: n/a (static export). |
| **Alternatives** | 1. **`gh` CLI** ([cli.github.com](https://cli.github.com)) — official GitHub CLI; mature, but every caller polls independently with no shared cross-process cache (**unverified**). 2. **`gh-notify`** ([github.com/NotAShelf/gh-notify](https://github.com/NotAShelf/gh-notify)) & **`gh-not`** ([github.com/nobe4/gh-not](https://github.com/nobe4/gh-not)) — CLI extensions with per-tool TTL caching for notifications only, not a shared PR/Checks daemon (**unverified**). |
| **Verdict** | **keep** — uniquely eliminates duplicate GitHub API polling and rate-limit exhaustion when tmux status bars, pickers, and parallel agents all query PR state simultaneously. |
| **Effort** | Ongoing low maintenance (self-contained Go daemon). |

### 11. `wtc`

| Field | Detail |
| --- | --- |
| **What it does** | Go CLI + Bubbletea TUI (auto-opening as a tmux popup) that finds and deletes stale git worktrees (merged, GitHub squash-merged via `gh`, or remote-deleted) and kills their tmux windows. |
| **Size & churn** | 2,584 LOC (1,746 prod / 838 test; Go, Nix, Bash). Churn: n/a (static export). |
| **Alternatives** | 1. **Worktrunk (`wt`)** ([github.com/max-sixty/worktrunk](https://github.com/max-sixty/worktrunk)) — mature Rust worktree CLI with `wt list` (CI/diff status), `wt remove`, `wt merge`, lifecycle hooks (can kill tmux windows on post-remove), and APFS/btrfs reflink build caches (**unverified**). |
| **Verdict** | **replace** — adopt **Worktrunk (`wt`)** for the full worktree lifecycle (create, switch, list, merge, remove) and attach a 5-line post-remove hook if tmux window teardown is still wanted. |
| **Effort** | < 0.5 day (Worktrunk is already used alongside `wtc`). |

### 12. `prdash`

| Field | Detail |
| --- | --- |
| **What it does** | Bubbletea TUI for triaging GitHub PRs, Issues, and Actions Runs with disk stale-while-revalidate caching, multi-select actions (merge, rerun checks, Dependabot commands), and one-key worktree checkout. |
| **Size & churn** | 57,332 LOC (20,782 prod / 36,550 test; Go, Nix). Churn: n/a (static export). |
| **Alternatives** | 1. **`gh-dash`** ([github.com/dlvhdr/gh-dash](https://github.com/dlvhdr/gh-dash)) — widely adopted, mature Bubbletea TUI `gh` extension for PRs and issues with customizable keybindings (can invoke `wt switch pr:<N>`), diffs, and reviews; no persistent disk cache or Actions Runs tab (**unverified**). 2. **`octo.nvim`** ([github.com/pwntester/octo.nvim](https://github.com/pwntester/octo.nvim)) — mature Neovim PR/issue plugin (**unverified**). |
| **Verdict** | **replace** — use **`gh-dash`** with custom keybinds to `wt switch pr:<N>` (and `gh run list`/`gh run watch` for Actions). Retiring 57k LOC of custom GitHub TUI is a clear maintenance win. |
| **Effort** | 0.5–1 day to port views and keybinds into `gh-dash` config. |

### 13. `resolved`

| Field | Detail |
| --- | --- |
| **What it does** | Go CLI, Bubbletea `explore` TUI, and Claude Code plugin that lexes comments across ~250 languages (via `chroma`) to flag stale TODO/FIXME references pointing at closed/merged GitHub issues or PRs. |
| **Size & churn** | 5,513 LOC (2,918 prod / 2,595 test; Go, Nix). Churn: n/a (static export). |
| **Alternatives** | 1. **`todocheck`** ([github.com/presmihaylov/todocheck](https://github.com/presmihaylov/todocheck)) — Go CLI checking TODO comments against GitHub/GitLab/Jira; mature, but requires rigid annotated syntax (`TODO GITHUB-123:`) and has no interactive TUI (**unverified**). 2. **`todo_or_die`** ([github.com/searls/todo_or_die](https://github.com/searls/todo_or_die)) — Ruby/build-time date/version TODO expiry; different model, no GitHub issue lookup (**unverified**). |
| **Verdict** | **keep** — small (5.5k LOC), low-churn utility that parses natural issue URLs and `owner/repo#n` references across ~250 languages with a TUI and agent plugin that `todocheck` lacks. |
| **Effort** | Minimal ongoing maintenance. |

### 14. `zr`

| Field | Detail |
| --- | --- |
| **What it does** | Tiny Rust CLI that moves a directory (`rename(2)`) and atomically rewrites matching paths (and children) directly in `zoxide`'s `db.zo`, preserving exact rank and `last_accessed` timestamps. |
| **Size & churn** | 456 LOC (456 prod / 0 test; Rust, Nix, Fish, Bash). Churn: n/a (static export). |
| **Alternatives** | 1. **Shell script over `zoxide query` + `zoxide add --score` + `zoxide remove`** ([github.com/ajeetdsouza/zoxide](https://github.com/ajeetdsouza/zoxide)) — no third-party dependency, but recalculates/drifts scores and resets `last_accessed` (**unverified**). |
| **Verdict** | **keep** — at 456 lines with near-zero maintenance, it does one thing cleanly that `zoxide` itself does not support natively. |
| **Effort** | Near-zero ongoing maintenance (only if `zoxide` changes its `db.zo` format). |

### 15. `aegis-lock`

| Field | Detail |
| --- | --- |
| **What it does** | Standalone Quickshell (QML) Wayland lockscreen for Hyprland featuring PAM + `fprintd` unlock, blurred Noctalia wallpaper, MD3 theme sync, media/session controls, and RTL text support. |
| **Size & churn** | 2,855 LOC (2,855 prod / 0 test; QML, Nix). Churn: n/a (static export). |
| **Alternatives** | 1. **`hyprlock`** ([github.com/hyprwm/hyprlock](https://github.com/hyprwm/hyprlock)) — official Hyprland GPU-accelerated lockscreen with PAM/fingerprint and blur; very mature (**unverified**). 2. **Noctalia Shell built-in lockscreen** ([github.com/noctalia-dev/noctalia](https://github.com/noctalia-dev/noctalia)) — already ships integrated MD3 theming and wallpaper sync inside the same shell; mid-to-high maturity (**unverified**). 3. **Caelestia Shell** ([github.com/caelestia-dots/shell](https://github.com/caelestia-dots/shell)) — Quickshell desktop shell with integrated lockscreen; mid maturity (**unverified**). |
| **Verdict** | **replace** — switch to **Noctalia's built-in lockscreen** or **`hyprlock`** unless Hebrew/Arabic RTL rendering on the lockscreen or password character reveal is a hard requirement. |
| **Effort** | 0.5–1 day to configure and test PAM/fingerprint unlock. |

---

## Top 3 Replace Candidates by Maintenance Saved

1. **`dispatcher` — 469,382 LOC saved** (already slated for archival).
   Accounts for ~40% of the entire stack's codebase. Multi-agent worktree
   orchestration is now well-served by **Claude Code Agent Teams** + **Worktrunk
   (`wt`)** (plus **Vibe Kanban** if a visual board is wanted). Keeping the
   *practices* (runnable acceptance criteria, pre-PR verification, standing
   policies) in lightweight prompts/hooks captures most of the value at <1% of
   the code.
2. **`houston` — 178,493 LOC saved** (full-stack Go + React/TSX + WebSocket/xterm.js + voice).
   Frontend + auth + mobile UX + multi-host federation is high-friction
   maintenance for one person. **Claude Code Remote Control** (first-party) and
   **VibeTunnel** / **Happier** (open-source, Tailscale-friendly) now cover
   phone/browser monitoring, terminal control, and approval prompts out of the
   box.
3. **`prdash` — 57,332 LOC saved** (with **`hookyard` at 47,181 LOC** as a
   close #4, already slated for archival).
   **`gh-dash`** is a mature, actively maintained Bubbletea TUI covering PR and
   issue triage with custom keybindings (`wt switch pr:<N>`). Dropping `prdash`
   removes a large GitHub API + TUI surface with a 0.5–1 day migration cost.

Together, replacing just these three removes **~705k LOC** (~60% of the custom
stack), and retiring the already-archived `hookyard` + `agent-smith` removes
another **~59k LOC**.

## What Is Genuinely Unique

Even in late 2026, five capabilities in this stack have **no good-enough
off-the-shelf equivalent**:

1. **Terminal bidi + SSH control-mode remote mirroring (`tmux-og`)** — Tern
   does not render Hebrew/Arabic bidi (`2026-12-agent-terminals-trial.md`,
   **verified**) and Rex has no Linux GUI client or documented bidi support
   (**unverified**), and no third-party tool mirrors remote tmux sessions as
   native local windows with zoom, floats, image paste, and live agent/PR
   enrichment.
2. **Shared local GitHub state daemon (`forged`)** — CLI tools still poll
   GitHub independently. A socket-activated daemon that coalesces GraphQL/REST
   reads across shells, status bars, and parallel agents with lease-based
   back-off and rate-limit pausing remains unique.
3. **Agent-hook image + D2 diagram carousel (`aeye`)** — terminal image viewers
   (`yazi`, `timg`, `chafa`) are manual; none auto-capture every image an agent
   touches via hooks into a live split-pane filmstrip with interactive D2
   drill-down.
4. **Fast SQLite tmux persistence with smart restore & close-undo (`tmux-remux`)** —
   `tmux-resurrect`/`tmux-continuum` remain slow and noisy, and `prefix + u`
   undo for accidental pane/window/session closes has no tmux-native peer.
5. **Root-owned dual-store memory isolation (`priors`)** — off-the-shelf agent
   memory tools (`claude-mem`, Mem0) optimize for recall convenience, not
   enforcing a hard, secret-scanned, UID-isolated boundary between work and
   personal knowledge stores.
