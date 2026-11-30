package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/tmux-og/picker/palette"
	"github.com/noamsto/tmux-og/picker/project"
)

const testProjectKey = "github.com/o/r"

// projRow is a 13-field snapshot row: pane, session, project key, bridge host.
func projRow(pane, sess, key, bridgeHost string) string {
	return fmt.Sprintf("%%%s|%s|0|/home/noams/src|1900000200|%s|fish|%s||/home/noams/src|||%s", pane, sess, bridgeHost, pane, key)
}

func useProjectCache(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("HOME", "/home/noams")
}

func seedHost(host, state string, savedAgo time.Duration, offline bool, drift project.Drift, branch string, windows ...project.Window) {
	snap := project.Snapshot{
		Host: host, Key: testProjectKey, DefaultBranch: branch, Drift: drift,
		Worktrees: []project.Worktree{{Path: "/w", Branch: branch, Windows: windows}},
	}
	project.WriteCache(host, project.HostCache{
		Host: host, SavedAt: time.Now().Add(-savedAgo).UnixMilli(), State: state, Offline: offline,
		Snapshots: []project.Snapshot{snap},
	})
}

func hubSnap() panesSnapshot {
	return panesSnapshot{
		projRow("1", "hub", testProjectKey, ""),
		projRow("2", "plain", "", ""),
	}
}

func countReads(t *testing.T) *int {
	t.Helper()
	n := new(int)
	orig := readProjectCaches
	readProjectCaches = func() []project.HostCache { *n++; return orig() }
	t.Cleanup(func() { readProjectCaches = orig })
	return n
}

func itemFor(items []listItem, name string) listItem {
	for _, it := range items {
		if it.session == name {
			return it
		}
	}
	return listItem{}
}

func TestProjectRowChipsDriftAndState(t *testing.T) {
	useProjectCache(t)
	seedHost("local", project.CacheOK, 0, false, project.Drift{Known: true}, "main")
	seedHost("lab", project.CacheOK, 0, false, project.Drift{Known: true, Behind: 3}, "main", project.Window{Session: "s", WindowID: "@1"})
	items := buildSessionItems(nil, hubSnap(), nil, "dark", false, "")
	hub := itemFor(items, "hub")
	for _, want := range []string{"local", "lab main ↓3", "live"} {
		if !strings.Contains(hub.plain, want) {
			t.Errorf("hub row lacks %q: %q", want, hub.plain)
		}
	}
	if strings.Contains(hub.plain, "local main") {
		t.Errorf("an up-to-date host renders no drift chip: %q", hub.plain)
	}
	for _, want := range []string{"local", "lab"} {
		if !strings.Contains(hub.searchText, want) {
			t.Errorf("searchText %q lacks host %q", hub.searchText, want)
		}
	}
	plain := itemFor(items, "plain")
	for _, bad := range []string{"local", "lab", "live", "idle"} {
		if strings.Contains(plain.plain, bad) {
			t.Errorf("plain row must carry no strip, has %q: %q", bad, plain.plain)
		}
	}
}

func TestProjectRowIdleWhenNoWindows(t *testing.T) {
	useProjectCache(t)
	seedHost("local", project.CacheOK, 0, false, project.Drift{}, "main")
	hub := itemFor(buildSessionItems(nil, hubSnap(), nil, "dark", false, ""), "hub")
	if !strings.Contains(hub.plain, "idle") || strings.Contains(hub.plain, "live") {
		t.Errorf("want idle: %q", hub.plain)
	}
}

func TestProjectRowColumnAlignment(t *testing.T) {
	useProjectCache(t)
	seedHost("local", project.CacheOK, 0, false, project.Drift{}, "main")
	seedHost("lab", project.CacheOK, 0, false, project.Drift{Known: true, Behind: 3}, "main")
	snap := append(hubSnap(), projRow("3", "lab-x", "", "lab"))
	items := buildSessionItems(nil, snap, nil, "dark", false, "")
	hdr := items[0]
	col := func(s, needle string) int {
		i := strings.Index(s, needle)
		if i < 0 {
			t.Fatalf("%q not in %q", needle, s)
		}
		return visibleWidth(s[:i])
	}
	if col(hdr.plain, "Hosts") <= col(hdr.plain, iconHost) {
		t.Errorf("Hosts must follow the Host column: %q", hdr.plain)
	}
	if strings.Contains(hdr.plain, iconHost+" Hosts") || strings.Contains(hdr.plain, "Hosts"+iconHost) {
		t.Errorf("Hosts label carries no host icon: %q", hdr.plain)
	}
	hub := itemFor(items, "hub")
	if h, r := col(hdr.plain, "Hosts"), col(hub.plain, "lab"); h != r {
		t.Errorf("Hosts starts at %d in the header, %d in the hub row", h, r)
	}
	for _, name := range []string{"hub", "plain", "lab-x"} {
		it := itemFor(items, name)
		if h, r := col(hdr.plain, "Path"), col(it.plain, "~/"); h != r {
			t.Errorf("Path starts at %d in the header, %d in row %s: %q", h, r, name, it.plain)
		}
	}
}

func TestProjectRowDimVariants(t *testing.T) {
	useProjectCache(t)
	seedHost("local", project.CacheOK, 0, false, project.Drift{Known: true}, "main")
	seedHost("fresh", project.CacheOK, 0, false, project.Drift{Known: true}, "main")
	seedHost("old", project.CacheOK, 48*time.Hour, false, project.Drift{Known: true}, "main")
	seedHost("down", "unreachable — timeout", 0, false, project.Drift{Known: true}, "main")
	seedHost("ts", project.CacheOK, 0, true, project.Drift{Known: true}, "main")
	hub := itemFor(buildSessionItems(nil, hubSnap(), nil, "dark", false, ""), "hub")
	hostColor := hostColorFunc(nil)
	dim := "\033[2m"
	chip := func(host, color string) string { return color + host + "\033[0m" }
	localColor := ansiFg(roleHex(nil, palette.Mauve))
	for host, wantDim := range map[string]bool{"local": false, "fresh": false, "old": true, "down": true, "ts": true} {
		color := hostColor(host)
		if host == "local" {
			color = localColor
		}
		got := strings.Contains(hub.display, dim+chip(host, color))
		if got != wantDim {
			t.Errorf("host %s dim=%v, want %v in %q", host, got, wantDim, hub.display)
		}
		if !wantDim && !strings.Contains(hub.display, chip(host, color)) {
			t.Errorf("host %s lacks its colour chip in %q", host, hub.display)
		}
	}
}

func TestProjectRowAllUnreachable(t *testing.T) {
	useProjectCache(t)
	seedHost("local", "unreachable — x", 0, false, project.Drift{}, "main", project.Window{Session: "s", WindowID: "@1"})
	seedHost("lab", "needs a Tailscale SSH check", 0, false, project.Drift{}, "main")
	hub := itemFor(buildSessionItems(nil, hubSnap(), nil, "dark", false, ""), "hub")
	if !strings.Contains(hub.plain, "unreachable") {
		t.Errorf("want unreachable: %q", hub.plain)
	}
}

func TestProjectRowKeyAbsentFromCaches(t *testing.T) {
	useProjectCache(t)
	project.WriteCache("lab", project.HostCache{Host: "lab", SavedAt: time.Now().UnixMilli(), State: project.CacheOK,
		Snapshots: []project.Snapshot{{Host: "lab", Key: "github.com/other/repo", DefaultBranch: "main"}}})
	items := buildSessionItems(nil, hubSnap(), nil, "dark", false, "")
	hub := itemFor(items, "hub")
	if strings.Contains(hub.plain, "lab") || !strings.Contains(hub.plain, "idle") {
		t.Errorf("want no chips and idle: %q", hub.plain)
	}
	if !strings.Contains(items[0].plain, "Hosts") {
		t.Errorf("a project row still gets the Hosts column: %q", items[0].plain)
	}
}

func TestProjectRowHostileTextSanitized(t *testing.T) {
	useProjectCache(t)
	seedHost("evil\x1b[31m#(rm)", project.CacheOK, 0, false, project.Drift{}, "main")
	hub := itemFor(buildSessionItems(nil, hubSnap(), nil, "dark", false, ""), "hub")
	if strings.Contains(hub.display, "\x1b[31m") {
		t.Errorf("remote-derived escape leaked: %q", hub.display)
	}
}

func TestProjectStripFoldsOverflow(t *testing.T) {
	useProjectCache(t)
	for i := range 12 {
		seedHost(fmt.Sprintf("host-number-%02d", i), project.CacheOK, 0, false, project.Drift{}, "main")
	}
	hub := itemFor(buildSessionItems(nil, hubSnap(), nil, "dark", false, ""), "hub")
	if !strings.Contains(hub.plain, "+") || strings.Contains(hub.plain, "host-number-11") {
		t.Errorf("overflow chips must fold into +N: %q", hub.plain)
	}
	if w := visibleWidth(strings.Fields(hub.plain)[0]); w == 0 {
		t.Fatal("unexpected empty row")
	}
}

func TestNoProjectRowsNeverReadsCaches(t *testing.T) {
	useProjectCache(t)
	reads := countReads(t)
	snap := panesSnapshot{projRow("1", "a", "", ""), projRow("2", "b", "", "lab")}
	items := buildSessionItems(nil, snap, nil, "dark", false, "")
	if *reads != 0 {
		t.Fatalf("readProjectCaches called %d times without a project session", *reads)
	}
	if strings.Contains(items[0].plain, "Hosts") {
		t.Errorf("no Hosts column without a project row: %q", items[0].plain)
	}
	buildSessionItems(nil, hubSnap(), nil, "dark", false, "")
	if *reads != 1 {
		t.Fatalf("project session read the caches %d times, want 1", *reads)
	}
}

func TestProjectRowsExecuteNothing(t *testing.T) {
	useProjectCache(t)
	bin, marker := t.TempDir(), filepath.Join(t.TempDir(), "ran")
	for _, name := range []string{"ssh", "tailscale", "git", "tmux"} {
		script := "#!/bin/sh\necho " + name + " > " + marker + "\n"
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o755); err != nil { //nolint:gosec // G306: test stub must be executable
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	seedHost("local", project.CacheOK, 0, false, project.Drift{}, "main")
	seedHost("lab", project.CacheOK, 0, true, project.Drift{Known: true, Ahead: 1}, "main")
	items := buildSessionItems(nil, hubSnap(), nil, "dark", false, "")
	if !strings.Contains(itemFor(items, "hub").plain, "lab") {
		t.Fatal("row not rendered from the seeded cache")
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("rendering project rows executed an external command")
	}
}
