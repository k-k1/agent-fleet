package teamsx

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// htmlText turns a message's HTML into plain text for the model: line breaks, link targets and what
// a picture stands for are kept, everything else of the markup is dropped.
func htmlText(src string) string {
	var b strings.Builder
	z := html.NewTokenizer(strings.NewReader(src))
	pre, skip := 0, 0
	var href string
	var linkAt int
	newline := func() {
		if s := b.String(); s != "" && !strings.HasSuffix(s, "\n") {
			b.WriteByte('\n')
		}
	}
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			return strings.TrimSpace(b.String())
		}
		t := z.Token()
		start := tt == html.StartTagToken || tt == html.SelfClosingTagToken
		switch {
		case tt == html.TextToken:
			if skip > 0 {
				continue
			}
			s := strings.ReplaceAll(t.Data, "\u00a0", " ")
			if pre == 0 {
				lead, trail := strings.TrimLeft(s, " \t\r\n") != s, strings.TrimRight(s, " \t\r\n") != s
				s = strings.Join(strings.Fields(s), " ")
				if cur := b.String(); lead && cur != "" && !strings.HasSuffix(cur, "\n") && !strings.HasSuffix(cur, " ") {
					s = " " + s
				}
				if trail && s != "" && !strings.HasSuffix(s, " ") {
					s += " "
				}
			}
			b.WriteString(s)
		case tt == html.CommentToken || tt == html.DoctypeToken:
		case t.DataAtom == atom.Script || t.DataAtom == atom.Style:
			if tt == html.StartTagToken {
				skip++
			} else if tt == html.EndTagToken && skip > 0 {
				skip--
			}
		case t.DataAtom == atom.Br:
			b.WriteByte('\n')
		case t.DataAtom == atom.Pre || t.Data == "codeblock":
			newline()
			if tt == html.StartTagToken {
				pre++
			} else if tt == html.EndTagToken && pre > 0 {
				pre--
			}
		case t.DataAtom == atom.Li && start:
			newline()
			b.WriteString("- ")
		case t.DataAtom == atom.Td || t.DataAtom == atom.Th:
			if tt == html.EndTagToken {
				b.WriteString(" | ")
			}
		case t.Data == "at" && tt == html.StartTagToken:
			b.WriteByte('@')
		case t.DataAtom == atom.A && tt == html.StartTagToken:
			href, linkAt = attr(t, "href"), b.Len()
		case t.DataAtom == atom.A && tt == html.EndTagToken:
			if href != "" && strings.TrimSpace(b.String()[linkAt:]) != href {
				b.WriteString(" (" + href + ")")
			}
			href = ""
		case (t.DataAtom == atom.Img || t.Data == "emoji") && start:
			switch alt := attr(t, "alt"); {
			case t.Data == "emoji":
				b.WriteString(alt)
			case alt != "":
				b.WriteString("[image: " + alt + "]")
			default:
				b.WriteString("[image]")
			}
		case blockTags[t.DataAtom]:
			newline()
		}
	}
}

var blockTags = map[atom.Atom]bool{
	atom.P: true, atom.Div: true, atom.Ul: true, atom.Ol: true, atom.Li: true, atom.Tr: true, atom.Table: true,
	atom.Blockquote: true, atom.H1: true, atom.H2: true, atom.H3: true, atom.H4: true, atom.H5: true, atom.H6: true, atom.Hr: true,
}

func attr(t html.Token, name string) string {
	for _, a := range t.Attr {
		if a.Key == name {
			return a.Val
		}
	}
	return ""
}

// The keys under which cards and quoted messages keep words, and those that lead to more of them.
// Alerts often arrive as a card with an empty body, so a card must not read as an empty message.
var (
	cardWords = []string{"title", "activityTitle", "activitySubtitle", "subtitle", "messagePreview", "text", "activityText", "value"}
	cardParts = []string{"sections", "facts", "body", "items", "columns", "rows", "cells", "inlines", "card"}
)

var tagRE = regexp.MustCompile(`(?i)</?(p|br|div|span|a|b|i|strong|em|ul|ol|li|h[1-6]|table|tr|td|at|img|pre|code)(\s[^<>]*)?/?>`)

// cardText collects the words of an attachment's JSON content, one per line.
func cardText(content string) string {
	var v any
	if json.Unmarshal([]byte(content), &v) != nil {
		return ""
	}
	var lines []string
	add := func(s string) {
		// Only the older kinds of card carry HTML. In the others a line break is one.
		if tagRE.MatchString(s) {
			s = htmlText(s)
		}
		if s = strings.TrimSpace(s); s != "" {
			lines = append(lines, s)
		}
	}
	var walk func(v any, depth int)
	walk = func(v any, depth int) {
		if depth > 20 {
			return
		}
		switch v := v.(type) {
		case []any:
			for _, e := range v {
				if s, ok := e.(string); ok {
					add(s) // rich text may hold plain strings
				}
				walk(e, depth+1)
			}
		case map[string]any:
			// A fact is a title and its value: one line.
			title, _ := v["title"].(string)
			if name, ok := v["name"].(string); ok && title == "" {
				title = name // the older cards' word for it
			}
			if value, ok := v["value"].(string); ok && title != "" {
				add(title + ": " + value)
				return
			}
			for _, k := range cardWords {
				if s, ok := v[k].(string); ok {
					add(s)
				}
			}
			if code, ok := v["codeSnippet"].(string); ok && code != "" {
				lines = append(lines, code) // as written: markup in it is the content
			}
			for _, k := range cardParts {
				walk(v[k], depth+1)
			}
		}
	}
	walk(v, 0)
	return strings.Join(lines, "\n")
}

var webAddress = regexp.MustCompile("https?://[!#-;=?-_a-z{|}~]+")

// linkedHTML is plain text as the HTML that shows it unchanged, with each web address a link to exactly
// what it reads. more says that something follows the text directly, which may belong to an address at
// its end.
func linkedHTML(text string, more bool) string {
	var b strings.Builder
	at := 0
	for _, m := range webAddress.FindAllStringIndex(text, -1) {
		// The address may go on in characters it should have escaped, or a sentence may follow without
		// a space. A link cut short would lead somewhere else, so there is none.
		if more && m[1] == len(text) {
			continue
		}
		if next, _ := utf8.DecodeRuneInString(text[m[1]:]); m[1] < len(text) && next >= utf8.RuneSelf && !unicode.IsPunct(next) && !unicode.IsSpace(next) {
			continue
		}
		// Punctuation at the end belongs to the sentence, as in every client that links addresses. The
		// link still reads exactly where it leads.
		const ends = ".,;:!?'*"
		u := strings.TrimRight(text[m[0]:m[1]], ends)
		for strings.HasSuffix(u, ")") && strings.Count(u, ")") > strings.Count(u, "(") ||
			strings.HasSuffix(u, "]") && strings.Count(u, "]") > strings.Count(u, "[") {
			u = strings.TrimRight(u[:len(u)-1], ends)
		}
		// A browser reads a backslash as a slash, so such a link would not lead where it reads.
		if strings.HasSuffix(u, "//") || strings.Contains(u, `\`) {
			continue
		}
		b.WriteString(plainHTML(text[at:m[0]]))
		e := html.EscapeString(u)
		b.WriteString(`<a href="` + e + `">` + e + `</a>`)
		at = m[0] + len(u)
	}
	b.WriteString(plainHTML(text[at:]))
	// HTML drops a space at the start of a line.
	return strings.ReplaceAll(b.String(), "<br> ", "<br>&nbsp;")
}

// Of two spaces HTML shows one.
var plainBreaks = strings.NewReplacer("\n", "<br>", "\t", "&nbsp;&nbsp;&nbsp; ", "  ", "&nbsp; ")

func plainHTML(s string) string { return plainBreaks.Replace(html.EscapeString(s)) }
