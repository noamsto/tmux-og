package focus

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const listPrefix = "tmux list-sessions"

func TestProjectSession(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "proj")
	other := filepath.Join(root, "else")
	link := filepath.Join(root, "link")
	for _, d := range []string{repo, other} {
		if err := os.Mkdir(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(repo, link); err != nil {
		t.Fatal(err)
	}
	dotted := filepath.Join(root, "a.b:c")
	if err := os.Mkdir(dotted, 0o755); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name     string
		repo     string
		sessions string
		want     string
		created  string // expected -s name, "" = no new-session
	}{
		{"reuses existing", repo, "$1|" + other + "||x\n$2|" + repo + "||proj\n", "$2", ""},
		{"symlinked session path", repo, "$1|" + link + "||whatever\n", "$1", ""},
		{"symlinked repo arg", link, "$1|" + repo + "||whatever\n", "$1", ""},
		{"creates missing", repo, "$1|" + other + "||x\n", "$9", "proj"},
		{"name collision, other path", repo, "$1|" + other + "||proj\n", "$9", "proj-2"},
		{"collision chain", repo, "$1|" + other + "||proj\n$3|" + other + "||proj-2\n", "$9", "proj-3"},
		{"sanitizes . and :", dotted, "", "$9", "a_b_c"},
		{"session name with pipe", repo, "$1|" + other + "||we|ird\n", "$9", "proj"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := newFake(map[string]reply{
				listPrefix:         {out: tc.sessions},
				"tmux new-session": {out: "$9\n"},
			})
			got, _, err := ProjectSession(t.Context(), f.deps(true), tc.repo)
			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
			var created string
			for _, a := range f.argvs() {
				if strings.HasPrefix(a, "tmux new-session") {
					want := "tmux new-session -d -P -F #{session_id} -s " + tc.created + " -c " + tc.repo
					if a != want {
						t.Fatalf("new-session = %q, want %q", a, want)
					}
					created = tc.created
				}
			}
			if created != tc.created {
				t.Fatalf("created %q, want %q", created, tc.created)
			}
		})
	}
}

func TestProjectSessionListError(t *testing.T) {
	f := newFake(map[string]reply{listPrefix: {err: errors.New("no server")}})
	if _, _, err := ProjectSession(t.Context(), f.deps(true), "/x"); err == nil {
		t.Fatal("want error")
	}
}

func TestPlace(t *testing.T) {
	repo := t.TempDir()
	sess := "$1|" + repo + "||proj\n"
	t.Run("here", func(t *testing.T) {
		f := newFake(map[string]reply{listPrefix: {out: sess}, "tmux display-message": {out: "$1|" + repo + "\n"}})
		got, err := Place(t.Context(), f.deps(true), repo, "/wt", "%5")
		if err != nil || got != "here" {
			t.Fatalf("got %q, %v", got, err)
		}
		if slices.ContainsFunc(f.argvs(), func(a string) bool { return strings.HasPrefix(a, "tmux new-window") }) {
			t.Fatal("here must not open a window")
		}
	})
	t.Run("placed", func(t *testing.T) {
		f := newFake(map[string]reply{
			listPrefix:             {out: sess},
			"tmux display-message": {out: "$7|/elsewhere\n"},
			"tmux list-clients":    {out: "/dev/pts/1|0|100\n"},
			"tmux new-window":      {out: "@12\n"},
			"tmux switch-client":   {},
		})
		got, err := Place(t.Context(), f.deps(true), repo, "/wt", "%5")
		if err != nil || got != "placed" {
			t.Fatalf("got %q, %v", got, err)
		}
		argvs := f.argvs()
		wantTail := []string{
			"tmux new-window -P -F #{window_id} -t $1: -c /wt",
			"tmux switch-client -c /dev/pts/1 -t @12",
		}
		if !slices.Equal(argvs[len(argvs)-2:], wantTail) {
			t.Fatalf("calls = %q", argvs)
		}
	})
	t.Run("caller in another repo-rooted session", func(t *testing.T) {
		f := newFake(map[string]reply{"tmux display-message": {out: "$7|" + repo + "\n"}})
		got, err := Place(t.Context(), f.deps(true), repo, "/wt", "%5")
		if err != nil || got != "here" || len(f.calls) != 1 {
			t.Fatalf("got %q, %v, calls %q", got, err, f.argvs())
		}
	})
	t.Run("worktree is the repo: no second window", func(t *testing.T) {
		f := newFake(map[string]reply{
			listPrefix:             {out: "$1|/else||x\n"},
			"tmux display-message": {out: "$7|/elsewhere\n"},
			"tmux list-clients":    {out: "/dev/pts/1|0|100\n"},
			"tmux new-session":     {out: "$9\n"},
			"tmux switch-client":   {},
		})
		got, err := Place(t.Context(), f.deps(true), repo, repo, "%5")
		if err != nil || got != "placed" {
			t.Fatalf("got %q, %v", got, err)
		}
		if hasPrefix(f.argvs(), "tmux new-window") || f.argvs()[len(f.calls)-1] != "tmux switch-client -c /dev/pts/1 -t $9" {
			t.Fatalf("calls = %q", f.argvs())
		}
	})
	t.Run("escapes # in new-window -c", func(t *testing.T) {
		f := newFake(map[string]reply{
			listPrefix:             {out: sess},
			"tmux display-message": {out: "$7|/elsewhere\n"},
			"tmux list-clients":    {out: "/dev/pts/1|0|100\n"},
			"tmux new-window":      {out: "@12\n"},
			"tmux switch-client":   {},
		})
		if _, err := Place(t.Context(), f.deps(true), repo, "/w#t", "%5"); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(f.argvs(), "tmux new-window -P -F #{window_id} -t $1: -c /w##t") {
			t.Fatalf("calls = %q", f.argvs())
		}
	})
	for name, out := range map[string]string{"only control clients": "c1|1|5\nc2|1|9\n", "no clients": ""} {
		t.Run(name, func(t *testing.T) {
			f := newFake(map[string]reply{
				"tmux display-message": {out: "$7|/elsewhere\n"},
				"tmux list-clients -t $7 -F #{client_name}|#{client_control_mode}|#{client_activity}": {out: out},
			})
			got, err := Place(t.Context(), f.deps(true), repo, "/wt", "%5")
			if err != nil || got != "here" || len(f.calls) != 2 {
				t.Fatalf("got %q, %v, calls %q", got, err, f.argvs())
			}
		})
	}
	t.Run("mixed clients proceed", func(t *testing.T) {
		f := newFake(map[string]reply{
			listPrefix:             {out: sess},
			"tmux display-message": {out: "$7|/elsewhere\n"},
			"tmux list-clients":    {out: "c1|1|5\n/dev/pts/1|0|100\n"},
			"tmux new-window":      {out: "@12\n"},
			"tmux switch-client":   {},
		})
		if got, err := Place(t.Context(), f.deps(true), repo, "/wt", "%5"); err != nil || got != "placed" {
			t.Fatalf("got %q, %v", got, err)
		}
	})
	t.Run("newest non-control client is used", func(t *testing.T) {
		f := newFake(map[string]reply{
			listPrefix:             {out: sess},
			"tmux display-message": {out: "$7|/elsewhere\n"},
			"tmux list-clients":    {out: "/dev/pts/1|0|100\nctl|1|900\n/dev/pts/2|0|200\n"},
			"tmux new-window":      {out: "@12\n"},
			"tmux switch-client":   {},
		})
		if _, err := Place(t.Context(), f.deps(true), repo, "/wt", "%5"); err != nil {
			t.Fatal(err)
		}
		if !slices.Contains(f.argvs(), "tmux switch-client -c /dev/pts/2 -t @12") {
			t.Fatalf("calls = %q", f.argvs())
		}
	})
	t.Run("list-clients error", func(t *testing.T) {
		f := newFake(map[string]reply{
			"tmux display-message": {out: "$7|/elsewhere\n"},
			"tmux list-clients":    {err: errors.New("boom")},
		})
		if got, err := Place(t.Context(), f.deps(true), repo, "/wt", "%5"); err == nil || got != "" {
			t.Fatalf("got %q, %v", got, err)
		}
	})
	t.Run("no client", func(t *testing.T) {
		f := newFake(nil)
		if _, err := Place(t.Context(), f.deps(false), repo, "/wt", "%5"); err == nil || len(f.calls) != 0 {
			t.Fatalf("err = %v, calls = %v", err, f.calls)
		}
	})
}

func TestProjectSessionLeafSkippedAndEscaped(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "p#q")
	if err := os.Mkdir(repo, 0o755); err != nil {
		t.Fatal(err)
	}
	f := newFake(map[string]reply{
		listPrefix:         {out: "$1|" + repo + "|k|p#q\n"},
		"tmux new-session": {out: "$9\n"},
	})
	got, created, err := ProjectSession(t.Context(), f.deps(true), repo)
	if err != nil || got != "$9" || !created {
		t.Fatalf("got %q, %v, %v", got, created, err)
	}
	want := "tmux new-session -d -P -F #{session_id} -s p##q-2 -c " + strings.ReplaceAll(repo, "#", "##")
	if !slices.Contains(f.argvs(), want) {
		t.Fatalf("calls = %q, want %q", f.argvs(), want)
	}
}

func TestProjectSessionCreateRace(t *testing.T) {
	repo := t.TempDir()
	lists := 0
	f := newFake(map[string]reply{"tmux new-session": {err: errors.New("duplicate session")}})
	d := f.deps(true)
	run := d.Run
	d.Run = func(ctx context.Context, dir string, unset []string, argv ...string) (string, string, error) {
		if argv[1] == "list-sessions" {
			lists++
			if lists == 1 {
				return "", "", nil
			}
			return "$5|" + repo + "||proj\n", "", nil
		}
		return run(ctx, dir, unset, argv...)
	}
	got, created, err := ProjectSession(t.Context(), d, repo)
	if err != nil || got != "$5" || created {
		t.Fatalf("got %q, %v, %v", got, created, err)
	}
	f2 := newFake(map[string]reply{listPrefix: {}, "tmux new-session": {err: errors.New("boom")}})
	if _, _, err := ProjectSession(t.Context(), f2.deps(true), repo); err == nil {
		t.Fatal("want error when nothing appeared")
	}
}
