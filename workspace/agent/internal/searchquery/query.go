// Package searchquery parses the Console's opt-in search syntax for Agent endpoints.
package searchquery

import (
	"strings"
	"unicode"
)

const Syntax = "terms"

type Term struct {
	Text     string
	Excluded bool
	Literal  bool
}

// Parse follows the same separators and leading-hyphen rules as the Console.
func Parse(query string) []Term {
	words := strings.FieldsFunc(query, func(r rune) bool { return unicode.IsSpace(r) || r == '\uFEFF' })
	terms := make([]Term, 0, len(words))
	for _, word := range words {
		if word == "-" {
			continue
		}
		excluded := strings.HasPrefix(word, "-")
		literal := strings.HasPrefix(word, `\-`)
		if excluded || literal {
			word = word[1:]
		}
		terms = append(terms, Term{Text: word, Excluded: excluded, Literal: literal})
	}
	return terms
}

func Matches(terms []Term, lower string) bool {
	for _, term := range terms {
		if strings.Contains(lower, term.Text) == term.Excluded {
			return false
		}
	}
	return true
}
