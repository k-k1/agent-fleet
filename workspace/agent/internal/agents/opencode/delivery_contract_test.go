//go:build contract

// The rows InputSeen reads on a REAL opencode 2: a submitted prompt is a message at once, and one
// sent while a turn runs waits in the inbox.
//
//	PATH=<dir with opencode 2>:$PATH go test -tags contract -run V2InputSeen ./internal/agents/opencode/
package opencode

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func TestContractV2InputSeen(t *testing.T) {
	stub, addr, dir := startStubbedV2(t)
	ses, err := serveCreateSession(addr, dir, "delivery")
	if err != nil {
		t.Fatal(err)
	}
	m := session.Meta{Name: "v2deliverycontract", Dir: dir, Kind: session.KindOpencode, Driver: session.DriverTUI}
	sids.Write(session.UUID(m.Dir, m.Name), ses)
	t.Cleanup(func() { sids.Remove(session.UUID(m.Dir, m.Name)) })
	pane := idlePane // no TUI here: the serve is what says a turn runs
	setPane(t, &pane)
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("OPENCODE_DB", "")
	setPaneEnviron(t, []string{"HOME=" + paths.HomeDir()})

	send := func(prompt string) {
		t.Helper()
		req, err := newTurnRequest(addr, ses, agents.TurnInput{Prompt: prompt})
		if err != nil {
			t.Fatal(err)
		}
		// Not waited on: a held turn answers only when the test releases it.
		go func() {
			if res, err := sendTurn(addr, ses, req, agents.ThreadSettings{Model: "stub/m"}); err == nil {
				res.Body.Close()
			}
		}()
	}
	mark := func() string { return strconv.FormatInt(time.Now().UnixMilli(), 10) }
	waitSeen := func(since, what string) {
		t.Helper()
		for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(100 * time.Millisecond) {
			if seen, known := InputSeen(m, since); seen && known {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s was never seen (stub log %q)", what, stub.log)
			}
		}
	}

	count := func(query string, args ...any) (n int) {
		t.Helper()
		db, err := openV2Store()
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if err := db.QueryRow(query, args...).Scan(&n); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return n
	}
	first := mark()
	if seen, known := InputSeen(m, first); seen || !known {
		t.Fatalf("before any prompt: seen=%v known=%v", seen, known)
	}
	firstAt := time.Now()
	send("HOLD first")
	waitSeen(first, "the first prompt")
	// Its turn has to be under way (the prompt promoted to a message) for the next one to queue.
	for deadline := time.Now().Add(30 * time.Second); count(`SELECT COUNT(*) FROM session_message WHERE session_id = ? AND type = 'user'`, ses) == 0; time.Sleep(100 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("the first turn never started (stub log %q)", stub.log)
		}
	}
	queued, queuedAt := mark(), time.Now()
	send("second while running")
	waitSeen(queued, "the queued prompt")
	if n := count(`SELECT COUNT(*) FROM session_inbox WHERE session_id = ? AND time_created >= ?`, ses, queued); n != 1 {
		t.Fatalf("inbox rows = %d: opencode no longer queues input where InputSeen looks", n)
	}
	// The text is what tells the two apart, in the message table and in the inbox.
	for prompt, since := range map[string]time.Time{"HOLD first": firstAt, "second while running": queuedAt} {
		if seen, known := PromptSeen(m, since, prompt); !seen || !known {
			t.Errorf("PromptSeen(%q) = %v %v: opencode no longer keeps the text where it is read", prompt, seen, known)
		}
	}
	if seen, _ := PromptSeen(m, firstAt, "a prompt nobody sent"); seen {
		t.Error("PromptSeen found a prompt nobody sent")
	}
	close(stub.hold)

	// The query is re-run by every poll: it must not read the whole message history.
	db, err := openV2Store()
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query("EXPLAIN QUERY PLAN "+inputSinceQuery, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	// SEARCH with the range, not a SCAN that merely walks the index.
	const want = "SEARCH session_message USING INDEX session_message_time_created_idx (time_created>?)"
	if got := strings.Join(plan, "\n"); !strings.Contains(got, want) {
		t.Errorf("plan does not search messages by time:\n%s", got)
	}
}
