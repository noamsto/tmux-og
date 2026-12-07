# Plan: word-boundary wrap for sidebar crew-card titles (#1473)

Approach 1 (in-format) chosen over pre-split at setter: stays live on resize/width change, no setter/daemon (picker/ off-limits) changes. Wide glyphs are safe because the cut is a *suffix removal* of a cell-bounded prefix (never exceeds budget).

Files: generator/render/sidebar.go (pieces tprobe, tcut, ta, trowb), config/tmux.conf.reference.nix (frozen mirror, same pieces), generator/render/sidebar_card_test.go (new test), sidebar_test.go (expansion budget raise), docs/agents/status-bar.md.

Steps:
1. tprobe = first L+1 cells of ttl; tcut = `s/§//:s/ [^ §]*§//:tprobe§` (drops trailing partial word; § sentinel since `$` is banned in config strings).
2. ta = tcut when w(tcut)<=L and the straddling word (probe fragment + head of `ttail`) fits a row, else hard cut `=/L:tprobe`.
3. trowb = `s/^ +//:` of tail from tk = w(ttl)-w(ta).
4. Mirror pieces in reference nix; raise expansion budget to measured 417 KB/4319 (+~115/wrapped card).
Acceptance: test with both screenshot titles at width 41 fails on main, passes now; wide-glyph rows exactly width-1 cells; lint, flake check, go test pass.
Plain one-line card title unchanged (not cheap).
