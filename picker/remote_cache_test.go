package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/noamsto/tmux-og/picker/probekit"
)

// TestMain points XDG_CACHE_HOME at a regular file, so the remote session
// cache can never be created: no test reads the real ~/.cache, and tests that
// probe hosts cannot leak rows into each other. Cache tests opt in with
// useRemoteCache.
func TestMain(m *testing.M) {
	f, err := os.CreateTemp("", "lz-nocache")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	_ = f.Close()
	_ = os.Setenv("XDG_CACHE_HOME", f.Name())
	code := m.Run()
	_ = os.Remove(f.Name())
	os.Exit(code)
}

func useRemoteCache(t *testing.T) string {
	t.Helper()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	return remoteSessionCacheDir()
}

func seedRemoteCache(t *testing.T, host string, savedAt time.Time, sessions ...string) {
	t.Helper()
	writeRemoteSessionCache(host, sessions, savedAt)
	if _, ok := readRemoteSessionCache(host); !ok {
		t.Fatalf("setup: cache for %s did not round-trip", host)
	}
}

func TestRemoteSessionCacheRoundTrip(t *testing.T) {
	dir := useRemoteCache(t)
	now := time.UnixMilli(1_700_000_000_123)
	writeRemoteSessionCache("lab", []string{"mono", "other"}, now)

	c, ok := readRemoteSessionCache("lab")
	if !ok {
		t.Fatal("cache did not read back")
	}
	if c.Host != "lab" || c.SavedAt != now.UnixMilli() || strings.Join(c.Sessions, ",") != "mono,other" {
		t.Fatalf("got %+v", c)
	}
	info, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Errorf("cache dir mode = %v, want 0700", info.Mode().Perm())
	}
	info, err = os.Stat(filepath.Join(dir, "lab.json"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("cache file mode = %v, want 0600", info.Mode().Perm())
	}
	if _, ok := readRemoteSessionCache("dead"); ok {
		t.Error("a host never cached must not read")
	}
}

// Forgetting one session must drop exactly that row and preserve the
// snapshot's SavedAt, so the host's remaining rows keep their (cached …) age
// instead of jumping to fresh the moment a kill lands.
func TestForgetRemoteSessionCache(t *testing.T) {
	useRemoteCache(t)
	savedAt := time.UnixMilli(1_700_000_000_123)
	seedRemoteCache(t, "lab", savedAt, "mono", "gone", "other")

	forgetRemoteSessionCache("lab", "gone")
	c, ok := readRemoteSessionCache("lab")
	if !ok {
		t.Fatal("cache vanished after a forget")
	}
	if strings.Join(c.Sessions, ",") != "mono,other" {
		t.Errorf("sessions = %v, want mono,other", c.Sessions)
	}
	if c.SavedAt != savedAt.UnixMilli() {
		t.Errorf("SavedAt = %d, want the original %d (a forget must not refresh the age)", c.SavedAt, savedAt.UnixMilli())
	}

	// Forgetting an absent session leaves the list untouched.
	forgetRemoteSessionCache("lab", "absent")
	if c, _ = readRemoteSessionCache("lab"); strings.Join(c.Sessions, ",") != "mono,other" {
		t.Errorf("absent forget changed sessions: %v", c.Sessions)
	}

	// A host with no cache is a no-op.
	forgetRemoteSessionCache("dead", "x")
	if _, ok := readRemoteSessionCache("dead"); ok {
		t.Error("forget created a cache for a host that had none")
	}
}

func TestRemoteSessionCacheIgnoresUntrustedDir(t *testing.T) {
	dir := useRemoteCache(t)
	writeRemoteSessionCache("lab", []string{"mono"}, time.Now())
	if err := os.Chmod(dir, 0o770); err != nil {
		t.Fatal(err)
	}
	if _, ok := readRemoteSessionCache("lab"); ok {
		t.Fatal("a group-writable cache dir must not be read")
	}
	writeRemoteSessionCache("lab", []string{"planted"}, time.Now())
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if c, _ := readRemoteSessionCache("lab"); strings.Join(c.Sessions, ",") != "mono" {
		t.Fatalf("an untrusted dir must not be written into, got %+v", c)
	}
}

// Two aliases can sanitise to one filename; the host field keeps one host's
// sessions from rendering under the other.
func TestRemoteSessionCacheRejectsHostMismatch(t *testing.T) {
	useRemoteCache(t)
	writeRemoteSessionCache("a:b", []string{"mono"}, time.Now())
	if _, ok := readRemoteSessionCache("a_b"); ok {
		t.Fatal("cache written for a:b must not read back as a_b")
	}
}

func TestRemoteCacheStaleBoundary(t *testing.T) {
	now := time.UnixMilli(1_700_000_000_000)
	at := func(age time.Duration) remoteSessionCache {
		return remoteSessionCache{SavedAt: now.Add(-age).UnixMilli()}
	}
	if remoteCacheStale(at(probekit.RemoteCacheStaleAfter), now) {
		t.Error("exactly the threshold must still be fresh")
	}
	if !remoteCacheStale(at(probekit.RemoteCacheStaleAfter+time.Millisecond), now) {
		t.Error("past the threshold must be stale")
	}
}

func TestCollectRemoteItemsWritesCache(t *testing.T) {
	useRemoteCache(t)
	opts := map[string]string{"@remote_bridge_hosts": "lab serverless"}
	probe := func(host string) (remoteProbeResult, error) {
		if host == "serverless" {
			return remoteProbeResult{}, probekit.ErrRemoteNoServer
		}
		return probeWithSessions("mono", "other"), nil
	}
	seedRemoteCache(t, "serverless", time.Now(), "gone")

	collectRemoteItems(opts, parseBridgeSessions("lab-mono|lab|mono\n"), probe, noRestore)

	if c, _ := readRemoteSessionCache("lab"); strings.Join(c.Sessions, ",") != "mono,other" {
		t.Errorf("cache must hold the raw list, bridged sessions included; got %+v", c)
	}
	if c, ok := readRemoteSessionCache("serverless"); !ok || len(c.Sessions) != 0 {
		t.Errorf("a no-server answer must cache an empty list; got %+v ok=%v", c, ok)
	}
}

func TestCollectRemoteItemsUnreachableKeepsCachedRows(t *testing.T) {
	useRemoteCache(t)
	savedAt := time.Now().Add(-time.Minute)
	seedRemoteCache(t, "lab", savedAt, "mono", "other")
	opts := map[string]string{"@remote_bridge_hosts": "lab"}
	probe := func(string) (remoteProbeResult, error) { return remoteProbeResult{}, errors.New("unreachable") }

	items := collectRemoteItems(opts, nil, probe, noRestore)
	if len(items) != 4 {
		t.Fatalf("expected header + host + 2 cached rows, got %d: %+v", len(items), items)
	}
	if !strings.Contains(items[1].plain, "unreachable") {
		t.Errorf("host row must still say unreachable: %q", items[1].plain)
	}
	for i, sess := range []string{"mono", "other"} {
		row := items[i+2]
		if row.remoteSess != sess || row.target != "remote:lab:"+sess {
			t.Errorf("row %d: got %+v, want cached %s", i, row, sess)
		}
		// Only a minute old, yet stale: the probe failed, so nothing vouches for it.
		if !strings.Contains(row.plain, "(cached 1m ago)") {
			t.Errorf("row %d must be marked stale: %q", i, row.plain)
		}
	}
	if c, _ := readRemoteSessionCache("lab"); c.SavedAt != savedAt.UnixMilli() {
		t.Errorf("a failed probe must not rewrite the cache: %+v", c)
	}
}

func TestCollectRemoteItemsSpecialStatesIgnoreCache(t *testing.T) {
	for name, probeErr := range map[string]error{
		"needs auth":       probekit.ErrRemoteNeedsAuth,
		"host key changed": probekit.ErrRemoteHostKeyChanged,
		"tailscale check":  &probekit.TailscaleCheckErr{},
	} {
		t.Run(name, func(t *testing.T) {
			useRemoteCache(t)
			savedAt := time.Now()
			seedRemoteCache(t, "lab", savedAt, "mono")
			opts := map[string]string{"@remote_bridge_hosts": "lab"}
			probe := func(string) (remoteProbeResult, error) { return remoteProbeResult{}, probeErr }

			items := collectRemoteItems(opts, nil, probe, noRestore)
			if len(items) != 2 {
				t.Fatalf("expected header + host row only, got %+v", items)
			}
			if c, _ := readRemoteSessionCache("lab"); c.SavedAt != savedAt.UnixMilli() {
				t.Errorf("cache must be left alone: %+v", c)
			}
		})
	}
}

func TestPendingRemoteItemsPaintsCache(t *testing.T) {
	useRemoteCache(t)
	seedRemoteCache(t, "lab", time.Now(), "mono", "other")
	seedRemoteCache(t, "old", time.Now().Add(-10*time.Minute), "work")
	opts := map[string]string{"@remote_bridge_hosts": "lab old"}
	bridges := firstPaintBridges([]listItem{{target: "lab-mono", session: "lab-mono", bridgeHost: "lab"}})

	plains := []string{}
	for _, it := range pendingRemoteItems(opts, bridges) {
		plains = append(plains, it.plain)
	}
	want := []string{
		"lab  " + remotePendingNote,
		remoteTreeMid + " other",
		"old  " + remotePendingNote,
		remoteTreeMid + " work  (cached 10m ago)",
	}
	got := plains[1:]
	if len(got) != len(want) {
		t.Fatalf("rows = %q, want %q", got, want)
	}
	for i := range want {
		if !strings.HasSuffix(got[i], want[i]) {
			t.Errorf("row %d = %q, want suffix %q", i, got[i], want[i])
		}
	}
}

func TestFirstPaintCachedRemoteSearchableByHost(t *testing.T) {
	useRemoteCache(t)
	seedRemoteCache(t, "halo", time.Now(), "agents")
	opts := map[string]string{"@remote_bridge_hosts": "halo lab"}
	m := newPickerModel(false, false, false, opts, "dark", []listItem{{target: "tmux-og", searchText: "tmux-og"}}, "")
	m.query = "halo"
	m = m.withFilter()

	var targets []string
	for _, it := range m.visible {
		if !it.isHeader {
			targets = append(targets, it.target)
		}
	}
	if strings.Join(targets, ",") != "remote:halo,remote:halo:agents" {
		t.Fatalf("query %q matched %v, want the halo host and its cached session", m.query, targets)
	}
}

// The probe lands under a typed query with the cursor on a cached row: a
// session vanishes and others appear above it, and neither the selection nor
// the query may move.
func TestRemoteMsgOverCachedRowsKeepsCursorAndQuery(t *testing.T) {
	useRemoteCache(t)
	seedRemoteCache(t, "lab", time.Now().Add(-30*time.Minute), "mono", "other")
	opts := map[string]string{"@remote_bridge_hosts": "lab"}
	m := newPickerModel(false, false, false, opts, "dark", []listItem{{target: "tmux-og", searchText: "tmux-og"}}, "")
	m.query = "lab"
	m = m.withFilter()
	m = m.restoreCursor("remote:lab:other")
	if m.currentTarget() != "remote:lab:other" {
		t.Fatalf("setup: cursor not on the cached row: %+v", m.visible)
	}
	before := m.cursor

	probe := func(string) (remoteProbeResult, error) { return probeWithSessions("a", "b", "other"), nil }
	next, _ := m.Update(remoteMsg{items: collectRemoteItems(opts, nil, probe, noRestore)})
	nm := next.(tuiModel)

	if nm.query != "lab" {
		t.Errorf("query reset to %q", nm.query)
	}
	if got := nm.currentTarget(); got != "remote:lab:other" {
		t.Fatalf("cursor moved to %q", got)
	}
	if nm.cursor == before {
		t.Errorf("setup: the merge should have shifted the row's index (still %d)", before)
	}
	for _, it := range nm.visible {
		if it.remoteSess == "mono" {
			t.Errorf("a session the probe no longer reports must drop: %+v", it)
		}
		if strings.Contains(it.plain, "cached") {
			t.Errorf("a fresh probe must replace cached rows: %q", it.plain)
		}
	}
}

// writeRawRemoteCache puts hand-written bytes where the cache for host lives,
// standing in for a file written by another version.
func writeRawRemoteCache(t *testing.T, host, body string) {
	t.Helper()
	dir := useRemoteCache(t)
	writeRemoteSessionCache(host, nil, time.Now())
	path := filepath.Join(dir, probekit.HostFileName(host)+".json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// A cache written before ids existed still loads; its rows carry no kill id.
func TestPendingRemoteItemsOldCacheHasNoSessionID(t *testing.T) {
	writeRawRemoteCache(t, "lab", fmt.Sprintf(`{"host":"lab","saved_at":%d,"sessions":["mono"]}`, time.Now().UnixMilli()))
	opts := map[string]string{"@remote_bridge_hosts": "lab"}

	var found bool
	for _, it := range pendingRemoteItems(opts, nil) {
		if it.remoteSess == "mono" {
			found = true
			if it.remoteSessionID != "" {
				t.Errorf("cached row remoteSessionID = %q, want empty", it.remoteSessionID)
			}
		}
	}
	if !found {
		t.Fatal("old-format cache produced no mono row")
	}
}

func TestPendingRemoteItemsGarbageCacheYieldsNoRows(t *testing.T) {
	writeRawRemoteCache(t, "lab", `{"sessions":7}`)
	opts := map[string]string{"@remote_bridge_hosts": "lab"}

	for _, it := range pendingRemoteItems(opts, nil) {
		if it.remoteSess != "" {
			t.Errorf("garbage cache produced session row %+v", it)
		}
	}
}

// unreachableCollapseModel is a probed model whose Remote section has a live
// host "live" (session "s") then an unreachable host "down" over three cached
// sessions (a, b, c) — collectRemoteItems's sorted, live-first order. It
// returns the filtered model and the raw probed rows.
func unreachableCollapseModel(t *testing.T) (tuiModel, []listItem) {
	t.Helper()
	useRemoteCache(t)
	seedRemoteCache(t, "down", time.Now(), "a", "b", "c")
	opts := map[string]string{"@remote_bridge_hosts": "down live"}
	probe := func(host string) (remoteProbeResult, error) {
		if host == "live" {
			return probeWithSessions("s"), nil
		}
		return remoteProbeResult{}, errors.New("down")
	}
	items := collectRemoteItems(opts, nil, probe, noRestore)
	m := tuiModel{tmuxOpts: opts, remoteItems: items}
	return m.recombine().withFilter(), items
}

// An unreachable host's cached children are collapsed behind its host row by
// default, and the note names how many are hidden. Expanding brings them back
// (the raw remoteItems slice is untouched either way).
func TestCollapsedUnreachableHostHidesCachedRows(t *testing.T) {
	m, items := unreachableCollapseModel(t)

	downIdx := findVisible(t, m, func(it listItem) bool {
		return it.remoteHost == "down" && it.remoteSess == ""
	})
	down := m.visible[downIdx]
	if !down.remoteCollapsed {
		t.Fatalf("down host row is not collapsed: %+v", down)
	}
	if !strings.Contains(down.plain, "(unreachable — 3 cached, → expand)") {
		t.Errorf("down host row plain = %q, want the cached-count note", down.plain)
	}
	for _, it := range m.visible {
		if it.remoteHost == "down" && it.remoteSess != "" {
			t.Fatalf("cached child %q visible while collapsed", it.remoteSess)
		}
	}
	findVisible(t, m, func(it listItem) bool { return it.remoteHost == "live" && it.remoteSess == "" })
	findVisible(t, m, func(it listItem) bool { return it.remoteHost == "live" && it.remoteSess == "s" })
	if len(m.remoteItems) != len(items) {
		t.Fatalf("remoteItems shrank to %d, want the original %d", len(m.remoteItems), len(items))
	}

	m.remoteExpanded = map[string]bool{"down": true}
	m = m.withFilter()
	for _, sess := range []string{"a", "b", "c"} {
		findVisible(t, m, func(it listItem) bool {
			return it.remoteHost == "down" && it.remoteSess == sess
		})
	}
	downIdx = findVisible(t, m, func(it listItem) bool {
		return it.remoteHost == "down" && it.remoteSess == ""
	})
	if m.visible[downIdx].remoteCollapsed {
		t.Errorf("down host row still collapsed after expanding")
	}
}

// An unreachable host with no cache keeps its plain open-default note: there
// is nothing to collapse, so it must not claim a cached count.
func TestUnreachableHostWithoutCacheKeepsOpenDefaultNote(t *testing.T) {
	opts := map[string]string{"@remote_bridge_hosts": "down"}
	probe := func(string) (remoteProbeResult, error) {
		return remoteProbeResult{}, errors.New("down")
	}
	items := collectRemoteItems(opts, nil, probe, noRestore)
	m := tuiModel{tmuxOpts: opts, remoteItems: items}
	m = m.recombine().withFilter()

	idx := findVisible(t, m, func(it listItem) bool {
		return it.remoteHost == "down" && it.remoteSess == ""
	})
	row := m.visible[idx]
	if !strings.Contains(row.plain, "(unreachable — open default)") {
		t.Errorf("plain = %q, want the open-default note", row.plain)
	}
	if strings.Contains(row.plain, "cached") {
		t.Errorf("plain = %q, must not mention cached", row.plain)
	}
}

// A query is not collapsed: a cached row matching the query surfaces under its
// host row, even though the host is collapsed in the no-query view.
func TestQuerySurfacesCachedRowOfCollapsedHost(t *testing.T) {
	m, _ := unreachableCollapseModel(t)
	downIdx := findVisible(t, m, func(it listItem) bool {
		return it.remoteHost == "down" && it.remoteSess == ""
	})
	if !m.visible[downIdx].remoteCollapsed {
		t.Fatalf("setup: down host is not collapsed")
	}

	m.query = "a"
	m = m.withFilter()
	findVisible(t, m, func(it listItem) bool {
		return it.remoteHost == "down" && it.remoteSess == "a"
	})
	findVisible(t, m, func(it listItem) bool {
		return it.remoteHost == "down" && it.remoteSess == ""
	})
}

// Host scope always shows a host's children uncollapsed, collapsed state or
// not — the scope itself is the expansion.
func TestHostScopeShowsCachedRowsUncollapsed(t *testing.T) {
	m, _ := unreachableCollapseModel(t)
	m.query = ""
	m.scope = hostScope{kind: scopeHost, host: "down"}
	m = m.recombine().withFilter()

	for _, sess := range []string{"a", "b", "c"} {
		findVisible(t, m, func(it listItem) bool {
			return it.remoteHost == "down" && it.remoteSess == sess
		})
	}
	idx := findVisible(t, m, func(it listItem) bool {
		return it.remoteHost == "down" && it.remoteSess == ""
	})
	if m.visible[idx].remoteCollapsed {
		t.Errorf("host row collapsed in host scope")
	}
}

func TestCachedRemoteSessionRowsDropExpired(t *testing.T) {
	now := time.Now()
	mk := func(age time.Duration) remoteSessionCache {
		return remoteSessionCache{Host: "lab", SavedAt: now.Add(-age).UnixMilli(), Sessions: []string{"mono"}}
	}
	if rows := cachedRemoteSessionRows(mk(probekit.RemoteCacheDropAfter+time.Minute), nil, true, false, now, "", ""); len(rows) != 0 {
		t.Errorf("expired cache rendered %d rows, want none", len(rows))
	}
	if rows := cachedRemoteSessionRows(mk(30*time.Minute), nil, true, false, now, "", ""); len(rows) != 1 {
		t.Errorf("stale but unexpired cache rendered %d rows, want 1", len(rows))
	}
}

func TestCachedRemoteWindowRowsDropExpired(t *testing.T) {
	now := time.Now()
	mk := func(age time.Duration) remoteWindowCache {
		return remoteWindowCache{Host: "lab", SavedAt: now.Add(-age).UnixMilli(), Windows: []remoteWindow{{Session: "mono", ID: "@1", Name: "a"}}}
	}
	if rows := cachedRemoteWindowRows(mk(probekit.RemoteCacheDropAfter+time.Minute), nil, true, false, now, "", ""); len(rows) != 0 {
		t.Errorf("expired cache rendered %d rows, want none", len(rows))
	}
	if rows := cachedRemoteWindowRows(mk(30*time.Minute), nil, true, false, now, "", ""); len(rows) != 1 {
		t.Errorf("stale but unexpired cache rendered %d rows, want 1", len(rows))
	}
}
