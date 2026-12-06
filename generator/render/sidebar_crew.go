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
func newCrewStatus(base, age, ageProbe, limit string) crewStatus {
	dim := "#[fg=#{@og_c_dim}]"
	icon := "#{@window_icon_display}"
	fit := func(w string) string { return "#{e|<=:" + w + "," + limit + "}" }

	wIcons := "#{w:" + icon + sideZoom + "}"
	wAge := "#{w:" + ageProbe + "}"
	wBase := fmtSum(wIcons, wAge)
	alertW := "#{?" + crewAlertOpt + "," + fmtSum("2", "#{w:"+crewAlertOpt+"}") + ",0}"
	// The age goes first when an alert would not fit beside it.
	ageOn := "#{?" + crewAlertOpt + "," + fit(fmtSum(wBase, fmtSum(fmtGap(wBase), alertW))) + ",1}"
	w0 := "#{?" + ageOn + "," + wBase + "," + wIcons + "}"

	slotW := "#{?" + crewAlertOpt + "," + alertW + ",#{?" + crewSummaryOpt + ",#{w:" + crewSummaryOpt + "},#{?" + crewStepOpt + "," +
		strconv.Itoa(crewGaugeCells) + ",0}}}"
	w1 := fmtSum(w0, "#{?#{e|>:"+slotW+",0},"+fmtSum(fmtGap(w0), slotW)+",0}")
	wordW := "#{?" + crewSummaryOpt + ",0,#{?" + crewPhaseOpt + ",#{w:" + crewPhaseOpt + "},0}}"
	w2 := fmtSum(w1, "#{?#{e|>:"+wordW+",0},"+fmtSum(fmtGap(w1), wordW)+",0}")
	acW := "#{?" + crewSummaryOpt + ",0,#{?" + crewStepOpt + ",#{?" + crewACOpt + ",#{w:" + crewACOpt + "},0},0}}"
	w3 := fmtSum(w2, "#{?#{e|>:"+acW+",0},"+fmtSum(fmtGap(w2), acW)+",0}")

	gap := func(w string) string { return "#{?#{e|>:" + w + ",0}, ,}" }
	idx := "#{s|/.*||:" + crewStepOpt + "}"
	var cells strings.Builder
	for k := 1; k <= crewGaugeCells; k++ {
		n := strconv.Itoa(k)
		cells.WriteString("#{?#{e|<:" + n + "," + idx + "},●,#{?#{e|==:" + n + "," + idx + "},◉,○}}")
	}
	alert := gap(w0) + "#[fg=#{@thm_red}]▲ " + crewAlertOpt
	summary := gap(w0) + crewSummaryOpt
	gauge := "#{?" + fit(w1) + "," + gap(w0) + dim + cells.String() + ",}"
	slot := "#{?" + crewAlertOpt + "," + alert + ",#{?" + crewSummaryOpt + "," + summary + ",#{?" + crewStepOpt + "," + gauge + ",}}}"
	word := "#{?" + crewSummaryOpt + ",,#{?" + crewPhaseOpt + ",#{?" + fit(w2) + "," + base + gap(w1) + crewPhaseOpt + ",},}}"
	ac := "#{?" + crewSummaryOpt + ",,#{?" + crewStepOpt + ",#{?" + crewACOpt + ",#{?" + fit(w3) + "," + gap(w2) + dim + crewACOpt + ",},},}}"

	return crewStatus{
		drawn: icon + "#{?" + ageOn + "," + age + ",}" + sideZoom + slot + word + ac,
		probe: crewPhaseOpt + crewAlertOpt + crewSummaryOpt,
	}
}
