package render

import (
	"strings"
	"testing"
	"unicode/utf8"
)

// entryOf returns window idx's whole card.
func (f *sideFixture) entryOf(t *testing.T, idx int) sideEntry {
	t.Helper()
	for _, e := range f.entries(t) {
		if e.idx == idx {
			return e
		}
	}
	t.Fatalf("window %d draws no card", idx)
	return sideEntry{}
}

// A card is followed by one blank unranged row when every card, at its tallest
// (five rows) plus the gap, fits the pane (session_windows * 6 + 2 rows) and by
// none when they do not.
func TestSideStatusCardGapFollowsHeight(t *testing.T) {
	f := newSideFixture(t)
	f.crewWorker()
	for _, c := range []struct{ height, gap int }{{30, 1}, {20, 1}, {19, 0}, {10, 0}} {
		f.height(c.height)
		for _, e := range f.entries(t) {
			if e.gap != c.gap {
				t.Errorf("height %d window %d: %d gap rows, want %d", c.height, e.idx, e.gap, c.gap)
			}
		}
	}
}

// Plain three-row cards (id and icon stamps, no crew) are five rows tall, so the
// gap must stay off until the pane holds six rows per window; at 5N+2 a gap would
// overflow the list.
func TestSideStatusCardGapCountsPlainThreeRowCards(t *testing.T) {
	f := newSideFixture(t)
	for _, idx := range []string{"0", "1", "2"} {
		f.plainWindow(idx)
		f.setW(idx, "@window_label_id", "#"+idx)
		f.setW(idx, "@window_icon_display", "I")
		f.setW(idx, "@window_claude_ago", "")
	}
	for _, c := range []struct{ height, gap int }{{17, 0}, {19, 0}, {20, 1}} {
		f.height(c.height)
		total := 0
		for _, e := range f.entries(t) {
			if len(e.raw) != 5 {
				t.Fatalf("window %d draws %d rows, want a five-row card: %q", e.idx, len(e.raw), e.raw)
			}
			if e.gap != c.gap {
				t.Errorf("height %d window %d: %d gap rows, want %d", c.height, e.idx, e.gap, c.gap)
			}
			total += len(e.raw) + e.gap
		}
		if total+2 > c.height && c.height >= 20 {
			t.Errorf("height %d: list takes %d rows with pad and header", c.height, total+2)
		}
	}
}

// crewMirror makes the placed mirror (window 1) a three-row crew card.
func (f *sideFixture) crewMirror() {
	f.setW("1", "@bridge_crew_phase", "review")
	f.setW("1", "@bridge_crew_phase_step", "2/6")
	f.setW("1", "@window_icon_display", "X")
}

// The top rule carries the codename and model·tier on the left, the badge (id and
// whole PR chip) and the index on the right. When width runs out model·tier drops
// whole before the name clips, the badge is clipped (never dropped) and the index
// is never touched; every row stays one column wide.
func TestSideStatusCardBorderTruncationOrder(t *testing.T) {
	f := newSideFixture(t)
	f.crewWorker()
	f.stampChip("0", "123")
	f.height(10)
	badge := " #1999 P" + prIcon + " 123 "
	for _, c := range []struct {
		width int
		top   string
	}{
		{60, "▌┏ ember neon·std " + strings.Repeat("━", 21) + badge + "━ 0 ━┓"},
		{40, "▌┏ ember neon·std ━" + badge + "━ 0 ━┓"},
		{39, "▌┏ ember neon·std━" + badge + "━ 0 ━┓"},
		{31, "▌┏ ember ━" + badge + "━ 0 ━┓"},
		{32, "▌┏ ember ━━" + badge + "━ 0 ━┓"},
		{38, "▌┏ ember neon·std" + badge + "━ 0 ━┓"},
		{37, "▌┏ ember " + strings.Repeat("━", 7) + badge + "━ 0 ━┓"},
		{30, "▌┏ ember━" + badge + "━ 0 ━┓"},
		{29, "▌┏ ember" + badge + "━ 0 ━┓"},
		{28, "▌┏ emb…" + badge + "━ 0 ━┓"},
		{24, "▌┏━" + badge + "━ 0 ━┓"},
		{20, "▌┏ #1999 P" + prIcon + " …━ 0 ━┓"},
		{14, "▌┏ #19…━ 0 ━┓"},
	} {
		f.setWidth(c.width)
		if got := plain(f.entryOf(t, 0).raw[0]); got != c.top {
			t.Errorf("width %d top rule\n got %q\nwant %q", c.width, got, c.top)
		}
		assertFrameColumn(t, f, c.width)
	}
}

// The bottom rule carries the repo (in its repo colour) on the left and the age,
// the only timing stamp, on the right; line 1 holds the live state alone.
func TestSideStatusCardBottomRuleCarriesAge(t *testing.T) {
	f := newSideFixture(t)
	f.run("set-option", "-g", "@og_c_host_peach", "peachcol")
	f.run("set-option", "-g", "@thm_bg", "bgcol")
	f.crewWorker()
	e := f.entryOf(t, 0)
	if len(e.rows) != 2 {
		t.Fatalf("crew card draws %d content rows, want 2: %q", len(e.rows), e.rows)
	}
	bottom := e.raw[len(e.raw)-1]
	if got := plain(bottom); !strings.HasPrefix(got, "▌┗ dispatcher ━") || !strings.HasSuffix(got, " 3m ━┛") {
		t.Errorf("bottom rule = %q, want repo left and age right", got)
	}
	if !strings.Contains(bottom, "fg=peachcol,bg=bgcol]dispatcher#[fg=mauvecol") {
		t.Errorf("repo is not in its repo colour with the border style after it: %q", bottom)
	}
	if !strings.Contains(bottom, "#[fg=dimcol] 3m ") {
		t.Errorf("age is not dim: %q", bottom)
	}
	if got := plain(e.rows[0]); got != "X ●●●●◉○ review 7/7" {
		t.Errorf("line 1 = %q, want the live state alone", got)
	}
	if got := plain(e.rows[1]); got != "title0" {
		t.Errorf("line 2 = %q, want the title", got)
	}
}

// Line 1 never carries the repo, host, id, codename or model·tier.
func TestSideStatusCardLineOneHoldsOnlyState(t *testing.T) {
	f := newSideFixture(t)
	f.crewWorker()
	f.crewMirror()
	f.stampChip("0", "123")
	f.setWidth(60)
	for _, idx := range []int{0, 1} {
		line1 := plain(f.entry(t, idx)[0])
		for _, s := range []string{"dispatcher", "nix-config", "tp-g6", "#", "ember", "orion", "neon", "RMT", prIcon, "123"} {
			if strings.Contains(line1, s) {
				t.Errorf("window %d line 1 = %q, carries %q", idx, line1, s)
			}
		}
	}
}

// A host shows on the bottom rule only for a placed mirror, dim, without the
// remote icon; no border carries an icon except the badge's PR chip.
func TestSideStatusCardHostAndNoBorderIcons(t *testing.T) {
	f := newSideFixture(t)
	f.crewWorker()
	f.crewMirror()
	f.stampChip("0", "123")
	f.setW("0", "@window_icon_display", "ICONX")
	f.setWidth(60)
	rules := func(idx int) (top, bottom string) {
		e := f.entryOf(t, idx)
		return e.raw[0], e.raw[len(e.raw)-1]
	}
	_, bottom := rules(1)
	if got := plain(bottom); !strings.HasPrefix(got, " ╰ nix-config@tp-g6 ─") {
		t.Errorf("placed mirror bottom rule = %q, want repo@host", got)
	}
	if !strings.Contains(bottom, "#[fg=dimcol]@tp-g6#[") {
		t.Errorf("host is not dim and followed by the border style: %q", bottom)
	}
	for idx := range 2 {
		top, bottom := rules(idx)
		for _, s := range []string{"RMT", "ICONX", "●", "◉", "○"} {
			if strings.Contains(plain(top), s) || strings.Contains(plain(bottom), s) {
				t.Errorf("window %d border carries %q: %q %q", idx, s, plain(top), plain(bottom))
			}
		}
	}
	if top, _ := rules(0); !strings.Contains(plain(top), "P"+prIcon+" 123") {
		t.Errorf("badge lost its PR chip glyphs: %q", plain(top))
	}
	f.setW("1", "@bridge_placed", "")
	f.setW("1", "@bridge_card_host", "")
	if _, bottom := rules(1); strings.Contains(bottom, "@tp-g6") {
		t.Errorf("an unplaced mirror shows a host: %q", plain(bottom))
	}
	if _, bottom := rules(0); strings.Contains(bottom, "@") {
		t.Errorf("a local card shows a host: %q", plain(bottom))
	}
}

// The repo is clipped with an ellipsis before it is dropped, the age goes first,
// and the host is clipped (never dropped) only when it alone exceeds the room.
func TestSideStatusCardBottomRuleLastResort(t *testing.T) {
	f := newSideFixture(t)
	f.crewWorker()
	f.crewMirror()
	f.setW("0", "@crew_repo", "a-very-long-repo-name-here")
	bottom := func(idx int) string {
		e := f.entryOf(t, idx)
		return plain(e.raw[len(e.raw)-1])
	}
	for _, c := range []struct {
		width int
		idx   int
		want  string
	}{
		{24, 0, "▌┗ a-very-long-repo… ━┛"},
		{14, 0, "▌┗ a-very… ━┛"},
		{14, 1, " ╰ n…@tp-… ─╯"},
		{40, 1, " ╰ nix-config@tp-g6 " + strings.Repeat("─", 17) + "─╯"},
	} {
		f.setWidth(c.width)
		if got := bottom(c.idx); got != c.want {
			t.Errorf("width %d window %d bottom rule\n got %q\nwant %q", c.width, c.idx, got, c.want)
		}
		assertFrameColumn(t, f, c.width)
	}
	// Exactly fitting text is never clipped: the age drops before the repo
	// does, and a single spare cell beside the age is rule, not a second space.
	f.setW("0", "@crew_repo", "dispatcher")
	f.setWidth(21)
	if got, want := bottom(0), "▌┗ dispatcher━ 3m ━┛"; got != want {
		t.Errorf("width 21 bottom rule\n got %q\nwant %q", got, want)
	}
	f.setWidth(17)
	if got, want := bottom(0), "▌┗ dispatcher ━┛"; got != want {
		t.Errorf("width 17 bottom rule\n got %q\nwant %q", got, want)
	}
	f.setWidth(16)
	if got, want := bottom(0), "▌┗ dispatch… ━┛"; got != want {
		t.Errorf("width 16 bottom rule\n got %q\nwant %q", got, want)
	}
	f.setW("1", "@bridge_card_host", "a-very-long-host-name")
	for _, w := range []int{40, 24, 14} {
		f.setWidth(w)
		if got := bottom(1); !strings.Contains(got, "@") || !strings.Contains(got, "…") && w < 40 {
			t.Errorf("width %d: long host dropped or unclipped: %q", w, got)
		}
		assertFrameColumn(t, f, w)
	}
}

// Selecting a window never changes any card's height.
func TestSideStatusCardSelectionKeepsHeight(t *testing.T) {
	for _, h := range []int{10, 40} {
		f := newSideFixture(t)
		f.crewWorker()
		f.height(h)
		count := func() (n []int) {
			for _, e := range f.entries(t) {
				n = append(n, len(e.raw)+e.gap)
			}
			return n
		}
		before := count()
		for _, sel := range []string{"1", "2", "0"} {
			f.run("select-window", "-t", "side:"+sel)
			if got := count(); !equalInts(got, before) {
				t.Errorf("height %d: selecting %s changed card heights %v to %v", h, sel, before, got)
			}
		}
	}
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// A title longer than line 2 wraps onto a second row on a pane tall enough for
// every card to be five rows, and truncates with an ellipsis otherwise. The cut
// never loses a cell: a wide glyph on the boundary moves whole to the second row.
func TestSideStatusCardTitleWrap(t *testing.T) {
	f := newSideFixture(t)
	f.crewWorker()
	const wide = "界"
	titles := []string{
		" " + strings.Repeat("a", 45),
		" " + strings.Repeat("a", 32) + wide + "bcdefgh",
		" short",
	}
	for _, title := range titles {
		f.setW("0", "@window_label_rest_long", title)
		want := strings.TrimPrefix(title, " ")
		f.height(40)
		rows := f.entry(t, 0)
		if short := utf8.RuneCountInString(want) <= innerWidth-1; short {
			if len(rows) != 2 || plain(rows[1]) != want {
				t.Errorf("short title %q: rows %q", want, rows)
			}
		} else if len(rows) != 3 || plain(rows[1])+plain(rows[2]) != want {
			t.Errorf("tall pane: title %q rows %q, want it split across two rows", want, rows)
		}
		f.height(10)
		rows = f.entry(t, 0)
		if len(rows) != 2 {
			t.Errorf("short pane: title %q draws %d rows, want 2", want, len(rows))
		} else if utf8.RuneCountInString(want) > innerWidth-1 && !strings.HasSuffix(plain(rows[1]), "…") {
			t.Errorf("short pane: title %q = %q, want an ellipsis", want, plain(rows[1]))
		}
		assertFrameColumn(t, f, cfgWidth)
	}
}

// A mirror with a crew stamp keeps its repo and host off line 1; one with
// identity only is a two-row card that keeps both on line 1 and an index-only top
// rule.
func TestSideStatusCardTwoRowMirrorUnchanged(t *testing.T) {
	f := newSideFixture(t)
	f.setWidth(60)
	f.setW("1", "@bridge_crew_tier", "std")
	f.setW("1", "@window_icon_display", "ICO")
	rows := f.entry(t, 1)
	if len(rows) != 2 {
		t.Fatalf("crew mirror card draws %d rows, want 2: %q", len(rows), rows)
	}
	if got := plain(rows[0]); got != "ICO" {
		t.Errorf("crew mirror line 1 = %q, want the state alone", got)
	}
	f.setW("1", "@bridge_crew_tier", "")
	f.setW("1", "@window_icon_display", "")
	if got, want := strings.TrimSpace(plain(f.entry(t, 1)[0])), "orion nix-config RMT tp-g6 #7"; got != want {
		t.Errorf("identity-only line 1 = %q, want %q", got, want)
	}
	e := f.entryOf(t, 1)
	if len(e.rows) != 2 {
		t.Fatalf("two-row mirror card draws %d rows: %q", len(e.rows), e.rows)
	}
	if top := plain(e.raw[0]); strings.Contains(top, "orion") || strings.Contains(top, "#7") {
		t.Errorf("two-row card top rule carries identity: %q", top)
	}
}

// A wrapped title breaks at a word boundary: the first row ends on the last
// whole word that fits and the second starts at the next, so "prdash" and
// "window" are not split across rows. A word longer than a row is still cut hard,
// and a wide glyph or emoji never pushes a row past the card.
func TestSideStatusCardTitleWrapsAtWords(t *testing.T) {
	f := newSideFixture(t)
	f.crewWorker()
	f.setWidth(41)
	f.height(40)
	long := strings.Repeat("x", 40)
	for _, c := range []struct {
		title, a, b string
	}{
		{"crew-dash: polish Budget tab to prdash standard, show harness icons", "crew-dash: polish Budget tab to", "prdash standard, show harness icon…"},
		{"picker: fix mirrored-session window names and paths, drop noisy actions", "picker: fix mirrored-session", "window names and paths, drop noisy…"},
		{"alpha beta gamma delta epsilon zeta eta theta", "alpha beta gamma delta epsilon", "zeta eta theta"},
		{"alpha beta gamma delta epsilon  zeta", "alpha beta gamma delta epsilon", "zeta"},
		{"alpha beta gamma delta epsilon zeta", "alpha beta gamma delta epsilon", "zeta"},
		{"alpha beta gamma delta epsilon zeta " + long, "alpha beta gamma delta epsilon", "zeta " + strings.Repeat("x", 29) + "…"},
		{"alpha beta gamma delta epsilon 界界界界界界界界界界界界界", "alpha beta gamma delta epsilon", "界界界界界界界界界界界界界"},
		{"alpha beta gamma delta epsilon zetaeta", "alpha beta gamma delta epsilon", "zetaeta"},
		{"ab " + long + " tail", "ab " + strings.Repeat("x", 31), strings.Repeat("x", 9) + " tail"},
		{"界界界界界界界界界界 界界界界界界界界界界 界界界界界", "界界界界界界界界界界", "界界界界界界界界界界 界界界界界"},
	} {
		f.setW("0", "@window_label_rest_long", " "+c.title)
		rows := f.entry(t, 0)
		if len(rows) != 3 {
			t.Fatalf("title %q draws %d rows: %q", c.title, len(rows), rows)
		}
		if got := strings.TrimRight(plain(rows[1]), " "); got != c.a {
			t.Errorf("title %q row 1 = %q, want %q", c.title, got, c.a)
		}
		if got := strings.TrimRight(plain(rows[2]), " "); got != c.b {
			t.Errorf("title %q row 2 = %q, want %q", c.title, got, c.b)
		}
		for _, raw := range f.entryOf(t, 0).raw {
			if n := cells(plain(raw)); n != 40 {
				t.Errorf("title %q: row is %d cells, want 40: %q", c.title, n, plain(raw))
			}
		}
	}
}

// cells is the display width of s, counting East Asian wide glyphs as two.
func cells(s string) int {
	n := 0
	for _, r := range s {
		n++
		if r >= 0x2E80 && r <= 0xD7FF {
			n++
		}
	}
	return n
}
