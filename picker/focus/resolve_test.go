package focus

import (
	"strings"
	"testing"

	"github.com/noamsto/tmux-og/picker/project"
)

func TestResolveRepo(t *testing.T) {
	snaps := []project.Snapshot{
		{Key: "github.com/noamsto/tmux-og", RepoPath: "/r/tmux-og"},
		{Key: "github.com/noamsto/dots", RepoPath: "/r/dots"},
		{Key: "gitlab.com/other/dots", RepoPath: "/r/other-dots"},
	}
	gitDot := func(p string) (bool, bool) { return p == "/abs/repo" || p == "/abs/linked", p == "/abs/repo" }
	tests := []struct {
		name, repo, want, errHas string
	}{
		{"absolute git path", "/abs/repo", "/abs/repo", ""},
		{"absolute linked worktree", "/abs/linked", "", "pass its main checkout"},
		{"absolute non-git", "/abs/nope", "", "not a git checkout"},
		{"exact key", "github.com/noamsto/dots", "/r/dots", ""},
		{"owner/repo suffix", "noamsto/tmux-og", "/r/tmux-og", ""},
		{"owner/repo case-insensitive", "NoamSto/TMUX-OG", "/r/tmux-og", ""},
		{"bare unique", "tmux-og", "/r/tmux-og", ""},
		{"bare ambiguous", "dots", "", "github.com/noamsto/dots, gitlab.com/other/dots"},
		{"owner disambiguates", "other/dots", "/r/other-dots", ""},
		{"bare no partial match", "mux-og", "", "mux-og is not checked out on this host"},
		{"unknown", "nope", "", "pass an absolute path"},
		{"unknown host key", "github.com/x/y", "", "github.com/x/y is not checked out"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ResolveRepo(tc.repo, snaps, true, gitDot)
			if tc.errHas != "" {
				if err == nil || !strings.Contains(err.Error(), tc.errHas) {
					t.Fatalf("err = %v, want containing %q", err, tc.errHas)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("got %q, %v; want %q", got, err, tc.want)
			}
		})
	}
}

func TestResolveRepoNoSnapshot(t *testing.T) {
	gitDot := func(string) (bool, bool) { return true, true }
	_, err := ResolveRepo("tmux-og", nil, false, gitDot)
	if err == nil || !strings.Contains(err.Error(), "no project snapshot on this host for tmux-og (run og project refresh") {
		t.Fatalf("err = %v", err)
	}
	if got, err := ResolveRepo("/abs", nil, false, gitDot); err != nil || got != "/abs" {
		t.Fatalf("absolute path needs no snapshot: %q, %v", got, err)
	}
}
