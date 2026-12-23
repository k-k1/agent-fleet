package agents

import (
	"strings"
	"unicode"
)

// ComparableTypedText drops what a paste or a terminal can reshape (whitespace, control
// characters), so a prompt compares equal to the text a CLI recorded for it. A tab comes back as
// spaces in cursor's and agy's transcripts.
func ComparableTypedText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}
