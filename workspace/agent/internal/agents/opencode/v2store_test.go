package opencode

// A stopped opencode 2 session has no daemon to ask: its history is read from opencode.db
// (v2store.go). The store here is built from the same recorded API answers the daemon tests
// replay, so "the store gives the same turns as the API" is checked, not assumed.

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// openTestStore opens (creating it) the workspace's opencode.db with the v2 tables, as opencode
// 2.5.1 creates them (columns this package does not read are left out of session_v2).
func openTestStore(t *testing.T) *sql.DB {
	t.Helper()
	path := dbPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	for _, q := range []string{
		`CREATE TABLE IF NOT EXISTS session_v2 (id TEXT PRIMARY KEY, parent_id TEXT, agent TEXT, model TEXT,
			directory TEXT, time_created INTEGER NOT NULL, time_updated INTEGER NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS session_message (id TEXT PRIMARY KEY, session_id TEXT NOT NULL, type TEXT NOT NULL,
			seq INTEGER NOT NULL, time_created INTEGER NOT NULL, time_updated INTEGER NOT NULL, data TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS session_part (message_id TEXT NOT NULL, session_id TEXT NOT NULL, ordinal INTEGER NOT NULL,
			type TEXT NOT NULL, call_id TEXT, time_created INTEGER NOT NULL, time_updated INTEGER NOT NULL, data TEXT NOT NULL,
			PRIMARY KEY (message_id, ordinal))`,
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

// addStoreSession inserts one conversation record.
func addStoreSession(t *testing.T, db *sql.DB, id, parent string, created, updated int64) {
	t.Helper()
	var p any
	if parent != "" {
		p = parent
	}
	if _, err := db.Exec(`INSERT INTO session_v2 VALUES (?, ?, 'build', '{"id":"m","providerID":"stub"}', '/work', ?, ?)`, id, p, created, updated); err != nil {
		t.Fatal(err)
	}
}

// addStoreMessages stores API-shaped messages (JSON with id and type) as opencode does: id and
// type are columns, the rest is the data blob, and each element of an assistant message's content
// is a session_part row of its own, leaving content [] in the blob.
func addStoreMessages(t *testing.T, db *sql.DB, ses string, msgs []json.RawMessage) {
	t.Helper()
	for i, raw := range msgs {
		var msg map[string]json.RawMessage
		if err := json.Unmarshal(raw, &msg); err != nil {
			t.Fatal(err)
		}
		var id, typ string
		_ = json.Unmarshal(msg["id"], &id)
		_ = json.Unmarshal(msg["type"], &typ)
		delete(msg, "id")
		delete(msg, "type")
		if typ == "assistant" && msg["content"] != nil {
			var content []json.RawMessage
			if err := json.Unmarshal(msg["content"], &content); err != nil {
				t.Fatal(err)
			}
			for n, part := range content {
				addStorePart(t, db, ses, id, n, string(part))
			}
			msg["content"] = json.RawMessage(`[]`)
		}
		data, _ := json.Marshal(msg)
		if _, err := db.Exec(`INSERT INTO session_message VALUES (?, ?, ?, ?, 0, 0, ?)`, id, ses, typ, i+1, string(data)); err != nil {
			t.Fatal(err)
		}
	}
}

// addStorePart inserts one session_part row. call_id is the tool call's id, NULL for the rest.
func addStorePart(t *testing.T, db *sql.DB, ses, msgID string, ordinal int, data string) {
	t.Helper()
	var head struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	}
	_ = json.Unmarshal([]byte(data), &head) // a row that does not parse is one of the cases
	var call any
	if head.Type == "tool" {
		call = head.ID
	}
	if _, err := db.Exec(`INSERT INTO session_part VALUES (?, ?, ?, ?, ?, 0, 0, ?)`, msgID, ses, ordinal, head.Type, call, data); err != nil {
		t.Fatal(err)
	}
}

// writeV2Store fills conversation ses with the messages of a recorded API answer.
func writeV2Store(t *testing.T, ses, msgFile string) {
	t.Helper()
	db := openTestStore(t)
	addStoreSession(t, db, ses, "", 1791931000000, 1791931000000)
	var w struct {
		Data []json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(v2Fixture(t, msgFile), &w); err != nil {
		t.Fatal(err)
	}
	addStoreMessages(t, db, ses, w.Data)
}

// deadDaemon is the address of a daemon that was there and is gone.
func deadDaemon(t *testing.T) apiTarget {
	t.Helper()
	srv := httptest.NewServer(http.NotFoundHandler())
	addr := srv.URL
	srv.Close()
	v2Down.mu.Lock()
	delete(v2Down.until, addr)
	v2Down.mu.Unlock()
	return apiTarget{Addr: addr, Client: http.DefaultClient}
}

func useTarget(t *testing.T, tg apiTarget) {
	t.Helper()
	prev := v2TargetFor
	v2TargetFor = func(session.Meta) apiTarget { return tg }
	t.Cleanup(func() { v2TargetFor = prev })
}

func turnsJSON(t *testing.T, td agents.TranscriptData) string {
	t.Helper()
	b, err := json.Marshal(td.Turns)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Every recorded conversation reads the same from the store as from the daemon.
func TestV2StoreGivesTheTurnsTheAPIGives(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, f := range []string{"tool", "interrupted", "fail-auth", "fail-server-error", "compaction-ok", "compaction-failed", "form-replied"} {
		t.Run(f, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			d, m := v2Slot(t, f+".messages.json")
			_ = d
			want, _ := readTranscript(m)
			if len(want.Turns) == 0 {
				t.Fatalf("the API gave no turns for %s", f)
			}
			writeV2Store(t, "ses_a", f+".messages.json")
			useTarget(t, deadDaemon(t))
			got, _ := readTranscript(m)
			if turnsJSON(t, got) != turnsJSON(t, want) {
				t.Errorf("store turns differ from the API's\n got: %s\nwant: %s", turnsJSON(t, got), turnsJSON(t, want))
			}
			if got.Mode != want.Mode {
				t.Errorf("mode = %q, want %q", got.Mode, want.Mode)
			}
		})
	}
}

// The stopped session's cost and usage are read from the store as well.
func TestV2StoreServesUsageOfAStoppedSession(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	_, m := v2Slot(t, "compaction-ok.messages.json")
	want := usageTurnsV2(mustTarget(t, m), m)
	writeV2Store(t, "ses_a", "compaction-ok.messages.json")
	useTarget(t, deadDaemon(t))
	tg := v2TargetFor(m)
	got := usageTurnsV2(tg, m)
	if len(want) == 0 || len(got) != len(want) {
		t.Fatalf("usage turns = %d, want %d", len(got), len(want))
	}
}

func mustTarget(t *testing.T, m session.Meta) apiTarget {
	t.Helper()
	tg := v2TargetFor(m)
	if tg.offline {
		t.Fatal("no daemon target")
	}
	return tg
}

// A live daemon is always asked first: the store is only for when nobody answers.
func TestV2LiveDaemonWinsOverTheStore(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	_, m := v2Slot(t, "tool.messages.json")
	writeV2Store(t, "ses_a", "fail-auth.messages.json")
	got, _ := readTranscript(m)
	if len(got.Turns) != 2 || got.Turns[1].Text != "working tool done" {
		t.Fatalf("the live daemon's conversation was replaced by the store's: %+v", got.Turns)
	}
}

// An answer from the daemon, even a refusal, is not "gone": the store would show a conversation
// the daemon says it does not have.
func TestV2StoreIsNotUsedForAnAnsweringDaemon(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	d := newV2Daemon(t)
	d.f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "nope", http.StatusInternalServerError)
	})
	m := v2Meta(t, "ses_a")
	writeV2Store(t, "ses_a", "tool.messages.json")
	got, _ := readTranscript(m)
	if len(got.Turns) != 0 {
		t.Fatalf("turns from the store although the daemon answered: %d", len(got.Turns))
	}
}

// Without a mapping the store finds the conversation the way the API listing does.
func TestV2StoreFindsTheConversationWithoutAMapping(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := session.Meta{Name: "v2unmapped", Dir: "/work", Kind: session.KindOpencode, Driver: session.DriverManaged}
	writeV2Store(t, "ses_a", "tool.messages.json")
	useTarget(t, deadDaemon(t))
	got, _ := readTranscript(m)
	if len(got.Turns) != 2 {
		t.Fatalf("turns = %d, want the directory's conversation", len(got.Turns))
	}
	other := session.Meta{Name: "v2other", Dir: "/elsewhere", Kind: session.KindOpencode, Driver: session.DriverManaged}
	if got, _ := readTranscript(other); len(got.Turns) != 0 {
		t.Fatalf("another directory's slot read %d turns", len(got.Turns))
	}
}

// No store, or one without the v2 tables, is an empty chat as before — not a failure.
func TestV2StoreMissingIsAnEmptyChat(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	m := v2Meta(t, "ses_a")
	useTarget(t, deadDaemon(t))
	if got, ok := readTranscript(m); !ok || len(got.Turns) != 0 {
		t.Fatalf("no store: %+v %v", got, ok)
	}
	path := dbPath()
	_ = os.MkdirAll(filepath.Dir(path), 0o755)
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = db.Exec(`CREATE TABLE message (id TEXT)`)
	db.Close()
	if got, ok := readTranscript(m); !ok || len(got.Turns) != 0 {
		t.Fatalf("v1-only store: %+v %v", got, ok)
	}
}

// A page that is not the API's (200 with HTML, or JSON that does not fit) is an answer from a
// daemon that is up: the store would show an older conversation than the one it holds, and hide
// that the contract moved. That holds for the next request too (the daemon is not "down").
func TestV2StoreIsNotUsedForAnUnparseableAnswer(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	d := newV2Daemon(t)
	d.f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html>the web UI</html>"))
	})
	m := v2Meta(t, "ses_a")
	writeV2Store(t, "ses_a", "tool.messages.json")
	for i := 0; i < 2; i++ {
		if got, _ := readTranscript(m); len(got.Turns) != 0 {
			t.Fatalf("read %d: %d turns from the store although the daemon answered", i, len(got.Turns))
		}
	}
}

// The conversation record arrives, then the message read is cut: the whole conversation is read
// again from the store, never the API's half joined to it.
func TestV2StoreTakesOverWhenTheMessageReadIsCut(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	d, m := v2Slot(t, "tool.messages.json")
	writeV2Store(t, "ses_a", "tool.messages.json")
	inner := d.f.srv.Config.Handler
	d.f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/message") {
			c, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				c.Close()
			}
			return
		}
		inner.ServeHTTP(w, r)
	})
	got, _ := readTranscript(m)
	if len(got.Turns) != 2 {
		t.Fatalf("turns = %d, want the store's whole conversation", len(got.Turns))
	}
	if usage := usageTurnsV2(mustTarget(t, m), m); len(usage) == 0 {
		t.Fatal("usage turns not taken over from the store")
	}
}

// A subagent's copied messages (older than the child itself) are not billed twice, with the
// daemon and without it: the child's creation time comes from the same place as its messages.
// subagentConversation is the recorded parent conversation with its subagent session, served by
// the fake daemon: the parent's messages, the child's id and the child's messages.
func subagentConversation(t *testing.T, childMsgs []string) (d *v2Daemon, m session.Meta, parent []json.RawMessage, child string) {
	t.Helper()
	d, m = v2Slot(t, "subagent.messages.json")
	var w struct {
		Data []json.RawMessage `json:"data"`
	}
	_ = json.Unmarshal(v2Fixture(t, "subagent.messages.json"), &w)
	for _, raw := range w.Data {
		var mm v2Msg
		_ = json.Unmarshal(raw, &mm)
		for _, c := range mm.Content {
			if c.State.Metadata.SessionID != "" {
				child = c.State.Metadata.SessionID
			}
		}
	}
	if child == "" {
		t.Fatal("fixture has no subagent session")
	}
	d.addSession(t, child, "ses_a", "1791931541411", "")
	d.messages[child] = childMsgs
	return d, m, w.Data, child
}

// storeSubagentConversation writes parent and child into the store.
func storeSubagentConversation(t *testing.T, parent []json.RawMessage, child string, childMsgs []string) {
	t.Helper()
	db := openTestStore(t)
	addStoreSession(t, db, "ses_a", "", 1791931000000, 1791931000000)
	addStoreMessages(t, db, "ses_a", parent)
	addStoreSession(t, db, child, "ses_a", 1791931541411, 1791931541411)
	var raws []json.RawMessage
	for _, c := range childMsgs {
		raws = append(raws, json.RawMessage(c))
	}
	addStoreMessages(t, db, child, raws)
}

func TestV2StoreDoesNotBillACopiedChildTwice(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	childMsgs := []string{
		`{"id":"msg_c1","type":"user","text":"task","time":{"created":1791931541000}}`,
		`{"id":"msg_c2","type":"assistant","agent":"general","model":{"id":"m","providerID":"stub"},"cost":0.0003,"time":{"created":1791931541001,"completed":1791931541002},"content":[{"type":"text","text":"copied"}]}`,
	}
	_, m, parent, child := subagentConversation(t, childMsgs)
	want := usageTurnsV2(mustTarget(t, m), m)
	var wantCost float64
	for _, tn := range want {
		if tn.Sidechain {
			wantCost += tn.CostUSD
		}
	}
	if wantCost != 0 {
		t.Fatalf("the API path bills the copied child message: %v", wantCost)
	}

	storeSubagentConversation(t, parent, child, childMsgs)
	useTarget(t, deadDaemon(t))
	tg := v2TargetFor(m)
	var gotCost float64
	var sides int
	for _, tn := range usageTurnsV2(tg, m) {
		if tn.Sidechain {
			sides++
			gotCost += tn.CostUSD
		}
	}
	if sides == 0 {
		t.Fatal("the child's turns are missing offline")
	}
	if gotCost != 0 {
		t.Fatalf("offline, the copied child message is billed again: $%v", gotCost)
	}
}

// The parent arrives and the subagent's own endpoint is then cut: the whole conversation, children
// included, is read again from the store, not the parent alone.
func TestV2StoreTakesOverWhenASubagentReadIsCut(t *testing.T) {
	childMsgs := []string{
		`{"id":"msg_c1","type":"user","text":"subagent task: say hi","time":{"created":1791931541420}}`,
		`{"id":"msg_c2","type":"assistant","agent":"general","model":{"id":"m","providerID":"stub"},"time":{"created":1791931541430,"completed":1791931541440},"content":[{"type":"text","text":"hi from the child"}]}`,
	}
	for _, cut := range []string{"info", "messages", "active"} {
		t.Run(cut, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			d, m, parent, child := subagentConversation(t, childMsgs)
			storeSubagentConversation(t, parent, child, childMsgs)
			cutPath := "/api/session/" + child
			switch cut {
			case "messages":
				cutPath += "/message"
			case "active":
				cutPath = "/api/session/active"
			}
			inner := d.f.srv.Config.Handler
			d.f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == cutPath {
					c, _, err := w.(http.Hijacker).Hijack()
					if err == nil {
						c.Close()
					}
					return
				}
				inner.ServeHTTP(w, r)
			})
			got, _ := readTranscript(m)
			var side int
			for _, tn := range got.Turns {
				if tn.Sidechain {
					side++
				}
			}
			if side != 2 {
				t.Fatalf("sidechain turns = %d, want the child's 2 from the store: %+v", side, got.Turns)
			}
		})
	}
}

// A body that arrives whole but is cut short as a document is the daemon's answer, however it
// ends; only a connection that dies before the declared length is "gone".
func TestV2StoreTellsATruncatedDocumentFromACutConnection(t *testing.T) {
	serve := func(t *testing.T, declared int) (*v2Daemon, session.Meta) {
		d := newV2Daemon(t)
		d.f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			c, _, err := w.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			defer c.Close()
			_, _ = c.Write([]byte("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: " + strconv.Itoa(declared) + "\r\n\r\n{"))
		})
		m := v2Meta(t, "ses_a")
		writeV2Store(t, "ses_a", "tool.messages.json")
		return d, m
	}
	t.Run("whole body, truncated document", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		_, m := serve(t, 1)
		for i := 0; i < 2; i++ {
			if got, _ := readTranscript(m); len(got.Turns) != 0 {
				t.Fatalf("read %d: %d turns from the store although the daemon answered", i, len(got.Turns))
			}
		}
	})
	t.Run("connection dies before the declared length", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		_, m := serve(t, 100)
		if got, _ := readTranscript(m); len(got.Turns) != 2 {
			t.Fatalf("turns = %d, want the store's conversation", len(got.Turns))
		}
	})
}

// With no mapping and two roots touched at the same instant the store takes the same one the
// API's listing does (updated, then id, newest first): the answer must not depend on the daemon.
func TestV2StoreBreaksTiesLikeTheAPI(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	db := openTestStore(t)
	addStoreSession(t, db, "ses_a", "", 1000, 2000)
	addStoreSession(t, db, "ses_z", "", 1000, 2000)
	m := session.Meta{Name: "v2tie", Dir: "/work", Kind: session.KindOpencode, Driver: session.DriverManaged}
	info, err := storeSession(m)
	if err != nil || info == nil || info.ID != "ses_z" {
		t.Fatalf("storeSession = %+v, %v; want ses_z", info, err)
	}
}

// A --standalone Terminal session runs on a private server af cannot reach. Its history is in
// opencode.db, so it is read from there; its running state is not, so LiveState says "unknown"
// and the plugin status decides, instead of the "idle" the opencode 1 reader answered for a
// conversation it could not see.
func TestStandaloneTerminalReadsTheStore(t *testing.T) {
	isolatedHome(t)
	writeV2Store(t, "ses_a", "tool.messages.json")
	m := session.Meta{Name: "oc-standalone", Dir: "/work", Kind: session.KindOpencode, Driver: session.DriverTUI}
	sid := session.UUID(m.Dir, m.Name)
	sids.Write(sid, "ses_a")
	markSlotMode(sid, modeStandalone)
	t.Cleanup(func() { sids.Remove(sid); slotModes.Remove(sid) })

	if tg := v2TargetFor(m); !tg.offline {
		t.Fatalf("a standalone pane is routed to af's daemon: %+v", tg)
	}
	td, _ := readTranscript(m)
	if len(td.Turns) == 0 {
		t.Fatal("a standalone pane's history reads empty")
	}
	if got := LiveState(m); got != "" {
		t.Fatalf("LiveState = %q, want \"\" (the store cannot say whether a turn runs)", got)
	}
	if src, err := (agentImpl{}).ForkSource(m); err != nil || src != "ses_a" {
		t.Fatalf("ForkSource = %q, %v", src, err)
	}
}

// The store says nothing about a running turn, not even "no conversation": a standalone pane whose
// conversation is not in it (yet) must not read idle while its plugin says it works.
func TestStandaloneWithoutAConversationIsUnknownNotIdle(t *testing.T) {
	isolatedHome(t)
	openTestStore(t)
	m := session.Meta{Name: "oc-empty", Dir: "/nowhere", Kind: session.KindOpencode, Driver: session.DriverTUI}
	sid := session.UUID(m.Dir, m.Name)
	markSlotMode(sid, modeStandalone)
	t.Cleanup(func() { slotModes.Remove(sid) })
	if got := LiveState(m); got != "" {
		t.Fatalf("LiveState = %q, want \"\"", got)
	}
}

// A store from an opencode that keeps content inline, with no session_part table at all.
func TestV2StoreReadsInlineContentWithoutTheTable(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	db := openTestStore(t)
	if _, err := db.Exec(`DROP TABLE session_part`); err != nil {
		t.Fatal(err)
	}
	addStoreSession(t, db, "ses_a", "", 1000, 1000)
	if _, err := db.Exec(`INSERT INTO session_message VALUES ('msg_a', 'ses_a', 'assistant', 1, 0, 0,
		'{"content":[{"type":"text","text":"inline"}]}')`); err != nil {
		t.Fatal(err)
	}
	msgs, err := storeMessages("ses_a")
	if err != nil || len(msgs) != 1 || len(msgs[0].Content) != 1 || msgs[0].Content[0].Text != "inline" {
		t.Fatalf("storeMessages = %+v, %v", msgs, err)
	}
}

// Rows come in ordinal order ahead of anything inline, a tool call present in both places appears
// once (the row's state), equal texts are all kept, a row that does not parse costs only itself, and only assistant messages take rows.
func TestV2StoreJoinsPartsAndInlineContent(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	db := openTestStore(t)
	addStoreSession(t, db, "ses_a", "", 1000, 1000)
	addStoreMessages(t, db, "ses_a", []json.RawMessage{
		json.RawMessage(`{"id":"msg_u","type":"user","text":"hi"}`),
	})
	if _, err := db.Exec(`INSERT INTO session_message VALUES ('msg_a', 'ses_a', 'assistant', 2, 0, 0,
		'{"content":[{"type":"text","text":"one"},{"type":"tool","id":"call_1","name":"shell","state":{"status":"completed"}},
		{"type":"text","text":"one"},{"type":"tool","id":"call_2","name":"shell","state":{"status":"running","input":{"command":"ls"}}}]}')`); err != nil {
		t.Fatal(err)
	}
	addStorePart(t, db, "ses_a", "msg_a", 2, `{"type":"tool","id":"call_1","name":"shell","state":{"status":"running","input":{"command":"ls"}}}`)
	addStorePart(t, db, "ses_a", "msg_a", 1, `{broken`)
	addStorePart(t, db, "ses_a", "msg_a", 0, `{"type":"text","text":"one"}`)
	addStorePart(t, db, "ses_a", "msg_u", 0, `{"type":"text","text":"not a user's"}`)
	msgs, err := storeMessages("ses_a")
	if err != nil || len(msgs) != 2 {
		t.Fatalf("storeMessages = %+v, %v", msgs, err)
	}
	if len(msgs[0].Content) != 0 {
		t.Errorf("a user message took parts: %+v", msgs[0].Content)
	}
	var got []string
	for _, c := range msgs[1].Content {
		got = append(got, c.Type+":"+c.Text+c.ID+c.State.Status)
	}
	if want := "text:one tool:call_1running text:one text:one tool:call_2running"; strings.Join(got, " ") != want {
		t.Errorf("content = %q, want %q", strings.Join(got, " "), want)
	}
}

// A step still being written has no time.completed and a part that is not finished. The turn shows
// what is there without an end time, and the store still claims no running state.
func TestV2StoreTurnStillBeingWritten(t *testing.T) {
	isolatedHome(t)
	db := openTestStore(t)
	addStoreSession(t, db, "ses_a", "", 1000, 1000)
	if _, err := db.Exec(`INSERT INTO session_message VALUES ('msg_a', 'ses_a', 'assistant', 1, 0, 0,
		'{"time":{"created":1000},"model":{"id":"m","providerID":"stub"},"content":[]}')`); err != nil {
		t.Fatal(err)
	}
	addStorePart(t, db, "ses_a", "msg_a", 0, `{"type":"text","text":""}`)
	addStorePart(t, db, "ses_a", "msg_a", 1, `{"type":"tool","id":"call_1","name":"shell","state":{"status":"streaming","input":"{\"comm"}}`)
	m := session.Meta{Name: "oc-running", Dir: "/work", Kind: session.KindOpencode, Driver: session.DriverTUI}
	sid := session.UUID(m.Dir, m.Name)
	sids.Write(sid, "ses_a")
	markSlotMode(sid, modeStandalone)
	t.Cleanup(func() { sids.Remove(sid); slotModes.Remove(sid) })

	td, _ := readTranscript(m)
	if len(td.Turns) != 1 || td.Turns[0].EndTS != "" {
		t.Fatalf("turns = %+v", td.Turns)
	}
	if got := LiveState(m); got != "" {
		t.Fatalf("LiveState = %q, want \"\"", got)
	}
}

// A store whose parts cannot be read still shows what it has and reports the read as not whole,
// so the ledger's fold records none of it. No table is not a failure.
func TestV2StoreFailedPartReadIsNotAccounted(t *testing.T) {
	for name, c := range map[string]struct {
		break_ string
		whole  bool
	}{
		"parts unreadable": {`ALTER TABLE session_part RENAME COLUMN data TO body`, false},
		"no parts table":   {`DROP TABLE session_part`, true},
	} {
		t.Run(name, func(t *testing.T) {
			isolatedHome(t)
			db := openTestStore(t)
			addStoreSession(t, db, "ses_a", "", 1000, 1000)
			if _, err := db.Exec(`INSERT INTO session_message VALUES ('msg_a', 'ses_a', 'assistant', 1, 0, 0,
				'{"time":{"created":1000,"completed":1001},"model":{"id":"m","providerID":"stub"},"cost":1,"content":[]}')`); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(c.break_); err != nil {
				t.Fatal(err)
			}
			m := session.Meta{Name: "oc-broken", Dir: "/work", Kind: session.KindOpencode, Driver: session.DriverTUI}
			sid := session.UUID(m.Dir, m.Name)
			sids.Write(sid, "ses_a")
			markSlotMode(sid, modeStandalone)
			t.Cleanup(func() { sids.Remove(sid); slotModes.Remove(sid) })

			src, _ := (agentImpl{}).UsageSource(m)
			turns, ok := src.Turns()
			if ok != c.whole || len(turns) != 1 {
				t.Fatalf("usage source = %d turns, ok=%v; want 1 turn, ok=%v", len(turns), ok, c.whole)
			}
		})
	}
}

// A reading that failed in part is held: its first turn is Open, so only a settle records it.
func TestV2FailedReadIsHeldForASettle(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	d, m, _, child := subagentConversation(t, []string{`{"id":"msg_c1","type":"user","text":"go","time":{"created":1791931541500}}`})
	var failing map[string]int
	d.f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status := failing[r.URL.Path]; status != 0 {
			http.Error(w, "boom", status)
			return
		}
		d.serve(w, r)
	})
	src, _ := (agentImpl{}).UsageSource(m)
	record, messages := "/api/session/"+child, "/api/session/"+child+"/message"
	for _, tc := range []struct {
		name    string
		failing map[string]int
		held    bool
	}{
		{"whole", nil, false},
		{"the conversation's messages fail", map[string]int{"/api/session/ses_a/message": 500}, false},
		{"a subagent's record fails", map[string]int{record: 500}, true},
		{"a subagent's messages fail", map[string]int{messages: 500}, true},
		{"a subagent's messages are not found, its record is there", map[string]int{messages: 404}, true},
		{"a subagent is gone", map[string]int{record: 404, messages: 404}, false},
		{"the running list fails", map[string]int{"/api/session/active": 500}, true},
		{"the running list is not found", map[string]int{"/api/session/active": 404}, true},
	} {
		failing = tc.failing
		turns, ok := src.Turns()
		if held := len(turns) > 0 && turns[0].Open; !ok || held != tc.held {
			t.Errorf("%s: ok = %v, held = %v (%d turns), want %v", tc.name, ok, held, len(turns), tc.held)
		}
	}
	d.mu.Lock()
	d.active = []string{child}
	d.mu.Unlock()
	failing = map[string]int{record: 404, messages: 404}
	if turns, ok := src.Turns(); !ok || len(turns) == 0 || !turns[0].Open {
		t.Errorf("a subagent listed as running is not found: ok = %v, %d turns, not held", ok, len(turns))
	}
}

// A subagent that goes away between two pages of its messages was not read whole.
func TestV2SubagentGonePartWayIsHeld(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	msg := `{"id":"msg_%d","type":"user","text":"x","time":{"created":1791931541500}}`
	var msgs []string
	for i := range v2PageSize + 1 {
		msgs = append(msgs, fmt.Sprintf(msg, i))
	}
	d, m, _, child := subagentConversation(t, msgs)
	recordGone := false
	d.f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if recordGone && r.URL.Path == "/api/session/"+child ||
			r.URL.Path == "/api/session/"+child+"/message" && r.URL.Query().Get("cursor") != "" {
			http.Error(w, "gone", http.StatusNotFound)
			return
		}
		d.serve(w, r)
	})
	src, _ := (agentImpl{}).UsageSource(m)
	for _, recordGone = range []bool{false, true} {
		if turns, ok := src.Turns(); !ok || len(turns) == 0 || !turns[0].Open {
			t.Errorf("record gone %v: a half-read subagent was not held: ok = %v, %d turns", recordGone, ok, len(turns))
		}
	}
}

// The ledger's reading marks a running subagent's newest turn: the fold records nothing from it on.
func TestV2UsageSourceMarksARunningSubagentOpen(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	d, m, _, child := subagentConversation(t, []string{`{"id":"msg_c1","type":"user","text":"go","time":{"created":1791931541500}}`})
	src, _ := (agentImpl{}).UsageSource(m)
	for _, running := range []bool{true, false} {
		d.mu.Lock()
		d.active = nil
		if running {
			d.active = []string{child}
		}
		d.mu.Unlock()
		turns, ok := src.Turns()
		var open []string
		for _, tn := range turns {
			if tn.Open {
				open = append(open, tn.AnchorID)
			}
		}
		if want := running; !ok || (len(open) == 1 && open[0] == "msg_c1") != want || (len(open) == 0) == want {
			t.Fatalf("running=%v: ok = %v, open = %v", running, ok, open)
		}
	}
}

// A subagent that starts answering after the running list was read is still marked.
func TestV2SubagentStartingDuringTheReadIsOpen(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	d, m, _, child := subagentConversation(t, []string{`{"id":"msg_c1","type":"user","text":"go","time":{"created":1791931541500}}`})
	d.f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.serve(w, r)
		if r.URL.Path == "/api/session/"+child+"/message" {
			d.mu.Lock()
			d.active = []string{child}
			d.mu.Unlock()
		}
	})
	src, _ := (agentImpl{}).UsageSource(m)
	turns, ok := src.Turns()
	if !ok || !slices.ContainsFunc(turns, func(tn transcript.Turn) bool { return tn.Open && tn.AnchorID == "msg_c1" }) {
		t.Fatalf("ok = %v, turns = %+v", ok, turns)
	}
}

// One failure is enough to hold the reading: either of the two asks for the running list, or a
// later page of the conversation itself.
func TestV2SingleFailureIsHeld(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var msgs []string
	for i := range v2PageSize + 1 {
		msgs = append(msgs, fmt.Sprintf(`{"id":"msg_%d","type":"user","text":"x","time":{"created":1791931541500}}`, i))
	}
	d, m, _, _ := subagentConversation(t, []string{`{"id":"msg_c1","type":"user","text":"go","time":{"created":1791931541500}}`})
	var fail func(*http.Request) bool
	d.f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail(r) {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		d.serve(w, r)
	})
	src, _ := (agentImpl{}).UsageSource(m)
	held := func() bool {
		turns, ok := src.Turns()
		return ok && len(turns) > 0 && turns[0].Open
	}
	for _, nth := range []int{1, 2} {
		asked := 0
		fail = func(r *http.Request) bool {
			if r.URL.Path != "/api/session/active" {
				return false
			}
			asked++
			return asked == nth
		}
		if !held() {
			t.Errorf("ask %d of the running list failed: not held", nth)
		}
	}
	d.mu.Lock()
	d.messages["ses_a"] = append(msgs, d.messages["ses_a"]...)
	d.mu.Unlock()
	fail = func(r *http.Request) bool {
		return r.URL.Path == "/api/session/ses_a/message" && r.URL.Query().Get("cursor") != ""
	}
	if !held() {
		t.Error("the conversation's second page failed: not held")
	}
}
