package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/noamsto/tmux-og/picker/project"
)

var (
	wtCtrlN = tea.KeyPressMsg{Code: 'n', Mod: tea.ModCtrl}
	wtCtrlJ = tea.KeyPressMsg{Code: 'j', Mod: tea.ModCtrl}
	wtAKey  = tea.KeyPressMsg{Code: 'a', Text: "a"}
)

type (
	newFunc     = func(ctx context.Context, so, se io.Writer, cfg project.Config, r project.ScriptRunner, opt project.NewOptions) error
	pendingFunc = func(ctx context.Context, r project.ScriptRunner, host, repo string) (project.Approvals, error)
	approveFunc = func(ctx context.Context, r project.ScriptRunner, host, repo, digest string) error
)

func stubNewFn(t *testing.T, fn newFunc) {
	t.Helper()
	orig := newFn
	newFn = fn
	t.Cleanup(func() { newFn = orig })
}

func stubPendingFn(t *testing.T, fn pendingFunc) {
	t.Helper()
	orig := pendingFn
	pendingFn = fn
	t.Cleanup(func() { pendingFn = orig })
}

func stubApproveFn(t *testing.T, fn approveFunc) {
	t.Helper()
	orig := approveFn
	approveFn = fn
	t.Cleanup(func() { approveFn = orig })
}

// wtNewFixture: local and a drifted lab hold the project (lab alone has
// feat/lab-only), box is unreachable, far offline, and gone's snapshot failed:
// the cache has no checkout there.
func wtNewFixture() []project.HostCache {
	lab := wmSnap(testProjectKey, "main",
		project.Worktree{Path: "/w", Branch: "main"},
		project.Worktree{Path: "/w/lab-only", Branch: "feat/lab-only"})
	lab.Drift = project.Drift{Known: true, Behind: 3}
	far := wmCache("far", project.CacheOK, wmSnap(testProjectKey, "main", project.Worktree{Path: "/f", Branch: "main"}))
	far.Offline = true
	gone := wmSnap(testProjectKey, "main")
	gone.Err = errors.New("no checkout")
	return []project.HostCache{
		wmCache("local", project.CacheOK, wmSnap(testProjectKey, "main", project.Worktree{Path: "/r", Branch: "main"})),
		wmCache("box", "down", wmSnap(testProjectKey, "main", project.Worktree{Path: "/b", Branch: "main"})),
		wmCache("lab", project.CacheOK, lab),
		far,
		wmCache("gone", project.CacheOK, gone),
	}
}

// wtNewRefreshes counts refresh seam calls; no new-flow test reaches the real refresh.
var wtNewRefreshes atomic.Int32

func wtNewModel(t *testing.T, caches []project.HostCache) wtModel {
	t.Helper()
	fixedWtCaches(t, caches)
	origR := wtRefresh
	wtRefresh = func(project.Config) { wtNewRefreshes.Add(1) }
	t.Cleanup(func() { wtRefresh = origR })
	m := newWtModel(map[string]string{"@remote_bridge_hosts": "box lab far gone"}, "dark", testProjectKey, project.Config{}, wmNow)
	m, _ = wtUpdate(m, tea.WindowSizeMsg{Width: 100, Height: 20})
	m.sup = &wtSupervisor{}
	m.client, m.remoteOpen = "/dev/pts/9", "/fake/og-remote-open"
	return m
}

func wtType(t *testing.T, m wtModel, s string) wtModel {
	t.Helper()
	for _, r := range s {
		k := string(r)
		if r == ' ' {
			k = "space"
		}
		m = wtKey(t, m, k)
	}
	return m
}

// wtNewAtHost is the flow at the host list for branch.
func wtNewAtHost(t *testing.T, m wtModel, branch string) wtModel {
	t.Helper()
	m, _ = wtPress(t, m, wtCtrlN)
	m = wtType(t, m, branch)
	m, _ = wtPress(t, m, wtEnterKey)
	if m.nw == nil || m.nw.stage != nwHost {
		t.Fatalf("not at the host list:\n%s", wtFrame(m))
	}
	return m
}

func wtNewSelect(t *testing.T, m wtModel, host string) wtModel {
	t.Helper()
	for i, h := range m.nw.hosts {
		if h.rawHost == host {
			nw := *m.nw
			nw.hostCursor = i
			m.nw = &nw
			return m
		}
	}
	t.Fatalf("host %s not listed", host)
	return m
}

// pumpUntil feeds run messages into Update until ok(m) holds after one, and
// returns the Cmd still owed to the run.
func pumpUntil(t *testing.T, m wtModel, cmd tea.Cmd, ok func(wtModel) bool) (wtModel, tea.Cmd) {
	t.Helper()
	ch := runBatchAsync(cmd)
	for {
		msg := awaitAttachMsg(t, ch, 5*time.Second, func(msg tea.Msg) bool {
			switch msg.(type) {
			case wtPhaseMsg, wtDoneMsg:
				return true
			}
			return false
		})
		var next tea.Cmd
		m, next = wtUpdate(m, msg)
		if _, done := msg.(wtDoneMsg); done {
			t.Fatalf("run ended before the condition held: status %q", m.status)
		}
		if ok(m) {
			return m, next
		}
		ch = runBatchAsync(next)
	}
}

func atPhase(p string) func(wtModel) bool { return func(m wtModel) bool { return m.runPhase == p } }

func TestWtNewBranchPrompt(t *testing.T) {
	m := wtNewModel(t, wtNewFixture())
	m, _ = wtPress(t, m, wtCtrlN)
	if m.nw == nil || m.nw.stage != nwBranch || !strings.Contains(wtFrame(m), "branch ›") {
		t.Fatalf("ctrl+n did not open the branch prompt:\n%s", wtFrame(m))
	}
	for _, bad := range []string{"feat x", "a..b"} {
		b := wtType(t, m, bad)
		if !strings.Contains(wtFrame(b), "not a safe branch name") {
			t.Errorf("%q: no refusal:\n%s", bad, wtFrame(b))
		}
		if b, _ = wtPress(t, b, wtEnterKey); b.nw.stage != nwBranch {
			t.Errorf("%q: enter left the prompt", bad)
		}
	}
	good := wtType(t, m, "feat/x")
	if f := wtFrame(good); strings.Contains(f, "not a safe branch name") || strings.Contains(f, "already on") {
		t.Errorf("feat/x flagged:\n%s", f)
	}
	dup := wtType(t, m, "feat/lab-only")
	if !strings.Contains(wtFrame(dup), "already on lab") {
		t.Errorf("no already-on note:\n%s", wtFrame(dup))
	}
	if dup, _ = wtPress(t, dup, wtEnterKey); dup.nw.stage != nwHost {
		t.Error("enter refused a branch cached on another host")
	}
	if typed := wtKey(t, good, "backspace"); typed.nw.branch != "feat/" {
		t.Errorf("backspace: %q", typed.nw.branch)
	}
	if closed, _ := wtPress(t, good, wtEscKey); closed.nw != nil || !strings.Contains(wtFrame(closed), "^n new") {
		t.Errorf("esc did not return to the list:\n%s", wtFrame(closed))
	}
}

func TestWtNewCtrlNNeedsAProject(t *testing.T) {
	fixedWtCaches(t, append(wtFixture(), wmCache("lab", project.CacheOK, wmSnap("github.com/o/other", "main"))))
	m := newWt(t, "", 100, 20)
	if m, _ = wtPress(t, m, wtCtrlN); m.nw != nil {
		t.Error("ctrl+n opened the flow before a project was chosen")
	}
}

func TestWtNewHostList(t *testing.T) {
	m := wtNewAtHost(t, wtNewModel(t, wtNewFixture()), "feat/x")
	var listed []string
	for _, h := range m.nw.hosts {
		listed = append(listed, h.rawHost)
	}
	if want := []string{"local", "box", "lab", "far"}; !slices.Equal(listed, want) {
		t.Fatalf("hosts %q, want %q (gone has no checkout)", listed, want)
	}
	f := wtFrame(m)
	if m.nw.hostCursor != 0 || !strings.Contains(f, "▶ local") {
		t.Errorf("local not selected:\n%s", f)
	}
	for _, want := range []string{"box  (unreachable)", "lab main ↓3", "far  (offline)"} {
		if !strings.Contains(f, want) {
			t.Errorf("frame lacks %q:\n%s", want, f)
		}
	}
	if strings.Contains(f, "gone") {
		t.Errorf("a host without a checkout is listed:\n%s", f)
	}
	m, _ = wtPress(t, m, wtCtrlJ)
	if got := m.nw.hosts[m.nw.hostCursor].rawHost; got != "lab" {
		t.Errorf("ctrl+j landed on %s, want lab (box skipped)", got)
	}
	m, _ = wtPress(t, m, wtCtrlJ)
	if got := m.nw.hosts[m.nw.hostCursor].rawHost; got != "lab" {
		t.Errorf("ctrl+j moved onto %s past the last enabled host", got)
	}
	m, _ = wtPress(t, m, tea.KeyPressMsg{Code: tea.KeyUp})
	if m.nw.hostCursor != 0 {
		t.Errorf("up landed on %d, want local", m.nw.hostCursor)
	}
	if back, _ := wtPress(t, m, wtEscKey); back.nw == nil || back.nw.stage != nwBranch || back.nw.branch != "feat/x" {
		t.Error("esc did not return to the branch prompt")
	}
}

func TestWtNewDefaultsPastADownLocal(t *testing.T) {
	caches := wtNewFixture()
	caches[0].State = "down"
	m := wtNewAtHost(t, wtNewModel(t, caches), "feat/x")
	if got := m.nw.hosts[m.nw.hostCursor].rawHost; got != "lab" {
		t.Errorf("default host %s, want lab", got)
	}
	m = wtNewSelect(t, m, "box")
	if m, cmd := wtPress(t, m, wtEnterKey); m.run != nil || cmd != nil {
		t.Error("enter on a disabled host started a run")
	}
}

func TestWtNewPassesOptions(t *testing.T) {
	type call struct {
		opt      project.NewOptions
		so, se   io.Writer
		tmuxPane string
		runner   project.ScriptRunner
	}
	t.Setenv("TMUX_PANE", "%99")
	for _, tc := range []struct{ host, wantHost, label string }{
		{"local", "", "creating feat/x on local"},
		{"lab", "lab", "creating feat/x on lab"},
	} {
		t.Run(tc.host, func(t *testing.T) {
			called := make(chan call, 1)
			stubNewFn(t, func(_ context.Context, so, se io.Writer, _ project.Config, r project.ScriptRunner, opt project.NewOptions) error {
				called <- call{opt: opt, so: so, se: se, tmuxPane: opt.Getenv("TMUX_PANE"), runner: r}
				return nil
			})
			m := wtNewSelect(t, wtNewAtHost(t, wtNewModel(t, wtNewFixture()), "feat/x"), tc.host)
			m, cmd := wtPress(t, m, wtEnterKey)
			if m.run == nil || m.run.noCancelPhase != "create" || !strings.Contains(wtFrame(m), tc.label) {
				t.Fatalf("no create run:\n%s", wtFrame(m))
			}
			m, cmd = driveRun(t, m, cmd)
			c := <-called
			o := c.opt
			if o.Branch != "feat/x" || o.Project != testProjectKey || o.Host != tc.wantHost || o.Force ||
				o.RemoteOpen != "/fake/og-remote-open" || o.Client != "/dev/pts/9" || o.Phase == nil {
				t.Errorf("opts = %+v", o)
			}
			if c.tmuxPane != "" {
				t.Errorf("Getenv exposes TMUX_PANE=%q", c.tmuxPane)
			}
			if c.so == nil || c.se == nil || c.so == io.Writer(os.Stdout) || c.se == io.Writer(os.Stderr) {
				t.Errorf("writers are the process's own: %v %v", c.so, c.se)
			}
			if c.runner != wtRunner {
				t.Error("runner is not wtRunner")
			}
			if !isQuit(cmd) {
				t.Errorf("success did not quit: status %q", m.status)
			}
		})
	}
}

// phasedNew emits fetch, create and open, each after a release, then returns
// what finish makes of the run's ctx.
func phasedNew(t *testing.T, finish func(ctx context.Context) error) (ctxCh chan context.Context, step chan struct{}) {
	t.Helper()
	ctxCh, step = make(chan context.Context, 1), make(chan struct{})
	stubNewFn(t, func(ctx context.Context, _, _ io.Writer, _ project.Config, _ project.ScriptRunner, opt project.NewOptions) error {
		ctxCh <- ctx
		for _, p := range []string{"fetch", "create", "open"} {
			opt.Phase(p)
			<-step
		}
		return finish(ctx)
	})
	return ctxCh, step
}

func TestWtNewPhasesRenderAndOpenCancel(t *testing.T) {
	ctxCh, step := phasedNew(t, func(ctx context.Context) error {
		<-ctx.Done()
		return &project.CreatedError{Host: "local", Path: "/r/feat-x", Err: errKilled}
	})
	m := wtNewAtHost(t, wtNewModel(t, wtNewFixture()), "feat/x")
	m, cmd := wtPress(t, m, wtEnterKey)
	for i, p := range []string{"fetch", "create", "open"} {
		if i > 0 {
			step <- struct{}{}
		}
		m, cmd = pumpUntil(t, m, cmd, atPhase(p))
		if !strings.Contains(wtFrame(m), "· "+p+" ·") {
			t.Errorf("phase %s not shown:\n%s", p, wtFrame(m))
		}
	}
	ctx := <-ctxCh
	m, _ = wtPress(t, m, wtEscKey)
	if !strings.Contains(wtFrame(m), "cancelling…") || strings.Contains(wtFrame(m), "cancelled") {
		t.Errorf("esc during open:\n%s", wtFrame(m))
	}
	step <- struct{}{}
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("esc during open did not cancel")
	}
	m, cmd = driveRun(t, m, cmd)
	want := "created feat/x on local; open cancelled"
	if isQuit(cmd) || m.nw != nil || m.status != want || !strings.Contains(wtFrame(m), want+" — enter on its row opens it") {
		t.Errorf("quit=%v nw=%v status %q\n%s", isQuit(cmd), m.nw != nil, m.status, wtFrame(m))
	}
}

func TestWtNewOpenFailedAfterCreate(t *testing.T) {
	stubNewFn(t, func(context.Context, io.Writer, io.Writer, project.Config, project.ScriptRunner, project.NewOptions) error {
		return &project.CreatedError{Host: "lab", Path: "/w/feat-x", Err: errors.New("mirror \x1b[31mtimed out")}
	})
	m := wtNewSelect(t, wtNewAtHost(t, wtNewModel(t, wtNewFixture()), "feat/x"), "lab")
	m, cmd := wtPress(t, m, wtEnterKey)
	m, cmd = driveRun(t, m, cmd)
	want := "created feat/x on lab; open failed: mirror timed out"
	if isQuit(cmd) || m.nw != nil || m.status != want || m.statusHint != "enter on its row opens it" {
		t.Errorf("status %q hint %q, want %q", m.status, m.statusHint, want)
	}
	// The created worktree is not cached yet: the outcome refreshes so its row appears.
	before := wtNewRefreshes.Load()
	if cmd == nil {
		t.Fatal("no refresh Cmd after a create whose open failed")
	}
	if _, ok := cmd().(wtRefreshedMsg); !ok || wtNewRefreshes.Load() != before+1 {
		t.Errorf("the Cmd after a create whose open failed is not the refresh")
	}
}

func TestWtNewEscDuringFetchCancels(t *testing.T) {
	ctxCh := make(chan context.Context, 1)
	stubNewFn(t, func(ctx context.Context, _, _ io.Writer, _ project.Config, _ project.ScriptRunner, opt project.NewOptions) error {
		ctxCh <- ctx
		opt.Phase("fetch")
		<-ctx.Done()
		return errKilled
	})
	m := wtNewAtHost(t, wtNewModel(t, wtNewFixture()), "feat/x")
	m, cmd := wtPress(t, m, wtEnterKey)
	m, cmd = pumpUntil(t, m, cmd, atPhase("fetch"))
	ctx := <-ctxCh
	m, _ = wtPress(t, m, wtEscKey)
	if !strings.Contains(wtFrame(m), "cancelling…") {
		t.Errorf("no cancelling note:\n%s", wtFrame(m))
	}
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("esc during fetch did not cancel")
	}
	m, cmd = driveRun(t, m, cmd)
	if isQuit(cmd) || m.nw != nil || m.status != "cancelled — nothing was created" {
		t.Errorf("status %q nw=%v", m.status, m.nw != nil)
	}
}

func TestWtNewEscDuringCreateIgnored(t *testing.T) {
	ctxCh, step := phasedNew(t, func(context.Context) error { return nil })
	m := wtNewAtHost(t, wtNewModel(t, wtNewFixture()), "feat/x")
	m, cmd := wtPress(t, m, wtEnterKey)
	m, cmd = pumpUntil(t, m, cmd, atPhase("fetch"))
	ctx := <-ctxCh
	step <- struct{}{}
	m, cmd = pumpUntil(t, m, cmd, atPhase("create"))
	m, _ = wtPress(t, m, wtEscKey)
	if ctx.Err() != nil || m.run.cancelling || !strings.Contains(wtFrame(m), "creating — can't cancel") {
		t.Fatalf("esc during create: ctx=%v\n%s", ctx.Err(), wtFrame(m))
	}
	step <- struct{}{}
	step <- struct{}{}
	if m, cmd = driveRun(t, m, cmd); !isQuit(cmd) {
		t.Errorf("create success did not quit: status %q", m.status)
	}
}

// The screen still shows fetch when esc lands, but the run is past its cancel
// check and creates the worktree: success, never "cancelled".
func TestWtNewEscLagsTheRun(t *testing.T) {
	ctxCh, proceed := make(chan context.Context, 1), make(chan struct{})
	stubNewFn(t, func(ctx context.Context, _, _ io.Writer, _ project.Config, _ project.ScriptRunner, opt project.NewOptions) error {
		ctxCh <- ctx
		opt.Phase("fetch")
		<-proceed
		return nil
	})
	m := wtNewAtHost(t, wtNewModel(t, wtNewFixture()), "feat/x")
	m, cmd := wtPress(t, m, wtEnterKey)
	m, cmd = pumpUntil(t, m, cmd, atPhase("fetch"))
	<-ctxCh
	m, _ = wtPress(t, m, wtEscKey)
	if f := wtFrame(m); !strings.Contains(f, "cancelling…") || strings.Contains(f, "cancelled") {
		t.Errorf("esc before the run returned:\n%s", f)
	}
	close(proceed)
	m, cmd = driveRun(t, m, cmd)
	if !isQuit(cmd) || strings.Contains(m.status, "cancelled") {
		t.Errorf("quit=%v status %q, want the created run to quit", isQuit(cmd), m.status)
	}
}

func TestWtNewWarnPhaseShows(t *testing.T) {
	stubNewFn(t, func(ctx context.Context, _, _ io.Writer, _ project.Config, _ project.ScriptRunner, opt project.NewOptions) error {
		opt.Phase("fetch")
		opt.Phase("warn|could not check box for feat/x; it may be checked out there")
		<-ctx.Done()
		return errKilled
	})
	m := wtNewAtHost(t, wtNewModel(t, wtNewFixture()), "feat/x")
	m, cmd := wtPress(t, m, wtEnterKey)
	defer m.run.cancel()
	m, _ = pumpUntil(t, m, cmd, func(m wtModel) bool { return m.runWarn != "" })
	if f := wtFrame(m); !strings.Contains(f, "could not check box") {
		t.Errorf("warn not beside the spinner:\n%s", f)
	}
}

func TestWtNewErrorRetryAndBack(t *testing.T) {
	var calls atomic.Int32
	stubNewFn(t, func(context.Context, io.Writer, io.Writer, project.Config, project.ScriptRunner, project.NewOptions) error {
		calls.Add(1)
		return errors.New("feat/x is already checked out on \x1b[2Jlab")
	})
	m := wtNewAtHost(t, wtNewModel(t, wtNewFixture()), "feat/x")
	m, cmd := wtPress(t, m, wtEnterKey)
	m, _ = driveRun(t, m, cmd)
	f := wtFrame(m)
	if m.nw == nil || m.nw.stage != nwErr || !strings.Contains(f, "feat/x is already checked out on lab") || !strings.Contains(f, "enter retry · esc back") {
		t.Fatalf("error stage:\n%s", f)
	}
	m, cmd = wtPress(t, m, wtEnterKey)
	if m, _ = driveRun(t, m, cmd); calls.Load() != 2 || m.nw.stage != nwErr {
		t.Errorf("retry: calls=%d stage=%d", calls.Load(), m.nw.stage)
	}
	if m, _ = wtPress(t, m, wtEscKey); m.nw.stage != nwHost {
		t.Errorf("esc from the error went to stage %d, want host", m.nw.stage)
	}
}

// --- approval ---

const wtDigest = "d1g3st"

// approvalsFixture answers PendingApprovals through the real parser: n long
// reviewable commands or, when hostile, commands carrying escapes and a bidi
// control, which the parser must replace and refuse.
type approvalsFixture struct {
	n       int
	hostile bool
}

func (h approvalsFixture) Run(context.Context, []string) (string, string, error) {
	return "", "", errors.New("unexpected Run")
}

func (h approvalsFixture) RunScript(context.Context, []string, string) (string, string, error) {
	var cmds []string
	for i := range h.n {
		tmpl := fmt.Sprintf("cmd-%02d #(evil) %s END-%02d", i, strings.Repeat("x", 150), i)
		name := fmt.Sprintf("step%02d", i)
		if h.hostile {
			tmpl = fmt.Sprintf("cmd-%02d \x1b[2J#(evil)\u202e END-%02d", i, i)
			name = fmt.Sprintf("step\x1b]0;pwn\a%02d", i)
		}
		tj, _ := json.Marshal(tmpl)
		nj, _ := json.Marshal(name)
		cmds = append(cmds, fmt.Sprintf(`{"phase":"post-create","name":%s,"template":%s,"approved":false}`, nj, tj))
	}
	doc := `{"state":"approval_required","commands":[` + strings.Join(cmds, ",") + `]}`
	return "json|" + doc + "\ndigest|" + wtDigest + "\n", "", nil
}

type approvalSeams struct {
	mu       sync.Mutex
	news     int
	reads    int
	approves [][3]string
}

func (s *approvalSeams) counts() (news, reads, approves int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.news, s.reads, len(s.approves)
}

// stubApprovalFlow: newFn needs approval until approveFn has succeeded once;
// pendingFn reads the fixture's commands; approveFn returns approveErr.
func stubApprovalFlow(t *testing.T, fx approvalsFixture, approveErr error) *approvalSeams {
	t.Helper()
	s := &approvalSeams{}
	stubNewFn(t, func(context.Context, io.Writer, io.Writer, project.Config, project.ScriptRunner, project.NewOptions) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.news++
		if len(s.approves) == 0 || approveErr != nil {
			return &project.ApprovalNeededError{Host: "lab", RepoPath: "/srv/r"}
		}
		return nil
	})
	stubPendingFn(t, func(ctx context.Context, _ project.ScriptRunner, host, repo string) (project.Approvals, error) {
		s.mu.Lock()
		s.reads++
		s.mu.Unlock()
		return project.PendingApprovals(ctx, fx, host, repo)
	})
	stubApproveFn(t, func(_ context.Context, _ project.ScriptRunner, host, repo, digest string) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.approves = append(s.approves, [3]string{host, repo, digest})
		return approveErr
	})
	return s
}

// wtAtApproval runs the create, which needs approval, and the pending read.
func wtAtApproval(t *testing.T) wtModel {
	t.Helper()
	return wtAtApprovalIn(t, 100, 20)
}

// wtAtApprovalIn is wtAtApproval with the popup resized to w x h before the
// list arrives.
func wtAtApprovalIn(t *testing.T, w, h int) wtModel {
	t.Helper()
	m := wtNewSelect(t, wtNewAtHost(t, wtNewModel(t, wtNewFixture()), "feat/x"), "lab")
	m, cmd := wtPress(t, m, wtEnterKey)
	m, cmd = driveRun(t, m, cmd)
	if m.run == nil || !strings.Contains(wtFrame(m), "reading hooks on lab") {
		t.Fatalf("approval-needed did not read the hooks:\n%s", wtFrame(m))
	}
	m, _ = wtUpdate(m, tea.WindowSizeMsg{Width: w, Height: h})
	m, _ = driveRun(t, m, cmd)
	if m.nw == nil || m.nw.stage != nwApprove {
		t.Fatalf("not at the approval list:\n%s", wtFrame(m))
	}
	return m
}

func scrollToEnd(t *testing.T, m wtModel) wtModel {
	t.Helper()
	for range 500 {
		if m.nw.seenEnd {
			return m
		}
		m, _ = wtPress(t, m, wtCtrlJ)
	}
	t.Fatal("never reached the end of the list")
	return m
}

func TestWtNewApprovalListAndGate(t *testing.T) {
	s := stubApprovalFlow(t, approvalsFixture{n: 30}, nil)
	m := wtAtApproval(t)
	raw, f := m.View().Content, wtFrame(m)
	if !strings.Contains(f, "lab: 30 project hook command(s) need approval before wt can create a worktree") {
		t.Errorf("no approval header:\n%s", f)
	}
	if !strings.Contains(f, "post-create step00: cmd-00 #(evil) xxx") || !strings.Contains(f, "END-00") {
		t.Errorf("first command not shown whole across wrapped lines:\n%s", f)
	}
	for line := range strings.SplitSeq(raw, "\n") {
		if w := visibleWidth(line); w > m.width {
			t.Errorf("line %d cells wide in a %d popup: %q", w, m.width, stripANSI(line))
		}
	}
	if !strings.Contains(f, "scroll to review all 30 commands") {
		t.Errorf("no scroll hint:\n%s", f)
	}
	m, cmd := wtPress(t, m, wtAKey)
	if _, _, approves := s.counts(); approves != 0 || cmd != nil || m.nw.stage != nwApprove {
		t.Fatal("a approved before the list was scrolled to its end")
	}

	m = scrollToEnd(t, m)
	f = wtFrame(m)
	if !strings.Contains(f, "END-29") || !strings.Contains(f, "a approve on lab and retry · esc back") {
		t.Errorf("end of list:\n%s", f)
	}
	m, cmd = wtPress(t, m, wtAKey)
	if m.run == nil || !strings.Contains(wtFrame(m), "approving hooks on lab") {
		t.Fatalf("a did not start the approval:\n%s", wtFrame(m))
	}
	m, cmd = driveRun(t, m, cmd)
	if m.run == nil || !strings.Contains(wtFrame(m), "creating feat/x on lab") {
		t.Fatalf("approval did not re-run the create:\n%s", wtFrame(m))
	}
	m, cmd = driveRun(t, m, cmd)
	news, reads, _ := s.counts()
	if !isQuit(cmd) || news != 2 || reads != 1 {
		t.Errorf("quit=%v news=%d reads=%d status %q", isQuit(cmd), news, reads, m.status)
	}
	if want := [][3]string{{"lab", "/srv/r", wtDigest}}; !slices.Equal(s.approves, want) {
		t.Errorf("approveFn calls %q, want %q", s.approves, want)
	}
}

func TestWtNewApprovalOtherKeysApproveNothing(t *testing.T) {
	for _, key := range []tea.KeyPressMsg{wtEscKey, {Code: 'x', Text: "x"}, {Code: 'A', Text: "A"}, wtEnterKey} {
		t.Run(key.String(), func(t *testing.T) {
			s := stubApprovalFlow(t, approvalsFixture{n: 3}, nil)
			m := wtAtApproval(t)
			if !m.nw.seenEnd {
				t.Fatal("a list that fits is not marked seen")
			}
			m, cmd := wtPress(t, m, key)
			if m.nw.stage != nwHost || cmd != nil || m.run != nil {
				t.Errorf("stage %d after %s, want the host list", m.nw.stage, key)
			}
			if _, _, approves := s.counts(); approves != 0 {
				t.Errorf("approveFn ran %d times", approves)
			}
		})
	}
}

func TestWtNewApprovalTooLongRefused(t *testing.T) {
	stubNewFn(t, func(context.Context, io.Writer, io.Writer, project.Config, project.ScriptRunner, project.NewOptions) error {
		return &project.ApprovalNeededError{Host: "lab", RepoPath: "/srv/r"}
	})
	stubPendingFn(t, func(context.Context, project.ScriptRunner, string, string) (project.Approvals, error) {
		return project.Approvals{Host: "lab", RepoPath: "/srv/r", Digest: wtDigest, TooLong: true,
			Commands: []project.ApprovalCommand{{Phase: "post-create", Template: "make"}}}, nil
	})
	var approves atomic.Int32
	stubApproveFn(t, func(context.Context, project.ScriptRunner, string, string, string) error {
		approves.Add(1)
		return nil
	})
	m := wtAtApproval(t)
	want := "a template is too long to review here — approve on lab with wt config approvals add"
	if !strings.Contains(wtFrame(m), want) {
		t.Errorf("no too-long hint:\n%s", wtFrame(m))
	}
	if m, cmd := wtPress(t, m, wtAKey); cmd != nil || m.nw.stage != nwApprove || approves.Load() != 0 {
		t.Error("a approved a list with a template too long to show")
	}
}

func TestWtNewApprovalsChangedRereads(t *testing.T) {
	s := stubApprovalFlow(t, approvalsFixture{n: 30}, errApprovalsChanged)
	m := scrollToEnd(t, wtAtApproval(t))
	m, cmd := wtPress(t, m, wtAKey)
	m, cmd = driveRun(t, m, cmd)
	if m.run == nil || !strings.Contains(wtFrame(m), "reading hooks on lab") {
		t.Fatalf("a changed list was not re-read:\n%s", wtFrame(m))
	}
	m, _ = driveRun(t, m, cmd)
	news, reads, approves := s.counts()
	if news != 1 || reads != 2 || approves != 1 {
		t.Errorf("news=%d reads=%d approves=%d, want 1, 2, 1", news, reads, approves)
	}
	f := wtFrame(m)
	if m.nw.stage != nwApprove || m.nw.seenEnd || m.nw.scroll != 0 ||
		!strings.Contains(f, "the pending hooks changed on lab — review them again") || !strings.Contains(f, "scroll to review all 30 commands") {
		t.Errorf("redraw: stage=%d seenEnd=%v scroll=%d\n%s", m.nw.stage, m.nw.seenEnd, m.nw.scroll, f)
	}
}

var errApprovalsChanged = fmt.Errorf("the pending hooks changed on lab — review them again: %w", project.ErrApprovalsChanged)

// stubFixedApprovals makes the create need approval, answers the pending read
// with a, and counts approveFn calls.
func stubFixedApprovals(t *testing.T, a project.Approvals) *atomic.Int32 {
	t.Helper()
	stubNewFn(t, func(context.Context, io.Writer, io.Writer, project.Config, project.ScriptRunner, project.NewOptions) error {
		return &project.ApprovalNeededError{Host: "lab", RepoPath: "/srv/r"}
	})
	stubPendingFn(t, func(context.Context, project.ScriptRunner, string, string) (project.Approvals, error) {
		return a, nil
	})
	approves := new(atomic.Int32)
	stubApproveFn(t, func(context.Context, project.ScriptRunner, string, string, string) error {
		approves.Add(1)
		return nil
	})
	return approves
}

func lastFrameLine(m wtModel) string {
	lines := strings.Split(m.View().Content, "\n")
	return lines[len(lines)-1]
}

func TestWtNewApprovalUnreviewableRefused(t *testing.T) {
	s := stubApprovalFlow(t, approvalsFixture{n: 3, hostile: true}, nil)
	m := wtAtApprovalIn(t, 120, 20)
	raw, f := m.View().Content, wtFrame(m)
	for _, bad := range []string{"\x1b[2J", "\x1b]0;", "\u202e", "\a"} {
		if strings.Contains(raw, bad) {
			t.Errorf("frame carries %q from a template", bad)
		}
	}
	if !strings.Contains(f, "review on the host") {
		t.Errorf("no placeholder for the hidden template:\n%s", f)
	}
	if want := "a hook holds control, non-ASCII or trailing-whitespace characters — approve on lab with wt config approvals add"; !strings.Contains(f, want) {
		t.Errorf("no unreviewable hint:\n%s", f)
	}
	if !m.nw.seenEnd {
		t.Fatal("a list that fits is not marked seen")
	}
	if m, cmd := wtPress(t, m, wtAKey); cmd != nil || m.nw.stage != nwApprove {
		t.Error("a acted on an unreviewable list")
	}
	if _, _, approves := s.counts(); approves != 0 {
		t.Errorf("approveFn ran %d times", approves)
	}
	m, _ = wtUpdate(m, tea.WindowSizeMsg{Width: 50, Height: 20})
	if last := lastFrameLine(m); visibleWidth(last) != 50 || !strings.HasSuffix(stripANSI(last), " — approve on lab with wt config approvals add") {
		t.Errorf("hint cut at width 50: %q", stripANSI(last))
	}
}

// A template's newlines are real line breaks, counted by scroll and seenEnd.
func TestWtNewApprovalMultiLineTemplate(t *testing.T) {
	stubFixedApprovals(t, project.Approvals{Host: "lab", RepoPath: "/srv/r", Digest: wtDigest,
		Commands: []project.ApprovalCommand{{Phase: "post-create", Name: "deps", Template: "npm ci\nmake build"}}})
	m := wtAtApproval(t)
	lines := strings.Split(wtFrame(m), "\n")
	i := slices.IndexFunc(lines, func(l string) bool { return strings.TrimRight(l, " ") == " post-create deps: npm ci" })
	if i < 0 || i+1 >= len(lines) || strings.TrimRight(lines[i+1], " ") != "   make build" {
		t.Errorf("template not on two lines:\n%s", wtFrame(m))
	}

	stubFixedApprovals(t, project.Approvals{Host: "lab", RepoPath: "/srv/r", Digest: wtDigest,
		Commands: []project.ApprovalCommand{{Phase: "post-create", Template: strings.Repeat("echo\n", 30) + "END"}}})
	m = wtAtApproval(t)
	if m.nw.seenEnd || strings.Contains(wtFrame(m), "END") {
		t.Fatalf("a 31-line template counted as fitting:\n%s", wtFrame(m))
	}
	if m = scrollToEnd(t, m); !strings.Contains(wtFrame(m), "   END") {
		t.Errorf("last line not shown at the end:\n%s", wtFrame(m))
	}
}

// A hard-wrapped run of spaces must not read as a newline: the wrapped piece is
// marked with ↪, a newline's line is not, and both keep a 3-cell prefix.
func TestWtNewApprovalWrapMarkedApartFromNewline(t *testing.T) {
	frame := func(tmpl string) []string {
		stubFixedApprovals(t, project.Approvals{Host: "lab", RepoPath: "/srv/r", Digest: wtDigest,
			Commands: []project.ApprovalCommand{{Phase: "post-create", Template: tmpl}}})
		m := wtAtApprovalIn(t, 40, 20)
		for l := range strings.SplitSeq(m.View().Content, "\n") {
			if w := visibleWidth(l); w != 40 {
				t.Errorf("line %d cells wide in a 40 popup: %q", w, stripANSI(l))
			}
		}
		return strings.Split(wtFrame(m), "\n")
	}
	wrapped := frame("rm -rf ~/" + strings.Repeat(" ", 17) + "build")
	newline := frame("rm -rf ~/\nbuild")
	if slices.Equal(wrapped, newline) {
		t.Fatalf("wrapped and newline templates render alike:\n%s", strings.Join(wrapped, "\n"))
	}
	hasLine := func(lines []string, want string) bool {
		return slices.ContainsFunc(lines, func(l string) bool { return strings.TrimRight(l, " ") == want })
	}
	if !hasLine(wrapped, "  ↪build") {
		t.Errorf("wrapped piece not marked:\n%s", strings.Join(wrapped, "\n"))
	}
	if !hasLine(newline, "   build") || slices.ContainsFunc(newline, func(l string) bool { return strings.Contains(l, "↪") }) {
		t.Errorf("newline line marked as a wrap:\n%s", strings.Join(newline, "\n"))
	}
}

// A popup too small to draw any list row never marks the list seen.
func TestWtNewApprovalTooSmallNeverSeen(t *testing.T) {
	press := func(t *testing.T, m wtModel, n int) wtModel {
		t.Helper()
		for range n {
			m, _ = wtPress(t, m, wtCtrlJ)
		}
		return m
	}
	t.Run("height 3", func(t *testing.T) {
		s := stubApprovalFlow(t, approvalsFixture{n: 1}, nil)
		m := press(t, wtAtApprovalIn(t, 100, 3), 10)
		if m.nw.seenEnd || !strings.Contains(wtFrame(m), "popup too small to review the hooks") {
			t.Errorf("seenEnd=%v\n%s", m.nw.seenEnd, wtFrame(m))
		}
		m.nw.seenEnd = true // a list seen earlier stays refused while it cannot be drawn
		if m, cmd := wtPress(t, m, wtAKey); cmd != nil || m.nw.stage != nwApprove {
			t.Error("a acted in a popup too small to review")
		}
		if _, _, approves := s.counts(); approves != 0 {
			t.Errorf("approveFn ran %d times", approves)
		}
	})
	t.Run("height 4 with the changed notice", func(t *testing.T) {
		stubApprovalFlow(t, approvalsFixture{n: 1}, errApprovalsChanged)
		m := wtAtApproval(t)
		m, cmd := wtPress(t, m, wtAKey)
		m, cmd = driveRun(t, m, cmd)
		m, _ = wtUpdate(m, tea.WindowSizeMsg{Width: 100, Height: 4})
		m, _ = driveRun(t, m, cmd)
		if m.nw.stage != nwApprove || m.nw.err == "" {
			t.Fatalf("not at the re-read list: stage %d", m.nw.stage)
		}
		if m = press(t, m, 10); m.nw.seenEnd {
			t.Errorf("seenEnd latched with no list row drawn:\n%s", wtFrame(m))
		}
	})
	t.Run("width 4", func(t *testing.T) {
		stubApprovalFlow(t, approvalsFixture{n: 2}, nil)
		if m := press(t, wtAtApprovalIn(t, 4, 20), 500); m.nw.seenEnd {
			t.Error("seenEnd latched at width 4")
		}
	})
}

func TestWtNewApprovalResizeKeepsListVisible(t *testing.T) {
	stubApprovalFlow(t, approvalsFixture{n: 30}, nil)
	m := scrollToEnd(t, wtAtApprovalIn(t, 40, 20))
	m, _ = wtUpdate(m, tea.WindowSizeMsg{Width: 200, Height: 20})
	lines := strings.Split(wtFrame(m), "\n")
	if !strings.HasPrefix(lines[2], " post-create step") || !strings.Contains(wtFrame(m), "END-29") {
		t.Errorf("list blank after widening:\n%s", wtFrame(m))
	}
}

func TestWtNewSuccessWarnStaysOpen(t *testing.T) {
	stubNewFn(t, func(_ context.Context, _, _ io.Writer, _ project.Config, _ project.ScriptRunner, opt project.NewOptions) error {
		opt.Phase("open")
		opt.Phase("warn|could not switch to tmux-og: no current client")
		return nil
	})
	m := wtNewAtHost(t, wtNewModel(t, wtNewFixture()), "feat/x")
	m, cmd := wtPress(t, m, wtEnterKey)
	m, cmd = driveRun(t, m, cmd)
	if isQuit(cmd) || m.nw != nil || !strings.Contains(wtFrame(m), "could not switch to tmux-og: no current client — esc to close") {
		t.Fatalf("quit=%v nw=%v\n%s", isQuit(cmd), m.nw != nil, wtFrame(m))
	}
	before := wtNewRefreshes.Load()
	if cmd == nil {
		t.Fatal("no refresh Cmd")
	}
	if _, ok := cmd().(wtRefreshedMsg); !ok || wtNewRefreshes.Load() != before+1 {
		t.Error("the Cmd after a warned create is not the refresh")
	}
}

// A warning before the create (a host new could not check) and declaration
// errors on stderr do not keep a successful create open.
func TestWtNewCheckWarnBeforeCreateQuits(t *testing.T) {
	stubNewFn(t, func(_ context.Context, _, se io.Writer, _ project.Config, _ project.ScriptRunner, opt project.NewOptions) error {
		opt.Phase("fetch")
		_, _ = io.WriteString(se, "og project: lab: duplicate project key tmux-og\n")
		opt.Phase("warn|could not check box for feat/x; it may be checked out there")
		_, _ = io.WriteString(se, "og project: warning: could not check box for feat/x; it may be checked out there\n")
		opt.Phase("create")
		opt.Phase("open")
		return nil
	})
	m := wtNewAtHost(t, wtNewModel(t, wtNewFixture()), "feat/x")
	m, cmd := wtPress(t, m, wtEnterKey)
	if m, cmd = driveRun(t, m, cmd); !isQuit(cmd) {
		t.Errorf("create with a pre-create warning did not quit: status %q", m.status)
	}
}

// esc while the approval is in flight: wt may still save it, but no create
// follows.
func TestWtNewEscDuringApproveCreatesNothing(t *testing.T) {
	s := stubApprovalFlow(t, approvalsFixture{n: 1}, nil)
	entered, release := make(chan struct{}), make(chan struct{})
	stubApproveFn(t, func(context.Context, project.ScriptRunner, string, string, string) error {
		close(entered)
		<-release
		return nil
	})
	m := scrollToEnd(t, wtAtApproval(t))
	m, cmd := wtPress(t, m, wtAKey)
	ch := runBatchAsync(cmd)
	<-entered
	m, _ = wtPress(t, m, wtEscKey)
	close(release)
	m, cmd = driveRunFrom(t, m, ch)
	want := "cancelled — nothing was created; hooks approved on lab"
	if news, reads, _ := s.counts(); news != 1 || reads != 1 || m.run != nil || cmd != nil {
		t.Errorf("news=%d reads=%d run=%v cmd=%v, want no create", news, reads, m.run != nil, cmd != nil)
	}
	if m.nw == nil || m.nw.stage != nwHost || m.status != want || !strings.Contains(wtFrame(m), want) {
		t.Errorf("status %q\n%s", m.status, wtFrame(m))
	}
}

// A prep that reports approval needed after esc must not chain a pending read.
func TestWtNewEscDuringPrepNoPendingRead(t *testing.T) {
	s := stubApprovalFlow(t, approvalsFixture{n: 1}, nil)
	stubNewFn(t, func(ctx context.Context, _, _ io.Writer, _ project.Config, _ project.ScriptRunner, opt project.NewOptions) error {
		opt.Phase("fetch")
		<-ctx.Done()
		return &project.ApprovalNeededError{Host: "lab", RepoPath: "/srv/r"}
	})
	m := wtNewSelect(t, wtNewAtHost(t, wtNewModel(t, wtNewFixture()), "feat/x"), "lab")
	m, cmd := wtPress(t, m, wtEnterKey)
	m, cmd = pumpUntil(t, m, cmd, atPhase("fetch"))
	m, _ = wtPress(t, m, wtEscKey)
	m, cmd = driveRun(t, m, cmd)
	if _, reads, _ := s.counts(); reads != 0 || m.run != nil || cmd != nil {
		t.Errorf("reads=%d run=%v, want no pending read", reads, m.run != nil)
	}
	if m.nw != nil || m.status != "cancelled — nothing was created" {
		t.Errorf("status %q", m.status)
	}
}

// esc while the pending read is in flight: a read that still succeeds is not
// shown.
func TestWtNewEscDuringPendingReadCancels(t *testing.T) {
	stubApprovalFlow(t, approvalsFixture{n: 1}, nil)
	entered, release := make(chan struct{}), make(chan struct{})
	stubPendingFn(t, func(context.Context, project.ScriptRunner, string, string) (project.Approvals, error) {
		close(entered)
		<-release
		return project.Approvals{Host: "lab", RepoPath: "/srv/r", Commands: []project.ApprovalCommand{{Phase: "post-create", Template: "make"}}}, nil
	})
	m := wtNewSelect(t, wtNewAtHost(t, wtNewModel(t, wtNewFixture()), "feat/x"), "lab")
	m, cmd := wtPress(t, m, wtEnterKey)
	m, cmd = driveRun(t, m, cmd)
	ch := runBatchAsync(cmd)
	<-entered
	m, _ = wtPress(t, m, wtEscKey)
	close(release)
	m, _ = driveRunFrom(t, m, ch)
	if m.run != nil || m.nw == nil || m.nw.stage != nwHost || m.status != "cancelled" {
		t.Errorf("run=%v status %q\n%s", m.run != nil, m.status, wtFrame(m))
	}
}

// The approve-cancel status leads with its outcome: the host stage reserves its
// key hints, so a long host would otherwise push "nothing was created" off.
func TestWtNewApproveCancelStatusKeepsOutcome(t *testing.T) {
	long := "box.tail1234.ts.net"
	for _, host := range []string{"lab", long} {
		t.Run(host, func(t *testing.T) {
			stubApprovalFlow(t, approvalsFixture{n: 1}, nil)
			entered, release := make(chan struct{}), make(chan struct{})
			stubApproveFn(t, func(context.Context, project.ScriptRunner, string, string, string) error {
				close(entered)
				<-release
				return nil
			})
			caches := append(wtNewFixture(), wmCache(long, project.CacheOK, wmSnap(testProjectKey, "main", project.Worktree{Path: "/t", Branch: "main"})))
			m := wtNewSelect(t, wtNewAtHost(t, wtNewModel(t, caches), "feat/x"), host)
			m, _ = wtUpdate(m, tea.WindowSizeMsg{Width: 70, Height: 20})
			m, cmd := wtPress(t, m, wtEnterKey)
			m, cmd = driveRun(t, m, cmd)
			m, _ = driveRun(t, m, cmd)
			m, cmd = wtPress(t, scrollToEnd(t, m), wtAKey)
			ch := runBatchAsync(cmd)
			<-entered
			m, _ = wtPress(t, m, wtEscKey)
			close(release)
			m, _ = driveRunFrom(t, m, ch)
			if f := wtFrame(m); m.status != "cancelled — nothing was created; hooks approved on "+host || !strings.Contains(f, "cancelled — nothing was created") {
				t.Errorf("status %q\n%s", m.status, f)
			}
		})
	}
}

// startedAfterExit starts the run cmd and waits for its job to return, so an
// esc pressed next lands before the done message: cancelled stays false and
// only cancelReq is set.
func startedAfterExit(t *testing.T, m wtModel, cmd tea.Cmd) <-chan tea.Msg {
	t.Helper()
	ch := runBatchAsync(cmd)
	select {
	case <-m.run.exited:
	case <-time.After(5 * time.Second):
		t.Fatal("the job did not return")
	}
	return ch
}

func TestWtNewEscAfterPrepReturnedNoPendingRead(t *testing.T) {
	s := stubApprovalFlow(t, approvalsFixture{n: 1}, nil)
	m := wtNewSelect(t, wtNewAtHost(t, wtNewModel(t, wtNewFixture()), "feat/x"), "lab")
	m, cmd := wtPress(t, m, wtEnterKey)
	ch := startedAfterExit(t, m, cmd)
	m, _ = wtPress(t, m, wtEscKey)
	m, cmd = driveRunFrom(t, m, ch)
	if _, reads, _ := s.counts(); reads != 0 || m.run != nil || cmd != nil {
		t.Errorf("reads=%d run=%v cmd=%v, want no pending read", reads, m.run != nil, cmd != nil)
	}
	if m.nw != nil || m.status != "cancelled — nothing was created" {
		t.Errorf("status %q", m.status)
	}
}

func TestWtNewEscAfterApproveReturnedNoReread(t *testing.T) {
	s := stubApprovalFlow(t, approvalsFixture{n: 1}, errApprovalsChanged)
	m := scrollToEnd(t, wtAtApproval(t))
	m, cmd := wtPress(t, m, wtAKey)
	ch := startedAfterExit(t, m, cmd)
	m, _ = wtPress(t, m, wtEscKey)
	m, cmd = driveRunFrom(t, m, ch)
	if _, reads, _ := s.counts(); reads != 1 || m.run != nil || cmd != nil {
		t.Errorf("reads=%d run=%v cmd=%v, want no second read", reads, m.run != nil, cmd != nil)
	}
	if m.nw == nil || m.nw.stage != nwHost || !strings.HasPrefix(m.status, "cancelled") {
		t.Errorf("status %q\n%s", m.status, wtFrame(m))
	}
}

// esc while the approval is in flight: a changed list is not re-read.
func TestWtNewEscDuringApproveNoReread(t *testing.T) {
	s := stubApprovalFlow(t, approvalsFixture{n: 1}, nil)
	entered := make(chan struct{})
	stubApproveFn(t, func(ctx context.Context, _ project.ScriptRunner, _, _, _ string) error {
		close(entered)
		<-ctx.Done()
		return errApprovalsChanged
	})
	m := scrollToEnd(t, wtAtApproval(t))
	m, cmd := wtPress(t, m, wtAKey)
	ch := runBatchAsync(cmd)
	<-entered
	m, _ = wtPress(t, m, wtEscKey)
	m, cmd = driveRunFrom(t, m, ch)
	if _, reads, _ := s.counts(); reads != 1 || m.run != nil || cmd != nil {
		t.Errorf("reads=%d run=%v cmd=%v, want no second read", reads, m.run != nil, cmd != nil)
	}
	if m.nw == nil || m.nw.stage != nwHost || !strings.HasPrefix(m.status, "cancelled") {
		t.Errorf("status %q\n%s", m.status, wtFrame(m))
	}
}

func TestWtNewEscAfterPendingFailedCancels(t *testing.T) {
	stubApprovalFlow(t, approvalsFixture{n: 1}, nil)
	stubPendingFn(t, func(context.Context, project.ScriptRunner, string, string) (project.Approvals, error) {
		return project.Approvals{}, errors.New("could not read pending hooks on lab")
	})
	m := wtNewSelect(t, wtNewAtHost(t, wtNewModel(t, wtNewFixture()), "feat/x"), "lab")
	m, cmd := wtPress(t, m, wtEnterKey)
	m, cmd = driveRun(t, m, cmd)
	ch := startedAfterExit(t, m, cmd)
	m, _ = wtPress(t, m, wtEscKey)
	m, _ = driveRunFrom(t, m, ch)
	if m.run != nil || m.nw == nil || m.nw.stage != nwHost || m.status != "cancelled" {
		t.Errorf("run=%v status %q\n%s", m.run != nil, m.status, wtFrame(m))
	}
}

func TestWtNewCreateUnknownNoRetry(t *testing.T) {
	var calls atomic.Int32
	stubNewFn(t, func(context.Context, io.Writer, io.Writer, project.Config, project.ScriptRunner, project.NewOptions) error {
		calls.Add(1)
		return &project.CreateUnknownError{Host: "lab", Branch: "feat/x", Err: errors.New("lab: signal: \x1b[31mkilled")}
	})
	m := wtNewSelect(t, wtNewAtHost(t, wtNewModel(t, wtNewFixture()), "feat/x"), "lab")
	m, cmd := wtPress(t, m, wtEnterKey)
	m, cmd = driveRun(t, m, cmd)
	want := "feat/x may have been created on lab: lab: signal: killed — its row appears after refresh"
	if isQuit(cmd) || m.nw != nil || !strings.Contains(wtFrame(m), want) || strings.Contains(wtFrame(m), "retry") {
		t.Fatalf("quit=%v nw=%v\n%s", isQuit(cmd), m.nw != nil, wtFrame(m))
	}
	before := wtNewRefreshes.Load()
	if cmd == nil {
		t.Fatal("no refresh Cmd")
	}
	if _, ok := cmd().(wtRefreshedMsg); !ok || wtNewRefreshes.Load() != before+1 || calls.Load() != 1 {
		t.Errorf("not the refresh, or create ran %d times", calls.Load())
	}
}

// At width 50 a 120-cell error still ends on its action.
func TestWtNewLongErrorsKeepTheirAction(t *testing.T) {
	long := "wt failed on lab: " + strings.Repeat("y", 102)
	t.Run("error stage wraps", func(t *testing.T) {
		stubNewFn(t, func(context.Context, io.Writer, io.Writer, project.Config, project.ScriptRunner, project.NewOptions) error {
			return errors.New(long)
		})
		m := wtNewAtHost(t, wtNewModel(t, wtNewFixture()), "feat/x")
		m, _ = wtUpdate(m, tea.WindowSizeMsg{Width: 50, Height: 20})
		m, cmd := wtPress(t, m, wtEnterKey)
		m, _ = driveRun(t, m, cmd)
		lines := strings.Split(wtFrame(m), "\n")
		var body strings.Builder
		for _, l := range lines[1 : len(lines)-1] {
			body.WriteString(strings.TrimPrefix(strings.TrimRight(l, " "), " "))
		}
		if m.nw.stage != nwErr || body.String() != long || !strings.HasSuffix(strings.TrimRight(lines[len(lines)-1], " "), "enter retry · esc back") {
			t.Errorf("error not wrapped whole:\n%s", wtFrame(m))
		}
	})
	t.Run("created status", func(t *testing.T) {
		stubNewFn(t, func(context.Context, io.Writer, io.Writer, project.Config, project.ScriptRunner, project.NewOptions) error {
			return &project.CreatedError{Host: "lab", Path: "/w/feat-x", Err: errors.New(long)}
		})
		m := wtNewAtHost(t, wtNewModel(t, wtNewFixture()), "feat/x")
		m, _ = wtUpdate(m, tea.WindowSizeMsg{Width: 50, Height: 20})
		m, cmd := wtPress(t, m, wtEnterKey)
		m, _ = driveRun(t, m, cmd)
		if last := lastFrameLine(m); visibleWidth(last) != 50 || !strings.HasSuffix(stripANSI(last), " — enter on its row opens it") {
			t.Errorf("hint cut: %q", stripANSI(last))
		}
	})
	t.Run("status keeps the key hints", func(t *testing.T) {
		m := wtNewAtHost(t, wtNewModel(t, wtNewFixture()), "feat/x")
		m.status, m.width = strings.Repeat("s", 120), 50
		if last := m.renderNewHints(); visibleWidth(last) != 50 || !strings.HasSuffix(stripANSI(last), "esc back") {
			t.Errorf("key hints pushed off: %q", stripANSI(last))
		}
	})
}

// --- end to end: the real New, PendingApprovals and ApproveHooks ---

// wtE2ERunner plays a local host whose checkout needs hook approval until an
// approve script arrives, then the local tmux of the open. Scripts are told
// apart by content; anything else fails the test.
type wtE2ERunner struct {
	t        *testing.T
	mu       sync.Mutex
	log      []string
	approved bool
}

func (f *wtE2ERunner) add(s string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.log = append(f.log, s)
}

func (f *wtE2ERunner) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.log)
}

func (f *wtE2ERunner) RunScript(_ context.Context, argv []string, script string) (string, string, error) {
	if !slices.Equal(argv, []string{"sh", "-s"}) {
		f.t.Errorf("script argv %q, want a local sh -s", argv)
	}
	switch {
	case strings.Contains(script, "config approvals add --yes"):
		f.add("approve")
		if !strings.Contains(script, "'"+wtDigest+"'") {
			f.t.Errorf("approve script does not check the reviewed digest: %q", script)
		}
		f.mu.Lock()
		f.approved = true
		f.mu.Unlock()
		return "ok|approved\n", "", nil
	case strings.Contains(script, "json|"):
		f.add("pending")
		return `json|{"state":"approval_required","commands":[{"phase":"post-create","name":"deps","template":"npm ci","approved":false}]}` +
			"\ndigest|" + wtDigest + "\n", "", nil
	case strings.Contains(script, "git worktree list --porcelain"):
		f.add("create")
		return "worktree /srv/r\nHEAD 0000\nbranch refs/heads/main\n\nworktree /srv/r/feat-x\nHEAD 0000\nbranch refs/heads/feat/x\n", "", nil
	case strings.Contains(script, "ok|fetched"):
		f.add("prep")
		f.mu.Lock()
		defer f.mu.Unlock()
		if !f.approved {
			return "err|approval-needed\n", "", nil
		}
		return "ok|fetched\n", "", nil
	}
	f.t.Errorf("unexpected script %q", script)
	return "", "", errors.New("unexpected script")
}

func (f *wtE2ERunner) Run(_ context.Context, argv []string) (string, string, error) {
	is := func(prefix ...string) bool {
		return len(argv) >= len(prefix) && slices.Equal(argv[:len(prefix)], prefix)
	}
	if len(argv) > 1 && argv[0] == "tmux" {
		f.add("tmux " + argv[1])
	}
	switch {
	case is("tmux", "list-sessions"):
		return wtHubID + "|tmux-og\n", "", nil
	case is("tmux", "show-options", "-qv", "-t", wtHubID, "@og_project"):
		return testProjectKey + "\n", "", nil
	case is("tmux", "list-windows", "-a"):
		return "", "", nil
	case is("tmux", "new-window", "-d", "-P", "-F", "#{window_id}", "-t", wtHubID+":", "-c", "/srv/r/feat-x"):
		return "@21\n", "", nil
	case is("tmux", "set-option", "-w", "-t", "@21", "@git_root", "/srv/r/feat-x"),
		is("tmux", "select-window", "-t", "@21"):
		return "", "", nil
	case is("tmux", "display-message", "-p", "-t", wtHubID):
		return "tmux-og\n", "", nil
	}
	f.t.Errorf("unexpected Run: %q", argv)
	return "", "", errors.New("unexpected call")
}

// wtE2EModel wires the real RunNew with a probe that answers a local checkout
// at /srv/r; PendingApprovals and ApproveHooks stay the real ones.
func wtE2EModel(t *testing.T, f *wtE2ERunner) wtModel {
	t.Helper()
	t.Setenv("TMUX_TMPDIR", t.TempDir()) // the project lock file
	t.Setenv("TMUX", "")
	t.Setenv("OG_REMOTE_TMPDIR", "")
	origRunner := wtRunner
	wtRunner = f
	t.Cleanup(func() { wtRunner = origRunner })
	stubNewFn(t, func(ctx context.Context, so, se io.Writer, cfg project.Config, r project.ScriptRunner, opt project.NewOptions) error {
		opt.Probe = func(_ context.Context, _ project.Config, _ project.Runner, hosts []string) ([]project.HostProbe, []string) {
			if !slices.Equal(hosts, []string{"local"}) {
				t.Errorf("probed hosts %q, want only local", hosts)
			}
			return []project.HostProbe{{Host: "local", Snapshots: []project.Snapshot{{
				Host: "local", Key: testProjectKey, RepoPath: "/srv/r", DefaultBranch: "main",
				Worktrees: []project.Worktree{{Path: "/srv/r", Branch: "main"}},
			}}}}, nil
		}
		return project.RunNew(ctx, so, se, cfg, r, opt)
	})
	m := wtNewModel(t, []project.HostCache{
		wmCache("local", project.CacheOK, wmSnap(testProjectKey, "main", project.Worktree{Path: "/srv/r", Branch: "main"})),
	})
	m, _ = wtPress(t, m, wtCtrlN)
	m = wtType(t, m, "feat/x")
	m, _ = wtPress(t, m, wtEnterKey)
	m, cmd := wtPress(t, m, wtEnterKey)
	m, cmd = driveRun(t, m, cmd)
	if m.run == nil {
		t.Fatalf("approval-needed did not read the hooks: status %q\n%s", m.status, wtFrame(m))
	}
	if m, _ = driveRun(t, m, cmd); m.nw == nil || m.nw.stage != nwApprove || !strings.Contains(wtFrame(m), "post-create deps: npm ci") {
		t.Fatalf("not at the approval list:\n%s", wtFrame(m))
	}
	return m
}

func TestWtNewApprovalEndToEndNeedsTheKeypress(t *testing.T) {
	f := &wtE2ERunner{t: t}
	m := wtE2EModel(t, f)
	m, _ = wtPress(t, m, wtEscKey)
	m, _ = wtPress(t, m, wtEscKey)
	if m.nw == nil || m.nw.stage != nwBranch {
		t.Fatalf("esc did not leave the approval list")
	}
	if got := f.calls(); !slices.Equal(got, []string{"prep", "pending"}) {
		t.Errorf("calls %q, want prep then pending and nothing approved", got)
	}
}

func TestWtNewApprovalEndToEnd(t *testing.T) {
	f := &wtE2ERunner{t: t}
	m := wtE2EModel(t, f)
	m, cmd := wtPress(t, m, wtAKey)
	m, cmd = driveRun(t, m, cmd)
	if m.run == nil {
		t.Fatalf("approval did not re-run the create: status %q\n%s", m.status, wtFrame(m))
	}
	if m, cmd = driveRun(t, m, cmd); !isQuit(cmd) {
		t.Fatalf("create did not succeed: status %q\n%s", m.status, wtFrame(m))
	}
	want := []string{
		"prep", "pending", "approve", "prep", "create",
		"tmux list-sessions", "tmux show-options", "tmux list-windows", "tmux new-window", "tmux set-option",
		"tmux display-message", "tmux select-window",
	}
	if got := f.calls(); !slices.Equal(got, want) {
		t.Errorf("calls\n %q\nwant\n %q", got, want)
	}
}
