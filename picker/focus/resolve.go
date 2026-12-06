package focus

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/noamsto/tmux-og/picker/project"
)

// ResolveRepo maps a user-typed repo to its main checkout. An absolute path is taken as-is when its
// .git is a directory (a linked worktree's .git file is refused); otherwise repo matches a snapshot Key: exactly (host/owner/repo), by owner/repo
// suffix, or by bare name when exactly one Key ends in it.
//
// haveSnap is whether a project snapshot exists on this host; gitDot reports whether <p>/.git exists
// and whether it is a directory.
func ResolveRepo(repo string, snaps []project.Snapshot, haveSnap bool, gitDot func(string) (exists, isDir bool)) (string, error) {
	if filepath.IsAbs(repo) {
		exists, isDir := gitDot(repo)
		if !exists {
			return "", fmt.Errorf("og focus: %s is not a git checkout", repo)
		}
		if !isDir {
			return "", fmt.Errorf("og focus: %s is a linked worktree; pass its main checkout", repo)
		}
		return repo, nil
	}
	if !haveSnap {
		return "", fmt.Errorf("og focus: no project snapshot on this host for %s (run og project refresh, or pass an absolute checkout path)", repo)
	}
	var hits []project.Snapshot
	switch strings.Count(repo, "/") {
	case 2:
		for _, s := range snaps {
			if s.Key == repo {
				hits = append(hits, s)
			}
		}
	default:
		for _, s := range snaps {
			if strings.EqualFold(s.Key, repo) || strings.HasSuffix(strings.ToLower(s.Key), "/"+strings.ToLower(repo)) {
				hits = append(hits, s)
			}
		}
	}
	switch len(hits) {
	case 0:
		return "", fmt.Errorf("og focus: %s is not checked out on this host (pass an absolute path to a checkout)", repo)
	case 1:
		return hits[0].RepoPath, nil
	}
	keys := make([]string, len(hits))
	for i, s := range hits {
		keys[i] = s.Key
	}
	return "", fmt.Errorf("og focus: %s is ambiguous: %s", repo, strings.Join(keys, ", "))
}
