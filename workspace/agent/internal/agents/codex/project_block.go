package codex

import (
	"bufio"
	"bytes"
	"context"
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

// goPresent is a seam: a test waits for what it starts.
var goPresent = func(f func()) { go f() }

type blockState int

const (
	blockThere  blockState = iota
	blockUnsure            // the log says whether a compaction took it
	blockGone              // a compaction took it
)

// projectDebt says whether the thread still has to get the project's block. mu is held only for the
// fields, as the reader of the connection and its writers take it. One attempt runs at a time, and
// input waits for it, never with the handle's mu held.
type projectDebt struct {
	// inflight is the request whose answer is still out, also after an attempt stopped waiting for
	// it: the server can carry it out at any time, so no second one is sent before it. The attempt's own.
	inflight *blockRequest

	mu      sync.Mutex
	attempt chan struct{} // holds one value while an attempt runs; see slot
	state   blockState
	seq     int // grows with every event: a request settles only what was known when it was sent
}

type blockRequest struct {
	cl   *appClient
	done chan struct{}
	// Once done is closed.
	seq int
	err error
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

// slot is what an attempt puts a value into. Not a mutex: the wait for it has a limit.
func (d *projectDebt) slot() chan struct{} {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.attempt == nil {
		d.attempt = make(chan struct{}, 1)
	}
	return d.attempt
}

// paid reports that nothing is owed.
func (d *projectDebt) paid() bool {
	state, _ := d.read()
	return state == blockThere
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

// afterProject sends input that must not get ahead of the block. send passes admit on to the write
// (appClient.writeIf), and is called again when a compaction was noted while it waited there. The
// input goes out also when the block cannot be put in; the next one tries again.
func (h *threadHandle) afterProject(cl *appClient, send func(admit func() bool) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), projectTimeout)
	defer cancel()
	for {
		admit := h.project.paid
		if h.settleWithin(ctx, cl) != nil {
			admit = nil
		}
		if err := send(admit); !errors.Is(err, errNotAdmitted) {
			return err
		}
	}
}

// settleProject gives the thread the block it lacks.
func (h *threadHandle) settleProject(cl *appClient) error {
	ctx, cancel := context.WithTimeout(context.Background(), projectTimeout)
	defer cancel()
	return h.settleWithin(ctx, cl)
}

func (h *threadHandle) settleWithin(ctx context.Context, cl *appClient) error {
	d := &h.project
	if d.paid() {
		return nil
	}
	select {
	case d.slot() <- struct{}{}:
	case <-ctx.Done():
		return errBlockUnanswered
	}
	defer func() { <-d.slot() }()
	// Again while there is something newer than what the last round settled, such as a compaction
	// that took the block just put in.
	for !d.paid() {
		if err := h.stepProject(ctx, cl); err != nil {
			log.Printf("codex managed: present the project again to %s: %v", h.name, err)
			return err
		}
	}
	return nil
}

// stepProject finds out that nothing is owed, or sends the block and waits for the answer. Caller
// runs the attempt.
func (h *threadHandle) stepProject(ctx context.Context, cl *appClient) error {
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
		r := &blockRequest{cl: cl, done: make(chan struct{})}
		d.inflight = r
		go func() {
			// It ends with the connection at the latest. What was noted up to the write is behind the
			// block, so the block settles that too.
			_, r.err = cl.callIf("thread/inject_items", params, 0, func() bool { _, r.seq = d.read(); return true })
			close(r.done)
		}()
	}
	r := d.inflight
	select {
	case <-r.done:
	case <-ctx.Done():
		return errBlockUnanswered
	}
	d.inflight = nil
	var refused *rpcError
	switch {
	case r.err == nil:
		d.settle(r.seq, blockThere)
		return nil
	case errors.As(r.err, &refused) && refused.Code <= -32600 && refused.Code >= -32602:
		d.settle(r.seq, blockGone) // refused as a request; any other error can come after the item was taken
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
