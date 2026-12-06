package render

import (
	"strings"
	"testing"

	"github.com/noamsto/tmux-og/generator/config"
	"github.com/noamsto/tmux-og/generator/paths"
)

func keysPaths() *paths.Paths {
	return &paths.Paths{
		Scripts: map[string]string{
			"tmux-pr-enrich":     "/store/tmux-pr-enrich",
			"tmux-issue-stamp":   "/store/tmux-issue-stamp",
			"og-remote-detach":   "/store/og-remote-detach",
			"tmux-prdash-mirror": "/store/tmux-prdash-mirror",
			"tmux-sidebar":       "/store/tmux-sidebar",
		},
		Bin: map[string]string{
			"og-remote-bridge-ctl": "/store/ctl",
			"tmux-enrich-card":     "/store/card",
		},
	}
}

// The escaping is scoped to the inner new-pane command; the if-shell wrapper's
// own quotes stay bare, and a quote inside the suffix must come out escaped.
func TestFloatNewPaneGuardEscapesInnerCommandOnly(t *testing.T) {
	f := mkFloat("96%", "94%", "2%", "3%")
	got := floatNewPaneGuard(f, "", `"echo hi" \; set -p @pane_label hi`)
	want := `if-shell "tmux list-commands new-pane | grep -q -- -A" ` +
		`"new-pane -x 96% -y 94% -X 2% -Y 3% -B heavy -A \"echo hi\" \; set -p @pane_label hi \; ` +
		`set -p @float_geom '96% 94% 2% 3%' \; set -p remain-on-exit off \; set -p @og_tool_float 1" ` +
		`"new-pane -x 96% -y 94% -X 2% -Y 3% -B heavy \"echo hi\" \; set -p @pane_label hi \; ` +
		`set -p @float_geom '96% 94% 2% 3%' \; set -p remain-on-exit off \; set -p @og_tool_float 1"`
	if got != want {
		t.Fatalf("guard =\n%q\nwant\n%q", got, want)
	}
}

// Every bridged tool bind must gate on the same @pane_label value its own
// create branch stamps, and hand it to the shell through that tool's register:
// if either drifts, the press silently stacks another float instead of focusing
// the one that is open (#679). The label appears in three places, so this is the
// cross-check rather than an eyeball.
func TestBridgedFloatToolsReuseTheirOwnLabel(t *testing.T) {
	prdash := "/store/prdash"
	p := keysPaths()
	p.Prdash = &prdash
	for _, tc := range []struct {
		name string
		bind string
		tool string
	}{
		{"prdash", prdashBind(p), "prdash"},
		{"lazygit", lazygitBind(p), "lazygit"},
		{"yazi", yaziBind(p), "yazi"},
		{"btop", btopBind(p), "btop"},
		{"k9s", k9sBind(p), "k9s"},
	} {
		if !strings.Contains(tc.bind, "set -p @og_tool_float 1") {
			t.Fatalf("%s: bind does not mark the float @og_tool_float: %q", tc.name, tc.bind)
		}
		if !strings.Contains(tc.bind, "set -p @pane_label "+tc.tool) {
			t.Fatalf("%s: bind does not stamp @pane_label %s: %q", tc.name, tc.tool, tc.bind)
		}
		if !strings.Contains(tc.bind, floatLookup(tc.tool)) {
			t.Fatalf("%s: bind does not gate on %s: %q", tc.name, floatLookup(tc.tool), tc.bind)
		}
		if !strings.Contains(tc.bind, bridgeGate) {
			t.Fatalf("%s: bind does not gate on %s: %q", tc.name, bridgeGate, tc.bind)
		}
		want := `run-shell "tmux select-pane -t #{q:` + floatRegister(tc.tool) + `}"`
		if !strings.Contains(tc.bind, want) {
			t.Fatalf("%s: bind has no focus branch %q: %q", tc.name, want, tc.bind)
		}
	}
}

// An absent optional tool must leave the template line's newline alone, so the
// output keeps exactly one empty line where the bind would have been.
func TestOptionalBindsCarryNoTrailingNewline(t *testing.T) {
	p := keysPaths()
	if got := carouselBind(p); got != "" {
		t.Fatalf("carouselBind with no toggle = %q, want empty", got)
	}
	if got := prdashBind(p); got != "" {
		t.Fatalf("prdashBind with no prdash = %q, want empty", got)
	}
	toggle, prdash := "/store/tmux-claude-images", "/store/prdash"
	p.CarouselToggle, p.Prdash = &toggle, &prdash
	for name, got := range map[string]string{
		"carouselBind": carouselBind(p),
		"prdashBind":   prdashBind(p),
	} {
		if got == "" || strings.HasSuffix(got, "\n") {
			t.Fatalf("%s = %q, want one line with no trailing newline", name, got)
		}
	}
	want := "bind -N 'Sidebar: image carousel' I run-shell '/store/tmux-sidebar images #{q:pane_id}'"
	if got := carouselBind(p); got != want {
		t.Fatalf("carouselBind = %q, want %q", got, want)
	}
}

func TestEnrichCardBindUsesRawIcons(t *testing.T) {
	cfg := &config.Config{Enrich: config.Enrich{Icons: map[string]string{"linear": "L#"}}}
	got := enrichCardBind(cfg, keysPaths())
	if !strings.Contains(got, `--icon-linear 'L#' --icon-github '`+enrichIconDefaults["github"]+`'`) {
		t.Fatalf("override or default icon missing: %q", got)
	}
	if strings.Contains(got, "L##") {
		t.Fatalf("card must carry the raw dialect: %q", got)
	}
}

// config/tmux.conf.reference.nix spells out the same gate by hand.
func TestBridgeGateNotPlacedValue(t *testing.T) {
	const want = "#{&&:#{&&:#{@bridge_win},#{@bridge_pane}},#{!:#{@bridge_placed}}}"
	if bridgeGateNotPlaced != want {
		t.Fatalf("bridgeGateNotPlaced = %q, want %q", bridgeGateNotPlaced, want)
	}
}

// In a mirror window with a known repo the bind runs prdash locally through
// tmux-prdash-mirror; every other case keeps today's remote-leg bind
// byte for byte.
func TestPrdashBindOpensLocallyInMirrorWithRepo(t *testing.T) {
	prdash := "/store/prdash"
	p := keysPaths()
	p.Prdash = &prdash
	got := prdashBind(p)

	prefix := `bind-key -N 'Open PR dashboard' p if-shell -F '#{&&:#{&&:#{@bridge_win},#{@bridge_pane}},#{@bridge_repo}}' { set -wF @og_prdash_origin "#{@bridge_pane}" ; `
	if !strings.HasPrefix(got, prefix) {
		t.Fatalf("bind prefix =\n%q\nwant prefix\n%q", got, prefix)
	}

	local := floatReuse("prdash", floatNewPaneGuard(floatFull, "",
		`/store/tmux-prdash-mirror /store/prdash /store/ctl \; set -p @pane_label prdash`))
	if !strings.Contains(got, prefix+local+" } {") {
		t.Fatalf("local branch missing:\n%q\nwant\n%q", got, local)
	}

	oldElse := bridgedFloatToolBody(p, "prdash", floatFull, "-c '#{pane_current_path}' ",
		`/store/prdash \; set -p @pane_label prdash`)
	if !strings.HasSuffix(got, " { "+oldElse+" }") {
		t.Fatalf("else block drifted from bridgedFloatToolBody:\n%q", got)
	}
}

// The body split must leave every other tool's bind unchanged.
func TestBridgedFloatToolIsKeyPlusBody(t *testing.T) {
	p := keysPaths()
	want := "bind-key -N 'Open btop' b " + bridgedFloatToolBody(p, "btop", floatFull, "", `btop \; set -p @pane_label btop`)
	if got := btopBind(p); got != want {
		t.Fatalf("btopBind =\n%q\nwant\n%q", got, want)
	}
}

// The Nix table in config/tmux.conf.nix carries the same default; the
// extraction check diffs the two renderings, this pins the Go side.
func TestEnrichIconDefaultsPRGlyph(t *testing.T) {
	if got := enrichIconDefaults["pr"]; got != "" {
		t.Errorf(`enrichIconDefaults["pr"] = %U, want U+F407 (nf-oct-git_pull_request)`, []rune(got))
	}
}

// The enrich card is not bridged, so TestBridgedFloatToolsReuseTheirOwnLabel
// never sees it; it must still carry the marker Ctrl-hjkl keys on (#1422).
func TestEnrichCardMarksToolFloat(t *testing.T) {
	got := enrichCardBind(&config.Config{}, keysPaths())
	if !strings.Contains(got, "set -p @og_tool_float 1") {
		t.Fatalf("enrich card bind lacks @og_tool_float: %q", got)
	}
}
