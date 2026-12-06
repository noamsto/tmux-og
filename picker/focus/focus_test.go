package focus

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

const (
	crewJump = "branch x\n  jump: ! tmux switch-client -t %42\n"
	paneInfo = "$3|@8\n"
)

func hasPrefix(argvs []string, p string) bool {
	return slices.ContainsFunc(argvs, func(a string) bool { return strings.HasPrefix(a, p) })
}

func TestFocusWorkerPane(t *testing.T) {
	focusCalls := []string{
		"tmux switch-client -t $3",
		"tmux select-window -t @8",
		"tmux select-pane -t %42",
	}
	for _, name := range []string{"live worker", "finished but open worker"} {
		t.Run(name, func(t *testing.T) {
			// A finished worker keeps its pane (remain-on-exit); tmux answers the same.
			f := newFake(map[string]reply{
				"crew where feat/x":    {out: crewJump},
				"tmux display-message": {out: paneInfo},
				"tmux switch-client":   {},
				"tmux select-window":   {},
				"tmux select-pane":     {},
			})
			if err := Focus(t.Context(), f.deps(true), "/co", "feat/x"); err != nil {
				t.Fatal(err)
			}
			argvs := f.argvs()
			if !slices.Equal(argvs[len(argvs)-3:], focusCalls) {
				t.Fatalf("calls = %q", argvs)
			}
			if f.calls[0].Dir != "/co" || f.calls[0].Argv != "crew where feat/x" {
				t.Fatalf("crew call = %+v", f.calls[0])
			}
			if hasPrefix(argvs, "wt") || hasPrefix(argvs, "tmux send-keys") {
				t.Fatalf("unexpected calls %q", argvs)
			}
		})
	}
}

func TestFocusFallsBackToWt(t *testing.T) {
	tests := []struct {
		name    string
		replies map[string]reply
	}{
		{"dead pane", map[string]reply{
			"crew where": {out: crewJump}, "tmux display-message": {err: errors.New("can't find pane")}}},
		{"crew error", map[string]reply{"crew where": {err: errors.New("exit 1")}}},
		{"crew unparsable", map[string]reply{"crew where": {out: "nothing here\n"}}},
		{"jump is not a pane", map[string]reply{
			"crew where": {out: "jump: ! tmux switch-client -t mysess\n"}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(tc.replies)
			if err := Focus(t.Context(), f.deps(true), "/co", "feat/x"); err != nil {
				t.Fatal(err)
			}
			last := f.calls[len(f.calls)-1]
			if !last.Fg || last.Argv != "wt -C /co switch --no-cd feat/x" {
				t.Fatalf("last call = %+v", last)
			}
			if hasPrefix(f.argvs(), "tmux switch-client") {
				t.Fatal("must not focus a pane")
			}
		})
	}
}

func TestFocusWtArgvAndEnv(t *testing.T) {
	f := newFake(map[string]reply{"crew where": {err: errors.New("x")}})
	if err := Focus(t.Context(), f.deps(true), "/co", "feat/x"); err != nil {
		t.Fatal(err)
	}
	last := f.calls[len(f.calls)-1]
	if last.Argv != "wt -C /co switch --no-cd feat/x" {
		t.Fatalf("argv = %q", last.Argv)
	}
	want := []string{"CLAUDECODE", "CURSOR_AGENT", "PI_CODING_AGENT"}
	if !slices.Equal(last.Unset, want) {
		t.Fatalf("unset = %v, want %v", last.Unset, want)
	}
}

func TestFocusPRSkipsCrew(t *testing.T) {
	f := newFake(nil)
	if err := Focus(t.Context(), f.deps(true), "/co", "pr:12"); err != nil {
		t.Fatal(err)
	}
	if hasPrefix(f.argvs(), "crew") {
		t.Fatalf("crew called: %q", f.argvs())
	}
	if got := f.calls[0].Argv; got != "wt -C /co switch --no-cd pr:12" {
		t.Fatalf("argv = %q", got)
	}
}

func TestFocusWtFailure(t *testing.T) {
	f := newFake(map[string]reply{"crew where": {err: errors.New("x")}})
	f.fgErr = errors.New("exit 1")
	if err := Focus(t.Context(), f.deps(true), "/co", "b"); err == nil {
		t.Fatal("want error")
	}
}

func TestFocusNoRef(t *testing.T) {
	repo := t.TempDir()
	f := newFake(map[string]reply{
		listPrefix:           {out: "$4|" + repo + "||proj\n"},
		"tmux switch-client": {},
	})
	if err := Focus(t.Context(), f.deps(true), repo, ""); err != nil {
		t.Fatal(err)
	}
	if got := f.argvs()[len(f.calls)-1]; got != "tmux switch-client -t $4" {
		t.Fatalf("last = %q", got)
	}
	if hasPrefix(f.argvs(), "crew") || hasPrefix(f.argvs(), "wt") {
		t.Fatalf("calls = %q", f.argvs())
	}
}

func TestFocusNoClient(t *testing.T) {
	f := newFake(map[string]reply{"crew where": {out: crewJump}, "tmux display-message": {out: paneInfo}})
	if err := Focus(t.Context(), f.deps(false), "/co", "pr:3"); err == nil || len(f.calls) != 0 {
		t.Fatal("wt without client must fail before wt")
	}
	if err := Focus(t.Context(), f.deps(false), "/co", ""); err == nil {
		t.Fatal("no-ref without client must fail")
	}
	if err := Focus(t.Context(), f.deps(false), "/co", "feat/x"); err == nil {
		t.Fatal("pane focus without client must fail")
	}
}

func TestFocusInvalidRef(t *testing.T) {
	f := newFake(nil)
	err := Focus(t.Context(), f.deps(true), "/co", "--exec=evil")
	if err == nil || !strings.Contains(err.Error(), `invalid ref "--exec=evil"`) || len(f.calls) != 0 {
		t.Fatalf("err = %v, calls = %q", err, f.argvs())
	}
}

func TestFocusRemoteWorker(t *testing.T) {
	remote := "jump: ! tmux switch-client -t %42 [host h]\n"
	t.Run("local mirror", func(t *testing.T) {
		f := newFake(map[string]reply{
			"crew where": {out: remote},
			"tmux display-message -p -t %42 #{pane_id}":    {out: "%42|@9|h|feat/x\n"},
			"tmux display-message -p -t %42 #{session_id}": {out: paneInfo},
			"tmux switch-client":                           {}, "tmux select-window": {}, "tmux select-pane": {},
		})
		if err := Focus(t.Context(), f.deps(true), "/co", "feat/x"); err != nil {
			t.Fatal(err)
		}
		if !hasPrefix(f.argvs(), "tmux select-pane -t %42") || hasPrefix(f.argvs(), "wt") {
			t.Fatalf("calls = %q", f.argvs())
		}
	})
	for name, out := range map[string]string{"plain local pane": "%42|||\n", "other host mirror": "%42|@9|g|feat/x\n", "other crew branch": "%42|@9|h|feat/y\n"} {
		t.Run(name, func(t *testing.T) {
			f := newFake(map[string]reply{"crew where": {out: remote}, "tmux display-message": {out: out}})
			err := Focus(t.Context(), f.deps(true), "/co", "feat/x")
			if err == nil || !strings.Contains(err.Error(), "feat/x runs on host h with no local mirror window") {
				t.Fatalf("err = %v", err)
			}
			if hasPrefix(f.argvs(), "wt") {
				t.Fatal("must not fall through to wt")
			}
		})
	}
}
