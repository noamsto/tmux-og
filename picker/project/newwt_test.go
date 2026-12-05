package project

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

const newSHA = "0000000000000000000000000000000000000000"

// newFixture drives New the way openFixture drives Open: a fake runner, a Getenv map and a probe
// that answers only the asked hosts.
type newFixture struct {
	t      *testing.T
	f      *fakeTmux
	env    map[string]string
	probes []HostProbe
	asked  []string
	opt    NewOptions
	stdout strings.Builder
	stderr strings.Builder
}

func newNewFixture(t *testing.T, probes ...HostProbe) *newFixture {
	t.Helper()
	x := &newFixture{t: t, f: newFakeTmux(t), env: map[string]string{"TMUX_TMPDIR": t.TempDir()}, probes: probes}
	x.opt = NewOptions{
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

func (x *newFixture) run() int {
	return New(context.Background(), &x.stdout, &x.stderr, Config{BridgeHosts: []string{"lab"}}, x.f, x.opt)
}

// hub answers the hub lookup with an existing stamped hub $7 named tmux-og.
func (x *newFixture) hub() {
	x.f.on(listSessions, "", fakeOut(openHubID+"|tmux-og\n"))
	x.f.on(stampOf(openHubID), "", fakeOut(openKey+"\n"))
	x.f.on([]string{"tmux", "display-message", "-p", "-t", openHubID}, "", fakeOut("tmux-og\n"))
}

func (x *newFixture) focusOK() {
	x.f.on([]string{"tmux", "select-window"}, "", fakeOut(""))
	x.f.on([]string{"tmux", "switch-client"}, "", fakeOut(""))
}

func (x *newFixture) scan(replies ...fakeReply) {
	x.f.on([]string{"tmux", "list-panes", "-a"}, "", fakeSeq(replies...))
}

// onCreate answers the remote create script.
func (x *newFixture) onCreate(out string) {
	x.f.on([]string{"ssh"}, "git worktree list --porcelain", fakeOut(out))
}

// onCreateLocal answers the local create script.
func (x *newFixture) onCreateLocal(out string) {
	x.f.on([]string{"sh", "-s"}, "git worktree list --porcelain", fakeOut(out))
}

func (x *newFixture) scriptIndex(sub string) int {
	return slices.IndexFunc(x.f.log(), func(c fakeCall) bool { return c.Script != "" && strings.Contains(c.Script, sub) })
}

func (x *newFixture) scriptCount(sub string) int {
	n := 0
	for _, c := range x.f.log() {
		if c.Script != "" && strings.Contains(c.Script, sub) {
			n++
		}
	}
	return n
}

func (x *newFixture) remoteOpenArgv() []string {
	x.t.Helper()
	for _, c := range x.f.log() {
		if hasPrefix(c.Argv, []string{openRO}) {
			return c.Argv
		}
	}
	x.t.Fatalf("no remote-open exec; log %q", x.f.log())
	return nil
}

func (x *newFixture) lastCall() []string {
	log := x.f.log()
	return log[len(log)-1].Argv
}

// newLabProbe is a lab checkout of the project whose only worktree has branch.
func newLabProbe(branch string) HostProbe {
	return HostProbe{Host: "lab", Snapshots: []Snapshot{{
		Host: "lab", Key: openKey, RepoPath: "/srv/tmux-og",
		Worktrees: []Worktree{{Path: openLabPath, Branch: branch}},
	}}}
}

// newLocalProbe is a local checkout of the project whose only worktree has branch.
func newLocalProbe(branch string) HostProbe {
	return HostProbe{Host: LocalHost, Snapshots: []Snapshot{{
		Host: LocalHost, Key: openKey, RepoPath: "/home/u/tmux-og",
		Worktrees: []Worktree{{Path: openHomePath, Branch: branch}},
	}}}
}

func newPorcelain(path, branch string) string {
	return "worktree " + path + "\nHEAD " + newSHA + "\nbranch refs/heads/" + branch + "\n"
}

// runStdin runs a script on sh's stdin, the way RunScript feeds a remote or local script.
func (e *scriptEnv) runStdin(script string, extra ...string) string {
	e.t.Helper()
	sh := lookTool(e.t, "sh")
	cmd := exec.Command(sh, "-s") //nolint:gosec // G204: test-built script on stdin
	cmd.Env = append(slices.Clone(e.env), extra...)
	cmd.Stdin = strings.NewReader(script)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		e.t.Fatalf("sh -s: %v\n%s", err, stderr.String())
	}
	return string(out)
}

func TestNewRefusesUnsafeBranchBeforeAnyCall(t *testing.T) {
	x := newNewFixture(t, newLabProbe("trunk"))
	x.opt.Branch = "a b"
	if code := x.run(); code != 2 {
		t.Fatalf("exit %d, want 2; stderr %q", code, x.stderr.String())
	}
	if n := len(x.f.log()); n != 0 {
		t.Errorf("%d runner calls, want 0: %q", n, x.f.log())
	}
}

// The remote default branch is attacker-controlled: a hostile one must be refused inside the
// script, before anything is fetched, and never echoed back.
func TestNewWorktreeScriptRefusesHostileDefaultBranch(t *testing.T) {
	for name, def := range map[string]string{
		"dollar":    "origin/$(evil)",
		"semicolon": "origin/a;b",
		"backtick":  "origin/`evil`",
		"brace":     "origin/{evil}",
		"newline":   "origin/main\nevil",
	} {
		t.Run(name, func(t *testing.T) {
			e := newScriptEnv(t)
			if err := os.Mkdir(e.path("repo"), 0o700); err != nil {
				t.Fatal(err)
			}
			gitLog := e.path("git.log")
			e.fake("git", `echo "$*" >> "$GIT_LOG"
case "$1" in
symbolic-ref) printf '%s\n' "$FAKE_DEFAULT"; exit 0;;
esac
exit 0
`)
			e.fake("wt", "exit 0\n")
			script, err := newWorktreeScript(e.path("repo"), "feat/x")
			if err != nil {
				t.Fatal(err)
			}
			out := e.runStdin(script, "FAKE_DEFAULT="+def, "GIT_LOG="+gitLog)
			if got := strings.TrimSpace(out); got != "err|bad-default-branch" {
				t.Errorf("output = %q, want err|bad-default-branch", got)
			}
			log, err := os.ReadFile(gitLog) //nolint:gosec // G304: test-owned temp file
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(log), "symbolic-ref") {
				t.Errorf("git log %q lacks the symbolic-ref read", log)
			}
			if strings.Contains(string(log), "fetch") {
				t.Errorf("git log %q fetched before the default branch was validated", log)
			}
		})
	}
}

// origin/<default> becomes <default>: the fetch and the wt base must not carry a doubled prefix.
func TestNewWorktreeScriptStripsOriginPrefix(t *testing.T) {
	e := newScriptEnv(t)
	if err := os.Mkdir(e.path("repo"), 0o700); err != nil {
		t.Fatal(err)
	}
	created := e.path("created-wt")
	porcelain := "worktree " + e.path("other-wt") + "\nHEAD " + newSHA + "\nbranch refs/heads/other\n\n" +
		"worktree " + created + "\nHEAD " + newSHA + "\nbranch refs/heads/feat/x\n"
	gitLog := e.path("git.log")
	wtLog := e.path("wt.log")
	e.fake("git", `echo "$*" >> "$GIT_LOG"
case "$1" in
symbolic-ref) printf '%s\n' "origin/main"; exit 0;;
check-ref-format) exit 0;;
fetch) exit 0;;
worktree) printf '%s\n' `+shQuote(porcelain)+`; exit 0;;
esac
exit 0
`)
	e.fake("wt", `echo "$*" >> "$WT_LOG"
exit 0
`)
	script, err := newWorktreeScript(e.path("repo"), "feat/x")
	if err != nil {
		t.Fatal(err)
	}
	out := e.runStdin(script, "GIT_LOG="+gitLog, "WT_LOG="+wtLog)
	path, err := parseNewWorktree(out, "feat/x", "lab")
	if err != nil {
		t.Fatalf("parseNewWorktree: %v\n%s", err, out)
	}
	if path != created {
		t.Errorf("path = %q, want %q", path, created)
	}
	glog, err := os.ReadFile(gitLog) //nolint:gosec // G304: test-owned temp file
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(glog), "fetch origin +refs/heads/main:refs/remotes/origin/main") {
		t.Errorf("git log %q lacks the explicit fetch refspec", glog)
	}
	if strings.Contains(string(glog), "origin/origin/main") {
		t.Errorf("git log %q doubled the origin/ prefix", glog)
	}
	wlog, err := os.ReadFile(wtLog) //nolint:gosec // G304: test-owned temp file
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(wlog), "switch -c feat/x --base origin/main") {
		t.Errorf("wt log %q lacks the switch from origin/main", wlog)
	}
	// Hooks must run (no --no-hooks), but TMUX/TMUX_PANE are cleared before wt so a tmux
	// post-switch hook stays out of the way.
	unset := strings.Index(script, "unset TMUX TMUX_PANE")
	switchAt := strings.Index(script, `"$wt_bin" switch`)
	if unset < 0 || switchAt < 0 || unset > switchAt {
		t.Errorf("script unset at %d, wt switch at %d; want the unset before the switch", unset, switchAt)
	}
	if strings.Contains(script, "--no-hooks") {
		t.Errorf("script still skips hooks: %q", script)
	}
	if strings.Contains(string(wlog), "--no-hooks") {
		t.Errorf("wt log %q still carries --no-hooks", wlog)
	}
	if strings.Contains(script, "--yes") {
		t.Errorf("script still auto-approves hooks: %q", script)
	}
	if strings.Contains(string(wlog), "--yes") {
		t.Errorf("wt log %q still carries --yes", wlog)
	}
	if !strings.Contains(script, "--no-cd >/dev/null 2>&1 </dev/null") {
		t.Errorf("the wt call does not redirect stdin from /dev/null: %q", script)
	}
}

func TestNewFetchFailureRefusesAndNamesHost(t *testing.T) {
	x := newNewFixture(t, newLabProbe("trunk"))
	x.opt.Host = "lab"
	x.onCreate("err|fetch-failed\n")
	x.f.on([]string{openRO}, "", fakeOut(""))
	x.f.on([]string{"ssh"}, leafScriptMark, fakeOut("created|@1|%1\n"))
	if code := x.run(); code != 1 {
		t.Fatalf("exit %d, want 1; stderr %q", code, x.stderr.String())
	}
	if want := "git fetch failed on lab"; !strings.Contains(x.stderr.String(), want) {
		t.Errorf("stderr %q lacks %q", x.stderr.String(), want)
	}
	x.f.assertCount(t, 0, openRO)
	if x.scriptCount(leafScriptMark) != 0 {
		t.Error("the leaf was opened after the fetch failed")
	}
}

func TestNewCreateFailureRefusesAndNamesHost(t *testing.T) {
	x := newNewFixture(t, newLabProbe("trunk"))
	x.opt.Host = "lab"
	x.onCreate("err|create-failed\n")
	x.f.on([]string{openRO}, "", fakeOut(""))
	x.f.on([]string{"ssh"}, leafScriptMark, fakeOut("created|@1|%1\n"))
	if code := x.run(); code != 1 {
		t.Fatalf("exit %d, want 1; stderr %q", code, x.stderr.String())
	}
	if want := "wt switch failed on lab"; !strings.Contains(x.stderr.String(), want) {
		t.Errorf("stderr %q lacks %q", x.stderr.String(), want)
	}
	if !strings.Contains(x.stderr.String(), "wt config approvals add") {
		t.Errorf("stderr %q lacks the project-hook approval hint", x.stderr.String())
	}
	x.f.assertCount(t, 0, openRO)
	if x.scriptCount(leafScriptMark) != 0 {
		t.Error("the leaf was opened after the wt switch failed")
	}
}

func TestNewRefusesABranchCheckedOutElsewhere(t *testing.T) {
	x := newNewFixture(t, openLab(), newLocalProbe("trunk"))
	x.opt.Host = LocalHost
	x.onCreateLocal(newPorcelain("/srv/wt/created-wt", "feat/x"))
	if code := x.run(); code != 1 {
		t.Fatalf("exit %d, want 1; stderr %q", code, x.stderr.String())
	}
	if want := "feat/x is already checked out on lab"; !strings.Contains(x.stderr.String(), want) {
		t.Errorf("stderr %q lacks %q", x.stderr.String(), want)
	}
	if n := x.f.count("sh", "-s"); n != 0 {
		t.Errorf("%d create calls despite the refusal: %q", n, x.f.log())
	}
}

func TestNewForceCreatesABranchCheckedOutElsewhere(t *testing.T) {
	x := newNewFixture(t, openLab(), newLocalProbe("trunk"))
	x.opt.Host = LocalHost
	x.opt.Force = true
	x.onCreateLocal(newPorcelain("/srv/wt/created-wt", "feat/x"))
	x.hub()
	x.focusOK()
	x.f.on([]string{"tmux", "list-windows", "-a"}, "", fakeOut(""))
	x.f.on([]string{"tmux", "new-window"}, "", fakeOut("@21\n"))
	x.f.on([]string{"tmux", "set-option", "-w"}, "", fakeOut(""))
	if code := x.run(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
	if n := x.f.count("sh", "-s"); n != 1 {
		t.Errorf("create calls = %d, want 1; log %q", n, x.f.log())
	}
}

func TestNewWtMissingCreatesNothing(t *testing.T) {
	x := newNewFixture(t, newLabProbe("trunk"))
	x.opt.Host = "lab"
	x.onCreate("err|wt-not-found\n")
	x.f.on([]string{openRO}, "", fakeOut(""))
	x.f.on([]string{"ssh"}, leafScriptMark, fakeOut("created|@1|%1\n"))
	if code := x.run(); code != 1 {
		t.Fatalf("exit %d, want 1; stderr %q", code, x.stderr.String())
	}
	if want := "wt not found on lab"; !strings.Contains(x.stderr.String(), want) {
		t.Errorf("stderr %q lacks %q", x.stderr.String(), want)
	}
	x.f.assertCount(t, 0, openRO)
	if x.scriptCount(leafScriptMark) != 0 {
		t.Error("the leaf was opened after wt was missing")
	}
}

func TestNewCreatesThenOpensTheCreatedWorktree(t *testing.T) {
	const created = "/srv/wt/created-wt"
	x := newNewFixture(t, newLabProbe("trunk"))
	x.opt.Host = "lab"
	x.onCreate(newPorcelain(created, "feat/x"))
	x.hub()
	x.focusOK()
	x.scan(fakeOut(""), fakeOut(openScanRow(openHubID, leafMirrorWindow, "%30", "lab", openLeaf, "%1", created)))
	x.f.on([]string{"ssh"}, leafScriptMark, fakeOut("created|@1|%1\n"))
	x.f.on([]string{openRO}, "", fakeOut(""))
	start := time.Now()
	if code := x.run(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
	create, leaf := x.scriptIndex("git worktree list --porcelain"), x.scriptIndex(leafScriptMark)
	if create < 0 || leaf < 0 || create > leaf {
		t.Fatalf("create at %d, leaf at %d; want create before leaf", create, leaf)
	}
	if dl := x.f.log()[create].Deadline; dl.IsZero() ||
		dl.Before(start.Add(10*time.Minute-time.Minute)) || dl.After(start.Add(10*time.Minute+time.Second)) {
		t.Errorf("create deadline %v, want about 10m after start", dl)
	}
	s := x.f.log()[leaf].Script
	if !strings.Contains(s, "new-session") || !strings.Contains(s, created) {
		t.Errorf("the leaf script does not create a session at the new path: %q", s)
	}
	if strings.Contains(s, openLabPath) {
		t.Errorf("the leaf script opened the probe path instead of the created one: %q", s)
	}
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
}

// --host may name an alias of a folded machine: the lookup, create and pickup must use the machine
// host the probe folded it into, not the alias string.
func TestNewResolvesHostAliasToFoldedMachine(t *testing.T) {
	const created = "/srv/wt/created-wt"
	lab := newLabProbe("trunk")
	lab.Aliases = []string{"lab-ts"}
	x := newNewFixture(t, lab)
	x.opt.Host = "lab-ts"
	x.onCreate(newPorcelain(created, "feat/x"))
	x.hub()
	x.focusOK()
	x.scan(fakeOut(""), fakeOut(openScanRow(openHubID, leafMirrorWindow, "%30", "lab", openLeaf, "%1", created)))
	x.f.on([]string{"ssh"}, leafScriptMark, fakeOut("created|@1|%1\n"))
	x.f.on([]string{openRO}, "", fakeOut(""))
	if code := x.run(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
	want := []string{openRO, "lab", openLeaf, "--into", "tmux-og", "--project", openKey}
	if got := x.remoteOpenArgv(); !slices.Equal(got, want) {
		t.Errorf("remote-open argv = %q, want %q", got, want)
	}
}

func TestNewWarnsWhenAHostIsUnreachable(t *testing.T) {
	x := newNewFixture(t, newLocalProbe("trunk"), HostProbe{Host: "lab", Err: errors.New("ssh: connect to host lab: timed out")})
	x.opt.Host = LocalHost
	x.onCreateLocal(newPorcelain("/srv/wt/created-wt", "feat/x"))
	x.hub()
	x.focusOK()
	x.f.on([]string{"tmux", "list-windows", "-a"}, "", fakeOut(""))
	x.f.on([]string{"tmux", "new-window"}, "", fakeOut("@21\n"))
	x.f.on([]string{"tmux", "set-option", "-w"}, "", fakeOut(""))
	if code := x.run(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
	if !strings.Contains(x.stderr.String(), "could not check lab") {
		t.Errorf("stderr %q lacks the unreachable-host warning", x.stderr.String())
	}
}

func (x *newFixture) localSuccess() {
	x.onCreateLocal(newPorcelain("/srv/wt/created-wt", "feat/x"))
	x.hub()
	x.focusOK()
	x.f.on([]string{"tmux", "list-windows", "-a"}, "", fakeOut(""))
	x.f.on([]string{"tmux", "new-window"}, "", fakeOut("@21\n"))
	x.f.on([]string{"tmux", "set-option", "-w"}, "", fakeOut(""))
}

func TestRunNewReturnsTheErrorNewPrints(t *testing.T) {
	setup := func() *newFixture {
		x := newNewFixture(t, newLabProbe("trunk"))
		x.opt.Host = "lab"
		x.onCreate("err|fetch-failed\n")
		return x
	}
	x := setup()
	err := RunNew(context.Background(), &x.stdout, &x.stderr, Config{BridgeHosts: []string{"lab"}}, x.f, x.opt)
	if err == nil || !strings.Contains(err.Error(), "git fetch failed on lab") {
		t.Fatalf("RunNew error = %v", err)
	}
	if x.stderr.Len() != 0 {
		t.Errorf("RunNew wrote %q to stderr, want the error returned only", x.stderr.String())
	}
	y := setup()
	if code := y.run(); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if want := "og project: " + clean(err.Error()) + "\n"; y.stderr.String() != want {
		t.Errorf("New printed %q, want %q", y.stderr.String(), want)
	}
}

func TestNewPhaseOrderAndWarning(t *testing.T) {
	x := newNewFixture(t, newLocalProbe("trunk"), HostProbe{Host: "lab", Err: errors.New("ssh: connect to host lab: timed out")})
	x.opt.Host = LocalHost
	x.localSuccess()
	var phases []string
	x.opt.Phase = func(p string) { phases = append(phases, p) }
	err := RunNew(context.Background(), &x.stdout, &x.stderr, Config{BridgeHosts: []string{"lab"}}, x.f, x.opt)
	if err != nil {
		t.Fatalf("RunNew: %v; stderr %q", err, x.stderr.String())
	}
	warn := "warn|could not check lab for feat/x; it may be checked out there"
	if want := []string{"fetch", warn, "create", "open"}; !slices.Equal(phases, want) {
		t.Errorf("phases = %q, want %q", phases, want)
	}
	if !strings.Contains(x.stderr.String(), "could not check lab") {
		t.Errorf("stderr %q lacks the unreachable-host warning", x.stderr.String())
	}
}

func TestNewPhaseOrderWithoutWarning(t *testing.T) {
	x := newNewFixture(t, newLocalProbe("trunk"))
	x.opt.Host = LocalHost
	x.localSuccess()
	var phases []string
	x.opt.Phase = func(p string) { phases = append(phases, p) }
	if code := x.run(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
	if want := []string{"fetch", "create", "open"}; !slices.Equal(phases, want) {
		t.Errorf("phases = %q, want %q", phases, want)
	}
}

func TestNewNilPhaseAndClientForwarded(t *testing.T) {
	x := newNewFixture(t, newLocalProbe("trunk"))
	x.opt.Host = LocalHost
	x.localSuccess()
	x.env["TMUX"] = "/tmp/tmux-1000/default,1,0"
	x.opt.Client = "c1"
	if code := x.run(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
	if got, want := x.lastCall(), []string{"tmux", "switch-client", "-c", "c1", "-t", openHubID}; !slices.Equal(got, want) {
		t.Errorf("last call = %q, want %q", got, want)
	}
}
