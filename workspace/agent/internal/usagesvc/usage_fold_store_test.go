package usagesvc

// The ledger's fold over a conversation read from opencode's store: the store does not say what
// runs, so the reading has to work it out before a row is folded, which happens only once.

import (
	"database/sql"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

// hungServe points the shared opencode serve at a port of this process that drops every
// connection: the daemon cannot be reached, so the store is read, while the port's holder is
// still found as the process that can be writing it.
func hungServe(t *testing.T) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	t.Setenv("AF_OPENCODE_SERVE_ADDR", "http://"+l.Addr().String())
}

// opencodeStore is an empty store under a fresh HOME.
func opencodeStore(t *testing.T) *sql.DB {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	path := filepath.Join(home, ".local", "share", "opencode", "opencode.db")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, q := range []string{
		`CREATE TABLE session_v2 (id TEXT PRIMARY KEY, parent_id TEXT, agent TEXT, model TEXT,
			directory TEXT, time_created INTEGER NOT NULL, time_updated INTEGER NOT NULL)`,
		`CREATE TABLE session_message (id TEXT PRIMARY KEY, session_id TEXT NOT NULL, type TEXT NOT NULL,
			seq INTEGER NOT NULL, time_created INTEGER NOT NULL, time_updated INTEGER NOT NULL, data TEXT NOT NULL)`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func TestFoldStoreReadWaitsForARunningSubagent(t *testing.T) {
	// The messages are dated after this process, which stands in for their writer, started. The
	// margin keeps a start time worked out late on a loaded host from passing them.
	now := time.Now().Add(time.Minute).UnixMilli()
	user := func(at int64, text string) string {
		return fmt.Sprintf(`{"time":{"created":%d},"text":%q}`, now+at, text)
	}
	idle := func(at int64) string {
		return fmt.Sprintf(`{"time":{"created":%d},"outcome":"succeeded"}`, now+at)
	}
	// running is a step still being written: no completion and no figures yet.
	running := func(at int64, content string) string {
		return fmt.Sprintf(`{"model":{"id":"m","providerID":"stub"},"time":{"created":%d},"content":[%s]}`, now+at, content)
	}
	done := func(at int64, out int, content string) string {
		return fmt.Sprintf(`{"model":{"id":"m","providerID":"stub"},"time":{"created":%d,"completed":%d},`+
			`"tokens":{"input":100,"output":%d},"content":[%s]}`, now+at, now+at+1, out, content)
	}
	const (
		text  = `{"type":"text","text":"hi"}`
		spawn = `{"type":"tool","id":"call_1","name":"subagent","state":{"status":"running","input":{},"metadata":{"sessionID":"ses_kid"}}}`
	)
	type row struct{ ses, id, typ, data string }
	for _, tc := range []struct {
		name          string
		during, after []row
		// recorded is the output tokens in the ledger while the subagent runs, and once it has ended.
		recorded, total int
		cost            float64 // in the ledger once it has ended
	}{
		{
			// The caller's step is not over while its subagent runs.
			name: "the caller waits for it",
			during: []row{
				{"ses_1", "msg_1", "user", user(0, "go")},
				{"ses_1", "msg_2", "assistant", running(1, spawn)},
				{"ses_kid", "msg_k1", "user", user(2, "child task")},
				{"ses_kid", "msg_k2", "assistant", running(3, text)},
			},
			after: []row{
				{"ses_kid", "msg_k2", "assistant", done(3, 7, text)},
				{"ses_kid", "msg_k3", "idle", idle(5)},
				{"ses_1", "msg_2", "assistant", done(1, 11, spawn)},
				{"ses_1", "msg_3", "idle", idle(6)},
				{"ses_1", "msg_4", "user", user(7, "next")},
			},
			recorded: 0, total: 18,
		},
		{
			// A background subagent: the conversation goes on to a later turn.
			name: "the conversation moves on",
			during: []row{
				{"ses_1", "msg_1", "user", user(0, "go")},
				{"ses_1", "msg_2", "assistant", done(1, 11, spawn)},
				{"ses_1", "msg_3", "idle", idle(2)},
				{"ses_kid", "msg_k1", "user", user(3, "child task")},
				{"ses_kid", "msg_k2", "assistant", running(4, text)},
				{"ses_1", "msg_4", "user", user(6, "meanwhile")},
				{"ses_1", "msg_5", "assistant", done(7, 13, text)},
				{"ses_1", "msg_6", "idle", idle(9)},
				{"ses_1", "msg_7", "user", user(10, "next")},
			},
			after: []row{
				{"ses_kid", "msg_k2", "assistant", done(4, 7, text)},
				{"ses_kid", "msg_k3", "idle", idle(11)},
			},
			recorded: 11, total: 31,
		},
		{
			// The subagent has ended and the caller's next step is not there yet: it will join
			// the same turn, whose output is the newest step's.
			name: "between two steps of the caller",
			during: []row{
				{"ses_1", "msg_1", "user", user(0, "go")},
				{"ses_1", "msg_2", "assistant", done(1, 11, spawn)},
				{"ses_kid", "msg_k1", "user", user(2, "child task")},
				{"ses_kid", "msg_k2", "assistant", done(3, 7, text)},
				{"ses_kid", "msg_k3", "idle", idle(5)},
			},
			after: []row{
				{"ses_1", "msg_3", "assistant", done(6, 13, text)},
				{"ses_1", "msg_4", "idle", idle(8)},
				{"ses_1", "msg_5", "user", user(9, "next")},
			},
			recorded: 0, total: 20,
		},
		{
			// The caller has ended and the subagent has not answered yet: its prompt closes the
			// caller's answer.
			name: "a prompt behind an answer that ended",
			during: []row{
				{"ses_1", "msg_1", "user", user(0, "go")},
				{"ses_1", "msg_2", "assistant", done(1, 11, spawn)},
				{"ses_kid", "msg_k1", "user", user(2, "child task")},
				{"ses_1", "msg_3", "idle", idle(3)},
			},
			after: []row{
				{"ses_kid", "msg_k2", "assistant", done(4, 7, text)},
				{"ses_kid", "msg_k3", "idle", idle(5)},
				{"ses_1", "msg_4", "user", user(6, "next")},
			},
			recorded: 11, total: 18,
		},
		{
			// The subagent answers after the caller's next step was created and before the step
			// has anything to show. The step sorts ahead of that answer once it does.
			name: "a step that shows nothing yet",
			during: []row{
				{"ses_1", "msg_1", "user", user(0, "go")},
				{"ses_1", "msg_2", "assistant", done(1, 11, spawn)},
				{"ses_1", "msg_3", "idle", idle(2)},
				{"ses_kid", "msg_k1", "user", user(3, "child task")},
				{"ses_1", "msg_4", "user", user(4, "meanwhile")},
				{"ses_1", "msg_5", "assistant", running(5, "")},
				{"ses_kid", "msg_k2", "assistant", done(6, 7, text)},
				{"ses_kid", "msg_k3", "idle", idle(8)},
				{"ses_kid", "msg_k4", "user", user(9, "another task")},
				{"ses_kid", "msg_k5", "idle", idle(10)},
			},
			after: []row{
				{"ses_1", "msg_5", "assistant", done(5, 13, text)},
				{"ses_1", "msg_6", "idle", idle(12)},
				{"ses_1", "msg_7", "user", user(13, "next")},
			},
			recorded: 11, total: 31,
		},
		{
			// A manual compaction runs after the caller's idle, and its cost joins the answer that
			// the subagent's closes.
			name: "a compaction that is still running",
			during: []row{
				{"ses_1", "msg_1", "user", user(0, "go")},
				{"ses_1", "msg_2", "assistant", done(1, 11, spawn)},
				{"ses_1", "msg_3", "idle", idle(2)},
				{"ses_kid", "msg_k1", "user", user(3, "child task")},
				{"ses_1", "msg_4", "user", user(4, "meanwhile")},
				{"ses_1", "msg_5", "assistant", done(5, 13, text)},
				{"ses_1", "msg_6", "idle", idle(7)},
				{"ses_1", "msg_7", "compaction", fmt.Sprintf(`{"time":{"created":%d},"status":"running","reason":"manual"}`, now+8)},
				{"ses_kid", "msg_k2", "assistant", done(9, 7, text)},
				{"ses_kid", "msg_k3", "idle", idle(11)},
			},
			after: []row{
				{"ses_1", "msg_7", "compaction", fmt.Sprintf(`{"time":{"created":%d},"status":"completed","reason":"manual","cost":0.5}`, now+8)},
				{"ses_1", "msg_8", "idle", idle(12)},
				{"ses_1", "msg_9", "user", user(13, "next")},
			},
			recorded: 11, total: 31, cost: 0.5,
		},
		{
			// The type column still says the subagent ended.
			name: "an end that cannot be decoded",
			during: []row{
				{"ses_1", "msg_1", "user", user(0, "go")},
				{"ses_1", "msg_2", "assistant", done(1, 11, spawn)},
				{"ses_1", "msg_3", "idle", idle(2)},
				{"ses_kid", "msg_k1", "user", user(3, "child task")},
				{"ses_kid", "msg_k2", "assistant", done(4, 7, text)},
				{"ses_kid", "msg_k3", "idle", "{broken"},
				{"ses_1", "msg_4", "user", user(6, "meanwhile")},
				{"ses_1", "msg_5", "assistant", done(7, 13, text)},
				{"ses_1", "msg_6", "idle", idle(9)},
				{"ses_1", "msg_7", "user", user(10, "next")},
			},
			recorded: 31, total: 31,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			UseTempUsageDir(t)
			db := opencodeStore(t)
			hungServe(t)
			m := session.Meta{Name: "ocstore", Dir: "/work", Kind: session.KindOpencode, Driver: session.DriverManaged}
			for id, parent := range map[string]any{"ses_1": nil, "ses_kid": "ses_1"} {
				if _, err := db.Exec(`INSERT INTO session_v2 VALUES (?, ?, 'build', '{}', '/work', ?, ?)`,
					id, parent, now, now); err != nil {
					t.Fatal(err)
				}
			}
			seq := 0
			store := func(rows []row) {
				t.Helper()
				for _, r := range rows {
					seq++
					// A rewritten message keeps its place.
					if _, err := db.Exec(`INSERT INTO session_message VALUES (?, ?, ?, ?, 0, 0, ?)
						ON CONFLICT(id) DO UPDATE SET data = excluded.data`, r.id, r.ses, r.typ, seq, r.data); err != nil {
						t.Fatal(err)
					}
				}
			}
			fold := func() (out int) {
				t.Helper()
				if _, err := commitSessionUsageFold(m, false); err != nil {
					t.Fatal(err)
				}
				for _, r := range usagex.ReadRows() {
					out += r.Out
				}
				return out
			}
			store(tc.during)
			if got := fold(); got != tc.recorded {
				t.Fatalf("while the subagent runs: %d output tokens recorded, want %d (rows %+v)", got, tc.recorded, usagex.ReadRows())
			}
			store(tc.after)
			if got := fold(); got != tc.total {
				t.Fatalf("once it ended: %d output tokens recorded, want %d (rows %+v)", got, tc.total, usagex.ReadRows())
			}
			var cost float64
			for _, r := range usagex.ReadRows() {
				cost += r.CostUSD
			}
			if cost != tc.cost {
				t.Fatalf("once it ended: $%v recorded, want $%v (rows %+v)", cost, tc.cost, usagex.ReadRows())
			}
		})
	}
}

// The reviewer's case: rows are held, and the slot then opens a new conversation (/new).
func TestFoldStoreReadFollowsAConversationLeftWithRowsHeld(t *testing.T) {
	UseTempUsageDir(t)
	db := opencodeStore(t)
	hungServe(t)
	now := time.Now().Add(time.Minute).UnixMilli()
	m := session.Meta{Name: "ocnew", Dir: "/work", Kind: session.KindOpencode, Driver: session.DriverManaged}
	sids := agents.NewSidStore("opencode-sid")
	slot := session.UUID(m.Dir, m.Name)
	conversation := func(id string, parent any) {
		t.Helper()
		if _, err := db.Exec(`INSERT INTO session_v2 VALUES (?, ?, 'build', '{}', '/work', ?, ?)`, id, parent, now, now); err != nil {
			t.Fatal(err)
		}
	}
	seq := 0
	store := func(ses, id, typ, data string) {
		t.Helper()
		seq++
		if _, err := db.Exec(`INSERT INTO session_message VALUES (?, ?, ?, ?, 0, 0, ?)
			ON CONFLICT(id) DO UPDATE SET data = excluded.data`, id, ses, typ, seq, data); err != nil {
			t.Fatal(err)
		}
	}
	// Seconds apart: the ledger times rows to the second.
	user := func(at int64) string { return fmt.Sprintf(`{"time":{"created":%d},"text":"go"}`, now+at*1000) }
	idle := func(at int64) string {
		return fmt.Sprintf(`{"time":{"created":%d},"outcome":"succeeded"}`, now+at*1000)
	}
	answer := func(at int64, out int, completed bool, extra string) string {
		end, tokens := "", ""
		if completed {
			end = fmt.Sprintf(`,"completed":%d`, now+at*1000+1)
			tokens = fmt.Sprintf(`"tokens":{"input":100,"output":%d},`, out)
		}
		return fmt.Sprintf(`{"model":{"id":"m","providerID":"stub"},"time":{"created":%d%s},%s"content":[{"type":"text","text":"hi"}%s]}`,
			now+at*1000, end, tokens, extra)
	}
	const spawn = `,{"type":"tool","id":"call_1","name":"subagent","state":{"status":"completed","input":{},"metadata":{"sessionID":"ses_kid"}}}`
	// counted is what a reader of the ledger sums: replays are dropped.
	counted := func() (out int) {
		t.Helper()
		if _, err := commitSessionUsageFold(m, false); err != nil {
			t.Fatal(err)
		}
		seen := usageDedupIndex{}
		for _, r := range usagex.ReadRows() {
			at, _ := time.Parse(time.RFC3339Nano, r.TS)
			if seen.accept(r, at) {
				out += r.Out
			}
		}
		return out
	}

	conversation("ses_1", nil)
	conversation("ses_kid", "ses_1")
	sids.Write(slot, "ses_1")
	store("ses_1", "msg_1", "user", user(0))
	store("ses_1", "msg_2", "assistant", answer(1, 11, true, spawn))
	store("ses_1", "msg_3", "idle", idle(2))
	store("ses_kid", "msg_k1", "user", user(3))
	store("ses_kid", "msg_k2", "assistant", answer(4, 0, false, ""))
	store("ses_1", "msg_4", "user", user(6))
	store("ses_1", "msg_5", "assistant", answer(7, 13, true, ""))
	store("ses_1", "msg_6", "idle", idle(8))
	store("ses_1", "msg_7", "user", user(9))
	if got := counted(); got != 11 {
		t.Fatalf("while the subagent runs: %d output tokens, want 11", got)
	}

	// /new: the slot is recorded on another conversation, with more turns than the ledger has
	// seen of the old one.
	conversation("ses_2", nil)
	sids.Write(slot, "ses_2")
	for i, out := range []int{17, 19, 23} {
		at := int64(20 + 3*i)
		store("ses_2", fmt.Sprintf("msg_n%d", 3*i), "user", user(at))
		store("ses_2", fmt.Sprintf("msg_n%d", 3*i+1), "assistant", answer(at+1, out, true, ""))
		store("ses_2", fmt.Sprintf("msg_n%d", 3*i+2), "idle", idle(at+2))
	}
	store("ses_2", "msg_n9", "user", user(40))
	if got := counted(); got != 11+17+19+23 {
		t.Fatalf("on the new conversation: %d output tokens, want %d (rows %+v)", got, 11+17+19+23, usagex.ReadRows())
	}

	store("ses_kid", "msg_k2", "assistant", answer(4, 7, true, ""))
	store("ses_kid", "msg_k3", "idle", idle(50))
	const want = 11 + 7 + 13 + 17 + 19 + 23
	for range 2 {
		if got := counted(); got != want {
			t.Fatalf("once the old subagent ended: %d output tokens, want %d (rows %+v)", got, want, usagex.ReadRows())
		}
	}
}
