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
