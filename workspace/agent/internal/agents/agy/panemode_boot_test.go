package agy

import "testing"

func TestPaneBootScreen(t *testing.T) {
	for _, tc := range []struct {
		name, pane string
		want       bool
	}{
		{"the sign-in screen", "\n\n   Signing in...\n\n", true},
		{"with its banner above", "banner\nbanner\n\nSigning in...\n", true},
		{"a spinner before it", "\n  ⠋ Signing in...\n", true},
		{"a quotation mark before it, then another screen", "> Signing in...\nPress Enter to continue\n", false},
		{"a list dash before it, then another screen", "- Signing in...\nPress Enter to continue\n", false},
		{"quoted in a line", "The log says: Signing in...\n", false},
		{"quoted, then the chooser", "The log says: Signing in...\nSelect login method:\n", false},
		{"the status, then the chooser", "Signing in...\nSelect login method:\n  1. Google\n", false},
		{"composer drawn", "> \n─────\n? for shortcuts      Gemini 3.8 Flash · high\n", false},
		{"generating", "Signing in...\n> \n─────\n  esc to cancel      Gemini · high\n", false},
		{"quoted far above a dialog", "Signing in...\na\nb\nc\nd\ne\nf\nAllow this tool call? (y/n)\n", false},
		{"a dialog", "Allow this tool call? (y/n)\n", false},
		{"the login chooser", "Select login method:\n", false},
		{"blank", "\n\n", false},
	} {
		if got := PaneBootScreen(tc.pane); got != tc.want {
			t.Errorf("%s: PaneBootScreen = %v, want %v", tc.name, got, tc.want)
		}
	}
}
