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

// Records of a plan call claude wrote with no plan text (#6520).
const (
	bodilessPrompt = `{"type":"user","timestamp":"2026-12-20T10:00:00Z","message":{"role":"user","content":"plan it"}}`
	bodilessCall   = `{"type":"assistant","timestamp":"2026-12-20T10:00:05Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"p1","name":"ExitPlanMode","input":{}}]}}`
	bodilessResult = `{"type":"user","timestamp":"2026-12-20T10:03:00Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"p1","content":"User has approved your plan. You can now start coding."}]},"toolUseResult":{"plan":"# The plan\n- one","filePath":"/x/plans/a.md"}}`
	bodilessAgain  = `{"type":"user","timestamp":"2026-12-20T10:05:00Z","message":{"role":"user","content":"never mind"}}`
	bodilessText   = `{"type":"assistant","timestamp":"2026-12-20T10:03:09Z","message":{"role":"assistant","content":[{"type":"text","text":"on it"}]}}`
	bodilessLater  = `{"type":"assistant","timestamp":"2026-12-20T10:00:09Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"b1","name":"Bash","input":{"command":"ls"}}]}}`
)

type bodilessPlanFixture struct {
	write func(lines ...string)
	poll  func(query string) (turns []map[string]any, cursor int)
}

// newBodilessPlanFixture is a claude session whose transcript the test writes line by line, polled
// through /messages. alive makes tmux report the session up (the pane is only stubbed).
func newBodilessPlanFixture(t *testing.T, alive bool) bodilessPlanFixture {
	t.Helper()
	home := withTempHome(t)
	const name = "plan_body_sess"
	if alive {
		// Before the meta: the stub gives the test its own sessions directory.
		fakeTmuxOnlyFor(t, session.TmuxName(name))
	}
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, ".claude"))
	dir := t.TempDir()
	session.WriteMeta(session.Meta{Name: name, Dir: dir, Kind: session.KindClaude})
	sid := session.UUID(dir, name)
	jsonl := filepath.Join(home, ".claude", "projects", "p", sid+".jsonl")
	return bodilessPlanFixture{
		write: func(lines ...string) { writeFile(t, jsonl, strings.Join(lines, "\n")+"\n") },
		poll: func(query string) ([]map[string]any, int) {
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
				Alive    bool             `json:"alive"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
			if out.Alive != alive {
				t.Fatalf("alive = %v, want %v: the fixture does not say what the test thinks", out.Alive, alive)
			}
			return out.Messages, out.Cursor
		},
	}
}

func bodilessPartOf(turns []map[string]any, kind string) map[string]any {
	for _, tn := range turns {
		parts, _ := tn["parts"].([]any)
		for _, p := range parts {
			if m, _ := p.(map[string]any); m["kind"] == kind {
				return m
			}
		}
	}
	return nil
}

func turnIdxs(turns []map[string]any) []int {
	var out []int
	for _, tn := range turns {
		i, _ := tn["idx"].(float64)
		out = append(out, int(i))
	}
	return out
}

// Through /messages in a live session: the card must come once, decided, at the call's own idx,
// whichever poll sees the call or the result first.
func TestMessagesDeliversABodilessPlanWhenItsResultLands(t *testing.T) {
	f := newBodilessPlanFixture(t, true)

	// The poll ends before the decision: no card yet, and the cursor stays at the call's line.
	f.write(bodilessPrompt, bodilessCall)
	turns, cursor := f.poll("since=0")
	if bodilessPartOf(turns, "plan") != nil || bodilessPartOf(turns, "tool") != nil || cursor != 1 {
		t.Fatalf("open call: turns = %v, cursor = %d, want only the prompt and the cursor held at 1", turns, cursor)
	}

	// The decision lands. Nothing was ever written to the pending record here, which is the
	// interleaving where a card that depended on it would come back empty.
	f.write(bodilessPrompt, bodilessCall, bodilessResult)
	turns, cursor = f.poll("since=" + itoa(cursor))
	p := bodilessPartOf(turns, "plan")
	if p == nil || p["plan"] != "# The plan\n- one" || !strings.HasPrefix(p["answer"].(string), "User has approved") {
		t.Fatalf("decided call: plan part = %v, want the body and the verdict", p)
	}
	if cursor != 3 {
		t.Errorf("cursor = %d, want 3 once the card is out", cursor)
	}

	// A backward page that ends between the call and its result still gets the body.
	f.write(bodilessPrompt, bodilessCall, bodilessResult, bodilessText)
	turns, _ = f.poll("before=2&limit=1")
	if p := bodilessPartOf(turns, "plan"); p == nil || p["plan"] != "# The plan\n- one" {
		t.Errorf("page holding only the call: plan part = %v, want the body from the line after the window", p)
	}
}

// The poll that comes back for a held call can have more than the response cap (1 MiB) written
// after it: the call is older than the cap then, and its card still has to come back.
func TestMessagesDeliversAHeldBodilessPlanBeyondTheResponseCap(t *testing.T) {
	f := newBodilessPlanFixture(t, true)
	f.write(bodilessPrompt, bodilessCall)
	_, cursor := f.poll("since=0")
	if cursor != 1 {
		t.Fatalf("cursor = %d, want 1", cursor)
	}
	big := `{"type":"assistant","timestamp":"2026-12-20T10:04:00Z","message":{"role":"assistant","content":[{"type":"text","text":"` + strings.Repeat("x", 300<<10) + `"}]}}`
	f.write(bodilessPrompt, bodilessCall, bodilessResult, big, big, big, big, big)
	turns, cursor := f.poll("since=1")
	p := bodilessPartOf(turns, "plan")
	if p == nil || p["plan"] != "# The plan\n- one" || !strings.HasPrefix(p["answer"].(string), "User has approved") {
		t.Fatalf("plan part = %v, want the body and the verdict although it is older than the cap", p)
	}
	if cursor != 8 {
		t.Errorf("cursor = %d, want 8", cursor)
	}
	// It comes back at the line it was held at, not at the end.
	for _, tn := range turns {
		if parts, _ := tn["parts"].([]any); len(parts) > 0 {
			if m, _ := parts[0].(map[string]any); m["kind"] == "plan" && tn["idx"] != float64(1) {
				t.Errorf("the plan card is at idx %v, want 1", tn["idx"])
			}
		}
	}
}

// A line that follows the held call is not sent ahead of it: the client puts a turn it did not hold
// at the end, so the card would come back after the lines that followed it.
func TestMessagesSendsNothingPastAHeldBodilessPlan(t *testing.T) {
	f := newBodilessPlanFixture(t, true)
	f.write(bodilessPrompt, bodilessCall, bodilessLater)
	turns, cursor := f.poll("since=0")
	if got := turnIdxs(turns); len(got) != 1 || got[0] != 0 || cursor != 1 {
		t.Fatalf("turns %v, cursor %d, want the prompt alone and the cursor at 1", got, cursor)
	}
	f.write(bodilessPrompt, bodilessCall, bodilessLater, bodilessResult)
	turns, cursor = f.poll("since=1")
	if got := turnIdxs(turns); len(got) != 2 || got[0] != 1 || got[1] != 2 || cursor != 4 {
		t.Fatalf("turns %v, cursor %d, want the card at 1 before the line at 2", got, cursor)
	}
}

// A page that cannot hold the cursor shows the tool line main showed, so a result written later is
// not owed a card that was never delivered.
func TestMessagesBackwardPageShowsTheToolLineOfAnOpenBodilessPlan(t *testing.T) {
	f := newBodilessPlanFixture(t, true)
	lines := []string{bodilessPrompt, bodilessCall}
	for i := 0; i < 5; i++ {
		lines = append(lines, bodilessLater)
	}
	f.write(lines...)
	// A page that ends at the newest line (before = the line count) cannot hold the cursor either.
	for _, query := range []string{"before=3&limit=2", "before=7&limit=6"} {
		turns, _ := f.poll(query)
		idxTool := map[int]string{}
		for _, tn := range turns {
			parts, _ := tn["parts"].([]any)
			for _, p := range parts {
				if m, _ := p.(map[string]any); m["kind"] == "tool" {
					i, _ := tn["idx"].(float64)
					idxTool[int(i)], _ = m["tool"].(string)
				}
			}
		}
		if bodilessPartOf(turns, "plan") != nil || idxTool[1] != "ExitPlanMode" || idxTool[2] != "Bash" {
			t.Errorf("?%s: tool lines by idx = %v, want the ExitPlanMode line at 1 and the Bash line after it at 2", query, idxTool)
		}
	}
}

// A session that stopped with the dialog open writes no result: the tool line it used to be, and
// the cursor moves on.
func TestMessagesStoppedSessionShowsTheToolLineOfAnOpenBodilessPlan(t *testing.T) {
	f := newBodilessPlanFixture(t, false)
	f.write(bodilessPrompt, bodilessCall)
	turns, cursor := f.poll("since=0")
	if bodilessPartOf(turns, "plan") != nil || bodilessPartOf(turns, "tool") == nil || cursor != 2 {
		t.Errorf("turns = %v, cursor = %d, want the ExitPlanMode tool line and the cursor at 2", turns, cursor)
	}
}

// A call the conversation went on past without a result, in a live session, is the tool line too.
func TestMessagesAbandonedBodilessPlanShowsTheToolLine(t *testing.T) {
	f := newBodilessPlanFixture(t, true)
	f.write(bodilessPrompt, bodilessCall, bodilessAgain)
	turns, cursor := f.poll("since=0")
	if bodilessPartOf(turns, "plan") != nil || bodilessPartOf(turns, "tool") == nil || cursor != 3 {
		t.Errorf("turns = %v, cursor = %d, want the ExitPlanMode tool line and the cursor at the end", turns, cursor)
	}
}
