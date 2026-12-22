package render

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

// crewWorker stamps window 0 as the dispatcher stamps a worker mid-pipeline:
// phase 5/6, 7/7 acceptance, a model and tier, with an icon and an age so line 2
// has something before the gauge.
func (f *sideFixture) crewWorker() {
	for k, v := range map[string]string{
		"@crew_phase": "review", "@crew_phase_step": "5/6", "@crew_ac": "7/7",
		"@crew_model_short": "neon", "@crew_tier": "std",
		"@window_icon_display": "X", "@window_claude_ago": "3m",
	} {
		f.setW("0", k, v)
	}
	f.run("set-option", "-g", "@thm_red", "redcol")
}

func (f *sideFixture) setWidth(w int) {
	f.run("set-option", "-g", "side-status-width", strconv.Itoa(w))
}

// assertFrameColumn checks every row of every card is side-status-width - 1
// cells, so the right frame sits in one column whatever the crew rows hold.
func assertFrameColumn(t *testing.T, f *sideFixture, width int) {
	t.Helper()
	for _, e := range f.entries(t) {
		for _, raw := range e.raw {
			if n := utf8.RuneCountInString(plain(raw)); n != width-1 {
				t.Errorf("width %d window %d: row is %d cells, want %d: %q", width, e.idx, n, width-1, plain(raw))
			}
		}
	}
}

// A crew card's line 1 draws the icon, gauge, phase word and AC alone; the top
// rule carries the codename and model·tier, the bottom rule the repo and age. Short
// widths drop AC, then the phase word, then the gauge, never moving the right
// frame.
func TestSideStatusRowCrewPhase(t *testing.T) {
	f := newSideFixture(t)
	f.crewWorker()
	for _, c := range []struct {
		width int
		line1 string
	}{
		{40, "X ●●●●◉○ review 7/7"},
		{26, "X ●●●●◉○ review 7/7"},
		{25, "X ●●●●◉○ review"},
		{22, "X ●●●●◉○ review"},
		{21, "X ●●●●◉○"},
		{15, "X ●●●●◉○"},
		{14, "X"},
	} {
		f.setWidth(c.width)
		e := f.entryOf(t, 0)
		if len(e.rows) != 2 {
			t.Fatalf("width %d: %d rows, want 2: %q", c.width, len(e.rows), e.rows)
		}
		if got := plain(e.rows[0]); got != c.line1 {
			t.Errorf("width %d line 1 = %q, want %q", c.width, got, c.line1)
		}
		if got := plain(e.rows[1]); got != "title0" {
			t.Errorf("width %d line 2 = %q", c.width, got)
		}
		if top := plain(e.raw[0]); c.width >= 28 && !strings.Contains(top, "ember") {
			t.Errorf("width %d: codename missing from the top rule: %q", c.width, top)
		}
		assertFrameColumn(t, f, c.width)
	}
}

// A two-row card (identity only) drops model·tier before its PR chip loses a
// cell, and at the same boundary as a three-row card.
func TestSideStatusRowCrewModelTierTwoRow(t *testing.T) {
	f := newSideFixture(t)
	f.setW("0", "@crew_model_short", "neon")
	f.setW("0", "@crew_tier", "std")
	for w, want := range map[int]string{40: "ember neon·std dispatcher #1999", 39: "ember dispatcher #1999"} {
		f.setWidth(w)
		rows := f.entry(t, 0)
		if len(rows) != 2 {
			t.Fatalf("width %d: %d rows, want 2: %q", w, len(rows), rows)
		}
		if got := strings.TrimSpace(plain(rows[0])); got != want {
			t.Errorf("width %d line 1 = %q, want %q", w, got, want)
		}
		assertFrameColumn(t, f, w)
	}
}

// The gauge is one cell per stage: ● done, ◉ current, ○ pending.
func TestSideStatusRowCrewGaugeSteps(t *testing.T) {
	f := newSideFixture(t)
	f.crewWorker()
	f.setWidth(60)
	for step, want := range map[string]string{
		"1/6": "◉○○○○○", "3/6": "●●◉○○○", "6/6": "●●●●●◉",
	} {
		f.setW("0", "@crew_phase_step", step)
		if got, want := plain(f.entry(t, 0)[0]), "X "+want+" review 7/7"; got != want {
			t.Errorf("step %s line 1 = %q, want %q", step, got, want)
		}
	}
}

// A blocked worker's alert replaces the gauge.
func TestSideStatusRowCrewAlert(t *testing.T) {
	f := newSideFixture(t)
	f.crewWorker()
	f.setW("0", "@crew_alert", "quota")
	for _, c := range []struct {
		width int
		line1 string
	}{
		{40, "X ▲ quota review 7/7"},
		{28, "X ▲ quota review 7/7"},
		{20, "X ▲ quota"},
	} {
		f.setWidth(c.width)
		line1 := f.entry(t, 0)[0]
		if got := plain(line1); got != c.line1 {
			t.Errorf("width %d line 1 = %q, want %q", c.width, got, c.line1)
		}
		if strings.ContainsAny(plain(line1), "●◉○") {
			t.Errorf("width %d: alert row still draws the gauge: %q", c.width, plain(line1))
		}
		if !strings.Contains(line1, "#[fg=redcol]▲ quota") {
			t.Errorf("width %d: alert is not drawn red: %q", c.width, line1)
		}
		assertFrameColumn(t, f, c.width)
	}
}

// A terminal phase has no step: the word draws alone, with no gauge and no AC.
func TestSideStatusRowCrewTerminalPhase(t *testing.T) {
	f := newSideFixture(t)
	f.crewWorker()
	f.setW("0", "@crew_phase", "pr_open")
	f.run("set-option", "-w", "-u", "-t", "side:0", "@crew_phase_step")
	for w, want := range map[int]string{40: "X pr_open", 28: "X pr_open", 18: "X pr_open"} {
		f.setWidth(w)
		got := plain(f.entry(t, 0)[0])
		if got != want {
			t.Errorf("width %d line 1 = %q, want %q", w, got, want)
		}
		if strings.ContainsAny(got, "●◉○") {
			t.Errorf("width %d: terminal phase draws a gauge: %q", w, got)
		}
		assertFrameColumn(t, f, w)
	}
}

// The dispatcher's window draws its summary on line 1 in place of a gauge, word
// or AC.
func TestSideStatusRowCrewSummary(t *testing.T) {
	f := newSideFixture(t)
	const summary = "3 agents · 1 blocked · claude 97%"
	f.setW("0", "@crew_summary", summary)
	f.setW("0", "@crew_phase_step", "5/6")
	f.setW("0", "@crew_phase", "review")
	f.setW("0", "@crew_ac", "7/7")
	for _, w := range []int{60, 40} {
		f.setWidth(w)
		if got := plain(f.entry(t, 0)[0]); got != summary {
			t.Errorf("width %d line 1 = %q, want %q", w, got, summary)
		}
		assertFrameColumn(t, f, w)
	}
	for _, w := range []int{28, 20} {
		f.setWidth(w)
		got := plain(f.entry(t, 0)[0])
		if !strings.HasPrefix(summary, strings.TrimSuffix(got, "…")) || !strings.HasSuffix(got, "…") {
			t.Errorf("width %d line 1 = %q, want a clipped prefix of the summary", w, got)
		}
		assertFrameColumn(t, f, w)
	}
}

// A window with none of the crew options draws exactly what the row did before
// they existed (testdata/sidebar-row-pre-crew.txt is that row, frozen).
func TestSideStatusRowNoCrewOptionsIsUnchanged(t *testing.T) {
	f := newSideFixture(t)
	old, err := os.ReadFile(filepath.Join("testdata", "sidebar-row-pre-crew.txt"))
	if err != nil {
		t.Fatal(err)
	}
	row := strings.ReplaceAll(string(old), "#{client_prefix}", "#{@og_prefix_probe}")
	conf := filepath.Join(t.TempDir(), "old.conf")
	if err := os.WriteFile(conf, []byte(`set -g @og_row_old "`+quoteConfigString(row)+"\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.run("source-file", conf)
	// Five windows on the fixture's short pane: no gap row and no wrap, as the
	// frozen row has none.
	f.height(fixtureHeight)
	f.setW("0", "@window_icon_display", "X")
	f.setW("0", "@window_claude_ago", "3m")
	f.setW("2", "@window_icon_display", "Y")
	f.zoom("1")
	// A one-row window (nothing stamped) and a two-row one (an id alone).
	f.run("new-window", "-d", "-t", "side:3")
	f.run("new-window", "-d", "-t", "side:4")
	f.setW("3", "@window_label_rest_long", " one")
	f.setW("4", "@window_label_id", "#4")
	f.setW("4", "@window_label_rest_long", " two")
	for _, w := range []int{40, 28, 18} {
		f.setWidth(w)
		for _, prefixed := range []bool{true, false} {
			f.prefix(prefixed)
			// The frozen row predates the active card's index chip.
			got := activeChipRe.ReplaceAllString(f.run("display-message", "-p", "-t", "side:", "#{E:@og_row}"), " $1 ")
			want := f.run("display-message", "-p", "-t", "side:", "#{E:@og_row_old}")
			if got != want {
				t.Errorf("width %d prefix %v: row changed without crew options\n got: %q\nwant: %q", w, prefixed, got, want)
			}
		}
	}
}

// With no repo tag wide icons on line 1 still never touch the top rule's
// codename and model·tier.
func TestSideStatusRowCrewModelTierKeptWithoutRepoTag(t *testing.T) {
	f := newSideFixture(t)
	f.crewWorker()
	f.setW("0", "@crew_repo", "")
	f.setW("0", "@window_icon_display", strings.Repeat("X", 24))
	f.setWidth(40)
	e := f.entryOf(t, 0)
	if len(e.rows) != 2 {
		t.Fatalf("%d rows, want 2: %q", len(e.rows), e.rows)
	}
	if top := plain(e.raw[0]); !strings.Contains(top, "ember neon·std") || !strings.Contains(top, "#1999") {
		t.Errorf("top rule = %q, want name, model·tier and id", top)
	}
	assertFrameColumn(t, f, 40)
}

// A worker card always names its project, even when it is the session's own
// folder; a mirror names @bridge_repo's basename; any other window keeps the
// hide-when-equal rule and shows nothing new.
func TestSideStatusRowWorkerAlwaysShowsProject(t *testing.T) {
	f := newSideFixture(t)
	f.setWidth(60)
	f.crewWorker()
	f.setW("0", "@crew_name", "ember")
	f.setW("0", "@window_has_agent", "1")

	// The repo rides a crew card's bottom rule and a plain card's line 1.
	line1 := func(idx int) string {
		e := f.entryOf(t, idx)
		return plain(e.rows[0]) + plain(e.raw[len(e.raw)-1])
	}

	f.setW("0", "@crew_repo", "tmux-og") // equals the session folder's basename
	if got := line1(0); !strings.Contains(got, "tmux-og") {
		t.Errorf("worker in its own session folder: %q, want the repo", got)
	}
	f.setW("0", "@crew_repo", "noamsto/tmux-og")
	if got := line1(0); !strings.Contains(got, "noamsto/tmux-og") {
		t.Errorf("worker with owner/repo: %q, want owner/repo", got)
	}

	f.setW("1", "@bridge_repo", "noamsto/tmux-og")
	if got := line1(1); !strings.Contains(got, "tmux-og") || strings.Contains(got, "noamsto/") {
		t.Errorf("mirror card: %q, want @bridge_repo's basename", got)
	}

	f.run("new-window", "-d", "-t", "side:3")
	f.setW("3", "@window_label_rest_long", " plain")
	f.setW("3", "@crew_repo", "tmux-og")
	for _, row := range f.entry(t, 3) {
		if strings.Contains(plain(row), "tmux-og") {
			t.Errorf("plain window shows a hidden-by-rule repo: %q", plain(row))
		}
	}
	f.setW("3", "@crew_repo", "elsewhere")
	if got := line1(3); !strings.Contains(got, "elsewhere") {
		t.Errorf("plain window with a foreign repo: %q, want the old behaviour", got)
	}

	f.setWidth(24)
	f.setW("0", "@crew_repo", "a-very-long-owner/a-very-long-repo-name")
	assertFrameColumn(t, f, 24)
}

// A dedicated mirror (not placed into a local session) names @bridge_repo's
// basename too, and a window with a stale @crew_name but no agent is no worker.
func TestSideStatusRowDedicatedMirrorAndStaleCrewName(t *testing.T) {
	f := newSideFixture(t)
	f.setWidth(60)
	f.setW("1", "@bridge_placed", "")
	f.setW("1", "@bridge_repo", "noamsto/other")
	if got := plain(f.entry(t, 1)[0]); !strings.Contains(got, "other") || strings.Contains(got, "noamsto/") {
		t.Errorf("dedicated mirror: %q, want basename other", got)
	}
	f.setW("2", "@crew_repo", "tmux-og") // @crew_name ghost, no agent
	for _, row := range f.entry(t, 2) {
		if strings.Contains(plain(row), "tmux-og") {
			t.Errorf("stale crew window shows the repo: %q", plain(row))
		}
	}
}

// mirrorCrew stamps window 0 as the bridge daemon does for a mirror: @bridge_win
// and only the @bridge_crew_* twins, never the plain @crew_* names.
func (f *sideFixture) mirrorCrew(extra map[string]string) {
	f.setW("0", "@bridge_win", "1")
	for k, v := range map[string]string{
		"@bridge_crew_phase": "review", "@bridge_crew_phase_step": "5/6", "@bridge_crew_ac": "7/7",
		"@bridge_crew_model_short": "neon", "@bridge_crew_tier": "std",
		"@window_icon_display": "X", "@window_claude_ago": "3m",
	} {
		f.setW("0", k, v)
	}
	for k, v := range extra {
		f.setW("0", k, v)
	}
	f.run("set-option", "-g", "@thm_red", "redcol")
}

// A mirror card reads the @bridge_crew_* twins and draws what a local card with
// the plain options draws, in placed and dedicated mode alike.
func TestSideStatusRowCrewMirrorTwins(t *testing.T) {
	local := newSideFixture(t)
	local.crewWorker()
	local.setWidth(40)
	want := local.entry(t, 0)

	for _, placed := range []bool{true, false} {
		m := newSideFixture(t)
		m.mirrorCrew(nil)
		if placed {
			m.setW("0", "@bridge_placed", "1")
		}
		m.setWidth(40)
		got := m.entry(t, 0)
		if len(got) != len(want) {
			t.Fatalf("placed=%v: %d rows, want %d: %q", placed, len(got), len(want), got)
		}
		// The rules differ by the mirror's repo and host; line 1 and the title row
		// match.
		if top := plain(m.entryOf(t, 0).raw[0]); !strings.Contains(top, "neon·std") {
			t.Errorf("placed=%v top rule = %q, want model·tier", placed, top)
		}
		if plain(got[0]) != plain(want[0]) {
			t.Errorf("placed=%v line 1 = %q, want %q", placed, plain(got[0]), plain(want[0]))
		}
		if plain(got[1]) != plain(want[1]) {
			t.Errorf("placed=%v title row = %q, want %q", placed, plain(got[1]), plain(want[1]))
		}
		for step, cells := range map[string]string{"1/6": "◉○○○○○", "5/6": "●●●●◉○", "6/6": "●●●●●◉"} {
			m.setW("0", "@bridge_crew_phase_step", step)
			if g, w := plain(m.entry(t, 0)[0]), "X "+cells+" review 7/7"; g != w {
				t.Errorf("placed=%v step %s line 1 = %q, want %q", placed, step, g, w)
			}
		}
		assertFrameColumn(t, m, 40)
	}
}

func TestSideStatusRowCrewMirrorAlertAndSummary(t *testing.T) {
	m := newSideFixture(t)
	m.mirrorCrew(map[string]string{"@bridge_crew_alert": "quota"})
	m.setWidth(40)
	line1 := m.entry(t, 0)[0]
	if got := plain(line1); got != "X ▲ quota review 7/7" {
		t.Errorf("mirror alert line 1 = %q", got)
	}
	if !strings.Contains(line1, "#[fg=redcol]▲ quota") {
		t.Errorf("mirror alert is not red: %q", line1)
	}

	m.setW("0", "@bridge_crew_alert", "")
	const summary = "3 agents · 1 blocked · claude 97%"
	m.setW("0", "@bridge_crew_summary", summary)
	m.setWidth(60)
	if got := plain(m.entry(t, 0)[0]); got != "X "+summary {
		t.Errorf("mirror summary line 1 = %q, want %q", got, summary)
	}
	assertFrameColumn(t, m, 60)
}

// A mirror never reads plain @crew_* residue: with no twins it draws no crew row.
func TestSideStatusRowCrewMirrorIgnoresPlainOptions(t *testing.T) {
	f := newSideFixture(t)
	f.crewWorker()
	f.setW("0", "@crew_alert", "stale")
	f.setW("0", "@bridge_win", "1")
	f.setWidth(40)
	rows := f.entry(t, 0)
	for _, r := range rows {
		if p := plain(r); strings.ContainsAny(p, "●◉○▲") || strings.Contains(p, "review") || strings.Contains(p, "neon") || strings.Contains(p, "stale") {
			t.Errorf("mirror drew stale local crew text: %q", p)
		}
	}
	assertFrameColumn(t, f, 40)
}

// A long mirror alert or summary is clipped, never widening a row.
func TestSideStatusRowCrewMirrorLongValuesStayInFrame(t *testing.T) {
	long := strings.Repeat("blocked-on-something-very-long ", 6)
	for _, k := range []string{"@bridge_crew_alert", "@bridge_crew_summary"} {
		m := newSideFixture(t)
		m.mirrorCrew(map[string]string{k: long})
		for _, w := range []int{60, 40, 28, 18} {
			m.setWidth(w)
			assertFrameColumn(t, m, w)
		}
	}
}

var activeChipRe = regexp.MustCompile(`#\[reverse,bold\] (\d+) #\[noreverse,nobold\]`)

// A remote worker's card carries what a local worker's does plus its host.
func TestSideStatusRowRemoteWorkerCard(t *testing.T) {
	f := newSideFixture(t)
	f.setWidth(60)
	f.setW("1", "@bridge_card_host", "halo")
	f.setW("1", "@bridge_placed", "")
	f.setW("1", "@bridge_repo", "noamsto/nix-config")
	f.setW("1", "@bridge_crew_name", "cobalt")
	f.setW("1", "@bridge_crew_color", "colour68")
	f.setW("1", "@bridge_crew_model_short", "sonnet")
	f.setW("1", "@bridge_crew_tier", "std")
	f.setW("1", "@bridge_crew_phase", "execute")
	f.setW("1", "@bridge_crew_phase_step", "3/6")
	f.setW("1", "@window_icon_display", "ICO")

	card := func() (top, status, title, bottom string) {
		e := f.entryOf(t, 1)
		if len(e.rows) != 2 {
			t.Fatalf("remote worker card draws %d rows: %q", len(e.rows), e.rows)
		}
		return e.raw[0], plain(e.rows[0]), plain(e.rows[1]), plain(e.raw[len(e.raw)-1])
	}
	top, status, title, bottom := card()
	for _, want := range []string{"cobalt", "sonnet·std", "#7"} {
		if !strings.Contains(plain(top), want) {
			t.Errorf("top rule %q lacks %q", plain(top), want)
		}
	}
	if !strings.Contains(top, "#[fg=colour68") {
		t.Errorf("top rule is not in the crew colour: %q", top)
	}
	if status != "ICO ●●◉○○○ execute" || title != "title1" {
		t.Errorf("rows = %q, %q", status, title)
	}
	for _, want := range []string{"nix-config", "@halo"} {
		if !strings.Contains(bottom, want) {
			t.Errorf("bottom rule %q lacks %q", bottom, want)
		}
	}

	assertFrameColumn(t, f, 60)
}
