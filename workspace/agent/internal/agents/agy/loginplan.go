package agy

import (
	"regexp"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
)

// The "Select plan" screen of agy's unified Google sign-in. It comes right after the code is
// accepted, and agy writes the login only once a plan is chosen. Measured on 1.6.4 against a
// scripted Google endpoint:
//
//	Select plan
//	Your plans
//	> 1. g1-pro-tier
//	Higher usage limits, billed through Google One
//	2. Other plan options
//	...
//	3. Sign out
//	↑/↓ Navigate · enter Select
//
// An account with no plan has the text "No plan found" and no row before "Other plan options",
// which is then row 1 and the selected one: a blind Enter would open the Google Cloud project form.
const (
	planTitle      = "Select plan"
	planOtherLabel = "Other plan options"
)

var (
	planRowRe  = regexp.MustCompile(`(?m)^\s*([>❯]?)\s*\d+\.\s+(\S.*?)\s*$`)
	planFootRe = regexp.MustCompile(`enter Select`)
)

// planScreen holds the last reading of the screen: it is acted on only when two polls in a row
// read the same, because the output is read mid-draw.
type planScreen struct{ last string }

// readPlans returns the plans the last drawn plan screen in out offers, and the label of its
// selected row. ok is false until the whole screen is there.
func readPlans(out string) (plans []string, selected string, ok bool) {
	i := strings.LastIndex(out, planTitle)
	if i < 0 {
		return nil, "", false
	}
	screen := out[i:]
	foot := planFootRe.FindStringIndex(screen)
	if foot == nil {
		return nil, "", false
	}
	for _, m := range planRowRe.FindAllStringSubmatch(screen[:foot[0]], -1) {
		if m[1] != "" && selected == "" {
			selected = m[2]
		}
		if strings.HasPrefix(m[2], planOtherLabel) {
			return plans, selected, true
		}
		plans = append(plans, m[2])
	}
	return nil, "", false
}

// answerPlan confirms the account's plan when it has exactly one, and reports whether it pressed
// the key. Which of several plans to use, and so what is billed, is the member's choice, and the
// Console has no step to ask it in: that and an account with none end the sign-in at once with the
// reason, instead of a timeout. out is agy's output after it took the code.
func answerPlan(f *agents.Flow, seen *planScreen, out string) (pressed bool, err error) {
	plans, selected, ok := readPlans(out)
	if !ok {
		return false, nil
	}
	reading := strings.Join(append(plans, selected), "\n")
	if reading != seen.last {
		seen.last = reading
		return false, nil
	}
	switch {
	case len(plans) == 0:
		return false, errString("agy found no plan for this Google account. Check that Antigravity is available to it, then start again")
	case len(plans) > 1:
		return false, errString("this Google account has more than one plan (" + strings.Join(plans, ", ") +
			"). Run agy in a terminal session, sign in there and choose the plan")
	case selected != plans[0]:
		return false, nil // never Enter on a row that was not read as the plan
	}
	_, err = f.Ptmx.Write([]byte(keyEnter))
	return err == nil, err
}
