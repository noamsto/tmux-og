package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/noamsto/tmux-og/picker/project"
)

var (
	wtEnterKey = tea.KeyPressMsg{Code: tea.KeyEnter}
	wtEscKey   = tea.KeyPressMsg{Code: tea.KeyEscape}
	wtCtrlC    = tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
)

type openFunc = func(ctx context.Context, so, se io.Writer, cfg project.Config, r project.ScriptRunner, opt project.OpenOptions) error

// wtRunModel is the fixture model with its cursor on (host, branch), a
// supervisor, and the launcher and client the open options should carry.
func wtRunModel(t *testing.T, caches []project.HostCache, host, branch string) wtModel {
	t.Helper()
	fixedWtCaches(t, caches)
	m := newWt(t, testProjectKey, 120, 20)
	m.sup = &wtSupervisor{}
	m.client, m.remoteOpen = "/dev/pts/9", "/fake/og-remote-open"
	m.cursor = wtFindRow(t, m, host, branch)
	return m
}

func wtFindRow(t *testing.T, m wtModel, host, branch string) int {
	t.Helper()
	for i, r := range m.refs() {
		row := m.sections[r.sec].rows[r.row]
		if row.rawHost == host && row.rawBranch == branch {
			return i
		}
	}
	t.Fatalf("no row %s/%s", host, branch)
	return 0
}

func stubOpenFn(t *testing.T, fn openFunc) {
	t.Helper()
	orig := openFn
	openFn = fn
	t.Cleanup(func() { openFn = orig })
}

func wtPress(t *testing.T, m wtModel, key tea.KeyPressMsg) (wtModel, tea.Cmd) {
	t.Helper()
	next, cmd := m.Update(key)
	return next.(wtModel), cmd
}

func wtUpdate(m wtModel, msg tea.Msg) (wtModel, tea.Cmd) {
	next, cmd := m.Update(msg)
	return next.(wtModel), cmd
}

func isQuit(cmd tea.Cmd) bool {
	if cmd == nil {
		return false
	}
	_, ok := cmd().(tea.QuitMsg)
	return ok
}

// errKilled is what a cancelled ExecRunner returns once it has group-killed
// the command: an exit error, not context.Canceled.
var errKilled = errors.New("lab: signal: killed: ")

func blockUntilCancelled(ctx context.Context, _, _ io.Writer, _ project.Config, _ project.ScriptRunner, _ project.OpenOptions) error {
	<-ctx.Done()
	return errKilled
}

// driveRun feeds the run's phase and done messages back into Update until the
// run ends, returning the model and the Cmd the done message produced.
func driveRun(t *testing.T, m wtModel, cmd tea.Cmd) (wtModel, tea.Cmd) {
	t.Helper()
	return driveRunFrom(t, m, runBatchAsync(cmd))
}

// driveRunFrom is driveRun on a Cmd already started with runBatchAsync, so a
// test can act between the job starting and the run being driven.
func driveRunFrom(t *testing.T, m wtModel, ch <-chan tea.Msg) (wtModel, tea.Cmd) {
	t.Helper()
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
			return m, next
		}
		ch = runBatchAsync(next)
	}
}

func TestWtEnterReturnsImmediatelyAndPassesOptions(t *testing.T) {
	type call struct {
		opt      project.OpenOptions
		so, se   io.Writer
		tmuxPane string
		home     string
		runner   project.ScriptRunner
	}
	called, release := make(chan call, 1), make(chan struct{})
	stubOpenFn(t, func(_ context.Context, so, se io.Writer, _ project.Config, r project.ScriptRunner, opt project.OpenOptions) error {
		called <- call{opt: opt, so: so, se: se, tmuxPane: opt.Getenv("TMUX_PANE"), home: opt.Getenv("HOME"), runner: r}
		<-release
		return nil
	})
	t.Setenv("TMUX_PANE", "%99")
	m := wtRunModel(t, wtFixture(), "lab", "feature-a")

	t0 := time.Now()
	m, cmd := wtPress(t, m, wtEnterKey)
	// Generous: the no-launch check below is the real guard; a synchronous launch blocks on release.
	if d := time.Since(t0); d >= 5*time.Second {
		t.Fatalf("Update took %v, want < 5s", d)
	}
	if m.run == nil || cmd == nil {
		t.Fatalf("run = %v, cmd nil = %v", m.run, cmd == nil)
	}
	if !strings.Contains(wtFrame(m), "opening feature-a on lab") {
		t.Errorf("frame lacks the run label:\n%s", wtFrame(m))
	}
	select {
	case <-called:
		t.Fatal("openFn ran before the Cmd did")
	case <-time.After(100 * time.Millisecond):
	}

	ch := runBatchAsync(cmd)
	c := <-called
	o := c.opt
	if o.Branch != "feature-a" || o.Project != testProjectKey || o.Host != "lab" ||
		o.Client != "/dev/pts/9" || o.RemoteOpen != "/fake/og-remote-open" {
		t.Errorf("opts = %+v", o)
	}
	if c.tmuxPane != "" || c.home != os.Getenv("HOME") {
		t.Errorf("Getenv: TMUX_PANE=%q HOME=%q", c.tmuxPane, c.home)
	}
	if c.so == nil || c.se == nil || c.so == io.Writer(os.Stdout) || c.se == io.Writer(os.Stderr) {
		t.Errorf("writers are the process's own: %v %v", c.so, c.se)
	}
	if c.runner != wtRunner {
		t.Error("runner is not wtRunner")
	}
	close(release)
	msg := awaitAttachMsg(t, ch, 5*time.Second, func(msg tea.Msg) bool { _, ok := msg.(wtDoneMsg); return ok })
	m, cmd = wtUpdate(m, msg)
	if m.run != nil || !isQuit(cmd) {
		t.Error("success did not clear the run and quit")
	}
}

func TestWtPhaseCancelAndStale(t *testing.T) {
	ctxCh := make(chan context.Context, 1)
	stubOpenFn(t, func(ctx context.Context, _, _ io.Writer, _ project.Config, _ project.ScriptRunner, opt project.OpenOptions) error {
		ctxCh <- ctx
		opt.Phase("probe")
		<-ctx.Done()
		return errKilled
	})
	m := wtRunModel(t, wtFixture(), "lab", "feature-a")
	m, cmd := wtPress(t, m, wtEnterKey)
	ch := runBatchAsync(cmd)
	ctx := <-ctxCh

	msg := awaitAttachMsg(t, ch, 5*time.Second, func(msg tea.Msg) bool { _, ok := msg.(wtPhaseMsg); return ok })
	m, cmd = wtUpdate(m, msg)
	if m.runPhase != "probe" || !strings.Contains(wtFrame(m), "· probe ·") {
		t.Errorf("phase %q not shown:\n%s", m.runPhase, wtFrame(m))
	}
	if stale, _ := wtUpdate(m, wtPhaseMsg{id: m.run.id + 1, phase: "stale"}); stale.runPhase != "probe" {
		t.Error("a stale phase message was applied")
	}
	if typed, c := wtPress(t, m, tea.KeyPressMsg{Code: 'x', Text: "x"}); typed.query != "" || c != nil {
		t.Error("a typed key reached the filter during a run")
	}

	m, c := wtPress(t, m, wtEscKey)
	if c != nil || !m.run.cancelling || !strings.Contains(wtFrame(m), "cancelling…") {
		t.Fatalf("esc: cmd=%v cancelling=%v\n%s", c != nil, m.run.cancelling, wtFrame(m))
	}
	select {
	case <-ctx.Done():
	case <-time.After(2 * time.Second):
		t.Fatal("esc did not cancel the job's context")
	}
	if _, c := wtPress(t, m, wtCtrlC); !isQuit(c) {
		t.Error("second ctrl+c did not quit")
	}
	m, _ = driveRun(t, m, cmd)
	if m.run != nil || m.status != "cancelled" {
		t.Errorf("run=%v status=%q, want cancelled", m.run, m.status)
	}
}

func TestWtFirstCtrlCCancels(t *testing.T) {
	stubOpenFn(t, blockUntilCancelled)
	m := wtRunModel(t, wtFixture(), "lab", "feature-a")
	m, _ = wtPress(t, m, wtEnterKey)
	defer m.run.cancel()
	m, c := wtPress(t, m, wtCtrlC)
	if isQuit(c) || !m.run.cancelling || m.run.ctx.Err() == nil {
		t.Fatalf("first ctrl+c: quit=%v cancelling=%v", isQuit(c), m.run.cancelling)
	}
}

func TestWtNoCancelPhaseVeto(t *testing.T) {
	stubOpenFn(t, blockUntilCancelled)
	m := wtRunModel(t, wtFixture(), "lab", "feature-a")
	m, _ = wtPress(t, m, wtEnterKey)
	defer m.run.cancel()
	m.run.noCancelPhase = "create"
	m, _ = wtUpdate(m, wtPhaseMsg{id: m.run.id, phase: "create"})

	m, c := wtPress(t, m, wtEscKey)
	if c != nil || m.run.cancelling || m.run.ctx.Err() != nil || !strings.Contains(wtFrame(m), "creating — can't cancel") {
		t.Fatalf("esc not vetoed: cancelling=%v\n%s", m.run.cancelling, wtFrame(m))
	}
	m, c = wtPress(t, m, wtCtrlC)
	if isQuit(c) || m.run.ctx.Err() != nil {
		t.Fatal("first ctrl+c must neither quit nor cancel during the veto")
	}
	if _, c = wtPress(t, m, wtCtrlC); !isQuit(c) {
		t.Error("second ctrl+c did not quit")
	}
}

func TestWtWarnPhaseSetsWarnNotPhase(t *testing.T) {
	stubOpenFn(t, blockUntilCancelled)
	m := wtRunModel(t, wtFixture(), "lab", "feature-a")
	m, _ = wtPress(t, m, wtEnterKey)
	defer m.run.cancel()
	m, _ = wtUpdate(m, wtPhaseMsg{id: m.run.id, phase: "warn|hook \x1b[31mfailed"})
	if m.runPhase != "starting" || m.runWarn != "hook failed" || !strings.Contains(wtFrame(m), "hook failed") {
		t.Errorf("phase=%q warn=%q\n%s", m.runPhase, m.runWarn, wtFrame(m))
	}
}

func TestWtOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name             string
		err              error
		wantStatus, hint string
	}{
		{"error", errors.New("boom \x1b[31mred\x1b[0m"), "boom red", "enter to retry"},
		// Only the run's own cancel classifies: an error wrapping Canceled is a failure.
		{"canceled error", fmt.Errorf("open: %w", context.Canceled), "open: context canceled", "enter to retry"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stubOpenFn(t, func(context.Context, io.Writer, io.Writer, project.Config, project.ScriptRunner, project.OpenOptions) error {
				return tc.err
			})
			m := wtRunModel(t, wtFixture(), "lab", "feature-a")
			m, cmd := wtPress(t, m, wtEnterKey)
			m, cmd = driveRun(t, m, cmd)
			if m.run != nil || m.status != tc.wantStatus || m.statusHint != tc.hint || isQuit(cmd) {
				t.Errorf("run=%v status=%q hint=%q quit=%v, want %q / %q", m.run, m.status, m.statusHint, isQuit(cmd), tc.wantStatus, tc.hint)
			}
			if got := wtFrame(m); !strings.Contains(got, tc.wantStatus+" — "+tc.hint) {
				t.Errorf("frame lacks status:\n%s", got)
			}
		})
	}
}

func TestWtRetryHintSurvivesALongError(t *testing.T) {
	long := "ssh: connect to host lab: " + strings.Repeat("x", 94)
	stubOpenFn(t, func(context.Context, io.Writer, io.Writer, project.Config, project.ScriptRunner, project.OpenOptions) error {
		return errors.New(long)
	})
	m := wtRunModel(t, wtFixture(), "lab", "feature-a")
	m, _ = wtUpdate(m, tea.WindowSizeMsg{Width: 50, Height: 20})
	m, cmd := wtPress(t, m, wtEnterKey)
	m, _ = driveRun(t, m, cmd)
	lines := strings.Split(m.View().Content, "\n")
	last := lines[len(lines)-1]
	if w := visibleWidth(last); w != 50 || !strings.HasSuffix(stripANSI(last), " — enter to retry") {
		t.Errorf("%d cells, hint cut off: %q", w, stripANSI(last))
	}
}

func TestWtExecCancelledFlag(t *testing.T) {
	for _, tc := range []struct {
		name         string
		cancelBefore bool
		cancelDuring bool
		err          error
		want         bool
	}{
		{"killed after cancel", false, true, errKilled, true},
		{"failure without cancel", false, false, errKilled, false},
		{"success after cancel", false, true, nil, false},
		{"cancel before start", true, false, nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newWtRun(1)
			if tc.cancelBefore {
				r.cancel()
			}
			r.exec(func(context.Context, func(string), io.Writer, io.Writer) error {
				if tc.cancelDuring {
					r.cancel()
				}
				return tc.err
			})
			if res := <-r.done; res.cancelled != tc.want {
				t.Errorf("cancelled = %v, want %v (err %v)", res.cancelled, tc.want, res.err)
			}
		})
	}
}

// A warning after the open phase means the window exists but a step around it
// failed: the popup stays open on it; enter re-runs the idempotent open, esc
// closes.
func TestWtOpenWarnStaysOpen(t *testing.T) {
	var calls int
	stubOpenFn(t, func(_ context.Context, _, _ io.Writer, _ project.Config, _ project.ScriptRunner, opt project.OpenOptions) error {
		calls++
		opt.Phase("open")
		opt.Phase("warn|could not switch to tmux-og: no current client")
		return nil
	})
	m := wtRunModel(t, wtFixture(), "lab", "feature-a")
	m, cmd := wtPress(t, m, wtEnterKey)
	m, cmd = driveRun(t, m, cmd)
	want := "could not switch to tmux-og: no current client — esc to close"
	if isQuit(cmd) || m.run != nil || !strings.Contains(wtFrame(m), want) {
		t.Fatalf("quit=%v status %q hint %q\n%s", isQuit(cmd), m.status, m.statusHint, wtFrame(m))
	}
	if again, cmd := wtPress(t, m, wtEnterKey); again.run == nil || cmd == nil {
		t.Error("enter did not re-run the open")
	} else if _, cmd = driveRun(t, again, cmd); isQuit(cmd) || calls != 2 {
		t.Errorf("re-run: quit=%v calls=%d", isQuit(cmd), calls)
	}
	if _, cmd = wtPress(t, m, wtEscKey); !isQuit(cmd) {
		t.Error("esc did not close")
	}
}

// Every open prints each probed host's declaration errors on stderr; a
// successful open still closes the popup.
func TestWtOpenDeclarationErrorQuits(t *testing.T) {
	stubOpenFn(t, func(_ context.Context, _, se io.Writer, _ project.Config, _ project.ScriptRunner, opt project.OpenOptions) error {
		opt.Phase("probe")
		_, _ = io.WriteString(se, "og project: lab: duplicate project key tmux-og\n")
		opt.Phase("open")
		return nil
	})
	m := wtRunModel(t, wtFixture(), "lab", "feature-a")
	m, cmd := wtPress(t, m, wtEnterKey)
	if m, cmd = driveRun(t, m, cmd); !isQuit(cmd) {
		t.Errorf("open with a declaration error did not quit: status %q", m.status)
	}
}

func TestWtExecOpenWarn(t *testing.T) {
	for _, tc := range []struct {
		name   string
		phases []string
		want   string
	}{
		{"none", []string{"probe", "open"}, ""},
		{"before open", []string{"fetch", "warn|could not check box", "create", "open"}, ""},
		{"after open", []string{"probe", "open", "warn|first", "warn|could not \x1b[31mswitch"}, "could not switch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newWtRun(1)
			r.exec(func(_ context.Context, phase func(string), _, se io.Writer) error {
				_, _ = io.WriteString(se, "og project: warning: from stderr\n")
				for _, p := range tc.phases {
					phase(p)
				}
				return nil
			})
			if res := <-r.done; res.err != nil || res.openWarn != tc.want {
				t.Errorf("res = %+v, want openWarn %q", res, tc.want)
			}
		})
	}
}

func TestWtActivateRefusalsAndStale(t *testing.T) {
	old := wmNow.Add(-30 * 24 * time.Hour).UnixMilli()
	caches := append(wtFixture(),
		project.HostCache{Host: "far", SavedAt: wmNow.UnixMilli(), State: project.CacheOK, Offline: true,
			Snapshots: []project.Snapshot{wmSnap(testProjectKey, "main", project.Worktree{Path: "/f", Branch: "main"})}},
		project.HostCache{Host: "stale", SavedAt: old, State: project.CacheOK,
			Snapshots: []project.Snapshot{wmSnap(testProjectKey, "main", project.Worktree{Path: "/s", Branch: "main"})}})
	var calls int
	stubOpenFn(t, func(context.Context, io.Writer, io.Writer, project.Config, project.ScriptRunner, project.OpenOptions) error {
		calls++
		return nil
	})
	model := func(t *testing.T, host, branch string) wtModel {
		t.Helper()
		fixedWtCaches(t, caches)
		m := newWtModel(map[string]string{"@remote_bridge_hosts": "lab box far stale"}, "dark", testProjectKey, project.Config{}, wmNow)
		m, _ = wtUpdate(m, tea.WindowSizeMsg{Width: 120, Height: 20})
		m.sup = &wtSupervisor{}
		m.cursor = wtFindRow(t, m, host, branch)
		return m
	}
	for _, tc := range []struct{ host, branch, want string }{
		{"local", "", "no branch to open"},
		{"box", "main", "box is unreachable — cached just now"},
		{"far", "main", "far is offline"},
	} {
		t.Run(tc.host, func(t *testing.T) {
			m, cmd := wtPress(t, model(t, tc.host, tc.branch), wtEnterKey)
			if m.run != nil || cmd != nil || m.status != tc.want {
				t.Errorf("run=%v cmd=%v status=%q, want %q", m.run, cmd != nil, m.status, tc.want)
			}
		})
	}
	if calls != 0 {
		t.Fatalf("openFn ran %d times for a refused row", calls)
	}

	m, cmd := wtPress(t, model(t, "stale", "main"), wtEnterKey)
	if m.run == nil || cmd == nil {
		t.Fatalf("a stale but reachable row was refused: status %q", m.status)
	}
	if _, cmd = driveRun(t, m, cmd); !isQuit(cmd) || calls != 1 {
		t.Errorf("openFn ran %d times, want 1", calls)
	}
}

func TestWtSupervisorStopCancelsAndIsBounded(t *testing.T) {
	sup := &wtSupervisor{}
	sup.stop(time.Second) // nothing tracked
	r := newWtRun(1)
	sup.track(r)
	started := make(chan struct{})
	go r.exec(func(ctx context.Context, _ func(string), _, _ io.Writer) error {
		close(started)
		<-ctx.Done()
		return errKilled
	})
	<-started
	t0 := time.Now()
	sup.stop(5 * time.Second)
	if d := time.Since(t0); d > 2*time.Second || r.ctx.Err() == nil {
		t.Errorf("stop took %v, ctx err %v", d, r.ctx.Err())
	}

	// A job that ignores its context cannot hold stop past the bound.
	stuck := newWtRun(2)
	sup.track(stuck)
	block, running := make(chan struct{}), make(chan struct{})
	t.Cleanup(func() { close(block) })
	go stuck.exec(func(context.Context, func(string), io.Writer, io.Writer) error {
		close(running)
		<-block
		return nil
	})
	<-running
	t0 = time.Now()
	sup.stop(150 * time.Millisecond)
	if d := time.Since(t0); d < 100*time.Millisecond || d > 2*time.Second {
		t.Errorf("bounded stop took %v", d)
	}
}

// --- the default openFn against a fake runner ---

type wtFakeCall struct {
	argv   []string
	script string
}

// wtFakeRunner answers the argv the opener issues and fails the test on any
// other, so nothing can reach a real tmux or ssh.
type wtFakeRunner struct {
	t         *testing.T
	panes     string // reply to the remote pane-list script
	openErr   error  // og-remote-open failure
	openStder string // its stderr

	mu    sync.Mutex
	calls []wtFakeCall
}

const wtHubID = "$7"

func (f *wtFakeRunner) record(argv []string, script string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, wtFakeCall{slices.Clone(argv), script})
}

func (f *wtFakeRunner) has(prefix ...string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.ContainsFunc(f.calls, func(c wtFakeCall) bool { return slices.Equal(c.argv[:min(len(prefix), len(c.argv))], prefix) })
}

func (f *wtFakeRunner) scriptRan(sub string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.ContainsFunc(f.calls, func(c wtFakeCall) bool { return c.script != "" && strings.Contains(c.script, sub) })
}

func (f *wtFakeRunner) find(first string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.calls {
		if c.argv[0] == first {
			return c.argv
		}
	}
	return nil
}

func (f *wtFakeRunner) Run(_ context.Context, argv []string) (string, string, error) {
	f.record(argv, "")
	is := func(prefix ...string) bool {
		return len(argv) >= len(prefix) && slices.Equal(argv[:len(prefix)], prefix)
	}
	switch {
	case is("tmux", "list-sessions"):
		return wtHubID + "|tmux-og\n", "", nil
	case is("tmux", "show-options", "-qv", "-t", wtHubID):
		return testProjectKey + "\n", "", nil
	case is("tmux", "display-message", "-p", "-t", wtHubID):
		return "tmux-og\n", "", nil
	case is("tmux", "list-panes", "-a"):
		// The mirror of remote pane %3 of lab/dev, placed in the hub.
		return wtHubID + "|@17|%18|1|%3|/tmp/og-into-1.sock|lab|dev\n%18|/w/feature-a\n", "", nil
	case is("tmux", "select-window"), is("tmux", "switch-client"):
		return "", "", nil
	case is("/fake/og-remote-open"):
		return "", f.openStder, f.openErr
	}
	f.t.Errorf("unexpected Run: %q", argv)
	return "", "", errors.New("unexpected call")
}

func (f *wtFakeRunner) RunScript(_ context.Context, argv []string, script string) (string, string, error) {
	f.record(argv, script)
	if len(argv) > 0 && argv[0] == "ssh" && strings.Contains(script, "P|#{pane_id}") {
		return f.panes, "", nil
	}
	f.t.Errorf("unexpected RunScript: %q script=%q", argv, script)
	return "", "", errors.New("unexpected call")
}

// wtOpenRealModel wires the default RunOpen with a probe that returns lab's
// feature-a worktree as a native window @7 in session dev.
func wtOpenRealModel(t *testing.T, f *wtFakeRunner) wtModel {
	t.Helper()
	t.Setenv("TMUX_TMPDIR", t.TempDir()) // the project lock file
	t.Setenv("TMUX", "")
	origRunner, origOpen := wtRunner, openFn
	wtRunner = f
	openFn = func(ctx context.Context, so, se io.Writer, cfg project.Config, r project.ScriptRunner, opt project.OpenOptions) error {
		opt.Wait, opt.Poll = 200*time.Millisecond, time.Millisecond
		opt.Probe = func(_ context.Context, _ project.Config, _ project.Runner, hosts []string) ([]project.HostProbe, []string) {
			if !slices.Equal(hosts, []string{"lab"}) {
				t.Errorf("probed hosts %q, want only lab", hosts)
			}
			return []project.HostProbe{{Host: "lab", Snapshots: []project.Snapshot{{
				Host: "lab", Key: testProjectKey, RepoPath: "/w",
				Worktrees: []project.Worktree{{
					Path: "/w/feature-a", Branch: "feature-a",
					Windows: []project.Window{{Session: "dev", WindowID: "@7"}},
				}},
			}}}}, nil
		}
		return project.RunOpen(ctx, so, se, cfg, r, opt)
	}
	t.Cleanup(func() { wtRunner, openFn = origRunner, origOpen })
	m := wtRunModel(t, wtFixture(), "lab", "feature-a")
	m.cfg = project.Config{BridgeHosts: []string{"lab"}}
	return m
}

func TestWtOpenNativeWindowPlaced(t *testing.T) {
	f := &wtFakeRunner{t: t, panes: "P|%3\n"}
	m := wtOpenRealModel(t, f)
	m, cmd := wtPress(t, m, wtEnterKey)
	m, cmd = driveRun(t, m, cmd)
	if !isQuit(cmd) {
		t.Fatalf("open did not succeed: status %q", m.status)
	}
	want := []string{"/fake/og-remote-open", "lab", "dev", "--into", "tmux-og", "--window", "@7", "--expect-root", "/w/feature-a"}
	if got := f.find("/fake/og-remote-open"); !slices.Equal(got, want) {
		t.Errorf("og-remote-open argv = %q, want %q", got, want)
	}
	if f.scriptRan("new-window") || f.has("tmux", "new-window") {
		t.Error("a window was created for a native window")
	}
	if !f.has("tmux", "select-window", "-t", "@17") {
		t.Error("the mirror of @7's pane was not focused")
	}
}

func TestWtOpenNativeWindowGone(t *testing.T) {
	f := &wtFakeRunner{t: t}
	m := wtOpenRealModel(t, f)
	m, cmd := wtPress(t, m, wtEnterKey)
	m, cmd = driveRun(t, m, cmd)
	if isQuit(cmd) || !strings.Contains(m.status, "window @7 is gone on lab") || m.statusHint != "enter to retry" {
		t.Errorf("status %q hint %q", m.status, m.statusHint)
	}
	if f.has("/fake/og-remote-open") {
		t.Error("pickup ran for a gone window")
	}
}

func TestWtOpenNativeMirrorRefused(t *testing.T) {
	const msg = "window @7 of lab/dev is a bridge mirror — refusing to mirror a mirror"
	f := &wtFakeRunner{t: t, panes: "P|%3\n", openErr: errors.New("exit status 1"), openStder: msg + "\n"}
	m := wtOpenRealModel(t, f)
	m, cmd := wtPress(t, m, wtEnterKey)
	m, cmd = driveRun(t, m, cmd)
	if isQuit(cmd) || !strings.Contains(m.status, msg) {
		t.Errorf("status %q lacks %q", m.status, msg)
	}
	if f.scriptRan("new-window") || f.has("tmux", "new-window") {
		t.Error("a window was created after the refusal")
	}
}
