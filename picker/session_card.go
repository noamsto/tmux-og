package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/noamsto/tmux-og/picker/claudestatus"
	"github.com/noamsto/tmux-og/picker/palette"
	"github.com/noamsto/tmux-og/picker/probekit"
)

// cardSepSeq makes each card call's separator unique. The rows carry pane paths
// a process in any pane controls, so a fixed separator could be forged to
// split the output early; an unpredictable one cannot.
var cardSepSeq atomic.Uint64

// newCardSep returns a separator no pane can have printed ahead of time.
func newCardSep() string {
	return fmt.Sprintf("@@og-card-%d-%d-%d@@", os.Getpid(), time.Now().UnixNano(), cardSepSeq.Add(1))
}

// cardRowFields is windowsFormat's 38 fields plus window_activity, pane_id and
// @bridge_placed.
// The count is exact so a '|' in a path or name fails the row closed, like the
// window picker's parse.
const cardRowFields = 41

// sessionCardArgv builds the card's single tmux invocation: the session's pane
// rows, then its attached count and path. sess is addressed `=name:`: a
// bare `=name` falls back to a window/pane match, so a vanished numeric-named
// session would list another session's panes instead of failing the chain.
func sessionCardArgv(sess, sep string) []string {
	return []string{
		"list-panes", "-s", "-t", "=" + sess + ":", "-f", notModalFilter, "-F",
		windowsFormat + "|#{window_activity}|#{pane_id}|#{@bridge_placed}",
		";", "display-message", "-p", sep,
		";", "display-message", "-p", "-t", "=" + sess + ":", "#{session_attached}|#{session_path}",
	}
}

// cardWindow is one roster line's data.
type cardWindow struct {
	w        windowData
	activity int64
	detail   string // second line for a blocked agent, "" when none
	placed   bool   // a mirror window placed into this (non-mirror) session
}

// sessionCard is everything renderSessionCard draws.
type sessionCard struct {
	name        string
	path        string
	attached    int
	gitBranch   string
	gitDirty    string
	paneContent string
	paneErr     bool
	windows     []cardWindow
}

var cardPaneIDRe = regexp.MustCompile(`^[0-9]+$`)

// parseSessionCard turns sessionCardArgv's output into a card. ok is false
// when the output is not the expected two sections or has no window rows.
func parseSessionCard(out, sep string) (card sessionCard, panes map[string]paneMapping, ok bool) {
	rowsPart, pathPart, found := strings.Cut("\n"+out, "\n"+sep+"\n")
	if !found {
		return sessionCard{}, nil, false
	}

	var rows []string
	activity := map[int]int64{}
	placed := map[int]bool{}
	panes = map[string]paneMapping{}
	for line := range strings.SplitSeq(strings.TrimSpace(rowsPart), "\n") {
		parts := strings.Split(line, "|")
		if len(parts) != cardRowFields || strings.ContainsRune(line, 0x1b) {
			continue
		}
		idx, err := strconv.Atoi(parts[1])
		if err != nil {
			continue
		}
		if a, err := strconv.ParseInt(parts[38], 10, 64); err == nil {
			activity[idx] = max(activity[idx], a)
		}
		if id := strings.TrimPrefix(parts[39], "%"); cardPaneIDRe.MatchString(id) {
			panes[id] = paneMapping{session: parts[0], winIdx: idx}
		}
		if parts[40] == "1" {
			placed[idx] = true
		}
		rows = append(rows, strings.Join(parts[:38], "|"))
	}
	if len(rows) == 0 {
		return sessionCard{}, nil, false
	}

	windows := windowsFromRows(rows)
	sort.SliceStable(windows, func(i, j int) bool { return windows[i].index < windows[j].index })
	card.windows = make([]cardWindow, len(windows))
	for i, w := range windows {
		card.windows[i] = cardWindow{w: w, activity: activity[w.index], placed: placed[w.index]}
	}
	card.name = windows[0].session
	trimmed := strings.TrimSpace(pathPart)
	if aStr, p, hasAttached := strings.Cut(trimmed, "|"); hasAttached {
		if n, err := strconv.Atoi(aStr); err == nil && n >= 0 {
			card.attached = n
			card.path = p
		} else {
			card.path = trimmed
		}
	} else {
		card.path = trimmed
	}
	// A mirror's own session_path is the launcher's cwd.
	if !card.windows[0].placed && card.windows[0].w.bridgeWin {
		card.path = card.windows[0].w.path
	}
	return card, panes, true
}

// attachCardAgents merges agent state into the card's windows and, for a
// window whose agent is blocked, reads the pane's task self-report as the
// detail line. Reads only trusted local state files; no forks.
func attachCardAgents(windows []cardWindow, panes map[string]paneMapping) {
	if len(windows) == 0 {
		return
	}
	root := claudestatus.Dir()
	if !claudestatus.Trusted(root) {
		return
	}
	agentPanes := collectAgentPanesFrom(
		filepath.Join(root, "panes"), filepath.Join(root, "screen"), filepath.Join(root, "issues"),
		panes, time.Now().Unix(),
	)
	byWin := aggregateAgentByWindow(agentPanes)
	// The lowest pane id wins, so the detail does not flip with map order.
	sort.Slice(agentPanes, func(i, j int) bool {
		a, _ := strconv.Atoi(agentPanes[i].paneID)
		b, _ := strconv.Atoi(agentPanes[j].paneID)
		return a < b
	})
	for i := range windows {
		cw := &windows[i]
		w := &cw.w
		cc, ok := byWin[fmt.Sprintf("%s:%d", w.session, w.index)]
		if !ok {
			continue
		}
		w.agent = *cc
		state := agentPriority(*cc)
		if state != "waiting" && state != "denied" && state != "error" {
			continue
		}
		for _, p := range agentPanes {
			if p.session != w.session || p.winIdx != w.index || p.state != state || !cardPaneIDRe.MatchString(p.paneID) {
				continue
			}
			task := ""
			task = readCardTask(filepath.Join(root, "tasks", p.paneID))
			cw.detail = agentStateLabel[state]
			if task != "" {
				cw.detail += " · " + task
			}
			break
		}
	}
}

// readCardTask reads a task self-report: regular files only, 4 KiB at most, so
// a FIFO or an oversized file cannot stall or bloat the preview.
func readCardTask(path string) string {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0) //nolint:gosec // G304: path built from a validated numeric pane id under the trusted status dir
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		return ""
	}
	data, _ := io.ReadAll(io.LimitReader(f, 4096))
	return probekit.SanitizeStatusText(string(data))
}

// cardRun runs the card's tmux invocation; a test seam.
var cardRun = func(argv []string) ([]byte, error) {
	return exec.Command("tmux", argv...).Output() //nolint:gosec // G204: fixed binary, argv passed without a shell
}

// sessionBridgeHost returns the remote host name when windows represent a
// remote mirror session, ignoring placed remote windows inside a local session.
func sessionBridgeHost(windows []cardWindow) string {
	for _, cw := range windows {
		if !cw.placed && cw.w.bridgeHost != "" {
			return cw.w.bridgeHost
		}
	}
	return ""
}

// loadSessionCard fetches and renders the card for sess. ok is false when
// tmux failed the chain or returned no windows, and the caller falls back to
// the plain pane capture.
func loadSessionCard(sess string, opts map[string]string, theme string, width, height int) (string, bool) {
	sep := newCardSep()
	out, err := cardRun(sessionCardArgv(sess, sep))
	if err != nil {
		return "", false
	}
	card, panes, ok := parseSessionCard(string(out), sep)
	if !ok {
		return "", false
	}
	attachCardAgents(card.windows, panes)
	if sessionBridgeHost(card.windows) == "" {
		card.gitBranch, card.gitDirty = sessionGitSummary(card.path)
	}
	capTarget := selfCaptureTarget(sess)
	if capTarget == sess {
		capTarget = "=" + sess + ":"
	}
	if capOut, err := previewCapture(capTarget); err != nil {
		card.paneErr = true
	} else {
		cleaned := stripStringEscapes(string(capOut))
		rows := trimBlankRows(strings.Split(cleaned, "\n"))
		card.paneContent = strings.Join(rows, "\n")
	}
	return renderSessionCard(card, opts, theme, width, height, time.Now().Unix()), true
}

// cardAge is a compact last-activity age ("now", "5m", "3h", "2d"); the window
// roster has no room for formatSnapshotAge's " ago".
func cardAge(now, ts int64) string {
	if ts <= 0 {
		return ""
	}
	d := time.Duration(now-ts) * time.Second
	switch {
	case d < time.Minute:
		return "now"
	case d < time.Hour:
		return strconv.Itoa(int(d/time.Minute)) + "m"
	case d < 24*time.Hour:
		return strconv.Itoa(int(d/time.Hour)) + "h"
	}
	return strconv.Itoa(int(d/(24*time.Hour))) + "d"
}

// renderSessionCard draws the 3-band session preview card at width×height cells.
// Every untrusted string passes probekit.SanitizeStatusText or stripStringEscapes
// before it is sized or coloured, and every emitted line is clamped to width.
func renderSessionCard(c sessionCard, opts map[string]string, theme string, width, height int, now int64) string {
	if width <= 0 {
		return ""
	}
	thm := func(r palette.Role) string { return ansiFg(roleHexTheme(opts, theme == "light", r)) }
	cMauve := thm(palette.Mauve)
	cGreen := thm(palette.Success)
	cDim := thm(palette.Primary)
	cFaint := thm(palette.Quiet)
	cPeach := thm(palette.Highlight)
	cTeal := thm(palette.Teal)
	cText := thm(palette.Text)
	cRule := thm(palette.Rule)
	prCols := prColors{
		success: cGreen, failure: thm(palette.Warn), pending: cPeach, merged: cMauve,
		closed: thm(palette.Muted), required: thm(palette.Muted),
		underline: "\033[4m", reset: "\033[0m",
	}
	const reset = "\033[0m"
	const dim = "\033[2m"
	clamp := func(s string) string { return truncateVisibleWidth(s, width) }
	hostColor := hostColorFunc(opts)

	// Band 1: compact session context header (no path duplication).
	host := probekit.SanitizeStatusText(sessionBridgeHost(c.windows))
	count := fmt.Sprintf("%d windows", len(c.windows))
	if len(c.windows) == 1 {
		count = "1 window"
	}
	hostSeg := cFaint + "local" + reset
	if host != "" {
		hostSeg = hostColor(host) + host + reset
	}
	attachedSeg := cFaint + "detached" + reset
	if c.attached > 0 {
		attachedSeg = cGreen + fmt.Sprintf("%d attached", c.attached) + reset
	}
	headParts := []string{
		cMauve + probekit.TruncateCells(probekit.SanitizeStatusText(sessionDisplayName(c.name, host)), max(width, 1)) + reset,
		cDim + count + reset,
		hostSeg,
		attachedSeg,
	}
	if br := probekit.TruncateCells(probekit.SanitizeStatusText(c.gitBranch), 28); br != "" {
		gitSeg := cTeal + "⎇ " + br + reset
		if dirty := probekit.SanitizeStatusText(c.gitDirty); dirty != "" {
			dirtyCol := cPeach
			if dirty == "clean" {
				dirtyCol = cGreen
			}
			gitSeg += " " + dirtyCol + dirty + reset
		}
		headParts = append(headParts, gitSeg)
	}
	if agents := formatSessionAgents(c.windows, theme, reset); agents != "" {
		headParts = append(headParts, agents)
	}
	lines := []string{clamp(strings.Join(headParts, cFaint+"  ·  "+reset)), ""}

	// Band 2: labelled window table.
	if len(c.windows) > 0 {
		type cardLine struct {
			idx, marker, name, host, hostColor, running, branch, badge, age, detail string
			runningDW, badgeDW                                                      int
		}
		rows := make([]cardLine, len(c.windows))
		idxDW, nameDW, hostDW, runningDW, branchDW, badgeDW, ageDW := 0, 0, 0, 0, 0, 0, 0
		hasHost := false
		allBridge := true
		anyBridge := false
		for i, cw := range c.windows {
			w := cw.w
			r := &rows[i]
			r.idx = strconv.Itoa(w.index)
			if w.active && len(c.windows) > 1 {
				r.marker = cGreen + "▸" + reset
			} else {
				r.marker = " "
			}
			r.name = probekit.TruncateCells(probekit.SanitizeStatusText(w.name), 24)
			if cw.placed {
				hasHost = true
				full := probekit.SanitizeStatusText(w.bridgeHost)
				r.host, r.hostColor = probekit.TruncateCells(full, 12), hostColor(full)
			}
			r.running, r.runningDW = formatWindowRunning(w.procs, w.agent, theme, dim, reset)
			if w.bridgeWin {
				anyBridge = true
			} else {
				allBridge = false
			}
			br := w.branch
			if w.bridgeWin {
				br = w.bridgeName
			}
			r.branch = probekit.TruncateCells(probekit.SanitizeStatusText(br), 28)
			var badge []string
			if id := probekit.TruncateCells(strings.TrimSpace(probekit.SanitizeStatusText(w.labelID)), 16); id != "" {
				badge = append(badge, cMauve+id+reset)
				r.badgeDW += probekit.IconCellWidth(id)
			}
			pr := probekit.TruncateCells(probekit.SanitizeStatusText(w.prPlain), 14)
			if b := colorPRBadge(pr, w.prState, w.prCheck, w.prMergeable, w.prReview, w.prAutoMerge, prCols); b != "" {
				badge = append(badge, b)
				r.badgeDW += probekit.IconCellWidth(strings.TrimSpace(pr))
			}
			if len(badge) == 2 {
				r.badgeDW++
			}
			r.badge = strings.Join(badge, " ")
			r.age = cardAge(now, cw.activity)
			if cw.detail != "" {
				r.detail = probekit.SanitizeStatusText(cw.detail)
			}
			idxDW = max(idxDW, len(r.idx))
			nameDW = max(nameDW, probekit.IconCellWidth(r.name))
			hostDW = max(hostDW, probekit.IconCellWidth(r.host))
			runningDW = max(runningDW, r.runningDW)
			branchDW = max(branchDW, probekit.IconCellWidth(r.branch))
			badgeDW = max(badgeDW, r.badgeDW)
			ageDW = max(ageDW, len(r.age))
		}

		branchHeader := "Branch"
		if allBridge {
			branchHeader = "Remote"
		} else if anyBridge {
			branchHeader = "Branch/Remote"
		}
		idxDW = max(idxDW, probekit.IconCellWidth("#"))
		nameDW = max(nameDW, probekit.IconCellWidth("Window"))
		if hasHost {
			hostDW = max(hostDW, probekit.IconCellWidth("Host"))
		}
		if runningDW > 0 {
			runningDW = max(runningDW, probekit.IconCellWidth("Running"))
		}
		if branchDW > 0 {
			branchDW = max(branchDW, probekit.IconCellWidth(branchHeader))
		}
		if badgeDW > 0 {
			badgeDW = max(badgeDW, probekit.IconCellWidth("PR"))
		}
		if ageDW > 0 {
			ageDW = max(ageDW, probekit.IconCellWidth("Act"))
		}

		fixed := func() int {
			n := idxDW + 1 + 1 // idx, gap, marker
			for _, w := range []int{nameDW, hostDW, runningDW, branchDW, badgeDW, ageDW} {
				if w > 0 {
					n += 1 + w
				}
			}
			return n
		}
		for over := fixed() - width; over > 0; over = fixed() - width {
			switch {
			case branchDW > 8:
				branchDW = max(8, branchDW-over)
			case nameDW > 8:
				nameDW = max(8, nameDW-over)
			case runningDW > 10:
				runningDW = max(10, runningDW-over)
			case branchDW > 0:
				branchDW = 0
			default:
				over = 0
			}
			if over == 0 {
				break
			}
		}

		// Column header.
		var hb strings.Builder
		hb.WriteString(cFaint + strings.Repeat(" ", max(0, idxDW-1)) + "#" + reset + "  ")
		hcell := func(label string, col int) {
			if col == 0 {
				return
			}
			t := probekit.TruncateCells(label, max(col, 1))
			dw := probekit.IconCellWidth(t)
			hb.WriteString(" " + cFaint + t + reset + strings.Repeat(" ", max(0, col-dw)))
		}
		hcell("Window", nameDW)
		hcell("Host", hostDW)
		hcell("Running", runningDW)
		hcell(branchHeader, branchDW)
		hcell("PR", badgeDW)
		if ageDW > 0 {
			hb.WriteString(" " + strings.Repeat(" ", max(0, ageDW-probekit.IconCellWidth("Act"))) + cFaint + "Act" + reset)
		}
		lines = append(lines, clamp(hb.String()))

		type renderedWin struct {
			row    string
			detail string
		}
		winBlocks := make([]renderedWin, len(rows))
		totalRoster := 0
		for i, r := range rows {
			var b strings.Builder
			b.WriteString(cFaint + strings.Repeat(" ", max(0, idxDW-len(r.idx))) + r.idx + reset + " " + r.marker)
			cell := func(s string, dw, col int, color string) {
				if col == 0 {
					return
				}
				s = strings.TrimRight(s, " ")
				b.WriteString(" ")
				if color != "" && s != "" {
					b.WriteString(color + s + reset)
				} else {
					b.WriteString(s)
				}
				b.WriteString(strings.Repeat(" ", max(0, col-dw)))
			}
			name := probekit.TruncateCells(r.name, max(nameDW, 1))
			cell(name, probekit.IconCellWidth(name), nameDW, cText)
			cell(r.host, probekit.IconCellWidth(r.host), hostDW, r.hostColor)
			run, runDW := r.running, r.runningDW
			if runningDW > 0 && runDW > runningDW {
				run = truncateVisibleWidth(run, runningDW)
				runDW = visibleWidth(run)
			}
			cell(run, runDW, runningDW, "")
			br := probekit.TruncateCells(r.branch, max(branchDW, 1))
			cell(br, probekit.IconCellWidth(br), branchDW, cFaint)
			cell(r.badge, r.badgeDW, badgeDW, "")
			if ageDW > 0 {
				b.WriteString(" " + strings.Repeat(" ", max(0, ageDW-len(r.age))) + cDim + r.age + reset)
			}
			winBlocks[i].row = clamp(b.String())
			totalRoster++
			if r.detail != "" {
				winBlocks[i].detail = clamp(strings.Repeat(" ", idxDW+3+2) + cPeach + r.detail + reset)
				totalRoster++
			}
		}

		maxRoster := totalRoster
		if height >= 6 {
			maxRoster = max(3, (height-3)/2)
		}
		if totalRoster <= maxRoster {
			for _, wb := range winBlocks {
				lines = append(lines, wb.row)
				if wb.detail != "" {
					lines = append(lines, wb.detail)
				}
			}
		} else {
			emitted := make([]string, 0, maxRoster)
			shown := 0
			limit := max(0, maxRoster-1)
			for _, wb := range winBlocks {
				if len(emitted) >= limit {
					break
				}
				emitted = append(emitted, wb.row)
				shown++
				if wb.detail != "" && len(emitted) < limit {
					emitted = append(emitted, wb.detail)
				}
			}
			omitted := len(winBlocks) - shown
			more := clamp(strings.Repeat(" ", idxDW+3) + cFaint + fmt.Sprintf("… +%d more windows", omitted) + reset)
			emitted = append(emitted, more)
			lines = append(lines, emitted...)
		}
	}

	// Band 3: active pane live capture (omitted when height < 6 or no room for content).
	if height == 0 || (height >= 6 && height-len(lines) >= 3) {
		ruleLabel := "Active pane"
		if len(c.windows) > 0 {
			activeWin := c.windows[0].w
			for _, cw := range c.windows {
				if cw.w.active {
					activeWin = cw.w
					break
				}
			}
			wName := probekit.TruncateCells(probekit.SanitizeStatusText(activeWin.name), 24)
			if wName != "" {
				ruleLabel = fmt.Sprintf("Active pane (%d: %s)", activeWin.index, wName)
			} else {
				ruleLabel = fmt.Sprintf("Active pane (%d)", activeWin.index)
			}
		}
		prefix := "── " + ruleLabel + " "
		pad := max(0, width-probekit.IconCellWidth(prefix))
		rule := cRule + "── " + reset + cFaint + ruleLabel + reset + cRule + " " + strings.Repeat("─", pad) + reset
		lines = append(lines, "", clamp(rule))

		paneRows := 12
		if height > 0 {
			paneRows = max(0, height-len(lines))
		}
		if paneRows > 0 {
			switch {
			case c.paneErr:
				lines = append(lines, clamp(cFaint+"(pane capture unavailable)"+reset))
			case strings.TrimSpace(stripANSI(c.paneContent)) == "":
				lines = append(lines, clamp(cFaint+"(pane is empty)"+reset))
			default:
				paneLines := strings.Split(c.paneContent, "\n")
				if len(paneLines) > paneRows {
					paneLines = paneLines[len(paneLines)-paneRows:]
				}
				for _, pl := range paneLines {
					pl = stripStringEscapes(pl)
					lines = append(lines, truncateVisibleWidth(pl, width)+captureBGReset+reset)
				}
			}
		}
	}

	if height > 0 && len(lines) > height {
		lines = lines[:height]
	}
	return strings.Join(lines, "\n")
}

const previewGitCacheTTL = 3 * time.Second

type previewGitSummaryEntry struct {
	branch    string
	dirty     string
	expiresAt time.Time
}

type previewGitLogEntry struct {
	commits   []gitCommit
	expiresAt time.Time
}

var previewGitCache = struct {
	mu      sync.Mutex
	now     func() time.Time
	gen     uint64
	summary map[string]previewGitSummaryEntry
	log     map[string]previewGitLogEntry
}{
	now:     time.Now,
	summary: map[string]previewGitSummaryEntry{},
	log:     map[string]previewGitLogEntry{},
}

func clearPreviewGitCache() {
	previewGitCache.mu.Lock()
	defer previewGitCache.mu.Unlock()
	previewGitCache.gen++
	clear(previewGitCache.summary)
	clear(previewGitCache.log)
}

// gitDirtyRun runs git status in dir with a short timeout; a test seam.
var gitDirtyRun = func(dir string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	return exec.CommandContext(ctx, "git", "-C", dir, "--no-optional-locks", "status", "--porcelain").Output() //nolint:gosec // G204: fixed binary, argv passed without a shell
}

// sessionGitSummary returns the branch and clean/dirty status for dir, cached
// per directory for previewGitCacheTTL to avoid re-forking git on 400ms ticks.
// Non-git dirs and missing branches return early without forking gitDirtyRun.
func sessionGitSummary(dir string) (branch, dirty string) {
	if dir == "" {
		return "", ""
	}
	previewGitCache.mu.Lock()
	now := previewGitCache.now()
	gen := previewGitCache.gen
	if e, ok := previewGitCache.summary[dir]; ok && now.Before(e.expiresAt) {
		previewGitCache.mu.Unlock()
		return e.branch, e.dirty
	}
	previewGitCache.mu.Unlock()

	branch = currentBranch(dir)
	if branch != "" {
		if out, err := gitDirtyRun(dir); err == nil {
			n := 0
			for line := range strings.SplitSeq(string(out), "\n") {
				if strings.TrimSpace(line) != "" {
					n++
				}
			}
			if n == 0 {
				dirty = "clean"
			} else {
				dirty = fmt.Sprintf("%d changed", n)
			}
		}
	}

	previewGitCache.mu.Lock()
	if previewGitCache.gen == gen {
		if len(previewGitCache.summary) >= 64 {
			now := previewGitCache.now()
			for k, v := range previewGitCache.summary {
				if !now.Before(v.expiresAt) {
					delete(previewGitCache.summary, k)
				}
			}
		}
		previewGitCache.summary[dir] = previewGitSummaryEntry{
			branch:    branch,
			dirty:     dirty,
			expiresAt: previewGitCache.now().Add(previewGitCacheTTL),
		}
	}
	previewGitCache.mu.Unlock()
	return branch, dirty
}

// normalizeProcName strips nix wrapper and versioned agent-host suffixes,
// matching buildProcIcons.
func normalizeProcName(proc string) string {
	if m := wrappedProcRe.FindStringSubmatch(proc); m != nil {
		proc = m[1]
	}
	if strings.HasPrefix(proc, "agent-host-") {
		proc = "agent-host"
	}
	return proc
}

var agentStateWords = map[string]string{
	"processing": "working",
	"waiting":    "waiting",
	"denied":     "denied",
	"error":      "error",
	"compacting": "compacting",
	"done":       "done",
	"idle":       "idle",
}

// formatWindowRunning renders a window's process icons, normalized process
// names, and optional agent status + background shell count, returning the
// rendered string and its exact display width.
func formatWindowRunning(procs []string, agent agentCounts, theme, dim, reset string) (string, int) {
	icons, _ := buildProcIcons(procs, maxIconsPicker)
	icons = strings.TrimRight(icons, " ")

	var names []string
	seen := make(map[string]bool)
	for _, proc := range procs {
		name := probekit.SanitizeStatusText(normalizeProcName(proc))
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		names = append(names, name)
		if len(names) == 2 {
			break
		}
	}
	procLabel := probekit.TruncateCells(strings.Join(names, ", "), 18)

	var parts []string
	if icons != "" {
		parts = append(parts, icons)
	}
	if procLabel != "" {
		parts = append(parts, procLabel)
	}

	if state := agentPriority(agent); state != "" {
		var color string
		if agent.allStale && !agent.anyUnseen {
			color = dim
		} else if hex, ok := claudeColors[theme][state]; ok {
			color = ansiFg(hex)
		}
		seg := color + claudeStateIcon(state)
		if word := agentStateWords[state]; word != "" {
			seg += " " + word
		}
		seg += reset
		if agent.bg > 0 {
			count := strconv.Itoa(agent.bg)
			var bgColor string
			if hex, ok := claudeColors[theme]["compacting"]; ok {
				bgColor = ansiFg(hex)
			}
			seg += " " + bgColor + claudeIconBG + " " + count + reset
		}
		parts = append(parts, seg)
	}

	rendered := strings.Join(parts, " ")
	return rendered, probekit.IconCellWidth(stripANSI(rendered))
}

// formatSessionAgents summarizes non-zero agent buckets across all windows in
// the session (working, blocked, done, idle), colored per theme.
func formatSessionAgents(windows []cardWindow, theme, reset string) string {
	var working, blocked, done, idle int
	for _, cw := range windows {
		a := cw.w.agent
		working += a.processing + a.compacting
		blocked += a.waiting + a.denied + a.errorCnt
		done += a.done
		idle += a.idle
	}
	buckets := []struct {
		n     int
		label string
		key   string
	}{
		{working, "working", "processing"},
		{blocked, "blocked", "waiting"},
		{done, "done", "done"},
		{idle, "idle", "idle"},
	}
	var parts []string
	for _, b := range buckets {
		if b.n <= 0 {
			continue
		}
		text := fmt.Sprintf("%d %s", b.n, b.label)
		if hex, ok := claudeColors[theme][b.key]; ok {
			parts = append(parts, ansiFg(hex)+text+reset)
		} else {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, " · ")
}
