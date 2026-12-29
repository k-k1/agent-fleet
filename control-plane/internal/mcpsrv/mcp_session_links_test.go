package mcpsrv

import (
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"testing"
)

func TestMCPSessionLinks(t *testing.T) {
	cp := newMemCP(t, memStore(t), "running")
	cp.publicBase = "https://fleet.example.test:8443/?ignore=1#fragment"
	const prefix = "https://fleet.example.test:8443/?session="
	cp.answer = `{"sessions":[{"name":"s_1","display":"Build","remoteUrl":"https://example.test/other"},{"name":"run-2"},{"name":"bad&tenant=other"}],"actMark":9007199254740993}`
	text, failed := memCall(t, cp, scopeRead, "list_my_sessions", nil)
	var list struct {
		Sessions []struct{ ConsoleURL, Display, RemoteURL string }
		ActMark  int64
	}
	if failed || json.Unmarshal([]byte(text), &list) != nil || len(list.Sessions) != 3 {
		t.Fatalf("list_my_sessions: %s", text)
	}
	rows := list.Sessions
	if rows[0].ConsoleURL != prefix+"s_1&tenant=sales" || rows[1].ConsoleURL != prefix+"run-2&tenant=sales" || rows[2].ConsoleURL != "" ||
		rows[0].Display != "Build" || rows[0].RemoteURL != "https://example.test/other" || list.ActMark != 9007199254740993 {
		t.Errorf("session list: %s", text)
	}

	for _, tc := range []struct{ tool, answer string }{
		{"create_session", `{"name":"s_1","display":"Build"}`},
		{"get_session_status", `{"name":"s_1","status":"idle"}`},
		{"get_session_output", `{"name":"s_1","output":"some text","cursor":"42"}`},
		{"send_to_session", `{"sent":"s_1"}`},
		{"stop_session", `{"name":"s_1","alive":false}`},
		{"stop_session_after_turn", `{"ok":true}`},
		{"resume_session", `{"ok":true}`},
		{"restore_session", `{"name":"s_1","alive":false}`},
	} {
		args := map[string]any{"name": "s_1"}
		if tc.tool == "create_session" {
			args = map[string]any{"kind": "claude"}
		}
		if tc.tool == "send_to_session" {
			args["prompt"] = "hi"
		}
		cp.answer = tc.answer
		before := cp.calls
		text, failed := memCall(t, cp, scopeWrite, tc.tool, args)
		var got, want map[string]any
		if failed || cp.calls != before+1 || json.Unmarshal([]byte(text), &got) != nil || json.Unmarshal([]byte(tc.answer), &want) != nil {
			t.Errorf("%s: got %s, calls %d", tc.tool, text, cp.calls-before)
			continue
		}
		want["consoleUrl"] = prefix + "s_1&tenant=sales"
		if !maps.Equal(got, want) || !strings.Contains(text, "s_1&tenant=sales") {
			t.Errorf("%s: got %s, want %v with a literal &", tc.tool, text, want)
		}
	}
}

func TestMCPSessionLinksOmitted(t *testing.T) {
	cp := newMemCP(t, memStore(t), "running")
	const base = "https://fleet.example.test"
	const valid = `{"sessions":[{"name":"s1"}]}`
	for _, tc := range []struct{ base, tenant, answer string }{
		{"", "sales", valid},
		{"http://fleet.example.test", "sales", valid},
		{"https://user@fleet.example.test", "sales", valid},
		{base, "", valid},
		{base, "sales", `{"sessions":[{"name":"s1"}`},
		{base, "sales", "null"},
	} {
		cp.publicBase, cp.tenantSlug, cp.answer = tc.base, tc.tenant, tc.answer
		if text, failed := memCall(t, cp, scopeRead, "list_my_sessions", nil); failed || text != tc.answer {
			t.Errorf("expected unchanged response, got %s", text)
		}
	}
	cp.answer = `{"archived":"s1"}`
	if text, failed := memCall(t, cp, scopeWrite, "archive_session", map[string]any{"name": "s1"}); failed || text != cp.answer {
		t.Errorf("archive should not link to a hidden session, got %s", text)
	}
	cp.agentErr = errors.New("session unavailable")
	if text, failed := memCall(t, cp, scopeRead, "get_session_status", map[string]any{"name": "s1"}); !failed || text != cp.agentErr.Error() {
		t.Errorf("expected Agent error, got %s", text)
	}
}
