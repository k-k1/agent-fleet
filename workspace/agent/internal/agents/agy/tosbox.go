package agy

import "regexp"

// The data-collection box on agy's terms screen. Its first state is the account's own setting
// (measured on 1.6.4: drawn checked when the account already has telemetry enabled, unchecked
// when not), and pressing Done sends what it shows to the account. A redraw writes only the
// changed cells ("x]" or " ]"), so the state is the last cell written from the row's first
// drawing on.
var (
	tosRowRe  = regexp.MustCompile(`\[[ x]\] Yes, I agree`)
	tosCellRe = regexp.MustCompile(`[ x]\]`)
)

// tosBox reads the box from the sign-in's accumulated output; drawn is false until its row has
// been printed.
func tosBox(out string) (checked, drawn bool) {
	loc := tosRowRe.FindStringIndex(out)
	if loc == nil {
		return false, false
	}
	cells := tosCellRe.FindAllString(out[loc[0]:], -1)
	return cells[len(cells)-1] == "x]", true
}
