package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
)

// superLauncher is a fake og-remote-open that records a run in marker; none
// of these tests drives an attach Cmd, so a marker means a stray launch.
func superLauncher(t *testing.T) (bin, marker string) {
	t.Helper()
	marker = filepath.Join(t.TempDir(), "RAN")
	return fakeLauncher(t, "touch "+marker), marker
}

func assertNotRan(t *testing.T, marker string) {
	t.Helper()
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the launcher ran: no ssh/launch was expected")
	}
}

func superSessions(names ...string) []listItem {
	items := []listItem{{display: "hdr", plain: "hdr", isColumnHeader: true}}
	for _, n := range names {
		items = append(items, listItem{target: n, session: n, searchText: n})
	}
	return items
}

func stubSuperHost(t *testing.T, name string) {
	t.Helper()
	orig := localHostnameFn
	localHostnameFn = func() (string, error) { return name, nil }
	t.Cleanup(func() { localHostnameFn = orig })
}

func stubDispatchConfig(t *testing.T, fn func() superConfig) {
	t.Helper()
	orig := dispatchConfigFn
	dispatchConfigFn = fn
	t.Cleanup(func() { dispatchConfigFn = orig })
}

// superModel is a session-mode model with the super row resolved from opts.
func superModel(t *testing.T, opts map[string]string, items []listItem) tuiModel {
	t.Helper()
	useRemoteCache(t)
	stubSuperHost(t, "home")
	m := newPickerModel(false, false, false, opts, "dark", items, "")
	m.attachSup = &attachSupervisor{}
	return m
}

func superOpts(host, sess string, extra ...string) map[string]string {
	opts := map[string]string{superHostOpt: host, superSessionOpt: sess}
	for i := 0; i+1 < len(extra); i += 2 {
		opts[extra[i]] = extra[i+1]
	}
	return opts
}

func moveToSuper(t *testing.T, m tuiModel) tuiModel {
	t.Helper()
	m.cursor = findVisible(t, m, func(it listItem) bool { return it.isSuper })
	return m
}

func keyText(s string) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: rune(s[0]), Text: s}
}

func TestSuperRowFirstAfterColumnHeader(t *testing.T) {
	m := superModel(t, superOpts("lab", "sup"), superSessions("a", "b"))
	if !m.visible[0].isColumnHeader || !m.visible[1].isSuper {
		t.Fatalf("visible[0:2] = %+v, want column header then super", m.visible[:2])
	}
	if got := m.visible[1].plain; got != "★ super  …  lab/sup" {
		t.Errorf("plain = %q", got)
	}
	// A fresh open lands on the first session, not on an ssh.
	if got := m.currentTarget(); got != "a" {
		t.Errorf("default cursor = %q, want the first session", got)
	}
	if r := m.visible[1]; r.remoteHost != "" || r.remoteSess != "" || r.isRemoteRow || r.session != "" {
		t.Errorf("super row leaks remote/session identity: %+v", r)
	}
}

func TestSuperRowFirstInHostScope(t *testing.T) {
	m := superModel(t, superOpts("lab", "sup", "@remote_bridge_hosts", "lab"), superSessions("a"))
	m.scope = hostScope{kind: scopeHost, host: "lab"}
	m = m.recombine().withFilter()
	if len(m.visible) == 0 || !m.visible[0].isSuper {
		t.Fatalf("host scope visible = %+v, want the super row first", m.visible)
	}
}

func TestSuperRowAbsentWhenNotConfigured(t *testing.T) {
	stubDispatchConfig(t, func() superConfig {
		t.Fatal("dispatch-config must not be read at construction")
		return superConfig{}
	})
	m := superModel(t, map[string]string{}, superSessions("a"))
	for _, it := range m.visible {
		if it.isSuper {
			t.Fatal("unconfigured model shows a super row")
		}
	}
	for name, cfg := range map[string]superConfig{
		"nothing":         {},
		"host only":       {host: "lab"},
		"empty host sess": {session: ""},
	} {
		next, _ := m.Update(superMsg{cfg: cfg})
		for _, it := range next.(tuiModel).visible {
			if it.isSuper {
				t.Errorf("%s: super row shown", name)
			}
		}
	}
}

func TestSuperMsgAddsRowFromDispatchConfig(t *testing.T) {
	m := superModel(t, map[string]string{}, superSessions("a"))
	next, _ := m.Update(superMsg{cfg: superConfig{host: "lab", session: "sup"}})
	got := next.(tuiModel)
	if got.super == nil || *got.super != (superTarget{host: "lab", sess: "sup"}) {
		t.Fatalf("super = %+v", got.super)
	}
	if !got.visible[1].isSuper {
		t.Errorf("visible = %+v", got.visible)
	}
}

func TestResolveSuperOptionWinsPerField(t *testing.T) {
	cfg := superConfig{host: "cfg-host", session: "cfg-sess"}
	cases := []struct {
		name string
		opts map[string]string
		want superTarget
	}{
		{"config only", nil, superTarget{"cfg-host", "cfg-sess"}},
		{"host option", map[string]string{superHostOpt: "opt-host"}, superTarget{"opt-host", "cfg-sess"}},
		{"session option", map[string]string{superSessionOpt: "opt-sess"}, superTarget{"cfg-host", "opt-sess"}},
		{"both", superOpts("opt-host", "opt-sess"), superTarget{"opt-host", "opt-sess"}},
	}
	for _, c := range cases {
		got, ok := resolveSuper(c.opts, cfg)
		if !ok || got != c.want {
			t.Errorf("%s: got %+v %v, want %+v", c.name, got, ok, c.want)
		}
	}
	if _, ok := resolveSuper(map[string]string{superHostOpt: "h"}, superConfig{}); ok {
		t.Error("no session name must mean no row")
	}
}

func TestInitReadsDispatchConfigAsyncOnlyWhenOptionMissing(t *testing.T) {
	calls := 0
	stubDispatchConfig(t, func() superConfig {
		calls++
		return superConfig{host: "lab", session: "sup"}
	})
	batchLen := func(m tuiModel) int {
		batch, ok := m.Init()().(tea.BatchMsg)
		if !ok {
			t.Fatal("Init is not a batch")
		}
		return len(batch)
	}
	full := superModel(t, superOpts("lab", "sup"), superSessions("a"))
	partial := superModel(t, map[string]string{superSessionOpt: "sup"}, superSessions("a"))
	wallFull := newPickerModel(false, false, true, superOpts("lab", "sup"), "dark", superSessions("a"), "")
	wallPartial := newPickerModel(false, false, true, map[string]string{}, "dark", superSessions("a"), "")
	if calls != 0 {
		t.Fatalf("construction called dispatch-config %d times", calls)
	}
	if got := batchLen(partial) - batchLen(full); got != 1 {
		t.Errorf("a missing option adds %d cmds, want 1", got)
	}
	if got := batchLen(wallPartial) - batchLen(wallFull); got != 0 {
		t.Errorf("a --wall launch adds %d cmds, want 0 (it reads no dispatch-config)", got)
	}
	msg := superCmd()()
	sm, ok := msg.(superMsg)
	if !ok || sm.cfg.session != "sup" || calls != 1 {
		t.Fatalf("superCmd -> %+v (calls %d)", msg, calls)
	}
}

func writeDispatchConfig(t *testing.T, body string) {
	t.Helper()
	dir := t.TempDir()
	if body != "" {
		if err := os.WriteFile(filepath.Join(dir, "dispatch-config"), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
}

func TestReadDispatchConfig(t *testing.T) {
	cases := []struct {
		name, body string
		want       superConfig
	}{
		{"missing binary", "", superConfig{}},
		{"non-zero", "echo '{\"superAgent\":{\"homeHost\":\"lab\",\"sessionName\":\"s\"}}'; exit 1", superConfig{}},
		{"bad json", "echo nope", superConfig{}},
		{"null superAgent", "echo '{\"superAgent\":null}'", superConfig{}},
		{"absent superAgent", "echo '{}'", superConfig{}},
		{"configured", "echo '{\"superAgent\":{\"homeHost\":\"lab\",\"sessionName\":\"s\"}}'", superConfig{host: "lab", session: "s"}},
	}
	for _, c := range cases {
		writeDispatchConfig(t, c.body)
		if got := readDispatchConfig(); got != c.want {
			t.Errorf("%s: got %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestSuperTargetLocal(t *testing.T) {
	stubSuperHost(t, "Home.example.net")
	cases := map[string]bool{"": true, "local": true, "home": true, "HOME.lan": true, "lab": false}
	for host, want := range cases {
		if got := (superTarget{host: host, sess: "s"}).local(); got != want {
			t.Errorf("local(%q) = %v, want %v", host, got, want)
		}
	}
}

func TestSuperLiveness(t *testing.T) {
	useRemoteCache(t)
	stubSuperHost(t, "home")
	now := time.Now()
	remote := superTarget{host: "lab", sess: "sup"}
	mirror := []bridgeMirror{{host: "lab", sess: "sup", target: "lab-sup"}}

	if got := superLiveness(remote, nil, nil, now); got != superUnknown {
		t.Errorf("no cache = %v, want unknown", got)
	}
	if got := superLiveness(remote, nil, mirror, now); got != superLiveYes {
		t.Errorf("mirror with no cache = %v, want live", got)
	}
	seedRemoteCache(t, "lab", now, "other")
	if got := superLiveness(remote, nil, nil, now); got != superAbsent {
		t.Errorf("fresh cache without it = %v, want absent", got)
	}
	seedRemoteCache(t, "lab", now, "other", "sup")
	if got := superLiveness(remote, nil, nil, now); got != superLiveYes {
		t.Errorf("fresh cache with it = %v, want live", got)
	}
	seedRemoteCache(t, "lab", now.Add(-time.Hour), "other")
	if got := superLiveness(remote, nil, nil, now); got != superUnknown {
		t.Errorf("stale cache = %v, want unknown", got)
	}

	local := superTarget{host: "local", sess: "sup"}
	if got := superLiveness(local, superSessions("a"), nil, now); got != superAbsent {
		t.Errorf("local without the session = %v, want absent", got)
	}
	if got := superLiveness(local, superSessions("a", "sup"), nil, now); got != superLiveYes {
		t.Errorf("local with the session = %v, want live", got)
	}
}

func TestSuperOpenLocalSwitches(t *testing.T) {
	var switched []string
	orig := switchClient
	switchClient = func(target string) error { switched = append(switched, target); return nil }
	t.Cleanup(func() { switchClient = orig })

	m := moveToSuper(t, superModel(t, superOpts("local", "sup"), superSessions("a", "sup")))
	next, cmd := m.activateCurrent()
	if !slices.Equal(switched, []string{"=sup"}) || cmd == nil || next.(tuiModel).attach != nil {
		t.Fatalf("switched = %v, cmd = %v", switched, cmd)
	}
	if _, quit := cmd().(tea.QuitMsg); !quit {
		t.Error("expected tea.Quit")
	}
}

func TestSuperOpenRemoteUsesLauncher(t *testing.T) {
	bin, _ := superLauncher(t)
	seed := superOpts("lab", "sup", "@remote_open_bin", bin)
	m := moveToSuper(t, superModel(t, seed, superSessions("a")))
	seedRemoteCache(t, "lab", time.Now(), "sup")
	m = m.refreshSuperState(false)
	next, cmd := m.activateCurrent()
	got := next.(tuiModel)
	if cmd == nil || got.attach == nil || !got.attach.super {
		t.Fatalf("no super attach: cmd=%v attach=%+v", cmd, got.attach)
	}
	spec := got.attach.run.spec
	if spec.bin != bin || spec.host != "lab" || spec.sess != "sup" || spec.newDir != "" {
		t.Errorf("spec = %+v", spec)
	}
}

func TestSuperOpenRemoteUnknownStillOpens(t *testing.T) {
	bin, _ := superLauncher(t)
	m := moveToSuper(t, superModel(t, superOpts("lab", "sup", "@remote_open_bin", bin), superSessions("a")))
	if m.superState != superUnknown {
		t.Fatalf("setup: state = %v", m.superState)
	}
	next, _ := m.activateCurrent()
	if next.(tuiModel).attach == nil {
		t.Fatal("unknown liveness must still attempt the open")
	}
}

func TestSuperOpenRemoteHonoursHostGuards(t *testing.T) {
	bin, marker := superLauncher(t)
	m := moveToSuper(t, superModel(t, superOpts("lab", "sup", "@remote_open_bin", bin), superSessions("a")))
	m.remoteItems = []listItem{{isRemoteRow: true, target: "remote:lab", remoteHost: "lab", remoteInert: true}}
	next, cmd := m.activateCurrent()
	got := next.(tuiModel)
	if cmd != nil || got.attach != nil || !strings.Contains(got.statusMsg, "host key changed for lab") {
		t.Fatalf("inert host: cmd=%v attach=%v status=%q", cmd, got.attach, got.statusMsg)
	}
	m.remoteItems = []listItem{{isRemoteRow: true, target: "remote:lab", remoteHost: "lab", remoteTailscaleCheck: true}}
	next, _ = m.activateCurrent()
	if got := next.(tuiModel); got.attach != nil || !strings.Contains(got.statusMsg, "tailscale check required for lab") {
		t.Fatalf("tailscale check: attach=%v status=%q", got.attach, got.statusMsg)
	}
	m.remoteItems = []listItem{{isRemoteRow: true, target: "remote:lab", remoteHost: "lab", remoteNeedsAuth: true}}
	next, cmd = m.activateCurrent()
	if next.(tuiModel).attach != nil || cmd == nil {
		t.Fatal("needs-auth must hand the terminal to og-remote-auth, not attach")
	}
	assertNotRan(t, marker)
}

func TestSuperOfferLocalAbsent(t *testing.T) {
	m := moveToSuper(t, superModel(t, superOpts("local", "sup"), superSessions("a")))
	next, cmd := m.activateCurrent()
	got := next.(tuiModel)
	if cmd != nil || got.superOffer == nil || got.superOffer.sess != "sup" {
		t.Fatalf("offer = %+v cmd = %v", got.superOffer, cmd)
	}
	got.width = 100
	if hint := got.renderHints(); !strings.Contains(hint, "super session sup is gone on local — create it?") || !strings.Contains(hint, "(y/N)") {
		t.Errorf("hint = %q", hint)
	}
}

func TestSuperOfferRemoteFromFreshCacheNeverLaunches(t *testing.T) {
	bin, marker := superLauncher(t)
	m := moveToSuper(t, superModel(t, superOpts("lab", "sup", "@remote_open_bin", bin), superSessions("a")))
	seedRemoteCache(t, "lab", time.Now(), "other")
	m = m.refreshSuperState(false)
	next, cmd := m.activateCurrent()
	got := next.(tuiModel)
	if cmd != nil || got.attach != nil || got.superOffer == nil {
		t.Fatalf("known-absent: offer=%v attach=%v cmd=%v", got.superOffer, got.attach, cmd)
	}
	assertNotRan(t, marker)
}

func TestSuperOfferAfterLauncherGone(t *testing.T) {
	bin, _ := superLauncher(t)
	m := moveToSuper(t, superModel(t, superOpts("lab", "sup", "@remote_open_bin", bin), superSessions("a")))
	seedRemoteCache(t, "lab", time.Now(), "sup", "other")
	next, _ := m.activateCurrent()
	m = next.(tuiModel)
	next, _ = m.finishAttach(attachResult{outcome: attachFailed, msg: "x", gone: true})
	got := next.(tuiModel)
	if got.superOffer == nil || got.statusMsg != "" {
		t.Fatalf("offer = %v status = %q", got.superOffer, got.statusMsg)
	}
	if got.superState != superAbsent {
		t.Errorf("state = %v, want absent", got.superState)
	}
	if c, _ := readRemoteSessionCache("lab"); slices.Contains(c.Sessions, "sup") {
		t.Errorf("gone session left in the cache: %v", c.Sessions)
	}
}

func TestSuperOfferLocalYCreatesAndOtherKeyCancels(t *testing.T) {
	var created [][2]string
	orig := createSession
	createSession = func(name, path string) error { created = append(created, [2]string{name, path}); return nil }
	t.Cleanup(func() { createSession = orig })
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}

	m := moveToSuper(t, superModel(t, superOpts("local", "sup"), superSessions("a")))
	staged, _ := m.activateCurrent()

	for _, k := range []tea.KeyPressMsg{keyText("n"), {Code: tea.KeyEscape}, {Code: tea.KeySpace, Text: " "}, keyText("a")} {
		next, cmd := staged.Update(k)
		if got := next.(tuiModel); got.superOffer != nil || cmd != nil {
			t.Fatalf("key %q did not cancel: offer=%v", k.String(), got.superOffer)
		}
	}
	if len(created) != 0 {
		t.Fatalf("cancel created %v", created)
	}

	next, cmd := staged.Update(keyText("y"))
	if cmd == nil || next.(tuiModel).superOffer != nil {
		t.Fatal("y did not act")
	}
	if _, quit := cmd().(tea.QuitMsg); !quit {
		t.Error("expected tea.Quit")
	}
	if len(created) != 1 || created[0] != [2]string{"sup", home} {
		t.Errorf("created = %v, want sup at $HOME", created)
	}
}

func TestSuperOfferRemoteYBuildsNewDirEnv(t *testing.T) {
	bin, _ := superLauncher(t)
	m := moveToSuper(t, superModel(t, superOpts("lab", "sup", "@remote_open_bin", bin), superSessions("a")))
	seedRemoteCache(t, "lab", time.Now(), "other")
	m = m.refreshSuperState(false)
	staged, _ := m.activateCurrent()
	next, cmd := staged.Update(keyText("Y"))
	got := next.(tuiModel)
	if cmd == nil || got.attach == nil {
		t.Fatal("Y did not start the create attach")
	}
	spec := got.attach.run.spec
	if spec.host != "lab" || spec.sess != "sup" || spec.newDir != "~" {
		t.Fatalf("spec = %+v", spec)
	}
	if env := buildAttachCmd(spec, attachKillGrace).Env; !slices.Contains(env, "OG_REMOTE_NEW_DIR=~") {
		t.Errorf("env lacks OG_REMOTE_NEW_DIR=~: %v", env)
	}
	// A "gone" answer to a create attempt must not re-offer in a loop.
	again, _ := got.finishAttach(attachResult{outcome: attachFailed, msg: "x", gone: true})
	if again.(tuiModel).superOffer != nil {
		t.Error("create attempt re-offered")
	}
}

func TestSuperCursorStaysOnSessionAcrossRebuilds(t *testing.T) {
	m := superModel(t, superOpts("local", "sup"), superSessions("a", "b"))
	m.cursor = findVisible(t, m, func(it listItem) bool { return it.target == "b" })

	next, _ := m.Update(superMsg{cfg: superConfig{host: "local", session: "sup"}})
	if got := next.(tuiModel).currentTarget(); got != "b" {
		t.Errorf("after superMsg cursor = %q", got)
	}
	m = m.recombine().withFilter()
	m = m.restoreCursor("b")
	if got := m.currentTarget(); got != "b" {
		t.Errorf("after rebuild cursor = %q", got)
	}

	// The row appearing above the cursor must not shift the selection.
	bare := superModel(t, map[string]string{}, superSessions("a", "b"))
	bare.cursor = findVisible(t, bare, func(it listItem) bool { return it.target == "b" })
	next, _ = bare.Update(superMsg{cfg: superConfig{host: "local", session: "sup"}})
	if got := next.(tuiModel).currentTarget(); got != "b" {
		t.Errorf("row inserted above moved the cursor to %q", got)
	}
}

func TestSuperQueryLeavesHostTreeIntact(t *testing.T) {
	remote := func(m tuiModel) tuiModel {
		m.remoteItems = remoteFixture()[1:]
		m.query = "lab"
		return m.recombine().withFilter()
	}
	with := remote(superModel(t, superOpts("lab", "sup"), superSessions("tmux-og")))
	without := remote(superModel(t, map[string]string{}, superSessions("tmux-og")))

	tree := func(m tuiModel) []string {
		var out []string
		for _, it := range m.visible {
			if it.remoteHost != "" || it.isRemoteHeader {
				out = append(out, it.target+"|"+it.plain)
			}
		}
		return out
	}
	if got, want := tree(with), tree(without); !slices.Equal(got, want) || len(got) == 0 {
		t.Fatalf("host tree changed:\n got %v\nwant %v", got, want)
	}
	found := slices.ContainsFunc(with.visible, func(it listItem) bool { return it.isSuper })
	if !found {
		t.Error("a query matching the super row's host hides the row")
	}

	with.query = "super"
	with = with.withFilter()
	if len(with.visible) != 1 || !with.visible[0].isSuper {
		t.Errorf("query super -> %+v", with.visible)
	}
}

func TestSuperCtrlXIsNoOp(t *testing.T) {
	m := moveToSuper(t, superModel(t, superOpts("lab", "sup"), superSessions("a")))
	next, cmd := m.Update(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	got := next.(tuiModel)
	if cmd != nil || len(got.killConfirm) != 0 || got.statusMsg != "" || got.currentTarget() != m.currentTarget() {
		t.Fatalf("^x acted on the super row: cmd=%v killConfirm=%v status=%q", cmd, got.killConfirm, got.statusMsg)
	}
	next, cmd = m.Update(tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl})
	if cmd != nil || len(next.(tuiModel).marked) != 0 {
		t.Fatal("^t marked the super row")
	}
}

func TestSuperRowNeverBecomesWallTile(t *testing.T) {
	useRemoteCache(t)
	stubSuperHost(t, "home")
	m := newPickerModel(false, false, true, superOpts("local", "sup"), "dark", superSessions("a", "sup"), "")
	m.width, m.height = 120, 40
	m.mode = modeList
	m = m.recombine().withFilter()
	if !slices.ContainsFunc(m.visible, func(it listItem) bool { return it.isSuper }) {
		t.Fatal("setup: list mode has no super row")
	}
	m.mode = modeWall
	m = m.snapWall()
	for _, i := range m.tileItems() {
		if m.visible[i].isSuper {
			t.Fatal("super row is a wall tile")
		}
	}
	if len(m.tileItems()) != 2 {
		t.Errorf("tiles = %d, want the two real sessions", len(m.tileItems()))
	}
}

func TestSuperPreviewNeverCapturesSuperTarget(t *testing.T) {
	orig := previewCapture
	previewCapture = func(target string) ([]byte, error) {
		t.Errorf("previewCapture(%q) must not run for the super row", target)
		return nil, nil
	}
	t.Cleanup(func() { previewCapture = orig })

	for name, opts := range map[string]map[string]string{
		"remote":       superOpts("lab", "sup"),
		"local absent": superOpts("local", "sup"),
	} {
		m := moveToSuper(t, superModel(t, opts, superSessions("a")))
		m.showPreview = true
		cmd := m.loadPreviewCmd()
		if cmd == nil {
			t.Fatalf("%s: no preview cmd", name)
		}
		msg, ok := cmd().(previewMsg)
		if !ok || msg.target != m.currentTarget() || !strings.Contains(msg.content, "sup") {
			t.Errorf("%s: preview = %+v", name, msg)
		}
	}
}

func TestSuperRowStateSurvivesNarrowList(t *testing.T) {
	for _, w := range []int{30, 80} {
		m := superModel(t, superOpts("a-very-long-host.example.net", "long-super-session-name"), superSessions("a"))
		m.width, m.height = w, 12
		var row string
		for l := range strings.SplitSeq(m.renderList(), "\n") {
			if visibleWidth(l) > w {
				t.Errorf("w=%d: line %q is %d cols", w, stripANSI(l), visibleWidth(l))
			}
			if strings.Contains(l, "super") {
				row = stripANSI(l)
			}
		}
		if !strings.Contains(row, "…") {
			t.Errorf("w=%d: state word cut from %q", w, row)
		}
	}
}

func TestResolveSuperHostValidation(t *testing.T) {
	for _, h := range []string{"-oProxyCommand=x", "a b", "-lab", "lab;x", "a\nb"} {
		if _, ok := resolveSuper(superOpts(h, "s"), superConfig{}); ok {
			t.Errorf("host %q accepted", h)
		}
	}
	for _, h := range []string{"", "local", "lab", "lab.example.net", "me@lab-1"} {
		if _, ok := resolveSuper(superOpts(h, "s"), superConfig{host: "lab"}); !ok {
			t.Errorf("host %q rejected", h)
		}
	}
}

func TestSuperRowYieldsToEqualScoringSession(t *testing.T) {
	m := superModel(t, superOpts("lab", "sup"), superSessions("supabase"))
	for _, r := range "sup" {
		next, _ := m.Update(keyText(string(r)))
		m = next.(tuiModel)
	}
	for _, it := range m.visible {
		if it.isHeader || it.isColumnHeader {
			continue
		}
		if it.isSuper {
			t.Fatalf("super row ranked before supabase: %+v", m.visible)
		}
		break
	}
}
