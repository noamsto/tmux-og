package render

import (
	"os"
	"path/filepath"
	"regexp"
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
	run("new-session", "-d", "-s", "side", "-c", sessDir, "-n", "SENTINELNAME")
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
		set(idx, "@window_icon_display", "ICO"+idx)
		set(idx, "@window_claude_ago", "ago"+idx)
	}
	set("0", "@crew_name", "ember")
	set("0", "@window_has_agent", "1")
	set("0", "@crew_repo", "dispatcher")
	set("1", "@bridge_win", "1")
	set("1", "@bridge_placed", "1")
	set("1", "@bridge_host", "tp-g6")
	set("1", "@bridge_repo", "noamsto/nix-config")
	set("1", "@bridge_crew_name", "orion")
	set("2", "@crew_name", "ghost")
	run("select-window", "-t", "side:0")
	// #{client_prefix} is client state a detached display-message cannot set, so
	// @og_prefix_probe stands in for it: the row is sourced with every occurrence
	// replaced. The default stands in for a held prefix, so the index-tuned
	// expectations hold; a test that wants it released calls prefix(false).
	run("set-option", "-g", "@og_prefix_probe", "1")
	// The row outgrows the client's command size limit (a display-message
	// argument), so it reaches the server as a config file, as it does in the conf.
	conf := filepath.Join(dir, "row.conf")
	row := strings.ReplaceAll(sideStatusRow(sideCfg()), "#{client_prefix}", "#{@og_prefix_probe}")
	line := `set -g @og_row "` + quoteConfigString(row) + "\"\n"
	if err := os.WriteFile(conf, []byte(line), 0o600); err != nil {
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
	raw  []string
	rows []string
}

// frameContent strips the left "│ " and right pad plus " │" from a content row,
// keeping the content's own styles.
func frameContent(t *testing.T, raw string) string {
	t.Helper()
	_, s, ok := strings.Cut(raw, " │ ")
	if !ok {
		t.Fatalf("content row has no left border: %q", raw)
	}
	s, ok = strings.CutSuffix(s, " │#[norange]")
	if !ok {
		t.Fatalf("content row has no right border: %q", raw)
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
// border, one or two content rows and a bottom border.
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
		if m == nil {
			t.Fatalf("row carries no window range: %q", row)
		}
		idx, err := strconv.Atoi(m[1])
		if err != nil {
			t.Fatal(err)
		}
		if n := len(out); n == 0 || out[n-1].idx != idx || strings.HasPrefix(plain(row), " ╭") {
			out = append(out, sideEntry{idx: idx})
		}
		e := &out[len(out)-1]
		e.raw = append(e.raw, row)
		if strings.HasPrefix(plain(row), " │ ") {
			e.rows = append(e.rows, frameContent(t, row))
		}
	}
	for _, e := range out {
		if len(e.rows) < 1 || len(e.rows) > 2 || len(e.raw) != len(e.rows)+2 {
			t.Fatalf("window %d draws %d rows (%d content), want top, 1 or 2 content, bottom: %q", e.idx, len(e.raw), len(e.rows), e.raw)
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

// plainWindow strips window idx of every line-1 segment the fixture stamps.
func (f *sideFixture) plainWindow(idx string) {
	for _, k := range []string{"@window_label_id", "@window_icon_display", "@window_claude_ago"} {
		f.setW(idx, k, "")
	}
}

// plainMirror does the same for a mirror, which also draws the bridge fields.
func (f *sideFixture) plainMirror(idx string) {
	f.plainWindow(idx)
	for _, k := range []string{"@bridge_placed", "@bridge_crew_name", "@bridge_host", "@bridge_repo"} {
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
				if tail, ok := strings.CutSuffix(row, " │#[norange]"); ok && !strings.HasSuffix(tail, want) {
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
	for _, width := range []int{38, cfgWidth, 45, 60} {
		f.run("set-option", "-g", "side-status-width", strconv.Itoa(width))
		for _, e := range f.entries(t) {
			for n, raw := range e.raw {
				row := []rune(plain(raw))
				if len(row) != width-1 {
					t.Errorf("width %d window %d row %d is %d cells, want %d: %q", width, e.idx, n, len(row), width-1, string(row))
					continue
				}
				wantEnd := "│"
				switch n {
				case 0:
					wantEnd = "╮"
				case len(e.raw) - 1:
					wantEnd = "╯"
				}
				if got := string(row[len(row)-1]); got != wantEnd {
					t.Errorf("width %d window %d row %d ends in %q, want %q: %q", width, e.idx, n, got, wantEnd, string(row))
				}
			}
			if top := plain(e.raw[0]); !strings.HasPrefix(top, " ╭─") || strings.Contains(strings.TrimSuffix(strings.TrimPrefix(top, " ╭"), "╮"), "│") {
				t.Errorf("width %d window %d top border = %q", width, e.idx, top)
			}
			if bottom := plain(e.raw[len(e.raw)-1]); !strings.HasPrefix(bottom, " ╰─") {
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
	if got := plain(rows[0]); got != "2: title2" {
		t.Errorf("plain row = %q, want %q", got, "2: title2")
	}
	if bare := regexp.MustCompile(`^\d+: *$`); bare.MatchString(plain(rows[0])) {
		t.Errorf("bare index row: %q", rows[0])
	}
	// Its neighbours keep two rows.
	for _, idx := range []int{0, 1} {
		if n := len(f.entry(t, idx)); n != 2 {
			t.Errorf("window %d draws %d rows, want 2", idx, n)
		}
	}
}

// The window index is client state: it is drawn only while the prefix is held,
// and every width charge measures the same conditional, so the right border
// stays in one column in both states. #{client_prefix} is always empty in the
// detached display-message these fixtures use, so @og_prefix_probe stands in.
func TestSideStatusRowIndexOnlyWithPrefix(t *testing.T) {
	f := newSideFixture(t)
	// Window 0 keeps a repo tag (the base fixture stamps @crew_repo dispatcher), so
	// the repo-drop boundary flips when the index charge appears.
	f.plainWindow("0")
	f.setW("0", "@window_label_id", "#1999")
	// Window 2 is the plain counterexample: an icon and a title, no metadata.
	f.plainWindow("2")
	f.setW("2", "@window_icon_display", "ICOx")
	f.setW("2", "@window_label_rest_long", " title2")
	// Writing those window options triggers the og naming reset, which clears
	// @window_has_agent, so it must be stamped last for the codename to draw.
	f.setW("0", "@window_has_agent", "1")

	// The probe must be the production conditional, not a copy that can drift.
	if !strings.Contains(sideStatusRow(sideCfg()), "#{client_prefix}") {
		t.Errorf("sideStatusRow no longer draws #{client_prefix}")
	}
	noIndex := regexp.MustCompile(`^\d+: `)

	// snapshot records, per window, its content rows and every row's last cell
	// (plain, and its column).
	type window struct {
		rows  []string
		cells []int
		last  []rune
	}
	snapshot := func() map[int]window {
		out := map[int]window{}
		for _, e := range f.entries(t) {
			var w window
			for _, r := range e.rows {
				w.rows = append(w.rows, plain(r))
			}
			for _, raw := range e.raw {
				r := []rune(plain(raw))
				if len(r) == 0 {
					continue // no row is blank now, but skip one defensively
				}
				w.cells = append(w.cells, len(r))
				w.last = append(w.last, r[len(r)-1])
			}
			out[e.idx] = w
		}
		return out
	}

	f.prefix(false)
	off := snapshot()
	if got := off[2].rows[0]; got != "ICOx title2" || noIndex.MatchString(got) {
		t.Errorf("prefix off: one-row window = %q, want %q with no index", got, "ICOx title2")
	}
	if l := off[0].rows; len(l) != 2 || noIndex.MatchString(l[0]) || !strings.Contains(l[0], "ember") {
		t.Errorf("prefix off: two-row window = %q, want line 1 metadata with no index", l)
	} else if l[1] != "title0" {
		t.Errorf("prefix off: line 2 = %q, want the title at the content edge", l[1])
	}

	f.prefix(true)
	on := snapshot()
	if got, want := on[2].rows[0], "2: ICOx title2"; got != want {
		t.Errorf("prefix on: one-row window = %q, want %q", got, want)
	}
	if l := on[0].rows; len(l) != 2 || !strings.HasPrefix(l[0], "0: ") || strings.Contains(l[0], "title") {
		t.Errorf("prefix on: two-row window = %q, want line 1 metadata after the index", l)
	} else if l[1] != "title0" {
		t.Errorf("prefix on: line 2 = %q, want the title at the content edge", l[1])
	}

	// Every window keeps its shape, and every row puts its right border in the same
	// column, in both states.
	for idx, o := range off {
		got := on[idx]
		if len(o.rows) != len(got.rows) {
			t.Errorf("window %d: %d rows with the prefix off, %d on", idx, len(o.rows), len(got.rows))
			continue
		}
		for n := range o.cells {
			if o.cells[n] != got.cells[n] || o.last[n] != got.last[n] {
				t.Errorf("window %d row %d: right border %q at %d cells with the prefix off, %q at %d on", idx, n, o.last[n], o.cells[n], got.last[n], got.cells[n])
			}
		}
	}

	// The index charge flips the repo-drop boundary: at a width where the row fits
	// without the index the tag is shown, and once the index is charged it drops.
	f.run("set-option", "-g", "side-status-width", "30")
	f.prefix(false)
	kept := strings.Contains(plain(f.entry(t, 0)[0]), "dispatcher")
	f.prefix(true)
	dropped := strings.Contains(plain(f.entry(t, 0)[0]), "dispatcher")
	if !kept || dropped {
		t.Errorf("repo tag at width 30: prefix off kept = %v (want true), on kept = %v (want false)", kept, dropped)
	}
}

func TestSideStatusRowAgentWindowTwoRows(t *testing.T) {
	f := newSideFixture(t)
	for _, e := range f.entries(t) {
		if len(e.rows) != 2 {
			t.Fatalf("window %d draws %d rows, want 2: %q", e.idx, len(e.rows), e.rows)
		}
		idx := strconv.Itoa(e.idx)
		if got := plain(e.rows[0]); !strings.HasPrefix(got, idx+": ") || strings.Contains(got, "title") {
			t.Errorf("window %d line 1 = %q", e.idx, got)
		}
		if got, want := plain(e.rows[1]), "title"+idx; got != want {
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
		if got := plain(rows[0]); !strings.HasPrefix(got, n+": ") {
			t.Errorf("window %d line 1 = %q, want prefix %q", idx, got, n+": ")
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
	const repo = "a-rather-long-repo-name"
	f.setW("2", "@crew_repo", repo)
	f.run("set-option", "-g", "side-status-width", "20")
	rows := f.entry(t, 2)
	if len(rows) != 2 {
		t.Fatalf("repo-only window draws %d rows, want 2: %q", len(rows), rows)
	}
	bare := regexp.MustCompile(`^\d+: *$`)
	for _, row := range rows {
		if bare.MatchString(plain(row)) {
			t.Errorf("bare index row: %q", plain(row))
		}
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
	if rows := f.entry(t, 1); len(rows) != 1 || plain(rows[0]) != "1: title1" {
		t.Errorf("plain mirror = %q, want one row %q", rows, "1: title1")
	}
	f.setW("1", "@bridge_crew_name", "orion")
	rows := f.entry(t, 1)
	if len(rows) != 2 || !strings.Contains(plain(rows[0]), "orion") {
		t.Errorf("mirror with a crew name = %q, want two rows", rows)
	}
	f.setW("1", "@bridge_crew_name", "")
	f.setW("1", "@bridge_placed", "1")
	f.setW("1", "@bridge_host", "tp-g6")
	rows = f.entry(t, 1)
	if len(rows) != 2 || !strings.Contains(plain(rows[0]), "RMT tp-g6") {
		t.Errorf("placed mirror = %q, want two rows with the host tag", rows)
	}
}

// Every card row of every shape stays within width-1 (its content within
// width-6) at each width, with stamps that
// fit line 1 at the narrowest (line 1 is never clipped, so heavier stamps may
// overflow a narrow sidebar by design).
func TestSideStatusRowWidths(t *testing.T) {
	f := newSideFixture(t)
	long := " " + strings.Repeat("t", 80)
	for _, idx := range []string{"0", "1", "2"} {
		f.setW(idx, "@window_label_rest_long", long)
		f.setW(idx, "@window_icon_display", "")
		f.setW(idx, "@window_claude_ago", "")
		f.setW(idx, "@window_label_id", "#7")
	}
	f.setW("1", "@bridge_host", "h")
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
	for _, w := range []string{"0: ", "ember", "dispatcher ", "#1999"} {
		if !strings.Contains(local, w) {
			t.Errorf("local row %q lacks %q", local, w)
		}
	}
	for _, w := range []string{"1: ", "orion", "nix-config ", "RMT tp-g6", "#7"} {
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
	got, title := plain(l[0]), plain(l[1])
	if n := utf8.RuneCountInString(got); n > innerWidth {
		t.Errorf("line 1 is %d cells, want <= %d: %q", n, innerWidth, got)
	}
	if n := utf8.RuneCountInString(title); n != innerWidth {
		t.Errorf("line 2 is %d cells, want exactly %d: %q", n, innerWidth, title)
	}
	if !strings.HasSuffix(title, "…") || strings.Contains(title, strings.Repeat("x", 100)) {
		t.Errorf("title not clipped with an ellipsis: %q", title)
	}
	for _, w := range []string{"2: ", "#12", "ICO2", "\U000F004C", "ago2", "X " + prIcon + " 430"} {
		if !strings.Contains(got, w) {
			t.Errorf("line 1 lacks %q: %q", w, got)
		}
	}
	if strings.Contains(got, "…") {
		t.Errorf("line 1 carries the title ellipsis: %q", got)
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

	for _, tc := range []struct {
		width    string
		wantRepo bool
	}{
		{"41", false},
		{"44", false},
		{"45", false},
		{"46", true},
		{"60", true},
	} {
		f.run("set-option", "-g", "side-status-width", tc.width)
		l := f.lines(t)[0]
		got, title := plain(l[0]), plain(l[1])
		for _, w := range []string{"0: ember ", issue, "I", "12m", chip} {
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
		if !strings.Contains(title, "tt") {
			t.Errorf("width %s: title missing from line 2: %q", tc.width, title)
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
	got, title := plain(l[0]), plain(l[1])
	if !strings.Contains(got, "dispatcher ") || !strings.Contains(title, "readable title here") {
		t.Errorf("repo or readable title lost: %q / %q", got, title)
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
	got := plain(l[0])
	for _, w := range []string{"1: orion ", "RMT tp-g6 ", "#7", "ago1", "P" + prIcon + " 2003"} {
		if !strings.Contains(got, w) {
			t.Errorf("bridged row %q lacks %q", got, w)
		}
	}
	// Deliberate: host tag + crew name + issue id + age + chip overflow the
	// 34-cell inner width at the default width 40 (mirror users raise the width),
	// so the pad is negative and the card's right border is the cell tmux clips
	// (the 42-cell mirror row in the README is what loses its chip tail). Pin the
	// measured size so a further cut fails;
	// the chip's icon-number space made it one over (it was 34).
	if n := utf8.RuneCountInString(got); n != innerWidth+1 {
		t.Errorf("bridged row is %d cells, want %d (inner width %d): %q", n, innerWidth+1, innerWidth, got)
	}
	if got := plain(l[1]); !strings.HasPrefix(got, "tt") {
		t.Errorf("bridged line 2 = %q", got)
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
		l := f.lines(t)[0]
		n := utf8.RuneCountInString(plain(l[0]))
		// The always-kept segments ("0: ember ", issue id, icon, age, chip) take
		// 29 cells; only a sidebar narrower than that may be overflowed.
		const kept = 29
		if limit := max(width-6, kept); n > limit {
			t.Errorf("width %d: line 1 is %d cells, want <= %d: %q", width, n, limit, plain(l[0]))
		}
		if n := utf8.RuneCountInString(plain(l[1])); n > width-6 {
			t.Errorf("width %d: line 2 is %d cells, want <= %d: %q", width, n, width-6, plain(l[1]))
		}
	}
}

func TestSideStatusRowNoIssueIDHasNoDoubleSpace(t *testing.T) {
	f := newSideFixture(t)
	f.setW("2", "@window_label_id", "")
	if got := plain(f.rows(t)[2]); got != "2: ICO2 ago2" {
		t.Errorf("no-id line 1 = %q, want %q", got, "2: ICO2 ago2")
	}
	f.setW("2", "@window_label_id", "#12")
	if got := plain(f.rows(t)[2]); got != "2: #12 ICO2 ago2" {
		t.Errorf("id line 1 = %q, want %q", got, "2: #12 ICO2 ago2")
	}
}

// A typical row, stamped as reflow stamps it (the PR glyph carries its own
// padding), fits the default width exactly: its content measures the box's
// inner width (cfgWidth-6 cells), so cfgWidth is the smallest width that fits it.
// A longer row or a narrower default makes tmux clip its last cell.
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
	got := plain(f.rows(t)[0])
	if n := utf8.RuneCountInString(got); n != innerWidth {
		t.Errorf("typical line 1 is %d cells, want exactly the default width's inner width of %d: %q", n, innerWidth, got)
	}
	for _, e := range f.entries(t) {
		if e.idx != 0 {
			continue
		}
		if row := plain(e.raw[1]); utf8.RuneCountInString(row) != cfgWidth-1 || !strings.HasSuffix(row, " │") {
			t.Errorf("typical content row = %q, want %d cells ending in the border", row, cfgWidth-1)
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

func TestSideStatusBlockSide(t *testing.T) {
	cfg := sideCfg()
	row := sideStatusRow(cfg)
	want := strings.Join([]string{
		`%if "#{side-status}"`,
		`set -g @og_side_status left`,
		`set -g side-status-width ` + strconv.Itoa(cfgWidth),
		`set -g side-status-style "fg=#{@thm_mauve},bg=#{@thm_bg}"`,
		`set -g side-status-format "` + row + `"`,
		`%endif`,
	}, "\n")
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
	row := sideStatusRow(sideCfg())
	if strings.ContainsAny(row, "\"\\$\n") {
		t.Errorf("row has a character a double-quoted config string would interpret: %q", row)
	}
	if strings.Contains(row, "#W") || strings.Contains(row, "window_name") {
		t.Errorf("row uses the window name: %q", row)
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
			if got := run("show-options", "-gv", "side-status-format"); got != sideStatusRow(cfg) {
				t.Errorf("side-status-format =\n%s\nwant\n%s", got, sideStatusRow(cfg))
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
	if got, want := plain(f.rows(t)[2]), "2: P"+prIcon+" 1366"; got != want {
		t.Errorf("chip line 1 = %q, want %q", got, want)
	}
	f.setW("2", "@window_pr_num", "")
	f.setW("2", "@window_pr_glyph", "")
	if rows := f.entry(t, 2); len(rows) != 1 {
		t.Errorf("empty chip stamps draw %d rows, want 1: %q", len(rows), rows)
	}
	f.setW("2", "@window_icon_display", "ICO")
	f.setW("2", "@window_has_agent", "1")
	if got, want := plain(f.rows(t)[2]), "2: ghost ICO"; got != want {
		t.Errorf("empty chip line 1 = %q, want %q (no stray space)", got, want)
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
	if got, want := plain(rows[0]), "2: ICOX title2"; got != want {
		t.Errorf("icon-only row = %q, want %q", got, want)
	}
	f.setW("2", "@window_has_agent", "1")
	rows = f.entry(t, 2)
	if len(rows) != 2 {
		t.Fatalf("icon with codename draws %d rows, want 2: %q", len(rows), rows)
	}
	if got := plain(rows[0]); !strings.Contains(got, "2: ghost ICOX") {
		t.Errorf("line 1 = %q, want it to contain %q", got, "2: ghost ICOX")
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
	if len(rows) != 2 {
		t.Fatalf("repo beside icon draws %d rows, want 2: %q", len(rows), rows)
	}
	if got, want := plain(rows[0]), "2: ICO"; got != want {
		t.Errorf("line 1 = %q, want %q (repo dropped, icon kept)", got, want)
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
			if !strings.HasPrefix(got, "2: ICON t") {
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
	if got, want := plain(f.rows(t)[2]), "2: PPR 1366"; got != want {
		t.Errorf("digit-in-icon line 1 = %q, want %q", got, want)
	}
	f.setW("2", "@window_pr_num", "1366")
	if got, want := plain(f.rows(t)[2]), "2: P1366"; got != want {
		t.Errorf("empty-icon line 1 = %q, want %q (no space)", got, want)
	}
}

// The chip's extra cell is charged to line 1's overflow math: the repo tag is
// shown from exactly the width at which the whole row, space included, fits the
// inner width (width-6), so the space moves that boundary one cell later.
func TestSideStatusRowPRChipSpaceIsCharged(t *testing.T) {
	f := newSideFixture(t)
	f.setW("0", "@window_label_id", "\U000F02A4 #1999")
	f.setW("0", "@window_icon_display", "I")
	f.setW("0", "@window_claude_ago", "12m")
	f.stampChip("0", "2003")
	f.run("set-option", "-g", "side-status-width", "60")
	got := plain(f.rows(t)[0])
	const want = "0: ember dispatcher \U000F02A4 #1999 I 12mP" + prIcon + " 2003"
	if got != want {
		t.Fatalf("line 1 = %q, want %q", got, want)
	}
	full := utf8.RuneCountInString(want)
	for _, tc := range []struct {
		width    int
		wantRepo bool
	}{
		{full + 4, false},
		{full + 5, false},
		{full + 6, true},
	} {
		f.run("set-option", "-g", "side-status-width", strconv.Itoa(tc.width))
		if has := strings.Contains(plain(f.rows(t)[0]), "dispatcher"); has != tc.wantRepo {
			t.Errorf("width %d (row is %d cells): repo shown = %v, want %v", tc.width, full, has, tc.wantRepo)
		}
	}
}
