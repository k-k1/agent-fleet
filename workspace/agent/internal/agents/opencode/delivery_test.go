package opencode

import (
	"database/sql"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// deliveryFixture is a Terminal slot whose store holds one old conversation (ses_own) with an old
// message, the pane idle.
func deliveryFixture(t *testing.T) (session.Meta, *sql.DB) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	db := openTestStore(t)
	if _, err := db.Exec(`CREATE TABLE session_inbox (id TEXT PRIMARY KEY, session_id TEXT NOT NULL,
		type TEXT NOT NULL, payload TEXT NOT NULL, time_created INTEGER NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	m := session.Meta{Name: "ocdelivery", Dir: "/work", Kind: session.KindOpencode, Driver: session.DriverTUI,
		CreatedAt: time.UnixMilli(1000).Format(time.RFC3339)}
	addStoreSession(t, db, "ses_own", "", 1500, 1500)
	storedMsg(t, db, "ses_own", "msg_old", 2000)
	sids.Write(session.UUID(m.Dir, m.Name), "ses_own")
	t.Cleanup(func() { sids.Remove(session.UUID(m.Dir, m.Name)) })
	pane := ""
	setPane(t, &pane)
	return m, db
}

func setPane(t *testing.T, pane *string) {
	t.Helper()
	prev := capturePane
	capturePane = func(string) string { return *pane }
	t.Cleanup(func() { capturePane = prev })
}

func storedMsg(t *testing.T, db *sql.DB, ses, id string, created int64) {
	t.Helper()
	data, _ := json.Marshal(map[string]any{"text": "hi"})
	if _, err := db.Exec(`INSERT INTO session_message VALUES (?, ?, 'user', 1, ?, ?, ?)`, id, ses, created, created, string(data)); err != nil {
		t.Fatal(err)
	}
}

const runningPane = "  ┃  Build auto · Claude\n  ╹▀▀▀▀\n   ■■■⬝⬝ esc interrupt          ctrl+p commands\n"

func TestInputSeen(t *testing.T) {
	const mark = "5000"
	cases := []struct {
		name string
		add  func(t *testing.T, db *sql.DB)
		seen bool
	}{
		{"nothing since the mark", func(*testing.T, *sql.DB) {}, false},
		{"a message before the mark", func(t *testing.T, db *sql.DB) { storedMsg(t, db, "ses_own", "m", 4999) }, false},
		{"a message at the mark", func(t *testing.T, db *sql.DB) { storedMsg(t, db, "ses_own", "m", 5000) }, true},
		{"a model switch", func(t *testing.T, db *sql.DB) {
			if _, err := db.Exec(`INSERT INTO session_message VALUES ('sw', 'ses_own', 'model-switched', 2, 6000, 6000, '{}')`); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"input queued behind a turn", func(t *testing.T, db *sql.DB) {
			if _, err := db.Exec(`INSERT INTO session_inbox VALUES ('i', 'ses_own', 'user', '{}', 6000)`); err != nil {
				t.Fatal(err)
			}
		}, true},
		{"the first message of a conversation opened since", func(t *testing.T, db *sql.DB) {
			addStoreSession(t, db, "ses_new", "", 5500, 5500)
			storedMsg(t, db, "ses_new", "m", 5600)
		}, true},
		{"an opened conversation with no message", func(t *testing.T, db *sql.DB) {
			addStoreSession(t, db, "ses_empty", "", 5500, 5500)
		}, false},
		{"another slot's older conversation", func(t *testing.T, db *sql.DB) {
			addStoreSession(t, db, "ses_other", "", 1500, 6000)
			storedMsg(t, db, "ses_other", "m", 6000)
		}, false},
		{"a subagent's conversation", func(t *testing.T, db *sql.DB) {
			addStoreSession(t, db, "ses_kid", "ses_own", 5500, 5500)
			storedMsg(t, db, "ses_kid", "m", 5600)
		}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m, db := deliveryFixture(t)
			c.add(t, db)
			if seen, known := InputSeen(m, mark); seen != c.seen || !known {
				t.Fatalf("seen=%v known=%v, want seen=%v known", seen, known, c.seen)
			}
		})
	}
}

// A fresh slot has no recorded conversation: the first prompt's opens one.
func TestInputSeenFirstPromptOfAFreshSlot(t *testing.T) {
	m, db := deliveryFixture(t)
	m.Dir = "/fresh"
	if seen, known := InputSeen(m, "5000"); seen || !known {
		t.Fatalf("before: seen=%v known=%v", seen, known)
	}
	if _, err := db.Exec(`INSERT INTO session_v2 VALUES ('ses_first', NULL, 'build', '{}', '/fresh', 5500, 5500)`); err != nil {
		t.Fatal(err)
	}
	storedMsg(t, db, "ses_first", "m", 5600)
	if seen, known := InputSeen(m, "5000"); !seen || !known {
		t.Fatalf("after: seen=%v known=%v", seen, known)
	}
}

// Unknown, never "not seen", when the question cannot be answered.
func TestInputSeenUnknown(t *testing.T) {
	m, db := deliveryFixture(t)
	pane := runningPane
	setPane(t, &pane)
	if _, known := InputSeen(m, "5000"); known {
		t.Error("a running turn with nothing new must be unknown")
	}
	storedMsg(t, db, "ses_own", "m", 6000)
	if seen, known := InputSeen(m, "5000"); !seen || !known {
		t.Error("a new message is seen whatever the pane says")
	}
	pane = ""
	if _, known := InputSeen(m, "not a mark"); known {
		t.Error("bad mark")
	}
	managed := m
	managed.Driver = session.DriverManaged
	if _, known := InputSeen(managed, "5000"); known {
		t.Error("managed reports its own turns")
	}
	t.Setenv("HOME", t.TempDir())
	if _, known := InputSeen(m, "5000"); known {
		t.Error("no store")
	}
}

// A store without the inbox cannot say: an input queued there would read as lost.
func TestInputSeenWithoutInboxIsUnknown(t *testing.T) {
	m, db := deliveryFixture(t)
	if _, err := db.Exec(`DROP TABLE session_inbox`); err != nil {
		t.Fatal(err)
	}
	if _, known := InputSeen(m, "5000"); known {
		t.Error("want unknown")
	}
}

func TestTurnMark(t *testing.T) {
	m, _ := deliveryFixture(t)
	before := time.Now().UnixMilli()
	mark, ok := TurnMark(m)
	got, err := strconv.ParseInt(mark, 10, 64)
	if !ok || err != nil || got < before || got > time.Now().UnixMilli() {
		t.Fatalf("mark = %q %v", mark, ok)
	}
	pane := runningPane
	setPane(t, &pane)
	if _, ok := TurnMark(m); ok {
		t.Error("a running turn gives no mark: the prompt queues behind it")
	}
	pane = ""
	m.Driver = session.DriverManaged
	if _, ok := TurnMark(m); ok {
		t.Error("managed gives no mark")
	}
}

func TestPaneRunning(t *testing.T) {
	for pane, want := range map[string]bool{
		runningPane: true,
		"  ┃\n   ■■ esc again to interrupt    ctrl+p commands\n":                  true,
		"  press esc interrupt to stop\n\n\n  ┃ x\n  ╹▀\n  /w  ctrl+p commands\n": false,
		"": false,
	} {
		if got := paneRunning(pane); got != want {
			t.Errorf("paneRunning(%q) = %v", pane, got)
		}
	}
}
