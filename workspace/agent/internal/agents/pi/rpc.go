// Package pi contains the local runtime contracts for the pi Managed driver.
package pi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

const maxRPCLine = 16 << 20

// Pi repeats a whole turn's messages, tool results included, in these two events, so a turn that
// read a few images puts them past maxRPCLine. Nothing here reads either one.
var unreadBulkEvents = []string{`{"type":"agent_end",`, `{"type":"turn_end",`}

type rpcCommand struct {
	Type    string  `json:"type"`
	Message *string `json:"message,omitempty"`
}

type rpcRequest struct {
	ID string `json:"id"`
	rpcCommand
}

type rpcResponse struct {
	Type    string          `json:"type"`
	ID      string          `json:"id"`
	Command string          `json:"command"`
	Success bool            `json:"success"`
	Error   string          `json:"error"`
	Data    json.RawMessage `json:"data"`
}

type rpcRefusal struct{ command, detail string }

func (e *rpcRefusal) Error() string { return fmt.Sprintf("pi RPC %s: %s", e.command, e.detail) }

type rpcWrite struct {
	ctx     context.Context
	request any
	guard   func(func() (bool, error)) error
	failed  chan error
	oneWay  *atomic.Uint32
}

const (
	rpcUIQueued uint32 = iota
	rpcUIWriting
	rpcUICancelled
)

// rpcClient speaks pi's stdio JSONL protocol. In particular, pi emits
// agent_settled before it replies to abort, so the reader must consume events
// while a caller is waiting for its reply.
type rpcClient struct {
	stdin  io.WriteCloser
	stdout io.ReadCloser
	writes chan rpcWrite
	done   chan struct{}

	mu      sync.Mutex
	nextID  uint64
	pending map[string]chan rpcResponse
	err     error
}

// newRPCClient takes ownership of both pipes. onEvent runs in wire order on
// the reader and must return promptly without calling back into the client.
func newRPCClient(stdin io.WriteCloser, stdout io.ReadCloser, onEvent func(string, json.RawMessage)) *rpcClient {
	c := &rpcClient{
		stdin:   stdin,
		stdout:  stdout,
		writes:  make(chan rpcWrite),
		done:    make(chan struct{}),
		pending: make(map[string]chan rpcResponse),
	}
	go c.readLoop(onEvent)
	go c.writeLoop()
	return c
}

func (c *rpcClient) call(ctx context.Context, command rpcCommand, dst any) error {
	return c.callGuarded(ctx, ctx, command, dst, nil)
}

// Pi does not acknowledge an extension UI response. Preserve its interaction
// ID and wait for the pipe write rather than a reply that never arrives.
func (c *rpcClient) sendUIResponse(ctx context.Context, frame extensionUIResponse, guard func(func() (bool, error)) error) error {
	result := make(chan error, 1)
	state := &atomic.Uint32{}
	select {
	case c.writes <- rpcWrite{ctx: ctx, request: frame, guard: guard, failed: result, oneWay: state}:
	case <-c.done:
		return c.err
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case err := <-result:
		return err
	case <-c.done:
		if state.CompareAndSwap(rpcUIQueued, rpcUICancelled) {
			return c.err
		}
	case <-ctx.Done():
		if state.CompareAndSwap(rpcUIQueued, rpcUICancelled) {
			return ctx.Err()
		}
	}
	// The bounded pipe write started. Cancellation can follow from the
	// answer itself settling the turn, so return the writer's result.
	return <-result
}

func (c *rpcClient) callGuarded(ctx, writeCtx context.Context, command rpcCommand, dst any, guard func(func() (bool, error)) error) error {
	if err := writeCtx.Err(); err != nil {
		return err
	}
	reply := make(chan rpcResponse, 1)
	c.mu.Lock()
	if c.err != nil {
		err := c.err
		c.mu.Unlock()
		return err
	}
	c.nextID++
	id := strconv.FormatUint(c.nextID, 10)
	c.pending[id] = reply
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()

	failed := make(chan error, 1)
	select {
	case c.writes <- rpcWrite{ctx: writeCtx, request: rpcRequest{ID: id, rpcCommand: command}, guard: guard, failed: failed}:
	case <-writeCtx.Done():
		return writeCtx.Err()
	case <-c.done:
		return c.err
	}

	select {
	case res := <-reply:
		return res.decode(command.Type, dst)
	case err := <-failed:
		return err
	case <-ctx.Done():
		return ctx.Err()
	case <-c.done:
		// A child can write its last reply and immediately close stdout.
		select {
		case res := <-reply:
			return res.decode(command.Type, dst)
		default:
			return c.err
		}
	}
}

func (r rpcResponse) decode(command string, dst any) error {
	if r.Command != command {
		return fmt.Errorf("pi RPC response does not match %s", command)
	}
	if !r.Success {
		return &rpcRefusal{command, r.Error}
	}
	if dst != nil {
		if err := json.Unmarshal(r.Data, dst); err != nil {
			return fmt.Errorf("decode pi RPC %s response: %w", command, err)
		}
	}
	return nil
}

func (c *rpcClient) readLoop(onEvent func(string, json.RawMessage)) {
	reader := bufio.NewReaderSize(c.stdout, 64*1024)
	for {
		raw, err := readRPCLine(reader)
		if err == io.EOF {
			c.closeWithError(io.EOF)
			return
		}
		if err != nil {
			c.closeWithError(fmt.Errorf("read pi RPC: %w", err))
			return
		}
		line := bytes.TrimSpace(raw)
		if len(line) == 0 {
			continue
		}
		var res rpcResponse
		if err := json.Unmarshal(line, &res); err != nil || res.Type == "" {
			c.closeWithError(fmt.Errorf("invalid pi RPC frame"))
			return
		}
		if res.Type != "response" {
			if onEvent != nil {
				onEvent(res.Type, bytes.Clone(line))
			}
			continue
		}
		c.mu.Lock()
		if reply := c.pending[res.ID]; reply != nil {
			delete(c.pending, res.ID)
			reply <- res
		}
		c.mu.Unlock()
	}
}

// readRPCLine returns the next frame, or bufio.ErrTooLong for one over maxRPCLine. An oversized
// frame of unreadBulkEvents is consumed without being kept, and the frame after it is returned.
func readRPCLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	skipping := false
	for {
		chunk, err := r.ReadSlice('\n')
		if !skipping {
			line = append(line, chunk...)
			// Only the delimiter is free: one LF and the CR before it, which may arrive first.
			if len(bytes.TrimSuffix(bytes.TrimSuffix(line, []byte("\n")), []byte("\r"))) > maxRPCLine {
				if !slices.ContainsFunc(unreadBulkEvents, func(prefix string) bool {
					return bytes.HasPrefix(line, []byte(prefix))
				}) {
					return nil, bufio.ErrTooLong
				}
				line, skipping = nil, true
			}
		}
		switch {
		case err == bufio.ErrBufferFull:
		case err == nil && skipping:
			skipping = false
		case err == nil, err == io.EOF && len(line) > 0:
			return line, nil
		default:
			return nil, err
		}
	}
}

// A stopped reader or a cancelled call can leave the writer waiting on the
// pipe. It runs separately, so each caller still observes its own context.
func (c *rpcClient) writeLoop() {
	enc := json.NewEncoder(c.stdin)
	for {
		select {
		case <-c.done:
			return
		case w := <-c.writes:
			write := func() (bool, error) {
				if err := w.ctx.Err(); err != nil {
					return false, err
				}
				if w.guard != nil || w.oneWay != nil {
					// A provider key update must be able to take the shared
					// lock even if Pi stops reading its input pipe.
					pipe, ok := c.stdin.(interface{ SetWriteDeadline(time.Time) error })
					if !ok {
						return false, fmt.Errorf("pi input pipe does not support a write deadline")
					}
					deadline := time.Now().Add(2 * time.Second)
					if limit, ok := w.ctx.Deadline(); ok && limit.Before(deadline) {
						deadline = limit
					}
					if err := pipe.SetWriteDeadline(deadline); err != nil {
						return false, err
					}
					defer pipe.SetWriteDeadline(time.Time{})
				}
				if w.oneWay != nil && !w.oneWay.CompareAndSwap(rpcUIQueued, rpcUIWriting) {
					return false, io.ErrClosedPipe
				}
				if err := enc.Encode(w.request); err != nil {
					return true, fmt.Errorf("write pi RPC: %w", err)
				}
				return true, nil
			}
			if w.guard != nil {
				if err := w.guard(write); err != nil || w.oneWay != nil {
					w.failed <- err
				}
			} else {
				attempted, err := write()
				if w.oneWay != nil {
					w.failed <- err
				}
				if attempted && err != nil {
					c.closeWithError(err)
					return
				}
			}
		}
	}
}

func (c *rpcClient) close() {
	c.closeWithError(io.ErrClosedPipe)
}

func (c *rpcClient) closeWithError(err error) {
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return
	}
	c.err = err
	close(c.done)
	c.mu.Unlock()
	_ = c.stdin.Close()
	_ = c.stdout.Close()
}
