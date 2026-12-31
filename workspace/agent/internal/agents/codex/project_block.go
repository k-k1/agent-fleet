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
	cl      *appClient    // the thread's connection, nil until the first reconnected
	attempt chan struct{} // holds one value while an attempt runs; see slot
	state   blockState
	// answered means the thread's connection confirmed a block since it was made.
	answered bool
	seq      int // grows with every event: a request settles only what was known when it was sent
}

type blockRequest struct {
	cl   *appClient
	seq  int // what was noted when the block was looked up
	done chan struct{}
	err  error // once done is closed
}

// compacted notes a compaction that was seen to complete.
func (d *projectDebt) compacted() { d.note(blockGone) }

// reconnected notes that compactions, and the answer to a request, can have been missed before cl.
// The log decides whatever was known, and a request still waiting to be written elsewhere is void.
func (d *projectDebt) reconnected(cl *appClient) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.cl, d.answered = cl, false
	d.seq++
	d.state = blockUnsure
}

// subscribed notes that compactions are heard from now on. One can have come since the log was read,
// if it was; one that was heard already stays known, and so does a block that this connection
// answered for: an active turn can hold it back from the log.
func (d *projectDebt) subscribed() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.state == blockThere && !d.answered {
		d.seq++
		d.state = blockUnsure
	}
}

// current reports whether cl is still the thread's connection, and up to where the debt is known.
func (d *projectDebt) current(cl *appClient) (seq int, ok bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.seq, d.cl == nil || d.cl == cl
}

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

// given is settle for a block whose request succeeded.
func (d *projectDebt) given(seq int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.seq == seq {
		d.state, d.answered = blockThere, true
	}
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
		block, err := h.blockToSend(ctx, state)
		if err != nil {
			return err
		}
		if block == "" {
			d.settle(seq, blockThere)
			return nil
		}
		r := &blockRequest{cl: cl, seq: seq, done: make(chan struct{})}
		d.inflight = r
		go func() {
			// It ends with the connection at the latest.
			// The lookup answers for the compactions noted before it: the session had the role after
			// them. After a later one it is asked again. Nothing slow may run here, the writer is
			// every session's.
			_, r.err = cl.callIf("thread/inject_items", h.injection(block), 0, func() bool {
				now, ok := d.current(cl)
				return ok && now == seq
			})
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
	if errors.Is(r.err, errNotAdmitted) {
		if _, ok := d.current(cl); !ok {
			return errWriterClosed
		}
		return nil // looked up again
	}
	var refused *rpcError
	switch {
	case r.err == nil:
		d.given(r.seq)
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

// blockToSend is the block the thread lacks, "" when it lacks none.
func (h *threadHandle) blockToSend(ctx context.Context, state blockState) (string, error) {
	if agents.ProjectBlock == nil {
		return "", nil
	}
	block, err := agents.ProjectBlock(h.name)
	if block == "" || err != nil {
		return "", err
	}
	if state == blockUnsure {
		h.mu.Lock()
		tid := h.tid
		h.mu.Unlock()
		if gone, err := blockGoneInLog(ctx, tid); !gone || err != nil {
			return "", err
		}
	}
	return block, nil
}

// injection is the request that puts the block into the thread.
func (h *threadHandle) injection(block string) map[string]any {
	h.mu.Lock()
	tid := h.tid
	h.mu.Unlock()
	// The member's text must not end the wrapper early: the rest would read as a message.
	block = strings.ReplaceAll(block, projectClose, "(/agent_fleet_project_context>")
	return map[string]any{"threadId": tid, "items": []any{map[string]any{
		// As "developer" it would rank above the member's own messages.
		"type": "message", "role": "user",
		"content": []any{map[string]any{"type": "input_text", "text": projectOpen + "\n" + block + "\n" + projectClose}},
	}}}
}

func blockGoneInLog(ctx context.Context, tid string) (bool, error) {
	path := rolloutPath(tid)
	if path == "" {
		if noRollout(tid) {
			return false, nil
		}
		return false, errors.New("the log of the thread could not be found")
	}
	return compactedSinceProject(ctx, path)
}

// compactedSinceProject reports whether the thread's last compaction has no project block after it.
func compactedSinceProject(ctx context.Context, path string) (missing bool, err error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	for r := bufio.NewReader(f); ; {
		if ctx.Err() != nil {
			return false, ctx.Err() // a log can be large, and input waits
		}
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
