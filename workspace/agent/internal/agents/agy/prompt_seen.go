package agy

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// promptSeenWindow bounds how much of a transcript's end the initial prompt's reads take. A
// create's is small; the bound only keeps a resumed conversation's huge one from being read per
// poll.
const promptSeenWindow = 32 << 20

// PromptMark is agents.LiveStateTraits.InitialPromptMark: the slot's conversation and the last
// step_index its transcript holds before the keys go in. ok=false while the slot has no
// conversation, which is how a fresh create starts (PromptSeenSince then goes by the clock), for
// an unreadable transcript, and for Managed.
func PromptMark(m session.Meta) (string, bool) {
	if m.DriverKind() == session.DriverManaged {
		return "", false
	}
	captureConversation(m)
	conv := sids.Read(session.UUID(m.Dir, m.Name))
	if conv == "" {
		return "", false
	}
	last := -1
	read, cut := eachStep(transcriptPath(conv), func(line []byte) bool {
		var s struct {
			Index *int `json:"step_index"`
		}
		if json.Unmarshal(line, &s) == nil && s.Index != nil {
			last = max(last, *s.Index)
		}
		return false
	})
	// The newest step is in the tail, so a cut read marks as well as a whole one, unless no step
	// was in it at all.
	if !read || cut && last < 0 {
		return "", false
	}
	return conv + "/" + strconv.Itoa(last), true
}

// PromptSeenSince is agents.LiveStateTraits.InitialPromptSeen: whether the slot's conversation
// holds a USER_INPUT whose <USER_REQUEST> is exactly prompt. On a conversation that existed when
// the keys went in (mark, from PromptMark) that is a step after the marked one, whatever its time
// says. Without a mark it is a step created at or after since: a fresh create has no conversation
// to mark. The text is what ties the step to this prompt, so the next thing somebody types into a
// resumed conversation is not taken for it.
//
// Measured on 1.6.3: the row is written within 2 s of the Enter, before the model answers;
// created_at has whole seconds; a long paste is held in full; and a plan launch records
// "/plan " ahead of the text.
//
// known=false while the slot has adopted no conversation (the lifecycle hook names it on the
// first prompt), when the transcript cannot be read, and for Managed, whose driver reports its
// own turns.
func PromptSeenSince(m session.Meta, since time.Time, mark, prompt string) (seen, known bool) {
	want := agents.ComparableTypedText(prompt)
	if m.DriverKind() == session.DriverManaged || want == "" {
		return false, false
	}
	captureConversation(m)
	conv := sids.Read(session.UUID(m.Dir, m.Name))
	if conv == "" {
		return false, false
	}
	after, marked := -1, false
	if markedConv, idx, _ := strings.Cut(mark, "/"); markedConv == conv {
		if n, err := strconv.Atoi(idx); err == nil {
			after, marked = n, true
		}
	}
	read, cut := eachStep(transcriptPath(conv), func(line []byte) bool {
		// The cheap filter spares the decode of everything a turn writes: this runs on every poll.
		if !bytes.Contains(line, []byte(`"USER_INPUT"`)) {
			return false
		}
		var s promptStep
		if json.Unmarshal(line, &s) != nil || s.Type != "USER_INPUT" {
			return false
		}
		if marked {
			if s.Index == nil || *s.Index <= after {
				return false
			}
		} else {
			at, err := time.Parse(time.RFC3339Nano, s.CreatedAt)
			if err != nil || at.Before(since.Truncate(time.Second)) {
				return false
			}
		}
		typed := strings.TrimSpace(userRequest(s.Content))
		seen = agents.ComparableTypedText(typed) == want
		if rest, plan := strings.CutPrefix(typed, "/plan "); plan && !seen {
			seen = agents.ComparableTypedText(rest) == want
		}
		return seen
	})
	return seen, seen || read && !cut
}

// promptStep is what the initial prompt's reads take from a transcript row.
type promptStep struct {
	Index     *int   `json:"step_index"`
	Type      string `json:"type"`
	CreatedAt string `json:"created_at"`
	Content   string `json:"content"`
}

// eachStep calls fn with each line of the transcript's last promptSeenWindow bytes until fn returns
// true. read reports that the lines were read to the end of the file, or that fn stopped there;
// cut that the file is longer than the window, so its start was not read.
func eachStep(path string, fn func(line []byte) bool) (read, cut bool) {
	f, err := os.Open(path)
	if err != nil {
		return false, false
	}
	defer f.Close()
	if fi, err := f.Stat(); err == nil && fi.Size() > promptSeenWindow {
		if _, err := f.Seek(fi.Size()-promptSeenWindow, io.SeekStart); err != nil {
			return false, false
		}
		cut = true
	}
	// Read forward, a line at a time: a tool output the turn wrote can be larger than any fixed
	// line buffer, and the rows after it still count. The partial line a cut read starts in does
	// not decode.
	br := bufio.NewReader(f)
	for {
		line, err := br.ReadBytes('\n')
		if fn(line) {
			return true, cut
		}
		if err != nil {
			return err == io.EOF, cut
		}
	}
}

// userRequest is the text typed for a USER_INPUT. The block is cut from the first opening tag to
// the last closing one, so a prompt that itself holds the closing tag stays whole.
func userRequest(content string) string {
	const open, closing = "<USER_REQUEST>", "</USER_REQUEST>"
	start, end := strings.Index(content, open), strings.LastIndex(content, closing)
	if start < 0 || end < start+len(open) {
		return content
	}
	return content[start+len(open) : end]
}
