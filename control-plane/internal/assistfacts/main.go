package assistfacts

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"slices"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

const (
	// agentWait stays under the idle timeout of an ingress, which would cut the answer off.
	agentWait = 50 * time.Second
	maxAnswer = 16 << 20
)

// What became of the Agent's half.
const (
	WorkspaceRead    = "read"
	WorkspaceStopped = "stopped" // not running, so not asked
	WorkspaceFailed  = "failed"  // running, and gave no usable answer: an older Agent, or a failed read
)

// mainAnswer is the main conversation. The Agent's parts are passed on as they are.
type mainAnswer struct {
	Workspace   string          `json:"workspace"`
	CollectedAt string          `json:"collectedAt"`
	Messages    json.RawMessage `json:"messages,omitempty"`
	ReadTo      string          `json:"readTo,omitempty"`
	Facts       json.RawMessage `json:"facts"`
	Sources     json.RawMessage `json:"sources"`
}

// HandleMain is POST /api/assistant/main. It hands the Control Plane's facts down to a running Agent,
// which joins them with its own and answers the conversation. Without that the answer is the
// Control Plane's facts alone, and says so. It never starts the workspace.
//
// find answers the member's workspace, nil when there is none. It is asked here and not before, so
// that a workspace that cannot be resolved does not take the Control Plane's own facts with it.
func (c *Collector) HandleMain(w http.ResponseWriter, r *http.Request, mv store.MembershipView, find func(context.Context) (runtime.Runtime, error), client *http.Client) {
	snap, err := c.Collect(r.Context(), mv)
	if err != nil {
		// The Agent's half can still be told; this one is named as unread.
		log.Printf("assistant facts: collect for membership %s: %v", mv.MembershipID, err)
		snap = Snapshot{CollectedAt: stamp(c.r.Now()), Facts: []Fact{}}
		for _, name := range []string{SourceSchedules, SourceQueues, SourceWorkItems} {
			snap.Sources = append(snap.Sources, Source{Name: name, ObservedAt: snap.CollectedAt})
		}
	}
	handed, err := json.Marshal(snap)
	if err != nil {
		writeErr(w, "the facts could not be encoded")
		return
	}
	out := mainAnswer{Workspace: WorkspaceStopped}
	rt, err := find(r.Context())
	if err == nil && rt != nil && rt.State(r.Context()) == "running" {
		out, err = askAgent(r.Context(), rt, client, handed)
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

func askAgent(ctx context.Context, rt runtime.Runtime, client *http.Client, handed []byte) (mainAnswer, error) {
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
	out.Workspace = WorkspaceRead
	return out, nil
}

// checkAnswer refuses an answer the Console could not draw, or one that lost what was handed down:
// passed on, either would read as "nothing waits".
func checkAnswer(out mainAnswer, handed []byte) error {
	type fact struct {
		Key, Version, Kind, Seen string
		Reasons                  []string
	}
	type source struct {
		Name string
		Read *bool
	}
	var facts []fact
	var sources []source
	var messages []struct {
		ID, Kind, At string
		Facts        []fact
	}
	var own struct {
		Facts   []fact
		Sources []source
	}
	for _, x := range []struct {
		part string
		raw  []byte
		into any
	}{{"facts", out.Facts, &facts}, {"sources", out.Sources, &sources}, {"messages", out.Messages, &messages}, {"handed", handed, &own}} {
		if err := json.Unmarshal(x.raw, x.into); err != nil {
			return fmt.Errorf("%s of the answer: %w", x.part, err)
		}
	}
	whole := func(f fact) bool {
		return f.Key != "" && f.Version != "" && f.Kind != "" && len(f.Reasons) > 0 && f.Seen != ""
	}
	told, named := map[string]bool{}, map[string]bool{}
	for _, f := range facts {
		if !whole(f) {
			return fmt.Errorf("a fact without its fields")
		}
		told[f.Key] = true
	}
	for _, s := range sources {
		if s.Name == "" || s.Read == nil {
			return fmt.Errorf("a source without its fields")
		}
		named[s.Name] = true
	}
	for _, m := range messages {
		if m.ID == "" || m.Kind == "" || m.At == "" || slices.ContainsFunc(m.Facts, func(f fact) bool { return !whole(f) }) {
			return fmt.Errorf("a message without its fields")
		}
	}
	for _, f := range own.Facts {
		if !told[f.Key] {
			return fmt.Errorf("an answer without the fact %q", f.Key)
		}
	}
	for _, s := range own.Sources {
		if !named[s.Name] {
			return fmt.Errorf("an answer without the source %q", s.Name)
		}
	}
	// The Agent has sources of its own, and names each whether it could be read or not.
	if len(named) <= len(own.Sources) || len(messages) == 0 {
		return fmt.Errorf("an answer without the Agent's parts")
	}
	return nil
}
