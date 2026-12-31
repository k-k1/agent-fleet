package projectx

import (
	"strings"
	"testing"
	"unicode/utf16"
)

func TestABlockIsSplitForAReaderOfParts(t *testing.T) {
	long := strings.Repeat("長い行😀", 900)
	block := "first\n" + strings.Repeat("a line of the instructions\n", 200) + long + "\nlast"
	const limit = 1000
	parts := Again(block, limit)
	var back strings.Builder
	for i, p := range parts {
		if n := len(utf16.Encode([]rune(p))); n > limit {
			t.Errorf("part %d has %d units", i+1, n)
		}
		head, text, _ := strings.Cut(p, "\n")
		if !strings.Contains(head, "part ") {
			t.Errorf("part %d starts with %q", i+1, head)
		}
		if i+1 < len(parts) && !strings.HasSuffix(text, "\n") && !strings.ContainsAny(text, "長😀") {
			t.Errorf("part %d breaks a line that fits: %q", i+1, text[max(0, len(text)-40):])
		}
		back.WriteString(text)
	}
	if back.String() != block {
		t.Error("the parts together are not the block")
	}
	if got := Again("", limit); len(got) != 0 {
		t.Errorf("no block has parts: %q", got)
	}
}
