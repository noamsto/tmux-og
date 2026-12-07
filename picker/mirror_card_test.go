package main

import (
	"slices"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// mirrorCardRow is a windowsFormat row for a mirror window: the local name is
// the launcher's cwd basename (automatic-rename residue); the remote name lives
// in @window_bridge_name (field 16), '#'-doubled by the daemon.
func mirrorCardRow(idx int, localName, bridgeName, pane string) string {
	parts := strings.Split(cardRow("super", idx, localName, pane), "|")
	parts[16] = bridgeName
	parts[19] = "1"
	parts[28] = "halo"
	return strings.Join(parts, "|")
}

func stubMirrorCard(t *testing.T, rows ...string) {
	t.Helper()
	orig := cardRun
	t.Cleanup(func() { cardRun = orig })
	cardRun = func(argv []string) ([]byte, error) {
		sep := argv[slices.IndexFunc(argv, func(a string) bool { return strings.HasPrefix(a, "@@og-card-") })]
		return []byte(strings.Join(rows, "\n") + "\n" + sep + "\n1|/launcher/nix-config"), nil
	}
}

func TestSessionCardMirrorShowsRemoteWindowNames(t *testing.T) {
	stubMirrorCard(t,
		mirrorCardRow(1, "nix-config", "dispatch: super · held queue", "%1"),
		mirrorCardRow(2, "nix-config", "feat-357-mbp-omniwm##rejects", "%2"),
	)
	out, ok := loadSessionCard("super", nil, "dark", 120, 0)
	if !ok {
		t.Fatal("loadSessionCard failed")
	}
	plain := stripANSI(out)
	for _, want := range []string{"dispatch: super · held queue", "feat-357-mbp-omniwm#rejects"} {
		if !strings.Contains(plain, want) {
			t.Errorf("mirror card lacks remote window name %q:\n%s", want, plain)
		}
	}
	if strings.Contains(plain, "nix-config") {
		t.Errorf("mirror card shows the local automatic-rename residue:\n%s", plain)
	}
	if n := strings.Count(plain, "dispatch: super · held queue"); n != 1 {
		t.Errorf("remote name must appear once (no Branch duplicate), got %d:\n%s", n, plain)
	}
}

func TestSessionCardMirrorEmptyBridgeNameFallsBackToLocalName(t *testing.T) {
	stubMirrorCard(t, mirrorCardRow(1, "reconnecting", "", "%1"))
	out, ok := loadSessionCard("super", nil, "dark", 120, 0)
	if !ok {
		t.Fatal("loadSessionCard failed")
	}
	if !strings.Contains(stripANSI(out), "reconnecting") {
		t.Errorf("empty bridge name must fall back to the window name:\n%s", out)
	}
}

func TestSessionCardNeverHasActivePane(t *testing.T) {
	stubMirrorCard(t, mirrorCardRow(1, "a", "b", "%1"))
	out, _ := loadSessionCard("super", nil, "dark", 120, 40)
	if strings.Contains(stripANSI(out), "Active pane") {
		t.Errorf("card must not carry the pane capture block:\n%s", out)
	}
}

func TestShortenPath(t *testing.T) {
	tests := []struct {
		path, home string
		remote     bool
		want       string
	}{
		{"/home/me/git/x", "/home/me", false, "~/git/x"},
		{"/home/me", "/home/me", false, "~"},
		{"/home/mex/git", "/home/me", false, "/home/mex/git"},
		{"/srv/x", "/home/me", false, "/srv/x"},
		{"/home/me/x", "", false, "/home/me/x"},
		{"/home/noams/x", "/home/me", true, "~/x"},
		{"/Users/a/x", "/home/me", true, "~/x"},
		{"/root/x", "/home/me", true, "~/x"},
		{"/home/noams", "/home/me", true, "~"},
		{"/homefoo", "/home/me", true, "/homefoo"},
		{"/home", "/home/me", true, "/home"},
		{"/srv/x", "/home/me", true, "/srv/x"},
	}
	for _, tc := range tests {
		if got := shortenPath(tc.path, tc.home, tc.remote); got != tc.want {
			t.Errorf("shortenPath(%q,%q,%v) = %q, want %q", tc.path, tc.home, tc.remote, got, tc.want)
		}
	}
}

func TestSessionListShortensMirrorPathAgainstRemoteHome(t *testing.T) {
	t.Setenv("HOME", "/home/localuser")
	snap := panesSnapshot{
		"%1|mirror|1|/launcher|100|halo|zsh|0||/home/noams/git/x|||",
		"%2|local|1|/home/localuser/git/y|100||zsh|0|||||",
	}
	items := buildSessionItems(nil, snap, nil, "dark", false, "")
	m := itemFor(items, "mirror")
	if !strings.Contains(m.plain, "~/git/x") || strings.Contains(m.plain, "/home/noams") {
		t.Errorf("mirror path not abbreviated: %q", m.plain)
	}
	l := itemFor(items, "local")
	if !strings.Contains(l.plain, "~/git/y") {
		t.Errorf("local path not abbreviated: %q", l.plain)
	}
}

func TestPreviewShrinksToCardAndListGetsTheRest(t *testing.T) {
	m := previewTestModel(100, 60)
	share := m.previewShareHeight()
	list0 := m.listHeight()
	if m.previewHeight() != share || share != 27 {
		t.Fatalf("no card: previewHeight=%d share=%d, want 27", m.previewHeight(), share)
	}
	m.previewRows = 8
	if m.previewHeight() != 8 {
		t.Errorf("previewHeight = %d, want the card's 8 rows", m.previewHeight())
	}
	if want := m.bodyHeight() - 8 - 1; m.listHeight() != want || m.listHeight() <= list0 {
		t.Errorf("listHeight = %d, want %d (> %d)", m.listHeight(), want, list0)
	}
	m.previewRows = 100
	if m.previewHeight() != share || m.listHeight() != list0 {
		t.Errorf("a tall card caps at the ratio share: preview=%d list=%d", m.previewHeight(), m.listHeight())
	}
}

func TestPreviewMsgResyncsViewportHeight(t *testing.T) {
	m := previewTestModel(100, 60)
	sized, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 60})
	m = sized.(tuiModel)
	mm, _ := m.Update(previewMsg{content: "a\nb\nc", target: m.currentTarget(), scrollTop: true, rows: 3})
	got := mm.(tuiModel)
	if got.previewRows != 3 || got.preview.Height() != 3 {
		t.Errorf("previewRows=%d viewport height=%d, want 3/3", got.previewRows, got.preview.Height())
	}
	mm, _ = got.Update(previewMsg{content: "plain", target: got.currentTarget(), rows: 0})
	got = mm.(tuiModel)
	if got.previewRows != 0 || got.preview.Height() != got.previewHeight() || got.previewHeight() != 27 {
		t.Errorf("non-card preview must restore the ratio split: rows=%d h=%d", got.previewRows, got.preview.Height())
	}
}

func TestCardDoesNotShrinkAcrossReloads(t *testing.T) {
	var rows []string
	for i := 1; i <= 8; i++ {
		rows = append(rows, cardRow("proj", i, "w"+string(rune('0'+i)), "%"+string(rune('0'+i))))
	}
	orig := cardRun
	t.Cleanup(func() { cardRun = orig })
	n := 2
	cardRun = func(argv []string) ([]byte, error) {
		sep := argv[slices.IndexFunc(argv, func(a string) bool { return strings.HasPrefix(a, "@@og-card-") })]
		return []byte(strings.Join(rows[:n], "\n") + "\n" + sep + "\n/p"), nil
	}
	m := sessionPreviewModel("proj")
	m.height = 60
	counts := make([]int, 0, 2)
	var last previewMsg
	for _, k := range []int{2, 8} {
		n = k
		pm, ok := m.loadPreviewCmd()().(previewMsg)
		if !ok {
			t.Fatal("not a previewMsg")
		}
		counts = append(counts, pm.rows)
		last = pm
		mm, _ := m.Update(pm)
		m = mm.(tuiModel)
	}
	if counts[1] <= counts[0] {
		t.Errorf("card must grow when windows are added: %v", counts)
	}
	if strings.Contains(last.content, "more window") {
		t.Errorf("grown card still truncates the roster:\n%s", last.content)
	}
}
