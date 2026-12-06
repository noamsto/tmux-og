package focus

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/noamsto/tmux-og/picker/project"
)

// ResolveRepo maps a user-typed repo to its main checkout. An absolute path is taken as-is when it
// is a git dir; otherwise repo matches a snapshot Key: exactly (host/owner/repo), by owner/repo
// suffix, or by bare name when exactly one Key ends in it.
func ResolveRepo(repo string, snaps []project.Snapshot, isGitDir func(string) bool) (string, error) {
	if filepath.IsAbs(repo) {
		if !isGitDir(repo) {
			return "", fmt.Errorf("og focus: %s is not a git checkout", repo)
		}
		return repo, nil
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
