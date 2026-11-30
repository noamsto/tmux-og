# Evaluates the Home Manager module against a stub of the home-manager and
# hookyard option surface, with and without hookyard's module, and asserts the
# manifest contribution, the legacy-cleanup activation and the warning. Fails at
# evaluation time, so the derivation it returns is trivial.
{
  pkgs,
  lib,
  hmModule,
}: let
  anything = lib.types.lazyAttrsOf lib.types.anything;

  hmStub = {
    options = {
      assertions = lib.mkOption {type = lib.types.listOf lib.types.anything;};
      warnings = lib.mkOption {
        type = lib.types.listOf lib.types.str;
        default = [];
      };
      home = lib.mkOption {type = anything;};
      xdg = lib.mkOption {type = anything;};
      systemd = lib.mkOption {type = anything;};
      launchd = lib.mkOption {type = anything;};
    };
    config.home.homeDirectory = "/home/stub";
    config.home.profileDirectory = "/home/stub/.nix-profile";
  };

  hookyardStub = {
    options.programs.hookyard = {
      enable = lib.mkEnableOption "hookyard";
      manifests = lib.mkOption {type = lib.types.listOf lib.types.path;};
    };
    config.programs.hookyard.enable = true;
  };

  hmLib = lib.extend (_: _: {
    hm.dag.entryAfter = after: data: {inherit after data;};
  });

  eval = extra:
    (hmLib.evalModules {
      specialArgs = {
        inherit pkgs;
        lib = hmLib;
      };
      modules =
        [
          hmStub
          hmModule
          {
            programs.tmux-og = {
              enable = true;
              codexStatus.enable = true;
              cursorStatus.enable = true;
              persist = {
                resumeCodex = true;
                resumeCursor = true;
                package = pkgs.hello;
              };
            };
          }
        ]
        ++ extra;
    }).config;

  withHookyard = eval [hookyardStub];
  withoutHookyard = eval [];
  disabledHookyard = eval [hookyardStub {programs.hookyard.enable = lib.mkForce false;}];
in
  assert lib.assertMsg (builtins.length withHookyard.programs.hookyard.manifests == 1) "one manifest expected with hookyard enabled";
  assert lib.assertMsg ((builtins.head withHookyard.programs.hookyard.manifests).name == "tmux-og-hookyard-agents.json") "the rendered manifest expected";
  assert lib.assertMsg (withHookyard.home.activation ? removeLegacyAgentHooks) "cleanup activation expected with hookyard enabled";
  assert lib.assertMsg (withHookyard.warnings == []) "no warning expected with hookyard enabled";
  assert lib.assertMsg (!(withoutHookyard.home.activation ? removeLegacyAgentHooks)) "no cleanup activation without hookyard";
  assert lib.assertMsg (builtins.length withoutHookyard.warnings == 1) "one warning expected without hookyard";
  assert lib.assertMsg (!(disabledHookyard.home.activation ? removeLegacyAgentHooks)) "no cleanup activation with hookyard disabled";
  assert lib.assertMsg (disabledHookyard.programs.hookyard.manifests == []) "no manifest with hookyard disabled";
  assert lib.assertMsg (builtins.length disabledHookyard.warnings == 1) "one warning expected with hookyard disabled";
    pkgs.runCommand "agent-hooks-module-eval" {} "touch $out"
