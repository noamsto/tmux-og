package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRenderRemotePreviewCases(t *testing.T) {
	cases := []struct {
		name  string
		info  remotePreviewInfo
		wants []string
	}{
		{
			name: "remoteDir",
			info: remotePreviewInfo{
				host:          "alpha",
				remoteDirName: "proj",
				remoteDirPath: "/home/u/proj",
			},
			wants: []string{"alpha", "new remote session", "proj", "/home/u/proj", "Remote directory preview is unavailable before connecting.", "Enter creates the session on alpha and opens it as a mirror"},
		},
		{
			name: "mirrored",
			info: remotePreviewInfo{
				host:         "lab",
				sess:         "api",
				mirrorTarget: "lab-api",
			},
			wants: []string{"lab/api", "mirrored", "Already mirrored locally as lab-api — Enter switches to it."},
		},
		{
			name: "inert host key changed",
			info: remotePreviewInfo{
				host:  "lab",
				inert: true,
			},
			wants: []string{"lab", "host key changed", "known_hosts", "Enter does nothing here."},
		},
		{
			name: "tailscale check with url",
			info: remotePreviewInfo{
				host:           "lab",
				tailscaleCheck: true,
				tailscaleURL:   "https://login.tailscale.com/a/abc",
			},
			wants: []string{"lab", "tailscale check", "ssh lab", "https://login.tailscale.com/a/abc"},
		},
		{
			name: "needs auth",
			info: remotePreviewInfo{
				host:      "lab",
				needsAuth: true,
			},
			wants: []string{"lab", "auth needed", "og-remote-auth"},
		},
		{
			name: "unreachable session",
			info: remotePreviewInfo{
				host:        "lab",
				sess:        "api",
				note:        "(cached 5m ago)",
				unreachable: true,
			},
			wants: []string{"lab/api", "unreachable", "Host is unreachable", "api", "(cached 5m ago)", "og-remote-open"},
		},
		{
			name: "unreachable host with cached sessions",
			info: remotePreviewInfo{
				host:        "lab",
				unreachable: true,
				sessions: []remoteCachedSession{
					{name: "api", note: "(cached 5m ago)", unreachable: true},
					{name: "web", note: "(cached 5m ago)", unreachable: true},
				},
			},
			wants: []string{"lab", "unreachable", "Cached sessions (2)", "api", "web", "Press → to expand in list"},
		},
		{
			name: "unreachable host without cached sessions",
			info: remotePreviewInfo{
				host:        "lab",
				unreachable: true,
			},
			wants: []string{"lab", "unreachable", "No cached sessions recorded. Enter attempts to connect."},
		},
		{
			name: "live remote window",
			info: remotePreviewInfo{
				host:    "lab",
				sess:    "api",
				winIdx:  2,
				winName: "logs",
				winID:   "@4",
				winPane: "%9",
			},
			wants: []string{"lab/api:2 logs", "remote", "Live pane capture unavailable", "Window: 2: logs", "Pane:   %9", "og-remote-open"},
		},
		{
			name: "live remote session with restore",
			info: remotePreviewInfo{
				host:    "lab",
				sess:    "api",
				restore: true,
				note:    "(restore — saved 2h ago)",
			},
			wants: []string{"lab/api", "snapshot restore", "tmux-remux snapshot", "(restore — saved 2h ago)", "og-remote-open"},
		},
		{
			name: "live remote host with sessions",
			info: remotePreviewInfo{
				host: "lab",
				sessions: []remoteCachedSession{
					{name: "api"},
					{name: "web"},
				},
			},
			wants: []string{"lab", "remote", "Sessions on lab (2)", "api", "web", "og-remote-open"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// width=0, height=0 must still render content (pre-WindowSizeMsg).
			outZero := renderRemotePreview(tc.info, nil, "dark", 0, 0)
			plainZero := stripANSI(outZero)
			for _, w := range tc.wants {
				if !strings.Contains(plainZero, w) {
					t.Errorf("width=0 preview %q lacks %q", plainZero, w)
				}
			}

			// width=80, height=24 must clamp widths cleanly.
			outSized := renderRemotePreview(tc.info, nil, "light", 80, 24)
			lines := strings.Split(stripANSI(outSized), "\n")
			if len(lines) > 24 {
				t.Errorf("height exceeded: %d > 24", len(lines))
			}
			for _, l := range lines {
				if vw := visibleWidth(l); vw > 80 {
					t.Errorf("line width %d > 80: %q", vw, l)
				}
			}
		})
	}
}

func TestRenderRemotePreviewCapsSessionListAndSanitizes(t *testing.T) {
	info := remotePreviewInfo{
		host:        "lab\x1b[31m",
		unreachable: true,
		sessions: []remoteCachedSession{
			{name: "s1\x1b]0;evil\x07", note: "n1", unreachable: true},
			{name: "s2", note: "n2", unreachable: true},
			{name: "s3", note: "n3", unreachable: true},
			{name: "s4", note: "n4", unreachable: true},
			{name: "s5", note: "n5", unreachable: true},
		},
	}
	out := renderRemotePreview(info, nil, "dark", 36, 9)
	if strings.Contains(out, "\x1b[31m") || strings.Contains(out, "evil") {
		t.Fatalf("unsanitized escape leaked into preview: %q", out)
	}
	lines := strings.Split(stripANSI(out), "\n")
	if len(lines) > 9 {
		t.Fatalf("expected at most 9 lines, got %d: %q", len(lines), lines)
	}
	for _, l := range lines {
		if vw := visibleWidth(l); vw > 36 {
			t.Errorf("line width %d > 36: %q", vw, l)
		}
	}
	plain := strings.Join(lines, "\n")
	if !strings.Contains(plain, "… +") {
		t.Errorf("expected truncation indicator in capped session list: %q", plain)
	}
}

func TestReadReadmeHeadAndDirEntries(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "cmd"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	readmeContent := "\n\n# \x1b[31mMy Project\x1b[0m\nLine two\nLine three\n"
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte(readmeContent), 0o644); err != nil {
		t.Fatal(err)
	}

	head := readReadmeHead(dir, 2)
	if len(head) != 2 || head[0] != "# My Project" || head[1] != "Line two" {
		t.Fatalf("readReadmeHead = %#v, want [# My Project, Line two]", head)
	}

	entries, err := readDirEntries(dir, 10)
	if err != nil {
		t.Fatalf("readDirEntries error = %v", err)
	}
	// Directories first (cmd/), then files (README.md, go.mod), skipping .git.
	want := []string{"cmd/", "README.md", "go.mod"}
	if len(entries) != len(want) {
		t.Fatalf("readDirEntries = %#v, want %#v", entries, want)
	}
	for i := range want {
		if entries[i] != want[i] {
			t.Errorf("entries[%d] = %q, want %q", i, entries[i], want[i])
		}
	}
}

func TestLoadNewSessionPreviewGitAndReadme(t *testing.T) {
	dir := t.TempDir()
	// Minimal .git/HEAD + objects/refs so headBranch resolves without forking git.
	for _, sub := range []string{".git/objects", ".git/refs/heads"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ".git/HEAD"), []byte("ref: refs/heads/feat-x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("# Title\nBody line 1\nBody line 2\nBody line 3\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	clearPreviewGitCache()
	origDirty, origLog := gitDirtyRun, gitLogRun
	t.Cleanup(func() {
		gitDirtyRun, gitLogRun = origDirty, origLog
		clearPreviewGitCache()
	})
	gitDirtyRun = func(string) ([]byte, error) { return []byte(" M foo.go\n"), nil }
	gitLogRun = func(string, int) ([]byte, error) {
		return []byte("abc1234\t2 hours ago\tfeat: first\ndef5678\t1 day ago\tfix: second\n"), nil
	}

	out := loadNewSessionPreview("proj", dir, nil, "dark", 72, 14)
	lines := strings.Split(stripANSI(out), "\n")
	if len(lines) > 14 {
		t.Fatalf("lines %d > 14", len(lines))
	}
	for _, l := range lines {
		if vw := visibleWidth(l); vw > 72 {
			t.Errorf("line width %d > 72: %q", vw, l)
		}
	}
	plain := strings.Join(lines, "\n")
	for _, want := range []string{"New session", "proj", "⎇ feat-x", "1 changed", "Recent commits", "abc1234", "feat: first", "README", "# Title"} {
		if !strings.Contains(plain, want) {
			t.Errorf("preview %q lacks %q", plain, want)
		}
	}

	// At wider width, the full path appears alongside git status too. The header's
	// fixed parts take under 60 cells, so size the preview to the path's own length.
	// The path is also cut at probekit.StatusTextMaxRunes (200), whatever the width.
	wideW := max(140, visibleWidth(dir)+80)
	wide := stripANSI(loadNewSessionPreview("proj", dir, nil, "dark", wideW, 14))
	if !strings.Contains(wide, dir) || !strings.Contains(wide, "⎇ feat-x") {
		t.Errorf("wide preview missing path or branch: %q", wide)
	}
}

func TestLoadNewSessionPreviewPlainAndEmptyDirs(t *testing.T) {
	plainDir := t.TempDir()
	if err := os.Mkdir(filepath.Join(plainDir, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plainDir, "notes.txt"), []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	outFiles := stripANSI(loadNewSessionPreview("plain", plainDir, nil, "dark", 0, 0))
	for _, want := range []string{"New session", "plain", "Files", "src/", "notes.txt"} {
		if !strings.Contains(outFiles, want) {
			t.Errorf("plain dir preview %q lacks %q", outFiles, want)
		}
	}

	emptyDir := t.TempDir()
	outEmpty := stripANSI(loadNewSessionPreview("empty", emptyDir, nil, "dark", 60, 10))
	if !strings.Contains(outEmpty, "(empty directory)") {
		t.Errorf("empty dir preview %q lacks (empty directory)", outEmpty)
	}

	missingDir := filepath.Join(t.TempDir(), "does-not-exist")
	outMissing := stripANSI(loadNewSessionPreview("missing", missingDir, nil, "dark", 60, 10))
	if !strings.Contains(outMissing, "(directory unavailable)") || strings.Contains(outMissing, "(empty directory)") {
		t.Errorf("missing dir preview %q should say (directory unavailable), not (empty directory)", outMissing)
	}
}

func TestNewSessionPreviewNarrowLongPathNoDoubleEllipsisPreservesGit(t *testing.T) {
	clearPreviewGitCache()
	longDir := filepath.Join(t.TempDir(), "very", "deeply", "nested", "workspace", "directory", "for-testing-narrow-preview-truncation")
	for _, sub := range []string{".git/objects", ".git/refs/heads"} {
		if err := os.MkdirAll(filepath.Join(longDir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(longDir, ".git/HEAD"), []byte("ref: refs/heads/feat/narrow-check\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	origDirty, origLog := gitDirtyRun, gitLogRun
	t.Cleanup(func() {
		gitDirtyRun, gitLogRun = origDirty, origLog
		clearPreviewGitCache()
	})
	gitDirtyRun = func(string) ([]byte, error) { return []byte(" M a.go\n?? b.go\n"), nil }
	gitLogRun = func(string, int) ([]byte, error) {
		return []byte("abc1234\t1h ago\tinit\n"), nil
	}

	for _, width := range []int{56, 60, 69, 72} {
		out := stripANSI(loadNewSessionPreview("proj", longDir, nil, "dark", width, 12))
		head, _, _ := strings.Cut(out, "\n")
		if strings.Contains(head, "……") {
			t.Errorf("width=%d header must not contain double ellipsis: %q", width, head)
		}
		if !strings.Contains(head, "⎇ feat/narrow-check") || !strings.Contains(head, "2 changed") {
			t.Errorf("width=%d header must preserve git branch and dirty state: %q", width, head)
		}
		if width >= 69 && !strings.Contains(head, "…") {
			t.Errorf("width=%d header should include truncated path with single ellipsis: %q", width, head)
		}
		if vw := visibleWidth(head); vw > width {
			t.Errorf("width=%d header width %d exceeds %d: %q", width, vw, width, head)
		}
	}
}

func TestPreviewGitCacheTTLAndSliceIsolation(t *testing.T) {
	clearPreviewGitCache()
	dir := t.TempDir()
	for _, sub := range []string{".git/objects", ".git/refs/heads"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, ".git/HEAD"), []byte("ref: refs/heads/main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	origDirty, origLog := gitDirtyRun, gitLogRun
	previewGitCache.mu.Lock()
	origNow := previewGitCache.now
	now := time.Unix(1000, 0)
	previewGitCache.now = func() time.Time { return now }
	previewGitCache.mu.Unlock()
	t.Cleanup(func() {
		gitDirtyRun, gitLogRun = origDirty, origLog
		previewGitCache.mu.Lock()
		previewGitCache.now = origNow
		previewGitCache.mu.Unlock()
		clearPreviewGitCache()
	})

	dirtyCalls, logCalls := 0, 0
	gitDirtyRun = func(string) ([]byte, error) { dirtyCalls++; return nil, nil }
	gitLogRun = func(string, int) ([]byte, error) {
		logCalls++
		return []byte("abc1234\t1m ago\tinitial\n"), nil
	}

	b1, d1 := sessionGitSummary(dir)
	b2, d2 := sessionGitSummary(dir)
	if b1 != "main" || d1 != "clean" || b2 != "main" || d2 != "clean" {
		t.Fatalf("unexpected git summary: (%q,%q) / (%q,%q)", b1, d1, b2, d2)
	}
	if dirtyCalls != 1 {
		t.Errorf("expected 1 gitDirtyRun call within TTL, got %d", dirtyCalls)
	}

	c1 := cachedGitLog(dir, 8)
	if len(c1) != 1 || c1[0].hash != "abc1234" {
		t.Fatalf("unexpected cachedGitLog: %+v", c1)
	}
	c1[0].subject = "mutated-by-caller"
	c2 := cachedGitLog(dir, 8)
	if len(c2) != 1 || c2[0].subject != "initial" {
		t.Errorf("cached commits slice must not alias caller mutation: %+v", c2)
	}
	if logCalls != 1 {
		t.Errorf("expected 1 gitLogRun call within TTL, got %d", logCalls)
	}

	now = now.Add(previewGitCacheTTL + time.Millisecond)
	sessionGitSummary(dir)
	cachedGitLog(dir, 8)
	if dirtyCalls != 2 || logCalls != 2 {
		t.Errorf("expected cache refresh after TTL: dirtyCalls=%d logCalls=%d", dirtyCalls, logCalls)
	}
}

func TestLoadPreviewCmdUnreachableHostIncludesCachedSessions(t *testing.T) {
	items := []listItem{
		{target: "remote:lab", isRemoteRow: true, remoteHost: "lab", remoteUnreachable: true, remoteCollapsed: true, remoteCachedCount: 2},
		{target: "remote:lab:api", isRemoteRow: true, remoteHost: "lab", remoteSess: "api", remoteNote: "(cached 3m ago)", remoteUnreachable: true},
		{target: "remote:lab:web", isRemoteRow: true, remoteHost: "lab", remoteSess: "web", remoteNote: "(cached 3m ago)", remoteUnreachable: true},
	}
	m := tuiModel{
		width: 100, height: 40, ready: true, showPreview: true, theme: "dark",
		allItems: items,
		visible:  items[:1], // collapsed in visible
	}
	msg, ok := m.loadPreviewCmd()().(previewMsg)
	if !ok {
		t.Fatalf("expected previewMsg, got %T", msg)
	}
	plain := stripANSI(msg.content)
	for _, want := range []string{"lab", "unreachable", "Cached sessions (2)", "api", "web"} {
		if !strings.Contains(plain, want) {
			t.Errorf("collapsed unreachable host preview %q lacks %q", plain, want)
		}
	}
}
