package mcpreg

import (
	"reflect"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

func TestTeamsAttachesOnceConfirmedAndGetsNoStoreKey(t *testing.T) {
	find := func(s *secrets.Data) *ServerDef {
		for _, d := range builtinDefs(s, nil) {
			if d.ID == BuiltinTeams {
				return &d
			}
		}
		return nil
	}
	if find(&secrets.Data{TeamsPending: &secrets.TeamsGrant{SignInID: "s"}}) != nil {
		t.Error("an unconfirmed sign-in attached the server")
	}
	d := find(&secrets.Data{Teams: &secrets.TeamsGrant{SignInID: "s"}})
	if d == nil || !reflect.DeepEqual(d.Args, []string{"mcp-run", "teams"}) || d.Targets != (Targets{Assistant: true, Session: true}) {
		t.Fatalf("definition = %+v", d)
	}
	if got := builtinEnvVars(*d); !reflect.DeepEqual(got, []string{"AGENT_TOKEN", "AGENT_ADDR", "AF_SESSION_NAME"}) {
		t.Errorf("environment = %v", got)
	}
}
