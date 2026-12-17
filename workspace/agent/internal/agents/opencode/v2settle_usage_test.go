package opencode

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

var settleChild = []string{
	`{"id":"msg_c1","type":"user","text":"task","time":{"created":1791931541420}}`,
	`{"id":"msg_c2","type":"assistant","agent":"general","model":{"id":"m","providerID":"stub"},"cost":0.5,"time":{"created":1791931541430,"completed":1791931541440},"content":[{"type":"text","text":"hi"}]}`,
}

// failPaths answers 500 for the named paths of the fake daemon: an answer, so conversation() does
// not turn to the store by itself.
func failPaths(d *v2Daemon, paths ...string) {
	inner := d.f.srv.Config.Handler
	d.f.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for _, p := range paths {
			if r.URL.Path == p {
				http.Error(w, "nope", http.StatusInternalServerError)
				return
			}
		}
		inner.ServeHTTP(w, r)
	})
}

func settledCost(turns []transcript.Turn) (sum float64) {
	for _, tn := range turns {
		sum += tn.CostUSD
	}
	return sum
}

// A settle has no later pass, so what the daemon fails to serve is read from the store (#6438).
func TestV2SettleReadsTheStoreWhenTheDaemonFails(t *testing.T) {
	for name, path := range map[string]func(child string) string{
		"the conversation's record":   func(string) string { return "/api/session/ses_a" },
		"the conversation's messages": func(string) string { return "/api/session/ses_a/message" },
		"a subagent's record":         func(c string) string { return "/api/session/" + c },
		"a subagent's messages":       func(c string) string { return "/api/session/" + c + "/message" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			d, m, parent, child := subagentConversation(t, settleChild)
			whole, ok := (agentImpl{}).SettleUsage(m)
			if !ok || len(whole) == 0 {
				t.Fatalf("whole reading: ok = %v, %d turns", ok, len(whole))
			}
			storeSubagentConversation(t, parent, child, settleChild)
			failPaths(d, path(child))
			var settler agents.UsageSettler = agentImpl{}
			got, ok := settler.SettleUsage(m)
			if !ok || len(got) != len(whole) || settledCost(got) != settledCost(whole) {
				t.Fatalf("ok = %v, %d turns costing $%v, want %d and $%v", ok, len(got), settledCost(got), len(whole), settledCost(whole))
			}
		})
	}
}

// ownTurn is one more answer of the slot's conversation than the daemon served.
const ownTurn = `{"id":"msg_o","type":"assistant","agent":"build","model":{"id":"m","providerID":"stub"},"cost":9,"time":{"created":1791931999000,"completed":1791931999001},"content":[{"type":"text","text":"more"}]}`

func longer(parent []json.RawMessage) []json.RawMessage {
	return append(parent[:len(parent):len(parent)], json.RawMessage(ownTurn))
}

// A store that cannot give the whole conversation, or gives less or another one, leaves what the
// daemon answered.
func TestV2SettleKeepsTheDaemonsReadingOverAWorseStore(t *testing.T) {
	for name, store := range map[string]func(t *testing.T, parent []json.RawMessage, child string){
		"no store": func(*testing.T, []json.RawMessage, string) {},
		"a store that is behind": func(t *testing.T, parent []json.RawMessage, child string) {
			storeSubagentConversation(t, parent[:1], child, nil)
		},
		"another conversation": func(t *testing.T, parent []json.RawMessage, child string) {
			db := openTestStore(t)
			addStoreSession(t, db, "ses_other", "", 1791931000000, 1791931000000)
			addStoreMessages(t, db, "ses_other", longer(parent))
		},
		"a store that fails part way": func(t *testing.T, parent []json.RawMessage, child string) {
			storeSubagentConversation(t, longer(parent), child, settleChild)
			if _, err := openTestStore(t).Exec(`UPDATE session_v2 SET time_created = 'x' WHERE id = ?`, child); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			d, m, parent, child := subagentConversation(t, settleChild)
			store(t, parent, child)
			failPaths(d, "/api/session/"+child+"/message")
			want, wantOK := readUsageV2(v2TargetFor(m), m)
			if !wantOK || len(want) == 0 {
				t.Fatalf("daemon reading: ok = %v, %d turns", wantOK, len(want))
			}
			got, ok := (agentImpl{}).SettleUsage(m)
			if !ok || len(got) != len(want) || settledCost(got) != settledCost(want) {
				t.Fatalf("ok = %v, %d turns costing $%v, want the daemon's %d and $%v", ok, len(got), settledCost(got), len(want), settledCost(want))
			}
		})
	}
}

func TestV2SettleTakes(t *testing.T) {
	for _, tc := range []struct {
		first, again int
		ok, want     bool
	}{
		{first: 0, again: 0, ok: false, want: false},
		{first: 0, again: 2, ok: false, want: true},
		{first: 5, again: 2, ok: false, want: true},
		{first: 2, again: 2, ok: true, want: true},
		{first: 2, again: 3, ok: true, want: true},
		{first: 3, again: 2, ok: true, want: false},
		{first: 0, again: 0, ok: true, want: false},
	} {
		if got := settleTakes(tc.first, tc.ok, tc.again); got != tc.want {
			t.Errorf("settleTakes(%d, %v, %d) = %v, want %v", tc.first, tc.ok, tc.again, got, tc.want)
		}
	}
}
