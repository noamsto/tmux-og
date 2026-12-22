package render

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/noamsto/tmux-og/generator/config"
)

var (
	styleRe = regexp.MustCompile(`#\[[^\]]*\]`)
	rangeRe = regexp.MustCompile(`range=window\|(\d+)`)
)

const (
	prIcon = ""
	// nerd: nf-md-ruler (zoom marker as drawn by the bar)
	cfgWidth = 40
	// fixtureHeight is the window height of the default fixture.
	fixtureHeight = 10
	// innerWidth is the content width a card's box holds at cfgWidth.
	innerWidth = cfgWidth - 6
)

func sideCfg() *config.Config {
	return &config.Config{WindowList: config.WindowList{Placement: "side", Side: "left", Width: cfgWidth}}
}

// sideFixture is a 3-window session: 0 a local worker, 1 a placed mirror, 2 a
// local window whose @crew_name must stay hidden (no agent).
type sideFixture struct {
	run func(args ...string) string
	row string
}

func newSideFixture(t *testing.T) *sideFixture {
	t.Helper()
	dir, run := scratchTmux(t, "sidebar")
	sessDir := filepath.Join(dir, "tmux-og")
	if err := os.Mkdir(sessDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// A short pane keeps the gap row and the title wrap off (they need
	// session_windows * 6 + 2 rows; the +2 is the pad row and one spare); tests of those set a height.
	run("new-session", "-d", "-x", "80", "-y", strconv.Itoa(fixtureHeight), "-s", "side", "-c", sessDir, "-n", "SENTINELNAME")
	run("set-option", "-g", "default-size", "80x"+strconv.Itoa(fixtureHeight))
	run("new-window", "-d", "-t", "side:", "-n", "SENTINELNAME")
	run("new-window", "-d", "-t", "side:", "-n", "SENTINELNAME")
	if !strings.Contains(run("show-options", "-g"), "side-status-width") {
		t.Skip("tmux has no side-status support")
	}
	// The wrapped tmux's own config may set base-index; the rows are asserted by index.
	run("set-option", "-g", "base-index", "0")
	run("move-window", "-r", "-t", "side:")
	run("set-option", "-g", "side-status-width", strconv.Itoa(cfgWidth))
	run("set-option", "-g", "@icon_remote", "RMT")
	run("set-option", "-g", "@thm_mauve", "mauvecol")
	run("set-option", "-g", "@og_c_dim", "dimcol")
	set := func(idx, k, v string) { run("set-option", "-w", "-t", "side:"+idx, k, v) }
	for i, id := range []string{"#1999", "#7", "#12"} {
		idx := string(rune('0' + i))
		set(idx, "@window_label_id", id)
		set(idx, "@window_label_rest_long", " title"+idx)
	}
	set("0", "@crew_name", "ember")
	set("0", "@window_has_agent", "1")
	set("0", "@crew_repo", "dispatcher")
	set("1", "@bridge_win", "1")
	set("1", "@bridge_placed", "1")
	set("1", "@bridge_host", "tp-g6")
	set("1", "@bridge_card_host", "tp-g6")
	set("1", "@bridge_repo", "noamsto/nix-config")
	set("1", "@bridge_crew_name", "orion")
	set("2", "@crew_name", "ghost")
	run("select-window", "-t", "side:0")
	// #{client_prefix} is client state a detached display-message cannot set, so
	// @og_prefix_probe stands in for it: the row is sourced with every occurrence
	// replaced. The row renders the same in both prefix states today, so the
	// substitution only covers a future #{client_prefix} use; prefix(false) tests
	// that the output is unchanged.
	run("set-option", "-g", "@og_prefix_probe", "1")
	// The row outgrows the client's command size limit (a display-message
	// argument), so it reaches the server as a config file, as it does in the conf.
	conf := filepath.Join(dir, "row.conf")
	row, parts := sideStatusFormat(sideCfg())
	lines := append(sideRowSets(parts), `set -g @og_row "`+quoteConfigString(row)+`"`)
	if err := os.WriteFile(conf, []byte(strings.ReplaceAll(strings.Join(lines, "\n"), "#{client_prefix}", "#{@og_prefix_probe}")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run("source-file", conf)
	return &sideFixture{run: run, row: "#{E:@og_row}"}
}

// sideEntry is one window's card as the format draws it: raw holds every row
// (top border, content rows, bottom border), rows the content rows with the
// frame stripped (their #[…] styles kept).
type sideEntry struct {
	idx  int
	gap  int // blank unranged rows right after the card
	raw  []string
	rows []string
}

// frameContent strips the left frame and the right pad plus frame from a content
// row, keeping the content's own styles. A non-current card frames the row
// " │ <content> │"; the current one draws a ▌ margin cell and the heavy side,
// "▌┃ <content> ┃". The active marker is dropped before the cut.
func frameContent(t *testing.T, raw string) string {
	t.Helper()
	active := strings.HasPrefix(plain(raw), "▌")
	if active {
		// Drop the leading margin cell so both frames cut at the side char.
		i := strings.Index(raw, "▌")
		raw = raw[:i] + raw[i+len("▌"):]
	}
	var s string
	var ok bool
	if active {
		_, s, ok = strings.Cut(raw, "┃ ")
	} else {
		_, s, ok = strings.Cut(raw, " │ ")
	}
	if !ok {
		t.Fatalf("content row has no left frame: %q", raw)
	}
	cut := false
	for _, suffix := range []string{" │#[norange]", " ┃#[norange]"} {
		if s, ok = strings.CutSuffix(s, suffix); ok {
			cut = true
			break
		}
	}
	if !cut {
		t.Fatalf("content row has no right frame: %q", raw)
	}
	// The border style the row re-applies after the pad is the last style.
	i := strings.LastIndex(s, "#[")
	if i < 0 {
		t.Fatalf("content row lacks its right border style: %q", raw)
	}
	return strings.TrimRight(s[:i], " ")
}

// entries evaluates the format and returns each window's card in draw order
// (header cut), grouped by the range=window|N every row carries. A card is a top
// border, one to three content rows and a bottom border.
func (f *sideFixture) entries(t *testing.T) []sideEntry {
	t.Helper()
	got := f.run("display-message", "-p", "-t", "side:", f.row)
	body, ok := strings.CutPrefix(got, sideStatusPad+sideStatusHeader)
	if !ok {
		t.Fatalf("row does not start with the header:\n%s", got)
	}
	parts := strings.Split(body, "#[nl]")
	if parts[len(parts)-1] != "" {
		t.Fatalf("last line not terminated by #[nl]: %q", parts[len(parts)-1])
	}
	out := make([]sideEntry, 0, len(parts))
	for _, row := range parts[:len(parts)-1] {
		m := rangeRe.FindStringSubmatch(row)
		if m == nil && row == "" && len(out) > 0 {
			out[len(out)-1].gap++
			continue
		}
		if m == nil {
			t.Fatalf("row carries no window range: %q", row)
		}
		idx, err := strconv.Atoi(m[1])
		if err != nil {
			t.Fatal(err)
		}
		plainRow := plain(row)
		// The current card's ▌ margin cell replaces the leading space: its top
		// border starts "▌┏" and its content rows "▌┃ ", while other cards keep
		// " ╭" and " │ ".
		if n := len(out); n == 0 || out[n-1].idx != idx ||
			strings.HasPrefix(plainRow, " ╭") || strings.HasPrefix(plainRow, "▌┏") {
			out = append(out, sideEntry{idx: idx})
		}
		e := &out[len(out)-1]
		e.raw = append(e.raw, row)
		if strings.HasPrefix(plainRow, " │ ") || strings.HasPrefix(plainRow, "▌┃ ") {
			e.rows = append(e.rows, frameContent(t, row))
		}
	}
	for _, e := range out {
		if e.gap > 1 {
			t.Fatalf("window %d is followed by %d gap rows, want at most 1", e.idx, e.gap)
		}
		if len(e.rows) < 1 || len(e.rows) > 3 || len(e.raw) != len(e.rows)+2 {
			t.Fatalf("window %d draws %d rows (%d content), want top, 1 to 3 content, bottom: %q", e.idx, len(e.raw), len(e.rows), e.raw)
		}
	}
	return out
}

// entry returns the rows of window idx.
func (f *sideFixture) entry(t *testing.T, idx int) []string {
	t.Helper()
	for _, e := range f.entries(t) {
		if e.idx == idx {
			return e.rows
		}
	}
	t.Fatalf("window %d draws no rows", idx)
	return nil
}

// lines returns every window's rows, in window order.
func (f *sideFixture) lines(t *testing.T) [][]string {
	t.Helper()
	entries := f.entries(t)
	out := make([][]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.rows)
	}
	return out
}

// rows returns the first row (identity and status, or the whole row of a
// one-row window) of every window.
func (f *sideFixture) rows(t *testing.T) []string {
	t.Helper()
	lines := f.lines(t)
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		out = append(out, l[0])
	}
	return out
}

// titles returns the last row (the title) of every window.
func (f *sideFixture) titles(t *testing.T) []string {
	t.Helper()
	lines := f.lines(t)
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		out = append(out, l[len(l)-1])
	}
	return out
}

// height resizes every window to n rows, so the format's #{window_height} (the
// gap and wrap gate) is n.
func (f *sideFixture) height(n int) {
	f.run("set-option", "-g", "default-size", "80x"+strconv.Itoa(n))
	for id := range strings.FieldsSeq(f.run("list-windows", "-a", "-F", "#{window_id}")) {
		f.run("resize-window", "-t", id, "-y", strconv.Itoa(n))
	}
}

// plainWindow strips window idx of every line-1 segment the fixture stamps.
func (f *sideFixture) plainWindow(idx string) {
	for _, k := range []string{"@window_label_id", "@window_icon_display", "@window_claude_ago"} {
		f.setW(idx, k, "")
	}
}

// plainMirror does the same for a mirror, which also draws the bridge fields.
func (f *sideFixture) plainMirror(idx string) {
	f.plainWindow(idx)
	for _, k := range []string{"@bridge_placed", "@bridge_crew_name", "@bridge_host", "@bridge_card_host", "@bridge_repo"} {
		f.setW(idx, k, "")
	}
}

// zoom splits the window and zooms it, so its window_zoomed_flag is set.
func (f *sideFixture) zoom(idx string) {
	f.run("select-window", "-t", "side:"+idx)
	f.run("split-window", "-d", "-t", "side:"+idx)
	f.run("resize-pane", "-Z", "-t", "side:"+idx)
}

// prefix sets the @og_prefix_probe global that stands in for #{client_prefix},
// which is client state a detached display-message cannot set and no option can
// capture.
func (f *sideFixture) prefix(on bool) {
	v := "0"
	if on {
		v = "1"
	}
	f.run("set-option", "-g", "@og_prefix_probe", v)
}

func plain(s string) string { return styleRe.ReplaceAllString(s, "") }

// Every row of a card carries the window's range and closes it; list=focus
// opens the current card's top border, list=on closes its bottom border, and no
// other row carries a list marker.
func TestSideStatusRowStructure(t *testing.T) {
	f := newSideFixture(t)
	check := func(cur int) {
		t.Helper()
		for _, e := range f.entries(t) {
			last := len(e.raw) - 1
			for n, row := range e.raw {
				if got := rangeRe.FindStringSubmatch(row); got == nil || got[1] != strconv.Itoa(e.idx) {
					t.Errorf("window %d row %d lacks its own range: %q", e.idx, n, row)
				}
				if !strings.HasSuffix(row, "#[norange]") && !strings.HasSuffix(row, "#[norange list=on]") {
					t.Errorf("window %d row %d does not end by closing its range: %q", e.idx, n, row)
				}
				if strings.Contains(plain(row), "SENTINELNAME") {
					t.Errorf("window %d row %d draws window_name", e.idx, n)
				}
				if got, want := strings.Contains(row, "list=focus"), e.idx == cur && n == 0; got != want {
					t.Errorf("window %d row %d: list=focus = %v, want %v: %q", e.idx, n, got, want, row)
				}
				// list=on closes the card's bottom border.
				if got, want := strings.HasSuffix(row, "#[norange list=on]"), e.idx == cur && n == last; got != want {
					t.Errorf("window %d row %d: ends list=on = %v, want %v: %q", e.idx, n, got, want, row)
				}
				if strings.Count(row, "list=") > 1 {
					t.Errorf("window %d row %d carries several list markers: %q", e.idx, n, row)
				}
			}
		}
	}
	// A two-row current window, one-row neighbour.
	f.plainWindow("2")
	check(0)
	f.run("select-window", "-t", "side:1")
	check(1)
	// A one-row current window.
	f.run("select-window", "-t", "side:2")
	check(2)
	if n := len(f.entry(t, 2)); n != 1 {
		t.Fatalf("window 2 draws %d content rows, want 1", n)
	}
	// Its single row carries the current style; the same window, not current,
	// carries the other one.
	expand := func(style string) string {
		return f.run("display-message", "-p", strings.ReplaceAll(style, "#,", ","))
	}
	cur, other := expand(sideStyleCurrent), expand(sideStyleOther)
	if row := f.entry(t, 2)[0]; !strings.Contains(row, cur) || strings.Contains(row, other) {
		t.Errorf("current one-row window lacks its style: %q", row)
	}
	f.run("select-window", "-t", "side:0")
	if row := f.entry(t, 2)[0]; strings.Contains(row, cur) || !strings.Contains(row, other) {
		t.Errorf("non-current one-row window lacks its style: %q", row)
	}
}

// The current card's frame is mauve, every other card's dim, on all of its
// border cells: the top and bottom rules and both sides of each content row.
func TestSideStatusRowCardBorderColours(t *testing.T) {
	f := newSideFixture(t)
	expand := func(style string) string {
		return f.run("display-message", "-p", strings.ReplaceAll(style, "#,", ","))
	}
	mauve := expand("#[fg=#{@thm_mauve}#,bg=#{@thm_bg}#,nobold]")
	dim := expand("#[fg=#{@og_c_dim}#,bg=#{@thm_bg}#,nobold]")
	if mauve == dim {
		t.Fatalf("fixture gives the mauve and dim borders the same style %q", mauve)
	}
	cutRight := func(row string) (string, bool) {
		for _, suffix := range []string{
			" │#[norange]", " ┃#[norange]",
			" │#[norange list=on]", " ┃#[norange list=on]",
		} {
			if tail, ok := strings.CutSuffix(row, suffix); ok {
				return tail, true
			}
		}
		return "", false
	}
	for _, cur := range []int{0, 1, 2} {
		f.run("select-window", "-t", "side:"+strconv.Itoa(cur))
		for _, e := range f.entries(t) {
			want := dim
			if e.idx == cur {
				want = mauve
			}
			for n, row := range e.raw {
				_, rest, _ := strings.Cut(row, "]")
				if !strings.HasPrefix(rest, want) {
					t.Errorf("current %d window %d row %d: left border style is not %q: %q", cur, e.idx, n, want, row)
				}
				if tail, ok := cutRight(row); ok && !strings.HasSuffix(tail, want) {
					t.Errorf("current %d window %d row %d: right border style is not %q: %q", cur, e.idx, n, want, row)
				}
			}
		}
	}
}

// Within a card the right border is one column: the top, bottom and every
// content row are exactly side-status-width - 1 cells, the cell before the
// sidebar's separator, so the corners and the right "│" line up.
func TestSideStatusRowRightBorderColumnIsConstant(t *testing.T) {
	f := newSideFixture(t)
	f.setW("2", "@window_label_id", "")
	f.run("new-window", "-d", "-t", "side:10")
	f.setW("10", "@window_label_rest_long", " ten")
	for _, width := range []int{10, 20, 35, cfgWidth, 45, 60} {
		f.run("set-option", "-g", "side-status-width", strconv.Itoa(width))
		for _, e := range f.entries(t) {
			active := e.idx == 0
			for n, raw := range e.raw {
				row := []rune(plain(raw))
				if len(row) != width-1 {
					t.Errorf("width %d window %d row %d is %d cells, want %d: %q", width, e.idx, n, len(row), width-1, string(row))
					continue
				}
				wantEnd := "│"
				if active {
					wantEnd = "┃"
				}
				switch n {
				case 0:
					if active {
						wantEnd = "┓"
					} else {
						wantEnd = "╮"
					}
				case len(e.raw) - 1:
					if active {
						wantEnd = "┛"
					} else {
						wantEnd = "╯"
					}
				}
				if got := string(row[len(row)-1]); got != wantEnd {
					t.Errorf("width %d window %d row %d ends in %q, want %q: %q", width, e.idx, n, got, wantEnd, string(row))
				}
			}
			top := plain(e.raw[0])
			if active {
				if !strings.HasPrefix(top, "▌┏") {
					t.Errorf("width %d window %d active top border = %q", width, e.idx, top)
				}
			} else if !strings.HasPrefix(top, " ╭─") {
				t.Errorf("width %d window %d top border = %q", width, e.idx, top)
			}
			bottom := plain(e.raw[len(e.raw)-1])
			if active {
				if !strings.HasPrefix(bottom, "▌┗") {
					t.Errorf("width %d window %d active bottom border = %q", width, e.idx, bottom)
				}
			} else if !strings.HasPrefix(bottom, " ╰─") {
				t.Errorf("width %d window %d bottom border = %q", width, e.idx, bottom)
			}
		}
	}
}

func TestSideStatusRowPlainWindowIsOneRow(t *testing.T) {
	f := newSideFixture(t)
	f.plainWindow("2")
	rows := f.entry(t, 2)
	if len(rows) != 1 {
		t.Fatalf("plain window draws %d rows, want 1: %q", len(rows), rows)
	}
	if got := plain(rows[0]); got != "title2" {
		t.Errorf("plain row = %q, want %q", got, "title2")
	}
	// Its neighbours keep two rows.
	for _, idx := range []int{0, 1} {
		if n := len(f.entry(t, idx)); n != 2 {
			t.Errorf("window %d draws %d rows, want 2", idx, n)
		}
	}
}

// The window index rides the card's top border in both prefix states, so the
// content rows and the top rule are identical with the prefix held or released.
// #{client_prefix} is always empty in the detached display-message these
// fixtures use, so @og_prefix_probe stands in.
func TestSideStatusRowIndexAlwaysDrawn(t *testing.T) {
	f := newSideFixture(t)
	// Window 0 keeps a repo tag and an issue id (the base fixture stamps
	// @crew_repo dispatcher): two content rows.
	f.plainWindow("0")
	f.setW("0", "@window_label_id", "#1999")
	// Window 2 is the plain counterexample: an icon and a title, no metadata.
	f.plainWindow("2")
	f.setW("2", "@window_icon_display", "ICOx")

	// The index is not gated on the prefix, so the row never references it.
	for _, text := range sideRowTexts(sideCfg()) {
		if strings.Contains(text, "#{?#{client_prefix}, #{window_index}") {
			t.Errorf("the side-status row gates the index on #{client_prefix} again: %q", text)
		}
	}

	// snapshot records, per window, its content rows and its top rule (plain).
	type window struct {
		content []string
		top     string
	}
	snapshot := func() map[int]window {
		out := map[int]window{}
		for _, e := range f.entries(t) {
			var w window
			for _, r := range e.rows {
				w.content = append(w.content, plain(r))
			}
			w.top = plain(e.raw[0])
			out[e.idx] = w
		}
		return out
	}

	f.prefix(false)
	off := snapshot()
	f.prefix(true)
	on := snapshot()

	for idx, o := range off {
		got := on[idx]
		if len(o.content) != len(got.content) {
			t.Errorf("window %d: %d content rows with the prefix off, %d on", idx, len(o.content), len(got.content))
			continue
		}
		for i := range o.content {
			if o.content[i] != got.content[i] {
				t.Errorf("window %d row %d: content changed with the prefix: %q vs %q", idx, i, o.content[i], got.content[i])
			}
		}
		if o.top != got.top {
			t.Errorf("window %d: top rule changed with the prefix: %q vs %q", idx, o.top, got.top)
		}
	}
	// The index sits on the top border, right-aligned, with the prefix released
	// and held alike.
	for idx, o := range off {
		if want := " " + strconv.Itoa(idx) + " "; !strings.Contains(o.top, want) {
			t.Errorf("window %d: top rule lacks %q with the prefix off: %q", idx, want, o.top)
		}
	}
	for idx, o := range on {
		if want := " " + strconv.Itoa(idx) + " "; !strings.Contains(o.top, want) {
			t.Errorf("window %d: top rule lacks %q with the prefix on: %q", idx, want, o.top)
		}
	}
}

func TestSideStatusRowAgentWindowTwoRows(t *testing.T) {
	f := newSideFixture(t)
	for _, e := range f.entries(t) {
		if len(e.rows) != 2 {
			t.Fatalf("window %d draws %d rows, want 2: %q", e.idx, len(e.rows), e.rows)
		}
		if got := plain(e.rows[0]); got == "" || strings.Contains(got, "title") {
			t.Errorf("window %d line 1 = %q", e.idx, got)
		}
		if got, want := plain(e.rows[1]), "title"+strconv.Itoa(e.idx); got != want {
			t.Errorf("window %d line 2 = %q, want %q", e.idx, got, want)
		}
	}
}

// Line 2 starts at the card's content edge: it carries no index and no indent,
// so its first cell is the title's, whether the index is one or two digits.
func TestSideStatusRowLine2StartsAtContentEdge(t *testing.T) {
	f := newSideFixture(t)
	for _, idx := range []string{"9", "10"} {
		f.run("new-window", "-d", "-t", "side:"+idx)
		f.setW(idx, "@window_label_id", "#5")
		f.setW(idx, "@window_label_rest_long", " title"+idx)
	}
	for _, idx := range []int{0, 9, 10} {
		n := strconv.Itoa(idx)
		rows := f.entry(t, idx)
		if len(rows) != 2 {
			t.Fatalf("window %d draws %d rows, want 2: %q", idx, len(rows), rows)
		}
		if got := plain(rows[0]); strings.Contains(got, "title") {
			t.Errorf("window %d line 1 carries the title: %q", idx, got)
		}
		line2 := plain(rows[1])
		if indent := utf8.RuneCountInString(line2) - utf8.RuneCountInString(strings.TrimLeft(line2, " ")); indent != 0 {
			t.Errorf("window %d line 2 = %q, indent %d, want 0", idx, line2, indent)
		}
		if got, want := line2, "title"+n; got != want {
			t.Errorf("window %d line 2 = %q, want %q", idx, got, want)
		}
	}
}

func TestSideStatusRowRepoOnlyKeepsTag(t *testing.T) {
	f := newSideFixture(t)
	f.plainWindow("2")
	// A repo short enough to fit the narrow card alone, so the repo-only window
	// still shows it whole; adding another segment overflows and drops it.
	const repo = "long-repo-ok"
	f.setW("2", "@crew_repo", repo)
	f.run("set-option", "-g", "side-status-width", "20")
	rows := f.entry(t, 2)
	if len(rows) != 2 {
		t.Fatalf("repo-only window draws %d rows, want 2: %q", len(rows), rows)
	}
	if got := plain(rows[0]); !strings.Contains(got, repo) {
		t.Errorf("repo tag dropped from the repo-only window: %q", got)
	}
	if got := plain(rows[1]); !strings.Contains(got, "title2") {
		t.Errorf("title missing from line 2: %q", got)
	}
	// With another segment present the same overflow still drops the tag.
	f.setW("2", "@window_label_id", "#9")
	if got := plain(f.entry(t, 2)[0]); strings.Contains(got, repo) {
		t.Errorf("repo tag kept despite overflow with another segment: %q", got)
	}
}

func TestSideStatusRowMirror(t *testing.T) {
	f := newSideFixture(t)
	f.plainMirror("1")
	if rows := f.entry(t, 1); len(rows) != 1 || plain(rows[0]) != "title1" {
		t.Errorf("plain mirror = %q, want one row %q", rows, "title1")
	}
	f.setW("1", "@bridge_crew_name", "orion")
	rows := f.entry(t, 1)
	if len(rows) != 2 || !strings.Contains(plain(rows[0]), "orion") {
		t.Errorf("mirror with a crew name = %q, want two rows", rows)
	}
	f.setW("1", "@bridge_crew_name", "")
	f.setW("1", "@bridge_placed", "1")
	f.setW("1", "@bridge_host", "tp-g6")
	f.setW("1", "@bridge_card_host", "tp-g6")
	rows = f.entry(t, 1)
	if len(rows) != 2 || !strings.Contains(plain(rows[0]), "RMT tp-g6") {
		t.Errorf("placed mirror = %q, want two rows with the host tag", rows)
	}
}

// Every card row of every shape stays within width-1 (its content within
// width-6) at each width. The clip makes that a hard bound now, not just a fit
// for stamps narrow enough: any row is clipped to width-7 cells plus one "…".
func TestSideStatusRowWidths(t *testing.T) {
	f := newSideFixture(t)
	long := " " + strings.Repeat("t", 80)
	for _, idx := range []string{"0", "1", "2"} {
		f.setW(idx, "@window_label_rest_long", long)
		f.setW(idx, "@window_icon_display", "")
		f.setW(idx, "@window_claude_ago", "")
		f.setW(idx, "@window_label_id", "#7")
	}
	f.setW("1", "@bridge_card_host", "h")
	f.setW("2", "@window_label_id", "")
	// A 2-digit index widens "N: ", so the title budget must measure it.
	f.run("new-window", "-d", "-t", "side:10")
	f.setW("10", "@window_label_rest_long", long)
	f.setW("10", "@window_label_id", "#7")
	for _, zoomed := range []bool{false, true} {
		if zoomed {
			f.zoom("2")
		}
		for _, prefixed := range []bool{true, false} {
			f.prefix(prefixed)
			for _, width := range []int{30, cfgWidth, 60} {
				f.run("set-option", "-g", "side-status-width", strconv.Itoa(width))
				for _, e := range f.entries(t) {
					if want := map[int]int{0: 2, 1: 2, 2: 1, 10: 2}[e.idx]; len(e.rows) != want {
						t.Errorf("prefixed %v zoomed %v width %d window %d: %d rows, want %d", prefixed, zoomed, width, e.idx, len(e.rows), want)
					}
					for _, raw := range e.raw {
						if n := utf8.RuneCountInString(plain(raw)); n > width-1 {
							t.Errorf("prefixed %v zoomed %v width %d window %d: row is %d cells, want <= %d: %q", prefixed, zoomed, width, e.idx, n, width-1, plain(raw))
						}
					}
					for _, row := range e.rows {
						if n := utf8.RuneCountInString(plain(row)); n > width-6 {
							t.Errorf("prefixed %v zoomed %v width %d window %d: content is %d cells, want <= %d: %q", prefixed, zoomed, width, e.idx, n, width-6, plain(row))
						}
					}
				}
			}
		}
	}
}

// Each metadata source alone takes a plain window to two rows, with its value on
// line 1.
func TestSideStatusRowEachMetadataMakesTwoRows(t *testing.T) {
	cases := []struct {
		name  string
		stamp func(f *sideFixture)
		want  string
	}{
		{"age", func(f *sideFixture) { f.setW("2", "@window_claude_ago", "agoX") }, "agoX"},
		{"chip", func(f *sideFixture) { f.stampChip("2", "2003") }, prIcon + " 2003"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newSideFixture(t)
			f.plainWindow("2")
			if rows := f.entry(t, 2); len(rows) != 1 {
				t.Fatalf("plain window draws %d rows, want 1: %q", len(rows), rows)
			}
			tc.stamp(f)
			rows := f.entry(t, 2)
			if len(rows) != 2 {
				t.Fatalf("window with only %s draws %d rows, want 2: %q", tc.name, len(rows), rows)
			}
			if got := plain(rows[0]); !strings.Contains(got, tc.want) {
				t.Errorf("line 1 = %q, want it to contain %q", got, tc.want)
			}
		})
	}
}

func TestSideStatusRowZoomKeepsOneRow(t *testing.T) {
	f := newSideFixture(t)
	f.plainWindow("2")
	f.setW("2", "@window_label_rest_long", strings.Repeat("x", 200))
	const zoomMark = "\U000F004C"
	rows := f.entry(t, 2)
	if len(rows) != 1 || strings.Contains(plain(rows[0]), zoomMark) {
		t.Fatalf("unzoomed plain window = %q, want one row without the marker", rows)
	}
	unzoomed := utf8.RuneCountInString(plain(rows[0]))
	f.zoom("2")
	rows = f.entry(t, 2)
	if len(rows) != 1 {
		t.Fatalf("zoom reshaped the window to %d rows: %q", len(rows), rows)
	}
	got := plain(rows[0])
	if !strings.HasSuffix(got, "… "+zoomMark) {
		t.Errorf("zoom marker does not follow the clipped title: %q", got)
	}
	// The marker's two cells come out of the title's budget.
	if n := utf8.RuneCountInString(got); n != unzoomed || n > cfgWidth-1 {
		t.Errorf("zoomed row is %d cells (unzoomed %d), want %d: %q", n, unzoomed, cfgWidth-1, got)
	}
}

func TestSideStatusRowTitleOnLineTwo(t *testing.T) {
	f := newSideFixture(t)
	f.setW("0", "@window_label_rest_long", " leading space title")
	lines := f.lines(t)
	l1, l2 := plain(lines[0][0]), plain(lines[0][1])
	if strings.Contains(l1, "title") {
		t.Errorf("line 1 carries the title: %q", l1)
	}
	if l2 != "leading space title" {
		t.Errorf("line 2 = %q, want the title at the content edge, no leading space of the label", l2)
	}
	// Both lines of the current window carry its style; another window's carry
	// the other style.
	expand := func(style string) string {
		return f.run("display-message", "-p", strings.ReplaceAll(style, "#,", ","))
	}
	cur, other := expand(sideStyleCurrent), expand(sideStyleOther)
	if !strings.Contains(lines[0][1], cur) || strings.Contains(lines[1][1], cur) ||
		!strings.Contains(lines[1][1], other) {
		t.Errorf("line 2 lacks its window's base style: %q / %q", lines[0][1], lines[1][1])
	}
}

func TestSideStatusRowTags(t *testing.T) {
	f := newSideFixture(t)
	// Wide enough that the repo tag is not dropped for room.
	f.run("set-option", "-g", "side-status-width", "60")
	rows := f.rows(t)
	local, mirror, hidden := plain(rows[0]), plain(rows[1]), plain(rows[2])
	for _, w := range []string{"ember", "dispatcher ", "#1999"} {
		if !strings.Contains(local, w) {
			t.Errorf("local row %q lacks %q", local, w)
		}
	}
	for _, w := range []string{"orion", "nix-config ", "RMT tp-g6", "#7"} {
		if !strings.Contains(mirror, w) {
			t.Errorf("mirror row %q lacks %q", mirror, w)
		}
	}
	if strings.Contains(local, "RMT") || strings.Contains(local, "tp-g6") {
		t.Errorf("local row shows a host tag: %q", local)
	}
	if strings.Contains(hidden, "ghost") {
		t.Errorf("@crew_name shown without @window_has_agent: %q", hidden)
	}
	f.run("set-option", "-w", "-t", "side:2", "@window_has_agent", "1")
	if got := plain(f.rows(t)[2]); !strings.Contains(got, "ghost") {
		t.Errorf("@crew_name hidden with @window_has_agent: %q", got)
	}
	// A mirror's own @crew_name (stamped against the launcher) must not leak.
	f.run("set-option", "-w", "-t", "side:1", "@crew_name", "launcher")
	if got := plain(f.rows(t)[1]); strings.Contains(got, "launcher") {
		t.Errorf("mirror row drew @crew_name: %q", got)
	}
	f.run("set-option", "-w", "-t", "side:1", "@bridge_crew_color", "#123456")
	if got := f.rows(t)[1]; !strings.Contains(got, "fg=#123456") {
		t.Errorf("mirror codename not in @bridge_crew_color: %q", got)
	}
}

func TestSideStatusRowPRChip(t *testing.T) {
	f := newSideFixture(t)
	f.run("set-option", "-w", "-t", "side:0", "@pr_number", "430")
	f.run("set-option", "-w", "-t", "side:0", "@pr_state", "open")
	f.run("set-option", "-w", "-t", "side:0", "@window_pr_glyph", " X ")
	f.run("set-option", "-w", "-t", "side:0", "@window_pr_num", prIcon+"430")
	got := plain(f.rows(t)[0])
	if !strings.Contains(got, "X "+prIcon+" 430") {
		t.Errorf("chip not rendered from stamps: %q", got)
	}
	if strings.Contains(got, "#430") {
		t.Errorf("chip drew a #-prefixed number: %q", got)
	}
	if !strings.Contains(got, "#1999") {
		t.Errorf("issue id lost its #: %q", got)
	}
	f.run("set-option", "-g", "@og_c_pr_success", "#00aa11")
	if styled := f.rows(t)[0]; !strings.Contains(styled, "fg=#00aa11]") {
		t.Errorf("open PR not tinted with the success colour: %q", styled)
	}
	f.run("set-option", "-w", "-t", "side:0", "@pr_auto_merge", "1")
	if styled := f.rows(t)[0]; !strings.Contains(styled, "#[underscore]") {
		t.Errorf("auto-merge PR number not underlined: %q", styled)
	}

	// The none sentinel and empty stamps: no chip, no word, no glyph.
	f.run("set-option", "-w", "-t", "side:0", "@pr_number", "none")
	f.run("set-option", "-w", "-t", "side:0", "@window_pr_glyph", "")
	f.run("set-option", "-w", "-t", "side:0", "@window_pr_num", "")
	got = plain(f.rows(t)[0])
	for _, bad := range []string{"none", "X", prIcon} {
		if strings.Contains(got, bad) {
			t.Errorf("empty stamps still drew %q: %q", bad, got)
		}
	}
}

func TestSideStatusRowTitleClips(t *testing.T) {
	f := newSideFixture(t)
	set := func(k, v string) { f.run("set-option", "-w", "-t", "side:2", k, v) }
	set("@window_label_rest_long", strings.Repeat("x", 200))
	set("@pr_number", "430")
	set("@window_pr_glyph", " X ")
	set("@window_pr_num", prIcon+"430")
	f.run("select-window", "-t", "side:2")
	f.run("split-window", "-d", "-t", "side:2")
	f.run("resize-pane", "-Z", "-t", "side:2")
	l := f.lines(t)[2]
	if len(l) != 3 {
		t.Fatalf("identity+status card draws %d rows, want 3: %q", len(l), l)
	}
	got, status, title := plain(l[0]), plain(l[1]), plain(l[2])
	if n := utf8.RuneCountInString(got); n > innerWidth {
		t.Errorf("line 1 is %d cells, want <= %d: %q", n, innerWidth, got)
	}
	if n := utf8.RuneCountInString(title); n != innerWidth {
		t.Errorf("title line is %d cells, want exactly %d: %q", n, innerWidth, title)
	}
	if !strings.HasSuffix(title, "…") || strings.Contains(title, strings.Repeat("x", 100)) {
		t.Errorf("title not clipped with an ellipsis: %q", title)
	}
	for _, w := range []string{"#12", "X " + prIcon + " 430"} {
		if !strings.Contains(got, w) {
			t.Errorf("line 1 lacks %q: %q", w, got)
		}
	}
	if strings.Contains(got, "…") {
		t.Errorf("line 1 carries the title ellipsis: %q", got)
	}
	// The zoom marker is a status item and sits on line 2.
	if !strings.Contains(status, "\U000F004C") {
		t.Errorf("line 2 lacks the zoom marker: %q", status)
	}
	// A short title is left whole.
	set("@window_label_rest_long", "short")
	if got := plain(f.titles(t)[2]); got != "short" {
		t.Errorf("short title altered: %q", got)
	}
	// A budget under 2 cells (the ellipsis alone) hides the title: a 0 limit
	// would mean "no clip" and a negative one keeps the tail.
	f.run("set-option", "-g", "side-status-width", "6")
	set("@window_label_rest_long", "abcdefghij")
	if got := plain(f.titles(t)[2]); strings.Contains(got, "abc") || strings.Contains(got, "…") {
		t.Errorf("title drawn on a budget under 2: %q", got)
	}
}

// stampChip gives window idx a PR chip as reflow stamps it.
func (f *sideFixture) stampChip(idx, num string) {
	set := func(k, v string) { f.run("set-option", "-w", "-t", "side:"+idx, k, v) }
	set("@pr_number", num)
	set("@pr_state", "open")
	set("@window_pr_glyph", "P")
	set("@window_pr_num", prIcon+num)
}

func (f *sideFixture) setW(idx, k, v string) { f.run("set-option", "-w", "-t", "side:"+idx, k, v) }

func TestSideStatusRowKeepsTagsBeforeRepo(t *testing.T) {
	f := newSideFixture(t)
	const issue = "\U000F02A4 #1999"
	f.setW("0", "@window_label_id", issue)
	f.setW("0", "@window_icon_display", "I")
	f.setW("0", "@window_claude_ago", "12m")
	f.setW("0", "@window_label_rest_long", " "+strings.Repeat("t", 40))
	f.stampChip("0", "2003")
	chip := "P" + prIcon + " 2003"

	// The index no longer charges line 1, so the repo-drop boundary moved down
	// (used = 37 cells; the tag drops while width-6 < 37).
	for _, tc := range []struct {
		width    string
		wantRepo bool
	}{
		{"41", false},
		{"42", false},
		{"43", true},
		{"46", true},
		{"60", true},
	} {
		f.run("set-option", "-g", "side-status-width", tc.width)
		l := f.lines(t)[0]
		if len(l) != 3 {
			t.Fatalf("width %s: window 0 draws %d rows, want 3: %q", tc.width, len(l), l)
		}
		got, status, title := plain(l[0]), plain(l[1]), plain(l[2])
		for _, w := range []string{"ember ", issue, chip} {
			if !strings.Contains(got, w) {
				t.Errorf("width %s: line 1 %q lacks %q", tc.width, got, w)
			}
		}
		if !strings.HasSuffix(got, chip) {
			t.Errorf("width %s: line 1 %q does not end with the chip", tc.width, got)
		}
		if has := strings.Contains(got, "dispatcher"); has != tc.wantRepo {
			t.Errorf("width %s: repo shown = %v, want %v: %q", tc.width, has, tc.wantRepo, got)
		}
		if got, want := status, "I 12m"; got != want {
			t.Errorf("width %s: line 2 = %q, want %q", tc.width, got, want)
		}
		if !strings.Contains(title, "tt") {
			t.Errorf("width %s: title missing from line 3: %q", tc.width, title)
		}
	}
}

func TestSideStatusRowShorterTagsKeepRepoAndTitle(t *testing.T) {
	f := newSideFixture(t)
	f.setW("0", "@window_label_id", "#7")
	f.setW("0", "@window_icon_display", "I")
	f.setW("0", "@window_claude_ago", "")
	f.setW("0", "@window_label_rest_long", "readable title here")
	l := f.lines(t)[0]
	if len(l) != 3 {
		t.Fatalf("window 0 draws %d rows, want 3: %q", len(l), l)
	}
	got, status, title := plain(l[0]), plain(l[1]), plain(l[2])
	if !strings.Contains(got, "dispatcher ") || !strings.Contains(title, "readable title here") {
		t.Errorf("repo or readable title lost: %q / %q", got, title)
	}
	if status != "I" {
		t.Errorf("line 2 = %q, want the icon alone", status)
	}
	if n := utf8.RuneCountInString(got); n > innerWidth {
		t.Errorf("line 1 is %d cells, want <= %d: %q", n, innerWidth, got)
	}
}

func TestSideStatusRowBridgedKeepsChip(t *testing.T) {
	f := newSideFixture(t)
	f.setW("1", "@window_icon_display", "I")
	f.setW("1", "@window_label_rest_long", strings.Repeat("t", 40))
	f.setW("1", "@bridge_pr_number", "2003")
	f.setW("1", "@bridge_pr_state", "open")
	f.setW("1", "@window_pr_glyph", "P")
	f.setW("1", "@window_pr_num", prIcon+"2003")
	l := f.lines(t)[1]
	if len(l) != 3 {
		t.Fatalf("bridged card draws %d rows, want 3: %q", len(l), l)
	}
	got := plain(l[0])
	// The host tag and crew name alone overflow the 34-cell inner width, so
	// seg3 drops the repo tag and the chip stays whole (the index no longer
	// charges the row, so the whole line fits the clip instead of being cut).
	const want = "orion RMT tp-g6 #7 P" + prIcon + " 2003"
	if got != want {
		t.Errorf("bridged line 1 = %q, want %q", got, want)
	}
	if n := utf8.RuneCountInString(got); n > innerWidth {
		t.Errorf("bridged row is %d cells, want <= %d (inner width %d): %q", n, innerWidth, innerWidth, got)
	}
	if got := plain(l[2]); !strings.HasPrefix(got, "tt") {
		t.Errorf("bridged line 3 = %q", got)
	}
}

func TestSideStatusRowNeverWiderThanSidebar(t *testing.T) {
	f := newSideFixture(t)
	f.setW("0", "@window_label_id", "\U000F02A4 #1999")
	f.setW("0", "@window_icon_display", "I")
	f.setW("0", "@window_claude_ago", "12m")
	f.setW("0", "@window_label_rest_long", strings.Repeat("t", 80))
	f.stampChip("0", "2003")
	for _, width := range []int{10, cfgWidth, 45, 60} {
		f.run("set-option", "-g", "side-status-width", strconv.Itoa(width))
		// The clip bounds every content row, whatever the stamps: no row may
		// exceed the card's inner width.
		for n, row := range f.lines(t)[0] {
			if got := utf8.RuneCountInString(plain(row)); got > width-6 {
				t.Errorf("width %d: content row %d is %d cells, want <= %d: %q", width, n, got, width-6, plain(row))
			}
		}
	}
}

func TestSideStatusRowNoIssueIDHasNoDoubleSpace(t *testing.T) {
	f := newSideFixture(t)
	f.setW("2", "@window_icon_display", "ICO")
	f.setW("2", "@window_claude_ago", "ago")
	f.setW("2", "@window_label_id", "")
	// No id: the icon leads line 1 with no stray gap before it.
	if got := plain(f.rows(t)[2]); got != "ICO ago" {
		t.Errorf("no-id line 1 = %q, want %q", got, "ICO ago")
	}
	f.setW("2", "@window_label_id", "#12")
	// id + status is a three-row card: the id on line 1, icon+age on line 2.
	lines := f.entry(t, 2)
	if len(lines) != 3 {
		t.Fatalf("id+status window draws %d rows, want 3: %q", len(lines), lines)
	}
	// The id is emitted as "<id> <base style>", so a trailing separator space
	// survives frameContent's trim; it is invisible under the pad.
	if got, want := strings.TrimRight(plain(lines[0]), " "), "#12"; got != want {
		t.Errorf("id line 1 = %q, want %q", got, want)
	}
	if got, want := plain(lines[1]), "ICO ago"; got != want {
		t.Errorf("id line 2 = %q, want %q", got, want)
	}
}

// A typical card, stamped as reflow stamps it (the PR glyph carries its own
// padding): the identity line and the status line split the old line 1. Pin the
// new identity line so a further change to the layout fails here.
func TestSideStatusRowTypicalRowFitsDefaultWidth(t *testing.T) {
	f := newSideFixture(t)
	f.setW("0", "@crew_name", "marmot")
	f.setW("0", "@window_label_id", "\U000F02A4 #1999")
	f.setW("0", "@window_icon_display", "I I")
	f.setW("0", "@window_claude_ago", "12m")
	f.setW("0", "@pr_number", "2003")
	f.setW("0", "@pr_state", "open")
	f.setW("0", "@window_pr_glyph", " P ")
	f.setW("0", "@window_pr_num", prIcon+"2003")
	f.setW("0", "@crew_repo", "")
	rows := f.entry(t, 0)
	if len(rows) != 3 {
		t.Fatalf("typical identity+status card draws %d rows, want 3: %q", len(rows), rows)
	}
	if got, want := plain(rows[0]), "marmot \U000F02A4 #1999  P "+prIcon+" 2003"; got != want {
		t.Errorf("typical line 1 = %q, want %q", got, want)
	}
	if got, want := plain(rows[1]), "I I 12m"; got != want {
		t.Errorf("typical line 2 = %q, want %q", got, want)
	}
	for _, e := range f.entries(t) {
		if e.idx != 0 {
			continue
		}
		for n, raw := range e.raw {
			runes := []rune(plain(raw))
			if len(runes) != cfgWidth-1 {
				t.Errorf("typical row %d is %d cells, want %d: %q", n, len(runes), cfgWidth-1, string(runes))
				continue
			}
			wantEnd := "┃"
			switch n {
			case 0:
				wantEnd = "┓"
			case len(e.raw) - 1:
				wantEnd = "┛"
			}
			if got := string(runes[len(runes)-1]); got != wantEnd {
				t.Errorf("typical row %d ends in %q, want %q", n, got, wantEnd)
			}
		}
	}
}

// The width tests measure against cfgWidth, so lowering the shipped default
// must fail here rather than leave them passing against a stale constant.
func TestSideStatusDefaultWidthMatchesFixture(t *testing.T) {
	c, err := config.Defaults()
	if err != nil {
		t.Fatal(err)
	}
	if c.WindowList.Width != cfgWidth {
		t.Errorf("default window_list width is %d, but the width tests measure against cfgWidth %d", c.WindowList.Width, cfgWidth)
	}
}

func TestSideStatusRowTypedRenameIsTheLabel(t *testing.T) {
	f := newSideFixture(t)
	// reflow's manual-name path stamps the typed name into @window_label_rest_long.
	f.run("set-option", "-w", "-t", "side:2", "@window_label_rest_long", "my typed name")
	got := plain(f.titles(t)[2])
	if !strings.Contains(got, "my typed name") || strings.Contains(got, "SENTINELNAME") {
		t.Errorf("row = %q", got)
	}
}

// sideRowTexts is the row followed by the text of every piece it references.
func sideRowTexts(cfg *config.Config) []string {
	row, parts := sideStatusFormat(cfg)
	texts := []string{row}
	for _, p := range parts {
		texts = append(texts, p.text)
	}
	return texts
}

func TestSideStatusBlockSide(t *testing.T) {
	cfg := sideCfg()
	row, parts := sideStatusFormat(cfg)
	want := strings.Join(slices.Concat([]string{
		`%if "#{side-status}"`,
		`set -g @og_side_status left`,
		`set -g side-status-width ` + strconv.Itoa(cfgWidth),
		`set -g side-status-style "fg=#{@thm_mauve},bg=#{@thm_bg}"`,
	}, sideRowSets(parts), []string{
		`set -g side-status-format "` + row + `"`,
		`%endif`,
	}), "\n")
	if got := SideStatusBlock(cfg); got != want {
		t.Fatalf("block =\n%s\nwant\n%s", got, want)
	}
	cfg.WindowList.Side, cfg.WindowList.Width = "right", 40
	got := SideStatusBlock(cfg)
	if !strings.Contains(got, "@og_side_status right\n") || !strings.Contains(got, "side-status-width 40\n") {
		t.Errorf("right/40 not honoured:\n%s", got)
	}
}

func TestSideStatusBlockTop(t *testing.T) {
	cfg := sideCfg()
	cfg.WindowList.Placement = "top"
	want := "%if \"#{side-status}\"\nset -g @og_side_status off\n%endif"
	if got := SideStatusBlock(cfg); got != want {
		t.Fatalf("block =\n%s\nwant\n%s", got, want)
	}
}

func TestSideStatusBlockGating(t *testing.T) {
	for _, placement := range []string{"side", "top"} {
		cfg := sideCfg()
		cfg.WindowList.Placement = placement
		inside := false
		for l := range strings.SplitSeq(SideStatusBlock(cfg), "\n") {
			switch {
			case strings.HasPrefix(l, "%if "):
				inside = true
			case l == "%endif":
				inside = false
			case strings.Contains(l, "side-status") && !inside:
				t.Errorf("%s: %q outside the %%if", placement, l)
			}
		}
		if inside {
			t.Errorf("%s: %%if not closed", placement)
		}
	}
}

func TestSideStatusRowIsConfigStringSafe(t *testing.T) {
	for _, text := range sideRowTexts(sideCfg()) {
		if strings.ContainsAny(text, "\"\\$\n") {
			t.Errorf("row text has a character a double-quoted config string would interpret: %q", text)
		}
		if strings.Contains(text, "#W") || strings.Contains(text, "window_name") {
			t.Errorf("row text uses the window name: %q", text)
		}
	}
}

// Every #{E:@og_side_row_X} the row or a piece names has a set line, and no set
// line goes unreferenced: a missing one expands to nothing, a stray one is dead
// weight in every config load.
func TestSideStatusRowPieceReferences(t *testing.T) {
	row, parts := sideStatusFormat(sideCfg())
	refRe := regexp.MustCompile(`#\{E:@` + sideRowOptPrefix + `([A-Za-z0-9_]+)\}`)
	set := map[string]bool{}
	for _, p := range parts {
		set[p.name] = true
	}
	used := map[string]bool{}
	for _, text := range sideRowTexts(sideCfg()) {
		for _, m := range refRe.FindAllStringSubmatch(text, -1) {
			used[m[1]] = true
			if !set[m[1]] {
				t.Errorf("%s referenced without a set line", m[0])
			}
		}
	}
	for name := range set {
		if !used[name] {
			t.Errorf("@%s%s is set but nothing references it", sideRowOptPrefix, name)
		}
	}
	if !strings.Contains(row, "#{E:@"+sideRowOptPrefix) {
		t.Errorf("the row references no piece: %q", row)
	}
}

func TestSideStatusBlockSources(t *testing.T) {
	for _, placement := range []string{"side", "top"} {
		t.Run(placement, func(t *testing.T) {
			cfg := sideCfg()
			cfg.WindowList.Placement = placement
			dir, run := scratchTmux(t, "sideblk")
			run("new-session", "-d", "-s", "blk")
			if !strings.Contains(run("show-options", "-g"), "side-status-width") {
				t.Skip("tmux has no side-status support")
			}
			file := filepath.Join(dir, "block.conf")
			if err := os.WriteFile(file, []byte(SideStatusBlock(cfg)+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			run("source-file", file)
			if placement == "top" {
				if got := run("show-options", "-gv", "@og_side_status"); got != "off" {
					t.Errorf("@og_side_status = %q, want off", got)
				}
				return
			}
			if got := run("show-options", "-gv", "@og_side_status"); got != "left" {
				t.Errorf("@og_side_status = %q, want left", got)
			}
			if got := run("show-options", "-gv", "side-status-width"); got != strconv.Itoa(cfgWidth) {
				t.Errorf("side-status-width = %q, want %d", got, cfgWidth)
			}
			row, parts := sideStatusFormat(cfg)
			if got := run("show-options", "-gv", "side-status-format"); got != row {
				t.Errorf("side-status-format =\n%s\nwant\n%s", got, row)
			}
			for _, p := range parts {
				opt := "@" + sideRowOptPrefix + p.name
				if got := run("show-options", "-gv", opt); got != p.text {
					t.Errorf("%s =\n%s\nwant\n%s", opt, got, p.text)
				}
			}
			if got := run("show-options", "-gv", "side-status-style"); got != "fg=#{@thm_mauve},bg=#{@thm_bg}" {
				t.Errorf("side-status-style = %q", got)
			}
		})
	}
}

// The chip is the glyph, the PR icon, one space, then the digits: reflow stamps
// icon+digits glued together and the row splits them.
func TestSideStatusRowPRChipSpacesIconFromNumber(t *testing.T) {
	f := newSideFixture(t)
	f.plainWindow("2")
	f.stampChip("2", "1366")
	if got, want := plain(f.rows(t)[2]), "P"+prIcon+" 1366"; got != want {
		t.Errorf("chip line 1 = %q, want %q", got, want)
	}
	f.setW("2", "@window_pr_num", "")
	f.setW("2", "@window_pr_glyph", "")
	if rows := f.entry(t, 2); len(rows) != 1 {
		t.Errorf("empty chip stamps draw %d rows, want 1: %q", len(rows), rows)
	}
	f.setW("2", "@window_icon_display", "ICO")
	f.setW("2", "@window_has_agent", "1")
	// crew name (identity) beside an icon (status) is now a three-row card.
	rows := f.entry(t, 2)
	if len(rows) != 3 {
		t.Fatalf("icon with codename draws %d rows, want 3: %q", len(rows), rows)
	}
	// The crew name keeps a trailing separator space that frameContent cannot trim.
	if got, want := strings.TrimRight(plain(rows[0]), " "), "ghost"; got != want {
		t.Errorf("line 1 = %q, want %q (no stray space)", got, want)
	}
	if got, want := plain(rows[1]), "ICO"; got != want {
		t.Errorf("line 2 = %q, want %q", got, want)
	}
}

// The icon alone is not metadata: a plain window with one stays a single row,
// the icon between "N: " and the title. Metadata beside it keeps two rows, the
// icon on line 1.
func TestSideStatusRowIconOnlyIsOneRow(t *testing.T) {
	f := newSideFixture(t)
	f.plainWindow("2")
	f.setW("2", "@window_icon_display", "ICOX")
	rows := f.entry(t, 2)
	if len(rows) != 1 {
		t.Fatalf("icon-only window draws %d rows, want 1: %q", len(rows), rows)
	}
	if got, want := plain(rows[0]), "ICOX title2"; got != want {
		t.Errorf("icon-only row = %q, want %q", got, want)
	}
	f.setW("2", "@window_has_agent", "1")
	rows = f.entry(t, 2)
	if len(rows) != 3 {
		t.Fatalf("icon with codename draws %d rows, want 3: %q", len(rows), rows)
	}
	// The crew name keeps a trailing separator space that frameContent cannot trim.
	if got, want := strings.TrimRight(plain(rows[0]), " "), "ghost"; got != want {
		t.Errorf("line 1 = %q, want %q", got, want)
	}
	if got, want := plain(rows[1]), "ICOX"; got != want {
		t.Errorf("line 2 = %q, want %q", got, want)
	}
}

// A repo tag beside only an icon drops on overflow: the icon is the line-1
// content that stays.
func TestSideStatusRowRepoBesideIconDrops(t *testing.T) {
	f := newSideFixture(t)
	f.plainWindow("2")
	f.setW("2", "@crew_repo", "dispatcher-long-repo")
	f.setW("2", "@window_icon_display", "ICO")
	f.run("set-option", "-g", "side-status-width", "20")
	rows := f.entry(t, 2)
	if len(rows) != 3 {
		t.Fatalf("repo beside icon draws %d rows, want 3: %q", len(rows), rows)
	}
	// The repo is line 1's only segment now that the icon moved to line 2, so
	// seg3 keeps it and the clip trims it to the card width.
	if got := plain(rows[0]); !strings.HasPrefix(got, "dispatcher-") || !strings.HasSuffix(got, "…") {
		t.Errorf("line 1 = %q, want the clipped repo tag kept", got)
	}
	if got, want := plain(rows[1]), "ICO"; got != want {
		t.Errorf("line 2 = %q, want %q", got, want)
	}
	if n := utf8.RuneCountInString(plain(rows[0])); n > 19 {
		t.Errorf("line 1 is %d cells, want <= 19", n)
	}
}

// An icon-only one-row window charges its icon and the space after it to the
// title, so the long title is clipped and the row stays inside the sidebar.
func TestSideStatusRowIconOnlyWidths(t *testing.T) {
	f := newSideFixture(t)
	f.plainWindow("2")
	f.setW("2", "@window_icon_display", "ICON")
	f.setW("2", "@window_label_rest_long", " "+strings.Repeat("t", 80))
	for _, zoomed := range []bool{false, true} {
		if zoomed {
			f.zoom("2")
		}
		for _, width := range []int{20, cfgWidth, 60} {
			f.run("set-option", "-g", "side-status-width", strconv.Itoa(width))
			rows := f.entry(t, 2)
			if len(rows) != 1 {
				t.Fatalf("zoomed %v width %d: draws %d rows, want 1: %q", zoomed, width, len(rows), rows)
			}
			got := plain(rows[0])
			if n := utf8.RuneCountInString(got); n > width-1 {
				t.Errorf("zoomed %v width %d: row is %d cells, want <= %d: %q", zoomed, width, n, width-1, got)
			}
			if !strings.HasPrefix(got, "ICON t") {
				t.Errorf("zoomed %v width %d: row = %q, want the title after the icon", zoomed, width, got)
			}
		}
	}
}

// The PR icon is a user option: an ASCII digit in it is dropped from the icon
// side instead of leaking into the number, and an empty icon draws no space
// before the number.
func TestSideStatusRowPRChipIconEdgeCases(t *testing.T) {
	f := newSideFixture(t)
	f.plainWindow("2")
	f.stampChip("2", "1366")
	f.setW("2", "@window_pr_num", "PR21366")
	if got, want := plain(f.rows(t)[2]), "PPR 1366"; got != want {
		t.Errorf("digit-in-icon line 1 = %q, want %q", got, want)
	}
	f.setW("2", "@window_pr_num", "1366")
	if got, want := plain(f.rows(t)[2]), "P1366"; got != want {
		t.Errorf("empty-icon line 1 = %q, want %q (no space)", got, want)
	}
}

// The chip's extra cell is charged to the repo-drop math: `used` needs the icon
// and age (now on line 2) as well as line 1's segments, so the boundary is the
// total of both content lines; the chip's space moves it one cell later.
func TestSideStatusRowPRChipSpaceIsCharged(t *testing.T) {
	f := newSideFixture(t)
	f.setW("0", "@window_label_id", "\U000F02A4 #1999")
	f.setW("0", "@window_icon_display", "I")
	f.setW("0", "@window_claude_ago", "12m")
	f.stampChip("0", "2003")
	f.run("set-option", "-g", "side-status-width", "60")
	rows := f.entry(t, 0)
	if len(rows) != 3 {
		t.Fatalf("identity+status card draws %d rows, want 3: %q", len(rows), rows)
	}
	const want = "ember dispatcher \U000F02A4 #1999 P" + prIcon + " 2003"
	if got := plain(rows[0]); got != want {
		t.Fatalf("line 1 = %q, want %q", got, want)
	}
	if got, want := plain(rows[1]), "I 12m"; got != want {
		t.Fatalf("line 2 = %q, want %q", got, want)
	}
	full := utf8.RuneCountInString(plain(rows[0])) + utf8.RuneCountInString(plain(rows[1]))
	for _, tc := range []struct {
		width    int
		wantRepo bool
	}{
		{full + 4, false},
		{full + 5, false},
		{full + 6, true},
	} {
		f.run("set-option", "-g", "side-status-width", strconv.Itoa(tc.width))
		if has := strings.Contains(plain(f.entry(t, 0)[0]), "dispatcher"); has != tc.wantRepo {
			t.Errorf("width %d (content is %d cells): repo shown = %v, want %v", tc.width, full, has, tc.wantRepo)
		}
	}
}

// A window with both identity items (crew name, repo, host, issue id, PR chip)
// and status items (icon, age) draws three content rows: identity, status,
// title. Clearing the status items drops it to two rows; clearing everything to
// one.
func TestSideStatusRowThreeRows(t *testing.T) {
	f := newSideFixture(t)
	// Wide enough that seg3 is not forced to drop the repo tag.
	f.run("set-option", "-g", "side-status-width", "60")
	f.setW("1", "@window_icon_display", "ICO")
	f.setW("1", "@window_claude_ago", "9m")
	f.setW("1", "@bridge_pr_number", "430")
	f.setW("1", "@bridge_pr_state", "open")
	f.setW("1", "@window_pr_glyph", "P")
	f.setW("1", "@window_pr_num", prIcon+"430")

	rows := f.entry(t, 1)
	if len(rows) != 3 {
		t.Fatalf("identity+status window draws %d rows, want 3: %q", len(rows), rows)
	}
	identity := plain(rows[0])
	for _, w := range []string{"orion ", "nix-config ", "RMT tp-g6 ", "#7", "P" + prIcon + " 430"} {
		if !strings.Contains(identity, w) {
			t.Errorf("line 1 %q lacks %q", identity, w)
		}
	}
	for _, bad := range []string{"ICO", "9m"} {
		if strings.Contains(identity, bad) {
			t.Errorf("line 1 %q carries the status item %q", identity, bad)
		}
	}
	if got, want := identity, "orion nix-config RMT tp-g6 #7 P"+prIcon+" 430"; got != want {
		t.Errorf("line 1 = %q, want %q", got, want)
	}
	if got, want := plain(rows[1]), "ICO 9m"; got != want {
		t.Errorf("line 2 = %q, want %q", got, want)
	}
	if got, want := plain(rows[2]), "title1"; got != want {
		t.Errorf("line 3 = %q, want %q", got, want)
	}

	// Clearing the status items leaves the identity: two rows.
	f.setW("1", "@window_icon_display", "")
	f.setW("1", "@window_claude_ago", "")
	rows = f.entry(t, 1)
	if len(rows) != 2 {
		t.Fatalf("identity-only window draws %d rows, want 2: %q", len(rows), rows)
	}
	if got := plain(rows[0]); !strings.Contains(got, "orion") {
		t.Errorf("identity lost: %q", got)
	}
	if got, want := plain(rows[1]), "title1"; got != want {
		t.Errorf("title line = %q, want %q", got, want)
	}

	// Clearing everything leaves a single row.
	f.plainMirror("1")
	f.setW("1", "@bridge_pr_number", "")
	f.setW("1", "@window_pr_glyph", "")
	f.setW("1", "@window_pr_num", "")
	rows = f.entry(t, 1)
	if len(rows) != 1 {
		t.Fatalf("plain window draws %d rows, want 1: %q", len(rows), rows)
	}
	if got, want := plain(rows[0]), "title1"; got != want {
		t.Errorf("one-row window = %q, want %q", got, want)
	}
}

// The frame takes the window's crew colour when it has one: @crew_color on a
// local agent window, @bridge_crew_color on a mirror. A window with neither
// keeps @og_c_dim (non-current) or @thm_mauve (current).
func TestSideStatusRowCrewFrameColour(t *testing.T) {
	f := newSideFixture(t)
	f.setW("0", "@window_has_agent", "1")
	f.setW("0", "@crew_color", "#112233")
	f.setW("1", "@bridge_crew_color", "#445566")

	// The production frame predicate, evaluated on the window in context.
	borderOf := func(idx string, current bool) string {
		crewColor := "#{?@bridge_crew_color,#{@bridge_crew_color},#{?@window_has_agent,#{@crew_color},}}"
		fallback := "#{@og_c_dim}"
		if current {
			fallback = "#{@thm_mauve}"
		}
		expr := "#{?" + crewColor + ",#[fg=" + crewColor + "#,bg=#{@thm_bg}#,nobold]," +
			"#[fg=" + fallback + "#,bg=#{@thm_bg}#,nobold]}"
		return f.run("display-message", "-p", "-t", "side:"+idx, expr)
	}
	// Evaluate each distinct style once, then require them distinct so the
	// assertions cannot pass vacuously.
	crew0 := borderOf("0", false)
	dim := borderOf("2", false)
	mauve := borderOf("2", true)
	if crew0 == dim || crew0 == mauve || dim == mauve {
		t.Fatalf("frame styles are not distinct: crew=%q dim=%q mauve=%q", crew0, dim, mauve)
	}
	cutRight := func(row string) (string, bool) {
		for _, suffix := range []string{" │#[norange]", " ┃#[norange]"} {
			if tail, ok := strings.CutSuffix(row, suffix); ok {
				return tail, true
			}
		}
		return "", false
	}
	for _, cur := range []int{0, 1, 2} {
		f.run("select-window", "-t", "side:"+strconv.Itoa(cur))
		for _, e := range f.entries(t) {
			idx := strconv.Itoa(e.idx)
			want := borderOf(idx, e.idx == cur)
			for n, row := range e.raw {
				_, rest, _ := strings.Cut(row, "]")
				if !strings.HasPrefix(rest, want) {
					t.Errorf("current %d window %d row %d: left frame is not %q: %q", cur, e.idx, n, want, row)
				}
				if tail, ok := cutRight(row); ok && !strings.HasSuffix(tail, want) {
					t.Errorf("current %d window %d row %d: right frame is not %q: %q", cur, e.idx, n, want, row)
				}
			}
		}
	}
	// A window with a crew colour carries it on the frame even when the card is
	// not the current one, and the current fallback is mauve, not dim.
	f.run("select-window", "-t", "side:2")
	for _, e := range f.entries(t) {
		if e.idx != 0 {
			continue
		}
		if !strings.Contains(e.raw[0], "#112233") {
			t.Errorf("window 0 frame lost its crew colour while non-current: %q", e.raw[0])
		}
	}
	if got := borderOf("2", true); got == dim {
		t.Errorf("current fallback is dim, want mauve: %q", got)
	}
}

// Only the current card draws the heavy frame and the ▌ margin cell, on every
// row. Other cards stay light and carry no marker.
func TestSideStatusRowActiveCardMark(t *testing.T) {
	f := newSideFixture(t)
	check := func(cur int) {
		t.Helper()
		for _, e := range f.entries(t) {
			active := e.idx == cur
			top, bottom := plain(e.raw[0]), plain(e.raw[len(e.raw)-1])
			if active {
				if !strings.HasPrefix(top, "▌┏") || !strings.HasSuffix(top, "┓") {
					t.Errorf("current %d window %d top = %q, want the heavy frame with the margin mark", cur, e.idx, top)
				}
				if !strings.HasPrefix(bottom, "▌┗") || !strings.HasSuffix(bottom, "┛") {
					t.Errorf("current %d window %d bottom = %q, want the heavy frame with the margin mark", cur, e.idx, bottom)
				}
				for n, row := range e.raw[1 : len(e.raw)-1] {
					if p := plain(row); !strings.HasPrefix(p, "▌┃ ") || !strings.HasSuffix(p, " ┃") {
						t.Errorf("current %d window %d content row %d = %q, want the heavy side from the margin", cur, e.idx, n, p)
					}
				}
			} else {
				for _, row := range []string{top, bottom} {
					if strings.Contains(row, "▌") {
						t.Errorf("non-current window %d carries the margin mark: %q", e.idx, row)
					}
				}
				if strings.ContainsAny(top, "┏┓┗┛━┃") || strings.ContainsAny(bottom, "┏┓┗┛━┃") {
					t.Errorf("non-current window %d draws the heavy frame: %q / %q", e.idx, top, bottom)
				}
				if !strings.HasPrefix(top, " ╭") || !strings.HasPrefix(bottom, " ╰") {
					t.Errorf("non-current window %d frame = %q / %q, want the light one", e.idx, top, bottom)
				}
				for n, row := range e.raw[1 : len(e.raw)-1] {
					if p := plain(row); !strings.HasPrefix(p, " │ ") || strings.ContainsAny(p, "┃▌") {
						t.Errorf("non-current window %d content row %d = %q, want the light side", e.idx, n, p)
					}
				}
			}
		}
	}
	for _, cur := range []int{1, 0, 2} {
		f.run("select-window", "-t", "side:"+strconv.Itoa(cur))
		check(cur)
	}
}

// Whatever the stamps, no row of any card overflows the border: every row is
// exactly side-status-width - 1 display cells and ends in that card's right
// frame char, at widths 10..60, with the prefix held or released.
func TestSideStatusRowNoRowOverflowsBorder(t *testing.T) {
	f := newSideFixture(t)
	// Window 1 (a mirror) gets every identity and status item: the widest shape.
	f.setW("1", "@window_label_id", "\U000F02A4 #1999")
	f.setW("1", "@window_icon_display", "I I")
	f.setW("1", "@window_claude_ago", "12m")
	f.setW("1", "@bridge_pr_number", "430")
	f.setW("1", "@bridge_pr_state", "open")
	f.setW("1", "@window_pr_glyph", " P ")
	f.setW("1", "@window_pr_num", prIcon+"430")
	for _, prefixed := range []bool{false, true} {
		f.prefix(prefixed)
		for _, width := range []int{10, 20, 35, 60} {
			f.run("set-option", "-g", "side-status-width", strconv.Itoa(width))
			for _, e := range f.entries(t) {
				active := e.idx == 0
				for n, raw := range e.raw {
					runes := []rune(plain(raw))
					if len(runes) != width-1 {
						t.Errorf("prefixed %v width %d window %d row %d is %d cells, want %d: %q", prefixed, width, e.idx, n, len(runes), width-1, string(runes))
						continue
					}
					wantEnd := "│"
					if active {
						wantEnd = "┃"
					}
					switch n {
					case 0:
						if active {
							wantEnd = "┓"
						} else {
							wantEnd = "╮"
						}
					case len(e.raw) - 1:
						if active {
							wantEnd = "┛"
						} else {
							wantEnd = "╯"
						}
					}
					if got := string(runes[len(runes)-1]); got != wantEnd {
						t.Errorf("prefixed %v width %d window %d row %d ends in %q, want %q: %q", prefixed, width, e.idx, n, got, wantEnd, string(runes))
					}
				}
			}
		}
	}
}

// The index sits on the card's top border in both prefix states: the top rule is
// width-1 cells with its right corner in the content rows' column, carries " N "
// right-aligned against that corner in both, and the content rows never change.
func TestSideStatusRowIndexOnTopBorder(t *testing.T) {
	f := newSideFixture(t)
	type window struct {
		content []string
		top     []rune
	}
	snapshot := func() map[int]window {
		out := map[int]window{}
		for _, e := range f.entries(t) {
			var w window
			for _, r := range e.rows {
				w.content = append(w.content, plain(r))
			}
			w.top = []rune(plain(e.raw[0]))
			out[e.idx] = w
		}
		return out
	}
	for _, width := range []int{10, 20, 35, 60} {
		f.run("set-option", "-g", "side-status-width", strconv.Itoa(width))
		f.prefix(false)
		off := snapshot()
		f.prefix(true)
		on := snapshot()
		for idx, o := range off {
			got, ok := on[idx]
			if !ok {
				t.Errorf("width %d: window %d missing with the prefix on", width, idx)
				continue
			}
			if len(o.content) != len(got.content) {
				t.Errorf("width %d window %d: %d content rows off, %d on", width, idx, len(o.content), len(got.content))
				continue
			}
			for i := range o.content {
				if o.content[i] != got.content[i] {
					t.Errorf("width %d window %d row %d: content changed with the prefix: %q vs %q", width, idx, i, o.content[i], got.content[i])
				}
			}
			for _, top := range [][]rune{o.top, got.top} {
				if len(top) != width-1 {
					t.Errorf("width %d window %d: top rule is %d cells, want %d: %q", width, idx, len(top), width-1, string(top))
					continue
				}
				corner := "╮"
				if idx == 0 {
					corner = "┓"
				}
				if got := string(top[len(top)-1]); got != corner {
					t.Errorf("width %d window %d: top rule ends in %q, want the right corner %q", width, idx, got, corner)
				}
			}
			if want := " " + strconv.Itoa(idx) + " "; !strings.Contains(string(o.top), want) {
				t.Errorf("width %d window %d: top rule lacks %q with the prefix off: %q", width, idx, want, string(o.top))
			}
			if want := " " + strconv.Itoa(idx) + " "; !strings.Contains(string(got.top), want) {
				t.Errorf("width %d window %d: top rule lacks %q: %q", width, idx, want, string(got.top))
			}
			// The index sits at the right end: the top rule ends with the index,
			// one rule dash and the card's right corner, so a left-aligned index
			// (╭ 3 ──────╮) fails even though the cell count and corner hold.
			corner := "╮"
			rule := "─"
			if idx == 0 {
				corner = "┓"
				rule = "━"
			}
			if want := " " + strconv.Itoa(idx) + " " + rule + corner; !strings.HasSuffix(string(got.top), want) {
				t.Errorf("width %d window %d: top rule does not end with the right-aligned index %q: %q", width, idx, want, string(got.top))
			}
		}
	}
}

// Bytes and calls of format expansion tmux may do for the row on the worst-case
// fixture: every window a crew card (a local worker with a chip and a long title,
// a placed mirror with host and chip, a second local worker), on a pane tall
// enough for the gap and the title wrap. tmux abandons an expansion past 100 ms
// (FORMAT_TIME_LIMIT) and the rest of the row expands to nothing; time is not
// deterministic, so bytes and the number of expansions (about 0.5-1 us each)
// stand in for it. main at 68b1955c was 418 KB, 1301 expansions and ~2.3 ms per
// expansion of the row (Linux, raw tmux) on a three-window fixture of plain
// cards (about 309 expansions a card); a crew card costs about 1280 (the borders
// measure the badge, repo and host widths, and the wrapped title adds rows), so
// this worst case was 408 KB and 3974 expansions before the word-boundary
// wrap (#1473), whose cut piece (about 140 expansions a wrapped card) brings it to
// 427 KB and 4733, and the S / shifted-number index label (#1486; a piece of its
// own, expanded per #{E:} use) to 434 KB and 4858. Pieces behind #{E:} stop each
// ancestor re-scanning its whole text; never #{w:} a content row.
const (
	sideRowExpansionBudget = 440_000
	sideRowExpansionCalls  = 4_900
)

// tmux -v logs every format it expands ("#  expanding format: <template>") on
// stdout ahead of the result, so summing the templates counts the work done.
func TestSideStatusRowExpansionBudget(t *testing.T) {
	f := newSideFixture(t)
	// Every window is a crew card: 0 a local worker with a chip and a long title, 1
	// the placed mirror (host) with a chip, 2 a second local worker.
	f.crewWorker()
	f.crewMirror()
	for _, idx := range []string{"0", "1", "2"} {
		f.stampChip(idx, "123")
		f.setW(idx, "@window_label_rest_long", " "+strings.Repeat("title ", 10))
	}
	for k, v := range map[string]string{
		"@crew_phase": "review", "@crew_phase_step": "5/6", "@crew_ac": "7/7",
		"@crew_model_short": "neon", "@crew_tier": "std",
		"@window_icon_display": "X", "@window_claude_ago": "3m",
	} {
		f.setW("2", k, v)
	}
	f.height(40)
	got, calls := 0, 0
	for line := range strings.SplitSeq(f.run("display-message", "-v", "-p", "-t", "side:", f.row), "\n") {
		if !strings.HasPrefix(line, "#") {
			continue
		}
		if _, tmpl, ok := strings.Cut(line, "expanding format: "); ok {
			got += len(tmpl)
			calls++
		}
	}
	if got == 0 {
		t.Fatal("no `expanding format:` lines in display-message -v output")
	}
	if got >= sideRowExpansionBudget || calls >= sideRowExpansionCalls {
		t.Errorf("row expands %d bytes of format in %d expansions, want under %d and %d: tmux abandons a format expansion that takes over 100 ms (FORMAT_TIME_LIMIT), which truncates the side-status row on a slow machine; bytes and expansion calls stand in for time; keep long text in an @og_side_row_* piece named by #{E:} so ancestors do not re-scan it, and never measure a content row's width by expanding it a second time (#{w:...})", got, calls, sideRowExpansionBudget, sideRowExpansionCalls)
	}
}

// The active card's index is a reverse-video chip (bold, the card's own accent
// colour); every other card keeps a plain index. The chip is as wide as the
// plain index, so TestSideStatusRowIndexOnTopBorder's width math still holds.
func TestSideStatusRowActiveIndexChip(t *testing.T) {
	f := newSideFixture(t)
	const chip = "#[reverse,bold] "
	top := func(idx int) string {
		for _, e := range f.entries(t) {
			if e.idx == idx {
				return e.raw[0]
			}
		}
		t.Fatalf("window %d draws no rows", idx)
		return ""
	}
	// 0 is a local worker, 1 a placed mirror, 2 a plain window.
	for _, active := range []int{0, 1, 2} {
		f.run("select-window", "-t", "side:"+strconv.Itoa(active))
		for idx := range 3 {
			got := top(idx)
			has := strings.Contains(got, chip+strconv.Itoa(idx)+" #[noreverse,nobold]")
			if idx == active && !has {
				t.Errorf("active window %d: top rule lacks the index chip: %q", idx, got)
			}
			if idx != active && (has || strings.Contains(got, "reverse")) {
				t.Errorf("window %d (active %d): inactive top rule carries the chip: %q", idx, active, got)
			}
		}
	}
}

// A two-digit active index keeps the card at width: the fill subtracts the
// chip's three-plus cells exactly.
func TestSideStatusRowActiveIndexChipTwoDigits(t *testing.T) {
	f := newSideFixture(t)
	for i := 3; i <= 10; i++ {
		f.run("new-window", "-d", "-t", "side:", "-n", "SENTINELNAME")
	}
	f.run("select-window", "-t", "side:10")
	for _, e := range f.entries(t) {
		if e.idx != 10 {
			continue
		}
		top := plain(e.raw[0])
		if !strings.HasSuffix(top, " 10 ━┓") {
			t.Errorf("window 10 top rule = %q, want it to end ` 10 ━┓`", top)
		}
		if got, want := utf8.RuneCountInString(top), cfgWidth-1; got != want {
			t.Errorf("window 10 top rule is %d cells, want %d: %q", got, want, top)
		}
		return
	}
	t.Fatal("window 10 draws no rows")
}
