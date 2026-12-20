package codex

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// rolloutPromptWindow bounds how much of a rollout's end PromptSeenSince reads. A create's
// rollout is small; the bound only keeps a resumed session's huge one from being read per poll.
const rolloutPromptWindow = 32 << 20

// PromptSeenSince is agents.LiveStateTraits.InitialPromptSeen: whether the session's rollout holds
// exactly the user message prompt, written at or after since (the clock taken before the keys went in).
// The text is what ties it to this prompt, so a question somebody else types into the same
// session is not taken for it. Without this a Terminal create's initial prompt could never be
// called delivered, because codex gives no per-input mark to diff.
//
// known=false while the hook has not yet told the Agent the codex session id, when the rollout is
// not there yet or cannot be read, and for a Managed session, whose driver reports its own turns.
// A "not seen" is a known negative only once the rollout was read to its end.
func PromptSeenSince(m session.Meta, since time.Time, prompt string) (seen, known bool) {
	want := comparable(prompt)
	if m.DriverKind() == session.DriverManaged || want == "" {
		return false, false
	}
	path := rolloutPath(sids.Read(session.UUID(m.Dir, m.Name)))
	if path == "" {
		return false, false
	}
	f, err := os.Open(path)
	if err != nil {
		return false, false
	}
	defer f.Close()
	if fi, err := f.Stat(); err == nil && fi.Size() > rolloutPromptWindow {
		if _, err := f.Seek(fi.Size()-rolloutPromptWindow, io.SeekStart); err != nil {
			return false, false
		}
	}
	// Read forward: a tool output the turn wrote in between can be larger than any tail window,
	// and the prompt's own line is before it.
	br := bufio.NewReader(f)
	for {
		line, err := br.ReadBytes('\n')
		if rolloutHoldsUserText(line, since, want) {
			return true, true
		}
		if err != nil {
			return false, err == io.EOF
		}
	}
}

// rolloutHoldsUserText reports whether a rollout line is the user's message equal to want, stamped
// at or after since: the event_msg user_message codex writes when a turn starts, or the
// response_item message of role user that follows it.
func rolloutHoldsUserText(line []byte, since time.Time, want string) bool {
	if !bytes.Contains(line, []byte(`"user`)) {
		return false // cheap filter: both shapes carry "user" or "user_message"
	}
	var ev struct {
		TS      string `json:"timestamp"`
		Type    string `json:"type"`
		Payload struct {
			Type    string `json:"type"`
			Role    string `json:"role"`
			Message string `json:"message"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &ev) != nil {
		return false
	}
	ts, err := time.Parse(time.RFC3339Nano, ev.TS)
	if err != nil || ts.Before(since) {
		return false
	}
	var text string
	switch {
	case ev.Type == "event_msg" && ev.Payload.Type == "user_message":
		text = ev.Payload.Message
	case ev.Type == "response_item" && ev.Payload.Type == "message" && ev.Payload.Role == "user":
		var b strings.Builder
		for _, c := range ev.Payload.Content {
			b.WriteString(c.Text)
		}
		text = b.String()
	default:
		return false
	}
	// The whole message, not a part of it: a longer input that merely contains the prompt, or an
	// injected context block that quotes it, is not the prompt. The response_item form can lead with
	// injected context, which is removed first.
	if ev.Type == "response_item" {
		text = withoutLeadingContext(text)
	}
	return comparable(text) == want
}

// comparable drops what a paste or a terminal can reshape (whitespace, control characters), so a
// prompt compares equal to the text codex recorded for it.
func comparable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}

// withoutLeadingContext removes the complete injected context blocks a response_item can lead with
// (the wrappers and the AGENTS.md block cleanUserText knows), and leaves anything else alone. It
// differs from cleanUserText in one way that matters here: a heading that merely starts like the
// AGENTS.md one, or a wrapper that is never closed, is the user's own text and stays, so a prompt
// that begins that way still matches itself.
func withoutLeadingContext(text string) string {
	s := strings.TrimSpace(text)
	for {
		next, ok := cutLeadingContext(s)
		if !ok {
			return s
		}
		s = next
	}
}

func cutLeadingContext(s string) (string, bool) {
	for _, pair := range wrapperPairs {
		if !strings.HasPrefix(s, pair[0]) {
			continue
		}
		if end := strings.Index(s[len(pair[0]):], pair[1]); end >= 0 {
			return strings.TrimSpace(s[len(pair[0])+end+len(pair[1]):]), true
		}
		return s, false
	}
	const heading, open, closing = "# AGENTS.md instructions", "<INSTRUCTIONS>", "</INSTRUCTIONS>"
	// The injected block is the heading line and, right after it, the opening tag. A prompt that
	// starts like the heading and only mentions the tag further down is the user's own text.
	if strings.HasPrefix(s, heading) {
		_, rest, _ := strings.Cut(s, "\n")
		rest = strings.TrimLeft(rest, " \t\r\n")
		if strings.HasPrefix(rest, open) {
			if end := strings.Index(rest[len(open):], closing); end >= 0 {
				return strings.TrimSpace(rest[len(open)+end+len(closing):]), true
			}
		}
	}
	return s, false
}
