package render

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// dispatcherCard stamps window 0 as the sweep stamps a dispatcher window: a role,
// its label, a summary, a model and tier and a repo, over a stale launcher
// @crew_color that the role colour must beat. No agent is running there.
func (f *sideFixture) dispatcherCard(role, label string) {
	f.setW("0", "@crew_name", "")
	f.setW("0", "@window_has_agent", "")
	f.setW("0", "@crew_color", "#112233")
	f.setW("0", "@window_dispatcher_role", role)
	f.setW("0", "@window_dispatcher_label", label)
	f.setW("0", "@crew_summary", "5 agents")
	f.setW("0", "@crew_model_short", "opus")
	f.setW("0", "@crew_tier", "std")
	f.setW("0", "@window_icon_display", "X")
	f.setW("0", "@window_claude_ago", "3m")
	f.run("set-option", "-g", "@og_c_dispatcher", "dispcol")
	f.run("set-option", "-g", "@thm_bg", "#1e1e2e")
}

func TestSideStatusRowDispatcherCard(t *testing.T) {
	for _, v := range []struct{ role, label string }{
		{"super", "◆ super"},
		{"dispatcher", "◇ dispatcher"},
	} {
		for _, width := range []int{40, 22} {
			f := newSideFixture(t)
			f.dispatcherCard(v.role, v.label)
			f.setWidth(width)
			e := f.entryOf(t, 0)
			if len(e.rows) != 2 {
				t.Fatalf("%s width %d: %d content rows, want 2: %q", v.role, width, len(e.rows), e.rows)
			}
			top := plain(e.raw[0])
			if want := "▌┏ " + v.label; width >= 40 && !strings.HasPrefix(top, want) {
				t.Errorf("%s width %d: top rule %q does not start with %q", v.role, width, top, want)
			}
			if line1 := plain(e.rows[0]); !strings.Contains(line1, "5 agents") {
				t.Errorf("%s width %d: line 1 %q lacks the summary", v.role, width, line1)
			}
			if !strings.Contains(e.raw[0], "#[fg=dispcol,bg=#1e1e2e,nobold]") {
				t.Errorf("%s width %d: frame not in @og_c_dispatcher: %q", v.role, width, e.raw[0])
			}
			if strings.Contains(strings.Join(e.raw, ""), "#112233") {
				t.Errorf("%s width %d: stale @crew_color drawn: %q", v.role, width, e.raw)
			}
			if bottom := plain(e.raw[len(e.raw)-1]); width >= 40 && !strings.Contains(bottom, "dispatcher") {
				t.Errorf("%s width %d: bottom rule %q lacks the @crew_repo", v.role, width, bottom)
			}
			assertFrameColumn(t, f, width)
		}
	}
}

// A role with no summary and no other crew stamp still takes the crew card.
func TestSideStatusRowDispatcherRoleAlone(t *testing.T) {
	f := newSideFixture(t)
	f.dispatcherCard("overseer", "◈ overseer")
	for _, k := range []string{"@crew_summary", "@crew_model_short", "@crew_tier"} {
		f.setW("0", k, "")
	}
	e := f.entryOf(t, 0)
	if top := plain(e.raw[0]); !strings.Contains(top, "◈ overseer") {
		t.Errorf("role-only top rule = %q", top)
	}
	if got := plain(e.rows[0]); got != "X" {
		t.Errorf("role-only line 1 = %q, want the icons alone", got)
	}
}

// Without the role the same window is a plain worker card again.
func TestSideStatusRowDispatcherRoleCleared(t *testing.T) {
	f := newSideFixture(t)
	f.dispatcherCard("super", "◆ super")
	f.setW("0", "@window_dispatcher_role", "")
	if top := plain(f.entryOf(t, 0).raw[0]); strings.Contains(top, "super") {
		t.Errorf("label drawn without a role: %q", top)
	}
}

// The card at the default width, super variant; the golden is the plain text.
func TestSideStatusRowDispatcherGolden(t *testing.T) {
	f := newSideFixture(t)
	f.dispatcherCard("super", "◆ super")
	f.setWidth(40)
	var b strings.Builder
	for _, raw := range f.entryOf(t, 0).raw {
		b.WriteString(plain(raw))
		b.WriteByte('\n')
	}
	want, err := os.ReadFile(filepath.Join("testdata", "sidebar-dispatcher-card.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if b.String() != string(want) {
		t.Errorf("card changed\n got:\n%s\nwant:\n%s", b.String(), want)
	}
}

// With a dispatcher in the session the workers are numbered from 1 below it, so
// the top rule shows the index shifted down by base-index; without one it shows
// the real index.
func TestSideStatusIndexShiftsWithDispatcherSession(t *testing.T) {
	f := newSideFixture(t)
	f.run("set-option", "-g", "base-index", "1")
	f.run("move-window", "-r", "-t", "side:")
	f.plainWindow("3")
	f.setW("3", "@crew_name", "")
	f.setW("3", "@window_has_agent", "")
	top := func() string { return plain(f.entryOf(t, 3).raw[0]) }
	if got := top(); !strings.Contains(got, " 3 ") {
		t.Errorf("no @og_disp_session: top rule %q lacks the real index 3", got)
	}
	f.run("set-option", "-t", "side", "@og_disp_session", "1")
	if got := top(); !strings.Contains(got, " 2 ") || strings.Contains(got, " 3 ") {
		t.Errorf("@og_disp_session set: top rule %q should show the shifted index 2", got)
	}
}
