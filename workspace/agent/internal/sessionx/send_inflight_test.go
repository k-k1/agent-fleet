package sessionx

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

// statusSending is the "sending" of GET /sessions/{name}/status.
func statusSending(t *testing.T, name string) bool {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/sessions/"+name+"/status", nil)
	req.SetPathValue("name", name)
	rec := httptest.NewRecorder()
	HandleSessionStatus(rec, req)
	var body struct {
		Sending bool `json:"sending"`
	}
	if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &body) != nil {
		t.Fatalf("status: %d %s", rec.Code, rec.Body)
	}
	return body.Sending
}

// Between its Enter and its turn start a typed send is told on the status read, which is all that
// keeps the Control Plane from taking that input's answer for the turn before it.
func TestStatusSaysATypedSendIsUnderWay(t *testing.T) {
	for name, send := range map[string]func(t *testing.T, pane string){
		"input": func(t *testing.T, name string) {
			if rec := postInput(t, name, `{"prompt":"a follow-up"}`); rec.Code != http.StatusOK {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
		},
		"injected": func(t *testing.T, name string) {
			if err := injectSessionPrompt(name, "a follow-up", agents.Origin{}); err != nil {
				t.Fatal(err)
			}
		},
		"initial": func(t *testing.T, name string) { typeInitialPromptInPlace(name, "a follow-up", 0) },
		"armed notice": func(t *testing.T, name string) {
			if err := injectArmedNotice(name, "a follow-up", func() {}); err != nil {
				t.Fatal(err)
			}
		},
		"live notice": func(t *testing.T, name string) {
			if err := injectLiveSessionPrompt(name, "a follow-up", agents.Origin{Kind: agents.OriginNotice}); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			empty, running := startupFrame(t, "erased-after-refusal"), startupFrame(t, "taken-after-refusal")
			looks, early := 0, false
			slug := "copilot-sending-" + strings.ReplaceAll(name, " ", "-")
			p := newHeldPane(t, slug, func(keys string) string {
				// The first look at the pane, a boot wait or the input box, comes before any key.
				if looks++; looks == 1 {
					early = sendInFlight(slug)
				}
				if strings.Contains(keys, keyEnter) {
					return running
				}
				return empty
			})
			prevPause, prevNudge := submitPause, initialNudgePause
			t.Cleanup(func() { submitPause, initialNudgePause = prevPause, prevNudge })
			initialNudgePause = func() {}
			during := 0
			submitPause = func(d time.Duration) {
				if statusSending(t, p.name) {
					during++
				}
				prevPause(d)
			}
			if statusSending(t, p.name) {
				t.Fatal("control: sending before the send")
			}
			send(t, p.name)
			if looks == 0 || early {
				t.Fatalf("looks=%d sending at the first one=%v: a send counts only from its keys", looks, early)
			}
			if during == 0 {
				t.Fatal("no send told between the text and the Enter")
			}
			if statusSending(t, p.name) {
				t.Fatal("still sending after the send returned")
			}
		})
	}
}

// Another send between the look at the box and the Enter can have put its text there, which the
// Enter then submits: the mark is written.
func TestEnterCountsWhenAnotherSendComesBetween(t *testing.T) {
	for i, tc := range []struct {
		name   string
		before bool // the other send ended just before this one, or runs during its look
	}{
		{"during the look", false},
		{"just before", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			empty := startupFrame(t, "erased-after-refusal")
			slug := fmt.Sprintf("copilot-between-%d", i)
			other := !tc.before
			p := newHeldPane(t, slug, func(string) string {
				if other {
					other = false
					beginSend(slug)()
				}
				return empty
			})
			m, _ := session.ReadMeta(p.name)
			sid := session.UUID(m.Dir, m.Name)
			status.Persist(sid, "idle")
			before := status.ReadSendBaseline(sid)
			if tc.before {
				beginSend(slug)()
			}
			if rec := postInput(t, p.name, `{"keys":["Enter"]}`); rec.Code != http.StatusOK {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			if st, _ := status.Read(sid); st.Rev == before.Rev {
				t.Fatalf("no working written: %+v", st)
			}
		})
	}
}

// An Enter on an empty composer submits nothing, so it writes no working: over an idle record that
// write is a turn start, and a queue run's unread answer would be kept as unknown.
func TestEnterOnAnEmptyComposerStartsNoTurn(t *testing.T) {
	for i, tc := range []struct {
		name, frame, body, state string
		writes                   bool
	}{
		{"empty", "erased-after-refusal", `{"keys":["Enter"]}`, "idle", false},
		{"empty, as a sequence", "erased-after-refusal", `{"seq":[{"k":"Enter"}]}`, "idle", false},
		{"a draft", "held", `{"keys":["Enter"]}`, "idle", true},
		{"a key before it can fill the box", "erased-after-refusal", `{"keys":["Up","Enter"]}`, "idle", true},
		{"text before it", "erased-after-refusal", `{"seq":[{"t":"x"},{"k":"Enter"}]}`, "idle", true},
		{"a dialog on record", "erased-after-refusal", `{"keys":["Enter"]}`, "question", true},
		{"two of them", "erased-after-refusal", `{"keys":["Enter","Enter"]}`, "idle", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frame := startupFrame(t, tc.frame)
			p := newHeldPane(t, fmt.Sprintf("copilot-enter-%d", i), func(string) string { return frame })
			m, _ := session.ReadMeta(p.name)
			sid := session.UUID(m.Dir, m.Name)
			status.Persist(sid, tc.state)
			before, start := status.ReadSendBaseline(sid), status.LastTurnStart(sid)
			if rec := postInput(t, p.name, tc.body); rec.Code != http.StatusOK {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			if !strings.Contains(p.keys(), keyEnter) {
				t.Fatal("control: no Enter reached the pane")
			}
			st, _ := status.Read(sid)
			if wrote := st.Rev != before.Rev; wrote != tc.writes {
				t.Fatalf("wrote=%v (%+v), want %v", wrote, st, tc.writes)
			}
			if !tc.writes && status.LastTurnStart(sid) != start {
				t.Fatalf("turn start moved from %q to %q", start, status.LastTurnStart(sid))
			}
		})
	}
}
