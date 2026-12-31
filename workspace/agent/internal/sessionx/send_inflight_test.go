package sessionx

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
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
			if err := injectArmedNotice(name, "a follow-up", func() {}, time.Now()); err != nil {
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

// Text another send types between the look at the box and the Enter would be submitted by it, with
// no send told as under way (statusSending) and no turn start: it goes in after the Enter.
func TestASendWaitsForALoneEnter(t *testing.T) {
	prevWait := loneEnterWait
	t.Cleanup(func() { loneEnterWait = prevWait })
	loneEnterWait = time.Minute // the look below is a slow one
	for i, body := range []string{`{"seq":[{"t":"text"}]}`, `{"keys":["Up"]}`, `{"prompt":"text"}`} {
		t.Run(body, func(t *testing.T) {
			empty, running := startupFrame(t, "erased-after-refusal"), startupFrame(t, "taken-after-refusal")
			slug := fmt.Sprintf("copilot-lone-%d", i)
			var looked atomic.Bool // not a sync.Once: the other send looks at the pane too
			var other sync.WaitGroup
			var code atomic.Int64
			var p *heldPane
			p = newHeldPane(t, slug, func(keys string) string {
				if looked.CompareAndSwap(false, true) {
					other.Go(func() { code.Store(int64(postInput(t, slug, body).Code)) })
					// Long enough for keys that do not wait to be in.
					for until := time.Now().Add(1500 * time.Millisecond); time.Now().Before(until); time.Sleep(20 * time.Millisecond) {
						if b, _ := os.ReadFile(p.got); len(b) > 0 {
							break
						}
					}
				}
				if strings.Count(keys, keyEnter) > 1 {
					return running // the prompt's own Enter
				}
				return empty
			})
			m, _ := session.ReadMeta(p.name)
			sid := session.UUID(m.Dir, m.Name)
			status.Persist(sid, "idle")
			rec := postInput(t, p.name, `{"keys":["Enter"]}`)
			other.Wait()
			if rec.Code != http.StatusOK || code.Load() != http.StatusOK {
				t.Fatalf("Enter: %d, the other send: %d", rec.Code, code.Load())
			}
			if keys := p.keys(); !strings.HasPrefix(keys, keyEnter) || len(keys) <= len(keyEnter) {
				t.Fatalf("the pane read %q, want the lone Enter first and the other send after it", keys)
			}
		})
	}
}

// A prompt send that is still looking at the pane has typed nothing, and may never: an Enter into an
// empty box meanwhile is no turn start.
func TestAnEmptyEnterBesideASendThatOnlyLooks(t *testing.T) {
	empty, running := startupFrame(t, "erased-after-refusal"), startupFrame(t, "taken-after-refusal")
	p := newHeldPane(t, "copilot-looking", func(keys string) string {
		if strings.Count(keys, keyEnter) > 1 {
			return running // the prompt's own Enter
		}
		return empty
	})
	m, _ := session.ReadMeta(p.name)
	sid := session.UUID(m.Dir, m.Name)
	status.Persist(sid, "idle")
	before := status.ReadSendBaseline(sid)
	prevBlocker := sendBlocker
	t.Cleanup(func() { sendBlocker = prevBlocker })
	looks := 0
	sendBlocker = func(n string) string {
		if looks++; looks == 1 {
			if rec := postInput(t, p.name, `{"keys":["Enter"]}`); rec.Code != http.StatusOK {
				t.Errorf("Enter: %d %s", rec.Code, rec.Body)
			}
			if st, _ := status.Read(sid); st.Rev != before.Rev {
				t.Errorf("working written for an Enter that submitted nothing: %+v", st)
			}
		}
		return prevBlocker(n)
	}
	if rec := postInput(t, p.name, `{"prompt":"a follow-up"}`); rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if looks == 0 {
		t.Fatal("control: the send never looked")
	}
	if st, _ := status.Read(sid); st.Rev == before.Rev {
		t.Fatal("control: the prompt recorded no turn start")
	}
}

// A send does not wait for a stuck Enter forever, and that Enter then counts: what it submits is
// not known any more.
func TestEnterCountsWhenAnotherSendComesBetween(t *testing.T) {
	prevWait := loneEnterWait
	t.Cleanup(func() { loneEnterWait = prevWait })
	loneEnterWait = 50 * time.Millisecond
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

// Whatever the look at the box finds, the claim on it ends with the send.
func TestALoneEnterLetsGoOfTheBox(t *testing.T) {
	for i, frame := range []string{"erased-after-refusal", "held"} {
		t.Run(frame, func(t *testing.T) {
			screen := startupFrame(t, frame)
			p := newHeldPane(t, fmt.Sprintf("copilot-claim-%d", i), func(string) string { return screen })
			m, _ := session.ReadMeta(p.name)
			status.Persist(session.UUID(m.Dir, m.Name), "idle")
			if rec := postInput(t, p.name, `{"keys":["Enter"]}`); rec.Code != http.StatusOK {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			next := beginSend(p.name)
			defer next.done()
			if !next.claimBox() {
				t.Fatal("the box is still claimed, or an Enter that went left it unsent")
			}
		})
	}
}

// An Enter that went out before a later key of its batch failed can have started a turn, so the
// start is recorded; keys that failed ahead of the Enter started nothing.
func TestABatchThatFailsAfterItsEnterCounts(t *testing.T) {
	for i, tc := range []struct {
		body   string
		writes bool
	}{
		{`{"keys":["Enter","Tab"]}`, true},
		{`{"seq":[{"k":"Enter"},{"t":"x"}]}`, true},
		{`{"keys":["Tab","Enter"]}`, false},
		{`{"seq":[{"t":"x"},{"k":"Enter"}]}`, false},
	} {
		t.Run(tc.body, func(t *testing.T) {
			empty := startupFrame(t, "erased-after-refusal")
			p := newHeldPane(t, fmt.Sprintf("copilot-partial-%d", i), func(string) string { return empty })
			m, _ := session.ReadMeta(p.name)
			sid := session.UUID(m.Dir, m.Name)
			status.Persist(sid, "idle")
			before := status.ReadSendBaseline(sid)
			prev := keyGapPause
			t.Cleanup(func() { keyGapPause = prev })
			keyGapPause = func(time.Duration) { // tmux takes no key after the first
				if err := tmuxx.Run("kill-session", "-t", session.ExactTarget(session.TmuxName(p.name))); err != nil {
					t.Error(err)
				}
			}
			if rec := postInput(t, p.name, tc.body); rec.Code != http.StatusInternalServerError {
				t.Fatalf("control: the batch did not fail: %d %s", rec.Code, rec.Body)
			}
			st, _ := status.Read(sid)
			if wrote := st.Rev != before.Rev; wrote != tc.writes {
				t.Fatalf("wrote=%v (%+v), want %v", wrote, st, tc.writes)
			}
			if submitInFlight(p.name) {
				t.Fatal("still sending after the send failed")
			}
		})
	}
}

// A line break in literal text can submit as an Enter does, with no turn start: nothing is typed.
func TestSeqTextRefusesLineBreaks(t *testing.T) {
	empty := startupFrame(t, "erased-after-refusal")
	p := newHeldPane(t, "copilot-linebreak", func(string) string { return empty })
	for _, text := range []string{`a\nb`, `a\r`, `\r\n`} {
		rec := postInput(t, p.name, `{"seq":[{"k":"Down"},{"t":"`+text+`"},{"k":"Enter"}]}`)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "bad_seq") {
			t.Fatalf("%q: %d %s", text, rec.Code, rec.Body)
		}
	}
	if keys := p.keys(); keys != "" {
		t.Fatalf("a refused batch typed %q", keys)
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
	if c.claimBox() {
		t.Fatal("the box was believed after two sends that overlapped")
	}
	c.submitted()
	c.done()
	d := beginSend(name)
	defer d.done()
	if !d.claimBox() {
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

// A slash command typed behind a draft goes in as one prompt with it, so it is told as under way and
// records a turn start. In doubt it stays a command, which starts no turn.
func TestASlashCommandBehindADraftIsAPrompt(t *testing.T) {
	const drafted = "reply with OK only" // the draft of the "held" frame
	for i, tc := range []struct {
		name, frame, draft string
		inject, starts     bool
	}{
		{name: "a draft", frame: "held", draft: drafted, starts: true},
		{name: "a draft, injected", frame: "held", draft: drafted, inject: true, starts: true},
		{name: "a draft that is not ASCII", frame: "held", draft: "これを直して", starts: true},
		{name: "an empty box", frame: "erased-after-refusal"},
		{name: "an empty box, injected", frame: "erased-after-refusal", inject: true},
		{name: "the start of a command", frame: "held", draft: "/help"},
		{name: "a shell line", frame: "held", draft: "!ls"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, running := startupFrame(t, tc.frame), startupFrame(t, "taken-after-refusal")
			if tc.draft != "" {
				if !strings.Contains(before, drafted) {
					t.Fatal("control: the frame holds no draft")
				}
				before = strings.Replace(before, drafted, tc.draft, 1)
			}
			p := newHeldPane(t, fmt.Sprintf("copilot-behind-draft-%d", i), func(keys string) string {
				if strings.Contains(keys, keyEnter) {
					return running
				}
				return before
			})
			// The held frames read the same until the pane has read the Enter, which a busy host
			// delays past newHeldPane's short bound. The watch answers as soon as it has.
			enterObserve = time.Minute
			m, _ := session.ReadMeta(p.name)
			sid := session.UUID(m.Dir, m.Name)
			status.Persist(sid, "idle")
			start := status.LastTurnStart(sid)
			prevPause := submitPause
			t.Cleanup(func() { submitPause = prevPause })
			told := false
			submitPause = func(d time.Duration) {
				told = told || submitInFlight(p.name)
				prevPause(d)
			}
			if tc.inject {
				if err := injectSessionPrompt(p.name, "/model", agents.Origin{}); err != nil {
					t.Fatal(err)
				}
			} else if rec := postInput(t, p.name, `{"prompt":"/model"}`); rec.Code != http.StatusOK {
				t.Fatalf("%d %s", rec.Code, rec.Body)
			}
			if got := p.keys(); !strings.Contains(got, "/model") || !strings.Contains(got, keyEnter) {
				t.Fatalf("control: the pane read %q", got)
			}
			st, _ := status.Read(sid)
			moved := status.LastTurnStart(sid) != start
			if told != tc.starts || moved != tc.starts || (st.State == "working") != tc.starts {
				t.Fatalf("sending=%v turn start moved=%v state=%q, want a turn: %v", told, moved, st.State, tc.starts)
			}
		})
	}
}

// Signed out, copilot throws a prompt away and runs a command. A command behind a draft is a
// prompt, so it is refused before it is typed.
func TestSignedOutRefusesASlashCommandBehindADraft(t *testing.T) {
	const prompt = "\n❯"
	signedOut := copilotFrame(t, "signed-out")
	if strings.Count(signedOut, prompt) != 1 {
		t.Fatalf("control: %d composers in the frame", strings.Count(signedOut, prompt))
	}
	drafted := strings.Replace(signedOut, prompt, prompt+" fix the", 1)
	for i, tc := range []struct {
		frame string
		code  int
	}{{signedOut, http.StatusOK}, {drafted, http.StatusConflict}} {
		p := newHeldPane(t, fmt.Sprintf("copilot-signed-out-draft-%d", i), func(string) string { return tc.frame })
		if rec := postInput(t, p.name, `{"prompt":"/login"}`); rec.Code != tc.code {
			t.Fatalf("%d: %d %s, want %d", i, rec.Code, rec.Body, tc.code)
		}
		if typed := p.keys() != ""; typed != (tc.code == http.StatusOK) {
			t.Fatalf("%d: typed=%v with answer %d", i, typed, tc.code)
		}
	}
}
