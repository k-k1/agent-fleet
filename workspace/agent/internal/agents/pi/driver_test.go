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

func TestManagedGeminiTurnAndResume(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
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
	turn := func(message string) {
		t.Helper()
		h, err := d.Resume(m)
		if err != nil {
			t.Fatal(err)
		}
		if err := h.Send(agents.TurnInput{Prompt: message}); err != nil {
			t.Fatal(err)
		}
		timeout := time.NewTimer(6 * time.Second)
		defer timeout.Stop()
		for {
			select {
			case event := <-h.Events():
				switch event.TurnState {
				case agents.TurnCompleted:
					return
				case agents.TurnAborted, agents.TurnFailed, agents.TurnCancelled:
					t.Fatalf("turn ended as %s", event.TurnState)
				}
			case <-timeout.C:
				t.Fatal("Pi turn did not settle")
			}
		}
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
		usage[1].Connection != bound.Connection || usage[1].OutTok != 3 {
		t.Fatalf("incorrect usage for the bound Gemini route: %+v", usage)
	}
	dropHandle(m.Name)
	data, err = secrets.Load()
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
	if got := (agentImpl{}).UsageTurns(m); len(got) != 6 || got[1].Connection != bound.Connection {
		t.Fatal("a replacement key changed recorded usage")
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
