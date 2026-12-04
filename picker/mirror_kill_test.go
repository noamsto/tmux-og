package main

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// hostScopeMirrorModel is scopeModel scoped to alpha, with the host probe's ids
// for its mirrored "build" session. Never ^x a mirror row without ids here: the
// non-mirror fallback is a real tmux kill-session.
func hostScopeMirrorModel(t *testing.T, ids, created map[string]string) tuiModel {
	t.Helper()
	// A regression that fell through to the local kill-session must hit no live server.
	t.Setenv("TMUX", "")
	t.Setenv("TMUX_TMPDIR", t.TempDir())
	useRemoteCache(t)
	m := scopeModel()
	m.width = 200
	m.remoteItems[1].remoteHostSessionIDs = ids
	m.remoteItems[1].remoteHostSessionCreated = created
	m.scope = hostScope{kind: scopeHost, host: "alpha"}
	return cursorOn(t, m.recombine().withFilter(), "alpha-build")
}

func buildProbe() (map[string]string, map[string]string) {
	return map[string]string{"build": "$5"}, map[string]string{"build": "1700000000"}
}

func TestHostScopeCtrlXOnMirrorStagesRemoteKill(t *testing.T) {
	ids, created := buildProbe()
	mm := ctrlX(t, hostScopeMirrorModel(t, ids, created))
	if len(mm.killConfirm) != 1 {
		t.Fatalf("killConfirm = %+v, want one row", mm.killConfirm)
	}
	got := mm.killConfirm[0]
	if got.remoteHost != "alpha" || got.remoteSess != "build" || got.remoteSessionID != "$5" || got.remoteSessionCreated != "1700000000" {
		t.Fatalf("staged %+v, want alpha/build $5 1700000000", got)
	}
	if !strings.Contains(mm.renderHints(), "kill alpha/build on the remote?") {
		t.Errorf("prompt = %q", mm.renderHints())
	}
	y, cmd := mm.handleKey(tea.KeyPressMsg{Code: 'y'})
	ym := y.(tuiModel)
	if cmd == nil || ym.killRun == nil || len(ym.killRun.targets) != 1 || ym.killRun.targets[0].remoteSessionID != "$5" {
		t.Fatalf("y did not start the remote kill: %+v", ym.killRun)
	}
}

func TestHostScopeMirrorKillCancelKeys(t *testing.T) {
	ids, created := buildProbe()
	for _, k := range []tea.KeyPressMsg{{Code: 'n'}, {Code: tea.KeyEscape}, {Code: 'x'}, {Code: ' '}} {
		mm := ctrlX(t, hostScopeMirrorModel(t, ids, created))
		next, _ := mm.handleKey(k)
		nm := next.(tuiModel)
		if nm.killRun != nil || len(nm.killConfirm) != 0 {
			t.Errorf("key %v: killRun=%v confirm=%v, want cancelled", k, nm.killRun, nm.killConfirm)
		}
	}
}

func TestHostScopeMirrorKillRefusesWithoutProbeID(t *testing.T) {
	ids, _ := buildProbe()
	for name, c := range map[string]struct{ ids, created map[string]string }{
		"no id":      {nil, nil},
		"no created": {ids, nil},
	} {
		t.Run(name, func(t *testing.T) {
			mm := ctrlX(t, hostScopeMirrorModel(t, c.ids, c.created))
			if len(mm.killConfirm) != 0 || mm.killRun != nil {
				t.Fatalf("staged %+v", mm.killConfirm)
			}
			if !strings.Contains(mm.statusMsg, "alpha/build") || !strings.Contains(mm.statusMsg, "no live session id") {
				t.Errorf("statusMsg = %q", mm.statusMsg)
			}
		})
	}
}

func TestHostScopeMirrorKillMarkedBatch(t *testing.T) {
	ids, created := buildProbe()
	m := hostScopeMirrorModel(t, ids, created)
	m.remoteItems[2].remoteSessionID = "$7"
	m.remoteItems[2].remoteSessionCreated = "1700000007"
	m = m.recombine().withFilter()
	for _, target := range []string{"alpha-build", "remote:alpha:live"} {
		m = cursorOn(t, m, target)
		next, _ := m.handleKey(tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl})
		m = next.(tuiModel)
	}
	if !m.marked["alpha-build"] {
		t.Fatalf("^t did not mark the mirror row: %v", m.marked)
	}
	if !strings.Contains(m.renderHints(), "open 1") {
		t.Errorf("footer should count only Enter-openable marks: %q", m.renderHints())
	}
	mm := ctrlX(t, m)
	if len(mm.killConfirm) != 2 {
		t.Fatalf("killConfirm = %+v, want mirror + remote row", mm.killConfirm)
	}

	// One row missing its id refuses the whole batch.
	m.remoteItems[1].remoteHostSessionIDs = nil
	bad := ctrlX(t, m.recombine().withFilter())
	if len(bad.killConfirm) != 0 || !strings.Contains(bad.statusMsg, "no live session id") {
		t.Fatalf("batch not refused: %+v %q", bad.killConfirm, bad.statusMsg)
	}
}

func TestMirrorKillTargetOnlyInHostSessionScope(t *testing.T) {
	ids, created := buildProbe()
	m := hostScopeMirrorModel(t, ids, created)
	row := listItem{target: "alpha-build", bridgeHost: "alpha"}
	if _, ok := m.mirrorKillTarget(row); !ok {
		t.Fatal("host scope: mirror row should map to a remote kill")
	}
	for name, mod := range map[string]func(*tuiModel){
		"local":      func(m *tuiModel) { m.scope = hostScope{} },
		"all":        func(m *tuiModel) { m.scope = hostScope{kind: scopeAll} },
		"window":     func(m *tuiModel) { m.windowMode = true },
		"other host": func(m *tuiModel) { m.scope.host = "beta" },
		"emit":       func(m *tuiModel) { m.emitPath = "/tmp/x" },
	} {
		mc := m
		mod(&mc)
		if _, ok := mc.mirrorKillTarget(row); ok {
			t.Errorf("%s: mirror row must keep its local kill", name)
		}
	}
	if _, ok := m.mirrorKillTarget(listItem{target: "work"}); ok {
		t.Error("non-mirror local row must keep its local kill")
	}
}

func TestHostScopeMirrorFooterSaysKillRemote(t *testing.T) {
	ids, created := buildProbe()
	if h := hostScopeMirrorModel(t, ids, created).renderHints(); !strings.Contains(h, "kill remote") {
		t.Errorf("footer = %q, want ^x:kill remote", h)
	}
}

func TestTabDropsMirrorMarks(t *testing.T) {
	ids, created := buildProbe()
	m := hostScopeMirrorModel(t, ids, created)
	m.marked = map[string]bool{"alpha-build": true, "remote:alpha:live": true}
	next, _ := m.handleKey(tea.KeyPressMsg{Code: tea.KeyTab})
	nm := next.(tuiModel)
	if nm.marked["alpha-build"] || !nm.marked["remote:alpha:live"] {
		t.Fatalf("marks after Tab = %v, want only the remote row kept", nm.marked)
	}
}
