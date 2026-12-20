package sessionx

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// A plan call claude recorded with no plan text (#6520) through /messages: the card must come once,
// decided, at the call's own idx, whichever poll sees the call or the result first.
func TestMessagesDeliversABodilessPlanWhenItsResultLands(t *testing.T) {
	home := withTempHome(t)
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	dir := t.TempDir()
	const name = "plan_body_sess"
	session.WriteMeta(session.Meta{Name: name, Dir: dir, Kind: session.KindClaude})
	sid := session.UUID(dir, name)
	jsonl := filepath.Join(home, ".claude", "projects", "p", sid+".jsonl")

	const (
		prompt = `{"type":"user","timestamp":"2026-12-20T10:00:00Z","message":{"role":"user","content":"plan it"}}`
		call   = `{"type":"assistant","timestamp":"2026-12-20T10:00:05Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"p1","name":"ExitPlanMode","input":{}}]}}`
		result = `{"type":"user","timestamp":"2026-12-20T10:03:00Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"p1","content":"User has approved your plan. You can now start coding."}]},"toolUseResult":{"plan":"# The plan\n- one","filePath":"/x/plans/a.md"}}`
		again  = `{"type":"user","timestamp":"2026-12-20T10:05:00Z","message":{"role":"user","content":"never mind"}}`
		after  = `{"type":"assistant","timestamp":"2026-12-20T10:03:09Z","message":{"role":"assistant","content":[{"type":"text","text":"on it"}]}}`
	)
	write := func(lines ...string) { writeFile(t, jsonl, strings.Join(lines, "\n")+"\n") }
	poll := func(query string) (turns []map[string]any, cursor int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/sessions/"+name+"/messages?"+query, nil)
		req.SetPathValue("name", name)
		rec := httptest.NewRecorder()
		HandleSessionMessages(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("?%s: status = %d, body = %s", query, rec.Code, rec.Body.String())
		}
		var out struct {
			Messages []map[string]any `json:"messages"`
			Cursor   int              `json:"cursor"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Messages, out.Cursor
	}
	planOf := func(turns []map[string]any) map[string]any {
		for _, tn := range turns {
			parts, _ := tn["parts"].([]any)
			for _, p := range parts {
				if m, _ := p.(map[string]any); m["kind"] == "plan" {
					return m
				}
			}
		}
		return nil
	}

	// The poll ends before the decision: no card yet, and the cursor stays at the call's line.
	write(prompt, call)
	turns, cursor := poll("since=0")
	if planOf(turns) != nil || cursor != 1 {
		t.Fatalf("open call: plan = %v, cursor = %d, want no card and the cursor held at 1", planOf(turns), cursor)
	}
	// Its own tool trace is not shown in its place either.
	for _, tn := range turns {
		if parts, _ := tn["parts"].([]any); len(parts) > 0 && tn["role"] == "assistant" {
			t.Errorf("an assistant turn is shown for the open call: %v", tn)
		}
	}

	// The decision lands. The pending record is gone (nothing was ever written here), which is the
	// interleaving where a card that depended on matching it would come back empty.
	write(prompt, call, result)
	turns, cursor = poll("since=" + itoa(cursor))
	p := planOf(turns)
	if p == nil || p["plan"] != "# The plan\n- one" || !strings.HasPrefix(p["answer"].(string), "User has approved") {
		t.Fatalf("decided call: plan part = %v, want the body and the verdict", p)
	}
	if cursor != 3 {
		t.Errorf("cursor = %d, want 3 once the card is out", cursor)
	}

	// A backward page that ends between the call and its result still gets the body.
	write(prompt, call, result, after)
	turns, _ = poll("before=2&limit=1")
	if p := planOf(turns); p == nil || p["plan"] != "# The plan\n- one" {
		t.Errorf("page holding only the call: plan part = %v, want the body from the line after the window", p)
	}

	// A call the conversation left without a result is the tool line it used to be.
	write(prompt, call, again)
	turns, cursor = poll("since=0")
	if planOf(turns) != nil || cursor != 3 {
		t.Errorf("abandoned call: plan = %v, cursor = %d, want no card and the cursor at the end", planOf(turns), cursor)
	}
	if got := findToolOf(turns, "ExitPlanMode"); !got {
		t.Errorf("abandoned call: no ExitPlanMode tool line in %v", turns)
	}
}

func findToolOf(turns []map[string]any, tool string) bool {
	for _, tn := range turns {
		parts, _ := tn["parts"].([]any)
		for _, p := range parts {
			if m, _ := p.(map[string]any); m["kind"] == "tool" && m["tool"] == tool {
				return true
			}
		}
	}
	return false
}
