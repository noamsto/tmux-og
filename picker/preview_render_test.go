package main

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func previewTestModel(width, height int, items ...listItem) tuiModel {
	if len(items) == 0 {
		items = []listItem{{target: "tmux-og", session: "tmux-og"}}
	}
	m := newPickerModel(false, false, false, map[string]string{}, "dark", items, "")
	m.showPreview = true
	m.width = width
	m.height = height
	m.cursor = m.firstSelectable(0)
	return m
}

func assertPreviewFits(t *testing.T, raw string, width, height int) []string {
	t.Helper()
	plain := stripANSI(raw)
	lines := strings.Split(plain, "\n")
	if height > 0 && len(lines) > height {
		t.Errorf("preview has %d lines, want <= %d:\n%s", len(lines), height, plain)
	}
	for i, l := range lines {
		if vw := visibleWidth(l); width > 0 && vw > width {
			t.Errorf("line %d visibleWidth %d > %d: %q", i, vw, width, l)
		}
	}
	return lines
}

func TestPreviewRenderWindowNameMatchesAnotherSession(t *testing.T) {
	const width = 90
	c := sessionCard{
		name:        "dispatcher",
		path:        "/home/user/work/dispatcher-unique-path",
		attached:    1,
		paneContent: "agent booting...\nwaiting on remote tool",
		windows: []cardWindow{
			{
				w: windowData{
					session:    "dispatcher",
					index:      1,
					name:       "tmux-og",
					active:     true,
					procs:      []string{"agy"},
					bridgeWin:  true,
					bridgeHost: "halo",
					bridgeName: "dispatcher",
				},
				activity: 1000,
			},
		},
	}

	raw := renderSessionCard(c, nil, "dark", width, 18, 1060)
	lines := assertPreviewFits(t, raw, width, 18)
	plain := strings.Join(lines, "\n")

	if strings.Contains(plain, c.path) || strings.Contains(plain, "dispatcher-unique-path") {
		t.Fatalf("header must not repeat c.path: %q", plain)
	}
	for _, want := range []string{"dispatcher", "1 window", "halo", "1 attached"} {
		if !strings.Contains(lines[0], want) {
			t.Errorf("header line %q missing %q", lines[0], want)
		}
	}

	hdrIdx := slices.IndexFunc(lines, func(l string) bool {
		return strings.Contains(l, "Window") && strings.Contains(l, "Running")
	})
	if hdrIdx < 0 || hdrIdx+1 >= len(lines) {
		t.Fatalf("missing labelled column header above window row:\n%s", plain)
	}
	hdrLine := lines[hdrIdx]
	rowLine := lines[hdrIdx+1]
	for _, col := range []string{"Window", "Running", "Remote", "Act"} {
		if !strings.Contains(hdrLine, col) {
			t.Errorf("column header %q missing %q", hdrLine, col)
		}
	}
	for _, cell := range []string{"tmux-og", "🛸", "agy", "dispatcher", "1m"} {
		if !strings.Contains(rowLine, cell) {
			t.Errorf("window row %q missing %q", rowLine, cell)
		}
	}

	colStart := func(line, sub string) int {
		idx := strings.Index(line, sub)
		if idx < 0 {
			t.Fatalf("substring %q not found in %q", sub, line)
		}
		return visibleWidth(line[:idx])
	}
	if a, b := colStart(hdrLine, "Window"), colStart(rowLine, "tmux-og"); a != b {
		t.Errorf("Window column misaligned: header=%d row=%d (%q vs %q)", a, b, hdrLine, rowLine)
	}
	if a, b := colStart(hdrLine, "Running"), colStart(rowLine, "🛸"); a != b {
		t.Errorf("Running column misaligned: header=%d row=%d (%q vs %q)", a, b, hdrLine, rowLine)
	}
	if a, b := colStart(hdrLine, "Remote"), colStart(rowLine, "dispatcher"); a != b {
		t.Errorf("Remote column misaligned: header=%d row=%d (%q vs %q)", a, b, hdrLine, rowLine)
	}

	for _, want := range []string{"Active pane (1: tmux-og)", "agent booting...", "waiting on remote tool"} {
		if !strings.Contains(plain, want) {
			t.Errorf("active pane section missing %q:\n%s", want, plain)
		}
	}
}

func TestPreviewRenderScalesTo30And60TerminalRows(t *testing.T) {
	m30 := previewTestModel(100, 30)
	m60 := previewTestModel(100, 60)
	h30, h60 := m30.previewHeight(), m60.previewHeight()
	if h30 != 12 || h60 != 27 {
		t.Fatalf("unexpected previewHeight() for 100x30 / 100x60: got %d / %d, want 12 / 27", h30, h60)
	}

	captureLines := make([]string, 40)
	for i := range captureLines {
		captureLines[i] = "capture-line-" + strconv.Itoa(i+1)
	}
	captureLines[39] = "capture-line-40 $ ready"

	c := sessionCard{
		name:        "tmux-og",
		path:        "/home/user/git/tmux-og",
		attached:    1,
		gitBranch:   "feat/preview",
		gitDirty:    "2 changed",
		paneContent: strings.Join(captureLines, "\n"),
		windows: []cardWindow{
			{
				w:        windowData{session: "tmux-og", index: 1, name: "editor", active: true, procs: []string{"nvim"}, branch: "feat/preview", agent: agentCounts{processing: 1}},
				activity: 1050,
			},
			{
				w:        windowData{session: "tmux-og", index: 2, name: "agent", procs: []string{"claude"}, branch: "feat/preview", agent: agentCounts{idle: 1}},
				activity: 1000,
			},
			{
				w:        windowData{session: "tmux-og", index: 3, name: "shell", procs: []string{"zsh"}, branch: "main"},
				activity: 900,
			},
		},
	}

	raw30 := renderSessionCard(c, m30.tmuxOpts, m30.theme, m30.previewWidth(), h30, 1060)
	lines30 := assertPreviewFits(t, raw30, m30.previewWidth(), h30)
	if len(lines30) != h30 {
		t.Fatalf("30-row preview rendered %d lines, want %d:\n%s", len(lines30), h30, strings.Join(lines30, "\n"))
	}
	plain30 := strings.Join(lines30, "\n")
	for _, want := range []string{
		"tmux-og", "3 windows", "local", "1 attached", "⎇ feat/preview 2 changed", "1 working · 1 idle",
		"Window", "Running", "Branch", "Act",
		"editor", "agent", "shell",
		"Active pane (1: editor)", "capture-line-40 $ ready",
	} {
		if !strings.Contains(plain30, want) {
			t.Errorf("30-row preview missing %q:\n%s", want, plain30)
		}
	}
	if strings.Contains(plain30, "capture-line-1\n") {
		t.Errorf("30-row preview should show tail of capture, not oldest line:\n%s", plain30)
	}

	raw60 := renderSessionCard(c, m60.tmuxOpts, m60.theme, m60.previewWidth(), h60, 1060)
	lines60 := assertPreviewFits(t, raw60, m60.previewWidth(), h60)
	if len(lines60) != h60 {
		t.Fatalf("60-row preview rendered %d lines, want %d:\n%s", len(lines60), h60, strings.Join(lines60, "\n"))
	}
	plain60 := strings.Join(lines60, "\n")
	if !strings.Contains(plain60, "capture-line-40 $ ready") {
		t.Errorf("60-row preview missing last capture line:\n%s", plain60)
	}

	countPaneLines := func(lines []string) int {
		idx := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, "Active pane") })
		if idx < 0 {
			return 0
		}
		return len(lines) - idx - 1
	}
	pane30, pane60 := countPaneLines(lines30), countPaneLines(lines60)
	if pane60 <= pane30+10 {
		t.Errorf("60-row preview should show significantly more pane lines than 30-row: pane60=%d pane30=%d", pane60, pane30)
	}
}

func TestPreviewRenderLocalSessionFallbacks(t *testing.T) {
	cases := []struct {
		name     string
		card     sessionCard
		fallback string
	}{
		{
			name: "paneErr true",
			card: sessionCard{
				name:    "proj",
				paneErr: true,
				windows: []cardWindow{
					cardWin(1, "editor", func(w *windowData) { w.active = true }),
					cardWin(2, "logs", nil),
				},
			},
			fallback: "(pane capture unavailable)",
		},
		{
			name: "empty paneContent",
			card: sessionCard{
				name:        "proj",
				paneContent: "   \n\x1b[32m  \x1b[0m\n",
				windows: []cardWindow{
					cardWin(1, "editor", func(w *windowData) { w.active = true }),
					cardWin(2, "logs", nil),
				},
			},
			fallback: "(pane is empty)",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw := renderSessionCard(tc.card, nil, "dark", 90, 16, 1060)
			lines := assertPreviewFits(t, raw, 90, 16)
			plain := strings.Join(lines, "\n")
			for _, want := range []string{"proj", "2 windows", "local", "Window", "Running", "Branch", "Act", "editor", "logs", "Active pane (1: editor)", tc.fallback} {
				if !strings.Contains(plain, want) {
					t.Errorf("fallback preview missing %q:\n%s", want, plain)
				}
			}
		})
	}
}

func TestPreviewRenderRemoteAndUnreachableEntries(t *testing.T) {
	m30 := previewTestModel(100, 30)
	m60 := previewTestModel(100, 60)

	cases := []struct {
		name  string
		info  remotePreviewInfo
		wants []string
	}{
		{
			name: "live remote host with known sessions",
			info: remotePreviewInfo{
				host: "lab",
				sessions: []remoteCachedSession{
					{name: "api"},
					{name: "web"},
				},
			},
			wants: []string{"lab", "remote", "Live pane capture unavailable", "Sessions on lab (2)", "api", "web", "og-remote-open"},
		},
		{
			name: "live remote session",
			info: remotePreviewInfo{
				host: "lab",
				sess: "api",
				note: "(2 windows)",
			},
			wants: []string{"lab/api", "remote", "Live pane capture unavailable", "Session: api", "(2 windows)", "og-remote-open"},
		},
		{
			name: "already mirrored remote session",
			info: remotePreviewInfo{
				host:         "lab",
				sess:         "api",
				mirrorTarget: "lab-api",
			},
			wants: []string{"lab/api", "mirrored", "Already mirrored locally as lab-api"},
		},
		{
			name: "remote window row",
			info: remotePreviewInfo{
				host:    "lab",
				sess:    "api",
				winIdx:  3,
				winName: "logs",
				winID:   "@9",
				winPane: "%12",
			},
			wants: []string{"lab/api:3 logs", "remote", "Live pane capture unavailable", "Window: 3: logs", "Pane:   %12", "og-remote-open"},
		},
		{
			name: "unreachable host with 3 cached sessions",
			info: remotePreviewInfo{
				host:        "halo",
				unreachable: true,
				sessions: []remoteCachedSession{
					{name: "api", note: "(cached 5m ago)", unreachable: true},
					{name: "web", note: "(cached 12m ago)", unreachable: true},
					{name: "worker", note: "(cached 1h ago)", unreachable: true},
				},
			},
			wants: []string{
				"halo", "unreachable", "Host is unreachable", "Cached sessions (3)",
				"api", "(cached 5m ago)",
				"web", "(cached 12m ago)",
				"worker", "(cached 1h ago)",
			},
		},
		{
			name: "cached unreachable session",
			info: remotePreviewInfo{
				host:        "halo",
				sess:        "api",
				note:        "(cached 5m ago)",
				unreachable: true,
			},
			wants: []string{"halo/api", "unreachable", "Host is unreachable", "Session: api", "(cached 5m ago)", "og-remote-open"},
		},
		{
			name: "remote zoxide new-session entry",
			info: remotePreviewInfo{
				host:          "lab",
				remoteDirName: "proj",
				remoteDirPath: "/home/u/src/proj",
			},
			wants: []string{"lab", "new remote session", "Session: proj", "/home/u/src/proj", "Remote directory preview is unavailable before connecting."},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			for _, size := range []struct {
				label string
				m     tuiModel
			}{
				{"30-row", m30},
				{"60-row", m60},
			} {
				raw := renderRemotePreview(tc.info, size.m.tmuxOpts, size.m.theme, size.m.previewWidth(), size.m.previewHeight())
				lines := assertPreviewFits(t, raw, size.m.previewWidth(), size.m.previewHeight())
				plain := strings.Join(lines, "\n")
				for _, want := range tc.wants {
					if !strings.Contains(plain, want) {
						t.Errorf("%s preview missing %q:\n%s", size.label, want, plain)
					}
				}
			}
		})
	}
}

func TestPreviewRenderNewSessionDirEntries(t *testing.T) {
	t.Run("git repo with commits and readme scales across 30 and 60 rows", func(t *testing.T) {
		dir := t.TempDir()
		for _, sub := range []string{".git/objects", ".git/refs/heads"} {
			if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, ".git/HEAD"), []byte("ref: refs/heads/feat/demo\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		var readmeLines []string
		for i := 1; i <= 20; i++ {
			readmeLines = append(readmeLines, "README line "+strconv.Itoa(i))
		}
		if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte(strings.Join(readmeLines, "\n")+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		clearPreviewGitCache()
		origDirty, origLog := gitDirtyRun, gitLogRun
		t.Cleanup(func() {
			gitDirtyRun, gitLogRun = origDirty, origLog
			clearPreviewGitCache()
		})
		gitDirtyRun = func(string) ([]byte, error) { return []byte(" M a.go\n?? b.go\n"), nil }
		gitLogRun = func(string, int) ([]byte, error) {
			return []byte(strings.Join([]string{
				"1111111\t10 minutes ago\tfeat: first commit",
				"2222222\t1 hour ago\tfix: second commit",
				"3333333\t2 hours ago\tchore: third commit",
				"4444444\t1 day ago\tdocs: fourth commit",
				"5555555\t2 days ago\ttest: fifth commit",
				"6666666\t3 days ago\trefactor: sixth commit",
			}, "\n")), nil
		}

		m30 := previewTestModel(100, 30)
		m60 := previewTestModel(100, 60)
		h30, h60 := m30.previewHeight(), m60.previewHeight()
		if h30 != 12 || h60 != 27 {
			t.Fatalf("unexpected preview heights: %d / %d", h30, h60)
		}

		raw30 := loadNewSessionPreview("proj", dir, m30.tmuxOpts, m30.theme, m30.previewWidth(), h30)
		lines30 := assertPreviewFits(t, raw30, m30.previewWidth(), h30)
		plain30 := strings.Join(lines30, "\n")
		for _, want := range []string{"New session", "proj", "⎇ feat/demo", "2 changed", "Recent commits", "1111111", "README", "README line 1"} {
			if !strings.Contains(plain30, want) {
				t.Errorf("30-row dir preview missing %q:\n%s", want, plain30)
			}
		}

		raw60 := loadNewSessionPreview("proj", dir, m60.tmuxOpts, m60.theme, m60.previewWidth(), h60)
		lines60 := assertPreviewFits(t, raw60, m60.previewWidth(), h60)
		plain60 := strings.Join(lines60, "\n")
		for _, want := range []string{"New session", "proj", "⎇ feat/demo", "2 changed", "Recent commits", "README", "README line 15"} {
			if !strings.Contains(plain60, want) {
				t.Errorf("60-row dir preview missing %q:\n%s", want, plain60)
			}
		}
		if len(lines60) <= len(lines30) {
			t.Errorf("60-row dir preview should render more lines than 30-row: %d <= %d", len(lines60), len(lines30))
		}
	})

	t.Run("non-git directory without README lists directories first", func(t *testing.T) {
		dir := t.TempDir()
		for _, sub := range []string{"cmd", "zeta"} {
			if err := os.Mkdir(filepath.Join(dir, sub), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		for _, file := range []string{"alpha.txt", "go.mod"} {
			if err := os.WriteFile(filepath.Join(dir, file), []byte("x\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}

		raw := loadNewSessionPreview("plain", dir, nil, "dark", 90, 12)
		lines := assertPreviewFits(t, raw, 90, 12)
		plain := strings.Join(lines, "\n")
		for _, want := range []string{"New session", "plain", "Files", "cmd/", "zeta/", "alpha.txt", "go.mod"} {
			if !strings.Contains(plain, want) {
				t.Errorf("plain dir preview missing %q:\n%s", want, plain)
			}
		}
		dirIdx := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, "zeta/") })
		fileIdx := slices.IndexFunc(lines, func(l string) bool { return strings.Contains(l, "alpha.txt") })
		if dirIdx < 0 || fileIdx < 0 || dirIdx >= fileIdx {
			t.Errorf("directories must appear before files (zeta/ at %d, alpha.txt at %d):\n%s", dirIdx, fileIdx, plain)
		}
	})

	t.Run("empty directory shows explicit fallback", func(t *testing.T) {
		dir := t.TempDir()
		raw := loadNewSessionPreview("empty", dir, nil, "dark", 90, 12)
		lines := assertPreviewFits(t, raw, 90, 12)
		if !strings.Contains(strings.Join(lines, "\n"), "(empty directory)") {
			t.Errorf("empty dir preview missing fallback:\n%s", strings.Join(lines, "\n"))
		}
	})
}

func TestPreviewRenderSanitizesHostileEscapes(t *testing.T) {
	const (
		osc52 = "\x1b]52;c;AAAA\x07"
		osc8  = "\x1b]8;;https://evil.example\x07link\x1b]8;;\x07"
		csi2J = "\x1b[2J"
		c1CSI = "\u009b"
	)
	hostileMeta := "safe" + osc52 + csi2J + c1CSI + "text"

	assertClean := func(t *testing.T, label, out string) {
		t.Helper()
		for _, bad := range []string{"\x1b]", csi2J, c1CSI, "\x07", "AAAA", "evil.example"} {
			if strings.Contains(out, bad) {
				t.Errorf("%s leaked hostile sequence %q into rendered output: %q", label, bad, out)
			}
		}
	}

	// 1. Local session card: OSC 8/52 in pane capture (preserving SGR) + hostile escapes in metadata.
	cardOut := renderSessionCard(sessionCard{
		name:        hostileMeta,
		gitBranch:   hostileMeta,
		gitDirty:    hostileMeta,
		paneContent: "\x1b[32mok\x1b[0m " + osc52 + osc8,
		windows: []cardWindow{
			cardWin(1, hostileMeta, func(w *windowData) {
				w.branch = hostileMeta
				w.labelID = hostileMeta
			}),
		},
	}, nil, "dark", 100, 16, 1060)
	assertClean(t, "session card", cardOut)
	if !strings.Contains(stripANSI(cardOut), "ok link") {
		t.Errorf("pane capture should preserve visible text after stripping OSC: %q", stripANSI(cardOut))
	}

	// 2. Git commit subjects and README lines.
	dir := t.TempDir()
	for _, sub := range []string{".git/objects", ".git/refs/heads"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ".git/HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("head "+osc52+osc8+csi2J+c1CSI+"tail\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	clearPreviewGitCache()
	origDirty, origLog := gitDirtyRun, gitLogRun
	t.Cleanup(func() {
		gitDirtyRun, gitLogRun = origDirty, origLog
		clearPreviewGitCache()
	})
	gitDirtyRun = func(string) ([]byte, error) { return nil, nil }
	gitLogRun = func(string, int) ([]byte, error) {
		return []byte("abc1234\t5m ago\tcommit " + osc52 + osc8 + csi2J + c1CSI + "msg\n"), nil
	}
	dirOut := loadNewSessionPreview("proj"+hostileMeta, dir, nil, "dark", 100, 16)
	assertClean(t, "new session dir", dirOut)

	// 3. Remote session names and notes.
	remoteOut := renderRemotePreview(remotePreviewInfo{
		host: "lab" + osc52 + csi2J + c1CSI,
		sessions: []remoteCachedSession{
			{name: "api" + osc52 + osc8 + csi2J + c1CSI, note: "note" + osc52 + csi2J + c1CSI},
		},
	}, nil, "dark", 100, 16)
	assertClean(t, "remote host preview", remoteOut)

	remoteSessOut := renderRemotePreview(remotePreviewInfo{
		host: "lab",
		sess: "api" + osc52 + osc8 + csi2J + c1CSI,
		note: "note" + osc52 + csi2J + c1CSI,
	}, nil, "dark", 100, 16)
	assertClean(t, "remote session preview", remoteSessOut)
}
