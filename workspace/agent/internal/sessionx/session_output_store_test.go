package sessionx

// /output of an opencode --standalone pane, whose conversation is read from opencode's store: the
// store does not say that a subagent is still running.

import (
	"database/sql"
	"strconv"
	"strings"
	"testing"
	"time"
)

// ocRow stores one message of conversation ses; the content of an assistant step stays inline.
func ocRow(t *testing.T, db *sql.DB, ses, id, typ, data string, seq int) {
	t.Helper()
	now := time.Now().UnixMilli()
	if _, err := db.Exec(`INSERT OR REPLACE INTO session_message VALUES (?, ?, ?, ?, ?, ?, ?)`,
		id, ses, typ, seq, now, now, data); err != nil {
		t.Fatal(err)
	}
}

func TestOutputStandaloneSubagentIsReadAgainUntilItEnds(t *testing.T) {
	_, m, _, db := ocSession(t, "oc_store_sub")
	// The pane is up by now, so what is stored below was written while its server ran.
	now := time.Now().UnixMilli()
	for _, q := range []string{
		`INSERT INTO session_v2 VALUES ('ses_1', NULL, 'build', '{}', ?, ?, ?)`,
		`INSERT INTO session_v2 VALUES ('ses_kid', 'ses_1', 'general', '{}', ?, ?, ?)`,
	} {
		if _, err := db.Exec(q, m.CWD(), now, now); err != nil {
			t.Fatal(err)
		}
	}
	at := func(body string) string {
		return `{"time":{"created":` + strconv.FormatInt(now, 10) + `},` + body + `}`
	}
	done := func(body string) string {
		return `{"time":{"created":` + strconv.FormatInt(now, 10) + `,"completed":` + strconv.FormatInt(now+1, 10) + `},` + body + `}`
	}
	ocRow(t, db, "ses_1", "msg_1", "user", at(`"text":"go"`), 1)
	// A background subagent: its caller's tool call reads completed while it still runs.
	ocRow(t, db, "ses_1", "msg_2", "assistant", done(`"content":[{"type":"text","text":"spawned"},`+
		`{"type":"tool","id":"call_1","name":"subagent","state":{"status":"completed","input":{},"metadata":{"sessionID":"ses_kid"}}}]`), 2)
	ocRow(t, db, "ses_1", "msg_3", "idle", at(`"outcome":"succeeded"`), 3)
	ocRow(t, db, "ses_kid", "msg_k1", "user", at(`"text":"child task"`), 1)
	ocRow(t, db, "ses_kid", "msg_k2", "assistant", at(`"content":[{"type":"text","text":"child one"}]`), 2)

	read := func(cur int) (string, int) {
		t.Helper()
		return outputRead(t, m.Name, "since="+strconv.Itoa(cur))
	}
	out, cur := read(0)
	if out != "spawned\n\nchild one" {
		t.Fatalf("control: first read = %q", out)
	}
	ocRow(t, db, "ses_kid", "msg_k2", "assistant", done(`"content":[{"type":"text","text":"child one, child two"}]`), 2)
	ocRow(t, db, "ses_kid", "msg_k3", "idle", at(`"outcome":"succeeded"`), 3)
	out, cur = read(cur)
	if !strings.Contains(out, "child two") {
		t.Fatalf("read after the subagent wrote on = %q, lost the rest of its turn", out)
	}
	if out, _ = read(cur); out != "" {
		t.Fatalf("a finished turn was re-sent: %q", out)
	}
}
