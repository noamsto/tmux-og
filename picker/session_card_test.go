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
	return strings.Split(stripANSI(renderSessionCard(c, nil, "dark", width, 0, 1060)), "\n")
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
	c := sessionCard{
		path:        hostile,
		gitBranch:   hostile,
		gitDirty:    hostile,
		paneContent: "ok\x1b]8;;https://evil.example\x07link\x1b]8;;\x07",
		windows:     []cardWindow{cw},
	}
	out := renderSessionCard(c, nil, "dark", 80, 0, 1060)
	for _, bad := range []string{"\x1b]", "\x1b[2J", "\u009b", "\x07"} {
		if strings.Contains(out, bad) {
			t.Errorf("output carries %q: %q", bad, out)
		}
	}
	if !strings.Contains(stripANSI(out), "oklink") {
		t.Errorf("OSC hyperlink should be stripped cleanly leaving visible text: %q", out)
	}
}

func TestSessionCardHasActivePaneBlockAndFallbacks(t *testing.T) {
	c := sessionCard{
		paneContent: "line 1\nline 2",
		windows:     []cardWindow{cardWin(1, "w", nil)},
	}
	out := strings.Join(renderTestCard(c, 80), "\n")
	if !strings.Contains(out, "Active pane (1: w)") {
		t.Errorf("card must carry active pane header: %q", out)
	}
	if !strings.Contains(out, "line 1") || !strings.Contains(out, "line 2") {
		t.Errorf("card must render pane content: %q", out)
	}
	if argv := sessionCardArgv("proj", testSep); slices.Contains(argv, "capture-pane") {
		t.Errorf("card argv must not capture a pane: %v", argv)
	}

	empty := sessionCard{paneContent: "   \n\x1b[32m  \x1b[0m", windows: []cardWindow{cardWin(1, "w", nil)}}
	if got := strings.Join(renderTestCard(empty, 80), "\n"); !strings.Contains(got, "(pane is empty)") {
		t.Errorf("empty pane should render fallback: %q", got)
	}

	errored := sessionCard{paneErr: true, windows: []cardWindow{cardWin(1, "w", nil)}}
	if got := strings.Join(renderTestCard(errored, 80), "\n"); !strings.Contains(got, "(pane capture unavailable)") {
		t.Errorf("pane error should render fallback: %q", got)
	}
}

func TestSessionCardZeroWidthRendersNothing(t *testing.T) {
	if got := renderSessionCard(sessionCard{}, nil, "dark", 0, 0, 0); got != "" {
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
	var capturedTargets []string
	previewCapture = func(target string) ([]byte, error) {
		capturedTargets = append(capturedTargets, target)
		return []byte("plain"), nil
	}

	m := sessionPreviewModel("proj")
	msg := m.loadPreviewCmd()()
	pm, ok := msg.(previewMsg)
	plain := stripANSI(pm.content)
	if !ok || !strings.Contains(plain, "1 window") || !pm.scrollTop {
		t.Fatalf("session row should preview as a card: %#v", msg)
	}
	if !strings.Contains(plain, "Window") || !strings.Contains(plain, "Active pane (1: w)") || !strings.Contains(plain, "plain") {
		t.Errorf("card must include window table and active pane content: %q", plain)
	}
	if len(calls) == 1 && !slices.Contains(calls[0], "=proj:") {
		t.Errorf("roster must target =proj: %v", calls[0])
	}
	if len(calls) != 1 || len(capturedTargets) != 1 {
		t.Errorf("one card call and one pane capture: calls=%d captures=%d", len(calls), len(capturedTargets))
	}
	if len(capturedTargets) == 1 && capturedTargets[0] != "=proj:" {
		t.Errorf("card pane capture must use exact session target =proj:, got %q", capturedTargets[0])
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
	c := sessionCard{
		name:      "proj",
		path:      "/unique/session/path/not-shown",
		attached:  2,
		gitBranch: "feat/demo",
		gitDirty:  "clean",
		windows: []cardWindow{
			cardWin(1, "editor", nil),
			cardWin(2, "logs", func(w *windowData) { w.branch = "fix/logs"; w.prPlain = " # #418" }),
		},
	}
	raw := renderSessionCard(c, nil, "dark", 90, 0, 1060)
	lines := strings.Split(stripANSI(raw), "\n")
	if len(lines) < 7 {
		t.Fatalf("expected 3-band layout, got %d lines: %q", len(lines), lines)
	}
	// Band 1: context header without path duplication.
	head := lines[0]
	for _, want := range []string{"proj", "2 windows", "local", "2 attached", "⎇ feat/demo clean"} {
		if !strings.Contains(head, want) {
			t.Errorf("header missing %q: %q", want, head)
		}
	}
	if strings.Contains(head, "/unique/session/path") || strings.Contains(stripANSI(raw), "/unique/session/path") {
		t.Errorf("card must not duplicate session path: %q", raw)
	}
	// Band 2: column header + aligned rows.
	colHdr := lines[2]
	for _, col := range []string{"#", "Window", "Running", "Branch", "PR", "Act"} {
		if !strings.Contains(colHdr, col) {
			t.Errorf("column header missing %q: %q", col, colHdr)
		}
	}
	colPos := func(line, sub string) int { return visibleWidth(line[:strings.Index(line, sub)]) }
	if a, b := colPos(colHdr, "Window"), colPos(lines[3], "editor"); a != b {
		t.Errorf("Window column misaligned: header=%d row=%d (%q vs %q)", a, b, colHdr, lines[3])
	}
	if a, b := colPos(colHdr, "Branch"), colPos(lines[3], "main"); a != b {
		t.Errorf("Branch column misaligned: header=%d row=%d (%q vs %q)", a, b, colHdr, lines[3])
	}
	if a, b := visibleWidth(strings.TrimRight(colHdr, " ")), visibleWidth(strings.TrimRight(lines[3], " ")); a != b {
		t.Errorf("Act column right-alignment mismatch: header ends at %d, row ends at %d", a, b)
	}
	// Band 3: active pane fallback.
	if !strings.Contains(lines[6], "Active pane (1: editor)") || !strings.Contains(lines[7], "(pane is empty)") {
		t.Errorf("expected active pane rule and empty fallback: %q", lines[5:])
	}
	assertNoWiderThan(t, lines, 90)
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
	out := renderSessionCard(sessionCard{name: "proj", windows: []cardWindow{cw}}, nil, "dark", 100, 0, 1060)
	trunc := probekit.TruncateCells(full, 12)
	if want := hostColorFunc(nil)(full) + trunc; !strings.Contains(out, want) {
		t.Errorf("host chip must carry the colour of the full name %q: %q", want, out)
	}
}

func TestSessionCardHeightBudgetAndLastPaneLines(t *testing.T) {
	var wins []cardWindow
	for i := 1; i <= 6; i++ {
		idx := i
		wins = append(wins, cardWin(idx, "win-"+strconv.Itoa(idx), func(w *windowData) {
			w.active = idx == 4
		}))
	}
	c := sessionCard{
		name:        "proj",
		paneContent: "oldest\nline-2\nline-3\nline-4\nlatest-prompt$",
		windows:     wins,
	}

	// height < 6 omits Band 3 and caps lines to height.
	short := strings.Split(stripANSI(renderSessionCard(c, nil, "dark", 80, 5, 1060)), "\n")
	if len(short) != 5 {
		t.Fatalf("height=5 should emit 5 lines, got %d: %q", len(short), short)
	}
	if strings.Contains(strings.Join(short, "\n"), "Active pane") {
		t.Errorf("height < 6 must omit Band 3: %q", short)
	}

	// height = 11: Band 1 (2) + col header (1) + maxRoster=(11-3)/2=4 (3 wins + "… +3 more windows")
	// + Band 3 (blank + rule + 2 last pane lines) = 11 lines.
	midRaw := renderSessionCard(c, nil, "dark", 80, 11, 1060)
	mid := strings.Split(stripANSI(midRaw), "\n")
	if len(mid) != 11 {
		t.Fatalf("height=11 should emit 11 lines, got %d: %q", len(mid), mid)
	}
	joined := strings.Join(mid, "\n")
	if !strings.Contains(joined, "… +3 more windows") {
		t.Errorf("expected capped window summary line: %q", mid)
	}
	if !strings.Contains(joined, "Active pane (4: win-4)") {
		t.Errorf("expected active window 4 in pane divider: %q", mid)
	}
	if strings.Contains(joined, "oldest") || !strings.Contains(joined, "line-4") || !strings.Contains(joined, "latest-prompt$") {
		t.Errorf("expected last 2 pane lines only: %q", mid)
	}
	if !strings.Contains(midRaw, captureBGReset+"\033[0m") {
		t.Errorf("pane lines must reset background to avoid color bleed")
	}
}

func TestSessionCardBranchRemoteHeaderVariants(t *testing.T) {
	remote := cardWin(1, "r", func(w *windowData) { w.bridgeWin = true; w.bridgeName = "rem"; w.branch = "" })
	local := cardWin(2, "l", nil)

	onlyRemote := strings.Join(renderTestCard(sessionCard{windows: []cardWindow{remote}}, 90), "\n")
	if !strings.Contains(onlyRemote, "Remote") || strings.Contains(onlyRemote, "Branch") {
		t.Errorf("all-bridge card should label column Remote: %q", onlyRemote)
	}

	mixed := strings.Join(renderTestCard(sessionCard{windows: []cardWindow{local, remote}}, 90), "\n")
	if !strings.Contains(mixed, "Branch/Remote") {
		t.Errorf("mixed card should label column Branch/Remote: %q", mixed)
	}
}

func TestLoadSessionCardSkipsGitForMirrorAndHandlesPaneError(t *testing.T) {
	t.Setenv("TMUX_PANE", "")
	clearPreviewGitCache()
	origRun, origCap, origGit := cardRun, previewCapture, gitDirtyRun
	t.Cleanup(func() {
		cardRun, previewCapture, gitDirtyRun = origRun, origCap, origGit
		clearPreviewGitCache()
	})

	gitCalls := 0
	gitDirtyRun = func(string) ([]byte, error) { gitCalls++; return nil, nil }

	f := strings.Split(cardRow("lab-proj", 1, "m", "%1"), "|")
	f[19] = "1"
	f[28] = "lab"
	f[16] = "remote-br"
	cardRun = func(argv []string) ([]byte, error) {
		sep := argv[slices.IndexFunc(argv, func(a string) bool { return strings.HasPrefix(a, "@@og-card-") })]
		return []byte("\n" + strings.Join(f, "|") + "\n" + sep + "\n0|/tmp"), nil
	}
	previewCapture = func(string) ([]byte, error) { return nil, errors.New("pane gone") }

	out, ok := loadSessionCard("lab-proj", nil, "dark", 90, 20)
	if !ok {
		t.Fatal("loadSessionCard should succeed even when previewCapture fails")
	}
	if gitCalls != 0 {
		t.Errorf("mirror session must not run gitDirtyRun, got %d calls", gitCalls)
	}
	plain := stripANSI(out)
	if !strings.Contains(plain, "lab") || !strings.Contains(plain, "(pane capture unavailable)") {
		t.Errorf("mirror card should show host and pane error fallback: %q", plain)
	}
}

func TestPlacedRemoteWindowAtIndex0KeepsLocalSession(t *testing.T) {
	t.Setenv("TMUX_PANE", "")
	clearPreviewGitCache()
	localDir := t.TempDir()
	for _, sub := range []string{".git/objects", ".git/refs/heads"} {
		if err := os.MkdirAll(filepath.Join(localDir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(localDir, ".git/HEAD"), []byte("ref: refs/heads/feat/local\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	origRun, origCap, origGit := cardRun, previewCapture, gitDirtyRun
	t.Cleanup(func() {
		cardRun, previewCapture, gitDirtyRun = origRun, origCap, origGit
		clearPreviewGitCache()
	})

	gitCalls := 0
	gitDirtyRun = func(dir string) ([]byte, error) {
		gitCalls++
		if dir != localDir {
			t.Errorf("gitDirtyRun dir = %q, want %q", dir, localDir)
		}
		return nil, nil
	}

	placed := strings.Split(cardRow("proj", 1, "remote-win", "%1", "1"), "|")
	placed[19] = "1"
	placed[28] = "lab"
	placed[16] = "remote-br"
	placed[36] = "/remote/path"
	localWin := cardRow("proj", 2, "editor", "%2")
	rawCard := strings.Join(placed, "|") + "\n" + localWin + "\n" + testSep + "\n1|" + localDir

	parsed, _, ok := parseSessionCard(rawCard, testSep)
	if !ok {
		t.Fatal("parseSessionCard failed")
	}
	if parsed.path != localDir {
		t.Errorf("parseSessionCard path = %q, want local session_path %q", parsed.path, localDir)
	}

	cardRun = func(argv []string) ([]byte, error) {
		sep := argv[slices.IndexFunc(argv, func(a string) bool { return strings.HasPrefix(a, "@@og-card-") })]
		return []byte(strings.Join(placed, "|") + "\n" + localWin + "\n" + sep + "\n1|" + localDir), nil
	}
	previewCapture = func(string) ([]byte, error) { return []byte("pane ok"), nil }

	out, ok := loadSessionCard("proj", nil, "dark", 100, 20)
	if !ok {
		t.Fatal("loadSessionCard failed")
	}
	if gitCalls != 1 {
		t.Errorf("local session with placed window at index 0 must run gitDirtyRun once, got %d", gitCalls)
	}
	lines := strings.Split(stripANSI(out), "\n")
	head := lines[0]
	if !strings.Contains(head, "local") || strings.Contains(head, "lab") {
		t.Errorf("session header should show local (not lab): %q", head)
	}
	if !strings.Contains(head, "⎇ feat/local clean") {
		t.Errorf("session header should show local git summary: %q", head)
	}
}

func TestParseSessionCardAttachedAndPipeInPath(t *testing.T) {
	out := cardRow("proj", 1, "w", "%1") + "\n" + testSep + "\n2|/home/a|b"
	card, _, ok := parseSessionCard(out, testSep)
	if !ok {
		t.Fatal("parseSessionCard failed")
	}
	if card.attached != 2 || card.path != "/home/a|b" {
		t.Errorf("got attached=%d path=%q, want attached=2 path=/home/a|b", card.attached, card.path)
	}
}

func TestSessionGitSummaryNonGitAndDirtyError(t *testing.T) {
	clearPreviewGitCache()
	origGit := gitDirtyRun
	t.Cleanup(func() {
		gitDirtyRun = origGit
		clearPreviewGitCache()
	})

	calls := 0
	gitDirtyRun = func(string) ([]byte, error) {
		calls++
		return nil, errors.New("git failed")
	}

	nonGit := t.TempDir()
	br, dirty := sessionGitSummary(nonGit)
	if br != "" || dirty != "" || calls != 0 {
		t.Errorf("non-git dir: got (%q, %q) calls=%d, want (\"\", \"\") calls=0", br, dirty, calls)
	}

	gitDir := t.TempDir()
	for _, sub := range []string{".git/objects", ".git/refs/heads"} {
		if err := os.MkdirAll(filepath.Join(gitDir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(gitDir, ".git/HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	br, dirty = sessionGitSummary(gitDir)
	if br != "main" || dirty != "" || calls != 1 {
		t.Errorf("git dir with dirty error: got (%q, %q) calls=%d, want (\"main\", \"\") calls=1", br, dirty, calls)
	}
}
