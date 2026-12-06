package render

import (
	"strconv"
	"strings"
)

// The dispatcher's crew stamps (window options, each unset when unknown). They
// are read from the @bridge_crew_* twins on a mirror window (@bridge_win, placed or
// dedicated) and from the plain @crew_* options otherwise; a mirror never falls
// through to local residue.
const (
	crewPhaseOpt   = "#{?#{@bridge_win},#{@bridge_crew_phase},#{@crew_phase}}"
	crewStepOpt    = "#{?#{@bridge_win},#{@bridge_crew_phase_step},#{@crew_phase_step}}"
	crewACOpt      = "#{?#{@bridge_win},#{@bridge_crew_ac},#{@crew_ac}}"
	crewAlertOpt   = "#{?#{@bridge_win},#{@bridge_crew_alert},#{@crew_alert}}"
	crewSummaryOpt = "#{?#{@bridge_win},#{@bridge_crew_summary},#{@crew_summary}}"
	crewModelOpt   = "#{?#{@bridge_win},#{@bridge_crew_model_short},#{@crew_model_short}}"
	crewTierOpt    = "#{?#{@bridge_win},#{@bridge_crew_tier},#{@crew_tier}}"

	// crewGaugeCells is the six pipeline stages: spec, plan, execute, gate,
	// review, ship.
	crewGaugeCells = 6
)

// crewModelTier is the dim "model·tier" text; either half alone draws without
// the dot. crewModelTierAny is non-empty only when one of them is set.
const (
	crewModelTierAny = crewModelOpt + crewTierOpt
	crewModelTier    = crewModelOpt + "#{?#{&&:" + crewModelOpt + "," + crewTierOpt + "},·,}" + crewTierOpt
)

// crewStatus is the crew part of a card's line 2.
type crewStatus struct {
	drawn string // icons, age, zoom marker, then the crew segments
	probe string // plain text, non-empty exactly when a crew status item is set
}

func fmtSum(a, b string) string { return "#{e|+:" + a + "," + b + "}" }

// fmtGap is the width of a separating space, 1 when w is positive.
func fmtGap(w string) string { return "#{?#{e|>:" + w + ",0},1,0}" }

// newCrewStatus builds line 2: after the icons, age and zoom marker, a gauge
// (one ● per completed stage, ◉ the current one, ○ the pending ones), the phase
// word and the AC count. A set alert replaces the gauge with "▲ <alert>" in red;
// a set summary (the dispatcher's window) replaces the gauge, word and AC. A
// terminal phase has no step, so it draws the word alone.
//
// The tail is dropped item by item while the line is wider than limit (the
// row's clip limit L): AC, then the phase word, then the gauge. Each gate
// compares the width of everything drawn up to and including that item with
// limit, so a dropped item takes every later one with it. No item ends in a
// style directive, because the clip also appends its ellipsis to a line of
// exactly L cells that does: the gauge and AC restore the style at the start of
// the item after them instead. The alert and the summary are exempt (the row's own clip
// trims them last), and an alert drops the age first when the two do not fit.
// All of it is a function of the options and the width, never of the row count.
//
// Each width holds the previous gate's width once, never a second time inside
// its separator test: tmux re-expands a sub-expression at every textual
// occurrence, and that doubling at every gate grew the line to ~30 KB, enough to
// push the row past tmux's 100 ms format budget on a slow machine. The branches
// (alert, summary, gauge, word only) each know whether a separator precedes an
// item, so most gaps are the literal 1.
func newCrewStatus(parts *rowParts, base, age, ageProbe, limit string) crewStatus {
	dim := "#[fg=#{@og_c_dim}]"
	icon := "#{@window_icon_display}"
	fit := func(w string) string { return "#{e|<=:" + w + "," + limit + "}" }
	gap := func(w string) string { return "#{?#{e|>:" + w + ",0}, ,}" }
	// term is an item's contribution to a cumulative width: its width and the
	// separator before it, nothing when it is empty.
	term := func(itemW, gapW string) string {
		return "#{?#{e|>:" + itemW + ",0}," + fmtSum(gapW, itemW) + ",0}"
	}
	when := func(cond, yes, no string) string { return "#{?" + cond + "," + yes + "," + no + "}" }

	wIcons := "#{w:" + icon + sideZoom + "}"
	wAge := "#{w:" + ageProbe + "}"
	wBase := fmtSum(wIcons, wAge)
	alertW := fmtSum("2", "#{w:"+crewAlertOpt+"}")
	wordW := when(crewPhaseOpt, "#{w:"+crewPhaseOpt+"}", "0")
	acW := when(crewACOpt, "#{w:"+crewACOpt+"}", "0")

	// wordAC is the phase word and the AC after a slot that ends at w1. A
	// positive w1 makes every gap 1. Otherwise w1 may be 0 and only the word's gap
	// is tested, so the AC returned then is not valid: a step always has a slot.
	wordAC := func(w1 string, positive bool) (word, ac string) {
		gapW, gapDrawn := "1", " "
		if !positive {
			gapW, gapDrawn = fmtGap(w1), gap(w1)
		}
		w2 := fmtSum(w1, term(wordW, gapW))
		word = when(crewPhaseOpt, when(fit(w2), base+gapDrawn+crewPhaseOpt, ""), "")
		w3 := fmtSum(w2, term(acW, "1"))
		ac = when(crewACOpt, when(fit(w3), " "+dim+crewACOpt, ""), "")
		return word, ac
	}

	idx := "#{s|/.*||:" + crewStepOpt + "}"
	var cells strings.Builder
	for k := 1; k <= crewGaugeCells; k++ {
		n := strconv.Itoa(k)
		cells.WriteString("#{?#{e|<:" + n + "," + idx + "},●,#{?#{e|==:" + n + "," + idx + "},◉,○}}")
	}
	gaugeCells := parts.ref("gauge", cells.String())

	// An alert is drawn whatever the width; the summary suppresses word and AC.
	alertAfter := func(w0 string) string {
		w1 := fmtSum(fmtSum(w0, fmtGap(w0)), alertW)
		word, ac := wordAC(w1, true)
		return gap(w0) + "#[fg=#{@thm_red}]▲ " + crewAlertOpt +
			when(crewSummaryOpt, "", word+when(crewStepOpt, ac, ""))
	}
	// The age goes first when an alert would not fit beside it.
	ageFits := fit(fmtSum(wBase, fmtSum(fmtGap(wBase), alertW)))
	withAlert := when(ageFits, age+sideZoom+alertAfter(wBase), sideZoom+alertAfter(wIcons))

	// The gauge's width is the base, the cells and a gap that exists only when the
	// base is not empty; deciding that once spares each gate the gap's own test.
	gaugeAt := func(w1, lead string) string {
		word, ac := wordAC(w1, true)
		return when(fit(w1), lead+dim+gaugeCells+word+ac, "")
	}
	gauge := when("#{e|>:"+wBase+",0}",
		gaugeAt(fmtSum(wBase, strconv.Itoa(crewGaugeCells+1)), " "),
		gaugeAt(strconv.Itoa(crewGaugeCells), ""))
	wordOnly, _ := wordAC(wBase, false)
	noAlert := age + sideZoom + when(crewSummaryOpt, gap(wBase)+crewSummaryOpt,
		when(crewStepOpt, gauge, wordOnly))

	return crewStatus{
		drawn: icon + when(crewAlertOpt, withAlert, noAlert),
		probe: crewPhaseOpt + crewAlertOpt + crewSummaryOpt,
	}
}
