package remoteopen

import (
	"errors"
	"testing"
)

func TestLeafGuard(t *testing.T) {
	const (
		key      = "github.com/o/r"
		leafMsg  = "og-remote-open: lab/og-r-1 is a project leaf — use og project open"
		hubMsg   = "og-remote-open: lab/og-r-1 is a project hub — only --window @<id> may place one of its windows"
		mirror   = "og-remote-open: window @3 of lab/og-r-1 is a bridge mirror — refusing to mirror a mirror"
		rootGone = "og-remote-open: window @3 of lab/og-r-1 no longer shows /a — reopen it from the picker"
	)
	var (
		dedicated = []string{"lab", "og-r-1"}
		plain     = []string{"lab", "og-r-1", "--into", "L"}
		optSel    = []string{"lab", "og-r-1", "--into", "L", "--window", "@crew_branch=x"}
		idSel     = []string{"lab", "og-r-1", "--into", "L", "--window", "@3"}
		idRoot    = []string{"lab", "og-r-1", "--into", "L", "--window", "@3", "--expect-root", "/a"}
		projEq    = []string{"lab", "og-r-1", "--into", "L", "--project", key}
		projOther = []string{"lab", "og-r-1", "--into", "L", "--project", "github.com/o/other"}
	)
	leaf := probeResult{Sess: "og-r-1", SID: "$4", Leaf: key}
	hub := probeResult{Sess: "og-r-1", SID: "$4", Hub: key}
	unstamped := probeResult{Sess: "og-r-1", SID: "$4"}
	with := func(pr probeResult, f func(*probeResult)) probeResult { f(&pr); return pr }
	cases := []struct {
		name string
		argv []string
		pr   probeResult
		want string
	}{
		{"no sid fails open", dedicated, with(leaf, func(p *probeResult) { p.SID = "" }), ""},
		{"garbage sid fails open", dedicated, with(leaf, func(p *probeResult) { p.SID = "garbage" }), ""},
		{"bare $ fails open", dedicated, with(leaf, func(p *probeResult) { p.SID = "$" }), ""},
		{"non-numeric sid fails open", dedicated, with(leaf, func(p *probeResult) { p.SID = "$x" }), ""},
		{"hub without sid fails open", plain, with(hub, func(p *probeResult) { p.SID = "" }), ""},
		{"unstamped dedicated", dedicated, unstamped, ""},
		{"unstamped plain", plain, unstamped, ""},
		{"unstamped option selector", optSel, unstamped, ""},
		{"unstamped id selector", idSel, unstamped, ""},
		{"unstamped id selector ignores mirror", idSel, with(unstamped, func(p *probeResult) { p.WinBridge = "1" }), ""},
		{"unstamped root moved", idRoot, with(unstamped, func(p *probeResult) { p.WinRoot = "/b" }), rootGone},
		{"unstamped root mirror window", idRoot, with(unstamped, func(p *probeResult) { p.WinBridge = "1"; p.WinRoot = "/a" }), mirror},
		{"unstamped root matches", idRoot, with(unstamped, func(p *probeResult) { p.WinRoot = "/a" }), ""},
		{"unstamped root without sid fails open", idRoot, with(unstamped, func(p *probeResult) { p.SID = ""; p.WinRoot = "/b" }), ""},
		{"leaf dedicated", dedicated, leaf, leafMsg},
		{"leaf plain", plain, leaf, leafMsg},
		{"leaf id selector", idSel, leaf, leafMsg},
		{"leaf other project", projOther, leaf, leafMsg},
		{"leaf own project", projEq, leaf, ""},
		{"hub dedicated", dedicated, hub, hubMsg},
		{"hub plain", plain, hub, hubMsg},
		{"hub option selector", optSel, hub, hubMsg},
		{"hub project pair", projEq, hub, hubMsg},
		{"hub mirror window", idSel, with(hub, func(p *probeResult) { p.WinBridge = "1" }), mirror},
		{"hub mirror window with root", idRoot, with(hub, func(p *probeResult) { p.WinBridge = "1"; p.WinRoot = "/a" }), mirror},
		{"hub root moved", idRoot, with(hub, func(p *probeResult) { p.WinRoot = "/b" }), rootGone},
		{"hub root missing", idRoot, hub, rootGone},
		{"hub id selector", idSel, hub, ""},
		{"hub id selector ignores root", idSel, with(hub, func(p *probeResult) { p.WinRoot = "/b" }), ""},
		{"hub root matches", idRoot, with(hub, func(p *probeResult) { p.WinRoot = "/a" }), ""},
		{"both stamps plain", plain, with(leaf, func(p *probeResult) { p.Hub = key }), leafMsg},
		{"both stamps own project", projEq, with(leaf, func(p *probeResult) { p.Hub = key }), hubMsg},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o, err := ParseArgs(tc.argv, Env{})
			if err != nil {
				t.Fatal(err)
			}
			err = leafGuard(o, tc.pr)
			got := ""
			if err != nil {
				if _, ok := errors.AsType[*UsageError](err); !ok {
					t.Fatalf("error %T, want *UsageError", err)
				}
				got = err.Error()
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}
