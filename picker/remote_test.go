package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/noamsto/tmux-og/picker/hostcolor"
	"github.com/noamsto/tmux-og/picker/probekit"
	"github.com/noamsto/tmux-remux/pkg/manifest"
)

// noRestore is a stub restoreProbe for tests that don't exercise the
// tmux-remux-snapshot listing. Every collectRemoteItems call needs an
// explicit one — passing nil would fall back to the real ssh implementation
// and either hang or flake in CI.
func noRestore(string) (manifest.Manifest, error) {
	return manifest.Manifest{}, errors.New("no snapshot")
}

func probeWithSessions(sessions ...string) remoteProbeResult {
	return remoteProbeResult{Sessions: sessions}
}

func probeWithIdentity(id remoteIdentity, sessions ...string) remoteProbeResult {
	return remoteProbeResult{Identity: id, Sessions: sessions}
}

func TestParseRemoteHosts(t *testing.T) {
	got := parseRemoteHosts("  tp-g6   lab\ttp-g6 ")
	want := []string{"tp-g6", "lab"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("got[%d]=%q want %q", i, got[i], want[i])
		}
	}
	if parseRemoteHosts("") != nil {
		t.Errorf("empty should be nil")
	}
}

func TestRemoteSessionsForHost(t *testing.T) {
	probe := func(host string) (remoteProbeResult, error) {
		switch host {
		case "down":
			return remoteProbeResult{}, errors.New("ssh failed")
		case "serverless":
			return remoteProbeResult{}, probekit.ErrRemoteNoServer
		case "empty":
			return remoteProbeResult{}, nil
		}
		return probeWithSessions("mono", "nix-config", ""), nil
	}
	local := parseBridgeSessions("lab-mono|lab|mono\n")

	sess, state := remoteSessionsForHost("lab", local, probe)
	if state != remoteProbeOK {
		t.Fatalf("state = %v, want remoteProbeOK", state)
	}
	if len(sess) != 1 || sess[0] != "nix-config" {
		t.Fatalf("got %v, want [nix-config] (mono suppressed)", sess)
	}

	if _, state := remoteSessionsForHost("down", local, probe); state != remoteProbeUnreachable {
		t.Fatalf("down host state = %v, want remoteProbeUnreachable", state)
	}

	// A reachable host whose tmux server is down must not read as unreachable.
	if _, state := remoteSessionsForHost("serverless", local, probe); state != remoteProbeNoServer {
		t.Fatalf("serverless host state = %v, want remoteProbeNoServer", state)
	}

	if _, state := remoteSessionsForHost("empty", local, probe); state != remoteProbeNoServer {
		t.Fatalf("empty probe state = %v, want remoteProbeNoServer", state)
	}
}

func TestParseBridgeSessionsIgnoresOrdinaryLocalNames(t *testing.T) {
	bridges := parseBridgeSessions("nix-config||\nnix-config-remote|nix|config\nold-nix-config|nix|\n")

	if !bridges[bridgeSessionKey("nix", "config")] {
		t.Fatalf("new bridge was not indexed: %+v", bridges)
	}
	if !bridges[bridgeSessionLegacyKey("old-nix-config")] {
		t.Fatalf("legacy bridge was not indexed: %+v", bridges)
	}
	if len(bridges) != 2 {
		t.Fatalf("ordinary local session was treated as a bridge: %+v", bridges)
	}
}

func TestParseBridgeMirrors(t *testing.T) {
	raw := "nix-config-remote|nix|config\n" + // pair-keyed
		"lab-work|lab|\n" + // legacy convention: name = host-sess
		"nix-config||\n" + // ordinary local session, no @bridge_host
		"weird|lab|\n" // legacy-named without the host- prefix, unresolvable

	got := parseBridgeMirrors(raw)
	want := []bridgeMirror{
		{host: "nix", sess: "config", target: "nix-config-remote"},
		{host: "lab", sess: "work", target: "lab-work"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("got[%d]=%+v want %+v", i, got[i], want[i])
		}
	}
}

func TestCollectRemoteItemsKeepsOrdinaryLocalCollision(t *testing.T) {
	opts := map[string]string{"@remote_bridge_hosts": "nix"}
	probe := func(string) (remoteProbeResult, error) { return probeWithSessions("config"), nil }
	bridges := parseBridgeSessions("nix-config||\n")

	items := collectRemoteItems(opts, bridges, probe, noRestore)
	if len(items) != 3 {
		t.Fatalf("expected header + nix + config, got %d: %+v", len(items), items)
	}
	if items[2].remoteSess != "config" {
		t.Fatalf("ordinary local nix-config should not suppress remote config: %+v", items[2])
	}
}

func TestCollectRemoteItems(t *testing.T) {
	opts := map[string]string{"@remote_bridge_hosts": "lab dead"}
	probe := func(host string) (remoteProbeResult, error) {
		if host == "dead" {
			return remoteProbeResult{}, errors.New("unreachable")
		}
		return probeWithSessions("mono", "other"), nil
	}
	local := parseBridgeSessions("lab-mono|lab|mono\n")

	items := collectRemoteItems(opts, local, probe, noRestore)
	if len(items) != 4 {
		t.Fatalf("expected header + lab + lab's other + dead, got %d: %+v", len(items), items)
	}
	if !items[0].isRemoteHeader {
		t.Fatalf("first row should be remote header")
	}
	if items[1].remoteHost != "lab" || items[1].remoteSess != "" {
		t.Fatalf("host row should precede its sessions; got %+v", items[1])
	}

	var labels []string
	for _, it := range items[1:] {
		if it.remoteHost == "" {
			t.Fatalf("row missing remoteHost: %+v", it)
		}
		labels = append(labels, it.plain)
	}
	joined := strings.Join(labels, " | ")
	if !strings.Contains(joined, remoteTreeMid+" other") {
		t.Errorf("missing tree row for other in %q", joined)
	}
	if strings.Contains(joined, "mono") {
		t.Errorf("bridged lab-mono should be suppressed; got %q", joined)
	}
	if !strings.Contains(joined, "dead") || !strings.Contains(joined, "unreachable") {
		t.Errorf("dead host should appear as bare unreachable row; got %q", joined)
	}
}

// Probed hosts are grouped: OK/NoServer first, then auth/tailscale/host-key,
// then unreachable, each group keeping config order (#1399).
func TestCollectRemoteItemsOrdersByProbeGroup(t *testing.T) {
	useRemoteCache(t)
	now := time.Now()
	seedRemoteCache(t, "down1", now.Add(-time.Minute), "s1")
	seedRemoteCache(t, "down2", now.Add(-time.Minute), "s1")

	opts := map[string]string{"@remote_bridge_hosts": "down1 live1 auth1 hostkey1 ts1 live2 serverless1 down2"}
	probe := func(host string) (remoteProbeResult, error) {
		switch host {
		case "live1", "live2":
			return probeWithSessions("x"), nil
		case "serverless1":
			return remoteProbeResult{}, probekit.ErrRemoteNoServer
		case "auth1":
			return remoteProbeResult{}, probekit.ErrRemoteNeedsAuth
		case "hostkey1":
			return remoteProbeResult{}, probekit.ErrRemoteHostKeyChanged
		case "ts1":
			return remoteProbeResult{}, &probekit.TailscaleCheckErr{}
		default:
			return remoteProbeResult{}, errors.New("down")
		}
	}

	items := collectRemoteItems(opts, nil, probe, noRestore)
	var hosts []string
	cached := map[string]int{}
	for _, it := range items {
		if it.remoteHost != "" && it.remoteSess == "" {
			hosts = append(hosts, it.remoteHost)
			cached[it.remoteHost] = it.remoteCachedCount
		}
	}
	want := []string{"live1", "live2", "serverless1", "auth1", "hostkey1", "ts1", "down1", "down2"}
	if strings.Join(hosts, ",") != strings.Join(want, ",") {
		t.Fatalf("host order = %v, want %v", hosts, want)
	}
	if cached["down1"] != 1 || cached["down2"] != 1 {
		t.Errorf("unreachable hosts must carry their cached child count: down1=%d down2=%d, want 1", cached["down1"], cached["down2"])
	}
	if cached["live1"] != 0 {
		t.Errorf("a live host row must not carry a cached count, got %d", cached["live1"])
	}
}

// A reachable host with no tmux server gets its own row: honest label, and
// selectable, because the launcher cold-starts the host's startup session (#287).
func TestCollectRemoteItemsNoServerRow(t *testing.T) {
	opts := map[string]string{"@remote_bridge_hosts": "tp-g6"}
	probe := func(string) (remoteProbeResult, error) { return remoteProbeResult{}, probekit.ErrRemoteNoServer }

	items := collectRemoteItems(opts, nil, probe, noRestore)
	if len(items) != 2 {
		t.Fatalf("expected header + one row, got %d: %+v", len(items), items)
	}
	row := items[1]
	if !strings.Contains(row.plain, "no server") {
		t.Errorf("row should say the host has no server; got %q", row.plain)
	}
	if strings.Contains(row.plain, "unreachable") {
		t.Errorf("reachable host must not be labelled unreachable; got %q", row.plain)
	}
	if row.remoteHost != "tp-g6" || row.remoteSess != "" {
		t.Errorf("row must open the host with no session (cold start); got remoteHost=%q remoteSess=%q", row.remoteHost, row.remoteSess)
	}
	if row.target == "" {
		t.Error("row must be selectable so Enter can start the remote's server")
	}
	if row.searchText != "tp-g6" {
		t.Errorf("row should still be searchable by host; got %q", row.searchText)
	}
}

func TestCollectRemoteItemsRestorableSessions(t *testing.T) {
	opts := map[string]string{"@remote_bridge_hosts": "tp-g6"}
	probe := func(string) (remoteProbeResult, error) { return remoteProbeResult{}, probekit.ErrRemoteNoServer }
	savedAt := time.Now().Add(-2 * time.Hour).UnixMilli()
	restoreProbe := func(host string) (manifest.Manifest, error) {
		if host != "tp-g6" {
			return manifest.Manifest{}, errors.New("wrong host")
		}
		return manifest.Manifest{
			Host:    "tp-g6",
			SavedAt: savedAt,
			Sessions: []manifest.Session{
				{Name: "work", LastAttached: 123},
			},
		}, nil
	}

	items := collectRemoteItems(opts, nil, probe, restoreProbe)
	if len(items) != 3 {
		t.Fatalf("expected header + host row + one restorable row, got %d: %+v", len(items), items)
	}
	row := items[2]
	if row.remoteHost != "tp-g6" || row.remoteSess != "work" {
		t.Fatalf("got %+v", row)
	}
	if !row.remoteRestore {
		t.Errorf("row must be flagged remoteRestore so activation knows to restore first")
	}
	if !strings.Contains(row.plain, "ago") {
		t.Errorf("row should surface snapshot age; got %q", row.plain)
	}
	// The host row itself stays a plain cold-start row — it carries no
	// remoteSess/remoteRestore, so activating it takes #287's cold-start path,
	// not a restore. Only the child row(s) built from restorable sessions
	// restore.
	if !strings.Contains(items[1].plain, "no server") || strings.Contains(items[1].plain, "restores") {
		t.Errorf("host row must keep the plain no-server note even when restorable rows exist; got %q", items[1].plain)
	}
}

func TestCollectRemoteItemsNoServerRowUnchangedWhenNoManifest(t *testing.T) {
	opts := map[string]string{"@remote_bridge_hosts": "tp-g6"}
	probe := func(string) (remoteProbeResult, error) { return remoteProbeResult{}, probekit.ErrRemoteNoServer }

	items := collectRemoteItems(opts, nil, probe, noRestore)
	if len(items) != 2 {
		t.Fatalf("expected header + bare host row, got %d: %+v", len(items), items)
	}
	if !strings.Contains(items[1].plain, "no server") || strings.Contains(items[1].plain, "restores") {
		t.Errorf("host row should keep the plain no-server note; got %q", items[1].plain)
	}
}

func TestLastNonEmptyLine(t *testing.T) {
	cases := map[string]string{
		"":                             "",
		"\n  \n":                       "",
		"only":                         "only",
		"ssh noise\nthe real reason\n": "the real reason",
		"trailing blanks\n\n   \n":     "trailing blanks",
	}
	for in, want := range cases {
		if got := lastNonEmptyLine(in); got != want {
			t.Errorf("lastNonEmptyLine(%q) = %q, want %q", in, got, want)
		}
	}
}

// The auth popup's script explains and pauses on any failure it causes, so
// only a start failure (the exec.Command never ran) has nothing on screen to
// explain and needs surfacing into the status line.
func TestRemoteAuthStartFailure(t *testing.T) {
	cases := []struct {
		name   string
		err    error
		wantOK bool
	}{
		{"nil: normal exit, nothing to surface", nil, false},
		{"ExitError: the script already explained and paused", exec.Command("sh", "-c", "exit 1").Run(), false},
		{"exec.Error: PATH stale, the process never started", exec.Command("og-remote-auth-does-not-exist").Run(), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msg, ok := remoteAuthStartFailure(tc.err)
			if ok != tc.wantOK {
				t.Fatalf("remoteAuthStartFailure(%v) ok = %v, want %v", tc.err, ok, tc.wantOK)
			}
			if ok && msg == "" {
				t.Errorf("remoteAuthStartFailure(%v) returned ok with an empty message", tc.err)
			}
		})
	}
}

// A host whose sessions are all bridged keeps its row, so attaching the last
// one can't make the section disappear.
func TestCollectRemoteItemsAllBridged(t *testing.T) {
	opts := map[string]string{"@remote_bridge_hosts": "lab"}
	probe := func(string) (remoteProbeResult, error) { return probeWithSessions("mono"), nil }

	items := collectRemoteItems(opts, parseBridgeSessions("lab-mono|lab|mono\n"), probe, noRestore)
	if len(items) != 2 {
		t.Fatalf("expected header + lab host row, got %d: %+v", len(items), items)
	}
	if items[1].remoteHost != "lab" || items[1].remoteSess != "" {
		t.Fatalf("row 1 should be the bare lab host row: %+v", items[1])
	}
	if !strings.Contains(items[1].plain, "(all open)") {
		t.Errorf("host row should note everything is open; got %q", items[1].plain)
	}
}

// A live probe's ids reach the session rows (and the host row's map, which
// mirror rows read) but never the cache.
func TestCollectRemoteItemsLiveRowsCarrySessionIDs(t *testing.T) {
	opts := map[string]string{"@remote_bridge_hosts": "lab"}
	probe := func(string) (remoteProbeResult, error) {
		res := probeWithSessions("mono")
		res.SessionIDs = map[string]string{"mono": "$2"}
		return res, nil
	}

	items := collectRemoteItems(opts, nil, probe, noRestore)
	if len(items) != 3 {
		t.Fatalf("expected header + host + mono, got %d: %+v", len(items), items)
	}
	if got := items[2].remoteSessionID; got != "$2" {
		t.Errorf("mono remoteSessionID = %q, want $2", got)
	}
	if got := items[1].remoteHostSessionIDs["mono"]; got != "$2" {
		t.Errorf("host row remoteHostSessionIDs[mono] = %q, want $2", got)
	}
}

func TestCollectRemoteItemsEmptyHosts(t *testing.T) {
	if items := collectRemoteItems(nil, nil, nil, nil); items != nil {
		t.Fatalf("no hosts => nil, got %v", items)
	}
}

func TestLocalBridgeSession(t *testing.T) {
	if got := localBridgeSession("tp-g6", "mono"); got != "tp-g6-mono" {
		t.Fatalf("got %q", got)
	}
	if got := localBridgeSession("user@h.lan", "x##(y)"); got != "user_h_lan-x___y_" {
		t.Fatalf("got %q", got)
	}
}

func TestBridgeSessionPresentSanitizedHost(t *testing.T) {
	bridges := firstPaintBridges([]listItem{{target: "h-a_b", session: "h-a_b", bridgeHost: "h"}})
	if !bridgeSessionPresent(bridges, "h", "a.b") {
		t.Fatal("expected sanitized legacy key to match")
	}
}

// Fish login shells reject `td=...; t=...` assignments (exit 127), which made
// reachable remotes show as "(unreachable — open default)". Guard the probe
// command against regressing to bash-only assignment syntax.
func TestRemoteListSessionsCmdFishSafe(t *testing.T) {
	for _, cmd := range []string{remoteIdentityPreamble, remoteListSessionsCmd} {
		if strings.Contains(cmd, "td=") || strings.Contains(cmd, "; t=") {
			t.Fatalf("probe must not use shell assignments (fish-incompatible): %q", cmd)
		}
	}
	if !strings.Contains(remoteListSessionsCmd, "cat /etc/machine-id") {
		t.Fatalf("probe should print machine-id first: %q", remoteListSessionsCmd)
	}
	if !strings.Contains(remoteListSessionsCmd, "id -un") {
		t.Fatalf("probe should print username: %q", remoteListSessionsCmd)
	}
	if !strings.Contains(remoteListSessionsCmd, "env TMUX_TMPDIR=") {
		t.Fatalf("probe should set TMUX_TMPDIR via env(1): %q", remoteListSessionsCmd)
	}
	if !strings.Contains(remoteListSessionsCmd, "list-sessions -F '"+remoteSessionRowsFormat+"'") {
		t.Fatalf("probe should list sessions with their ids and created: %q", remoteListSessionsCmd)
	}
	// macOS remotes keep their server at tmux's default /tmp/tmux-<uid>, which
	// tmux derives by appending tmux-<uid> to $TMUX_TMPDIR — so the fallback
	// leg passes /tmp, the parent (#531).
	if !strings.Contains(remoteListSessionsCmd, "TMUX_TMPDIR=/tmp ") {
		t.Fatalf("probe should fall back to the macOS socket dir's parent: %q", remoteListSessionsCmd)
	}
	if strings.Contains(remoteListSessionsCmd, "TMUX_TMPDIR=/tmp/tmux-") {
		t.Fatalf("fallback must not double the tmux-<uid> segment: %q", remoteListSessionsCmd)
	}
	if !strings.Contains(remoteSessionRowsFormat, "S|#{session_id}|#{session_created}|#{session_name}") || !strings.Contains(remoteSessionRowsFormat, "M|") {
		t.Fatalf("remoteSessionRowsFormat must keep the S row contract and the M marker: %q", remoteSessionRowsFormat)
	}
}

func TestPendingRemoteItems(t *testing.T) {
	opts := map[string]string{"@remote_bridge_hosts": "lab dead"}
	items := pendingRemoteItems(opts, nil)
	if len(items) != 3 {
		t.Fatalf("expected header + 2 host rows, got %d: %+v", len(items), items)
	}
	if !items[0].isRemoteHeader {
		t.Fatalf("first row should be remote header")
	}
	for i, host := range []string{"lab", "dead"} {
		row := items[i+1]
		if row.remoteHost != host || row.remoteSess != "" {
			t.Errorf("row %d: got remoteHost=%q remoteSess=%q, want host=%q", i, row.remoteHost, row.remoteSess, host)
		}
		if row.target == "" {
			t.Errorf("row %d: must be selectable before the probe returns", i)
		}
		if !row.isRemoteRow {
			t.Errorf("row %d: must be flagged isRemoteRow so agent/scratch toggles can't hide it", i)
		}
		if row.searchText != host {
			t.Errorf("row %d: searchText=%q, want %q", i, row.searchText, host)
		}
		if !strings.Contains(row.plain, remotePendingNote) {
			t.Errorf("row %d: plain=%q missing pending note %q", i, row.plain, remotePendingNote)
		}
	}
}

// Reachability is unknown before a probe, so the first paint keeps config order.
func TestPendingRemoteItemsKeepsConfigOrder(t *testing.T) {
	opts := map[string]string{"@remote_bridge_hosts": "zebra alpha mid"}
	items := pendingRemoteItems(opts, nil)
	var hosts []string
	for _, it := range items {
		if it.remoteHost != "" && it.remoteSess == "" {
			hosts = append(hosts, it.remoteHost)
		}
	}
	if strings.Join(hosts, ",") != "zebra,alpha,mid" {
		t.Fatalf("host order = %v, want config order zebra,alpha,mid", hosts)
	}
}

func TestPendingRemoteItemsNoHosts(t *testing.T) {
	if items := pendingRemoteItems(nil, nil); items != nil {
		t.Fatalf("no hosts => nil, got %v", items)
	}
}

func TestBridgePIDFromFile(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		wantPID int
		wantOK  bool
	}{
		{"valid", "12345\n", 12345, true},
		{"empty", "", 0, false},
		{"whitespace only", "   \n", 0, false},
		{"non-numeric", "abc", 0, false},
		{"zero", "0", 0, false},
		{"negative", "-5", 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			pid, ok := bridgePIDFromFile(c.raw)
			if ok != c.wantOK {
				t.Fatalf("ok = %v, want %v", ok, c.wantOK)
			}
			if ok && pid != c.wantPID {
				t.Errorf("pid = %d, want %d", pid, c.wantPID)
			}
		})
	}
}

// The row COUNT must stay stable across the probe — that is what stops the
// whole section from reflowing under the user (#312). Host ORDER follows
// remoteProbeGroup (usable hosts first, unreachable last) while first paint
// stays config order, and a host's own child rows stay contiguous under it.
// restoreCursor (tui.go) keeps the selection on its target, or — for a cached
// child collapsed behind its now-unreachable host — on that host's row.
func TestRemoteItemsRowCountStableAcrossProbe(t *testing.T) {
	opts := map[string]string{"@remote_bridge_hosts": "lab dead"}
	pending := pendingRemoteItems(opts, nil)

	probe := func(host string) (remoteProbeResult, error) {
		if host == "dead" {
			return remoteProbeResult{}, errors.New("unreachable")
		}
		return remoteProbeResult{}, nil // lab: reachable, nothing new to show
	}
	resolved := collectRemoteItems(opts, nil, probe, noRestore)

	if len(pending) != len(resolved) {
		t.Fatalf("row count changed: pending=%d resolved=%d", len(pending), len(resolved))
	}
	// Compare identities as a multiset: order legitimately differs (the
	// resolved list sorts by probe group), but the same rows must be present.
	key := func(it listItem) string { return it.remoteHost + "\x00" + it.remoteSess }
	counts := make(map[string]int, len(pending))
	for _, it := range pending {
		counts[key(it)]++
	}
	for _, it := range resolved {
		counts[key(it)]--
	}
	for k, n := range counts {
		if n != 0 {
			t.Errorf("row identity %q count changed: pending-resolved=%d", k, n)
		}
	}
}

func TestNewestSnapshotManifest(t *testing.T) {
	ndjson := strings.Join([]string{
		`{"Ts":100,"Kind":"snapshot","ManifestJSON":"{\"host\":\"tp-g6\",\"saved_at\":100,\"sessions\":[{\"name\":\"old\",\"last_attached\":5}]}"}`,
		`{"Ts":200,"Kind":"close","ManifestJSON":"{}"}`,
		`{"Ts":300,"Kind":"snapshot","ManifestJSON":"{\"host\":\"tp-g6\",\"saved_at\":300,\"sessions\":[{\"name\":\"work\",\"last_attached\":10}]}"}`,
	}, "\n")

	m, ok := newestSnapshotManifest(ndjson)
	if !ok {
		t.Fatal("expected a snapshot")
	}
	if m.SavedAt != 300 || len(m.Sessions) != 1 || m.Sessions[0].Name != "work" {
		t.Fatalf("got %+v, want the newer (Ts=300) snapshot's manifest", m)
	}
}

func TestNewestSnapshotManifestNoneFound(t *testing.T) {
	if _, ok := newestSnapshotManifest(`{"Ts":1,"Kind":"close","ManifestJSON":"{}"}`); ok {
		t.Fatal("a log with no snapshot event should yield ok=false")
	}
	if _, ok := newestSnapshotManifest(""); ok {
		t.Fatal("empty input => ok=false")
	}
	if _, ok := newestSnapshotManifest("not json at all"); ok {
		t.Fatal("garbage line => ok=false, not a panic")
	}
}

func TestFilterThrowawaySessions(t *testing.T) {
	in := []manifest.Session{
		{Name: "probe-verify", LastAttached: 0},
		{Name: "work", LastAttached: 1745700000},
	}
	got := filterThrowawaySessions(in)
	if len(got) != 1 || got[0].Name != "work" {
		t.Fatalf("got %+v, want only the attached session", got)
	}
}

func TestFilterThrowawaySessionsAllThrowaway(t *testing.T) {
	in := []manifest.Session{{Name: "probe-verify", LastAttached: 0}}
	if got := filterThrowawaySessions(in); len(got) != 0 {
		t.Fatalf("got %+v, want empty", got)
	}
}

func TestFormatSnapshotAge(t *testing.T) {
	now := time.Date(2026, 8, 8, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		savedAt int64
		want    string
	}{
		{now.Add(-30 * time.Second).UnixMilli(), "just now"},
		{now.Add(-5 * time.Minute).UnixMilli(), "5m ago"},
		{now.Add(-3 * time.Hour).UnixMilli(), "3h ago"},
		{now.Add(-72 * time.Hour).UnixMilli(), "3d ago"},
	}
	for _, c := range cases {
		if got := formatSnapshotAge(c.savedAt, now); got != c.want {
			t.Errorf("formatSnapshotAge(%d) = %q, want %q", c.savedAt, got, c.want)
		}
	}
}

func TestRemoteRestorableCmdFishSafe(t *testing.T) {
	if strings.Contains(remoteRestorableCmd, "td=") {
		t.Fatalf("probe must not use shell assignments (fish-incompatible): %q", remoteRestorableCmd)
	}
	if !strings.Contains(remoteRestorableCmd, "hostname") {
		t.Fatalf("probe should print the remote hostname first: %q", remoteRestorableCmd)
	}
	if !strings.Contains(remoteRestorableCmd, "tmux-remux") {
		t.Fatalf("probe should call tmux-remux: %q", remoteRestorableCmd)
	}
}

func TestRestorableFromProbeOutput(t *testing.T) {
	snapshotLine := `{"Ts":100,"Kind":"snapshot","ManifestJSON":"{\"host\":\"tp-g6\",\"saved_at\":100,\"sessions\":[{\"name\":\"work\",\"last_attached\":10}]}"}`
	closeOnlyLine := `{"Ts":1,"Kind":"close","ManifestJSON":"{}"}`

	cases := []struct {
		name    string
		stdout  string
		wantErr bool
	}{
		{"matching host", "tp-g6\n" + snapshotLine, false},
		{"mismatched host", "wrong-host\n" + snapshotLine, true},
		{"no newline in output", "tp-g6", true},
		{"snapshot-free log", "tp-g6\n" + closeOnlyLine, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m, err := restorableFromProbeOutput(c.stdout)
			if c.wantErr {
				if err == nil {
					t.Fatalf("expected an error, got manifest %+v", m)
				}
				if len(m.Sessions) != 0 {
					t.Fatalf("error path must not return sessions, got %+v", m.Sessions)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if len(m.Sessions) != 1 || m.Sessions[0].Name != "work" {
				t.Fatalf("got %+v, want the one attached session", m.Sessions)
			}
		})
	}
}

func TestRemuxListJSONContract(t *testing.T) {
	olderManifest := `{"v":1,"host":"tp-g6","tmux_pid":1111,"saved_at":1745700000000,"sessions":[{"name":"stale","last_attached":1745699000,"windows":[]}]}`
	newestManifest := `{
		"v": 1,
		"host": "tp-g6",
		"tmux_pid": 4242,
		"saved_at": 1745700500000,
		"scrollback_skipped": true,
		"bridged": ["lab-mono"],
		"sessions": [
			{
				"name": "work",
				"last_attached": 1745700400,
				"placed_bridges": [
					{"host": "lab", "remote_session": "mono"}
				],
				"windows": [
					{
						"index": 1,
						"name": "code",
						"layout": "bb62,159x48,0,0,1",
						"id": "@4",
						"automatic_rename": true,
						"decoration": {"@window_has_agent": "1"},
						"panes": [
							{
								"index": 0,
								"cwd": "/home/user/repo",
								"command": "nvim",
								"command_args": ["nvim", "."],
								"last_used": 1745700450,
								"child_count": 2,
								"scrollback_sha": "deadbeef",
								"id": "%7",
								"relaunch": "claude --resume abc",
								"decoration": {"@agent_state": "idle"}
							}
						]
					}
				]
			},
			{
				"name": "probe-verify",
				"last_attached": 0,
				"windows": [
					{
						"index": 0,
						"name": "bash",
						"layout": "b25d,80x24,0,0,0",
						"panes": [
							{
								"index": 0,
								"cwd": "/tmp",
								"command": "bash",
								"last_used": 0,
								"child_count": 0
							}
						]
					}
				]
			}
		]
	}`

	mustEvent := func(ts int64, kind, manifestJSON string) string {
		b, err := json.Marshal(remuxEvent{Ts: ts, Kind: kind, ManifestJSON: manifestJSON})
		if err != nil {
			t.Fatalf("marshal event: %v", err)
		}
		return string(b)
	}

	ndjson := strings.Join([]string{
		mustEvent(100, "snapshot", olderManifest),
		mustEvent(200, "close", "{}"),
		`{"Ts":250,"Kind":"snapshot","ManifestJSON":"{\"host\":\"tp-g6`, // malformed/truncated line
		mustEvent(300, "snapshot", newestManifest),
	}, "\n")

	m, ok := newestSnapshotManifest(ndjson)
	if !ok {
		t.Fatal("newestSnapshotManifest returned ok=false")
	}
	if m.V != manifest.CurrentVersion {
		t.Errorf("V = %d, want %d", m.V, manifest.CurrentVersion)
	}
	if m.Host != "tp-g6" || m.TmuxPID != 4242 || m.SavedAt != 1745700500000 || !m.ScrollbackSkipped {
		t.Errorf("unexpected top-level manifest fields: %+v", m)
	}
	if len(m.Bridged) != 1 || m.Bridged[0] != "lab-mono" {
		t.Errorf("Bridged = %v, want [lab-mono]", m.Bridged)
	}
	if len(m.Sessions) != 2 {
		t.Fatalf("len(Sessions) = %d, want 2", len(m.Sessions))
	}

	work := m.Sessions[0]
	if work.Name != "work" || work.LastAttached != 1745700400 {
		t.Errorf("work session = %+v", work)
	}
	if len(work.PlacedBridges) != 1 || work.PlacedBridges[0] != (manifest.PlacedBridge{Host: "lab", RemoteSession: "mono"}) {
		t.Errorf("PlacedBridges = %+v", work.PlacedBridges)
	}
	if len(work.Windows) != 1 {
		t.Fatalf("len(work.Windows) = %d, want 1", len(work.Windows))
	}
	w := work.Windows[0]
	if w.Index != 1 || w.Name != "code" || w.ID != "@4" || !w.AutomaticRename || w.Decoration["@window_has_agent"] != "1" {
		t.Errorf("window = %+v", w)
	}
	if len(w.Panes) != 1 {
		t.Fatalf("len(w.Panes) = %d, want 1", len(w.Panes))
	}
	p := w.Panes[0]
	if p.Index != 0 || p.Cwd != "/home/user/repo" || p.Command != "nvim" || p.ID != "%7" ||
		p.Relaunch != "claude --resume abc" || p.Decoration["@agent_state"] != "idle" ||
		p.ScrollbackSHA != "deadbeef" || p.ChildCount != 2 || len(p.CommandArgs) != 2 {
		t.Errorf("pane = %+v", p)
	}
	if m.Sessions[1].Name != "probe-verify" || m.Sessions[1].LastAttached != 0 {
		t.Errorf("throwaway session = %+v", m.Sessions[1])
	}

	got, err := restorableFromProbeOutput("tp-g6\n" + ndjson)
	if err != nil {
		t.Fatalf("restorableFromProbeOutput error: %v", err)
	}
	if got.V != manifest.CurrentVersion {
		t.Errorf("restorable V = %d, want %d", got.V, manifest.CurrentVersion)
	}
	if len(got.Sessions) != 1 || got.Sessions[0].Name != "work" {
		t.Fatalf("restorableFromProbeOutput sessions = %+v, want only [work]", got.Sessions)
	}
}

// A host that only wants an interactive answer is not "unreachable": it gets
// its own note and an actionable row (#357).
func TestCollectRemoteItemsNeedsAuth(t *testing.T) {
	opts := map[string]string{"@remote_bridge_hosts": "mbp"}
	probe := func(string) (remoteProbeResult, error) {
		return remoteProbeResult{}, fmt.Errorf("%w: exit status 255", probekit.ErrRemoteNeedsAuth)
	}
	items := collectRemoteItems(opts, nil, probe, nil)

	if len(items) != 2 {
		t.Fatalf("got %d items, want header + one host row", len(items))
	}
	row := items[1]
	if !strings.Contains(row.plain, "(auth needed — Enter to connect)") {
		t.Errorf("row = %q, want the auth-needed note", row.plain)
	}
	if !row.remoteNeedsAuth {
		t.Error("remoteNeedsAuth = false, want true so Enter runs the handshake")
	}
	if row.remoteInert {
		t.Error("remoteInert = true, want false — this row must be actionable")
	}
}

// A changed host key is a MITM signature. The row must say so and Enter must
// have nothing to act on: offering "Enter to connect" here would train the user
// to accept key changes without checking a fingerprint.
func TestCollectRemoteItemsHostKeyChanged(t *testing.T) {
	opts := map[string]string{"@remote_bridge_hosts": "mbp"}
	probe := func(string) (remoteProbeResult, error) {
		return remoteProbeResult{}, fmt.Errorf("%w: exit status 255", probekit.ErrRemoteHostKeyChanged)
	}
	items := collectRemoteItems(opts, nil, probe, nil)
	if len(items) < 2 {
		t.Fatalf("got %d items, want at least 2", len(items))
	}

	row := items[1]
	if !strings.Contains(row.plain, "(host key changed — verify manually)") {
		t.Errorf("row = %q, want the host-key-changed note", row.plain)
	}
	if !row.remoteInert {
		t.Error("remoteInert = false, want true so Enter refuses to act")
	}
	if row.remoteNeedsAuth {
		t.Error("remoteNeedsAuth = true, want false — a key change is not an auth prompt")
	}
}

// A Tailscale ACL "check" is not ssh auth and not a MITM signature — it's a
// third row shape. The row must carry the captured URL and refuse Enter, but
// unlike a host-key change it's not the same failure family, so it gets its
// own flag rather than reusing remoteInert (#486).
func TestCollectRemoteItemsTailscaleCheck(t *testing.T) {
	opts := map[string]string{"@remote_bridge_hosts": "mbp"}
	probe := func(string) (remoteProbeResult, error) {
		return remoteProbeResult{}, &probekit.TailscaleCheckErr{URL: "https://login.tailscale.com/a/xyz"}
	}
	items := collectRemoteItems(opts, nil, probe, nil)

	if len(items) != 2 {
		t.Fatalf("got %d items, want header + one host row", len(items))
	}
	row := items[1]
	if !strings.Contains(row.plain, "run: ssh") || !strings.Contains(row.plain, "mbp") {
		t.Errorf("row = %q, want the tailscale-check note naming the host", row.plain)
	}
	if !row.remoteTailscaleCheck {
		t.Error("remoteTailscaleCheck = false, want true so Enter refuses to act")
	}
	if row.remoteTailscaleURL != "https://login.tailscale.com/a/xyz" {
		t.Errorf("remoteTailscaleURL = %q, want the captured login URL", row.remoteTailscaleURL)
	}
	if row.remoteNeedsAuth {
		t.Error("remoteNeedsAuth = true, want false — this is not an ssh auth prompt")
	}
	if row.remoteInert {
		t.Error("remoteInert = true, want false — this is a distinct row shape from a host-key change")
	}
}

// The two new states map through remoteSessionsForHost, not just through
// probekit.ClassifyProbeErr.
func TestRemoteSessionsForHostNewStates(t *testing.T) {
	cases := map[string]struct {
		err  error
		want remoteProbeState
	}{
		"needs auth":       {fmt.Errorf("%w: x", probekit.ErrRemoteNeedsAuth), remoteProbeNeedsAuth},
		"host key changed": {fmt.Errorf("%w: x", probekit.ErrRemoteHostKeyChanged), remoteProbeHostKeyChanged},
		"unreachable":      {fmt.Errorf("%w: x", probekit.ErrRemoteUnreachable), remoteProbeUnreachable},
		"no server":        {fmt.Errorf("%w: x", probekit.ErrRemoteNoServer), remoteProbeNoServer},
		"tailscale check":  {fmt.Errorf("%w: x", probekit.ErrRemoteTailscaleCheck), remoteProbeTailscaleCheck},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			probe := func(string) (remoteProbeResult, error) { return remoteProbeResult{}, tc.err }
			if _, got := remoteSessionsForHost("h", nil, probe); got != tc.want {
				t.Errorf("state = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestParseRemoteProbeOutput(t *testing.T) {
	stdout := "abc123\nnoams\nS|$0|1700000000|mono\nS|$4|1700000001|x\\';id;#\n"
	got := parseRemoteProbeOutput(stdout)
	if got.Identity.MachineID != "abc123" || got.Identity.User != "noams" {
		t.Fatalf("identity = %+v", got.Identity)
	}
	hostile := `x\';id;#`
	if len(got.Sessions) != 2 || got.Sessions[0] != "mono" || got.Sessions[1] != hostile {
		t.Fatalf("sessions = %v", got.Sessions)
	}
	if got.SessionIDs["mono"] != "$0" || got.SessionIDs[hostile] != "$4" || len(got.SessionIDs) != 2 {
		t.Fatalf("SessionIDs = %v", got.SessionIDs)
	}
	if got.SessionCreated["mono"] != "1700000000" || got.SessionCreated[hostile] != "1700000001" || len(got.SessionCreated) != 2 {
		t.Fatalf("SessionCreated = %v", got.SessionCreated)
	}
}

// A names-only line, a login greeting and a malformed S line are not sessions.
func TestParseRemoteProbeOutputRejectsUnidentified(t *testing.T) {
	got := parseRemoteProbeOutput("abc123\nnoams\nmono\nWelcome to lab\nS|bad|n\n")
	if len(got.Sessions) != 0 || len(got.SessionIDs) != 0 {
		t.Fatalf("sessions = %v ids = %v, want none", got.Sessions, got.SessionIDs)
	}
}

// An S line whose created field is not digits (an old remote tmux) still lists
// the session: losing the row would be worse than refusing its kill. The kill
// validation refuses it with errRemoteKillNoID.
func TestParseRemoteProbeOutputKeepsNonDigitCreated(t *testing.T) {
	got := parseRemoteProbeOutput("abc123\nnoams\nS|$0||mono\nS|$1|abc|web\n")
	if len(got.Sessions) != 2 || got.SessionCreated["mono"] != "" || got.SessionCreated["web"] != "abc" {
		t.Fatalf("sessions = %v created = %v", got.Sessions, got.SessionCreated)
	}
}

// An unreachable host's probe is parsed too, with nothing on stdout.
func TestParseRemoteProbeOutputShort(t *testing.T) {
	for _, stdout := range []string{"", "\n", "abc123\n", "abc123\nnoams\n"} {
		got := parseRemoteProbeOutput(stdout)
		if len(got.Sessions) != 0 {
			t.Errorf("stdout %q: sessions = %v, want none", stdout, got.Sessions)
		}
	}
}

func TestCollectRemoteItemsDropsSelfHost(t *testing.T) {
	const selfID = "test-machine-id-self"
	local := remoteIdentity{MachineID: selfID, User: "noams"}
	readLocalRemoteIdentity = func() remoteIdentity { return local }
	t.Cleanup(func() {
		readLocalRemoteIdentity = func() remoteIdentity {
			return remoteIdentity{MachineID: readLocalMachineID(), User: localUsername()}
		}
	})

	useRemoteCache(t)

	opts := map[string]string{"@remote_bridge_hosts": "localhost lab"}
	probe := func(host string) (remoteProbeResult, error) {
		switch host {
		case "localhost":
			return probeWithIdentity(local), nil
		case "lab":
			return probeWithIdentity(remoteIdentity{MachineID: "other-id", User: "noams"}, "work"), nil
		}
		return remoteProbeResult{}, errors.New("unexpected host")
	}

	items := collectRemoteItems(opts, nil, probe, noRestore)
	if len(items) != 3 {
		t.Fatalf("expected header + lab + work, got %d: %+v", len(items), items)
	}
	for _, it := range items {
		if it.remoteHost == "localhost" {
			t.Fatalf("self alias should be dropped; got %+v", it)
		}
	}
	if !isCachedRemoteSelfAlias("localhost") {
		t.Fatal("self alias should be cached after probe")
	}
}

func TestCollectRemoteItemsKeepsSameMachineDifferentUser(t *testing.T) {
	const sharedID = "shared-machine-id"
	readLocalRemoteIdentity = func() remoteIdentity {
		return remoteIdentity{MachineID: sharedID, User: "noams"}
	}
	t.Cleanup(func() {
		readLocalRemoteIdentity = func() remoteIdentity {
			return remoteIdentity{MachineID: readLocalMachineID(), User: localUsername()}
		}
	})

	useRemoteCache(t)

	opts := map[string]string{"@remote_bridge_hosts": "root-local"}
	probe := func(string) (remoteProbeResult, error) {
		return probeWithIdentity(remoteIdentity{MachineID: sharedID, User: "root"}, "admin"), nil
	}

	items := collectRemoteItems(opts, nil, probe, noRestore)
	if len(items) != 3 {
		t.Fatalf("expected header + host + session, got %d: %+v", len(items), items)
	}
	if items[1].remoteHost != "root-local" {
		t.Fatalf("same machine, different user must be kept: %+v", items[1])
	}
}

func TestCollectRemoteItemsDropsSelfOnNoServer(t *testing.T) {
	const selfID = "test-machine-id-noserver"
	local := remoteIdentity{MachineID: selfID, User: "noams"}
	readLocalRemoteIdentity = func() remoteIdentity { return local }
	t.Cleanup(func() {
		readLocalRemoteIdentity = func() remoteIdentity {
			return remoteIdentity{MachineID: readLocalMachineID(), User: localUsername()}
		}
	})

	useRemoteCache(t)

	opts := map[string]string{"@remote_bridge_hosts": "localhost"}
	probe := func(string) (remoteProbeResult, error) {
		return probeWithIdentity(local), fmt.Errorf("%w: no server", probekit.ErrRemoteNoServer)
	}

	items := collectRemoteItems(opts, nil, probe, noRestore)
	if items != nil {
		t.Fatalf("self host with no server should be dropped entirely, got %+v", items)
	}
}

func TestPendingRemoteItemsSkipsCachedSelfAlias(t *testing.T) {
	useRemoteCache(t)

	markCachedRemoteSelfAlias("localhost")
	opts := map[string]string{"@remote_bridge_hosts": "localhost lab"}

	items := pendingRemoteItems(opts, nil)
	if len(items) != 2 {
		t.Fatalf("expected header + lab only, got %d: %+v", len(items), items)
	}
	if items[1].remoteHost != "lab" {
		t.Fatalf("cached self alias should be omitted from first paint; got %+v", items[1])
	}
}

func TestCollectRemoteItemsRevalidatesCachedSelfAlias(t *testing.T) {
	useRemoteCache(t)

	markCachedRemoteSelfAlias("localhost")
	if !isCachedRemoteSelfAlias("localhost") {
		t.Fatal("setup: localhost should be cached")
	}

	readLocalRemoteIdentity = func() remoteIdentity {
		return remoteIdentity{MachineID: "local-id", User: "noams"}
	}
	t.Cleanup(func() {
		readLocalRemoteIdentity = func() remoteIdentity {
			return remoteIdentity{MachineID: readLocalMachineID(), User: localUsername()}
		}
	})

	// collectRemoteItems probes every host on its own goroutine, so the stub's
	// bookkeeping needs a lock — without one this test is a coin-flip
	// "concurrent map writes" crash that takes the whole run down.
	var probedMu sync.Mutex
	probed := make(map[string]bool)
	opts := map[string]string{"@remote_bridge_hosts": "localhost lab"}
	probe := func(host string) (remoteProbeResult, error) {
		probedMu.Lock()
		probed[host] = true
		probedMu.Unlock()
		switch host {
		case "localhost":
			return probeWithIdentity(remoteIdentity{MachineID: "repointed-id", User: "noams"}, "work"), nil
		case "lab":
			return probeWithSessions("mono"), nil
		}
		return remoteProbeResult{}, errors.New("unexpected host")
	}

	items := collectRemoteItems(opts, nil, probe, noRestore)
	probedMu.Lock()
	probedLocalhost := probed["localhost"]
	probedMu.Unlock()
	if !probedLocalhost {
		t.Fatal("collect must probe cached self aliases, not skip them")
	}
	if isCachedRemoteSelfAlias("localhost") {
		t.Fatal("stale self cache should be cleared when alias resolves elsewhere")
	}
	if len(items) != 5 {
		t.Fatalf("expected header + localhost + work + lab + mono, got %d: %+v", len(items), items)
	}
	if items[1].remoteHost != "localhost" {
		t.Fatalf("repointed alias should appear after revalidation; got %+v", items[1])
	}
}

func TestCollectRemoteItemsKeepsCachedSelfAliasWhenProbeFails(t *testing.T) {
	useRemoteCache(t)

	markCachedRemoteSelfAlias("localhost")

	opts := map[string]string{"@remote_bridge_hosts": "localhost"}
	probe := func(string) (remoteProbeResult, error) {
		return remoteProbeResult{}, errors.New("unreachable")
	}

	items := collectRemoteItems(opts, nil, probe, noRestore)
	if items == nil || len(items) != 2 {
		t.Fatalf("expected header + unreachable row, got %+v", items)
	}
	if !isCachedRemoteSelfAlias("localhost") {
		t.Fatal("cache must stay when probe yields no identity to revalidate against")
	}
}

func TestIsCachedRemoteSelfAliasRejectsGroupWritableDir(t *testing.T) {
	useRemoteCache(t)

	markCachedRemoteSelfAlias("localhost")
	if !isCachedRemoteSelfAlias("localhost") {
		t.Fatal("setup: localhost should be cached")
	}
	if err := os.Chmod(remoteSelfCacheDir(), 0o770); err != nil {
		t.Fatal(err)
	}
	if isCachedRemoteSelfAlias("localhost") {
		t.Fatal("group-writable cache dir must not count as cached")
	}
}

func TestIsCachedRemoteSelfAliasRejectsSymlinkedDir(t *testing.T) {
	useRemoteCache(t)

	target := filepath.Join(t.TempDir(), "target")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(target, "localhost"), []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(remoteSelfCacheDir()), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, remoteSelfCacheDir()); err != nil {
		t.Fatal(err)
	}
	if isCachedRemoteSelfAlias("localhost") {
		t.Fatal("symlinked cache dir must not count as cached")
	}
}

func TestIsCachedRemoteSelfAliasDoesNotFollowSymlinkedMarker(t *testing.T) {
	useRemoteCache(t)

	// Mark some other host so the cache dir exists, owned, 0700.
	markCachedRemoteSelfAlias("other")

	elsewhere := filepath.Join(t.TempDir(), "marker")
	if err := os.WriteFile(elsewhere, []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, remoteSelfCachePath("localhost")); err != nil {
		t.Fatal(err)
	}
	if isCachedRemoteSelfAlias("localhost") {
		t.Fatal("symlinked marker must not be followed")
	}
}

func TestMarkCachedRemoteSelfAliasCreatesPrivateDir(t *testing.T) {
	useRemoteCache(t)

	markCachedRemoteSelfAlias("localhost")

	info, err := os.Lstat(remoteSelfCacheDir())
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o700 {
		t.Fatalf("cache dir perm = %o, want 0700", perm)
	}
	if !isCachedRemoteSelfAlias("localhost") {
		t.Fatal("freshly marked host should be cached")
	}
}

func TestMarkCachedRemoteSelfAliasSkipsUntrustedDir(t *testing.T) {
	useRemoteCache(t)

	if err := os.MkdirAll(remoteSelfCacheDir(), 0o770); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(remoteSelfCacheDir(), 0o770); err != nil {
		t.Fatal(err)
	}

	markCachedRemoteSelfAlias("localhost")

	if _, err := os.Lstat(remoteSelfCachePath("localhost")); !os.IsNotExist(err) {
		t.Fatalf("marker should not be written into an untrusted dir, Lstat err = %v", err)
	}
}

func TestClearCachedRemoteSelfAliasSkipsUntrustedDir(t *testing.T) {
	useRemoteCache(t)

	dir := remoteSelfCacheDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(remoteSelfCachePath("localhost"), []byte("1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o770); err != nil {
		t.Fatal(err)
	}

	clearCachedRemoteSelfAlias("localhost")

	if _, err := os.Lstat(remoteSelfCachePath("localhost")); err != nil {
		t.Fatalf("marker should not be removed through an untrusted dir, Lstat err = %v", err)
	}
}

func TestSessionDisplayName(t *testing.T) {
	cases := []struct {
		name, host, want string
	}{
		{"work", "", "work"},
		{"tp-g6-work", "tp-g6", "work"},
		{"tp-g6-work-remote-2", "tp-g6", "work-remote-2"},
		// The prefix is the whole name: trimming would leave the row blank.
		{"tp-g6-", "tp-g6", "tp-g6-"},
		// A renamed mirror keeps whatever the user called it.
		{"tp-g6", "tp-g6", "tp-g6"},
		{"scratch-1", "tp-g6", "scratch-1"},
		{"user_h_lan-work", "user@h.lan", "work"},
		{"h_lan-a_b", "h.lan", "a_b"},
	}
	for _, c := range cases {
		if got := sessionDisplayName(c.name, c.host); got != c.want {
			t.Errorf("sessionDisplayName(%q, %q) = %q, want %q", c.name, c.host, got, c.want)
		}
	}
}

func TestHostColorFunc(t *testing.T) {
	hostColor := hostColorFunc(nil)
	if got := hostColor(""); got != "" {
		t.Errorf("empty host got %q, want no color", got)
	}
	palette := make(map[string]bool, len(hostPalette))
	for _, p := range hostPalette {
		palette[ansiFg(p[1])] = true
	}
	inPalette := func(t *testing.T, host, got string) {
		t.Helper()
		if !palette[got] {
			t.Errorf("%s got %q, which is not in the palette", host, got)
		}
	}
	distinctColors := func(t *testing.T, hosts []string, colorFn func(string) string) {
		t.Helper()
		seen := make(map[string]string)
		for _, h := range hosts {
			c := colorFn(h)
			inPalette(t, h, c)
			if other, ok := seen[c]; ok {
				t.Errorf("%s and %s both got color %q", h, other, c)
			}
			seen[c] = h
		}
	}
	for _, host := range []string{"tp-g6", "lab", "mbp", "g5"} {
		got := hostColor(host)
		inPalette(t, host, got)
		if again := hostColor(host); again != got {
			t.Errorf("%s got %q then %q", host, got, again)
		}
		if fresh := hostColorFunc(nil)(host); fresh != got {
			t.Errorf("%s got %q, a fresh func gave %q", host, got, fresh)
		}
	}

	opts3 := map[string]string{"@remote_bridge_hosts": "tp-g6 mbp halo"}
	distinctColors(t, []string{"tp-g6", "mbp", "halo"}, hostColorFunc(opts3))

	opts4 := map[string]string{"@remote_bridge_hosts": "tp-g6 mbp halo g5"}
	color4 := hostColorFunc(opts4)
	distinctColors(t, []string{"tp-g6", "mbp", "halo", "g5"}, color4)

	a := hostColorFunc(opts3)
	b := hostColorFunc(opts3)
	for _, h := range []string{"tp-g6", "mbp", "halo"} {
		if a(h) != b(h) {
			t.Errorf("%s: first call %q, second call %q", h, a(h), b(h))
		}
	}

	// tp-g6's preferred slot is unique; removing it must not recolour mbp/halo/g5.
	reduced := map[string]string{"@remote_bridge_hosts": "mbp halo g5"}
	afterRemove := hostColorFunc(reduced)
	for _, h := range []string{"mbp", "halo", "g5"} {
		if color4(h) != afterRemove(h) {
			t.Errorf("removing tp-g6 changed %s: was %q, now %q", h, color4(h), afterRemove(h))
		}
	}

	inPalette(t, "unknown-host", hostColorFunc(opts3)("unknown-host"))

	manyHosts := []string{"h1", "h2", "h3", "h4", "h5", "h6", "h7"}
	manyOpts := map[string]string{"@remote_bridge_hosts": strings.Join(manyHosts, " ")}
	manyFn := hostColorFunc(manyOpts)
	for _, h := range manyHosts {
		inPalette(t, h, manyFn(h))
	}
}

func TestRemoteHeaderCarriesTheRemoteGlyph(t *testing.T) {
	it := remoteHeaderItem(nil)
	if it.headerLabel != "Remote" {
		t.Errorf("headerLabel = %q, want Remote", it.headerLabel)
	}
	// renderHeaderItem composes the divider from these two, so an empty icon
	// silently drops the glyph from the section header and its pinned copy.
	if it.headerIcon != iconRemote {
		t.Errorf("headerIcon = %q, want the @icon_remote default %q", it.headerIcon, iconRemote)
	}
}

func TestBridgeSessionFormatGuardsSessionReaders(t *testing.T) {
	const want = "#{session_name}|#{?#{@bridge_placed},,#{@bridge_host}}|#{?#{@bridge_placed},,#{@bridge_session}}"
	if bridgeSessionFormat != want {
		t.Fatalf("bridgeSessionFormat = %q, want %q", bridgeSessionFormat, want)
	}
}

// A shared session whose current window is a placed mirror is never a mirror
// target, while a dedicated mirror beside it still is. Real tmux: the guard
// is a format conditional, so only the server can say what it yields.
func TestBridgeCollectorsSkipPlacedSession(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not available")
	}
	dir, err := os.MkdirTemp("/tmp", "og-placed-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("TMUX_TMPDIR", dir)
	t.Setenv("TMUX", "")
	tm := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("tmux", args...).CombinedOutput(); err != nil { //nolint:gosec // G204: fixed binary, test-controlled argv
			t.Fatalf("tmux %v: %v\n%s", args, err, out)
		}
	}
	tm("-f", "/dev/null", "new-session", "-d", "-s", "dedicated")
	t.Cleanup(func() { _ = exec.Command("tmux", "kill-server").Run() })
	tm("set-option", "-t", "dedicated", "@bridge_host", "lab")
	tm("set-option", "-t", "dedicated", "@bridge_session", "work")
	tm("new-session", "-d", "-s", "shared")
	tm("set-option", "-w", "-t", "shared:", "@bridge_placed", "1")
	tm("set-option", "-w", "-t", "shared:", "@bridge_host", "lab")
	tm("set-option", "-w", "-t", "shared:", "@bridge_session", "other")

	mirrors := collectBridgeMirrors()
	if len(mirrors) != 1 || mirrors[0] != (bridgeMirror{host: "lab", sess: "work", target: "dedicated"}) {
		t.Errorf("collectBridgeMirrors() = %+v, want only the dedicated mirror", mirrors)
	}
	bridges := collectBridgeSessions()
	if len(bridges) != 1 || !bridges[bridgeSessionKey("lab", "work")] {
		t.Errorf("collectBridgeSessions() = %+v, want only lab/work", bridges)
	}
	bridgeNameCache.Lock()
	bridgeNameCache.names = nil
	bridgeNameCache.Unlock()
	names := bridgeSessionNames()
	if len(names) != 1 || names["dedicated"] != "work" {
		t.Errorf("bridgeSessionNames() = %+v, want only dedicated -> work", names)
	}
}

// A remote host can itself mirror a third host through the bridge; those
// dedicated mirror sessions carry a session-scoped @bridge_host and must not
// surface in the picker as if they were real sessions (#1060). A native
// session holding placed mirror windows keeps @bridge_placed and still lists.
// Real tmux: the filter is a format conditional, so only the server can say
// what it yields.
func TestRemoteSessionRowsSkipDedicatedMirror(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not available")
	}
	// A short socket dir: macOS sun_path is 104 bytes and t.TempDir() embeds
	// the long test name (see picker/remotebridge/daemon/ctl_test.go).
	dir, err := os.MkdirTemp("/tmp", "og-1060-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("TMUX_TMPDIR", dir)
	t.Setenv("TMUX", "")
	tm := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("tmux", args...).CombinedOutput(); err != nil { //nolint:gosec // G204: fixed binary, test-controlled argv
			t.Fatalf("tmux %v: %v\n%s", args, err, out)
		}
	}
	tm("-f", "/dev/null", "new-session", "-d", "-s", "plain")
	t.Cleanup(func() { _ = exec.Command("tmux", "kill-server").Run() })
	tm("new-session", "-d", "-s", "dedicated")
	tm("set-option", "-t", "dedicated", "@bridge_host", "lab")
	tm("set-option", "-t", "dedicated", "@bridge_session", "work")
	tm("new-session", "-d", "-s", "placed")
	tm("set-option", "-w", "-t", "placed:", "@bridge_placed", "1")
	tm("set-option", "-w", "-t", "placed:", "@bridge_host", "lab")
	tm("set-option", "-w", "-t", "placed:", "@bridge_session", "other")

	out, err := exec.Command("tmux", "list-sessions", "-F", remoteSessionRowsFormat).CombinedOutput() //nolint:gosec // G204: fixed binary, test-controlled argv
	if err != nil {
		t.Fatalf("tmux list-sessions: %v\n%s", err, out)
	}
	res := parseRemoteProbeOutput("machine\nuser\n" + string(out))
	if len(res.Sessions) != 2 {
		t.Fatalf("Sessions = %q, want exactly [plain placed]", res.Sessions)
	}
	got := make(map[string]bool, len(res.Sessions))
	for _, s := range res.Sessions {
		got[s] = true
	}
	if !got["plain"] || !got["placed"] {
		t.Errorf("Sessions = %q, want plain and placed", res.Sessions)
	}
	if got["dedicated"] {
		t.Errorf("Sessions = %q, must not include the dedicated mirror", res.Sessions)
	}
	if !res.ServerAlive {
		t.Error("ServerAlive must be set: well-formed S and M rows parsed")
	}
	if !isDigits(res.SessionCreated["plain"]) {
		t.Errorf("SessionCreated[plain] = %q, want digits", res.SessionCreated["plain"])
	}
	if !isTmuxID(res.SessionIDs["plain"], '$') {
		t.Errorf("SessionIDs[plain] = %q, want a $N id", res.SessionIDs["plain"])
	}
}

// A host whose tmux server is UP but whose every session is a dedicated mirror
// must stay remoteProbeOK (an empty session list), not remoteProbeNoServer —
// the M| marker is the "the server answered" signal (#1060).
func TestRemoteAllMirrorSessionsStayServerAlive(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not available")
	}
	dir, err := os.MkdirTemp("/tmp", "og-1060-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("TMUX_TMPDIR", dir)
	t.Setenv("TMUX", "")
	tm := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("tmux", args...).CombinedOutput(); err != nil { //nolint:gosec // G204: fixed binary, test-controlled argv
			t.Fatalf("tmux %v: %v\n%s", args, err, out)
		}
	}
	tm("-f", "/dev/null", "new-session", "-d", "-s", "dedicated")
	t.Cleanup(func() { _ = exec.Command("tmux", "kill-server").Run() })
	tm("set-option", "-t", "dedicated", "@bridge_host", "lab")
	tm("set-option", "-t", "dedicated", "@bridge_session", "work")

	out, err := exec.Command("tmux", "list-sessions", "-F", remoteSessionRowsFormat).CombinedOutput() //nolint:gosec // G204: fixed binary, test-controlled argv
	if err != nil {
		t.Fatalf("tmux list-sessions: %v\n%s", err, out)
	}
	res := parseRemoteProbeOutput("machine\nuser\n" + string(out))
	if len(res.Sessions) != 0 || !res.ServerAlive {
		t.Fatalf("got Sessions=%v ServerAlive=%v, want an empty list and ServerAlive", res.Sessions, res.ServerAlive)
	}
	probe := func(string) (remoteProbeResult, error) { return res, nil }
	sess, state := remoteSessionsForHost("lab", nil, probe)
	if state != remoteProbeOK {
		t.Fatalf("state = %v, want remoteProbeOK (server answered, every row filtered)", state)
	}
	if len(sess) != 0 {
		t.Fatalf("sessions = %v, want none", sess)
	}
}

// A native session holding a placed mirror window is kept even when that
// window is not current: a list-sessions read then resolves neither
// @bridge_placed nor @bridge_host, so the session lists on the else
// branch (#1060).
func TestRemoteSessionRowsKeepPlacedWindowWhenNotCurrent(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not available")
	}
	dir, err := os.MkdirTemp("/tmp", "og-1060-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("TMUX_TMPDIR", dir)
	t.Setenv("TMUX", "")
	tm := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("tmux", args...).CombinedOutput(); err != nil { //nolint:gosec // G204: fixed binary, test-controlled argv
			t.Fatalf("tmux %v: %v\n%s", args, err, out)
		}
	}
	tm("-f", "/dev/null", "new-session", "-d", "-s", "native")
	t.Cleanup(func() { _ = exec.Command("tmux", "kill-server").Run() })
	tm("new-window", "-t", "native:", "-n", "placed")
	tm("set-option", "-w", "-t", "native:placed", "@bridge_placed", "1")
	tm("set-option", "-w", "-t", "native:placed", "@bridge_host", "lab")
	tm("set-option", "-w", "-t", "native:placed", "@bridge_session", "other")
	// A second window so `placed` is no longer the current one.
	tm("new-window", "-t", "native:", "-n", "top")

	out, err := exec.Command("tmux", "list-sessions", "-F", remoteSessionRowsFormat).CombinedOutput() //nolint:gosec // G204: fixed binary, test-controlled argv
	if err != nil {
		t.Fatalf("tmux list-sessions: %v\n%s", err, out)
	}
	res := parseRemoteProbeOutput("machine\nuser\n" + string(out))
	found := false
	for _, s := range res.Sessions {
		if s == "native" {
			found = true
		}
	}
	if !found {
		t.Fatalf("Sessions = %q, want native kept (its placed window is not current)", res.Sessions)
	}
}

func TestHostPaletteMatchesHostcolor(t *testing.T) {
	for i, p := range hostPalette {
		if want := "THM_" + strings.ToUpper(hostcolor.Palette[i]); p[0] != want {
			t.Errorf("hostPalette[%d] = %s, want %s", i, p[0], want)
		}
	}
}

// The status bar takes its host colours from hostcolor.Name; this pins that
// the picker's hostColorFunc resolves to the same slot, probing included.
func TestHostColorFuncEqualsHostcolorName(t *testing.T) {
	raw := "tp-g6 mbp halo lab nas dev gpu"
	opts := map[string]string{"@remote_bridge_hosts": raw}
	hosts := hostcolor.ParseHosts(raw)
	fn := hostColorFunc(opts)
	ansi := map[string]string{}
	for i, p := range hostPalette {
		ansi[hostcolor.Palette[i]] = ansiFg(p[1])
	}
	for _, h := range append(append([]string(nil), hosts...), "unlisted") {
		if got, want := fn(h), ansi[hostcolor.Name(hosts, h)]; got != want {
			t.Errorf("hostColorFunc(%q) = %q, want %q", h, got, want)
		}
	}
}

func TestHostColorFuncThemes(t *testing.T) {
	opts := map[string]string{"@remote_bridge_hosts": "a,b,c,d,e"}
	slots := func(o map[string]string) []string {
		fn := hostColorFunc(o)
		var out []string
		for _, h := range []string{"a", "b", "c", "d", "e"} {
			out = append(out, fn(h))
		}
		return out
	}
	allowedDark := map[string]bool{}
	for _, h := range []string{"#fab387", "#94e2d5", "#f5c2e7", "#f9e2af", "#89dceb"} {
		allowedDark[ansiFg(h)] = true
	}
	for _, c := range slots(opts) {
		if !allowedDark[c] {
			t.Errorf("dark colour %q not a Mocha slot", c)
		}
	}
	lopts := map[string]string{"@remote_bridge_hosts": "a,b,c,d,e", "@catppuccin_flavor": "latte"}
	allowed := map[string]bool{}
	for _, r := range hostLightRoles {
		allowed[ansiFg(r.LightHex)] = true
	}
	for _, c := range slots(lopts) {
		if !allowed[c] {
			t.Errorf("light colour %q not a host light role", c)
		}
	}
	for i, p := range hostPalette {
		if hostLightRoles[i].DarkOpt != "@thm_"+strings.ToLower(strings.TrimPrefix(p[0], "THM_")) {
			t.Errorf("slot %d light role %+v does not match palette %s", i, hostLightRoles[i], p[0])
		}
	}
}

// A project leaf (@og_project_leaf) or hub (@og_project) session is hidden
// from the picker like a host's own mirror; a plain session still lists.
func TestRemoteSessionRowsHideProjectSessions(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not available")
	}
	dir, err := os.MkdirTemp("/tmp", "og-p1b-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	t.Setenv("TMUX_TMPDIR", dir)
	t.Setenv("TMUX", "")
	tm := func(args ...string) {
		t.Helper()
		if out, err := exec.Command("tmux", args...).CombinedOutput(); err != nil { //nolint:gosec // G204: fixed binary, test-controlled argv
			t.Fatalf("tmux %v: %v\n%s", args, err, out)
		}
	}
	tm("-f", "/dev/null", "new-session", "-d", "-s", "plain")
	t.Cleanup(func() { _ = exec.Command("tmux", "kill-server").Run() })
	tm("new-session", "-d", "-s", "leaf")
	tm("set-option", "-t", "leaf", "@og_project_leaf", "github.com/o/r")
	tm("new-session", "-d", "-s", "hub")
	tm("set-option", "-t", "hub", "@og_project", "github.com/o/r")

	out, err := exec.Command("tmux", "list-sessions", "-F", remoteSessionRowsFormat).CombinedOutput() //nolint:gosec // G204: fixed binary, test-controlled argv
	if err != nil {
		t.Fatalf("tmux list-sessions: %v\n%s", err, out)
	}
	res := parseRemoteProbeOutput("machine\nuser\n" + string(out))
	if len(res.Sessions) != 1 || res.Sessions[0] != "plain" {
		t.Fatalf("Sessions = %q, want exactly [plain]", res.Sessions)
	}
	if !res.ServerAlive {
		t.Error("ServerAlive must be set: well-formed S and M rows parsed")
	}
	if !isTmuxID(res.SessionIDs["plain"], '$') || !isDigits(res.SessionCreated["plain"]) {
		t.Errorf("plain row lost its id/created fields: %+v %+v", res.SessionIDs, res.SessionCreated)
	}
}
