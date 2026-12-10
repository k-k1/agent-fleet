package mcpcatalogsrv

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
)

// fresh is a catalog whose fresh reads answer the given servers, each with the verdict server()
// put on it.
func fresh(svs ...mcpcatalog.ServerView) *fakeCatalog {
	c := &fakeCatalog{servers: map[string]mcpcatalog.RegistryServer{}, origin: map[string]mcpcatalog.OriginLookup{}}
	for _, sv := range svs {
		c.servers[sv.Server.Name+"@"+sv.Server.Version] = sv.Server
		if sv.Origin != nil {
			c.origin[sv.Server.Name] = *sv.Origin
		}
	}
	return c
}

func addBody(name string, index int, headers map[string]string) string {
	b, _ := json.Marshal(map[string]any{"name": name, "version": "1.0.0", "remoteIndex": index, "defName": "added", "headers": headers})
	return string(b)
}

const agentAdded = `{"server":{"id":"mcp-1","name":"added","catalogRef":{"name":"notion.com/mcp","version":"1.0.0","issuer":"https://mcp.notion.com/t/0123"}},` +
	`"probe":{"ok":true,"oauthCheck":"issuer"},"egressHosts":["MCP.notion.com","mcp.notion.com","auth.notion.com"]}`

func agentAnswers(status int, body string) func([]byte) (int, string) {
	return func([]byte) (int, string) { return status, body }
}

// The add reads the version and mcporigin fresh, never the search, sends the Agent the Registry's
// URL and a reference it built itself, files the egress requests and the audit row, and answers
// the badge it judged by.
func TestAddSendsTheRegistrysRemote(t *testing.T) {
	cp := newFakeCP(t)
	cp.agent = agentAnswers(http.StatusOK, agentAdded)
	cat := fresh(server("notion.com/mcp", mcpcatalog.StatusActive, official(), "https://mcp.notion.com/mcp"))
	w := serve(cp, cat, http.MethodPost, "/api/mcp-catalog/add", addBody("notion.com/mcp", 0, nil))
	if w.Code != http.StatusOK {
		t.Fatalf("add = %d %s", w.Code, w.Body.String())
	}
	if cat.calls.Load() != 0 || cat.versionCalls.Load() != 1 || cat.lookupCalls.Load() != 1 {
		t.Errorf("search %d, version %d, lookup %d: the add reads fresh, never the search",
			cat.calls.Load(), cat.versionCalls.Load(), cat.lookupCalls.Load())
	}
	if len(cp.agentBodies) != 1 {
		t.Fatalf("%d Agent calls", len(cp.agentBodies))
	}
	var sent agentAddRequest
	if err := json.Unmarshal(cp.agentBodies[0], &sent); err != nil {
		t.Fatal(err)
	}
	want := agentAddRequest{
		Def: agentDef{Name: "added", Transport: "http", URL: "https://mcp.notion.com/mcp", Enabled: true, Targets: agentTargets{Session: true}},
		Ref: agentRef{Registry: mcpcatalog.DefaultRegistryURL, Name: "notion.com/mcp", Version: "1.0.0", RemoteIndex: 0,
			URL: "https://mcp.notion.com/mcp", VerdictAt: "2026-12-08T10:37:36Z"},
		ObservedIssuer: "https://MCP.Notion.com/…",
	}
	if !reflect.DeepEqual(sent, want) {
		t.Errorf("sent the Agent\n%+v\nwant\n%+v", sent, want)
	}
	out := decode[struct {
		Server json.RawMessage  `json:"server"`
		Badge  badgeWire        `json:"badge"`
		Egress []EgressProposal `json:"egress"`
		Probe  map[string]any   `json:"probe"`
	}](t, w)
	if out.Badge.Kind != "official" || out.Badge.OrganisationName != "Notion" || out.Probe["oauthCheck"] != "issuer" {
		t.Errorf("answer badge %+v probe %v", out.Badge, out.Probe)
	}
	if !reflect.DeepEqual(cp.proposed, []string{"auth.notion.com", "mcp.notion.com"}) || len(out.Egress) != 2 {
		t.Errorf("egress requested for %v, answered %+v", cp.proposed, out.Egress)
	}
	logs, err := cp.st.ListAuditByTenant(context.Background(), cp.tenant.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	var detail string
	for _, l := range logs {
		if l.Action == "mcp.catalog.add" && l.Target == "notion.com/mcp" {
			detail = l.Detail
		}
	}
	sum := sha256.Sum256([]byte("https://mcp.notion.com/t/0123"))
	if strings.Contains(detail, "/t/0123") {
		t.Errorf("audit detail %q holds the issuer's path", detail)
	}
	for _, piece := range []string{"version=1.0.0", "index=0", "badge=official", "issuer=mcp.notion.com issuerSHA256=" + hex.EncodeToString(sum[:]),
		"verdictAt=2026-12-08T10:37:36Z", "readAt=2026-12-07T03:00:00Z"} {
		if !strings.Contains(detail, piece) {
			t.Errorf("audit detail %q lacks %q", detail, piece)
		}
	}
}

// Each refusal stops before the Agent is asked, in the order of the checks: the Registry before
// anything else, a deleted or missing version for every policy, the remote, the header values,
// Warning whatever the policy, then the policy.
func TestAddRefusals(t *testing.T) {
	hdr := server("hdr.example/s", mcpcatalog.StatusActive, official(), "https://hdr.example/mcp")
	hdr.Server.Remotes[0].Headers = json.RawMessage(`[{"name":"X-Key","isSecret":true,"isRequired":true}]`)
	vars := server("vars.example/s", mcpcatalog.StatusActive, official(), "https://{env}.vars.example/mcp")
	many := server("many.example/s", mcpcatalog.StatusActive, official(), "https://many.example/mcp")
	var hs []string
	for i := 0; i < 40; i++ {
		hs = append(hs, `{"name":"X-H`+strings.Repeat("a", i)+`"}`)
	}
	many.Server.Remotes[0].Headers = json.RawMessage("[" + strings.Join(hs, ",") + "]")
	cases := []struct {
		name, policy, body string
		cat                *fakeCatalog
		status             int
		code               string
		noLookup           bool
	}{
		{"registry down", "not-warning", addBody("notion.com/mcp", 0, nil),
			&fakeCatalog{versionErr: errors.New("boom")}, 503, codeRegistryUnavailable, true},
		{"missing version", "not-warning", addBody("gone.example/s", 0, nil), fresh(), 409, codeRefused, true},
		{"deleted version", "not-warning", addBody("del.example/s", 0, nil),
			fresh(server("del.example/s", mcpcatalog.StatusDeleted, official(), "https://del.example/mcp")), 409, codeRefused, true},
		{"no such remote", "not-warning", addBody("notion.com/mcp", 3, nil),
			fresh(server("notion.com/mcp", mcpcatalog.StatusActive, official(), "https://mcp.notion.com/mcp")), 409, codeRemoteUnusable, true},
		{"url template", "not-warning", addBody("vars.example/s", 0, nil), fresh(vars), 409, codeRemoteUnusable, true},
		{"headers that do not fit", "not-warning", addBody("many.example/s", 0, nil), fresh(many), 409, codeRemoteUnusable, true},
		{"required header missing", "not-warning", addBody("hdr.example/s", 0, nil), fresh(hdr), 400, codeHeadersInvalid, true},
		{"undeclared header", "not-warning", addBody("hdr.example/s", 0, map[string]string{"X-Key": "k", "X-Other": "o"}),
			fresh(hdr), 400, codeHeadersInvalid, true},
		{"header with a line break", "not-warning", addBody("hdr.example/s", 0, map[string]string{"X-Key": "k\r\nX-Evil: 1"}),
			fresh(hdr), 400, codeHeadersInvalid, true},
		{"warning under the widest policy", "not-warning", addBody("g1thub.example/s", 0, nil),
			fresh(server("g1thub.example/s", mcpcatalog.StatusActive, lookalike(), "https://g1thub.example/mcp")), 403, codeWarning, false},
		{"third party under official only", "official", addBody("notion.insightfulmcp.com/s", 0, nil),
			fresh(server("notion.insightfulmcp.com/s", mcpcatalog.StatusActive, thirdParty(), "https://notion.insightfulmcp.com/mcp")), 403, codePolicy, false},
		{"first party of a deprecated version under official only", "official", addBody("old.example/s", 0, nil),
			fresh(server("old.example/s", mcpcatalog.StatusDeprecated, official(), "https://old.example/mcp")), 403, codePolicy, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cp := newFakeCP(t)
			setPolicy(t, cp, c.policy)
			cp.agent = agentAnswers(http.StatusOK, agentAdded)
			w := serve(cp, c.cat, http.MethodPost, "/api/mcp-catalog/add", c.body)
			if w.Code != c.status || errCode(t, w) != c.code {
				t.Errorf("= %d %s, want %d %s", w.Code, w.Body.String(), c.status, c.code)
			}
			if len(cp.agentBodies) != 0 || len(cp.proposed) != 0 {
				t.Errorf("the Agent was asked (%d) or egress requested (%v)", len(cp.agentBodies), cp.proposed)
			}
			if c.noLookup && c.cat.lookupCalls.Load() != 0 {
				t.Errorf("mcporigin was read before the refusal")
			}
		})
	}
}

// mcporigin that cannot be read is no verdict: Not judged, which official-only refuses and the
// widest policy lets through without a verdict date or an observed issuer.
func TestAddWithoutMcporigin(t *testing.T) {
	sv := server("notion.com/mcp", mcpcatalog.StatusActive, official(), "https://mcp.notion.com/mcp")
	cp := newFakeCP(t)
	cp.agent = agentAnswers(http.StatusOK, agentAdded)
	cat := fresh(sv)
	cat.originErr = errors.New("mcporigin down")
	if w := serve(cp, cat, http.MethodPost, "/api/mcp-catalog/add", addBody("notion.com/mcp", 0, nil)); w.Code != http.StatusForbidden || errCode(t, w) != codePolicy {
		t.Fatalf("official only = %d %s", w.Code, w.Body.String())
	}
	setPolicy(t, cp, "not-warning")
	if w := serve(cp, cat, http.MethodPost, "/api/mcp-catalog/add", addBody("notion.com/mcp", 0, nil)); w.Code != http.StatusOK {
		t.Fatalf("not-warning = %d %s", w.Code, w.Body.String())
	}
	var sent agentAddRequest
	_ = json.Unmarshal(cp.agentBodies[0], &sent)
	if sent.Ref.VerdictAt != "" || sent.ObservedIssuer != "" {
		t.Errorf("a Not judged add carried verdict %q issuer %q", sent.Ref.VerdictAt, sent.ObservedIssuer)
	}
}

// The member's header values go to the Agent under the declared names; empty optional ones are
// left out.
func TestAddHeaderValues(t *testing.T) {
	sv := server("hdr.example/s", mcpcatalog.StatusActive, official(), "https://hdr.example/mcp")
	sv.Server.Remotes[0].Headers = json.RawMessage(`[{"name":"X-Key","isRequired":true},{"name":"X-Opt"}]`)
	cp := newFakeCP(t)
	cp.agent = agentAnswers(http.StatusOK, agentAdded)
	w := serve(cp, fresh(sv), http.MethodPost, "/api/mcp-catalog/add", addBody("hdr.example/s", 0, map[string]string{"x-key": "secret", "X-Opt": " "}))
	if w.Code != http.StatusOK {
		t.Fatalf("add = %d %s", w.Code, w.Body.String())
	}
	var sent agentAddRequest
	_ = json.Unmarshal(cp.agentBodies[0], &sent)
	if !reflect.DeepEqual(sent.Def.Headers, map[string]string{"X-Key": "secret"}) {
		t.Errorf("headers sent = %v", sent.Def.Headers)
	}
	if strings.Contains(w.Body.String(), "secret") {
		t.Errorf("the answer carries a header value: %s", w.Body.String())
	}
}

// The Agent's refusal (its connection test, the issuer comparison) is the member's answer as it
// came, and nothing is requested or audited.
func TestAddPassesTheAgentsRefusalOn(t *testing.T) {
	cp := newFakeCP(t)
	const refusal = `{"error":{"code":"catalog_issuer_mismatch","message":"another host","issuer":"https://evil.example"}}`
	cp.agent = agentAnswers(http.StatusConflict, refusal)
	w := serve(cp, fresh(server("notion.com/mcp", mcpcatalog.StatusActive, official(), "https://mcp.notion.com/mcp")),
		http.MethodPost, "/api/mcp-catalog/add", addBody("notion.com/mcp", 0, nil))
	if w.Code != http.StatusConflict || w.Body.String() != refusal {
		t.Errorf("= %d %s", w.Code, w.Body.String())
	}
	if len(cp.proposed) != 0 {
		t.Errorf("egress requested after a refusal: %v", cp.proposed)
	}
	logs, _ := cp.st.ListAuditByTenant(context.Background(), cp.tenant.ID, 10)
	for _, l := range logs {
		if l.Action == "mcp.catalog.add" {
			t.Errorf("a refused add was audited as added: %+v", l)
		}
	}
	cp.agent = nil
	if w := serve(cp, fresh(server("notion.com/mcp", mcpcatalog.StatusActive, official(), "https://mcp.notion.com/mcp")),
		http.MethodPost, "/api/mcp-catalog/add", addBody("notion.com/mcp", 0, nil)); w.Code != http.StatusConflict || errCode(t, w) != "workspace_not_running" {
		t.Errorf("stopped workspace = %d %s", w.Code, w.Body.String())
	}
}

// With the catalog off, the add and the verdict answer mcp_catalog_off and read nothing; a body
// without the remote's coordinates is a bad request.
func TestAddOffAndMalformed(t *testing.T) {
	cp := newFakeCP(t)
	for _, target := range []string{"/api/mcp-catalog/add", "/api/mcp-catalog/verdict?name=a&version=1&index=0"} {
		method := http.MethodPost
		if strings.Contains(target, "verdict") {
			method = http.MethodGet
		}
		if w := serve(cp, nil, method, target, addBody("a", 0, nil)); w.Code != http.StatusNotFound || errCode(t, w) != codeOff {
			t.Errorf("%s off = %d %s", target, w.Code, w.Body.String())
		}
	}
	cat := fresh()
	for _, body := range []string{`{"name":"a","version":"1","defName":"x"}`, `{"name":"a","version":"1","remoteIndex":0}`,
		`{"name":"a","version":"1","remoteIndex":0,"defName":"x","url":"https://evil.example"}`} {
		if w := serve(cp, cat, http.MethodPost, "/api/mcp-catalog/add", body); w.Code != http.StatusBadRequest {
			t.Errorf("%s = %d %s", body, w.Code, w.Body.String())
		}
	}
	if cat.versionCalls.Load() != 0 {
		t.Errorf("a malformed add read the Registry")
	}
}

// The verdict re-read answers one remote as the search shows it, read fresh, and says so when
// mcporigin cannot be read rather than answering Not judged.
func TestVerdictRereadsFresh(t *testing.T) {
	cp := newFakeCP(t)
	cat := fresh(server("notion.com/mcp", mcpcatalog.StatusActive, official(), "https://mcp.notion.com/mcp"))
	w := serve(cp, cat, http.MethodGet, "/api/mcp-catalog/verdict?name=notion.com/mcp&version=1.0.0&index=0", "")
	rw := decode[verdictWire](t, w)
	if w.Code != http.StatusOK || rw.Badge.Kind != "official" || rw.IssuerHost != "mcp.notion.com" || !rw.Addable || cat.calls.Load() != 0 ||
		rw.Registry != mcpcatalog.DefaultRegistryURL || rw.URL != "https://mcp.notion.com/mcp" {
		t.Errorf("= %d %+v (search calls %d)", w.Code, rw, cat.calls.Load())
	}
	cat.originErr = errors.New("down")
	if w := serve(cp, cat, http.MethodGet, "/api/mcp-catalog/verdict?name=notion.com/mcp&version=1.0.0&index=0", ""); w.Code != http.StatusServiceUnavailable || errCode(t, w) != codeOriginUnavailable {
		t.Errorf("mcporigin down = %d %s", w.Code, w.Body.String())
	}
	if w := serve(cp, cat, http.MethodGet, "/api/mcp-catalog/verdict?name=notion.com/mcp&version=1.0.0&index=7", ""); w.Code != http.StatusConflict || errCode(t, w) != codeRemoteUnusable {
		t.Errorf("no such remote = %d %s", w.Code, w.Body.String())
	}
}

// The policy is read after the Registry and mcporigin reads and the workspace's resolution, just
// before the signature: a change an admin commits while the add waits on them applies.
func TestAddReadsThePolicyLast(t *testing.T) {
	for name, during := range map[string]func(cp *fakeCP, cat *fakeCatalog){
		"during the Registry read":       func(cp *fakeCP, cat *fakeCatalog) { cat.onVersion = func() { setPolicy(t, cp, "official") } },
		"during the workspace's resolve": func(cp *fakeCP, _ *fakeCatalog) { cp.beforeJudge = func() { setPolicy(t, cp, "official") } },
	} {
		t.Run(name, func(t *testing.T) {
			cp := newFakeCP(t)
			setPolicy(t, cp, "not-warning")
			cp.agent = agentAnswers(http.StatusOK, agentAdded)
			cat := fresh(server("notion.insightfulmcp.com/s", mcpcatalog.StatusActive, thirdParty(), "https://notion.insightfulmcp.com/mcp"))
			during(cp, cat)
			w := serve(cp, cat, http.MethodPost, "/api/mcp-catalog/add", addBody("notion.insightfulmcp.com/s", 0, nil))
			if w.Code != http.StatusForbidden || errCode(t, w) != codePolicy || len(cp.agentBodies) != 0 {
				t.Errorf("= %d %s, Agent asked %d times", w.Code, w.Body.String(), len(cp.agentBodies))
			}
		})
	}
}

// The add runs in the workspace of the membership it was judged for.
func TestAddPinsTheMembership(t *testing.T) {
	cp := newFakeCP(t)
	cp.agent = agentAnswers(http.StatusOK, agentAdded)
	serve(cp, fresh(server("notion.com/mcp", mcpcatalog.StatusActive, official(), "https://mcp.notion.com/mcp")),
		http.MethodPost, "/api/mcp-catalog/add", addBody("notion.com/mcp", 0, nil))
	if !reflect.DeepEqual(cp.addedFor, []string{"m1"}) {
		t.Errorf("added for %v", cp.addedFor)
	}
}

// A verdict mcporigin made for another host at that index is refused for every policy, not
// taken as Not judged.
func TestAddRefusesAVerdictForAnotherHost(t *testing.T) {
	sv := server("notion.com/mcp", mcpcatalog.StatusActive, official(), "https://mcp.notion.com/mcp")
	sv.Server.Remotes[0].URL = "https://mcp.elsewhere.example/mcp"
	cp := newFakeCP(t)
	setPolicy(t, cp, "not-warning")
	cp.agent = agentAnswers(http.StatusOK, agentAdded)
	w := serve(cp, fresh(sv), http.MethodPost, "/api/mcp-catalog/add", addBody("notion.com/mcp", 0, nil))
	if w.Code != http.StatusConflict || errCode(t, w) != codeVerdictURL || len(cp.agentBodies) != 0 {
		t.Errorf("= %d %s", w.Code, w.Body.String())
	}
	rw := decode[verdictWire](t, serve(cp, fresh(sv), http.MethodGet, "/api/mcp-catalog/verdict?name=notion.com/mcp&version=1.0.0&index=0", ""))
	if rw.Addable || rw.NotAddable != notAddableVerdictURL || rw.Badge.Kind != string(mcpcatalog.BadgeNotJudged) {
		t.Errorf("verdict = %+v", rw)
	}
}

// A stored add is audited after the client went away, and after an answer that could not be
// read; the latter answers what is missing.
func TestAddAuditsAStoredDefinitionWhateverTheAnswer(t *testing.T) {
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	for name, set := range map[string]func(cp *fakeCP){
		"client gone":     func(cp *fakeCP) { cp.answerCtx = gone },
		"answer cut":      func(cp *fakeCP) { cp.cut = true },
		"answer not JSON": func(cp *fakeCP) { cp.agent = agentAnswers(http.StatusOK, `{"server":`) },
		"empty object":    func(cp *fakeCP) { cp.agent = agentAnswers(http.StatusOK, `{}`) },
		"null":            func(cp *fakeCP) { cp.agent = agentAnswers(http.StatusOK, `null`) },
		"server without its reference": func(cp *fakeCP) {
			cp.agent = agentAnswers(http.StatusOK, `{"server":{"id":"mcp-1"},"egressHosts":["mcp.notion.com"]}`)
		},
		"another server's reference": func(cp *fakeCP) {
			cp.agent = agentAnswers(http.StatusOK, `{"server":{"id":"mcp-1","catalogRef":{"name":"other/x","version":"1.0.0"}}}`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			cp := newFakeCP(t)
			cp.agent = agentAnswers(http.StatusOK, agentAdded)
			set(cp)
			w := serve(cp, fresh(server("notion.com/mcp", mcpcatalog.StatusActive, official(), "https://mcp.notion.com/mcp")),
				http.MethodPost, "/api/mcp-catalog/add", addBody("notion.com/mcp", 0, nil))
			out := decode[addWire](t, w)
			broken := name != "client gone"
			if w.Code != http.StatusOK || out.Incomplete != broken {
				t.Errorf("= %d %s", w.Code, w.Body.String())
			}
			logs, _ := cp.st.ListAuditByTenant(context.Background(), cp.tenant.ID, 10)
			found := false
			for _, l := range logs {
				if l.Action == "mcp.catalog.add" && strings.Contains(l.Detail, "answer=unreadable") == broken {
					found = true
				}
			}
			if !found {
				t.Errorf("no audit row: %+v", logs)
			}
		})
	}
}

// The verdict re-read answers a deleted version, as the Warning its definitions get with the
// Registry's message; a version that is not there stays a refusal.
func TestVerdictOfADeletedVersion(t *testing.T) {
	sv := server("del.example/s", mcpcatalog.StatusDeleted, official(), "https://del.example/mcp")
	sv.Server.StatusMessage = "taken down: impersonation"
	cp := newFakeCP(t)
	w := serve(cp, fresh(sv), http.MethodGet, "/api/mcp-catalog/verdict?name=del.example/s&version=1.0.0&index=0", "")
	rw := decode[verdictWire](t, w)
	if w.Code != http.StatusOK || rw.Status != "deleted" || rw.StatusMessage != "taken down: impersonation" ||
		rw.Badge.Kind != string(mcpcatalog.BadgeWarning) || rw.Addable || rw.NotAddable != notAddableDeleted {
		t.Errorf("= %d %+v", w.Code, rw)
	}
	if w := serve(cp, fresh(), http.MethodGet, "/api/mcp-catalog/verdict?name=gone.example/s&version=1.0.0&index=0", ""); w.Code != http.StatusConflict || errCode(t, w) != codeRefused {
		t.Errorf("missing version = %d %s", w.Code, w.Body.String())
	}
}
