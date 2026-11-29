# Install the Codex and Cursor status hooks through hookyard (#1316)

## Mechanism today

`modules/home-manager.nix` writes tmux-og's hooks into two files it does not own:
`provisionCodexStatusHooks` / `provisionCodexResumeHook` append `[[hooks.*]]` blocks to
`~/.codex/config.toml`; `provisionCursorStatusHooks` / `provisionCursorResumeHook` run
`scripts/cursor-hooks-install.sh` and `scripts/cursor-relaunch-hooks-install.sh` (jq upserts into
`~/.cursor/hooks.json`) on every switch. hookyard (already a flake input; pi goes through it) now owns
those two files, so both writers would double-fire beside hookyard's rows.

## Design

Contribute one checked-in manifest, `hookyard-agents.json`, to `programs.hookyard.manifests`, only when
hookyard's module is imported (`options ? programs && options.programs ? hookyard`; aeye#426 pattern).
The existing `hookyard.json` (pi) stays out of that list: pi keeps its build-time bridge
(`pi-hookyard-plugin`, `provisionPiHookyardPlugin`), and contributing it would install a second bridge.

Handlers (execs are placeholders in the checked-in file, rewritten to store paths by `pkgs.writeText` in
the module, tmux-remux#229 pattern). Engine-scoped events force one handler per engine:

| id | engines | events | exec |
|---|---|---|---|
| `tmux-og.codex-status` | codex | `session_start`, `prompt_submit`, `pre_tool`, `post_tool`, `pre_compact`, `turn_end`, `codex:PermissionRequest`, `codex:PostCompact` | status shim |
| `tmux-og.cursor-status` | cursor | the six canonical events, `cursor:postToolUseFailure`, `cursor:subagentStart` | status shim |
| `tmux-og.codex-relaunch` | codex | `session_start` | codex relaunch shim |
| `tmux-og.cursor-relaunch` | cursor | `session_start`, `prompt_submit` | cursor relaunch shim |

All verdict lane (`pre_tool` is a guard event, so `fire_and_forget` is refused there), `timeout_ms: 4000`,
no stdout (a verdict-lane handler printing nothing allows).

Shims (module-level `pkgs.writeShellScript`, so store paths are fixed at build):
- status: `TMUX_OG_CSU=<claude-status-update> TMUX_OG_JQ=<jq> exec agent-status-hook`. New
  `scripts/agent-status-hook.sh` reads the hookyard envelope on stdin and maps
  `(engine, native_event)` to `claude-status-update` args exactly as the old tables did
  (Codex: SessionStart `cleanup`+`idle` only when `.native.source` is absent or `startup|resume`,
  UserPromptSubmit `processing --force`, Pre/PostToolUse `processing`, PermissionRequest `waiting`,
  Stop `done`, PreCompact `compacting`, PostCompact `processing`; Cursor: sessionStart `cleanup`+`idle`,
  beforeSubmitPrompt `processing --force`, preToolUse/postToolUse/postToolUseFailure/subagentStart
  `processing`, preCompact `compacting`, stop `done`). Always exit 0, stdout and stderr silent.
- relaunch: `jq -c '.native // .' | codex-relaunch-stamp` (and `cursor-relaunch-stamp`), unwrapping the
  `.native` field as aeye does. The stamp scripts and their bats stay unchanged.

Options: `codexStatus.enable`, `cursorStatus.enable`, `persist.resumeCodex`, `persist.resumeCursor` stay,
as they now select which handlers join the manifest (none existed only for the writers, so no
`mkRemovedOptionModule` applies). Their option docs are rewritten. The `agentIntegration` assertions for
codex/cursor go: the shim references `claude-status-update` by store path and the rebuild-stable path
now belongs to hookyard's router symlink. A `warnings` entry fires when any of the four is on and
hookyard's module is absent or `programs.hookyard.enable` is false.

## Legacy cleanup

`scripts/agent-legacy-hooks-remove.sh` (a store binary, in `home.packages` when any of the four options is
on and hookyard is present) removes exactly tmux-og's own entries:
- `~/.cursor/hooks.json` (or `--cursor-hooks <file>`): jq drops entries whose `.command` contains
  `/bin/cursor-status-hook` or `/bin/cursor-relaunch-stamp`; every other entry (aeye, user, hookyard's)
  is untouched. Refuses a symlink, malformed JSON or a non-object `.hooks`.
- `~/.codex/config.toml` (or `--codex-config <file>`): for each `# tmux-og-managed: codex status-line hooks`
  and `# tmux-og-managed: codex resume-on-restore SessionStart hook` marker (plus the `lazytmux-managed`
  spellings), re-render the exact block the old installer wrote (command path taken from the block's first
  `command =` line) and delete it only when the file text matches byte-for-byte, with the one leading blank
  line. Anything else (hand-edited block, stale `[[hooks.Notification]]` variant, symlink, extra content
  attached) is refused with "remove it by hand", exit 1 for that file, never a partial edit.
- Prints one line per file; absent file or no marker is a no-op, exit 0.

An activation step `removeLegacyAgentHooks` (after `writeBoundary`) runs it, a refusal only warns. Non-Nix
users run `agent-legacy-hooks-remove` from the README. Registered in `config/tmux.conf.nix` (script list and
`og` table, replacing the three removed entries and `cursor-status-hook`).

## Steps

1. Scripts and tests: add `scripts/agent-status-hook.sh` + `tests/agent-status-hook.bats` (table above,
   silence, no-tmux no-op, codex `clear` source skipped) and `scripts/agent-legacy-hooks-remove.sh` +
   `tests/agent-legacy-hooks-remove.bats` (round-trip against fixtures built from the old block text from
   git history: status block, resume block, both, lazytmux spelling, hand-edited refusal, stale Notification
   refusal, symlink refusal, cursor other-entries preserved, idempotent second run).
2. Delete `scripts/cursor-status-hook.sh`, `cursor-hooks-install.sh`, `cursor-relaunch-hooks-install.sh` and
   `tests/cursor-status-hooks.bats`, `cursor-relaunch-hooks-install.bats`, `codex-status-hooks.bats`; fix
   `flake.nix` check derivations (drop three, add two, remove `cursor-status-hook.sh` from the
   `cursor-relaunch-stamp-tests` copy list), `config/tmux.conf.nix` script list and `og` table.
3. Manifest + module: add `hookyard-agents.json`; in `modules/home-manager.nix` remove the four provision
   blocks and the two assertions and the `cursor-*` packages, add the manifest contribution, shims, warning,
   cleanup activation and package; rewrite the four option descriptions.
4. Docs: README "Codex Hooks" / "Cursor Hooks" (Nix and non-Nix via release binary and
   `hookyard install --manifest <path>`, legacy cleanup, Codex `/hooks` → Trust all, Cursor workspace trust),
   `docs/agents/scripts.md` rows, `docs/agents/persist.md` if it names the removed scripts.
5. Gate: `hookyard validate --build-time` on `hookyard.json` and `hookyard-agents.json` (a flake check
   derivation does this for the rendered manifest with real store paths), then `nix build .#default`,
   `nix flake check`, `nix build .#lint`. Try bumping the `hookyard` input to v1.0.0; keep the bump only if
   the pi plugin build still passes.

## Acceptance

- `git grep -n -E 'cursor-hooks-install|cursor-relaunch-hooks-install'` finds nothing outside CHANGELOG and
  the legacy-cleanup notes.
- `hookyard validate --build-time --manifest <each manifest>` and `--manifest <rendered copy>` pass.
- `nix build .#lint --accept-flake-config`, `nix flake check --no-build` pass; CI green.

## Revision 1 (plan-critic: revise) — these override the text above

- **Acceptance grep.** Historical plan/spec records (`docs/superpowers/plans/2026-08-11-*`, `specs/2026-09-10-*`) are
  immutable history and count as "legacy notes"; the PR body says so. This plan names the removed scripts only in
  a "Removed" line. The gate runs `git grep -n -E 'cursor-hooks-install|cursor-relaunch-hooks-install' -- . ':!CHANGELOG.md' ':!docs/superpowers'`
  and expects nothing.
- **Validation per manifest.** `hookyard.json` is plugin-form (relative exec): validated with
  `--plugin-root` by the existing `pi-hookyard-plugin` derivation, unchanged. Only `hookyard-agents.json` gets
  `--build-time`. PR notes this reading of "each manifest".
- **One renderer.** `nix/agent-hooks-manifest.nix` takes `pkgs, lib`, the script packages (`agent-status-hook`,
  `codex-relaunch-stamp`, `cursor-relaunch-stamp`, `claude-status-update`), the four enable flags, and returns
  `{manifest, ...}` (writeText). The module and a new `checks.<system>.agent-hooks-manifest` both call it; the
  check runs `hookyard validate --build-time` and `hookyard validate --manifest <rendered>` (execs stat'd).
- **Nix-free execs.** Checked-in scripts only, no pipeline shims. `agent-status-hook.sh` falls back to
  `command -v claude-status-update` / `command -v jq` when `TMUX_OG_CSU`/`TMUX_OG_JQ` are unset; the renderer
  wraps only to set those env vars for the Nix case. The stamp scripts are changed to read the envelope
  directly (try `.native` fields first via the existing regexes: `conversation_id` appears only in `native`,
  `session_id` is also top-level) and gain a bats case with an envelope payload; codex relaunch also skips
  `source` values other than `startup|resume` (old matcher preserved). README names the placeholder→script
  mapping (`/TMUX_OG_<NAME>` → path in the unpacked release or checkout `scripts/`).
- **Codex block deletion rule.** Find all markers (both spellings, both blocks) in the original text, verify
  each block byte-for-byte, then splice all and write once atomically (temp+rename, keep mode). After a block:
  skip blank/comment lines; the next meaningful line must be EOF or a `[[`/`[` header; any later inner header
  `hooks.E.hooks` for an event E the block declares must be preceded by its own later `[[hooks.E]]` parent, else
  refuse; refuse headers containing a backslash. Fixtures added: hookyard rows appended after the block
  (succeeds), orphan `[[hooks.PreToolUse.hooks]]` after the block (refuses), both blocks together (succeeds),
  cursor entry whose command ends exactly at the binary name.
- **Module evaluation check.** Add `options` to the module's argument list. Add an `evalModules`-based check
  (stub `programs.hookyard.{enable,manifests}` and the `home.*` options needed) evaluating the module with and
  without the stub, asserting the manifest list and the activation entry; plus a manual build of a consumer
  generation against the worktree at the gate if time allows.
- **Gating.** `removeLegacyAgentHooks` and the manifest contribution run only when `programs.hookyard.enable`
  is true; otherwise only the warning. The shim is exec'd by store path; `agent-status-hook` is added to
  `scriptNames`. Reword the `cursor-relaunch-stamp.sh` comment pointing at the deleted wrapper.
- **Remux overlap.** tmux-remux's own manifest also stamps Codex; documented in the README and
  `docs/agents/persist.md` as an accepted duplicate writer of the same value (identical `codex resume <id>`).
- **Sequencing.** Steps 2 and 3 land as one commit. Confirm the pinned hookyard rev (it has `lane`,
  `--build-time`, HM module with `codexConfig`/`cursorHooks`); the v1.0.0 bump stays optional.
