package claude

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPlanCallState(t *testing.T) {
	const (
		user    = `{"type":"user","message":{"content":"plan it"}}` + "\n"
		callA   = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"A","name":"ExitPlanMode","input":{}}]}}` + "\n"
		callB   = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"B","name":"ExitPlanMode","input":{}}]}}` + "\n"
		bash    = `{"type":"assistant","message":{"content":[{"type":"tool_use","id":"C","name":"Bash","input":{"command":"grep \"ExitPlanMode\""}}]}}` + "\n"
		resultA = `{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"A","content":"rejected"}]}}` + "\n"
		other   = `{"type":"api-request-blob","message":{"content":[{"type":"tool_use","id":"Z","name":"ExitPlanMode","input":{}}]}}` + "\n"
		stub    = `{"type":"summary"}` + "\n"
	)
	for name, c := range map[string]struct {
		files          []string // newest first
		open, answered bool
	}{
		"open":                         {[]string{user + callA}, true, false},
		"open, other records after it": {[]string{user + callA + bash + other}, true, false},
		"answered":                     {[]string{user + callA + resultA}, false, true},
		"answered, then another plan":  {[]string{user + callA + resultA + callB}, false, true},
		"another plan after it":        {[]string{user + callA + callB}, false, false},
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
			if open, answered := PlanCallState("sid", "A"); open != c.open || answered != c.answered {
				t.Errorf("open %v, answered %v", open, answered)
			}
		})
	}
	if open, answered := PlanCallState("sid", ""); open || answered {
		t.Error("no id")
	}
}
