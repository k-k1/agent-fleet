package opencode

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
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
			failRequests(d, 500, onPath("/api/session/"+child+suffix))
			turns, _ := readUsageV2(v2TargetFor(m), m)
			want := recorded(turns)
			var logged bytes.Buffer
			log.SetOutput(&logged)
			defer log.SetOutput(os.Stderr)
			if got, ok := settle(t, m); !ok || len(want) == 0 || !reflect.DeepEqual(got, want) {
				t.Fatalf("ok = %v, %v, want the daemon's %v", ok, got, want)
			}
			if !strings.Contains(logged.String(), "usage: settle v2slot:") {
				t.Fatalf("not logged: %q", logged.String())
			}
		})
	}
}

// With no id to name the conversation by, the store is not searched: the newest one in the
// directory can be another session's.
func TestV2SettleDoesNotGuessTheConversation(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	d := newV2Daemon(t)
	m := session.Meta{Name: "v2unmapped", Dir: "/work", Kind: session.KindOpencode, Driver: session.DriverManaged}
	writeV2Store(t, "ses_other", "tool.messages.json")
	failRequests(d, 500, onPath("/api/session"))
	if got, ok := settle(t, m); ok || len(got) != 0 {
		t.Fatalf("ok = %v, %v", ok, got)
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

// A later page failing leaves the first ones: the store replaces them only when it records no less.
func TestV2SettleKeepsMoreThanTheStoreHas(t *testing.T) {
	var msgs []string
	for i := 0; i < v2PageSize/2+1; i++ {
		msgs = append(msgs, fmt.Sprintf(`{"id":"msg_%03d","type":"assistant","agent":"build","model":{"id":"m","providerID":"stub"},"cost":0.001,"tokens":{"input":5,"output":7},"time":{"created":%d,"completed":%d},"content":[{"type":"text","text":"a"}]}`,
			i, 1791931000000+i*2000, 1791931000001+i*2000),
			fmt.Sprintf(`{"id":"usr_%03d","type":"user","text":"u","time":{"created":%d}}`, i, 1791931001000+i*2000))
	}
	// firstPage is what the daemon still serves, with one change.
	firstPage := func(old, new string) []string {
		out := slices.Clone(msgs[:v2PageSize])
		out[0] = strings.Replace(out[0], old, new, 1)
		return out
	}
	for name, stored := range map[string][]string{
		"the store has all":                    msgs,
		"the store is far behind":              msgs[:4],
		"the store lacks the last turn read":   msgs[:v2PageSize-1],
		"the store has an older cost":          firstPage(`"cost":0.001`, `"cost":0.0001`),
		"the store has an older output figure": firstPage(`"output":7`, `"output":1`),
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			d := newV2Daemon(t)
			d.addSession(t, "ses_a", "", "1791931000000", "")
			d.messages["ses_a"] = msgs
			m := v2Meta(t, "ses_a")
			whole, _ := settle(t, m)
			db := openTestStore(t)
			addStoreSession(t, db, "ses_a", "", 1791931000000, 1791931000000)
			var raws []json.RawMessage
			for _, s := range stored {
				raws = append(raws, json.RawMessage(s))
			}
			addStoreMessages(t, db, "ses_a", raws)
			failRequests(d, 500, func(r *http.Request) bool {
				return strings.HasSuffix(r.URL.Path, "/message") && r.URL.Query().Get("cursor") != ""
			})
			turns, _ := readUsageV2(v2TargetFor(m), m)
			want := recorded(turns)
			if name == "the store has all" {
				want = whole
			}
			if len(turns) >= len(whole) {
				t.Fatalf("the daemon's reading is not cut: %d of %d turns", len(turns), len(whole))
			}
			if got, ok := settle(t, m); !ok || !reflect.DeepEqual(got, want) {
				t.Fatalf("ok = %v, %d turns, want %d", ok, len(got), len(want))
			}
		})
	}
}
