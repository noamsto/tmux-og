package project

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/noamsto/tmux-og/picker/probekit"
)

// CacheOK is HostCache.State of a host that answered its last probe.
const CacheOK = "ok"

// HostCache is one host's last post-Merge snapshots. SavedAt moves only when
// the host answered; CheckedAt moves on every attempt, so an unreachable host
// keeps its last rows with State saying why.
type HostCache struct {
	Host      string
	SavedAt   int64 // unix millis, the unit probekit.SavedAtStale takes
	CheckedAt int64 // unix millis of the latest attempt
	State     string
	Offline   bool // Tailscale reported the host offline, so it was not probed
	Snapshots []Snapshot
}

// cacheFile is HostCache's wire form: Snapshot.Err is an error and neither
// marshals nor unmarshals, so the file carries its text.
type cacheFile struct {
	Host      string          `json:"host"`
	SavedAt   int64           `json:"saved_at"`
	CheckedAt int64           `json:"checked_at"`
	State     string          `json:"state"`
	Offline   bool            `json:"offline,omitempty"`
	Snapshots []cacheSnapshot `json:"snapshots"`
}

type cacheSnapshot struct {
	Host          string          `json:"host"`
	Key           string          `json:"key"`
	RepoPath      string          `json:"repo_path"`
	DefaultBranch string          `json:"default_branch"`
	Worktrees     []cacheWorktree `json:"worktrees"`
	Drift         cacheDrift      `json:"drift"`
	ErrText       string          `json:"err_text,omitempty"`
}

type cacheWorktree struct {
	Path    string   `json:"path"`
	Branch  string   `json:"branch"`
	Head    string   `json:"head"`
	Windows []Window `json:"windows,omitempty"`
}

type cacheDrift struct {
	Known      bool   `json:"known"`
	Ahead      int    `json:"ahead"`
	Behind     int    `json:"behind"`
	Tracked    string `json:"tracked"`
	RemoteHead string `json:"remote_head"`
	Stale      bool   `json:"stale"`
}

// CacheDir is $XDG_CACHE_HOME/tmux-og/projects, or "" when no absolute base
// resolves.
func CacheDir() string {
	base := os.Getenv("XDG_CACHE_HOME")
	if !filepath.IsAbs(base) {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		base = filepath.Join(home, ".cache")
	}
	return filepath.Join(base, "tmux-og", "projects")
}

func cacheName(host string) string { return probekit.HostFileName(host) + ".json" }

// WriteCache stores hc as host's cache file. Every remote-derived string is
// sanitized first; the caller's value is not modified.
func WriteCache(host string, hc HostCache) {
	probekit.WriteOwnerOnlyJSON(CacheDir(), cacheName(host), toCacheFile(host, hc))
}

// ReadCache returns host's cache, or false when it is missing, untrusted, or
// the file holds a different host (HostFileName is not injective).
func ReadCache(host string) (HostCache, bool) {
	hc, ok := readCacheEntry(cacheName(host))
	if !ok || hc.Host != host {
		return HostCache{}, false
	}
	return hc, true
}

// ReadAllCaches returns every trusted host cache, sorted by host. An entry
// whose name is not its host's own file name is skipped.
func ReadAllCaches() []HostCache {
	dir := CacheDir()
	if dir == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []HostCache
	for _, e := range entries {
		name := e.Name()
		if e.Type()&os.ModeSymlink != 0 || e.IsDir() || strings.HasPrefix(name, ".tmp-") || !strings.HasSuffix(name, ".json") {
			continue
		}
		hc, ok := readCacheEntry(name)
		if !ok || cacheName(hc.Host) != name {
			continue
		}
		out = append(out, hc)
	}
	slices.SortFunc(out, func(a, b HostCache) int { return strings.Compare(a.Host, b.Host) })
	return out
}

// MarkUnreachable is prev after a failed probe: its rows and SavedAt stay,
// only State and CheckedAt move.
func MarkUnreachable(host string, prev HostCache, state string, now time.Time) HostCache {
	prev.Host = host
	prev.State = state
	prev.CheckedAt = now.UnixMilli()
	return prev
}

// Stale reports whether hc's rows are old enough to render dimmed.
func Stale(hc HostCache, now time.Time) bool {
	return probekit.SavedAtStale(hc.SavedAt, now)
}

func readCacheEntry(name string) (HostCache, bool) {
	var f cacheFile
	if !probekit.ReadOwnerOnlyJSON(CacheDir(), name, &f) {
		return HostCache{}, false
	}
	return fromCacheFile(f), true
}

func toCacheFile(host string, hc HostCache) cacheFile {
	f := cacheFile{
		Host: host, SavedAt: hc.SavedAt, CheckedAt: hc.CheckedAt,
		State: probekit.SanitizeStatusText(hc.State), Offline: hc.Offline,
		Snapshots: make([]cacheSnapshot, 0, len(hc.Snapshots)),
	}
	for _, s := range hc.Snapshots {
		cs := cacheSnapshot{
			Host: s.Host, Key: s.Key, RepoPath: s.RepoPath, DefaultBranch: s.DefaultBranch,
			Worktrees: make([]cacheWorktree, 0, len(s.Worktrees)),
			Drift: cacheDrift{
				Known: s.Drift.Known, Ahead: s.Drift.Ahead, Behind: s.Drift.Behind,
				Tracked: s.Drift.Tracked, RemoteHead: s.Drift.RemoteHead, Stale: s.Drift.Stale,
			},
		}
		if s.Err != nil {
			cs.ErrText = s.Err.Error()
		}
		for _, w := range s.Worktrees {
			cs.Worktrees = append(cs.Worktrees, cacheWorktree(w))
		}
		f.Snapshots = append(f.Snapshots, cs)
	}
	return sanitizeCacheFile(f)
}

// fromCacheFile sanitizes again: a file another process wrote is as untrusted
// as a probe.
func fromCacheFile(f cacheFile) HostCache {
	f = sanitizeCacheFile(f)
	hc := HostCache{
		Host: f.Host, SavedAt: f.SavedAt, CheckedAt: f.CheckedAt, State: f.State, Offline: f.Offline,
		Snapshots: make([]Snapshot, 0, len(f.Snapshots)),
	}
	for _, cs := range f.Snapshots {
		s := Snapshot{
			Host: cs.Host, Key: cs.Key, RepoPath: cs.RepoPath, DefaultBranch: cs.DefaultBranch,
			Drift: Drift{
				Known: cs.Drift.Known, Ahead: cs.Drift.Ahead, Behind: cs.Drift.Behind,
				Tracked: cs.Drift.Tracked, RemoteHead: cs.Drift.RemoteHead, Stale: cs.Drift.Stale,
			},
		}
		if cs.ErrText != "" {
			s.Err = errors.New(cs.ErrText)
		}
		for _, w := range cs.Worktrees {
			s.Worktrees = append(s.Worktrees, Worktree(w))
		}
		hc.Snapshots = append(hc.Snapshots, s)
	}
	return hc
}

// sanitizeCacheFile scrubs every remote-derived string except Window.Session,
// which stays raw for actions (its renderers sanitize, per Window).
func sanitizeCacheFile(f cacheFile) cacheFile {
	clean := probekit.SanitizeStatusText
	f.Host, f.State = clean(f.Host), clean(f.State)
	for i := range f.Snapshots {
		s := &f.Snapshots[i]
		s.Host, s.Key, s.RepoPath, s.DefaultBranch = clean(s.Host), clean(s.Key), clean(s.RepoPath), clean(s.DefaultBranch)
		s.Drift.Tracked, s.Drift.RemoteHead = clean(s.Drift.Tracked), clean(s.Drift.RemoteHead)
		if s.ErrText != "" {
			// An error that sanitizes to nothing must stay an error.
			if s.ErrText = clean(s.ErrText); s.ErrText == "" {
				s.ErrText = "error"
			}
		}
		for j := range s.Worktrees {
			w := &s.Worktrees[j]
			w.Path, w.Branch, w.Head = clean(w.Path), clean(w.Branch), clean(w.Head)
		}
	}
	return f
}
