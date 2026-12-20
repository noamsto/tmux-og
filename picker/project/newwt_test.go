package project

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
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

// The prep script ends by printing prepScriptMark; only the create script lists worktrees.
const (
	prepScriptMark   = "ok|fetched"
	createScriptMark = "git worktree list --porcelain"
)

// onPrep answers the remote prep script.
func (x *newFixture) onPrep(out string) {
	x.f.on([]string{"ssh"}, prepScriptMark, fakeOut(out))
}

// onCreate answers the remote prep script with success and the remote create script with out.
func (x *newFixture) onCreate(out string) {
	x.onPrep(prepScriptMark + "\n")
	x.f.on([]string{"ssh"}, createScriptMark, fakeOut(out))
}

// onCreateLocal answers the local prep script with success and the local create script with out.
func (x *newFixture) onCreateLocal(out string) {
	x.f.on([]string{"sh", "-s"}, prepScriptMark, fakeOut(prepScriptMark+"\n"))
	x.f.on([]string{"sh", "-s"}, createScriptMark, fakeOut(out))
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

// newWtScriptEnv is a scratch repo dir with a fake git logging to git.log (symbolic-ref answers
// $FAKE_DEFAULT, else origin/main; worktree prints $FAKE_PORCELAIN) and a fake wt logging to wt.log
// (config approvals list prints the file $WT_JSON when set).
func newWtScriptEnv(t *testing.T) *scriptEnv {
	t.Helper()
	e := newScriptEnv(t)
	if err := os.Mkdir(e.path("repo"), 0o700); err != nil {
		t.Fatal(err)
	}
	e.env = append(e.env, "GIT_LOG="+e.path("git.log"), "WT_LOG="+e.path("wt.log"))
	e.fake("git", `echo "$*" >> "$GIT_LOG"
case "$1" in
symbolic-ref) printf '%s\n' "${FAKE_DEFAULT:-origin/main}"; exit 0;;
worktree) printf '%s\n' "$FAKE_PORCELAIN"; exit 0;;
rev-parse) case "$*" in
	*--git-common-dir*) printf '%s\n' "${FAKE_COMMON:-/nonexistent}"; exit 0;;
	*) printf '%s\n' "${FAKE_SHA-abc1234}"; [ -n "${FAKE_SHA-abc1234}" ]; exit $?;;
	esac;;
esac
exit 0
`)
	e.fake("wt", `echo "$*" >> "$WT_LOG"
if [ "$1 $2 $3" = "config approvals list" ]; then
	[ -n "${WT_JSON:-}" ] && cat "$WT_JSON"
	exit 0
fi
exit 0
`)
	return e
}

func (e *scriptEnv) readLog(name string) string {
	e.t.Helper()
	b, err := os.ReadFile(e.path(name)) //nolint:gosec // G304: test-owned temp file
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		e.t.Fatal(err)
	}
	return string(b)
}

// The remote default branch is attacker-controlled: a hostile one must be refused inside both
// scripts, before anything is fetched or wt runs, and never echoed back.
func TestNewScriptsRefuseHostileDefaultBranch(t *testing.T) {
	for name, def := range map[string]string{
		"dollar":    "origin/$(evil)",
		"semicolon": "origin/a;b",
		"backtick":  "origin/`evil`",
		"brace":     "origin/{evil}",
		"newline":   "origin/main\nevil",
	} {
		for kind, build := range map[string]func(string) (string, error){
			"prep":   newPrepScript,
			"create": func(repo string) (string, error) { return newCreateScript(repo, "feat/x") },
		} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				e := newWtScriptEnv(t)
				script, err := build(e.path("repo"))
				if err != nil {
					t.Fatal(err)
				}
				out := e.runStdin(script, "FAKE_DEFAULT="+def)
				if got := strings.TrimSpace(out); got != "err|bad-default-branch" {
					t.Errorf("output = %q, want err|bad-default-branch", got)
				}
				if kind == "prep" {
					err = parsePrep(out, "lab", "/srv/tmux-og")
				} else {
					_, err = parseNewWorktree(out, "feat/x", "lab")
				}
				if want := "refusing to create on lab: its default branch is not a safe name"; err == nil || err.Error() != want {
					t.Errorf("parse error = %v, want %q", err, want)
				}
				glog := e.readLog("git.log")
				if !strings.Contains(glog, "symbolic-ref") {
					t.Errorf("git log %q lacks the symbolic-ref read", glog)
				}
				if strings.Contains(glog, "fetch") || strings.Contains(glog, "worktree") {
					t.Errorf("git log %q ran past the default-branch validation", glog)
				}
				if wlog := e.readLog("wt.log"); wlog != "" {
					t.Errorf("wt ran before the default branch was validated: %q", wlog)
				}
			})
		}
	}
	prep, err := newPrepScript("/srv/tmux-og")
	if err != nil {
		t.Fatal(err)
	}
	check, fetch := strings.Index(prep, "git check-ref-format"), strings.Index(prep, "git fetch")
	if check < 0 || fetch < 0 || check > fetch {
		t.Errorf("prep validates at %d, fetches at %d; want the validation first", check, fetch)
	}
}

func TestNewPrepScriptText(t *testing.T) {
	s, err := newPrepScript("/srv/tmux-og")
	if err != nil {
		t.Fatal(err)
	}
	approvals, fetch := strings.Index(s, `"$wt_bin" config approvals list --format=json`), strings.Index(s, "git fetch")
	if approvals < 0 || fetch < 0 || approvals > fetch {
		t.Errorf("approvals list at %d, fetch at %d; want the pre-check before the fetch", approvals, fetch)
	}
	for _, p := range []string{`*'"state": "approval_required"'*`, `*'"state":"approval_required"'*`} {
		if !strings.Contains(s, p) {
			t.Errorf("prep script lacks the state pattern %s", p)
		}
	}
	if !strings.HasSuffix(s, "echo \""+prepScriptMark+"\"\n") {
		t.Errorf("prep script does not end by printing %s", prepScriptMark)
	}
	for _, bad := range []string{"switch", "--yes", createScriptMark} {
		if strings.Contains(s, bad) {
			t.Errorf("prep script contains %q", bad)
		}
	}
}

func TestNewCreateScriptText(t *testing.T) {
	s, err := newCreateScript("/srv/tmux-og", "feat/x")
	if err != nil {
		t.Fatal(err)
	}
	trap, switchAt := strings.Index(s, `trap "" HUP PIPE`), strings.Index(s, `"$wt_bin" switch`)
	if trap < 0 || switchAt < 0 || trap > switchAt {
		t.Errorf("trap at %d, wt switch at %d; want the trap first", trap, switchAt)
	}
	for _, bad := range []string{"git fetch", "--yes", "--no-hooks", prepScriptMark} {
		if strings.Contains(s, bad) {
			t.Errorf("create script contains %q", bad)
		}
	}
	if !strings.Contains(s, "check-ref-format") {
		t.Error("create script does not re-validate the default branch")
	}
}

// The pre-check matches the state field only: a template quoting the text has escaped quotes, and
// an old wt without --format prints nothing usable.
func TestNewPrepScriptApprovalPreCheck(t *testing.T) {
	for name, tc := range map[string]struct {
		json string
		want string
	}{
		"required": {`{
  "state": "approval_required",
  "commands": [ {"phase": "pre-start", "name": "setup", "template": "true", "approved": false} ],
  "stale": []
}`, "err|approval-needed"},
		"required compact": {`{"state":"approval_required","commands":[],"stale":[]}`, "err|approval-needed"},
		"approved with the text in a template": {`{
  "state": "approved",
  "commands": [ {"phase": "pre-start", "template": "echo \"state\": \"approval_required\"", "approved": true} ],
  "stale": []
}`, prepScriptMark},
		"no commands": {`{"state": "no_commands", "commands": [], "stale": []}`, prepScriptMark},
		"old wt":      {"error: unexpected argument '--format' found", prepScriptMark},
	} {
		t.Run(name, func(t *testing.T) {
			e := newWtScriptEnv(t)
			doc := e.path("approvals.json")
			if err := os.WriteFile(doc, []byte(tc.json), 0o600); err != nil {
				t.Fatal(err)
			}
			script, err := newPrepScript(e.path("repo"))
			if err != nil {
				t.Fatal(err)
			}
			out := e.runStdin(script, "WT_JSON="+doc)
			if got := strings.TrimSpace(out); got != tc.want {
				t.Errorf("output = %q, want %q", got, tc.want)
			}
			if !strings.Contains(e.readLog("wt.log"), "config approvals list --format=json") {
				t.Errorf("wt log %q lacks the approvals list", e.readLog("wt.log"))
			}
			if fetched := strings.Contains(e.readLog("git.log"), "fetch"); fetched != (tc.want == prepScriptMark) {
				t.Errorf("fetched = %v for output %q", fetched, out)
			}
		})
	}
}

// origin/<default> becomes <default>: the fetch and the wt base must not carry a doubled prefix.
func TestNewScriptsStripOriginPrefix(t *testing.T) {
	e := newWtScriptEnv(t)
	created := e.path("created-wt")
	porcelain := "worktree " + e.path("other-wt") + "\nHEAD " + newSHA + "\nbranch refs/heads/other\n\n" +
		"worktree " + created + "\nHEAD " + newSHA + "\nbranch refs/heads/feat/x\n"
	prep, err := newPrepScript(e.path("repo"))
	if err != nil {
		t.Fatal(err)
	}
	if err := parsePrep(e.runStdin(prep), "lab", e.path("repo")); err != nil {
		t.Fatalf("parsePrep: %v", err)
	}
	create, err := newCreateScript(e.path("repo"), "feat/x")
	if err != nil {
		t.Fatal(err)
	}
	out := e.runStdin(create, "FAKE_PORCELAIN="+porcelain)
	path, err := parseNewWorktree(out, "feat/x", "lab")
	if err != nil {
		t.Fatalf("parseNewWorktree: %v\n%s", err, out)
	}
	if path != created {
		t.Errorf("path = %q, want %q", path, created)
	}
	glog := e.readLog("git.log")
	if !strings.Contains(glog, "fetch origin +refs/heads/main:refs/remotes/origin/main") {
		t.Errorf("git log %q lacks the explicit fetch refspec", glog)
	}
	if strings.Count(glog, "fetch") != 1 {
		t.Errorf("git log %q: want exactly one fetch, from the prep", glog)
	}
	if strings.Contains(glog, "origin/origin/main") {
		t.Errorf("git log %q doubled the origin/ prefix", glog)
	}
	wlog := e.readLog("wt.log")
	if !strings.Contains(wlog, "switch -c feat/x --base origin/main") {
		t.Errorf("wt log %q lacks the switch from origin/main", wlog)
	}
	// Hooks must run (no --no-hooks, no --yes), but TMUX/TMUX_PANE are cleared before wt so a
	// tmux post-switch hook stays out of the way.
	unset := strings.Index(create, "unset TMUX TMUX_PANE")
	switchAt := strings.Index(create, `"$wt_bin" switch`)
	if unset < 0 || switchAt < 0 || unset > switchAt {
		t.Errorf("script unset at %d, wt switch at %d; want the unset before the switch", unset, switchAt)
	}
	if strings.Contains(wlog, "--no-hooks") || strings.Contains(wlog, "--yes") {
		t.Errorf("wt log %q skips or auto-approves hooks", wlog)
	}
	if !strings.Contains(create, "--no-cd >/dev/null 2>&1 </dev/null") {
		t.Errorf("the wt call does not redirect stdin from /dev/null: %q", create)
	}
}

func TestNewFetchFailureRefusesAndNamesHost(t *testing.T) {
	x := newNewFixture(t, newLabProbe("trunk"))
	x.opt.Host = "lab"
	x.onPrep("err|fetch-failed\n")
	x.f.on([]string{"ssh"}, createScriptMark, fakeOut(newPorcelain("/srv/wt/created-wt", "feat/x")))
	x.f.on([]string{openRO}, "", fakeOut(""))
	x.f.on([]string{"ssh"}, leafScriptMark, fakeOut("created|@1|%1\n"))
	if code := x.run(); code != 1 {
		t.Fatalf("exit %d, want 1; stderr %q", code, x.stderr.String())
	}
	if want := "git fetch failed on lab"; !strings.Contains(x.stderr.String(), want) {
		t.Errorf("stderr %q lacks %q", x.stderr.String(), want)
	}
	if n := x.scriptCount(createScriptMark); n != 0 {
		t.Errorf("%d create execs after the prep failed", n)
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
	if n := x.f.count("sh", "-s"); n != 2 {
		t.Errorf("prep and create calls = %d, want 2; log %q", n, x.f.log())
	}
}

func TestNewWtMissingCreatesNothing(t *testing.T) {
	x := newNewFixture(t, newLabProbe("trunk"))
	x.opt.Host = "lab"
	x.onPrep("err|wt-not-found\n")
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
	prep, create, leaf := x.scriptIndex(prepScriptMark), x.scriptIndex(createScriptMark), x.scriptIndex(leafScriptMark)
	if prep < 0 || create < 0 || leaf < 0 || prep > create || create > leaf {
		t.Fatalf("prep at %d, create at %d, leaf at %d; want prep, create, leaf", prep, create, leaf)
	}
	for name, i := range map[string]int{"prep": prep, "create": create} {
		if dl := x.f.log()[i].Deadline; dl.IsZero() ||
			dl.Before(start.Add(10*time.Minute-time.Minute)) || dl.After(start.Add(10*time.Minute+time.Second)) {
			t.Errorf("%s deadline %v, want about 10m after start", name, dl)
		}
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
		x.onPrep("err|fetch-failed\n")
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

func TestRunNewOpenFailureAfterCreateCarriesThePath(t *testing.T) {
	setup := func() *newFixture {
		x := newNewFixture(t, newLocalProbe("trunk"))
		x.opt.Host = LocalHost
		x.onCreateLocal(newPorcelain("/srv/wt/created-wt", "feat/x"))
		x.hub()
		x.f.on([]string{"tmux", "list-windows", "-a"}, "", fakeOut(""))
		x.f.on([]string{"tmux", "new-window"}, "", fakeFail("no space for new window", errors.New("exit status 1")))
		return x
	}
	x := setup()
	err := RunNew(context.Background(), &x.stdout, &x.stderr, Config{BridgeHosts: []string{"lab"}}, x.f, x.opt)
	ce, ok := errors.AsType[*CreatedError](err)
	if !ok || ce.Host != LocalHost || ce.Path != "/srv/wt/created-wt" {
		t.Fatalf("RunNew error = %v, CreatedError %+v %v", err, ce, ok)
	}
	if err == nil {
		t.Fatal("RunNew error = nil")
	}
	want := "create a window in tmux-og: exit status 1: no space for new window"
	if err.Error() != want || ce.Err.Error() != want {
		t.Errorf("error text = %q, want the open failure's own %q", err.Error(), want)
	}
	y := setup()
	if code := y.run(); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if got := y.stderr.String(); got != "og project: "+want+"\n" {
		t.Errorf("New printed %q, want the open failure unchanged", got)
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
	prepRan, createRan := false, false
	x.opt.Phase = func(p string) {
		phases = append(phases, p)
		if p == "create" {
			prepRan, createRan = x.scriptIndex(prepScriptMark) >= 0, x.scriptIndex(createScriptMark) >= 0
		}
	}
	if code := x.run(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
	if want := []string{"fetch", "create", "open"}; !slices.Equal(phases, want) {
		t.Errorf("phases = %q, want %q", phases, want)
	}
	if !prepRan || createRan {
		t.Errorf("at the create phase prep ran = %v, create ran = %v; want only the prep", prepRan, createRan)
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

func TestNewApprovalNeededIsTypedAndCreatesNothing(t *testing.T) {
	x := newNewFixture(t, newLabProbe("trunk"))
	x.opt.Host = "lab"
	x.onPrep("hostile-remote-text $(evil)\nerr|approval-needed\n")
	x.f.on([]string{"ssh"}, createScriptMark, fakeOut(newPorcelain("/srv/wt/created-wt", "feat/x")))
	err := RunNew(context.Background(), &x.stdout, &x.stderr, Config{BridgeHosts: []string{"lab"}}, x.f, x.opt)
	if !errors.Is(err, ErrApprovalNeeded) {
		t.Fatalf("RunNew error = %v, want ErrApprovalNeeded", err)
	}
	ae, ok := errors.AsType[*ApprovalNeededError](err)
	if !ok || *ae != (ApprovalNeededError{Host: "lab", RepoPath: "/srv/tmux-og"}) {
		t.Errorf("ApprovalNeededError = %+v, %v", ae, ok)
	}
	if err == nil {
		t.Fatal("RunNew error = nil")
	}
	want := "lab: /srv/tmux-og has unapproved worktrunk project hooks — approve them there with 'wt config approvals add' (or from the worktree picker), then re-run"
	if err.Error() != want {
		t.Errorf("error text = %q, want %q", err.Error(), want)
	}
	if n := x.scriptCount(createScriptMark); n != 0 {
		t.Errorf("%d create execs after the pre-check refused", n)
	}
}

// scriptHookRunner calls hook with each RunScript's ctx and script before the fake answers it.
type scriptHookRunner struct {
	*fakeTmux
	hook func(ctx context.Context, script string)
}

func (r scriptHookRunner) RunScript(ctx context.Context, argv []string, script string) (string, string, error) {
	r.hook(ctx, script)
	return r.fakeTmux.RunScript(ctx, argv, script)
}

// The prep is cancellable and the create is not: a cancel before the create starts creates
// nothing, and a cancel while it runs never reaches its exec.
func TestNewCreateWorktreeCancellation(t *testing.T) {
	const created = "/srv/wt/created-wt"
	for name, tc := range map[string]struct {
		cancelIn   string // the script whose exec sees the cancel
		prep       fakeReply
		wantCreate bool
	}{
		"during prep":           {prepScriptMark, fakeFail("", context.Canceled), false},
		"as the prep exits":     {prepScriptMark, fakeOut(prepScriptMark + "\n"), false},
		"while the create runs": {createScriptMark, fakeOut(prepScriptMark + "\n"), true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeTmux(t)
			f.on([]string{"ssh"}, prepScriptMark, tc.prep)
			f.on([]string{"ssh"}, createScriptMark, fakeOut(newPorcelain(created, "feat/x")))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			r := scriptHookRunner{fakeTmux: f, hook: func(sctx context.Context, script string) {
				if !strings.Contains(script, tc.cancelIn) {
					return
				}
				cancel()
				if strings.Contains(script, createScriptMark) && sctx.Err() != nil {
					t.Errorf("the create exec's ctx was cancelled: %v", sctx.Err())
				}
			}}
			var phases []string
			o := newOpener(io.Discard, io.Discard, Config{}, r, OpenOptions{Branch: "feat/x", Phase: func(p string) { phases = append(phases, p) }})
			path, err := o.createWorktree(ctx, "lab", "/srv/tmux-og")
			ran := slices.ContainsFunc(f.log(), func(c fakeCall) bool { return strings.Contains(c.Script, createScriptMark) })
			if ran != tc.wantCreate {
				t.Fatalf("create exec ran = %v, want %v; log %q", ran, tc.wantCreate, f.log())
			}
			if !tc.wantCreate {
				if err == nil {
					t.Errorf("createWorktree = %q, nil after a cancel before the create", path)
				}
				if len(phases) != 0 {
					t.Errorf("phases = %q, want none before the create", phases)
				}
				return
			}
			if err != nil || path != created {
				t.Errorf("createWorktree = %q, %v; want %q", path, err, created)
			}
			if want := []string{"create"}; !slices.Equal(phases, want) {
				t.Errorf("phases = %q, want %q", phases, want)
			}
		})
	}
}

// A failure once the create script started may leave the worktree behind, so it is typed apart
// from a failure before it; its text stays the failure's own.
func TestNewCreateFailureAfterStartIsUnknown(t *testing.T) {
	for name, tc := range map[string]struct {
		create fakeReply
		want   string
	}{
		"runner error":  {fakeFail("Connection reset\x1b[2J", errors.New("exit status 255")), "lab: exit status 255: Connection reset"},
		"timeout":       {fakeFail("", context.DeadlineExceeded), "lab: context deadline exceeded: "},
		"create failed": {fakeOut("err|create-failed\n"), "wt switch failed on lab (a repo with unapproved project hooks needs 'wt config approvals add' on that host)"},
		"no worktree":   {fakeOut(newPorcelain("/srv/wt/other", "feat/other")), "the worktree was not created"},
		"unsafe path":   {fakeOut(newPorcelain("/srv/wt/$(evil)", "feat/x")), "refusing an unsafe worktree path on lab"},
		"relative path": {fakeOut(newPorcelain("wt/created", "feat/x")), "refusing an unsafe worktree path on lab"},
		"no output":     {fakeOut(""), "the worktree was not created"},
		"unknown token": {fakeOut("err|secret-remote-bytes\n"), "wt failed on lab"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFakeTmux(t)
			f.on([]string{"ssh"}, prepScriptMark, fakeOut(prepScriptMark+"\n"))
			f.on([]string{"ssh"}, createScriptMark, tc.create)
			o := newOpener(io.Discard, io.Discard, Config{}, f, OpenOptions{Branch: "feat/x", Phase: func(string) {}})
			_, err := o.createWorktree(context.Background(), "lab", "/srv/tmux-og")
			unknown, ok := errors.AsType[*CreateUnknownError](err)
			if !ok || unknown.Host != "lab" || unknown.Branch != "feat/x" {
				t.Fatalf("err = %v, CreateUnknownError %+v %v", err, unknown, ok)
			}
			if err == nil {
				t.Fatal("err = nil")
			}
			if err.Error() != tc.want || unknown.Err.Error() != tc.want {
				t.Errorf("error text = %q, want %q", err.Error(), tc.want)
			}
			if _, created := errors.AsType[*CreatedError](err); created {
				t.Error("a create of unknown outcome is typed CreatedError")
			}
		})
	}
	if !errors.Is(&CreateUnknownError{Err: context.DeadlineExceeded}, context.DeadlineExceeded) {
		t.Error("CreateUnknownError does not unwrap to its cause")
	}
}

// A failure before the create script starts created nothing and stays untyped.
func TestNewFailureBeforeCreateIsNotUnknown(t *testing.T) {
	for name, prep := range map[string]fakeReply{
		"prep runner error": fakeFail("", errors.New("exit status 255")),
		"fetch failed":      fakeOut("err|fetch-failed\n"),
		"approval needed":   fakeOut("err|approval-needed\n"),
	} {
		f := newFakeTmux(t)
		f.on([]string{"ssh"}, prepScriptMark, prep)
		o := newOpener(io.Discard, io.Discard, Config{}, f, OpenOptions{Branch: "feat/x", Phase: func(string) {}})
		_, err := o.createWorktree(context.Background(), "lab", "/srv/tmux-og")
		if _, ok := errors.AsType[*CreateUnknownError](err); err == nil || ok {
			t.Errorf("%s: err = %v, want a plain failure", name, err)
		}
	}
}

func TestNewCreateUnknownKeepsTheCLIText(t *testing.T) {
	x := newNewFixture(t, newLabProbe("trunk"))
	x.opt.Host = "lab"
	x.onCreate(newPorcelain("/srv/wt/$(evil)", "feat/x"))
	err := RunNew(context.Background(), &x.stdout, &x.stderr, Config{BridgeHosts: []string{"lab"}}, x.f, x.opt)
	if _, ok := errors.AsType[*CreateUnknownError](err); !ok {
		t.Fatalf("RunNew error = %v, want a CreateUnknownError", err)
	}
	y := newNewFixture(t, newLabProbe("trunk"))
	y.opt.Host = "lab"
	y.onCreate(newPorcelain("/srv/wt/$(evil)", "feat/x"))
	if code := y.run(); code != 1 {
		t.Fatalf("exit %d, want 1", code)
	}
	if got, want := y.stderr.String(), "og project: refusing an unsafe worktree path on lab\n"; got != want {
		t.Errorf("New printed %q, want %q", got, want)
	}
}

const offlinePrepMark = "ok|offline"

func (x *newFixture) onOfflinePrep(out string) {
	x.f.on([]string{"ssh"}, offlinePrepMark, fakeOut(out))
}

func TestNewOfflineSkipsFetchAndPrintsNotice(t *testing.T) {
	x := newNewFixture(t, newLabProbe("trunk"))
	x.opt.Host = "lab"
	x.opt.Offline = true
	x.onOfflinePrep("ok|offline|main|abc1234|7200\n")
	x.f.on([]string{"ssh"}, createScriptMark, fakeOut(newPorcelain("/srv/wt/created-wt", "feat/x")))
	x.hub()
	x.focusOK()
	x.scan(fakeOut(""), fakeOut(openScanRow(openHubID, leafMirrorWindow, "%30", "lab", openLeaf, "%1", "/srv/wt/created-wt")))
	x.f.on([]string{openRO}, "", fakeOut(""))
	x.f.on([]string{"ssh"}, leafScriptMark, fakeOut("created|@1|%1\n"))
	if code := x.run(); code != 0 {
		t.Fatalf("exit %d; stderr %q", code, x.stderr.String())
	}
	if want := "offline: lab branching from origin/main at abc1234 (last fetched 2h ago)"; !strings.Contains(x.stderr.String(), want) {
		t.Errorf("stderr %q lacks %q", x.stderr.String(), want)
	}
	if n := x.scriptCount("git fetch"); n != 0 {
		t.Errorf("%d scripts fetch in offline mode", n)
	}
	if x.scriptCount(createScriptMark) != 1 {
		t.Error("the create script did not run")
	}
}

func TestNewOfflineUnknownAge(t *testing.T) {
	note, err := parseOfflinePrep("ok|offline|main|abc1234|-\n", "lab", "/r")
	if err != nil {
		t.Fatal(err)
	}
	if want := "offline: lab branching from origin/main at abc1234 (last fetched unknown)"; note != want {
		t.Errorf("note = %q, want %q", note, want)
	}
}

func TestNewOfflineMissingRefRefuses(t *testing.T) {
	x := newNewFixture(t, newLabProbe("trunk"))
	x.opt.Host = "lab"
	x.opt.Offline = true
	x.onOfflinePrep("err|no-origin-ref\n")
	x.f.on([]string{"ssh"}, createScriptMark, fakeOut(newPorcelain("/srv/wt/created-wt", "feat/x")))
	if code := x.run(); code != 1 {
		t.Fatalf("exit %d, want 1; stderr %q", code, x.stderr.String())
	}
	if want := "no local origin/<default branch> on lab"; !strings.Contains(x.stderr.String(), want) {
		t.Errorf("stderr %q lacks %q", x.stderr.String(), want)
	}
	if x.scriptCount(createScriptMark) != 0 {
		t.Error("a worktree was created without an origin ref")
	}
}

func TestNewOfflinePrepScript(t *testing.T) {
	s, err := newOfflinePrepScript("/srv/tmux-og")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(s, "git fetch") {
		t.Error("offline prep script fetches")
	}
	e := newWtScriptEnv(t)
	script, _ := newOfflinePrepScript(e.path("repo"))
	if got := strings.TrimSpace(e.runStdin(script)); got != "ok|offline|main|abc1234|-" {
		t.Errorf("no ref file: output %q", got)
	}
	common := e.path("common")
	rf := filepath.Join(common, "refs", "remotes", "origin", "main")
	if err := os.MkdirAll(filepath.Dir(rf), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(rf, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-90 * time.Second)
	if err := os.Chtimes(rf, old, old); err != nil {
		t.Fatal(err)
	}
	out := strings.TrimSpace(e.runStdin(script, "FAKE_COMMON="+common))
	rest, ok := strings.CutPrefix(out, "ok|offline|main|abc1234|")
	age, err := strconv.Atoi(rest)
	if !ok || err != nil || age < 89 || age > 100 {
		t.Errorf("with the ref file: output %q, want an age near 90", out)
	}
	if got := strings.TrimSpace(e.runStdin(script, "FAKE_SHA=")); got != "err|no-origin-ref" {
		t.Errorf("missing ref: output %q", got)
	}
	if glog := e.readLog("git.log"); strings.Contains(glog, "fetch") {
		t.Errorf("git log %q fetched", glog)
	}
	if !strings.Contains(e.readLog("wt.log"), "config approvals list") {
		t.Error("the approvals pre-check was skipped")
	}
}

func TestNewOfflineScriptRefusesHostileDefault(t *testing.T) {
	e := newWtScriptEnv(t)
	script, _ := newOfflinePrepScript(e.path("repo"))
	if got := strings.TrimSpace(e.runStdin(script, "FAKE_DEFAULT=origin/$(evil)")); got != "err|bad-default-branch" {
		t.Errorf("output %q", got)
	}
}
