package main

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"

	"github.com/noamsto/tmux-og/picker/enrichstate"
)

var ansiRe = regexp.MustCompile("\x1b\\[[0-9;]*m")

func stripANSI(s string) string { return ansiRe.ReplaceAllString(s, "") }

func testCfg() cfg {
	return cfg{
		target: "$0:@0", prEnrichBin: "/bin/true", issueStampBin: "/bin/true",
		fg: "#cdd6f4", mauve: "#cba6f7", red: "#f38ba8",
		green: "#a6e3a1", peach: "#fab387", blue: "#89b4fa",
		overlay0: "#6c7086", subtext0: "#a6adc8",
		icLinear: "L", icGitHub: "G", icPending: "P", icSuccess: "S",
		icFailure: "F", icMerged: "M", icClosed: "C", icConflict: "X",
		icDraft: "D",
	}
}

func render(m model) string { return stripANSI(m.card()) }

// bridgedCfg is testCfg plus a resolved bridge handle — a mirror window whose
// bind could resolve @bridge_sock/@bridge_pane.
func bridgedCfg() cfg {
	c := testCfg()
	c.bridgeCtlBin = "/bin/true"
	c.bridgeSock = "/tmp/bridge.sock"
	c.bridgePane = "%3"
	return c
}

func TestCardFullIssueAndPR(t *testing.T) {
	m := model{cfg: testCfg(), width: 60, height: 18, win: winState{
		issueProvider: "linear", issueID: "ENG-6794", issueTitle: "Carousel nav",
		issueURL: "https://linear.app/x/issue/ENG-6794",
		prNumber: "103", prState: "open", prCheck: "success", prMergeable: "mergeable",
		prTitle: "kitty nav", branch: "feat/103-kitty-nav",
	}}
	out := render(m)
	for _, want := range []string{"ENG-6794", "Carousel nav", "#103", "kitty nav", "[r] refresh", "[q] close"} {
		if !strings.Contains(out, want) {
			t.Errorf("card missing %q\n%s", want, out)
		}
	}
}

func TestCardNoIssueNoPR(t *testing.T) {
	m := model{cfg: testCfg(), width: 60, height: 18, win: winState{branch: "main"}}
	out := render(m)
	if strings.Contains(out, "no issue") || strings.Contains(out, "no PR") || !strings.Contains(out, "main") {
		t.Errorf("expected the branch and no placeholders\n%s", out)
	}
}

func TestCardMergedGlyph(t *testing.T) {
	m := model{cfg: testCfg(), width: 60, height: 18, win: winState{
		prNumber: "103", prState: "merged", prCheck: "pending", branch: "b"}}
	out := render(m)
	if !strings.Contains(out, "M #103") { // merged glyph wins over pending check
		t.Errorf("expected merged glyph 'M #103'\n%s", out)
	}
}

func TestCardDraftGlyph(t *testing.T) {
	m := model{cfg: testCfg(), width: 60, height: 18, win: winState{
		prNumber: "103", prState: "open", prCheck: "success", prDraft: "1", branch: "b"}}
	out := render(m)
	if !strings.Contains(out, "D S #103") { // draft marker ahead of the check glyph
		t.Errorf("expected draft badge 'D S #103'\n%s", out)
	}
}

func TestCardEmptyBranchDisablesRefresh(t *testing.T) {
	m := model{cfg: testCfg(), width: 60, height: 18, win: winState{prNumber: "103", prState: "open"}}
	out := render(m)
	if strings.Contains(out, "no branch") || strings.Contains(out, "[r]") {
		t.Errorf("empty branch should hide refresh without a label\n%s", out)
	}
}

func TestCardRefreshingSpinner(t *testing.T) {
	m := model{cfg: testCfg(), width: 60, height: 18, refreshing: true, win: winState{
		prNumber: "103", prState: "open", prCheck: "success", branch: "b"}}
	if !strings.Contains(render(m), "refreshing") {
		t.Errorf("expected refreshing spinner")
	}
}

func TestHandleKeyQuitAndActions(t *testing.T) {
	base := model{cfg: testCfg(), width: 60, height: 18, win: winState{
		issueURL: "http://x", prURL: "http://y", branch: "b", prNumber: "1"}}

	if _, cmd := base.handleKey("q"); cmd == nil {
		t.Error("q should return a quit cmd")
	}
	if _, cmd := base.handleKey("ctrl+c"); cmd == nil {
		t.Error("ctrl+c should return a quit cmd")
	}
	m2, cmd := base.handleKey("r")
	if cmd == nil || !m2.(model).refreshing {
		t.Error("r with a branch should start refreshing")
	}

	noBranch := base
	noBranch.win.branch = ""
	if m3, _ := noBranch.handleKey("r"); m3.(model).refreshing {
		t.Error("r with empty branch must NOT start refreshing")
	}
}

// TestFooterBridgeStates covers the four-row [r] contract from design D5.
func TestFooterBridgeStates(t *testing.T) {
	tests := []struct {
		name    string
		m       model
		refresh bool
	}{
		{"non-mirror", model{cfg: testCfg(), width: 60, height: 18, win: winState{branch: "b"}}, true},
		{"non-mirror no branch", model{cfg: testCfg(), width: 60, height: 18}, false},
		{"mirror no branch", model{cfg: bridgedCfg(), width: 60, height: 18, mirror: true, win: winState{}}, false},
		{"mirror no bridge handle", model{cfg: testCfg(), width: 60, height: 18, mirror: true, win: winState{branch: "b"}}, false},
		{"mirror with handle", model{cfg: bridgedCfg(), width: 60, height: 18, mirror: true, win: winState{branch: "b"}}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out := render(tc.m)
			if got := strings.Contains(out, "[r] refresh"); got != tc.refresh {
				t.Errorf("[r] refresh shown = %v, want %v\n%s", got, tc.refresh, out)
			}
			if strings.Contains(out, "no branch") || strings.Contains(out, "no bridge") {
				t.Errorf("footer must not carry a dead-key label\n%s", out)
			}
		})
	}
}

func TestFooterHidesKeysWithoutURL(t *testing.T) {
	m := model{cfg: testCfg(), width: 60, height: 18, win: winState{branch: "b", issueID: "1", prNumber: "2", prURL: "https://x/pull/2"}}
	out := render(m)
	if strings.Contains(out, "[o]") || !strings.Contains(out, "[p] PR") {
		t.Errorf("[o] needs an issue URL, [p] a PR URL\n%s", out)
	}
}

func TestBridgeRefreshArgv(t *testing.T) {
	got := bridgeRefreshArgv("/tmp/bridge.sock", "%7")
	want := []string{"--sock", "/tmp/bridge.sock", "enrich-refresh", "%7"}
	if len(got) != len(want) {
		t.Fatalf("argv = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("argv[%d] = %q, want %q", i, got[i], want[i])
		}
	}
}

func TestHandleKeyBridgedRefreshDispatchesAndGuardsReentry(t *testing.T) {
	base := model{cfg: bridgedCfg(), width: 60, height: 18, mirror: true, win: winState{branch: "b"}}

	m1, cmd := base.handleKey("r")
	if cmd == nil {
		t.Fatal("r on a mirror with a bridge handle should dispatch the ctl cmd")
	}
	m1s := m1.(model)
	if !m1s.sending {
		t.Error("dispatching the bridged refresh should set sending")
	}
	if m1s.refreshing {
		t.Error("the bridged path has nothing local to converge on and must not set refreshing")
	}

	// A held press while sending must not queue a second remote --force pass.
	if _, cmd2 := m1s.handleKey("r"); cmd2 != nil {
		t.Error("a second r while sending should be a no-op")
	}
}

func TestHandleKeyMirrorNoBridgeIsInert(t *testing.T) {
	m := model{cfg: testCfg(), width: 60, height: 18, mirror: true, win: winState{branch: "b"}}
	if _, cmd := m.handleKey("r"); cmd != nil {
		t.Error("r on a mirror with no bridge handle must be inert")
	}
}

func TestHandleKeyMirrorNoBranchIsInert(t *testing.T) {
	m := model{cfg: bridgedCfg(), width: 60, height: 18, mirror: true, win: winState{}}
	if _, cmd := m.handleKey("r"); cmd != nil {
		t.Error("r on a mirror with no branch must stay inert even with a bridge handle (D5)")
	}
}

func TestBridgeRefreshDoneMsgFlashesRealOutcome(t *testing.T) {
	base := model{cfg: bridgedCfg(), width: 60, height: 18, sending: true}

	okM, _ := base.Update(bridgeRefreshDoneMsg{})
	ok := okM.(model)
	if ok.sending {
		t.Error("a done msg must clear sending on success")
	}
	if ok.flash != "refresh sent ↗" {
		t.Errorf("flash = %q, want the success flash", ok.flash)
	}
	if ok.flashIsError {
		t.Error("a success flash must not be marked as an error")
	}
	if !ok.flashUntil.After(time.Now().Add(flashConfirmDuration - time.Second)) {
		t.Error("success flash should carry the confirm-duration deadline")
	}

	failM, _ := base.Update(bridgeRefreshDoneMsg{errText: "bridge daemon unreachable"})
	fail := failM.(model)
	if fail.sending {
		t.Error("a done msg must clear sending on failure too")
	}
	if fail.flash != "bridge daemon unreachable" {
		t.Errorf("flash = %q, want the ctl's own error text", fail.flash)
	}
	if !fail.flashIsError {
		t.Error("a ctl error flash must be marked as an error")
	}
	if !fail.flashUntil.After(time.Now().Add(flashConfirmDuration)) {
		t.Error("a ctl error should carry the longer error-duration deadline, not the confirm one")
	}
}

// TestFooterDegradesGracefully sweeps card widths from the minimum up and
// verifies footer() never exceeds the available inner width, and items are
// dropped or shortened whole rather than cut mid-label by the outer MaxWidth.
func TestFooterDegradesGracefully(t *testing.T) {
	base := model{
		cfg: testCfg(), height: heightFloor,
		win: winState{
			issueProvider: "linear", issueID: "ENG-6794",
			issueURL: "https://linear.app/x/issue/ENG-6794",
			prNumber: "103", prState: "open", prCheck: "success",
			prMergeable: "mergeable", prTitle: "kitty nav",
			branch: "feat/103-kitty-nav",
		},
	}

	for w := widthFloor; w <= 80; w += 2 {
		m := base
		m.width = w
		footer := m.footer()
		if fw := lipgloss.Width(footer); fw > m.titleWidth() {
			t.Errorf("width=%d: footer width %d > titleWidth %d; raw=%q",
				w, fw, m.titleWidth(), stripANSI(footer))
		}

		// With a long flash that previously overflowed at narrow widths.
		m.flash = "error: bridge daemon unreachable — will retry on next tick"
		m.flashIsError = true
		footer2 := m.footer()
		if fw2 := lipgloss.Width(footer2); fw2 > m.titleWidth() {
			t.Errorf("width=%d (flash): footer width %d > titleWidth %d; raw=%q",
				w, fw2, m.titleWidth(), stripANSI(footer2))
		}
	}
}

// TestFooterFlashColor pins the color-by-outcome contract (#762): an error
// flash renders in c.red, a confirmation flash in c.green.
func TestFooterFlashColor(t *testing.T) {
	cfg := testCfg()
	m := model{cfg: cfg}

	errM := model{cfg: cfg, width: 60, height: 18, flash: "boom", flashIsError: true}
	wantErr := m.sty(cfg.red).Render("boom")
	if got := errM.footer(); !strings.Contains(got, wantErr) {
		t.Errorf("footer() = %q, want it to contain the c.red-rendered flash %q", got, wantErr)
	}

	okM := model{cfg: cfg, width: 80, height: 18, flash: "opened ↗", flashIsError: false}
	wantOK := m.sty(cfg.green).Render("opened ↗")
	if got := okM.footer(); !strings.Contains(got, wantOK) {
		t.Errorf("footer() = %q, want it to contain the c.green-rendered flash %q", got, wantOK)
	}
}

// TestFlashDeadline is the mutation-check target for the tick's flash expiry:
// a flash must survive a tick before its deadline and be gone after it.
func TestFlashDeadline(t *testing.T) {
	notYet := model{cfg: testCfg(), width: 60, height: 18, flash: "still here", flashUntil: time.Now().Add(time.Hour)}
	if m, _ := notYet.Update(tickMsg{}); m.(model).flash != "still here" {
		t.Errorf("flash before its deadline must survive a tick, got %q", m.(model).flash)
	}

	expired := model{cfg: testCfg(), width: 60, height: 18, flash: "gone now", flashUntil: time.Now().Add(-time.Second)}
	if m, _ := expired.Update(tickMsg{}); m.(model).flash != "" {
		t.Errorf("flash past its deadline must clear on the next tick, got %q", m.(model).flash)
	}
}

func TestIssueStampArgs(t *testing.T) {
	if got, want := issueStampArgs("$0:@0", "/repo", "feat/x", ""), []string{"$0:@0", "/repo", "feat/x"}; !slices.Equal(got, want) {
		t.Errorf("issueStampArgs with no explicit id = %v, want %v", got, want)
	}
	if got, want := issueStampArgs("$0:@0", "/repo", "main", "GH-42"), []string{"$0:@0", "/repo", "main", "GH-42"}; !slices.Equal(got, want) {
		t.Errorf("issueStampArgs with explicit id = %v, want %v", got, want)
	}
}

func TestCardIssueNoURLShowsStampError(t *testing.T) {
	m := model{cfg: testCfg(), width: 60, height: 18, win: winState{
		issueID: "ENG-9001", issueStampError: "No API key configured", branch: "b",
	}}
	out := render(m)
	if !strings.Contains(out, "no url — No API key configured") {
		t.Errorf("expected stamp error reason in card\n%s", out)
	}
}

func TestCardIssueNoURLFallsBackToGenericReason(t *testing.T) {
	m := model{cfg: testCfg(), width: 60, height: 18, win: winState{
		issueID: "ENG-9001", branch: "b",
	}}
	out := render(m)
	if !strings.Contains(out, "no url — stamp failed") {
		t.Errorf("expected generic stamp-failed reason in card\n%s", out)
	}
}

func TestHandleKeyOpenIssueWithNoURLFlashesReason(t *testing.T) {
	m := model{cfg: testCfg(), width: 60, height: 18, win: winState{
		issueID: "ENG-9001", issueStampError: "No API key configured", branch: "b",
	}}
	m2, cmd := m.handleKey("o")
	if cmd != nil {
		t.Error("o on an issue with no url must not dispatch xdg-open")
	}
	if got, want := m2.(model).flash, "no url — No API key configured"; got != want {
		t.Errorf("flash = %q, want %q", got, want)
	}
	if !m2.(model).flashIsError {
		t.Error("the no-url flash must be marked as an error")
	}
}

func TestOpenDoneMsgFlashesFailure(t *testing.T) {
	base := model{cfg: testCfg(), width: 60, height: 18}
	m, cmd := base.Update(openDoneMsg{errText: "no such file"})
	if cmd != nil {
		t.Error("openDoneMsg handling should not dispatch a further cmd")
	}
	if got, want := m.(model).flash, "open failed: no such file"; got != want {
		t.Errorf("flash = %q, want %q", got, want)
	}
	if !m.(model).flashIsError {
		t.Error("an open failure flash must be marked as an error")
	}
}

// TestBranchBlockLongBranchStaysInsideCardWidth: identityBlock() must truncate
// the "branch → base" head line — it renders raw window/git data with no
// upper bound, and previously skipped truncate() entirely.
func TestBranchBlockLongBranchStaysInsideCardWidth(t *testing.T) {
	m := model{cfg: testCfg(), width: 60, height: 18, baseBranch: "main", win: winState{
		branch: "feat/768-enrichcard-truncate-by-display-width-not-and-then-some-more",
	}}
	out := render(m)
	for line := range strings.SplitSeq(out, "\n") {
		if w := lipgloss.Width(line); w > m.width {
			t.Errorf("rendered line exceeds card width %d (got %d): %q", m.width, w, line)
		}
	}
}

// TestIssueBlockLongIDStaysInsideCardWidth: issueBlock() must truncate its
// head line (glyph + "  " + issueID) — it renders raw provider data with no
// upper bound and previously skipped truncate() entirely.
func TestIssueBlockLongIDStaysInsideCardWidth(t *testing.T) {
	cases := []struct {
		name string
		id   string
	}{
		{
			name: "long-ascii",
			id:   "ENG-67891011121314151617181920212223242526",
		},
		{
			name: "wide-rune",
			id:   "🔴🔴🔴🔴🔴🔴🔴🔴🔴🔴🔴🔴🔴🔴-id",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := model{cfg: testCfg(), width: 60, height: 18, win: winState{
				issueProvider: "linear", issueID: tc.id,
				issueTitle: "carousel nav", issueURL: "https://linear.app/x/issue/1",
			}}
			out := render(m)
			lines := strings.SplitSeq(out, "\n")
			for line := range lines {
				if w := lipgloss.Width(line); w > m.width {
					t.Errorf("rendered line exceeds card width %d (got %d): %q", m.width, w, line)
				}
			}
		})
	}
}

// TestPRBlockLongBadgeStaysInsideCardWidth: prBlock() must truncate its
// badge line (glyph + " #" + prNumber + optional progress fraction) — it
// renders raw data with no upper bound and previously skipped truncate().
func TestPRBlockLongBadgeStaysInsideCardWidth(t *testing.T) {
	cases := []struct {
		name     string
		prNumber string
		prCheck  string
	}{
		{
			name:     "long-ascii",
			prNumber: "123456789012345678901234567890",
			prCheck:  "pending",
		},
		{
			name:     "wide-rune",
			prNumber: "🔴🔴🔴🔴🔴🔴🔴🔴🔴🔴🔴🔴🔴🔴-num",
			prCheck:  "pending",
		},
		{
			name:     "long-progress",
			prNumber: "42",
			prCheck:  "pending",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := model{cfg: testCfg(), width: 60, height: 18, win: winState{
				prNumber:    tc.prNumber,
				prState:     "open",
				prCheck:     tc.prCheck,
				prProgress:  "999998/999999",
				prMergeable: "mergeable",
				prTitle:     "kitty nav",
				branch:      "b",
			}}
			out := render(m)
			lines := strings.SplitSeq(out, "\n")
			for line := range lines {
				if w := lipgloss.Width(line); w > m.width {
					t.Errorf("rendered line exceeds card width %d (got %d): %q", m.width, w, line)
				}
			}
		})
	}
}

// TestFooterLongFlashStaysInsideCardWidth: footer() must truncate m.flash to
// the room actually left on its row, not the full panel width, or a long
// flash (an exec error, a CLI stderr line) overflows the card's border.
func TestFooterLongFlashStaysInsideCardWidth(t *testing.T) {
	cases := []struct {
		name  string
		flash string
	}{
		{
			name:  "ascii",
			flash: `open failed: exec: "xdg-open": executable file not found in $PATH`,
		},
		{
			// 8 leading 2-cell emoji so the old rune-count cut (which counts
			// each emoji as one rune) lands inside them, well short of the
			// display width it thinks it consumed.
			name:  "emoji",
			flash: "🚨🚨🚨🚨🚨🚨🚨🚨 open failed: xdg-open not found",
		},
		{
			name:  "cjk",
			flash: "打开失败: 找不到可执行文件 xdg-open 在 $PATH 中",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := model{cfg: testCfg(), width: 60, height: 18, win: winState{branch: "b"}}
			m.flash = tc.flash
			out := render(m)
			for line := range strings.SplitSeq(out, "\n") {
				if w := lipgloss.Width(line); w > m.width {
					t.Errorf("rendered line exceeds card width %d (got %d): %q", m.width, w, line)
				}
			}
		})
	}
}

// TestTruncateWidthAware: truncate() must cut by display width (lipgloss.Width
// of the result), not by rune count — a 2-cell rune sitting on an odd max
// boundary must not push the result over max cells.
func TestTruncateWidthAware(t *testing.T) {
	inputs := []string{
		"hello world",
		"a打开失败",
		"打开失败: 找不到可执行文件",
		"🚨🚨🚨🚨🚨🚨🚨🚨 open failed",
	}
	for _, s := range inputs {
		for max := 3; max <= 12; max++ {
			t.Run(s+"/"+strconv.Itoa(max), func(t *testing.T) {
				got := truncate(s, max)
				if w := lipgloss.Width(got); w > max {
					t.Errorf("truncate(%q, %d) = %q, width %d > max %d", s, max, got, w, max)
				}
			})
		}
	}

	// Exact case: rune-count cut lets a wide rune push the result past max.
	if got := truncate("a打开失败", 4); lipgloss.Width(got) > 4 {
		t.Errorf("truncate(%q, 4) = %q, width %d exceeds 4", "a打开失败", got, lipgloss.Width(got))
	}

	// ASCII-only spot check: current behavior is unchanged by the fix.
	if got := truncate("hello world", 8); got != "hello w…" {
		t.Errorf("truncate(%q, 8) = %q, want %q", "hello world", got, "hello w…")
	}
}

// TestTruncateDegenerateBoundaries: truncate() at max <= 1 must still produce
// output that is never wider than max — max=0 returns empty, max=1 returns at
// most 1 cell. The previous guard (pre-#776) returned s untruncated at these
// widths.
func TestTruncateDegenerateBoundaries(t *testing.T) {
	inputs := []string{
		"hello world",
		"打开失败",
		"🚨 open failed",
	}
	for _, s := range inputs {
		t.Run("max=0/"+s, func(t *testing.T) {
			got := truncate(s, 0)
			if w := lipgloss.Width(got); w > 0 {
				t.Errorf("truncate(%q, 0) = %q, width %d > 0", s, got, w)
			}
		})
		t.Run("max=1/"+s, func(t *testing.T) {
			got := truncate(s, 1)
			if w := lipgloss.Width(got); w > 1 {
				t.Errorf("truncate(%q, 1) = %q, width %d > 1", s, got, w)
			}
		})
	}

	// Empty input: no content to truncate.
	if got := truncate("", 0); got != "" {
		t.Errorf("truncate(%q, 0) = %q, want %q", "", got, "")
	}
	if got := truncate("", 1); got != "" {
		t.Errorf("truncate(%q, 1) = %q, want %q", "", got, "")
	}
}

func TestShouldStampIssue(t *testing.T) {
	full := cfg{issueStampBin: "/bin/true"}
	win := winState{branch: "feat/x"}

	cases := []struct {
		name string
		c    cfg
		w    winState
		dir  string
		want bool
	}{
		{"all present", full, win, "/repo", true},
		{"no issue-stamp binary", cfg{}, win, "/repo", false},
		{"no branch", full, winState{}, "/repo", false},
		{"no dir (reclaimed worktree)", full, win, "", false},
	}
	for _, tc := range cases {
		if got := shouldStampIssue(tc.c, tc.w, tc.dir); got != tc.want {
			t.Errorf("%s: shouldStampIssue = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestCardPendingPieAndProgress(t *testing.T) {
	m := model{cfg: testCfg(), width: 60, height: 18, win: winState{
		prNumber: "103", prState: "open", prCheck: "pending", prProgress: "3/8", branch: "b"}}
	out := render(m)
	if !strings.Contains(out, enrichstate.PieSlices[2]+" #103") {
		t.Errorf("expected pie badge %q\n%s", enrichstate.PieSlices[2]+" #103", out)
	}
	if !strings.Contains(out, "3/8 checks") {
		t.Errorf("expected progress text\n%s", out)
	}
}

func TestCardPendingWithoutProgressKeepsGlyph(t *testing.T) {
	m := model{cfg: testCfg(), width: 60, height: 18, win: winState{
		prNumber: "103", prState: "open", prCheck: "pending", branch: "b"}}
	out := render(m)
	if !strings.Contains(out, "P #103") || strings.Contains(out, "checks") {
		t.Errorf("expected plain pending badge and no progress text\n%s", out)
	}
}

// TestCardMaxWidthBackstop: card()'s outer style must clamp content to
// m.width even when a block skips truncate() entirely — agentBlock()
// renders w.task with no upper bound today. Every rendered line must stay
// within m.width, and the border must stay intact on both edges rather
// than get clipped by a naive MaxWidth on the bordered style itself.
func TestCardMaxWidthBackstop(t *testing.T) {
	m := model{cfg: testCfg(), width: 60, height: 18, win: winState{
		branch: "b",
		task:   strings.Repeat("x", 200),
	}}
	out := render(m)
	lines := strings.Split(out, "\n")
	if len(lines) < 3 {
		t.Fatalf("expected a bordered multi-line card, got %d lines: %q", len(lines), out)
	}
	for i, line := range lines {
		if w := lipgloss.Width(line); w > m.width {
			t.Errorf("line %d exceeds card width %d (got %d): %q", i, m.width, w, line)
		}
	}
	first, last := lines[0], lines[len(lines)-1]
	if !strings.HasPrefix(first, "╭") || !strings.HasSuffix(first, "╮") {
		t.Errorf("top border missing or clipped: %q", first)
	}
	if !strings.HasPrefix(last, "╰") || !strings.HasSuffix(last, "╯") {
		t.Errorf("bottom border missing or clipped: %q", last)
	}
	for i, line := range lines[1 : len(lines)-1] {
		if !strings.HasPrefix(line, "│") || !strings.HasSuffix(line, "│") {
			t.Errorf("row %d missing side border: %q", i+1, line)
		}
	}
}

// TestCardNoRoomForFrameStaysWithinWidth: at or below the border+padding
// frame size (startup before the first WindowSizeMsg, or an absurdly small
// popup), lipgloss treats MaxWidth(0)/MaxHeight(0) as "unset" rather than
// "clamp to zero" — without card()'s own guard for this case, the backstop
// would silently disengage exactly where it matters most.
func TestCardNoRoomForFrameStaysWithinWidth(t *testing.T) {
	cases := []struct {
		name          string
		width, height int
	}{
		{"zero size (pre-WindowSizeMsg)", 0, 0},
		{"width at frame size", 4, 18},
		{"height at frame size", 60, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := model{cfg: testCfg(), width: tc.width, height: tc.height, win: winState{
				branch: "b",
				task:   strings.Repeat("x", 200),
			}}
			out := render(m)
			for line := range strings.SplitSeq(out, "\n") {
				if w := lipgloss.Width(line); w > tc.width {
					t.Errorf("line exceeds width %d (got %d): %q", tc.width, w, line)
				}
			}
		})
	}
}

// TestTitleWidthChrome: titleWidth() must subtract cardHorizFrameSize (not
// a stale literal) from m.width, and the frame size must match the actual
// border+padding used in card().
func TestTitleWidthChrome(t *testing.T) {
	outer := lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(lipgloss.Color("#fff")).
		Padding(0, 1)

	if h := outer.GetHorizontalFrameSize(); h != cardHorizFrameSize {
		t.Errorf("card style GetHorizontalFrameSize() = %d, cardHorizFrameSize = %d; they must match", h, cardHorizFrameSize)
	}

	m := model{cfg: testCfg(), width: 60}
	if got := m.titleWidth(); got != 60-cardHorizFrameSize {
		t.Errorf("titleWidth() at width 60 = %d, want %d (60-%d)", got, 60-cardHorizFrameSize, cardHorizFrameSize)
	}

	m2 := model{cfg: testCfg(), width: 100}
	if got := m2.titleWidth(); got > 80 {
		t.Errorf("titleWidth() at width 100 = %d, want <= 80", got)
	}

	m3 := model{cfg: testCfg(), width: 12}
	if got := m3.titleWidth(); got < 10 {
		t.Errorf("titleWidth() at width 12 = %d, want >= 10", got)
	}
	m4 := model{cfg: testCfg(), width: 4}
	if got := m4.titleWidth(); got < 10 {
		t.Errorf("titleWidth() at width 4 = %d, want >= 10", got)
	}
}

const evidenceLocal = `@branch main
@worktree /home/noams/git/noamsto/tmux-og
@git_root /home/noams/git/noamsto/tmux-og
@crew_name dispatcher
@crew_color colour99
@window_has_agent 1
@pr_number none
@pr_branch main
@window_label_rest_long "dispatch: #1402 sidebar cards"
@og_bridge_origin 1
@window_icon_display "#[fg=#fab387]✻#[default]"
@window_task "sidebar cards"
@window_claude_ago 3m
`

const issuePRLocal = `@branch feat/1408-enrich-card
@worktree /home/noams/git/.worktrees/noamsto/tmux-og/feat-1408
@git_root /home/noams/git/noamsto/tmux-og
@crew_name sage
@crew_color #cba6f7
@window_has_agent 1
@issue_provider github
@issue_id 1408
@issue_title "enrich card: show the window's branch, worktree and agent"
@issue_url https://github.com/noamsto/tmux-og/issues/1408
@pr_number 1413
@pr_title "feat(enrich): redesign the card"
@pr_state open
@pr_check_state pending
@pr_check_progress 1/3
@pr_review approved
@pr_auto_merge 1
@pr_mergeable mergeable
@pr_url https://github.com/noamsto/tmux-og/pull/1413
@window_icon_display "#[fg=#a6e3a1]✻#[default]"
@window_task "implement card"
@window_claude_ago 1m
`

const mirrorRaw = `@bridge_win 1
@bridge_repo acme/widgets
@bridge_branch feat/remote-card
@bridge_dir /srv/widgets
@bridge_crew_name remote-crew
@bridge_crew_color colour141
@bridge_issue_provider github
@bridge_issue_id 77
@bridge_issue_title "Widget overflow"
@bridge_issue_url https://github.com/acme/widgets/issues/77
@bridge_pr_number 7
@bridge_pr_title "Fix widget overflow"
@bridge_pr_state open
@bridge_pr_check_state success
@bridge_pr_url https://github.com/acme/widgets/pull/7
@branch wrong-branch
@worktree /wrong/repo
@crew_name wrong-crew
@crew_color colour1
@window_has_agent 1
@window_icon_display "#[fg=#fab387]✻#[default]"
@window_task "remote task"
@window_claude_ago 9m
`

// TestCardCases drives the production path (raw show-options text ->
// parseWindowOptions -> resolve -> card) for the three card shapes.
func TestCardCases(t *testing.T) {
	t.Setenv("HOME", "/home/noams")
	cases := []struct {
		name, raw, host string
		cfg             cfg
		want, absent    []string
		// short applies at height 14 when the card cannot hold everything.
		wantShort, absentShort []string
	}{
		{
			name: "default-branch-agent", raw: evidenceLocal, cfg: testCfg(),
			want:   []string{"main", "~/git/noamsto/tmux-og", "dispatcher", "✻", "sidebar cards", "3m", "[r] refresh", "[q]"},
			absent: []string{"no branch", "no issue", "no PR", "[o]", "[p]", "#["},
		},
		{
			name: "issue-open-pr-pending", raw: issuePRLocal, cfg: testCfg(),
			want: []string{
				"feat/1408-enrich-card", "~/git/.worktrees/noamsto/tmux-og/feat-1408", "sage", "✻", "implement card",
				"1408", "#1413", "1/3 checks", "approved", "auto-merge", "[o] issue", "[p] PR", "[r] refresh", "[q]",
			},
			absent:      []string{"no branch", "no issue", "no PR"},
			wantShort:   []string{"feat/1408-enrich-card", "1408", "#1413", "approved", "[o]", "[p]", "[r]", "[q]"},
			absentShort: []string{"~/git/.worktrees", "implement card"},
		},
		{
			name: "mirror", raw: mirrorRaw, host: "devbox", cfg: bridgedCfg(),
			want: []string{
				"acme/widgets", "devbox", "feat/remote-card", "/srv/widgets", "remote-crew", "✻", "remote task",
				"77", "#7", "[r] refresh", "[q]",
			},
			absent:      []string{"no branch", "wrong-branch", "/wrong/repo", "wrong-crew", "#["},
			wantShort:   []string{"acme/widgets", "devbox", "feat/remote-card", "#7", "[r]", "[q]"},
			absentShort: []string{"/srv/widgets", "remote task"},
		},
	}
	for _, tc := range cases {
		for _, width := range []int{60, 64, 100} {
			for _, height := range []int{18, 14} {
				t.Run(tc.name+"/"+strconv.Itoa(width)+"x"+strconv.Itoa(height), func(t *testing.T) {
					var o winOpts
					parseWindowOptions(tc.raw, &o)
					m := model{cfg: tc.cfg, win: resolve(o), mirror: o.mirror, bridgeHost: tc.host, width: width, height: height}
					out := render(m)
					t.Logf("\n%s", out)
					want, absent := tc.want, tc.absent
					if height == 14 && tc.wantShort != nil {
						want, absent = tc.wantShort, append(slices.Clone(tc.absent), tc.absentShort...)
					}
					for _, s := range want {
						if !strings.Contains(out, s) {
							t.Errorf("card missing %q\n%s", s, out)
						}
					}
					for _, s := range absent {
						if strings.Contains(out, s) {
							t.Errorf("card must not contain %q\n%s", s, out)
						}
					}
					for line := range strings.SplitSeq(out, "\n") {
						if w := lipgloss.Width(line); w > width {
							t.Errorf("line width %d > %d: %q", w, width, line)
						}
					}
					if h := lipgloss.Height(out); h > height {
						t.Errorf("card height %d > %d", h, height)
					}
				})
			}
		}
	}
}

func TestCrewColor(t *testing.T) {
	for _, tc := range []struct {
		in, want string
		ok       bool
	}{
		{"colour99", "99", true}, {"color99", "99", true}, {"colour0", "0", true}, {"colour255", "255", true},
		{"colour256", "", false}, {"colour-1", "", false}, {"colourx", "", false},
		{"#cba6f7", "#cba6f7", true}, {"#cba6f", "", false}, {"#zzzzzz", "", false},
		{"default", "", false}, {"", "", false},
	} {
		if got, ok := crewColor(tc.in); got != tc.want || ok != tc.ok {
			t.Errorf("crewColor(%q) = %q,%v want %q,%v", tc.in, got, ok, tc.want, tc.ok)
		}
	}
}

func TestAgentBlockCrewEscape(t *testing.T) {
	for _, tc := range []struct{ color, esc string }{
		{"colour99", "38;5;99"},
		{"#cba6f7", "38;2;203;166;247"},
	} {
		m := model{cfg: testCfg(), width: 60, win: winState{crewName: "sage", crewColor: tc.color}}
		if got := m.agentBlock(); !strings.Contains(got, tc.esc) {
			t.Errorf("%s: block %q lacks escape %q", tc.color, got, tc.esc)
		}
	}
	m := model{cfg: testCfg(), width: 60, win: winState{crewName: "sage", crewColor: "default"}}
	if got := m.agentBlock(); strings.Contains(got, "38;") {
		t.Errorf("unknown colour must stay unstyled: %q", got)
	}
}

func TestAgentBlockOmitsEmptyAndTruncates(t *testing.T) {
	m := model{cfg: testCfg(), width: 60}
	if got := m.agentBlock(); got != "" {
		t.Errorf("empty agent block = %q", got)
	}
	m.win = winState{crewName: "sage", task: strings.Repeat("宽", 60), claudeAgo: "1m"}
	if w := lipgloss.Width(m.agentBlock()); w > m.titleWidth() {
		t.Errorf("agent line width %d > %d", w, m.titleWidth())
	}
}

func TestIdentityBlock(t *testing.T) {
	t.Setenv("HOME", "/home/noams")
	m := model{cfg: testCfg(), width: 60, baseBranch: "main", win: winState{
		branch: "feat/x", worktree: "/home/noams/git/r",
	}}
	got := stripANSI(m.identityBlock(true))
	if !strings.Contains(got, "feat/x  →  main") || !strings.Contains(got, "~/git/r") {
		t.Errorf("identity = %q", got)
	}
	if strings.Contains(stripANSI(m.identityBlock(false)), "~/git/r") {
		t.Error("worktree must drop when not requested")
	}
	m.baseBranch = "feat/x"
	if strings.Contains(stripANSI(m.identityBlock(false)), "→") {
		t.Error("base equal to branch must not print an arrow")
	}
	m.width = widthFloor - 1
	if strings.Contains(stripANSI(m.identityBlock(true)), "~/git/r") {
		t.Error("worktree must drop under widthFloor")
	}
	m.width, m.mirror, m.bridgeHost = 60, true, "devbox"
	m.win = winState{repo: "acme/w", branch: "b", worktree: "/home/noams/x"}
	if got := stripANSI(m.identityBlock(true)); !strings.Contains(got, "acme/w  devbox") || !strings.Contains(got, "/home/noams/x") {
		t.Errorf("mirror identity = %q (remote paths must not be ~-abbreviated)", got)
	}
	m.bridgeHost, m.win.repo = "", ""
	if got := stripANSI(m.identityBlock(false)); strings.Contains(got, "  \n") || strings.HasPrefix(got, " ") {
		t.Errorf("empty repo/host must be omitted: %q", got)
	}
}

func TestRebuildKeepsBridgeHost(t *testing.T) {
	m := model{cfg: bridgedCfg(), width: 60, height: 18, mirror: true, bridgeHost: "devbox"}
	var o winOpts
	parseWindowOptions(mirrorRaw, &o)
	m = m.rebuild(o)
	if out := render(m); !strings.Contains(out, "acme/widgets  devbox") {
		t.Errorf("host lost across a state rebuild\n%s", out)
	}
}

func TestPRMeta(t *testing.T) {
	got := prMeta(winState{prState: "open", prDraft: "1", prReview: "changes_requested", prCheck: "failure", prMergeable: "conflicting", prAutoMerge: "1"})
	want := []string{"open  ·  draft  ·  changes requested", "checks failing  ·  conflicting  ·  auto-merge"}
	if !slices.Equal(got, want) {
		t.Errorf("prMeta = %q, want %q", got, want)
	}
	if got := prMeta(winState{prState: "merged", prCheck: "pending", prReview: "approved", prAutoMerge: "1"}); !slices.Equal(got, []string{"merged"}) {
		t.Errorf("merged meta = %q", got)
	}
	if got := prMeta(winState{}); got != nil {
		t.Errorf("empty meta = %q", got)
	}
}

// A mirror's GitHub issue ("#77", as tmux show-options prints it, quoted) must
// render the same issue head as a local window stamped with the same id.
func TestMirrorGitHubIssueMatchesLocal(t *testing.T) {
	var lo, mo winOpts
	parseWindowOptions("@issue_provider github\n@issue_id \"#77\"\n@issue_title \"Widget overflow\"\n@issue_url https://github.com/acme/widgets/issues/77\n", &lo)
	parseWindowOptions("@bridge_win 1\n@bridge_issue_provider github\n@bridge_issue_id \"#77\"\n@bridge_issue_title \"Widget overflow\"\n@bridge_issue_url https://github.com/acme/widgets/issues/77\n", &mo)
	local := model{cfg: testCfg(), width: 64, height: 12, win: lo.local}
	mirror := model{cfg: bridgedCfg(), width: 64, height: 14, mirror: true, bridgeHost: "devbox"}.rebuild(mo)
	lb, mb := stripANSI(local.issueBlock()), stripANSI(mirror.issueBlock())
	if !strings.Contains(mb, "#77") || mb != lb {
		t.Errorf("mirror issue block %q, want the local %q", mb, lb)
	}
}

func TestCardFooterNeverClipped(t *testing.T) {
	t.Setenv("HOME", "/home/noams")
	const raw = `@bridge_win 1
@bridge_repo acme/widgets
@bridge_branch feat/remote-card
@bridge_dir /srv/widgets
@bridge_issue_provider github
@bridge_issue_id 77
@bridge_issue_title "Widget overflow"
@bridge_pr_number 7
@bridge_pr_title "Fix widget overflow"
@bridge_pr_state open
@bridge_pr_check_state failure
@bridge_pr_url https://github.com/acme/widgets/pull/7
`
	var o winOpts
	parseWindowOptions(raw, &o)
	mirror := model{cfg: bridgedCfg(), width: 64, height: 14, mirror: true, bridgeHost: "devbox"}.rebuild(o)
	local := model{cfg: testCfg(), width: 64, height: 12, win: winState{
		branch: "feat/1408-card", issueProvider: "linear", issueID: "ENG-1408", issueTitle: "Card",
		issueURL: "https://linear.app/x/issue/ENG-1408",
		prNumber: "7", prTitle: "Fix", prState: "open", prCheck: "failure",
		prMergeable: "conflicting", prAutoMerge: "1", prReview: "changes_requested", prDraft: "1",
	}}
	for name, m := range map[string]model{"mirror": mirror, "local": local} {
		out := render(m)
		if !strings.Contains(out, "[q]") {
			t.Errorf("%s: footer clipped\n%s", name, out)
		}
		if h := lipgloss.Height(out); h > m.height {
			t.Errorf("%s: height %d > %d\n%s", name, h, m.height, out)
		}
	}
}

func TestCardEmptyWindowRendersOnlyFooter(t *testing.T) {
	for _, mirror := range []bool{false, true} {
		m := model{cfg: testCfg(), width: 64, height: 18, mirror: mirror, win: winState{}}
		lines := strings.Split(render(m), "\n")
		if len(lines) != 3 {
			t.Fatalf("mirror=%v: want border+1 row+border, got %d lines: %q", mirror, len(lines), lines)
		}
		want := strings.TrimSpace(stripANSI(m.footer()))
		got := strings.TrimSpace(strings.Trim(strings.TrimSpace(lines[1]), "│"))
		if got != want {
			t.Errorf("mirror=%v: content row %q != footer %q", mirror, got, want)
		}
	}
}

func TestCardClipOnSeparatorLeavesNoDoubleBlank(t *testing.T) {
	w := winState{branch: "feat/x", issueID: "1", prNumber: "2", prState: "open", prURL: "https://x/pull/2"}
	for h := 6; h <= 14; h++ {
		m := model{cfg: testCfg(), width: 64, height: h, win: w}
		lines := strings.Split(render(m), "\n")
		for i := 1; i < len(lines)-2; i++ {
			blank := func(l string) bool { return strings.TrimSpace(strings.Trim(strings.TrimSpace(l), "│")) == "" }
			if blank(lines[i]) && blank(lines[i+1]) {
				t.Errorf("h=%d: consecutive blank rows at %d: %q", h, i, lines)
			}
		}
	}
}
