package codex

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
)

// The marks around the project's block when it is put into a thread again. Codex logs it as a
// message of the user, and wrapperPairs keeps it from being read as one.
const (
	projectOpen  = "<agent_fleet_project_context>"
	projectClose = "</agent_fleet_project_context>"
)

// projectRetry is the pause between two attempts to present the block.
var projectRetry = 2 * time.Second

// presentProject puts the project's block back into the thread after a compaction, also while a turn
// runs (ADR 0158, "Measured before the coordinator"). What does not succeed is owed to the next turn.
func (h *threadHandle) presentProject(cl *appClient) {
	h.projectMu.Lock()
	defer h.projectMu.Unlock()
	h.owesProject = true
	for i := range 3 {
		if i > 0 {
			time.Sleep(projectRetry)
		}
		err := h.injectProject(cl)
		if err == nil {
			h.owesProject = false
			return
		}
		log.Printf("codex managed: present the project again to %s: %v", h.name, err)
		if errors.Is(err, errWriterClosed) {
			return
		}
	}
}

// presentOwed makes one more attempt before a turn starts.
func (h *threadHandle) presentOwed(cl *appClient) {
	h.projectMu.Lock()
	defer h.projectMu.Unlock()
	if !h.owesProject {
		return
	}
	if err := h.injectProject(cl); err != nil {
		log.Printf("codex managed: present the project again to %s: %v", h.name, err)
		return
	}
	h.owesProject = false
}

// presentMissed presents the block when the thread was compacted while no Agent was listening, or the
// block did not get into it before the Agent ended.
func (h *threadHandle) presentMissed(cl *appClient, tid string) {
	if agents.ProjectBlock == nil {
		return
	}
	if block, err := agents.ProjectBlock(h.name); block == "" && err == nil {
		return
	}
	if !compactedSinceProject(rolloutPath(tid)) {
		return
	}
	h.projectMu.Lock()
	h.owesProject = true
	h.projectMu.Unlock()
	h.presentOwed(cl)
}

func (h *threadHandle) injectProject(cl *appClient) error {
	if agents.ProjectBlock == nil {
		return nil
	}
	block, err := agents.ProjectBlock(h.name)
	if block == "" || err != nil {
		return err
	}
	h.mu.Lock()
	tid := h.tid
	h.mu.Unlock()
	// The member's text must not end the wrapper early: the rest would read as a message.
	block = strings.ReplaceAll(block, projectClose, "(/agent_fleet_project_context>")
	_, err = cl.call("thread/inject_items", map[string]any{"threadId": tid, "items": []any{map[string]any{
		// As "developer" it would rank above the member's own messages.
		"type": "message", "role": "user",
		"content": []any{map[string]any{"type": "input_text", "text": projectOpen + "\n" + block + "\n" + projectClose}},
	}}}, 10*time.Second)
	return err
}

// compactedSinceProject reports whether the thread's last compaction has no project block after it.
func compactedSinceProject(path string) bool {
	if path == "" {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	missing := false
	for r := bufio.NewReader(f); ; {
		line, err := r.ReadBytes('\n')
		// A compaction's own line can quote an earlier block, so the type decides.
		if compacted := bytes.Contains(line, []byte(`"compacted"`)); compacted || bytes.Contains(line, []byte("agent_fleet_project_context")) {
			var ev struct {
				Type    string `json:"type"`
				Payload struct {
					Role    string `json:"role"`
					Content []struct {
						Text string `json:"text"`
					} `json:"content"`
				} `json:"payload"`
			}
			if json.Unmarshal(line, &ev) == nil {
				switch {
				case ev.Type == "compacted":
					missing = true
				case ev.Type == "response_item" && ev.Payload.Role == "user" && len(ev.Payload.Content) > 0 &&
					strings.HasPrefix(ev.Payload.Content[0].Text, projectOpen):
					missing = false
				}
			}
		}
		if err != nil {
			if err != io.EOF {
				log.Printf("codex managed: read %s: %v", path, err)
			}
			return missing
		}
	}
}
