package codex

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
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

// A completion no pump waits for records its turn on a goroutine of its own, which "pumping" does not
// show: the handle's cleanup has to wait for it too. A git that blocks holds the record.
func TestCodexTestHandleCleanupWaitsForARecordBesideThePump(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	m, cl := newMockCodexServer(t)
	var released atomic.Bool
	t.Run("ends while the record is held", func(t *testing.T) {
		h := newTurnChangesHandle(t, cl, "codex-turn-changes-held")
		if err := h.Send(agents.TurnInput{Prompt: "hello", ClientMessageID: "af_one"}); err != nil {
			t.Fatal(err)
		}
		waitCodexState(t, h, agents.TurnRunning)
		h.runtimeLost()
		waitPumpStopped(t, h)
		takeOver(h, "turn_1")

		bin := t.TempDir()
		started, gate := filepath.Join(bin, "started"), filepath.Join(bin, "gate")
		// Bounded, so a cleanup that does not wait leaves no process behind.
		script := fmt.Sprintf("#!/bin/sh\n: > '%s'\ni=0\nwhile [ ! -e '%s' ] && [ $i -lt 500 ]; do sleep 0.02; i=$((i+1)); done\nexec '%s' \"$@\"\n",
			started, gate, git)
		if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		m.complete("completed")
		for deadline := time.Now().Add(waitBackstop); ; time.Sleep(2 * time.Millisecond) {
			if _, err := os.Stat(started); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the record never reached git")
			}
		}
		// Registered last, so it runs before the handle's cleanup.
		t.Cleanup(func() {
			go func() {
				time.Sleep(200 * time.Millisecond)
				released.Store(true)
				_ = os.WriteFile(gate, nil, 0o600)
			}()
		})
	})
	if !released.Load() {
		t.Error("the cleanup returned while the turn's record was still being written")
	}
}

func TestTurnsRunWithoutAComparison(t *testing.T) {
	for name, on := range map[string]bool{"switched off": false, "not a repository": true} {
		t.Run(name, func(t *testing.T) {
			m, cl := newMockCodexServer(t)
			m.autoComplete = true
			h := newCodexTestHandle(t, cl, "codex-turn-changes-none")
			registerCodexTestHandle(t, h)
			if !on {
				t.Setenv(turnChangesEnv, "0")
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

// The conversation shown is the thread the slot is on now; a record of another one is not its.
func TestTranscriptCarriesTheCurrentThreadsRecords(t *testing.T) {
	_, cl := newMockCodexServer(t)
	h := newTurnChangesHandle(t, cl, "codex-turn-changes-read")
	m := session.Meta{Name: h.name, Dir: h.dir, Kind: session.KindCodex, Driver: session.DriverManaged}
	for _, thread := range []string{"thr_old", "thr_now"} {
		bindTurnChanges(h.beginTurnChanges(), thread, "turn_"+thread)
		writeInTurn(t, h.dir, thread+".txt", "x\n")
		h.finishTurnChanges(thread, "turn_"+thread, agents.TurnCompleted)
	}
	RememberSid(h.slotSid, "thr_now")
	t.Setenv(turnChangesEnv, "0") // stops the recording, not the display of what is recorded
	td, _ := agentImpl{}.Transcript(m)
	if len(td.TurnChanges) != 1 || td.TurnChanges[0].Turn != "turn_thr_now" ||
		len(td.TurnChanges[0].Files) != 1 || td.TurnChanges[0].Files[0].Path != "thr_now.txt" {
		t.Errorf("turn changes = %+v, want the one of thr_now", td.TurnChanges)
	}
}

func TestRecordThatLeftPathsOutIsPartial(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	log := filepath.Join(os.Getenv("HOME"), ".local", "state", "agent-fleet", "turn-changes", "slot.jsonl")
	if err := os.MkdirAll(filepath.Dir(log), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(log, []byte(`{"thread":"thr","turn":"whole","root":"/r"}
{"thread":"thr","turn":"history","root":"/r","historyUnknown":true}
{"thread":"thr","turn":"many","root":"/r","truncated":true}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, c := range recordedTurnChanges("slot", "thr") {
		got[c.Turn] = c.Partial
	}
	if len(got) != 3 || got["whole"] || !got["history"] || !got["many"] {
		t.Errorf("partial = %v", got)
	}
}
