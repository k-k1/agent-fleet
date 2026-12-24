package kiro

import (
	"strings"
	"testing"
)

func TestOversizedLineKeepsLaterTurns(t *testing.T) {
	prompt := func(text string) string {
		return `{"version":"v1","kind":"Prompt","data":{"content":[{"kind":"text","data":"` + text + `"}]}}` + "\n"
	}
	// One line past transcript.LineScanner's limit.
	huge := `{"version":"v1","kind":"ToolResults","data":{"content":[{"kind":"text","data":"` +
		strings.Repeat("x", 9<<20) + `"}]}}` + "\n"
	turns := parseTranscript(writeFixture(t, prompt("before")+huge+prompt("after")))
	if len(turns) != 2 || turns[1].Text != "after" || turns[1].Idx != 3 {
		t.Fatalf("turns after an oversized line: %d, want \"after\" at line 3", len(turns))
	}
}
