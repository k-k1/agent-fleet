package copilot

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

// promptSeenWindow bounds how much of events.jsonl's end PromptSeenSince reads. A create's file
// is small; the bound only keeps a resumed session's huge one from being read per poll.
const promptSeenWindow = 32 << 20

// PromptSeenSince is agents.LiveStateTraits.InitialPromptSeen: whether events.jsonl holds a
// user.message whose data.content is exactly prompt, stamped at or after since (the clock taken
// before the keys went in). The text is what ties it to this prompt: InputSeen counts any later
// user.message, so a line a member types into the same composer would be taken for the launch
// prompt, and the launch nudge or the delivery verdict would follow that.
//
// known=false when the session id is not known yet, the file is not there or cannot be read, and
// for a Managed session, whose driver reports its own turns. A "not seen" is a known negative only
// once the file was read from its start to its end: a file longer than promptSeenWindow is read
// from its tail, which cannot rule out a line before it.
func PromptSeenSince(m session.Meta, since time.Time, prompt string) (seen, known bool) {
	want := comparable(prompt)
	if m.DriverKind() == session.DriverManaged || want == "" {
		return false, false
	}
	sid := SessionID(m)
	if sid == "" {
		return false, false
	}
	f, err := os.Open(EventsPath(sid))
	if err != nil {
		return false, false
	}
	defer f.Close()
	cut := false
	if fi, err := f.Stat(); err == nil && fi.Size() > promptSeenWindow {
		if _, err := f.Seek(fi.Size()-promptSeenWindow, io.SeekStart); err != nil {
			return false, false
		}
		cut = true
	}
	// Read forward: a tool output the turn wrote in between can be larger than any tail window,
	// and the prompt's own line is before it.
	br := bufio.NewReader(f)
	for {
		line, err := br.ReadBytes('\n')
		if userMessageHolds(line, since, want) {
			return true, true
		}
		if err != nil {
			return false, err == io.EOF && !cut
		}
	}
}

// userMessageHolds reports whether a line is a user.message stamped at or after since whose
// content, compared whole, equals want. data.content is the text as typed; transformedContent
// (the same text behind injected context) is deliberately not read.
func userMessageHolds(line []byte, since time.Time, want string) bool {
	if !bytes.Contains(line, []byte(`"user.message"`)) {
		return false // cheap filter: every other event skips the JSON decode
	}
	var ev struct {
		Type string `json:"type"`
		TS   string `json:"timestamp"`
		Data struct {
			Content string `json:"content"`
		} `json:"data"`
	}
	if json.Unmarshal(bytes.TrimRight(line, "\n"), &ev) != nil || ev.Type != "user.message" {
		return false
	}
	ts, err := time.Parse(time.RFC3339Nano, ev.TS)
	if err != nil || ts.Before(since.Truncate(time.Millisecond)) {
		return false
	}
	return comparable(ev.Data.Content) == want
}

// comparable drops what a paste or a terminal can reshape (whitespace, control characters), so a
// prompt compares equal to the text Copilot recorded for it.
func comparable(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
}
