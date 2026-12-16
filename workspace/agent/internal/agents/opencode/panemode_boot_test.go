package opencode

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func bootFrame(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "boot", name+".txt"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Frames captured from opencode 2.5.1: a prompt typed into a "booting" one is lost; a
// send must not wait on any other, whatever PaneMode can make of it.
func TestPaneModeAndBootingOnCapturedFrames(t *testing.T) {
	for _, c := range []struct {
		frame   string
		mode    string
		booting bool
	}{
		{"blank", "", true},
		{"resume-no-composer", "", true},
		{"no-status", "", true},
		{"no-provider", "", true},
		{"no-provider-40", "", true},
		{"no-provider-24", "", true},
		{"multiline-draft", "Build", false},
		{"ready", "Build", false},
		{"session-ready", "Build", false},
		{"mid-turn", "Build", false},
		{"shell-mode", "", false},
		{"narrow", "", false},
		{"noauto", "", false},
		{"dialog-status", "Build", false},
		{"dialog-commands", "", false},
		{"dialog-model", "", false},
		{"dialog-sessions", "Build", false},
		{"dialog-commands-80x24", "", false},
		{"dialog-model-80x24", "", false},
		{"dialog-sessions-80x24", "Build", false},
		{"dialog-commands-60x20", "", false},
		{"dialog-model-60x20", "", false},
		{"dialog-sessions-60x20", "", false},
		{"dialog-commands-160x12", "Build", false},
		{"dialog-model-160x12", "", false},
		{"dialog-sessions-160x12", "", false},
	} {
		s := bootFrame(t, c.frame)
		if got := PaneMode(s); got != c.mode {
			t.Errorf("%s: PaneMode = %q, want %q", c.frame, got, c.mode)
		}
		if got := PaneBooting(s); got != c.booting {
			t.Errorf("%s: PaneBooting = %v, want %v", c.frame, got, c.booting)
		}
	}
}

// The label counts on the status line only: a conversation that quotes it is not a boot.
func TestNoProviderLabelInTheConversationIsNotABoot(t *testing.T) {
	s := strings.Replace(bootFrame(t, "session-ready"), "PONG-standin", noProviderLabel+" · auto ·", -1)
	if !strings.Contains(s, noProviderLabel) {
		t.Fatal("the frame did not take the label")
	}
	if PaneMode(s) != "Build" || PaneBooting(s) {
		t.Errorf("PaneMode = %q, PaneBooting = %v", PaneMode(s), PaneBooting(s))
	}
}

// Screens built on captured ones, for the shapes that look like a boot and are not one.
func TestPaneBootingIsNotFooledByLookalikes(t *testing.T) {
	ready := bootFrame(t, "ready")
	lines := strings.Split(ready, "\n")
	rule := -1
	for i, l := range lines {
		if strings.Contains(l, "╹▀") {
			rule = i
		}
	}
	if rule < 1 {
		t.Fatal("no composer in the ready frame")
	}
	col := len(lines[rule]) - len(strings.TrimLeft(lines[rule], " "))
	pad := strings.Repeat(" ", col)
	with := func(status string) string {
		l := append([]string(nil), lines...)
		l[rule-1] = status
		return strings.Join(l, "\n")
	}
	cells := strings.Count(lines[rule], "▀") + 1
	for name, s := range map[string]string{
		"a bar and a rule in the conversation": "  ┃\n  text\n  ╹▀▀▀▀▀▀▀▀\n  more\n  and more\n",
		"a short running screen":               "  an answer\n  its second line\n",
		"a single line of a running screen":    "  an answer\n",
		"a sidebar beside a drawn status":      with(pad + "┃  Build auto · m p" + strings.Repeat(" ", cells) + "~/w"),
		"a dialog's padding over the status":   "      Select model          esc\n" + with(pad+"┃"),
		"a CJK agent name":                     with(pad + "┃  設計担当 auto · モデル Amazon Bedrock"),
		"a custom agent name":                  with(pad + "┃  my-reviewer auto · m p"),
	} {
		if PaneBooting(s) {
			t.Errorf("%s: PaneBooting = true\n%s", name, s)
		}
	}
	// A sidebar does not hide an empty status line.
	if !PaneBooting(with(pad + "┃" + strings.Repeat(" ", cells+4) + "~/w")) {
		t.Error("an empty status line with a sidebar beside it is a boot")
	}
}

// With no composer status line to read, the mode is what it always was.
func TestPaneModeKeepsItsReadingWithoutAComposerBox(t *testing.T) {
	s := "  Build auto · " + noProviderLabel + "\n"
	if got := PaneMode(s); got != "Build" {
		t.Errorf("PaneMode = %q, want Build", got)
	}
}

// The provider field decides, not the words anywhere on the status line.
func TestNoProviderIsReadFromTheProviderField(t *testing.T) {
	for status, want := range map[string]bool{
		"Build auto · No provider selected Connect a provider":         true,
		"Build · No provider selected":                                 true,
		"auto No provider selected":                                    true,
		"No provider selected":                                         true,
		"No provider select…":                                          true,
		"No provider sele…":                                            true,
		"Build auto · Local No provider selection test Amazon Bedrock": false,
		"Build auto · No provider selection test Amazon Bedrock":       false,
		"Build auto · No provider selected edition Amazon Bedrock":     false,
		"Build auto · No pro…":                                         false,
	} {
		if got := noProvider(status); got != want {
			t.Errorf("noProvider(%q) = %v, want %v", status, got, want)
		}
	}
	s := strings.Replace(bootFrame(t, "ready"), "Claude Haiku 4.5 (Global)", "Local No provider selection test", 1)
	if PaneMode(s) != "Build" || PaneBooting(s) {
		t.Errorf("a custom model name: PaneMode = %q, PaneBooting = %v", PaneMode(s), PaneBooting(s))
	}
}
