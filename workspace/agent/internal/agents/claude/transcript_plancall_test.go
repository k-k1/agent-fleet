package claude

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
)

func TestPlanCallState(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const (
		user    = `{"type":"user","message":{"content":"plan it"}}` + "\n"
		callA   = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"A","name":"ExitPlanMode","input":{}}]}}` + "\n"
		callB   = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"B","name":"ExitPlanMode","input":{}}]}}` + "\n"
		bash    = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"C","name":"Bash","input":{"command":"grep \"ExitPlanMode\""}}]}}` + "\n"
		resultA = `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"A","content":"rejected"}]}}` + "\n"
		prompt  = `{"type":"user","message":{"content":[{"type":"text","text":"go on"}]}}` + "\n"
		side    = `{"type":"user","isSidechain":true,"message":{"content":"go on"}}` + "\n"
		otherR  = `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"C","content":"ok"}]}}` + "\n"
		other   = `{"type":"api-request-blob","message":{"content":[{"type":"tool_use","id":"Z","name":"ExitPlanMode","input":{}}]}}` + "\n"
		stub    = `{"type":"summary"}` + "\n"
		// Records claude writes itself, which can land while the dialog is up.
		meta    = `{"type":"user","isMeta":true,"message":{"content":"Caveat: the messages below were generated"}}` + "\n"
		summary = `{"type":"user","isCompactSummary":true,"message":{"content":"This session is being continued"}}` + "\n"
		notice  = `{"type":"user","message":{"content":"<task-notification>done</task-notification>"}}` + "\n"
		spaced  = `{"type": "user", "message": {"content": "go on"}}` + "\n"
		spacedM = `{"type": "user", "isMeta": true, "message": {"content": "caveat"}}` + "\n"
		noticeB = `{"type":"user","message":{"content":[{"type":"text","text":"<task-notification>done</task-notification>"}]}}` + "\n"
	)
	for name, c := range map[string]struct {
		files        []string // newest first
		open, closed bool
	}{
		"open":                         {[]string{user + callA}, true, false},
		"open, other records after it": {[]string{user + callA + bash + otherR + side + other}, true, false},
		"answered":                     {[]string{user + callA + resultA}, false, true},
		"answered, then another plan":  {[]string{user + callA + resultA + callB}, false, true},
		"another plan after it":        {[]string{user + callA + callB}, false, true},
		"a prompt after it":            {[]string{user + callA + user}, false, true},
		"a prompt block after it":      {[]string{user + callA + prompt}, false, true},
		"a meta record after it":       {[]string{user + callA + meta}, true, false},
		"a summary record after it":    {[]string{user + callA + summary}, true, false},
		"a notification after it":      {[]string{user + callA + notice}, true, false},
		"a notification block":         {[]string{user + callA + noticeB}, true, false},
		"a notification, then answer":  {[]string{user + callA + notice + resultA}, false, true},
		"a notification, then prompt":  {[]string{user + callA + notice + user}, false, true},
		"a prompt written with spaces": {[]string{user + callA + spaced}, false, true},
		"a meta record with spaces":    {[]string{user + callA + spacedM}, true, false},
		"a plan before it":             {[]string{user + callB + user + callA}, true, false},
		"no such call":                 {[]string{user}, false, false},
		"no file":                      {nil, false, false},
		"unfinished line":              {[]string{user + callA + `{"type"`}, false, false},
		"broken line":                  {[]string{user + callA + "{\n"}, false, false},
		"answered, unfinished line":    {[]string{user + callA + resultA + `{"type"`}, false, true},
		"newer stub":                   {[]string{stub, user + callA}, true, false},
		"call in an older file":        {[]string{user, user + callA}, false, false},
		"answer in another file":       {[]string{user + callA, user + resultA}, false, true},
		"another file unreadable":      {[]string{user + callA, "dir"}, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := t.TempDir()
			t.Setenv("CLAUDE_CONFIG_DIR", cfg)
			now := time.Now()
			for i, body := range c.files {
				p := filepath.Join(cfg, "projects", string(rune('a'+i)), "sid.jsonl")
				if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
					t.Fatal(err)
				}
				var err error
				if body == "dir" {
					err = os.Mkdir(p, 0o700)
				} else {
					err = os.WriteFile(p, []byte(body), 0o600)
				}
				if err != nil {
					t.Fatal(err)
				}
				at := now.Add(-time.Duration(i) * time.Minute)
				if err := os.Chtimes(p, at, at); err != nil {
					t.Fatal(err)
				}
			}
			if open, closed := PlanCallState("sid", "A"); open != c.open || closed != c.closed {
				t.Errorf("open %v, closed %v", open, closed)
			}
		})
	}
	if open, closed := PlanCallState("sid", ""); open || closed {
		t.Error("no id")
	}
}

func TestPlanCallStateWithDelayedCall(t *testing.T) {
	const (
		user       = `{"type":"user","timestamp":"2026-12-18T00:00:00.000Z","message":{"content":"plan it"}}` + "\n"
		newPrompt  = `{"type":"user","timestamp":"2026-12-18T00:00:02.000Z","message":{"content":"plan again"}}` + "\n"
		ambiguous  = `{"type":"user","timestamp":"2026-12-18T00:00:01Z","message":{"content":"plan again"}}` + "\n"
		untimed    = `{"type":"user","message":{"content":"plan again"}}` + "\n"
		oldCall    = `{"type":"assistant","timestamp":"2026-12-18T00:00:00.500Z","message":{"content":[{"type":"tool_use","id":"old","name":"ExitPlanMode"}]}}` + "\n"
		newCall    = `{"type":"assistant","timestamp":"2026-12-18T00:00:02.000Z","message":{"content":[{"type":"tool_use","id":"new","name":"ExitPlanMode"}]}}` + "\n"
		result     = `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"A","content":"rejected"}]}}` + "\n"
		attachment = `{"type":"attachment"}` + "\n"
		// Written by claude itself after the hook, while the dialog is up.
		notice = `{"type":"user","timestamp":"2026-12-18T00:00:02.000Z","message":{"content":"<task-notification>done</task-notification>"}}` + "\n"
		meta   = `{"type":"user","isMeta":true,"timestamp":"2026-12-18T00:00:02.000Z","message":{"content":"caveat"}}` + "\n"
	)
	for name, c := range map[string]struct {
		hook, original, restarted string
		open, closed              bool
	}{
		"waiting with its hook":          {"A", user + attachment, "", true, false},
		"after an earlier plan":          {"A", user + oldCall + attachment, "", true, false},
		"no hook":                        {"", user, "", false, false},
		"hook for another call":          {"B", user, "", false, false},
		"result with no call record":     {"A", user + result, "", false, true},
		"result under the restarted id":  {"A", user, user + result, false, true},
		"notification after the hook":    {"A", user + notice, "", true, false},
		"meta record after the hook":     {"A", user + meta, "", true, false},
		"newer prompt after restart":     {"A", user, newPrompt, false, false},
		"prompt within timestamp window": {"A", user + ambiguous, "", false, false},
		"untimed prompt":                 {"A", user + untimed, "", false, false},
		"newer plan":                     {"A", user + newCall, "", false, false},
		"partial transcript on restart":  {"A", user, `{"type"`, false, false},
		"no conversation":                {"A", attachment, "", false, false},
	} {
		t.Run(name, func(t *testing.T) {
			const sid = "slot"
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("CLAUDE_CONFIG_DIR", home)
			if c.hook != "" {
				status.WritePendingPlanCall(sid, "# Plan", c.hook)
				at := time.Date(2026, 12, 18, 0, 0, 1, 500_000_000, time.UTC)
				if err := os.Chtimes(filepath.Join(home, ".local", "state", "agent-fleet", "pending-plan", sid+".md"), at, at); err != nil {
					t.Fatal(err)
				}
			}
			project := filepath.Join(home, "projects", "project")
			if err := os.MkdirAll(project, 0o700); err != nil {
				t.Fatal(err)
			}
			for id, body := range map[string]string{sid: c.original, "restarted": c.restarted} {
				if body != "" {
					if err := os.WriteFile(filepath.Join(project, id+".jsonl"), []byte(body), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			if c.restarted != "" {
				sids.Write(sid, "restarted")
			}
			if open, closed := PlanCallState(sid, "A"); open != c.open || closed != c.closed {
				t.Errorf("open %v, closed %v; want open %v, closed %v", open, closed, c.open, c.closed)
			}
		})
	}
}

// The transcript the session's cwd points to ends the usual search, and is then remembered. The
// answer can be in a file that search never looks at.
func TestPlanCallStateLooksInEveryProject(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", cfg)
	m := session.Meta{Name: "s", Dir: t.TempDir(), Kind: session.KindClaude}
	session.WriteMeta(m)
	session.ReadMeta(m.Name)
	sid := session.UUID(m.Dir, m.Name)
	write := func(project, body string) {
		t.Helper()
		p := filepath.Join(cfg, "projects", project, sid+".jsonl")
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	const call = `{"type":"user","message":{"content":"plan it"}}` + "\n" +
		`{"type":"assistant","message":{"content":[{"type":"tool_use","id":"A","name":"ExitPlanMode","input":{}}]}}` + "\n"
	write("-elsewhere", `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"A","content":"rejected"}]}}`+"\n")
	write(projectKey(m.Dir), call)
	if got := jsonlPaths(sid); len(got) != 1 || filepath.Base(filepath.Dir(got[0])) != projectKey(m.Dir) {
		t.Fatalf("the usual search found %q: this test no longer shows its gap", got)
	}
	if open, closed := PlanCallState(sid, "A"); open || !closed {
		t.Errorf("open %v, closed %v", open, closed)
	}
	write("-elsewhere", `{"type":"summary"}`+"\n")
	if open, closed := PlanCallState(sid, "A"); !open || closed {
		t.Errorf("without the answer: open %v, closed %v", open, closed)
	}
}

// A file or a line past the limit is not held in memory, and proves nothing it might have shown.
func TestPlanCallStateLimits(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const (
		call   = `{"type":"user","message":{"content":"plan it"}}` + "\n" + `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"A","name":"ExitPlanMode","input":{}}]}}` + "\n"
		result = `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"A","content":"rejected"}]}}` + "\n"
	)
	long := `{"type":"system","text":"` + strings.Repeat("x", 200<<10) + `"}` + "\n" // longer than the read buffer
	oldFile, oldLine := planCallFileMax, planCallLineMax
	t.Cleanup(func() { planCallFileMax, planCallLineMax = oldFile, oldLine })
	for name, c := range map[string]struct {
		body         string
		file         int64
		line         int
		open, closed bool
	}{
		"within both":            {long + call, oldFile, oldLine, true, false},
		"a long line":            {long + call, oldFile, 100 << 10, false, false},
		"a long line after it":   {call + long, oldFile, 100 << 10, false, false},
		"closed before the line": {call + result + long, oldFile, 100 << 10, false, true},
		"a long file":            {call + long, 100 << 10, oldLine, false, false},
		"cut between two lines":  {call + result, int64(len(call)), oldLine, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			planCallFileMax, planCallLineMax = c.file, c.line
			cfg := t.TempDir()
			t.Setenv("CLAUDE_CONFIG_DIR", cfg)
			p := filepath.Join(cfg, "projects", "p", "sid.jsonl")
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(c.body), 0o600); err != nil {
				t.Fatal(err)
			}
			if open, closed := PlanCallState("sid", "A"); open != c.open || closed != c.closed {
				t.Errorf("open %v, closed %v", open, closed)
			}
		})
	}
}

// A plan written again keeps its call id, so only the stamp of the call's record says whether a key
// typed at 00:00:10 could have met it.
func TestPlanCallWrittenAfter(t *testing.T) {
	const (
		user   = `{"type":"user","timestamp":"2026-12-18T00:00:00Z","message":{"content":"plan it"}}` + "\n"
		before = `{"type":"assistant","timestamp":"2026-12-18T00:00:05.000Z","message":{"content":[{"type":"tool_use","id":"A","name":"ExitPlanMode"}]}}` + "\n"
		after  = `{"type":"assistant","timestamp":"2026-12-18T00:00:20.000Z","message":{"content":[{"type":"tool_use","id":"A","name":"ExitPlanMode"}]}}` + "\n"
		within = `{"type":"assistant","timestamp":"2026-12-18T00:00:10Z","message":{"content":[{"type":"tool_use","id":"A","name":"ExitPlanMode"}]}}` + "\n"
		bare   = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"A","name":"ExitPlanMode"}]}}` + "\n"
		other  = `{"type":"assistant","timestamp":"2026-12-18T00:00:20.000Z","message":{"content":[{"type":"tool_use","id":"B","name":"ExitPlanMode"}]}}` + "\n"
	)
	key := time.Date(2026, 12, 18, 0, 0, 10, 0, time.UTC)
	for name, c := range map[string]struct {
		files []string // newest first
		id    string
		want  bool
	}{
		"stamped after the key":           {[]string{user + after}, "A", true},
		"stamped before the key":          {[]string{user + before}, "A", false},
		"within the stamp's precision":    {[]string{user + within}, "A", false},
		"written again later":             {[]string{user + before + after}, "A", false},
		"unstamped":                       {[]string{user + bare}, "A", false},
		"another call is later":           {[]string{user + other}, "A", false},
		"no call":                         {[]string{user}, "A", false},
		"no id":                           {[]string{user + after}, "", false},
		"the earlier one in another file": {[]string{user + after, user + before}, "A", false},
		"another file unreadable":         {[]string{user + after, "dir"}, "A", false},
		"unfinished line":                 {[]string{user + after + `{"type"`}, "A", false},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := t.TempDir()
			t.Setenv("HOME", t.TempDir())
			t.Setenv("CLAUDE_CONFIG_DIR", cfg)
			now := time.Now()
			for i, body := range c.files {
				p := filepath.Join(cfg, "projects", string(rune('a'+i)), "sid.jsonl")
				if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
					t.Fatal(err)
				}
				if body == "dir" {
					if err := os.Mkdir(p, 0o700); err != nil {
						t.Fatal(err)
					}
					continue
				}
				if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
					t.Fatal(err)
				}
				mt := now.Add(-time.Duration(i) * time.Minute)
				if err := os.Chtimes(p, mt, mt); err != nil {
					t.Fatal(err)
				}
			}
			if got := PlanCallWrittenAfter("sid", c.id, key); got != c.want {
				t.Errorf("got %v, want %v", got, c.want)
			}
		})
	}
}
