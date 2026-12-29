package claude

import (
	"strings"
	"testing"
)

// The dialog as claude 2.1.327 and 2.1.358 drew it (see TestClaudeDialogContractLive), and what must not be
// taken for it: a key is typed on the strength of this answer.
func TestQuestionRow(t *testing.T) {
	live := strings.TrimRight(readPermFixture(t, "ask_user_question_one_question_2_1_327.txt"), "\n")
	newer := readPermFixture(t, "ask_user_question_one_question_2_1_358.txt")
	swap := func(pairs ...string) string {
		out := live
		for i := 0; i < len(pairs); i += 2 {
			if !strings.Contains(out, pairs[i]) {
				t.Fatalf("the screen has no %q", pairs[i])
			}
			out = strings.Replace(out, pairs[i], pairs[i+1], 1)
		}
		return out
	}
	rule := strings.Repeat("─", 40)
	narrow := rule + "\n ☐ Store\n\nWhich `store` should the new\nservice use, and why?\n\n  1. A database in the same\n     cluster\n     Cheap\n❯ 2. 新しい\n     データベース\n  3. Type something.\n" + rule + "\n  4. Chat about this\n\nEnter to select · ↑/↓ to\nnavigate · Esc to cancel\n\n"
	ab := []string{"A", "B"}
	for name, c := range map[string]struct {
		screen, question string
		options          []string
		row              int
		ok               bool
	}{
		"as drawn":                {live, "Pick one", ab, 0, true},
		"with a session name":     {live + "\n\n" + rule + " planner ─\n", "Pick one", ab, 0, true},
		"moved":                   {swap("❯ 1. A", "  1. A", "  2. B", "❯ 2. B"), "Pick one", ab, 1, true},
		"on a row of its own":     {swap("❯ 1. A", "  1. A", "  3. Type", "❯ 3. Type"), "Pick one", ab, 2, true},
		"wrapped, with markup":    {narrow, "Which `store` should the new service use, and why?", []string{"A database in the same cluster", "新しいデータベース"}, 1, true},
		"another question":        {live, "Pick two", ab, 0, false},
		"no question given":       {live, " ", ab, 0, false},
		"other labels":            {live, "Pick one", []string{"A", "C"}, 0, false},
		"swapped labels":          {live, "Pick one", []string{"B", "A"}, 0, false},
		"fewer options":           {live, "Pick one", []string{"A"}, 0, false},
		"more options":            {live, "Pick one", []string{"A", "B", "C"}, 0, false},
		"a label without letters": {swap("1. A", "1. +"), "Pick one", []string{"+", "B"}, 0, false},
		"no highlight":            {swap("❯ 1. A", "  1. A"), "Pick one", ab, 0, false},
		"two highlights":          {swap("  2. B", "❯ 2. B"), "Pick one", ab, 0, false},
		"answered":                {live + "\n\n● A it is.\n\n" + rule + "\n❯ \n" + rule + "\n  ? for shortcuts", "Pick one", ab, 0, false},
		"quoted over a composer":  {live + "\n" + rule + "\n❯ ", "Pick one", ab, 0, false},
		"another dialog under it": {live + "\nDo you want to proceed?\n❯ 1. Yes\n  2. No\n", "Pick one", ab, 0, false},
		"as 2.1.358 drew it":      {newer, "Pick one", ab, 0, true},
		"moved there":             {strings.NewReplacer("❯ 1. A", "  1. A", "  2. B", "❯ 2. B").Replace(newer), "Pick one", ab, 1, true},
		"more options than there": {newer, "Pick one", []string{"A", "B", "C"}, 0, false},
		"fewer options there":     {newer, "Pick one", []string{"A"}, 0, false},
		"another footer":          {strings.Replace(newer, "esc to cancel", "n to add notes · esc to cancel", 1), "Pick one", ab, 0, false},
		"nothing":                 {"", "Pick one", ab, 0, false},
		"the options cut off":     {live[strings.Index(live, "  2. B"):], "Pick one", ab, 0, false},
	} {
		if row, ok := QuestionRow(c.screen, c.question, c.options); ok != c.ok || (ok && row != c.row) {
			t.Errorf("%s: %d %v, want %d %v", name, row, ok, c.row, c.ok)
		}
	}
}
