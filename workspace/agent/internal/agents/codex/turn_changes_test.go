package codex

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/turnchange"
)

// newTurnChangesHandle is a registered handle whose working directory is a repository.
func newTurnChangesHandle(t *testing.T, cl *appClient, name string) *threadHandle {
	t.Helper()
	h := newCodexTestHandle(t, cl, name)
	h.slotSid = session.UUID(h.dir, h.name)
	registerCodexTestHandle(t, h)
	gitInTurn(t, h.dir, "init", "-q", "-b", "main")
	writeInTurn(t, h.dir, "edited.txt", "one\n")
	gitInTurn(t, h.dir, "add", "-A")
	gitInTurn(t, h.dir, "commit", "-q", "-m", "base")
	return h
}

func gitInTurn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.com",
		"-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null"}, args...)...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func writeInTurn(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// waitRecordedTurns waits for n records; they are written after the turn's state is.
func waitRecordedTurns(t *testing.T, h *threadHandle, n int) []turnchange.Turn {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		turns, err := turnchange.Turns(h.slotSid)
		if err != nil {
			t.Fatal(err)
		}
		if len(turns) >= n {
			return turns
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d turns recorded, want %d", len(turns), n)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func wantTurn(t *testing.T, got turnchange.Turn, id string, want ...turnchange.Change) {
	t.Helper()
	if got.Thread != "thr_test" || got.Turn != id {
		t.Errorf("record of %s/%s, want thr_test/%s", got.Thread, got.Turn, id)
	}
	if len(got.Changes) != len(want) {
		t.Fatalf("%s: changes = %+v, want %+v", id, got.Changes, want)
	}
	for i := range want {
		if got.Changes[i] != want[i] {
			t.Errorf("%s: change %d = %+v, want %+v", id, i, got.Changes[i], want[i])
		}
	}
}

// A queued turn starts right after the one before it ends. Each has to be compared with the working
// copy it started in, and the first one's commit must stay visible.
func TestManagedTurnsRecordWhatEachChanged(t *testing.T) {
	m, cl := newMockCodexServer(t)
	h := newTurnChangesHandle(t, cl, "codex-turn-changes")
	t.Setenv(turnChangesEnv, "1")
	writeInTurn(t, h.dir, "draft.txt", "from before the turn\n")

	for _, id := range []string{"af_1", "af_2"} {
		if err := h.Send(agents.TurnInput{Prompt: id, ClientMessageID: id}); err != nil {
			t.Fatal(err)
		}
	}
	waitCodexState(t, h, agents.TurnRunning)
	writeInTurn(t, h.dir, "edited.txt", "two\n")
	gitInTurn(t, h.dir, "add", "-A")
	gitInTurn(t, h.dir, "commit", "-q", "-m", "work")
	m.complete("completed")

	waitCodexCalls(t, m, "turn/start", 2)
	turns := waitRecordedTurns(t, h, 1)
	wantTurn(t, turns[0], "turn_1", turnchange.Change{Path: "edited.txt", Verb: "edit"})

	writeInTurn(t, h.dir, "new.txt", "x\n")
	waitCodexState(t, h, agents.TurnRunning)
	m.complete("interrupted")
	turns = waitRecordedTurns(t, h, 2)
	wantTurn(t, turns[1], "turn_2", turnchange.Change{Path: "new.txt", Verb: "add"})

	agentImpl{}.PurgeSlot(session.Meta{Dir: h.dir, Name: h.name}, nil)
	if turns, err := turnchange.Turns(h.slotSid); err != nil || len(turns) != 0 {
		t.Errorf("after the purge: %+v, %v", turns, err)
	}
}

// An Agent restarted during a turn takes it over with no pump waiting on it; the baseline comes
// from disk.
func TestTakenOverTurnIsStillRecorded(t *testing.T) {
	m, cl := newMockCodexServer(t)
	h := newTurnChangesHandle(t, cl, "codex-turn-changes-restart")
	t.Setenv(turnChangesEnv, "1")
	bindTurnChanges(h.beginTurnChanges(), h.tid, "turn_before")
	writeInTurn(t, h.dir, "new.txt", "x\n")

	h.mu.Lock()
	h.running, h.turnID, h.state = true, "turn_before", agents.TurnRunning
	h.mu.Unlock()
	if err := h.Send(agents.TurnInput{Prompt: "next", ClientMessageID: "af_next"}); err != nil {
		t.Fatal(err)
	}
	if n := m.callCount("turn/start"); n != 0 {
		t.Fatalf("%d turns started behind the running one", n)
	}
	m.notify("turn/completed", map[string]any{
		"threadId": "thr_test", "turn": map[string]any{"id": "turn_before", "status": "completed"},
	})
	waitCodexCalls(t, m, "turn/start", 1) // the queue goes on
	wantTurn(t, waitRecordedTurns(t, h, 1)[0], "turn_before", turnchange.Change{Path: "new.txt", Verb: "add"})
}

// takeOver puts the handle where Resume leaves it when the thread's turn is still running.
func takeOver(h *threadHandle, turn string) {
	h.mu.Lock()
	h.gen++
	h.alive, h.running, h.turnID, h.state = true, true, turn, agents.TurnRunning
	h.mu.Unlock()
}

func waitPumpStopped(t *testing.T, h *threadHandle) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for {
		h.mu.Lock()
		pumping := h.pumping
		h.mu.Unlock()
		if !pumping {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("the pump is still running")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A lost connection does not end the turn: its record waits for the completion that arrives after
// the reconnect.
func TestTurnOutlivingItsConnectionIsRecordedAtItsEnd(t *testing.T) {
	m, cl := newMockCodexServer(t)
	h := newTurnChangesHandle(t, cl, "codex-turn-changes-lost")
	t.Setenv(turnChangesEnv, "1")
	if err := h.Send(agents.TurnInput{Prompt: "hello", ClientMessageID: "af_one"}); err != nil {
		t.Fatal(err)
	}
	waitCodexState(t, h, agents.TurnRunning)
	writeInTurn(t, h.dir, "edited.txt", "two\n")
	h.runtimeLost()
	waitPumpStopped(t, h)
	if turns, _ := turnchange.Turns(h.slotSid); len(turns) != 0 {
		t.Fatalf("recorded while the turn may still run: %+v", turns)
	}
	takeOver(h, "turn_1")
	writeInTurn(t, h.dir, "new.txt", "x\n")
	m.complete("completed")
	wantTurn(t, waitRecordedTurns(t, h, 1)[0], "turn_1",
		turnchange.Change{Path: "edited.txt", Verb: "edit"}, turnchange.Change{Path: "new.txt", Verb: "add"})
}

// The answer to turn/start can arrive after a reconnect replaced the handle's generation. The turn
// it names is running all the same.
func TestTurnAnsweredAcrossAReconnectIsRecorded(t *testing.T) {
	m, cl := newMockCodexServer(t)
	hold := make(chan struct{})
	m.holdStart = hold
	h := newTurnChangesHandle(t, cl, "codex-turn-changes-gen")
	t.Setenv(turnChangesEnv, "1")
	if err := h.Send(agents.TurnInput{Prompt: "hello", ClientMessageID: "af_one"}); err != nil {
		t.Fatal(err)
	}
	waitCodexCalls(t, m, "turn/start", 1)
	takeOver(h, "")
	close(hold)
	waitPumpStopped(t, h)
	writeInTurn(t, h.dir, "new.txt", "x\n")
	m.complete("completed")
	wantTurn(t, waitRecordedTurns(t, h, 1)[0], "turn_1", turnchange.Change{Path: "new.txt", Verb: "add"})
}

func TestTurnsRunWithoutAComparison(t *testing.T) {
	for name, on := range map[string]bool{"switched off": false, "not a repository": true} {
		t.Run(name, func(t *testing.T) {
			m, cl := newMockCodexServer(t)
			m.autoComplete = true
			h := newCodexTestHandle(t, cl, "codex-turn-changes-none")
			registerCodexTestHandle(t, h)
			if on {
				t.Setenv(turnChangesEnv, "1")
			} else {
				gitInTurn(t, h.dir, "init", "-q")
			}
			if err := h.Send(agents.TurnInput{Prompt: "hello", ClientMessageID: "af_one"}); err != nil {
				t.Fatal(err)
			}
			waitCodexState(t, h, agents.TurnCompleted)
			state := filepath.Join(os.Getenv("HOME"), ".local", "state", "agent-fleet", "turn-changes")
			if _, err := os.Stat(state); !os.IsNotExist(err) {
				t.Errorf("something was stored: %v", err)
			}
		})
	}
}
