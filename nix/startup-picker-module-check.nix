# Evaluates the Home Manager module with startupSession.openPicker off and on,
# then greps each built tmux wrapper's config: the client-attached picker hook
# must appear only when the option is on, and with it off the config must not
# mention the option at all (the default build stays as it was).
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

  hmLib = lib.extend (_: _: {
    hm.dag.entryAfter = after: data: {inherit after data;};
  });

  # The wrapper is the first home.packages entry (tmux-wrapped).
  wrapperOf = openPicker:
    builtins.head
    (hmLib.evalModules {
      specialArgs = {
        inherit pkgs;
        lib = hmLib;
      };
      modules = [
        hmStub
        hmModule
        {
          programs.tmux-og = {
            enable = true;
            startupSession = {
              enable = true;
              name = "home";
              inherit openPicker;
            };
          };
        }
      ];
    }).config.home.packages;

  off = wrapperOf false;
  on = wrapperOf true;
in
  pkgs.runCommand "startup-picker-module-check" {nativeBuildInputs = [pkgs.gnugrep pkgs.gnused];} ''
    conf() { sed -n 's/.*-f \(\/nix\/store\/[^ "]*tmux.conf\).*/\1/p' "$1/bin/tmux" | head -1; }
    off=$(conf ${off})
    on=$(conf ${on})
    [ -n "$off" ] && [ -n "$on" ]

    if grep -q 'og_startup_picker_session' "$off"; then
      echo "openPicker=false must leave the config untouched" >&2
      exit 1
    fi
    grep -q "set -g @og_startup_picker_session home" "$on"
    grep -q 'client-attached\[70\].*tmux-session-picker --client #{q:hook_client}' "$on"
    touch $out
  ''
