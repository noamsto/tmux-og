package main

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/tmux-og/picker/project"
)

var wtNow = time.Unix(1_800_000_000, 0)

func wtCache(host string, snaps ...project.Snapshot) project.HostCache {
	return project.HostCache{Host: host, SavedAt: wtNow.UnixMilli(), State: project.CacheOK, Snapshots: snaps}
}

func wtSnap(host string, wts ...project.Worktree) project.Snapshot {
	return project.Snapshot{Host: host, Key: testProjectKey, RepoPath: "/r/bare", DefaultBranch: "main", Worktrees: wts}
}

func wtLocal(lines ...string) localRead {
	return parseLocalRead(strings.Join(lines, "\n"))
}

// wLine builds a W row: session, window, project, mirror host ("" = native),
// issue, pr, path.
func wLine(sess, win, proj, mirrorHost, issue, pr, path string) string {
	bw := ""
	if mirrorHost != "" {
		bw = "1"
	}
	f := []string{"W", sess, win, proj, bw, mirrorHost, "", "", "", "", path}
	if mirrorHost != "" {
		f[8], f[9] = issue, pr
	} else {
		f[6], f[7] = issue, pr
	}
	return strings.Join(f, "|")
}

func onlyRow(t *testing.T, secs []wtSection, i int) wtRow {
	t.Helper()
	if len(secs) <= i || len(secs[i].rows) != 1 {
		t.Fatalf("sections = %+v", secs)
	}
	return secs[i].rows[0]
}

func TestWorktreeRowsOpenStates(t *testing.T) {
	leaf := project.LeafName(testProjectKey)
	hubLocal := []string{"S|$1|hub", "S|$2|other", wLine("$1", "@1", testProjectKey, "", "", "", "/w/a")}
	tests := []struct {
		name   string
		caches []project.HostCache
		host   string
		local  localRead
		want   string
	}{
		{"local closed", []project.HostCache{wtCache("local", wtSnap("local", project.Worktree{Path: "/w/a", Branch: "a"}))}, "local", wtLocal(hubLocal[:2]...), "closed"},
		{"local open in hub", []project.HostCache{wtCache("local", wtSnap("local", project.Worktree{Path: "/w/a", Branch: "a"}))}, "local", wtLocal(hubLocal...), "open"},
		{"local open elsewhere", []project.HostCache{wtCache("local", wtSnap("local", project.Worktree{Path: "/w/a", Branch: "a"}))}, "local",
			wtLocal("S|$1|hub", "S|$2|other", wLine("$1", "@1", testProjectKey, "", "", "", "/w/hubroot"), wLine("$2", "@2", "", "", "", "", "/w/a")),
			"open on local (other)"},
		{"local snapshot fallback without hub", []project.HostCache{wtCache("local", wtSnap("local", project.Worktree{Path: "/w/a", Branch: "a", Windows: []project.Window{{Session: "hub", WindowID: "@1"}}}))}, "local",
			wtLocal(hubLocal[:2]...), "open on local (hub)"},
		{"remote open via leaf", []project.HostCache{wtCache("lab", wtSnap("lab", project.Worktree{Path: "/w/a", Branch: "a", Windows: []project.Window{{Session: leaf, WindowID: "@4"}}}))}, "lab", wtLocal(), "open"},
		{"remote open via hub mirror", []project.HostCache{wtCache("lab", wtSnap("lab", project.Worktree{Path: "/w/a", Branch: "a"}))}, "lab",
			wtLocal("S|$1|hub", wLine("$1", "@1", testProjectKey, "", "", "", "/w/hubroot"), wLine("$1", "@2", "", "lab", "", "", "/w/a")), "open"},
		{"remote mirror in other session is not open", []project.HostCache{wtCache("lab", wtSnap("lab", project.Worktree{Path: "/w/a", Branch: "a"}))}, "lab",
			wtLocal("S|$1|hub", "S|$2|x", wLine("$1", "@1", testProjectKey, "", "", "", "/w/hubroot"), wLine("$2", "@2", "", "lab", "", "", "/w/a")), "closed"},
		{"remote open elsewhere", []project.HostCache{wtCache("lab", wtSnap("lab", project.Worktree{Path: "/w/a", Branch: "a", Windows: []project.Window{{Session: "dev", WindowID: "@9"}}}))}, "lab", wtLocal(), "open on lab (dev)"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			secs := buildWorktreeSections(tc.caches, testProjectKey, nil, tc.local, wtNow)
			var got string
			for _, s := range secs {
				if s.rawHost == tc.host {
					got = s.rows[0].stateText()
				}
			}
			if got != tc.want {
				t.Fatalf("state = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestWorktreeRowsLocalSnapshotFallbackInHub(t *testing.T) {
	c := wtCache("local", wtSnap("local", project.Worktree{Path: "/w/a", Branch: "a", Windows: []project.Window{{Session: "hub", WindowID: "@1"}}}))
	local := wtLocal("S|$1|hub", wLine("$1", "@7", testProjectKey, "", "", "", "/w/hubroot"))
	if got := onlyRow(t, buildWorktreeSections([]project.HostCache{c}, testProjectKey, nil, local, wtNow), 0).stateText(); got != "open" {
		t.Fatalf("state = %q", got)
	}
}

func TestWorktreeRowsDuplicates(t *testing.T) {
	loc := wtCache("local", wtSnap("local",
		project.Worktree{Path: "/w/a", Branch: "a"},
		project.Worktree{Path: "/w/solo", Branch: "solo"},
		project.Worktree{Path: "/w/d1", Head: "abc"}))
	lab := wtCache("lab", wtSnap("lab",
		project.Worktree{Path: "/l/a", Branch: "a"},
		project.Worktree{Path: "/l/d1", Head: "abc"}))
	secs := buildWorktreeSections([]project.HostCache{loc, lab}, testProjectKey, nil, localRead{}, wtNow)
	byPath := map[string]wtRow{}
	for _, s := range secs {
		for _, r := range s.rows {
			byPath[r.path] = r
		}
	}
	for path, want := range map[string]string{
		"/w/a": "⚠ also on lab", "/l/a": "⚠ also on local", "/w/solo": "", "/w/d1": "", "/l/d1": "",
	} {
		if got := byPath[path].dupText(); got != want {
			t.Errorf("%s dup = %q, want %q", path, got, want)
		}
	}
	if !byPath["/w/d1"].detached || byPath["/w/d1"].branch != "" {
		t.Errorf("detached row = %+v", byPath["/w/d1"])
	}
	// A host whose snapshot errored holds no checkouts to compare.
	bad := wtSnap("lab", project.Worktree{Path: "/l/a", Branch: "a"})
	bad.Err = errors.New("boom")
	secs = buildWorktreeSections([]project.HostCache{loc, wtCache("lab", bad)}, testProjectKey, nil, localRead{}, wtNow)
	if len(secs) < 1 {
		t.Fatalf("sections = %d, want >= 1", len(secs))
	}
	if len(secs[0].rows) < 1 {
		t.Fatal("no rows")
	}
	if got := secs[0].rows[0].dupText(); got != "" {
		t.Errorf("dup against errored host = %q", got)
	}
}

func TestWorktreeRowsDupListSorted(t *testing.T) {
	wt := project.Worktree{Path: "/w", Branch: "a"}
	caches := []project.HostCache{
		wtCache("zed", wtSnap("zed", wt)), wtCache("lab", wtSnap("lab", wt)), wtCache("local", wtSnap("local", wt)),
	}
	secs := buildWorktreeSections(caches, testProjectKey, nil, localRead{}, wtNow)
	if len(secs) < 1 {
		t.Fatalf("sections = %d, want >= 1", len(secs))
	}
	if len(secs[0].rows) < 1 {
		t.Fatal("no rows")
	}
	if got := secs[0].rows[0].dupText(); got != "⚠ also on lab, zed" {
		t.Fatalf("dup = %q", got)
	}
}

func TestWorktreeSectionsDownHostsDimWithWord(t *testing.T) {
	wt := project.Worktree{Path: "/w", Branch: "a"}
	mk := func(host string, mod func(*project.HostCache)) project.HostCache {
		hc := wtCache(host, wtSnap(host, wt))
		mod(&hc)
		return hc
	}
	caches := []project.HostCache{
		mk("fresh", func(*project.HostCache) {}),
		mk("down", func(h *project.HostCache) { h.State = "timeout" }),
		mk("off", func(h *project.HostCache) { h.Offline = true }),
		mk("old", func(h *project.HostCache) { h.SavedAt = wtNow.Add(-2 * time.Hour).UnixMilli() }),
		mk("older", func(h *project.HostCache) { h.SavedAt = wtNow.Add(-72 * time.Hour).UnixMilli() }),
		mk("mins", func(h *project.HostCache) { h.SavedAt = wtNow.Add(-6 * time.Minute).UnixMilli() }),
	}
	want := map[string]struct {
		word string
		dim  bool
	}{
		"fresh": {"", false}, "down": {"unreachable", true}, "off": {"offline", true},
		"old": {"cached 2h", true}, "older": {"cached 3d", true}, "mins": {"cached 6m", true},
	}
	for _, s := range buildWorktreeSections(caches, testProjectKey, nil, localRead{}, wtNow) {
		w := want[s.host]
		if s.word != w.word || s.dim != w.dim || s.rows[0].dim != w.dim {
			t.Errorf("%s: word %q dim %v rowdim %v, want %+v", s.host, s.word, s.dim, s.rows[0].dim, w)
		}
	}
}

func TestWorktreeSectionErrorHasNoRows(t *testing.T) {
	s := wtSnap("lab", project.Worktree{Path: "/w", Branch: "a"})
	s.Err = errors.New("\x1b[31mboom\x1b[0m")
	secs := buildWorktreeSections([]project.HostCache{wtCache("lab", s)}, testProjectKey, nil, localRead{}, wtNow)
	if len(secs) != 1 || len(secs[0].rows) != 0 || secs[0].word != "boom" || !secs[0].dim {
		t.Fatalf("sections = %+v", secs)
	}
}

func TestWorktreeSectionOrderAndFilter(t *testing.T) {
	wt := project.Worktree{Path: "/w", Branch: "a"}
	other := wtSnap("x")
	other.Key = "github.com/o/other"
	caches := []project.HostCache{
		wtCache("zeta", wtSnap("zeta", wt)), wtCache("beta", wtSnap("beta", wt)), wtCache("alpha", wtSnap("alpha", wt)),
		wtCache("local", wtSnap("local", wt)), wtCache("nokey", other),
	}
	var got []string
	for _, s := range buildWorktreeSections(caches, testProjectKey, []string{"zeta", "missing", "beta"}, localRead{}, wtNow) {
		got = append(got, s.host)
	}
	if want := "local zeta beta alpha"; strings.Join(got, " ") != want {
		t.Fatalf("order = %v, want %s", got, want)
	}
}

func TestWorktreeRowsBareRepoSkippedAndSorted(t *testing.T) {
	c := wtCache("local", wtSnap("local",
		project.Worktree{Path: "/r/bare"},
		project.Worktree{Path: "/w/z", Branch: "b"},
		project.Worktree{Path: "/w/y", Branch: "b"},
		project.Worktree{Path: "/w/a", Branch: "a"},
		project.Worktree{Branch: "nopath"}))
	secs := buildWorktreeSections([]project.HostCache{c}, testProjectKey, nil, localRead{}, wtNow)
	if len(secs) < 1 {
		t.Fatalf("sections = %d, want >= 1", len(secs))
	}
	var got []string
	for _, r := range secs[0].rows {
		got = append(got, r.path)
	}
	if want := "/w/a /w/y /w/z"; strings.Join(got, " ") != want {
		t.Fatalf("rows = %v, want %s", got, want)
	}
}

func TestWorktreeRowsBadges(t *testing.T) {
	loc := wtCache("local", wtSnap("local", project.Worktree{Path: "/w/a", Branch: "a"}, project.Worktree{Path: "/w/b", Branch: "b"}, project.Worktree{Path: "/w/c", Branch: "c"}))
	lab := wtCache("lab", wtSnap("lab", project.Worktree{Path: "/l/a", Branch: "a"}))
	local := wtLocal(
		"S|$1|hub",
		wLine("$1", "@1", testProjectKey, "", "42", "7", "/w/a"),
		wLine("$1", "@2", "", "", "9", "", "/w/b"),
		wLine("$1", "@3", "", "", "", "5", "/w/c"),
		wLine("$1", "@4", "", "lab", "LIN-1", "12", "/l/a"),
	)
	got := map[string]string{}
	for _, s := range buildWorktreeSections([]project.HostCache{loc, lab}, testProjectKey, nil, local, wtNow) {
		for _, r := range s.rows {
			got[r.path] = r.badge
		}
	}
	want := map[string]string{"/w/a": "42 #7", "/w/b": "9", "/w/c": "#5", "/l/a": "LIN-1 #12"}
	for p, w := range want {
		if got[p] != w {
			t.Errorf("%s badge = %q, want %q", p, got[p], w)
		}
	}
}

func TestWorktreeRowsHostileStringsSanitized(t *testing.T) {
	hostile := "\x1b[31mevil\x1b]0;t\x07#(touch x)"
	loc := wtCache("local", wtSnap("local", project.Worktree{Path: "/w/a", Branch: "a" + hostile}))
	lab := wtCache("lab", wtSnap("lab", project.Worktree{Path: "/l/a", Branch: "a" + hostile, Windows: []project.Window{{Session: "s" + hostile, WindowID: "@1"}}}))
	local := parseLocalRead(strings.Join([]string{
		"S|$1|hub" + hostile, wLine("$1", "@1", testProjectKey, "", "I\x1b[1mX", "9\x1b[2J", "/w/a"),
	}, "\n"))
	for _, s := range buildWorktreeSections([]project.HostCache{loc, lab}, testProjectKey, nil, local, wtNow) {
		for _, r := range s.rows {
			for _, str := range []string{r.branch, r.stateText(), r.badge, r.dupText(), r.host} {
				if strings.ContainsAny(str, "\x1b\x07") {
					t.Errorf("control byte survived: %q", str)
				}
			}
		}
	}
	secs := buildWorktreeSections([]project.HostCache{loc, lab}, testProjectKey, nil, local, wtNow)
	if len(secs) < 2 {
		t.Fatalf("sections = %d, want >= 2", len(secs))
	}
	if len(secs[0].rows) < 1 || len(secs[1].rows) < 1 {
		t.Fatal("missing rows")
	}
	if got := secs[1].rows[0].stateText(); got != "open on lab (sevil#(touch x))" {
		t.Errorf("state = %q", got)
	}
	if got := secs[0].rows[0].badge; got != "IX #9" {
		t.Errorf("badge = %q", got)
	}
	if secs[0].rows[0].rawBranch != "a"+hostile {
		t.Errorf("rawBranch lost: %q", secs[0].rows[0].rawBranch)
	}
}

func TestWorktreeLocalArgvShape(t *testing.T) {
	a := worktreeLocalArgv()
	if a[0] != "list-sessions" || a[3] != ";" || a[4] != "list-windows" {
		t.Fatalf("argv = %q", a)
	}
	if n := strings.Count(a[len(a)-1], "|"); n < localReadFields-1 {
		t.Fatalf("format has %d separators", n)
	}
}

func TestParseLocalReadDropsBadRows(t *testing.T) {
	good := wLine("$1", "@1", testProjectKey, "", "1", "2", "/w/a")
	lr := parseLocalRead(strings.Join([]string{
		"S|$1|my|odd|name",
		"S|bad|x",
		good,
		wLine("$1", "@2", "", "", "", "", "/w/has space"),
		wLine("$1", "@3", "", "", "", "", "relative"),
		wLine("x1", "@4", "", "", "", "", "/w/b"),
		wLine("$1", "w5", "", "", "", "", "/w/c"),
		good + "|extra",
		"W|$1|@6|" + testProjectKey + "|||||||", // too few fields via empty path
		wLine("$1", "@7", "https://github.com/o/r.git", "", "", "", "/w/d"),
	}, "\n"))
	if lr.sessions["$1"] != "my|odd|name" || len(lr.sessions) != 1 {
		t.Errorf("sessions = %v", lr.sessions)
	}
	if len(lr.windows) != 2 || lr.windows[0].path != "/w/a" || lr.windows[0].project != testProjectKey {
		t.Fatalf("windows = %+v", lr.windows)
	}
	if lr.windows[1].path != "/w/d" || lr.windows[1].project != "" {
		t.Errorf("non-normalized @og_project kept: %+v", lr.windows[1])
	}
	if id, ok := lr.hub(testProjectKey); !ok || id != "$1" {
		t.Errorf("hub = %q, %v", id, ok)
	}
}

func TestProjectKeysInCaches(t *testing.T) {
	mk := func(keys ...string) project.HostCache {
		hc := project.HostCache{}
		for _, k := range keys {
			hc.Snapshots = append(hc.Snapshots, project.Snapshot{Key: k})
		}
		return hc
	}
	got := projectKeysInCaches([]project.HostCache{mk("b/x", "a/y"), mk("b/x"), {}, mk("a/y", "c/z")})
	if want := "a/y b/x c/z"; strings.Join(got, " ") != want {
		t.Fatalf("keys = %v, want %s", got, want)
	}
	if projectKeysInCaches(nil) != nil {
		t.Fatal("want nil")
	}
}
