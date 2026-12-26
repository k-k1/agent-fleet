package sessionx

import (
	"encoding/json"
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
			t.Cleanup(func() { delete(acceptedTurns.byName, name) })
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

func TestAcceptedTurnIDsAreBounded(t *testing.T) {
	const name = "bounded"
	t.Cleanup(func() { delete(acceptedTurns.byName, name) })
	for i := range acceptedTurnIDs + 1 {
		acceptedTurns.add(name, string(rune('A'+i)))
	}
	if acceptedTurns.has(name, "A") || !acceptedTurns.has(name, "B") || acceptedTurns.has(name, "") {
		t.Fatal("the oldest id should be the only one dropped")
	}
}
