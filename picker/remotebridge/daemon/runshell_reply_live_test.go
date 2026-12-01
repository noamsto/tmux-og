package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/noamsto/tmux-og/controlmode"
)

// pairRig is one subtest's window on the shared isolated server: its own
// window, so the window-wide float/side lookups never see another subtest's
// fixture.
type pairRig struct {
	tmux func(args ...string) *exec.Cmd
	win  string
	base string
	fix  string
}

func (r *pairRig) run(t *testing.T, args ...string) string {
	t.Helper()
	return strings.TrimSpace(tmuxMust(t, r.tmux, args...))
}

func (r *pairRig) active(t *testing.T) string {
	t.Helper()
	return r.run(t, "display-message", "-p", "-t", r.win, "#{pane_id}")
}

func (r *pairRig) paneGone(t *testing.T, pane string) bool {
	t.Helper()
	return !slices.Contains(strings.Fields(r.run(t, "list-panes", "-a", "-F", "#{pane_id}")), pane)
}

func (r *pairRig) register(t *testing.T, opt string) string {
	t.Helper()
	return r.run(t, "show-options", "-wqv", "-t", r.win, opt)
}

type pairShape struct {
	name string
	// float labels a floating fixture pane with that tool; side adds a tiled
	// crew-dash-side pane instead. Both stay inactive: the focus branches have
	// to move the active pane for their foreground run-shell to be observable.
	float string
	side  bool
	cmds  func(t *testing.T, r *pairRig) []string
	// ran asserts the shape's branch took effect; a shape that missed its
	// foreground run-shell proves nothing about the deferred guard.
	ran func(t *testing.T, r *pairRig)
	// reply, when set, inspects the first command's own reply body.
	reply func(t *testing.T, body string)
}

func ranFocus(tool string) func(*testing.T, *pairRig) {
	return func(t *testing.T, r *pairRig) {
		t.Helper()
		if got := r.register(t, floatRegister(tool)); got != r.fix {
			t.Errorf("%s register = %q, want fixture %q: focus branch did not run", tool, got, r.fix)
		}
		if got := r.active(t); got != r.fix {
			t.Errorf("active pane = %q, want fixture %q: foreground run-shell did not run", got, r.fix)
		}
	}
}

func ranKill(tool string) func(*testing.T, *pairRig) {
	return func(t *testing.T, r *pairRig) {
		t.Helper()
		if got := r.register(t, floatRegister(tool)); got != r.fix {
			t.Errorf("%s register = %q, want fixture %q: branch did not run", tool, got, r.fix)
		}
		if !r.paneGone(t, r.fix) {
			t.Errorf("fixture %s still alive: foreground run-shell did not run", r.fix)
		}
	}
}

// ranSideKept: a plain crew-dash toggle with only a side pane opens the float
// and must leave the side pane alone. The float's stub exits at once, so this
// asserts the side pane survives, not the float.
func ranSideKept(t *testing.T, r *pairRig) {
	t.Helper()
	if r.paneGone(t, r.fix) {
		t.Errorf("side fixture %s was closed: a plain crew-dash toggle must leave the side pane", r.fix)
	}
}

// TestRunShellReplyPairing drives every run-shell shape the daemon sends, plus
// synthetic ones it does not, through the production ctlConn against a live
// tmux and checks the reply accounting stays paired: the batch's last reply is
// its own barrier-ordered display-message, the next command's reply is not
// shifted, and every written command's block was consumed.
//
// It is red-capable on both sides of upstream e2d9d94d (foreground run-shell
// defers its %begin). The evidence runs need an unwrapped tmux first on PATH:
// the .#default wrapper loads og's tmux.conf into the isolated server.
// OG_EXPECT_GUARD=deferred|legacy asserts which behaviour that tmux has.
func TestRunShellReplyPairing(t *testing.T) {
	requireLiveTmux(t)

	stubDir := t.TempDir()
	for _, bin := range []string{"theme-toggle", "tmux-pr-enrich", "tmux-claude-images", "crew", "yazi", "prdash", "tmux-sidebar", "aeye"} {
		writeStub(t, filepath.Join(stubDir, bin), "#!/bin/sh\nexit 0\n")
	}
	tmux := startIsolatedTmux(t,
		"PATH="+stubDir+":"+os.Getenv("PATH"),
		"CLAUDE_STATUS_DIR="+privateDir(t),
		"XDG_DATA_HOME="+privateDir(t))
	// The og wrapper loads its tmux.conf into the scratch server, and its
	// @sidebar_bin would route verb-sidebar-dash away from the foreground
	// run-shell this test exists to exercise.
	if v := strings.TrimSpace(tmuxMust(t, tmux, "show-options", "-gqv", "@sidebar_bin")); v != "" {
		t.Fatalf("isolated server loaded a config (@sidebar_bin=%q): put an unwrapped tmux first on PATH", v)
	}

	const cwd = "'#{pane_current_path}'"
	build := func(verb string, args ...string) func(*testing.T, *pairRig) []string {
		return func(t *testing.T, r *pairRig) []string {
			t.Helper()
			cmds, err := verbs[verb].build(r.base, r.win, "w", args)
			if err != nil {
				t.Fatal(err)
			}
			return cmds
		}
	}
	single := func(f func(t *testing.T, r *pairRig) string) func(*testing.T, *pairRig) []string {
		return func(t *testing.T, r *pairRig) []string { return []string{f(t, r)} }
	}
	lit := func(cmds ...string) func(*testing.T, *pairRig) []string {
		return func(*testing.T, *pairRig) []string { return cmds }
	}

	shapes := []pairShape{
		{name: "float-focus", float: "yazi",
			cmds: single(func(t *testing.T, r *pairRig) string { return floatToolCommand(r.base, r.win, "yazi", cwd, false) }),
			ran:  ranFocus("yazi")},
		{name: "float-toggle-kill", float: "yazi",
			cmds: single(func(t *testing.T, r *pairRig) string { return floatToolCommand(r.base, r.win, "yazi", cwd, true) }),
			ran:  ranKill("yazi")},
		{name: "float-toggle-side-kept", side: true,
			cmds: single(func(t *testing.T, r *pairRig) string { return floatToolCommand(r.base, r.win, "crew-dash", cwd, true) }),
			ran:  ranSideKept},
		{name: "side-focus", side: true,
			cmds: single(func(t *testing.T, r *pairRig) string { return sideToolCommand(r.base, r.win, cwd, false) }),
			ran:  ranFocus(remoteToolSide)},
		{name: "verb-tool", float: "yazi", cmds: build("tool", "yazi"), ran: ranFocus("yazi")},
		{name: "verb-sidebar-dash", float: "crew-dash", cmds: build("sidebar", "dash"), ran: ranKill("crew-dash")},
		{name: "verb-sidebar-images", cmds: build("sidebar", "images")},
		{name: "verb-sidebar-toggle", cmds: build("sidebar", "toggle")},
		{name: "verb-theme", cmds: build("theme", "dark")},
		{name: "verb-enrich-refresh", cmds: build("enrich-refresh")},
		{name: "verb-carousel", cmds: build("carousel")},
		{name: "origin-probe", cmds: single(func(t *testing.T, r *pairRig) string {
			cmd, ok := originProbeCmd(r.win)
			if !ok {
				t.Fatalf("originProbeCmd(%q) rejected the window id", r.win)
			}
			return cmd
		})},
		{name: "themesync", cmds: lit("run-shell -b " + tmuxQuote("exec /bin/sh -c "+tmuxQuote(themeApplyScript("dark"))))},
		{name: "fg-run-shell", cmds: lit("run-shell 'sleep 0.2; echo out'"),
			reply: func(t *testing.T, body string) {
				t.Helper()
				deferred, legacy := body == "out", body == ""
				if deferred == legacy {
					t.Fatalf("bare foreground run-shell reply = %q, want deferred (%q) or legacy (empty)", body, "out")
				}
				mode := "legacy"
				if deferred {
					mode = "deferred"
				}
				t.Logf("run-shell guard: %s", mode)
				if want := os.Getenv("OG_EXPECT_GUARD"); want != "" && want != mode {
					t.Errorf("guard mode = %s, OG_EXPECT_GUARD = %s", mode, want)
				}
			}},
		{name: "run-shell-true", cmds: lit("run-shell true")},
		{name: "list-with-run-shell", cmds: lit("set -w @x 1 ; run-shell 'echo inlist' ; display-message -p x")},
		{name: "run-shell-C", cmds: lit("run-shell -C 'display-message -p inner'")},
		{name: "if-shell-run-shell", cmds: lit(`if-shell -F 1 "run-shell 'sleep 0.2'"`)},
	}

	for _, sh := range shapes {
		t.Run(sh.name, func(t *testing.T) {
			rig := newPairRig(t, tmux, sh)
			conn := newLiveCtlConn(t, tmux)

			cmds := sh.cmds(t, rig)
			next := conn.rt(append(append([]string{}, cmds...), "display-message -p og-after")...)
			for i := range cmds {
				l, ok := next()
				if !ok {
					t.Fatalf("reply %d/%d missing", i+1, len(cmds))
				}
				if l.Kind == controlmode.Error {
					t.Errorf("reply %d (%q) is an error: %q", i+1, cmds[i], l.Data)
				}
				if i == 0 && sh.reply != nil {
					sh.reply(t, strings.TrimSpace(string(l.Data)))
				}
			}
			l, ok := next()
			if !ok || l.Kind != controlmode.End || strings.TrimSpace(string(l.Data)) != "og-after" {
				t.Fatalf("barrier-ordered reply: ok=%v kind=%v data=%q, want End og-after", ok, l.Kind, l.Data)
			}

			l, ok = conn.rt("display-message -p og-final")()
			if !ok || l.Kind != controlmode.End || strings.TrimSpace(string(l.Data)) != "og-final" {
				t.Fatalf("follow-up reply: ok=%v kind=%v data=%q, want End og-final", ok, l.Kind, l.Data)
			}

			conn.st.mu.Lock()
			seen, sent := conn.st.seen, conn.st.sent
			conn.st.mu.Unlock()
			if seen != sent-1 {
				t.Errorf("seen = %d, sent = %d: want every block but the final barrier's consumed", seen, sent)
			}
			if sh.ran != nil {
				sh.ran(t, rig)
			}
		})
	}
}

func newLiveCtlConn(t *testing.T, tmux func(args ...string) *exec.Cmd) *ctlConn {
	t.Helper()
	cmd := tmux("-C", "attach-session", "-t", "w")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("control client: %v", err)
	}
	c := newCtlConn(&ctlProcess{cmd: cmd, in: in, out: out})
	c.replyTimeout = liveReplyTimeout
	c.bind(NewRouter())
	t.Cleanup(c.close)
	return c
}

func newPairRig(t *testing.T, tmux func(args ...string) *exec.Cmd, sh pairShape) *pairRig {
	t.Helper()
	r := &pairRig{tmux: tmux}
	ids := strings.Split(r.run(t, "new-window", "-d", "-t", "w:", "-P", "-F", "#{window_id}|#{pane_id}"), "|")
	if len(ids) != 2 {
		t.Fatalf("new-window ids = %q", ids)
	}
	r.win, r.base = ids[0], ids[1]
	t.Cleanup(func() { _ = tmux("kill-window", "-t", r.win).Run() })

	label := sh.float
	switch {
	case sh.side:
		r.fix = r.run(t, "split-window", "-d", "-t", r.base, "-P", "-F", "#{pane_id}", "exec cat")
		label = remoteToolSide
	case sh.float != "":
		r.fix = r.run(t, "new-pane", "-t", r.base, "-P", "-F", "#{pane_id}", "exec cat")
	}
	if r.fix == "" {
		return r
	}
	r.run(t, "set-option", "-p", "-t", r.fix, "@pane_label", label)
	r.run(t, "select-pane", "-t", r.base)
	if got := r.active(t); got != r.base {
		t.Fatalf("active pane = %q, want base %q before the shape runs", got, r.base)
	}
	return r
}
