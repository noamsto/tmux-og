package remoteopen

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

var probeGoldenCases = func() []struct {
	name string
	argv []string
	env  Env
} {
	tmp := Env{Tmpdir: "/run/user/1000"}
	return []struct {
		name string
		argv []string
		env  Env
	}{
		{"default", []string{"h"}, Env{}},
		{"tmpdir", []string{"h"}, tmp},
		{"sess", []string{"h", "work"}, Env{}},
		{"sess-quote", []string{"h", "it's"}, Env{}},
		{"want-index", []string{"h", "work", "2"}, Env{}},
		{"want-id", []string{"h", "work", "@5"}, Env{}},
		{"restore", []string{"h", "work"}, Env{Restore: "1"}},
		{"restore-win", []string{"h", "work", "3"}, Env{Restore: "1"}},
		{"newdir", []string{"h", "proj"}, Env{NewDir: "/srv/p"}},
		{"nosess-win", []string{"h", "", "2"}, Env{}},
		{"placed", []string{"h", "work", "--into", "dispatch"}, Env{}},
		{"placed-tmpdir", []string{"h", "work", "--into", "dispatch"}, tmp},
		{"placed-select-id", []string{"h", "work", "--into", "dispatch", "--window", "@7"}, Env{}},
		{"placed-project", []string{"h", "leaf", "--into", "hub", "--project", "github.com/o/r"}, Env{}},
	}
}()

func TestProbeScriptGolden(t *testing.T) {
	for _, c := range probeGoldenCases {
		t.Run(c.name, func(t *testing.T) {
			o, err := ParseArgs(c.argv, c.env)
			if err != nil {
				t.Fatal(err)
			}
			want, err := os.ReadFile(filepath.Join("testdata", "probe", c.name+".txt"))
			if err != nil {
				t.Fatal(err)
			}
			got := buildProbeScript(o) + "\n"
			if got == string(want) {
				return
			}
			i := 0
			for i < len(got) && i < len(want) && got[i] == want[i] {
				i++
			}
			t.Fatalf("differs at offset %d (got %d bytes, want %d)\ngot:  %q\nwant: %q", i, len(got), len(want), tail(got, i), tail(string(want), i))
		})
	}
}

func TestProbeScriptNeverEqualsShowOptions(t *testing.T) {
	for _, c := range probeGoldenCases {
		t.Run(c.name, func(t *testing.T) {
			o, err := ParseArgs(c.argv, c.env)
			if err != nil {
				t.Fatal(err)
			}
			script := buildProbeScript(o)
			for line := range strings.SplitSeq(script, "\n") {
				if strings.Contains(line, "show-options") && (strings.Contains(line, `"=`) || strings.Contains(line, "'=")) {
					t.Errorf("show-options with an =name target (#474): %s", line)
				}
			}
			stamp := strings.Index(script, "printf 'sid=")
			final := strings.Index(script, "printf 'os=")
			if stamp < 0 || final < 0 || stamp > final {
				t.Errorf("stamp printf at %d must precede the final printf at %d", stamp, final)
			}
		})
	}
}

func tail(s string, i int) string {
	end := min(len(s), i+60)
	return s[i:end]
}

func TestParseProbe(t *testing.T) {
	out := "os=Linux\nuid=1000\ntmux=/usr/bin/tmux\ntmpdir=/run/user/1000\nsess=a=b\nwin=1\nwant=\n" +
		"Welcome to fish\nsess=first\nsess=x\r\n"
	got := parseProbe(out)
	want := probeResult{OS: "Linux", UID: "1000", Tmux: "/usr/bin/tmux", Tmpdir: "/run/user/1000", Sess: "x\r", Win: "1", Want: ""}
	if got != want {
		t.Fatalf("got %+v want %+v", got, want)
	}
	stamps := "sid=$3\nleaf=k\nhub=\nwbridge=\nwroot=/p\nos=Linux\n"
	if got := parseProbe(stamps); got != (probeResult{OS: "Linux", SID: "$3", Leaf: "k", WinRoot: "/p"}) {
		t.Fatalf("stamps: %+v", got)
	}
	hostile := "leaf=x\ntmux=/evil\nsid=$1\nleaf=k\nhub=h\nwbridge=1\nwroot=/p\nos=Linux\ntmux=/usr/bin/tmux\n"
	if got := parseProbe(hostile); got.Tmux != "/usr/bin/tmux" || got.Leaf != "k" || got.Hub != "h" || got.WinBridge != "1" {
		t.Fatalf("hostile: %+v", got)
	}
	if got := parseProbe("sess=last"); got.Sess != "last" {
		t.Fatalf("unterminated final line: %+v", got)
	}
	if got := parseProbe(""); got != (probeResult{}) {
		t.Fatalf("empty: %+v", got)
	}
}

// runRealProbe runs the default probe script with bash against a scratch
// tmux server whose sessions are created by mk.
func runRealProbe(t *testing.T, mk func(tmux func(args ...string))) probeResult {
	t.Helper()
	bin, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux not installed")
	}
	dir, err := os.MkdirTemp("", "og")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	scratchEnv := scratchTmuxEnv(dir)
	tmux := func(args ...string) {
		t.Helper()
		cmd := exec.Command(bin, append([]string{"-f", "/dev/null"}, args...)...)
		cmd.Env = scratchEnv
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("tmux %v: %v\n%s", args, err, out)
		}
	}
	t.Cleanup(func() {
		cmd := exec.Command(bin, "kill-server")
		cmd.Env = scratchEnv
		_ = cmd.Run()
	})
	mk(tmux)

	o, err := ParseArgs([]string{"h"}, Env{Tmpdir: dir})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bash", "-s")
	cmd.Stdin = strings.NewReader(buildProbeScript(o) + "\n")
	cmd.Env = scratchEnv
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("probe: %v\n%s", err, out)
	}
	return parseProbe(string(out))
}

func scratchTmuxEnv(dir string) []string {
	env := []string{"TMUX_TMPDIR=" + dir}
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "TMUX=") && !strings.HasPrefix(kv, "TMUX_TMPDIR=") {
			env = append(env, kv)
		}
	}
	return env
}

func TestRealProbeSkipsProjectSessions(t *testing.T) {
	pr := runRealProbe(t, func(tmux func(args ...string)) {
		tmux("new-session", "-d", "-s", "aaa")
		tmux("set-option", "-t", "aaa", "@og_project_leaf", "github.com/o/r")
		tmux("new-session", "-d", "-s", "bbb")
	})
	if pr.Sess != "bbb" {
		t.Fatalf("sess=%q want bbb", pr.Sess)
	}
}

func TestRealProbeSkipsHoldingSession(t *testing.T) {
	pr := runRealProbe(t, func(tmux func(args ...string)) {
		tmux("new-session", "-d", "-s", "aaa")
		tmux("set-option", "-t", "aaa", "@og_project_hold", "1")
		tmux("new-session", "-d", "-s", "bbb")
	})
	if pr.Sess != "bbb" {
		t.Fatalf("sess=%q want bbb", pr.Sess)
	}
}

func TestRealProbeFallbackSkipsHoldingSession(t *testing.T) {
	pr := runRealProbe(t, func(tmux func(args ...string)) {
		tmux("new-session", "-d", "-s", "aaa")
		tmux("set-option", "-t", "aaa", "@og_project_hold", "1")
		tmux("new-session", "-d", "-s", "bbb")
		tmux("set-option", "-t", "bbb", "@og_project", "github.com/o/r")
	})
	if pr.Sess != "bbb" || pr.Hub != "github.com/o/r" {
		t.Fatalf("got %+v want hub bbb", pr)
	}
}

func TestRealProbeOnlyHoldingSessionYieldsNoSession(t *testing.T) {
	pr := runRealProbe(t, func(tmux func(args ...string)) {
		tmux("new-session", "-d", "-s", "aaa")
		tmux("set-option", "-t", "aaa", "@og_project_hold", "1")
	})
	if pr.Sess != "" {
		t.Fatalf("sess=%q want empty", pr.Sess)
	}
}

func TestRealProbeFallsBackToProjectSession(t *testing.T) {
	pr := runRealProbe(t, func(tmux func(args ...string)) {
		tmux("new-session", "-d", "-s", "aaa")
		tmux("set-option", "-t", "aaa", "@og_project_leaf", "github.com/o/r")
	})
	if pr.Sess != "aaa" || pr.Leaf != "github.com/o/r" || !strings.HasPrefix(pr.SID, "$") {
		t.Fatalf("got %+v", pr)
	}
	o, err := ParseArgs([]string{"lab", "aaa"}, Env{})
	if err != nil {
		t.Fatal(err)
	}
	want := "og-remote-open: lab/aaa is a project leaf — use og project open"
	if err := leafGuard(o, pr); err == nil || err.Error() != want {
		t.Fatalf("leafGuard = %v, want %q", err, want)
	}
}

func TestRealProbeNoSessions(t *testing.T) {
	pr := runRealProbe(t, func(func(args ...string)) {})
	if pr.Sess != "" {
		t.Fatalf("sess=%q want empty", pr.Sess)
	}
}
