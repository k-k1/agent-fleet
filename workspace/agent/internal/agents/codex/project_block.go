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
// input waits for one under way. sending is never taken with the handle's mu held.
type projectDebt struct {
	sending sync.Mutex
	// inflight is the request whose answer is still out, also after an attempt stopped waiting for
	// it: the server can carry it out at any time, so no second one is sent before it. Held by sending.
	inflight *blockRequest

	mu    sync.Mutex
	state blockState
	seq   int // grows with every event: a request settles only what was known when it was sent
}

type blockRequest struct {
	cl   *appClient
	seq  int
	done chan struct{}
	err  error // once done is closed
}

// compacted notes a compaction that was seen to complete.
func (d *projectDebt) compacted() { d.note(blockGone) }

// reconnected notes that compactions, and the answer to a request, can have been missed. The log
// decides whatever was known before.
func (d *projectDebt) reconnected() { d.note(blockUnsure) }

func (d *projectDebt) note(s blockState) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.seq++
	d.state = s
}

func (d *projectDebt) read() (blockState, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.state, d.seq
}

// settle records what was found out about the state at seq.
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

// projectTimeout bounds how long input waits for the block.
var projectTimeout = 10 * time.Second

var errBlockUnanswered = errors.New("no answer yet")

// settleProject gives the thread the block it lacks. Everything that sends input calls it first, so
// that the input does not get ahead of the block; the input goes out also when this fails, and the
// next one tries again.
func (h *threadHandle) settleProject(cl *appClient) error {
	d := &h.project
	if state, _ := d.read(); state == blockThere {
		return nil
	}
	d.sending.Lock()
	defer d.sending.Unlock()
	late := time.NewTimer(projectTimeout)
	defer late.Stop()
	// Again while there is something newer than what the last round settled, such as a compaction
	// that took the block just put in.
	for {
		if state, _ := d.read(); state == blockThere {
			return nil
		}
		if err := h.stepProject(cl, late.C); err != nil {
			log.Printf("codex managed: present the project again to %s: %v", h.name, err)
			return err
		}
	}
}

// stepProject finds out that nothing is owed, or sends the block and waits for the answer. Caller
// holds project.sending.
func (h *threadHandle) stepProject(cl *appClient, late <-chan time.Time) error {
	d := &h.project
	if d.inflight == nil {
		state, seq := d.read()
		params, err := h.blockToSend(state)
		if err != nil {
			return err
		}
		if params == nil {
			d.settle(seq, blockThere)
			return nil
		}
		r := &blockRequest{cl: cl, seq: seq, done: make(chan struct{})}
		d.inflight = r
		go func() {
			_, r.err = cl.call("thread/inject_items", params, 0) // ends with the connection at the latest
			close(r.done)
		}()
	}
	r := d.inflight
	select {
	case <-r.done:
	case <-late:
		return errBlockUnanswered
	}
	d.inflight = nil
	var refused *rpcError
	switch {
	case r.err == nil:
		d.settle(r.seq, blockThere)
		return nil
	case errors.As(r.err, &refused):
		d.settle(r.seq, blockGone)
	default:
		d.settle(r.seq, blockUnsure) // it can have got in without the answer
	}
	if r.cl != cl {
		return nil // an earlier connection's: it says nothing about this one
	}
	return r.err
}

// blockToSend is the request that puts the block into the thread, nil when there is nothing to put in.
func (h *threadHandle) blockToSend(state blockState) (map[string]any, error) {
	if agents.ProjectBlock == nil {
		return nil, nil
	}
	block, err := agents.ProjectBlock(h.name)
	if block == "" || err != nil {
		return nil, err
	}
	h.mu.Lock()
	tid := h.tid
	h.mu.Unlock()
	if state == blockUnsure {
		if gone, err := blockGoneInLog(tid); !gone || err != nil {
			return nil, err
		}
	}
	// The member's text must not end the wrapper early: the rest would read as a message.
	block = strings.ReplaceAll(block, projectClose, "(/agent_fleet_project_context>")
	return map[string]any{"threadId": tid, "items": []any{map[string]any{
		// As "developer" it would rank above the member's own messages.
		"type": "message", "role": "user",
		"content": []any{map[string]any{"type": "input_text", "text": projectOpen + "\n" + block + "\n" + projectClose}},
	}}}, nil
}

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
