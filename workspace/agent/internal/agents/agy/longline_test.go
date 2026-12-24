package agy

import (
	"strings"
	"testing"
)

// hugeStep is one transcript line past transcript.LineScanner's limit.
var hugeStep = `{"source":"MODEL","type":"RUN_COMMAND","content":"` + strings.Repeat("x", 9<<20) + `"}` + "\n"

func TestOversizedLineKeepsLaterSteps(t *testing.T) {
	log := userInput("", "before") + "\n" + hugeStep + userInput(switchTo("None", "B"), "after") + "\n"

	turns := parseTranscript(strings.NewReader(log), nil, nil, nil)
	if len(turns) == 0 || turns[len(turns)-1].Text != "after" {
		t.Fatalf("the prompt after an oversized line is missing: %d turns", len(turns))
	}
	if got := recallFrom(strings.NewReader(log), nil); got.Model != "B" {
		t.Fatalf("recall after an oversized line = %+v, want model B", got)
	}
}
