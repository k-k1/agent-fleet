package agy

// Reading back the model and mode a conversation switched to in the TUI, so a resume does
// not revert them (#987).

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"regexp"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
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

func recallFrom(rd io.Reader, byLabel map[string]string) agents.RecalledSettings {
	var r agents.RecalledSettings
	sc := bufio.NewScanner(rd)
	sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	for sc.Scan() {
		var s stepLine
		if json.Unmarshal(sc.Bytes(), &s) != nil || s.Type != "USER_INPUT" {
			continue
		}
		if _, to, ok := modelSwitch(s.Content); ok {
			r.Model = modelID(to, byLabel)
		}
		if mm := userRequestRe.FindStringSubmatch(s.Content); mm != nil {
			r.Mode = "normal"
			if strings.HasPrefix(mm[1], "/plan ") {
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
