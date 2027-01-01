package mcpreg

import (
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// The Assistant's switch is its own: off until the Control Plane says true, whatever the watch
// sources' says.
func TestAssistantSourcesSwitch(t *testing.T) {
	withTempHome(t)
	for _, tc := range []struct {
		answer map[string]any
		want   bool
	}{
		{map[string]any{"watchSources": true}, false},
		{map[string]any{"assistantSources": true}, true},
		{map[string]any{"assistantSources": false, "watchSources": true}, false},
	} {
		tc.answer["servers"] = []ServerDef{tenantDef("wiki")}
		serveTenant(t, tc.answer)
		if _, err := FetchTenant(); err != nil || AssistantSourcesAllowed() != tc.want {
			t.Fatalf("%v: on=%v err=%v", tc.answer, AssistantSourcesAllowed(), err)
		}
	}
}

// A source names only a ready server of the member's or the tenant's that assistants are offered.
func TestSourceServers(t *testing.T) {
	withTempHome(t)
	ids := map[string]string{}
	for name, d := range map[string]ServerDef{
		"offered": {Enabled: true, Targets: Targets{Assistant: true}},
		"off":     {Enabled: false, Targets: Targets{Assistant: true}},
		"session": {Enabled: true, Targets: Targets{Session: true}},
		"unready": {Enabled: true, Targets: Targets{Assistant: true}, Headers: map[string]string{"X-Key": ""}},
	} {
		d.Name, d.Transport, d.URL = name, TransportHTTP, "https://mcp.example.com/"+name
		c, err := Create(d)
		if err != nil {
			t.Fatal(err)
		}
		ids[c.ID] = name
	}
	got, err := SourceServers()
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for id := range got {
		names = append(names, ids[id])
	}
	if slices.Sort(names); !slices.Equal(names, []string{"offered"}) {
		t.Fatalf("source servers: %v", names)
	}
}

func TestSignInMarkOutlivesARenewalOnly(t *testing.T) {
	g := secrets.MCPOAuthGrant{Issuer: "https://as.example.com", ClientID: "c", Resource: "r", SignInID: "one", AccessToken: "a"}
	first := signInMark(&g)
	g.AccessToken, g.RefreshedAt = "b", 5
	if signInMark(&g) != first {
		t.Fatal("a renewal changed the mark")
	}
	g.SignInID = "two"
	if signInMark(&g) == first {
		t.Fatal("a new sign-in kept the mark")
	}
}

// A call from the sources tells the server of no elicitation capability, so a confirmation ends
// at the Agent instead of being held for a person.
func TestRelayDeclaresNoElicitationForSources(t *testing.T) {
	resetElicitations(t)
	up := newUpstream(t, jsonAnswer(func(_ int, id string) string { return googleInputRequired(id) }))
	e := newRelayEnv(t, up)
	flagElicitation(t, ElicitationRelay)
	resp := e.do(http.MethodPost, relayPath()+"?"+RelayViaParam+"="+callerSource, strings.NewReader(elicitCallBody), sseHeaders)
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if !strings.Contains(string(b), "input_required") {
		t.Fatalf("the caller did not get the server's answer: %d %s", resp.StatusCode, b)
	}
	if caps := capsOf(t, up.at(0).Body); caps["elicitation"] != nil || caps["roots"] == nil {
		t.Fatalf("capabilities sent: %v", caps)
	}
}
