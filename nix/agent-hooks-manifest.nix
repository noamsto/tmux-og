# The one renderer of hookyard-agents.json, shared by the Home Manager module
# and checks.<system>.agent-hooks-manifest. The checked-in file carries
# /TMUX_OG_* placeholder execs (valid absolute paths, so it validates on its
# own); this rewrites them to store paths.
{
  pkgs,
  lib,
  agent-status-hook,
  codex-relaunch-stamp,
  cursor-relaunch-stamp,
  claude-status-update,
  codexStatus ? false,
  cursorStatus ? false,
  resumeCodex ? false,
  resumeCursor ? false,
}: let
  # Only sets the Nix-store tool paths; the script itself falls back to PATH.
  statusExec = pkgs.writeShellScript "tmux-og-agent-status-hook" ''
    export TMUX_OG_CSU=${claude-status-update}/bin/claude-status-update
    export TMUX_OG_JQ=${pkgs.jq}/bin/jq
    exec ${agent-status-hook}/bin/agent-status-hook "$@"
  '';

  execs = {
    "/TMUX_OG_AGENT_STATUS_HOOK" = "${statusExec}";
    "/TMUX_OG_CODEX_RELAUNCH_STAMP" = "${codex-relaunch-stamp}/bin/codex-relaunch-stamp";
    "/TMUX_OG_CURSOR_RELAUNCH_STAMP" = "${cursor-relaunch-stamp}/bin/cursor-relaunch-stamp";
  };

  enabled = {
    "tmux-og.codex-status" = codexStatus;
    "tmux-og.cursor-status" = cursorStatus;
    "tmux-og.codex-relaunch" = resumeCodex;
    "tmux-og.cursor-relaunch" = resumeCursor;
  };

  handlers =
    map (h: h // {exec = execs.${h.exec};})
    (lib.filter (h: enabled.${h.id}) (builtins.fromJSON (builtins.readFile ../hookyard-agents.json)).handlers);
in {
  inherit handlers;
  manifest = pkgs.writeText "tmux-og-hookyard-agents.json" (builtins.toJSON {inherit handlers;});
}
