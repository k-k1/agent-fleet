package teamsx

import (
	"bufio"
	"bytes"
	"fmt"
	"net/url"
	"strings"

	cjkfriendly "github.com/tats-u/goldmark-cjk-friendly/v2"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	east "github.com/yuin/goldmark/extension/ast"
	mdhtml "github.com/yuin/goldmark/renderer/html"
	mdtext "github.com/yuin/goldmark/text"
	"golang.org/x/net/html"
)

// A post is written in Markdown and sent as HTML. The card shows that same HTML, drawn from the few
// tags written here (PostBody.tsx in the Console knows the same ones). Text never becomes markup: it
// is escaped, HTML in it included, so it cannot mention anybody.

// postDepth bounds the nesting. A text nested deeper is sent as it is written.
const postDepth = 12

// Emphasis follows the CJK-friendly rules, as for Jira: **「すべて」**です is bold.
var postMarkdown = goldmark.New(goldmark.WithExtensions(cjkfriendly.CJKFriendlyEmphasisAndStrikethrough, extension.Table, extension.TaskList))

type postWriter struct {
	strings.Builder
	src     []byte
	depth   int
	tooDeep bool
	inLink  bool
}

// postHTML is the message as it is sent.
func postHTML(text string) string {
	w := &postWriter{src: []byte(text)}
	w.blocks(postMarkdown.Parser().Parse(mdtext.NewReader(w.src)))
	if w.tooDeep || w.Len() == 0 {
		return linkedHTML(text, false)
	}
	return w.String()
}

func (w *postWriter) wrap(tag string, inside func()) {
	w.WriteString("<" + tag + ">")
	inside()
	w.WriteString("</" + tag + ">")
}

// enter reports whether one more level is allowed.
func (w *postWriter) enter() bool {
	w.depth++
	w.tooDeep = w.tooDeep || w.depth > postDepth
	return !w.tooDeep
}

func (w *postWriter) blocks(parent ast.Node) {
	if w.enter() {
		for c := parent.FirstChild(); c != nil; c = c.NextSibling() {
			if spaced(c) {
				w.WriteString("<p>&nbsp;</p>")
			}
			w.block(c)
		}
	}
	w.depth--
}

// spaced says whether an empty line goes before n: Teams puts no space between paragraphs.
func spaced(n ast.Node) bool {
	prev := n.PreviousSibling()
	if prev == nil || n.Parent().Kind() != ast.KindDocument || prev.Kind() == ast.KindHeading {
		return false
	}
	return prev.Kind() != ast.KindParagraph || n.Kind() != ast.KindList || n.HasBlankPreviousLines()
}

func (w *postWriter) block(n ast.Node) {
	switch v := n.(type) {
	case *ast.TextBlock:
		w.inlines(n)
	case *ast.Heading:
		// Teams has three sizes.
		w.wrap(fmt.Sprintf("h%d", min(v.Level, 3)), func() { w.inlines(n) })
	case *ast.List:
		open, tag := "<ul>", "ul"
		if v.IsOrdered() {
			open, tag = "<ol>", "ol"
			if v.Start != 1 {
				open = fmt.Sprintf(`<ol start="%d">`, v.Start)
			}
		}
		w.WriteString(open)
		for c := v.FirstChild(); c != nil; c = c.NextSibling() {
			w.wrap("li", func() { w.blocks(c) })
		}
		w.WriteString("</" + tag + ">")
	case *ast.FencedCodeBlock, *ast.CodeBlock:
		w.wrap("pre", func() { w.lines(n) })
	case *ast.HTMLBlock:
		w.wrap("p", func() {
			w.lines(n)
			if v.HasClosure() {
				w.WriteString("<br>" + html.EscapeString(strings.TrimRight(string(v.ClosureLine.Value(w.src)), "\n")))
			}
		})
	case *ast.Blockquote:
		w.wrap("blockquote", func() { w.blocks(n) })
	case *ast.ThematicBreak:
		w.WriteString("<hr>")
	case *east.Table:
		w.wrap("table", func() {
			for r := v.FirstChild(); r != nil; r = r.NextSibling() {
				cell := "td"
				if r.Kind() == east.KindTableHeader {
					cell = "th"
				}
				w.wrap("tr", func() {
					for c := r.FirstChild(); c != nil; c = c.NextSibling() {
						w.wrap(cell, func() { w.inlines(c) })
					}
				})
			}
		})
	default:
		w.wrap("p", func() { w.inlines(n) })
	}
}

// lines writes the raw lines of n.
func (w *postWriter) lines(n ast.Node) {
	s := strings.TrimRight(string(n.Lines().Value(w.src)), "\n")
	w.WriteString(strings.ReplaceAll(html.EscapeString(s), "\n", "<br>"))
}

// plain is a run of source text with its escapes and character references resolved.
func plain(src []byte) string {
	var b bytes.Buffer
	bw := bufio.NewWriter(&b)
	mdhtml.DefaultWriter.Write(bw, src)
	_ = bw.Flush()
	return html.UnescapeString(b.String())
}

func (w *postWriter) inlines(parent ast.Node) {
	if !w.enter() {
		w.depth--
		return
	}
	defer func() { w.depth-- }()
	// The parser may cut one run of text into several nodes, and an address with it.
	var run strings.Builder
	flush := func(more bool) {
		if w.inLink {
			w.WriteString(plainHTML(run.String()))
		} else {
			w.WriteString(linkedHTML(run.String(), more))
		}
		run.Reset()
	}
	for c := parent.FirstChild(); c != nil; c = c.NextSibling() {
		if t, ok := c.(*ast.Text); ok {
			run.WriteString(plain(t.Segment.Value(w.src)))
			if t.SoftLineBreak() || t.HardLineBreak() {
				flush(false)
				w.WriteString("<br>")
			}
			continue
		}
		flush(true)
		w.inline(c)
	}
	flush(false)
}

func (w *postWriter) inline(n ast.Node) {
	switch v := n.(type) {
	case *ast.String:
		w.WriteString(plainHTML(string(v.Value)))
	case *ast.CodeSpan:
		w.wrap("code", func() { w.WriteString(plainHTML(sourceText(v, w.src))) })
	case *ast.Emphasis:
		tag := "em"
		if v.Level >= 2 {
			tag = "strong"
		}
		w.wrap(tag, func() { w.inlines(n) })
	case *east.Strikethrough:
		w.wrap("s", func() { w.inlines(n) })
	case *east.TaskCheckBox:
		if v.IsChecked {
			w.WriteString("☑ ")
		} else {
			w.WriteString("☐ ")
		}
	case *ast.Link:
		w.link(n, plain(v.Destination))
	case *ast.Image:
		w.link(n, plain(v.Destination))
	case *ast.AutoLink:
		u := string(v.URL(w.src))
		if v.AutoLinkType == ast.AutoLinkEmail || !linkable(u) || w.inLink {
			w.WriteString(plainHTML(string(v.Label(w.src))))
			return
		}
		w.anchor(u, func() { w.WriteString(plainHTML(u)) })
	case *ast.RawHTML:
		w.WriteString(plainHTML(string(v.Segments.Value(w.src))))
	default:
		w.inlines(n)
	}
}

func (w *postWriter) anchor(to string, label func()) {
	w.inLink = true
	w.WriteString(`<a href="` + html.EscapeString(to) + `">`)
	label()
	w.WriteString("</a>")
	w.inLink = false
}

// link writes a link, or a picture as a link to it. One that cannot be followed, or whose words are
// another address than where it leads, shows its address too.
func (w *postWriter) link(n ast.Node, to string) {
	if w.inLink {
		w.inlines(n)
		return
	}
	// Judged as it will read, not as it is written: an escape can spell an address.
	label := &postWriter{src: w.src, depth: w.depth, inLink: true}
	label.inlines(n)
	w.tooDeep = w.tooDeep || label.tooDeep
	words := strings.TrimSpace(tagsOff(label.String()))
	switch {
	case linkable(to) && words == "":
		w.anchor(to, func() { w.WriteString(plainHTML(to)) })
	case linkable(to) && (words == to || !readsAsAddress(words)):
		w.anchor(to, func() { w.WriteString(label.String()) })
	default:
		w.WriteString(label.String() + " (")
		if linkable(to) {
			w.anchor(to, func() { w.WriteString(plainHTML(to)) })
		} else {
			w.WriteString(plainHTML(to))
		}
		w.WriteString(")")
	}
}

func readsAsAddress(words string) bool {
	return strings.Contains(words, "://") || strings.HasPrefix(strings.ToLower(words), "www.")
}

// tagsOff is the text of HTML written here.
func tagsOff(s string) string {
	var b strings.Builder
	z := html.NewTokenizer(strings.NewReader(s))
	for tt := z.Next(); tt != html.ErrorToken; tt = z.Next() {
		if tt == html.TextToken {
			b.WriteString(z.Token().Data)
		}
	}
	return b.String()
}

// linkable is a full web address that a browser reads as it is written.
func linkable(to string) bool {
	u, err := url.Parse(to)
	return err == nil && (u.Scheme == "https" || u.Scheme == "http") && u.Host != "" && u.User == nil &&
		!strings.ContainsAny(to, "\\ \t\n")
}

// sourceText is the text below n as it is written.
func sourceText(n ast.Node, src []byte) string {
	var b strings.Builder
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		switch v := c.(type) {
		case *ast.Text:
			b.Write(v.Segment.Value(src))
			if v.SoftLineBreak() || v.HardLineBreak() {
				b.WriteByte(' ')
			}
		case *ast.String:
			b.Write(v.Value)
		default:
			b.WriteString(sourceText(c, src))
		}
	}
	return b.String()
}
