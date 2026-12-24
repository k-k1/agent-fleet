package cursor

import (
	"strings"
	"testing"
)

func TestOversizedLineKeepsLaterRows(t *testing.T) {
	user := func(text string) string {
		return `{"role":"user","message":{"content":[{"type":"text","text":"` + text + `"}]}}` + "\n"
	}
	// One line past transcript.LineScanner's limit.
	huge := `{"role":"assistant","message":{"content":[{"type":"text","text":"` + strings.Repeat("x", 9<<20) + `"}]}}` + "\n"
	p := writeFixture(t, user("before")+huge+user("after")+createPlan+"\n")

	turns := parseTranscript(p)
	if len(turns) != 3 || turns[1].Text != "after" || turns[1].Idx != 3 {
		t.Fatalf("turns after an oversized line: %d, want \"after\" at line 3", len(turns))
	}
	if got := lastPlan(p); !strings.HasPrefix(got, "# Create plan.txt") {
		t.Fatalf("plan after an oversized line = %q", got)
	}
}
