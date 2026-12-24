package grok

import (
	"strings"
	"testing"
)

func TestOversizedLineKeepsLaterTurns(t *testing.T) {
	user := func(text string) string {
		return `{"role":"user","message":{"content":[{"type":"text","text":"` + text + `"}]}}` + "\n"
	}
	// One line past transcript.LineScanner's limit.
	huge := `{"role":"assistant","message":{"content":[{"type":"text","text":"` + strings.Repeat("x", 9<<20) + `"}]}}` + "\n"
	turns := parseTranscript(strings.NewReader(user("before") + huge + user("after")))
	if len(turns) != 2 || turns[1].Text != "after" || turns[1].Idx != 3 {
		t.Fatalf("turns after an oversized line: %d, want \"after\" at line 3", len(turns))
	}
}
