package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// What the helper asks a person to act on has one shape: the result or the reason, then details,
// then what to do next. A URL or a command is alone on its line, with a blank line before and
// after, a two-space indent and no punctuation after it, so it can be selected and pasted. Prose
// is wrapped; an indented line never is. An error's first line, the reason, is never broken.
// Our own words are ASCII only: a Japanese Windows console garbles symbols. Text that is not ours
// (an argument, a record, a file name, a server's answer) goes through visible.

const (
	programName = "af-ssh-helper"
	proseWidth  = 76
)

// layout builds one message of that shape. Blank lines never double up.
type layout struct{ lines []string }

// line adds text as it is: a result, a reason, or a row that must not be wrapped.
func (l *layout) line(s string) *layout {
	for _, s := range strings.Split(s, "\n") {
		if s == "" {
			l.gap()
			continue
		}
		l.lines = append(l.lines, s)
	}
	return l
}

// say adds prose, wrapped.
func (l *layout) say(format string, args ...any) *layout {
	return l.line(wrap(fmt.Sprintf(format, args...)))
}

// detail adds one indented fact under a result.
func (l *layout) detail(format string, args ...any) *layout {
	return l.line("  " + fmt.Sprintf(format, args...))
}

// gap adds a blank line, unless there is one already.
func (l *layout) gap() *layout {
	if n := len(l.lines); n == 0 || l.lines[n-1] != "" {
		l.lines = append(l.lines, "")
	}
	return l
}

// alone adds commands or URLs, each on its own indented line between blank lines.
func (l *layout) alone(items ...string) *layout {
	for _, s := range items {
		l.gap()
		l.lines = append(l.lines, "  "+s)
		l.gap()
	}
	return l
}

// block shows lines that belong together (a file's contents), indented between blank lines, each
// through visible: it is for reading, never what gets written.
func (l *layout) block(text string) *layout {
	l.gap()
	for _, s := range strings.Split(strings.TrimSuffix(text, "\n"), "\n") {
		l.lines = append(l.lines, "  "+visible(s))
	}
	return l.gap()
}

// String is the message without its last newline: printed with Println, a message that ends in a
// command is followed by a blank line.
func (l *layout) String() string { return strings.Join(l.lines, "\n") }

// show prints a message.
func (l *layout) show(w io.Writer) { fmt.Fprintln(w, withShellNote(l.String())) }

// withShellNote says where a quoted path runs: `& '...'` is PowerShell's syntax, and cmd.exe, the
// other Windows console, does not take it.
func withShellNote(msg string) string {
	if !strings.Contains(msg, "\n  & '") {
		return msg
	}
	return strings.TrimRight(msg, "\n") + "\n\nPaste a command that starts with & into PowerShell, not cmd.exe."
}

// pasteable reports whether every character of s can be shown and pasted back.
func pasteable(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool { return !unicode.IsGraphic(r) })
}

// visible is s as it can be shown: itself when it is pasteable, else quoted with the rest escaped,
// so it cannot add a line, move the cursor or reorder what is read.
func visible(s string) string {
	if pasteable(s) {
		return s
	}
	return strconv.QuoteToGraphic(s)
}

// wrap breaks every unindented line longer than proseWidth at spaces. A word is never split, and
// the rest of a numbered item is indented under its text.
func wrap(s string) string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if strings.HasPrefix(line, " ") {
			out = append(out, line)
			continue
		}
		indent := ""
		if i := strings.Index(line, ". "); i > 0 && i <= 2 && isDigits(line[:i]) {
			indent = strings.Repeat(" ", i+2)
		}
		for utf8.RuneCountInString(line) > proseWidth {
			cut := -1
			n := 0
			for i, r := range line {
				if r == ' ' && i > len(indent) {
					if n > proseWidth && cut >= 0 {
						break
					}
					cut = i
					if n > proseWidth {
						break
					}
				}
				n++
			}
			if cut < 0 {
				break
			}
			out = append(out, line[:cut])
			line = indent + strings.TrimLeft(line[cut:], " ")
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// programWord is how the member runs this program from a shell: the bare name when that is what
// their PATH finds, else the full path, quoted. What the PATH finds is compared as a file (so a
// symlink or another spelling of the case is still this program) and is never executed. false: the
// path cannot be pasted and the bare name would run something else, so word is a note that says so
// and no command may be built on it.
func (a *app) programWord() (word string, ok bool) {
	if a.exe == "" {
		return programName, true
	}
	look := a.lookPath
	if look == nil {
		look = exec.LookPath
	}
	// An error covers Windows finding it in the current directory first (exec.ErrDot), which
	// PowerShell would not run.
	if found, err := look(programName); err == nil && sameFile(found, a.exe) {
		return programName, true
	}
	q, ok := quoteForShell(a.exe, a.goos)
	if !ok {
		return "(no command shown: this program's path cannot be pasted: " + strconv.QuoteToASCII(a.exe) + ")", false
	}
	if a.goos == "windows" {
		return "& " + q, true // PowerShell runs a quoted path only through the call operator
	}
	return q, true
}

func sameFile(x, y string) bool {
	fx, err := os.Stat(x)
	if err != nil {
		return false
	}
	fy, err := os.Stat(y)
	return err == nil && os.SameFile(fx, fy)
}

// quoteForShell makes s one word that reads back as itself: in a POSIX shell, or in PowerShell on
// Windows. false: s is not pasteable (a control or invisible character, or bytes that are not
// UTF-8).
func quoteForShell(s, goos string) (string, bool) {
	if !pasteable(s) {
		return "", false
	}
	if goos == "windows" {
		// PowerShell ends a single-quoted string at the typographic quotes too; each is doubled.
		var b strings.Builder
		b.WriteByte('\'')
		for _, r := range s {
			switch r {
			case '\'', '\u2018', '\u2019', '\u201a', '\u201b':
				b.WriteRune(r)
			}
			b.WriteRune(r)
		}
		b.WriteByte('\'')
		return b.String(), true
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'", true
}

const plainArgChars = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._:/=+-"

// placeholders are the words the member fills in; they stay unquoted.
var placeholders = map[string]bool{"<address>": true, "<slug>": true, "<https://your-agent-fleet>": true}

// command is this program with args, as the member can paste it. Anything with a character a shell
// might read is quoted, the placeholders apart. When one word cannot be pasted there is no command:
// a note takes its place, since dropping or printing the word would give a different command.
func (a *app) command(args ...string) string {
	program, ok := a.programWord()
	if !ok {
		return program
	}
	words := []string{program}
	for _, s := range args {
		if !placeholders[s] && (s == "" || strings.Trim(s, plainArgChars) != "") {
			q, ok := quoteForShell(s, a.goos)
			if !ok {
				return "(no command shown: one of its values cannot be pasted: " + strconv.QuoteToASCII(s) + ")"
			}
			s = q
		}
		words = append(words, s)
	}
	return strings.Join(words, " ")
}

// deviceArgs is a command about one device: the address, and the tenant for a labelled one.
func deviceArgs(cmd string, d device, more ...string) []string {
	args := []string{cmd, d.Origin}
	if d.Membership != "" {
		args = append(args, "--tenant", d.Slot)
	}
	return append(args, more...)
}

// then adds to an error what to do about it: a lead sentence and the command, keeping the code.
// An error of another kind is returned as it is.
func (a *app) then(err error, lead string, args ...string) error {
	ee, ok := err.(*exitError)
	if !ok {
		return err
	}
	l := (&layout{}).line(ee.msg).gap().say("%s", lead).alone(a.command(args...))
	return &exitError{code: ee.code, msg: l.String()}
}

// failThen is failf for a reason that comes with one command.
func (a *app) failThen(code int, reason, lead string, args ...string) error {
	return a.then(&exitError{code: code, msg: reason}, lead, args...)
}
