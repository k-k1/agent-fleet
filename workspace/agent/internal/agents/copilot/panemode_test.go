package copilot

import (
	"os"
	"strings"
	"testing"
)

// The frames are captured from copilot 1.0.128 at the width in their names.
func TestPaneModeCapturedFooters(t *testing.T) {
	for name, want := range map[string]string{
		"footer/idle-34":            "Default",
		"footer/idle-22":            "Default",
		"footer/draft-34":           "Default",
		"footer/working-26":         "Default",
		"footer/plan-34":            "Default",
		"footer/autopilot-40":       "Default",
		"footer/loading-34":         "",
		"footer/ask-user-40":        "",
		"footer/permission-40":      "",
		"signin/signed-out-narrow":  "Default",
		"signin/load-failed-narrow": "Default",
		"signin/healthy-wide":       "Default",
		"signin/healthy-quoting":    "Default",
	} {
		b, err := os.ReadFile("testdata/" + name + ".txt")
		if err != nil {
			t.Fatal(err)
		}
		if got := PaneMode(string(b)); got != want {
			t.Errorf("PaneMode(%s) = %q, want %q", name, got, want)
		}
	}
}

func TestPaneModeTruncatedLabelAndShell(t *testing.T) {
	rule := strings.Repeat("─", 30)
	for footer, want := range map[string]string{
		" Interac…  Claude Sonnet 4.5": "Default",
		" In…  Claude Sonnet 4.5":      "",
		" Inbox…  Claude Sonnet 4.5":   "",
		" Shell · Manual Approval":     "",
		" ":                            "",
		" ● Loading:\n ctrl+c cancel":  "",
	} {
		pane := rule + "\n❯ \n" + rule + "\n" + footer + "\n"
		if got := PaneMode(pane); got != want {
			t.Errorf("PaneMode(footer %q) = %q, want %q", footer, got, want)
		}
	}
}
