package sessionx

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func TestListSessionsTerminalPaneFacts(t *testing.T) {
	fakeTmuxListSessionsAlive(t, "")
	t.Setenv("AF_TMUX_SOCKET", "")
	calls := filepath.Join(t.TempDir(), "calls")
	t.Setenv("FACTS_CALLS", calls)
	script := `#!/bin/sh
if [ "$1" = -u ]; then shift; fi
case "$1" in
  list-sessions) printf '%s\n' claude_shell1 claude_ssm1 claude_agent1 ;;
  list-panes)
    if [ "$2" != -a ]; then exit 0; fi
    printf '%s\n' "$*" >> "$FACTS_CALLS"
    case "$FACTS_MODE" in
      fail) exit 1 ;;
      hang) exec /bin/sleep 4 ;;
    esac
    printf '%s' "$FACTS_ROWS"
    ;;
esac
`
	if err := os.WriteFile(filepath.Join(os.Getenv("PATH"), "tmux"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FACTS_ROWS", "claude_shell1\t1700000000\t1700000001\thost.example\thost\tsleep\t/work|dir\tpipe|tab\tbell\a\x1b"+strings.Repeat("界", SessionTitleMaxRunes)+"\n"+
		"claude_ssm1\t0\tbad\thost.example\thost\tsession-manager-plugin\t/home/dev\thost\n"+
		"claude_agent1\t1700000000\t1700000001\thost.example\thost\tnode\t/work\tagent\n"+
		"claude_stopped1\t1700000000\t1700000001\thost.example\thost\tbash\t/work\tstale\n")
	for name, kind := range map[string]string{"shell1": "shell", "ssm1": "ssm", "agent1": "claude", "stopped1": "shell"} {
		session.WriteMeta(session.Meta{Name: name, Kind: kind, Title: "Member title", Dir: t.TempDir()})
	}
	poll := func(ctx context.Context) map[string]map[string]any {
		t.Helper()
		rec := httptest.NewRecorder()
		HandleListSessions(rec, httptest.NewRequestWithContext(ctx, "GET", "/sessions", nil))
		var list struct{ Sessions []map[string]any }
		if rec.Code != 200 {
			t.Fatalf("list status %d: %s", rec.Code, rec.Body)
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &list); err != nil {
			t.Fatal(err)
		}
		got := make(map[string]map[string]any)
		for _, row := range list.Sessions {
			got[row["name"].(string)] = row
		}
		return got
	}
	rows := poll(context.Background())
	check := func(row map[string]any, key string, want any) {
		t.Helper()
		if got := row[key]; got != want {
			t.Errorf("%v.%s = %v, want %v", row["name"], key, got, want)
		}
	}
	check(rows["shell1"], "title", "Member title")
	check(rows["shell1"], "termTitle", "pipe|tabbell"+strings.Repeat("界", SessionTitleMaxRunes-len("pipe|tabbell")))
	check(rows["shell1"], "currentPath", "/work|dir")
	check(rows["shell1"], "currentCommand", "sleep")
	check(rows["shell1"], "lastUsedAt", "2023-11-14T22:13:20Z")
	check(rows["shell1"], "lastOutputAt", "2023-11-14T22:13:21Z")
	check(rows["ssm1"], "currentCommand", "session-manager-plugin")
	check(rows["ssm1"], "termTitle", nil)
	check(rows["ssm1"], "lastUsedAt", nil)
	check(rows["ssm1"], "lastOutputAt", nil)
	for _, name := range []string{"agent1", "stopped1"} {
		for _, key := range []string{"termTitle", "currentPath", "currentCommand", "lastUsedAt", "lastOutputAt"} {
			check(rows[name], key, nil)
		}
	}
	t.Setenv("FACTS_MODE", "fail")
	checkLiveWithoutFacts := func(ctx context.Context) {
		t.Helper()
		rows = poll(ctx)
		for _, name := range []string{"shell1", "ssm1"} {
			check(rows[name], "alive", true)
			check(rows[name], "currentCommand", nil)
		}
	}
	checkLiveWithoutFacts(context.Background())

	t.Setenv("FACTS_MODE", "hang")
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	checkLiveWithoutFacts(ctx)
	if elapsed := time.Since(start); elapsed >= 1500*time.Millisecond {
		t.Errorf("list waited %v despite request deadline", elapsed)
	}

	start = time.Now()
	checkLiveWithoutFacts(context.Background())
	if elapsed := time.Since(start); elapsed >= 3500*time.Millisecond {
		t.Errorf("list waited %v for an optional probe", elapsed)
	}
	data, err := os.ReadFile(calls)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(data), "\n"); n != 4 {
		t.Errorf("list-panes ran %d times across four polls", n)
	}
}
