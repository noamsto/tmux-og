# window-unlinked hooks act on the session that lost the window (#1510, refs #1514)

## Context

Inside `window-unlinked`, `#{session_name}`/`#{session_id}` and the `#{W:}`
window loop resolve to tmux's fallback ("best") session, while `#{hook_session}`
and `#{hook_session_name}` name the session that lost the window (measured in
#1510). Two hooks in `config/tmux.conf.tmpl` use the fallback:

- `window-unlinked[0]`: `tmux-reflow-windows #{qs:session_name} #{q:client_width}`
  reflows some other session (its gate already reads `#{hook_session}`).
- `window-unlinked[50]`: the pin gate loops `#{W:}` over the fallback session and
  forks `tmux-pin-dispatcher #{q:session_id}` for it. Closing a window in session
  A therefore pins/stamps/unstamps session B, and A's `@og_disp_session` stamp can
  outlive its dispatcher window.

#1514 (attached client jumps window when a worker window is killed) did NOT
reproduce on a private `-L` server with the real generated config (PTY client on
the dispatcher window, base-index 1, renumber on, repo-grouped workers, a second
session, kills by id from the dispatcher pane, every position, bursts). The
dispatcher accepted shipping the #1510 fix as the verifiable part; the PR says
`Closes #1510`, `Refs #1514`, states AC3 unmet, and records two leads: the
owner's live server still runs an older ungated `window-unlinked[0]`, and the
external tmux-remux `window-unlinked[99]` hooks.

## Files

- `tests/pin-dispatcher.bats`: new red-on-main test, two sessions, kill a
  session's dispatcher window, its `@og_disp_session` stamp clears (the other
  session keeps its stamp).
- `config/tmux.conf.tmpl`: `window-unlinked[0]` and `[50]` read the hook session.
- `config/tmux.conf.reference.nix`: byte-identical mirror of the same two lines
  and of their comments (`tmux-conf-extraction-assertions` diffs the whole
  generated conf, comments included, against it).
- `flake.nix`: `projects-view-conf-assertions` also pins that both
  `window-unlinked` lines use `hook_session`/`hook_session_name` and not
  `session_name`/`session_id`.
- `docs/agents/performance.md`, `docs/agents/scripts.md`,
  `docs/agents/projects.md`: gate text.

## Steps

- [ ] **Step 1: red test.** In `tests/pin-dispatcher.bats` add a test "closing a
  dispatcher window clears its own session's stamp, not the fallback's": start
  `main` via `start`, wait stamped; create session `other` after it (so `other`
  is the fallback), `tm set-option -p` `@crew_role super` on its first window,
  wait both sessions' `@og_disp_session` set; add a worker to `main`; kill
  `main`'s dispatcher; `wait_for 10` `main`'s stamp unset, and assert `other`'s
  stamp still set. Run against unmodified main: `nix build
  .#checks.x86_64-linux.pin-dispatcher-tests --accept-flake-config` (or `bats` with `TMUX_BIN=$(nix build .#default --print-out-paths)/bin/tmux/..`); expected
  FAIL on the stamp assertion (stamp stays `1`).
- [ ] **Step 2: fix `[50]`.** In `config/tmux.conf.tmpl` wrap the gate in
  `#{S:#{?#{==:#{session_id},#{hook_session}},<existing gate>,}}` (the pattern
  `[0]` already uses) and pass `#{q:hook_session}` to `tmux-pin-dispatcher`.
  Leave the `after-new-window`/`window-linked`/`after-swap-window` pins alone:
  their context is the right session.
- [ ] **Step 3: fix `[0]`.** `tmux-reflow-windows #{qs:hook_session_name}
  #{q:client_width}`: only the session name changes; the width argument stays.
  Review round 1 added: the `[0]` gate is now true only for a live, non-held hook
  session (`#{S:#{?#{==:#{session_id},#{hook_session}},#{?#{||:#{@og_view_batch},#{@og_project_hold}},,1},}}`,
  no `!:`), so a destroyed session forks nothing; `tmux-reflow-windows` appends
  `:` to every session name (a bare name is resolved against the job's current
  session as a pane/window target before it is tried as a session, so session `1`
  or `dev` hit a window of the attached session) and keys the lock and
  debounce files on the bare name; the regression test lives in
  `tests/project-view-hooks.bats`, and the `projects-view-conf-assertions` terms
  are exact spellings (`hook_session` is a prefix of `hook_session_name`).
  A reflow regression test through a real PTY client was tried and dropped: with
  a client attached to the losing session tmux picks that session as the
  fallback, so `#{session_name}` already equals `#{hook_session_name}`, and a
  client-less session cannot reflow (`skip_empty_width`). The conf assertion
  (Step 5) pins the text instead.
- [ ] **Step 4: mirror.** Apply the same two edits to
  `config/tmux.conf.reference.nix` (lines ~1524, ~1921) in the nix interpolation
  form (`${script.tmux-reflow-windows}/bin/...`), and change the comments beside
  them identically in both files (`tmux.conf.tmpl` ~566 and ~955, the reference
  ~1522 and ~1918), so the extraction check stays byte-identical.
- [ ] **Step 5: conf assertion.** In `flake.nix` `projects-view-conf-assertions`
  extend the `window-unlinked` `has` call for `[0]` with `hook_session_name`, and
  assert neither the `[0]` nor the `[50]` line contains `#{qs:session_name}` /
  `#{q:session_id}`; add a `window-unlinked[50]` `has` for `hook_session`.
- [ ] **Step 6: docs.** `docs/agents/performance.md` (window-unlinked[50] gate
  paragraph) and `docs/agents/scripts.md` (`tmux-pin-dispatcher`,
  `tmux-reflow-windows` rows): record that the unlinked hooks read
  `#{hook_session}`/`#{hook_session_name}` and why (fallback session);
  `docs/agents/projects.md` (index-0 reflow gate) notes the reflow targets
  `#{hook_session_name}`.
- [ ] **Step 7: green.** Re-run the pin-dispatcher test (green), then
  `nix build .#checks.x86_64-linux.pin-dispatcher-tests`,
  `project-view-hooks-tests`, `projects-view-conf-assertions`, and the
  extraction check that diffs `tmux.conf.tmpl` against the reference
  (`nix flake check --no-build --accept-flake-config` evaluates all).

## Acceptance

- AC1 `nix build .#lint --accept-flake-config`: Step 7 command.
- AC2 `nix flake check --no-build --accept-flake-config`: Step 7 command.
- AC3 (#1514 repro): NOT met; no red test exists for the jump. Evidence of the
  non-repro is in the PR body; the red-on-main test is the #1510 one (Step 1
  fails on origin/main, passes on the branch; the PR names both runs).
