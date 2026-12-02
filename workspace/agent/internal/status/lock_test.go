package status

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"testing"
	"time"
)

// isolate gives the test its own store, so a rerun (-count=N) starts clean. The helper process
// inherits the environment and so shares it.
func isolate(t *testing.T) { t.Helper(); t.Setenv("HOME", t.TempDir()) }

// TestRaceChildHelper is the "Stop hook" process of TestPersistIfKeepsHookClosedTurn: for each
// line on stdin it persists a closed turn, as `workspace-agent session-status idle` does.
func TestRaceChildHelper(t *testing.T) {
	sid := os.Getenv("AF_STATUS_RACE_SID")
	if sid == "" {
		t.Skip("helper process only")
	}
	// The hook gives up on the lock after lockWait and then writes without it: the documented
	// residual (see PersistIf) that a holder stalled past lockWait defeats the heal's guard. A
	// loaded CI runner produced such a stall in 1 of 150 rounds; with lockWait at 1 ms here,
	// the same loss reproduces in about one run in five. This test is about the lock's mutual
	// exclusion, not the scheduler, so the helper waits up to a minute for the lock (far past
	// any stall seen). The heal side keeps the production bound and skips when it notices its
	// own stall before writing; a stall after that write is still the documented residual,
	// now a minute wide instead of 300 ms.
	lockWait = time.Minute
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		PersistTurnEndFor(sid, "idle", "", "p1")
		fmt.Println("done")
	}
}

// The reverse-heal's write must not overwrite a turn another PROCESS closed after the heal
// decided. Each round: the heal has read the working record (its Rev), the hook process then
// closes the turn, and the heal's write lands immediately after. A blind write loses the
// closed turn in the rounds where the hook wins; PersistIf must lose none.
func TestPersistIfKeepsHookClosedTurn(t *testing.T) {
	isolate(t)
	sid := "race-sid"
	cmd := exec.Command(os.Args[0], "-test.run=^TestRaceChildHelper$")
	cmd.Env = append(os.Environ(), "AF_STATUS_RACE_SID="+sid)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdin.Close(); _ = cmd.Wait() }()
	out := bufio.NewScanner(stdout)

	const rounds = 150
	lost, healed := 0, 0
	for i := 0; i < rounds; i++ {
		roundStart := time.Now()
		Persist(sid, "working")
		st, ok := Read(sid)
		if !ok {
			t.Fatal("no record after Persist")
		}
		fmt.Fprintln(stdin, "go")
		// Alternate who lands first: the hook usually wins a race against a heal that is
		// still deciding, and the pipe round trip alone would make the heal always first.
		if i%2 == 1 {
			if !out.Scan() {
				t.Fatalf("helper died: %v", out.Err())
			}
		}
		if PersistIf(sid, "working", st.Rev, true) {
			healed++
		}
		if i%2 == 0 && !out.Scan() {
			t.Fatalf("helper died: %v", out.Err())
		}
		got, _ := Read(sid)
		if got.State != "idle" || !got.TurnEnd || got.PromptID != "p1" {
			lost++
			t.Logf("round %d: expected the closed turn, read %+v", i, got)
		}
		if _, ok := ReadCompletionKey(sid); !ok {
			lost++
			t.Logf("round %d: no completion key after the helper answered", i)
		}
		RemoveCompletionKey(sid)
		// A round is milliseconds. One that ran for seconds means the helper sat out its lock
		// wait, i.e. a writer did not release the lock: name the round instead of letting the
		// package time out.
		if d := time.Since(roundStart); d > 10*time.Second {
			t.Fatalf("round %d took %v: the helper waited out its lock wait (lock not released?)", i, d)
		}
	}
	t.Logf("rounds=%d heal-won-first=%d lost=%d", rounds, healed, lost)
	if lost != 0 {
		t.Fatalf("%d of %d closed turns lost to the heal", lost, rounds)
	}
}

func TestPersistIfRequiresTheDecidedRecord(t *testing.T) {
	isolate(t)
	sid := "cas-sid"
	if !PersistIf(sid, "working", "", false) {
		t.Fatal("no record decided from, none present: want write")
	}
	if PersistIf(sid, "working", "", false) {
		t.Fatal("a record appeared since the decision: want skip")
	}
	st, _ := Read(sid)
	if PersistIf(sid, "working", st.Rev+"x", true) {
		t.Fatal("stale Rev: want skip")
	}
	if !PersistIf(sid, "working", st.Rev, true) {
		t.Fatal("matching Rev: want write")
	}
}

func TestPersistIfSkipsOnLockTimeoutButHookWrites(t *testing.T) {
	isolate(t)
	defer func(d time.Duration) { lockWait = d }(lockWait)
	lockWait = 30 * time.Millisecond
	sid := "held-sid"
	Persist(sid, "working")
	st, _ := Read(sid)
	unlock, ok := lockSid(sid)
	if !ok {
		t.Fatal("lock")
	}
	if PersistIf(sid, "working", st.Rev, true) {
		t.Fatal("heal wrote while the lock was held")
	}
	PersistTurnEndFor(sid, "idle", "", "p1") // the hook still writes
	unlock()
	if got, _ := Read(sid); !got.TurnEnd {
		t.Fatal("hook write dropped on lock timeout")
	}
}

func TestRemoveDeletesLockFile(t *testing.T) {
	isolate(t)
	sid := "rm-sid"
	Persist(sid, "working")
	if _, err := os.Stat(lockPath(sid)); err != nil {
		t.Fatal(err)
	}
	Remove(sid)
	if _, err := os.Stat(lockPath(sid)); !os.IsNotExist(err) {
		t.Fatalf("lock file left behind: %v", err)
	}
}

// A heal that stalls after its check, past the point where the hook has given up waiting and
// written without the lock, must not commit over that write (#1839 review).
func TestPersistIfStalledAfterCheckDoesNotOverwriteTimedOutHook(t *testing.T) {
	isolate(t)
	defer func(d time.Duration) { lockWait = d }(lockWait)
	defer func() { afterCheck = func() {} }()
	lockWait = 60 * time.Millisecond
	sid := "stall-sid"
	Persist(sid, "working")
	st, _ := Read(sid)
	done := make(chan struct{})
	afterCheck = func() {
		go func() { PersistTurnEndFor(sid, "idle", "", "p1"); close(done) }() // times out, writes
		<-done
		time.Sleep(10 * time.Millisecond)
	}
	if PersistIf(sid, "working", st.Rev, true) {
		t.Fatal("stalled heal committed")
	}
	if got, _ := Read(sid); !got.TurnEnd || got.PromptID != "p1" {
		t.Fatalf("closed turn overwritten: %+v", got)
	}
}

func TestRemoveOnLockTimeoutKeepsLockFile(t *testing.T) {
	isolate(t)
	defer func(d time.Duration) { lockWait = d }(lockWait)
	lockWait = 20 * time.Millisecond
	sid := "rm-held"
	Persist(sid, "working")
	unlock, _ := lockSid(sid)
	Remove(sid)
	if _, err := os.Stat(lockPath(sid)); err != nil {
		t.Fatalf("lock file unlinked without the lock: %v", err)
	}
	unlock()
}
