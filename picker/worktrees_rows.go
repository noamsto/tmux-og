package main

import (
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/noamsto/tmux-og/picker/probekit"
	"github.com/noamsto/tmux-og/picker/project"
)

type wtState int

const (
	wtClosed wtState = iota
	wtOpen
	wtOpenElsewhere
)

// wtRow is one worktree of the chosen project on one host. host, branch and
// stateSession are display-safe; rawHost and rawBranch are the cache's strings
// for actions. path is the cache's own (already sanitized, SafePath-shaped).
type wtRow struct {
	host, rawHost string
	path          string
	branch        string // display; "" when detached
	rawBranch     string
	badge         string
	state         wtState
	// stateHost and stateSession name where an open-elsewhere row is open.
	stateHost, stateSession string
	dup                     []string // other hosts holding this branch, sorted
	dim, detached           bool
}

func (r wtRow) stateText() string {
	switch r.state {
	case wtOpen:
		return "open"
	case wtOpenElsewhere:
		return "open on " + r.stateHost + " (" + r.stateSession + ")"
	case wtClosed:
	}
	return "closed"
}

func (r wtRow) dupText() string {
	if len(r.dup) == 0 {
		return ""
	}
	return "⚠ also on " + strings.Join(r.dup, ", ")
}

// wtSection is one host's rows. word is "" when fresh, else "unreachable",
// "offline", "cached <age>" or the snapshot's error text. err marks a snapshot
// error: the cache holds no checkout of the project on that host.
type wtSection struct {
	host, rawHost, drift, word string
	dim, err                   bool
	rows                       []wtRow
}

type localWin struct {
	session, window, project string
	mirror                   bool
	host                     string
	issue, pr                string
	path                     string
}

// localRead is one local tmux read: session names by id and every window.
type localRead struct {
	sessions map[string]string
	windows  []localWin
}

const localReadFields = 11

var (
	sessionIDRe = regexp.MustCompile(`^\$[0-9]+$`)
	windowIDRe  = regexp.MustCompile(`^@[0-9]+$`)
)

// worktreeLocalArgv is the single tmux exec behind localRead. The path comes
// last: SafePath rejects `|`, so a wrong field count drops the row.
func worktreeLocalArgv() []string {
	return []string{
		"list-sessions", "-F", "S|#{session_id}|#{session_name}", ";",
		"list-windows", "-a", "-F",
		"W|#{session_id}|#{window_id}|#{@og_project}|#{@bridge_win}|#{@bridge_host}" +
			"|#{@issue_id}|#{@pr_number}|#{@bridge_issue_id}|#{@bridge_pr_number}" +
			"|#{?#{@bridge_win},#{@bridge_dir},#{@git_root}}",
	}
}

func parseLocalRead(out string) localRead {
	lr := localRead{sessions: map[string]string{}}
	for line := range strings.SplitSeq(out, "\n") {
		switch {
		case strings.HasPrefix(line, "S|"):
			f := strings.SplitN(line, "|", 3)
			if len(f) == 3 && sessionIDRe.MatchString(f[1]) {
				lr.sessions[f[1]] = f[2]
			}
		case strings.HasPrefix(line, "W|"):
			f := strings.Split(line, "|")
			if len(f) != localReadFields || !sessionIDRe.MatchString(f[1]) || !windowIDRe.MatchString(f[2]) || !project.SafePath(f[10]) {
				continue
			}
			w := localWin{session: f[1], window: f[2], mirror: f[4] != "", host: f[5], path: f[10]}
			if k, ok := project.NormalizeKey(f[3]); ok && k == f[3] {
				w.project = k
			}
			w.issue, w.pr = f[6], f[7]
			if w.mirror {
				w.issue, w.pr = f[8], f[9]
			}
			lr.windows = append(lr.windows, w)
		}
	}
	return lr
}

// hub is the session whose windows carry @og_project == key.
func (lr localRead) hub(key string) (id string, ok bool) {
	for _, w := range lr.windows {
		if w.project == key {
			return w.session, true
		}
	}
	return "", false
}

func (lr localRead) sessionName(id string) string {
	if n, ok := lr.sessions[id]; ok {
		return n
	}
	return id
}

// match returns the window at path on host ("" = a local, non-mirror window),
// preferring one in the hub.
func (lr localRead) match(host, path, hubID string, hasHub bool) (localWin, bool) {
	var first localWin
	found := false
	for _, w := range lr.windows {
		if w.path != path || w.mirror != (host != "") || (w.mirror && w.host != host) {
			continue
		}
		if hasHub && w.session == hubID {
			return w, true
		}
		if !found {
			first, found = w, true
		}
	}
	return first, found
}

func badgeText(issue, pr string) string {
	var parts []string
	if i := probekit.DisplayName(issue); i != "" {
		parts = append(parts, i)
	}
	if p := probekit.SanitizeStatusText(pr); p != "" {
		parts = append(parts, "#"+p)
	}
	return strings.Join(parts, " ")
}

func projectKeysInCaches(caches []project.HostCache) []string {
	var keys []string
	for _, hc := range caches {
		for _, s := range hc.Snapshots {
			if s.Key != "" {
				keys = append(keys, s.Key)
			}
		}
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

// wtOrder lists the caches holding key: local, then hosts in order, then the
// rest sorted by host.
func wtOrder(caches []project.HostCache, key string, hosts []string) []project.HostCache {
	var held []project.HostCache
	for _, hc := range caches {
		if indexSnapshot(hc.Snapshots, key) >= 0 {
			held = append(held, hc)
		}
	}
	rank := func(h string) int {
		if h == project.LocalHost {
			return 0
		}
		if i := slices.Index(hosts, h); i >= 0 {
			return i + 1
		}
		return len(hosts) + 1
	}
	slices.SortStableFunc(held, func(a, b project.HostCache) int {
		if ra, rb := rank(a.Host), rank(b.Host); ra != rb {
			return ra - rb
		}
		return strings.Compare(a.Host, b.Host)
	})
	return held
}

func buildWorktreeSections(caches []project.HostCache, key string, hosts []string, local localRead, now time.Time) []wtSection {
	hubID, hasHub := local.hub(key)
	hubName := ""
	if hasHub {
		hubName = local.sessionName(hubID)
	}
	var out []wtSection
	for _, hc := range wtOrder(caches, key, hosts) {
		s := hc.Snapshots[indexSnapshot(hc.Snapshots, key)]
		sec := wtSection{host: probekit.SanitizeStatusText(hc.Host), rawHost: hc.Host}
		stale := project.Stale(hc, now)
		switch {
		case hc.Offline:
			sec.word = "offline"
		case hc.State != project.CacheOK:
			sec.word = "unreachable"
		case stale:
			sec.word = "cached " + strings.TrimSuffix(formatSnapshotAge(hc.SavedAt, now), " ago")
		}
		sec.dim = sec.word != ""
		if s.Err != nil {
			if sec.word == "" {
				sec.word = probekit.SanitizeStatusText(s.Err.Error())
			}
			sec.dim, sec.err = true, true
			out = append(out, sec)
			continue
		}
		sec.drift = probekit.SanitizeStatusText(s.DriftChip())
		for _, w := range s.Worktrees {
			if w.Path == "" || (w.Path == s.RepoPath && w.Head == "" && w.Branch == "") {
				continue
			}
			row := wtRow{
				host: sec.host, rawHost: hc.Host, path: w.Path,
				branch: probekit.SanitizeStatusText(w.Branch), rawBranch: w.Branch,
				detached: w.Branch == "", dim: sec.dim,
			}
			if hc.Host == project.LocalHost {
				wtLocalState(&row, w, local, hubID, hasHub, hubName)
			} else {
				wtRemoteState(&row, w, hc.Host, key, local, hubID, hasHub)
			}
			row.dup = wtDuplicates(caches, hc.Host, key, w.Branch)
			sec.rows = append(sec.rows, row)
		}
		slices.SortFunc(sec.rows, func(a, b wtRow) int {
			if c := strings.Compare(a.rawBranch, b.rawBranch); c != 0 {
				return c
			}
			return strings.Compare(a.path, b.path)
		})
		out = append(out, sec)
	}
	return out
}

func wtLocalState(row *wtRow, w project.Worktree, local localRead, hubID string, hasHub bool, hubName string) {
	if lw, ok := local.match("", w.Path, hubID, hasHub); ok {
		row.badge = badgeText(lw.issue, lw.pr)
		if hasHub && lw.session == hubID {
			row.state = wtOpen
			return
		}
		row.state, row.stateHost, row.stateSession = wtOpenElsewhere, project.LocalHost, probekit.DisplayName(local.sessionName(lw.session))
		return
	}
	for _, win := range w.Windows {
		if hasHub && win.Session == hubName {
			row.state = wtOpen
			return
		}
	}
	if len(w.Windows) > 0 {
		row.state, row.stateHost, row.stateSession = wtOpenElsewhere, project.LocalHost, probekit.DisplayName(w.Windows[0].Session)
	}
}

func wtRemoteState(row *wtRow, w project.Worktree, host, key string, local localRead, hubID string, hasHub bool) {
	mw, mirrored := local.match(host, w.Path, hubID, hasHub)
	if mirrored {
		row.badge = badgeText(mw.issue, mw.pr)
	}
	leaf := project.LeafName(key)
	for _, win := range w.Windows {
		if win.Session == leaf {
			row.state = wtOpen
			return
		}
	}
	if mirrored && hasHub && mw.session == hubID {
		row.state = wtOpen
		return
	}
	if len(w.Windows) > 0 {
		row.state, row.stateHost, row.stateSession = wtOpenElsewhere, row.host, probekit.DisplayName(w.Windows[0].Session)
	}
}

// wtDuplicates is project.Duplicates' rule applied to one row: the other
// hosts, with no snapshot error, that check out the same non-empty branch.
func wtDuplicates(caches []project.HostCache, host, key, branch string) []string {
	if branch == "" {
		return nil
	}
	var out []string
	for _, hc := range caches {
		if hc.Host == host {
			continue
		}
		i := indexSnapshot(hc.Snapshots, key)
		if i < 0 || hc.Snapshots[i].Err != nil {
			continue
		}
		if slices.ContainsFunc(hc.Snapshots[i].Worktrees, func(w project.Worktree) bool { return w.Branch == branch }) {
			out = append(out, probekit.SanitizeStatusText(hc.Host))
		}
	}
	slices.Sort(out)
	return out
}
