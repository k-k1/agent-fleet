package sessionx

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func TestACreateFromALapsedDraftStartsNothing(t *testing.T) {
	p := newCreateProbe(t)
	was := AssistantDraftStarting
	t.Cleanup(func() { AssistantDraftStarting = was })
	req := map[string]any{"kind": "claude", "dir": p.repo, "assistantDraft": map[string]any{"message": "m1", "key": "k1"}}
	asked := 0
	for name, gate := range map[string]func(string, string) (func(string, string), error){
		"nobody to ask": nil,
		"lapsed": func(message, key string) (func(string, string), error) {
			asked++
			if message != "m1" || key != "k1" {
				t.Errorf("asked for %q %q", message, key)
			}
			return nil, errors.New("lapsed")
		},
	} {
		AssistantDraftStarting = gate
		if rec := p.post(req, ""); rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "assistant_draft_lapsed") {
			t.Errorf("%s: %d %s", name, rec.Code, rec.Body)
		}
	}
	if asked != 1 {
		t.Errorf("asked %d times", asked)
	}
	// It is asked again right before the launch.
	AssistantDraftStarting = func(string, string) (func(string, string), error) {
		asked++
		if asked > 2 {
			return nil, errors.New("lapsed meanwhile")
		}
		return func(string, string) {}, nil
	}
	if rec := p.post(req, ""); rec.Code != http.StatusConflict {
		t.Errorf("lapsed before the launch: %d %s", rec.Code, rec.Body)
	}
}

// A draft that lapses while the CLI boots is not typed, and the session is marked before anything
// reaches it.
func TestADraftIsAskedAgainAsItIsTyped(t *testing.T) {
	p := newCreateProbe(t)
	was := AssistantDraftStarting
	t.Cleanup(func() { AssistantDraftStarting = was })
	var lapsed atomic.Bool
	AssistantDraftStarting = func(string, string) (func(string, string), error) {
		if lapsed.Load() {
			return nil, errors.New("lapsed")
		}
		return func(string, string) {}, nil
	}
	launchTmuxFn = func(session.Meta, bool) error { return nil }
	type seen struct {
		marked  bool
		refused error
	}
	got := make(chan seen, 1)
	deliverInitialPromptFn = func(name, _ string, _ initialRaise) {
		m, _ := session.ReadMeta(name)
		lapsed.Store(true)
		var err error
		if gate, ok := initialGates.Load(name); ok {
			err = gate.(func() error)()
		}
		got <- seen{m.FromMCP, err}
	}
	req := map[string]any{"kind": "claude", "driver": "tui", "dir": p.repo, "initial_prompt": "Prepare.", "assistantDraft": map[string]any{"message": "m1", "key": "k1"}}
	if rec := p.post(req, ""); rec.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	select {
	case s := <-got:
		if !s.marked {
			t.Error("typed into a session not marked as from an MCP result")
		}
		if !errors.Is(s.refused, errDraftLapsed) {
			t.Errorf("asked as it is typed: %v", s.refused)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no delivery")
	}
}

func TestAMoveKeepsTheMarkOfAnMCPResult(t *testing.T) {
	if !moveCreateReq(session.Meta{FromMCP: true}, moveRecord{}).fromMCP {
		t.Error("the target is not marked")
	}
}

// A project's prompt is stored and can be sent later and again: every delivery of one drafted by the
// Assistant asks whether the draft still holds.
func TestAStoredProjectPromptOfALapsedDraftIsNotSent(t *testing.T) {
	p := newProjectProbe(t)
	was, wasSend := AssistantDraftStarting, deliverDraftPromptFn
	t.Cleanup(func() { AssistantDraftStarting, deliverDraftPromptFn = was, wasSend })
	lapsed := false
	AssistantDraftStarting = func(string, string) (func(string, string), error) {
		if lapsed {
			return nil, errors.New("lapsed")
		}
		return func(string, string) {}, nil
	}
	var gates []func() error
	var raised initialRaise
	deliverDraftPromptFn = func(_, _ string, by initialRaise, gate func() error) { raised, gates = by, append(gates, gate) }
	m := p.launch(map[string]any{"initial_prompt": "Prepare.", "project_files": true, "assistantDraft": map[string]any{"message": "m1", "key": "k1"}})
	req := map[string]any{"session": m.Name, "prompt": projectPromptWire(m).ID}
	if status, out := p.signed(HandleProjectDeliver, req); status != http.StatusAccepted || len(gates) != 1 {
		t.Fatalf("deliver: %d %v", status, out)
	}
	lapsed = true
	if err := gates[0](); !errors.Is(err, errDraftLapsed) {
		t.Errorf("asked as it is typed: %v", err)
	}
	settleInitialPrompt(m.Name, raised, session.InitialPromptFailed)
	if status, out := p.signed(HandleProjectDeliver, req); status != http.StatusConflict || errCode(out) != "assistant_draft_lapsed" || len(gates) != 1 {
		t.Errorf("sent again: %d %v", status, out)
	}
}

// Resuming a Managed runtime takes long enough for the record a draft was made from to change, and
// nothing may stand between the last question and the input.
func TestADraftIsAskedAfterTheRuntimeResumes(t *testing.T) {
	p := newProjectProbe(t)
	was := AssistantDraftStarting
	prev, had := managedDrivers[session.KindCodex]
	t.Cleanup(func() {
		AssistantDraftStarting = was
		if had {
			managedDrivers[session.KindCodex] = prev
		} else {
			delete(managedDrivers, session.KindCodex)
		}
	})
	var lapsed bool
	AssistantDraftStarting = func(string, string) (func(string, string), error) {
		if lapsed {
			return nil, errors.New("lapsed")
		}
		return func(string, string) {}, nil
	}
	d := &lapsingDriver{}
	managedDrivers[session.KindCodex] = d
	m := p.launch(map[string]any{"kind": "codex", "driver": "managed", "initial_prompt": "Prepare.", "project_files": true,
		"assistantDraft": map[string]any{"message": "m1", "key": "k1"}})
	d.onResume = func() { lapsed = true }
	status, out := p.signed(HandleProjectDeliver, map[string]any{"session": m.Name, "prompt": projectPromptWire(m).ID})
	if status != http.StatusConflict || errCode(out) != "assistant_draft_lapsed" || d.sent != 0 {
		t.Errorf("deliver: %d %v, sent %d", status, out, d.sent)
	}
	if got, _ := session.ReadMeta(m.Name); got.InitialPromptState != session.InitialPromptFailed {
		t.Errorf("state: %q", got.InitialPromptState)
	}
}

type lapsingDriver struct {
	agents.Driver
	onResume func()
	sent     int
	last     agents.TurnInput
}

func (d *lapsingDriver) Resume(session.Meta) (agents.ThreadHandle, error) {
	if d.onResume != nil {
		d.onResume()
	}
	return lapsingHandle{d: d}, nil
}

type lapsingHandle struct {
	agents.ThreadHandle
	d *lapsingDriver
}

func (h lapsingHandle) Send(in agents.TurnInput) error {
	h.d.sent++
	h.d.last = in
	return nil
}

// A drafted prompt handed to a Managed runtime can still be refused as it leaves the queue, so it is
// delivered only once the runtime has it.
func TestADraftedManagedPromptIsNotDeliveredBeforeTheRuntimeHasIt(t *testing.T) {
	for _, taken := range []bool{true, false} {
		p := newCreateProbe(t)
		was, wasTaken, wasNot := AssistantDraftStarting, agents.OnInputTaken, agents.OnInputNotTaken
		prev, had := managedDrivers[session.KindCodex]
		t.Cleanup(func() {
			AssistantDraftStarting, agents.OnInputTaken, agents.OnInputNotTaken = was, wasTaken, wasNot
			if had {
				managedDrivers[session.KindCodex] = prev
			} else {
				delete(managedDrivers, session.KindCodex)
			}
		})
		AssistantDraftStarting = func(string, string) (func(string, string), error) { return func(string, string) {}, nil }
		d := &lapsingDriver{}
		managedDrivers[session.KindCodex] = d
		WireProjectPrompts()
		rec := p.post(map[string]any{"kind": "codex", "driver": "managed", "dir": p.repo, "initial_prompt": "Prepare.",
			"assistantDraft": map[string]any{"message": "m1", "key": "k1"}}, "")
		var out struct{ Name, InitialPromptState string }
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.InitialPromptState != session.InitialPromptUnknown {
			t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
		}
		if d.last.Draft == nil || !d.last.OwnTurn {
			t.Fatalf("input: %+v", d.last)
		}
		want := session.InitialPromptDelivered
		if taken {
			agents.NoteInputTaken(out.Name, d.last)
		} else {
			want = session.InitialPromptFailed
			agents.NoteInputNotTaken(out.Name, d.last, true)
		}
		deadline := time.Now().Add(5 * time.Second)
		for {
			m, _ := session.ReadMeta(out.Name)
			if m.InitialPromptState == want {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("state %q, want %q", m.InitialPromptState, want)
			}
			time.Sleep(time.Millisecond)
		}
	}
}
