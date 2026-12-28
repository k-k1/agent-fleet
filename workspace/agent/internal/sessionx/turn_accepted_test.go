package sessionx

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fleetgraph"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// A retry after a lost response must not reach the driver, nor mark the session working: its
// ledger would refuse to run the input, and no turn would clear the mark.
func TestTurnRetryOfAnAcceptedInputIsAnsweredOnly(t *testing.T) {
	for _, op := range []string{"start", "steer"} {
		t.Run(op, func(t *testing.T) {
			name := "retry_" + op
			h, m := useOriginFake(t, name)
			t.Cleanup(func() { acceptedTurns.Forget(name) })
			body := `{"op":"` + op + `","prompt":"go","clientMessageID":"msg_console_1"}`
			if rec := postTurn(t, name, body); rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			h.next(t)
			sid := session.UUID(m.Dir, name)
			status.Persist(sid, "idle")
			if rec := postTurn(t, name, body); rec.Code != http.StatusOK {
				t.Fatalf("retry status = %d, body = %s", rec.Code, rec.Body.String())
			}
			if len(h.got) != 0 {
				t.Fatalf("the retry reached the driver: %+v", <-h.got)
			}
			if st, _ := status.Read(sid); st.State != "idle" {
				t.Fatalf("the retry left the session %q", st.State)
			}
			// Another id is another input.
			postTurn(t, name, `{"op":"`+op+`","prompt":"go","clientMessageID":"msg_console_2"}`)
			h.next(t)
		})
	}
}

func TestFirstInstructionTurnCarriesAttachments(t *testing.T) {
	const name = "first_instr"
	for _, tc := range []struct{ label, prompt string }{{"with text", "look"}, {"files only", ""}} {
		t.Run(tc.label, func(t *testing.T) {
			h, _ := useOriginFake(t, name)
			rec := postTurn(t, name, `{"op":"start","prompt":"`+tc.prompt+`","attachments":["/p/a.png"],"first_instruction":true}`)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
			}
			in := h.next(t)
			if in.Prompt != tc.prompt || !slices.Equal(in.Attachments, []string{"/p/a.png"}) ||
				in.Origin != (agents.Origin{Kind: agents.OriginMember}) {
				t.Fatalf("input = %+v", in)
			}
		})
	}
	// The delivery is /input's, which records the member's instruction in the session graph.
	instructed := func() (n int) {
		page, err := fleetgraph.BuildPage(0, time.Now().Add(time.Hour).UnixMilli())
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range page.Activity {
			if b, _ := json.Marshal(a); strings.Contains(string(b), "graph check") {
				n++
			}
		}
		return n
	}
	useOriginFake(t, name)
	postTurn(t, name, `{"op":"start","prompt":"graph check"}`)
	if n := instructed(); n != 0 {
		t.Fatalf("a plain start recorded %d instructions", n)
	}
	postTurn(t, name, `{"op":"start","prompt":"graph check","first_instruction":true}`)
	WaitInputMirrors()
	if n := instructed(); n != 1 {
		t.Fatalf("a first instruction recorded %d instructions", n)
	}
	// /input's path keeps its own rule: nothing to send is refused.
	useOriginFake(t, name)
	if rec := postTurn(t, name, `{"op":"start","prompt":" ","first_instruction":true}`); rec.Code != http.StatusBadRequest {
		t.Fatalf("empty first instruction: status = %d", rec.Code)
	}
}

// A resend of an input that was taken out of the queue must not be answered as accepted: nothing
// will run it, and the sender would wait for good.
func TestTurnRetryOfAWithdrawnInputIsRefused(t *testing.T) {
	for _, accepted := range []bool{true, false} {
		for _, op := range []string{"start", "steer"} {
			t.Run(fmt.Sprintf("%s accepted=%t", op, accepted), func(t *testing.T) {
				name := fmt.Sprintf("withdrawn_%s_%t", op, accepted)
				h, m := useOriginFake(t, name)
				t.Cleanup(func() {
					acceptedTurns.Forget(name)
					agents.Withdrawn.Forget(name)
				})
				body := `{"op":"` + op + `","prompt":"go","clientMessageID":"msg_console_1"}`
				if accepted {
					postTurn(t, name, body)
					h.next(t)
				}
				sid := session.UUID(m.Dir, name)
				status.Persist(sid, "idle")
				agents.Withdrawn.Add(name, "msg_console_1")
				rec := postTurn(t, name, body)
				if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"input_withdrawn"`) {
					t.Fatalf("status = %d, body = %s, want 409 input_withdrawn", rec.Code, rec.Body.String())
				}
				if len(h.got) != 0 {
					t.Fatalf("the retry reached the driver: %+v", <-h.got)
				}
				if st, _ := status.Read(sid); st.State != "idle" {
					t.Fatalf("the retry left the session %q", st.State)
				}
				// What the member sends again goes out under a new id.
				postTurn(t, name, `{"op":"`+op+`","prompt":"go","clientMessageID":"msg_console_2"}`)
				h.next(t)
			})
		}
	}
}

// Another tab removes the input while the resend is still resuming the runtime or sending.
func TestTurnWithdrawnWhileBeingSentIsRefused(t *testing.T) {
	const name = "withdrawn_midway"
	h, m := useOriginFake(t, name)
	t.Cleanup(func() {
		acceptedTurns.Forget(name)
		agents.Withdrawn.Forget(name)
	})
	sid := session.UUID(m.Dir, name)
	status.Persist(sid, "idle")
	h.onSend = func() { agents.Withdrawn.Add(name, "msg_console_1") }
	rec := postTurn(t, name, `{"op":"start","prompt":"go","clientMessageID":"msg_console_1"}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), `"input_withdrawn"`) {
		t.Fatalf("status = %d, body = %s, want 409 input_withdrawn", rec.Code, rec.Body.String())
	}
	h.next(t)
	if st, _ := status.Read(sid); st.State != "idle" {
		t.Fatalf("a withdrawn input left the session %q", st.State)
	}
}
