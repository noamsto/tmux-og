# Group crew windows by repo, label the dispatcher window `S` (#1486)

Goal: in a session holding a dispatcher window (`@window_dispatcher_role`, pinned first by #1470), keep windows with a repo contiguous per repo, and show `S` for the dispatcher and 1, 2, 3… for the rest, with `prefix + <digit>` matching the display.

## Decisions

- **Order key.** Dispatcher first (existing pin). Then groups in *first-seen* order: walk the current window order; a window's group key is its repo (`@crew_repo`, or the basename of `@bridge_repo` for a `@bridge_win`/`@bridge_placed` mirror); a repo-less window is its own group. Groups are emitted at the position of their first member, members in current relative order. First-seen (not alphabetical) because a new window never makes a settled group jump, repo-less windows keep their relative place, and the sort is a no-op on an already-grouped session (idempotent, no churn/loops).
- **Mechanism.** New `scripts/tmux-group-windows.sh <session_id>` (own lock): computes the desired id order and applies it with `swap-window -d -s <@id> -t <@id>` by window id (never index), re-listing after each pass; no-op unless the session has a stamped non-mirror dispatcher window already first; `@og_pin_dispatcher off` opts out. `tmux-pin-dispatcher` keeps only pin + the `@og_disp_session` stamp, so the existing test "an unchanged role does not request another pin" (`tests/update-icons-dispatcher.bats`) stays valid.
- **Trigger.** `@crew_repo` is stamped *after* `new-window`, so window hooks fire too early. Driven by (a) the existing gated `[50]` hooks (unchanged gate), and (b) `tmux-update-icons`' 5s client-independent sweep, which now also runs `tmux-group-windows` (new `GROUP_BIN` placeholder, separate from `PIN_BIN`, documented in the script comment) for every session that has a stamped dispatcher window (one `list-windows` per dispatcher session per 5s, none elsewhere). Never `status-format`.
- **`S` + numbering.** The script stamps session option `@og_disp_session 1` on a session that has a dispatcher window (unsets it when none). Window formats show `#{?@window_dispatcher_role,S,#{?@og_disp_session,#{e|-:#{window_index},#{base-index}},#{window_index}}}` in place of `#{window_index}` (display only; `range=window|#{window_index}` click targets keep the real index). The dispatcher stays at `base-index` (1) because `renumber-windows` is on, so an index-0 slot cannot survive `move-window -r`.
- **Keys.** `prefix + 1..9` is rebound in the config: in a session with a dispatcher window, `N` selects `:N+1` (so displayed N); otherwise stock `:=N`. `prefix + 0` stays stock. Assumes `base-index 1` (set by this config).
- **Dispatch-side.** None needed: `@crew_repo` arriving late is handled by the sweep trigger.

## Steps

1. `scripts/tmux-pin-dispatcher.sh`: `@og_disp_session` stamp/unstamp (also unstamp on the `@og_pin_dispatcher off` path). New `scripts/tmux-group-windows.sh` (wire into flake/generator paths like pin-dispatcher). Extend the `window-unlinked[50]` gate (template + `tmux.conf.reference.nix`) to also fire when `@og_disp_session` is set but no dispatcher window remains.
2. `scripts/tmux-update-icons.sh`: run `$PIN_BIN` for each session with a stamped dispatcher window on the sweep.
3. Label fragment at every index display site: `config/tmux.conf.tmpl` status-format[1] and `tmux.conf.reference.nix` mirror; `generator/render/sidebar.go` `idxSeg` + reference.nix `sideStatusRow`/pieces + golden testdata; `scripts/tmux-reflow-windows.sh` `IDX`, `FOLD_IDX`, `FOLD_CUR`.
4. Digit binds `bind N if -F '#{@og_disp_session}' { select-window -t :<N+1> } { select-window -t :=N }` for N=1..9 (9 → index 10; S has no digit key, reached with prefix+1's neighbour/`prefix+n/p`; `0` stays stock) in `config/tmux.conf.tmpl` + reference.nix.
5. Tests: extend `tests/pin-dispatcher.bats` (real config, scratch server): grouping by repo incl. first-seen order, mirrors via `@bridge_repo`, repo-less windows stay put, idempotent, opt-out, `@og_disp_session` stamp/unstamp; label expansion `S`/1..n; digit-bind selection. Go golden/test updates in `generator/render`.
6. Docs: `docs/agents/status-bar.md`, `scripts.md`, `performance.md`.
Also: record picker/menus index displays as out of scope (they show raw tmux indexes); reflow IDX needs the nested `#{p${idx_width}:#{?…}}` form, asserted in a bats line.
7. PR body: before/after `list-windows` from a scratch server reproducing the task table, and a captured expanded status line showing `S` + 1..n.
8. Gate: `nix build .#default`, `nix flake check`, `nix build .#lint --accept-flake-config`.

## Relation to multi-host P3

`docs/superpowers/plans/2026-11-18-multi-host-projects.md` P3 (host-grouped tab ordering, opt-in) is not built. `tmux-group-windows` is the single ordering pass: P3 should add its host key (local first, then `configuredHosts` order, gated by `@og_project_group_hosts`) as an outer key ahead of the repo key in `scan()`, not a second reorderer. The `if -F` gate and the first-seen group order carry over unchanged.
