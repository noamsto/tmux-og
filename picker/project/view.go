package project

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	viewPaneFormat  = "#{session_id}|#{@og_project_hold}|#{@og_hold_hub}"
	viewHubFormat   = "#{session_id}|#{@og_project}|#{@og_view_hosts}|#{@og_active_host}|#{@og_hold_id}|#{session_name}"
	viewBatchOption = "@og_view_batch"
	viewRowFormat   = "#{session_id}|#{window_id}|#{@bridge_host}|#{@bridge_scope}|#{@og_omni}|#{@og_hold_anchor}"
)

type viewRow struct {
	SessionID   string
	WindowID    string
	BridgeHost  string
	BridgeScope string
	Omni        string
	HoldAnchor  string
}

type viewState struct {
	ctx         context.Context
	r           ScriptRunner
	hub         string
	key         string
	active      string
	hold        string
	hosts       []string
	marked      map[string]bool
	rows        []viewRow
	hubName     string
	reflow      string
	batched     bool
	holdChecked bool
	hubAndHold  bool
}

// ChipKey is the which-key token for the chip at i.
func ChipKey(i int) string { return "ogh:" + strconv.Itoa(i) }

// HoldName is the detached session that holds hidden windows for a project key.
func HoldName(key string) string { return "og-hold-" + keyHash(key)[:8] }

func holdCreateArgv(name string) []string {
	return []string{
		"tmux", "new-session", "-d", "-P", "-F", "#{session_id}",
		"-s", name, "-n", "hold", "tail", "-f", "/dev/null",
	}
}

// HostOrder is local, then configured hosts, then any other bridge host on rows.
func HostOrder(configured []string, rows []viewRow) []string {
	out := []string{LocalHost}
	seen := map[string]bool{LocalHost: true}
	for _, h := range configured {
		if !validHostAlias(h) || seen[h] {
			continue
		}
		seen[h] = true
		out = append(out, h)
	}
	var extra []string
	for _, r := range rows {
		h := r.BridgeHost
		if h == "" || !validHostAlias(h) || seen[h] {
			continue
		}
		seen[h] = true
		extra = append(extra, h)
	}
	slices.Sort(extra)
	return append(out, extra...)
}

func planHide(host, hub, target string, rows []viewRow) ([]string, error) {
	if !validHostAlias(host) {
		return nil, fmt.Errorf("%w %q", ErrInvalidHost, host)
	}
	if host == LocalHost {
		return nil, errors.New("local windows are never hidden")
	}
	if err := hostPredates(host, rows); err != nil {
		return nil, err
	}
	sel := selectedRows(host, target, rows)
	if len(sel) > 0 && hidesEveryShown(hub, rows, sel) {
		return nil, errors.New("can't hide every host: nothing would be left to show")
	}
	return moveArgv(target, sel), nil
}

func planShow(host, target string, rows []viewRow) ([]string, error) {
	if !validHostAlias(host) {
		return nil, fmt.Errorf("%w %q", ErrInvalidHost, host)
	}
	if host == LocalHost {
		return []string{}, nil
	}
	if err := hostPredates(host, rows); err != nil {
		return nil, err
	}
	return moveArgv(target, selectedRows(host, target, rows)), nil
}

// Rows already in the destination count: the daemon, not one window, is old.
func hostPredates(host string, rows []viewRow) error {
	for _, r := range rows {
		if r.BridgeHost == host && r.Omni == "" && r.HoldAnchor == "" && r.BridgeScope != "stamp" {
			return fmt.Errorf("%s: its bridge daemon predates host views; restart its bridge", host)
		}
	}
	return nil
}

func selectedRows(host, target string, rows []viewRow) []viewRow {
	var sel []viewRow
	for _, r := range rows {
		if r.BridgeHost == "" || r.BridgeHost != host || r.Omni != "" || r.HoldAnchor != "" {
			continue
		}
		if r.SessionID == "" || r.SessionID == target {
			continue
		}
		sel = append(sel, r)
	}
	return sel
}

// Windows in other sessions do not count; an empty hub matches none.
func hidesEveryShown(hub string, rows, sel []viewRow) bool {
	if hub == "" {
		return false
	}
	ids := make(map[string]bool, len(sel))
	for _, r := range sel {
		ids[r.WindowID] = true
	}
	n := 0
	for _, r := range rows {
		if r.SessionID != hub {
			continue
		}
		n++
		if !ids[r.WindowID] {
			return false
		}
	}
	return n > 0
}

func moveArgv(target string, sel []viewRow) []string {
	if len(sel) == 0 {
		return []string{}
	}
	argv := make([]string, 0, 1+len(sel)*7)
	argv = append(argv, "tmux")
	for i, r := range sel {
		if i > 0 {
			argv = append(argv, ";")
		}
		argv = append(argv, "move-window", "-d", "-s", r.WindowID, "-t", target+":")
	}
	return argv
}

// View hides or shows mirrored windows in the current project hub.
func View(ctx context.Context, stdout, stderr io.Writer, r ScriptRunner, getenv func(string) string, reflow, arg string) int {
	arg = strings.TrimPrefix(arg, "ogh:") // a chip click hands over its whole range name
	switch arg {
	case "--help", "-h":
		_, _ = fmt.Fprint(stdout, Usage)
		return 0
	case "bar":
		return barVerb(ctx, stderr, r)
	case "toggle", "only", "all", "cycle", "sync":
	default:
		if !viewIndex(arg) {
			_, _ = fmt.Fprint(stderr, Usage)
			return 2
		}
	}
	st, unlock, err := openView(ctx, r, getenv, reflow)
	if err != nil {
		return viewFail(stderr, err)
	}
	defer unlock()
	defer st.endBatch(ctx)
	code := st.run(stderr, arg)
	// sync converges windows on the recorded state and changes neither chips nor marks.
	if arg == "sync" {
		return code
	}
	if err := st.stampBar(); err != nil && code == 0 {
		return viewFail(stderr, err)
	}
	return code
}

func (s *viewState) run(stderr io.Writer, arg string) int {
	switch arg {
	case "toggle":
		return s.toggle(stderr)
	case "only":
		return s.only(stderr)
	case "all":
		return s.all(stderr)
	case "cycle":
		return s.cycle(stderr)
	case "sync":
		return s.sync(stderr)
	default:
		return s.index(stderr, arg)
	}
}

// EnsureHostVisible shows host in the current hub when it is hidden.
func EnsureHostVisible(ctx context.Context, r ScriptRunner, getenv func(string) string, reflow, host string) error {
	if !validHostAlias(host) {
		return ErrInvalidHost
	}
	st, unlock, err := openView(ctx, r, getenv, reflow)
	if err != nil {
		return err
	}
	defer unlock()
	defer st.endBatch(ctx)
	if host == LocalHost || st.marked[host] {
		return nil
	}
	return st.moveHost(false, host, true)
}

func viewIndex(arg string) bool {
	if arg == "" {
		return false
	}
	for _, c := range arg {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func viewFail(stderr io.Writer, err error) int {
	msg := err.Error()
	if !strings.HasPrefix(msg, "og project:") {
		msg = "og project: " + msg
	}
	_, _ = fmt.Fprintln(stderr, msg)
	return 1
}

var errNotHub = errors.New("view runs inside a project hub")

// openView reads the hub's state only once its view lock is held, so a run
// that waited sees what the previous run moved and wrote.
func openView(ctx context.Context, r ScriptRunner, getenv func(string) string, reflow string) (*viewState, func(), error) {
	hub, err := paneHub(ctx, r, getenv)
	if err != nil {
		return nil, nil, err
	}
	unlock, err := lockView(ctx, getenv, hub, viewLockWait)
	if err != nil {
		return nil, nil, err
	}
	st, err := loadView(ctx, r, hub)
	if err != nil {
		unlock()
		return nil, nil, err
	}
	st.reflow = reflow
	return st, unlock, nil
}

// paneHub is the session of $TMUX_PANE or, when an earlier sync already moved
// the pane's window into a holding session, the hub that session holds for.
func paneHub(ctx context.Context, r ScriptRunner, getenv func(string) string) (string, error) {
	pane := getenv("TMUX_PANE")
	if pane == "" {
		return "", errNotHub
	}
	stdout, stderr, err := r.Run(ctx, []string{"tmux", "display-message", "-p", "-t", pane, viewPaneFormat})
	if err != nil {
		return "", runErr(stderr, err)
	}
	f := strings.SplitN(strings.TrimRight(stdout, "\r\n"), "|", 3)
	if len(f) < 3 {
		return "", errNotHub
	}
	hub := f[0]
	if f[1] != "" {
		hub = f[2]
	}
	if !isSessionID(hub) {
		return "", errNotHub
	}
	return hub, nil
}

func loadView(ctx context.Context, r ScriptRunner, hub string) (*viewState, error) {
	stdout, stderr, err := r.Run(ctx, []string{"tmux", "display-message", "-p", "-t", hub, viewHubFormat})
	if err != nil {
		return nil, runErr(stderr, err)
	}
	fields := strings.Split(strings.TrimRight(stdout, "\r\n"), "|")
	if len(fields) < 5 || fields[1] == "" {
		return nil, errNotHub
	}
	st := &viewState{
		ctx:     ctx,
		r:       r,
		hub:     fields[0],
		key:     fields[1],
		active:  fields[3],
		hold:    fields[4],
		hubName: strings.Join(fields[5:], "|"),
	}
	rows, err := st.listRows()
	if err != nil {
		return nil, err
	}
	st.rows = rows
	cfg, err := LoadConfig()
	if err != nil {
		return nil, err
	}
	st.hosts = HostOrder(cfg.RemoteHosts(), rows)
	st.marked = markedSet(fields[2], st.hosts)
	return st, nil
}

func (s *viewState) listRows() ([]viewRow, error) {
	stdout, stderr, err := s.r.Run(s.ctx, []string{"tmux", "list-windows", "-a", "-F", viewRowFormat})
	if err != nil {
		return nil, runErr(stderr, err)
	}
	var rows []viewRow
	for line := range strings.SplitSeq(strings.TrimRight(stdout, "\r\n"), "\n") {
		if line == "" {
			continue
		}
		f := strings.Split(line, "|")
		if len(f) < 6 {
			continue
		}
		rows = append(rows, viewRow{
			SessionID: f[0], WindowID: f[1], BridgeHost: f[2],
			BridgeScope: f[3], Omni: f[4], HoldAnchor: f[5],
		})
	}
	return rows, nil
}

func markedSet(field string, hosts []string) map[string]bool {
	m := map[string]bool{}
	if strings.TrimSpace(field) == "" {
		for _, h := range hosts {
			m[h] = true
		}
		return m
	}
	for tok := range strings.FieldsSeq(field) {
		if validHostAlias(tok) {
			m[tok] = true
		}
	}
	return m
}

func formatMarked(hosts []string, marked map[string]bool) string {
	var parts []string
	for _, h := range hosts {
		if marked[h] {
			parts = append(parts, h)
		}
	}
	return strings.Join(parts, " ")
}

func (s *viewState) toggle(stderr io.Writer) int {
	if s.active == "" {
		return viewFail(stderr, errors.New("no active host"))
	}
	hide := s.active == LocalHost || s.marked[s.active]
	return viewResult(stderr, s.moveHost(hide, s.active, true))
}

func (s *viewState) cycle(stderr io.Writer) int {
	if len(s.hosts) == 0 {
		return viewFail(stderr, errors.New("no active host"))
	}
	i := slices.Index(s.hosts, s.active)
	next := s.hosts[0]
	if i >= 0 {
		next = s.hosts[(i+1)%len(s.hosts)]
	}
	if next != LocalHost && !s.marked[next] {
		if err := s.moveHost(false, next, true); err != nil {
			return viewFail(stderr, err)
		}
	}
	return viewResult(stderr, s.setOption("@og_active_host", next))
}

func (s *viewState) index(stderr io.Writer, arg string) int {
	n, err := strconv.Atoi(arg)
	if err != nil || n < 0 || n >= len(s.hosts) {
		_, _ = fmt.Fprint(stderr, Usage)
		return 2
	}
	host := s.hosts[n]
	if host != LocalHost && !s.marked[host] {
		if err := s.moveHost(false, host, true); err != nil {
			return viewFail(stderr, err)
		}
	}
	return viewResult(stderr, s.setOption("@og_active_host", host))
}

// only simulates the hub after showing the active remote and hiding every other
// marked remote. planHide's own emptiness check sees the pre-show listing and
// would refuse a hub the show is about to refill.
func (s *viewState) only(stderr io.Writer) int {
	if s.active == "" {
		return viewFail(stderr, errors.New("no active host"))
	}
	var hide []string
	for _, h := range s.hosts {
		if h == LocalHost || h == s.active || !s.marked[h] {
			continue
		}
		hide = append(hide, h)
	}
	show := ""
	if s.active != LocalHost && !s.marked[s.active] {
		show = s.active
	}
	if show != "" {
		if _, err := planShow(show, s.hub, s.rows); err != nil {
			return viewFail(stderr, err)
		}
	}
	for _, h := range hide {
		if err := hostPredates(h, s.rows); err != nil {
			return viewFail(stderr, err)
		}
	}
	if s.hubAfter(show, hide) == 0 {
		return viewFail(stderr, errors.New("can't hide every host: nothing would be left to show"))
	}
	final := map[string]bool{LocalHost: true}
	if s.active != LocalHost {
		final[s.active] = true
	}
	if s.hidesAnything(hide) {
		if err := s.ensureHold(); err != nil {
			return viewFail(stderr, err)
		}
	}
	s.marked = final
	if err := s.writeMarked(); err != nil {
		return viewFail(stderr, err)
	}
	if show != "" {
		if err := s.moveHost(false, show, false); err != nil {
			return viewFail(stderr, err)
		}
		if err := s.reload(); err != nil {
			return viewFail(stderr, err)
		}
	}
	for _, h := range hide {
		if err := s.moveHost(true, h, false); err != nil {
			return viewFail(stderr, err)
		}
		if err := s.reload(); err != nil {
			return viewFail(stderr, err)
		}
	}
	return 0
}

func (s *viewState) hidesAnything(hide []string) bool {
	target := s.hold
	if target == "" {
		target = "\x00"
	}
	for _, h := range hide {
		if len(selectedRows(h, target, s.rows)) > 0 {
			return true
		}
	}
	return false
}

func (s *viewState) all(stderr io.Writer) int {
	var show []string
	for _, h := range s.hosts {
		if h == LocalHost || s.marked[h] {
			continue
		}
		show = append(show, h)
	}
	for _, h := range show {
		if _, err := planShow(h, s.hub, s.rows); err != nil {
			return viewFail(stderr, err)
		}
	}
	if len(show) == 0 {
		return 0
	}
	for _, h := range show {
		s.mark(false, h)
	}
	if err := s.writeMarked(); err != nil {
		return viewFail(stderr, err)
	}
	for _, h := range show {
		if err := s.moveHost(false, h, false); err != nil {
			return viewFail(stderr, err)
		}
	}
	return 0
}

// sync converges every host's windows on @og_view_hosts without changing it:
// an unmarked host's hub windows go to the holding session, a marked host's
// holding-session windows come back.
func (s *viewState) sync(stderr io.Writer) int {
	s.hubAndHold = true
	var errs []error
	for _, h := range s.hosts {
		if h == LocalHost {
			continue
		}
		if err := s.moveHost(!s.marked[h], h, false); err != nil {
			errs = append(errs, err)
			continue
		}
		if err := s.reload(); err != nil {
			errs = append(errs, err)
		}
	}
	return viewResult(stderr, errors.Join(errs...))
}

func (s *viewState) hubAfter(show string, hide []string) int {
	hiding := make(map[string]bool, len(hide))
	for _, h := range hide {
		hiding[h] = true
	}
	n := 0
	for _, r := range s.rows {
		sid := r.SessionID
		if show != "" && movable(r, show) && sid != s.hub {
			sid = s.hub
		}
		if hiding[r.BridgeHost] && movable(r, r.BridgeHost) && sid != s.hold {
			sid = s.hold
			if s.hold == "" {
				sid = "\x00"
			}
		}
		if sid == s.hub {
			n++
		}
	}
	return n
}

func movable(r viewRow, host string) bool {
	return r.BridgeHost != "" && r.BridgeHost == host && r.Omni == "" && r.HoldAnchor == "" && r.SessionID != ""
}

func (s *viewState) moveHost(hide bool, host string, write bool) error {
	argv, err := s.plan(hide, host)
	if err != nil {
		return err
	}
	if hide && len(argv) > 0 && !s.holdChecked {
		if err := s.ensureHold(); err != nil {
			return err
		}
	}
	s.mark(hide, host)
	if write {
		if err := s.writeMarked(); err != nil {
			return err
		}
	}
	for range 3 {
		argv, err := s.plan(hide, host)
		if err != nil {
			return err
		}
		if len(argv) == 0 {
			return nil
		}
		if err := s.beginBatch(); err != nil {
			return err
		}
		if _, _, err := s.r.Run(s.ctx, argv); err != nil {
			if rerr := s.reload(); rerr != nil {
				return rerr
			}
			continue
		}
		return s.reload()
	}
	return s.exhausted(hide, host)
}

// beginBatch flags the hub so the reflow hooks defer to one forced reflow in endBatch.
func (s *viewState) beginBatch() error {
	if s.batched {
		return nil
	}
	s.batched = true
	return s.setOption(viewBatchOption, strconv.FormatInt(time.Now().Unix(), 10))
}

// endBatch clears the flag and reflows once; it must run on a live context even when the
// run was cancelled mid-move.
func (s *viewState) endBatch(ctx context.Context) {
	if !s.batched {
		return
	}
	ctx = context.WithoutCancel(ctx)
	_, _, _ = s.r.Run(ctx, []string{"tmux", "set-option", "-u", "-t", s.hub, viewBatchOption})
	if s.reflow != "" {
		_, _, _ = s.r.Run(ctx, []string{s.reflow, "--force", s.hubName})
	}
}

func (s *viewState) plan(hide bool, host string) ([]string, error) {
	rows := s.rows
	if s.hubAndHold {
		rows = s.hubAndHoldRows(host)
	}
	if hide {
		target := s.hold
		if target == "" {
			target = "\x00"
		}
		return planHide(host, s.hub, target, rows)
	}
	return planShow(host, s.hub, rows)
}

// hubAndHoldRows drops host's windows that sit in neither the hub nor the
// holding session, so sync never touches a window placed elsewhere.
func (s *viewState) hubAndHoldRows(host string) []viewRow {
	return slices.DeleteFunc(slices.Clone(s.rows), func(r viewRow) bool {
		return r.BridgeHost == host && r.SessionID != s.hub && r.SessionID != s.hold
	})
}

func (s *viewState) mark(hide bool, host string) {
	if hide {
		delete(s.marked, host)
		return
	}
	s.marked[host] = true
}

func (s *viewState) exhausted(hide bool, host string) error {
	source := s.hub
	verb, where := "hide", "the hub"
	if !hide {
		source = s.hold
		verb, where = "show", s.hold
	}
	var ids []string
	for _, r := range s.rows {
		if r.BridgeHost == host && r.Omni == "" && r.HoldAnchor == "" && r.SessionID == source {
			ids = append(ids, r.WindowID)
		}
	}
	return fmt.Errorf("og project: %s %s: still in %s: %s; og project view sync retries", verb, host, where, strings.Join(ids, " "))
}

func (s *viewState) ensureHold() error {
	s.holdChecked = true
	if s.hold != "" {
		_, _, err := s.r.Run(s.ctx, []string{"tmux", "has-session", "-t", s.hold})
		if err == nil {
			return nil
		}
	}
	name := HoldName(s.key)
	id, err := s.findHold(name)
	if err != nil {
		return err
	}
	if id == "" {
		stdout, stderr, err := s.r.Run(s.ctx, holdCreateArgv(name))
		if err != nil {
			return runErr(stderr, err)
		}
		id = strings.TrimSpace(stdout)
		if !isSessionID(id) {
			return fmt.Errorf("hold session id %q", id)
		}
	}
	if err := s.setOption("@og_hold_id", id); err != nil {
		return err
	}
	if _, stderr, err := s.r.Run(s.ctx, []string{"tmux", "set-option", "-t", id, "@og_project_hold", s.key}); err != nil {
		return runErr(stderr, err)
	}
	if _, stderr, err := s.r.Run(s.ctx, []string{"tmux", "set-option", "-t", id, "@og_hold_hub", s.hub}); err != nil {
		return runErr(stderr, err)
	}
	if err := s.ensureAnchor(id); err != nil {
		return err
	}
	s.hold = id
	return nil
}

// findHold returns the id of the session named name, "" when there is none, and
// refuses one stamped for another project. The = prefix makes the name exact;
// display-message takes a pane target, so the trailing colon is required.
func (s *viewState) findHold(name string) (string, error) {
	stdout, _, err := s.r.Run(s.ctx, []string{"tmux", "display-message", "-p", "-t", "=" + name + ":", "#{session_id}|#{@og_project_hold}"})
	if err == nil {
		id, stamp, _ := strings.Cut(strings.TrimSpace(stdout), "|")
		// tmux prints empty fields, not an error, for a missing target.
		if id == "" {
			return "", nil
		}
		if !isSessionID(id) {
			return "", fmt.Errorf("hold session id %q", id)
		}
		if stamp != "" && stamp != s.key {
			return "", fmt.Errorf("%s: belongs to another project", name)
		}
		return id, nil
	}
	return "", nil
}

// ensureAnchor stamps the window that keeps the holding session alive: an
// existing anchor, else a mirror-free window named hold, else a new one.
func (s *viewState) ensureAnchor(id string) error {
	stdout, stderr, err := s.r.Run(s.ctx, []string{"tmux", "list-windows", "-t", id, "-F", "#{window_id}|#{@bridge_host}|#{@og_hold_anchor}|#{window_name}"})
	if err != nil {
		return runErr(stderr, err)
	}
	anchor := ""
	for line := range strings.SplitSeq(stdout, "\n") {
		f := strings.SplitN(strings.TrimSpace(line), "|", 4)
		if len(f) < 4 {
			continue
		}
		if f[2] != "" {
			return nil
		}
		if anchor == "" && f[1] == "" && f[3] == "hold" {
			anchor = f[0]
		}
	}
	if anchor == "" {
		stdout, stderr, err := s.r.Run(s.ctx, []string{"tmux", "new-window", "-d", "-P", "-F", "#{window_id}", "-t", id + ":", "-n", "hold", "tail", "-f", "/dev/null"})
		if err != nil {
			return runErr(stderr, err)
		}
		anchor = strings.TrimSpace(stdout)
	}
	if anchor == "" {
		return errors.New("hold session has no anchor window")
	}
	if _, stderr, err := s.r.Run(s.ctx, []string{"tmux", "set-option", "-w", "-t", anchor, "@og_hold_anchor", "1"}); err != nil {
		return runErr(stderr, err)
	}
	return nil
}

func (s *viewState) writeMarked() error {
	if s.allMarked() {
		return s.setOption("@og_view_hosts", "")
	}
	return s.setOption("@og_view_hosts", formatMarked(s.hosts, s.marked))
}

func (s *viewState) allMarked() bool {
	for _, h := range s.hosts {
		if !s.marked[h] {
			return false
		}
	}
	return true
}

func (s *viewState) setOption(name, value string) error {
	_, stderr, err := s.r.Run(s.ctx, []string{"tmux", "set-option", "-t", s.hub, name, value})
	if err != nil {
		return runErr(stderr, err)
	}
	if name == "@og_active_host" {
		s.active = value
	}
	return nil
}

func (s *viewState) reload() error {
	rows, err := s.listRows()
	if err != nil {
		return err
	}
	s.rows = rows
	return nil
}

func viewResult(stderr io.Writer, err error) int {
	if err != nil {
		return viewFail(stderr, err)
	}
	return 0
}

func runErr(stderr string, err error) error {
	msg := strings.TrimSpace(stderr)
	if msg == "" {
		return err
	}
	return fmt.Errorf("%s: %w", msg, err)
}
