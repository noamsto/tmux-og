package main

// The worktree picker's ^n flow (#1397): branch prompt, host list, a
// supervised New run, and the hook-approval sub-state. Nothing is approved
// without the literal `a` keypress on a list that has been on screen in full.

import (
	"context"
	"errors"
	"io"
	"slices"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/noamsto/tmux-og/picker/palette"
	"github.com/noamsto/tmux-og/picker/probekit"
	"github.com/noamsto/tmux-og/picker/project"
)

// Seams: tests swap the creator and the approval calls.
var (
	newFn     = project.RunNew
	pendingFn = project.PendingApprovals
	approveFn = project.ApproveHooks
)

type wtNewStage int

const (
	nwBranch wtNewStage = iota
	nwHost
	nwRun
	nwApprove
	nwErr
)

// wtNewJob is which call the in-flight ^n run is making.
type wtNewJob int

const (
	nwCreate wtNewJob = iota
	nwPending
	nwApproving
)

type wtNewHost struct {
	rawHost, host, drift, word string
	disabled                   bool
}

type wtNew struct {
	stage      wtNewStage
	job        wtNewJob
	branch     string
	hostCursor int
	hosts      []wtNewHost
	// approvals is the list on screen; its Host and RepoPath come from the
	// ApprovalNeededError, so they are the resolved host and its checkout.
	approvals project.Approvals
	pending   *project.Approvals // the in-flight PendingApprovals result
	scroll    int
	seenEnd   bool
	err       string
}

// openNew enters the branch prompt with the host list taken from the cache.
func (m wtModel) openNew() wtModel {
	nw := &wtNew{hosts: m.newHosts()}
	nw.hostCursor = slices.IndexFunc(nw.hosts, func(h wtNewHost) bool { return h.rawHost == project.LocalHost && !h.disabled })
	if nw.hostCursor < 0 {
		nw.hostCursor = max(slices.IndexFunc(nw.hosts, func(h wtNewHost) bool { return !h.disabled }), 0)
	}
	m.nw = nw
	return m
}

// newHosts are the cached hosts holding a checkout, in section order (local
// first); a down host is listed but disabled.
func (m wtModel) newHosts() []wtNewHost {
	var out []wtNewHost
	for _, sec := range m.sections {
		if sec.err {
			continue
		}
		out = append(out, wtNewHost{rawHost: sec.rawHost, host: sec.host, drift: sec.drift, word: sec.word, disabled: wtDown(sec)})
	}
	return out
}

// alreadyOn names the cached hosts, of any scope, with a worktree on branch.
func (m wtModel) alreadyOn(branch string) []string {
	var out []string
	for _, sec := range m.sections {
		if slices.ContainsFunc(sec.rows, func(r wtRow) bool { return r.rawBranch == branch }) && !slices.Contains(out, sec.host) {
			out = append(out, sec.host)
		}
	}
	return out
}

func (m wtModel) handleNewKey(key string) (tea.Model, tea.Cmd) {
	if key == "ctrl+c" {
		return m, tea.Quit
	}
	nw := *m.nw
	m.nw = &nw
	switch nw.stage {
	case nwBranch:
		return m.newBranchKey(key)
	case nwHost:
		return m.newHostKey(key)
	case nwApprove:
		return m.newApproveKey(key)
	case nwErr:
		switch key {
		case "enter":
			return m.startCreate()
		case "esc":
			m.nw.stage, m.nw.err = nwHost, ""
		}
	case nwRun:
	}
	return m, nil
}

func (m wtModel) newBranchKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "esc":
		m.nw = nil
	case "backspace":
		if r := []rune(m.nw.branch); len(r) > 0 {
			m.nw.branch = string(r[:len(r)-1])
		}
	case "enter":
		if project.SafeBranch(m.nw.branch) {
			m.nw.stage = nwHost
		}
	default:
		if text, ok := printableKeyText(key); ok {
			m.nw.branch += text
		}
	}
	return m, nil
}

func (m wtModel) newHostKey(key string) (tea.Model, tea.Cmd) {
	nw := m.nw
	step := func(d int) {
		for i := nw.hostCursor + d; i >= 0 && i < len(nw.hosts); i += d {
			if !nw.hosts[i].disabled {
				nw.hostCursor = i
				return
			}
		}
	}
	switch key {
	case "esc":
		nw.stage = nwBranch
	case "ctrl+j", "down":
		step(1)
	case "ctrl+k", "up":
		step(-1)
	case "enter":
		if nw.hostCursor < len(nw.hosts) && !nw.hosts[nw.hostCursor].disabled {
			return m.startCreate()
		}
	}
	return m, nil
}

func (m wtModel) newApproveKey(key string) (tea.Model, tea.Cmd) {
	nw := m.nw
	switch key {
	case "ctrl+j", "down":
		_, lines, listH := m.approveGeom()
		nw.scroll = min(nw.scroll+1, max(len(lines)-max(listH, 1), 0))
		m.markSeen()
	case "ctrl+k", "up":
		nw.scroll = max(nw.scroll-1, 0)
	case "a":
		if nw.approvals.TooLong || nw.approvals.Unreviewable || !m.approveFits() || !nw.seenEnd {
			return m, nil
		}
		return m.startApprove()
	default:
		nw.stage = nwHost
	}
	return m, nil
}

// wtApproveMinWidth is the narrowest popup the approval list is reviewed in.
const wtApproveMinWidth = 8

// approveFits reports whether the popup draws at least one list row at a
// readable width.
func (m wtModel) approveFits() bool {
	_, _, listH := m.approveGeom()
	return listH >= 1 && m.width >= wtApproveMinWidth
}

// markSeen latches seenEnd once the list's last line is drawn on screen.
func (m *wtModel) markSeen() {
	if m.nw == nil || m.nw.stage != nwApprove || !m.approveFits() {
		return
	}
	if _, lines, listH := m.approveGeom(); m.nw.scroll+listH >= len(lines) {
		nw := *m.nw
		nw.seenEnd = true
		m.nw = &nw
	}
}

// clampApproveScroll keeps the list's scroll within the lines a resize left,
// so a wider popup never scrolls past the end into a blank list.
func (m *wtModel) clampApproveScroll() {
	if m.nw == nil || m.nw.stage != nwApprove {
		return
	}
	nw := *m.nw
	_, lines, listH := m.approveGeom()
	nw.scroll = min(nw.scroll, max(len(lines)-max(listH, 1), 0))
	m.nw = &nw
}

func (m wtModel) newHost() wtNewHost {
	return m.nw.hosts[m.nw.hostCursor]
}

// startCreate runs New from scratch for the chosen branch and host.
func (m wtModel) startCreate() (wtModel, tea.Cmd) {
	h := m.newHost()
	opt := project.NewOptions{
		Branch: m.nw.branch, Project: m.key, Host: h.rawHost,
		RemoteOpen: m.remoteOpen, Client: m.client, Getenv: wtGetenv,
	}
	if h.rawHost == project.LocalHost {
		opt.Host = ""
	}
	m.nw.stage, m.nw.job, m.nw.err = nwRun, nwCreate, ""
	cfg := m.cfg
	m, cmd := m.startRun("creating "+m.nw.branch+" on "+h.host, func(ctx context.Context, phase func(string), stdout, stderr io.Writer) error {
		opt.Phase = phase
		return newFn(ctx, stdout, stderr, cfg, wtRunner, opt)
	})
	m.run.noCancelPhase = "create"
	return m, cmd
}

func (m wtModel) startPending() (wtModel, tea.Cmd) {
	host, repo := m.nw.approvals.Host, m.nw.approvals.RepoPath
	// The job fills out before it returns; the done message orders that write
	// before newDone reads it.
	out := new(project.Approvals)
	m.nw.stage, m.nw.job, m.nw.pending = nwRun, nwPending, out
	return m.startRun("reading hooks on "+probekit.SanitizeStatusText(host), func(ctx context.Context, _ func(string), _, _ io.Writer) error {
		a, err := pendingFn(ctx, wtRunner, host, repo)
		*out = a
		return err
	})
}

func (m wtModel) startApprove() (wtModel, tea.Cmd) {
	a := m.nw.approvals
	m.nw.stage, m.nw.job = nwRun, nwApproving
	return m.startRun("approving hooks on "+probekit.SanitizeStatusText(a.Host), func(ctx context.Context, _ func(string), _, _ io.Writer) error {
		return approveFn(ctx, wtRunner, a.Host, a.RepoPath, a.Digest)
	})
}

// newDone maps a finished ^n run to the next stage. A run that created the
// worktree reports it, whatever cancel was asked for meanwhile; a cancel asked
// for during a read or an approval stops the chain even if that step succeeded.
func (m wtModel) newDone(res wtResult) (wtModel, tea.Cmd) {
	nw := *m.nw
	m.nw = &nw
	err := res.err
	// cancelled is fixed when the job returns; an esc handled after that but
	// before this message arrives sets only cancelReq.
	stop := res.cancelled || res.cancelReq
	switch nw.job {
	case nwCreate:
		if err == nil && res.openWarn == "" {
			return m, tea.Quit
		}
		// The new worktree is not in the cache yet: each outcome below that may
		// have created it refreshes so its row appears.
		if err == nil {
			m.status, m.statusHint, m.nw = res.openWarn, "esc to close", nil
			return m, m.refreshCmd()
		}
		if ce, ok := errors.AsType[*project.CreatedError](err); ok {
			what := "open failed: " + probekit.SanitizeStatusText(ce.Err.Error())
			if res.cancelled {
				what = "open cancelled"
			}
			m.status = "created " + nw.branch + " on " + m.newHost().host + "; " + what
			m.statusHint, m.nw = "enter on its row opens it", nil
			return m, m.refreshCmd()
		}
		if _, ok := errors.AsType[*project.CreateUnknownError](err); ok {
			// wt switch may have finished: a retry could create it twice.
			m.status = nw.branch + " may have been created on " + m.newHost().host + ": " + probekit.SanitizeStatusText(err.Error())
			m.statusHint, m.nw = "its row appears after refresh", nil
			return m, m.refreshCmd()
		}
		if stop {
			m.status, m.nw = "cancelled — nothing was created", nil
			return m, nil
		}
		if ae, ok := errors.AsType[*project.ApprovalNeededError](err); ok {
			nw.approvals = project.Approvals{Host: ae.Host, RepoPath: ae.RepoPath}
			return m.startPending()
		}
	case nwPending:
		if err == nil && res.cancelReq {
			nw.stage, nw.err = nwHost, ""
			m.status = "cancelled"
			return m, nil
		}
		if err == nil {
			nw.approvals, nw.pending, nw.stage, nw.scroll, nw.seenEnd = *nw.pending, nil, nwApprove, 0, false
			m.markSeen()
			return m, nil
		}
	case nwApproving:
		if err == nil && res.cancelReq {
			nw.stage, nw.err = nwHost, ""
			m.status = "cancelled — nothing was created; hooks approved on " + m.newHost().host
			return m, nil
		}
		if err == nil {
			return m.startCreate()
		}
		if !stop && errors.Is(err, project.ErrApprovalsChanged) {
			nw.err = probekit.SanitizeStatusText(err.Error())
			return m.startPending()
		}
	}
	if stop {
		nw.stage, nw.err = nwHost, ""
		m.status = "cancelled"
		if nw.job == nwApproving {
			// The cancel may land after wt saved the approval.
			m.status = "cancelled — the hooks may already be approved on " + m.newHost().host
		}
		return m, nil
	}
	nw.stage, nw.err = nwErr, probekit.SanitizeStatusText(err.Error())
	return m, nil
}

// --- Rendering ---

// newBodyHeight is the rows between the title and the sub-state's hint row.
func (m wtModel) newBodyHeight() int {
	return max(m.height-2, 1)
}

func (m wtModel) renderNew() []string {
	h := m.newBodyHeight()
	var lines []string
	switch m.nw.stage {
	case nwBranch:
		lines = m.newBranchLines()
	case nwHost:
		lines = m.newHostLines()
	case nwRun:
		lines = m.note("new worktree " + m.nw.branch + " on " + m.newHost().host)
	case nwApprove:
		head, list, listH := m.approveGeom()
		end := min(m.nw.scroll+max(listH, 0), len(list))
		lines = append(head, list[min(m.nw.scroll, end):end]...)
	case nwErr:
		for _, l := range wrapCells(m.nw.err, m.width-1, m.width-1) {
			lines = append(lines, " "+m.style(palette.Warn).Render(l))
		}
	}
	rows := make([]string, 0, h)
	for i := 0; i < min(h, len(lines)); i++ {
		rows = append(rows, fitVisibleWidth(lines[i], m.width))
	}
	for len(rows) < h {
		rows = append(rows, fitVisibleWidth("", m.width))
	}
	return rows
}

func (m wtModel) newBranchLines() []string {
	dim, warn := m.style(palette.Dim), m.style(palette.Warn)
	lines := []string{
		" " + dim.Render("new worktree"),
		" " + m.style(palette.Blue).Render("branch › ") + m.nw.branch + "█",
	}
	b := m.nw.branch
	switch {
	case b != "" && !project.SafeBranch(b):
		lines = append(lines, " "+warn.Render("not a safe branch name"))
	case b != "":
		if on := m.alreadyOn(b); len(on) > 0 {
			lines = append(lines, " "+warn.Render("already on "+strings.Join(on, ", ")))
		}
	}
	return lines
}

func (m wtModel) newHostLines() []string {
	dim := m.style(palette.Dim)
	lines := []string{" " + dim.Render("new worktree ") + m.nw.branch + dim.Render(" — pick a host")}
	if len(m.nw.hosts) == 0 {
		return append(lines, m.note("no host holds a checkout of "+probekit.SanitizeStatusText(m.key))...)
	}
	for i, h := range m.nw.hosts {
		marker := "  "
		if i == m.nw.hostCursor {
			marker = m.style(palette.Accent).Render("▶ ")
		}
		if h.disabled {
			plain := h.host
			if h.drift != "" {
				plain += " " + h.drift
			}
			lines = append(lines, " "+marker+dim.Render(plain+"  ("+h.word+")"))
			continue
		}
		host := hostColorFunc(m.opts)(h.rawHost) + h.host + "\033[0m"
		if h.rawHost == project.LocalHost {
			host = m.style(palette.Mauve).Render(h.host)
		}
		line := host
		if h.drift != "" {
			line += " " + dim.Render(h.drift)
		}
		if h.word != "" {
			line += "  " + dim.Render(h.word)
		}
		lines = append(lines, " "+marker+line)
	}
	return lines
}

// approveGeom is the approval sub-state's fixed head, every wrapped list
// line, and the rows the list gets.
func (m wtModel) approveGeom() (head, lines []string, listH int) {
	a := m.nw.approvals
	head = []string{" " + probekit.SanitizeStatusText(a.Host) + ": " + strconv.Itoa(len(a.Commands)) +
		" project hook command(s) need approval before wt can create a worktree"}
	if m.nw.err != "" {
		head = append(head, " "+m.style(palette.Warn).Render(m.nw.err))
	}
	// A hard-wrapped piece is marked apart from a real newline, so a run of
	// spaces that wraps never reads as a line break. Both prefixes are 3 cells.
	wrapped := "  " + m.style(palette.Dim).Render("↪")
	lines = []string{}
	for _, c := range a.Commands {
		text := c.Phase
		if c.Name != "" {
			text += " " + c.Name
		}
		indent, first := " ", m.width-1
		for seg := range strings.SplitSeq(text+": "+c.Template, "\n") {
			for i, l := range wrapCells(seg, first, m.width-3) {
				if i > 0 {
					indent = wrapped
				}
				lines = append(lines, indent+l)
			}
			indent, first = "   ", m.width-3
		}
	}
	// Unfloored: the list may get no row at all, and markSeen must then never
	// latch. renderNew draws exactly newBodyHeight rows, head first.
	return head, lines, m.newBodyHeight() - len(head)
}

// wrapCells hard-wraps plain s into lines of at most first display cells,
// then cont cells, so nothing is cut off.
func wrapCells(s string, first, cont int) []string {
	var lines []string
	var b strings.Builder
	limit, cells := max(first, 1), 0
	for _, r := range s {
		w := probekit.RuneCellWidth(r)
		if cells > 0 && cells+w > limit {
			lines = append(lines, b.String())
			b.Reset()
			limit, cells = max(cont, 1), 0
		}
		b.WriteRune(r)
		cells += w
	}
	return append(lines, b.String())
}

func (m wtModel) renderNewHints() string {
	if m.run != nil {
		return m.renderRunStatus()
	}
	dim, key, warn := m.style(palette.Dim), m.style(palette.Accent), m.style(palette.Warn)
	hint := func(k, desc string) string { return key.Render(k) + dim.Render(" "+desc) }
	sep := dim.Render(" · ")
	var line string
	switch m.nw.stage {
	case nwBranch:
		line = hint("esc", "back")
		if project.SafeBranch(m.nw.branch) {
			line = hint("⏎", "pick host") + sep + line
		}
	case nwHost:
		line = hint("⏎", "create") + sep + hint("^j/^k", "move") + sep + hint("esc", "back")
	case nwApprove:
		a := m.nw.approvals
		elsewhere := warn.Render(" — approve on " + probekit.SanitizeStatusText(a.Host) + " with wt config approvals add")
		switch {
		case a.TooLong:
			return fitWithSuffix(warn.Render("a template is too long to review here"), elsewhere, m.width)
		case a.Unreviewable:
			return fitWithSuffix(warn.Render("a hook holds control, non-ASCII or trailing-whitespace characters"), elsewhere, m.width)
		case !m.approveFits():
			line = warn.Render("popup too small to review the hooks")
		case !m.nw.seenEnd:
			line = warn.Render("scroll to review all "+strconv.Itoa(len(a.Commands))+" commands") + sep + hint("^j/^k", "scroll")
		default:
			line = hint("a", "approve on "+probekit.SanitizeStatusText(a.Host)+" and retry") + sep + hint("esc", "back")
		}
	case nwErr:
		line = hint("enter", "retry") + sep + hint("esc", "back")
	case nwRun:
	}
	if m.status != "" {
		// The stage's key hints are reserved: the status is what truncates.
		msg, sfx := m.renderStatus()
		return fitWithSuffix(msg+sfx, sep+line, m.width)
	}
	return fitVisibleWidth(" "+line, m.width)
}
