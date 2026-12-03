# Detect agy and Grok Build agent panes

Measured on this machine (2026-12-03), comm and `pane_current_command` only. Do not print process arguments in any later probe, fixture, test, or commit.

- `grok` and `cursor-agent` are symlinks to `~/.grok/bin/agent-host`, which points at `~/.grok/downloads/agent-host-2.0.9-linux-x86_64`. Both `--version` strings start `grok 2.0.9` and end `[unified]`.
- Exec'd with extra argv (so tmux does not wrap a single shell string): `pane_current_command` is `grok`, `cursor-agent`, or `agent-host` for those three paths. The download binary's pane command is the full filename; `/proc/<pid>/comm` is the 15-character truncation `agent-host-2.0.`.
- `agy` is Antigravity CLI 1.5.22. Its process comm is `agy`. A one-word `new-session` command was run as `fish -c`; pass the binary plus at least one extra argument so tmux execs it.
- An untrusted empty directory's first Grok screen is a folder-trust prompt whose visible lines include `Yes, proceed`, `No, quit`, and a footer `Grok Build  2.0.9 [unified]`. That is a waiting frame. It is not the idle composer.
- Grok loads `~/.grok/hooks/*.json` and, for compatibility, `~/.cursor/hooks.json` (user guide, Hook Locations). hookyard has no `agy` engine until noamsto/hookyard#325.

## Consumer map

| Edge | Disposition | Proof |
| --- | --- | --- |
| Manifest `match_commands` → `ForCommand` → `agent-detect` | Changed. `grok` and `agent-host` share `cursor.toml` (same binary, same TUI). `agy` gets `agy.toml`. `agent-host-*` folds to `agent-host` before the exact compare. | `go test ./agentdetect/manifest/` |
| `procName` / `IsAgentCommand` / `Aggregate` | Changed. Same fold, so a truncated comm still counts. | `go test ./proctree/ -run TestIsAgentCommand` |
| `picker/remotebridge/daemon/agentstatus.go` `IsAgentCommand` on `proc` and `treeAgent` | Compatible, unchanged. `agentNameRe` already allows `agent-host-2.0.9-linux-x86_64`. The `procName` fold is what makes `IsAgentCommand` true. | no edit in that file |
| `@AGENT_COMMANDS` shell exact-match (`tmux-update-icons.sh` two `case`s, `tmux-shell-prompt.sh` the `$pcc` case and the sibling `still_has_agent` loop, `is_agent_cmd` in `claude-status-update.sh` and `tmux-carousel-restore.sh`) | Changed. Same `agent-host-*` prefix after the existing unwrap, so the sweep, the pid walk, and the window-naming reset agree with Go. | `bats tests/claude-status-agent-pid.bats` and `bats tests/launcher-hosted-agent.bats` |
| `config/process-icons.nix`, `picker/icons.go` `iconMap`, `build_proc_icons`, `buildProcIcons`, `@active_pane_icon` | Changed. `grok` and `agent-host` use the existing cursor ice cube. `agy` gets `🛸`. `cursor-agent` and `agent` stay. After the wrapped unwrap, prefix `agent-host-` folds to `agent-host` before the map lookup in `scripts/lib-icons.sh` `build_proc_icons`, `picker/main.go` `buildProcIcons`, and the `@active_pane_icon` lookup in `scripts/tmux-update-icons.sh`. | `go test . -count=1 -run TestBuildProcIconsNormalizesWrapped` from `picker/` |
| `paneCmdDisplay` `cmdAliases` | Changed. `agent-host` (10 cells) aliases to `grok`. `grok` and `agy` already fit the 6-cell slot. A name with prefix `agent-host-` folds to `agent-host` before the alias map. | `go test ./statusline/ -run TestPaneCmdDisplay` |
| `pasteAgentProcs` | Compatible, unchanged. The set is `claude` and `pi`. The comment already leaves `cursor-agent` unmeasured. `grok` and `agy` stay out for that reason. | existing `paste` tests |
| S-Enter bind in `config/tmux.conf.reference.nix` | Compatible, unchanged. The special cases are `pi` and `amp\|bun\|opencode`. `cursor-agent` already takes the default M-Enter path. | no code change; named in the PR list audit |
| remotebridge predictor / seed / snapshot | Compatible, unchanged. They mirror any pane's terminal, not an agent list. | no code change; named in the PR list audit |
| which-key, link picker | Absent agent list. | no code change |
| `hookyard-agents.json`, `cursorStatus`, `cursor-relaunch-stamp.sh` | Compatible, unchanged. Grok reads `~/.cursor/hooks.json`, so the existing cursor handlers already run inside a `grok` process. The stamp stays `cursor-agent --resume` because that argv0 is the same binary and `tests/cursor-relaunch-stamp.bats` asserts the string. | existing bats |
| agy status hooks and `agy --resume` relaunch | Absent until hookyard#325. Screen-scrape is the state source. | PR states this; no hook file |
| `agent-legacy-hooks-remove` | Compatible, unchanged. It only strips Cursor/Codex files this repo used to write. It never wrote `~/.grok/hooks`. | no code change |
| Empty / unknown command | Compatible. `ForCommand("fish")` and `ForCommand("nvim")` stay false. | existing rows in `TestForCommandNormalizesNixWrapped` |
| Malformed manifest | Absent as a new path. `Load` already fails the process on bad TOML. | existing `TestLoadParsesAndSortsRules` |

## File list

- `picker/agentdetect/manifest/manifest.go` — fold `agent-host-*` to `agent-host` inside `ForCommand` after the `.foo-wrapped` unwrap.
- `picker/agentdetect/manifest/manifest_test.go` — new `ForCommand` rows.
- `picker/agentdetect/manifest/manifests/cursor.toml` — add `grok` and `agent-host` to `match_commands`. Do not delete or edit the existing rules (old cursor fixtures must keep matching).
- `picker/agentdetect/manifest/manifests/agy.toml` — create. `id = "agy"`, `match_commands = ["agy"]`, rules taken only from the fixtures below.
- `picker/agentdetect/manifest/testdata/grok_processing.txt`, `grok_waiting.txt`, `grok_idle.txt`, `agy_processing.txt`, `agy_waiting.txt`, `agy_idle.txt` — trimmed captures. No process command lines.
- `picker/agentdetect/manifest/fixtures_test.go` — one `TestFixtures` row per new file.
- `picker/proctree/proctree.go` — same `agent-host-*` fold at the end of `procName`.
- `picker/proctree/proctree_test.go` — `IsAgentCommand` rows for `grok`, `agy`, `agent-host`, `agent-host-2.0.`.
- `scripts/claude-status-update.sh` — `is_agent_cmd` returns 0 for an unwrapped name matching `agent-host-*`.
- `scripts/tmux-carousel-restore.sh` — same inside `is_agent_cmd`.
- `scripts/tmux-update-icons.sh` — both `case " $AGENT_COMMANDS "` sites treat `agent-host-*` as a hit after `normalize_wrapped_cmd`.
- `scripts/tmux-shell-prompt.sh` — the `case " $AGENT_COMMANDS "` on `$pcc` and the sibling `still_has_agent` loop both treat `agent-host-*` as a hit. The sibling hit sets `still_has_agent=1` and `break`s; it does not `exit 0`.
- `tests/claude-status-agent-pid.bats` — one ancestor-walk test whose comm is `agent-host-2.0.`.
- `tests/launcher-hosted-agent.bats` — one shell-prompt test whose sibling command is `agent-host-2.0.9-linux-x86_64`.
- `config/process-icons.nix` — `grok`, `agent-host`, `agy` keys.
- `picker/icons.go` — the same three keys in the no-config `iconMap` (the comment says this map stays in sync with the nix file).
- `scripts/lib-icons.sh` — `build_proc_icons` folds `agent-host-*` before `ICON_MAP`.
- `picker/main.go` — `buildProcIcons` folds `agent-host-*` before `iconMap`.
- `picker/proc_icons_test.go` — `TestBuildProcIconsNormalizesWrapped` row for the versioned name.
- `scripts/tmux-update-icons.sh` — the `@active_pane_icon` lookup folds `agent-host-*` after `normalize_wrapped_cmd`.
- `docs/agents/agent-state.md` — the window-naming bullet names the `agent-host-*` prefix beside the existing `$AGENT_COMMANDS` test.
- `picker/statusline/main.go` — fold and alias.
- `picker/statusline/main_test.go` — alias assertion. The test name to extend is the one that already expects `cursor-agent` → `cursor` (`paneCmdDisplay` table around the `cmdAliases` cases).
- `docs/agents/status-bar.md` — the pane-slot sentence that lists `cmdAliases`, add `agent-host` → `grok`.

Nothing else. In particular not `paste.go`, the S-Enter bind, hookyard, the relaunch stamp, the legacy-hooks script, or the remotebridge predictor.

## Steps

- [ ] **Step 1: failing command-match tests.** In `TestForCommandNormalizesNixWrapped` add rows: `grok` → id `cursor`; `agent-host` → `cursor`; `agent-host-2.0.9-linux-x86_64` → `cursor`; `agent-host-2.0.` → `cursor`; `agy` → id `agy`; `.agy-wrapped` → `agy`. Leave the existing `cursor-agent` → `cursor` row. In `TestIsAgentCommand` add true cases `grok`, `agy`, `agent-host`, `agent-host-2.0.`. Run `cd picker && go test ./agentdetect/manifest/ ./proctree/ -count=1 -run 'TestForCommandNormalizesNixWrapped|TestIsAgentCommand'`. Expected: FAIL, because those names are unknown.

- [ ] **Step 2: match the names.** Set `cursor.toml` `match_commands = ["cursor-agent", "grok", "agent-host"]`. Create `agy.toml` with `id = "agy"` and `match_commands = ["agy"]` and no rules yet. In `ForCommand`, after the wrapped-name unwrap, if the command has prefix `agent-host-`, set it to `agent-host` before the exact `match_commands` compare. In `procName`, apply that same prefix fold after the wrapped unwrap and return that name. Re-run the Step 1 command. Expected: PASS. Also `cd picker && go test ./agentdetect/manifest/ -count=1 -run 'TestLoadParsesAndSortsRules|TestForCommandUnknown'`. Expected: PASS (codex still loads; `fish` still misses).

- [ ] **Step 3: failing shell pid-walk test.** In `tests/claude-status-agent-pid.bats` add `@test "agent_pid: versioned agent-host comm matches"` with `PS_TABLE` line `801 agent-host-2.0.|not-an-agent` (the args basename must not itself be an agent name). Run `bash "$CSU" processing --pane %7` and assert status 0 and a non-empty `agent_pid`, same shape as the `.claude-wrapped` test. Do not add `agent-host` to the test's `AGENT_COMMANDS` (setup pins `claude opencode pi`). Run `bats tests/claude-status-agent-pid.bats`. Expected: FAIL on the new test only.

- [ ] **Step 4: shell prefix.** After each existing unwrap, treat an unwrapped name matching the glob `agent-host-*` as a member. Sites: `is_agent_cmd` in `scripts/claude-status-update.sh` and `scripts/tmux-carousel-restore.sh`; both `case " $AGENT_COMMANDS "` blocks in `scripts/tmux-update-icons.sh` (the pipe-sweep occupancy check and the window `has_agent` loop); in `scripts/tmux-shell-prompt.sh` the `case` on `$pcc` (hit means `exit 0`) and the sibling loop that sets `still_has_agent` (hit means `still_has_agent=1` then `break`, not `exit`). In `tests/launcher-hosted-agent.bats`, next to `shell-prompt: a sibling hosted pane keeps the window's naming`, add `@test "shell-prompt: a sibling versioned agent-host pane keeps the window's naming"` that writes `PANES_T` as `%%7|bash\n%%8|agent-host-2.0.9-linux-x86_64\n`, calls `shell_prompt %7 bash sess @3 1 0`, and asserts `@window_naming_dirty` is absent from `TLOG` (same assertions as the hosted-sibling test). The file's setup exports `AGENT_COMMANDS="claude codex"`, which does not contain that versioned name. Run that new test once before the prefix edit. Expected: FAIL (the window is reset). Then apply the prefix and re-run `bats tests/claude-status-agent-pid.bats tests/launcher-hosted-agent.bats`. Expected: PASS. In `docs/agents/agent-state.md`, in the window-naming bullet that cites `normalize_wrapped_cmd` against `$AGENT_COMMANDS`, add that an unwrapped name matching `agent-host-*` counts as `agent-host`.

- [ ] **Step 5: capture one fixture per state.** Private server only: `d=$(mktemp -d /tmp/og-cap-XXXXXX)`, `export TMUX_TMPDIR="$d"`, `unset TMUX`, start it detached with `tmux -L ogcap1382 -f /dev/null new-session -d -s cap -x 100 -y 30`, and on exit `tmux -L ogcap1382 -f /dev/null kill-server` then `rm -rf -- "$d"`. Do not run `tmux -L … -f /dev/null` with no subcommand (that attaches a session to the current terminal). Pane size 100×30. Launch each binary with at least two argv words (`--no-alt-screen --no-memory` for grok; for agy a flag that still opens the interactive TUI, such as `--new-project`). Read state with `pane_current_command` and `/proc/<pid>/comm` only. Confirm grok's command is `grok` and agy's is `agy` before saving. `capture-pane -p` into the testdata files, trimmed to the chrome that distinguishes the state. Waiting for grok starts from the trust prompt already observed (`Yes, proceed` / `No, quit`). Idle is the composer after that prompt is accepted. Processing is a later frame whose footer shows a live in-flight marker that is gone once the turn ends; record that marker's text as it appears, do not invent one. Same three states for agy. If a capture is still blank, wait and capture again; do not write an empty fixture. If agy has no separate permission prompt, capture the real idle composer twice and stop that state, writing the gap into the PR list note rather than a guessed waiting regex. `TestFixtures` calls `Match` with `altScreen=false`. If the live TUI is on the alternate screen (`?1049h`), also save the raw `capture-pane -e` bytes and add a `replayMatch` test in the shape of `TestCursorCaptureReplay`, because trimmed text rules do not fire when the watcher sees the alt screen. Delete `$d` by that variable's name.

- [ ] **Step 6: failing fixture tests, then the rules.** Add `TestFixtures` rows: `grok_processing.txt` / `grok` / `processing`, `grok_waiting.txt` / `grok` / `waiting`, `grok_idle.txt` / `grok` / `idle`, and the three `agy_*.txt` rows with cmd `agy` (omit `agy_waiting.txt` only if Step 5 found no distinct waiting screen). Run `cd picker && go test ./agentdetect/manifest/ -count=1 -run TestFixtures`. Expected: FAIL on the new rows. Then add rules only from those files, in the same shape as `cursor.toml` (processing priority 100, waiting 80, idle 10, `not` guards so a waiting prompt cannot match idle or processing). New grok rules go in `cursor.toml` and also run for `cursor-agent`, because both names share that manifest. Do not edit the old rules. A new rule that changes the verdict of any existing `cursor_*` row is a failed step: narrow it with `not` or a longer regex until those rows match again. Re-run `TestFixtures` and `cd picker && go test ./agentdetect/manifest/ -count=1 -run TestCursorCaptureReplay`. Expected: PASS, old cursor rows included.

- [ ] **Step 7: icons and the pane-slot alias.** In `config/process-icons.nix` set `grok = "🧊"` and `"agent-host" = "🧊"` next to `"cursor-agent"`, and `agy = "🛸"`. Add those same three keys and glyphs to the default `iconMap` in `picker/icons.go`. In `TestBuildProcIconsNormalizesWrapped` add a row whose proc is `agent-host-2.0.9-linux-x86_64` and whose want is `iconMap["agent-host"]`. Run `cd picker && go test . -count=1 -run TestBuildProcIconsNormalizesWrapped`. Expected: FAIL on that row (the lookup misses and the fallback is empty). Then fold a name with prefix `agent-host-` to `agent-host` after the existing `.foo-wrapped` unwrap and before the map lookup, in three places: `build_proc_icons` in `scripts/lib-icons.sh`, `buildProcIcons` in `picker/main.go`, and the `@active_pane_icon` assignment in `scripts/tmux-update-icons.sh` (after `normalize_wrapped_cmd`, before `ICON_MAP[$proc]`). Re-run the same Go test. Expected: PASS. In `paneCmdDisplay`, after the wrapped unwrap, fold prefix `agent-host-` to `agent-host`, and add `cmdAliases["agent-host"] = "grok"`. Extend `TestPaneCmdDisplayAliases` so `paneCmdDisplay("agent-host", "")` and `paneCmdDisplay("agent-host-2.0.9-linux-x86_64", "")` are `grok`, and `paneCmdDisplay("grok", "")` and `paneCmdDisplay("agy", "")` stay themselves. Run `cd picker && go test ./statusline/ -count=1 -run TestPaneCmdDisplayAliases`. Expected: PASS. In `docs/agents/status-bar.md` pane-slot bullet, add `agent-host` → `grok` to the `cmdAliases` sentence.

- [ ] **Step 8: acceptance.** `cd picker && go test ./... && go vet ./...` passes. `nix build .#lint --accept-flake-config` passes. `nix flake check --no-build` passes (this evaluates the flake; the Go and bats commands above are what execute the new tests). The PR list audit names every row of the consumer map, including the unchanged ones and the agy hook gap (hookyard#325).

## Acceptance

- [ ] A `grok` pane and an `agy` pane show their icon and are detected as agents with correct processing/waiting/idle state (fixture tests for each state). — `TestFixtures` rows from Step 6, plus `process-icons.nix` keys from Step 7. Waiting is omitted for agy only when Step 5 records that the live TUI has no distinct waiting screen.
- [ ] Legacy `cursor-agent` detection still passes its existing tests. — `TestFixtures` cursor rows, `TestCursorCaptureReplay`, and `TestForCommandNormalizesNixWrapped`'s `cursor-agent` row stay green in Steps 2 and 6.
- [ ] Every hardcoded agent list that names cursor either includes grok and agy or the PR says why not. — consumer-map rows, restated in the PR.
- [ ] `cd picker && go test ./... && go vet ./...` passes. — Step 8.
- [ ] `nix build .#lint --accept-flake-config` passes. — Step 8.
- [ ] `nix flake check --no-build` passes. — Step 8.
