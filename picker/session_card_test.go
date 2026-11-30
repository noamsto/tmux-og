package main

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/tmux-og/picker/probekit"
)

func cardWin(idx int, name string, mod func(*windowData)) cardWindow {
	w := windowData{session: "proj", index: idx, name: name, procs: []string{"nvim"}, branch: "main"}
	if mod != nil {
		mod(&w)
	}
	return cardWindow{w: w, activity: 1000 - 17*60 + 60}
}

func renderTestCard(c sessionCard, width int) []string {
	c.name = "proj"
	return strings.Split(stripANSI(renderSessionCard(c, nil, "dark", width, 1060)), "\n")
}

func assertNoWiderThan(t *testing.T, lines []string, width int) {
	t.Helper()
	for _, l := range lines {
		if w := visibleWidth(l); w > width {
			t.Errorf("line is %d cells, width %d: %q", w, width, l)
		}
	}
}

func TestSessionCardAlignsColumnsAcrossWideGlyphs(t *testing.T) {
	c := sessionCard{windows: []cardWindow{
		cardWin(1, "editor", nil),
		cardWin(2, "日本語ウィンドウ", func(w *windowData) { w.branch = "feat/412-pin"; w.prPlain = " # #418" }),
		cardWin(3, "logs", func(w *windowData) { w.procs = []string{"nvim", "claude"}; w.branch = "fix/logs" }),
	}}
	lines := renderTestCard(c, 100)
	var rows []string
	for _, l := range lines {
		if strings.HasSuffix(strings.TrimRight(l, " "), "17m") {
			rows = append(rows, l)
		}
	}
	if len(rows) < 3 {
		t.Fatalf("expected 3 window rows, got %q", lines)
	}
	// The age column right-aligns: every row ends at the same cell.
	end := visibleWidth(strings.TrimRight(rows[0], " "))
	for _, r := range rows {
		if got := visibleWidth(strings.TrimRight(r, " ")); got != end {
			t.Errorf("row ends at %d, want %d: %q", got, end, r)
		}
	}
	assertNoWiderThan(t, lines, 100)
}

func TestSessionCardNeverExceedsNarrowWidth(t *testing.T) {
	c := sessionCard{
		path: "/very/long/path/that/keeps/going/and/going",
		windows: []cardWindow{
			cardWin(1, "a-rather-long-window-name", func(w *windowData) {
				w.branch = "feat/412-a-rather-long-branch-name"
				w.labelID = "gh #412"
				w.prPlain = " # #418"
			}),
			cardWin(2, "x", func(w *windowData) { w.agent = agentCounts{waiting: 1} }),
		},
	}
	for _, width := range []int{12, 24, 40, 60} {
		assertNoWiderThan(t, renderTestCard(c, width), width)
	}
}

func TestSessionCardSingleWindowHasNoActiveMarker(t *testing.T) {
	c := sessionCard{windows: []cardWindow{cardWin(1, "solo", func(w *windowData) { w.active = true })}}
	out := strings.Join(renderTestCard(c, 80), "\n")
	if strings.Contains(out, "▸") {
		t.Errorf("a one-window session marks nothing active: %q", out)
	}
	if !strings.Contains(out, "1 window") || strings.Contains(out, "1 windows") {
		t.Errorf("header must say 1 window: %q", out)
	}
}

func TestSessionCardMirrorRowUsesBridgeLabels(t *testing.T) {
	c := sessionCard{windows: []cardWindow{
		cardWin(1, "mirror", func(w *windowData) {
			w.bridgeWin = true
			w.branch = ""
			w.bridgeName = "remote-issue"
			w.procs = []string{"btop"}
		}),
	}}
	out := strings.Join(renderTestCard(c, 80), "\n")
	if !strings.Contains(out, "remote-issue") {
		t.Errorf("mirror row should show the bridge name: %q", out)
	}
}

func TestSessionCardBlockedAgentGetsDetailLine(t *testing.T) {
	cw := cardWin(2, "dispatcher", func(w *windowData) { w.agent = agentCounts{waiting: 1} })
	cw.detail = "Waiting · nix build"
	c := sessionCard{windows: []cardWindow{cardWin(1, "main", nil), cw}}
	lines := renderTestCard(c, 80)
	i := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, "dispatcher") })
	if i < 0 || i+1 >= len(lines) || !strings.Contains(lines[i+1], "Waiting · nix build") {
		t.Fatalf("detail line must follow its window row: %q", lines)
	}
	if strings.Index(lines[i+1], "Waiting") <= strings.Index(lines[i], "dispatcher") {
		t.Errorf("detail should be indented under the row: %q", lines[i:i+2])
	}
}

func TestSessionCardSanitizesHostileText(t *testing.T) {
	hostile := "evil\x1b]52;c;AAAA\x07\x1b[2J\u009bname"
	cw := cardWin(1, hostile, func(w *windowData) {
		w.branch = hostile
		w.labelID = hostile
		w.bridgeHost = hostile
	})
	cw.detail = hostile
	c := sessionCard{path: hostile, windows: []cardWindow{cw}}
	out := renderSessionCard(c, nil, "dark", 80, 1060)
	for _, bad := range []string{"\x1b]", "\x1b[2J", "\u009b", "\x07"} {
		if strings.Contains(out, bad) {
			t.Errorf("output carries %q: %q", bad, out)
		}
	}
}

func TestSessionCardHasNoActivePaneBlock(t *testing.T) {
	c := sessionCard{windows: []cardWindow{cardWin(1, "w", nil)}}
	out := strings.Join(renderTestCard(c, 80), "\n")
	if strings.Contains(out, "active pane") {
		t.Errorf("card must not carry an active pane capture: %q", out)
	}
	if argv := sessionCardArgv("proj", testSep); slices.Contains(argv, "capture-pane") {
		t.Errorf("card argv must not capture a pane: %v", argv)
	}
}

func TestSessionCardZeroWidthRendersNothing(t *testing.T) {
	if got := renderSessionCard(sessionCard{}, nil, "dark", 0, 0); got != "" {
		t.Errorf("zero width must render nothing, got %q", got)
	}
}

func cardRow(sess string, idx int, name, pane string, extra ...string) string {
	f := make([]string, 38)
	f[0], f[1], f[2], f[3], f[4], f[5] = sess, strconv.Itoa(idx), name, "0", "zsh", "1"
	f[37] = "@1"
	if len(extra) == 0 {
		extra = []string{""}
	}
	return strings.Join(append(f, append([]string{"1000", pane}, extra...)...), "|")
}

func TestParseSessionCardDropsRowsWithStrayPipes(t *testing.T) {
	good := cardRow("proj", 1, "good", "%1")
	bad := strings.Replace(cardRow("proj", 2, "bad", "%2"), "|bad|", "|ba|d|", 1)
	out := "\n" + good + "\n" + bad + "\n" + testSep + "\n/home/x"
	card, panes, ok := parseSessionCard(out[1:], testSep)
	if !ok || len(card.windows) != 1 || card.windows[0].w.name != "good" {
		t.Fatalf("only the intact row survives: ok=%v card=%+v", ok, card)
	}
	if card.path != "/home/x" {
		t.Errorf("path = %q", card.path)
	}
	if _, ok := panes["1"]; !ok || len(panes) != 1 {
		t.Errorf("pane map = %v", panes)
	}
}

func TestSessionCardArgvIsOneInvocation(t *testing.T) {
	argv := sessionCardArgv("proj", testSep)
	count := func(cmd string) int {
		n := 0
		for i, a := range argv {
			if a == cmd && (i == 0 || argv[i-1] == ";") {
				n++
			}
		}
		return n
	}
	if count("list-panes") != 1 || count("capture-pane") != 0 {
		t.Errorf("want one list-panes and no capture-pane: %v", argv)
	}
	if !slices.Contains(argv, "=proj:") || !slices.Contains(argv, notModalFilter) {
		t.Errorf("session must be addressed exactly and modal panes filtered: %v", argv)
	}
}

func TestLoadPreviewRoutesSessionRowsThroughOneTmuxCall(t *testing.T) {
	t.Setenv("TMUX_PANE", "")
	origRun, origCap := cardRun, previewCapture
	t.Cleanup(func() { cardRun, previewCapture = origRun, origCap })
	var calls [][]string
	cardRun = func(argv []string) ([]byte, error) {
		calls = append(calls, argv)
		sep := argv[slices.IndexFunc(argv, func(a string) bool { return strings.HasPrefix(a, "@@og-card-") })]
		return []byte("\n" + cardRow("proj", 1, "w", "%1") + "\n" + sep + "\n/p"), nil
	}
	captures := 0
	previewCapture = func(string) ([]byte, error) { captures++; return []byte("plain"), nil }

	m := sessionPreviewModel("proj")
	msg := m.loadPreviewCmd()()
	pm, ok := msg.(previewMsg)
	if !ok || !strings.Contains(stripANSI(pm.content), "1 window") || !pm.scrollTop {
		t.Fatalf("session row should preview as a card: %#v", msg)
	}
	if strings.Contains(pm.content, "active pane") {
		t.Errorf("card must not carry an active pane block: %q", pm.content)
	}
	if len(calls) == 1 && !slices.Contains(calls[0], "=proj:") {
		t.Errorf("roster must target =proj: %v", calls[0])
	}
	if len(calls) != 1 || captures != 0 {
		t.Errorf("one tmux call, no separate capture: calls=%d captures=%d", len(calls), captures)
	}

	// A failed chain falls back to the plain capture.
	cardRun = func([]string) ([]byte, error) { return nil, errors.New("boom") }
	msg = m.loadPreviewCmd()()
	if pm, ok := msg.(previewMsg); !ok || !strings.Contains(pm.content, "plain") {
		t.Errorf("fallback should be the plain capture: %#v", msg)
	}

	// Window mode keeps the plain capture and never issues the card call.
	calls = nil
	m.windowMode = true
	m.loadPreviewCmd()()
	if len(calls) != 0 {
		t.Errorf("window mode must not build a card: %v", calls)
	}
}

func sessionPreviewModel(sess string) tuiModel {
	m := newPickerModel(false, false, false, map[string]string{}, "dark",
		[]listItem{{target: sess, session: sess}}, "")
	m.showPreview = true
	m.width, m.height = 100, 40
	m.cursor = m.firstSelectable(0)
	return m
}

const testSep = "@@og-card-test@@"

func TestParseSessionCardIgnoresForgedSeparatorInPath(t *testing.T) {
	good := cardRow("proj", 1, "good", "%1")
	// A pane path that embeds a guessed separator (the real one is per-call and
	// unpredictable) and an escape sequence: the newlines break the row's field
	// count, so the row is dropped and cannot move the sections.
	guess := "@@og-card-guess@@"
	evil := strings.Replace(cardRow("proj", 2, "evil", "%2"), "|zsh|", "|zsh|x\n"+guess+"\nA\n"+guess+"\n\x1b[2J|", 1)
	out := good + "\n" + evil + "\n" + testSep + "\n/p"
	card, _, ok := parseSessionCard(out, testSep)
	if !ok || len(card.windows) != 1 || card.path != "/p" {
		t.Errorf("forged separator must not move sections: ok=%v path=%q windows=%d", ok, card.path, len(card.windows))
	}
}

func TestParseSessionCardDropsRowsWithEscapes(t *testing.T) {
	good := cardRow("proj", 1, "good", "%1")
	esc := cardRow("proj", 2, "bad\x1b[2Jname", "%2")
	if n := len(strings.Split(esc, "|")); n != cardRowFields {
		t.Fatalf("fixture must keep the field count, got %d", n)
	}
	out := good + "\n" + esc + "\n" + testSep + "\n/p"
	card, _, ok := parseSessionCard(out, testSep)
	if !ok || len(card.windows) != 1 || card.windows[0].w.name != "good" {
		t.Errorf("an escape-bearing row is dropped, its sibling kept: ok=%v %+v", ok, card.windows)
	}
}

func TestCardSepIsUniquePerCall(t *testing.T) {
	if a, b := newCardSep(), newCardSep(); a == b {
		t.Errorf("separator repeats: %q", a)
	}
}

func TestAttachCardAgentsPicksLowestBlockedPaneAndReadsTask(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("CLAUDE_STATUS_DIR", dir)
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{"panes", "tasks"} {
		if err := os.Mkdir(filepath.Join(dir, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	now := strconv.FormatInt(time.Now().Unix(), 10)
	write := func(rel, body string) {
		if err := os.WriteFile(filepath.Join(dir, rel), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"7", "3"} {
		write("panes/"+id, "state=waiting\nsession=proj\ntimestamp="+now+"\n")
	}
	write("panes/9", "state=processing\nsession=proj\ntimestamp="+now+"\n")
	write("tasks/3", "fix\x1b[2J the\n picker")
	write("tasks/7", "other task")

	windows := []cardWindow{{w: windowData{session: "proj", index: 1}}, {w: windowData{session: "proj", index: 2}}}
	panes := map[string]paneMapping{"3": {"proj", 1}, "7": {"proj", 1}, "9": {"proj", 2}}
	attachCardAgents(windows, panes)

	if got, want := windows[0].detail, "Waiting · fix the picker"; got != want {
		t.Errorf("detail = %q, want %q (lowest blocked pane id)", got, want)
	}
	if windows[1].detail != "" || windows[1].w.agent.processing != 1 {
		t.Errorf("a processing window has an agent but no detail: %+v", windows[1])
	}
}

func TestParseSessionCardMirrorPathAndActivity(t *testing.T) {
	f := strings.Split(cardRow("proj", 1, "m", "%1"), "|")
	f[19] = "1"         // @bridge_win
	f[36] = "/remote/p" // @bridge_session_path
	f[38] = "900"
	out := "\n" + strings.Join(f, "|") + "\n" + testSep + "\n/local/cwd"
	card, _, ok := parseSessionCard(out, testSep)
	if !ok || card.path != "/remote/p" || card.windows[0].activity != 900 {
		t.Errorf("mirror path/activity wrong: ok=%v %+v", ok, card)
	}
}

func TestSessionCardPlacedWindowShowsHostColumn(t *testing.T) {
	c := sessionCard{windows: []cardWindow{
		cardWin(1, "editor", nil),
		{w: cardWin(2, "日本語", func(w *windowData) { w.bridgeWin = true; w.bridgeHost = "lab"; w.bridgeName = "remote" }).w, activity: 1000 - 17*60 + 60, placed: true},
	}}
	lines := renderTestCard(c, 100)
	var rows []string
	for _, l := range lines {
		if strings.HasSuffix(strings.TrimRight(l, " "), "17m") {
			rows = append(rows, l)
		}
	}
	if len(rows) != 2 {
		t.Fatalf("expected 2 window rows, got %q", lines)
	}
	if strings.Contains(rows[0], "lab") || !strings.Contains(rows[1], "lab") {
		t.Errorf("host belongs to the placed row only: %q", rows)
	}
	// The host cell is padded for the local row, so the branch column lines up.
	col := func(r, s string) int { return visibleWidth(r[:strings.Index(r, s)]) }
	if a, b := col(rows[0], "main"), col(rows[1], "remote"); a != b {
		t.Errorf("branch column at %d vs %d: %q", a, b, rows)
	}
	end := visibleWidth(strings.TrimRight(rows[0], " "))
	if got := visibleWidth(strings.TrimRight(rows[1], " ")); got != end {
		t.Errorf("row ends at %d, want %d: %q", got, end, rows)
	}
	assertNoWiderThan(t, lines, 100)
}

func TestSessionCardWithoutPlacedWindowsIsUnchanged(t *testing.T) {
	c := sessionCard{name: "proj", path: "/p", windows: []cardWindow{
		cardWin(1, "editor", nil),
		cardWin(2, "logs", func(w *windowData) { w.branch = "fix/logs"; w.prPlain = " # #418" }),
	}}
	const want = "\x1b[38;2;203;166;247mproj\x1b[0m\x1b[38;2;166;173;200m  ·  2 windows  ·  /p\x1b[0m\x1b[0m\n\n\x1b[38;2;127;132;156m1\x1b[0m   editor \x1b[38;2;127;132;156mmain\x1b[0m            \x1b[38;2;166;173;200m17m\x1b[0m\x1b[0m\n\x1b[38;2;127;132;156m2\x1b[0m   logs   \x1b[38;2;127;132;156mfix/logs\x1b[0m \x1b[38;2;166;227;161m# \x1b[0m\x1b[38;2;166;227;161m#418\x1b[0m \x1b[38;2;166;173;200m17m\x1b[0m\x1b[0m"
	if got := renderSessionCard(c, nil, "dark", 80, 1060); got != want {
		t.Errorf("card changed:\n got %q\nwant %q", got, want)
	}
}

func TestParseSessionCardReadsPlacedFlag(t *testing.T) {
	placed := cardRow("proj", 1, "p", "%1", "1")
	local := cardRow("proj", 2, "l", "%2")
	card, _, ok := parseSessionCard("\n"[1:]+placed+"\n"+local+"\n"+testSep+"\n/x", testSep)
	if !ok || len(card.windows) != 2 || !card.windows[0].placed || card.windows[1].placed {
		t.Fatalf("placed flag wrong: ok=%v %+v", ok, card.windows)
	}
	short := strings.TrimSuffix(local, "|")
	if _, _, ok := parseSessionCard(short+"\n"+testSep+"\n/x", testSep); ok {
		t.Error("a 40-field row must fail closed")
	}
	if !strings.HasSuffix(sessionCardArgv("proj", testSep)[7], "|#{@bridge_placed}") {
		t.Errorf("argv format lacks @bridge_placed: %v", sessionCardArgv("proj", testSep))
	}
}

func TestSessionCardHostColourUsesFullName(t *testing.T) {
	const full = "workstation-01"
	cw := cardWindow{w: cardWin(1, "x", func(w *windowData) { w.bridgeWin = true; w.bridgeHost = full; w.bridgeName = "remote" }).w, activity: 1000, placed: true}
	out := renderSessionCard(sessionCard{name: "proj", windows: []cardWindow{cw}}, nil, "dark", 100, 1060)
	trunc := probekit.TruncateCells(full, 12)
	if want := hostColorFunc(nil)(full) + trunc; !strings.Contains(out, want) {
		t.Errorf("host chip must carry the colour of the full name %q: %q", want, out)
	}
}
