# Plan: carry noamsto/tmux#27 and #33 (#1573)

## Approach
Same as the earlier bidi patches: one file per fork PR under patches/, a header
naming the source PR and base, listed in flake.nix `mkTmux`. Both are appended
AFTER tmux-scroll-layout.patch so that patch needs no rebase (a separate PR
owns it and the pin). Trial: `gh pr diff` of #27 then #33 apply with `patch -p1`
on pin + the four existing patches, offsets only, no rejects.

## Files
1. patches/tmux-bidi-direction.patch (new): #27, regenerated with offsets resolved
   against pin + existing patches.
2. patches/tmux-bidi-swap-arrows.patch (new): #33, same, on top of (1).
3. flake.nix: list both after scroll-layout; extend the mkTmux comment; add check
   `bidi-options-conf-assertions`.
4. config/tmux.conf.tmpl and config/tmux.conf.reference.nix (tmux.conf.nix has
   no conf body; og-generate renders the template): next to
   `setw -g pane-border-lines heavy`, outside any {{if}}, byte-identical once
   rendered: `set -gwq bidi-direction dominant`, `set -gwq bidi-fields quotes`,
   `set -gwq bidi-swap-arrows on`. -q so a resident older server or a stock
   tmuxPkg does not error on reload (#407).
5. docs/superpowers/plans/2026-12-22-tmux-bidi-direction-arrows.md (this plan).
6. New patches: no .orig files, trailing whitespace stripped as the lint hook wants.

## Tests
- New check, set up like titles-conf-assertions (private TMUX_TMPDIR,
  CLAUDE_STATUS_DIR, XDG_DATA_HOME, HOME; unset TMUX): `-f /dev/null`, source the
  generated conf, assert `show-options -gwv` returns dominant / quotes / on. An
  unknown option fails the read, so -q cannot hide a missing patch.
- One-off (not added to CI): run the fork's regress/bidi-*.sh from the patched
  tree against the built binary, with TMUX unset and private TMUX_TMPDIR/HOME.
- `tmux-conf-extraction-assertions` is the template/reference parity gate.
- `nix flake check -L`, `nix build .#lint`.

## Behaviour notes
- Swap only applies where the pane is laid out on the pressing client (agent panes
  via bidi-layout on, #1531, and apps setting BDSM).
- Bridge mirrors: update-icons never sets bidi-layout on a @bridge_win pane, so
  a mirror is laid out (and swapped) only when the app's BDSM is replayed to it.
  The swap then happens once, on the local server; the daemon's
  `send-keys -H` to the remote is command-line send-keys, which is not swapped.
