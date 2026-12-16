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

// Frames captured from opencode 2.5.1 (#6368). A prompt typed into a "booting" one is lost; a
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
