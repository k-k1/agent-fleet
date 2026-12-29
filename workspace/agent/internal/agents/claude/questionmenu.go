package claude

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

var questionRowRe = regexp.MustCompile(`^\s*(❯)?\s*(\d{1,2})\.\s+(\S.*)$`)

const (
	// questionFooterWrap is how many lines the footer may wrap onto in a narrow pane.
	questionFooterWrap = 3
	questionMenuLines  = 200
)

// questionFooters are the letters of the footer of a question without previews, by CLI version
// (2.1.327, 2.1.358), questionOwn the rows of claude's own that follow the options there.
var (
	questionFooters = []string{"entertoselecttonavigateesctocancel", "tonavigateentertoselectesctocancel"}
	questionOwn     = [][]string{{"Typesomething", "Chataboutthis"}, {"Typesomethingelse"}}
)

// QuestionRow reads which option (from 0) of one single-choice AskUserQuestion is highlighted at the
// bottom of a claude pane. It decides which keys may be typed, so it answers false unless the pane
// shows exactly this question with exactly these options, and the highlight stands on a row of it:
// claude's own rows come after the last option.
//
// Like ParsePermissionMenu it is anchored on the bottom, which keeps a dialog quoted in the
// conversation above from being read as the live one. Texts are compared by their letters and digits,
// because the pane wraps them and draws their markup.
func QuestionRow(pane, question string, options []string) (row int, ok bool) {
	var lines []string
	for _, ln := range strings.Split(strings.ReplaceAll(pane, "\r", ""), "\n") {
		if strings.TrimSpace(ln) != "" {
			lines = append(lines, ln)
		}
	}
	if n := len(lines); n > 0 && permLabelRuleRe.MatchString(lines[n-1]) {
		lines = lines[:n-1]
	}
	foot, footer := len(lines)-1, ""
	for ; ; foot-- {
		if foot < 0 || len(lines)-foot > questionFooterWrap || strings.ContainsAny(lines[foot], "❯─") {
			return 0, false
		}
		if footer = strings.ToLower(lettersOf(lines[foot])) + footer; slices.Contains(questionFooters, footer) {
			break
		}
	}
	for _, own := range questionOwn {
		if row, ok := questionRow(lines[max(0, foot-questionMenuLines):foot], question, options, own); ok {
			return row, true
		}
	}
	return 0, false
}

// questionRow is QuestionRow for the lines above the footer and one version's own rows.
func questionRow(lines []string, question string, options, own []string) (row int, ok bool) {
	want := make([]string, 0, len(options)+len(own))
	for _, o := range options {
		want = append(want, lettersOf(o))
	}
	want = append(want, own...)

	next, under := len(want), "" // the row looked for, and the text of its further lines
	row = -1
	i := len(lines) - 1
	for ; next > 0; i-- {
		if i < 0 {
			return 0, false
		}
		if permTopRuleRe.MatchString(lines[i]) {
			continue // between claude's own two rows
		}
		m := questionRowRe.FindStringSubmatch(lines[i])
		if m != nil && m[2] == strconv.Itoa(next) {
			text := lettersOf(m[3]) + under
			if want[next-1] == "" || !strings.HasPrefix(text, want[next-1]) {
				return 0, false
			}
			if m[1] != "" {
				if row >= 0 {
					return 0, false
				}
				row = next - 1
			}
			next, under = next-1, ""
			continue
		}
		if strings.Contains(lines[i], "❯") {
			return 0, false
		}
		under = lettersOf(lines[i]) + under
	}
	above := ""
	for ; i >= 0 && !permTopRuleRe.MatchString(lines[i]); i-- {
		above = lettersOf(lines[i]) + above
	}
	q := lettersOf(question)
	return row, row >= 0 && q != "" && strings.HasSuffix(above, q)
}

func lettersOf(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsNumber(r) || unicode.IsMark(r) {
			return r
		}
		return -1
	}, s)
}
