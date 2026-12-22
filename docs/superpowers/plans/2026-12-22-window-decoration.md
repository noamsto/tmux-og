# PLAN: decorate windows without agent options (#1569)

## Inventory (today, no agent options)
Labels (reflow, `build_window_label`): issue id+title, else feature branch, else AI name/task, else
`${pane_path##*/}`. PR badge when enrich stamped `@pr_*`. Tabs, grid, sidebar and
`automatic-rename-format` all render `@window_label_*` + `@window_icon_display`.
Icons (`tmux-update-icons` + `build_proc_icons`): mapped process names only. Shell icons are "" and
`fish` is unmapped with fallback "" .
Gaps:
1. plain shell in a dir: no icon.
2. git / GitHub checkout on main: no icon, identical to a plain dir.
3. unmapped long-running process (irb, ld, sleep, less, mosh): no icon.
4. process icons have no colour (only the agent state glyph does).
5. label is the user name in $HOME and empty at `/`.
6. mirror windows: procs come from @bridge_proc (ok); folder context is remote and unknown (left as is).

## Approaches
A (chosen): `tmux-update-icons` (already batched, already has pane command + path) stamps the
decorated icon; format strings unchanged. No new fork, no network.
B: nested `#{?#{==:#{pane_current_command},...}}` chains in the formats. Rejected: cost per redraw
(sidebar 100 ms budget), three duplicated format sites, cannot detect a git/GitHub checkout.

## Design (only for windows with no agent: has_agent empty AND no claude state/standby)
- Process icons get a kind colour: editor=green(H_D), remote=sky(H_K), build=yellow(H_DN),
  repl=teal(H_P), vcs=peach(H_W). Names without a kind stay uncoloured.
- Non-shell process with no icon: generic cog glyph, dim (H_I).
- No icon at all (shells only), local window: context glyph from the first non-floating pane path:
  folder (dim) / git branch (peach) / GitHub (lavender, origin url contains github.com).
  Detection is pure bash: walk up for `.git`, follow `gitdir:`/`commondir`, read `config`;
  cached per path within a tick.
- New `@window_icon_name`: same as display but without kind colours, used by
  `automatic-rename-format`, so `window_name` (menus, pickers, mirrors) gains no new `#[..]` codes.
  Agent windows: identical to today.
- Label: `$HOME` -> `~`, `/` -> `/`.

## Files
scripts/lib-icons.sh (kind table, `decorate_window_icons`, `folder_context`), scripts/tmux-update-icons.sh,
scripts/lib-enrich.sh, config/tmux.conf.tmpl + config/tmux.conf.reference.nix (rename format),
flake.nix (new check), tests/window-decoration.bats (new), tests/enrich.bats,
tests/update-icons-all-windows.bats (shell windows now have a context icon), docs/agents/status-bar.md,
docs/superpowers/plans/2026-12-22-window-decoration.md (copy of this plan).

## Tests
window-decoration.bats on a private server: plain dir, git repo (plus GitHub origin, linked worktree),
non-shell process window (mapped-kind and unmapped), agent window unchanged, window_name carries no
colour code. enrich.bats: `~` and `/`. Then `nix flake check -L`, `nix build .#lint`.

## Notes
Sidebar: a window with identity (issue/PR) now also has a status item, so its card is 3 rows
(same as with nvim today). Picker (Go) icons unchanged.

## Revision 1 (plan-critic)
- Kinds (all other names uncoloured, `sleep` included):
  editor: vi vim nvim emacs hx lvim nano
  remote: ssh scp mosh mosh-client
  build: cargo make gmake just cmake ninja gradle bazel gcc rustc nix nh
  repl: python python3 Python node irb ipython ghci iex lua ruby deno psql mysql sqlite sqlite3 redis mongo
  vcs: git gh lazygit lazyjj gitui jj tig
- Glyphs (all PUA, 1 cell): cog U+F013 nf-fa-cog, folder U+F07B nf-fa-folder,
  git U+E725 nf-dev-git_branch, GitHub U+F09B nf-fa-github.
- Shell predicate (after `.x-wrapped` unwrap): own list `sh bash dash zsh fish nu tcsh csh ksh mksh`;
  `SHELL_CMDS` (runner resolution) untouched.
- Mirror windows (@bridge_win) are excluded from all decoration: daemon-owned, and whether the
  remote window runs an agent is unknown here.
- @window_icon_name is change-gated: read back in the batched list-panes row before pane_pid/@window_task.
- Extra files: tests/runner-child-wiring.bats (style-strip `display_of`), docs/agents/scripts.md,
  update-icons header comment, .github/check-weights.json if needed; flake check uses
  testsSrc/scriptsSrc with git, gnused, bash.
- update-icons-all-windows.bats: compare style-stripped widths/values (lines ~135-190).
- `$HOME` -> `~` only when HOME is non-empty; enrich.bats covers empty HOME.
- Step: before/after renderings. Private server (own TMUX_TMPDIR/CLAUDE_STATUS_DIR/XDG_DATA_HOME,
  `-L probe`), same fixtures (plain dir, git repo, GitHub checkout with PR, nvim/ssh/build/REPL,
  unmapped process) run against base scripts (from `git show <base>:`) and branch scripts.

## After review
- The folder probe is memoised in `@window_ctx` (keyed `@branch:path`) and runs under `timeout 2`;
  its reads are capped and stop at a NUL, replacing the per-tick walk and in-process cache above.
