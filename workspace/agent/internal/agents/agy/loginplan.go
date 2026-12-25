package agy

import (
	"regexp"
	"strconv"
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
	planRowRe  = regexp.MustCompile(`(?m)^\s*([>❯]?)\s*(\d+)\.\s+(\S.*?)\s*$`)
	planFootRe = regexp.MustCompile(`enter Select`)
)

// planScreen holds the last reading of the screen: it is acted on only when two polls in a row
// read the same, because the output is read mid-draw.
type planScreen struct {
	read bool
	last string
}

// readPlans returns the plans the plan screen in out offers, and the label of its selected row.
// ok is false until the whole screen is there. out is cumulative and a redraw may repeat only the
// rows that changed, without the title, so the last drawing of each row number counts.
func readPlans(out string) (plans []string, selected string, ok bool) {
	i := strings.LastIndex(out, planTitle)
	if i < 0 || !planFootRe.MatchString(out[i:]) {
		return nil, "", false
	}
	rows, marked := map[int]string{}, 0
	for _, m := range planRowRe.FindAllStringSubmatch(out[i:], -1) {
		n, err := strconv.Atoi(m[2])
		if err != nil {
			continue
		}
		rows[n] = m[3]
		if m[1] != "" {
			marked = n
		} else if marked == n {
			marked = 0
		}
	}
	for n := 1; rows[n] != ""; n++ {
		if strings.HasPrefix(rows[n], planOtherLabel) {
			return plans, rows[marked], true
		}
		plans = append(plans, rows[n])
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
		seen.read = false
		return false, nil
	}
	reading := strings.Join(append(plans, selected), "\n")
	if !seen.read || reading != seen.last {
		seen.read, seen.last = true, reading
		return false, nil
	}
	switch {
	case len(plans) == 0:
		return false, errString("agy found no plan for this Google account. Check that Antigravity is available to it, then start again")
	case len(plans) > 1:
		return false, errString("this Google account has more than one plan (" + strings.Join(plans, ", ") +
			"). Run agy in a Shell session, sign in there and choose the plan")
	case selected != plans[0]:
		return false, nil // never Enter on a row that was not read as the plan
	}
	_, err = f.Ptmx.Write([]byte(keyEnter))
	return err == nil, err
}
