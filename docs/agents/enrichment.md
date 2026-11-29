# Enrichment: Issues, PRs, Agent Usage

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
  `p` open PR URL, `r` force-refresh the current window. In a **mirror** window
  the card reads the bridged `@bridge_*` state and `r` routes to the remote via
  the `enrich-refresh` ctl verb, since the local poller refuses a `@bridge_win`
  target outright (see "Remote Window Labels" in `bridge-shipped-state.md`, #598).
  That verb refreshes the remote window from its checkout, or — with the
  checkout gone — from the window's well-formed `@pr_url` through the poller's
  `--url` mode (#958).
- **Refresh:** `prRefreshSeconds` (default 120, clamped 10-300) gates fast PR
  identity polling. `prCheckRefreshSeconds` (default 300, clamped 10-300)
  separately gates the more expensive CI-rollup query; `r` refreshes both for
  the current window immediately. PR state is cached at `/tmp/og-pr/`
  (60s TTL) — except the `--url` mode a gone checkout reaches (#958, the
  mirror's `[r]`), which refetches regardless: it is the on-demand path, so a
  cached answer must not be served in its place. A repo whose last applied
  rollup was still pending re-polls checks alone via the `--tick-run-pending`
  pass, so a running check suite
  doesn't sit stale for a whole `prCheckRefreshSeconds` window. The fast
  cadence is stepped and bounded: 30s for the first 10 minutes of a pending
  episode, 60s from 10 to 30 minutes, then `prCheckRefreshSeconds` until the
  checks settle. A required status stuck at `EXPECTED` or a deployment awaiting
  approval therefore stops costing the shared GraphQL bucket after 30 minutes;
  the gate keeps dispatching a gh-free pending pass every 30s during the 60s
  tier, so the extra cadence costs forks, not API calls. An **episode** is the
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
  restarts the window once.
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
- **Icons:** override the 9 glyphs (linear/github/pending/success/failure/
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

## Agent Usage Limits

Per-agent rate-limit utilization (Claude/Codex/Cursor/pi) on the top-right of
status line 0. Enabled by default via `programs.tmux-og.agentUsage.enable`.

- **Cache files are the source of truth.** `tmux-agent-usage` (driven by the
  `@og-usage-tick` monitor hook, not status-format[0] — a control-mode
  client renders no status line, so a status-driven poller never runs on a
  host whose only clients are bridges, #603) drives provider scripts that
  normalize vendor API responses into
  `$XDG_RUNTIME_DIR/og-agent-usage-<uid>/<agent>.json` (else `$TMPDIR` or
  `/tmp`; `OG_AGENT_USAGE_DIR` overrides)
  (`{windows:[{label,pct,reset_at?}], monthly:{label,pct,reset_at?},
  spend:{label,usd,period,limit_usd?,remaining_usd?,remaining_label?},
  balance:{usd_remaining}?}`);
  `tmux-statusline` (Go) only reads them — it
  never curls. The dispatcher owner-checks the cache dir (real directory, not
  a symlink, owned by the caller's uid, no group/other permission bits;
  `owner_only_dir` in `lib-log.sh`, Go twin `ownerdir.OwnerOnly`) before any
  read/write, creating it `0700` and never chmod'ing an existing one — a
  dir another account got to first is refused, not trusted, and the segment
  simply shows nothing for that refresh. `spend` is optional: absent in an older cache or a provider
  that has none, it decodes as `nil` (`usageCache.Spend *usageSpend`,
  `picker/statusline/usage.go:20`) and the segment simply skips the `$`
  figure for that agent; when present it renders unconditionally, no
  threshold. `spend.limit_usd` is the provider's own known spending cap in
  USD — cursor's usage-summary `individualUsage.overall.limit` (cents ÷ 100), pi's OpenRouter
  `/api/v1/key` `limit` (already USD) — and the key is omitted, not nulled,
  when no cap is set; present, the renderer shows `$<spend>/$<limit>`.
  `spend.label` renders as a trailing suffix (e.g. `$1.20 mo`) for every
  agent except cursor — see the pi bullet below for why cursor is pinned
  unchanged. `balance` is a separate top-level optional sibling
  (`usageCache.Balance *usageBalance`) carrying a provider's remaining
  prepaid account balance, independent of `spend`/`limit_usd` (a per-key
  spending cap and an account's overall remaining balance answer different
  questions); when present it renders as its own `$<amt> acct left` clause
  — distinct from `spend.remaining_usd`'s `$<amt> left` clause (see the pi
  bullet below), so the two are never confused — joined onto the spend
  clause with ` · ` (or standing alone if a provider ever reports a balance
  with no spend). No schema-version field was added for this — every cache
  field added since the format shipped has been an optional sibling
  (`monthly`, `reset_at`, `spend`, `limit_usd`, now `balance`), so an old
  or new poller and an old or new renderer already interoperate by
  omission alone; a later remote-mirror follow-up should keep adding
  optional siblings rather than inventing a version scheme.
- **Auth is the CLIs' own.** Each provider extracts the token from the CLI's
  credential file and hits the same endpoint the CLI's own usage view uses.
  No configured API keys (pi is the one exception — see below); an
  expired/absent token just skips the refresh. Cursor's token is Linux
  `${XDG_CONFIG_HOME:-~/.config}/cursor/auth.json` or the macOS keychain item
  `cursor-access-token`; the account comes from `cli-config.json` (else the
  token's JWT `sub`), and the call authenticates with
  `Cookie: WorkosCursorSessionToken=<account>::<token>` passed through
  `curl -K -` on stdin so it never reaches argv. The dispatcher forks cursor
  on an open `cursor-agent` pane alone — no `auth.json` presence test, since
  the token may be in the keychain or under `$XDG_CONFIG_HOME`, and the
  provider exits 0 silently when it finds none. Do not restore a file gate.
- **The gate is per-agent, not global.** Go's `openAgents()`
  (`picker/statusline/usage.go:68`) and bash's `OPEN` assoc array
  (`scripts/tmux-agent-usage.sh`'s `scan_open_agents`) each do their own
  `list-panes -a` scan and key the result by agent, not by "any agent
  anywhere": `usageSegment` drops an agent's block when `open[agent]` is
  false even if another agent's cache and pane both exist, and the poller
  forks each provider only when that provider's own command is in `OPEN`.
  The "gate before stamp" invariant carries over unchanged at this
  granularity: `scan_open_agents` still runs before `.last-tick` is touched,
  so a tick with no agent open spends nothing, and the first tick after an
  agent (re)appears isn't refused by a stamp a gate-less pass would have
  already written. New at per-agent granularity: `--tick-run` clears the
  cache file of every manifest command *not* currently in `OPEN` before
  forking providers. Without that, per-agent gating would reintroduce the
  exact "reappears showing the previous session's numbers" bug the
  gate-before-stamp ordering exists to prevent — just scoped to one agent:
  close cursor, leave claude running, and cursor's stale cache would sit
  untouched (nothing clears it) until cursor reopens and wins a refresh
  window, showing a dead session's spend in the meantime.
- **Monthly is threshold-gated** (`monthlyThreshold`, default 50): the monthly
  spend window renders only at/above that utilization; short windows (5h, 7d)
  are always on. Colors: <70 green, <90 peach, ≥90 red.
- **Reset countdowns**: providers pass each window's reset time through as
  `reset_at`; the renderer appends `↻<dur>` only to windows at ≥90% — the
  moment the reset starts to matter. A multi-day window (`7d`, `wk`) is capped
  at the provider's own `monthly.reset_at` when that is present, future and
  earlier — a billing-month rollover clears it too. The clamp lives in the Go
  renderer (`usageClampToMonthly`), so the local and bridge paths share it
  (the daemon skew-shifts `monthly.reset_at` like any reset); caches keep the
  raw monthly reset. Codex and cursor write it; claude cannot — its usage API
  has no monthly reset under `extra_usage` — so claude's 7d is never clamped.
- **Cursor reads the dashboard's usage-summary.** `GET
  https://cursor.com/api/usage-summary` is the dashboard's own endpoint; the
  legacy DashboardService figure counted on-demand usage only and read 0% on
  team/enterprise plans (#944). Monthly pct = `individualUsage.overall`
  used/limit (team shape), else max(`autoPercentUsed`, `apiPercentUsed`) of
  `individualUsage.plan`; `reset_at` = billing-cycle end. `spend` = overall
  used/limit in USD, team shape only — the individual shape carries no
  dollars, so no `spend`. A team plan with `overall.used` but no individual
  limit (and not unlimited) has no percentage: no `monthly`, and `spend`
  without `limit_usd`. `isUnlimited` → no `monthly`, and `spend` without
  `limit_usd`. There is no burst window anymore. Renderer decision: `spend`
  renders unconditionally, so `$406/$1050` shows below the monthly threshold;
  the `%` stays threshold-gated because below it the dollar pair already
  conveys fullness and at/above it the colour-graded `%` adds the warning.
  Cursor's `$used/$limit` form is unchanged, so
  `TestUsageSegmentCursorRenderUnchanged` stands and
  `TestUsageSegmentCursorDollarsBelowThreshold` pins the enterprise case.
- **`tmux-agent-usage-cursor --print` — public contract.** One-shot: needs no
  `OG_AGENT_USAGE_DIR`, writes no cache, applies no agent-open gate. Prints
  one JSON object plus newline and exits 0; on failure stdout is empty and
  the exit code is 2 no token, 3 no account, 4 fetch failed, 5 unrecognised
  response. Fields:
  - `plan_type` — `membershipType` (string|null); `unlimited` — bool.
  - `cycle.starts_at` / `cycle.resets_at` — epoch seconds; both set or both
    null.
  - `plan.used_pct` — raw unrounded percent, null when `unlimited` or when
    the plan carries dollars but no individual limit; `plan.used_usd` /
    `plan.limit_usd` — USD, null on the individual shape; `limit_usd` is null
    unless > 0.
  - `pools.auto_pct` / `pools.api_pct` — raw percents, null when absent.
  - `on_demand[]` — `{scope: "individual"|"team", enabled, used_usd (USD|null),
    limit_usd (USD; null = uncapped)}`: one entry per pool the response
    carries (0-2), enabled or not. Select by `scope`, never by index. A
    numeric `limit_usd` <= 0 is passed through, so test `limit_usd > 0`
    before comparing.

  A consumer derives `credits_cover` = any enabled pool with `limit_usd` null,
  or `limit_usd > 0` and `used_usd` (null as 0) `< limit_usd`; `limit_reached`
  = max of `plan.used_pct` and the pools >= 100, or an enabled pool with
  `limit_usd > 0` and `used_usd >= limit_usd`. The script is internal to the
  tmux wrapper (in `ogInternal`, no `og` verb) and pins jq/curl/coreutils
  itself, so it runs from any PATH (macOS `security` comes from the system).
  Inside a tmux-og pane call it by name; outside, resolve it per call, since
  store paths change every generation, e.g. `tmux run-shell 'command -v
  tmux-agent-usage-cursor'` against the running server (the wrapper prefixes
  its bin dir onto PATH for the server it starts). It is a public interface —
  changes are additive only.
- **pi is OpenRouter-keyed, not pi's own token.** `tmux-agent-usage-pi.sh`
  reads `~/.pi/agent/auth.json`'s `.openrouter.key` and hits OpenRouter's
  `/api/v1/key` endpoint. When there is no `.key` — pi's own `/login` writes
  an OAuth credential (`type: "oauth"` plus `.access`/`.refresh`/`.expires`)
  and no `.key` — the provider falls back to the OAuth-minted
  `.openrouter.access` bearer token before `$OPENROUTER_API_KEY`, so a host
  authed only through `/login` still reports spend. pi's own key value
  supports a small syntax —
  `!cmd` (run a shell command), `$VAR`/`${VAR}` (env interpolation), `$$`/`$!`
  (escape a literal leading `$`/`!`), anything else literal — and the
  provider implements only the parts safe for a background status tick:
  `!cat <absolute path>` — the form a sops/agenix secrets file takes, e.g.
  `!cat '/run/secrets/openrouter_api_key'` — is parsed, never run: a bare path
  with no whitespace or shell metacharacters, or one `'…'`/`"…"` pair with no
  quote, `$`, backtick or backslash inside; the provider reads that regular,
  readable file with bash, strips trailing whitespace, and an empty result
  falls through; every other `!cmd` (pipes, `;`, flags, several args, relative
  or `~` paths, other commands) is never executed (a tick must not run commands
  from a config file) and resolves to an empty token that falls through,
  `$$`/`$!` unescape correctly, and `$VAR`/`${VAR}` resolves only a
  whole-value variable name (`^[A-Za-z_][A-Za-z0-9_]*$`) via `${!var}` —
  a composite like `${A}_${B}` is left unresolved rather than risk expanding
  a malformed name. Known gap, documented in the script: pi also consults the
  credential's own `.openrouter.env` object before the process environment,
  and that object is not read here, so a key stored only there falls through
  to `$OPENROUTER_API_KEY` same as no key at all. With no resolvable token
  the script exits 0 and leaves the previous cache untouched, same as every
  other provider's failed-fetch case. OpenRouter has no short rate-limit
  windows (`windows` is always `[]`); `monthly` is computed from
  `limit_remaining` (`100 * (limit - limit_remaining) / limit`), not a naive
  `usage/limit`, so it stays correct regardless of what `limit_reset` says;
  `limit_reset` (`daily`/`weekly`/`monthly`/null) maps to the window's
  `label` (`day`/`wk`/`mo`/`cap` for a null reset — a lifetime cap). `spend`
  is `usage_monthly` (USD, current UTC calendar month), always written
  regardless of whether the key carries a cap. A nonzero `limit` is written
  as `spend.limit_usd` independently of `monthly` — a cap whose
  `limit_remaining` is null still shows its budget. `limit`/`limit_remaining`
  need no cents→USD conversion: they're the same "credits" unit as
  `usage_monthly`, and OpenRouter's docs (openrouter.ai/docs/faq) state
  credits are USD-denominated 1:1. When the key carries a cap and
  `limit_remaining` is non-null, the same `/api/v1/key` call also writes
  `spend.remaining_usd` (`limit_remaining` verbatim, same credits unit, no
  conversion) and `spend.remaining_label` (reusing the `limit_reset`→
  day/wk/mo/cap mapping `monthly.label` already uses); the renderer shows
  this as its own `$<amt> left` clause (dropping `/<label>` when the label
  is `cap`, since a lifetime cap needs no reset-period annotation), joined
  onto the spend clause with ` · ` (e.g. `$5.00/$20 mo · $18 left`).

  The "remaining credit" figure follows a 3-tier precedence, mutually
  exclusive by construction (pi's script writes at most one of
  `spend.remaining_usd` / `balance`, never both): (1) the key has a cap and
  `limit_remaining` is known → `spend.remaining_usd`/`remaining_label` as
  above; (2) no cap, but a **management** key is configured → the account's
  remaining prepaid balance via `GET /api/v1/credits`
  (`total_credits - total_usage`), written as a top-level `balance.usd_remaining`
  sibling of `spend` and rendered as its own distinct `$<amt> acct left`
  clause, so it's never confused with the per-key figure; (3) neither →
  `spend` renders alone, no "left" clause at all. `/api/v1/credits` requires
  a **management** key — OpenRouter's API returns 403 ("Only management keys
  can perform this operation") for pi's ordinary inference key, so pi's own
  `auth.json` token is never used for this call. The management key is
  resolved from `$OG_OPENROUTER_MGMT_KEY_FILE` (default
  `$XDG_CONFIG_HOME/tmux-og/openrouter-mgmt-key` — the same path
  `programs.tmux-og.agentUsage.openrouterManagementKeyFile` symlinks to via
  `mkOutOfStoreSymlink`, never copying the secret into the Nix store) or,
  failing that, the `$OPENROUTER_MANAGEMENT_KEY` env var; it is never logged
  or printed. A missing/unreadable file, unset env, a refused `/credits`
  call, or a malformed/non-object response all degrade silently to tier 3 —
  `balance` is simply omitted, and `spend`/`monthly`/`windows` (from
  `/api/v1/key`) are unaffected either way, same "failed fetch leaves the
  previous figure alone" invariant as every other failure mode here.
  The segment also appends `spend.label` (e.g. `mo`) as a trailing suffix
  — `$1.20 mo` rather than a bare `$1.20` — for every agent **except
  cursor**, whose pre-existing render (`$12/$7.50`) is pinned
  byte-identical by `TestUsageSegmentCursorRenderUnchanged`; this is a
  deliberate per-agent exception to keep that render unchanged, not a
  data-driven distinction — the label text itself still comes from the
  cache's own `Label` field, never a hardcoded string.
  No staleness cue was added for either figure: the cache carries no
  fetch-time field today (locally or across the bridge), and adding one
  would need a new `fetched_at` field, clock-skew handling in the daemon,
  and more segment width — for a figure that already refreshes every
  `@og-usage-tick` poll and, on a failed fetch, simply leaves the previous
  cached figure in place rather than showing something wrong.
- **Mirror/remote panes never count toward the *local* gate, and no gate reads
  a mirror's `@bridge_proc`.** The renderer's `openAgents()` keys off the local
  `pane_current_command`, else `@og_pane_agent` (#969, one `list-panes`, no
  process-tree walk on the 1s path); #513 once let a bridge mirror's
  `@bridge_proc` open the (then-global) gate, which at per-agent granularity
  would be actively wrong — a remote agent's column sourced from a *local*
  cache file the local poller never refreshes, since its usage lives on
  another host. The remote poller's `scan_open_agents` keeps the same #513
  invariant (it reads `@og_pane_agent`, never `@bridge_proc`, and runs on the
  host whose caches it gates), but resolves each pane to its foreground agent
  else that process-tree agent (#963), so a wrapper pane counts. On a
  local-only host `tmux-session-resources` stamps `@og_pane_agent` whenever the
  `@og-usage-tick` hook is armed (agent usage enabled), not only while a control
  client is attached (#969). What else changed is that a mirror
  session no longer needs the local gate at all: it renders through its own
  path (below) with the remote's own gate and caches.
- **A mirror session renders `@bridge_usage`, not the local set, at all.**
  The poller (`tmux-agent-usage`) additionally publishes the surviving cache
  files onto the global `@og_agent_usage` option, and the bridge daemon ships
  a sanitized, gate-applied copy onto the mirror session's `@bridge_usage`;
  `tmux-statusline` selects between the two sources by `@bridge_host`, never
  falling back to local caches/gate on a mirror. Full detail — the publish
  option, the live subscription gate, the sanitizer, lifecycle and known
  limits — is in `bridge-shipped-state.md`'s "Remote Agent Usage".
- **`@og_usage_short`** is the same publish's plain-text form for the folded
  status line (`claude 80% codex 12%`): per agent with a non-empty `windows`
  array, the highest window pct rounded to an integer, agent keys held to
  `[a-z]+` because the value lands in a tmux format. Global, set and unset
  together with `@og_agent_usage` by `tmux-agent-usage`'s `publish_usage`
  (one jq pass, no extra fork). A mirror session's folded line shows this
  local value, not the remote's `@bridge_usage`.


## Window cwd tracking

- **`@window_cwd_seen`** — window-scoped memo of the cwd `tmux-update-icons` last reconciled from: a shadow of a value no tmux hook reports, the same shape as `@crew_seen` shadowing `@crew_name`. tmux has no cwd-change hook, so a window created in repo A whose pane then `cd`s into repo B would otherwise keep A's `@worktree`/`@branch`/`@git_root` forever, and every downstream consumer — the status label, the window-picker row, the `prefix + i` card — describes the wrong repository. **The window's cwd is its first non-floating pane's path, not the active pane's**: keying on the active pane would make `prefix + o` between panes in two repos re-tag the window each way — options rewritten, `@pr_*` cleared, a forced `gh` query, two reflows — on a keystroke that changed nothing; floats are excluded because a focused float *is* the active pane, so a `prefix + b` shell float would otherwise become the window's identity. Consequence, stated plainly: a split window whose *other* pane moves is not re-stamped. The re-derive fires iff two conditions both hold. `under(@worktree)` (`tmux-worktree-match.sh`'s `under()`: equal, or `<base>/`-prefixed and NOT `<base>/.worktrees/`-prefixed, so a nested worktree isn't misread as inside its parent) is the fork-free one — a window whose stamps already describe its cwd, or a `cd` deeper into the same worktree, costs nothing and writes nothing, which is what keeps a 40-window tmux-remux restore from firing 40 reconciles. The memo bounds what containment cannot settle: after a move into a non-git directory the reconciler exits without writing, so `@worktree` still names the old repo and containment stays false forever — the memo is what makes that one fork rather than one per tick. The reconcile is targeted by the memoised pane's `%id`, never `<session>:<index>` — `renumber-window` is on, so an index captured before a backgrounded fork can slide onto a neighbour, and a pane-id target additionally pins `tmux-reconcile-window`'s own `display-message` to that exact pane. The memo is written by `tmux-update-icons`, not the reconciler — a reconciler that exits before writing (non-git cwd) would never memoise at all. `@bridge_win` mirror windows are skipped entirely: their labels are daemon-owned, and a local re-stamp is the two-writer race documented elsewhere in this file. Limit: `tmux-update-icons` runs from `status-format[0]`, which tmux evaluates only for a client drawing a status line, so a server whose only clients are control-mode never ticks and the re-derive never fires there — the same condition every existing 1s poller has (#596).
- **`@window_label_seen`** (#1157) — a second, separate window-scoped memo, **distinct from `@window_cwd_seen`**: that one gates the *re-tag* (`tmux-reconcile-window`) and is written only when a re-derive fires; this one gates a *label reflow* and is compared every tick. Value: `n:<window_name>` for a manual window (`@window_manual_name 1`, `automatic-rename` off — the typed name is the label), else `p:<active pane path>`. On mismatch `tmux-update-icons` writes the memo (direct argv, no `-q`: a path may hold a `'`) and sets `sess_need_reflow` for the session, so a plain `cd` and a typed rename refresh `@window_label_short`, the tabs and `window_name`. It exists because reconcile `--cwd-move` exits without a reflow for a non-git cwd, so a `cd` out of a repo (or between plain dirs) never reached the tabs. Keyed on the active pane's path (what reflow labels from, via `#{pane_current_path}` in its `list-windows` format), unlike the first-non-floating-pane cwd-move gate: a `cd` in a non-active split does not refresh the label, and a `prefix + o` between panes in different directories therefore costs one reflow; the `n:` key uses the pipe-sanitized `window_name` (`a|b` and `a b` collide, harmless); mirror (`@bridge_win`) and poisoned-row windows are skipped. The path/`n:` field rides the `list-panes` row ahead of `pane_active`/`window_active` with `@window_cwd_seen`, for the same `|` canary reason; `window_name` itself is `s/[|]/ /`-wrapped after it. Cost: one reflow per `cd`, plus one extra reflow per session the first time a window has no memo (a fresh server, or an upgrade onto windows stamped before this existed). A `cd` into another repo can fire this reflow ahead of the reconciler's stamps; the reconciler's own forced reflow follows and settles the end state.
