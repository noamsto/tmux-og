package project

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const (
	testLeaf = "og-repo-0123abcd"
	testKey  = "github.com/o/repo"
)

func mustScript(t *testing.T, s string, err error) string {
	t.Helper()
	if err != nil {
		t.Fatalf("builder: %v", err)
	}
	return s
}

func TestLeafScriptText(t *testing.T) {
	path := "/srv/o/repo"
	create, err := leafScript("/run/x", testLeaf, testKey, path, true)
	create = mustScript(t, create, err)
	inspect, err := leafScript("", testLeaf, testKey, path, false)
	inspect = mustScript(t, inspect, err)
	nw, err := newWindowScript("", testLeaf, path)
	nw = mustScript(t, nw, err)
	wp, err := windowPanesScript("", "@7")
	wp = mustScript(t, wp, err)

	for name, s := range map[string]string{"create": create, "inspect": inspect, "newwindow": nw, "panes": wp} {
		if regexp.MustCompile(`show-options[^\n]*-t "?=`).MatchString(s) {
			t.Errorf("%s: show-options target carries =", name)
		}
		if regexp.MustCompile(`(new-window|new-session)[^\n]* -n[ "]`).MatchString(s) {
			t.Errorf("%s: -n on new-window/new-session", name)
		}
	}
	if !strings.Contains(create, `-c "$path" \; set-option -t "$leaf:" @og_project_leaf "$key"`) {
		t.Errorf("create chain lost its escaped separator:\n%s", create)
	}
	if !strings.Contains(create, "tmpdir='/run/x'") {
		t.Errorf("tmpdir literal not quoted:\n%s", create)
	}
	if strings.Contains(inspect, "new-session") {
		t.Errorf("inspect-only script creates:\n%s", inspect)
	}
	if !strings.Contains(inspect, "echo absent") || !strings.Contains(inspect, "/run/user/$(id -u)") {
		t.Errorf("inspect script:\n%s", inspect)
	}
	for _, want := range []string{"leaf='" + testLeaf + "'", "key='" + testKey + "'", "path='/srv/o/repo'"} {
		if !strings.Contains(create, want) {
			t.Errorf("create missing %s", want)
		}
	}
	if !strings.Contains(wp, "win='@7'") {
		t.Errorf("panes script:\n%s", wp)
	}
}

func TestLeafBuildersRefuseUnvalidated(t *testing.T) {
	bad := []string{"", "a b", "x'y", "x;y", "$(id)", "a\nb", "`id`"}
	for _, b := range bad {
		if _, err := leafScript("", b, testKey, "/p/q", true); err == nil {
			t.Errorf("leaf %q accepted", b)
		}
		if _, err := leafScript("", testLeaf, b, "/p/q", true); err == nil {
			t.Errorf("key %q accepted", b)
		}
		if _, err := leafScript("", testLeaf, testKey, b, true); err == nil {
			t.Errorf("path %q accepted", b)
		}
		if _, err := leafScript(b, testLeaf, testKey, "/p/q", true); b != "" && err == nil {
			t.Errorf("tmpdir %q accepted", b)
		}
		if _, err := newWindowScript("", b, "/p/q"); err == nil {
			t.Errorf("newWindow leaf %q accepted", b)
		}
		if _, err := newWindowScript("", testLeaf, b); err == nil {
			t.Errorf("newWindow path %q accepted", b)
		}
		if _, err := windowPanesScript("", b); err == nil {
			t.Errorf("window %q accepted", b)
		}
	}
	for _, p := range []string{"relative/p", "/a/../b", "/", "/a b"} {
		if _, err := newWindowScript("", testLeaf, p); err == nil {
			t.Errorf("path %q accepted", p)
		}
	}
	for _, w := range []string{"%1", "@", "@1x", "1"} {
		if _, err := windowPanesScript("", w); err == nil {
			t.Errorf("window %q accepted", w)
		}
	}
}

func TestShQuote(t *testing.T) {
	if got := shQuote("a'b"); got != `'a'\''b'` {
		t.Errorf("shQuote = %s", got)
	}
}

func TestParseLeaf(t *testing.T) {
	tests := []struct {
		name, out string
		kind      string
		stamp     bool
		wantWin   string
		windows   []LeafWindow
	}{
		{name: "absent", out: "absent\n", kind: LeafAbsent},
		{name: "foreign", out: "foreign\n", kind: LeafForeign},
		{name: "created", out: "created|@3|%4\n", kind: LeafCreated, wantWin: "@3"},
		{name: "stampfail", out: "stampfail\ncreated|@3|%4\n", kind: LeafCreated, stamp: true, wantWin: "@3"},
		{
			name: "present lowest pane wins, hostile cwd, unknown lines ignored",
			out: "present\nnoise\n" +
				"W|@1|%2|1|/p|/p/sub\n" +
				"W|@1|%1|0|/p|/p\n" +
				"W|@2|%5|0||/a|b|c\n" +
				"W|bad|%9|0||/x\nW|@4|%9|x||/x\n",
			kind: LeafPresent,
			windows: []LeafWindow{
				{ID: "@1", FirstPane: "%1", GitRoot: "/p", Cwd: "/p"},
				{ID: "@2", FirstPane: "%5", Cwd: "/a|b|c"},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			st, err := parseLeaf(tc.out)
			if err != nil {
				t.Fatal(err)
			}
			if st.Kind != tc.kind || st.StampFailed != tc.stamp || st.Window != tc.wantWin {
				t.Errorf("state = %+v", st)
			}
			if !slices.Equal(st.Windows, tc.windows) {
				t.Errorf("windows = %+v, want %+v", st.Windows, tc.windows)
			}
		})
	}
}

func TestParseLeafErrors(t *testing.T) {
	for _, out := range []string{"", "noise\n", "created|x|%1\n", "created|@1|1\n", "created|@1\n"} {
		if _, err := parseLeaf(out); err == nil {
			t.Errorf("parseLeaf(%q) accepted", out)
		}
	}
	if _, err := parseCreated("present\n"); err == nil {
		t.Error("parseCreated accepted a non-created output")
	}
	st, err := parseCreated("created|@2|%3\nstampfail\n")
	if err != nil || st.Window != "@2" || st.Pane != "%3" || !st.StampFailed {
		t.Errorf("parseCreated = %+v, %v", st, err)
	}
}

func TestParsePanes(t *testing.T) {
	got := parsePanes("P|%1\njunk\nP|%12\nP|x\n")
	if !slices.Equal(got, []string{"%1", "%12"}) {
		t.Errorf("parsePanes = %q", got)
	}
	if len(parsePanes("")) != 0 {
		t.Error("empty output must yield no panes")
	}
}

func TestWindowFor(t *testing.T) {
	st := LeafState{Windows: []LeafWindow{
		{ID: "@1", GitRoot: "/other", Cwd: "/p"},
		{ID: "@2", GitRoot: "", Cwd: "/p"},
		{ID: "@3", GitRoot: "/p", Cwd: "/elsewhere"},
	}}
	if w, ok := st.WindowFor("/p"); !ok || w.ID != "@3" {
		t.Errorf("by root = %+v %v", w, ok)
	}
	if w, ok := st.WindowFor("/p"); !ok || w.ID != "@3" {
		t.Errorf("root beats cwd: %+v", w)
	}
	st.Windows = st.Windows[:2]
	if w, ok := st.WindowFor("/p"); !ok || w.ID != "@2" {
		t.Errorf("cwd fallback = %+v %v", w, ok)
	}
	st.Windows = st.Windows[:1]
	if _, ok := st.WindowFor("/p"); ok {
		t.Error("root set but different must not match by cwd")
	}
}

// envRunner runs `sh -s` locally with a scratch environment.
type envRunner struct{ env []string }

func (r envRunner) Run(ctx context.Context, argv []string) (string, string, error) {
	return r.RunScript(ctx, argv, "")
}

func (r envRunner) RunScript(ctx context.Context, argv []string, script string) (string, string, error) {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = r.env
	cmd.Stdin = strings.NewReader(script)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	return out.String(), errb.String(), err
}

func TestLeafScriptsAgainstRealTmux(t *testing.T) {
	realTmux, err := exec.LookPath("tmux")
	if err != nil {
		t.Skip("tmux not installed")
	}
	dir, err := os.MkdirTemp("", "og")
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "sock")
	shim := filepath.Join(dir, "bin")
	if err := os.Mkdir(shim, 0o755); err != nil {
		t.Fatal(err)
	}
	shimBody := "#!/bin/sh\nexec " + shQuote(realTmux) + " -f /dev/null -S " + shQuote(sock) + ` "$@"` + "\n"
	if err := os.WriteFile(filepath.Join(shim, "tmux"), []byte(shimBody), 0o755); err != nil { //nolint:gosec // G306: the shim must be executable
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = exec.Command(realTmux, "-f", "/dev/null", "-S", sock, "kill-server").Run() //nolint:gosec // G204: scratch socket created by this test
		_ = os.RemoveAll(dir)
	})
	var env []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "TMUX=") && !strings.HasPrefix(kv, "TMUX_TMPDIR=") && !strings.HasPrefix(kv, "PATH=") {
			env = append(env, kv)
		}
	}
	env = append(env, "PATH="+shim+":"+os.Getenv("PATH"), "TMUX_TMPDIR="+dir)
	r := envRunner{env: env}
	run := func(script string, err error) string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		out, stderr, rerr := r.RunScript(context.Background(), []string{"sh", "-s"}, script)
		if rerr != nil {
			t.Fatalf("script failed: %v\nstdout: %s\nstderr: %s", rerr, out, stderr)
		}
		return out
	}

	wt := filepath.Join(dir, "wt")
	wt2 := filepath.Join(dir, "wt2")
	for _, p := range []string{wt, wt2} {
		if err := os.Mkdir(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	st, err := parseLeaf(run(leafScript(dir, testLeaf, testKey, wt, false)))
	if err != nil || st.Kind != LeafAbsent {
		t.Fatalf("before create = %+v, %v", st, err)
	}
	st, err = parseLeaf(run(leafScript(dir, testLeaf, testKey, wt, true)))
	if err != nil || st.Kind != LeafCreated || st.StampFailed || !isWindowID(st.Window) || !isPaneID(st.Pane) {
		t.Fatalf("create = %+v, %v", st, err)
	}
	st, err = parseLeaf(run(leafScript(dir, testLeaf, testKey, wt, true)))
	if err != nil || st.Kind != LeafPresent {
		t.Fatalf("re-run = %+v, %v", st, err)
	}
	w, ok := st.WindowFor(wt)
	if len(st.Windows) != 1 || !ok || w.GitRoot != wt {
		t.Fatalf("windows = %+v", st.Windows)
	}

	nw, err := parseCreated(run(newWindowScript(dir, testLeaf, wt2)))
	if err != nil || nw.Window == w.ID {
		t.Fatalf("new window = %+v, %v", nw, err)
	}
	st, err = parseLeaf(run(leafScript(dir, testLeaf, testKey, wt2, false)))
	if err != nil || len(st.Windows) != 2 {
		t.Fatalf("after new window = %+v, %v", st, err)
	}
	if w2, ok := st.WindowFor(wt2); !ok || w2.ID != nw.Window || w2.FirstPane != nw.Pane {
		t.Errorf("WindowFor(wt2) = %+v %v, new = %+v", w2, ok, nw)
	}

	panes := parsePanes(run(windowPanesScript(dir, nw.Window)))
	if !slices.Equal(panes, []string{nw.Pane}) {
		t.Errorf("panes = %q, want [%s]", panes, nw.Pane)
	}
	if got := parsePanes(run(windowPanesScript(dir, "@999"))); len(got) != 0 {
		t.Errorf("panes of a missing window = %q", got)
	}

	st, err = parseLeaf(run(leafScript(dir, testLeaf, "github.com/o/other", wt, true)))
	if err != nil || st.Kind != LeafForeign {
		t.Fatalf("other key = %+v, %v", st, err)
	}
}
