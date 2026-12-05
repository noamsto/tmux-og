package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/noamsto/tmux-og/picker/project"
)

var wmNow = time.Unix(1_900_000_000, 0)

func wmSnap(key, def string, wts ...project.Worktree) project.Snapshot {
	return project.Snapshot{Host: "", Key: key, DefaultBranch: def, Worktrees: wts, Drift: project.Drift{Known: true}}
}

func wmCache(host, state string, snaps ...project.Snapshot) project.HostCache {
	return project.HostCache{Host: host, SavedAt: wmNow.UnixMilli(), State: state, Snapshots: snaps}
}

// wtFixture is three hosts: local, a fresh lab sharing feature-a with local,
// and an unreachable box.
func wtFixture() []project.HostCache {
	return []project.HostCache{
		wmCache("local", project.CacheOK, wmSnap(testProjectKey, "main",
			project.Worktree{Path: "/r", Branch: "main"},
			project.Worktree{Path: "/r/feature-a", Branch: "feature-a"},
			project.Worktree{Path: "/r/det", Head: "abc"})),
		wmCache("lab", project.CacheOK, wmSnap(testProjectKey, "main",
			project.Worktree{Path: "/w", Branch: "main"},
			project.Worktree{Path: "/w/feature-a", Branch: "feature-a"})),
		wmCache("box", "down", wmSnap(testProjectKey, "main",
			project.Worktree{Path: "/b", Branch: "main"})),
	}
}

func useWtCaches(t *testing.T, caches func() []project.HostCache) {
	t.Helper()
	orig := readProjectCaches
	readProjectCaches = caches
	t.Cleanup(func() { readProjectCaches = orig })
}

func fixedWtCaches(t *testing.T, caches []project.HostCache) {
	t.Helper()
	useWtCaches(t, func() []project.HostCache { return caches })
}

func newWt(t *testing.T, key string, w, h int) wtModel {
	t.Helper()
	m := newWtModel(map[string]string{"@remote_bridge_hosts": "lab box"}, "dark", key, project.Config{}, wmNow)
	next, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: h})
	return next.(wtModel)
}

func wtKey(t *testing.T, m wtModel, keys ...string) wtModel {
	t.Helper()
	for _, k := range keys {
		var msg tea.KeyPressMsg
		switch k {
		case "tab":
			msg = tea.KeyPressMsg{Code: tea.KeyTab}
		case "enter":
			msg = tea.KeyPressMsg{Code: tea.KeyEnter}
		case "space":
			msg = tea.KeyPressMsg{Code: tea.KeySpace}
		case "down":
			msg = tea.KeyPressMsg{Code: tea.KeyDown}
		case "up":
			msg = tea.KeyPressMsg{Code: tea.KeyUp}
		case "backspace":
			msg = tea.KeyPressMsg{Code: tea.KeyBackspace}
		case "esc":
			msg = tea.KeyPressMsg{Code: tea.KeyEscape}
		default:
			msg = tea.KeyPressMsg{Code: rune(k[0]), Text: k}
		}
		next, _ := m.Update(msg)
		m = next.(wtModel)
	}
	return m
}

func wtFrame(m wtModel) string { return stripANSI(m.View().Content) }

func countWtSeams(t *testing.T) (local, refresh *atomic.Int32) {
	t.Helper()
	local, refresh = new(atomic.Int32), new(atomic.Int32)
	origL, origR := wtLocalRead, wtRefresh
	wtLocalRead = func() string { local.Add(1); return "" }
	wtRefresh = func(project.Config) { refresh.Add(1) }
	t.Cleanup(func() { wtLocalRead, wtRefresh = origL, origR })
	return local, refresh
}

func TestWtFirstPaintExecutesNothing(t *testing.T) {
	bin, marker := t.TempDir(), filepath.Join(t.TempDir(), "ran")
	for _, name := range []string{"ssh", "tailscale", "git", "tmux"} {
		script := "#!/bin/sh\necho " + name + " > " + marker + "\n"
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil { //nolint:gosec // G306: test stub must be executable
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	fixedWtCaches(t, wtFixture())
	local, refresh := countWtSeams(t)
	m := newWt(t, testProjectKey, 100, 30)
	if !strings.Contains(wtFrame(m), "feature-a") {
		t.Fatal("rows not rendered from the caches")
	}
	if local.Load() != 0 || refresh.Load() != 0 {
		t.Errorf("seams ran before Init: local=%d refresh=%d", local.Load(), refresh.Load())
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("first paint executed an external command")
	}
}

func TestWtInitCmds(t *testing.T) {
	fixedWtCaches(t, wtFixture())
	local, refresh := countWtSeams(t)
	m := newWt(t, testProjectKey, 100, 30)
	cmd := m.Init()
	if cmd == nil {
		t.Fatal("Init returned nil")
	}
	ch := runBatchAsync(cmd)
	for range 2 {
		select {
		case <-ch:
		case <-time.After(2 * time.Second):
			t.Fatal("no message")
		}
	}
	if local.Load() != 1 || refresh.Load() != 1 {
		t.Errorf("local=%d refresh=%d, want 1 1", local.Load(), refresh.Load())
	}

	local.Store(0)
	refresh.Store(0)
	nokey := newWt(t, "", 100, 30)
	nokey.key = ""
	ch = runBatchAsync(nokey.Init())
	select {
	case msg := <-ch:
		if _, ok := msg.(wtLocalMsg); !ok {
			t.Errorf("msg = %T, want wtLocalMsg", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no message")
	}
	time.Sleep(50 * time.Millisecond)
	if refresh.Load() != 0 {
		t.Error("refresh ran with no project")
	}
}

func TestWtRefreshedKeepsCursorOnRow(t *testing.T) {
	caches := wtFixture()
	useWtCaches(t, func() []project.HostCache { return caches })
	m := newWt(t, testProjectKey, 100, 30)
	m = wtKey(t, m, "down", "down") // local: det? sorted by branch: "" , feature-a, main
	host, path, _ := m.cursorRow()
	// Reorder: local gains a worktree that sorts first.
	caches = wtFixture()
	caches[0].Snapshots[0].Worktrees = append(caches[0].Snapshots[0].Worktrees, project.Worktree{Path: "/r/aaa", Branch: "aaa"})
	next, _ := m.Update(wtRefreshedMsg{})
	m = next.(wtModel)
	h2, p2, ok := m.cursorRow()
	if !ok || h2 != host || p2 != path {
		t.Errorf("cursor on (%s,%s), want (%s,%s)", h2, p2, host, path)
	}
}

func TestWtTabCycleAndChip(t *testing.T) {
	fixedWtCaches(t, wtFixture())
	m := newWt(t, testProjectKey, 100, 30)
	want := []hostScope{
		{kind: scopeLocal}, {kind: scopeHost, host: "lab"}, {kind: scopeHost, host: "box"}, {kind: scopeAll},
	}
	for _, w := range want {
		m = wtKey(t, m, "tab")
		if m.scope != w {
			t.Fatalf("scope = %+v, want %+v", m.scope, w)
		}
	}
	m = wtKey(t, m, "tab", "tab") // local, lab
	f := wtFrame(m)
	if !strings.Contains(f, "lab │ ") {
		t.Errorf("chip missing:\n%s", f)
	}
	if strings.Contains(f, "/r/feature-a") || strings.Contains(f, "/b") {
		t.Errorf("other sections shown under host scope:\n%s", f)
	}
	if !strings.Contains(f, "/w/feature-a") {
		t.Errorf("lab rows missing:\n%s", f)
	}
	if got, want := stripANSI(renderScopeChip(m.scope, hostColorFunc(m.opts), nil)), "lab"; got != want {
		t.Errorf("chip = %q", got)
	}
}

// The chip is drawn after a leading space: it shows only when that space fits too.
func TestWtScopeChipFitsWithLeadingSpace(t *testing.T) {
	fixedWtCaches(t, wtFixture())
	m := wtKey(t, newWt(t, testProjectKey, 100, 30), "tab", "tab") // lab
	led := "› " + stripANSI(renderScopeChip(m.scope, hostColorFunc(m.opts), nil)) + " │ type to filter... "
	for _, tc := range []struct {
		width int
		chip  bool
	}{{1 + visibleWidth(led), true}, {visibleWidth(led), false}} {
		m.width = tc.width
		got := stripANSI(m.renderSearch())
		if strings.Contains(got, "lab │") != tc.chip || visibleWidth(got) != tc.width {
			t.Errorf("width %d: chip=%v, want %v: %q", tc.width, strings.Contains(got, "lab │"), tc.chip, got)
		}
	}
}

// Rows carry no host cell: a section scrolled past its header keeps the
// header pinned as the first body line.
func TestWtPinsTheCursorSectionHeader(t *testing.T) {
	var wts []project.Worktree
	for i := range 40 {
		wts = append(wts, project.Worktree{Path: fmt.Sprintf("/w/b%02d", i), Branch: fmt.Sprintf("b%02d", i)})
	}
	fixedWtCaches(t, []project.HostCache{
		wmCache("local", project.CacheOK, wmSnap(testProjectKey, "main", project.Worktree{Path: "/r", Branch: "main"})),
		wmCache("lab", project.CacheOK, wmSnap(testProjectKey, "main", wts...)),
	})
	m := newWt(t, testProjectKey, 100, 20)
	for range 38 {
		m = wtKey(t, m, "down")
	}
	lines := strings.Split(wtFrame(m), "\n")
	if len(lines) != 20 {
		t.Fatalf("frame is %d lines, want 20", len(lines))
	}
	if strings.TrimSpace(lines[1]) != "lab" {
		t.Errorf("first body line %q, want the lab header:\n%s", lines[1], wtFrame(m))
	}
	headers := 0
	for _, l := range lines[1:18] {
		if strings.TrimSpace(l) == "lab" {
			headers++
		}
	}
	if body := strings.Join(lines[1:18], "\n"); !strings.Contains(body, "▶ b37") || headers != 1 {
		t.Errorf("cursor row missing or header drawn %d times:\n%s", headers, body)
	}
}

func TestWtTabKeepsCursorByRow(t *testing.T) {
	fixedWtCaches(t, wtFixture())
	m := wtKey(t, newWt(t, testProjectKey, 100, 30), "down") // local feature-a
	m = wtKey(t, m, "tab")                                   // local scope keeps it
	if h, p, _ := m.cursorRow(); h != "local" || p != "/r/feature-a" {
		t.Errorf("cursor on (%s,%s), want local /r/feature-a", h, p)
	}
	m = wtKey(t, m, "tab") // lab: the row is gone, first row
	if h, p, _ := m.cursorRow(); m.cursor != 0 || h != "lab" || p != "/w/feature-a" {
		t.Errorf("cursor %d on (%s,%s), want first lab row", m.cursor, h, p)
	}
}

func TestWtTabNoopWithoutRemoteSection(t *testing.T) {
	fixedWtCaches(t, wtFixture()[:1])
	m := newWt(t, testProjectKey, 100, 30)
	m = wtKey(t, m, "tab")
	if m.scope.kind != scopeAll {
		t.Errorf("scope = %+v, want all", m.scope)
	}
}

func TestWtFilter(t *testing.T) {
	fixedWtCaches(t, wtFixture())
	m := wtKey(t, newWt(t, testProjectKey, 100, 30), "f", "e", "a")
	f := wtFrame(m)
	if !strings.Contains(f, "feature-a") || strings.Contains(f, "/r/det") {
		t.Errorf("fea filter wrong:\n%s", f)
	}
	if n := len(m.refs()); n != 2 {
		t.Errorf("refs = %d, want 2", n)
	}
	m = wtKey(t, m, "backspace", "backspace", "backspace", "q")
	if m.query != "q" {
		t.Errorf("query = %q, want q", m.query)
	}
	m = wtKey(t, m, "space")
	if m.query != "q " {
		t.Errorf("query = %q, want %q", m.query, "q ")
	}
	m = wtKey(t, m, "esc")
	if m.query != "" {
		t.Errorf("esc did not clear the query: %q", m.query)
	}
	// Host match hides sections with no hit.
	m = wtKey(t, m, "l", "a", "b")
	if f := wtFrame(m); strings.Contains(f, "/b\n") || strings.Contains(f, "/r/det") {
		t.Errorf("host filter shows other sections:\n%s", f)
	}
}

func TestWtFrameAlignment(t *testing.T) {
	caches := wtFixture()
	caches[0].Snapshots[0].Worktrees[1].Windows = []project.Window{{Session: "hub", WindowID: "@1"}}
	fixedWtCaches(t, caches)
	m := newWt(t, testProjectKey, 100, 30)
	next, _ := m.Update(wtLocalMsg{out: "S|$1|hub\nW|$1|@1|github.com/o/r|||12||||/r/feature-a\n"})
	m = next.(wtModel)
	f := wtFrame(m)
	lines := strings.Split(f, "\n")
	pathCol := -1
	for _, l := range lines {
		if w := visibleWidth(l); w > 100 {
			t.Errorf("line %d cells > 100: %q", w, l)
		}
		for _, p := range []string{"/r/feature-a", "/r/det", "/w/feature-a", "/b"} {
			before, _, ok := strings.Cut(l, p)
			if !ok {
				continue
			}
			col := visibleWidth(before)
			if pathCol < 0 {
				pathCol = col
			}
			if col != pathCol {
				t.Errorf("path %q at col %d, want %d:\n%s", p, col, pathCol, f)
			}
		}
	}
	for _, want := range []string{"Worktrees", "(detached)", "12", "also on lab", "unreachable", "open"} {
		if !strings.Contains(f, want) {
			t.Errorf("frame missing %q:\n%s", want, f)
		}
	}
	if !strings.Contains(m.View().Content, "\033[") {
		t.Error("no styling in the frame")
	}
}

func TestWtEmptyAndChoice(t *testing.T) {
	fixedWtCaches(t, nil)
	m := newWt(t, "", 100, 30)
	if f := wtFrame(m); !strings.Contains(f, "No projects in the cache — run og project refresh") {
		t.Errorf("no-keys state missing:\n%s", f)
	}

	fixedWtCaches(t, []project.HostCache{wmCache("local", project.CacheOK, wmSnap("github.com/o/a", "main", project.Worktree{Path: "/a", Branch: "x"}))})
	if m = newWt(t, "", 100, 30); m.key != "github.com/o/a" {
		t.Errorf("single key not auto-selected: %q", m.key)
	}
	if f := wtFrame(newWt(t, "github.com/o/zzz", 100, 30)); !strings.Contains(f, "No worktrees of github.com/o/zzz in the cache — run og project refresh") {
		t.Errorf("no-sections state missing:\n%s", f)
	}

	fixedWtCaches(t, []project.HostCache{wmCache("local", project.CacheOK,
		wmSnap("github.com/o/a", "main", project.Worktree{Path: "/a", Branch: "ax"}),
		wmSnap("github.com/o/b", "main", project.Worktree{Path: "/b", Branch: "bx"}))})
	_, refresh := countWtSeams(t)
	m = newWt(t, "", 100, 30)
	f := wtFrame(m)
	if !strings.Contains(f, "github.com/o/a") || !strings.Contains(f, "github.com/o/b") || strings.Contains(f, "ax") {
		t.Errorf("choice list wrong:\n%s", f)
	}
	m = wtKey(t, m, "down")
	next, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	m = next.(wtModel)
	if m.key != "github.com/o/b" || !strings.Contains(wtFrame(m), "bx") {
		t.Errorf("enter did not select b: key=%q", m.key)
	}
	if cmd == nil {
		t.Fatal("selecting a key returned no refresh Cmd")
	}
	select {
	case <-runBatchAsync(cmd):
	case <-time.After(2 * time.Second):
		t.Fatal("no message")
	}
	if refresh.Load() != 1 {
		t.Errorf("refresh calls = %d, want 1", refresh.Load())
	}
}

func TestWtResolveKeyFromEnv(t *testing.T) {
	fixedWtCaches(t, wtFixture())
	t.Setenv("OG_PICKER_CURRENT_SESSION", "$7")
	t.Setenv("OG_PICKER_REMOTE_OPEN", "/x/og-remote-open")
	t.Setenv("OG_PICKER_CLIENT", "/dev/pts/9")
	orig := wtShowProject
	var asked string
	wtShowProject = func(sid string) string { asked = sid; return testProjectKey }
	t.Cleanup(func() { wtShowProject = orig })
	t.Setenv("PATH", t.TempDir())
	m := wtModelFromEnv()
	if asked != "$7" || m.key != testProjectKey || m.remoteOpen != "/x/og-remote-open" || m.client != "/dev/pts/9" {
		t.Errorf("asked=%q key=%q remoteOpen=%q client=%q", asked, m.key, m.remoteOpen, m.client)
	}
	t.Setenv("OG_PICKER_CURRENT_SESSION", "bad")
	asked = ""
	if m = wtModelFromEnv(); asked != "" {
		t.Errorf("non-id session consulted tmux: asked=%q", asked)
	}
}
