//go:build contract

// The store reader (v2store.go) against the API of the REAL opencode 2 binary on PATH, for one
// conversation the same serve wrote. opencode's schema is private: this is what turns red when
// it moves again. Same stub provider and skip rules as contract_v2state_test.go.
//
//	PATH=<dir with opencode 2>:$PATH go test -tags contract -run V2Store ./internal/agents/opencode/
package opencode

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// asJSON is v as generic JSON, so raw fields compare by value and not by their spelling.
func asJSON(t *testing.T, v any) any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestContractV2StoreReadsWhatTheAPIAnswers(t *testing.T) {
	// part_rows=false is opencode's own switch back to whole-message writes (content inline).
	for name, extra := range map[string]map[string]any{
		"part rows": nil,
		"inline":    {"experimental": map[string]any{"part_rows": false}},
	} {
		t.Run(name, func(t *testing.T) {
			stub, addr, dir := startStubbedV2With(t, extra)
			ses, err := serveCreateSession(addr, dir, "store")
			if err != nil {
				t.Fatal(err)
			}
			m := session.Meta{Name: "v2storecontract", Dir: dir, Kind: session.KindOpencode, Driver: session.DriverManaged}
			sids.Write(session.UUID(m.Dir, m.Name), ses)
			t.Cleanup(func() { sids.Remove(session.UUID(m.Dir, m.Name)) })
			for _, prompt := range []string{"hello TOOL", "hello THINK", "please SPAWN", "please FAIL"} {
				req, err := newTurnRequest(addr, ses, agents.TurnInput{Prompt: prompt})
				if err != nil {
					t.Fatal(err)
				}
				res, err := sendTurn(addr, ses, req, agents.ThreadSettings{Model: "stub/m"})
				if err != nil {
					t.Fatalf("turn %q: %v", prompt, err)
				}
				res.Body.Close()
			}

			api := apiTarget{Addr: addr, Client: serveClient}
			live, err := api.conversation(m)
			if err != nil || live.Info == nil {
				t.Fatalf("the API's conversation: %+v %v", live.Info, err)
			}
			stored, err := apiTarget{offline: true}.conversation(m)
			if err != nil || stored.Info == nil {
				t.Fatalf("the store's conversation: %+v %v", stored.Info, err)
			}

			seen := map[string]bool{}
			for _, mm := range live.Msgs {
				for _, c := range mm.Content {
					seen[c.Type] = true
					if c.Type == "tool" {
						seen["tool "+c.Name+" "+c.State.Status] = true
					}
				}
			}
			for _, want := range []string{"text", "reasoning", "tool shell completed", "tool subagent completed"} {
				if !seen[want] {
					t.Fatalf("the API's conversation has no %q, so the comparison proves less than it claims (stub log %q)", want, stub.log)
				}
			}
			if len(live.Kids) != 1 {
				t.Fatalf("subagent conversations = %d, want 1", len(live.Kids))
			}

			db, err := openV2Store()
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			var rows int
			if err := db.QueryRow(`SELECT COUNT(*) FROM session_part WHERE session_id = ?`, ses).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			if (rows > 0) != (extra == nil) {
				t.Fatalf("session_part rows = %d: opencode no longer writes content where this test expects it", rows)
			}

			if a, s := asJSON(t, live.Msgs), asJSON(t, stored.Msgs); !reflect.DeepEqual(a, s) {
				t.Errorf("messages differ\nstore: %v\n  api: %v", s, a)
			}
			if len(stored.Kids) != 1 || !reflect.DeepEqual(asJSON(t, live.Kids), asJSON(t, stored.Kids)) {
				t.Errorf("subagent conversations differ\nstore: %v\n  api: %v", asJSON(t, stored.Kids), asJSON(t, live.Kids))
			}
			if a, s := asJSON(t, v2Turns(live, true)), asJSON(t, v2Turns(stored, true)); !reflect.DeepEqual(a, s) {
				t.Errorf("turns differ\nstore: %v\n  api: %v", s, a)
			}

			// The store is read again only when its rows sum up differently (storeStamp): the
			// schema has to allow the sum, and a turn has to move it.
			_, before, _, err := storeRead(ses)
			if err != nil || before == 0 {
				t.Fatalf("the store cannot be summed up, so every poll reads it again: stamp %d, %v", before, err)
			}
			if _, again, _, err := storeRead(ses); err != nil || again != before {
				t.Errorf("an idle conversation's stamp moved: %d -> %d, %v", before, again, err)
			}
			req, err := newTurnRequest(addr, ses, agents.TurnInput{Prompt: "hello again"})
			if err != nil {
				t.Fatal(err)
			}
			res, err := sendTurn(addr, ses, req, agents.ThreadSettings{Model: "stub/m"})
			if err != nil {
				t.Fatal(err)
			}
			res.Body.Close()
			later, after, _, err := storeRead(ses)
			if err != nil || after == before || len(later) <= len(stored.Msgs) {
				t.Errorf("a new turn was not read: stamp %d -> %d, %d -> %d messages, %v",
					before, after, len(stored.Msgs), len(later), err)
			}

			// A fork copies the rows under new message ids.
			fork, err := serveForkSession(addr, ses, "")
			if err != nil {
				t.Fatal(err)
			}
			apiFork, err := api.messages(fork)
			if err != nil {
				t.Fatal(err)
			}
			storedFork, err := storeMessages(fork)
			if err != nil {
				t.Fatal(err)
			}
			if a, s := asJSON(t, apiFork), asJSON(t, storedFork); len(apiFork) == 0 || !reflect.DeepEqual(a, s) {
				t.Errorf("forked messages differ\nstore: %v\n  api: %v", s, a)
			}
		})
	}
}

// The premise of CheckForkSource: the real serve refuses to fork a conversation with no message,
// and forks one that holds only a settings switch.
func TestContractV2StoreForkOfAnEmptyConversation(t *testing.T) {
	_, addr, dir := startStubbedV2(t)
	for _, tc := range []struct {
		name     string
		switches bool
		empty    bool
	}{{"no message", false, true}, {"a settings switch only", true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			ses, err := serveCreateSession(addr, dir, "fork")
			if err != nil {
				t.Fatal(err)
			}
			if tc.switches {
				if err := applyV2Settings(addr, ses, agents.ThreadSettings{Mode: "plan", Model: "stub/m"}); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := serveForkSession(addr, ses, ""); (err != nil) != tc.empty {
				t.Errorf("fork: %v; refused want %v", err, tc.empty)
			}
			for where, api := range map[string]apiTarget{
				"serve": {Addr: addr, Client: serveClient},
				"store": {offline: true},
			} {
				if got := api.conversationEmpty(ses); got != tc.empty {
					t.Errorf("conversationEmpty on the %s = %v; want %v", where, got, tc.empty)
				}
			}
		})
	}
}
