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
	cfgWidth = 34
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
	run("set-option", "-g", "side-status-width", "34")
	run("set-option", "-g", "@icon_remote", "RMT")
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
	return &sideFixture{run: run, row: sideStatusRow(sideCfg())}
}

// lines evaluates the format and returns each window's {line 1, line 2} raw
// (header cut).
func (f *sideFixture) lines(t *testing.T) [][2]string {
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
	if len(parts) != 7 {
		t.Fatalf("%d lines, want 6 (two per window): %q", len(parts)-1, parts)
	}
	out := make([][2]string, 0, len(parts)/2)
	for i := 0; i+1 < len(parts); i += 2 {
		out = append(out, [2]string{parts[i], parts[i+1]})
	}
	return out
}

// rows returns line 1 (identity and status) of every window.
func (f *sideFixture) rows(t *testing.T) []string {
	t.Helper()
	lines := f.lines(t)
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		out = append(out, l[0])
	}
	return out
}

// titles returns line 2 (the title) of every window.
func (f *sideFixture) titles(t *testing.T) []string {
	t.Helper()
	lines := f.lines(t)
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		out = append(out, l[1])
	}
	return out
}

func plain(s string) string { return styleRe.ReplaceAllString(s, "") }

func TestSideStatusRowStructure(t *testing.T) {
	f := newSideFixture(t)
	check := func(cur int) {
		t.Helper()
		for i, l := range f.lines(t) {
			for n, line := range l {
				m := rangeRe.FindStringSubmatch(line)
				if m == nil || m[1] != string(rune('0'+i)) {
					t.Errorf("window %d line %d: range = %v, want window|%d", i, n+1, m, i)
				}
				if !strings.HasSuffix(line, "#[norange]") && !strings.HasSuffix(line, "#[norange list=on]") {
					t.Errorf("window %d line %d does not end by closing its range: %q", i, n+1, line)
				}
				if strings.Contains(plain(line), "SENTINELNAME") {
					t.Errorf("window %d line %d draws window_name", i, n+1)
				}
			}
			// list=focus opens the current window's line 1 only; list=on closes
			// its line 2 only.
			if got, want := strings.Contains(l[0], "list=focus"), i == cur; got != want {
				t.Errorf("window %d: line 1 list=focus = %v, want %v", i, got, want)
			}
			if strings.Contains(l[1], "list=focus") || strings.Contains(l[0], "list=on") {
				t.Errorf("window %d: list=focus/list=on on the wrong line: %q", i, l)
			}
			if got, want := strings.HasSuffix(l[1], "#[norange list=on]"), i == cur; got != want {
				t.Errorf("window %d: line 2 ends list=on = %v, want %v: %q", i, got, want, l[1])
			}
		}
	}
	check(0)
	f.run("select-window", "-t", "side:2")
	check(2)
}

func TestSideStatusRowTitleOnLineTwo(t *testing.T) {
	f := newSideFixture(t)
	f.setW("0", "@window_label_rest_long", " leading space title")
	lines := f.lines(t)
	l1, l2 := plain(lines[0][0]), plain(lines[0][1])
	if strings.Contains(l1, "title") {
		t.Errorf("line 1 carries the title: %q", l1)
	}
	if l2 != "    leading space title" {
		t.Errorf("line 2 = %q, want 4-space indent, no leading space of the label, the title", l2)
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
	if !strings.Contains(got, "X "+prIcon+"430") {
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
	if n := utf8.RuneCountInString(got); n > cfgWidth-1 {
		t.Errorf("line 1 is %d cells, want <= %d: %q", n, cfgWidth-1, got)
	}
	if n := utf8.RuneCountInString(title); n > cfgWidth-1 {
		t.Errorf("line 2 is %d cells, want <= %d: %q", n, cfgWidth-1, title)
	}
	if !strings.HasSuffix(title, "…") || strings.Contains(title, strings.Repeat("x", 100)) {
		t.Errorf("title not clipped with an ellipsis: %q", title)
	}
	for _, w := range []string{"2: ", "#12", "ICO2", "\U000F004C", "ago2", "X " + prIcon + "430"} {
		if !strings.Contains(got, w) {
			t.Errorf("line 1 lacks %q: %q", w, got)
		}
	}
	if strings.Contains(got, "…") {
		t.Errorf("line 1 carries the title ellipsis: %q", got)
	}
	// A short title is left whole.
	set("@window_label_rest_long", "short")
	if got := plain(f.titles(t)[2]); got != "    short" {
		t.Errorf("short title altered: %q", got)
	}
	// A budget under 2 cells (the ellipsis alone) hides the title: a 0 limit
	// would mean "no clip" and a negative one keeps the tail.
	f.run("set-option", "-g", "side-status-width", "7")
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
	chip := "P" + prIcon + "2003"

	for _, tc := range []struct {
		width    string
		wantRepo bool
	}{
		{"36", false},
		{"39", false},
		{"40", true},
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
	if n := utf8.RuneCountInString(got); n > cfgWidth-1 {
		t.Errorf("line 1 is %d cells, want <= %d: %q", n, cfgWidth-1, got)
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
	for _, w := range []string{"1: orion ", "RMT tp-g6 ", "#7", "ago1", "P" + prIcon + "2003"} {
		if !strings.Contains(got, w) {
			t.Errorf("bridged row %q lacks %q", got, w)
		}
	}
	// Deliberate: host tag + crew name + issue id + age + chip overflow the
	// 33-cell budget at the default width 34 (mirror users raise the width), so
	// tmux clips the chip's tail. Pin the measured size so a further cut fails.
	if n := utf8.RuneCountInString(got); n != cfgWidth {
		t.Errorf("bridged row is %d cells, want %d (budget %d): %q", n, cfgWidth, cfgWidth-1, got)
	}
	if got := plain(l[1]); !strings.HasPrefix(got, "    tt") {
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
	for _, width := range []int{10, cfgWidth, 40, 60} {
		f.run("set-option", "-g", "side-status-width", strconv.Itoa(width))
		l := f.lines(t)[0]
		n := utf8.RuneCountInString(plain(l[0]))
		// The always-kept segments ("0: ember ", issue id, icon, age, chip) take
		// 28 cells; only a sidebar narrower than that may be overflowed.
		const kept = 28
		if limit := max(width-1, kept); n > limit {
			t.Errorf("width %d: line 1 is %d cells, want <= %d: %q", width, n, limit, plain(l[0]))
		}
		if n := utf8.RuneCountInString(plain(l[1])); n > width-1 {
			t.Errorf("width %d: line 2 is %d cells, want <= %d: %q", width, n, width-1, plain(l[1]))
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

// The default width is the smallest at which a typical row, stamped as reflow
// stamps it (the PR glyph carries its own padding), fits line 1.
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
	if n := utf8.RuneCountInString(got); n != cfgWidth-1 {
		t.Errorf("typical line 1 is %d cells, want exactly %d (the default width less the margin): %q", n, cfgWidth-1, got)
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
		`set -g side-status-width 34`,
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
			if got := run("show-options", "-gv", "side-status-width"); got != "34" {
				t.Errorf("side-status-width = %q, want 34", got)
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
