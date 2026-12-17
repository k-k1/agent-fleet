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

func TestReadPlanDialog(t *testing.T) {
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
		if d := ReadPlanDialog(c.pane); d.Up != c.want || d.Approves != c.want {
			t.Errorf("%s: %+v, want %v", name, d, c.want)
		}
	}

	moved := strings.Replace(strings.Replace(live, "❯ 1.", "  1.", 1), "  3. Tell", "❯ 3. Tell", 1)
	if d := ReadPlanDialog(moved); !d.Up || d.Approves {
		t.Errorf("cursor on the feedback row: %+v", d)
	}
	second := strings.Replace(strings.Replace(live, "❯ 1.", "  1.", 1), "  2. Yes", "❯ 2. Yes", 1)
	if d := ReadPlanDialog(second); !d.Up || !d.Approves {
		t.Errorf("cursor on the second Yes: %+v", d)
	}
}

// The dialog is tied to its plan by the end of the plan it shows, whatever the wrapping and the
// Markdown the terminal does not draw.
func TestPlanScreenShows(t *testing.T) {
	const plan = "Context: You asked for a new file, `notes.txt`, whose single line is the word **tmux**.\n\n" +
		"- Create `/tmp/TestClaudePlanApprovalContractLive2467513870/001/notes.txt` containing the single line `tmux`.\n" +
		"- Verify by reading the file back: exactly one line, `tmux`.\n"
	wide := readCapture(t, "testdata", "planmenu", "2_1_351_width80.txt")
	narrow := readCapture(t, "testdata", "planmenu", "2_1_351_width50.txt")
	scrolled := readCapture(t, "..", "..", "tmuxx", "testdata", "footers", "modal_plan_approval.txt")
	dialog := func(body string) string {
		return "   Here is Claude's plan:\n  ╌╌╌╌\n" + body + "  ╌╌╌╌\n  ────\n   Would you like to proceed?\n\n   ❯ 1. Yes\n     2. No\n\n   ctrl+g to edit in Vim ·"
	}
	for name, c := range map[string]struct {
		pane, plan string
		want       bool
	}{
		"80 columns":             {wide, plan, true},
		"50 columns":             {narrow, plan, true},
		"a long plan, scrolled":  {scrolled, "# Add hello.txt\n\n## Context\n\nMore below the fold.", true},
		"another plan":           {wide, "# Plan\n\n- Delete everything.", false},
		"another plan's end":     {wide, strings.Replace(plan, "exactly one line", "at least one line", 1), false},
		"no plan":                {wide, "", false},
		"no dialog":              {"❯ ", plan, false},
		"dialog without a plan":  {dialog(""), plan, false},
		"nothing above the rule": {"  ────\n   Would you like to proceed?\n\n   ❯ 1. Yes\n     2. No\n\n   ctrl+g to edit in Vim ·", plan, false},
		"code block":             {dialog("   Run:\n     make test\n"), "Run:\n\n```sh\nmake test\n```\n", true},
		"link drawn as its text": {dialog("   See the guide first\n"), "See [the guide](https://example.com/x) first", true},
		"link drawn in full":     {dialog("   See [the guide](https://example.com/x) first\n"), "See [the guide](https://example.com/x) first", true},
		"Japanese":               {dialog("   1. 設定を読み\n      込む\n"), "1. 設定を読み込む", true},
	} {
		if got := ReadPlanDialog(c.pane).Shows(c.plan); got != c.want {
			t.Errorf("%s: %v, want %v (%+v)", name, got, c.want, ReadPlanDialog(c.pane))
		}
	}
}
