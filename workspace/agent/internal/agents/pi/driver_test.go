package pi

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func managedPiFixture(t *testing.T) (driver, session.Meta) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv(previewEnv, "1")
	if _, err := os.Stat("/usr/bin/python3"); err != nil {
		t.Skip("Python 3 is required for the stdio fixture")
	}
	data, err := secrets.Load()
	if err != nil {
		t.Fatal(err)
	}
	data.Opencode = map[string]string{"GEMINI_API_KEY": "gemini-test-fixture"}
	if err := data.Save(); err != nil {
		t.Fatal(err)
	}
	m := session.Meta{Name: "pi-test", Dir: t.TempDir(), Kind: session.KindPi, Driver: session.DriverManaged, Model: geminiModel}
	bound, refusal := (agentImpl{}).BindRoute(agents.RouteSelection{Route: routes.RouteGeminiAPI})
	if refusal != nil {
		t.Fatal(refusal)
	}
	m.Route = &bound
	bin := filepath.Join(t.TempDir(), "pi-fixture")
	if err := os.WriteFile(bin, []byte(piDriverFixture), 0700); err != nil {
		t.Fatal(err)
	}
	d := driver{bin: bin}
	t.Cleanup(func() { dropHandle(m.Name) })
	return d, m
}

func waitForPiTurn(t *testing.T, h agents.ThreadHandle, want agents.TurnState) {
	t.Helper()
	timeout := time.NewTimer(6 * time.Second)
	defer timeout.Stop()
	for {
		select {
		case event := <-h.Events():
			switch event.TurnState {
			case agents.TurnCompleted, agents.TurnFailed, agents.TurnAborted, agents.TurnCancelled:
				if event.TurnState != want {
					t.Fatalf("turn ended as %s, want %s", event.TurnState, want)
				}
				return
			}
		case <-timeout.C:
			t.Fatal("Pi turn did not settle")
		}
	}
}

func TestManagedGeminiTurnAndResume(t *testing.T) {
	d, m := managedPiFixture(t)
	turn := func(message string) {
		t.Helper()
		h, err := d.Resume(m)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Send(agents.TurnInput{Prompt: message}); err != nil {
			t.Fatal(err)
		}
		waitForPiTurn(t, h, agents.TurnCompleted)
	}
	turn("first message")
	first, err := openStore(m).load()
	if err != nil {
		t.Fatal(err)
	}
	dropHandle(m.Name)
	turn("second message")
	after, err := openStore(m).load()
	if err != nil || first != after {
		t.Fatalf("conversation reference changed after resume: %+v, %v", after, err)
	}
	history, _ := (agentImpl{}).Transcript(m)
	if len(history.Turns) != 4 || history.Turns[1].Text != "fixture reply" ||
		history.Turns[2].Text != "second message" {
		t.Fatalf("unexpected resumed history: %+v", history.Turns)
	}
	usage := (agentImpl{}).UsageTurns(m)
	if len(usage) != 6 || usage[1].Route != routes.RouteGeminiAPI ||
		usage[1].Connection != m.Route.Connection || usage[1].OutTok != 3 {
		t.Fatalf("incorrect usage for the bound Gemini route: %+v", usage)
	}
	dropHandle(m.Name)
	data, err := secrets.Load()
	if err != nil {
		t.Fatal(err)
	}
	data.Opencode["GEMINI_API_KEY"] = "gemini-replacement-fixture"
	if err := data.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Resume(m); err == nil {
		t.Fatal("a replacement key resumed the old conversation")
	}
	if got := (agentImpl{}).UsageTurns(m); len(got) != 6 || got[1].Connection != m.Route.Connection {
		t.Fatal("a replacement key changed recorded usage")
	}
}

func TestFirstPiPromptRefusalLeavesSessionResumable(t *testing.T) {
	d, m := managedPiFixture(t)
	h, err := d.Resume(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Send(agents.TurnInput{Prompt: "refuse before writing"}); err != nil {
		t.Fatal(err)
	}
	waitForPiTurn(t, h, agents.TurnFailed)
	dropHandle(m.Name)
	h, err = d.Resume(m)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Send(agents.TurnInput{Prompt: "new message"}); err != nil {
		t.Fatal(err)
	}
	waitForPiTurn(t, h, agents.TurnCompleted)
}

func TestPiRejectsRotatedKeyAndKeepsPendingInput(t *testing.T) {
	for _, trigger := range []string{"send", "dequeue"} {
		t.Run(trigger, func(t *testing.T) {
			d, m := managedPiFixture(t)
			handle, err := d.Resume(m)
			if err != nil {
				t.Fatal(err)
			}
			h := handle.(*threadHandle)
			// Hold one accepted input at the queue boundary while the key changes.
			h.mu.Lock()
			old := h.child
			h.q.Accept(agents.TurnInput{Prompt: "queued before rotation", Origin: agents.Origin{Kind: agents.OriginMember}})
			h.mu.Unlock()
			setKey := func(key string) {
				t.Helper()
				data, err := secrets.Load()
				if err != nil {
					t.Fatal(err)
				}
				data.Opencode["GEMINI_API_KEY"] = key
				if err := data.Save(); err != nil {
					t.Fatal(err)
				}
			}
			setKey("gemini-replacement-fixture")
			if trigger == "send" {
				if err := h.Send(agents.TurnInput{Prompt: "new after rotation"}); err == nil {
					t.Fatal("live handle accepted input on a replaced key")
				}
			} else {
				h.mu.Lock()
				h.startPumpLocked()
				h.mu.Unlock()
			}
			select {
			case <-old.done:
			case <-time.After(6 * time.Second):
				t.Fatal("Pi kept the old child after key rotation")
			}
			history, _ := (agentImpl{}).Transcript(m)
			if len(history.Turns) != 0 || len(history.QueuedItems) != 1 {
				t.Fatalf("unexpected history or pending input: %+v", history)
			}
			dropHandle(m.Name)
			setKey("gemini-test-fixture")
			handle, err = d.Resume(m)
			if err != nil {
				t.Fatal(err)
			}
			waitForPiTurn(t, handle, agents.TurnCompleted)
			history, _ = (agentImpl{}).Transcript(m)
			if len(history.Turns) != 2 || history.Turns[0].Text != "queued before rotation" || len(history.QueuedItems) != 0 {
				t.Fatalf("resume lost or modified the queued input: %+v", history)
			}
		})
	}
}

func TestPiPreviewRequiresOptIn(t *testing.T) {
	t.Setenv(previewEnv, "")
	a := agentImpl{}
	if len(a.Routes()) != 1 || len(a.OfferedRoutes()) != 0 || len(a.ListModels(agents.ModelQuery{}).Models) != 0 {
		t.Fatal("the declared route was offered outside the preview")
	}
	sel := agents.RouteSelection{Route: routes.RouteGeminiAPI}
	if ref := a.CheckRoute(t.Context(), sel, geminiModel); ref == nil || ref.Code != routes.CodeRouteUnavailable {
		t.Fatalf("launch guard = %+v", ref)
	}
	if _, ref := a.BindRoute(sel); ref == nil {
		t.Fatal("binding a disabled preview succeeded")
	}
	t.Setenv(previewEnv, "1")
	if len(a.OfferedRoutes()) != 1 {
		t.Fatal("the route is missing from the preview catalog")
	}
}

func TestPiResumesPendingQueueAfterChildExit(t *testing.T) {
	d, m := managedPiFixture(t)
	handle, err := d.Resume(m)
	if err != nil {
		t.Fatal(err)
	}
	h := handle.(*threadHandle)
	h.mu.Lock()
	old := h.child
	h.q.Accept(agents.TurnInput{Prompt: "pending on restart", Origin: agents.Origin{Kind: agents.OriginMember}})
	h.mu.Unlock()
	if err := old.stop(); err != nil {
		t.Fatal(err)
	}
	resumed, err := d.Resume(m)
	if err != nil {
		t.Fatal(err)
	}
	if resumed != handle {
		t.Fatal("the test did not reuse the handle with the pending input")
	}
	waitForPiTurn(t, resumed, agents.TurnCompleted)
	history, _ := (agentImpl{}).Transcript(m)
	if len(history.Turns) != 2 || history.Turns[0].Text != "pending on restart" || len(history.QueuedItems) != 0 {
		t.Fatalf("resume did not drain the existing queue: %+v", history)
	}
}

const piDriverFixture = `#!/usr/bin/python3
import json
import os
import sys
from pathlib import Path

args = sys.argv
assert "--no-tools" in args
assert os.environ["GEMINI_API_KEY"] == "gemini-test-fixture"
assert "OPENAI_API_KEY" not in os.environ
session_path = Path(args[args.index("--session") + 1]) if "--session" in args else Path(args[args.index("--session-dir") + 1]) / "fixture.jsonl"
if "--session" in args:
    assert session_path.is_file()
    previous = session_path.read_text().splitlines()
    session_id = json.loads(previous[0])["id"]
else:
    assert not session_path.exists()
    session_id = "fixture-conversation"

def emit(value):
    print(json.dumps(value), flush=True)

for line in sys.stdin:
    req = json.loads(line)
    typ = req["type"]
    reply = {"type": "response", "command": typ, "id": req["id"], "success": True}
    if typ == "get_state":
        reply["data"] = {"sessionId": session_id, "sessionFile": str(session_path), "model": {"provider": "google", "id": "gemini-4-hydrogen"}}
        emit(reply)
    elif typ == "prompt":
        if req["message"] == "refuse before writing":
            reply["success"] = False
            reply["error"] = "fixture preflight refused"
            emit(reply)
            continue
        count = len(session_path.read_text().splitlines()) if session_path.exists() else 0
        with session_path.open("a") as out:
            if count == 0:
                print(json.dumps({"type": "session", "id": session_id}), file=out)
            print(json.dumps({"type": "message", "id": f"user-{count}", "message": {"role": "user", "content": req["message"]}}), file=out)
            print(json.dumps({"type": "message", "id": f"assistant-{count}", "message": {"role": "assistant", "content": [{"type": "text", "text": "fixture reply"}], "provider": "google", "model": "gemini-4-hydrogen", "usage": {"input": 12, "output": 3}}}), file=out)
        reply["data"] = {"disposition": "started"}
        emit(reply)
        emit({"type": "agent_settled", "aborted": False})
`
