# PR tmux options (`@pr_*`)

Reference for the `@pr_*` tmux options the PR enrichment poller writes and the
displays read. The behaviour (polling cadence, caching, fork and head rules)
lives in [enrichment.md](enrichment.md); this file is the interface: each
option, its values, who writes it and who reads it.

Inventory: `git grep -n -o -E '@pr_[a-z_]+' -- ':!*_test.go' ':!tests/*'`. Line
numbers are `path:line` as of this revision; `git grep -n '@pr_<name>'` is the
source of truth.

## Conventions

- **Reading.** A window option: `tmux show-options -wqv -t <window> @pr_<name>`.
- **Writing.** Only the poller (`picker/prenrich`) and the reconcile script
  write window options. Displays, keybinds and pickers only read them.
- **Clearing.** The poller stamps `none` as the number of a window with no PR
  (its `prValues{number: "none"}`) and writes empty strings for absent flags.
  `tmux-reconcile-window` unsets the whole window set (`-wu`) when a window
  moves to another repo, or when `@pr_branch` is stale — the same-worktree `git
  checkout`/`git switch` case (no `cd`): the 1s `#137` poll in
  `tmux-update-icons.sh` may already have rewritten `@branch` to the new
  branch before reconcile runs, so a bare `@branch` comparison alone would skip
  the clear and the stale `@pr_branch` is the real trigger. Once `@pr_branch`
  already names the new branch, reconcile exits early and the poller's refetch
  is what replaces the badge. Readers treat unset and empty alike.
- **Branch tag.** `@pr_branch` records which branch the other values describe.
  `tmux-reconcile-window` reads it to detect a stale set and clear it; it is
  written and cleared so the record is there when a reader needs it.
- **Mirror windows.** A `@bridge_win` mirror is daemon-owned. Local writers skip
  it; the remote values reach the local side as `@bridge_pr_*` (see
  [bridge-shipped-state.md](bridge-shipped-state.md)).

## Window state

Values come from `gh pr` JSON fields (the `Source` column) through
`picker/prenrich/apply.go` `writePROptions`, which writes them at lines 119–132.
A field is lower-cased where the table says so.

| Option | Value | Example | Writer | Readers | Source |
| --- | --- | --- | --- | --- | --- |
| `@pr_number` | PR number, or `none` when the window has no PR | `123` | `picker/prenrich/apply.go:119` | `scripts/tmux-reflow-windows.sh:217` (`FMT`, builds `@window_pr_num`); `picker/prenrich/pass.go:16` (list format); `picker/prenrich/pass.go:19` (glyph reread); `picker/main.go:514` (`windowsFormat`, via the picker); `picker/remotebridge/daemon/windowlabels.go:43` (`@bridge_pr_number`); `picker/enrichcard/options.go:65`; `scripts/lib-enrich.sh:201` (`build_window_label`) | `number` |
| `@pr_title` | PR title, sanitized (`sanitizeTitle`, a copy of `sanitize_title`) | `Add the reference table` | `apply.go:120` | `picker/enrichcard/options.go:67`; `picker/remotebridge/daemon/windowlabels.go:45` (`@bridge_pr_title`) | `title` |
| `@pr_state` | `open`, `merged`, `closed`, or empty | `open` | `apply.go:121` | `picker/main.go:105` and `:514`; `scripts/tmux-reflow-windows.sh:824` (the `bopt` loop, PR colour and `PRNUM`); `picker/remotebridge/daemon/windowlabels.go:43`; `picker/enrichcard/options.go:69`; `picker/prenrich/pass.go:17`; `apply.go` `prevSnapshotFormat` | `state`, lower-cased |
| `@pr_check_state` | Rollup verdict: `success`, `failure`, `pending`, `none` | `pending` | `apply.go:122` | `picker/main.go:106` and `:514`; `scripts/tmux-reflow-windows.sh:824` (PR colour); `picker/remotebridge/daemon/windowlabels.go:43`; `picker/enrichcard/options.go:71`; `picker/prenrich/pass.go:17` | `statusCheckRollup`, collapsed by `collapseRollup` (`picker/prenrich/rollup.go:27`); forced to `pending` on a stale or settling head (`apply.go:58–63`) |
| `@pr_url` | Full PR URL, used by the checkout-gone refresh | `https://github.com/o/r/pull/123` | `apply.go:123` | `picker/prenrich/main.go:88` (`show-options -wqv @pr_url`); `picker/prenrich/pass.go:16` (listed in `#{s/[|]/ /:@pr_url}`); `picker/remotebridge/daemon/windowlabels.go:44`; `picker/remotebridge/daemon/ctl.go:1088` (`enrich-refresh` reads the window's URL); `picker/enrichcard/options.go:73` | `url` |
| `@pr_mergeable` | `mergeable`, `conflicting`, `unknown`, or empty; `conflicting` renders the badge red | `conflicting` | `apply.go:124` | `picker/main.go:107` and `:514`; `scripts/tmux-reflow-windows.sh:824` (PR colour); `picker/remotebridge/daemon/windowlabels.go:43`; `picker/enrichcard/options.go:75` | `mergeable`, lower-cased |
| `@pr_draft` | `1` for a draft PR, empty otherwise | `1` | `apply.go:125` | `picker/enrichcard/options.go:77`; `picker/remotebridge/daemon/windowlabels.go:44`; `picker/enrichcard/model.go:152` (`enrichstate.Draft`); `picker/prenrich/pass.go:17` | `isDraft` |
| `@pr_review` | `approved`, `changes_requested`, `review_required`, or empty | `approved` | `apply.go:126` | `picker/main.go:108` and `:514`; `scripts/tmux-reflow-windows.sh:824` and `:856` (`PRNUM` colour); `picker/remotebridge/daemon/windowlabels.go:46`; `picker/enrichcard/options.go:79` | `reviewDecision`, lower-cased |
| `@pr_auto_merge` | `1` when auto-merge is armed, empty otherwise | `1` | `apply.go:127` | `picker/main.go:109` and `:514`; `scripts/tmux-reflow-windows.sh:824` and `:856` (underline); `picker/remotebridge/daemon/windowlabels.go:46`; `picker/enrichcard/options.go:81` | `autoMergeRequest` (non-null → `1`, `apply.go:54`) |
| `@pr_check_progress` | `done/total` of the checks still running, e.g. `1/3`; empty when settled | `1/3` | `apply.go:128` | `picker/remotebridge/daemon/windowlabels.go:46`; `picker/enrichcard/options.go:83`; `picker/prenrich/pass.go:17` | from `collapseRollup` |
| `@pr_glyph` | Badge glyph (draft marker, state glyph or progress pie), composed by `enrichstate.Glyph`; empty when `@pr_number` is `none` | nerd-font glyph | `apply.go:129` (`prGlyph`); `picker/prenrich/pass.go:469` (`glyphSync` rewrites a stale value) | `scripts/tmux-reflow-windows.sh:217` (`FMT` → `@window_pr_glyph`); `picker/prenrich/pass.go:19` (glyph reread) | computed, not a gh field |
| `@pr_branch` | The `@branch` value the other options describe | `feat/1302-…` | `apply.go:132` | `scripts/tmux-reconcile-window.sh:58` (stale-set detection); `tests/reconcile.bats` | `branch` |

Notes on the table:

- `@pr_glyph` is the only option the poller composes rather than copies.
  `tmux-reflow-windows` builds `@window_pr_glyph` from it and `@pr_number`
  alone, so a change to the glyph needs the next full pass before the bar shows
  it (see [enrichment.md](enrichment.md), `@pr_glyph`).
- `picker/prenrich/apply.go` `prevSnapshotFormat` (`:109`) reads the
  badge-driving options back before writing, so the reflow runs only when the
  badge changed (`:136`). Adding a badge option means adding it there too.

## Configuration

These are not tmux options. They are Nix build-time substitutions that
`mkScriptEnrich` (`config/tmux.conf.nix`) fills into `scripts/tmux-pr-enrich.sh`
and `scripts/tmux-issue-stamp.sh` when the store scripts are built. The value
is therefore fixed in the built store file; changing it means rebuilding.

| Placeholder | Default | Set by | Used by |
| --- | --- | --- | --- |
| `@pr_refresh_seconds@` | `120`, clamped 10–300 | `programs.tmux-og.enrich.prRefreshSeconds` (`modules/home-manager.nix:672`, passed at `:175`) | `scripts/tmux-pr-enrich.sh:13` as `--refresh-seconds` |
| `@pr_check_refresh_seconds@` | `300`, clamped 10–300 | `programs.tmux-og.enrich.prCheckRefreshSeconds` (`modules/home-manager.nix:682`, passed at `:176`) | `scripts/tmux-pr-enrich.sh:14` as `--check-refresh-seconds` |
| `@pr_enrich_bin@` | the `tmux-pr-enrich-go` store binary | `config/tmux.conf.nix` `mkScriptEnrich` (`:430`) | `scripts/tmux-pr-enrich.sh:12` (`exec`) |
| `@pr_enrich@` | the `tmux-pr-enrich` store script | `config/tmux.conf.nix` `mkScriptEnrich` (`:426`) | `scripts/tmux-issue-stamp.sh:185`, `:238` (`--force` kick on a resolved id) |

The `tests/helper.bash` substitutions (`:111–114`) pin the same placeholders to
test values.

## Not listed

- `@pr_check_icon` and `@pr_color` appear only in the implementation plan
  `docs/superpowers/plans/2026-06-01-pr-window-enrichment.md` as fallback
  names, never in code. They are not options.
