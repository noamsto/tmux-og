package project

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

const (
	viewPane = "%11"
	viewHub  = "$7"
	viewHold = "$9"
	viewKey  = "github.com/noamsto/tmux-og"
)

// viewFix is a hub whose list-windows table moves when a move-window argv is applied.
// moveFail "replan" applies only the first window of the first chain; "exhaust" applies nothing.
type viewFix struct {
	t                                      *testing.T
	f                                      *fakeTmux
	rows                                   []viewRow
	session, project, marked, active, hold string
	moveFail                               string
	moveN                                  int
	lookup                                 string
	lookupErr                              bool
	holdGone                               bool
	names                                  map[string]string
	pane, tmux                             string
	onHub                                  func()
	hubName, reflow                        string
	stdout, stderr                         strings.Builder
}

func newViewFix(t *testing.T) *viewFix {
	t.Helper()
	v := &viewFix{
		t: t, f: newFakeTmux(t),
		session: viewHub, project: viewKey, hold: viewHold,
		names: map[string]string{},
		pane:  viewHub + "||",

		hubName: "proj", reflow: "/x/reflow",
	}
	v.f.on([]string{"/x/reflow"}, "", fakeOut(""))
	v.f.on([]string{"tmux", "display-message", "-p", "-t", "=" + HoldName(viewKey) + ":"}, "", func(fakeCall) (string, string, error) {
		if v.lookup == "" {
			if v.lookupErr {
				return "", "can't find session", errors.New("exit status 1")
			}
			return "|\n", "", nil
		}
		return v.lookup + "\n", "", nil
	})
	v.f.on([]string{"tmux", "display-message", "-p", "-t", viewPane}, "", func(fakeCall) (string, string, error) {
		return v.pane + "\n", "", nil
	})
	v.f.on([]string{"tmux", "display-message"}, "", func(fakeCall) (string, string, error) {
		if v.onHub != nil {
			v.onHub()
		}
		return strings.Join([]string{v.session, v.project, v.marked, v.active, v.hold, v.hubName}, "|") + "\n", "", nil
	})
	v.f.on([]string{"tmux", "list-windows", "-a"}, "", func(fakeCall) (string, string, error) {
		return v.listAll(), "", nil
	})
	v.f.on([]string{"tmux", "list-windows"}, "", func(c fakeCall) (string, string, error) {
		target := argvFlag(c.Argv, "-t")
		var b strings.Builder
		for _, r := range v.rows {
			if r.SessionID == target {
				b.WriteString(strings.Join([]string{r.WindowID, r.BridgeHost, r.HoldAnchor, v.names[r.WindowID]}, "|") + "\n")
			}
		}
		return b.String(), "", nil
	})
	v.f.on([]string{"tmux", "has-session"}, "", func(c fakeCall) (string, string, error) {
		id := strings.TrimSuffix(c.Argv[len(c.Argv)-1], ":")
		if v.hold != "" && id == v.hold && !v.holdGone {
			return "", "", nil
		}
		return "", "can't find session", errors.New("exit status 1")
	})
	v.f.on([]string{"tmux", "set-option"}, "", func(c fakeCall) (string, string, error) {
		v.applyOption(c.Argv)
		return "", "", nil
	})
	v.f.on([]string{"tmux", "move-window"}, "", func(c fakeCall) (string, string, error) {
		return v.applyMove(c.Argv)
	})
	v.f.on([]string{"tmux", "new-session"}, "", func(fakeCall) (string, string, error) {
		const win = "@90"
		for _, r := range v.rows {
			if r.WindowID == win {
				return viewHold + "\n", "", nil
			}
		}
		v.rows = append(v.rows, viewRow{SessionID: viewHold, WindowID: win})
		v.names[win] = "hold"
		return viewHold + "\n", "", nil
	})
	v.f.on([]string{"tmux", "new-window"}, "", func(c fakeCall) (string, string, error) {
		const win = "@91"
		v.rows = append(v.rows, viewRow{SessionID: strings.TrimSuffix(argvFlag(c.Argv, "-t"), ":"), WindowID: win})
		v.names[win] = argvFlag(c.Argv, "-n")
		return win + "\n", "", nil
	})
	return v
}

func (v *viewFix) getenv(k string) string {
	switch k {
	case "TMUX_PANE":
		return viewPane
	case "TMUX":
		return v.tmux
	}
	return ""
}

func (v *viewFix) listAll() string {
	var b strings.Builder
	for _, r := range v.rows {
		b.WriteString(strings.Join([]string{
			r.SessionID, r.WindowID, r.BridgeHost, r.BridgeScope, r.Omni, r.HoldAnchor,
		}, "|") + "\n")
	}
	return b.String()
}

func (v *viewFix) run(arg string) int {
	t := v.t
	t.Helper()
	t.Setenv("TMUX_OG_PROJECTS", "")
	return View(context.Background(), &v.stdout, &v.stderr, v.f, v.getenv, v.reflow, arg)
}

func (v *viewFix) applyOption(argv []string) {
	for i, a := range argv {
		if !strings.HasPrefix(a, "@") || i+1 >= len(argv) {
			continue
		}
		val := argv[i+1]
		switch a {
		case "@og_view_hosts":
			v.marked = val
		case "@og_active_host":
			v.active = val
		case "@og_hold_id":
			v.hold = val
		case "@og_hold_anchor":
			id := argvFlag(argv, "-t")
			for i := range v.rows {
				if v.rows[i].WindowID == id {
					v.rows[i].HoldAnchor = val
				}
			}
		}
	}
}

type winMove struct{ src, dst string }

func parseMoves(argv []string) []winMove {
	var out []winMove
	var src, dst string
	flush := func() {
		if src != "" {
			out = append(out, winMove{src, strings.TrimSuffix(dst, ":")})
		}
		src, dst = "", ""
	}
	for i := 0; i < len(argv); i++ {
		switch argv[i] {
		case ";":
			flush()
		case "-s":
			i++
			if i < len(argv) {
				src = argv[i]
			}
		case "-t":
			i++
			if i < len(argv) {
				dst = argv[i]
			}
		}
	}
	flush()
	return out
}

func (v *viewFix) relocate(m winMove) {
	for i := range v.rows {
		if v.rows[i].WindowID == m.src {
			v.rows[i].SessionID = m.dst
		}
	}
}

func (v *viewFix) applyMove(argv []string) (string, string, error) {
	v.moveN++
	moves := parseMoves(argv)
	if v.moveFail == "replan" && v.moveN == 1 && len(moves) >= 2 {
		v.relocate(moves[0])
		return "", "move failed", errors.New("exit status 1")
	}
	if v.moveFail == "exhaust" {
		return "", "move failed", errors.New("exit status 1")
	}
	for _, m := range moves {
		v.relocate(m)
	}
	return "", "", nil
}

func (v *viewFix) row(id string) viewRow {
	v.t.Helper()
	for _, r := range v.rows {
		if r.WindowID == id {
			return r
		}
	}
	v.t.Fatalf("no window %s", id)
	return viewRow{}
}

func argvFlag(argv []string, flag string) string {
	for i, a := range argv {
		if a == flag && i+1 < len(argv) {
			return argv[i+1]
		}
	}
	return ""
}

func moveSources(f *fakeTmux) []string {
	var src []string
	for _, c := range f.log() {
		if !hasPrefix(c.Argv, []string{"tmux", "move-window"}) {
			continue
		}
		for _, m := range parseMoves(c.Argv) {
			src = append(src, m.src)
		}
	}
	return src
}

func moveTargets(f *fakeTmux) []string {
	var dst []string
	for _, c := range f.log() {
		if !hasPrefix(c.Argv, []string{"tmux", "move-window"}) {
			continue
		}
		for _, m := range parseMoves(c.Argv) {
			dst = append(dst, m.dst)
		}
	}
	return dst
}

func TestChipKey(t *testing.T) {
	if got := ChipKey(0); got != "ogh:0" {
		t.Errorf("ChipKey(0) = %q, want ogh:0", got)
	}
	if got := ChipKey(12); got != "ogh:12" {
		t.Errorf("ChipKey(12) = %q, want ogh:12", got)
	}
}

func TestHoldName(t *testing.T) {
	want := "og-hold-" + keyHash(viewKey)[:8]
	if got := HoldName(viewKey); got != want {
		t.Errorf("HoldName(%q) = %q, want %q", viewKey, got, want)
	}
}

func TestHoldCreateArgv(t *testing.T) {
	got := holdCreateArgv("og-hold-abcdef01")
	want := []string{
		"tmux", "new-session", "-d", "-P", "-F", "#{session_id}",
		"-s", "og-hold-abcdef01", "-n", "hold", "tail", "-f", "/dev/null",
	}
	if !slices.Equal(got, want) {
		t.Errorf("holdCreateArgv = %#v, want %#v", got, want)
	}
}

func TestPlanHostOrder(t *testing.T) {
	rows := []viewRow{
		{BridgeHost: "zeta"},
		{BridgeHost: "lab"},
		{BridgeHost: ""},
		{BridgeHost: "nope host"},
		{BridgeHost: "box"},
	}
	got := HostOrder([]string{"box", "lab", "", LocalHost, "-bad", "box", "nope host"}, rows)
	want := []string{LocalHost, "box", "lab", "zeta"}
	if !slices.Equal(got, want) {
		t.Errorf("HostOrder = %#v, want %#v", got, want)
	}
}

func TestPlanHideLocalAndEmptyHost(t *testing.T) {
	_, err := planHide(LocalHost, viewHub, viewHold, nil)
	if err == nil || !strings.Contains(err.Error(), "local windows are never hidden") {
		t.Fatalf("planHide(local) = %v, want local windows are never hidden", err)
	}
	rows := []viewRow{
		{SessionID: viewHub, WindowID: "@3", BridgeHost: ""},
		{SessionID: viewHub, WindowID: "@2", BridgeHost: "lab", BridgeScope: "stamp"},
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
	}
	argv, err := planHide("lab", viewHub, viewHold, rows)
	if err != nil {
		t.Fatalf("planHide(lab) = %v", err)
	}
	if slices.Contains(argv, "@3") {
		t.Errorf("empty @bridge_host was a move source: %q", argv)
	}
	if !slices.Contains(argv, "@2") || !slices.Contains(argv, viewHold+":") {
		t.Errorf("planHide argv = %q", argv)
	}
}

func TestPlanHideOmni(t *testing.T) {
	rows := []viewRow{
		{SessionID: viewHub, WindowID: "@4", BridgeHost: "lab", BridgeScope: "stamp", Omni: "1"},
		{SessionID: viewHub, WindowID: "@2", BridgeHost: "lab", BridgeScope: "stamp"},
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
	}
	argv, err := planHide("lab", viewHub, viewHold, rows)
	if err != nil {
		t.Fatalf("planHide = %v", err)
	}
	if slices.Contains(argv, "@4") {
		t.Errorf("@og_omni window was a move source: %q", argv)
	}
	if !slices.Contains(argv, "@2") {
		t.Errorf("planHide argv = %q", argv)
	}
}

func TestPlanHideIdempotent(t *testing.T) {
	rows := []viewRow{
		{SessionID: viewHub, WindowID: "@2", BridgeHost: "lab", BridgeScope: "stamp"},
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
	}
	argv, err := planHide("lab", viewHub, viewHold, rows)
	if err != nil {
		t.Fatalf("planHide = %v", err)
	}
	if !slices.Contains(argv, "move-window") || !slices.Contains(argv, "@2") {
		t.Fatalf("argv = %q", argv)
	}
	rows[0].SessionID = viewHold
	argv, err = planHide("lab", viewHub, viewHold, rows)
	if err != nil {
		t.Fatalf("second planHide = %v", err)
	}
	if slices.Contains(argv, "move-window") {
		t.Errorf("second hide argv = %q", argv)
	}
}

func TestPlanShowIdempotent(t *testing.T) {
	held := []viewRow{
		{SessionID: viewHold, WindowID: "@2", BridgeHost: "lab", BridgeScope: "stamp"},
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
	}
	argv, err := planShow("lab", viewHub, held)
	if err != nil {
		t.Fatalf("planShow = %v", err)
	}
	if !slices.Contains(argv, "move-window") || !slices.Contains(argv, viewHub+":") {
		t.Fatalf("argv = %q", argv)
	}
	// Showing the only remote is allowed: B2 applies to hide.
	only := []viewRow{{SessionID: viewHold, WindowID: "@2", BridgeHost: "lab", BridgeScope: "stamp"}}
	if _, err := planShow("lab", viewHub, only); err != nil {
		t.Fatalf("planShow only remote = %v", err)
	}
	held[0].SessionID = viewHub
	argv, err = planShow("lab", viewHub, held)
	if err != nil {
		t.Fatalf("second planShow = %v", err)
	}
	if len(argv) != 0 {
		t.Errorf("idempotent show argv = %q", argv)
	}
}

func TestPlanHideB2(t *testing.T) {
	rows := []viewRow{{SessionID: viewHub, WindowID: "@2", BridgeHost: "lab", BridgeScope: "stamp"}}
	argv, err := planHide("lab", viewHub, viewHold, rows)
	if err == nil || !strings.Contains(err.Error(), "nothing would be left to show") {
		t.Fatalf("planHide = %v, want nothing would be left to show", err)
	}
	if slices.Contains(argv, "move-window") {
		t.Errorf("argv = %q", argv)
	}
}

func TestPlanHideB2OtherSession(t *testing.T) {
	rows := []viewRow{
		{SessionID: viewHub, WindowID: "@2", BridgeHost: "lab", BridgeScope: "stamp"},
		{SessionID: "$3", WindowID: "@9"},
	}
	argv, err := planHide("lab", viewHub, viewHold, rows)
	if err == nil || !strings.Contains(err.Error(), "nothing would be left to show") {
		t.Fatalf("planHide = %v, want nothing would be left to show", err)
	}
	if slices.Contains(argv, "move-window") {
		t.Errorf("argv = %q", argv)
	}
}

func TestPlanHideB3(t *testing.T) {
	rows := []viewRow{
		{SessionID: viewHub, WindowID: "@2", BridgeHost: "lab", BridgeScope: "stamp"},
		{SessionID: viewHub, WindowID: "@5", BridgeHost: "lab"},
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
	}
	argv, err := planHide("lab", viewHub, viewHold, rows)
	if err == nil || !strings.Contains(err.Error(), "predates host views") {
		t.Fatalf("planHide = %v, want predates host views", err)
	}
	if slices.Contains(argv, "move-window") {
		t.Errorf("argv = %q", argv)
	}
}

func TestPlanHideInvalidHost(t *testing.T) {
	f := newFakeTmux(t)
	_, err := planHide("bad host", viewHub, viewHold, nil)
	if !errors.Is(err, ErrInvalidHost) {
		t.Fatalf("planHide = %v, want ErrInvalidHost", err)
	}
	if len(f.log()) != 0 {
		t.Fatalf("log = %q", f.log())
	}
}

func TestViewHideWritesMarkedSet(t *testing.T) {
	v := newViewFix(t)
	v.active = "lab"
	v.rows = []viewRow{
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
		{SessionID: viewHub, WindowID: "@6", BridgeHost: "box", BridgeScope: "stamp"},
		{SessionID: viewHub, WindowID: "@3", BridgeHost: ""},
		{SessionID: viewHub, WindowID: "@4", BridgeHost: "lab", BridgeScope: "stamp", Omni: "1"},
		{SessionID: viewHub, WindowID: "@2", BridgeHost: "lab", BridgeScope: "stamp"},
	}
	if code := v.run("toggle"); code != 0 {
		t.Fatalf("toggle = %d, stderr %q", code, v.stderr.String())
	}
	if v.marked != "local box" {
		t.Errorf("@og_view_hosts = %q, want %q", v.marked, "local box")
	}
	if got := moveSources(v.f); !slices.Equal(got, []string{"@2"}) {
		t.Errorf("move sources = %q, want [@2]", got)
	}
	if v.row("@1").SessionID != viewHub || v.row("@4").SessionID != viewHub || v.row("@3").SessionID != viewHub {
		t.Errorf("rows = %+v", v.rows)
	}
}

func TestViewHideCreatesHold(t *testing.T) {
	v := newViewFix(t)
	v.hold = ""
	v.active = "lab"
	v.rows = []viewRow{
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
		{SessionID: viewHub, WindowID: "@2", BridgeHost: "lab", BridgeScope: "stamp"},
	}
	if code := v.run("toggle"); code != 0 {
		t.Fatalf("toggle = %d, stderr %q", code, v.stderr.String())
	}
	if v.f.count("tmux", "new-session") != 1 {
		t.Fatalf("new-session calls = %d, log %q", v.f.count("tmux", "new-session"), v.f.log())
	}
	var blob strings.Builder
	for _, c := range v.f.log() {
		blob.WriteString(strings.Join(c.Argv, "\x00"))
	}
	log := blob.String()
	for _, needle := range []string{"@og_project_hold", "@og_hold_hub", "@og_hold_anchor"} {
		if !strings.Contains(log, needle) {
			t.Errorf("log missing %s: %q", needle, v.f.log())
		}
	}
	if v.row("@2").SessionID != viewHold {
		t.Errorf("@2 = %+v, want session %s", v.row("@2"), viewHold)
	}
}

func TestViewHideCreatesHoldOnLookupError(t *testing.T) {
	v := newViewFix(t)
	v.lookupErr = true
	v.hold = ""
	v.active = "lab"
	v.rows = []viewRow{
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
		{SessionID: viewHub, WindowID: "@2", BridgeHost: "lab", BridgeScope: "stamp"},
	}
	if code := v.run("toggle"); code != 0 {
		t.Fatalf("toggle = %d, stderr %q", code, v.stderr.String())
	}
	if v.f.count("tmux", "new-session") != 1 {
		t.Fatalf("new-session calls = %d, log %q", v.f.count("tmux", "new-session"), v.f.log())
	}
	if v.row("@2").SessionID != viewHold {
		t.Errorf("@2 = %+v, want session %s", v.row("@2"), viewHold)
	}
}

func TestViewHideB2(t *testing.T) {
	v := newViewFix(t)
	v.active = "lab"
	v.marked = "local lab"
	v.rows = []viewRow{{SessionID: viewHub, WindowID: "@2", BridgeHost: "lab", BridgeScope: "stamp"}}
	code := v.run("toggle")
	if code != 1 || !strings.Contains(v.stderr.String(), "nothing would be left to show") {
		t.Fatalf("toggle = %d, stderr %q", code, v.stderr.String())
	}
	if v.f.count("tmux", "move-window") != 0 {
		t.Errorf("move-window ran; log %q", v.f.log())
	}
	if v.marked != "local lab" {
		t.Errorf("@og_view_hosts = %q, want unchanged", v.marked)
	}
}

func TestViewHideB3(t *testing.T) {
	v := newViewFix(t)
	v.active = "lab"
	v.rows = []viewRow{
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
		{SessionID: viewHub, WindowID: "@2", BridgeHost: "lab", BridgeScope: "stamp"},
		{SessionID: viewHub, WindowID: "@5", BridgeHost: "lab"},
	}
	code := v.run("toggle")
	if code != 1 || !strings.Contains(v.stderr.String(), "predates host views") {
		t.Fatalf("toggle = %d, stderr %q", code, v.stderr.String())
	}
	if v.f.count("tmux", "move-window") != 0 {
		t.Errorf("move-window ran; log %q", v.f.log())
	}
}

func TestViewB4aReplan(t *testing.T) {
	v := newViewFix(t)
	v.moveFail = "replan"
	v.active = "lab"
	v.rows = []viewRow{
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
		{SessionID: viewHub, WindowID: "@2", BridgeHost: "lab", BridgeScope: "stamp"},
		{SessionID: viewHub, WindowID: "@3", BridgeHost: "lab", BridgeScope: "stamp"},
	}
	if code := v.run("toggle"); code != 0 {
		t.Fatalf("toggle = %d, stderr %q", code, v.stderr.String())
	}
	if v.marked != "local" {
		t.Errorf("@og_view_hosts = %q, want local", v.marked)
	}
	if v.row("@2").SessionID != viewHold || v.row("@3").SessionID != viewHold {
		t.Errorf("rows = %+v", v.rows)
	}
	if v.f.count("tmux", "move-window") != 2 {
		t.Errorf("move-window calls = %d, log %q", v.f.count("tmux", "move-window"), v.f.log())
	}
}

func TestViewB4aExhaust(t *testing.T) {
	v := newViewFix(t)
	v.moveFail = "exhaust"
	v.active = "lab"
	v.marked = "local lab"
	v.rows = []viewRow{
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
		{SessionID: viewHub, WindowID: "@8", BridgeHost: "lab", BridgeScope: "stamp"},
	}
	code := v.run("toggle")
	if code != 1 || !strings.Contains(v.stderr.String(), "@8") {
		t.Fatalf("toggle = %d, stderr %q", code, v.stderr.String())
	}
	if v.f.count("tmux", "move-window") != 3 {
		t.Errorf("move-window calls = %d, want 3", v.f.count("tmux", "move-window"))
	}
	if !strings.Contains(v.stderr.String(), "og project view sync retries") {
		t.Errorf("stderr %q lacks the sync hint", v.stderr.String())
	}
	if v.marked != "local" {
		t.Errorf("@og_view_hosts = %q, want the desired state local", v.marked)
	}
	if v.row("@8").SessionID != viewHub {
		t.Errorf("window moved despite exhaust: %+v", v.rows)
	}
}

func TestViewCycleAndIndexDoNotHide(t *testing.T) {
	v := newViewFix(t)
	v.active = LocalHost
	v.rows = []viewRow{
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
		{SessionID: viewHub, WindowID: "@2", BridgeHost: "lab", BridgeScope: "stamp"},
	}
	if code := v.run("cycle"); code != 0 {
		t.Fatalf("cycle = %d, stderr %q", code, v.stderr.String())
	}
	if v.active != "lab" {
		t.Errorf("active = %q, want lab", v.active)
	}
	if v.f.count("tmux", "move-window") != 0 {
		t.Errorf("cycle hid a host; log %q", v.f.log())
	}

	v = newViewFix(t)
	v.active = "lab"
	v.rows = []viewRow{
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
		{SessionID: viewHub, WindowID: "@2", BridgeHost: "lab", BridgeScope: "stamp"},
	}
	if code := v.run("0"); code != 0 {
		t.Fatalf("index = %d, stderr %q", code, v.stderr.String())
	}
	if v.active != LocalHost {
		t.Errorf("active = %q, want local", v.active)
	}
	if v.f.count("tmux", "move-window") != 0 {
		t.Errorf("index hid a host; log %q", v.f.log())
	}
}

func TestViewIndexOutOfRange(t *testing.T) {
	v := newViewFix(t)
	v.active = "lab"
	v.rows = []viewRow{
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
		{SessionID: viewHub, WindowID: "@2", BridgeHost: "lab", BridgeScope: "stamp"},
	}
	code := v.run("4")
	if code != 2 || v.stderr.Len() == 0 {
		t.Fatalf("index = %d, stderr %q, want exit 2", code, v.stderr.String())
	}
	if v.f.count("tmux", "move-window") != 0 {
		t.Errorf("move-window ran; log %q", v.f.log())
	}
	if v.active != "lab" {
		t.Errorf("active = %q, want unchanged", v.active)
	}
}

func TestViewOnlyKeepsLocal(t *testing.T) {
	v := newViewFix(t)
	v.active = "lab"
	v.rows = []viewRow{
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
		{SessionID: viewHub, WindowID: "@2", BridgeHost: "lab", BridgeScope: "stamp"},
		{SessionID: viewHub, WindowID: "@6", BridgeHost: "box", BridgeScope: "stamp"},
	}
	if code := v.run("only"); code != 0 {
		t.Fatalf("only = %d, stderr %q", code, v.stderr.String())
	}
	if v.row("@1").SessionID != viewHub {
		t.Errorf("local left the hub: %+v", v.rows)
	}
	if v.row("@6").SessionID != viewHold {
		t.Errorf("box = %+v, want hold", v.row("@6"))
	}
	if v.marked != "local lab" {
		t.Errorf("@og_view_hosts = %q, want %q", v.marked, "local lab")
	}
}

func TestViewOnlyRefusesEmptyHub(t *testing.T) {
	v := newViewFix(t)
	v.active = LocalHost
	v.rows = []viewRow{
		{SessionID: viewHub, WindowID: "@2", BridgeHost: "lab", BridgeScope: "stamp"},
		{SessionID: viewHub, WindowID: "@6", BridgeHost: "box", BridgeScope: "stamp"},
	}
	code := v.run("only")
	if code != 1 || !strings.Contains(v.stderr.String(), "nothing would be left to show") {
		t.Fatalf("only = %d, stderr %q", code, v.stderr.String())
	}
	if v.f.count("tmux", "move-window") != 0 {
		t.Errorf("move-window ran; log %q", v.f.log())
	}
}

func TestViewOnlyShowThenHide(t *testing.T) {
	v := newViewFix(t)
	v.active = "lab"
	v.marked = "box"
	v.rows = []viewRow{
		{SessionID: viewHold, WindowID: "@2", BridgeHost: "lab", BridgeScope: "stamp"},
		{SessionID: viewHub, WindowID: "@6", BridgeHost: "box", BridgeScope: "stamp"},
	}
	if code := v.run("only"); code != 0 {
		t.Fatalf("only = %d, stderr %q", code, v.stderr.String())
	}
	if v.f.count("tmux", "move-window") != 2 {
		t.Fatalf("move-window calls = %d, log %q", v.f.count("tmux", "move-window"), v.f.log())
	}
	if got := moveTargets(v.f); !slices.Equal(got, []string{viewHub, viewHold}) {
		t.Errorf("move targets = %q, want hub then hold", got)
	}
	if v.row("@2").SessionID != viewHub || v.row("@6").SessionID != viewHold {
		t.Errorf("rows = %+v", v.rows)
	}
}

func TestViewNoPane(t *testing.T) {
	f := newFakeTmux(t)
	t.Setenv("TMUX_OG_PROJECTS", "")
	var stderr strings.Builder
	code := View(context.Background(), &strings.Builder{}, &stderr, f, func(string) string { return "" }, "", "toggle")
	if code != 1 || !strings.Contains(stderr.String(), "view runs inside a project hub") {
		t.Fatalf("toggle = %d, stderr %q", code, stderr.String())
	}
	if len(f.log()) != 0 {
		t.Fatalf("log = %q", f.log())
	}
}

func TestViewEmptyProject(t *testing.T) {
	v := newViewFix(t)
	v.project = ""
	v.rows = []viewRow{{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost}}
	code := v.run("toggle")
	if code != 1 || !strings.Contains(v.stderr.String(), "view runs inside a project hub") {
		t.Fatalf("toggle = %d, stderr %q", code, v.stderr.String())
	}
	if v.f.count("tmux", "move-window") != 0 {
		t.Errorf("move-window ran; log %q", v.f.log())
	}
}

func TestViewUsage(t *testing.T) {
	f := newFakeTmux(t)
	t.Setenv("TMUX_OG_PROJECTS", "")
	var stdout, stderr strings.Builder
	getenv := func(string) string { return "" }
	if code := View(context.Background(), &stdout, &stderr, f, getenv, "", "--help"); code != 0 || !strings.Contains(stdout.String(), "view") {
		t.Fatalf("help = %d, stdout %q", code, stdout.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := View(context.Background(), &stdout, &stderr, f, getenv, "", ""); code != 2 || stderr.Len() == 0 {
		t.Fatalf("missing = %d, stderr %q", code, stderr.String())
	}
	if len(f.log()) != 0 {
		t.Fatalf("log = %q", f.log())
	}
}

func TestEnsureHostVisible(t *testing.T) {
	v := newViewFix(t)
	v.marked = LocalHost
	v.rows = []viewRow{
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
		{SessionID: viewHold, WindowID: "@2", BridgeHost: "lab", BridgeScope: "stamp"},
	}
	t.Setenv("TMUX_OG_PROJECTS", "")
	err := EnsureHostVisible(context.Background(), v.f, v.getenv, v.reflow, "lab")
	if err != nil {
		t.Fatalf("EnsureHostVisible = %v", err)
	}
	if v.f.count("tmux", "select-window") != 0 {
		t.Errorf("select-window ran; log %q", v.f.log())
	}
	if got := moveTargets(v.f); !slices.Equal(got, []string{viewHub}) {
		t.Errorf("move targets = %q, want [%s]", got, viewHub)
	}
	if v.row("@2").SessionID != viewHub {
		t.Errorf("lab stayed hidden: %+v", v.rows)
	}
}

func TestEnsureInvalidHost(t *testing.T) {
	f := newFakeTmux(t)
	t.Setenv("TMUX_OG_PROJECTS", "")
	err := EnsureHostVisible(context.Background(), f, func(string) string { return "" }, "", "-bad")
	if !errors.Is(err, ErrInvalidHost) {
		t.Fatalf("EnsureHostVisible = %v, want ErrInvalidHost", err)
	}
	if len(f.log()) != 0 {
		t.Fatalf("log = %q", f.log())
	}
}

// callIndex is the position of the first logged call whose argv starts with
// prefix and contains every word in has, or -1.
func callIndex(f *fakeTmux, prefix []string, has ...string) int {
	for i, c := range f.log() {
		if !hasPrefix(c.Argv, prefix) {
			continue
		}
		ok := true
		for _, w := range has {
			if !slices.Contains(c.Argv, w) {
				ok = false
			}
		}
		if ok {
			return i
		}
	}
	return -1
}

// viewHostsWrites are the values written to @og_view_hosts, in order.
func viewHostsWrites(f *fakeTmux) []string {
	var out []string
	for _, c := range f.log() {
		if !hasPrefix(c.Argv, []string{"tmux", "set-option"}) {
			continue
		}
		if n := len(c.Argv); n >= 2 && c.Argv[n-2] == "@og_view_hosts" {
			out = append(out, c.Argv[n-1])
		}
	}
	return out
}

func TestViewShowWritesBeforeMove(t *testing.T) {
	v := newViewFix(t)
	v.active = LocalHost
	v.marked = "local"
	v.rows = []viewRow{
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
		{SessionID: viewHold, WindowID: "@2", BridgeHost: "lab", BridgeScope: "stamp"},
		{SessionID: viewHold, WindowID: "@6", BridgeHost: "box", BridgeScope: "stamp"},
	}
	if code := v.run("1"); code != 0 {
		t.Fatalf("index = %d, stderr %q", code, v.stderr.String())
	}
	w := callIndex(v.f, []string{"tmux", "set-option"}, "@og_view_hosts")
	m := callIndex(v.f, []string{"tmux", "move-window"})
	if w < 0 || m < 0 || w > m {
		t.Errorf("@og_view_hosts write at %d, first move-window at %d; log %q", w, m, v.f.log())
	}
}

func TestViewHideOrder(t *testing.T) {
	v := newViewFix(t)
	v.hold = ""
	v.active = "lab"
	v.rows = []viewRow{
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
		{SessionID: viewHub, WindowID: "@2", BridgeHost: "lab", BridgeScope: "stamp"},
	}
	if code := v.run("toggle"); code != 0 {
		t.Fatalf("toggle = %d, stderr %q", code, v.stderr.String())
	}
	n := callIndex(v.f, []string{"tmux", "new-session"})
	w := callIndex(v.f, []string{"tmux", "set-option"}, "@og_view_hosts")
	m := callIndex(v.f, []string{"tmux", "move-window"})
	if n < 0 || w < 0 || m < 0 || n >= w || w >= m {
		t.Errorf("new-session %d, @og_view_hosts write %d, move-window %d; log %q", n, w, m, v.f.log())
	}
}

func TestViewHideRefusalWritesNothing(t *testing.T) {
	v := newViewFix(t)
	v.hold = ""
	v.active = "lab"
	v.marked = "local lab"
	v.rows = []viewRow{{SessionID: viewHub, WindowID: "@2", BridgeHost: "lab", BridgeScope: "stamp"}}
	if code := v.run("toggle"); code != 1 {
		t.Fatalf("toggle = %d, stderr %q", code, v.stderr.String())
	}
	if v.f.count("tmux", "new-session") != 0 || len(viewHostsWrites(v.f)) != 0 {
		t.Errorf("a refused hide created or wrote state; log %q", v.f.log())
	}
}

func TestViewAllMarkedWritesEmpty(t *testing.T) {
	v := newViewFix(t)
	v.active = LocalHost
	v.marked = "local"
	v.rows = []viewRow{
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
		{SessionID: viewHold, WindowID: "@2", BridgeHost: "lab", BridgeScope: "stamp"},
	}
	if code := v.run("1"); code != 0 {
		t.Fatalf("index = %d, stderr %q", code, v.stderr.String())
	}
	if got := viewHostsWrites(v.f); !slices.Equal(got, []string{""}) {
		t.Errorf("@og_view_hosts writes = %q, want one empty write", got)
	}
}

func TestViewExhaustKeepsDesired(t *testing.T) {
	v := newViewFix(t)
	v.moveFail = "exhaust"
	v.active = "lab"
	v.marked = "local lab"
	v.rows = []viewRow{
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
		{SessionID: viewHub, WindowID: "@8", BridgeHost: "lab", BridgeScope: "stamp"},
	}
	code := v.run("toggle")
	if code != 1 || !strings.Contains(v.stderr.String(), "@8") ||
		!strings.Contains(v.stderr.String(), "og project view sync retries") {
		t.Fatalf("toggle = %d, stderr %q", code, v.stderr.String())
	}
	if got := viewHostsWrites(v.f); !slices.Equal(got, []string{"local"}) {
		t.Errorf("@og_view_hosts writes = %q, want [local] and no rollback", got)
	}
}

func TestViewOnlyWritesFirst(t *testing.T) {
	v := newViewFix(t)
	v.active = "lab"
	v.rows = []viewRow{
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
		{SessionID: viewHub, WindowID: "@2", BridgeHost: "lab", BridgeScope: "stamp"},
		{SessionID: viewHub, WindowID: "@6", BridgeHost: "box", BridgeScope: "stamp"},
	}
	if code := v.run("only"); code != 0 {
		t.Fatalf("only = %d, stderr %q", code, v.stderr.String())
	}
	w := callIndex(v.f, []string{"tmux", "set-option"}, "@og_view_hosts")
	m := callIndex(v.f, []string{"tmux", "move-window"})
	if w < 0 || m < 0 || w > m {
		t.Errorf("@og_view_hosts write at %d, first move-window at %d; log %q", w, m, v.f.log())
	}
	if got := viewHostsWrites(v.f); !slices.Equal(got, []string{"local lab"}) {
		t.Errorf("@og_view_hosts writes = %q, want the final set once", got)
	}
}

func (v *viewFix) holdAnchors() []string {
	var out []string
	for _, r := range v.rows {
		if r.HoldAnchor != "" {
			out = append(out, r.WindowID)
		}
	}
	return out
}

func TestEnsureHoldAdoptsByName(t *testing.T) {
	v := newViewFix(t)
	v.hold = "$5"
	v.holdGone = true
	v.lookup = viewHold + "|" + viewKey
	v.active = "lab"
	v.names["@50"] = "hold"
	v.rows = []viewRow{
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
		{SessionID: viewHub, WindowID: "@2", BridgeHost: "lab", BridgeScope: "stamp"},
		{SessionID: viewHold, WindowID: "@50"},
	}
	if code := v.run("toggle"); code != 0 {
		t.Fatalf("toggle = %d, stderr %q", code, v.stderr.String())
	}
	if n := v.f.count("tmux", "new-session") + v.f.count("tmux", "new-window"); n != 0 {
		t.Errorf("adoption created %d sessions or windows; log %q", n, v.f.log())
	}
	for _, opt := range []string{"@og_project_hold", "@og_hold_hub", "@og_hold_id"} {
		if callIndex(v.f, []string{"tmux", "set-option"}, opt) < 0 {
			t.Errorf("%s not written; log %q", opt, v.f.log())
		}
	}
	if v.hold != viewHold {
		t.Errorf("@og_hold_id = %q, want %q", v.hold, viewHold)
	}
	if got := v.holdAnchors(); !slices.Equal(got, []string{"@50"}) {
		t.Errorf("anchors = %q, want the hold-named window @50", got)
	}
	if v.row("@2").SessionID != viewHold {
		t.Errorf("@2 = %+v, want session %s", v.row("@2"), viewHold)
	}
	if callIndex(v.f, []string{"tmux", "display-message", "-p", "-t", "=" + HoldName(viewKey) + ":"}) < 0 {
		t.Errorf("lookup did not use the exact = prefix; log %q", v.f.log())
	}
}

func TestEnsureHoldAdoptAnchorNotMirror(t *testing.T) {
	v := newViewFix(t)
	v.hold = "$5"
	v.holdGone = true
	v.lookup = viewHold + "|"
	v.active = "lab"
	v.names["@60"] = "x"
	v.rows = []viewRow{
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
		{SessionID: viewHub, WindowID: "@2", BridgeHost: "lab", BridgeScope: "stamp"},
		{SessionID: viewHold, WindowID: "@60", BridgeHost: "lab", BridgeScope: "stamp"},
	}
	if code := v.run("toggle"); code != 0 {
		t.Fatalf("toggle = %d, stderr %q", code, v.stderr.String())
	}
	if v.f.count("tmux", "new-session") != 0 || v.f.count("tmux", "new-window") != 1 {
		t.Fatalf("want one new-window and no new-session; log %q", v.f.log())
	}
	i := callIndex(v.f, []string{"tmux", "new-window"}, "tail", "/dev/null", "hold", viewHold+":")
	if i < 0 {
		t.Errorf("new-window argv wrong; log %q", v.f.log())
	}
	if got := v.holdAnchors(); !slices.Equal(got, []string{"@91"}) {
		t.Errorf("anchors = %q, want only the new hold window @91", got)
	}
}

func TestEnsureHoldRefusesOtherKey(t *testing.T) {
	v := newViewFix(t)
	v.hold = "$5"
	v.holdGone = true
	v.lookup = viewHold + "|github.com/other/repo"
	v.active = "lab"
	v.marked = "local lab"
	v.rows = []viewRow{
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
		{SessionID: viewHub, WindowID: "@2", BridgeHost: "lab", BridgeScope: "stamp"},
	}
	code := v.run("toggle")
	if code != 1 || !strings.Contains(v.stderr.String(), HoldName(viewKey)+": belongs to another project") {
		t.Fatalf("toggle = %d, stderr %q", code, v.stderr.String())
	}
	if v.f.count("tmux", "move-window") != 0 || v.f.count("tmux", "new-session") != 0 || len(viewHostsWrites(v.f)) != 0 {
		t.Errorf("refusal still acted; log %q", v.f.log())
	}
}

func TestViewSyncHidesStragglers(t *testing.T) {
	v := newViewFix(t)
	v.marked = "local h2"
	v.rows = []viewRow{
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
		{SessionID: viewHub, WindowID: "@2", BridgeHost: "h1", BridgeScope: "stamp"},
		{SessionID: viewHub, WindowID: "@3", BridgeHost: "h2", BridgeScope: "stamp"},
	}
	if code := v.run("sync"); code != 0 {
		t.Fatalf("sync = %d, stderr %q", code, v.stderr.String())
	}
	if got := moveSources(v.f); !slices.Equal(got, []string{"@2"}) {
		t.Errorf("move sources = %q, want [@2]", got)
	}
	if v.row("@2").SessionID != viewHold || v.row("@3").SessionID != viewHub {
		t.Errorf("rows = %+v", v.rows)
	}
	if got := viewHostsWrites(v.f); len(got) != 0 {
		t.Errorf("sync wrote @og_view_hosts: %q", got)
	}
}

func TestViewSyncShowsFromHoldOnly(t *testing.T) {
	v := newViewFix(t)
	v.marked = "local h2"
	v.rows = []viewRow{
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
		{SessionID: viewHold, WindowID: "@4", BridgeHost: "h2", BridgeScope: "stamp"},
		{SessionID: "$3", WindowID: "@5", BridgeHost: "h2", BridgeScope: "stamp"},
	}
	if code := v.run("sync"); code != 0 {
		t.Fatalf("sync = %d, stderr %q", code, v.stderr.String())
	}
	if got := moveSources(v.f); !slices.Equal(got, []string{"@4"}) {
		t.Errorf("move sources = %q, want [@4]", got)
	}
	if v.row("@4").SessionID != viewHub || v.row("@5").SessionID != "$3" {
		t.Errorf("rows = %+v", v.rows)
	}
	if got := viewHostsWrites(v.f); len(got) != 0 {
		t.Errorf("sync wrote @og_view_hosts: %q", got)
	}
}

func TestViewSyncRecreatesHold(t *testing.T) {
	v := newViewFix(t)
	v.hold = "$5"
	v.holdGone = true
	v.marked = "local"
	v.rows = []viewRow{
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
		{SessionID: viewHub, WindowID: "@2", BridgeHost: "h1", BridgeScope: "stamp"},
	}
	if code := v.run("sync"); code != 0 {
		t.Fatalf("sync = %d, stderr %q", code, v.stderr.String())
	}
	if v.f.count("tmux", "new-session") != 1 {
		t.Errorf("new-session calls = %d, log %q", v.f.count("tmux", "new-session"), v.f.log())
	}
	if v.hold != viewHold {
		t.Errorf("@og_hold_id = %q, want %q", v.hold, viewHold)
	}
	n := callIndex(v.f, []string{"tmux", "new-session"})
	m := callIndex(v.f, []string{"tmux", "move-window"})
	if n < 0 || m < 0 || n > m || v.row("@2").SessionID != viewHold {
		t.Errorf("new-session %d, move-window %d, rows %+v", n, m, v.rows)
	}
}

// hubLoads are the targets of the view-state display-message calls.
func hubLoads(f *fakeTmux) []string {
	var out []string
	for _, c := range f.log() {
		if hasPrefix(c.Argv, []string{"tmux", "display-message"}) && c.Argv[len(c.Argv)-1] == viewHubFormat {
			out = append(out, argvFlag(c.Argv, "-t"))
		}
	}
	return out
}

func TestViewLoadsHubByID(t *testing.T) {
	v := newViewFix(t)
	v.marked = "local h1"
	v.active = "h1"
	v.rows = []viewRow{
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
		{SessionID: viewHub, WindowID: "@2", BridgeHost: "h1", BridgeScope: "stamp"},
	}
	if code := v.run("toggle"); code != 0 {
		t.Fatalf("toggle = %d, stderr %q", code, v.stderr.String())
	}
	if got := hubLoads(v.f); !slices.Equal(got, []string{viewHub}) {
		t.Errorf("hub loads = %q, want [%s]", got, viewHub)
	}
	if i := callIndex(v.f, []string{"tmux", "display-message", "-p", "-t", viewPane}); i != 0 {
		t.Errorf("pane-to-hub call at %d, want first; log %q", i, v.f.log())
	}
}

func TestViewSyncPaneMovedToHold(t *testing.T) {
	v := newViewFix(t)
	v.pane = viewHold + "|" + viewKey + "|" + viewHub
	v.marked = "local h2"
	v.rows = []viewRow{
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
		{SessionID: viewHold, WindowID: "@2", BridgeHost: "h1", BridgeScope: "stamp"},
		{SessionID: viewHub, WindowID: "@3", BridgeHost: "h2", BridgeScope: "stamp"},
	}
	if code := v.run("sync"); code != 0 {
		t.Fatalf("sync = %d, stderr %q", code, v.stderr.String())
	}
	if got := hubLoads(v.f); !slices.Equal(got, []string{viewHub}) {
		t.Errorf("hub loads = %q, want [%s]", got, viewHub)
	}
	if v.f.count("tmux", "move-window") != 0 || v.f.count("tmux", "set-option") != 0 || v.f.count("tmux", "new-session") != 0 {
		t.Errorf("nothing to move, yet acted; log %q", v.f.log())
	}
}

func TestViewHoldPaneWithoutHub(t *testing.T) {
	v := newViewFix(t)
	v.pane = viewHold + "|" + viewKey + "|"
	if code := v.run("sync"); code != 1 || !strings.Contains(v.stderr.String(), "view runs inside a project hub") {
		t.Fatalf("sync = %d, stderr %q", code, v.stderr.String())
	}
	if got := hubLoads(v.f); len(got) != 0 {
		t.Errorf("hub loads = %q, want none", got)
	}
}

func (v *viewFix) useLock() string {
	dir := v.t.TempDir()
	v.tmux = dir + "/default,123,4"
	return filepath.Join(dir, "og-view-default-7.lock")
}

func TestViewReadsStateUnderLock(t *testing.T) {
	v := newViewFix(t)
	path := v.useLock()
	v.marked = "local h1"
	v.active = "h1"
	v.rows = []viewRow{
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
		{SessionID: viewHub, WindowID: "@2", BridgeHost: "h1", BridgeScope: "stamp"},
	}
	held := false
	v.onHub = func() {
		_, err := AcquireLock(context.Background(), path, 0, time.Millisecond)
		held = errors.Is(err, ErrLockTimeout)
	}
	if code := v.run("toggle"); code != 0 {
		t.Fatalf("toggle = %d, stderr %q", code, v.stderr.String())
	}
	if !held {
		t.Error("hub state read without the view lock held")
	}
	l, err := AcquireLock(context.Background(), path, 0, time.Millisecond)
	if err != nil {
		t.Fatalf("view lock not released: %v", err)
	}
	_ = l.Release()
}

func TestViewBusy(t *testing.T) {
	v := newViewFix(t)
	path := v.useLock()
	wait := viewLockWait
	viewLockWait = 100 * time.Millisecond
	t.Cleanup(func() { viewLockWait = wait })
	l, err := AcquireLock(context.Background(), path, 0, time.Millisecond)
	if err != nil {
		t.Fatalf("hold the lock: %v", err)
	}
	defer func() { _ = l.Release() }()
	if code := v.run("toggle"); code != 1 || strings.TrimSpace(v.stderr.String()) != "og project: view busy" {
		t.Fatalf("toggle = %d, stderr %q", code, v.stderr.String())
	}
	t.Setenv("TMUX_OG_PROJECTS", "")
	if err := EnsureHostVisible(context.Background(), v.f, v.getenv, v.reflow, "lab"); err == nil || err.Error() != "og project: view busy" {
		t.Fatalf("EnsureHostVisible = %v, want view busy", err)
	}
	if got := hubLoads(v.f); len(got) != 0 {
		t.Errorf("hub loaded while busy: %q", got)
	}
	if v.f.count("tmux", "set-option") != 0 || v.f.count("tmux", "move-window") != 0 {
		t.Errorf("busy run acted; log %q", v.f.log())
	}
}

func TestViewHelpTakesNoLock(t *testing.T) {
	v := newViewFix(t)
	path := v.useLock()
	for _, arg := range []string{"--help", "", "bogus"} {
		v.run(arg)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("lock file after help/usage: %v", err)
	}
	if len(v.f.log()) != 0 {
		t.Errorf("log = %q", v.f.log())
	}
}

func TestViewSyncConcurrentRecreatesHoldOnce(t *testing.T) {
	v := newViewFix(t)
	v.useLock()
	v.hold = "$5"
	v.holdGone = true
	v.marked = "local"
	v.rows = []viewRow{
		{SessionID: viewHub, WindowID: "@1", BridgeHost: LocalHost},
		{SessionID: viewHub, WindowID: "@2", BridgeHost: "h1", BridgeScope: "stamp"},
		{SessionID: viewHub, WindowID: "@3", BridgeHost: "h1", BridgeScope: "stamp"},
	}
	t.Setenv("TMUX_OG_PROJECTS", "")
	codes := make(chan int, 2)
	for range 2 {
		go func() {
			codes <- View(context.Background(), io.Discard, io.Discard, v.f, v.getenv, v.reflow, "sync")
		}()
	}
	for range 2 {
		if code := <-codes; code != 0 {
			t.Errorf("sync = %d", code)
		}
	}
	if n := v.f.count("tmux", "new-session"); n != 1 {
		t.Errorf("new-session calls = %d, want 1; log %q", n, v.f.log())
	}
	if v.row("@2").SessionID != viewHold || v.row("@3").SessionID != viewHold {
		t.Errorf("rows = %+v", v.rows)
	}
}
