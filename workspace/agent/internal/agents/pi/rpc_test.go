package pi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/testguard"
)

func TestMain(m *testing.M) { os.Exit(testguard.Run(m, nil)) }

func rpcTestPeer(t *testing.T, onEvent func(string, json.RawMessage)) (*rpcClient, net.Conn) {
	t.Helper()
	local, peer := net.Pipe()
	if err := peer.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	client := newRPCClient(local, local, onEvent)
	t.Cleanup(client.close)
	t.Cleanup(func() { _ = peer.Close() })
	return client, peer
}

func TestRPCUIResponseReturnsWriteResultAfterTurnCancellation(t *testing.T) {
	client, peer := rpcTestPeer(t, nil)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	written, release := make(chan struct{}), make(chan struct{}, 1)
	defer close(release)
	result := make(chan error, 1)
	go func() {
		result <- client.sendUIResponse(ctx, extensionUIResponse{Type: "extension_ui_response", ID: "approval", Confirmed: true}, func(write func() (bool, error)) error {
			_, err := write()
			close(written)
			<-release
			return err
		})
	}()
	var got extensionUIResponse
	if err := json.NewDecoder(peer).Decode(&got); err != nil || got.ID != "approval" || !got.Confirmed {
		t.Fatalf("answer frame = %+v, %v", got, err)
	}
	<-written
	cancel()
	select {
	case err := <-result:
		t.Fatalf("cancellation raced ahead of the writer: %v", err)
	case <-time.After(40 * time.Millisecond):
	}
	// Release the writer before checking the result. The deferred close
	// also covers any earlier failure while the writer is still waiting.
	release <- struct{}{}
	if err := <-result; err != nil {
		t.Fatalf("answer was written: %v", err)
	}
}

func TestRPCDispatchesSettleBeforeAbortReply(t *testing.T) {
	events := make(chan string, 2)
	client, peer := rpcTestPeer(t, func(kind string, _ json.RawMessage) { events <- kind })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var disposition struct{ Disposition string }
	promptErr := make(chan error, 1)
	message := "fixture prompt"
	go func() {
		promptErr <- client.call(ctx, rpcCommand{Type: "prompt", Message: &message}, &disposition)
	}()
	dec := json.NewDecoder(peer)
	var prompt rpcRequest
	if err := dec.Decode(&prompt); err != nil {
		t.Fatal(err)
	}
	if prompt.Type != "prompt" || prompt.Message == nil || *prompt.Message != message {
		t.Fatalf("prompt request = %+v", prompt)
	}

	abortErr := make(chan error, 1)
	go func() { abortErr <- client.call(ctx, rpcCommand{Type: "abort"}, nil) }()
	var abort rpcRequest
	if err := dec.Decode(&abort); err != nil {
		t.Fatal(err)
	}
	if abort.Type != "abort" || abort.ID == prompt.ID {
		t.Fatalf("abort request = %+v", abort)
	}
	enc := json.NewEncoder(peer)
	if err := enc.Encode(map[string]string{"type": "agent_settled"}); err != nil {
		t.Fatal(err)
	}
	if err := enc.Encode(rpcResponse{Type: "response", ID: abort.ID, Command: "abort", Success: true}); err != nil {
		t.Fatal(err)
	}
	if err := <-abortErr; err != nil {
		t.Fatal(err)
	}
	select {
	case kind := <-events:
		if kind != "agent_settled" {
			t.Fatalf("event before abort reply = %q", kind)
		}
	default:
		t.Fatal("abort replied before the client dispatched agent_settled")
	}
	if err := enc.Encode(rpcResponse{
		Type: "response", ID: prompt.ID, Command: "prompt", Success: true,
		Data: json.RawMessage(`{"disposition":"started"}`),
	}); err != nil {
		t.Fatal(err)
	}
	_ = peer.Close()
	if err := <-promptErr; err != nil || disposition.Disposition != "started" {
		t.Fatalf("prompt reply = %+v, %v", disposition, err)
	}
}

func TestRPCCancelWhilePipeIsBlocked(t *testing.T) {
	client, _ := rpcTestPeer(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := client.call(ctx, rpcCommand{Type: "get_state"}, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("call with blocked stdin = %v", err)
	}
	client.close()
	if err := client.call(context.Background(), rpcCommand{Type: "get_state"}, nil); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("call after close = %v", err)
	}
}

func TestRPCRejectsMalformedFrameWhileCallIsPending(t *testing.T) {
	client, peer := rpcTestPeer(t, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- client.call(ctx, rpcCommand{Type: "get_state"}, nil) }()
	if err := json.NewDecoder(peer).Decode(new(rpcRequest)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(peer, "unexpected stdout\n"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil || !strings.Contains(err.Error(), "invalid pi RPC frame") {
		t.Fatalf("call after malformed frame = %v", err)
	}
}

// A turn that read a few images ends with two events past maxRPCLine; the settle behind them has
// to arrive. Any other frame that large still closes the client.
func TestRPCSkipsOversizedUnreadEvents(t *testing.T) {
	bulk := strings.Repeat("A", maxRPCLine)
	for _, tc := range []struct {
		name, first string
		skipped     bool
	}{
		{"agent_end", `{"type":"agent_end","messages":["` + bulk + `"]}`, true},
		{"turn_end", `{"type":"turn_end","toolResults":["` + bulk + `"]}`, true},
		{"message_end", `{"type":"message_end","message":"` + bulk + `"}`, false},
		{"carriage returns", `{"type":"x"}` + strings.Repeat("\r", maxRPCLine), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var kinds []string
			stream := io.NopCloser(strings.NewReader(tc.first + "\n" + `{"type":"agent_settled"}` + "\n"))
			local, peer := net.Pipe()
			t.Cleanup(func() { _ = peer.Close() })
			client := newRPCClient(local, stream, func(kind string, _ json.RawMessage) { kinds = append(kinds, kind) })
			t.Cleanup(client.close)
			<-client.done
			if tc.skipped && (!slices.Equal(kinds, []string{"agent_settled"}) || !errors.Is(client.err, io.EOF)) {
				t.Fatalf("events = %v, error = %v", kinds, client.err)
			}
			if !tc.skipped && (len(kinds) != 0 || !errors.Is(client.err, bufio.ErrTooLong)) {
				t.Fatalf("events = %v, error = %v", kinds, client.err)
			}
		})
	}
}

func TestRPCAcceptsAFrameAtTheLimit(t *testing.T) {
	frame := `{"type":"x","v":"` + strings.Repeat("A", maxRPCLine-len(`{"type":"x","v":""}`)) + `"}`
	line, err := readRPCLine(bufio.NewReaderSize(strings.NewReader(frame+"\r\n"), 64*1024))
	if err != nil || len(bytes.TrimSpace(line)) != maxRPCLine {
		t.Fatalf("length = %d, error = %v", len(line), err)
	}
}
