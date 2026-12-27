package agy

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// setupFrame reads a pane agy 1.6.4 drew (testdata/setup_screen, captured with tmux against a
// scripted Google endpoint).
func setupFrame(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "setup_screen", name+".txt"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

var setupFrames = []string{
	"color_200x50", "color_60x30", "color_80x12",
	"terms_200x50", "terms_60x30", "terms_80x12", "terms_focus_done",
}

func stubPane(t *testing.T, frame string) {
	t.Helper()
	prev := capturePaneFrame
	capturePaneFrame = func(string) string { return frame }
	t.Cleanup(func() { capturePaneFrame = prev })
}

func TestPaneSetupScreen(t *testing.T) {
	for _, name := range setupFrames {
		t.Run(name, func(t *testing.T) {
			frame := setupFrame(t, name)
			if !PaneSetupScreen(frame) {
				t.Fatal("not recognised")
			}
			// The launch prompt's last look asks only PaneBootScreen.
			if !PaneBootScreen(frame) {
				t.Fatal("PaneBootScreen would let a launch prompt be typed into it")
			}
		})
	}
	for name, frame := range map[string]string{
		"main screen": setupFrame(t, "main_screen"),
		// A reply quoting the screen above the composer.
		"quoted over the composer": setupFrame(t, "terms_200x50") + "\n" + setupFrame(t, "main_screen"),
		// A title and a key hint alone: a dialog over a reply that quotes the title.
		"title and hint only": "Terms of Service & Data Use\n> Yes\n  ↑/↓ Navigate · enter Confirm\n",
		"trust prompt":        "Do you trust the contents of this project?\n> Yes, I trust this folder\n  No, exit\n  ↑/↓ Navigate · enter Confirm\n",
		"title in a sentence": "see the Terms of Service & Data Use page\n  [Previous]      [Done]\n  ↑/↓ Navigate · enter Toggle\n",
		"boot":                "⣾ Signing in...\n",
		"empty or unreadable": "",
	} {
		t.Run(name, func(t *testing.T) {
			if PaneSetupScreen(frame) {
				t.Fatal("recognised")
			}
		})
	}
}

// The setup screens must not read as waiting for input, and must refuse typed prompts, even when
// a resumed conversation's DB has an opinion.
func TestSetupScreenState(t *testing.T) {
	m, now := staleFixture(t, "slot-setup", [][3]any{{14, stepStatusDone, []byte("x")}}, [][]byte{executorRow(4, 0)}, 0)
	p := probesAt(now)
	p.setupScreen = onSetupScreen

	stubPane(t, setupFrame(t, "main_screen"))
	if got := liveState(m, p); got != "idle" {
		t.Fatalf("control: state = %q, want idle", got)
	}
	if got := (agentImpl{}).PromptModal(m); got != "" {
		t.Fatalf("control: modal = %q", got)
	}
	if got := TerminalState(m); got != "" {
		t.Fatalf("control: terminal state = %q", got)
	}

	stubPane(t, setupFrame(t, "terms_200x50"))
	if got := liveState(m, p); got != "permission" {
		t.Fatalf("state = %q, want permission", got)
	}
	if got := (agentImpl{}).PromptModal(m); got != SetupScreenState {
		t.Fatalf("modal = %q, want %q", got, SetupScreenState)
	}
	if got := TerminalState(m); got != SetupScreenState {
		t.Fatalf("terminal state = %q, want %q", got, SetupScreenState)
	}
	// The wiring the live state is read through.
	if realProbes.setupScreen == nil || !realProbes.setupScreen(m) {
		t.Fatal("realProbes does not read the setup screen")
	}

	managed := m
	managed.Driver = session.DriverManaged
	if got := TerminalState(managed); got != "" {
		t.Fatalf("a managed session has no pane, got %q", got)
	}
}

// A first connection must take the onboarding record too, or its sessions open on the setup
// screens: agy keeps "done" there, not in jetski_state.pbtxt.
func TestInstallLoginOnboardingRecord(t *testing.T) {
	const done, undone = `{"onboardingComplete":true,"consumerOnboardingComplete":true}`, `{"onboardingComplete":false}`
	for name, c := range map[string]struct{ stage, home, want string }{
		"a new home":                    {done, "", done},
		"agy ran there before":          {done, undone, done},
		"an unreadable record":          {done, "{", done},
		"a finished home keeps its own": {done, `{"onboardingComplete":true}`, `{"onboardingComplete":true}`},
		"nothing finished to give":      {undone, "", ""},
		"no record to give":             {"", undone, undone},
	} {
		t.Run(name, func(t *testing.T) {
			stage, home := t.TempDir(), t.TempDir()
			writeTestFile(t, TokenPathIn(stage), "new-token")
			if c.stage != "" {
				writeTestFile(t, onboardingRecord(stage), c.stage)
			}
			if c.home != "" {
				writeTestFile(t, onboardingRecord(home), c.home)
			}
			if err := installLogin(stage, home); err != nil {
				t.Fatal(err)
			}
			b, _ := os.ReadFile(onboardingRecord(home))
			if string(b) != c.want {
				t.Fatalf("home record = %q, want %q", b, c.want)
			}
		})
	}
}
