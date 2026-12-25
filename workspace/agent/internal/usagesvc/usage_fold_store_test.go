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
		})
	}
}
