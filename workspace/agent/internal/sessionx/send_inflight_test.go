package sessionx

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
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
					early = submitInFlight(slug)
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
			// The dialog check of the last look comes before the keys: a send refused there, or
			// stuck there, is not under way yet.
			checked, sendingAtCheck := 0, false
			prevBlocker := sendBlocker
			t.Cleanup(func() { sendBlocker = prevBlocker })
			sendBlocker = func(n string) string {
				checked++
				sendingAtCheck = sendingAtCheck || submitInFlight(slug)
				return prevBlocker(n)
			}
			if statusSending(t, p.name) {
				t.Fatal("control: sending before the send")
			}
			send(t, p.name)
			if checked > 0 && sendingAtCheck {
				t.Fatalf("sending at a dialog check ahead of the keys (%d checks)", checked)
			}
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
	empty := startupFrame(t, "erased-after-refusal")
	const slug = "copilot-between"
	other := true
	p := newHeldPane(t, slug, func(string) string {
		if other {
			other = false
			beginSend(slug).done()
		}
		return empty
	})
	m, _ := session.ReadMeta(p.name)
	sid := session.UUID(m.Dir, m.Name)
	status.Persist(sid, "idle")
	before := status.ReadSendBaseline(sid)
	if rec := postInput(t, p.name, `{"keys":["Enter"]}`); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if st, _ := status.Read(sid); st.Rev == before.Rev {
		t.Fatalf("no working written: %+v", st)
	}
}

// A CLI slow to take its input shows an empty box over text it already has, so after keys that no
// Enter ended the box is not believed, however long ago they went in.
func TestEnterAfterUnsentKeysCounts(t *testing.T) {
	for i, body := range []string{`{"seq":[{"t":"draft"}]}`, `{"keys":["Up"]}`} {
		t.Run(body, func(t *testing.T) {
			empty := startupFrame(t, "erased-after-refusal")
			p := newHeldPane(t, fmt.Sprintf("copilot-unsent-%d", i), func(string) string { return empty })
			m, _ := session.ReadMeta(p.name)
			sid := session.UUID(m.Dir, m.Name)
			status.Persist(sid, "idle")
			if rec := postInput(t, p.name, body); rec.Code != http.StatusOK {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			before := status.ReadSendBaseline(sid)
			if rec := postInput(t, p.name, `{"keys":["Enter"]}`); rec.Code != http.StatusOK {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			if st, _ := status.Read(sid); st.Rev == before.Rev {
				t.Fatalf("no working written: %+v", st)
			}
			// That Enter took what was in the box: the next one on an empty box counts for nothing.
			status.Persist(sid, "idle")
			before = status.ReadSendBaseline(sid)
			if rec := postInput(t, p.name, `{"keys":["Enter"]}`); rec.Code != http.StatusOK {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			if st, _ := status.Read(sid); st.Rev != before.Rev {
				t.Fatalf("working written again: %+v", st)
			}
		})
	}
}

// sendingDuring posts body and reports whether a send was told as under way at any point of it.
func sendingDuring(t *testing.T, name, body string) bool {
	t.Helper()
	done, seen := make(chan struct{}), make(chan bool, 1)
	go func() {
		sending := false
		for {
			select {
			case <-done:
				seen <- sending
				return
			default:
				sending = sending || submitInFlight(name)
				time.Sleep(time.Millisecond)
			}
		}
	}()
	rec := postInput(t, name, body)
	close(done)
	if rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	return <-seen
}

// Only keys that can start a turn put the answer read off.
func TestOnlySubmittingKeysCountAsSending(t *testing.T) {
	empty := startupFrame(t, "erased-after-refusal")
	p := newHeldPane(t, "copilot-tab", func(string) string { return empty })
	if sendingDuring(t, p.name, `{"keys":["Tab","Tab","Tab"]}`) {
		t.Fatal("a batch with no Enter read as a send under way")
	}
	if !sendingDuring(t, p.name, `{"seq":[{"t":"a follow-up"},{"k":"Tab"},{"k":"Enter"}]}`) {
		t.Fatal("control: a batch with an Enter was not told as under way")
	}
}

// The keys ahead of the Enter start nothing: a send that fails at one of them must not have put
// the answer read off.
func TestSendingStartsAtTheEnterOfABatch(t *testing.T) {
	for i, body := range []string{`{"keys":["Tab","Enter","Tab"]}`, `{"seq":[{"k":"Tab"},{"k":"Enter"},{"k":"Tab"}]}`} {
		t.Run(body, func(t *testing.T) {
			empty := startupFrame(t, "erased-after-refusal")
			p := newHeldPane(t, fmt.Sprintf("copilot-batch-%d", i), func(string) string { return empty })
			prev := keyGapPause
			t.Cleanup(func() { keyGapPause = prev })
			var told []bool // at the pause before the Enter, and after it
			keyGapPause = func(d time.Duration) {
				told = append(told, submitInFlight(p.name))
				prev(d)
			}
			if rec := postInput(t, p.name, body); rec.Code != http.StatusOK {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			if !slices.Equal(told, []bool{false, true}) {
				t.Fatalf("sending at the pauses = %v, want it from the Enter on", told)
			}
			if submitInFlight(p.name) {
				t.Fatal("still sending after the send returned")
			}
		})
	}
}

// A slash command starts no turn and writes no working, so it puts no answer off either.
func TestASlashCommandIsNotToldAsSending(t *testing.T) {
	empty, running := startupFrame(t, "erased-after-refusal"), startupFrame(t, "taken-after-refusal")
	p := newHeldPane(t, "copilot-slash", func(keys string) string {
		if strings.Contains(keys, keyEnter) {
			return running
		}
		return empty
	})
	prevPause := submitPause
	t.Cleanup(func() { submitPause = prevPause })
	paused, told := 0, false
	submitPause = func(d time.Duration) {
		paused++
		told = told || submitInFlight(p.name)
		prevPause(d)
	}
	if rec := postInput(t, p.name, `{"prompt":"/model"}`); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if paused == 0 || told {
		t.Fatalf("pauses=%d sending=%v", paused, told)
	}
}

// A send that typed its text and could not press Enter leaves it in the box, drawn or not.
func TestEnterAfterAFailedSendCounts(t *testing.T) {
	empty := startupFrame(t, "erased-after-refusal")
	p := newHeldPane(t, "copilot-failed-send", func(string) string { return empty })
	m, _ := session.ReadMeta(p.name)
	sid := session.UUID(m.Dir, m.Name)
	prevBlocker := enterBlocker
	t.Cleanup(func() { enterBlocker = prevBlocker })
	enterBlocker = func(string, string) string { return "question" } // a dialog opens before the Enter
	if rec := postInput(t, p.name, `{"prompt":"a follow-up"}`); rec.Code == http.StatusOK {
		t.Fatalf("control: the send went through: %s", rec.Body)
	}
	enterBlocker = prevBlocker
	status.Persist(sid, "idle")
	before := status.ReadSendBaseline(sid)
	if rec := postInput(t, p.name, `{"keys":["Enter"]}`); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if st, _ := status.Read(sid); st.Rev == before.Rev {
		t.Fatalf("no working written: %+v", st)
	}
}

// A send's Enter takes what was in the box before it, not what another send typed meanwhile.
func TestASendDoesNotClearWhatALaterOneLeft(t *testing.T) {
	const name = "two-sends"
	t.Cleanup(func() { forgetSends(name) })
	a := beginSend(name)
	noteUnsent(name)
	b := beginSend(name)
	noteUnsent(name)
	a.submitted()
	a.done()
	b.submitted() // overlapped a send that may have typed after it
	b.done()
	c := beginSend(name)
	if c.boxTrusted() {
		t.Fatal("the box was believed after two sends that overlapped")
	}
	c.submitted()
	c.done()
	d := beginSend(name)
	defer d.done()
	if !d.boxTrusted() {
		t.Fatal("a send on its own did not clear the box")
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
		// What a stop leaves: its prompt can come back into a box that still shows empty.
		{"no record", "erased-after-refusal", `{"keys":["Enter"]}`, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			frame := startupFrame(t, tc.frame)
			p := newHeldPane(t, fmt.Sprintf("copilot-enter-%d", i), func(string) string { return frame })
			m, _ := session.ReadMeta(p.name)
			sid := session.UUID(m.Dir, m.Name)
			if status.Persist(sid, tc.state); tc.state == "" {
				status.Remove(sid)
			}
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
