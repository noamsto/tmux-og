package project

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	openKey      = "github.com/noamsto/tmux-og"
	openRO       = "/fake/og-remote-open"
	openHubID    = "$7"
	openLabPath  = "/srv/wt/feat-x"
	openHomePath = "/home/u/wt/feat-x"
)

var openLeaf = LeafName(openKey)

type openFixture struct {
	t      *testing.T
	f      *fakeTmux
	env    map[string]string
	probes []HostProbe
	asked  []string
	opt    OpenOptions
	stdout strings.Builder
	stderr strings.Builder
}

// newOpenFixture answers the routing probe with probes (only those of the hosts asked) and keeps
// the lock file in a temp dir.
func newOpenFixture(t *testing.T, probes ...HostProbe) *openFixture {
	x := &openFixture{t: t, f: newFakeTmux(t), env: map[string]string{"TMUX_TMPDIR": t.TempDir()}, probes: probes}
	x.opt = OpenOptions{
		Branch:     "feat/x",
		Project:    openKey,
		RemoteOpen: openRO,
		Getenv:     func(k string) string { return x.env[k] },
		Wait:       time.Second,
		Poll:       time.Millisecond,
		Probe: func(_ context.Context, _ Config, _ Runner, hosts []string) ([]HostProbe, []string) {
			x.asked = append(x.asked, hosts...)
			var out []HostProbe
			var unreachable []string
			for _, p := range x.probes {
				if !slices.Contains(hosts, p.Host) {
					continue
				}
				out = append(out, p)
				if p.Err != nil {
					unreachable = append(unreachable, p.Host)
				}
			}
			return out, unreachable
		},
	}
	return x
}

func (x *openFixture) run() int {
	return Open(context.Background(), &x.stdout, &x.stderr, Config{BridgeHosts: []string{"lab"}}, x.f, x.opt)
}

// hub answers the hub lookup with an existing stamped hub $7 named tmux-og.
func (x *openFixture) hub() {
	x.f.on(listSessions, "", fakeOut(openHubID+"|tmux-og\n"))
	x.f.on(stampOf(openHubID), "", fakeOut(openKey+"\n"))
	x.f.on([]string{"tmux", "display-message", "-p", "-t", openHubID}, "", fakeOut("tmux-og\n"))
}

// focusOK answers the focus calls.
func (x *openFixture) focusOK() {
	x.f.on([]string{"tmux", "select-window"}, "", fakeOut(""))
	x.f.on([]string{"tmux", "switch-client"}, "", fakeOut(""))
}

func (x *openFixture) scan(replies ...fakeReply) {
	x.f.on([]string{"tmux", "list-panes", "-a"}, "", fakeSeq(replies...))
}

func (x *openFixture) remoteOpenArgv() []string {
	x.t.Helper()
	for _, c := range x.f.log() {
		if hasPrefix(c.Argv, []string{openRO}) {
			return c.Argv
		}
	}
	x.t.Fatalf("no remote-open exec; log %q", x.f.log())
	return nil
}

func (x *openFixture) scriptIndex(sub string) int {
	return slices.IndexFunc(x.f.log(), func(c fakeCall) bool { return c.Script != "" && strings.Contains(c.Script, sub) })
}

func (x *openFixture) scriptCount(sub string) int {
	n := 0
	for _, c := range x.f.log() {
		if c.Script != "" && strings.Contains(c.Script, sub) {
			n++
		}
	}
	return n
}

func (x *openFixture) lastCall() []string {
	log := x.f.log()
	return log[len(log)-1].Argv
}

// openScanRow is one pane's scan row and dir row; ParseScan merges them by pane id wherever they sit.
func openScanRow(sid, win, pane, host, sess, remotePane, dir string) string {
	return fmt.Sprintf("%s|%s|%s|1|%s|/tmp/og-into-1.sock|%s|%s\n%s|%s\n", sid, win, pane, remotePane, host, sess, pane, dir)
}

func openLab(wins ...Window) HostProbe {
	return HostProbe{Host: "lab", Snapshots: []Snapshot{{
		Host: "lab", Key: openKey, RepoPath: "/srv/tmux-og",
		Worktrees: []Worktree{{Path: openLabPath, Branch: "feat/x", Windows: wins}},
	}}}
}

func openLocal(path string, wins ...Window) HostProbe {
	return HostProbe{Host: LocalHost, Snapshots: []Snapshot{{
		Host: LocalHost, Key: openKey, RepoPath: "/home/u/tmux-og",
		Worktrees: []Worktree{{Path: path, Branch: "feat/x", Windows: wins}},
	}}}
}

const (
	leafScriptMark   = "@og_project_leaf"
	newWindowMark    = "t new-window"
	windowPanesMark  = "P|#{pane_id}"
	leafMirrorWindow = "@20"
)

func TestOpenRefusesUnsafeInputBeforeAnyCall(t *testing.T) {
	for name, mut := range map[string]func(*openFixture){
		"branch": func(x *openFixture) { x.opt.Branch = "a b" },
		"host":   func(x *openFixture) { x.opt.Host = "-oProxyCommand=x" },
		"path": func(x *openFixture) {
			p := openLab()
			p.Snapshots[0].Worktrees[0].Path = "/x y"
			x.probes = []HostProbe{p}
		},
	} {
		t.Run(name, func(t *testing.T) {
			x := newOpenFixture(t, openLab())
			mut(x)
			if code := x.run(); code == 0 {
				t.Fatalf("exit 0, want refusal; stderr %q", x.stderr.String())
			}
			if n := len(x.f.log()); n != 0 {
				t.Errorf("%d runner calls, want 0: %q", n, x.f.log())
			}
		})
	}
}

func TestOpenUnreachableHostFailsFast(t *testing.T) {
	lab := HostProbe{Host: "lab", Err: errors.New("ssh: connect to host lab: timed out")}
	x := newOpenFixture(t, openLocal(openHomePath), lab)
	x.opt.Host = "lab"
	if code := x.run(); code == 0 {
		t.Fatal("exit 0, want failure")
	}
	if !slices.Equal(x.asked, []string{"lab"}) {
		t.Errorf("probed %q, want only lab", x.asked)
	}
	if want := probeState(lab); !strings.Contains(x.stderr.String(), clean(want)) {
		t.Errorf("stderr %q lacks %q", x.stderr.String(), want)
	}
	if n := len(x.f.log()); n != 0 {
		t.Errorf("%d runner calls after the probe, want 0: %q", n, x.f.log())
	}
}

func TestOpenCreatesLeafWithItsFirstWindow(t *testing.T) {
	x := newOpenFixture(t, openLab())
	x.hub()
	x.focusOK()
	lockFree := false
	x.scan(fakeOut(""), func(fakeCall) (string, string, error) {
		l, err := AcquireLock(context.Background(), LockPath(openKey, x.opt.Getenv), 0, time.Millisecond)
		if err == nil {
			lockFree = true
			_ = l.Release()
		}
		return openScanRow(openHubID, leafMirrorWindow, "%30", "lab", openLeaf, "%1", openLabPath), "", nil
	})
	x.f.on([]string{"ssh"}, leafScriptMark, fakeOut("created|@1|%1\n"))
	x.f.on([]string{openRO}, "", fakeOut(""))

	if code := x.run(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
	if s := x.f.log()[x.scriptIndex(leafScriptMark)].Script; !strings.Contains(s, "new-session") {
		t.Errorf("leaf script cannot create: %q", s)
	}
	x.f.assertCount(t, 1, "ssh")
	if x.scriptCount(newWindowMark) != 0 {
		t.Error("a new-window script ran for a freshly created leaf")
	}
	want := []string{openRO, "lab", openLeaf, "--into", "tmux-og", "--project", openKey}
	if got := x.remoteOpenArgv(); !slices.Equal(got, want) {
		t.Errorf("remote-open argv = %q, want %q", got, want)
	}
	if got := x.lastCall(); !slices.Equal(got, []string{"tmux", "select-window", "-t", leafMirrorWindow}) {
		t.Errorf("last call = %q, want select-window of the mirror", got)
	}
	if !lockFree {
		t.Error("the project lock was still held during the mirror wait")
	}
}

func TestOpenForeignLeafRefused(t *testing.T) {
	x := newOpenFixture(t, openLab())
	x.hub()
	x.scan(fakeOut(""))
	x.f.on([]string{"ssh"}, leafScriptMark, fakeOut("foreign\n"))
	if code := x.run(); code == 0 {
		t.Fatal("exit 0, want refusal")
	}
	if want := "lab/" + openLeaf + " exists but is not this project's leaf"; !strings.Contains(x.stderr.String(), want) {
		t.Errorf("stderr %q lacks %q", x.stderr.String(), want)
	}
	x.f.assertCount(t, 0, openRO)
}

func TestOpenPresentLeafReusesWindowOfPath(t *testing.T) {
	for name, row := range map[string]string{
		"by root": "W|@4|%9|0|" + openLabPath + "|/elsewhere\n",
		"by cwd":  "W|@4|%9|0||" + openLabPath + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			x := newOpenFixture(t, openLab())
			x.hub()
			x.focusOK()
			x.scan(fakeOut(""), fakeOut(openScanRow(openHubID, leafMirrorWindow, "%30", "lab", openLeaf, "%9", openLabPath)))
			x.f.on([]string{"ssh"}, leafScriptMark, fakeOut("present\n"+row))
			x.f.on([]string{openRO}, "", fakeOut(""))
			if code := x.run(); code != 0 {
				t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
			}
			if x.scriptCount(newWindowMark) != 0 {
				t.Error("a new-window script ran though the leaf had a window of the path")
			}
			x.f.assertCount(t, 1, openRO)
			if got := x.lastCall(); !slices.Equal(got, []string{"tmux", "select-window", "-t", leafMirrorWindow}) {
				t.Errorf("last call = %q", got)
			}
		})
	}
}

func TestOpenPresentLeafAddsWindowAfterPickup(t *testing.T) {
	x := newOpenFixture(t, openLab())
	x.hub()
	x.focusOK()
	x.scan(fakeOut(""),
		fakeOut(openScanRow(openHubID, "@19", "%29", "lab", openLeaf, "%9", "/srv/other")),
		fakeOut(openScanRow(openHubID, "@19", "%29", "lab", openLeaf, "%9", "/srv/other")+
			openScanRow(openHubID, leafMirrorWindow, "%30", "lab", openLeaf, "%11", openLabPath)))
	x.f.on([]string{"ssh"}, leafScriptMark, fakeOut("present\nW|@4|%9|0|/srv/other|/srv/other\n"))
	x.f.on([]string{"ssh"}, newWindowMark, fakeOut("created|@5|%11\n"))
	x.f.on([]string{openRO}, "", fakeOut(""))
	if code := x.run(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
	pickup, create := x.f.index(openRO), x.scriptIndex(newWindowMark)
	if pickup < 0 || create < 0 || pickup > create {
		t.Errorf("pickup at %d, new-window at %d: want pickup first", pickup, create)
	}
	if got := x.lastCall(); !slices.Equal(got, []string{"tmux", "select-window", "-t", leafMirrorWindow}) {
		t.Errorf("last call = %q, want the created window's mirror", got)
	}
}

func TestOpenMirrorTimeoutLeavesWorktree(t *testing.T) {
	x := newOpenFixture(t, openLab())
	x.opt.Wait = 30 * time.Millisecond
	x.hub()
	x.scan(fakeOut(""))
	x.f.on([]string{"ssh"}, leafScriptMark, fakeOut("created|@1|%1\n"))
	x.f.on([]string{openRO}, "", fakeOut(""))
	if code := x.run(); code == 0 {
		t.Fatal("exit 0, want timeout")
	}
	for _, want := range []string{"@1", "did not appear within", "og project open"} {
		if !strings.Contains(x.stderr.String(), want) {
			t.Errorf("stderr %q lacks %q", x.stderr.String(), want)
		}
	}
	for _, c := range x.f.log() {
		if slices.Contains(c.Argv, "kill-window") || slices.Contains(c.Argv, "kill-session") || strings.Contains(c.Script, "kill-") {
			t.Errorf("rollback call %q", c.Argv)
		}
	}
}

func TestOpenExistingDirMirrorNeedsNoRemoteCall(t *testing.T) {
	x := newOpenFixture(t, openLab())
	x.hub()
	x.focusOK()
	x.f.on([]string{"tmux", "display-message", "-p", "-t", "$3"}, "", fakeOut("elsewhere\n"))
	x.scan(fakeOut(openScanRow("$3", "@12", "%13", "lab", openLeaf, "%2", openLabPath)))
	if code := x.run(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
	x.f.assertCount(t, 0, "ssh")
	x.f.assertCount(t, 0, openRO)
	if got := x.lastCall(); !slices.Equal(got, []string{"tmux", "select-window", "-t", "@12"}) {
		t.Errorf("last call = %q", got)
	}
}

func TestOpenNativeWindowOutsideLeaf(t *testing.T) {
	x := newOpenFixture(t, openLab(Window{Session: "work", WindowID: "@3"}))
	x.hub()
	x.focusOK()
	other := openScanRow(openHubID, "@15", "%16", "lab", "work", "%99", "/srv/wt/other")
	x.scan(fakeOut(other), fakeOut(other+openScanRow(openHubID, "@17", "%18", "lab", "work", "%41", openLabPath)))
	x.f.on([]string{"ssh"}, windowPanesMark, fakeOut("P|%40\nP|%41\n"))
	x.f.on([]string{openRO}, "", fakeOut(""))
	if code := x.run(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
	if s := x.f.log()[x.scriptIndex(windowPanesMark)].Script; !strings.Contains(s, "win='@3'") {
		t.Errorf("pane list script not for @3: %q", s)
	}
	want := []string{openRO, "lab", "work", "--into", "tmux-og", "--window", "@3", "--expect-root", openLabPath}
	if got := x.remoteOpenArgv(); !slices.Equal(got, want) {
		t.Errorf("remote-open argv = %q, want %q", got, want)
	}
	if x.scriptCount(leafScriptMark) != 0 {
		t.Error("the leaf was inspected for a native window")
	}
	if got := x.lastCall(); !slices.Equal(got, []string{"tmux", "select-window", "-t", "@17"}) {
		t.Errorf("last call = %q, want the mirror of @3's pane, not another window's", got)
	}
}

func TestOpenNativeWindowGone(t *testing.T) {
	x := newOpenFixture(t, openLab(Window{Session: "work", WindowID: "@3"}))
	x.hub()
	x.f.on([]string{"ssh"}, windowPanesMark, fakeOut(""))
	if code := x.run(); code == 0 {
		t.Fatal("exit 0, want stale-snapshot error")
	}
	if want := "window @3 is gone on lab — the snapshot is stale, re-run"; !strings.Contains(x.stderr.String(), want) {
		t.Errorf("stderr %q lacks %q", x.stderr.String(), want)
	}
	x.f.assertCount(t, 0, openRO)
}

func TestOpenLocalCreatesWindowInHub(t *testing.T) {
	x := newOpenFixture(t, openLocal(openHomePath))
	x.hub()
	x.focusOK()
	x.f.on([]string{"tmux", "list-windows", "-a"}, "", fakeOut("$1|@2|/home/u/tmux-og\n"))
	x.f.on([]string{"tmux", "new-window"}, "", fakeOut("@21\n"))
	x.f.on([]string{"tmux", "set-option", "-w"}, "", fakeOut(""))
	if code := x.run(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
	want := []string{"tmux", "new-window", "-d", "-P", "-F", "#{window_id}", "-t", openHubID + ":", "-c", openHomePath}
	i := x.f.index("tmux", "new-window")
	if i < 0 || !slices.Equal(x.f.log()[i].Argv, want) {
		t.Fatalf("new-window = %q, want %q", x.f.log(), want)
	}
	stamp := []string{"tmux", "set-option", "-w", "-t", "@21", "@git_root", openHomePath}
	if got := x.f.log()[i+1].Argv; !slices.Equal(got, stamp) {
		t.Errorf("call after new-window = %q, want %q", got, stamp)
	}
	x.f.assertCount(t, 0, "ssh")
	x.f.assertCount(t, 0, openRO)
	if got := x.lastCall(); !slices.Equal(got, []string{"tmux", "select-window", "-t", "@21"}) {
		t.Errorf("last call = %q", got)
	}
}

func TestOpenLocalSecondOpenFindsStampedWindow(t *testing.T) {
	x := newOpenFixture(t, openLocal(openHomePath))
	x.hub()
	x.focusOK()
	x.f.on([]string{"tmux", "list-windows", "-a"}, "", fakeOut("$1|@2|/home/u/tmux-og\n"+openHubID+"|@21|"+openHomePath+"\n"))
	if code := x.run(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
	x.f.assertCount(t, 0, "tmux", "new-window")
	if got := x.lastCall(); !slices.Equal(got, []string{"tmux", "select-window", "-t", "@21"}) {
		t.Errorf("last call = %q, want the stamped window", got)
	}
}

func TestOpenLocalStampFailWarnsAndContinues(t *testing.T) {
	x := newOpenFixture(t, openLocal(openHomePath))
	x.hub()
	x.focusOK()
	x.f.on([]string{"tmux", "list-windows", "-a"}, "", fakeOut(""))
	x.f.on([]string{"tmux", "new-window"}, "", fakeOut("@21\n"))
	x.f.on([]string{"tmux", "set-option", "-w"}, "", fakeFail("invalid option\n", errors.New("exit 1")))
	if code := x.run(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
	if !strings.Contains(x.stderr.String(), "warning") || !strings.Contains(x.stderr.String(), "@git_root") {
		t.Errorf("stderr %q lacks the stamp warning", x.stderr.String())
	}
	x.f.assertCount(t, 1, "tmux", "select-window", "-t", "@21")
}

func TestOpenLocalNativeWindowFocused(t *testing.T) {
	for name, listing := range map[string]string{
		"snapshot window": "$1|@2|\n",
		"live @git_root":  "$1|@2|" + openHomePath + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			var wins []Window
			if name == "snapshot window" {
				wins = []Window{{Session: "main", WindowID: "@2"}}
			}
			x := newOpenFixture(t, openLocal(openHomePath, wins...))
			x.env["TMUX"] = "/tmp/tmux-1000/default,1,0"
			x.hub()
			x.focusOK()
			x.f.on([]string{"tmux", "list-windows", "-a"}, "", fakeOut(listing))
			if code := x.run(); code != 0 {
				t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
			}
			x.f.assertCount(t, 0, "tmux", "new-window")
			x.f.assertCount(t, 1, "tmux", "select-window", "-t", "@2")
			if got := x.lastCall(); !slices.Equal(got, []string{"tmux", "switch-client", "-t", "$1"}) {
				t.Errorf("last call = %q, want switch to the window's session", got)
			}
		})
	}
}

func TestOpenIntoIsAlwaysTheHubByID(t *testing.T) {
	x := newOpenFixture(t, openLab())
	x.env["TMUX_PANE"] = "%5"
	x.opt.Project = ""
	x.f.on([]string{"tmux", "display-message", "-p", "-t", "%5"}, "", fakeOut("$2|\n"))
	x.f.on(stampOf("$2"), "", fakeOut("\n"))
	x.f.on([]string{"git", "remote", "get-url", "origin"}, "", fakeOut("git@github.com:noamsto/tmux-og.git\n"))
	x.f.on(listSessions, "", fakeOut("$2|caller\n"+openHubID+"|tmux-og\n"))
	x.f.on(stampOf(openHubID), "", fakeOut(openKey+"\n"))
	x.f.on([]string{"tmux", "display-message", "-p", "-t", openHubID}, "", fakeOut("renamed-hub\n"))
	x.focusOK()
	x.scan(fakeOut(""), fakeOut(openScanRow(openHubID, leafMirrorWindow, "%30", "lab", openLeaf, "%1", openLabPath)))
	x.f.on([]string{"ssh"}, leafScriptMark, fakeOut("created|@1|%1\n"))
	x.f.on([]string{openRO}, "", fakeOut(""))
	if code := x.run(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
	argv := x.remoteOpenArgv()
	if i := slices.Index(argv, "--into"); i < 0 || argv[i+1] != "renamed-hub" {
		t.Errorf("--into in %q, want the hub's current name", argv)
	}
}

func TestOpenSessionProjectAndBridgeHost(t *testing.T) {
	both := []HostProbe{openLocal(openHomePath), openLab()}
	x := newOpenFixture(t, both...)
	x.env["TMUX_PANE"] = "%5"
	x.opt.Project = ""
	x.f.on([]string{"tmux", "display-message", "-p", "-t", "%5"}, "", fakeOut("$2|lab\n"))
	x.f.on(stampOf("$2"), "", fakeOut(openKey+"\n"))
	x.f.on([]string{"tmux", "display-message", "-p", "-t", "$2"}, "", fakeOut("caller\n"))
	x.hub()
	x.focusOK()
	x.scan(fakeOut(openScanRow("$2", "@12", "%13", "lab", openLeaf, "%2", openLabPath)))
	if code := x.run(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
	x.f.assertCount(t, 0, "git")
	if got := x.lastCall(); !slices.Equal(got, []string{"tmux", "select-window", "-t", "@12"}) {
		t.Errorf("last call = %q, want the lab mirror (current host breaks the tie)", got)
	}
}

func TestOpenNoProjectIsUsageError(t *testing.T) {
	x := newOpenFixture(t, openLab())
	x.opt.Project = ""
	x.f.on([]string{"git", "remote", "get-url", "origin"}, "", fakeFail("fatal: not a git repository\n", errors.New("exit 128")))
	if code := x.run(); code != 2 {
		t.Fatalf("exit %d, want 2; stderr %q", code, x.stderr.String())
	}
	if x.asked != nil {
		t.Errorf("probed %q without a project", x.asked)
	}
}

func TestOpenBoundsEveryRemoteScript(t *testing.T) {
	x := newOpenFixture(t, openLab())
	x.hub()
	x.focusOK()
	x.scan(fakeOut(""), fakeOut(openScanRow(openHubID, leafMirrorWindow, "%30", "lab", openLeaf, "%1", openLabPath)))
	x.f.on([]string{"ssh"}, leafScriptMark, fakeOut("created|@1|%1\n"))
	x.f.on([]string{openRO}, "", fakeOut(""))
	start := time.Now()
	if code := x.run(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
	scripts := 0
	for _, c := range x.f.log() {
		if c.Script == "" {
			continue
		}
		scripts++
		if c.Deadline.IsZero() || c.Deadline.After(start.Add(remoteScriptTimeout+time.Second)) {
			t.Errorf("remote script %q ran with deadline %v, want within %s", c.Argv, c.Deadline, remoteScriptTimeout)
		}
	}
	if scripts == 0 {
		t.Fatal("no remote script ran")
	}
}

func TestOpenHostVisibleBetweenWaitAndSelect(t *testing.T) {
	x := newOpenFixture(t, openLab())
	var host string
	at := -1
	x.opt.HostVisible = func(h string) { host, at = h, len(x.f.log()) }
	x.hub()
	x.focusOK()
	x.scan(fakeOut(""), fakeOut(openScanRow(openHubID, leafMirrorWindow, "%30", "lab", openLeaf, "%1", openLabPath)))
	x.f.on([]string{"ssh"}, leafScriptMark, fakeOut("created|@1|%1\n"))
	x.f.on([]string{openRO}, "", fakeOut(""))
	if code := x.run(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
	if host != "lab" {
		t.Errorf("HostVisible(%q), want lab", host)
	}
	log := x.f.log()
	lastScan := -1
	for i, c := range log {
		if hasPrefix(c.Argv, []string{"tmux", "list-panes", "-a"}) {
			lastScan = i
		}
	}
	if sel := x.f.index("tmux", "select-window"); at <= lastScan || at > sel {
		t.Errorf("HostVisible at %d, last scan %d, select-window %d", at, lastScan, sel)
	}
}

func TestOpenFocusOutsideAndInsideTmux(t *testing.T) {
	setup := func(t *testing.T) *openFixture {
		x := newOpenFixture(t, openLab())
		x.hub()
		x.f.on([]string{"tmux", "select-window"}, "", fakeOut(""))
		x.scan(fakeOut(openScanRow(openHubID, leafMirrorWindow, "%30", "lab", openLeaf, "%2", openLabPath)))
		return x
	}
	t.Run("outside", func(t *testing.T) {
		x := setup(t)
		if code := x.run(); code != 0 {
			t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
		}
		x.f.assertCount(t, 0, "tmux", "switch-client")
		if want := "attach with: tmux attach -t tmux-og"; !strings.Contains(x.stdout.String(), want) {
			t.Errorf("stdout %q lacks %q", x.stdout.String(), want)
		}
	})
	t.Run("inside, switch fails", func(t *testing.T) {
		x := setup(t)
		x.env["TMUX"] = "/tmp/tmux-1000/default,1,0"
		x.f.on([]string{"tmux", "switch-client"}, "", fakeFail("no current client\n", errors.New("exit 1")))
		var phases []string
		x.opt.Phase = func(p string) { phases = append(phases, p) }
		if code := x.run(); code != 0 {
			t.Fatalf("exit %d, want 0 despite switch-client failing; stderr %q", code, x.stderr.String())
		}
		if got := x.lastCall(); !slices.Equal(got, []string{"tmux", "switch-client", "-t", openHubID}) {
			t.Errorf("last call = %q", got)
		}
		x.f.assertNoCallBefore(t, []string{"tmux", "select-window"}, []string{"tmux", "switch-client"})
		// The picker keeps its popup open on a warn phase after "open"; the CLI reads stderr.
		msg := "could not switch to " + openHubID + ": no current client"
		if want := []string{"probe", "open", "warn|" + msg}; !slices.Equal(phases, want) {
			t.Errorf("phases = %q, want %q", phases, want)
		}
		if want := "og project: warning: " + msg + "\n"; x.stderr.String() != want {
			t.Errorf("stderr = %q, want %q", x.stderr.String(), want)
		}
	})
}

func TestOpenStampFailWarnsAndContinues(t *testing.T) {
	x := newOpenFixture(t, openLab())
	x.hub()
	x.focusOK()
	x.scan(fakeOut(""), fakeOut(openScanRow(openHubID, leafMirrorWindow, "%30", "lab", openLeaf, "%1", openLabPath)))
	x.f.on([]string{"ssh"}, leafScriptMark, fakeOut("stampfail\ncreated|@1|%1\n"))
	x.f.on([]string{openRO}, "", fakeOut(""))
	var phases []string
	x.opt.Phase = func(p string) { phases = append(phases, p) }
	if code := x.run(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
	if !strings.Contains(x.stderr.String(), "warning") || !strings.Contains(x.stderr.String(), "@git_root") {
		t.Errorf("stderr %q lacks the stamp warning", x.stderr.String())
	}
	if want := []string{"probe", "open", "warn|could not stamp @git_root on lab window @1; it is matched by its pane path"}; !slices.Equal(phases, want) {
		t.Errorf("phases = %q, want %q", phases, want)
	}
}

func TestOpenPickupFailureRelaysStderr(t *testing.T) {
	x := newOpenFixture(t, openLab())
	x.hub()
	x.scan(fakeOut(""))
	x.f.on([]string{"ssh"}, leafScriptMark, fakeOut("created|@1|%1\n"))
	x.f.on([]string{openRO}, "", fakeFail("og-remote-open: lab unreachable\n", errors.New("exit 1")))
	if code := x.run(); code == 0 {
		t.Fatal("exit 0, want failure")
	}
	if want := "og project: pickup failed: og-remote-open: lab unreachable"; !strings.Contains(x.stderr.String(), want) {
		t.Errorf("stderr %q lacks %q", x.stderr.String(), want)
	}
}

func TestOpenRemoteTmpdirReachesEveryScript(t *testing.T) {
	x := newOpenFixture(t, openLab())
	x.env["OG_REMOTE_TMPDIR"] = "/tmp/og-scratch"
	x.hub()
	x.scan(fakeOut(""))
	x.f.on([]string{"ssh"}, leafScriptMark, fakeOut("foreign\n"))
	x.run()
	if s := x.f.log()[x.scriptIndex(leafScriptMark)].Script; !strings.Contains(s, "tmpdir='/tmp/og-scratch'") {
		t.Errorf("leaf script ignores OG_REMOTE_TMPDIR: %q", s)
	}

	x = newOpenFixture(t, openLab())
	x.env["OG_REMOTE_TMPDIR"] = "/tmp/a b"
	if code := x.run(); code == 0 {
		t.Fatal("exit 0 with an unsafe OG_REMOTE_TMPDIR")
	}
	if n := len(x.f.log()); n != 0 {
		t.Errorf("%d runner calls with an unsafe OG_REMOTE_TMPDIR, want 0", n)
	}
}

func (x *openFixture) mirrorSuccess() {
	x.hub()
	x.f.on([]string{"tmux", "select-window"}, "", fakeOut(""))
	x.f.on([]string{"tmux", "switch-client"}, "", fakeOut(""))
	x.scan(fakeOut(openScanRow(openHubID, leafMirrorWindow, "%30", "lab", openLeaf, "%2", openLabPath)))
}

func TestRunOpenReturnsTheErrorOpenPrints(t *testing.T) {
	for name, mut := range map[string]func(*openFixture){
		"usage":   func(x *openFixture) { x.opt.Branch = "a b" },
		"runtime": func(x *openFixture) { x.opt.Project = "no/such/project" },
	} {
		t.Run(name, func(t *testing.T) {
			x := newOpenFixture(t, openLab())
			mut(x)
			x.hub()
			err := RunOpen(context.Background(), &x.stdout, &x.stderr, Config{BridgeHosts: []string{"lab"}}, x.f, x.opt)
			if err == nil {
				t.Fatal("RunOpen returned nil")
			}
			if x.stderr.Len() != 0 {
				t.Errorf("RunOpen wrote %q to stderr, want the error returned only", x.stderr.String())
			}
			y := newOpenFixture(t, openLab())
			mut(y)
			y.hub()
			code := y.run()
			if want := "og project: " + clean(err.Error()) + "\n"; y.stderr.String() != want {
				t.Errorf("Open printed %q, want %q", y.stderr.String(), want)
			}
			if _, usage := errors.AsType[usageError](err); usage != (code == 2) {
				t.Errorf("usage error %v but exit code %d", usage, code)
			}
		})
	}
}

func TestOpenClientSwitchesThatClient(t *testing.T) {
	x := newOpenFixture(t, openLab())
	x.mirrorSuccess()
	x.env["TMUX"] = "/tmp/tmux-1000/default,1,0"
	x.opt.Client = "c1"
	if code := x.run(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
	if got, want := x.lastCall(), []string{"tmux", "switch-client", "-c", "c1", "-t", openHubID}; !slices.Equal(got, want) {
		t.Errorf("last call = %q, want %q", got, want)
	}
}

func TestOpenNoClientKeepsTheSwitchArgv(t *testing.T) {
	x := newOpenFixture(t, openLab())
	x.mirrorSuccess()
	x.env["TMUX"] = "/tmp/tmux-1000/default,1,0"
	if code := x.run(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
	if got, want := x.lastCall(), []string{"tmux", "switch-client", "-t", openHubID}; !slices.Equal(got, want) {
		t.Errorf("last call = %q, want %q", got, want)
	}
}

func TestOpenRefusesAnUnsafeClientBeforeAnyCall(t *testing.T) {
	for _, c := range []string{"-t", "a b", "a\tb", "a\x1bb", "a\nb"} {
		t.Run(strings.ReplaceAll(c, "\x1b", "ESC"), func(t *testing.T) {
			x := newOpenFixture(t, openLab())
			x.opt.Client = c
			if code := x.run(); code != 2 {
				t.Fatalf("exit %d, want 2; stderr %q", code, x.stderr.String())
			}
			if n := len(x.f.log()); n != 0 {
				t.Errorf("%d runner calls, want 0: %q", n, x.f.log())
			}
		})
	}
}

func TestOpenPhaseOrder(t *testing.T) {
	x := newOpenFixture(t, openLab())
	x.mirrorSuccess()
	var phases []string
	x.opt.Phase = func(p string) { phases = append(phases, p) }
	if code := x.run(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
	if want := []string{"probe", "open"}; !slices.Equal(phases, want) {
		t.Errorf("phases = %q, want %q", phases, want)
	}
}

func TestOpenNilPhaseDoesNotPanic(t *testing.T) {
	x := newOpenFixture(t, openLab())
	x.mirrorSuccess()
	x.opt.Phase = nil
	if code := x.run(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
}
