# og dispatcher (`picker/ogcli`)

`og <noun> [<verb>] [args...]` resolves to an absolute target and execs it with
the remaining argv untouched (#1111, replacing `scripts/og.sh`). The verb table
stays `ogVerbSpec` in `config/tmux.conf.nix`; the binary reads it at runtime.

- **Table file:** `mkOg` writes `share/og/table.json`, a JSON array in display
  order (`builtins.attrNames` order) of `{verb, target, summary, model?}`.
  Unknown JSON fields are rejected. The binary finds it at
  `filepath.EvalSymlinks(os.Executable())/../share/og/table.json`, which is why
  `bin/og` is a *copy* of `og-dispatch`, never a symlink (a link would resolve
  back into the `og-dispatch` derivation, which has no table).
- **`mkOg` stays a function over a table**, so the stub instances in the flake
  checks cost an `install`, not a Go build.
- **`model`:** optional name of a Go-backed verb, looked up in
  `picker/ogcli/models.go` (`remote-open` and `project` today). kong parses that
  verb's flags for completion and a hand-written `--help` text that states the
  target's real grammar. kong never validates the argv: anything but a sole
  `--help`/`-h` is exec'd raw. For `remote-open`, `remoteopen.ParseArgs` is the
  only validator (it is strictly positional: `--into` is argument 3, no
  `--into=value`, and dash-leading host/session names are legal) and exit codes
  are the launcher's; a test pins each declared flag as a literal token in an
  argv `ParseArgs` accepts. For `project`, `og-project-bin` itself is the
  validator. A model on a verb that also has subverbs, or an unknown model, fails
  table load. `project` is a help-only model: `og` intercepts a sole
  `--help`/`-h` and never runs the target, so without a model `og project
  --help` would print only the summary and the target path, not
  og-project-bin's usage (P0 finding 7). Its struct declares no flags, only one
  `arg:"" optional:"" passthrough:""` positional: a model replaces the verb's
  passthrough leaf, and without that positional completion would reject
  `og project status`. It is one verb with no `project x` entries, and
  `og project status --help` reaches the binary raw. The model's help is
  `project.Usage` (`picker/project/usage.go`), shared with the binary.
- **Hand resolver:** the longest-match resolver is a 1:1 port of `og.sh`
  because kong cannot express a node with both positional args and subcommands,
  which `status`/`notify` need (`status --flag` is the bare verb, `status x`
  its subverb). kong supplies the model for flags and completion only.
- **Separate derivation, leak guard:** `ogDispatchBin` is
  `goTools.overrideAttrs` building only `ogcli/cmd/og`, never part of
  `go-tools`: `go-tools` feeds `picker-generate` and `wrapperBinPkgs`, so a
  binary added there would land on the tmux server's PATH.
  `og-dispatch-binary-assertions` fails if `og-dispatch` is linked into
  `wrapperBinDir` or named in the generated conf (with a `find -lname` positive
  control). `picker/default.nix` changes only `vendorHash` for this.
- **Completions:** fish is a *static* script from `og completion fish` (nouns
  with summaries, "N subcommands" for subverb-only nouns, subverbs gated by
  `commandline -opc`, one `-l` line per flag of a Go-backed verb gated on the
  verb being typed, files past the verb). Static keeps every description, which
  a `COMP_LINE` hook would drop. bash/zsh are `jotaen/kong-completion`
  (`og completion bash|zsh -c`), dynamic and names only.
- **`completion` is hidden:** absent from `og help`, noun help and
  `ogVerbSpec`; `ogcli.Main` intercepts a literal first argument `completion`
  before `Resolve`, and table load refuses a verb whose first word is
  `completion`.
- **Contract pinned by `og-dispatch-assertions`:** help shape (`  %-22s %s`,
  blank line between nouns), `<verb> --help` last line is the target, the
  two-line `unknown command` on stderr with exit 2, raw passthrough
  (`--flag`, `--`, `""`). Edit that check only to change the contract.
- **Not Go-backed yet:** `init`/`doctor`/`generate` (separate Go module) and the
  bash verbs.

## `og focus` (#1442)

`og focus <repo> [<branch|pr:N>]` is a target-shaped verb over `og-focus-bin`
(`picker/focus`, `picker/focus/cmd/focus`; `model = "focus"` for completion and
`focus.Usage`). The binary is the sole argv validator. Ladder, after `<repo>`
resolves to a checkout (absolute git path, `host/owner/repo` exact, `owner/repo`
or a bare name as a case-insensitive Key suffix; ambiguity lists the matches;
none → `og focus: <repo> is not checked out on this host`, from
`project.ReadCache(LocalHost)` `Snapshot.RepoPath`; no snapshot at all → `no
project snapshot on this host for <repo> (run og project refresh, …)`. An
absolute path counts only when its `.git` is a directory: a linked worktree
(`.git` file) is refused with a pointer to the main checkout). A ref starting
with `-` fails up front (`invalid ref`; no `--`, wt reads it as execute-args),
and `$TMUX` unset fails for every ref before wt runs:

1. A branch (not `pr:N`, which skips this) with a live worker: `crew where
   <branch>` run in the checkout; only a line ending `jump: ! tmux switch-client
   -t %N` counts, and the pane must still be live. A ` [host h]` suffix counts
   only when that pane is host h's local mirror (`@bridge_win` set and
   `@bridge_host` == h and `@bridge_crew_branch` == the focused branch);
   otherwise `og focus: <branch> runs on host h with no
   local mirror window`, with no wt fallthrough. Focused by id; never `send-keys`.
2. Else `wt -C <checkout> switch --no-cd <ref>` with `CLAUDECODE`,
   `CURSOR_AGENT` and `PI_CODING_AGENT` removed, because the worktrunk hook
   skips agent environments and an explicit focus must still be placed.
3. No ref: find or create the project session and switch to it.

`og-focus-bin place --repo R --worktree W --pane %N` is what the worktrunk
`post-switch` hook calls on its no-match branch (`R` = `{{ primary_worktree_path }}`):
the project session is the one whose `session_path` (symlinks resolved) is `R`
and that carries no `@og_project_leaf` (leaf sessions are skipped);
none → `new-session -d` on `R`, named after the basename with `.`/`:` → `_` and
`-2`, `-3` on a collision with a different-path session. Prints `placed` after
opening the window there (a failed `switch-client` is ignored: the window exists;
a session just created for `W == R`, e.g. `wt switch main`, gets no second window),
`here` when the caller's pane is already in a session rooted at `R` (checked
before any session is created; likewise `here` when `list-clients -t` the
caller's session shows no non-control client, i.e. none attached (a detached
session keeps its window) or only a remote-bridge mirror client, so the window
opens where the mirror shows it; `switch-client` targets the newest non-control
client by `-c`; the hook then runs its takeover/new-window logic
in place), and fails with no stdout otherwise
(the hook falls back to the in-session logic). A lost `new-session` race re-lists
once and reuses the winner. `#` is doubled in the session name and every `-c`
path, since tmux format-expands them. The `[post-remove]` hook searches every
session (`list-windows -a`) and kills by window id. Tests: `picker/focus` (fake runner)
and `tests/og-focus-place.bats` on a private tmux server.
