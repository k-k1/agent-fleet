package opencode

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// settleChild holds a message copied from the parent (older than the subagent itself, 0.25), which
// only a reading that has the subagent's record leaves out.
var settleChild = []string{
	`{"id":"msg_c0","type":"assistant","agent":"build","model":{"id":"m","providerID":"stub"},"cost":0.25,"time":{"created":1791931541000,"completed":1791931541001},"content":[{"type":"text","text":"copied"}]}`,
	`{"id":"msg_c1","type":"user","text":"task","time":{"created":1791931541420}}`,
	`{"id":"msg_c2","type":"assistant","agent":"general","model":{"id":"m","providerID":"stub"},"cost":0.5,"time":{"created":1791931541430,"completed":1791931541440},"content":[{"type":"text","text":"hi"}]}`,
}

// failRequests answers status for the requests fail picks: an answer, so conversation() does not
// turn to the store by itself.
func failRequests(d *v2Daemon, status int, fail func(r *http.Request) bool) {
	inner := d.f.srv.Config.Handler
	d.f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail(r) {
			http.Error(w, "nope", status)
			return
		}
		inner.ServeHTTP(w, r)
	})
}

func onPath(p string) func(*http.Request) bool {
	return func(r *http.Request) bool { return r.URL.Path == p }
}

// recorded is what the fold numbers and dates a reading's turns by.
func recorded(turns []transcript.Turn) (out []string) {
	for _, tn := range turns {
		out = append(out, fmt.Sprintf("%d %s %s %s side=%v $%v out=%d", tn.Idx, tn.Role, tn.AnchorID, tn.TS, tn.Sidechain, tn.CostUSD, tn.OutTok))
	}
	return out
}

func settle(t *testing.T, m session.Meta) ([]string, bool) {
	t.Helper()
	var settler agents.UsageSettler = agentImpl{}
	turns, ok := settler.SettleUsage(m)
	return recorded(turns), ok
}

// A settle has no later pass, so a conversation the daemon will not serve is read from the store,
// with the turns an ordinary pass would have numbered (#6438).
func TestV2SettleReadsTheStoreWhenTheDaemonFails(t *testing.T) {
	for name, broken := range map[string]func(d *v2Daemon){
		"the conversation's record":   func(d *v2Daemon) { failRequests(d, 500, onPath("/api/session/ses_a")) },
		"the conversation's messages": func(d *v2Daemon) { failRequests(d, 500, onPath("/api/session/ses_a/message")) },
		"its recorded id is not found": func(d *v2Daemon) {
			d.mu.Lock()
			defer d.mu.Unlock()
			delete(d.sessions, "ses_a")
		},
		"not found, and the directory holds another slot's new conversation": func(d *v2Daemon) {
			d.mu.Lock()
			defer d.mu.Unlock()
			delete(d.sessions, "ses_a")
			d.addSession(t, "ses_new", "", "1791931900000", "")
			d.messages["ses_new"] = []string{}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			d, m, parent, child := subagentConversation(t, settleChild)
			want, ok := settle(t, m)
			if !ok || len(want) == 0 {
				t.Fatalf("healthy: ok = %v, %v", ok, want)
			}
			storeSubagentConversation(t, parent, child, settleChild)
			broken(d)
			if got, ok := settle(t, m); !ok || !reflect.DeepEqual(got, want) {
				t.Fatalf("ok = %v, %v, want %v", ok, got, want)
			}
		})
	}
}

// A subagent the daemon fails to serve stays out although the store has it: ordinary passes can
// have numbered the conversation's turns without it, and adding it would record the later ones
// again. It is logged.
func TestV2SettleDoesNotAddASubagentFromTheStore(t *testing.T) {
	for name, suffix := range map[string]string{"record": "", "messages": "/message"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			d, m, parent, child := subagentConversation(t, settleChild)
			storeSubagentConversation(t, parent, child, settleChild)
			var asked atomic.Int32
			p := "/api/session/" + child + suffix
			failRequests(d, 500, func(r *http.Request) bool {
				return r.URL.Path == p && asked.Add(1) == 1
			})
			turns, _ := readUsageV2(v2TargetFor(m), m)
			want := recorded(turns)
			asked.Store(0)
			var logged bytes.Buffer
			log.SetOutput(&logged)
			defer log.SetOutput(os.Stderr)
			if got, ok := settle(t, m); !ok || len(want) == 0 || !reflect.DeepEqual(got, want) {
				t.Fatalf("ok = %v, %v, want the daemon's %v", ok, got, want)
			}
			if n := asked.Load(); n != 1 {
				t.Fatalf("the failed request was made %d times", n)
			}
			if !strings.Contains(logged.String(), "usage: settle v2slot:") {
				t.Fatalf("not logged: %q", logged.String())
			}
		})
	}
}

// Only the slot's recorded id names a conversation in the store: what the daemon finds by directory
// can be another session's, and so can a search of the store.
func TestV2SettleDoesNotGuessTheConversation(t *testing.T) {
	for name, tc := range map[string]struct{ recorded, failing string }{
		"no recorded id, the list fails":                  {"", "/api/session"},
		"no recorded id, the listed one's messages fail":  {"", "/api/session/ses_b/message"},
		"the recorded one is gone, the listed one's fail": {"ses_a", "/api/session/ses_b/message"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			d := newV2Daemon(t)
			d.addSession(t, "ses_b", "", "1791931000000", "tool.messages.json")
			m := session.Meta{Name: "v2unmapped", Dir: "/work", Kind: session.KindOpencode, Driver: session.DriverManaged}
			if tc.recorded != "" {
				m = v2Meta(t, tc.recorded)
			}
			writeV2Store(t, "ses_b", "tool.messages.json")
			failRequests(d, 500, onPath(tc.failing))
			if got, _ := settle(t, m); len(got) != 0 {
				t.Fatalf("another conversation's turns: %v", got)
			}
		})
	}
}

// A store that cannot give the whole conversation leaves what the daemon answered.
func TestV2SettleIgnoresAStoreThatLacksTheConversation(t *testing.T) {
	for name, store := range map[string]func(t *testing.T, parent []json.RawMessage, child string){
		"no store": func(*testing.T, []json.RawMessage, string) {},
		"another conversation": func(t *testing.T, parent []json.RawMessage, child string) {
			db := openTestStore(t)
			addStoreSession(t, db, "ses_other", "", 1791931000000, 1791931000000)
			addStoreMessages(t, db, "ses_other", parent)
		},
		"a store that fails part way": func(t *testing.T, parent []json.RawMessage, child string) {
			storeSubagentConversation(t, parent, child, settleChild)
			if _, err := openTestStore(t).Exec(`UPDATE session_v2 SET time_created = 'x' WHERE id = ?`, child); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			d, m, parent, child := subagentConversation(t, settleChild)
			store(t, parent, child)
			failRequests(d, 500, onPath("/api/session/ses_a/message"))
			if got, ok := settle(t, m); !ok || len(got) != 0 {
				t.Fatalf("ok = %v, %v, want the daemon's empty reading", ok, got)
			}
		})
	}
}

// What the daemon did serve stands: a later page failing keeps the first ones, although the store
// has the whole conversation, which may hold less of them.
func TestV2SettleKeepsAPartTheDaemonServed(t *testing.T) {
	var msgs []string
	for i := 0; i < v2PageSize/2+1; i++ {
		msgs = append(msgs, fmt.Sprintf(`{"id":"msg_%03d","type":"assistant","agent":"build","model":{"id":"m","providerID":"stub"},"cost":0.001,"time":{"created":%d,"completed":%d},"content":[{"type":"text","text":"a"}]}`,
			i, 1791931000000+i*2000, 1791931000001+i*2000),
			fmt.Sprintf(`{"id":"usr_%03d","type":"user","text":"u","time":{"created":%d}}`, i, 1791931001000+i*2000))
	}
	t.Setenv("HOME", t.TempDir())
	d := newV2Daemon(t)
	d.addSession(t, "ses_a", "", "1791931000000", "")
	d.messages["ses_a"] = msgs
	m := v2Meta(t, "ses_a")
	whole, _ := settle(t, m)
	db := openTestStore(t)
	addStoreSession(t, db, "ses_a", "", 1791931000000, 1791931000000)
	var raws []json.RawMessage
	for _, s := range msgs {
		raws = append(raws, json.RawMessage(s))
	}
	addStoreMessages(t, db, "ses_a", raws)
	failRequests(d, 500, func(r *http.Request) bool {
		return strings.HasSuffix(r.URL.Path, "/message") && r.URL.Query().Get("cursor") != ""
	})
	turns, _ := readUsageV2(v2TargetFor(m), m)
	if len(turns) == 0 || len(turns) >= len(whole) {
		t.Fatalf("the daemon's reading is not cut: %d of %d turns", len(turns), len(whole))
	}
	if got, ok := settle(t, m); !ok || !reflect.DeepEqual(got, recorded(turns)) {
		t.Fatalf("ok = %v, %d turns, want the daemon's %d", ok, len(got), len(turns))
	}
}

// A store that left out a row it could not decode lacks that row's spend and numbers the turns
// without it, so the settle leaves what the daemon answered, as it does for a store that fails.
func TestV2SettleIgnoresAStoreThatSkippedARow(t *testing.T) {
	for name, damage := range map[string]func(t *testing.T, child string){
		"a conversation message": func(t *testing.T, child string) {
			if _, err := openTestStore(t).Exec(`UPDATE session_message SET data = '{broken' WHERE session_id = 'ses_a' AND type = 'assistant'`); err != nil {
				t.Fatal(err)
			}
		},
		"a part": func(t *testing.T, child string) {
			addStorePart(t, openTestStore(t), "ses_a", "msg_none", 0, `{broken`)
		},
		"a subagent's message": func(t *testing.T, child string) {
			if _, err := openTestStore(t).Exec(`UPDATE session_message SET data = '{broken' WHERE session_id = ? AND type = 'assistant'`, child); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			d, m, parent, child := subagentConversation(t, settleChild)
			storeSubagentConversation(t, parent, child, settleChild)
			damage(t, child)
			failRequests(d, 500, onPath("/api/session/ses_a/message"))
			var logged bytes.Buffer
			log.SetOutput(&logged)
			defer log.SetOutput(os.Stderr)
			if got, ok := settle(t, m); !ok || len(got) != 0 {
				t.Fatalf("ok = %v, %v, want the daemon's empty reading", ok, got)
			}
			if !strings.Contains(logged.String(), "usage: settle v2slot:") {
				t.Fatalf("not logged: %q", logged.String())
			}
		})
	}
}

// A row that does not decode is no reason to hold back what an ordinary pass over the store reads:
// it is not Partial, which would keep a standalone session's usage out of the ledger for as long as
// the row stays.
func TestV2StoreSkippedRowIsNotPartial(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	_, m, parent, child := subagentConversation(t, settleChild)
	storeSubagentConversation(t, parent, child, settleChild)
	if _, err := openTestStore(t).Exec(`UPDATE session_message SET data = '{broken' WHERE session_id = ? AND type = 'assistant' AND id = 'msg_c2'`, child); err != nil {
		t.Fatal(err)
	}
	c, err := storeConversation("ses_a")
	if err != nil || !c.Skipped || c.Partial {
		t.Fatalf("Skipped = %v, Partial = %v, %v", c.Skipped, c.Partial, err)
	}
	if turns, ok := usageOfConv(c, nil, m); !ok || len(turns) == 0 {
		t.Fatalf("ok = %v, %d turns", ok, len(turns))
	}
}
