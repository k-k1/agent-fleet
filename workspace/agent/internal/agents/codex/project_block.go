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
	"sync"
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

type blockState int

const (
	blockThere  blockState = iota
	blockUnsure            // the log says whether a compaction took it
	blockGone              // a compaction took it
)

// projectDebt says whether the thread still has to get the project's block. mu is held only for the
// fields, as the reader of the connection takes it; sending is held for a whole attempt, so that
// input waits for one under way. Neither is taken with the handle's mu held.
type projectDebt struct {
	sending sync.Mutex
	mu      sync.Mutex
	state   blockState
	seq     int // grows with every note: an attempt settles only what was known when it began
}

func (d *projectDebt) note(s blockState) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.seq++
	d.state = max(d.state, s)
}

func (d *projectDebt) read() (blockState, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.state, d.seq
}

// settle records the outcome of the attempt that began at seq.
func (d *projectDebt) settle(seq int, s blockState) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.seq == seq {
		d.state = s
	}
}

// presentProject puts the project's block back into the thread after a compaction, also while a turn
// runs (ADR 0158, "Measured before the coordinator").
func (h *threadHandle) presentProject(cl *appClient) {
	for i := range 3 {
		if i > 0 {
			time.Sleep(projectRetry)
		}
		if err := h.settleProject(cl); err == nil || errors.Is(err, errWriterClosed) {
			return
		}
	}
}

// settleProject makes one attempt to give the thread the block it lacks. Everything that sends input
// calls it first, so that the input does not get ahead of the block; the input goes out also when the
// attempt fails, and the next one tries again.
func (h *threadHandle) settleProject(cl *appClient) error {
	if state, _ := h.project.read(); state == blockThere {
		return nil
	}
	h.project.sending.Lock()
	defer h.project.sending.Unlock()
	state, seq := h.project.read()
	if state == blockThere {
		return nil
	}
	next, err := h.giveProject(cl, state)
	h.project.settle(seq, next)
	if err != nil {
		log.Printf("codex managed: present the project again to %s: %v", h.name, err)
	}
	return err
}

func (h *threadHandle) giveProject(cl *appClient, state blockState) (blockState, error) {
	if agents.ProjectBlock == nil {
		return blockThere, nil
	}
	block, err := agents.ProjectBlock(h.name)
	if err != nil {
		return state, err
	}
	if block == "" {
		return blockThere, nil
	}
	h.mu.Lock()
	tid := h.tid
	h.mu.Unlock()
	if state == blockUnsure {
		if gone, err := blockGoneInLog(tid); err != nil || !gone {
			if err != nil {
				return blockUnsure, err
			}
			return blockThere, nil
		}
	}
	// The member's text must not end the wrapper early: the rest would read as a message.
	block = strings.ReplaceAll(block, projectClose, "(/agent_fleet_project_context>")
	_, err = cl.call("thread/inject_items", map[string]any{"threadId": tid, "items": []any{map[string]any{
		// As "developer" it would rank above the member's own messages.
		"type": "message", "role": "user",
		"content": []any{map[string]any{"type": "input_text", "text": projectOpen + "\n" + block + "\n" + projectClose}},
	}}}, projectTimeout)
	var refused *rpcError
	switch {
	case err == nil:
		return blockThere, nil
	case errors.As(err, &refused):
		return blockGone, err
	}
	return blockUnsure, err // it can have got in without the answer
}

// projectTimeout bounds one attempt, which input waits for.
var projectTimeout = 10 * time.Second

func blockGoneInLog(tid string) (bool, error) {
	path := rolloutPath(tid)
	if path == "" {
		if noRollout(tid) {
			return false, nil
		}
		return false, errors.New("the log of the thread could not be found")
	}
	return compactedSinceProject(path)
}

// compactedSinceProject reports whether the thread's last compaction has no project block after it.
func compactedSinceProject(path string) (missing bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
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
		if err == io.EOF {
			return missing, nil
		}
		if err != nil {
			return false, err
		}
	}
}
