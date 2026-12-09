package project

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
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
	stdout, stderr                         strings.Builder
}

func newViewFix(t *testing.T) *viewFix {
	t.Helper()
	v := &viewFix{
		t: t, f: newFakeTmux(t),
		session: viewHub, project: viewKey, hold: viewHold,
	}
	v.f.on([]string{"tmux", "display-message"}, "", func(fakeCall) (string, string, error) {
		return strings.Join([]string{v.session, v.project, v.marked, v.active, v.hold}, "|") + "\n", "", nil
	})
	v.f.on([]string{"tmux", "list-windows", "-a"}, "", func(fakeCall) (string, string, error) {
		return v.listAll(), "", nil
	})
	v.f.on([]string{"tmux", "list-windows"}, "", func(c fakeCall) (string, string, error) {
		target := argvFlag(c.Argv, "-t")
		var b strings.Builder
		for _, r := range v.rows {
			if r.SessionID == target {
				b.WriteString(r.WindowID + "\n")
			}
		}
		return b.String(), "", nil
	})
	v.f.on([]string{"tmux", "has-session"}, "", func(c fakeCall) (string, string, error) {
		id := strings.TrimSuffix(c.Argv[len(c.Argv)-1], ":")
		if v.hold != "" && id == v.hold {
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
		return viewHold + "\n", "", nil
	})
	return v
}

func (v *viewFix) getenv(k string) string {
	if k == "TMUX_PANE" {
		return viewPane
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
	return View(context.Background(), &v.stdout, &v.stderr, v.f, v.getenv, arg)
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
	// First chain: the second window stays behind so the next pass replans.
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
	if v.marked != "local lab" {
		t.Errorf("@og_view_hosts = %q, want unchanged", v.marked)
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
	code := View(context.Background(), &strings.Builder{}, &stderr, f, func(string) string { return "" }, "toggle")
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
	if code := View(context.Background(), &stdout, &stderr, f, getenv, "--help"); code != 0 || !strings.Contains(stdout.String(), "view") {
		t.Fatalf("help = %d, stdout %q", code, stdout.String())
	}
	stdout.Reset()
	stderr.Reset()
	if code := View(context.Background(), &stdout, &stderr, f, getenv, ""); code != 2 || stderr.Len() == 0 {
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
	err := EnsureHostVisible(context.Background(), v.f, v.getenv, "lab")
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
	err := EnsureHostVisible(context.Background(), f, func(string) string { return "" }, "-bad")
	if !errors.Is(err, ErrInvalidHost) {
		t.Fatalf("EnsureHostVisible = %v, want ErrInvalidHost", err)
	}
	if len(f.log()) != 0 {
		t.Fatalf("log = %q", f.log())
	}
}
