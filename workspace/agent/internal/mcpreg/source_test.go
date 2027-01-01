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
	"time"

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
	assistantSwitch(t, true)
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

func assistantSwitch(t *testing.T, on bool) {
	t.Helper()
	if _, err := saveTenantCache(nil, time.Now().Unix(), tenantSwitches{Assistant: on}); err != nil {
		t.Fatal(err)
	}
}

// A source's connection made while it was allowed sends nothing once the tenant switch is off or
// the server is not offered to assistants, for a signed-in server and a catalog-open one alike. A
// session's request is held to neither.
func TestRelaySendFenceOfASource(t *testing.T) {
	up := newUpstream(t, jsonAnswer(func(_ int, id string) string { return completeFor(id) }))
	e := newRelayEnv(t, up)
	ref := secrets.MCPCatalogRef{Registry: "r", Name: "com.example/open", Version: "1", URL: up.srv.URL + "/open", NoOAuth: true}
	open, err := create(ServerDef{Name: "open", Transport: TransportHTTP, URL: ref.URL, Enabled: true,
		Targets: Targets{Session: true, Assistant: true}, CatalogRef: &ref})
	if err != nil {
		t.Fatal(err)
	}
	offer := func(id string, on bool) {
		if err := secrets.Update(func(s *secrets.Data) error {
			for i := range s.MCP {
				if s.MCP[i].ID == id {
					s.MCP[i].Targets.Assistant = on
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{relayTestID, open.ID} {
		assistantSwitch(t, true)
		got, err := SourceServers()
		if err != nil {
			t.Fatal(err)
		}
		bind := got[id].Dial.Headers[relayBindHeader]
		if bind == "" {
			t.Fatalf("%s: no binding", id)
		}
		send := func(hdr map[string]string, via string) (int, int) {
			before := up.count()
			resp := e.do(http.MethodPost, relayPathPrefix+id+via, strings.NewReader(elicitCallBody), hdr)
			readAll(t, resp)
			return resp.StatusCode, up.count() - before
		}
		source := func() (int, int) {
			return send(map[string]string{relayBindHeader: bind}, "?"+RelayViaParam+"="+callerSource)
		}
		if status, n := source(); status != http.StatusOK || n != 1 {
			t.Fatalf("%s allowed: %d, %d upstream", id, status, n)
		}
		assistantSwitch(t, false)
		if status, n := source(); status != http.StatusBadGateway || n != 0 {
			t.Errorf("%s with the switch off: %d, %d upstream", id, status, n)
		}
		if status, n := send(nil, ""); status != http.StatusOK || n != 1 {
			t.Errorf("%s a session: %d, %d upstream", id, status, n)
		}
		assistantSwitch(t, true)
		offer(id, false)
		if status, n := source(); status != http.StatusBadGateway || n != 0 {
			t.Errorf("%s not offered to assistants: %d, %d upstream", id, status, n)
		}
		offer(id, true)
	}
}

// Two spellings of one header with two values would send either, so the definition is no source,
// whether it is dialled directly or through the relay.
func TestHeadersThatClashAreNoSource(t *testing.T) {
	up := newUpstream(t, jsonAnswer(func(_ int, id string) string { return completeFor(id) }))
	newRelayEnv(t, up)
	assistantSwitch(t, true)
	clash := map[string]string{"X-Api-Key": "one", "x-api-key": "two"}
	same := map[string]string{"X-Api-Key": "one", "x-api-key": "one"}
	add := func(name string, headers map[string]string, ref *secrets.MCPCatalogRef) string {
		t.Helper()
		d := ServerDef{Name: name, Transport: TransportHTTP, URL: up.srv.URL + "/" + name, Enabled: true,
			Headers: headers, Targets: Targets{Assistant: true}, CatalogRef: ref}
		if ref != nil {
			ref.URL = d.URL
		}
		c, err := create(d)
		if err != nil {
			t.Fatal(err)
		}
		return c.ID
	}
	ref := func(name string) *secrets.MCPCatalogRef {
		return &secrets.MCPCatalogRef{Registry: "r", Name: "com.example/" + name, Version: "1", NoOAuth: true}
	}
	refused := []string{add("direct", clash, nil), add("open", clash, ref("open"))}
	taken := []string{add("direct-same", same, nil), add("open-same", same, ref("open-same"))}
	got, err := SourceServers()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range refused {
		if _, ok := got[id]; ok {
			t.Errorf("%s: a clashing definition is a source", id)
		}
	}
	for _, id := range taken {
		if _, ok := got[id]; !ok {
			t.Errorf("%s: left out", id)
		}
	}
}

// A request the source's fence stops was not sent: its reservation is given back, for a signed-in
// server and a catalog-open one.
func TestRelayReturnsTheReservationOfAFencedSource(t *testing.T) {
	up := newUpstream(t, jsonAnswer(func(_ int, id string) string { return completeFor(id) }))
	e := newRelayEnv(t, up)
	ref := secrets.MCPCatalogRef{Registry: "r", Name: "com.example/open", Version: "1", URL: up.srv.URL + "/open", NoOAuth: true}
	open, err := create(ServerDef{Name: "open", Transport: TransportHTTP, URL: ref.URL, Enabled: true,
		Targets: Targets{Assistant: true}, CatalogRef: &ref})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{relayTestID, open.ID} {
		assistantSwitch(t, true)
		got, err := SourceServers()
		if err != nil {
			t.Fatal(err)
		}
		bind := got[id].Dial.Headers[relayBindHeader]
		send := func() int {
			resp := e.do(http.MethodPost, relayPathPrefix+id+"?"+RelayViaParam+"="+callerSource,
				strings.NewReader(elicitCallBody), map[string]string{relayBindHeader: bind})
			readAll(t, resp)
			return resp.StatusCode
		}
		before := up.count()
		if status := send(); status != http.StatusOK {
			t.Fatalf("%s allowed: %d", id, status)
		}
		if dd := diskDef(t, openDate(t), id); dd.Sent != 1 || len(dd.Open) != 0 {
			t.Fatalf("%s after a sent call: %+v", id, dd)
		}
		assistantSwitch(t, false)
		if status := send(); status != http.StatusBadGateway || up.count() != before+1 {
			t.Fatalf("%s fenced: %d, %d upstream", id, status, up.count()-before)
		}
		if dd := diskDef(t, openDate(t), id); dd.Sent != 1 || len(dd.Open) != 0 {
			t.Errorf("%s after a fenced call: %+v", id, dd)
		}
	}
}
