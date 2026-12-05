package main

// The worktree picker's supervised run (#1397): one background job at a time
// (open a worktree, later create one) with phase progress, cancel and a bounded
// stop on exit. It is shaped like the attach run in attach.go, minus the fork:
// the job is a Go function, so cancel is a context and not a signal.

import (
	"context"
	"io"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/noamsto/tmux-og/picker/palette"
	"github.com/noamsto/tmux-og/picker/probekit"
	"github.com/noamsto/tmux-og/picker/project"
)

// Seams: tests swap the opener and its runner so nothing reaches tmux or ssh.
var (
	openFn                        = project.RunOpen
	wtRunner project.ScriptRunner = project.ExecRunner{}
)

const wtTickInterval = 100 * time.Millisecond

// wtGetenv hides TMUX_PANE: the popup's own pane is not the caller's.
func wtGetenv(k string) string {
	if k == "TMUX_PANE" {
		return ""
	}
	return os.Getenv(k)
}

// wtJob is one supervised run's body. phase is lossy and safe to call from any
// goroutine; a "warn|<text>" phase is a warning, not a step. stdout and stderr
// are discarded: stderr also carries every probed host's declaration errors.
type wtJob func(ctx context.Context, phase func(string), stdout, stderr io.Writer) error

type wtResult struct {
	err error
	// openWarn is the sanitized last warning the job reported after its "open"
	// phase: the window exists but a step around it failed. It is recorded as
	// the job emits it, since the lossy phase channel may drop it or deliver it
	// after done.
	openWarn string
	// cancelled is a failure of a run whose context was cancelled. The error
	// alone cannot tell: a group-killed command returns "signal: killed", not
	// context.Canceled.
	cancelled bool
	// cancelReq is set by updateRun when esc was pressed during the run, which
	// may still have succeeded.
	cancelReq bool
}

type wtRun struct {
	id     int
	ctx    context.Context
	cancel context.CancelFunc
	phase  chan string // lossy: a slow reader misses phases, never blocks the run
	done   chan wtResult
	// exited closes once the job has returned; done is consumed by the model,
	// so the supervisor waits on this instead.
	exited  chan struct{}
	started atomic.Bool

	cancelling bool
	// quitArmed is set by the first ctrl+c while esc is vetoed, so the second quits.
	quitArmed bool
	// noCancelPhase is a phase during which esc is refused (the create phase
	// must not be interrupted halfway).
	noCancelPhase string
}

func newWtRun(id int) *wtRun {
	ctx, cancel := context.WithCancel(context.Background())
	return &wtRun{
		id: id, ctx: ctx, cancel: cancel,
		phase:  make(chan string, 16),
		done:   make(chan wtResult, 1),
		exited: make(chan struct{}),
	}
}

func (r *wtRun) emit(p string) {
	select {
	case r.phase <- p:
	default:
	}
}

// exec runs the job on the calling goroutine and always yields a nil message:
// the result travels over done.
func (r *wtRun) exec(job wtJob) tea.Msg {
	if !r.started.CompareAndSwap(false, true) {
		return nil
	}
	defer close(r.exited)
	if err := r.ctx.Err(); err != nil {
		r.done <- wtResult{err: err, cancelled: true}
		return nil
	}
	var mu sync.Mutex
	var phase, openWarn string
	emit := func(p string) {
		mu.Lock()
		if text, ok := strings.CutPrefix(p, "warn|"); !ok {
			phase = p
		} else if phase == "open" {
			openWarn = text
		}
		mu.Unlock()
		r.emit(p)
	}
	err := job(r.ctx, emit, io.Discard, io.Discard)
	mu.Lock()
	warn := openWarn
	mu.Unlock()
	r.done <- wtResult{
		err:       err,
		openWarn:  probekit.SanitizeStatusText(warn),
		cancelled: err != nil && r.ctx.Err() != nil,
	}
	return nil
}

// wtSupervisor lets RunWorktrees cancel the in-flight run on every exit path
// without depending on the final model.
type wtSupervisor struct {
	mu  sync.Mutex
	cur *wtRun
}

func (s *wtSupervisor) track(r *wtRun) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.cur = r
	s.mu.Unlock()
}

// stop cancels the tracked run and waits up to wait for its job to return. A
// run that never started exits at once when it does start, so there is nothing
// to wait for.
func (s *wtSupervisor) stop(wait time.Duration) {
	if s == nil {
		return
	}
	s.mu.Lock()
	r := s.cur
	s.mu.Unlock()
	if r == nil {
		return
	}
	r.cancel()
	if !r.started.Load() {
		return
	}
	select {
	case <-r.exited:
	case <-time.After(wait):
	}
}

type wtPhaseMsg struct {
	id    int
	phase string
}

type wtDoneMsg struct {
	id  int
	res wtResult
}

type wtTickMsg struct{ id int }

func waitRunCmd(r *wtRun) tea.Cmd {
	return func() tea.Msg {
		select {
		case p := <-r.phase:
			return wtPhaseMsg{id: r.id, phase: p}
		case res := <-r.done:
			return wtDoneMsg{id: r.id, res: res}
		}
	}
}

func wtTickCmd(id int) tea.Cmd {
	return tea.Tick(wtTickInterval, func(time.Time) tea.Msg { return wtTickMsg{id: id} })
}

// startRun begins a supervised job. Nothing runs here: the job starts when the
// returned Cmd does, off the Update path.
func (m wtModel) startRun(label string, job wtJob) (wtModel, tea.Cmd) {
	m.runID++
	r := newWtRun(m.runID)
	m.sup.track(r)
	m.run, m.runLabel, m.runPhase, m.runWarn, m.runNote = r, label, "starting", "", ""
	m.runFrame, m.runStart = 0, m.now()
	return m, tea.Batch(func() tea.Msg { return r.exec(job) }, waitRunCmd(r), wtTickCmd(r.id))
}

// wtDown reports whether a section is a host that is not answering.
func wtDown(sec wtSection) bool {
	return sec.dim && (sec.word == "unreachable" || sec.word == "offline")
}

// activate opens the selected worktree row.
func (m wtModel) activate() (tea.Model, tea.Cmd) {
	refs := m.refs()
	if m.cursor >= len(refs) {
		return m, nil
	}
	sec := m.sections[refs[m.cursor].sec]
	row := sec.rows[refs[m.cursor].row]
	switch {
	case row.detached:
		m.status = "no branch to open"
		return m, nil
	case wtDown(sec) && sec.word == "offline":
		m.status = sec.host + " is offline"
		return m, nil
	case wtDown(sec):
		m.status = sec.host + " is unreachable" + m.cachedAge(sec.rawHost)
		return m, nil
	}
	opt := project.OpenOptions{
		Branch: row.rawBranch, Project: m.key, Host: row.rawHost,
		RemoteOpen: m.remoteOpen, Client: m.client, Getenv: wtGetenv,
	}
	cfg := m.cfg
	return m.startRun("opening "+row.branch+" on "+row.host, func(ctx context.Context, phase func(string), stdout, stderr io.Writer) error {
		opt.Phase = phase
		return openFn(ctx, stdout, stderr, cfg, wtRunner, opt)
	})
}

func (m wtModel) cachedAge(host string) string {
	for _, hc := range m.caches {
		if hc.Host == host && hc.SavedAt != 0 {
			return " — cached " + strings.TrimSuffix(formatSnapshotAge(hc.SavedAt, m.now()), " ago")
		}
	}
	return ""
}

// handleRunKey is the key gate while a run is in flight: esc cancels, a second
// ctrl+c quits, everything else is ignored.
func (m wtModel) handleRunKey(key string) (tea.Model, tea.Cmd) {
	r := m.run
	if key != "esc" && key != "ctrl+c" {
		return m, nil
	}
	if key == "ctrl+c" && (r.cancelling || r.quitArmed) {
		return m, tea.Quit
	}
	if r.cancelling {
		return m, nil
	}
	if r.noCancelPhase != "" && m.runPhase == r.noCancelPhase {
		r.quitArmed = key == "ctrl+c"
		m.runNote = "creating — can't cancel"
		return m, nil
	}
	r.cancelling = true
	m.runNote = "cancelling…"
	r.cancel()
	return m, nil
}

func (m wtModel) updateRun(msg tea.Msg) (wtModel, tea.Cmd) {
	switch msg := msg.(type) {
	case wtPhaseMsg:
		if m.run == nil || msg.id != m.run.id {
			return m, nil
		}
		if text, ok := strings.CutPrefix(msg.phase, "warn|"); ok {
			m.runWarn = probekit.SanitizeStatusText(text)
		} else {
			m.runPhase = probekit.SanitizeStatusText(msg.phase)
		}
		return m, waitRunCmd(m.run)
	case wtTickMsg:
		if m.run == nil || msg.id != m.run.id {
			return m, nil
		}
		m.runFrame++
		return m, wtTickCmd(msg.id)
	case wtDoneMsg:
		if m.run == nil || msg.id != m.run.id {
			return m, nil
		}
		msg.res.cancelReq = m.run.cancelling
		m.run, m.runNote = nil, ""
		if m.nw != nil {
			return m.newDone(msg.res)
		}
		switch {
		case msg.res.err == nil && msg.res.openWarn == "":
			return m, tea.Quit
		case msg.res.err == nil:
			// The window exists; enter again only re-runs the idempotent open.
			m.status, m.statusHint = msg.res.openWarn, "esc to close"
		case msg.res.cancelled:
			m.status, m.statusHint = "cancelled", ""
		default:
			m.status, m.statusHint = probekit.SanitizeStatusText(msg.res.err.Error()), "enter to retry"
		}
	}
	return m, nil
}

// renderRunStatus replaces the hint row while a run is in flight. The cancel
// suffix is reserved first, so the label is what truncates.
func (m wtModel) renderRunStatus() string {
	dim, key := m.style(palette.Dim), m.style(palette.Accent)
	frame := attachSpinnerFrames[m.runFrame%len(attachSpinnerFrames)]
	head := frame + " " + m.runLabel + " · " + m.runPhase + " · " +
		strconv.Itoa(int(m.now().Sub(m.runStart)/time.Second)) + "s"
	if m.runWarn != "" {
		head += " · " + lipgloss.NewStyle().Foreground(lipgloss.Color(m.colorHex(palette.Warn))).Render(m.runWarn)
	}
	suffix := key.Render("esc") + dim.Render(" cancel")
	if m.runNote != "" {
		suffix = dim.Render(m.runNote)
	}
	suffix = "  " + suffix
	w := visibleWidth(suffix)
	if w >= m.width {
		return fitVisibleWidth(" "+head+suffix, m.width)
	}
	return fitVisibleWidth(" "+head, m.width-w) + suffix
}

// fitWithSuffix fits " "+msg+sfx into width with sfx reserved first, so msg is
// what truncates and the action a line ends on stays readable.
func fitWithSuffix(msg, sfx string, width int) string {
	w := visibleWidth(sfx)
	if w >= width || 1+visibleWidth(msg)+w <= width {
		return fitVisibleWidth(" "+msg+sfx, width)
	}
	return truncateVisibleWidth(" "+msg, width-w) + sfx
}
