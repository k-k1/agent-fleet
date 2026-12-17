package claude

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readCapture(t *testing.T, path ...string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(path...))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestPlanDialog(t *testing.T) {
	live := readCapture(t, "testdata", "planmenu", "2_1_351_width80.txt")
	const composer = "\n────────────────────────\n❯ \n────────────────────────\n  ⏸ plan mode on (shift+tab to cycle)\n"
	permission := readCapture(t, "testdata", "permmenu", "bash_four_options.txt")
	const twoRows = "   Claude has written up a plan and is ready to execute. Would you like to\n   proceed?\n\n" +
		"   ❯ 1. Yes, and use auto mode\n     2. Yes, manually approve edits\n\n   ctrl+g to edit in Vim ·"
	for name, c := range map[string]struct {
		pane string
		want bool
	}{
		"2.1.351, 80 columns":            {live, true},
		"2.1.351, 50 columns":            {readCapture(t, "testdata", "planmenu", "2_1_351_width50.txt"), true},
		"under the session's name rule":  {live + "──── [AF:planner] plan ─\n", true},
		"four rows":                      {readCapture(t, "..", "..", "tmuxx", "testdata", "footers", "modal_plan_approval.txt"), true},
		"two rows, 2.1.212":              {twoRows, true},
		"closed, composer below":         {live + composer, false},
		"quoted above a permission menu": {live + permission, false},
		"permission menu":                {permission, false},
		"question menu":                  {readCapture(t, "testdata", "permmenu", "ask_user_question_one_question_2_1_327.txt"), false},
		"composer":                       {composer, false},
		"unreadable pane":                {"", false},
		"footer alone":                   {"   ctrl+g to edit in Vim ·", false},
		"no cursor":                      {"   Would you like to proceed?\n\n     1. Yes\n     2. No\n\n   ctrl+g to edit in Vim ·", false},
		"first row is no approval":       {"   Would you like to proceed?\n\n   ❯ 1. No\n     2. Yes\n\n   ctrl+g to edit in Vim ·", false},
		"another question":               {"   Delete it?\n\n   ❯ 1. Yes\n     2. No\n\n   ctrl+g to edit in Vim ·", false},
	} {
		if up, approves := PlanDialog(c.pane); up != c.want || approves != c.want {
			t.Errorf("%s: up %v, Enter approves %v, want %v", name, up, approves, c.want)
		}
	}

	moved := strings.Replace(strings.Replace(live, "❯ 1.", "  1.", 1), "  3. Tell", "❯ 3. Tell", 1)
	if up, approves := PlanDialog(moved); !up || approves {
		t.Errorf("cursor on the feedback row: up %v, Enter approves %v", up, approves)
	}
	second := strings.Replace(strings.Replace(live, "❯ 1.", "  1.", 1), "  2. Yes", "❯ 2. Yes", 1)
	if up, approves := PlanDialog(second); !up || !approves {
		t.Errorf("cursor on the second Yes: up %v, Enter approves %v", up, approves)
	}
}
