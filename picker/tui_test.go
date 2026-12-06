package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
)

func TestAnsiFgTmux(t *testing.T) {
	cases := map[string]string{
		"colour210": "\033[38;5;210m",
		"#a6e3a1":   "\033[38;2;166;227;161m",
		"default":   "",
		"colour999": "", // out of the 0-255 palette
		"":          "",
	}
	for in, want := range cases {
		if got := ansiFgTmux(in); got != want {
			t.Errorf("ansiFgTmux(%q) = %q, want %q", in, got, want)
		}
	}
}

// withFilter re-inserts the zoxide divider before the first surviving
// suggestion row. These cases pin that branch.
func TestWithFilterZoxideHeader(t *testing.T) {
	allItems := []listItem{
		{plain: "hdr"}, // column-label row: isHeader false, must not be picked as divider
		{target: "tmux-og", searchText: "tmux-og", session: "tmux-og"},
		{display: "── New session ──", isHeader: true, isZoxideHeader: true},
		{target: "/git/alpha", createPath: "/git/alpha", createName: "alpha", searchText: "alpha /git/alpha"},
	}

	cases := []struct {
		name       string
		items      []listItem
		query      string
		wantHeader bool // a zoxide header present in the result
		headerIdx  int  // expected position of header when present
	}{
		{"sessions only", allItems, "tmux-og", false, 0},
		// "g" is in both the session name and "/git/alpha": the divider branch
		// only runs when a session row and a suggestion row both survive.
		{"mixed match", allItems, "g", true, 1},
		{"no header item", allItems[:2], "g", false, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := tuiModel{allItems: c.items, query: c.query}
			out := m.withFilter().visible
			headerAt := -1
			for i, it := range out {
				if it.isZoxideHeader {
					headerAt = i
				}
			}
			if c.wantHeader {
				if headerAt != c.headerIdx {
					t.Errorf("header at %d, want %d (visible: %+v)", headerAt, c.headerIdx, out)
				}
				if out[headerAt+1].createPath == "" {
					t.Error("header not immediately followed by a suggestion")
				}
			} else if headerAt != -1 {
				t.Errorf("unexpected header at %d (visible: %+v)", headerAt, out)
			}
		})
	}
}

// remoteFixture is a Remote section as collectRemoteItems lays it out: divider,
// host row, that host's session rows, then an unselectable no-server host.
func remoteFixture() []listItem {
	return []listItem{
		{target: "tmux-og", searchText: "tmux-og", session: "tmux-og"},
		{display: "── Remote ──", isHeader: true, isRemoteHeader: true},
		{isRemoteRow: true, target: "remote:lab", remoteHost: "lab", searchText: "lab", plain: "lab"},
		{
			isRemoteRow: true,
			target:      "remote:lab:mono", remoteHost: "lab", remoteSess: "mono", remoteSessionID: "$1", remoteSessionCreated: "1700000001",
			searchText: "lab/mono lab mono",
			plain:      remoteTreeMid + " mono", plainEnd: remoteTreeEnd + " mono",
			display: remoteTreeMid + " mono", displayEnd: remoteTreeEnd + " mono",
		},
		{
			isRemoteRow: true,
			target:      "remote:lab:other", remoteHost: "lab", remoteSess: "other", remoteSessionID: "$2", remoteSessionCreated: "1700000002",
			searchText: "lab/other lab other",
			plain:      remoteTreeMid + " other", plainEnd: remoteTreeEnd + " other",
			display: remoteTreeMid + " other", displayEnd: remoteTreeEnd + " other",
		},
		{isRemoteRow: true, searchText: "dead", plain: "dead  (no tmux server)"},
	}
}

// The agent/scratch modes filter local sessions; remote rows are exempt, so
// neither toggle may take the Remote section away.
func TestWithFilterModesKeepRemote(t *testing.T) {
	for _, c := range []struct {
		name string
		m    tuiModel
	}{
		{"agent only", tuiModel{allItems: remoteFixture(), agentOnly: true}},
		{"scratch only", tuiModel{allItems: remoteFixture(), scratchOnly: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			out := c.m.withFilter().visible
			remotes := 0
			for _, it := range out {
				if it.isRemoteRow {
					remotes++
				}
			}
			if remotes != 4 {
				t.Errorf("got %d remote rows, want 4 (visible: %+v)", remotes, out)
			}
		})
	}
}

// A query that only matches a session row still has to show the host it hangs
// off, and the surviving last child takes the closing glyph.
func TestWithFilterRemoteTree(t *testing.T) {
	m := tuiModel{allItems: remoteFixture(), query: "other"}
	out := m.withFilter().visible

	var plains []string
	for _, it := range out {
		plains = append(plains, it.plain)
	}
	if len(out) != 3 || !out[0].isRemoteHeader {
		t.Fatalf("want divider + host + match, got %+v", plains)
	}
	if out[1].remoteSess != "" || out[1].remoteHost != "lab" {
		t.Errorf("host row missing above the match: %+v", plains)
	}
	if out[2].plain != remoteTreeEnd+" other" {
		t.Errorf("last visible child should close the tree; got %q", out[2].plain)
	}
}

// Documents WHY the filtered list needs a current-sinks-below-peer post-pass
// at all: fuzzy score has no notion of "current", and a bare session name
// always outscores its host-prefixed mirror for a query matching both — the
// mirror's first matched character starts just past the "-" (a non-word
// boundary, not a delimiter), losing the boundary bonus the bare name's first
// character gets. This alone would pass before the fix too; it's a
// mechanism-documentation test, not acceptance evidence for the fix.
func TestFuzzyScoreBareNameBeatsHostPrefixedMirror(t *testing.T) {
	local := fuzzyScore("tmux-og", "tmux-og")
	mirror := fuzzyScore("g6-tmux-og", "tmux-og")
	if local <= mirror {
		t.Fatalf("fuzzyScore(tmux-og, tmux-og)=%d, fuzzyScore(g6-tmux-og, tmux-og)=%d — want local > mirror", local, mirror)
	}
}

// withFilter's scored sort ranks the bare local name above its host-prefixed
// mirror regardless of which one is current (see
// TestFuzzyScoreBareNameBeatsHostPrefixedMirror), so the post-pass has real
// work to do only when the LOCAL session is current; when the mirror is
// current it already sorts below its peer by score alone (#551).
func TestWithFilterSinksCurrentBelowPeer(t *testing.T) {
	cases := []struct {
		name    string
		items   []listItem
		query   string
		wantIdx map[string]int // session name -> expected index in m.visible
	}{
		{
			name: "unique names, none current: unaffected",
			items: []listItem{
				{target: "alpha", session: "alpha", searchText: "alpha"},
				{target: "beta", session: "beta", bridgeHost: "g6", searchText: "beta"},
			},
			query:   "alpha",
			wantIdx: map[string]int{"alpha": 0},
		},
		{
			name: "same-host pair, one current: no collision, unaffected",
			items: []listItem{
				{target: "dup1", session: "dup", searchText: "dup", current: true},
				{target: "dup2", session: "dup", searchText: "dup"},
			},
			query:   "dup",
			wantIdx: map[string]int{"dup1": 0, "dup2": 1},
		},
		{
			name: "local is current: sinks below the mirror",
			items: []listItem{
				{target: "local", session: "tmux-og", searchText: "tmux-og", current: true},
				{target: "mirror", session: "g6-tmux-og", bridgeHost: "g6", searchText: "g6-tmux-og"},
			},
			query:   "tmux-og",
			wantIdx: map[string]int{"mirror": 0, "local": 1},
		},
		{
			name: "mirror is current: already sorts below local by score, unaffected",
			items: []listItem{
				{target: "local", session: "tmux-og", searchText: "tmux-og"},
				{target: "mirror", session: "g6-tmux-og", bridgeHost: "g6", searchText: "g6-tmux-og", current: true},
			},
			query:   "tmux-og",
			wantIdx: map[string]int{"local": 0, "mirror": 1},
		},
		{
			name: "query matches only the current session: peer never enters matches, no-op",
			items: []listItem{
				{target: "local", session: "tmux-og", searchText: "tmux-og", current: true},
				{target: "mirror", session: "g6-other", bridgeHost: "g6", searchText: "totallydifferent"},
			},
			query:   "tmux-og",
			wantIdx: map[string]int{"local": 0},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := tuiModel{allItems: c.items, query: c.query}
			out := m.withFilter().visible
			byTarget := make(map[string]int, len(out))
			for i, it := range out {
				byTarget[it.target] = i
			}
			for target, wantIdx := range c.wantIdx {
				if got, ok := byTarget[target]; !ok || got != wantIdx {
					t.Errorf("%s at index %d, want %d (visible: %+v)", target, got, wantIdx, out)
				}
			}
			if len(out) != len(c.wantIdx) {
				t.Errorf("got %d visible items, want %d: %+v", len(out), len(c.wantIdx), out)
			}
		})
	}
}

// An empty query renders the plain activity-ordered list: the sink belongs to
// the fuzzy ranking it corrects, and must not move rows here.
func TestWithFilterEmptyQueryKeepsOrder(t *testing.T) {
	items := []listItem{
		{target: "local", session: "tmux-og", searchText: "tmux-og", current: true},
		{target: "mirror", session: "g6-tmux-og", bridgeHost: "g6", searchText: "g6-tmux-og"},
	}
	out := tuiModel{allItems: items, query: ""}.withFilter().visible
	if len(out) != 2 || out[0].target != "local" || out[1].target != "mirror" {
		t.Errorf("visible = %+v, want [local mirror] unchanged", out)
	}
}

// A host row pulled in only as tree context for a matching child (its own
// searchText didn't match) must not be selectable, and firstSelectable must
// skip past it to the child that actually matched.
func TestWithFilterContextOnlyHostRowNotSelectable(t *testing.T) {
	m := tuiModel{allItems: remoteFixture(), query: "other"}
	m = m.withFilter()
	out := m.visible

	hostRow := out[1]
	if hostRow.remoteHost != "lab" || hostRow.remoteSess != "" {
		t.Fatalf("expected host row at index 1, got %+v", hostRow)
	}
	if !hostRow.remoteContextOnly {
		t.Errorf("host row pulled in for a child match should be remoteContextOnly, got %+v", hostRow)
	}
	if m.isSelectable(hostRow) {
		t.Errorf("context-only host row must not be selectable: %+v", hostRow)
	}
	if got := m.firstSelectable(0); out[got].remoteSess != "other" {
		t.Errorf("firstSelectable(0) = %d (%+v), want the matching child row", got, out[got])
	}
}

// When a host row's own searchText matches the query, it is a real match —
// not context — and stays selectable, holding the cursor as any other row
// would.
func TestWithFilterHostRowOwnMatchStaysSelectable(t *testing.T) {
	m := tuiModel{allItems: remoteFixture(), query: "lab"}
	m = m.withFilter()
	out := m.visible

	hostRow := out[1]
	if hostRow.remoteHost != "lab" || hostRow.remoteSess != "" {
		t.Fatalf("expected host row at index 1, got %+v", hostRow)
	}
	if hostRow.remoteContextOnly {
		t.Errorf("host row's own match must not be marked remoteContextOnly: %+v", hostRow)
	}
	if !m.isSelectable(hostRow) {
		t.Errorf("host row's own match should stay selectable: %+v", hostRow)
	}
	if got := m.firstSelectable(0); got != 1 {
		t.Errorf("firstSelectable(0) = %d, want 1 (the host row)", got)
	}
}

// A query matching the host name AND every child session must still let the
// host's own match win: it appears once, unmarked, ahead of its children —
// collectRemoteItems' host-before-children ordering guarantee holds even when
// every row in the section matches.
func TestWithFilterHostMatchPrecedesAllMatchingChildren(t *testing.T) {
	m := tuiModel{allItems: remoteFixture(), query: "lab"}
	out := m.withFilter().visible

	var hostSeen int
	var sawMonoAfterHost, sawOtherAfterHost bool
	for _, it := range out {
		if it.remoteHost == "lab" && it.remoteSess == "" {
			hostSeen++
			if it.remoteContextOnly {
				t.Errorf("host row must not be context-only when it matched on its own: %+v", it)
			}
			continue
		}
		if hostSeen > 0 && it.remoteSess == "mono" {
			sawMonoAfterHost = true
		}
		if hostSeen > 0 && it.remoteSess == "other" {
			sawOtherAfterHost = true
		}
	}
	if hostSeen != 1 {
		t.Fatalf("host row appeared %d times, want exactly 1 (no double-insertion): %+v", hostSeen, out)
	}
	if !sawMonoAfterHost || !sawOtherAfterHost {
		t.Errorf("both children must follow the host row: %+v", out)
	}
}

// Empty query never runs the hostRows/seenHost pull-in mechanism — host rows
// keep whatever selectability they had before filtering, and remoteContextOnly
// is never set.
func TestWithFilterEmptyQueryHostRowUnchanged(t *testing.T) {
	m := tuiModel{allItems: remoteFixture(), query: ""}
	out := m.withFilter().visible

	for _, it := range out {
		if it.remoteHost != "" && it.remoteSess == "" {
			if it.remoteContextOnly {
				t.Errorf("empty query must never set remoteContextOnly: %+v", it)
			}
			if !m.isSelectable(it) {
				t.Errorf("host row must stay selectable on an empty query: %+v", it)
			}
		}
	}
}

func TestWithFilterStateGroupedKeepsGrouping(t *testing.T) {
	allItems := []listItem{
		{display: "Waiting", isHeader: true, groupKey: "waiting", searchText: "waiting"},
		{target: "a:1", session: "a", groupKey: "waiting", searchText: "a alpha"},
		{display: "Done", isHeader: true, groupKey: "done", searchText: "done"},
		{target: "b:1", session: "b", groupKey: "done", searchText: "b alpha"},
	}
	m := tuiModel{allItems: allItems, windowMode: true, stateGrouped: true, query: "alpha"}
	out := m.withFilter().visible

	if len(out) != 4 {
		t.Fatalf("want 2 headers + 2 matching rows, got %d: %+v", len(out), out)
	}
	for i := 0; i < len(out); i += 2 {
		if !out[i].isHeader || out[i].groupKey != out[i+1].groupKey {
			t.Errorf("row %d is not attached to its own state header: header=%+v row=%+v",
				i, out[i], out[i+1])
		}
	}
}

// The haystack is a neutral word rather than a session name: the queries are
// drawn from its letters, so a haystack tied to anything renameable takes the
// four relationships below with it.
func TestFuzzyScore(t *testing.T) {
	if got := fuzzyScore("workspace", ""); got != 0 {
		t.Errorf("empty pattern = %d, want 0", got)
	}
	if got := fuzzyScore("workspace", "wkp"); got < 0 {
		t.Errorf("subsequence wkp should match, got %d", got)
	}
	if got := fuzzyScore("workspace", "xyz"); got != -1 {
		t.Errorf("non-subsequence = %d, want -1", got)
	}
	// Consecutive prefix beats a scattered match
	if fuzzyScore("workspace", "work") <= fuzzyScore("workspace", "wrsc") {
		t.Error("consecutive prefix should outscore scattered match")
	}
}

func TestVisibleWidth(t *testing.T) {
	if got := visibleWidth("abc"); got != 3 {
		t.Errorf("plain = %d, want 3", got)
	}
	if got := visibleWidth("\033[31mabc\033[0m"); got != 3 {
		t.Errorf("ANSI-wrapped = %d, want 3", got)
	}
}

func TestPadToWidth(t *testing.T) {
	if got := padToWidth("ab", 2, 5); got != "ab   " {
		t.Errorf("padToWidth = %q, want %q", got, "ab   ")
	}
	if got := padToWidth("abcdef", 6, 5); got != "abcdef" {
		t.Errorf("wider than target should be unchanged, got %q", got)
	}
}

func TestListIndexAt(t *testing.T) {
	// Preview always sits below the list, so a click anywhere on a list row's
	// x maps to that row — there is no side preview column to reject.
	m := tuiModel{
		width: 100, height: 40, ready: true, showPreview: true, theme: "dark",
		visible: []listItem{
			{target: "a", display: "a"},
			{target: "b", display: "b"},
			{display: "hdr"}, // empty target -> not selectable
			{target: "d", display: "d"},
		},
	}
	if top := m.listRowTop(); top != 2 {
		t.Fatalf("listRowTop = %d, want 2", top)
	}
	cases := []struct {
		name    string
		x, y    int
		wantIdx int
		wantOk  bool
	}{
		{"first row", 5, 2, 0, true},
		{"second row", 5, 3, 1, true},
		{"header row not selectable", 5, 4, 0, false},
		{"row after header", 5, 5, 3, true},
		{"above list in search", 5, 1, 0, false},
		{"right side is still the list now", 70, 2, 0, true},
		{"below the list", 5, 90, 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			idx, ok := m.listIndexAt(c.x, c.y)
			if ok != c.wantOk || (ok && idx != c.wantIdx) {
				t.Errorf("listIndexAt(%d,%d) = (%d,%v), want (%d,%v)", c.x, c.y, idx, ok, c.wantIdx, c.wantOk)
			}
		})
	}
}

func TestInPreview(t *testing.T) {
	// Preview is the region below the list + separator, at any terminal size.
	m := tuiModel{width: 100, height: 40, ready: true, showPreview: true, theme: "dark"}
	below := m.listRowTop() + m.listHeight() + 1
	if !m.inPreview(5, below) {
		t.Errorf("y=%d should be preview", below)
	}
	if !m.inPreview(70, below) {
		// x is irrelevant to preview hit-testing now; only y matters, so a
		// preview-region row reads as preview at any x.
		t.Errorf("x should be irrelevant; y=%d is preview at any x", below)
	}
	if m.inPreview(5, m.listRowTop()) {
		t.Error("top list row should not be preview")
	}
	off := m
	off.showPreview = false
	if off.inPreview(5, below) {
		t.Error("preview hidden -> never in preview")
	}
}

func TestIdentityCapFor(t *testing.T) {
	cases := []struct {
		name                        string
		width, lead, icon, pr, want int
	}{
		{"unknown width -> default", 0, 10, 6, 4, 32},
		{"negative width -> default", -1, 10, 6, 4, 32},
		{"wide clamps to max", 200, 10, 6, 4, 48},  // 200-10-6-4-7=173 -> 48
		{"narrow clamps to min", 20, 10, 6, 4, 12}, // 20-10-6-4-7=-7 -> 12
		{"mid computes exactly", 60, 10, 6, 4, 33}, // 60-10-6-4-7=33, in range
	}
	for _, c := range cases {
		if got := identityCapFor(c.width, c.lead, c.icon, c.pr); got != c.want {
			t.Errorf("%s: identityCapFor(%d,%d,%d,%d) = %d, want %d",
				c.name, c.width, c.lead, c.icon, c.pr, got, c.want)
		}
	}
}

func TestRenderWindowItemsAlignment(t *testing.T) {
	windows := []windowData{
		{session: "s", index: 1, name: "a", labelID: "L ENG-1", labelRest: " first"},
		{session: "s", index: 2, name: "b", labelID: "L ENG-2", labelRest: " second", crewName: "rust", crewColor: "colour210"},
	}
	items := renderWindowItems(windows, map[string]string{}, nil, "dark", 0, false)
	var rows []string
	for _, it := range items {
		if !it.isHeader && !it.isColumnHeader {
			rows = append(rows, it.plain)
		}
	}
	if len(rows) != 2 {
		t.Fatalf("want 2 window rows, got %d", len(rows))
	}
	// The ticket id must start at the SAME cell column in both rows despite the
	// crew tag widening one row's lead — that is what per-row lead padding buys.
	col0 := strings.Index(rows[0], "ENG-1")
	col1 := strings.Index(rows[1], "ENG-2")
	if col0 <= 0 || col0 != col1 {
		t.Errorf("identity columns misaligned: row0 ENG at %d, row1 ENG at %d\nrow0=%q\nrow1=%q", col0, col1, rows[0], rows[1])
	}
}

func TestRenderWindowItemsLayout(t *testing.T) {
	windows := []windowData{
		// Untagged plain window: no crew, name is basename.
		{session: "mono", index: 1, name: "mono", active: false},
		// Issue window with a crew tag: crew after index, ticket inline.
		{session: "mono", index: 2, name: "rustwin", active: true,
			labelID: "L ENG-7290", labelRest: " fix and lock it confirmation modal",
			crewName: "rust", crewColor: "colour210"},
	}
	items := renderWindowItems(windows, map[string]string{}, nil, "dark", 0, false)
	if len(items) < 4 {
		t.Fatalf("got %d items, want at least 4", len(items))
	}

	var plains []string
	for _, it := range items {
		plains = append(plains, it.plain)
	}
	joined := strings.Join(plains, "\n")

	// Crew renders AFTER the index, not before it.
	if !strings.Contains(joined, "2: rust") {
		t.Errorf("crew should follow the index (`2: rust`); got:\n%s", joined)
	}
	// The untagged row's identity aligns with the crew-tagged row's identity —
	// per-row lead padding absorbs the crew-tag width difference. Compared via
	// display (not plain), since plain's active-marker trimming is a separate,
	// unrelated column-width quirk. Cell column (not byte offset) since row2's
	// active marker is a multi-byte glyph.
	d1, d2 := stripANSI(items[2].display), stripANSI(items[3].display)
	o1, o2 := strings.Index(d1, "mono"), strings.Index(d2, "L ENG-7290")
	if o1 < 0 || o2 < 0 {
		t.Fatalf("identity not found: %q / %q", d1, d2)
	}
	if col1, col2 := visibleWidth(d1[:o1]), visibleWidth(d2[:o2]); col1 != col2 {
		t.Errorf("untagged row identity should align with the crew-tagged row; row1 col %d, row2 col %d\nrow1=%q\nrow2=%q", col1, col2, d1, d2)
	}
	// The ticket id is inline in the row (as the name), not a trailing column.
	if !strings.Contains(joined, "ENG-7290") {
		t.Errorf("ticket id should be inline in the label; got:\n%s", joined)
	}
	// Default cap (width 0) truncates the long title; the tail word must be cut.
	if strings.Contains(joined, "confirmation modal") {
		t.Errorf("long title should be truncated at the default cap; got:\n%s", joined)
	}
}

func TestRenderWindowItemsLongIDClamped(t *testing.T) {
	// Narrow width clamps identityCap to the minimum (12); a ticket id longer
	// than that must be truncated, not left to overflow the aligned column.
	windows := []windowData{
		{session: "s", index: 1, name: "x", labelID: "L PROJECT-123456", labelRest: " some title"},
	}
	items := renderWindowItems(windows, map[string]string{}, nil, "dark", 20, false)
	var row string
	for _, it := range items {
		if !it.isHeader {
			row = it.plain
		}
	}
	if strings.Contains(row, "PROJECT-123456") {
		t.Errorf("long ticket id should be truncated at the min cap; got %q", row)
	}
	if !strings.Contains(row, "…") {
		t.Errorf("expected an ellipsis from truncation; got %q", row)
	}
}

func TestRenderWindowItemsBridgeName(t *testing.T) {
	// A remote-bridge mirror window (#232): the picker must show the daemon-owned
	// @window_bridge_name, not the pane cwd basename — mirroring the status bar.
	windows := []windowData{
		{session: "s", index: 1, name: "noams", bridgeName: "ZULU"},
	}
	items := renderWindowItems(windows, map[string]string{}, nil, "dark", 0, false)
	var row string
	for _, it := range items {
		if !it.isHeader {
			row = it.plain
		}
	}
	if !strings.Contains(row, "ZULU") {
		t.Errorf("bridge name should render inline; got %q", row)
	}
	if strings.Contains(row, "noams") {
		t.Errorf("cwd basename should not leak through for a bridge window; got %q", row)
	}
}

// A placed mirror window sits in a session the user owns, so its host shows on
// the window row; the session's local windows beside it show none.
func TestRenderWindowItemsPlacedWindowShowsHostCell(t *testing.T) {
	windows := []windowData{
		{session: "s", index: 1, name: "local", labelID: "L ENG-1"},
		{session: "s", index: 2, name: "remote", bridgeName: "ZULU", bridgeHost: "lab"},
	}
	items := renderWindowItems(windows, map[string]string{}, nil, "dark", 0, false)
	var rows []string
	for _, it := range items {
		if !it.isHeader && !it.isColumnHeader {
			rows = append(rows, it.plain)
		}
	}
	if len(rows) != 2 {
		t.Fatalf("want 2 window rows, got %d", len(rows))
	}
	if !strings.Contains(rows[1], "lab") {
		t.Errorf("placed window row should render its host cell; got %q", rows[1])
	}
	if strings.Contains(rows[0], "lab") {
		t.Errorf("local window row must not render a host cell; got %q", rows[0])
	}
}

func TestRenderWindowItemsBridgeNameOutrankedByIssueAndBranch(t *testing.T) {
	// bridgeName must sit after issue and non-default-branch identity in the
	// chain, matching the status bar's priority (though a real bridge window
	// never carries either, per #182).
	windows := []windowData{
		{session: "s", index: 1, name: "noams", bridgeName: "ZULU", labelID: "L ENG-1", labelRest: " title"},
		{session: "s", index: 2, name: "other", bridgeName: "ZULU", branch: "feat/foo"},
	}
	items := renderWindowItems(windows, map[string]string{}, nil, "dark", 0, false)
	var rows []string
	for _, it := range items {
		if !it.isHeader && !it.isColumnHeader {
			rows = append(rows, it.plain)
		}
	}
	if len(rows) != 2 {
		t.Fatalf("want 2 rows, got %d", len(rows))
	}
	if !strings.Contains(rows[0], "ENG-1") || strings.Contains(rows[0], "ZULU") {
		t.Errorf("issue identity should outrank bridge name; got %q", rows[0])
	}
	if !strings.Contains(rows[1], "feat/foo") || strings.Contains(rows[1], "ZULU") {
		t.Errorf("branch identity should outrank bridge name; got %q", rows[1])
	}
}

func TestPreviewToggleResizesViewport(t *testing.T) {
	m := tuiModel{width: 100, height: 40, ready: true, showPreview: true, theme: "dark",
		visible: []listItem{{target: "a", display: "a"}}}
	// Simulate a resize while preview is HIDDEN: viewport gets the full-body height.
	m.showPreview = false
	m.preview = viewport.New(viewport.WithWidth(m.previewWidth()), viewport.WithHeight(m.previewHeight()))
	hiddenH := m.preview.Height() // == bodyHeight() (full)
	// Toggling preview back ON must shrink the viewport to previewHeight().
	m2, _ := m.handleKey(tea.KeyPressMsg{Code: '/', Mod: tea.ModCtrl})
	mm := m2.(tuiModel)
	if !mm.showPreview {
		t.Fatal("ctrl+/ should have toggled preview on")
	}
	if mm.preview.Height() != mm.previewHeight() {
		t.Errorf("viewport height = %d, want previewHeight() = %d (was %d while hidden)",
			mm.preview.Height(), mm.previewHeight(), hiddenH)
	}
}

// A query that matches nothing, or a header row, must not leave the previous
// target's content in the viewport (#286).
func TestLoadPreviewClearsWhenNothingSelectable(t *testing.T) {
	m := tuiModel{width: 100, height: 40, ready: true, showPreview: true, theme: "dark"}

	for name, model := range map[string]tuiModel{
		"empty list":     m,
		"header at rest": withVisible(m, []listItem{{display: "── Remote ──", isHeader: true}}),
	} {
		cmd := model.loadPreviewCmd()
		if cmd == nil {
			t.Fatalf("%s: expected a clearing command, got nil", name)
		}
		msg, ok := cmd().(previewMsg)
		if !ok {
			t.Fatalf("%s: expected previewMsg, got %T", name, cmd())
		}
		if msg.content != "" || msg.target != "" {
			t.Errorf("%s: want an empty preview, got target=%q content=%q", name, msg.target, msg.content)
		}
		// The handler's gate must accept it, or nothing would actually clear.
		if msg.target != model.currentTarget() {
			t.Errorf("%s: target %q would be rejected by the handler (currentTarget %q)",
				name, msg.target, model.currentTarget())
		}
	}
}

// Hiding the preview must stop the capture entirely, not just hide its output —
// that is what makes the faster tick free when it isn't being looked at.
func TestLoadPreviewSkippedWhenHidden(t *testing.T) {
	m := tuiModel{width: 100, height: 40, ready: true, showPreview: false, theme: "dark",
		visible: []listItem{{target: "a", display: "a"}}}
	if cmd := m.loadPreviewCmd(); cmd != nil {
		t.Error("preview hidden: expected no capture command")
	}
}

// Same economy in the wall: it captures its own page, so a preview nobody can
// see must not add 2.5 captures a second on top.
func TestLoadPreviewSkippedInWallMode(t *testing.T) {
	m := tuiModel{width: 100, height: 40, ready: true, showPreview: true, theme: "dark",
		mode: modeWall, visible: []listItem{{target: "a", display: "a"}}}
	if cmd := m.loadPreviewCmd(); cmd != nil {
		t.Error("wall mode: expected no preview capture command")
	}
}

// Every shape sizes itself against bodyHeight, so the View has to come out at
// exactly the terminal height — one row short costs the wall a whole tile row.
func TestViewFillsHeightExactly(t *testing.T) {
	shapes := map[string]func(tuiModel) tuiModel{
		"wall": func(m tuiModel) tuiModel { return m },
		"list+preview": func(m tuiModel) tuiModel {
			m.mode, m.showPreview = modeList, true
			return m
		},
		"list only": func(m tuiModel) tuiModel {
			m.mode, m.showPreview = modeList, false
			return m
		},
	}
	sizes := []struct{ w, h int }{{80, 24}, {80, 25}, {120, 30}, {200, 50}}

	for name, shape := range shapes {
		for _, size := range sizes {
			base := shape(wallFixture())
			base.ready = false // let the size message build the viewport
			sized, _ := base.Update(tea.WindowSizeMsg{Width: size.w, Height: size.h})
			m := sized.(tuiModel)

			lines := strings.Split(m.View().Content, "\n")
			if len(lines) != size.h {
				t.Errorf("%s at %dx%d: View is %d lines, want the full %d",
					name, size.w, size.h, len(lines), size.h)
			}
			hints := m.renderHints()
			if m.mode == modeList && strings.Contains(hints, "\n") {
				t.Errorf("%s at %dx%d: hints wrapped onto %d lines: %q",
					name, size.w, size.h, strings.Count(hints, "\n")+1, stripANSI(hints))
			}
		}
	}
}

func TestListRatio(t *testing.T) {
	ratio := func(raw string) int {
		return tuiModel{tmuxOpts: map[string]string{"@picker_list_ratio": raw}}.listRatio()
	}
	cases := map[string]int{
		"":       listRatioDefault, // unset
		"30":     30,
		" 70 ":   70,
		"5":      listRatioMin, // clamped
		"95":     listRatioMax,
		"banana": listRatioDefault, // not a number
	}
	for raw, want := range cases {
		if got := ratio(raw); got != want {
			t.Errorf("listRatio(%q) = %d, want %d", raw, got, want)
		}
	}

	// The ratio has to reach the layout, not just parse.
	m := tuiModel{width: 100, height: 45, ready: true, showPreview: true,
		tmuxOpts: map[string]string{"@picker_list_ratio": "30"}}
	if want := m.bodyHeight() * 30 / 100; m.listHeight() != want {
		t.Errorf("listHeight() = %d, want %d", m.listHeight(), want)
	}
	if m.previewHeight() <= m.listHeight() {
		t.Errorf("ratio 30 should give the preview the larger share; list=%d preview=%d",
			m.listHeight(), m.previewHeight())
	}
}

func withVisible(m tuiModel, items []listItem) tuiModel {
	m.visible = items
	return m
}

func TestRenderWindowItemsZoomAligned(t *testing.T) {
	// A zoomed row must not push its icon/PR column past a non-zoomed row's.
	// The id is long enough to overflow identityCap and get truncated flush to
	// it (zero slack in the label column), so an unbudgeted zoom glyph would
	// have nowhere to go but past labelCol.
	longID := "L ENG-000000000000000000000000000000000000000000000000000000"
	windows := []windowData{
		{session: "s", index: 1, name: "a", labelID: longID, labelRest: " one",
			prPlain: " #10", prState: "open", prCheck: "success"},
		{session: "s", index: 2, name: "b", labelID: longID, labelRest: " two", zoomed: true,
			prPlain: " #20", prState: "open", prCheck: "success"},
	}
	items := renderWindowItems(windows, map[string]string{}, nil, "dark", 100, false)
	var rows []string
	for _, it := range items {
		if !it.isHeader && !it.isColumnHeader {
			rows = append(rows, it.plain)
		}
	}
	if len(rows) != 2 {
		t.Fatalf("want 2 rows, got %d", len(rows))
	}
	// Both PR badges must survive (zoomed row's badge not clipped).
	if !strings.Contains(rows[1], "#20") {
		t.Errorf("zoomed row PR badge clipped: %q", rows[1])
	}
	// The zoom glyph is present on the zoomed row and the icon column still aligns:
	// the PR badge ("#") must start at the same cell column in both rows.
	col0 := visibleWidth(rows[0][:strings.Index(rows[0], "#10")])
	col1 := visibleWidth(rows[1][:strings.Index(rows[1], "#20")])
	if col0 != col1 {
		t.Errorf("PR column misaligned: row0 # at cell %d, row1 # at cell %d\nrow0=%q\nrow1=%q", col0, col1, rows[0], rows[1])
	}
}

func TestLayoutShowsPreview(t *testing.T) {
	cases := map[string]bool{
		"":        true, // unset -> historical default
		"preview": true,
		"list":    false,
		"LIST":    true, // exact match only; not "list"
	}
	for v, want := range cases {
		opts := map[string]string{}
		if v != "" {
			opts["@picker_layout"] = v
		}
		if got := layoutShowsPreview(opts); got != want {
			t.Errorf("layoutShowsPreview(@picker_layout=%q) = %v, want %v", v, got, want)
		}
	}
}

// The Remote section (header + one row per host) must exist before any
// probe has run — this is what stops the section from landing mid-session
// and reflowing the list under the user (#312). Calls newPickerModel
// directly so this test exercises the real runTUI wiring, not a
// hand-assembled stand-in for it.
func TestFirstPaintIncludesRemoteRows(t *testing.T) {
	opts := map[string]string{"@remote_bridge_hosts": "lab dead"}
	items := []listItem{{target: "tmux-og", searchText: "tmux-og"}}
	m := newPickerModel(false, false, false, opts, "dark", items, "")

	var sawHeader, sawLab, sawDead bool
	for _, item := range m.visible {
		switch {
		case item.isRemoteHeader:
			sawHeader = true
		case item.remoteHost == "lab" && item.remoteSess == "":
			sawLab = true
		case item.remoteHost == "dead" && item.remoteSess == "":
			sawDead = true
		}
	}
	if !sawHeader || !sawLab || !sawDead {
		t.Fatalf("first paint missing remote rows: header=%v lab=%v dead=%v, visible=%+v", sawHeader, sawLab, sawDead, m.visible)
	}
}

// The row a host contributes can grow once its probe returns (a host with
// unbridged sessions gains tree-child rows). That growth must not silently
// move the cursor onto a different row — the actual user-visible half of
// #312 ("anything the human did in that window ... gets re-laid-out
// underneath them").
func TestRemoteMsgPreservesCursor(t *testing.T) {
	opts := map[string]string{"@remote_bridge_hosts": "lab dead"}
	m := tuiModel{
		sessionItems: []listItem{{target: "tmux-og", searchText: "tmux-og"}},
		remoteItems:  pendingRemoteItems(opts, nil),
	}
	m = m.recombine().withFilter()

	found := false
	for i, item := range m.visible {
		if item.remoteHost == "dead" && item.remoteSess == "" {
			m.cursor = i
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("setup: no dead host row in %+v", m.visible)
	}

	// "lab" resolves with two unbridged sessions — its row grows by two tree
	// rows, shifting everything that came after "lab" in the old list,
	// including "dead"'s row.
	probe := func(host string) (remoteProbeResult, error) {
		if host == "dead" {
			return remoteProbeResult{}, errors.New("unreachable")
		}
		return probeWithSessions("mono", "other"), nil
	}
	resolved := collectRemoteItems(opts, nil, probe, noRestore)

	next, _ := m.Update(remoteMsg{items: resolved})
	nm, ok := next.(tuiModel)
	if !ok {
		t.Fatalf("Update did not return a tuiModel")
	}

	if nm.cursor < 0 || nm.cursor >= len(nm.visible) {
		t.Fatalf("cursor out of range: %d (len %d)", nm.cursor, len(nm.visible))
	}
	got := nm.visible[nm.cursor]
	if got.remoteHost != "dead" || got.remoteSess != "" {
		t.Fatalf("cursor moved off the dead host row: %+v", got)
	}
}

// A host that flips from cached-reachable to unreachable after first paint
// keeps its place: host order is unchanged, the cursor stays on the same
// session, and only the badge changes (#1457).
func TestRemoteMsgUnreachableHostKeepsPlace(t *testing.T) {
	useRemoteCache(t)
	now := time.Now()
	seedRemoteCache(t, "dead", now.Add(-time.Minute), "s1")
	seedRemoteCache(t, "lab", now.Add(-time.Minute), "mono")
	opts := map[string]string{"@remote_bridge_hosts": "dead lab"}
	m := tuiModel{
		sessionItems:   []listItem{{target: "tmux-og", searchText: "tmux-og"}},
		remoteItems:    pendingRemoteItems(opts, nil),
		remoteExpanded: map[string]bool{"dead": true},
	}
	m = m.recombine().withFilter()

	hostOrder := func(m tuiModel) []string {
		var hosts []string
		for _, it := range m.visible {
			if it.remoteHost != "" && it.remoteSess == "" {
				hosts = append(hosts, it.remoteHost)
			}
		}
		return hosts
	}
	before := hostOrder(m)
	for i, it := range m.visible {
		if it.target == "remote:dead:s1" {
			m.cursor = i
		}
	}
	if m.visible[m.cursor].target != "remote:dead:s1" {
		t.Fatalf("setup: cursor not on dead's cached row: %+v", m.visible)
	}

	probe := func(host string) (remoteProbeResult, error) {
		if host == "dead" {
			return remoteProbeResult{}, errors.New("unreachable")
		}
		return probeWithSessions("mono"), nil
	}
	next, _ := m.Update(remoteMsg{items: collectRemoteItems(opts, nil, probe, noRestore)})
	nm, ok := next.(tuiModel)
	if !ok {
		t.Fatalf("Update did not return a tuiModel")
	}
	if got := hostOrder(nm); !reflect.DeepEqual(got, before) {
		t.Fatalf("host order changed after probe: before=%v after=%v", before, got)
	}
	if got := nm.visible[nm.cursor].target; got != "remote:dead:s1" {
		t.Fatalf("cursor moved to %q, want remote:dead:s1", got)
	}
	for _, it := range nm.visible {
		if it.remoteHost == "dead" && it.remoteSess == "" && !strings.Contains(it.plain, "unreachable") {
			t.Errorf("dead host row badge = %q, want unreachable", it.plain)
		}
	}
}

// A refreshMsg rebuild can leave the cursor in bounds but pointing at a row
// that just became unselectable (e.g. a context-only host row a departing
// session's match used to pull in). The hardened guard must catch that case,
// not just an out-of-bounds index.
func TestRefreshMsgMovesCursorOffNewlyUnselectableRow(t *testing.T) {
	remote := remoteFixture()[1:] // header, host(lab), mono, other, dead — no local session row
	m := tuiModel{
		sessionItems: []listItem{
			{target: "s1", searchText: "s1 mono"},
			{target: "s2", searchText: "s2 mono"},
		},
		remoteItems: remote,
		query:       "mono",
	}
	m = m.recombine().withFilter()
	m.cursor = 1
	if !m.isSelectable(m.visible[m.cursor]) || m.visible[m.cursor].target != "s2" {
		t.Fatalf("setup: expected cursor on selectable s2, got %+v", m.visible[m.cursor])
	}

	// s2 drops out of the session list; the row that lands at index 1 in the
	// rebuild is the "lab" host row, pulled in only as context for "mono" —
	// unselectable, but still in bounds.
	next, _ := m.Update(refreshMsg{items: []listItem{
		{target: "s1", searchText: "s1 mono"},
	}})
	nm, ok := next.(tuiModel)
	if !ok {
		t.Fatalf("Update did not return a tuiModel")
	}
	if !nm.isSelectable(nm.visible[nm.cursor]) {
		t.Fatalf("cursor left on an unselectable row: %+v", nm.visible[nm.cursor])
	}
	if want := nm.firstSelectable(0); nm.cursor != want {
		t.Errorf("cursor = %d, want firstSelectable(0) = %d", nm.cursor, want)
	}
}

// A filter query the user is mid-typing must not be reset by an unrelated
// background message landing.
func TestRemoteMsgPreservesQuery(t *testing.T) {
	opts := map[string]string{"@remote_bridge_hosts": "lab"}
	m := tuiModel{
		sessionItems: []listItem{{target: "tmux-og", searchText: "tmux-og"}},
		remoteItems:  pendingRemoteItems(opts, nil),
		query:        "laz",
	}
	m = m.recombine().withFilter()

	probe := func(string) (remoteProbeResult, error) { return remoteProbeResult{}, nil }
	resolved := collectRemoteItems(opts, nil, probe, noRestore)

	next, _ := m.Update(remoteMsg{items: resolved})
	nm, ok := next.(tuiModel)
	if !ok {
		t.Fatalf("Update did not return a tuiModel")
	}
	if nm.query != "laz" {
		t.Fatalf("query was reset: got %q", nm.query)
	}
}

// A filter query active when remoteMsg lands must still apply to the rows it
// adds — a newly-revealed child session that doesn't match the query must
// not bypass it just because it arrived asynchronously.
func TestRemoteMsgChildRowsRespectActiveQuery(t *testing.T) {
	opts := map[string]string{"@remote_bridge_hosts": "lab"}
	m := tuiModel{
		sessionItems: []listItem{{target: "tmux-og", searchText: "tmux-og"}},
		remoteItems:  pendingRemoteItems(opts, nil),
		query:        "tmux-og",
	}
	m = m.recombine().withFilter()

	probe := func(string) (remoteProbeResult, error) { return probeWithSessions("mono"), nil }
	resolved := collectRemoteItems(opts, nil, probe, noRestore)

	next, _ := m.Update(remoteMsg{items: resolved})
	nm, ok := next.(tuiModel)
	if !ok {
		t.Fatalf("Update did not return a tuiModel")
	}
	for _, item := range nm.visible {
		if item.remoteSess == "mono" {
			t.Fatalf("child row bypassed the active query: %+v", item)
		}
	}
}

// Pending rows (before any probe resolves) must be exempt from the
// agent/scratch toggles exactly like resolved rows — itemVisible checks
// isRemoteRow before either toggle, and pendingRemoteItems sets it via the
// same remoteHostRowItem helper collectRemoteItems uses.
func TestPendingRemoteItemsSurviveModeToggles(t *testing.T) {
	opts := map[string]string{"@remote_bridge_hosts": "lab dead"}
	for _, c := range []struct {
		name string
		m    tuiModel
	}{
		{"agent only", tuiModel{sessionItems: []listItem{{target: "s", searchText: "s"}}, remoteItems: pendingRemoteItems(opts, nil), agentOnly: true}},
		{"scratch only", tuiModel{sessionItems: []listItem{{target: "s", searchText: "s"}}, remoteItems: pendingRemoteItems(opts, nil), scratchOnly: true}},
	} {
		t.Run(c.name, func(t *testing.T) {
			out := c.m.recombine().withFilter().visible
			remotes := 0
			for _, it := range out {
				if it.isRemoteRow {
					remotes++
				}
			}
			if remotes != 2 {
				t.Errorf("got %d pending remote rows, want 2 (visible: %+v)", remotes, out)
			}
		})
	}
}

func TestGroupWindowsBySessionUnchanged(t *testing.T) {
	windows := []windowData{
		{session: "busy", index: 2},
		{session: "busy", index: 1},
		{session: "quiet", index: 1},
	}
	activity := map[string]int64{"busy": 100, "quiet": 1}
	groups := groupWindowsBySession(windows, activity)

	if len(groups) != 2 || groups[0].key != "busy" || groups[1].key != "quiet" {
		t.Fatalf("groups = %+v, want busy then quiet (by activity)", groups)
	}
	if groups[0].windows[0].index != 1 || groups[0].windows[1].index != 2 {
		t.Fatalf("windows within a session should stay index-ordered, got %+v", groups[0].windows)
	}
}

func TestGroupWindowsByStatePriorityOrder(t *testing.T) {
	windows := []windowData{
		{session: "a", index: 1, agent: agentCounts{done: 1}},
		{session: "b", index: 1, agent: agentCounts{errorCnt: 1}},
		{session: "c", index: 1}, // no agent state
		{session: "d", index: 1, agent: agentCounts{waiting: 1}},
		{session: "e", index: 1}, // no agent state
	}
	groups := groupWindowsByState(windows, map[string]int64{})

	var gotKeys []string
	for _, g := range groups {
		gotKeys = append(gotKeys, g.key)
	}
	wantKeys := []string{"error", "waiting", "done", ""}
	if len(gotKeys) != len(wantKeys) {
		t.Fatalf("group keys = %v, want %v", gotKeys, wantKeys)
	}
	for i, k := range wantKeys {
		if gotKeys[i] != k {
			t.Errorf("group %d key = %q, want %q (full: %v)", i, gotKeys[i], k, gotKeys)
		}
	}

	// Stateless windows collapse into exactly one trailing group, not one
	// group per window.
	last := groups[len(groups)-1]
	if last.key != "" || len(last.windows) != 2 {
		t.Fatalf("trailing group = key %q with %d windows, want key \"\" with 2 windows",
			last.key, len(last.windows))
	}
}

func TestGroupWindowsByStateEmptyGroupsOmitted(t *testing.T) {
	// Only "processing" and "" are present — every other state in
	// agentStateOrder must be absent from the output, not present-but-empty.
	windows := []windowData{
		{session: "a", index: 1, agent: agentCounts{processing: 1}},
		{session: "b", index: 1},
	}
	groups := groupWindowsByState(windows, map[string]int64{})
	if len(groups) != 2 {
		t.Fatalf("want 2 groups (processing, no-agent), got %d: %+v", len(groups), groups)
	}
}

func TestRenderWindowItemsStateGroupedHeaderOrder(t *testing.T) {
	windows := []windowData{
		{session: "a", index: 1, name: "a"},
		{session: "b", index: 1, name: "b"},
		{session: "c", index: 1, name: "c", agent: agentCounts{errorCnt: 1}},
	}
	items := renderWindowItems(windows, map[string]string{}, nil, "dark", 0, true)

	var headerKeys []string
	for _, it := range items {
		if it.isHeader {
			headerKeys = append(headerKeys, it.groupKey)
		}
	}
	if len(headerKeys) != 2 || headerKeys[0] != "error" || headerKeys[1] != "" {
		t.Fatalf("headers = %v, want [error \"\"] (error first, one trailing no-agent group)", headerKeys)
	}
}

func TestRenderWindowItemsStateGroupedFoldsSession(t *testing.T) {
	// Identities deliberately differ from their session names — if folding
	// were silently skipped, the row's plain text would never contain
	// "alpha"/"beta" at all, so this fixture can actually fail.
	windows := []windowData{
		{session: "alpha", index: 1, name: "win-one", agent: agentCounts{waiting: 1}},
		{session: "beta", index: 1, name: "win-two", agent: agentCounts{done: 1}},
	}
	items := renderWindowItems(windows, map[string]string{}, nil, "dark", 0, true)

	var rows []listItem
	for _, it := range items {
		if !it.isHeader && !it.isColumnHeader {
			rows = append(rows, it)
		}
	}
	if len(rows) != 2 {
		t.Fatalf("want 2 rows, got %d", len(rows))
	}
	if !strings.Contains(rows[0].plain, "alpha / win-one") {
		t.Errorf("waiting row should fold the session name into its identity; got %q", rows[0].plain)
	}
	if !strings.Contains(rows[1].plain, "beta / win-two") {
		t.Errorf("done row should fold the session name into its identity; got %q", rows[1].plain)
	}

	// Negative control: the same fixtures session-grouped must NOT fold the
	// session into the row — it already has a header for that job.
	sessionGrouped := renderWindowItems(windows, map[string]string{}, nil, "dark", 0, false)
	var sgRows []listItem
	for _, it := range sessionGrouped {
		if !it.isHeader && !it.isColumnHeader {
			sgRows = append(sgRows, it)
		}
	}
	if len(sgRows) != 2 {
		t.Fatalf("want 2 session-grouped rows, got %d", len(sgRows))
	}
	if strings.Contains(sgRows[0].plain, "alpha") || strings.Contains(sgRows[1].plain, "beta") {
		t.Errorf("session-grouped rows should not carry the session name (it's in the header); got %q, %q",
			sgRows[0].plain, sgRows[1].plain)
	}
}

func TestRenderWindowItemsStateGroupedRespectsColumnBudget(t *testing.T) {
	// A long session name must not push the row wider than the shared
	// labelCol budget every other row (session-grouped or not) is aligned to.
	windows := []windowData{
		{session: "a-very-long-worktree-session-name-indeed", index: 1, name: "x",
			agent: agentCounts{waiting: 1}, labelID: "L PROJECT-123456", labelRest: " a fairly long issue title here"},
	}
	narrow := renderWindowItems(windows, map[string]string{}, nil, "dark", 40, true)
	wide := renderWindowItems(windows, map[string]string{}, nil, "dark", 40, false)

	var narrowRow, wideRow listItem
	for _, it := range narrow {
		if !it.isHeader {
			narrowRow = it
		}
	}
	for _, it := range wide {
		if !it.isHeader {
			wideRow = it
		}
	}
	// Same width input -> same identityCap -> same overall label column width,
	// regardless of grouping mode (folding carves the session name OUT of the
	// budget, never adds to it).
	if visibleWidth(narrowRow.plain) != visibleWidth(wideRow.plain) {
		t.Errorf("state-grouped row width %d != session-grouped row width %d at the same terminal width\nstate: %q\nsession: %q",
			visibleWidth(narrowRow.plain), visibleWidth(wideRow.plain), narrowRow.plain, wideRow.plain)
	}
}

func TestRenderWindowItemsSessionGroupedUnaffected(t *testing.T) {
	// Passing stateGrouped=false must reproduce exactly today's output —
	// this is the regression net for the Pass A/B rewrite.
	windows := []windowData{
		{session: "s", index: 1, name: "a", labelID: "L ENG-1", labelRest: " first"},
		{session: "s", index: 2, name: "b", labelID: "L ENG-2", labelRest: " second", crewName: "rust", crewColor: "colour210"},
	}
	items := renderWindowItems(windows, map[string]string{}, nil, "dark", 0, false)
	var rows []string
	for _, it := range items {
		if !it.isHeader && !it.isColumnHeader {
			rows = append(rows, it.plain)
		}
	}
	if len(rows) != 2 {
		t.Fatalf("want 2 window rows, got %d", len(rows))
	}
	col0 := strings.Index(rows[0], "ENG-1")
	col1 := strings.Index(rows[1], "ENG-2")
	if col0 <= 0 || col0 != col1 {
		t.Errorf("identity columns misaligned: row0 ENG at %d, row1 ENG at %d\nrow0=%q\nrow1=%q", col0, col1, rows[0], rows[1])
	}
}

func TestToggleStateGrouped(t *testing.T) {
	m := tuiModel{windowMode: true, theme: "dark", tmuxOpts: map[string]string{},
		visible: []listItem{{isHeader: true, display: "h"}, {target: "s:1", display: "row"}}}

	m2, cmd := m.handleKey(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	mm := m2.(tuiModel)
	if !mm.stateGrouped {
		t.Fatal("ctrl+g should toggle stateGrouped on")
	}
	if cmd == nil {
		t.Fatal("ctrl+g should trigger a data refresh so the new grouping renders")
	}

	m3, _ := mm.handleKey(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	if m3.(tuiModel).stateGrouped {
		t.Fatal("a second ctrl+g should toggle stateGrouped back off")
	}
}

func TestToggleStateGroupedNoopOutsideWindowMode(t *testing.T) {
	m := tuiModel{windowMode: false, theme: "dark"}
	m2, cmd := m.handleKey(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	if m2.(tuiModel).stateGrouped {
		t.Fatal("ctrl+g should be a no-op in session mode (prefix + s)")
	}
	if cmd != nil {
		t.Fatal("ctrl+g should not trigger a refresh in session mode")
	}
}

func TestToggleStateGroupedNoopInWallMode(t *testing.T) {
	// windowMode is also true in the tiled wall (prefix + W, --tui --windows
	// --wall), which has no group headers or hint to explain a reorder — ctrl+g
	// must stay a no-op there, not just in session mode.
	m := tuiModel{windowMode: true, mode: modeWall, theme: "dark"}
	m2, cmd := m.handleKey(tea.KeyPressMsg{Code: 'g', Mod: tea.ModCtrl})
	if m2.(tuiModel).stateGrouped {
		t.Fatal("ctrl+g should be a no-op in the wall (prefix + W)")
	}
	if cmd != nil {
		t.Fatal("ctrl+g should not trigger a refresh in the wall")
	}
}

// --- Remote-pick mode (#356) ---

// A remote-of-remote Remote section would offer bridging from a host we're
// not attached to — spec D8 drops it entirely in emit mode.
func TestEmitModeBuildsNoRemoteSection(t *testing.T) {
	opts := map[string]string{"@remote_bridge_hosts": "lab dead"}
	items := []listItem{{target: "tmux-og", searchText: "tmux-og"}}
	m := newPickerModel(false, false, false, opts, "dark", items, "/tmp/emit")

	if m.remoteItems != nil {
		t.Errorf("remoteItems = %+v, want nil in emit mode", m.remoteItems)
	}
	for _, item := range m.visible {
		if item.isRemoteHeader || item.remoteHost != "" {
			t.Fatalf("emit mode built a Remote section: %+v", m.visible)
		}
	}
}

// Init's remote-of-remote probe must not fire in emit mode either — a
// serverless host would otherwise pay for an ssh round trip to nowhere.
func TestEmitModeInitSkipsRemoteCmd(t *testing.T) {
	// Both super options set: the dispatch-config read is a separate, option-gated cmd.
	base := tuiModel{mode: modeList, theme: "dark", tmuxOpts: superOpts("lab", "sup")}
	countCmds := func(m tuiModel) int {
		msg := m.Init()()
		batch, ok := msg.(tea.BatchMsg)
		if !ok {
			t.Fatalf("Init() did not return a batch: %T", msg)
		}
		return len(batch)
	}

	ordinary := base
	emit := base
	emit.emitPath = "/tmp/emit"

	if got, want := countCmds(emit), countCmds(ordinary)-1; got != want {
		t.Errorf("emit mode Init() batched %d commands, want %d (one fewer than ordinary mode — no remoteCmd)", got, want)
	}
}

// Inherited unchanged, ctrl+x would kill-session / zoxideForget against the
// *remote* server and db (spec D8).
func TestCtrlXInertInEmitMode(t *testing.T) {
	m := tuiModel{emitPath: "/tmp/emit", visible: []listItem{{target: "tmux-og"}}, cursor: 0}
	m2, cmd := m.handleKey(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	if cmd != nil {
		t.Error("ctrl+x should be a no-op in emit mode")
	}
	mm := m2.(tuiModel)
	if mm.statusMsg != "" {
		t.Errorf("ctrl+x set statusMsg in emit mode: %q", mm.statusMsg)
	}
	if len(mm.visible) != 1 || mm.visible[0].target != "tmux-og" {
		t.Errorf("ctrl+x mutated visible rows in emit mode: %+v", mm.visible)
	}
}

func TestActivateCurrentEmitModeWritesSessionPayload(t *testing.T) {
	path := filepath.Join(t.TempDir(), "emit")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatalf("pre-create: %v", err)
	}
	m := tuiModel{emitPath: path, visible: []listItem{{target: "tmux-og"}}, cursor: 0}

	_, cmd := m.activateCurrent()
	if cmd == nil {
		t.Fatal("activateCurrent should quit after a successful emit")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Errorf("cmd() = %T, want tea.QuitMsg", cmd())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read emit file: %v", err)
	}
	if kind, _ := testKVGet(string(data), "kind"); kind != "session" {
		t.Errorf("kind = %q, want session (payload: %q)", kind, data)
	}
}

// D9: cancel (q/esc/ctrl+c) writes nothing — the wrapper pre-creates the
// file, so an empty file left untouched is how it reads "cancelled".
func TestEmitModeCancelWritesNothing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "emit")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatalf("pre-create: %v", err)
	}
	m := tuiModel{emitPath: path, visible: []listItem{{target: "tmux-og"}}, cursor: 0}

	for _, key := range []tea.KeyPressMsg{
		{Code: 'q'},
		{Code: tea.KeyEscape},
		{Code: 'c', Mod: tea.ModCtrl},
	} {
		if _, cmd := m.handleKey(key); cmd == nil {
			t.Errorf("%s should quit", key)
		}
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read back: %v", err)
	}
	if len(data) != 0 {
		t.Errorf("cancel wrote %q, want the pre-created file left empty", data)
	}
}

// AC2's headline case: a serverless remote still offers its zoxide dirs, and
// they must be selectable and resolve to a dir payload.
func TestEmitModeSessionsEmptyZoxideNonEmptySelectable(t *testing.T) {
	headerOnly := []listItem{{isHeader: true, plain: "Session"}}
	m := newPickerModel(false, false, false, map[string]string{}, "dark", headerOnly, "/tmp/emit")

	zItems := []listItem{
		{isHeader: true, isZoxideHeader: true, plain: "── New session ──"},
		{target: "/home/x/proj", createPath: "/home/x/proj", createName: "proj", plain: "proj", searchText: "proj"},
	}
	m2, _ := m.Update(zoxideMsg{items: zItems})
	mm := m2.(tuiModel)

	var found bool
	for _, item := range mm.visible {
		if item.createPath == "" {
			continue
		}
		found = true
		if !mm.isSelectable(item) {
			t.Errorf("zoxide row not selectable: %+v", item)
		}
		p, ok := resolveEmitPick(item)
		if !ok || p.kind != "dir" {
			t.Errorf("resolveEmitPick(%+v) = %+v, %v; want ok kind=dir", item, p, ok)
		}
	}
	if !found {
		t.Fatal("no zoxide row present when sessions are empty")
	}
}

// Step 9: the both-empty placeholder must appear only once the zoxide probe
// has genuinely returned empty-handed — not merely because it hasn't
// answered yet, which every host's first paint would otherwise flash.
func TestRecombineBothEmptyGuard(t *testing.T) {
	headerOnly := []listItem{{isHeader: true}}
	isPlaceholder := func(item listItem) bool {
		return item.target == "" && item.remoteHost == "" && !item.isHeader
	}

	pending := tuiModel{emitPath: "/tmp/emit", sessionItems: headerOnly, tmuxOpts: map[string]string{}}.recombine()
	for _, item := range pending.allItems {
		if isPlaceholder(item) {
			t.Errorf("placeholder shown before the zoxide probe returned: %+v", pending.allItems)
		}
	}

	empty := pending
	empty.zoxideReady = true
	empty = empty.recombine()
	var found bool
	for _, item := range empty.allItems {
		if isPlaceholder(item) {
			found = true
		}
	}
	if !found {
		t.Error("both-empty guard did not add a placeholder row")
	}
}

// Enter on a host-key-changed row must not act. It explains itself and stays
// open — quitting or bridging would both be wrong.
func TestActivateHostKeyChangedRowRefuses(t *testing.T) {
	m := tuiModel{
		visible: []listItem{{
			isRemoteRow: true,
			remoteHost:  "mbp",
			remoteInert: true,
			target:      "remote:mbp",
		}},
		cursor: 0,
	}
	next, cmd := m.activateCurrent()
	if cmd != nil {
		t.Error("cmd != nil, want nil — an inert row must neither quit nor bridge")
	}
	got := next.(tuiModel).statusMsg
	if !strings.Contains(got, "host key") {
		t.Errorf("statusMsg = %q, want an explanation mentioning the host key", got)
	}
}

// Enter on a Tailscale-check row must not act either. og-remote-auth's
// ssh-copy-id/ControlMaster remedy can't clear a Tailscale ACL check, so the
// only real remedy is running ssh interactively — Enter must say so, not try.
func TestActivateTailscaleCheckRowRefuses(t *testing.T) {
	m := tuiModel{
		visible: []listItem{{
			isRemoteRow:          true,
			remoteHost:           "mbp",
			remoteTailscaleCheck: true,
			target:               "remote:mbp",
		}},
		cursor: 0,
	}
	next, cmd := m.activateCurrent()
	if cmd != nil {
		t.Error("cmd != nil, want nil — a tailscale-check row must neither quit nor bridge")
	}
	got := next.(tuiModel).statusMsg
	if !strings.Contains(got, "ssh") || !strings.Contains(got, "mbp") {
		t.Errorf("statusMsg = %q, want an explanation naming ssh and the host", got)
	}
}

func TestRenderWindowItemsCarriesBridgeCtlTarget(t *testing.T) {
	// ^x on a mirror row routes to the daemon (#393); it can only do that if the
	// row carries the pane + socket, and an empty pair silently falls back to a
	// local kill-window — the exact bug the routing exists to fix.
	windows := []windowData{
		{session: "s", index: 1, name: "noams", bridgeName: "ZULU", bridgePane: "%7", bridgeSock: "/tmp/b.sock"},
		{session: "s", index: 2, name: "local"},
	}
	items := renderWindowItems(windows, map[string]string{}, nil, "dark", 0, false)

	var mirror, local listItem
	for _, it := range items {
		switch it.target {
		case "s:1":
			mirror = it
		case "s:2":
			local = it
		}
	}
	if mirror.bridgePane != "%7" || mirror.bridgeSock != "/tmp/b.sock" {
		t.Errorf("mirror row lost its ctl target: pane=%q sock=%q", mirror.bridgePane, mirror.bridgeSock)
	}
	if local.bridgePane != "" || local.bridgeSock != "" {
		t.Errorf("local row must carry no ctl target: pane=%q sock=%q", local.bridgePane, local.bridgeSock)
	}
}

func TestCtrlXOnMirrorRowRoutesToBridgeCtl(t *testing.T) {
	// The stub's failure can only reach statusMsg down the bridge branch, so a
	// local kill-window (the #393 bug) fails this.
	stub := filepath.Join(t.TempDir(), "ctl")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >\"" + stub + ".argv\"\necho 'ctl says no' >&2\nexit 1\n"
	if err := os.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("BRIDGE_CTL_BIN", stub)

	mirror := listItem{target: "s:1", session: "s", bridgePane: "%7", bridgeSock: "/tmp/b.sock"}
	m := tuiModel{windowMode: true, width: 200, visible: []listItem{mirror}}

	next, _ := m.handleKey(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	next, _ = next.(tuiModel).handleKey(tea.KeyPressMsg{Code: 'y'})
	got, ok := next.(tuiModel)
	if !ok {
		t.Fatalf("Update returned %T", next)
	}
	if got.statusMsg != "ctl says no" {
		t.Errorf("statusMsg = %q, want the ctl stub's stderr", got.statusMsg)
	}

	argv, err := os.ReadFile(stub + ".argv")
	if err != nil {
		t.Fatalf("ctl was never invoked: %v", err)
	}
	if want := "--sock=/tmp/b.sock kill-window %7"; strings.TrimSpace(string(argv)) != want {
		t.Errorf("ctl argv = %q, want %q", strings.TrimSpace(string(argv)), want)
	}
}

// The Remote section arrives from an ssh probe seconds after the query was
// typed, so a query matching only a remote session selects nothing at the time
// it is typed. When the probe's rows land, restoreCursor must re-seat the
// cursor whether it was left with no selection or on a header the rebuild moved
// under it, rather than clamping on bounds alone (#588).
func TestRestoreCursorReseatsFromEmptyOrHeader(t *testing.T) {
	// Before the probe: only the local session exists, and "other" matches none
	// of it, so nothing is selectable.
	m := tuiModel{allItems: []listItem{remoteFixture()[0]}, query: "other"}
	m = m.withFilter()
	m.cursor = m.firstSelectable(0)
	if m.cursor != -1 {
		t.Fatalf("cursor = %d before the probe, want no selection (-1)", m.cursor)
	}

	m.allItems = remoteFixture()
	m = m.withFilter().restoreCursor("")
	if !m.isSelectable(m.visible[m.cursor]) {
		t.Fatalf("cursor %d sits on an unselectable row %+v", m.cursor, m.visible[m.cursor])
	}
	if got := m.visible[m.cursor].remoteSess; got != "other" {
		t.Errorf("cursor landed on %q, want the matching remote row %q", got, "other")
	}

	// The header-under-cursor arm (#588): a rebuild can leave the cursor on a
	// non-selectable header index, which restoreCursor must also move off.
	m.cursor = 0
	if m.isSelectable(m.visible[m.cursor]) {
		t.Fatalf("fixture: index 0 should be an unselectable header, got %+v", m.visible[m.cursor])
	}
	m = m.restoreCursor("")
	if !m.isSelectable(m.visible[m.cursor]) {
		t.Fatalf("cursor %d sits on an unselectable row %+v", m.cursor, m.visible[m.cursor])
	}
	if got := m.visible[m.cursor].remoteSess; got != "other" {
		t.Errorf("cursor landed on %q, want the matching remote row %q", got, "other")
	}
}

// findVisible returns the index of the first row in m.visible matching pred,
// failing the test if none does.
func findVisible(t *testing.T, m tuiModel, pred func(listItem) bool) int {
	t.Helper()
	for i, it := range m.visible {
		if pred(it) {
			return i
		}
	}
	t.Fatalf("no matching row in visible: %+v", m.visible)
	return -1
}

// ^t toggles a mark on a resolvable Remote-section session row, and only
// that: a second press clears it.
func TestCtrlTTogglesMarkOnRemoteSessionRow(t *testing.T) {
	m := tuiModel{allItems: remoteFixture()}
	m = m.withFilter()
	m.cursor = findVisible(t, m, func(it listItem) bool {
		return it.remoteHost == "lab" && it.remoteSess == "mono"
	})
	target := m.visible[m.cursor].target

	next, _ := m.handleKey(wallKey("ctrl+t"))
	nm := next.(tuiModel)
	if !nm.marked[target] {
		t.Fatalf("first ^t did not mark %q: %v", target, nm.marked)
	}
	if !nm.isMarked(nm.visible[nm.cursor]) {
		t.Errorf("isMarked false for a row just marked")
	}

	next, _ = nm.handleKey(wallKey("ctrl+t"))
	nm2 := next.(tuiModel)
	if nm2.marked[target] {
		t.Fatalf("second ^t did not clear the mark: %v", nm2.marked)
	}
}

// Marking is a no-op — no entry in m.marked — on every row Enter itself
// can't act on, or that isn't a Remote session row at all.
func TestCtrlTNoOpOnInertRows(t *testing.T) {
	cases := []struct {
		name string
		item listItem
	}{
		{"host row", listItem{isRemoteRow: true, target: "remote:lab", remoteHost: "lab"}},
		{"local session", listItem{target: "tmux-og", searchText: "tmux-og"}},
		{"zoxide suggestion", listItem{target: "/git/alpha", createPath: "/git/alpha", createName: "alpha", searchText: "alpha"}},
		{"needs auth", listItem{isRemoteRow: true, target: "remote:lab:mono", remoteHost: "lab", remoteSess: "mono", remoteNeedsAuth: true}},
		{"host key changed", listItem{isRemoteRow: true, target: "remote:lab:mono", remoteHost: "lab", remoteSess: "mono", remoteInert: true}},
		{"tailscale check", listItem{isRemoteRow: true, target: "remote:lab:mono", remoteHost: "lab", remoteSess: "mono", remoteTailscaleCheck: true}},
		{"cached row of unreachable host", listItem{isRemoteRow: true, target: "remote:lab:mono", remoteHost: "lab", remoteSess: "mono", remoteUnreachable: true}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := tuiModel{allItems: []listItem{c.item}}
			m = m.withFilter()
			m.cursor = 0
			next, _ := m.handleKey(wallKey("ctrl+t"))
			nm := next.(tuiModel)
			if len(nm.marked) != 0 {
				t.Errorf("^t marked an inert row: %v", nm.marked)
			}
		})
	}
}

// A mark is keyed by item.target, so it must survive both a query that hides
// the marked row from m.visible, and the cached→live row replacement a
// remoteMsg performs once the probe answers (#631).
func TestMarkSurvivesFilterAndCachedLiveReplacement(t *testing.T) {
	useRemoteCache(t)
	seedRemoteCache(t, "lab", time.Now(), "mono")

	opts := map[string]string{"@remote_bridge_hosts": "lab"}
	m := tuiModel{
		sessionItems: []listItem{{target: "tmux-og", searchText: "tmux-og"}},
		remoteItems:  pendingRemoteItems(opts, nil),
	}
	m = m.recombine().withFilter()
	m.cursor = findVisible(t, m, func(it listItem) bool {
		return it.remoteHost == "lab" && it.remoteSess == "mono"
	})
	target := m.visible[m.cursor].target

	next, _ := m.handleKey(wallKey("ctrl+t"))
	m = next.(tuiModel)
	if !m.marked[target] {
		t.Fatalf("setup: mark did not take on cached row %q: %v", target, m.marked)
	}

	// A query that hides the marked row entirely — the mark must not depend
	// on the row being visible.
	m.query = "nomatch-xyz"
	m = m.withFilter()
	for _, it := range m.visible {
		if it.target == target {
			t.Fatalf("setup: query should have hidden %q from visible", target)
		}
	}
	if !m.marked[target] {
		t.Errorf("mark cleared merely by filtering the row out of view")
	}
	m.query = ""
	m = m.withFilter()

	// The probe answers: collectRemoteItems replaces the cached row with a
	// live one sharing the same target.
	probe := func(string) (remoteProbeResult, error) { return probeWithSessions("mono"), nil }
	resolved := collectRemoteItems(opts, nil, probe, noRestore)
	next, _ = m.Update(remoteMsg{items: resolved})
	nm, ok := next.(tuiModel)
	if !ok {
		t.Fatalf("Update did not return a tuiModel")
	}

	liveIdx := findVisible(t, nm, func(it listItem) bool {
		return it.remoteHost == "lab" && it.remoteSess == "mono"
	})
	live := nm.visible[liveIdx]
	if live.target != target {
		t.Fatalf("live row's target changed: got %q, want %q", live.target, target)
	}
	if !nm.isMarked(live) {
		t.Errorf("mark did not survive the cached→live swap")
	}
}

// openMarkedRemote starts the first marked session (list order) as the
// supervised attach and, once it succeeds, launches every other marked
// session through launchDetached — fired, not waited on.
//
// Marked in reverse of list order ("other" before "mono") deliberately: if
// markedRemoteItems returned marks in toggle order instead of m.allItems
// order, this would catch it — marking in list order wouldn't, since the two
// orders would coincide.
func TestOpenMarkedRemoteLaunchesAllButFirst(t *testing.T) {
	m := tuiModel{allItems: remoteFixture(), sessionItems: remoteFixture()[:1], remoteItems: remoteFixture()[1:]}
	m = m.withFilter()
	for _, target := range []string{"remote:lab:other", "remote:lab:mono"} {
		m.cursor = findVisible(t, m, func(it listItem) bool { return it.target == target })
		next, _ := m.handleKey(wallKey("ctrl+t"))
		m = next.(tuiModel)
	}
	marked := m.markedRemoteItems()
	if len(marked) != 2 {
		t.Fatalf("markedRemoteItems() = %d items, want 2: %+v", len(marked), marked)
	}
	if marked[0].target != "remote:lab:mono" || marked[1].target != "remote:lab:other" {
		t.Fatalf("markedRemoteItems() order = %q, %q — want list order (mono, other), not mark order (other, mono)",
			marked[0].target, marked[1].target)
	}

	type call struct{ host, sess string }
	var launched []call
	origLaunch := launchDetached
	launchDetached = func(_ map[string]string, host, sess string, _ bool) {
		launched = append(launched, call{host, sess})
	}
	t.Cleanup(func() { launchDetached = origLaunch })

	next, cmd := m.openMarkedRemote(marked)
	if cmd == nil {
		t.Fatal("expected a Cmd starting the attach")
	}
	nm := next.(tuiModel)
	if nm.attach == nil || nm.attach.host != marked[0].remoteHost || nm.attach.sess != marked[0].remoteSess {
		t.Fatalf("attach = %+v, want the first marked item %+v", nm.attach, marked[0])
	}

	next2, cmd2 := nm.finishAttach(attachResult{outcome: attachOK})
	if cmd2 == nil {
		t.Error("expected tea.Quit, got nil cmd")
	}
	nm2 := next2.(tuiModel)

	if len(launched) != len(marked)-1 {
		t.Fatalf("launch called %d times, want %d", len(launched), len(marked)-1)
	}
	for i, it := range marked[1:] {
		if launched[i] != (call{it.remoteHost, it.remoteSess}) {
			t.Errorf("launch()[%d] = %+v, want %+v", i, launched[i], it)
		}
	}
	if len(nm2.marked) != 0 {
		t.Errorf("marks not cleared after opening: %v", nm2.marked)
	}
}

// The real wiring — activateCurrent through the production openMarkedRemote
// — starts the first marked session as the supervised attach and defers the
// rest to it, ignoring the cursor's own row entirely once any mark exists.
// beginAttach never forks, so asserting on m.attach is enough here; the
// returned Cmd is never run.
func TestActivateCurrentOpensAllMarkedIgnoringCursorRow(t *testing.T) {
	m := tuiModel{allItems: remoteFixture(), sessionItems: remoteFixture()[:1], remoteItems: remoteFixture()[1:]}
	m = m.withFilter()
	for _, target := range []string{"remote:lab:mono", "remote:lab:other"} {
		m.cursor = findVisible(t, m, func(it listItem) bool { return it.target == target })
		next, _ := m.handleKey(wallKey("ctrl+t"))
		m = next.(tuiModel)
	}
	// Cursor sits on the unrelated local session row, not on either mark —
	// activateCurrent must still open the marks, not this row.
	m.cursor = findVisible(t, m, func(it listItem) bool { return it.target == "tmux-og" })

	next, cmd := m.activateCurrent()
	if cmd == nil {
		t.Fatal("expected a Cmd starting the attach")
	}
	nm, ok := next.(tuiModel)
	if !ok {
		t.Fatalf("activateCurrent did not return a tuiModel")
	}
	if nm.attach == nil || nm.attach.host != "lab" || nm.attach.sess != "mono" {
		t.Fatalf("attach = %+v, want lab/mono", nm.attach)
	}
	if len(nm.attach.rest) != 1 || nm.attach.rest[0].remoteHost != "lab" || nm.attach.rest[0].remoteSess != "other" {
		t.Fatalf("attach.rest = %+v, want [lab/other]", nm.attach.rest)
	}
	// Marks stay until the attach resolves — a cancel or failure must retry
	// all of them.
	if len(nm.marked) != 2 {
		t.Errorf("marks cleared before the attach resolved: %v", nm.marked)
	}
}

func TestPrintableKeyText(t *testing.T) {
	cases := []struct {
		key      string
		wantText string
		wantOK   bool
	}{
		{"a", "a", true},
		{"Z", "Z", true},
		{"7", "7", true},
		{"-", "-", true},
		{"space", " ", true}, // by name — see printableKeyText (#689)
		{" ", " ", true},
		{"enter", "", false},
		{"ctrl+a", "", false},
		{"left", "", false},
		{"f1", "", false},
		{"tab", "", false},
		{"", "", false},
	}
	for _, c := range cases {
		text, ok := printableKeyText(c.key)
		if ok != c.wantOK || text != c.wantText {
			t.Errorf("printableKeyText(%q) = (%q, %v), want (%q, %v)", c.key, text, ok, c.wantText, c.wantOK)
		}
	}
}

// killRemoteRow builds a Remote-section live session row for the ^x kill
// tests. display/plain are left minimal — nothing here renders the row.
func killRemoteRow(host, sess string) listItem {
	return listItem{
		isRemoteRow:          true,
		target:               "remote:" + host + ":" + sess,
		remoteHost:           host,
		remoteSess:           sess,
		remoteSessionID:      "$0",
		remoteSessionCreated: "1700000000",
		searchText:           host + "/" + sess + " " + host + " " + sess,
		plain:                sess,
	}
}

// fakeKillSSH shadows ssh on PATH with a script that records each invocation
// and exits code. Returns the sentinel path so a test can tell "no ssh ran"
// from "ssh ran".
func fakeKillSSH(t *testing.T, code int) string {
	t.Helper()
	dir := t.TempDir()
	sentinel := filepath.Join(dir, "ran")
	script := fmt.Sprintf("#!/bin/sh\nprintf ran >>%q\nexit %d\n", sentinel, code)
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return sentinel
}

// driveKill runs cmd (and every Cmd Update returns) until a killDoneMsg for
// this run lands, re-arming waitKillCmd after each killProgressMsg/killTickMsg
// the way bubbletea's own runtime would — mirrors the by-hand loop
// TestAttachUpdateNeverLaunchesSynchronously already does for attach.
func driveKill(t *testing.T, m tea.Model, cmd tea.Cmd) tuiModel {
	t.Helper()
	for {
		ch := runBatchAsync(cmd)
		msg := awaitAttachMsg(t, ch, 5*time.Second, func(msg tea.Msg) bool {
			switch msg.(type) {
			case killProgressMsg, killDoneMsg:
				return true
			default:
				return false
			}
		})
		m, cmd = m.Update(msg)
		if _, ok := msg.(killDoneMsg); ok {
			return m.(tuiModel)
		}
	}
}

// ^x on a Remote session row stages a y/N confirmation and kills nothing yet.
func TestCtrlXOnRemoteRowStagesConfirmation(t *testing.T) {
	useRemoteCache(t)
	sentinel := fakeKillSSH(t, 0)
	row := killRemoteRow("lab", "mono")
	m := tuiModel{width: 120, remoteItems: []listItem{row}}
	m = m.recombine().withFilter()

	next, cmd := m.handleKey(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	if cmd != nil {
		t.Fatalf("staging a kill must not run a cmd, got %v", cmd)
	}
	mm := next.(tuiModel)
	if len(mm.killConfirm) != 1 || mm.killConfirm[0].remoteSess != "mono" {
		t.Fatalf("killConfirm = %+v, want the mono row", mm.killConfirm)
	}
	if len(mm.remoteItems) != 1 {
		t.Errorf("staging must not remove the row yet: %+v", mm.remoteItems)
	}
	if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
		t.Error("staging a kill ran ssh")
	}
}

// Only y/Y proceeds; every other key cancels, so the destructive default is NO.
func TestRemoteKillConfirmDefaultIsNo(t *testing.T) {
	useRemoteCache(t)
	sentinel := fakeKillSSH(t, 0)
	stage := func() tuiModel {
		return tuiModel{killConfirm: []listItem{killRemoteRow("lab", "mono")}}
	}
	keys := []tea.KeyPressMsg{
		{Code: 'n'}, {Code: 'N'}, {Code: tea.KeyEscape}, {Code: tea.KeySpace},
		{Code: tea.KeyDown}, {Code: 'x', Mod: tea.ModCtrl},
	}
	for _, key := range keys {
		next, _ := stage().handleKey(key)
		mm := next.(tuiModel)
		if len(mm.killConfirm) != 0 {
			t.Errorf("key %q did not cancel the prompt", key.String())
		}
	}
	if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
		t.Error("a non-y key ran the kill")
	}
}

// y kills the remote session, forgets its row and cache entry, and clears its
// mark.
func TestRemoteKillConfirmYesKillsAndForgets(t *testing.T) {
	useRemoteCache(t)
	seedRemoteCache(t, "lab", time.Now(), "mono", "other")
	sentinel := fakeKillSSH(t, 0)
	mono := killRemoteRow("lab", "mono")
	other := killRemoteRow("lab", "other")
	m := tuiModel{
		width:       120,
		remoteItems: []listItem{mono, other},
		marked:      map[string]bool{mono.target: true},
		killConfirm: []listItem{mono},
	}
	m = m.recombine().withFilter()

	next, cmd := m.handleKey(tea.KeyPressMsg{Code: 'y'})
	mm := driveKill(t, next, cmd)
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("y did not run the kill: %v", err)
	}
	if len(mm.remoteItems) != 1 || mm.remoteItems[0].remoteSess != "other" {
		t.Errorf("remoteItems after kill = %+v, want only other", mm.remoteItems)
	}
	if mm.marked[mono.target] {
		t.Error("the killed row's mark survived")
	}
	c, ok := readRemoteSessionCache("lab")
	if !ok || strings.Join(c.Sessions, ",") != "other" {
		t.Errorf("cache after kill = %v (ok=%v), want other only", c.Sessions, ok)
	}
}

// A remote tmux that reports the session already absent still forgets the row.
func TestRemoteKillGoneForgetsRow(t *testing.T) {
	useRemoteCache(t)
	seedRemoteCache(t, "lab", time.Now(), "mono", "other")
	fakeKillSSH(t, 1)
	mono := killRemoteRow("lab", "mono")
	m := tuiModel{width: 120, remoteItems: []listItem{mono}, killConfirm: []listItem{mono}}
	m = m.recombine().withFilter()

	next, cmd := m.handleKey(tea.KeyPressMsg{Code: 'y'})
	mm := driveKill(t, next, cmd)
	if len(mm.remoteItems) != 0 {
		t.Errorf("a gone session kept its row: %+v", mm.remoteItems)
	}
	if !strings.Contains(mm.statusMsg, "already gone") {
		t.Errorf("statusMsg = %q, want an already-gone hint", mm.statusMsg)
	}
	if c, _ := readRemoteSessionCache("lab"); strings.Join(c.Sessions, ",") != "other" {
		t.Errorf("cache = %v, want other only", c.Sessions)
	}
}

// An unreachable host keeps its row and says so.
func TestRemoteKillUnreachableKeepsRow(t *testing.T) {
	useRemoteCache(t)
	seedRemoteCache(t, "lab", time.Now(), "mono", "other")
	fakeKillSSH(t, 255)
	mono := killRemoteRow("lab", "mono")
	m := tuiModel{width: 120, remoteItems: []listItem{mono}, killConfirm: []listItem{mono}}
	m = m.recombine().withFilter()

	next, cmd := m.handleKey(tea.KeyPressMsg{Code: 'y'})
	mm := driveKill(t, next, cmd)
	if len(mm.remoteItems) != 1 {
		t.Errorf("an unreachable host dropped its row: %+v", mm.remoteItems)
	}
	if !strings.Contains(mm.statusMsg, "unreachable") {
		t.Errorf("statusMsg = %q, want an unreachable hint", mm.statusMsg)
	}
	if c, _ := readRemoteSessionCache("lab"); strings.Join(c.Sessions, ",") != "mono,other" {
		t.Errorf("cache = %v, want it untouched", c.Sessions)
	}
}

// Two marked remote rows confirm once, naming the count, and y kills both.
func TestCtrlXWithMarksConfirmsOnce(t *testing.T) {
	useRemoteCache(t)
	seedRemoteCache(t, "lab", time.Now(), "mono", "other")
	sentinel := fakeKillSSH(t, 0)
	mono := killRemoteRow("lab", "mono")
	other := killRemoteRow("lab", "other")
	m := tuiModel{
		width:       120,
		remoteItems: []listItem{mono, other},
		marked:      map[string]bool{mono.target: true, other.target: true},
	}
	m = m.recombine().withFilter()
	for i, it := range m.visible {
		if it.target == mono.target {
			m.cursor = i
		}
	}

	next, _ := m.handleKey(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	mm := next.(tuiModel)
	if len(mm.killConfirm) != 2 {
		t.Fatalf("staged %d rows, want 2", len(mm.killConfirm))
	}
	if got := mm.renderHints(); !strings.Contains(got, "kill 2 remote sessions?") {
		t.Errorf("prompt = %q, want the count", got)
	}
	next2, cmd := mm.handleKey(tea.KeyPressMsg{Code: 'y'})
	final := driveKill(t, next2, cmd)
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("multi-kill did not run: %v", err)
	}
	if len(final.remoteItems) != 0 {
		t.Errorf("marked rows survived: %+v", final.remoteItems)
	}
}

// A marked restorable snapshot row has no live session to kill, so it is never
// staged; a marked live row beside it still is.
func TestMarkedRestoreRowNotStagedForKill(t *testing.T) {
	useRemoteCache(t)
	live := killRemoteRow("lab", "mono")
	restore := killRemoteRow("lab", "saved")
	restore.remoteRestore = true
	m := tuiModel{
		width:       120,
		remoteItems: []listItem{live, restore},
		marked:      map[string]bool{live.target: true, restore.target: true},
	}
	m = m.recombine().withFilter()
	for i, it := range m.visible {
		if it.target == live.target {
			m.cursor = i
		}
	}

	next, _ := m.handleKey(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	mm := next.(tuiModel)
	if len(mm.killConfirm) != 1 || mm.killConfirm[0].remoteSess != "mono" {
		t.Fatalf("killConfirm = %+v, want only the live mono row", mm.killConfirm)
	}
}

// ^x on a restorable row alone is a no-op: there is no remote session yet.
func TestCtrlXOnRestoreRowIsNoOp(t *testing.T) {
	restore := killRemoteRow("lab", "saved")
	restore.remoteRestore = true
	m := tuiModel{width: 120, remoteItems: []listItem{restore}}
	m = m.recombine().withFilter()

	next, cmd := m.handleKey(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	mm := next.(tuiModel)
	if cmd != nil || len(mm.killConfirm) != 0 {
		t.Errorf("ctrl+x on a restorable row staged %+v (cmd %v)", mm.killConfirm, cmd)
	}
}

// The inline confirmation is clipped to the popup width (via visibleWidth in
// fitVisibleWidth), however long the host/session names are.
func TestKillConfirmPromptFitsWidth(t *testing.T) {
	m := tuiModel{
		width:       40,
		killConfirm: []listItem{killRemoteRow("a-very-long-bridge-host", "a-very-long-session-name")},
	}
	got := m.renderHints()
	if w := visibleWidth(got); w > m.width {
		t.Errorf("prompt visible width = %d, want <= %d (%q)", w, m.width, got)
	}
	if !strings.Contains(got, "(y/N)") {
		t.Errorf("prompt = %q, want the (y/N) suffix", got)
	}
}

// A reachable host whose tmux could not be executed (126/127) keeps its row:
// the session was never proven absent.
func TestRemoteKillUnrunnableKeepsRow(t *testing.T) {
	useRemoteCache(t)
	seedRemoteCache(t, "lab", time.Now(), "mono", "other")
	fakeKillSSH(t, 127)
	mono := killRemoteRow("lab", "mono")
	m := tuiModel{width: 120, remoteItems: []listItem{mono}, killConfirm: []listItem{mono}}
	m = m.recombine().withFilter()

	next, cmd := m.handleKey(tea.KeyPressMsg{Code: 'y'})
	mm := driveKill(t, next, cmd)
	if len(mm.remoteItems) != 1 {
		t.Errorf("an unrunnable kill dropped the row: %+v", mm.remoteItems)
	}
	if !strings.Contains(mm.statusMsg, "could not run tmux") {
		t.Errorf("statusMsg = %q, want a could-not-run hint", mm.statusMsg)
	}
	if c, _ := readRemoteSessionCache("lab"); strings.Join(c.Sessions, ",") != "mono,other" {
		t.Errorf("cache = %v, want it untouched", c.Sessions)
	}
}

// The mirror belonging to a killed remote session is torn down through the
// stopBridgeDaemon owner, using the mirror's local session name.
func TestRemoteKillTearsDownMirror(t *testing.T) {
	useRemoteCache(t)
	fakeKillSSH(t, 0)
	mono := killRemoteRow("lab", "mono")
	m := tuiModel{
		width:       120,
		remoteItems: []listItem{mono},
		mirrors:     []bridgeMirror{{host: "lab", sess: "mono", target: "lab-mono"}},
		killConfirm: []listItem{mono},
	}
	m = m.recombine().withFilter()

	var got []string
	orig := stopBridgeDaemonFn
	stopBridgeDaemonFn = func(sess string) { got = append(got, sess) }
	t.Cleanup(func() { stopBridgeDaemonFn = orig })

	next, cmd := m.handleKey(tea.KeyPressMsg{Code: 'y'})
	mm := driveKill(t, next, cmd)
	if len(got) != 1 || got[0] != "lab-mono" {
		t.Fatalf("stopBridgeDaemonFn calls = %v, want [lab-mono]", got)
	}
	if len(mm.mirrors) != 0 {
		t.Errorf("mirror survived the kill: %+v", mm.mirrors)
	}
}

// The initial remote probe can land after a kill with a listing (and a cache
// write) that still names the dead session; remoteMsg must not revive it.
func TestKillForgetSurvivesLateRemoteMsg(t *testing.T) {
	useRemoteCache(t)
	seedRemoteCache(t, "lab", time.Now(), "mono", "other")
	fakeKillSSH(t, 0)
	mono := killRemoteRow("lab", "mono")
	other := killRemoteRow("lab", "other")
	m := tuiModel{width: 120, remoteItems: []listItem{mono, other}, killConfirm: []listItem{mono}}
	m = m.recombine().withFilter()

	next, cmd := m.handleKey(tea.KeyPressMsg{Code: 'y'})
	mm := driveKill(t, next, cmd)
	if len(mm.remoteItems) != 1 {
		t.Fatalf("kill left %d rows, want 1", len(mm.remoteItems))
	}

	// The in-flight probe's cache write lands with mono still listed...
	writeRemoteSessionCache("lab", []string{"mono", "other"}, time.Now())
	// ...and its remoteMsg arrives after the kill.
	next2, _ := mm.Update(remoteMsg{items: []listItem{mono, other}})
	final := next2.(tuiModel)
	if len(final.remoteItems) != 1 || final.remoteItems[0].remoteSess != "other" {
		t.Errorf("late remoteMsg revived the killed row: %+v", final.remoteItems)
	}
	if c, _ := readRemoteSessionCache("lab"); strings.Join(c.Sessions, ",") != "other" {
		t.Errorf("late probe's cache write survived: %v", c.Sessions)
	}
}

// A stale 1s-refresh snapshot (captured off-thread, before a kill's daemon
// teardown) must not revive the killed session's (mirrored) row (#754).
func TestRefreshForgetsKilledMirror(t *testing.T) {
	killed := bridgeMirror{host: "lab", sess: "mono", target: "lab-mono"}
	alive := bridgeMirror{host: "lab", sess: "other", target: "lab-other"}
	deadRow := killRemoteRow("lab", "mono")
	localRow := listItem{target: "local", session: "local"}
	m := tuiModel{
		width:       120,
		remoteItems: []listItem{deadRow},
		mirrors:     []bridgeMirror{killed},
		forgotten:   map[string]bool{forgottenRemoteKey("lab", "mono"): true},
	}
	m = m.recombine().withFilter()

	next, _ := m.Update(refreshMsg{
		items:   []listItem{localRow, deadRow},
		mirrors: []bridgeMirror{killed, alive},
	})
	mm := next.(tuiModel)
	if len(mm.mirrors) != 1 || mm.mirrors[0].sess != "other" {
		t.Errorf("refreshMsg revived a killed mirror: %+v", mm.mirrors)
	}
	if len(mm.sessionItems) != 1 || mm.sessionItems[0].target != "local" {
		t.Errorf("refreshMsg revived a killed remote row: %+v", mm.sessionItems)
	}
}

// remoteWinPickerWindows is the cached window set the window-mode tests share.
func remoteWinPickerWindows() []remoteWindow {
	return []remoteWindow{
		{Session: "api", SessionID: "$1", ID: "@3", Index: 1, Name: "server"},
		{Session: "api", SessionID: "$1", ID: "@4", Index: 2, Name: "logs"},
	}
}

// localWindowItems is a window-mode local list: one header and one window per
// group, keyed by session (or by agent state when stateGrouped).
func localWindowItems(stateGrouped bool) []listItem {
	if stateGrouped {
		return []listItem{
			{display: "No agent", isHeader: true, groupKey: "", searchText: "no agent"},
			{target: "dev:1", session: "dev", groupKey: "", searchText: "dev:1 scratchpad", plain: "scratchpad", display: "scratchpad"},
		}
	}
	return []listItem{
		{display: "dev", isHeader: true, groupKey: "dev", searchText: "dev"},
		{target: "dev:1", session: "dev", groupKey: "dev", searchText: "dev:1 scratchpad", plain: "scratchpad", display: "scratchpad"},
	}
}

func windowModeRemoteModel(t *testing.T, stateGrouped bool) tuiModel {
	t.Helper()
	useRemoteCache(t)
	writeRemoteWindowCache("lab", remoteWinPickerWindows(), time.Now())
	opts := map[string]string{"@remote_bridge_hosts": "lab"}
	m := newPickerModel(true, false, false, opts, "dark", localWindowItems(stateGrouped), "")
	m.stateGrouped = stateGrouped
	return m
}

func visibleTargets(m tuiModel) []string {
	var out []string
	for _, it := range m.visible {
		out = append(out, it.target)
	}
	return out
}

func TestWindowModeFirstPaintListsCachedRemoteWindows(t *testing.T) {
	m := windowModeRemoteModel(t, false)

	headerAt, hostAt, firstWin, localAt := -1, -1, -1, -1
	for i, it := range m.visible {
		switch {
		case it.isRemoteHeader:
			headerAt = i
		case it.remoteHost == "lab" && it.remoteSess == "":
			hostAt = i
		case it.remoteWindowID != "" && firstWin < 0:
			firstWin = i
		case it.target == "dev:1":
			localAt = i
		}
	}
	if localAt < 0 || headerAt < localAt || hostAt < headerAt || firstWin < hostAt {
		t.Fatalf("want local windows, then Remote header, host row, cached windows; got %v", visibleTargets(m))
	}
	if got := m.visible[m.cursor].target; got != "dev:1" {
		t.Errorf("cursor on %q, want the first local window", got)
	}
}

func TestWindowModeInitProbesRemoteWindows(t *testing.T) {
	m := windowModeRemoteModel(t, false)
	m.showPreview = false

	want := []listItem{{isRemoteRow: true, target: "remote:lab:api:@3", remoteHost: "lab", remoteSess: "api", remoteWindowID: "@3"}}
	orig := collectRemoteWindowItemsFn
	collectRemoteWindowItemsFn = func(map[string]string, map[string]bool, func(string) (remoteProbeResult, error)) []listItem {
		return want
	}
	t.Cleanup(func() { collectRemoteWindowItemsFn = orig })

	ch := runBatchAsync(m.Init())
	msg := awaitAttachMsg(t, ch, 5*time.Second, func(msg tea.Msg) bool {
		_, ok := msg.(remoteMsg)
		return ok
	})
	if got := msg.(remoteMsg).items; len(got) != 1 || got[0].target != want[0].target {
		t.Errorf("remoteMsg items = %+v, want the window collector's rows", got)
	}
}

func TestWindowModeRemoteMsgReplacesCachedRowsKeepsCursor(t *testing.T) {
	m := windowModeRemoteModel(t, false)
	m.cursor = findVisible(t, m, func(it listItem) bool { return it.target == "remote:lab:api:@4" })

	live := []remoteWindow{
		{Session: "api", SessionID: "$1", ID: "@4", Index: 2, Name: "logs"},
		{Session: "api", SessionID: "$1", ID: "@9", Index: 3, Name: "fresh"},
	}
	probe := func(string) (remoteProbeResult, error) { return probeWithWindows(remoteIdentity{}, live...), nil }
	resolved := collectRemoteWindowItems(m.tmuxOpts, nil, probe)

	next, _ := m.Update(remoteMsg{items: resolved})
	nm := next.(tuiModel)

	if got := nm.visible[nm.cursor].target; got != "remote:lab:api:@4" {
		t.Errorf("cursor moved to %q, want it kept on remote:lab:api:@4", got)
	}
	var liveRows, cachedGone int
	for _, it := range nm.visible {
		if it.remoteWindowID != "" && it.remoteLive {
			liveRows++
		}
		if it.target == "remote:lab:api:@3" {
			cachedGone++
		}
	}
	if liveRows != 2 || cachedGone != 0 {
		t.Errorf("live rows = %d, stale cached @3 rows = %d, want 2 and 0: %v", liveRows, cachedGone, visibleTargets(nm))
	}
}

func TestWindowModeQueryRoutesRemoteWindowsUnderRemoteHeader(t *testing.T) {
	for _, stateGrouped := range []bool{false, true} {
		t.Run(fmt.Sprintf("stateGrouped=%v", stateGrouped), func(t *testing.T) {
			m := windowModeRemoteModel(t, stateGrouped)

			m.query = "logs"
			got := m.withFilter().visible
			if len(got) != 3 || !got[0].isRemoteHeader || got[1].remoteHost != "lab" || got[1].remoteSess != "" ||
				!got[1].remoteContextOnly || got[2].remoteWindowID != "@4" {
				t.Fatalf("query logs: want Remote header, context host row, window @4; got %+v", got)
			}
			if got[2].plain != got[2].plainEnd || got[2].display != got[2].displayEnd {
				t.Errorf("last remote window should take the closing tree glyph: %q", got[2].plain)
			}
			for _, it := range got {
				if it.isHeader && !it.isRemoteHeader {
					t.Errorf("remote match grew a local group header: %+v", it)
				}
			}

			m.query = "scratchpad"
			got = m.withFilter().visible
			if len(got) != 2 || !got[0].isHeader || got[0].isRemoteHeader || got[1].target != "dev:1" {
				t.Fatalf("query scratchpad: want local header + window only; got %+v", got)
			}
		})
	}
}

func TestWindowModeStateGroupedLocalNoAgentMatchStaysUnderLocalHeader(t *testing.T) {
	m := windowModeRemoteModel(t, true)
	m.query = "dev"
	got := m.withFilter().visible
	if len(got) < 2 || got[0].isRemoteHeader || got[0].display != "No agent" || got[1].target != "dev:1" {
		t.Fatalf("local no-agent window must sit under the local \"\" header, got %+v", got)
	}
}

func TestWindowModePreviewCardNamesRemoteWindow(t *testing.T) {
	row := remoteWindowRowItem("lab", remoteWindow{Session: "api", ID: "@4", Index: 2, Name: "logs"}, "", "", "", false)
	m := tuiModel{width: 100, height: 40, ready: true, showPreview: true, theme: "dark", windowMode: true,
		visible: []listItem{row}}

	msg, ok := m.loadPreviewCmd()().(previewMsg)
	if !ok {
		t.Fatal("expected a previewMsg")
	}
	plain := stripANSI(msg.content)
	for _, want := range []string{"lab/api:2 logs", "og-remote-open"} {
		if !strings.Contains(plain, want) {
			t.Errorf("card %q lacks %q", plain, want)
		}
	}
}

func TestWindowModeRefreshKeepsRemoteItems(t *testing.T) {
	m := windowModeRemoteModel(t, false)
	before := len(m.remoteItems)
	if before == 0 {
		t.Fatal("setup: no remote items")
	}
	next, _ := m.Update(refreshMsg{items: localWindowItems(false)})
	if got := len(next.(tuiModel).remoteItems); got != before {
		t.Errorf("remoteItems = %d after refreshMsg, want %d untouched", got, before)
	}
}

// liveWindowKillModel is a window-mode model whose remote rows came from a
// probe in this popup (remoteLive), with both caches seeded to match: windows
// api @3/@4 (indexes 1/2) and web @7.
func liveWindowKillModel(t *testing.T, wins ...remoteWindow) tuiModel {
	t.Helper()
	useRemoteCache(t)
	seedRemoteCache(t, "lab", time.Now(), "api", "web")
	opts := map[string]string{"@remote_bridge_hosts": "lab"}
	m := newPickerModel(true, false, false, opts, "dark", localWindowItems(false), "")
	m.remoteItems = collectRemoteWindowItems(opts, nil, winProbe(probeWithWindows(remoteIdentity{}, wins...), nil))
	m = m.recombine().withFilter()
	return m
}

func killTestWindows() []remoteWindow {
	return []remoteWindow{
		{Session: "api", SessionID: "$1", ID: "@3", Index: 1, Name: "server", SessionCreated: "1700000000"},
		{Session: "api", SessionID: "$1", ID: "@4", Index: 2, Name: "logs", SessionCreated: "1700000000"},
		{Session: "web", SessionID: "$2", ID: "@7", Index: 1, Name: "vite", SessionCreated: "1700000001"},
	}
}

func cursorOnRemoteWindow(t *testing.T, m tuiModel, id string) tuiModel {
	t.Helper()
	m.cursor = findVisible(t, m, func(it listItem) bool { return it.remoteWindowID == id })
	return m
}

func remoteWindowIDs(items []listItem) string {
	var ids []string
	for _, it := range items {
		if it.remoteWindowID != "" {
			ids = append(ids, it.remoteWindowID)
		}
	}
	return strings.Join(ids, ",")
}

func cachedWindowIDs(t *testing.T, host string) string {
	t.Helper()
	c, _ := readRemoteWindowCache(host)
	var ids []string
	for _, w := range c.Windows {
		ids = append(ids, w.ID)
	}
	return strings.Join(ids, ",")
}

func cachedSessions(host string) string {
	c, _ := readRemoteSessionCache(host)
	return strings.Join(c.Sessions, ",")
}

func TestCtrlXOnLiveRemoteWindowStagesKillConfirm(t *testing.T) {
	sentinel := fakeKillSSH(t, 0)
	m := cursorOnRemoteWindow(t, liveWindowKillModel(t, killTestWindows()...), "@4")

	next, cmd := m.handleKey(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	if cmd != nil {
		t.Fatalf("staging a kill must not run a cmd, got %v", cmd)
	}
	mm := next.(tuiModel)
	mm.width = 120
	if len(mm.killConfirm) != 1 || mm.killConfirm[0].remoteWindowID != "@4" {
		t.Fatalf("killConfirm = %+v, want the @4 window row", mm.killConfirm)
	}
	if got := stripANSI(mm.renderHints()); !strings.Contains(got, "kill lab/api:2 logs on the remote?") || !strings.Contains(got, "(y/N)") {
		t.Errorf("hints = %q, want the window kill prompt", got)
	}
	if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
		t.Error("staging a kill ran ssh")
	}
}

func TestRemoteWindowKillConfirmDefaultIsNo(t *testing.T) {
	sentinel := fakeKillSSH(t, 0)
	m := cursorOnRemoteWindow(t, liveWindowKillModel(t, killTestWindows()...), "@4")
	m.killConfirm = []listItem{m.visible[m.cursor]}
	keys := []tea.KeyPressMsg{{Code: 'n'}, {Code: tea.KeyEscape}, {Code: tea.KeySpace}, {Code: 'x', Mod: tea.ModCtrl}}
	for _, key := range keys {
		next, cmd := m.handleKey(key)
		if cmd != nil || len(next.(tuiModel).killConfirm) != 0 {
			t.Errorf("key %q did not cancel the prompt", key.String())
		}
	}
	if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
		t.Error("a non-y key ran the kill")
	}
}

// A cached row's id may belong to a server that has since restarted, so ^x
// stages nothing until the probe confirms the row.
func TestCtrlXOnCachedRemoteWindowStagesNothing(t *testing.T) {
	sentinel := fakeKillSSH(t, 0)
	m := windowAttachModel(t, "unused")

	next, cmd := m.handleKey(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	mm := next.(tuiModel)
	if cmd != nil || len(mm.killConfirm) != 0 {
		t.Fatalf("staged a kill for a cached row: confirm=%+v cmd=%v", mm.killConfirm, cmd)
	}
	if !strings.Contains(mm.statusMsg, "lab/api:2") || !strings.Contains(mm.statusMsg, "cache") {
		t.Errorf("statusMsg = %q, want the row label and a cache hint", mm.statusMsg)
	}
	if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
		t.Error("^x on a cached row ran ssh")
	}
}

// killLiveWindow stages and confirms a kill of window id against a fake ssh
// exiting code, returning the model once the kill run has landed.
func killLiveWindow(t *testing.T, code int, id string, wins ...remoteWindow) tuiModel {
	t.Helper()
	fakeKillSSH(t, code)
	m := cursorOnRemoteWindow(t, liveWindowKillModel(t, wins...), id)
	m.killConfirm = []listItem{m.visible[m.cursor]}
	next, cmd := m.handleKey(tea.KeyPressMsg{Code: 'y'})
	return driveKill(t, next, cmd)
}

func TestRemoteWindowKillYesKillsAndForgets(t *testing.T) {
	mm := killLiveWindow(t, 0, "@4", killTestWindows()...)

	if got := remoteWindowIDs(mm.remoteItems); got != "@3,@7" {
		t.Errorf("remoteItems windows = %q, want @3,@7", got)
	}
	if got := cachedWindowIDs(t, "lab"); got != "@3,@7" {
		t.Errorf("window cache = %q, want @3,@7", got)
	}
	if !mm.forgotten[forgottenKey(listItem{remoteHost: "lab", remoteSess: "api", remoteWindowID: "@4"})] {
		t.Errorf("the killed window was not recorded as forgotten: %v", mm.forgotten)
	}
	if got := cachedSessions("lab"); got != "api,web" {
		t.Errorf("session cache = %q, want api,web (api still has @3)", got)
	}
}

func TestRemoteWindowKillGoneForgetsRow(t *testing.T) {
	mm := killLiveWindow(t, 1, "@4", killTestWindows()...)

	if got := remoteWindowIDs(mm.remoteItems); got != "@3,@7" {
		t.Errorf("remoteItems windows = %q, want @3,@7", got)
	}
	if !strings.Contains(mm.statusMsg, "lab/api:2 was already gone") {
		t.Errorf("statusMsg = %q, want an already-gone hint naming the window", mm.statusMsg)
	}
	if got := cachedWindowIDs(t, "lab"); got != "@3,@7" {
		t.Errorf("window cache = %q, want @3,@7", got)
	}
}

func TestRemoteWindowKillUnreachableKeepsRow(t *testing.T) {
	mm := killLiveWindow(t, 255, "@4", killTestWindows()...)

	if got := remoteWindowIDs(mm.remoteItems); got != "@3,@4,@7" {
		t.Errorf("remoteItems windows = %q, want all three", got)
	}
	if !strings.Contains(mm.statusMsg, "lab/api:2: unreachable") {
		t.Errorf("statusMsg = %q, want an unreachable hint naming the window", mm.statusMsg)
	}
	if got := cachedWindowIDs(t, "lab"); got != "@3,@4,@7" {
		t.Errorf("window cache = %q, want it untouched", got)
	}
}

func TestRemoteWindowKillLastWindowDropsSessionFromSessionCache(t *testing.T) {
	mm := killLiveWindow(t, 0, "@7", killTestWindows()...)

	if got := cachedSessions("lab"); got != "api" {
		t.Errorf("session cache = %q, want api only (web lost its last window)", got)
	}
	if got := remoteWindowIDs(mm.remoteItems); got != "@3,@4" {
		t.Errorf("remoteItems windows = %q, want @3,@4", got)
	}
}

// The probe lists (and caches) the window just before the kill lands; a late
// remoteMsg must neither revive it nor forget the session's other windows.
func TestRemoteWindowKillLateProbeDoesNotReviveOrForgetSession(t *testing.T) {
	mm := killLiveWindow(t, 0, "@4", killTestWindows()...)
	opts := map[string]string{"@remote_bridge_hosts": "lab"}
	late := collectRemoteWindowItems(opts, nil, winProbe(probeWithWindows(remoteIdentity{}, killTestWindows()...), nil))
	if got := cachedWindowIDs(t, "lab"); got != "@3,@4,@7" {
		t.Fatalf("setup: the late probe should have rewritten the cache, got %q", got)
	}

	next, _ := mm.Update(remoteMsg{items: late})
	mm = next.(tuiModel)
	if got := remoteWindowIDs(mm.remoteItems); got != "@3,@7" {
		t.Errorf("late remoteMsg revived the killed window: %q", got)
	}
	if got := cachedWindowIDs(t, "lab"); got != "@3,@7" {
		t.Errorf("window cache = %q, want the late write undone", got)
	}
	if got := cachedSessions("lab"); got != "api,web" {
		t.Errorf("session cache = %q, want api kept while its other windows live", got)
	}
}

// Killing a session from the session picker also clears its windows from the
// window cache, so the next window-picker first paint cannot resurrect them.
func TestRemoteSessionKillDropsSessionWindowsFromWindowCache(t *testing.T) {
	useRemoteCache(t)
	seedRemoteCache(t, "lab", time.Now(), "mono", "other")
	writeRemoteWindowCache("lab", []remoteWindow{
		{Session: "mono", SessionID: "$1", ID: "@1", Index: 1, Name: "a"},
		{Session: "other", SessionID: "$2", ID: "@2", Index: 1, Name: "b"},
	}, time.Now())
	fakeKillSSH(t, 0)
	mono := killRemoteRow("lab", "mono")
	m := tuiModel{width: 120, remoteItems: []listItem{mono}, killConfirm: []listItem{mono}}
	m = m.recombine().withFilter()

	next, cmd := m.handleKey(tea.KeyPressMsg{Code: 'y'})
	driveKill(t, next, cmd)
	if got := cachedWindowIDs(t, "lab"); got != "@2" {
		t.Errorf("window cache = %q, want only other's @2", got)
	}
}

func TestRenderHintsKillRemoteLabelOnRemoteSessionAndWindowRows(t *testing.T) {
	for name, row := range map[string]listItem{
		"session": {remoteHost: "lab", remoteSess: "api"},
		"window":  {remoteHost: "lab", remoteSess: "api", remoteWindowID: "@4"},
	} {
		m := tuiModel{width: 200, visible: []listItem{row}}
		if got := stripANSI(m.renderHints()); !strings.Contains(got, "^x:kill remote") {
			t.Errorf("%s row hints = %q, want ^x:kill remote", name, got)
		}
	}
}

// Mirror-window and remote-window kills share one y/N mechanism: both stage in
// killConfirm, render through renderKillConfirm, and default to No.
func TestMirrorAndRemoteWindowKillShareOneConfirm(t *testing.T) {
	remote := cursorOnRemoteWindow(t, liveWindowKillModel(t, killTestWindows()...), "@4")
	mirror := listItem{target: "s:1", session: "s", bridgePane: "%7", bridgeSock: "/tmp/b.sock"}
	for name, item := range map[string]listItem{"remote window": remote.visible[remote.cursor], "mirror window": mirror} {
		m := remote
		m.killConfirm = []listItem{item}
		m.width = 120
		if got := stripANSI(m.renderHints()); got != stripANSI(m.renderKillConfirm()) || !strings.Contains(got, "(y/N)") {
			t.Errorf("%s: hints = %q, want renderKillConfirm's prompt", name, got)
		}
		next, cmd := m.handleKey(tea.KeyPressMsg{Code: 'n'})
		if cmd != nil || len(next.(tuiModel).killConfirm) != 0 {
			t.Errorf("%s: n must cancel", name)
		}
	}
}

func ctrlX(t *testing.T, m tuiModel) tuiModel {
	t.Helper()
	next, cmd := m.handleKey(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	if cmd != nil {
		t.Fatalf("staging a kill must not run a cmd, got %v", cmd)
	}
	return next.(tuiModel)
}

func cursorOn(t *testing.T, m tuiModel, target string) tuiModel {
	t.Helper()
	for i, it := range m.visible {
		if it.target == target {
			m.cursor = i
			return m
		}
	}
	t.Fatalf("no visible row %q", target)
	return m
}

// A session row without a probe id (cached, or the probe not answered yet)
// must refuse: the name is never a kill target.
func TestCtrlXRefusesRemoteSessionWithoutID(t *testing.T) {
	useRemoteCache(t)
	row := killRemoteRow("lab", "mono")
	row.remoteSessionID = ""
	m := tuiModel{width: 120, remoteItems: []listItem{row}}
	mm := ctrlX(t, cursorOn(t, m.recombine().withFilter(), row.target))
	if len(mm.killConfirm) != 0 {
		t.Fatalf("staged a kill without an id: %+v", mm.killConfirm)
	}
	if !strings.Contains(mm.statusMsg, "lab/mono") || !strings.Contains(mm.statusMsg, "wait for the probe") {
		t.Errorf("statusMsg = %q, want the row label and a wait hint", mm.statusMsg)
	}
}

func TestCtrlXStagesRemoteSessionWithID(t *testing.T) {
	useRemoteCache(t)
	row := killRemoteRow("lab", "mono")
	row.remoteSessionID = "$3"
	m := tuiModel{width: 120, remoteItems: []listItem{row}}
	mm := ctrlX(t, cursorOn(t, m.recombine().withFilter(), row.target))
	if len(mm.killConfirm) != 1 || mm.killConfirm[0].remoteSessionID != "$3" {
		t.Fatalf("killConfirm = %+v, want the mono row with $3", mm.killConfirm)
	}
}

// One id-less mark refuses the whole batch, and the cursor row (which has an
// id) is not substituted for it.
func TestCtrlXRefusesMarksWhenAnyLacksID(t *testing.T) {
	useRemoteCache(t)
	mono := killRemoteRow("lab", "mono")
	other := killRemoteRow("lab", "other")
	other.remoteSessionID = ""
	m := tuiModel{
		width:       120,
		remoteItems: []listItem{mono, other},
		marked:      map[string]bool{other.target: true},
	}
	mm := ctrlX(t, cursorOn(t, m.recombine().withFilter(), mono.target))
	if len(mm.killConfirm) != 0 {
		t.Fatalf("staged %+v, want nothing", mm.killConfirm)
	}
	if !strings.Contains(mm.statusMsg, "lab/other") || !strings.Contains(mm.statusMsg, "wait for the probe") {
		t.Errorf("statusMsg = %q, want the id-less row's label and a wait hint", mm.statusMsg)
	}
}

// A mirror row has no probe row of its own; it takes the id from its host row.
func TestCtrlXOnMirrorRowUsesHostRowID(t *testing.T) {
	useRemoteCache(t)
	for _, tc := range []struct {
		name    string
		ids     map[string]string
		created map[string]string
		want    string
	}{
		{"id known", map[string]string{"build": "$5"}, map[string]string{"build": "1700000000"}, "$5"},
		{"id known, created missing", map[string]string{"build": "$5"}, nil, ""},
		{"id unknown", nil, nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := scopeModel()
			m.remoteItems[1].remoteHostSessionIDs = tc.ids
			m.remoteItems[1].remoteHostSessionCreated = tc.created
			m.scope = hostScope{kind: scopeAll}
			m = m.recombine().withFilter()
			m.cursor = findVisible(t, m, func(it listItem) bool { return it.remoteMirrorTarget != "" })

			mm := ctrlX(t, m)
			if tc.want == "" {
				if len(mm.killConfirm) != 0 {
					t.Fatalf("staged %+v, want nothing", mm.killConfirm)
				}
				return
			}
			if len(mm.killConfirm) != 1 || mm.killConfirm[0].remoteSessionID != tc.want {
				t.Fatalf("killConfirm = %+v, want the mirror row with %s", mm.killConfirm, tc.want)
			}
		})
	}
}

// An unmirrored session under the host scope's divider keeps every action the
// tree row had: ^x stages the confirmed kill with its own probe id, ^t marks it.
func TestHostScopeUnmirroredRowKeepsKillAndMark(t *testing.T) {
	useRemoteCache(t)
	m := scopeModel()
	m.remoteItems[2].remoteSessionID = "$7"
	m.remoteItems[2].remoteSessionCreated = "1700000007"
	m.scope = hostScope{kind: scopeHost, host: "alpha"}
	m = m.recombine().withFilter()
	m.cursor = findVisible(t, m, func(it listItem) bool { return it.remoteSess == "live" })

	mm := ctrlX(t, m)
	if len(mm.killConfirm) != 1 || mm.killConfirm[0].remoteSessionID != "$7" || mm.killConfirm[0].remoteSessionCreated != "1700000007" {
		t.Fatalf("killConfirm = %+v, want the live row with its probe id", mm.killConfirm)
	}

	next, _ := m.handleKey(wallKey("ctrl+t"))
	if nm := next.(tuiModel); !nm.marked["remote:alpha:live"] {
		t.Fatalf("^t did not mark the row: %v", nm.marked)
	}
}

// Enter on an unmirrored session under the divider attaches that session.
func TestHostScopeUnmirroredRowEnterAttaches(t *testing.T) {
	useRemoteCache(t)
	m := scopeModel()
	m.scope = hostScope{kind: scopeHost, host: "alpha"}
	m = m.recombine().withFilter()
	m.cursor = findVisible(t, m, func(it listItem) bool { return it.remoteSess == "live" })
	next, cmd := m.activateCurrent()
	if cmd == nil {
		t.Fatal("expected a Cmd starting the attach")
	}
	if nm := next.(tuiModel); nm.attach == nil || nm.attach.host != "alpha" || nm.attach.sess != "live" {
		t.Fatalf("attach = %+v, want alpha/live", nm.attach)
	}
}

func TestRemoteKillFailureNoID(t *testing.T) {
	if got := remoteKillFailure("kill lab/mono", errRemoteKillNoID); !strings.Contains(got, "no live session id") {
		t.Errorf("got %q, want the no-id wording", got)
	}
}

// Under ^a with no active agent in any window, every window row is filtered
// out and only the pinned column-label row survives — unselectable. The cursor
// must land on no row, not on the column-label row (#911).
func TestAgentOnlyNoAgentsSelectsNoRow(t *testing.T) {
	items := renderWindowItemsWith(mixedWindows(), nil, map[string]string{}, nil, "dark", 120, false)
	m := newPickerModel(true, false, false, map[string]string{}, "dark", items, "")
	m = m.toggleAgentOnly()
	if len(m.visible) == 0 || !m.visible[0].isColumnHeader {
		t.Fatalf("expected the pinned column-label row to survive ^a: %+v", m.visible)
	}
	if m.isSelectable(m.visible[0]) {
		t.Fatalf("column-label row must stay unselectable: %+v", m.visible[0])
	}
	if m.cursor >= 0 && m.cursor < len(m.visible) {
		t.Errorf("cursor %d lands on %q, want no selection", m.cursor, m.visible[m.cursor].target)
	}
	if got := m.currentTarget(); got != "" {
		t.Errorf("currentTarget = %q, want empty while nothing is selectable", got)
	}
}

// left/right expand and collapse an unreachable host's cached children in the
// list, leaving h/l to the query. The cursor rides the host row across both.
func TestRemoteCollapseArrowKeys(t *testing.T) {
	m, _ := unreachableCollapseModel(t)
	m.cursor = findVisible(t, m, func(it listItem) bool {
		return it.remoteHost == "down" && it.remoteSess == ""
	})

	next, _ := m.handleKey(wallKey("right"))
	m = next.(tuiModel)
	for _, sess := range []string{"a", "b", "c"} {
		findVisible(t, m, func(it listItem) bool {
			return it.remoteHost == "down" && it.remoteSess == sess
		})
	}
	if got := m.visible[m.cursor].target; got != "remote:down" {
		t.Fatalf("cursor target after right = %q, want remote:down", got)
	}

	before := len(m.visible)
	next, _ = m.handleKey(wallKey("right"))
	m = next.(tuiModel)
	if len(m.visible) != before {
		t.Fatalf("second right changed visible: %d -> %d", before, len(m.visible))
	}

	// left from a cached child collapses and moves the cursor to the host row.
	m.cursor = findVisible(t, m, func(it listItem) bool {
		return it.remoteHost == "down" && it.remoteSess == "a"
	})
	next, _ = m.handleKey(wallKey("left"))
	m = next.(tuiModel)
	for _, it := range m.visible {
		if it.remoteHost == "down" && it.remoteSess != "" {
			t.Fatalf("cached child %q visible after left", it.remoteSess)
		}
	}
	if got := m.visible[m.cursor].target; got != "remote:down" {
		t.Fatalf("cursor target after left = %q, want remote:down", got)
	}

	// left from the expanded host row collapses it too.
	m.cursor = findVisible(t, m, func(it listItem) bool {
		return it.remoteHost == "down" && it.remoteSess == ""
	})
	next, _ = m.handleKey(wallKey("right"))
	m = next.(tuiModel)
	next, _ = m.handleKey(wallKey("left"))
	m = next.(tuiModel)
	for _, it := range m.visible {
		if it.remoteHost == "down" && it.remoteSess != "" {
			t.Fatalf("cached child visible after left on host row: %q", it.remoteSess)
		}
	}

	// h and l are ordinary query text, never expand/collapse.
	m.query = ""
	next, _ = m.handleKey(wallKey("h"))
	m = next.(tuiModel)
	if m.query != "h" {
		t.Fatalf("h produced query %q, want h", m.query)
	}
	next, _ = m.handleKey(wallKey("l"))
	m = next.(tuiModel)
	if m.query != "hl" {
		t.Fatalf("l produced query %q, want hl", m.query)
	}
}

// A cached child selected on first paint must not be lost when the probe
// answers and collapses it behind its unreachable host row (#1399): the
// cursor rides the host row rather than falling back to the top of the list.
func TestRemoteMsgKeepsCursorOnCollapsedChildHostRow(t *testing.T) {
	useRemoteCache(t)
	seedRemoteCache(t, "down", time.Now(), "a", "b", "c")
	opts := map[string]string{"@remote_bridge_hosts": "down live"}
	m := newPickerModel(false, false, false, opts, "dark", nil, "")
	m = m.restoreCursor("remote:down:a")
	if m.currentTarget() != "remote:down:a" {
		t.Fatalf("setup: cursor not on the first-paint cached child: %q", m.currentTarget())
	}

	probe := func(host string) (remoteProbeResult, error) {
		if host == "live" {
			return probeWithSessions("s"), nil
		}
		return remoteProbeResult{}, errors.New("down")
	}
	next, _ := m.Update(remoteMsg{items: collectRemoteItems(opts, nil, probe, noRestore)})
	nm := next.(tuiModel)

	if got := nm.currentTarget(); got != "remote:down" {
		t.Fatalf("cursor target = %q, want remote:down (the collapsed child's host row)", got)
	}
	if nm.cursor < 0 || nm.cursor >= len(nm.visible) || !nm.visible[nm.cursor].remoteCollapsed {
		t.Errorf("cursor row is not the collapsed host row: %+v", nm.visible)
	}
	for _, it := range nm.visible {
		if it.remoteHost == "down" && it.remoteSess != "" {
			t.Errorf("cached child %q visible after the probe collapsed it", it.remoteSess)
		}
	}
}

// When the host row the cursor would fall back to is only tree context for a
// matching sibling — remoteContextOnly, hence unselectable — restoreCursor
// must skip it and land on a selectable row instead, so Enter never acts on a
// host row the query did not match (#1399).
func TestRestoreCursorSkipsContextOnlyHostRow(t *testing.T) {
	opts := map[string]string{"@remote_bridge_hosts": "lab"}
	m := tuiModel{
		tmuxOpts: opts,
		remoteItems: []listItem{
			remoteHeaderItem(opts),
			liveHostRow(opts, "lab"),
			remoteSessionRowItem("lab", "web", "", "", "", false),
			remoteSessionRowItem("lab", "web2", "", "", "", false),
		},
		query: "web",
	}
	m = m.recombine().withFilter()
	m.cursor = findVisible(t, m, func(it listItem) bool { return it.target == "remote:lab:web" })

	// The probe forgets "web": its row drops out of remoteItems, leaving only
	// web2, and the lab host row is re-inserted by the filter as context-only.
	var kept []listItem
	for _, it := range m.remoteItems {
		if it.remoteSess == "web" {
			continue
		}
		kept = append(kept, it)
	}
	m.remoteItems = kept
	m = m.recombine().withFilter()
	m = m.restoreCursor("remote:lab:web")

	if m.cursor < 0 {
		t.Fatalf("cursor = %d, want a selection", m.cursor)
	}
	if !m.isSelectable(m.visible[m.cursor]) {
		t.Fatalf("cursor %d landed on an unselectable row: %+v", m.cursor, m.visible[m.cursor])
	}
}

// A collapsed child row that is gone from visible must fall back to the host
// named by its still-present m.remoteItems row — the authoritative remoteHost —
// not the longest visible target prefix. With hosts "foo" and "foo:bar" both
// visible/selectable, longest-prefix wrongly prefers "remote:foo:bar" for a
// window row whose real host is "foo" (#1399).
func TestRestoreCursorPrefersRowsAuthoritativeHost(t *testing.T) {
	opts := map[string]string{"@remote_bridge_hosts": "foo foo:bar"}
	keep := remoteWindowRowItem("foo", remoteWindow{Session: "bar", ID: "@3", Index: 1, Name: "w"}, "", "", "", false)
	if keep.target != "remote:foo:bar:@3" {
		t.Fatalf("setup: window row target = %q, want remote:foo:bar:@3", keep.target)
	}
	m := tuiModel{
		tmuxOpts:    opts,
		remoteItems: []listItem{keep},
		visible: []listItem{
			remoteHostRowForState(opts, "foo", remoteProbeOK, "", true),
			remoteHostRowForState(opts, "foo:bar", remoteProbeOK, "", true),
		},
	}
	m = m.restoreCursor(keep.target)

	if m.cursor < 0 || m.cursor >= len(m.visible) {
		t.Fatalf("cursor = %d, out of range", m.cursor)
	}
	if got := m.visible[m.cursor].remoteHost; got != "foo" {
		t.Fatalf("cursor landed on host %q, want foo (the kept row's authoritative host)", got)
	}
	if got := m.currentTarget(); got != "remote:foo" {
		t.Fatalf("cursor target = %q, want remote:foo", got)
	}
}
