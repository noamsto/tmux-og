package project

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
)

const (
	viewHubFormat = "#{session_id}|#{@og_project}|#{@og_view_hosts}|#{@og_active_host}|#{@og_hold_id}"
	viewRowFormat = "#{session_id}|#{window_id}|#{@bridge_host}|#{@bridge_scope}|#{@og_omni}|#{@og_hold_anchor}"
)

// viewRow is one list-windows -a row:
// session id, window id, @bridge_host, @bridge_scope, @og_omni, @og_hold_anchor.
type viewRow struct {
	SessionID   string
	WindowID    string
	BridgeHost  string
	BridgeScope string
	Omni        string
	HoldAnchor  string
}

type viewState struct {
	ctx    context.Context
	r      ScriptRunner
	hub    string
	key    string
	active string
	hold   string
	hosts  []string
	marked map[string]bool
	rows   []viewRow
	// holdChecked is set once a hide has confirmed or created the hold session.
	holdChecked bool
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

// hostPredates refuses a host whose non-omni windows were placed before bridge scope stamps.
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

// hidesEveryShown is true when the hub has windows and every one of them is in
// the move set. Windows in other sessions do not count; an empty hub matches none.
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
func View(ctx context.Context, stdout, stderr io.Writer, r ScriptRunner, getenv func(string) string, arg string) int {
	switch arg {
	case "--help", "-h":
		_, _ = fmt.Fprint(stdout, Usage)
		return 0
	case "toggle", "only", "all", "cycle":
	default:
		if !viewIndex(arg) {
			_, _ = fmt.Fprint(stderr, Usage)
			return 2
		}
	}
	st, err := loadView(ctx, r, getenv)
	if err != nil {
		return viewFail(stderr, err)
	}
	switch arg {
	case "toggle":
		return st.toggle(stderr)
	case "only":
		return st.only(stderr)
	case "all":
		return st.all(stderr)
	case "cycle":
		return st.cycle(stderr)
	default:
		return st.index(stderr, arg)
	}
}

// EnsureHostVisible shows host in the current hub when it is hidden.
func EnsureHostVisible(ctx context.Context, r ScriptRunner, getenv func(string) string, host string) error {
	if !validHostAlias(host) {
		return ErrInvalidHost
	}
	st, err := loadView(ctx, r, getenv)
	if err != nil {
		return err
	}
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

func loadView(ctx context.Context, r ScriptRunner, getenv func(string) string) (*viewState, error) {
	pane := getenv("TMUX_PANE")
	if pane == "" {
		return nil, errors.New("view runs inside a project hub")
	}
	stdout, stderr, err := r.Run(ctx, []string{"tmux", "display-message", "-p", "-t", pane, viewHubFormat})
	if err != nil {
		return nil, runErr(stderr, err)
	}
	fields := strings.Split(strings.TrimRight(stdout, "\r\n"), "|")
	if len(fields) < 5 {
		return nil, errors.New("view runs inside a project hub")
	}
	if fields[1] == "" {
		return nil, errors.New("view runs inside a project hub")
	}
	st := &viewState{
		ctx:    ctx,
		r:      r,
		hub:    fields[0],
		key:    fields[1],
		active: fields[3],
		hold:   fields[4],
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
	s.marked = map[string]bool{LocalHost: true}
	if s.active != LocalHost {
		s.marked[s.active] = true
	}
	return viewResult(stderr, s.writeMarked())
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
	for _, h := range show {
		if err := s.moveHost(false, h, true); err != nil {
			return viewFail(stderr, err)
		}
	}
	return 0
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
	for range 3 {
		argv, err := s.plan(hide, host)
		if err != nil {
			return err
		}
		if len(argv) == 0 {
			return s.finish(hide, host, write)
		}
		if hide && !s.holdChecked {
			if err := s.ensureHold(); err != nil {
				return err
			}
			argv, err = s.plan(hide, host)
			if err != nil {
				return err
			}
			if len(argv) == 0 {
				return s.finish(hide, host, write)
			}
		}
		if _, _, err := s.r.Run(s.ctx, argv); err != nil {
			if rerr := s.reload(); rerr != nil {
				return rerr
			}
			continue
		}
		if err := s.reload(); err != nil {
			return err
		}
		return s.finish(hide, host, write)
	}
	return s.exhausted(hide, host)
}

func (s *viewState) plan(hide bool, host string) ([]string, error) {
	if hide {
		target := s.hold
		if target == "" {
			target = "\x00"
		}
		return planHide(host, s.hub, target, s.rows)
	}
	return planShow(host, s.hub, s.rows)
}

func (s *viewState) finish(hide bool, host string, write bool) error {
	if hide {
		delete(s.marked, host)
	} else {
		s.marked[host] = true
	}
	if !write {
		return nil
	}
	return s.writeMarked()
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
	return fmt.Errorf("og project: %s %s: still in %s: %s", verb, host, where, strings.Join(ids, " "))
}

func (s *viewState) ensureHold() error {
	s.holdChecked = true
	if s.hold != "" {
		_, _, err := s.r.Run(s.ctx, []string{"tmux", "has-session", "-t", s.hold})
		if err == nil {
			return nil
		}
	}
	stdout, stderr, err := s.r.Run(s.ctx, holdCreateArgv(HoldName(s.key)))
	if err != nil {
		return runErr(stderr, err)
	}
	id := strings.TrimSpace(stdout)
	if !holdSessionID(id) {
		return fmt.Errorf("hold session id %q", id)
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
	stdout, stderr, err = s.r.Run(s.ctx, []string{"tmux", "list-windows", "-t", id, "-F", "#{window_id}"})
	if err != nil {
		return runErr(stderr, err)
	}
	win := ""
	for line := range strings.SplitSeq(stdout, "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			win = line
			break
		}
	}
	if win == "" {
		return errors.New("hold session has no window")
	}
	if _, stderr, err := s.r.Run(s.ctx, []string{"tmux", "set-option", "-w", "-t", win, "@og_hold_anchor", "1"}); err != nil {
		return runErr(stderr, err)
	}
	s.hold = id
	return nil
}

func holdSessionID(id string) bool {
	if len(id) < 2 || id[0] != '$' {
		return false
	}
	for _, c := range id[1:] {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

func (s *viewState) writeMarked() error {
	return s.setOption("@og_view_hosts", formatMarked(s.hosts, s.marked))
}

func (s *viewState) setOption(name, value string) error {
	_, stderr, err := s.r.Run(s.ctx, []string{"tmux", "set-option", "-t", s.hub, name, value})
	if err != nil {
		return runErr(stderr, err)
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
