# Off-the-Shelf Coding-Agent Workflow Brief (macOS)

You are setting up a lightweight, reliable AI coding-agent workflow on a work
Mac using **off-the-shelf tools only** (no personal/custom orchestration
daemons). Follow these six practices and wire them with standard CLIs.

## 1. One Worktree and Branch per Task

Never run two tasks or agents in the same checkout. Isolate every task in its
own git worktree and branch before editing a single file.

- **Tool:** [Worktrunk (`wt`)](https://github.com/max-sixty/worktrunk) (`brew install worktrunk && wt config shell install`).
- **How to run it:**
  - Start a task: `wt switch -c <type>/<short-desc>` (or `wt switch pr:<N>` for PR review).
  - Inspect all active checkouts and CI state: `wt list`.
  - Land and clean up: `wt merge` or `wt remove`.
  - On macOS APFS, configure `.config/wt.toml` with a `[post-start]` hook
    running `wt step copy-ignored` (and `[step.copy-ignored]` rules) so
    `node_modules/` or build caches reuse reflinks instead of cold rebuilds.

## 2. Acceptance Criteria as Runnable Commands

Write every task's acceptance criteria as concrete shell commands that exit `0`
on success (tests, linters, typechecks, targeted `git grep` assertions) before
starting implementation.

- **Tool:** Project `CLAUDE.md` / `AGENTS.md` + standard repo runners (`just`,
  `make`, `pytest`, `go test`, `nix flake check`) and
  [Worktrunk hooks](https://github.com/max-sixty/worktrunk).
- **How to run it:**
  - Keep a short `## Acceptance` list in the task prompt or issue: each line is
    an exact command plus expected exit code.
  - Separate non-runnable checks (e.g., manual prose review) explicitly so they
    are not silently skipped.

## 3. Verify Before Opening a PR

Never open or mark a PR ready until all acceptance commands pass on a clean,
committed `HEAD` and a fresh reviewer pass has checked the diff.

- **Tools:** Native agent hooks (Claude Code `settings.json` / Codex hooks),
  [GitHub CLI (`gh`)](https://cli.github.com), and
  [`gh-dash`](https://github.com/dlvhdr/gh-dash) for PR triage.
- **How to run it:**
  - Run every acceptance command against clean `HEAD` (no uncommitted edits).
  - Run a read-only subagent review over `git diff <base>...HEAD` before
    pushing; fix valid findings and re-verify.
  - Open PRs with `gh pr create --assignee @me`; wait on CI with
    `gh pr checks --watch` instead of tight polling loops.

## 4. Pick Model and Effort by Task Signals

Decouple **pipeline depth** (how much planning and review the work needs) from
**model strength** (how hard the reasoning is). Small but risky changes need a
plan + review gate, not just a bigger model.

- **Tools:** [Claude Code Agent Teams](https://claude.com) / native subagents
  (or Codex / Cursor model selectors).
- **How to run it:**
  - **Trivial** (typos, mechanical edits): fast/small model, direct implement →
    verify → PR.
  - **Standard** (bounded features/fixes): mid-tier model, brief plan →
    implement → verify → review subagent → PR.
  - **Deep** (cross-cutting architecture, security, subtle bugs): top-tier
    model + high reasoning effort, written spec/plan reviewed before coding,
    full test suite + adversarial review.
  - Delegate noisy exploration or mechanical edits to lighter subagents so the
    main context stays focused.

## 5. Standing Policies for Unattended Runs

Before leaving an agent running unattended, write an explicit boundary policy
into the prompt or a repo-local rule file so it knows what is pre-authorized
and when to stop and ask.

- **Tools:** Native agent permission rules (`settings.json` allow/deny lists),
  [`rulesync`](https://github.com/dyoshikawa/rulesync) if syncing across
  engines, and (only if employer policy permits and after reviewing upstream
  security) [Claude Code Remote Control](https://claude.com) or
  [VibeTunnel](https://vibetunnel.sh) bound to localhost over Tailscale/SSH
  with auth enabled.
- **How to run it:**
  - Explicitly list **allowed** autonomous actions (e.g., commit, push to
    feature branch, open draft PR, re-run flaky CI once).
  - Explicitly **forbid** destructive or outward actions without human sign-off
    (force-push, merging to main, deploys, deleting remote resources, editing
    secrets/credentials).
  - Cap retry loops (e.g., stop after 3–5 consecutive test failures and report
    the blocker).

## 6. Watchdog for Stuck Agents

Long-running sessions stall silently on permission prompts, hung tests, or
network timeouts. Add a lightweight watchdog outside the agent loop.

- **Tools:** `tmux` (built-in `monitor-silence` / `alert-silence`),
  [`ccdiag`](https://github.com/kolkov/ccdiag) for diagnosing stuck Claude Code
  tool calls, and optionally [VibeTunnel](https://vibetunnel.sh) or
  [Happier](https://github.com/happier-dev/happier) (push alerts when an agent
  waits for input; keep bound to localhost over Tailscale/SSH with auth/E2E
  enabled and verify upstream security before work use).
- **How to run it:**
  - Wrap every test command with a hard timeout (`gtimeout 5m ...` after
    `brew install coreutils`, or GNU `timeout` from Nix, or runner-native
    per-test timeouts — stock macOS omits `timeout`) so a hung test fails
    loudly instead of idling forever.
  - In `tmux`, enable `setw -g monitor-silence 300`, `set -g silence-action any`,
    and a `set-hook -g alert-silence ...` handler (or `set -g visual-silence on`)
    so even the active window alerts when a session goes quiet, alongside
    Claude Code `Notification` / `Stop` hooks.

## Off-the-Shelf Tool Map

| Practice / Need | Off-the-Shelf Tool |
| --- | --- |
| Worktrees & cleanup | [Worktrunk (`wt`)](https://github.com/max-sixty/worktrunk) |
| Multi-agent fan-out | [Claude Code Agent Teams](https://claude.com) |
| Cross-engine rules/hooks | Native hooks + [`rulesync`](https://github.com/dyoshikawa/rulesync) |
| Past-session search | [`deja-vu`](https://github.com/vshulcz/deja-vu) (MIT, local-only) |
| Mobile/web monitoring | [Claude Code Remote Control](https://claude.com) or [VibeTunnel](https://vibetunnel.sh) (localhost + Tailscale/SSH, policy permitting) |
| PR triage TUI | [`gh-dash`](https://github.com/dlvhdr/gh-dash) + [`gh`](https://cli.github.com) |
| Terminal persistence | `tmux` + [`tmux-resurrect`](https://github.com/tmux-plugins/tmux-resurrect) / [Zellij](https://zellij.dev) |
| Instruction hygiene | `claude-md-improver` + [`ccdiag`](https://github.com/kolkov/ccdiag) |

## Nix / macOS Bootstrap

For the declarative macOS / Nix side, initialize from the Darwin host template
(if present):

```sh
nix flake init -t github:noamsto/nix-config#darwin-host
```
