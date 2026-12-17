package claude

import (
	"regexp"
	"strings"
	"unicode"
)

var (
	planFooterRe  = regexp.MustCompile(`^\s*ctrl\+g to edit\b`)
	planFirstRow  = regexp.MustCompile(`^\s*❯?\s*1\.\s+Yes\b`)
	planCursorRow = regexp.MustCompile(`^\s*❯\s*\d\.\s+(Yes\b)?`)
)

const (
	// planQuestion is the end of the question: 2.1.351 draws only this, older versions put
	// "Claude has written up a plan and is ready to execute." in front.
	planQuestion = "Would you like to proceed?"
	// planFooterWrap is how many lines the plan file path in the footer may wrap onto in a narrow
	// pane. Whatever replaces the dialog (the composer, another dialog) draws a rule or a cursor.
	planFooterWrap = 6
	planMenuLines  = 24
)

// PlanScreen is what a claude pane shows of the plan approval dialog. The zero value is no dialog.
type PlanScreen struct {
	Up       bool
	Approves bool // Enter takes a "Yes" row: the cursor can have been moved to one that does not
	tail     string
}

// ReadPlanDialog looks for the plan approval dialog at the bottom of a claude pane. It decides
// whether a key may be typed, so when in doubt it answers that there is none.
//
// Like ParsePermissionMenu it is anchored on the bottom, which keeps a dialog quoted in the
// conversation above from being read as the live one. The number of rows and the labels after
// the first differ by CLI version and are not checked.
func ReadPlanDialog(pane string) PlanScreen {
	var lines []string
	for _, ln := range strings.Split(strings.ReplaceAll(pane, "\r", ""), "\n") {
		if strings.TrimSpace(ln) != "" {
			lines = append(lines, ln)
		}
	}
	if n := len(lines); n > 0 && permLabelRuleRe.MatchString(lines[n-1]) {
		lines = lines[:n-1]
	}
	foot := len(lines) - 1
	for ; foot >= 0 && !planFooterRe.MatchString(lines[foot]); foot-- {
		if len(lines)-1-foot >= planFooterWrap || strings.ContainsAny(lines[foot], "❯─") {
			return PlanScreen{}
		}
	}
	var d PlanScreen
	cursor := false
	for i := foot - 1; i > 0 && i >= foot-planMenuLines; i-- {
		if m := planCursorRow.FindStringSubmatch(lines[i]); m != nil && !cursor {
			cursor, d.Approves = true, m[1] != ""
		}
		if planFirstRow.MatchString(lines[i]) {
			// The question wraps in a narrow pane.
			above := strings.Join(strings.Fields(strings.Join(lines[max(0, i-4):i], " ")), " ")
			if !cursor || !strings.HasSuffix(above, planQuestion) {
				return PlanScreen{}
			}
			d.Up, d.tail = true, planTail(lines[:i])
			return d
		}
	}
	return PlanScreen{}
}

// planTailLines is how many lines of the plan above the question are compared. Enough to tell plans
// apart, few enough that a table or another block drawn unlike its source rarely falls into them.
const planTailLines = 3

// planTail is the last lines of the plan the dialog shows: those above the rule over the question.
func planTail(lines []string) string {
	rule := func(ln string) bool { return strings.Trim(ln, " ─╌▔") == "" }
	i := len(lines) - 1
	for ; i >= 0 && !rule(lines[i]); i-- {
	}
	for ; i >= 0 && rule(lines[i]); i-- {
	}
	end := i + 1
	for ; i >= 0 && !rule(lines[i]) && end-i <= planTailLines; i-- {
	}
	return letters(strings.Join(lines[i+1:end], "\n"))
}

var (
	planFenceRe = regexp.MustCompile("(?m)^\\s*(```|~~~).*$")
	planLinkRe  = regexp.MustCompile(`\]\([^)\s]*\)`)
)

// letters drops everything the terminal may draw differently from the Markdown source: spacing and
// wrapping, list markers, emphasis, borders.
func letters(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) {
			return r
		}
		return -1
	}, s)
}

// Shows reports whether the dialog is the one for plan (its Markdown): the end of the plan on screen
// is part of it. An older version scrolls a long plan, so the end on screen is not always the end of
// the plan. A block drawn unlike its source reads as another plan.
func (d PlanScreen) Shows(plan string) bool {
	if !d.Up || d.tail == "" {
		return false
	}
	plan = planFenceRe.ReplaceAllString(plan, "")
	return strings.Contains(letters(plan), d.tail) || strings.Contains(letters(planLinkRe.ReplaceAllString(plan, "]")), d.tail)
}
