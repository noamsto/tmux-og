# Bridge image paste for every detected agent (#1406)

## Measured (scratch tmux, real 64x64 PNG, clipboard unavailable)

| agent | typed path + space, then prompt | result |
| --- | --- | --- |
| agy 1.5.25 | `/path/red.png what color is this image?` | "Explored 1 file (red.png)" → "Red" (reads the file with a tool) |
| cursor-agent / grok 2.0.9 | same | "Explored red.png" → "Red." |
| claude, pi | verified earlier (#361) | path resolved / read |
| codex | not installed on this host | unmeasured → stays pass-through |

So the only delivery needed is `path` (typed text, today's behaviour). `bracketed_path` and
`at_path` are not needed by any measured agent and are not implemented (no speculative modes).

## Steps

1. `manifest.Manifest` gains `ImagePaste string \`toml:"image_paste"\``. `Load` does NOT validate
   it (a Load error would empty `proctree`'s agent set); validation lives in the agreement test.
   Consumers of the schema: `manifest.Load`, `proctree.agentCommands`, `agentdetect`,
   `config/tmux.conf.nix` (reads only `match_commands`): all ignore the new field.
2. Add `image_paste = "path"` to `agy.toml`, `claude.toml`, `cursor.toml`, `pi.toml`; none on codex.
3. `daemon/paste.go`: replace `pasteAgentProcs` with `pasteMode(proc) (agent bool, mode string)`
   backed by a `sync.OnceValue` manifest load using `manifest.ForCommand` (also unwraps
   `.x-wrapped`/`agent-host-*`, matching proctree). `handle` stores the mode on the handler
   (`h.mode`, reset beside `h.path`); `settle` switches on `h.mode` (`path`: bytes `path + ' '`,
   unchanged; erase length unchanged). Not threaded through `pasteResult`. Unknown mode → pass-through.
   Update stale comments (paste.go pasteAgentProcs doc, "gate set shares one policy").
4. Notify order for a manifest agent without `image_paste` (codex): gate → `probeClipboard` as today
   (error → notify error; text → silent). Only when an image is on offer: forward the payload and
   `go h.notify(pasteForwardedMsg + "<agent> has no image paste")`. Non-agent procs stay silent.
5. Tests: gate admits each manifest agent with the field and passes others; byte sequence for
   `path` mode equals `path + " "`; claude/pi unchanged; agreement test: every manifest
   `image_paste` value is in the daemon's implemented set; codex+image notifies naming it;
   codex+text clipboard sends no notify.
5b. End-to-end: open a mirror of a scratch remote session (scratch socket/state dirs) with agy in
   the remote pane, put a PNG on the local clipboard, ctrl+v, ask about it; record that agy read
   /tmp/og-paste-*/img.png. If a real mirror cannot be built here, state the concrete reason.
   Record the measurement table and this result in the PR body's Testing section.
6. Docs: update `docs/agents/bridge-graphics-paste.md` (agent set, measurements).

Verification: `go test -race ./...` in `picker`, `nix build .#default`, `nix flake check`, `nix build .#lint`.
