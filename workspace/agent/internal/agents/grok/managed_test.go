package grok

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/acp"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func TestManagedLaunchDoesNotCarryTerminalRoute(t *testing.T) {
	t.Setenv(routeEnv, "terminal")
	t.Setenv("GROK_HOME", "/custom-grok-home")
	t.Setenv("GROK_DISABLE_AUTOUPDATER", "0")
	m := session.Meta{Kind: Kind, Name: "s-grok-env", Dir: t.TempDir()}
	h := newThreadHandle(m)
	cmd := managedCommand(h.Handle, agents.ThreadSettings{Model: "fixture"})
	if want := []string{"grok", "--no-auto-update", "agent", "--model", "fixture", "stdio"}; !slices.Equal(cmd.Args, want) {
		t.Fatalf("ACP launch = %q, want %q", cmd.Args, want)
	}
	for _, entry := range cmd.Env {
		if strings.HasPrefix(entry, routeEnv+"=") || entry == "GROK_HOME=/custom-grok-home" || entry == "GROK_DISABLE_AUTOUPDATER=0" {
			t.Fatalf("ACP inherited %s", strings.SplitN(entry, "=", 2)[0])
		}
	}
	if !slices.Contains(cmd.Env, "GROK_HOME="+Home()) || !slices.Contains(cmd.Env, "GROK_DISABLE_AUTOUPDATER=1") {
		t.Fatal("ACP launch did not set its Grok home and updater control")
	}
}

func TestHeldByAnotherProcessRequiresStructuredACPError(t *testing.T) {
	data := json.RawMessage(`{"code":"held_by_other_process"}`)
	if !heldByAnotherProcess(&acp.RPCError{Code: -32600, Data: data}) {
		t.Fatal("did not recognize Grok's lock error")
	}
	for _, err := range []error{
		&acp.RPCError{Code: -32603, Data: data},
		&acp.RPCError{Code: -32600, Message: "held_by_other_process"},
		&acp.RPCError{Code: -32600, Data: json.RawMessage(`{"code":"unknown_session"}`)},
		errors.New("held_by_other_process"),
	} {
		if heldByAnotherProcess(err) {
			t.Errorf("unexpected retry for %v", err)
		}
	}
}

func TestManagedToolUpdatesPreserveDetails(t *testing.T) {
	m := session.Meta{Kind: Kind, Name: "s-grok-tool", Dir: t.TempDir()}
	h := newThreadHandle(m)
	for _, tc := range []struct {
		name, raw, display string
	}{
		{"file", `{"text": "file body"}`, `{"text":"file body"}`},
		{"shell", `{"exitCode":1,"stdout":"out","stderr":"err"}`, "out\nerr"},
		{"exit", `{"exitCode":2}`, "(exit 2)"},
		{"plain", `"line"`, "line"},
		{"empty", `null`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h.Buf().Reset()
			h.onNotify("session/update", json.RawMessage(`{"update":{"sessionUpdate":"tool_call","toolCallId":"t1","title":"Run","rawInput":{"file_path":"src/main.go","description":"Read a file"}}}`))
			h.onNotify("session/update", json.RawMessage(`{"update":{"sessionUpdate":"tool_call_update","toolCallId":"t1","status":"completed","rawOutput":`+tc.raw+`}}`))
			turns := h.Buf().Snapshot()
			if len(turns) != 1 || len(turns[0].Parts) != 1 {
				t.Fatalf("unexpected tool transcript: %+v", turns)
			}
			part := turns[0].Parts[0]
			if part.Info != "src/main.go" || part.Output != tc.display {
				t.Errorf("tool info/output = %q/%q, want path/%q", part.Info, part.Output, tc.display)
			}
		})
	}
}
