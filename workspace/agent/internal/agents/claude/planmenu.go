package claude

import (
	"regexp"
	"strings"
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

// PlanDialog reports whether the plan approval dialog is at the bottom of a claude pane, and
// whether an Enter would approve: the cursor can have been moved to a row that does not. It
// decides whether a key may be typed, so when in doubt it answers false.
//
// Like ParsePermissionMenu it is anchored on the bottom, which keeps a dialog quoted in the
// conversation above from being read as the live one. The number of rows and the labels after
// the first differ by CLI version and are not checked.
func PlanDialog(pane string) (up, enterApproves bool) {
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
			return false, false
		}
	}
	cursor := false
	for i := foot - 1; i > 0 && i >= foot-planMenuLines; i-- {
		if m := planCursorRow.FindStringSubmatch(lines[i]); m != nil && !cursor {
			cursor, enterApproves = true, m[1] != ""
		}
		if planFirstRow.MatchString(lines[i]) {
			// The question wraps in a narrow pane.
			above := strings.Join(strings.Fields(strings.Join(lines[max(0, i-4):i], " ")), " ")
			up = cursor && strings.HasSuffix(above, planQuestion)
			return up, up && enterApproves
		}
	}
	return false, false
}
