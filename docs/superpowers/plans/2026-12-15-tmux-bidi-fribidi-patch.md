# Carry the FriBidi bidi layout as a tmux patch (#1526)

Goal: tmux-og's tmux lays out RTL panes with FriBidi now, without waiting for
noamsto/tmux#20 to land upstream.

## Steps

1. **Net diff.** Fetch `tmux/tmux` and `noamsto/tmux` `pull/20/head` into a
   scratch clone. The PR's base squash-synced the fork to upstream `264e7494`
   (`c936de90`, single parent), so `git diff 264e7494 pull/20/head` is the net
   change from pure upstream: the PR's 19 source files plus
   `regress/bidi-*.sh`, nothing else.
2. **Rebase onto the pin.** `git apply --3way` onto `9c427b7d` (31 commits
   past `264e7494`). Only `tty.c` conflicts: `e82915dd` dropped
   `tty_default_attributes()` from the four erase handlers. Keep the fork's
   `tty_bidi_redraw()` early return in each, leave the dropped call out.
3. **Patch file.** `patches/tmux-bidi-fribidi.patch` = a description header +
   `git diff 9c427b7d <resolved>`, blank context lines written empty so the
   trailing-whitespace hook leaves it alone. It touches no file the popup
   patch touches, so apply order is free; list it after the popup patch.
4. **flake.nix.** In `mkTmux`: add the patch, `--enable-bidi` (a missing
   FriBidi fails configure), `pkgs.fribidi` in `buildInputs` on every
   platform. `pkg-config` is already in nixpkgs tmux's `nativeBuildInputs`.
5. **Verify.** `nix build .#default`; `ldd result/bin/.tmux-wrapped` names
   `libfribidi` (`bin/tmux` is the `wrapProgram` script); run each
   `regress/bidi-*.sh` from the scratch clone with `TEST_TMUX` pointed at the
   built binary and a private `TMUX_TMPDIR` (the scripts' `PATH=/bin:/usr/bin`
   swapped for `/run/current-system/sw/bin` on NixOS); a typing probe on a
   private socket for the owner's cursor-jump symptom.

## Drop when

Upstream tmux, or a pinned fork rev, carries the bidi layout: remove the patch,
and keep `--enable-bidi` and `pkgs.fribidi` only if that configure still has
the switch.
