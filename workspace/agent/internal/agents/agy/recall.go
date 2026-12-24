package agy

// Reading back the model and mode a conversation switched to in the TUI, so a resume does
// not revert them (#987).

import (
	"encoding/json"
	"io"
	"os"
	"regexp"
	"sort"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// RecallSettings reads the conversation's transcript. On resume agy takes `--model` and
// `--mode plan` from the command line and otherwise the GLOBAL settings.json model — the
// conversation's own last model is never restored (measured on 1.2.11) — so the flag has
// to carry the conversation's choice.
//
// What is recorded, only once a prompt is sent: agy prefixes the next USER_INPUT with a
// <USER_SETTINGS_CHANGE> note naming the new model (display name, effort included), and
// every prompt sent in plan mode carries a "/plan " prefix inside <USER_REQUEST>. A switch
// with no prompt after it leaves nothing in the conversation.
func (agentImpl) RecallSettings(m session.Meta) agents.RecalledSettings {
	conv := sids.Read(session.UUID(m.Dir, m.Name))
	if conv == "" {
		return agents.RecalledSettings{}
	}
	f, err := os.Open(transcriptPath(conv))
	if err != nil {
		return agents.RecalledSettings{}
	}
	defer f.Close()
	return recallFrom(f, cachedModelIDsByLabel())
}

var (
	settingsChangeRe = regexp.MustCompile(`(?s)<USER_SETTINGS_CHANGE>(.*?)</USER_SETTINGS_CHANGE>`)
	modelSwitchRe    = regexp.MustCompile("changed setting `Model Selection` from (.+?) to (.+?)\\.(?:\\s|$)")
)

// modelSwitch reads the model switch notes agy adds to a USER_INPUT and returns the model
// before the first and after the last. The notes sit outside the <USER_REQUEST> block, which is
// cut out first: anything inside the request, tags included, is text the user typed, not a
// switch. Builds measured so far write the notes after the request; the first ones wrote them
// ahead of it, and both are read. The block runs from the first opening tag to the LAST closing
// one, so a closing tag the user typed cannot end it early and expose what follows to the match.
func modelSwitch(content string) (from, to string, ok bool) {
	if i := strings.Index(content, "<USER_REQUEST>"); i >= 0 {
		rest := ""
		if j := strings.LastIndex(content, "</USER_REQUEST>"); j > i {
			rest = content[j+len("</USER_REQUEST>"):]
		}
		content = content[:i] + rest
	}
	for _, blk := range settingsChangeRe.FindAllStringSubmatch(content, -1) {
		for _, mm := range modelSwitchRe.FindAllStringSubmatch(blk[1], -1) {
			if !ok {
				from, ok = strings.TrimSpace(mm[1]), true
			}
			to = strings.TrimSpace(mm[2])
		}
	}
	return from, to, ok
}

// recalledPrompt is what one surviving USER_INPUT row says: the model switch it carries and
// the mode its request was sent in.
type recalledPrompt struct {
	model   string // the model after the last switch note, "" when the row has none
	hasMode bool
	plan    bool
}

// recallFrom decides by the same ordering the mirror uses (readMirrorSteps and parseTranscript):
// a row without step_index takes the running counter, rows are ordered by that index, and of
// several rows with one index the last written one is the only one that counts. A prompt agy
// appended late for an earlier index therefore sits where the mirror shows it, not where it
// landed in the file; for a log with no step_index at all this is plain line order.
//
// Only rows the mirror shows can replace an earlier copy of their index (a planner with no text
// and a system row cannot). An ERROR_MESSAGE never replaces a prompt here: the mirror drops the
// ones the conversation DB knows and this read does not open the DB, and an error is written at
// its own step, not at a prompt's.
func recallFrom(rd io.Reader, byLabel map[string]string) agents.RecalledSettings {
	prompts := map[int]*recalledPrompt{} // index → surviving prompt; nil when a later row replaced it
	sc := transcript.NewLineScanner(rd)
	next := 0
	for sc.Scan() {
		var s stepLine
		if json.Unmarshal(sc.Bytes(), &s) != nil {
			continue
		}
		idx := next
		if s.Index != nil {
			idx = *s.Index
		}
		next = max(next, idx+1)
		switch {
		case s.Type == "USER_INPUT":
			// A later copy too long to read says nothing new: the one read before it still stands.
			if sc.Lost("content") && prompts[idx] != nil {
				continue
			}
			p := &recalledPrompt{}
			if _, to, ok := modelSwitch(s.Content); ok {
				p.model = strings.Clone(to) // a substring of the row: keeping it would keep the whole prompt
			}
			if mm := userRequestRe.FindStringSubmatch(s.Content); mm != nil {
				p.hasMode = true
				p.plan = strings.HasPrefix(mm[1], "/plan ")
			}
			prompts[idx] = p
		// An empty planner replaces nothing; one whose text was too long to keep is not empty.
		case s.Source == "MODEL" && s.Type == "PLANNER_RESPONSE" && strings.TrimSpace(s.Content) == "" && !sc.Lost("content"):
		case s.Source == "MODEL" && s.Type != "ERROR_MESSAGE":
			if _, ok := prompts[idx]; ok {
				prompts[idx] = nil
			}
		}
	}
	order := make([]int, 0, len(prompts))
	for idx, p := range prompts {
		if p != nil {
			order = append(order, idx)
		}
	}
	sort.Ints(order)
	var r agents.RecalledSettings
	for _, idx := range order {
		p := prompts[idx]
		if p.model != "" {
			r.Model = modelID(p.model, byLabel)
		}
		if p.hasMode {
			r.Mode = "normal"
			if p.plan {
				r.Mode = "plan"
			}
		}
	}
	return r
}

// modelID turns the display name the note carries into the id `agy models` lists for it.
// When the catalog has not been fetched (or no longer lists it) the display name is used
// as is: agy's own settings.json stores exactly that form as its model.
func modelID(label string, byLabel map[string]string) string {
	if id, ok := byLabel[label]; ok && id != "" {
		return id
	}
	return label
}

// cachedModelIDsByLabel is the catalog as last fetched, without fetching: a resume must not
// wait on (or spawn) `agy models`.
func cachedModelIDsByLabel() map[string]string {
	modelsMu.Lock()
	defer modelsMu.Unlock()
	out := make(map[string]string, len(modelsList))
	for _, c := range modelsList {
		out[c.Label] = c.ID
	}
	return out
}
