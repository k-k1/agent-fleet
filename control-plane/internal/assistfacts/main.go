package assistfacts

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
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
func (c *Collector) HandleMain(w http.ResponseWriter, r *http.Request, mv store.MembershipView, rt runtime.Runtime, client *http.Client) {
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
	if rt.State(r.Context()) == "running" {
		if out, err = askAgent(r.Context(), rt, client, handed); err != nil {
			log.Printf("assistant facts: the Agent of membership %s: %v", mv.MembershipID, err)
			out = mainAnswer{Workspace: WorkspaceFailed}
		}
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
	if out.Facts == nil || out.Sources == nil || out.Messages == nil {
		return mainAnswer{}, fmt.Errorf("an answer without its parts")
	}
	out.Workspace = WorkspaceRead
	return out, nil
}
