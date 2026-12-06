package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/noamsto/tmux-og/picker/palette"
	"github.com/noamsto/tmux-og/picker/probekit"
)

const previewReset = "\033[0m"

type previewColors struct {
	mauve string
	green string
	dim   string
	faint string
	peach string
	teal  string
	warn  string
	text  string
	rule  string
}

func newPreviewColors(opts map[string]string, theme string) previewColors {
	thm := func(r palette.Role) string { return ansiFg(roleHexTheme(opts, theme == "light", r)) }
	return previewColors{
		mauve: thm(palette.Mauve),
		green: thm(palette.Success),
		dim:   thm(palette.Primary),
		faint: thm(palette.Quiet),
		peach: thm(palette.Highlight),
		teal:  thm(palette.Teal),
		warn:  thm(palette.Warn),
		text:  thm(palette.Text),
		rule:  thm(palette.Rule),
	}
}

func previewRule(label string, c previewColors, width int) string {
	ruleW := width
	if ruleW <= 0 {
		ruleW = 40
	}
	prefix := "── " + label + " "
	pad := max(0, ruleW-probekit.IconCellWidth(prefix))
	return c.rule + "── " + previewReset + c.faint + label + previewReset + c.rule + " " + strings.Repeat("─", pad) + previewReset
}

func finalizePreviewLines(lines []string, width, height int) string {
	if height > 0 && len(lines) > height {
		lines = lines[:height]
	}
	if width > 0 {
		for i, l := range lines {
			if l != "" {
				lines[i] = truncateVisibleWidth(l, width)
			}
		}
	}
	return strings.Join(lines, "\n")
}

// remoteCachedSession summarizes one known or cached session on a remote host.
type remoteCachedSession struct {
	name        string
	note        string
	unreachable bool
}

// remotePreviewInfo carries the fields needed to render a remote host,
// remote session, remote window, or remote directory preview.
type remotePreviewInfo struct {
	host           string
	sess           string
	winIdx         int
	winName        string
	winID          string
	winPane        string
	mirrorTarget   string
	remoteDirPath  string
	remoteDirName  string
	note           string
	restore        bool
	unreachable    bool
	needsAuth      bool
	inert          bool
	tailscaleCheck bool
	tailscaleURL   string
	sessions       []remoteCachedSession // sibling/cached sessions on this host (for host rows)
}

func appendRemoteSessionList(lines []string, sessions []remoteCachedSession, footer []string, height int, c previewColors) []string {
	rows := make([]string, 0, len(sessions))
	for _, s := range sessions {
		name := probekit.SanitizeStatusText(s.name)
		if name == "" {
			continue
		}
		nameColor := c.text
		if s.unreachable {
			nameColor = c.dim
		}
		row := "  " + nameColor + name + previewReset
		if note := probekit.SanitizeStatusText(s.note); note != "" {
			row += "  " + c.faint + note + previewReset
		}
		rows = append(rows, row)
	}
	if height > 0 {
		avail := max(0, height-len(lines)-len(footer))
		if len(rows) > avail {
			if avail == 0 {
				rows = nil
			} else {
				shown := avail - 1
				omitted := len(rows) - shown
				rows = append(rows[:shown:shown], "  "+c.faint+fmt.Sprintf("… +%d more", omitted)+previewReset)
			}
		}
	}
	lines = append(lines, rows...)
	return append(lines, footer...)
}

// renderRemotePreview renders an informative fallback preview for remote hosts,
// remote sessions, remote windows, and remote zoxide directory entries.
func renderRemotePreview(info remotePreviewInfo, opts map[string]string, theme string, width, height int) string {
	c := newPreviewColors(opts, theme)
	hostColor := hostColorFunc(opts)

	host := probekit.SanitizeStatusText(info.host)
	sess := probekit.SanitizeStatusText(info.sess)
	winName := probekit.SanitizeStatusText(info.winName)
	winID := probekit.SanitizeStatusText(info.winID)
	winPane := probekit.SanitizeStatusText(info.winPane)
	mirrorTarget := probekit.SanitizeStatusText(info.mirrorTarget)
	remoteDirPath := probekit.SanitizeStatusText(info.remoteDirPath)
	remoteDirName := probekit.SanitizeStatusText(info.remoteDirName)
	note := probekit.SanitizeStatusText(info.note)
	tailscaleURL := probekit.SanitizeStatusText(info.tailscaleURL)

	target := hostColor(host) + host + previewReset
	switch {
	case winID != "" && sess != "":
		winLabel := "/" + sess + ":" + strconv.Itoa(info.winIdx)
		if winName != "" {
			winLabel += " " + winName
		}
		target += c.text + winLabel + previewReset
	case winID != "":
		winLabel := ":" + strconv.Itoa(info.winIdx)
		if winName != "" {
			winLabel += " " + winName
		}
		target += c.text + winLabel + previewReset
	case sess != "":
		target += c.text + "/" + sess + previewReset
	}

	var badgeText, badgeColor string
	switch {
	case remoteDirPath != "":
		badgeText, badgeColor = "new remote session", c.mauve
	case mirrorTarget != "":
		badgeText, badgeColor = "mirrored", c.green
	case info.inert:
		badgeText, badgeColor = "host key changed", c.warn
	case info.tailscaleCheck:
		badgeText, badgeColor = "tailscale check", c.warn
	case info.needsAuth:
		badgeText, badgeColor = "auth needed", c.peach
	case info.unreachable:
		badgeText, badgeColor = "unreachable", c.warn
	case info.restore:
		badgeText, badgeColor = "snapshot restore", c.peach
	default:
		badgeText, badgeColor = "remote", c.teal
	}

	lines := []string{target + c.faint + "  ·  " + previewReset + badgeColor + badgeText + previewReset}

	switch {
	case remoteDirPath != "":
		lines = append(lines, "")
		if remoteDirName != "" {
			lines = append(lines, c.faint+"Session: "+previewReset+c.mauve+remoteDirName+previewReset)
		}
		lines = append(lines,
			c.text+remoteDirPath+previewReset,
			"",
			c.faint+"Remote directory preview is unavailable before connecting."+previewReset,
			c.dim+"Enter creates the session on "+host+" and opens it as a mirror"+previewReset,
		)

	case mirrorTarget != "":
		lines = append(lines,
			"",
			c.green+"Already mirrored locally as "+mirrorTarget+" — Enter switches to it."+previewReset,
		)

	case info.inert:
		lines = append(lines,
			"",
			c.warn+"The host key changed since it was last accepted."+previewReset,
			c.dim+"That is what a reinstalled host looks like — and also what an interception"+previewReset,
			c.dim+"looks like. Compare the fingerprint out of band, then fix known_hosts by hand."+previewReset,
			"",
			c.faint+"Enter does nothing here."+previewReset,
		)

	case info.tailscaleCheck:
		lines = append(lines,
			"",
			c.warn+"A Tailscale ACL check is blocking this host, not ssh auth —"+previewReset,
			c.dim+"og-remote-auth's remedy can't clear it. Enter does nothing here."+previewReset,
			"",
			c.dim+"Run this yourself in a terminal:"+previewReset,
			c.text+"  ssh "+host+previewReset,
		)
		if tailscaleURL != "" {
			lines = append(lines,
				"",
				c.faint+"(last-seen login URL, may be stale — the probe that captured it already timed out):"+previewReset,
				c.teal+tailscaleURL+previewReset,
			)
		}

	case info.needsAuth:
		lines = append(lines,
			"",
			c.peach+"Enter runs og-remote-auth:"+previewReset+" "+c.dim+"ssh takes this popup and asks for itself."+previewReset,
			c.dim+"It opens one shared connection, so the bridge and every later probe"+previewReset,
			c.dim+"reuse it without asking again."+previewReset,
		)

	case info.unreachable:
		lines = append(lines,
			"",
			c.faint+"Host is unreachable — live pane capture unavailable; showing cached info."+previewReset,
		)
		switch {
		case sess != "":
			lines = append(lines, "", c.dim+"Session: "+previewReset+c.text+sess+previewReset)
			if note != "" {
				lines = append(lines, c.dim+"Status:  "+previewReset+c.faint+note+previewReset)
			}
			lines = append(lines, "", c.dim+"Enter still attempts to connect via og-remote-open."+previewReset)
		case len(info.sessions) > 0:
			lines = append(lines,
				"",
				previewRule(fmt.Sprintf("Cached sessions (%d)", len(info.sessions)), c, width),
			)
			footer := []string{"", c.dim + "Press → to expand in list, or Enter to attempt connecting." + previewReset}
			lines = appendRemoteSessionList(lines, info.sessions, footer, height, c)
		default:
			lines = append(lines,
				"",
				c.faint+"No cached sessions recorded. Enter attempts to connect."+previewReset,
			)
		}

	default:
		lines = append(lines,
			"",
			c.faint+"Live pane capture unavailable for unbridged remote entries."+previewReset,
		)
		switch {
		case winID != "":
			winDesc := strconv.Itoa(info.winIdx)
			if winName != "" {
				winDesc += ": " + winName
			}
			lines = append(lines, "", c.dim+"Window: "+previewReset+c.text+winDesc+previewReset)
			if winPane != "" {
				lines = append(lines, c.dim+"Pane:   "+previewReset+c.faint+winPane+previewReset)
			}
			lines = append(lines, "", c.dim+"Enter runs og-remote-open (outbound ssh)."+previewReset)
		case sess != "":
			lines = append(lines, "", c.dim+"Session: "+previewReset+c.text+sess+previewReset)
			if info.restore {
				lines = append(lines, c.dim+"Restore: "+previewReset+c.peach+"tmux-remux snapshot (restores on connect)"+previewReset)
			}
			if note != "" {
				lines = append(lines, c.dim+"Info:    "+previewReset+c.faint+note+previewReset)
			}
			lines = append(lines, "", c.dim+"Enter runs og-remote-open (outbound ssh)."+previewReset)
		case len(info.sessions) > 0:
			lines = append(lines,
				"",
				previewRule(fmt.Sprintf("Sessions on %s (%d)", host, len(info.sessions)), c, width),
			)
			footer := []string{"", c.dim + "Enter runs og-remote-open (outbound ssh)." + previewReset}
			lines = appendRemoteSessionList(lines, info.sessions, footer, height, c)
		default:
			if note != "" {
				lines = append(lines, "", c.faint+note+previewReset)
			}
			lines = append(lines, "", c.dim+"Enter runs og-remote-open (outbound ssh)."+previewReset)
		}
	}

	return finalizePreviewLines(lines, width, height)
}

type gitCommit struct {
	hash    string
	relTime string
	subject string
}

type newSessionPreview struct {
	name    string
	path    string
	branch  string
	dirty   string
	commits []gitCommit
	readme  []string
	entries []string
	dirErr  bool
}

// gitLogRun reads recent commit summaries for dir with a short timeout; a test seam.
var gitLogRun = func(dir string, limit int) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	return exec.CommandContext(ctx, "git", "-C", dir, "--no-optional-locks", "log", "-n", strconv.Itoa(limit), "--format=%h\t%cr\t%s").Output() //nolint:gosec // G204: fixed binary, argv passed without a shell
}

// cachedGitLog returns recent commit summaries for dir, caching per directory
// for previewGitCacheTTL to avoid re-forking git on 400ms preview ticks.
func cachedGitLog(dir string, limit int) []gitCommit {
	if dir == "" || limit <= 0 {
		return nil
	}
	previewGitCache.mu.Lock()
	now := previewGitCache.now()
	gen := previewGitCache.gen
	if e, ok := previewGitCache.log[dir]; ok && now.Before(e.expiresAt) {
		out := slices.Clone(e.commits)
		previewGitCache.mu.Unlock()
		return out
	}
	previewGitCache.mu.Unlock()

	var commits []gitCommit
	if out, err := gitLogRun(dir, limit); err == nil {
		commits = parseGitLog(out)
	}

	previewGitCache.mu.Lock()
	if previewGitCache.gen == gen {
		if len(previewGitCache.log) >= 64 {
			now := previewGitCache.now()
			for k, v := range previewGitCache.log {
				if !now.Before(v.expiresAt) {
					delete(previewGitCache.log, k)
				}
			}
		}
		previewGitCache.log[dir] = previewGitLogEntry{
			commits:   slices.Clone(commits),
			expiresAt: previewGitCache.now().Add(previewGitCacheTTL),
		}
	}
	previewGitCache.mu.Unlock()
	return commits
}

var readmeCandidates = []string{"README.md", "README", "readme.md", "README.txt"}

// readReadmeHead reads up to maxLines sanitized lines from the first regular
// README candidate in dir, bounded to 8 KiB and opened non-blocking.
func readReadmeHead(dir string, maxLines int) []string {
	if dir == "" || maxLines <= 0 {
		return nil
	}
	for _, name := range readmeCandidates {
		p := filepath.Join(dir, name)
		f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NONBLOCK, 0) //nolint:gosec // G304: path built from fixed README candidate inside previewed directory
		if err != nil {
			continue
		}
		fi, statErr := f.Stat()
		if statErr != nil || !fi.Mode().IsRegular() {
			_ = f.Close()
			continue
		}
		data, _ := io.ReadAll(io.LimitReader(f, 8192))
		_ = f.Close()

		var out []string
		for raw := range strings.SplitSeq(string(data), "\n") {
			clean := probekit.SanitizeStatusText(raw)
			if len(out) == 0 && clean == "" {
				continue
			}
			out = append(out, clean)
			if len(out) >= maxLines {
				break
			}
		}
		for len(out) > 0 && out[len(out)-1] == "" {
			out = out[:len(out)-1]
		}
		return out
	}
	return nil
}

// readDirEntries returns up to maxEntries sanitized directory entry names in
// dir, sorted directories-first (with trailing '/') then files, skipping .git.
func readDirEntries(dir string, maxEntries int) ([]string, error) {
	if maxEntries <= 0 {
		return nil, nil
	}
	if dir == "" {
		return nil, os.ErrNotExist
	}
	dirEntries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	sort.Slice(dirEntries, func(i, j int) bool {
		di, dj := dirEntries[i].IsDir(), dirEntries[j].IsDir()
		if di != dj {
			return di
		}
		return dirEntries[i].Name() < dirEntries[j].Name()
	})
	var out []string
	for _, e := range dirEntries {
		if e.Name() == ".git" {
			continue
		}
		name := probekit.SanitizeStatusText(e.Name())
		if name == "" {
			continue
		}
		if e.IsDir() {
			name += "/"
		}
		out = append(out, name)
		if len(out) >= maxEntries {
			break
		}
	}
	return out, nil
}

func parseGitLog(out []byte) []gitCommit {
	var commits []gitCommit
	for line := range strings.SplitSeq(string(out), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) != 3 {
			continue
		}
		hash := probekit.SanitizeStatusText(parts[0])
		if hash == "" {
			continue
		}
		commits = append(commits, gitCommit{
			hash:    hash,
			relTime: probekit.SanitizeStatusText(parts[1]),
			subject: probekit.SanitizeStatusText(parts[2]),
		})
	}
	return commits
}

func shortenHomePath(p string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return p
	}
	if p == home {
		return "~"
	}
	if strings.HasPrefix(p, home+"/") {
		return "~" + p[len(home):]
	}
	return p
}

// loadNewSessionPreview inspects a zoxide directory (git status, recent commits,
// README head, or directory listing) and renders its preview card.
func loadNewSessionPreview(name, path string, opts map[string]string, theme string, width, height int) string {
	branch, dirty := sessionGitSummary(path)
	var commits []gitCommit
	if branch != "" {
		commits = cachedGitLog(path, 8)
	}
	readme := readReadmeHead(path, 24)
	var entries []string
	var dirErr bool
	if len(readme) == 0 && len(commits) < 5 {
		var err error
		entries, err = readDirEntries(path, 24)
		dirErr = err != nil
	}
	return renderNewSessionPreview(newSessionPreview{
		name:    name,
		path:    path,
		branch:  branch,
		dirty:   dirty,
		commits: commits,
		readme:  readme,
		entries: entries,
		dirErr:  dirErr,
	}, opts, theme, width, height)
}

func renderNewSessionPreview(info newSessionPreview, opts map[string]string, theme string, width, height int) string {
	c := newPreviewColors(opts, theme)

	sep := c.faint + "  ·  " + previewReset
	const sepPlainW = 5 // "  ·  "
	var headParts []string
	headParts = append(headParts, c.mauve+"New session"+previewReset)
	if name := probekit.SanitizeStatusText(info.name); name != "" {
		headParts = append(headParts, c.text+name+previewReset)
	}
	var gitSeg string
	if br := probekit.TruncateCells(probekit.SanitizeStatusText(info.branch), 28); br != "" {
		gitSeg = c.teal + "⎇ " + br + previewReset
		if dirty := probekit.SanitizeStatusText(info.dirty); dirty != "" {
			dirtyCol := c.peach
			if dirty == "clean" {
				dirtyCol = c.green
			}
			gitSeg += c.faint + " · " + previewReset + dirtyCol + dirty + previewReset
		}
	}
	// Place git branch/dirty before path so narrow previews preserve git state.
	if gitSeg != "" {
		headParts = append(headParts, gitSeg)
	}
	if path := probekit.SanitizeStatusText(shortenHomePath(info.path)); path != "" {
		appendPath := true
		if width > 0 {
			used := 0
			for _, p := range headParts {
				used += visibleWidth(p) + sepPlainW
			}
			avail := width - used
			if avail < 8 {
				appendPath = false
			} else if probekit.IconCellWidth(path) > avail {
				path = probekit.TruncateCells(path, avail)
			}
		}
		if appendPath {
			headParts = append(headParts, c.faint+path+previewReset)
		}
	}

	lines := []string{strings.Join(headParts, sep), ""}

	budget := height
	if budget <= 0 {
		budget = 16
	}

	if len(info.commits) > 0 {
		rem := max(0, budget-len(lines))
		if rem >= 2 {
			maxCommits := min(len(info.commits), rem-1)
			if len(info.readme) > 0 {
				maxCommits = min(maxCommits, min(5, max(1, rem/2)))
			}
			shown := info.commits[:maxCommits]
			type cleanCommit struct{ hash, relTime, subject string }
			rows := make([]cleanCommit, len(shown))
			hashW, timeW := 0, 0
			for i, cm := range shown {
				rows[i] = cleanCommit{
					hash:    probekit.SanitizeStatusText(cm.hash),
					relTime: probekit.SanitizeStatusText(cm.relTime),
					subject: probekit.SanitizeStatusText(cm.subject),
				}
				hashW = max(hashW, probekit.IconCellWidth(rows[i].hash))
				timeW = max(timeW, probekit.IconCellWidth(rows[i].relTime))
			}
			lines = append(lines, previewRule("Recent commits", c, width))
			for _, r := range rows {
				hPad := strings.Repeat(" ", max(0, hashW-probekit.IconCellWidth(r.hash)))
				tPad := strings.Repeat(" ", max(0, timeW-probekit.IconCellWidth(r.relTime)))
				lines = append(lines, c.peach+r.hash+previewReset+hPad+"  "+c.faint+r.relTime+previewReset+tPad+"  "+c.text+r.subject+previewReset)
			}
		}
	}

	rem := max(0, budget-len(lines))
	switch {
	case len(info.readme) > 0 && rem >= 2:
		if len(info.commits) > 0 && rem >= 3 {
			lines = append(lines, "")
		}
		lines = append(lines, previewRule("README", c, width))
		take := min(len(info.readme), max(0, budget-len(lines)))
		for _, rl := range info.readme[:take] {
			clean := probekit.SanitizeStatusText(rl)
			if clean == "" {
				lines = append(lines, "")
			} else {
				lines = append(lines, c.text+clean+previewReset)
			}
		}

	case len(info.entries) > 0 && rem >= 2:
		if len(info.commits) > 0 && rem >= 3 {
			lines = append(lines, "")
		}
		lines = append(lines, previewRule("Files", c, width))
		take := min(len(info.entries), max(0, budget-len(lines)))
		for _, entry := range info.entries[:take] {
			clean := probekit.SanitizeStatusText(entry)
			if clean == "" {
				continue
			}
			col := c.text
			if strings.HasSuffix(clean, "/") {
				col = c.teal
			}
			lines = append(lines, col+clean+previewReset)
		}

	case len(info.commits) == 0 && len(info.readme) == 0 && len(info.entries) == 0:
		msg := "(empty directory)"
		if info.dirErr {
			msg = "(directory unavailable)"
		}
		lines = append(lines, c.faint+msg+previewReset)
	}

	return finalizePreviewLines(lines, width, height)
}
