package daemon

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// privateDir returns a fresh 0700 temp dir. t.TempDir() itself is created
// 0777&^umask (0755 in the common case), which claudestatus.Ensure now
// refuses to write into — every shipper fixture in this file needs an
// owner-only root to exercise the trusted write path.
func privateDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestParseAgentStatus(t *testing.T) {
	// row builds a 13-field agentStatusFormat line. The free-form task is last,
	// so a '|' inside it is absorbed by the final field instead of shifting.
	row := func(pane, proc, status, screen, issues, role, state, color, img, tree, task string) string {
		return strings.Join([]string{pane, proc, status, screen, issues, role, state, color, img, tree, "", "", task}, "|")
	}
	body := strings.Join([]string{
		row("%1", "claude", "processing 1700000000 ", "", "", "", "", "", "", "", ""),
		row("%2", "nvim", "", "", "", "", "", "", "", "", ""),
		row("%3", "claude", "waiting 1700000042 1", "", "ENG-7", "", "", "", "", "", "fix | y"),
		row("%4", "fish", "garbage", "", "", "", "", "", "", "", ""),
		row("%5", "claude", "", "", "", "plan-critic", "working", "colour111", "", "", "grill it"),
		row("%6", "claude", "", "", "", "#(id)", "WORKING", "#[fg=red]", "", "", ""),
		row("%7", "claude", "", "", "", "plan-critic-with-a-very-long-name", "", "red", "", "", ""),
		row("%8", "pi", "processing 1700000200 ", "idle 1700000050 bg=2", "ENG-7", "", "", "", "", "", ""),
		row("%9", "fish", "", "", "", "", "", "", "1", "", ""),
		row("%10", "fish", "", "", "", "", "", "", "yes", "", ""),
		row("%11", "bash", "", "", "", "", "", "", "", "claude", ""),
		row("%12", "bash", "", "", "", "", "", "", "", "bad name", ""),
		row("%13", "bash", "", "", "", "", "", "", "", "", ""),
	}, "\n")

	got := parseAgentStatus(body)
	if len(got) != 13 {
		t.Fatalf("got %d rows, want 13 (every mirrored pane): %+v", len(got), got)
	}
	if got[0].pane != "%1" || got[0].proc != "claude" || got[0].state != "processing" || got[0].ts != 1700000000 || got[0].unseen {
		t.Errorf("row 0 = %+v", got[0])
	}
	if got[1].proc != "nvim" || got[1].state != "" {
		t.Errorf("agent-free pane must survive with its command: %+v", got[1])
	}
	w := got[2]
	if w.pane != "%3" || w.state != "waiting" || !w.unseen || w.issues != "ENG-7" || w.task != "fix | y" {
		t.Errorf("row 2 = %+v", w)
	}
	if got[3].proc != "fish" || got[3].state != "" {
		t.Errorf("unparsable stamp = %+v, want no state", got[3])
	}
	if r := got[4]; r.crewRole != "plan-critic" || r.crewState != "working" || r.crewColor != "colour111" || r.task != "grill it" {
		t.Errorf("decorated role pane = %+v", r)
	}
	// The border format these three reach is RENDERED by the local tmux, so a
	// value carrying '#(...)' would run that command on this host.
	if r := got[5]; r.crewRole != "" || r.crewState != "" || r.crewColor != "" {
		t.Errorf("unshaped crew values must drop, got %+v", r)
	}
	if r := got[6]; r.crewRole != "" || r.crewColor != "red" {
		t.Errorf("an over-cap role drops whole and takes nothing else with it: %+v", r)
	}
	s := got[7]
	if s.pane != "%8" || s.state != "processing" || s.screenState != "idle" || s.screenTS != 1700000050 || s.screenFlags != "bg=2" || s.issues != "ENG-7" {
		t.Errorf("row 7 (screen-scraped) = %+v", s)
	}
	if !got[8].imgSrc || got[9].imgSrc || got[7].imgSrc {
		t.Errorf("imgSrc = %v/%v/%v on rows 8/9/7, want true/false/false", got[8].imgSrc, got[9].imgSrc, got[7].imgSrc)
	}
	// The wrapper case: a bash foreground pane whose process tree carries
	// claude parses the tree agent; a name outside the allowed alphabet drops.
	if got[10].proc != "bash" || got[10].treeAgent != "claude" {
		t.Errorf("row 10 (wrapper) = %+v, want bash + treeAgent claude", got[10])
	}
	if got[11].treeAgent != "" {
		t.Errorf("a malformed tree agent must drop whole, got %q", got[11].treeAgent)
	}
	if got[12].treeAgent != "" {
		t.Errorf("an agent-free pane must carry no tree agent, got %q", got[12].treeAgent)
	}
}

// A mirrored aeye carousel carries only a presence bit across, stamped as
// @bridge_img_src: the local pane runs a renderer, so its border cannot see the
// remote's @claude_img_src.
func TestAgentShipperStampsCarouselMarker(t *testing.T) {
	a := &agentShipper{dir: privateDir(t), sess: "lab-mono", written: map[string]paneStatus{}}
	var calls [][]string
	cfg := mirrorCfg(&calls)

	a.apply(cfg, []paneStatus{{pane: "%2", proc: "fish"}})
	for _, c := range calls {
		if slices.Contains(c, "@bridge_img_src") {
			t.Fatalf("a pane first seen without the marker has nothing to clear: %v", calls)
		}
	}

	calls = nil
	rows := []paneStatus{{pane: "%1", proc: "fish", imgSrc: true}}
	a.apply(cfg, rows)
	want := []string{"set-option", "-p", "-t", "%7", "@bridge_img_src", "1"}
	if len(calls) != 2 || !reflect.DeepEqual(calls[1], want) {
		t.Fatalf("marker stamp = %v, want %v after the @bridge_proc call", calls, want)
	}

	a.apply(cfg, rows)
	if len(calls) != 2 {
		t.Errorf("unchanged marker re-stamped: %v", calls)
	}

	rows[0].imgSrc = false
	a.apply(cfg, rows)
	want = []string{"set-option", "-p", "-t", "%7", "-u", "@bridge_img_src"}
	if len(calls) != 3 || !reflect.DeepEqual(calls[2], want) {
		t.Errorf("marker clear = %v, want %v", calls[2:], want)
	}
}

// A wrapper script keeps bash as the pane's foreground command and runs the
// agent as its child, so @bridge_proc (from pane_current_command) reads the
// shell while the agent is a child. The remote resource poller ships the tree
// agent in @og_pane_agent; the shipper resolves @bridge_proc to it, and a real
// foreground agent still wins over a tree one.
func TestAgentShipperResolvesWrapperAgent(t *testing.T) {
	cases := []struct {
		name      string
		proc      string
		treeAgent string
		want      string
	}{
		{"wrapper bash + tree claude", "bash", "claude", "claude"},
		{"foreground agent wins over tree", "claude", "codex", "claude"},
		{"tree agent with no foreground agent", "fish", "codex", "codex"},
		{"no agent anywhere", "fish", "", "fish"},
		{"tree value outside the manifest is ignored", "fish", "notanagent", "fish"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			a := &agentShipper{dir: privateDir(t), sess: "lab-mono", written: map[string]paneStatus{}}
			var calls [][]string
			cfg := mirrorCfg(&calls)
			a.apply(cfg, []paneStatus{{pane: "%1", proc: c.proc, treeAgent: c.treeAgent}})
			if len(calls) != 1 {
				t.Fatalf("stamps = %v, want one @bridge_proc call", calls)
			}
			want := []string{"set-option", "-p", "-t", "%7", "@bridge_proc", c.want}
			if !reflect.DeepEqual(calls[0], want) {
				t.Errorf("@bridge_proc stamp = %v, want %v", calls[0], want)
			}
		})
	}
}

// A role pane the dispatcher decorated carries its badge across as @bridge_*,
// which is what the local pane-border-format draws from — the local pane runs a
// renderer and knows neither its role nor its state.
func TestAgentShipperStampsCrewDecorations(t *testing.T) {
	a := &agentShipper{dir: privateDir(t), sess: "lab-mono", written: map[string]paneStatus{}}
	var calls [][]string
	cfg := mirrorCfg(&calls)

	// No agent state: a parked role pane still has to draw its border.
	rows := []paneStatus{{pane: "%1", proc: "claude", crewRole: "reviewer", crewState: "idle", crewColor: "colour114"}}
	a.apply(cfg, rows)
	want := []string{
		"set-option", "-p", "-t", "%7", "@bridge_crew_role", "reviewer", ";",
		"set-option", "-p", "-t", "%7", "@bridge_crew_state", "idle", ";",
		"set-option", "-p", "-t", "%7", "@bridge_crew_role_color", "colour114",
	}
	if len(calls) != 2 || !reflect.DeepEqual(calls[1], want) {
		t.Fatalf("crew stamp = %v, want one sequence %v", calls, want)
	}

	a.apply(cfg, rows)
	if len(calls) != 2 {
		t.Errorf("unchanged decorations re-stamped: %v", calls)
	}

	// Only the field that moved is re-sent.
	rows[0].crewState = "working"
	a.apply(cfg, rows)
	want = []string{"set-option", "-p", "-t", "%7", "@bridge_crew_state", "working"}
	if len(calls) != 3 || !reflect.DeepEqual(calls[2], want) {
		t.Errorf("state change = %v, want %v", calls[2:], want)
	}

	// The remote drops the decoration: the option is unset, not left stale.
	rows[0].crewRole, rows[0].crewState, rows[0].crewColor = "", "", ""
	a.apply(cfg, rows)
	want = []string{
		"set-option", "-p", "-t", "%7", "-u", "@bridge_crew_role", ";",
		"set-option", "-p", "-t", "%7", "-u", "@bridge_crew_state", ";",
		"set-option", "-p", "-t", "%7", "-u", "@bridge_crew_role_color",
	}
	if len(calls) != 4 || !reflect.DeepEqual(calls[3], want) {
		t.Errorf("undecorate = %v, want %v", calls[3:], want)
	}
}

// A forget() while the local mirror pane survives — park's clear() drops every
// row without killing the mirror — must not make the pane read as never seen:
// the remote may have cleared a crew role or the carousel marker meanwhile, and
// the skip for a first-seen-empty pane would leave the stale @bridge_* option
// on the local border indefinitely (#895).
func TestAgentShipperClearsAfterForgetWhilePaneSurvives(t *testing.T) {
	a := &agentShipper{dir: privateDir(t), sess: "lab-mono", written: map[string]paneStatus{}}
	var calls [][]string
	cfg := mirrorCfg(&calls)

	// The remote decorates the pane and marks it a carousel viewer.
	a.apply(cfg, []paneStatus{{pane: "%1", proc: "fish", crewRole: "reviewer", imgSrc: true}})
	if len(calls) != 2 {
		t.Fatalf("decorate stamps = %v, want a @bridge_proc call then the crew/marker sequence", calls)
	}

	// Park: clear() drops the row while the mirror pane survives.
	a.clear(cfg)
	calls = nil

	// The remote cleared both values during the outage; the pane re-reports
	// carrying nothing.
	a.apply(cfg, []paneStatus{{pane: "%1", proc: "fish"}})

	want := []string{
		"set-option", "-p", "-t", "%7", "-u", "@bridge_crew_role", ";",
		"set-option", "-p", "-t", "%7", "-u", "@bridge_crew_state", ";",
		"set-option", "-p", "-t", "%7", "-u", "@bridge_crew_role_color", ";",
		"set-option", "-p", "-t", "%7", "-u", "@bridge_img_src", ";",
		"set-option", "-p", "-t", "%7", "-u", "@bridge_sidebar_view", ";",
		"set-option", "-p", "-t", "%7", "-u", "@bridge_tool_float",
	}
	if len(calls) != 2 || !reflect.DeepEqual(calls[1], want) {
		t.Fatalf("re-seen pane stamps = %v, want one clear sequence %v", calls, want)
	}

	// A never-decorated pane still costs nothing: no tombstone, so the
	// first-seen-empty skip holds and only @bridge_proc is stamped.
	b := &agentShipper{dir: privateDir(t), sess: "lab-mono", written: map[string]paneStatus{}}
	calls = nil
	b.apply(cfg, []paneStatus{{pane: "%2", proc: "fish"}})
	if wantProc := []string{"set-option", "-p", "-t", "%8", "@bridge_proc", "fish"}; len(calls) != 1 || !reflect.DeepEqual(calls[0], wantProc) {
		t.Errorf("undecorated first-seen pane stamps = %v, want only %v", calls, wantProc)
	}
}

// The tombstone is pruned against the LOCAL pane set, not against the rows a
// pass carried: flush feeds subscription notifications to stamp as a one-pane
// subset, so a rows-keyed prune would drop every other pane's tombstone on each
// notification, and a later empty re-report would leave a stale option (#895).
// A tombstone likewise must not outlive its local pane.
func TestAgentShipperPrunesTombstones(t *testing.T) {
	a := &agentShipper{dir: privateDir(t), sess: "lab-mono", written: map[string]paneStatus{}}
	var calls [][]string
	cfg := mirrorCfg(&calls)
	a.apply(cfg, []paneStatus{{pane: "%1", proc: "fish", crewRole: "reviewer"}})
	if !a.wasWritten["7"] {
		t.Fatal("a written crew value should leave a tombstone")
	}

	// A one-pane pass omits %1 from its rows while LocalPanes still maps it. A
	// rows-keyed prune would drop the tombstone here; the local-set prune keeps
	// it, so %1 can still be cleared when it next reports empty.
	a.stamp(cfg, []paneStatus{{pane: "%2", proc: "fish"}})
	if !a.wasWritten["7"] {
		t.Fatal("a pass that omits a still-mapped pane's row pruned its tombstone")
	}

	// Now %1's local pane is gone: LocalPanes no longer maps it, so the
	// tombstone must not survive the pass.
	gone := mirrorCfg(&calls)
	gone.LocalPanes = func() map[string]string { return map[string]string{"%2": "%8"} }
	a.apply(gone, []paneStatus{{pane: "%1", proc: "fish", crewRole: "reviewer"}, {pane: "%2", proc: "fish"}})
	if a.wasWritten["7"] {
		t.Errorf("tombstone outlived its local pane: %v", a.wasWritten)
	}
}

// mirrorCfg is a Config wired to two mirror panes, capturing the local tmux
// commands the shipper issues.
func mirrorCfg(calls *[][]string) Config {
	return Config{
		LocalPanes: func() map[string]string { return map[string]string{"%1": "%7", "%2": "%8"} },
		LocalTmux: func(args ...string) error {
			*calls = append(*calls, args)
			return nil
		},
	}
}

func TestAgentShipperApply(t *testing.T) {
	dir := privateDir(t)
	a := &agentShipper{dir: dir, sess: "lab-mono", skew: 10, written: map[string]paneStatus{}}
	var calls [][]string
	cfg := mirrorCfg(&calls)

	a.apply(cfg, []paneStatus{
		{pane: "%1", proc: "claude", state: "waiting", ts: 1700000000, unseen: true, task: "ship it", issues: "ENG-7"},
		{pane: "%9", state: "done", ts: 1700000000}, // no local mirror — skipped
	})

	body, err := os.ReadFile(filepath.Join(dir, "panes", "7"))
	if err != nil {
		t.Fatalf("pane file: %v", err)
	}
	want := "state=waiting\ntimestamp=1700000010\nsession=lab-mono\nunseen=1\n"
	if string(body) != want {
		t.Errorf("pane file =\n%q\nwant\n%q", body, want)
	}
	if strings.Contains(string(body), "transcript=") {
		t.Error("transcript path names a file on the remote's disk; it must not be written")
	}
	for sub, want := range map[string]string{"tasks": "ship it\n", "issues": "ENG-7\n"} {
		got, err := os.ReadFile(filepath.Join(dir, sub, "7"))
		if err != nil || string(got) != want {
			t.Errorf("%s/7 = %q (%v), want %q", sub, got, err, want)
		}
	}

	// The agent exits: its pane stops reporting, so the files go with it.
	a.apply(cfg, nil)
	for _, sub := range []string{"panes", "tasks", "issues"} {
		if _, err := os.Stat(filepath.Join(dir, sub, "7")); !os.IsNotExist(err) {
			t.Errorf("%s/7 outlived the agent", sub)
		}
	}
}

// A panes/ file this shipper writes must carry the LOCAL tmux server's own
// PID as server=, so a second server's boot-time prune can tell it belongs to
// a still-live server rather than deleting it (#676).
func TestAgentShipperStampsServerPID(t *testing.T) {
	dir := privateDir(t)
	a := &agentShipper{dir: dir, sess: "lab-mono", written: map[string]paneStatus{}}
	var calls [][]string
	cfg := mirrorCfg(&calls)
	cfg.LocalTmuxOut = func(args ...string) (string, error) {
		return "4242", nil
	}

	a.apply(cfg, []paneStatus{
		{pane: "%1", proc: "claude", state: "waiting", ts: 1700000000, unseen: true},
	})

	want := "state=waiting\ntimestamp=1700000000\nsession=lab-mono\nserver=4242\nunseen=1\n"
	if got := readPaneFile(t, dir, "7"); got != want {
		t.Errorf("pane file =\n%q\nwant\n%q", got, want)
	}
}

func readPaneFile(t *testing.T, dir, id string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(dir, "panes", id))
	if err != nil {
		t.Fatalf("pane file: %v", err)
	}
	return string(body)
}

// A server PID that cannot be resolved to a plain integer must leave server=
// off the file rather than write it: the shell reader requires ^[0-9]+$, and a
// value with an embedded newline would inject a key=val line of its own.
func TestAgentShipperOmitsUnusableServerPID(t *testing.T) {
	const noServer = "state=waiting\ntimestamp=1700000000\nsession=lab-mono\n"
	cases := map[string]func(args ...string) (string, error){
		"error":     func(...string) (string, error) { return "", errors.New("no server") },
		"empty":     func(...string) (string, error) { return "\n", nil },
		"malformed": func(...string) (string, error) { return "12\nstate=done", nil },
	}
	run := func(t *testing.T, out func(args ...string) (string, error)) string {
		dir := privateDir(t)
		a := &agentShipper{dir: dir, sess: "lab-mono", written: map[string]paneStatus{}}
		var calls [][]string
		cfg := mirrorCfg(&calls)
		cfg.LocalTmuxOut = out
		a.apply(cfg, []paneStatus{{pane: "%1", proc: "claude", state: "waiting", ts: 1700000000}})
		return readPaneFile(t, dir, "7")
	}
	for name, out := range cases {
		t.Run(name, func(t *testing.T) {
			if got := run(t, out); got != noServer {
				t.Errorf("pane file =\n%q\nwant\n%q", got, noServer)
			}
		})
	}
	t.Run("nil", func(t *testing.T) {
		if got := run(t, nil); got != noServer {
			t.Errorf("pane file =\n%q\nwant\n%q", got, noServer)
		}
	})
}

// A failed resolution is retried on the next stamp pass rather than latched off
// for the daemon's life, and a successful one is never asked for again.
func TestAgentShipperRetriesServerPID(t *testing.T) {
	dir := privateDir(t)
	a := &agentShipper{dir: dir, sess: "lab-mono", written: map[string]paneStatus{}}
	var calls [][]string
	cfg := mirrorCfg(&calls)
	asked := 0
	cfg.LocalTmuxOut = func(args ...string) (string, error) {
		asked++
		if asked == 1 {
			return "", errors.New("transient")
		}
		return "4242\n", nil
	}
	row := func(ts int64) []paneStatus {
		return []paneStatus{{pane: "%1", proc: "claude", state: "waiting", ts: ts}}
	}

	a.apply(cfg, row(1700000000))
	if got, want := readPaneFile(t, dir, "7"), "state=waiting\ntimestamp=1700000000\nsession=lab-mono\n"; got != want {
		t.Errorf("after failed resolve, pane file =\n%q\nwant\n%q", got, want)
	}

	a.apply(cfg, row(1700000001))
	if got, want := readPaneFile(t, dir, "7"), "state=waiting\ntimestamp=1700000001\nsession=lab-mono\nserver=4242\n"; got != want {
		t.Errorf("after retry, pane file =\n%q\nwant\n%q", got, want)
	}

	a.apply(cfg, row(1700000002))
	if got, want := readPaneFile(t, dir, "7"), "state=waiting\ntimestamp=1700000002\nsession=lab-mono\nserver=4242\n"; got != want {
		t.Errorf("pane file =\n%q\nwant\n%q", got, want)
	}
	if asked != 2 {
		t.Errorf("LocalTmuxOut called %d times, want 2 (one failure, one success, then cached)", asked)
	}
}

// The local server PID lookup sits OUTSIDE the per-row loop: while it cannot be
// resolved it forks tmux display-message, so hoisting bounds that to once per
// stamp pass rather than once per changed row (#712).
func TestAgentShipperResolvesServerPIDOncePerPass(t *testing.T) {
	dir := privateDir(t)
	a := &agentShipper{dir: dir, sess: "lab-mono", written: map[string]paneStatus{}}
	var calls [][]string
	cfg := mirrorCfg(&calls)
	asked := 0
	cfg.LocalTmuxOut = func(args ...string) (string, error) {
		asked++
		return "", errors.New("unresolvable in this pass")
	}

	// Two mirrored, changed rows — one hook-driven panes/ write, one
	// screen-scraped screen/ write: the two sites that used to call per row.
	a.apply(cfg, []paneStatus{
		{pane: "%1", proc: "claude", state: "waiting", ts: 1700000000},
		{pane: "%2", proc: "pi", screenState: "processing", screenTS: 1700000000},
	})
	if asked != 1 {
		t.Errorf("LocalTmuxOut called %d times in one pass, want 1 (hoisted)", asked)
	}
}

// The local pane runs a renderer, so its own command tells the icons nothing.
// @bridge_proc carries the remote's — stamped for every mirrored pane, agent or
// not, and only when it changes (else it is a fork per pane per second).
func TestAgentShipperStampsRemoteCommand(t *testing.T) {
	a := &agentShipper{dir: privateDir(t), sess: "lab-mono", written: map[string]paneStatus{}}
	var calls [][]string
	cfg := mirrorCfg(&calls)

	rows := []paneStatus{{pane: "%1", proc: "nvim"}, {pane: "%2", proc: "claude", state: "processing", ts: 1700000000}}
	a.apply(cfg, rows)
	want := [][]string{
		{"set-option", "-p", "-t", "%7", "@bridge_proc", "nvim"},
		{"set-option", "-p", "-t", "%8", "@bridge_claude_status", "processing 1700000000 0"},
		{"set-option", "-p", "-t", "%8", "@bridge_proc", "claude"},
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("stamps = %v, want %v", calls, want)
	}

	a.apply(cfg, rows)
	if len(calls) != 3 {
		t.Errorf("unchanged commands re-stamped: %v", calls)
	}

	rows[0].proc = "fish"
	a.apply(cfg, rows)
	if len(calls) != 4 || calls[3][5] != "fish" {
		t.Errorf("a changed command should re-stamp: %v", calls)
	}
}

// An agent-free pane is still mirrored — it gets the icon stamp, but no state
// file, and a file left from a previous agent goes away.
func TestAgentShipperDropsFilesWhenAgentLeavesPane(t *testing.T) {
	dir := privateDir(t)
	a := &agentShipper{dir: dir, sess: "lab-mono", written: map[string]paneStatus{}}
	var calls [][]string
	cfg := mirrorCfg(&calls)

	a.apply(cfg, []paneStatus{{pane: "%1", proc: "claude", state: "done", ts: 1700000000}})
	if _, err := os.Stat(filepath.Join(dir, "panes", "7")); err != nil {
		t.Fatalf("state file not written before the pane changed: %v", err)
	}
	a.apply(cfg, []paneStatus{{pane: "%1", proc: "fish"}})

	if _, err := os.Stat(filepath.Join(dir, "panes", "7")); !os.IsNotExist(err) {
		t.Error("state file outlived the agent that left the pane")
	}
	if len(calls) == 0 {
		t.Fatal("no stamps issued")
	}
	last := calls[len(calls)-1]
	if last[5] != "fish" {
		t.Errorf("last stamp = %v, want the pane's new command", last)
	}
}

// A screen-scraped agent (pi, codex, cursor — #635) has no hook, so its state
// rides @agent_screen alone. It must land in screen/<id>, independent of
// panes/, tasks/, issues/ — none of which a screen-only pane ever gets.
func TestAgentShipperWritesScreenFile(t *testing.T) {
	dir := privateDir(t)
	a := &agentShipper{dir: dir, sess: "lab-mono", skew: 10, written: map[string]paneStatus{}}
	var calls [][]string
	cfg := mirrorCfg(&calls)

	a.apply(cfg, []paneStatus{
		{pane: "%1", proc: "pi", screenState: "processing", screenTS: 1700000000, screenFlags: "bg=2"},
	})

	body, err := os.ReadFile(filepath.Join(dir, "screen", "7"))
	if err != nil {
		t.Fatalf("screen file: %v", err)
	}
	want := "state=processing\ntimestamp=1700000010\nbg=2\n"
	if string(body) != want {
		t.Errorf("screen file =\n%q\nwant\n%q", body, want)
	}
	for _, sub := range []string{"panes", "tasks", "issues"} {
		if _, err := os.Stat(filepath.Join(dir, sub, "7")); !os.IsNotExist(err) {
			t.Errorf("a screen-only pane must not get a %s file", sub)
		}
	}

	// The screen-scraper's verdict clears (agent exited back to a shell):
	// the file goes, independently of the hook-driven panes/ file it never had.
	a.apply(cfg, []paneStatus{{pane: "%1", proc: "fish"}})
	if _, err := os.Stat(filepath.Join(dir, "screen", "7")); !os.IsNotExist(err) {
		t.Error("screen file outlived the scraper's cleared verdict")
	}
}

// screen/ carries the same server= ownership stamp as panes/, since a
// screen-only pane has no panes/ sibling to protect it from another server's
// boot-time prune.
func TestAgentShipperStampsServerPIDOnScreenFile(t *testing.T) {
	dir := privateDir(t)
	a := &agentShipper{dir: dir, sess: "lab-mono", skew: 10, written: map[string]paneStatus{}}
	var calls [][]string
	cfg := mirrorCfg(&calls)
	cfg.LocalTmuxOut = func(args ...string) (string, error) {
		return "4242", nil
	}

	a.apply(cfg, []paneStatus{
		{pane: "%1", proc: "pi", screenState: "processing", screenTS: 1700000000, screenFlags: "bg=2"},
	})

	body, err := os.ReadFile(filepath.Join(dir, "screen", "7"))
	if err != nil {
		t.Fatalf("screen file: %v", err)
	}
	want := "state=processing\ntimestamp=1700000010\nserver=4242\nbg=2\n"
	if string(body) != want {
		t.Errorf("screen file =\n%q\nwant\n%q", body, want)
	}
}

// An unchanged screen row must not be rewritten, the same rule panes/ already
// gets — and it must be independent of the hook state, since a Claude pane
// stamps only @claude_status and a screen-only pane stamps only
// @agent_screen.
func TestAgentShipperLeavesUnchangedScreenRowAlone(t *testing.T) {
	dir := privateDir(t)
	a := &agentShipper{dir: dir, sess: "lab-mono", written: map[string]paneStatus{}}
	var calls [][]string
	cfg := mirrorCfg(&calls)
	row := paneStatus{pane: "%1", proc: "pi", screenState: "idle", screenTS: 1700000000}
	a.apply(cfg, []paneStatus{row})

	path := filepath.Join(dir, "screen", "7")
	seen := "state=idle\ntimestamp=1700000000\n"
	if got, err := os.ReadFile(path); err != nil || string(got) != seen {
		t.Fatalf("seed write = %q (%v), want %q", got, err, seen)
	}
	if err := os.WriteFile(path, []byte("tampered"), 0o644); err != nil {
		t.Fatal(err)
	}
	a.apply(cfg, []paneStatus{row})
	if got, _ := os.ReadFile(path); string(got) != "tampered" {
		t.Errorf("unchanged screen row was rewritten:\n%q", got)
	}

	row.screenTS = 1700000100
	a.apply(cfg, []paneStatus{row})
	if got, _ := os.ReadFile(path); !strings.Contains(string(got), "timestamp=1700000100") {
		t.Errorf("new remote screen state should overwrite: %q", got)
	}
}

// Teardown (a dying bridge) must drop the screen file exactly as it drops
// panes/tasks/issues.
func TestAgentShipperClearDropsScreenFile(t *testing.T) {
	dir := privateDir(t)
	a := &agentShipper{dir: dir, sess: "lab-mono", written: map[string]paneStatus{}}
	var calls [][]string
	cfg := mirrorCfg(&calls)
	a.apply(cfg, []paneStatus{{pane: "%1", proc: "pi", screenState: "processing", screenTS: 1700000000}})
	if _, err := os.Stat(filepath.Join(dir, "screen", "7")); err != nil {
		t.Fatalf("screen file not written before clear: %v", err)
	}

	a.clear(cfg)
	if _, err := os.Stat(filepath.Join(dir, "screen", "7")); !os.IsNotExist(err) {
		t.Error("clear left the screen file behind")
	}
}

// Looking at a mirror window runs the local mark-seen hook, which strips
// `unseen` from the file. The remote's stamp still says 1 until its agent writes
// again, so an unchanged row must not be written back over that.
func TestAgentShipperLeavesUnchangedRowsAlone(t *testing.T) {
	dir := privateDir(t)
	a := &agentShipper{dir: dir, sess: "lab-mono", written: map[string]paneStatus{}}
	var calls [][]string
	cfg := mirrorCfg(&calls)
	row := paneStatus{pane: "%1", state: "waiting", ts: 1700000000, unseen: true}
	a.apply(cfg, []paneStatus{row})

	path := filepath.Join(dir, "panes", "7")
	seen := "state=waiting\ntimestamp=1700000000\nsession=lab-mono\n"
	if err := os.WriteFile(path, []byte(seen), 0o644); err != nil {
		t.Fatal(err)
	}
	a.apply(cfg, []paneStatus{row})
	if got, _ := os.ReadFile(path); string(got) != seen {
		t.Errorf("unchanged row was rewritten:\n%q", got)
	}

	// A fresh remote write (new timestamp) does land, unseen and all.
	row.ts = 1700000100
	a.apply(cfg, []paneStatus{row})
	if got, _ := os.ReadFile(path); !strings.Contains(string(got), "unseen=1") {
		t.Errorf("new remote state should overwrite: %q", got)
	}
}

// A bridge that dies must not leave a mirror pane's state behind: the shell-side
// prune collects by server-start mtime and would keep it until a tmux restart.
func TestAgentShipperClear(t *testing.T) {
	dir := privateDir(t)
	a := &agentShipper{dir: dir, sess: "lab-mono", written: map[string]paneStatus{}}
	var calls [][]string
	cfg := mirrorCfg(&calls)
	a.apply(cfg, []paneStatus{{pane: "%1", state: "processing", ts: 1700000000}})
	if _, err := os.Stat(filepath.Join(dir, "panes", "7")); err != nil {
		t.Fatalf("pane file not written before clear: %v", err)
	}

	a.clear(cfg)
	if _, err := os.Stat(filepath.Join(dir, "panes", "7")); !os.IsNotExist(err) {
		t.Error("clear left the pane file behind")
	}
	if len(a.written) != 0 {
		t.Errorf("written = %v, want empty", a.written)
	}
}

func TestAgentShipperNoLocalPanes(t *testing.T) {
	a := &agentShipper{dir: privateDir(t), written: map[string]paneStatus{}}
	a.apply(Config{}, []paneStatus{{pane: "%1", state: "done", ts: 1}})
	if len(a.written) != 0 {
		t.Errorf("no LocalPanes seam should write nothing, got %v", a.written)
	}
}

// The hazard the split between stamp and apply exists for: a
// %subscription-changed carries ONE pane, and reaping against it would read
// every other pane as "stopped reporting" and delete its files — an agent's
// state vanishing from the status bar because a different pane changed.
func TestAgentShipperQueuedFlushDoesNotReapOtherPanes(t *testing.T) {
	dir := privateDir(t)
	a := newAgentShipper("lab-mono", 0)
	a.dir = dir
	var calls [][]string
	cfg := mirrorCfg(&calls)

	// Both panes reporting, established by a full read.
	a.apply(cfg, []paneStatus{
		{pane: "%1", proc: "claude", state: "waiting", ts: 1700000000},
		{pane: "%2", proc: "claude", state: "processing", ts: 1700000000},
	})
	for _, id := range []string{"7", "8"} {
		if _, err := os.Stat(filepath.Join(dir, "panes", id)); err != nil {
			t.Fatalf("panes/%s not written: %v", id, err)
		}
	}

	// One pane's stamp moves. Subscribed and freshly polled, so flush does no
	// read of its own and applies the queued row alone.
	a.subscribed = true
	a.lastPoll, a.lastGen = time.Now(), uint64(0)
	a.queue("%2|claude|done 1700000100 |")

	var issued []string
	a.flush(cfg, replyRT(&issued, body("")), 0, true)

	if len(issued) != 0 {
		t.Errorf("issued %v, want no round-trip on the notification path", issued)
	}
	if _, err := os.Stat(filepath.Join(dir, "panes", "7")); err != nil {
		t.Errorf("the pane nobody reported on lost its state: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "panes", "8"))
	if err != nil || !strings.Contains(string(got), "state=done") {
		t.Errorf("panes/8 = %q (%v), want the queued state", got, err)
	}

	// The backstop read is the only caller holding the whole set, so it is the
	// one that may decide a pane has stopped reporting.
	a.apply(cfg, []paneStatus{{pane: "%2", proc: "claude", state: "done", ts: 1700000100}})
	if _, err := os.Stat(filepath.Join(dir, "panes", "7")); !os.IsNotExist(err) {
		t.Error("a full read that omits a pane must reap it")
	}
}

// TestAgentShipperLooseRootWritesNothing is the #850 security gate: a
// pre-existing 0755 CLAUDE_STATUS_DIR must not receive any state file this
// shipper would otherwise write — claudestatus.Ensure refuses to repair (let
// alone trust) a dir it doesn't own exclusively, so a loose or planted root
// must come back empty.
func TestAgentShipperLooseRootWritesNothing(t *testing.T) {
	dir := t.TempDir() // 0755 by default (0777 &^ umask) — loose, not owner-only.
	a := &agentShipper{dir: dir, sess: "lab-mono", written: map[string]paneStatus{}}
	var calls [][]string
	cfg := mirrorCfg(&calls)

	a.apply(cfg, []paneStatus{
		{pane: "%1", proc: "claude", state: "waiting", ts: 1700000000, task: "ship it", issues: "ENG-7"},
		{pane: "%2", proc: "pi", screenState: "processing", screenTS: 1700000000},
	})

	for _, sub := range []string{"panes", "tasks", "issues", "screen"} {
		if _, err := os.Stat(filepath.Join(dir, sub)); !os.IsNotExist(err) {
			t.Errorf("%s/ must not be created against a loose root (err=%v)", sub, err)
		}
	}
	// The tmux-option stamps (icon, crew badge) are unrelated to file trust and
	// still fire — only the claude-status file writes are gated.
	if len(calls) == 0 {
		t.Error("want @bridge_proc still stamped even when the file writes are gated")
	}

	// clear() must be equally inert against a loose root.
	a.clear(cfg)
	for _, sub := range []string{"panes", "tasks", "issues", "screen"} {
		if _, err := os.Stat(filepath.Join(dir, sub)); !os.IsNotExist(err) {
			t.Errorf("%s/ must not exist after clear() on a loose root (err=%v)", sub, err)
		}
	}
}

// TestAgentShipperResyncsOnceRootBecomesTrusted covers the #850 follow-up: a
// row seen while the root is loose must not be marked "written" for good. Once
// the root is fixed up to 0700, the SAME unchanged row has to be written on the
// next pass rather than skipped forever by the unchanged-row shortcut.
func TestAgentShipperResyncsOnceRootBecomesTrusted(t *testing.T) {
	dir := t.TempDir() // 0755 by default — loose, not owner-only.
	a := &agentShipper{dir: dir, sess: "lab-mono", written: map[string]paneStatus{}}
	var calls [][]string
	cfg := mirrorCfg(&calls)

	row := []paneStatus{{
		pane: "%1", proc: "claude", state: "waiting", ts: 1700000000,
		task: "ship it", issues: "ENG-7",
		screenState: "idle", screenTS: 1700000000,
	}}

	a.apply(cfg, row)
	for _, sub := range []string{"panes", "tasks", "issues", "screen"} {
		if _, err := os.Stat(filepath.Join(dir, sub)); !os.IsNotExist(err) {
			t.Fatalf("%s/ must not be created against a loose root (err=%v)", sub, err)
		}
	}

	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	// Same row, unchanged — must still be written now that the root is trusted.
	a.apply(cfg, row)
	if _, err := os.Stat(filepath.Join(dir, "panes", "7")); err != nil {
		t.Errorf("panes/7 was never written after the root became trusted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "screen", "7")); err != nil {
		t.Errorf("screen/7 was never written after the root became trusted: %v", err)
	}
}

func TestParseAgentStatusSidebarView(t *testing.T) {
	row := func(sidebar string) string {
		f := make([]string, agentStatusFields)
		f[0], f[1] = "%1", "fish"
		f[10], f[12] = sidebar, "a|task"
		return strings.Join(f, "|")
	}
	for in, want := range map[string]string{"dash": "dash", "images": "images", "junk": "", "dash x": "", "": ""} {
		got := parseAgentStatus(row(in))
		if len(got) != 1 || got[0].sidebarView != want || got[0].task != "a|task" {
			t.Errorf("sidebar %q -> %+v, want view %q and task kept", in, got, want)
		}
	}
}

func TestAgentShipperStampsSidebarView(t *testing.T) {
	a := &agentShipper{dir: privateDir(t), sess: "lab-mono", written: map[string]paneStatus{}}
	var calls [][]string
	cfg := mirrorCfg(&calls)

	a.apply(cfg, []paneStatus{{pane: "%1", proc: "fish", sidebarView: "images"}})
	want := []string{"set-option", "-p", "-t", "%7", "@bridge_sidebar_view", "images"}
	if len(calls) != 2 || !slices.ContainsFunc(calls, func(c []string) bool { return slices.Contains(c, "@bridge_sidebar_view") }) {
		t.Fatalf("calls = %v, want a @bridge_sidebar_view stamp", calls)
	}
	if !slices.Contains(calls[1], "images") {
		t.Errorf("stamp = %v, want %v somewhere in the sequence", calls[1], want)
	}

	calls = nil
	a.apply(cfg, []paneStatus{{pane: "%1", proc: "fish"}})
	if len(calls) != 1 || !slices.Contains(calls[0], "@bridge_sidebar_view") || !slices.Contains(calls[0], "-u") {
		t.Errorf("dropped field must unset the option, got %v", calls)
	}
}

func TestParseAgentStatusToolFloat(t *testing.T) {
	row := func(v string) string {
		f := make([]string, agentStatusFields)
		f[0], f[1] = "%1", "fish"
		f[11], f[12] = v, "a|task"
		return strings.Join(f, "|")
	}
	for in, want := range map[string]bool{"1": true, "yes": false, "0": false, " 1": false, "1 ": false, "": false} {
		got := parseAgentStatus(row(in))
		if len(got) != 1 || got[0].toolFloat != want || got[0].task != "a|task" {
			t.Errorf("tool float %q -> %+v, want %v and task kept", in, got, want)
		}
	}
}

func TestAgentShipperStampsToolFloat(t *testing.T) {
	a := &agentShipper{dir: privateDir(t), sess: "lab-mono", written: map[string]paneStatus{}}
	var calls [][]string
	cfg := mirrorCfg(&calls)
	stamped := func(c []string) bool { return slices.Contains(c, "@bridge_tool_float") }

	a.apply(cfg, []paneStatus{{pane: "%1", proc: "fish", toolFloat: true}})
	i := slices.IndexFunc(calls, stamped)
	if len(calls) == 0 || i < 0 {
		t.Fatalf("calls = %v, want @bridge_tool_float 1", calls)
	}
	if got := calls[i]; !slices.Contains(got, "1") || slices.Contains(got, "-u") {
		t.Fatalf("calls = %v, want @bridge_tool_float 1", calls)
	}

	calls = nil
	a.apply(cfg, []paneStatus{{pane: "%1", proc: "fish"}})
	if len(calls) != 1 || !stamped(calls[0]) || !slices.Contains(calls[0], "-u") {
		t.Errorf("cleared marker must unset the option, got %v", calls)
	}
}

func TestAgentShipperRetriesUnmappedToolFloat(t *testing.T) {
	a := &agentShipper{dir: privateDir(t), sess: "lab-mono", written: map[string]paneStatus{}, pending: map[string]paneStatus{}}
	a.lastPoll = time.Now() // keep the backstop read out of the way
	var calls [][]string
	mapped := false
	cfg := mirrorCfg(&calls)
	cfg.LocalPanes = func() map[string]string {
		if mapped {
			return map[string]string{"%5": "%11"}
		}
		return map[string]string{}
	}
	stamped := func() bool {
		return slices.ContainsFunc(calls, func(c []string) bool { return slices.Contains(c, "@bridge_tool_float") })
	}

	a.queue("%5|fish||||||||||1|")
	a.flush(cfg, nil, 0, true)
	if stamped() || len(a.pending) != 0 {
		t.Fatalf("unmapped row must not stamp, calls = %v", calls)
	}

	mapped = true
	a.lastApply = time.Now().Add(-unmappedRetryInterval)
	a.flush(cfg, nil, 0, true)
	if !stamped() {
		t.Fatalf("calls = %v, want the retry to stamp @bridge_tool_float once mapped", calls)
	}
	if len(a.unmapped) != 0 || len(a.firstUnmapped) != 0 {
		t.Errorf("a mapped pane must leave the retry set, got %v %v", a.unmapped, a.firstUnmapped)
	}
}

func TestAgentShipperUnmappedRetryIsBounded(t *testing.T) {
	a := &agentShipper{dir: privateDir(t), sess: "lab-mono", written: map[string]paneStatus{}, pending: map[string]paneStatus{}}
	a.lastPoll = time.Now() // keep the backstop read out of the way
	var calls [][]string
	cfg := mirrorCfg(&calls)
	cfg.LocalPanes = func() map[string]string { return map[string]string{} }

	a.queue("%5|fish||||||||||1|")
	a.flush(cfg, nil, 0, true)
	a.lastApply = time.Now().Add(-unmappedRetryInterval)
	a.flush(cfg, nil, 0, true)
	if len(a.unmapped) != 1 {
		t.Fatalf("a pane inside the window must keep retrying, unmapped = %v", a.unmapped)
	}

	a.firstUnmapped["%5"] = time.Now().Add(-unmappedRetryWindow - time.Second)
	a.lastApply = time.Now().Add(-unmappedRetryInterval)
	a.flush(cfg, nil, 0, true)
	if len(a.unmapped) != 0 || len(a.pending) != 0 {
		t.Errorf("a pane past the window must stop retrying, unmapped = %v pending = %v", a.unmapped, a.pending)
	}
}

func TestAgentShipperExpiredUnmappedIsNotRetriedAgain(t *testing.T) {
	a := &agentShipper{dir: privateDir(t), sess: "lab-mono", written: map[string]paneStatus{}, pending: map[string]paneStatus{}}
	a.lastPoll = time.Now() // keep the backstop read out of the way
	var calls [][]string
	localCalls := 0
	mapped := false
	cfg := mirrorCfg(&calls)
	cfg.LocalPanes = func() map[string]string {
		localCalls++
		if mapped {
			return map[string]string{"%5": "%11"}
		}
		return map[string]string{}
	}
	row := "%5|fish||||||||||1|"

	a.queue(row)
	a.flush(cfg, nil, 0, true)
	a.firstUnmapped["%5"] = time.Now().Add(-unmappedRetryWindow - time.Second)
	a.lastApply = time.Now().Add(-unmappedRetryInterval)
	a.flush(cfg, nil, 0, true)
	if len(a.unmapped) != 0 || !a.expired["%5"] {
		t.Fatalf("window must expire the pane, unmapped = %v expired = %v", a.unmapped, a.expired)
	}

	before := localCalls
	a.queue(row)
	a.lastApply = time.Now().Add(-unmappedRetryInterval)
	a.flush(cfg, nil, 0, true)
	if len(a.unmapped) != 0 || len(a.firstUnmapped) != 0 || len(a.pending) != 0 {
		t.Errorf("an expired pane must not be retried again, unmapped = %v first = %v pending = %v", a.unmapped, a.firstUnmapped, a.pending)
	}
	if localCalls != before+1 {
		t.Errorf("only the one queued stamp may list local panes, calls %d -> %d", before, localCalls)
	}
	a.lastApply = time.Now().Add(-unmappedRetryInterval)
	a.flush(cfg, nil, 0, true)
	if localCalls != before+1 {
		t.Errorf("an idle flush must not fork LocalPanes again, calls %d -> %d", before, localCalls)
	}

	mapped = true
	a.queue(row)
	a.lastApply = time.Now().Add(-unmappedRetryInterval)
	a.flush(cfg, nil, 0, true)
	if a.expired["%5"] {
		t.Errorf("a mapped pane must clear expired, got %v", a.expired)
	}
	if !slices.ContainsFunc(calls, func(c []string) bool { return slices.Contains(c, "@bridge_tool_float") }) {
		t.Errorf("calls = %v, want the mapped row to stamp @bridge_tool_float", calls)
	}
}

func TestAgentShipperNonToolFloatRowIsNotRetriedAndClearsExpired(t *testing.T) {
	a := &agentShipper{dir: privateDir(t), sess: "lab-mono", written: map[string]paneStatus{}, pending: map[string]paneStatus{}}
	a.lastPoll = time.Now()
	var calls [][]string
	cfg := mirrorCfg(&calls)
	cfg.LocalPanes = func() map[string]string { return map[string]string{} }
	a.expired = map[string]bool{"%5": true}

	a.queue("%5|fish||||||||||0|")
	a.flush(cfg, nil, 0, true)
	if len(a.unmapped) != 0 || a.expired["%5"] {
		t.Errorf("a non-tool-float row must not be retried and must clear expired, unmapped = %v expired = %v", a.unmapped, a.expired)
	}
}

func TestAgentShipperRetryKeepsNewerPendingRow(t *testing.T) {
	a := &agentShipper{pending: map[string]paneStatus{}}
	a.noteUnmapped(paneStatus{pane: "%5", proc: "old", toolFloat: true})
	a.pending["%5"] = paneStatus{pane: "%5", proc: "new"}
	a.lastApply = time.Now().Add(-unmappedRetryInterval)
	a.requeueUnmapped()
	if got := a.pending["%5"].proc; got != "new" {
		t.Errorf("pending row overwritten by a stale retry: %q", got)
	}
}

func TestAgentShipperApplyPrunesRetryStateOfAbsentPanes(t *testing.T) {
	a := &agentShipper{dir: privateDir(t), sess: "lab-mono", written: map[string]paneStatus{}}
	var calls [][]string
	cfg := mirrorCfg(&calls)
	cfg.LocalPanes = func() map[string]string { return map[string]string{} }
	a.noteUnmapped(paneStatus{pane: "%5", proc: "fish", toolFloat: true})
	a.expired = map[string]bool{"%5": true}

	a.apply(cfg, []paneStatus{{pane: "%6", proc: "fish"}})
	if len(a.unmapped) != 0 || len(a.firstUnmapped) != 0 || len(a.expired) != 0 {
		t.Errorf("retry state of an absent pane must be pruned, unmapped = %v first = %v expired = %v", a.unmapped, a.firstUnmapped, a.expired)
	}
}

func TestAgentShipperApplyKeepsUnmappedEntryOfPresentPane(t *testing.T) {
	a := &agentShipper{dir: privateDir(t), sess: "lab-mono", written: map[string]paneStatus{}}
	var calls [][]string
	cfg := mirrorCfg(&calls)
	cfg.LocalPanes = func() map[string]string { return map[string]string{} }
	row := paneStatus{pane: "%5", proc: "fish", toolFloat: true}
	a.noteUnmapped(row)

	a.apply(cfg, []paneStatus{row})
	if _, ok := a.unmapped["%5"]; !ok {
		t.Errorf("unmapped entry of a still-present pane must be kept, unmapped = %v", a.unmapped)
	}
	if _, ok := a.firstUnmapped["%5"]; !ok {
		t.Errorf("firstUnmapped entry of a still-present pane must be kept, first = %v", a.firstUnmapped)
	}
}

func TestAgentShipperApplyKeepsExpiredOfPresentPane(t *testing.T) {
	a := &agentShipper{dir: privateDir(t), sess: "lab-mono", written: map[string]paneStatus{}}
	var calls [][]string
	cfg := mirrorCfg(&calls)
	cfg.LocalPanes = func() map[string]string { return map[string]string{} }
	a.expired = map[string]bool{"%5": true}

	a.apply(cfg, []paneStatus{{pane: "%5", proc: "fish", toolFloat: true}})
	if !a.expired["%5"] {
		t.Errorf("expired mark of a still-present pane must be kept, expired = %v", a.expired)
	}
	if _, ok := a.unmapped["%5"]; ok {
		t.Errorf("an expired pane must not be re-queued as unmapped, unmapped = %v", a.unmapped)
	}
}
