package assistfacts

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"reflect"
	"slices"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

const (
	// agentWait stays under the idle timeout of an ingress, which would cut the answer off.
	agentWait = 50 * time.Second
	maxAnswer = 16 << 20
	maxAsked  = 1 << 10
)

// What became of the Agent's half.
const (
	WorkspaceRead    = "read"
	WorkspaceStopped = "stopped" // not running, so not asked
	WorkspaceFailed  = "failed"  // gave no usable answer (an older Agent, a failed read), or its state could not be read
)

// mainAnswer is the main conversation. The Agent's parts are passed on as they are.
type mainAnswer struct {
	Workspace   string          `json:"workspace"`
	CollectedAt string          `json:"collectedAt"`
	Messages    json.RawMessage `json:"messages,omitempty"`
	ReadTo      string          `json:"readTo,omitempty"`
	Facts       json.RawMessage `json:"facts"`
	Sources     json.RawMessage `json:"sources"`
	Offers      json.RawMessage `json:"offers,omitempty"`
	Threads     json.RawMessage `json:"threads,omitempty"`
	Questions   json.RawMessage `json:"questions,omitempty"`
	Given       json.RawMessage `json:"given,omitempty"`
	Hidden      json.RawMessage `json:"hidden,omitempty"`
	Voice       json.RawMessage `json:"voice,omitempty"`
	// Drafts says that this Control Plane relays the draft of a source's proposal. Without it the
	// Console shows nothing of the sources: a proposal whose dialog cannot open is no use.
	Drafts bool `json:"drafts,omitempty"`
}

// Audience answers who else will see a session started at a place, by name and in a fixed order.
type Audience func(ctx context.Context, at Place) ([]string, error)

// Sign answers the header that marks the body as sent for the member, and its value.
type Sign func(body []byte) (header, mark string)

// HandleMain is POST /api/assistant/main. It hands the Control Plane's facts down to a running Agent,
// which joins them with its own and answers the conversation. Without that the answer is the
// Control Plane's facts alone, and says so. It never starts the workspace.
//
// find answers the member's workspace, nil when there is none. It is asked here and not before, so
// that a workspace that cannot be resolved does not take the Control Plane's own facts with it.
//
// sign marks what goes to the Agent as the member's own request; without a mark ("") the Agent reads
// and joins the same, but no model writes.
//
// A body {"refresh": id} is the member's press on "New summary", which the Agent claims by its id.
func (c *Collector) HandleMain(w http.ResponseWriter, r *http.Request, mv store.MembershipView, find func(context.Context) (runtime.Runtime, error), audience Audience, sign Sign, client *http.Client) {
	var asked struct {
		Refresh string `json:"refresh"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAsked)).Decode(&asked); err != nil && !errors.Is(err, io.EOF) {
		var b errorBody
		b.Error.Code, b.Error.Message = "bad_request", "invalid JSON body"
		writeJSON(w, http.StatusBadRequest, b)
		return
	}
	snap, err := c.Collect(r.Context(), mv)
	if err != nil {
		// The Agent's half can still be told; this one is named as unread.
		log.Printf("assistant facts: collect for membership %s: %v", mv.MembershipID, err)
		snap = Snapshot{CollectedAt: stamp(c.r.Now()), Facts: []Fact{}}
		for _, name := range []string{SourceSchedules, SourceQueues, SourceWorkItems} {
			snap.Sources = append(snap.Sources, Source{Name: name, ObservedAt: snap.CollectedAt})
		}
	}
	handed, err := json.Marshal(struct {
		Snapshot
		Refresh string `json:"refresh,omitempty"`
	}{snap, asked.Refresh})
	if err != nil {
		writeErr(w, "the facts could not be encoded")
		return
	}
	out := mainAnswer{Workspace: WorkspaceStopped}
	rt, err := find(r.Context())
	if err == nil && rt != nil {
		// A state that could not be read is not "stopped", which is what State would make of it.
		var state string
		if state, err = runtime.StateWithError(r.Context(), rt); err == nil && state == "running" {
			if out, err = askAgent(r.Context(), rt, sign, client, handed); err == nil {
				out.Offers, err = shownOffers(r.Context(), out.Offers, audience)
			}
		}
	}
	if err != nil {
		log.Printf("assistant facts: the workspace of membership %s: %v", mv.MembershipID, err)
		out = mainAnswer{Workspace: WorkspaceFailed}
	}
	if out.Workspace != WorkspaceRead {
		var own struct{ Facts, Sources json.RawMessage }
		if err := json.Unmarshal(handed, &own); err != nil {
			writeErr(w, "the facts could not be encoded")
			return
		}
		out.CollectedAt, out.Facts, out.Sources = snap.CollectedAt, own.Facts, own.Sources
	}
	writeJSON(w, http.StatusOK, out)
}

func askAgent(ctx context.Context, rt runtime.Runtime, sign Sign, client *http.Client, handed []byte) (mainAnswer, error) {
	ctx, cancel := context.WithTimeout(ctx, agentWait)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, rt.Endpoint()+"/assistant/main", bytes.NewReader(handed))
	if err != nil {
		return mainAnswer{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if tok := rt.Token(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	if header, mark := sign(handed); mark != "" {
		req.Header.Set(header, mark)
	}
	resp, err := client.Do(req)
	if err != nil {
		return mainAnswer{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return mainAnswer{}, fmt.Errorf("status %d", resp.StatusCode)
	}
	var out mainAnswer
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxAnswer)).Decode(&out); err != nil {
		return mainAnswer{}, err
	}
	if err := checkAnswer(out, handed); err != nil {
		return mainAnswer{}, err
	}
	out.Workspace, out.Drafts = WorkspaceRead, true
	return out, nil
}

// agentSources are the sources of its own that an Agent names, read or not
// (workspace/agent/internal/assistfacts). An Agent that does not know one yet gives no whole answer.
var agentSources = []string{"sessions", "working_copies", "pull_requests", "agent_sign_ins", "mcp_sign_ins", "cloud_sign_ins"}

// What the Console draws or calls a method on. A part of another type fails to decode.
type answerFact struct {
	Key, Version, Kind, Seen, Since, ObservedAt string
	Title, Folder, Branch, Provider, Item, URL  string
	Reasons                                     []string
	Sessions                                    []struct{ Name, Display string }
	Messages                                    int
}

type answerSource struct {
	Name, ObservedAt string
	Read             *bool
	Gaps             []Gap
}

type answerMessage struct {
	ID, Kind, At string
	Facts        []answerFact
	More         int
	Unsure       []struct {
		Source  string
		Reasons []string
	}
	Said *struct {
		State, Opening string
		From           []string
		Proposals      []struct{ Key, Opinion, Result, Prompt string }
	}
	Found *answerFound
}

// answerFound is what a summary holds of the member's sources, which the Console draws as text.
type answerFound struct {
	State    string
	Problems []struct{ Server, Tool, Status, Reason string }
	Listed   []answerRecord
	Others   []answerRecord
	// A proposal is a record with what a model says of it.
	Proposals []struct {
		answerRecord
		Title, Opinion, Result, Prompt string
		Top, Lapsed                    bool
	}
}

type answerRecord struct {
	Server, Tool, Key, Version, Quote, Link string
	Cut, ByResult                           bool
}

func (f *answerFound) whole() bool {
	if f == nil {
		return true
	}
	bare := func(r answerRecord) bool { return r.Key == "" || r.Version == "" }
	for _, p := range f.Proposals {
		if bare(p.answerRecord) || p.Title == "" {
			return false
		}
	}
	// A null decodes as the zero value, which the Console would draw as nothing at all or not at all.
	for _, p := range f.Problems {
		if p.Status == "" {
			return false
		}
	}
	return f.State != "" && !slices.ContainsFunc(f.Listed, bare) && !slices.ContainsFunc(f.Others, bare)
}

type answerVoice struct {
	To                            *struct{ Kind, Route string }
	Checking, Seen, Off, Extracts bool
	Sources                       []struct {
		Name string
		Off  *bool
	}
}

func (f answerFact) whole() bool {
	return f.Key != "" && f.Version != "" && f.Kind != "" && f.Seen != "" && f.Since != "" && f.ObservedAt != "" && len(f.Reasons) > 0
}

// checkAnswer refuses an answer the Console could not draw, or one that lost what was handed down or
// a source of the Agent's: passed on, either would read as "nothing waits". Nothing may be told twice,
// because the Console takes the first of a name and the check would have to take the same one.
func checkAnswer(out mainAnswer, handed []byte) error {
	var facts []answerFact
	var whole []Fact // the same with every field of the Control Plane's own
	var sources []answerSource
	var messages []answerMessage
	var own struct {
		Facts   []Fact
		Sources []answerSource
	}
	for _, x := range []struct {
		part string
		raw  []byte
		into any
	}{{"facts", out.Facts, &facts}, {"facts", out.Facts, &whole}, {"sources", out.Sources, &sources}, {"messages", out.Messages, &messages}, {"handed", handed, &own}} {
		if err := json.Unmarshal(x.raw, x.into); err != nil {
			return fmt.Errorf("%s of the answer: %w", x.part, err)
		}
	}
	if len(out.Voice) > 0 {
		var v answerVoice
		if err := json.Unmarshal(out.Voice, &v); err != nil {
			return fmt.Errorf("voice of the answer: %w", err)
		}
		if v.To != nil && (v.To.Kind == "" || v.To.Route == "") {
			return fmt.Errorf("a destination without its fields")
		}
		for _, s := range v.Sources {
			if s.Name == "" || s.Off == nil {
				return fmt.Errorf("a source of the voice without its fields")
			}
		}
	}
	if err := checkThreads(out); err != nil {
		return err
	}
	if err := checkQuestions(out); err != nil {
		return err
	}
	if len(out.Hidden) > 0 {
		var hidden []struct{ Key, Version, Until string }
		if err := json.Unmarshal(out.Hidden, &hidden); err != nil {
			return fmt.Errorf("hidden of the answer: %w", err)
		}
		if slices.ContainsFunc(hidden, func(h struct{ Key, Version, Until string }) bool { return h.Key == "" || h.Version == "" }) {
			return fmt.Errorf("something hidden without its fields")
		}
	}
	if facts == nil || len(messages) == 0 { // null decodes too
		return fmt.Errorf("an answer without facts or messages")
	}
	told, named := map[string]Fact{}, map[string]answerSource{}
	for i, f := range facts {
		if !f.whole() {
			return fmt.Errorf("a fact without its fields")
		}
		if _, dup := told[f.Key]; dup {
			return fmt.Errorf("two facts %q", f.Key)
		}
		told[f.Key] = whole[i]
	}
	for _, s := range sources {
		if s.Name == "" || s.Read == nil || slices.ContainsFunc(s.Gaps, func(g Gap) bool { return g.Reason == "" }) {
			return fmt.Errorf("a source without its fields")
		}
		if _, dup := named[s.Name]; dup {
			return fmt.Errorf("two sources %q", s.Name)
		}
		named[s.Name] = s
	}
	ids := map[string]bool{}
	for _, m := range messages {
		if ids[m.ID] {
			return fmt.Errorf("two messages %q", m.ID)
		}
		ids[m.ID] = true
		if m.ID == "" || m.Kind == "" || m.At == "" || slices.ContainsFunc(m.Facts, func(f answerFact) bool { return !f.whole() }) {
			return fmt.Errorf("a message without its fields")
		}
		if m.Said != nil && m.Said.State == "" {
			return fmt.Errorf("a summary that does not say whether it was written")
		}
		if m.Said != nil && slices.Contains(m.Said.From, "") { // null decodes as ""
			return fmt.Errorf("a summary made from something without a name")
		}
		if !m.Found.whole() {
			return fmt.Errorf("a part of the sources without its fields")
		}
		for _, u := range m.Unsure {
			if u.Source == "" || len(u.Reasons) == 0 {
				return fmt.Errorf("a message that does not say what it is unsure of")
			}
		}
	}
	for _, f := range own.Facts {
		if !reflect.DeepEqual(told[f.Key], f) {
			return fmt.Errorf("an answer that lost or changed the fact %q", f.Key)
		}
	}
	for _, s := range own.Sources {
		if !reflect.DeepEqual(named[s.Name], s) {
			return fmt.Errorf("an answer that lost or changed the source %q", s.Name)
		}
	}
	for _, name := range agentSources {
		if _, ok := named[name]; !ok {
			return fmt.Errorf("an answer without the source %q", name)
		}
	}
	return nil
}
