# Enrichment: Issues, PRs

## PR + Issue Enrichment

Per-worktree Linear/GitHub issue identity + PR check-state shown in the status
line. Enabled by default via `programs.tmux-og.enrich.enable`. The `@pr_*`
options' values, writers and readers are tabled in [pr-options.md](pr-options.md).

- **Window options are the source of truth.** `tmux-issue-stamp` (backgrounded
  from worktrunk `post-switch` hook) writes `@issue_*`; `tmux-pr-enrich` — a
  shim exec'ing the Go poller `tmux-pr-enrich-go` (`picker/prenrich`, config
  baked in as build-time flags)
  (driven by the `@og-pr-tick` monitor hook, not status-format[0] — a
  control-mode client renders no status line, so a status-driven poller never
  runs on a host whose only clients are bridges, #603) writes `@pr_*`,
  including `@pr_glyph`, the badge's glyph half. Display formats and keybinds
  only read them.
- **Stamp failures:** when a provider CLI runs but a matched id ends up with
  no title/url, `tmux-issue-stamp` stores the sanitized first line of the
  CLI's stderr in `@issue_stamp_error` (cleared on a successful stamp or when
  no provider matches). The enrich card's issue block permanently shows
  `no url — <reason>` whenever `@issue_url` is empty; pressing `o` on that
  window additionally flashes the same reason instead of silently no-op'ing.
  Local-only, never carried across the remote bridge (`@bridge_*`).
- **Providers** (`enrich.providers`, default `["linear" "github"]`) are tried in
  priority order; first non-empty issue id wins. Both CLIs are optional and
  degrade gracefully: `gh` (inherited from PATH) provides PR data and GitHub
  issue titles, `linear` provides Linear titles/URLs. Without a CLI, only the
  branch-regex-derived issue id is shown (no titles, no PR state).
- **Keybindings:** `prefix + i` enters the enrich table — `i` open issue URL,
  `p` open PR URL, `r` force-refresh the current window. The footer lists only
  the keys that act: `[o]`/`[p]` need an issue/PR URL, `[r] refresh` needs a
  branch (and, in a mirror, a ctl handle); a dead key is hidden, never labelled.
  In a **mirror** window
  the card reads the bridged `@bridge_*` state and `r` routes to the remote via
  the `enrich-refresh` ctl verb, since the local poller refuses a `@bridge_win`
  target outright (see "Remote Window Labels" in `bridge-shipped-state.md`, #598).
  That verb refreshes the remote window from its checkout, or — with the
  checkout gone — from the window's well-formed `@pr_url` through the poller's
  `--url` mode (#958).
- **Card content (#1408):** `picker/enrichcard` shows everything known about the
  window, omitting empty fields rather than printing placeholders (no "no
  issue"/"no PR" lines). Top to bottom: repo and host (mirror only: a local
  window has no repo producer), `branch → base` (base only when it differs),
  worktree path (`$HOME` as `~` locally; dropped under `widthFloor`); the agent
  line (crew name in its crew colour, then the status-bar icon from
  `@window_icon_display` with `#[...]` stripped, task, age); the issue (id,
  title); the PR (badge, title, then up to two meta lines: state, draft, review
  decision / checks passing-failing, conflicting, auto-merge). Crew
  (`@crew_name`/`@crew_color`) counts only while `@window_has_agent` is `1`,
  like the sidebar. The card has no issue state or labels: no option carries
  them. When it does not fit, rows are budgeted before clipping: the worktree
  line goes first, then the agent block, never the footer. The real float is
  64x18 (60x16 inner). Captures from `go test -v -run TestCardCases` at 64x18:

  Default-branch window with an agent (no issue, no PR):

  ```text
  ╭────────────────────────────────────────╮
  │ main                                   │
  │ ~/git/noamsto/tmux-og                  │
  │                                        │
  │ dispatcher  ✻  ·  sidebar cards  ·  3m │
  │                                        │
  │ [r] refresh   [q] close                │
  ╰────────────────────────────────────────╯
  ```

  Issue and open PR with pending checks:

  ```text
  ╭───────────────────────────────────────────────────────────╮
  │ feat/1408-enrich-card                                     │
  │ ~/git/.worktrees/noamsto/tmux-og/feat-1408                │
  │                                                           │
  │ sage  ✻  ·  implement card  ·  1m                         │
  │                                                           │
  │ G  1408                                                   │
  │ enrich card: show the window's branch, worktree and agent │
  │                                                           │
  │ 󰪠 #1413  1/3 checks                                       │
  │ feat(enrich): redesign the card                           │
  │ open  ·  approved                                         │
  │ auto-merge                                                │
  │                                                           │
  │ [o] issue   [p] PR   [r] refresh   [q] close              │
  ╰───────────────────────────────────────────────────────────╯
  ```
- **Refresh:** `prRefreshSeconds` (default 120, clamped 10-300) gates fast PR
  identity polling. `prCheckRefreshSeconds` (default 300, clamped 10-300)
  separately gates the more expensive CI-rollup query; `r` refreshes both for
  the current window immediately. PR state is cached at `/tmp/og-pr/`
  (60s TTL) — except the `--url` mode a gone checkout reaches (#958, the
  mirror's `[r]`), which refetches regardless: it is the on-demand path, so a
  cached answer must not be served in its place. A repo whose last applied
  rollup was still pending re-polls checks alone. **With `forged` on PATH that
  refresh is event-driven:** the 5s gate detaches one `--watch-pending` process,
  which holds one `forged watch` per pending repo — repo-wide, or `--pr N` when
  exactly one PR is pending — over
  `checks.completed,state.changed,head.changed`, re-reads the repo group with
  `--max-age 0` once at watch start, again on every event for a PR in the
  group's pending set (events for other open PRs in a repo-wide watch are
  ignored), and after a `resync` line, reconnects with `--since N` after a
  `stream ended after seq N`, exits when the pending set empties (its deadline
  is 30 minutes from the watcher's own start; the gate starts no new watcher
  once the marker's first-seen is past `pendingMaxSeconds`), and is guarded by a
  `.pending-watch.pid<srv>` pidfile
  (a dead pid is cleared and replaced). While forged is present the full pass
  never pending-polls: a pending repo's checks refresh only on the
  `prCheckRefreshSeconds` tick, on a `prRefreshSeconds` identity pass that
  finds the checks cache stale for the head (`headStale`, `head.go`), and on
  watch events — not on the 30s/60s clock.
  **Without `forged`** the clock is the fallback and is byte-for-byte
  unchanged: a running check suite doesn't sit stale for a whole
  `prCheckRefreshSeconds` window, and the cadence is stepped and bounded — 30s
  for the first 10 minutes of a pending episode, 60s from 10 to 30 minutes,
  then `prCheckRefreshSeconds` until the checks settle. A required status stuck
  at `EXPECTED` or a deployment awaiting approval therefore stops costing the
  shared GraphQL bucket after 30 minutes; the gate keeps dispatching a gh-free
  pending pass every 30s during the 60s tier, so the extra cadence costs forks,
  not API calls. An **episode** is the
  set of pending heads, not the repo: the marker's content holds a first-seen
  epoch and a fingerprint of the sorted pending `branch|headRefOid` set (the
  head is the identity cache's `headRefOid`, falling back to the checks cache's:
  `episodeHead` in `head.go`), and a changed set — a new PR going
  pending, one settling, or a push moving a head — rewrites the epoch and drops
  `.last-pending-tick`, restarting the 30s tier. So a second PR is never stuck
  on an old repo clock, and a push that sends a pending PR back to pending
  re-arms the fast window at the identity pass that sees the push. Worst case for one repo:
  ~40 check queries over the first 30 minutes, then 12/hour, when the pending
  set is stable; a churning set restarts the 30s tier each change, so sustained
  churn can approach ~120/hour plus the full-pass baseline. A marker whose repo
  has lost its windows is removed by the next pass, and `prefix + i` `r` on a
  pending PR arms the fast cadence immediately. Upgrade note: a one-line marker
  written by an older build has no fingerprint, so the first pass after upgrade
  restarts the window once. `fetch.go`'s 60s/15s/3600s TTLs are kept over
  forged's own cache: they encode the poller's terminal/no-PR policy and are
  read on every path, event-driven or not.
- **Head tracking (#1170).** The identity query (`prFields`) carries
  `headRefOid,createdAt`, so the cheap identity poll sees a push before the
  checks poll does. Rules in `head.go`, applied to open PRs only:
  - *Stale checks.* The checks cache is stale when its `headRefOid` differs from
    the identity head, or has none (no cache, or the PR was outside the checks
    batch, e.g. a PR first seen late) **and** the checks file predates the
    `.head-seen` stamp (an absent stamp is dated by the identity cache's
    mtime, the fetch that showed the head; equal mtimes do not). `enrichRepoGroup` then runs one `refreshRepoChecks` for the repo even
    though its checks clock is not due, and `applyCache` writes `pending` (no
    progress) until the checks cache holds the head. The stamp is dated by the
    identity fetch that revealed the head, so a PR the batch never lists (past
    `--limit 100`) is refetched once per head, not every pass. Before this, a
    cached `failure` for the old head outlived a push for a whole
    `prCheckRefreshSeconds` and, not being `pending`, armed no fast poll.
  - *Settling grace.* Right after a PR opens or a push lands, the rollup can
    hold only already-settled entries (a `SKIPPED` job, lint) before the real
    jobs register, which collapsed to `success`. For `headGraceSeconds` (120s)
    after the poller first sees a head, a `success`/`none` collapse is written as
    `pending` (a `failure` still reads failure). First sight is the
    `<key>.head-seen` stamp's epoch; a head with no stamp counts from the PR's
    `createdAt`, a head replacing a stamped one from now. The pending marker
    then re-polls checks on the 30s clock, so the badge settles without waiting
    for a slow refresh. Edges: an old PR whose stamp was lost (e.g. `/tmp`
    wiped) gets no grace; a push made while the poller was down still gets the
    full 120s from the first pass after restart, so an already-green PR reads
    pending that long; stamps are never pruned (like the cached JSON); URL mode
    ignores `applyCache`'s result and is skipped by the pending pass, so a
    grace-pending badge on a gone checkout settles at the first full pass after
    its grace ends.
  - *`SKIPPED` alone is not success.* `collapseRollup` maps a rollup whose
    entries are all `SKIPPED` to `pending`: a `none` check still renders the
    success glyph in every renderer, so `pending` is the only value that reads
    right without a new rendering. A PR whose every check is genuinely skipped
    shows pending until a real check appears (bounded by the usual pending
    cadence).
  - *Budget.* Unchanged heads add no calls. A head change or a brand-new PR
    costs one extra checks query for the repo on the pass that first sees it. If
    that query keeps failing the mismatch reads `pending`, so retries follow the
    existing pending clock (about 40 queries over the first 30 minutes) plus one
    per identity pass while the mismatch persists.
- **Checkout gone:** a window whose `@worktree` and `@git_root` both fail to
  resolve a repo (a merged PR's worktree was removed, the window stayed open)
  but which carries a well-formed `@pr_url` is refreshed by that url —
  `gh pr view <url>`, no cwd — and written through the same
  `applyCache` path. Cache key is derived from `url|<url>` so it
  can't collide with a `repo|branch` key; TTLs are the usual ones (merged/closed
  `ttlTerminal`, open `ttl`). These windows count against the same 30-entry cap
  and are skipped in the checks-only pending pass. No `@pr_url` (or a url that
  isn't `https://github.com/<owner>/<repo>/pull/<N>`) still means skipped, and
  `@bridge_win` mirrors stay skipped. Without this the badge stayed `open`
  forever (#921). Single-target mode takes the same fallback: `prefix + i r`
  runs the card's `refreshCmd` with `--dir`, and when that dir no longer
  resolves a repo the poller refreshes a well-formed `@pr_url` by url rather
  than silently no-op'ing the branch fetch, so `--force` bypasses a cached
  `ttlTerminal` answer (#923).
- **Fork PRs are ignored.** `gh pr list --head <b>` matches the head branch
  *name* across forks, so a fork PR whose branch is also called `main` used to
  shadow the repo's own PR — and a window merely sitting on the default branch
  with no PR of its own showed a long-merged fork's state forever (#926). Every
  `gh pr list` that maps a PR to a branch — the per-head lookup, the identity
  batch and the check-rollup batch — now asks for `isCrossRepository` and drops
  cross-repo PRs before picking by `headRefName`, with the per-head lookup's
  `--limit` raised past the fork PRs that could share the name. The field is
  stripped before the answer is cached, so the cached JSON shape is unchanged.
  A window already stamped with a fork PR clears to no PR on the next refresh.
- **Icons:** override the 10 glyphs (linear/github/pr/pending/success/failure/
  merged/closed/conflict/draft) via `enrich.icons`; defaults are nerd-font
  glyphs. The `#` escape: Nix replaces `#` with `##` in icon values for tmux
  format safety.
- **Conflicts:** `@pr_mergeable` (lowercase `mergeable`/`conflicting`/`unknown`
  from gh) is written with the other `@pr_*` options; `conflicting` wins the
  badge glyph over check state and renders red.
- **`@pr_glyph`:** the poller composes the badge's glyph half once
  (`enrichstate.Glyph`: draft marker + state glyph or progress pie) and writes
  it with the other `@pr_*`; `tmux-reflow-windows` builds `@window_pr_plain`
  from `@pr_number` + `@pr_glyph` only. Every full/pending pass starts with a
  gh-free glyph sync that rewrites a stale `@pr_glyph` on every non-mirror
  window carrying a PR — including windows the pass otherwise skips (empty
  `@branch`, past the 30 cap, gone checkout without a url) — so an
  `enrich.icons` change lands at the next full pass (≤ `prRefreshSeconds`),
  not at the activation reflow. Upgrade: a window shows ` #<n>` with no glyph
  until the first full pass writes `@pr_glyph`. `tmux-reconcile-window` unsets
  it with the other `@pr_*`.
- **Drafts:** `@pr_draft` (`1`/empty, from gh `isDraft`) is additive, not a
  state — the draft glyph *prepends* the check-state glyph and leaves the color
  precedence alone, because a draft PR still runs CI. Terminal states carry no
  marker (gh clears `isDraft` on merge; a closed PR already reads as dead). The
  rule lives in `enrichstate.Draft`, composed into `@pr_glyph` by
  `enrichstate.Glyph`; the picker's `colorPRBadge` takes its colour precedence
  from enrichstate.
- **Review and auto-merge:** `@pr_review` (`approved`/`changes_requested`/
  `review_required`/empty, from gh `reviewDecision`) and `@pr_auto_merge`
  (`1`/empty, from gh `autoMergeRequest`) tint and decorate the badge's `#<n>`
  half independently of the glyph half's check-state color: green for
  approved, red for changes requested, dim overlay for review required,
  underlined on top of any of those when auto-merge is queued. Open PRs only;
  with no review decision the `#<n>` keeps the glyph half's tint.
- **Progress:** while a rollup is pending, the poller's rollup collapse
  (`collapseRollup`) writes `<finished>/<total>` to `@pr_check_progress`;
  `enrichstate.Glyph` turns that into an `nf-md-circle_slice_1`…`8` glyph at
  index `finished * 7 / total`, replacing the plain pending glyph so a
  check-state badge shows how far the rollup has gotten. The eight slices live
  only in `enrichstate.PieSlices` and are not part of `enrich.icons`: they're
  not user-configurable.
- **Display test:** `./tests/test-display.sh` after `nix build .#default`
  (manual; not in `nix flake check`).
- **A stamp is dropped only on positive evidence of a move.** `tmux-reflow-windows`
  drops a window's `@issue_*`/PR segment from its label only when `@issue_branch`
  and `@branch` are both non-empty and differ. An empty `@branch` (`tmux-update-icons`
  writes `""` when `git -C <pane_path>` fails or the pane is outside any repo, and
  it persists) keeps the id; dropping it left the label as the worktree directory basename.
  Pinned by `tests/reflow-fanout.bats`.

## Window cwd tracking

- **`@window_cwd_seen`** — window-scoped memo of the cwd `tmux-update-icons` last reconciled from: a shadow of a value no tmux hook reports, the same shape as `@crew_seen` shadowing `@crew_name`. tmux has no cwd-change hook, so a window created in repo A whose pane then `cd`s into repo B would otherwise keep A's `@worktree`/`@branch`/`@git_root` forever, and every downstream consumer — the status label, the window-picker row, the `prefix + i` card — describes the wrong repository. **The window's cwd is its first non-floating pane's path, not the active pane's**: keying on the active pane would make `prefix + o` between panes in two repos re-tag the window each way — options rewritten, `@pr_*` cleared, a forced `gh` query, two reflows — on a keystroke that changed nothing; floats are excluded because a focused float *is* the active pane, so a `prefix + b` shell float would otherwise become the window's identity. Consequence, stated plainly: a split window whose *other* pane moves is not re-stamped. The re-derive fires iff two conditions both hold. `under(@worktree)` (`tmux-worktree-match.sh`'s `under()`: equal, or `<base>/`-prefixed and NOT `<base>/.worktrees/`-prefixed, so a nested worktree isn't misread as inside its parent) is the fork-free one — a window whose stamps already describe its cwd, or a `cd` deeper into the same worktree, costs nothing and writes nothing, which is what keeps a 40-window tmux-remux restore from firing 40 reconciles. The memo bounds what containment cannot settle: after a move into a non-git directory the reconciler exits without writing, so `@worktree` still names the old repo and containment stays false forever — the memo is what makes that one fork rather than one per tick. The reconcile is targeted by the memoised pane's `%id`, never `<session>:<index>` — `renumber-window` is on, so an index captured before a backgrounded fork can slide onto a neighbour, and a pane-id target additionally pins `tmux-reconcile-window`'s own `display-message` to that exact pane. The memo is written by `tmux-update-icons`, not the reconciler — a reconciler that exits before writing (non-git cwd) would never memoise at all. `@bridge_win` mirror windows are skipped entirely: their labels are daemon-owned, and a local re-stamp is the two-writer race documented elsewhere in this file. Limit: `tmux-update-icons` runs from `status-format[0]`, which tmux evaluates only for a client drawing a status line, so a server whose only clients are control-mode never ticks and the cwd-move re-derive never fires there — the same condition every existing 1s poller has (#596). A branch switched in place (cwd still inside `@worktree`) is now caught client-independently by the 5s sweep's HEAD read, below.
- **`@window_head_seen`** — window-scoped memo of the checkout HEAD `tmux-update-icons` last reconciled from: the client-independent twin of `@window_cwd_seen`, catching a `git checkout`/`git switch` made *in place* (no `cd`), which the `#596` cwd-move gate misses because the cwd stays inside `@worktree`. Its value is the first non-floating pane's resolved `@git_root` HEAD: `read_head_branch` resolves `@git_root`'s `.git` directory, or a linked worktree's `gitdir: <path>` file, in pure bash and parses `ref: refs/heads/<name>`; a readable HEAD that is not `ref: refs/heads/<name>` — a detached checkout, or any other ref — reads as empty, represented by the sentinel `detached:HEAD` (a colon is illegal in a git ref name, so the key can never collide with a real branch), whereas an unreadable or unrecognized `.git`/`HEAD` (no `.git`, a `.git` file that is not a single `gitdir:` line, a missing `HEAD`, or a read that fails) makes `read_head_branch` return 1 and the sweep skips the window — no memo write, no reconcile. It is written only by `tmux-update-icons` on the `OG_TICK_SWEEP=1` path (the `@og-sweep-tick` monitor hook — no status-drawing client required), and the memo defaults to `@branch` (or the sentinel) when unset, so a window stamped before this existed does not fire a reconcile on every sweep. When the key differs from the memo, the sweep writes `@window_head_seen` and backgrounds `tmux-reconcile-window <pane> --cwd-move`, so `@branch`, `@issue_*` and the `@pr_*` set follow the new branch; there is no `git` fork on the no-change path — the HEAD check rides the sweep's own `list-panes -a` and, when unchanged, costs nothing. Scope: `@bridge_win` mirrors, windows whose first non-floating pane cwd is not `under(@worktree)` (a moved cwd is the `#596` gate's job) and windows with an empty `@worktree`/`@git_root` are skipped. Shadow, like `@window_cwd_seen`: no format, picker or bridge reads it. The sweep fires once per HEAD change, and the memo stops a repeat when the reconciler fails to write the stamps — e.g. git's `safe.directory` refusal, where `tmux-reconcile-window`'s `git rev-parse` exits non-zero and `@branch` is never rewritten. Limit: unlike the `#137` poll's `timeout 2 git`, the HEAD read is a synchronous `read` with no timeout, so a stalled network mount at `@git_root` can block a sweep (the read is bounded at 4 KiB).
- **`@window_label_seen`** (#1157) — a second, separate window-scoped memo, **distinct from `@window_cwd_seen`**: that one gates the *re-tag* (`tmux-reconcile-window`) and is written only when a re-derive fires; this one gates a *label reflow* and is compared every tick. Value: `n:<window_name>` for a manual window (`@window_manual_name 1`, `automatic-rename` off — the typed name is the label), else `p:<active pane path>`. On mismatch `tmux-update-icons` writes the memo (direct argv, no `-q`: a path may hold a `'`) and sets `sess_need_reflow` for the session, so a plain `cd` and a typed rename refresh `@window_label_short`, the tabs and `window_name`. It exists because reconcile `--cwd-move` exits without a reflow for a non-git cwd, so a `cd` out of a repo (or between plain dirs) never reached the tabs. Keyed on the active pane's path (what reflow labels from, via `#{pane_current_path}` in its `list-windows` format), unlike the first-non-floating-pane cwd-move gate: a `cd` in a non-active split does not refresh the label, and a `prefix + o` between panes in different directories therefore costs one reflow; the `n:` key uses the pipe-sanitized `window_name` (`a|b` and `a b` collide, harmless); mirror (`@bridge_win`) and poisoned-row windows are skipped. The path/`n:` field rides the `list-panes` row ahead of `pane_active`/`window_active` with `@window_cwd_seen`, for the same `|` canary reason; `window_name` itself is `s/[|]/ /`-wrapped after it. Cost: one reflow per `cd`, plus one extra reflow per session the first time a window has no memo (a fresh server, or an upgrade onto windows stamped before this existed). A `cd` into another repo can fire this reflow ahead of the reconciler's stamps; the reconciler's own forced reflow follows and settles the end state.
