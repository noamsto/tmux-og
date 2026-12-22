package daemon

import (
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/noamsto/tmux-og/controlmode"
)

// windowLabelPollInterval is the floor between two polls while this shipper is
// unsubscribed, and so the whole mechanism's latency then. Main loop only: rt
// reads the stream, which has one consumer.
const windowLabelPollInterval = time.Second

// windowLabelBackstopInterval is that floor once %subscription-changed carries
// the labels: the poll is then a reconciler, not the mechanism. See pollFloor.
const windowLabelBackstopInterval = 30 * time.Second

// mainLoopTickInterval is the main loop's coarse wake-up, and so the ceiling on
// both this poll and the agent-status one. A remote window-option change emits
// no control-stream traffic at all — a @crew_name stamped just after the
// %window-add, a @pr_* refresh, a remote reflow re-stamping @window_label_* —
// so on a quiet mirror the stream alone would never bring the loop back around
// and the label would be stale indefinitely. 5s is therefore the worst-case
// first-appearance latency for a codename; a rename emits %window-renamed and
// stays sub-second under the floor above.
const mainLoopTickInterval = 5 * time.Second

// windowLabelFormat reads each remote window's crew badge, the label segments
// its own reflow already built, its PR state, and the issue/PR identity the
// enrich card needs. Sanitization runs after the split and cannot repair a
// shift, so every free-form field is wrapped '#{s/[|]/ /:…}' and loses its
// pipes on the REMOTE, before the row is assembled — the bracket expression is
// load-bearing, since a bare s/|/ / is an ERE empty alternation.
// @window_label_rest_long is the one free-form field left unwrapped, and must
// stay last: a '|' inside it then lands in itself instead of shifting the row.
// Position 14 resolves worktree||git_root on the remote — one field, one
// authority — so no consumer re-implements that fallback.
// Unquoted: it is both a -F argument and a subscription format, and only the
// call site knows which quoting each needs.
var windowLabelFormat = "#{window_id}|" +
	strings.Join([]string{
		carried("@crew_name", "@bridge_crew_name"),
		carried("@crew_color", "@bridge_crew_color"),
		carried("@pr_number", "@bridge_pr_number"),
		carried("@pr_state", "@bridge_pr_state"),
		carried("@pr_check_state", "@bridge_pr_check_state"),
		carried("@pr_mergeable", "@bridge_pr_mergeable"),
		carried("@window_pr_plain", "@bridge_pr_plain"),
		stripped("@issue_provider", "@bridge_issue_provider"),
		stripped("@issue_id", "@bridge_issue_id"),
		stripped("@issue_url", "@bridge_issue_url"),
		stripped("@pr_url", "@bridge_pr_url"),
		stripped("@pr_draft", "@bridge_pr_draft"),
		stripped("@branch", "@bridge_branch"),
		// Empty on a mirror: its dir is a path on a third host, and @bridge_dir
		// consumers open paths on the host they are bridged to.
		"#{s/[|]/ /:#{?#{@bridge_win},,#{?@worktree,#{@worktree},#{@git_root}}}}",
		stripped("@issue_title", "@bridge_issue_title"),
		stripped("@pr_title", "@bridge_pr_title"),
		stripped("@pr_review", "@bridge_pr_review"),
		stripped("@pr_auto_merge", "@bridge_pr_auto_merge"),
		stripped("@pr_check_progress", "@bridge_pr_check_progress"),
		stripped("@crew_branch", "@bridge_crew_branch"),
		stripped("@crew_id", "@bridge_crew_id"),
		"#{s/[|]/ /:#{?#{@bridge_win},,#{@og_bridge_origin}}}",
		stripped("@crew_phase", "@bridge_crew_phase"),
		stripped("@crew_phase_step", "@bridge_crew_phase_step"),
		stripped("@crew_ac", "@bridge_crew_ac"),
		stripped("@crew_alert", "@bridge_crew_alert"),
		stripped("@crew_summary", "@bridge_crew_summary"),
		stripped("@crew_model_short", "@bridge_crew_model_short"),
		stripped("@crew_tier", "@bridge_crew_tier"),
		"#{s/[|]/ /:#{?#{@bridge_win},#{@bridge_repo},}}",
		"#{s/[|]/ /:#{?#{@bridge_win},#{?#{@bridge_origin_host},#{@bridge_origin_host},#{@bridge_host}},}}",
		carried("@window_label_id", "@bridge_label_id"),
		carried("@window_label_rest_long", "@bridge_label_rest_long"),
	}, "|")

// carried reads option local from a remote window, or its @bridge_* twin when
// that window is itself a mirror: a mirror holds a third host's state only
// under the daemon-owned names.
func carried(local, twin string) string {
	return "#{?#{@bridge_win},#{" + twin + "},#{" + local + "}}"
}

// stripped is carried with every '|' removed on the remote.
func stripped(local, twin string) string {
	return "#{s/[|]/ /:" + carried(local, twin) + "}"
}

// windowLabelFields is windowLabelFormat's field count, shared with the test
// fixture so the parser and the fixture cannot drift apart.
const windowLabelFields = 34

// labelRow is one remote window's carried label state, already sanitized and
// validated. Comparable, so the unchanged-row check is a struct compare.
type labelRow struct {
	id             string // remote window id, @N
	crewName       string
	crewColor      string
	prNumber       string
	prState        string
	prCheck        string
	prMergeable    string
	prPlain        string
	issueProvider  string
	issueID        string
	issueURL       string
	prURL          string
	prDraft        string
	branch         string
	dir            string // the remote's worktree || git_root, already resolved
	issueTitle     string
	prTitle        string
	prReview       string
	prAutoMerge    string
	prProgress     string
	crewBranch     string
	crewID         string
	originDir      string // the dir the remote's origin probe ran for; "" when unstamped
	repo           string // owner/name, only when originDir equals dir
	crewPhase      string
	crewPhaseStep  string
	crewAC         string
	crewAlert      string // '#' deleted: safe to interpolate into a format
	crewSummary    string // '#' deleted: safe to interpolate into a format
	crewModelShort string
	crewTier       string
	originHost     string // the host a mirrored source window is itself mirrored from
	cardHost       string // the host a worker's card names; filled by apply
	labelID        string
	labelRest      string
}

// bridgeLabelOptions maps each carried value to the daemon-owned @bridge_*
// option it is stamped into. The daemon never writes @crew_*, @window_label_*
// or @pr_*: tmux-reflow-windows stamps those on every window of the mirror
// session, mirrors included, so a same-name write is a two-writer race the
// daemon loses on every reflow pass — and a mirror window carries stale local
// @issue_*/@pr_* residue from the after-new-window hook that fired against the
// launcher's cwd. One ordered list, so the stamp loop, the per-field diff and
// clear cannot drift apart.
var bridgeLabelOptions = []struct {
	opt string
	get func(labelRow) string
}{
	{"@bridge_crew_name", func(r labelRow) string { return r.crewName }},
	{"@bridge_crew_color", func(r labelRow) string { return r.crewColor }},
	{"@bridge_crew_branch", func(r labelRow) string { return r.crewBranch }},
	{"@bridge_crew_id", func(r labelRow) string { return r.crewID }},
	{"@bridge_pr_number", func(r labelRow) string { return r.prNumber }},
	{"@bridge_pr_state", func(r labelRow) string { return r.prState }},
	{"@bridge_pr_check_state", func(r labelRow) string { return r.prCheck }},
	{"@bridge_pr_mergeable", func(r labelRow) string { return r.prMergeable }},
	{"@bridge_pr_plain", func(r labelRow) string { return r.prPlain }},
	{"@bridge_issue_provider", func(r labelRow) string { return r.issueProvider }},
	{"@bridge_issue_id", func(r labelRow) string { return r.issueID }},
	{"@bridge_issue_url", func(r labelRow) string { return r.issueURL }},
	{"@bridge_pr_url", func(r labelRow) string { return r.prURL }},
	{"@bridge_pr_draft", func(r labelRow) string { return r.prDraft }},
	{"@bridge_branch", func(r labelRow) string { return r.branch }},
	{"@bridge_dir", func(r labelRow) string { return r.dir }},
	{"@bridge_repo", func(r labelRow) string { return r.repo }},
	{"@bridge_issue_title", func(r labelRow) string { return r.issueTitle }},
	{"@bridge_pr_title", func(r labelRow) string { return r.prTitle }},
	{"@bridge_pr_review", func(r labelRow) string { return r.prReview }},
	{"@bridge_pr_auto_merge", func(r labelRow) string { return r.prAutoMerge }},
	{"@bridge_pr_check_progress", func(r labelRow) string { return r.prProgress }},
	{"@bridge_label_id", func(r labelRow) string { return r.labelID }},
	{"@bridge_label_rest_long", func(r labelRow) string { return r.labelRest }},
	{"@bridge_crew_phase", func(r labelRow) string { return r.crewPhase }},
	{"@bridge_crew_phase_step", func(r labelRow) string { return r.crewPhaseStep }},
	{"@bridge_crew_ac", func(r labelRow) string { return r.crewAC }},
	{"@bridge_crew_alert", func(r labelRow) string { return r.crewAlert }},
	{"@bridge_crew_summary", func(r labelRow) string { return r.crewSummary }},
	{"@bridge_crew_model_short", func(r labelRow) string { return r.crewModelShort }},
	{"@bridge_crew_tier", func(r labelRow) string { return r.crewTier }},
	{"@bridge_origin_host", func(r labelRow) string { return r.originHost }},
	{"@bridge_card_host", func(r labelRow) string { return r.cardHost }},
}

const (
	crewNameMaxRunes  = 24 // a codename; a cap so one value cannot dominate a column
	labelTextMaxRunes = 120
	// A 256-char title (GitHub's limit) plus the label rest's leading space.
	labelTitleMaxRunes = 257

	// The exact-cleaned identity caps are sized to their own domain rather than
	// sharing labelTextMaxRunes: a Linear issue URL routinely passes 120, 255 is
	// git's refname limit and 4096 is PATH_MAX. A value over its cap is dropped,
	// so a cap that is too small is a field that silently never arrives.
	providerMaxRunes   = 16
	issueIDMaxRunes    = 64
	urlMaxRunes        = 512
	prDraftMaxRunes    = 1
	branchMaxRunes     = 255
	crewBranchMaxRunes = 255
	crewIDMaxRunes     = 64
	dirMaxRunes        = 4096

	reviewMaxRunes   = 17 // len("changes_requested")
	progressMaxRunes = 16

	crewPhaseMaxRunes     = 16
	crewPhaseStepMaxRunes = 8
	crewACMaxRunes        = 16
	crewModelMaxRunes     = 24
	crewTierMaxRunes      = 16
	hostMaxRunes          = 255
)

var (
	lowerWordRe = regexp.MustCompile(`^[a-z]+$`)
	digitsRe    = regexp.MustCompile(`^[0-9]+$`)
	// crewColorRe is interpolated into #[fg=…] by two format strings and into
	// ANSI by the picker, so it must never be markup. Hex is matched
	// case-insensitively: ansiFg accepts either case, and a lowercase-only
	// regex would silently drop an uppercase colour to the mauve fallback.
	crewColorRe = regexp.MustCompile(`^(#[0-9A-Fa-f]{6}|colour([0-9]|[1-9][0-9]|1[0-9]{2}|2[0-4][0-9]|25[0-5])|[a-z]+)$`)

	// issueIDRe admits a GitHub id ("#3106", the form tmux-issue-stamp stamps
	// locally) as '#' plus digits only, so no '#{', '#(', '#[' or '##' can pass.
	issueIDRe = regexp.MustCompile(`^(#[0-9]+|[A-Za-z0-9_-]+)$`)
	urlRe     = regexp.MustCompile(`^https?://\S+$`)
	prDraftRe = regexp.MustCompile(`^1$`)
	branchRe  = regexp.MustCompile(`^\S+$`)
	// crewBranchRe and crewIDRe drop any shell or tmux metacharacter. The
	// alphanumeric first character also rules out a crew id of '.' or '..'.
	crewBranchRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/+-]*$`)
	crewIDRe     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	// dirRe rejects a path containing a space, which is a legal worktree path:
	// the value crosses a '|'-delimited row and, for the card, a --dir argument,
	// and an absent dir line is correct-but-incomplete where a shifted row is
	// neither. Whitespace is what keeps both safe, so it stays excluded.
	dirRe = regexp.MustCompile(`^/\S*$`)

	reviewRe   = regexp.MustCompile(`^(approved|changes_requested|review_required)$`)
	progressRe = regexp.MustCompile(`^[0-9]+/[0-9]+$`)

	crewPhaseRe = regexp.MustCompile(`^[a-z][a-z_]*$`)
	crewModelRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

	// IPv6 literals included: a mirrored host dropped as unusable would be
	// taken for no mirror at all.
	hostRe = regexp.MustCompile(`^[A-Za-z0-9_:\[][A-Za-z0-9._@:\[\]-]*$`)
)

// parseWindowLabels turns a windowLabelFormat reply body into one sanitized row
// per remote window, so nothing unclean reaches a caller.
func parseWindowLabels(body string) []labelRow {
	var out []labelRow
	for line := range strings.SplitSeq(body, "\n") {
		// Only the CR comes off: @window_pr_plain carries a LEADING space by
		// construction (" <glyph> #<n>") and reflow's pr_colw padding assumes
		// it, so no TrimSpace, per row or per field.
		line = strings.TrimRight(line, "\r")
		// Trailing empty fields may or may not survive the trip, so read them
		// positionally rather than demanding the full width.
		fields := strings.SplitN(line, "|", windowLabelFields)
		at := func(i int) string {
			if i < len(fields) {
				return fields[i]
			}
			return ""
		}
		if at(0) == "" {
			continue
		}
		// The stamp is "<origin> <dir>"; the origin is scheme-less and has no
		// space, so the first space splits it, and an origin-less stamp
		// (" <dir>") still records which dir the probe ran for.
		origin, stampDir, _ := strings.Cut(cleanLabelValueExact(at(22), urlMaxRunes+1+dirMaxRunes), " ")
		originDir := matching(stampDir, dirRe)
		dir := matching(cleanLabelValueExact(at(14), dirMaxRunes), dirRe)
		repo := ""
		if originDir != "" && originDir == dir {
			repo = githubSlug(origin)
		}
		// Only a mirrored source window carries a repo of its own.
		if owner, name, ok := strings.Cut(cleanLabelValueExact(at(30), urlMaxRunes), "/"); ok && validSlug(owner, name) {
			repo = owner + "/" + name
		}
		out = append(out, labelRow{
			id:          at(0),
			crewName:    cleanLabelValue(at(1), crewNameMaxRunes),
			crewColor:   matching(cleanLabelValue(at(2), labelTextMaxRunes), crewColorRe),
			prNumber:    matching(cleanLabelValue(at(3), labelTextMaxRunes), digitsRe),
			prState:     matching(cleanLabelValue(at(4), labelTextMaxRunes), lowerWordRe),
			prCheck:     matching(cleanLabelValue(at(5), labelTextMaxRunes), lowerWordRe),
			prMergeable: matching(cleanLabelValue(at(6), labelTextMaxRunes), lowerWordRe),
			prPlain:     cleanLabelValue(at(7), labelTextMaxRunes),
			// Identity fields drop rather than truncate; the two titles are
			// display text and truncate. See cleanLabelValueExact.
			issueProvider:  matching(cleanLabelValueExact(at(8), providerMaxRunes), lowerWordRe),
			issueID:        matching(cleanLabelValueExact(at(9), issueIDMaxRunes), issueIDRe),
			issueURL:       matching(cleanLabelValueExact(at(10), urlMaxRunes), urlRe),
			prURL:          matching(cleanLabelValueExact(at(11), urlMaxRunes), urlRe),
			prDraft:        matching(cleanLabelValueExact(at(12), prDraftMaxRunes), prDraftRe),
			branch:         matching(cleanLabelValueExact(at(13), branchMaxRunes), branchRe),
			dir:            dir,
			issueTitle:     cleanLabelValue(at(15), labelTitleMaxRunes),
			prTitle:        cleanLabelValue(at(16), labelTitleMaxRunes),
			prReview:       matching(cleanLabelValueExact(at(17), reviewMaxRunes), reviewRe),
			prAutoMerge:    matching(cleanLabelValueExact(at(18), prDraftMaxRunes), prDraftRe),
			prProgress:     matching(cleanLabelValueExact(at(19), progressMaxRunes), progressRe),
			crewBranch:     matching(cleanLabelValueExact(at(20), crewBranchMaxRunes), crewBranchRe),
			crewID:         matching(cleanLabelValueExact(at(21), crewIDMaxRunes), crewIDRe),
			originDir:      originDir,
			repo:           repo,
			crewPhase:      matching(cleanLabelValueExact(at(23), crewPhaseMaxRunes), crewPhaseRe),
			crewPhaseStep:  matching(cleanLabelValueExact(at(24), crewPhaseStepMaxRunes), progressRe),
			crewAC:         matching(cleanLabelValueExact(at(25), crewACMaxRunes), progressRe),
			crewAlert:      cleanLabelValue(neutralizeFormat(at(26)), labelTextMaxRunes),
			crewSummary:    cleanLabelValue(neutralizeFormat(at(27)), labelTextMaxRunes),
			crewModelShort: matching(cleanLabelValueExact(at(28), crewModelMaxRunes), crewModelRe),
			crewTier:       matching(cleanLabelValueExact(at(29), crewTierMaxRunes), lowerWordRe),
			originHost:     matching(cleanLabelValueExact(at(31), hostMaxRunes), hostRe),
			labelID:        cleanLabelValue(at(32), labelTextMaxRunes),
			labelRest:      cleanLabelValue(at(33), labelTitleMaxRunes),
		})
	}
	return out
}

// cleanLabelValue drops framing bytes and #[...] markup (stripWindowName, whose
// '#'-doubling twin is deliberately not used — the local label options already
// store raw '#', so a bridge copy must too), then caps the length.
//
// Two values are dropped whole rather than cleaned, because cfg.LocalTmux execs
// without a shell and tmux's own parser sees the argv: one beginning with '-',
// which args_parse reads as a flag, and one that is exactly ";", the separator
// joining apply's per-window command sequence — tmux fails the whole batch on it
// ("empty value", exit 1) and drops every later option in that sequence. A ';'
// inside a value is not a separator and is kept.
//
// NOT format-safe by itself: stripWindowName removes '#[...]' markup but leaves
// '#{...}' and '#(...)' intact. Only a value passed through neutralizeFormat
// first (crewAlert, crewSummary) is safe to interpolate into a rendered format.
// Every consumer of
// the values this cleaner produces reads them as plain text — the enrich card
// via `show-options -w` stdout, then Go string rendering — so a remote-supplied
// title carrying '#(cmd)' can only garble a display today. Interpolate one into
// a rendered tmux format and that becomes command execution on the LOCAL host,
// off a remote-controlled value: a genuine remote-to-local crossing, not the
// garbling this currently is. A future consumer that needs a format-safe value
// must call neutralizeFormat itself rather than assume this did it.
func cleanLabelValue(v string, maxRunes int) string {
	v = stripWindowName(v)
	if strings.HasPrefix(v, "-") || v == ";" {
		return ""
	}
	r := []rune(v)
	if len(r) > maxRunes {
		return string(r[:maxRunes])
	}
	return v
}

// neutralizeFormat deletes every '#', the only byte that opens '#(…)', '#{…}'
// or '#[…]' in a tmux format. Delete before cleanLabelValue so '#;' and '#-n'
// collapse to a value its whole-value drops then reject.
func neutralizeFormat(v string) string {
	return strings.ReplaceAll(v, "#", "")
}

// cleanLabelValueExact rejects where cleanLabelValue repairs: it shares the
// whole-value drops for a leading '-' and a bare ';', but returns "" for a value
// over the cap, and for one stripWindowName would have had to alter at all.
//
// Truncation is right for display text and wrong for an identity: a cut URL
// opens the wrong page, a cut branch refreshes the wrong branch on the remote,
// and a cut path names a directory that is not the one on screen. Every consumer
// already renders an absent value correctly, so a silent wrong value is worse.
//
// stripWindowName DELETES rather than rejects, which is the same failure by a
// quieter route: "https://host/a#[b]c" would come back as "https://host/ac",
// which still satisfies urlRe and still opens the wrong page. Hence a
// before/after compare rather than a '#[' test — it costs the same and cannot be
// outflanked by whatever stripWindowName learns to strip next. A '|' is already
// handled a layer earlier by the remote's #{s/[|]/ /:…}, which turns it into a
// space that fails every validator here.
func cleanLabelValueExact(v string, maxRunes int) string {
	if stripWindowName(v) != v {
		return ""
	}
	if strings.HasPrefix(v, "-") || v == ";" {
		return ""
	}
	if len([]rune(v)) > maxRunes {
		return ""
	}
	return v
}

// matching keeps v only if it is shaped as expected; a failure is an empty
// value, which unsets the option rather than stamping something a format string
// would have to survive.
func matching(v string, re *regexp.Regexp) string {
	if !re.MatchString(v) {
		return ""
	}
	return v
}

// labelShipper stamps the remote's window labels onto the local mirror windows
// under @bridge_* names, the way agentShipper does the remote's pane state —
// one level up, window options rather than pane options.
type labelShipper struct {
	written   map[string]writtenLabels // remote window id -> what was last written for it
	probed    map[string]string        // remote window id -> dir the origin probe last ran for
	lastPoll  time.Time
	lastApply time.Time // last time queued rows were applied; bounds the burst wait
	lastGen   uint64    // registry generation the last backstop read was made against

	// subscribed is set per connection by Run once the remote has accepted the
	// subscription; false leaves this shipper polling.
	subscribed bool
	// pending holds the rows notifications carried, keyed by remote window id so
	// a burst collapses to one row per window, and applied by flush rather than
	// by the dispatch that queued them.
	pending map[string]labelRow
}

// writtenLabels is one remote window's last stamp, and the local window it
// landed on. The local target is part of the key, not just the payload:
// retireMirror rebuilds a dead mirror through closeWindow + reconcileWindows,
// which re-adds the SAME remote id against a fresh local window, so a row
// compare alone would suppress the re-stamp and leave the replacement bare.
// agentShipper needs no equivalent because it keys on the local pane id, which
// a rebuild changes.
type writtenLabels struct {
	localWin string
	row      labelRow
}

func newLabelShipper() *labelShipper {
	return &labelShipper{
		written: map[string]writtenLabels{},
		probed:  map[string]string{},
		pending: map[string]labelRow{},
	}
}

// queue records the row a %subscription-changed line carried. Pure: it is
// called from dispatch, which may itself be running inside a reply reader's
// drain, so it must not read the remote or fork tmux.
func (s *labelShipper) queue(value string) {
	for _, r := range parseWindowLabels(value) {
		s.pending[r.id] = r
	}
}

// flush applies whatever the notifications queued, then re-reads the remote if a
// backstop read is due. Main loop only: rt is not safe to share.
//
// Both halves feed the same apply, and the reflow is decided once for the pass
// so a snapshot that moves twenty windows still costs one — a label change
// alters no window count, so reflow's count:width:height cache would skip it
// (the @window_bridge_name precedent), but it is one forced reflow either way.
func (s *labelShipper) flush(cfg Config, reg *registry, rt roundTrip, gen uint64, drained bool) {
	changed := false
	if queuedApplyDue(len(s.pending), drained, s.lastApply) {
		rows := make([]labelRow, 0, len(s.pending))
		for _, r := range s.pending {
			rows = append(rows, r)
		}
		clear(s.pending)
		s.lastApply = time.Now()
		changed = s.apply(cfg, reg, rows)
		s.probeOrigin(reg, rt, rows)
	}
	if due(s.lastPoll, pollFloor(s.subscribed, windowLabelPollInterval, windowLabelBackstopInterval), gen, s.lastGen) {
		s.lastPoll, s.lastGen = time.Now(), gen
		if l, ok := one(rt, fmt.Sprintf("list-windows -t %s -F %s", tmuxQuote(cfg.RemoteSession), tmuxQuote(ctlSafe(windowLabelFormat)))); ok && l.Kind != controlmode.Error {
			rows := parseWindowLabels(string(l.Data))
			changed = s.apply(cfg, reg, rows) || changed
			s.probeOrigin(reg, rt, rows)
		}
	}
	if changed {
		cfg.reflow()
	}
}

// apply stamps the rows whose values moved, and reports whether any did.
//
// A bare mirror's FIRST pass counts as changed: seen is false, so the row
// compare cannot fire and the window gets one `-u` per option for a row carrying
// nothing, forcing one reflow at daemon start.
func (s *labelShipper) apply(cfg Config, reg *registry, rows []labelRow) (changed bool) {
	for _, r := range rows {
		mw, ok := reg.byRemoteID(r.id)
		if !ok {
			continue
		}
		// A dedicated mirror's non-worker windows are identified by the
		// session, so they name no host.
		if r.originHost != "" {
			r.cardHost = r.originHost
		} else if r.crewName != "" || cfg.Placed {
			r.cardHost = matching(cfg.RemoteHost, hostRe)
		}
		prev, seen := s.written[r.id]
		seen = seen && prev.localWin == mw.localWin
		if seen && prev.row == r {
			continue
		}
		s.written[r.id] = writtenLabels{localWin: mw.localWin, row: r}

		// One argv command sequence per window — the form
		// tmux-reflow-windows already uses — so a first pass over N windows
		// costs N forks rather than 9N.
		var argv []string
		for _, o := range bridgeLabelOptions {
			v := o.get(r)
			if seen && o.get(prev.row) == v {
				continue
			}
			if len(argv) > 0 {
				argv = append(argv, ";")
			}
			if v == "" {
				// An empty remote value unsets, so a mirror whose remote
				// carries nothing is option-free rather than holding "".
				argv = append(argv, "set-option", "-w", "-t", mw.localWin, "-u", o.opt)
				continue
			}
			argv = append(argv, "set-option", "-w", "-t", mw.localWin, o.opt, v)
		}
		if len(argv) == 0 {
			continue
		}
		_ = cfg.LocalTmux(argv...)
		changed = true
	}

	// Forget by absence from the REGISTRY, not from the reply as
	// agentShipper.apply does: a remote window that vanishes from list-windows
	// while its mirror is still registered keeps its last stamp until
	// reconcileWindows closes it.
	for id := range s.written {
		if _, ok := reg.byRemoteID(id); !ok {
			delete(s.written, id)
		}
	}
	for id := range s.probed {
		if _, ok := reg.byRemoteID(id); !ok {
			delete(s.probed, id)
		}
	}
	return changed
}

// probeOrigin asks the remote to stamp @og_bridge_origin for every row whose
// dir has no stamp of its own yet, once per (window, dir). An unmirrored window
// is skipped: apply forgets it, which would otherwise re-probe it every pass. The answer comes
// home as a label row, so a window whose origin never resolves is probed once,
// not on every pass. All commands go out before any reply is awaited, so a
// first connect over N windows costs one round-trip.
func (s *labelShipper) probeOrigin(reg *registry, rt roundTrip, rows []labelRow) {
	var cmds []string
	for _, r := range rows {
		if r.dir == "" || r.originDir == r.dir || s.probed[r.id] == r.dir {
			continue
		}
		if _, mirrored := reg.byRemoteID(r.id); !mirrored {
			continue
		}
		cmd, ok := originProbeCmd(r.id)
		if !ok {
			continue
		}
		s.probed[r.id] = r.dir
		cmds = append(cmds, cmd)
	}
	if len(cmds) == 0 {
		return
	}
	next := rt(cmds...)
	for range cmds {
		if _, ok := next(); !ok {
			return
		}
	}
}

// clear unsets every option this bridge wrote, while the mirror windows still
// exist. Near-vacuous in production — teardown ends in kill-session and window
// options die with the session — so unlike agentShipper.clear, whose files
// outlive tmux, this is kept for symmetry and for the paths where that kill
// fails.
func (s *labelShipper) clear(cfg Config, reg *registry) {
	for id := range s.written {
		mw, ok := reg.byRemoteID(id)
		if !ok {
			continue
		}
		var argv []string
		for _, o := range bridgeLabelOptions {
			if len(argv) > 0 {
				argv = append(argv, ";")
			}
			argv = append(argv, "set-option", "-w", "-t", mw.localWin, "-u", o.opt)
		}
		_ = cfg.LocalTmux(argv...)
	}
	s.written = map[string]writtenLabels{}
}
