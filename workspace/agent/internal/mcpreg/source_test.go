package mcpreg

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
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

// A source's request is pinned to the sign-in and the address it was made from: after signing in
// again, or a change of the URL, nothing reaches the server.
func TestRelayHoldsASourceToItsSignInAndAddress(t *testing.T) {
	up := newUpstream(t, jsonAnswer(func(_ int, id string) string { return completeFor(id) }))
	e := newRelayEnv(t, up)
	got, err := SourceServers()
	if err != nil {
		t.Fatal(err)
	}
	dial := got[relayTestID].Dial
	path := relayPath() + "?" + RelayViaParam + "=" + callerSource
	send := func() int {
		hdr := map[string]string{relayBindHeader: dial.Headers[relayBindHeader]}
		resp := e.do(http.MethodPost, path, strings.NewReader(elicitCallBody), hdr)
		resp.Body.Close()
		return resp.StatusCode
	}
	if dial.Headers[relayBindHeader] == "" || send() != http.StatusOK || up.count() != 1 {
		t.Fatalf("the bound request did not pass: %d upstream", up.count())
	}
	if h := up.at(0).Header.Get(relayBindHeader); h != "" {
		t.Fatalf("the binding reached the server: %q", h)
	}
	change := func(f func(s *secrets.Data)) {
		if err := secrets.Update(func(s *secrets.Data) error { f(s); return nil }); err != nil {
			t.Fatal(err)
		}
	}
	change(func(s *secrets.Data) { s.MCPOAuth[0].SignInID = "another account" })
	if status := send(); status != http.StatusBadGateway || up.count() != 1 {
		t.Fatalf("after a new sign-in: %d, %d upstream", status, up.count())
	}
	change(func(s *secrets.Data) {
		s.MCPOAuth[0].SignInID = ""
		s.MCP[0].URL = up.srv.URL + "/mcp?tenant=b"
		s.MCPOAuth[0].Resource = s.MCP[0].URL
	})
	if status := send(); status != http.StatusBadGateway || up.count() != 1 {
		t.Fatalf("after a new address: %d, %d upstream", status, up.count())
	}
}

// Nothing the server chose reaches the log or the call log from a source's call.
func TestRelayKeepsServerTextOfASourceOutOfTheLogs(t *testing.T) {
	const marker = "SERVER-MARKER"
	up := newUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ int) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		_, _ = io.WriteString(conn, marker+" not http\r\n\r\n")
		conn.Close()
	})
	e := newRelayEnv(t, up)
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	body := strings.Replace(elicitCallBody, "send_mail", marker, 1)
	resp := e.do(http.MethodPost, relayPath()+"?"+RelayViaParam+"="+callerSource, strings.NewReader(body), sseHeaders)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway || !strings.Contains(buf.String(), "upstream: the request failed") {
		t.Fatalf("%d, log %q", resp.StatusCode, buf.String())
	}
	rows := waitLogRows(t, meterNow().UTC().Format("2006-01-02"), 1)
	settleRelays(t)
	if strings.Contains(buf.String(), marker) || rows[0].Tool != sourceToolLabel(marker) {
		t.Fatalf("log %q, row %+v", buf.String(), rows[0])
	}
}

// A confirmation the relay cannot hold is told to a source as one, not as a failed tool.
func TestRelayTellsASourceOfAConfirmationAsOne(t *testing.T) {
	resetElicitations(t)
	up := newUpstream(t, func(w http.ResponseWriter, _ *http.Request, _ int) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"jsonrpc\":\"2.0\",\"id\":99,\"method\":\"elicitation/create\",\"params\":{}}\n\n")
	})
	e := newRelayEnv(t, up)
	flagElicitation(t, ElicitationRelay)
	// A call of the older revision, which the relay passes on without holding it.
	const call = `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"read","arguments":{}}}`
	resp := e.do(http.MethodPost, relayPath()+"?"+RelayViaParam+"="+callerSource, strings.NewReader(call), sseHeaders)
	if b := readAll(t, resp); !strings.Contains(b, `"resultType":"input_required"`) {
		t.Fatalf("the source was told %q", b)
	}
}
