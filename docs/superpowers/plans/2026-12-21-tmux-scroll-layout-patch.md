# Carry the niri-style scroll layout as a tmux patch (#1566)

Goal: carry the `scroll-layout` window option (off by default) from
`noamsto/tmux#31` in tmux-og's tmux build so every machine can try it without
changing default behaviour.

## Source commits

From `noamsto/tmux` PR #31 (`feat/26-niri-style-scrolling-column-layout-with`)
over fork base `upstream-master` (`469c8601`):

- `7305a3f4` — `server-client: check cursor visibility in window coordinates`
- `d19cd246` — `Add a scroll layout: columns on a strip wider than the client`
- `7071335c` — `tmux.1: document the scroll layout, scroll-column and its options`
- `bc7878b4` — `scroll layout: fix review findings`

## Steps

1. **Net diff.** Fetch `tmux/tmux` (`9c427b7d`) and `noamsto/tmux`
   (`upstream-master` and `feat/26-niri-style-scrolling-column-layout-with`)
   into a scratch clone. Generate the PR's net change with
   `git diff fork/upstream-master...fork/feat/26-niri-style-scrolling-column-layout-with`.
2. **Rebase onto the patched pin.** Check out `9c427b7d`, apply
   `patches/tmux-display-popup-control-client.patch`,
   `patches/tmux-bidi-fribidi.patch`, and `patches/tmux-bidi-layout-cells.patch`
   in order, commit as base, and `git apply --3way` the PR diff.
3. **Conflicts resolved.** None — `git apply --3way` applied cleanly across all
   15 files (`Makefile.am`, `cmd-scroll-column.c`, `cmd.c`, `format.c`,
   `layout-scroll.c`, `layout.c`, `options-table.c`,
   `regress/cursor-pan-offset.sh`, `regress/scroll-layout.sh`, `resize.c`,
   `server-client.c`, `tmux.1`, `tmux.h`, `tty.c`, `window.c`). Local hardening
   fixes applied on top of PR #31 (to upstream back): guard `WINDOW_MAXIMUM`
   bounds after `min` clamping in `layout_scroll_split`,
   `layout_scroll_insert_column` (propagating `-1` in `layout_insert_tile`),
   and `layout_scroll_set_width`; avoid signed negation UB on `INT_MIN` in
   `layout_scroll_resize_column`; and stop animation in
   `layout_scroll_animate`/`layout_scroll_timer` when `!c->tty.oflag` or
   `!layout_scroll_active(w)`.
4. **Patch file.** Save as `patches/tmux-scroll-layout.patch` with a short
   header and blank context lines stripped of trailing spaces (`sed 's/^ $//'`)
   so the `trim-trailing-whitespace` hook passes. Keep `regress/scroll-layout.sh`
   and `regress/cursor-pan-offset.sh` in the patch.
5. **flake.nix.** Append `./patches/tmux-scroll-layout.patch` to `mkTmux`'s
   `patches` list right after `./patches/tmux-bidi-layout-cells.patch`. Do not
   enable `scroll-layout` in `tmux.conf`.
6. **Verify.**
   - `nix build .#default --accept-flake-config` (this flake's patched tmux
     wrapper; the raw binary is `result/bin/.tmux-wrapped`)
   - `nix flake check --no-build`
   - Run `regress/scroll-layout.sh`, `regress/cursor-pan-offset.sh`, and all
     five `regress/bidi-*.sh` against the built binary from a patched source
     checkout with a private `TMUX_TMPDIR`.
   - Verify default behaviour with `scroll-layout` off and column panning
     (`split-window -h` x3, `scroll-column -R`) with `scroll-layout` on.

## Drop when

Upstream tmux (or a pinned rev) lands `noamsto/tmux#31`: remove
`./patches/tmux-scroll-layout.patch` from `flake.nix` and delete the patch file.
