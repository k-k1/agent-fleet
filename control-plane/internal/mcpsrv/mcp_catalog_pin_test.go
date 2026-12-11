package mcpsrv

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

const (
	pinToken = "m-pin.tag"
	pinNonce = "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
)

// pinCall asks for the live pin of id as membership mid of tenant, with body.
func pinCall(a ServerAPI, mid, tenant, id, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, "/internal/mcp-servers/"+id+"/catalog-pin", strings.NewReader(body))
	r.Header.Set("Authorization", "Bearer "+pinToken)
	r.SetPathValue("id", id)
	w := httptest.NewRecorder()
	a.CatalogPin(w, r, store.MembershipView{MembershipID: mid, TenantID: tenant})
	return w
}

func pinBody(nonce string) string { return `{"nonce":"` + nonce + `"}` }

// pinRow stores an OAuth row id of tenant-a, pinned when pinned, enabled when enabled.
func pinRow(t *testing.T, a ServerAPI, id string, pinned, enabled bool) store.MCPServerRow {
	t.Helper()
	row := store.MCPServerRow{ID: id, TenantID: "tenant-a", Name: id, Transport: "http", URL: "https://" + id + ".example/mcp",
		Enabled: enabled, Auth: mcpAuthOAuth, CreatedAt: store.NowTS(), UpdatedAt: store.NowTS()}
	if pinned {
		row.Catalog = store.MCPServerCatalog{Registry: "https://registry.example", Name: "io.example/" + id, Version: "1.0.0",
			URL: row.URL, Issuer: "https://as.example/realm"}
	}
	if err := a.store.CreateMCPServer(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	got, _, _ := a.store.GetMCPServer(context.Background(), "tenant-a", id)
	return got
}

// A pinned definition answers its live generation, URL and issuer, signed over the caller's nonce
// with the key of the caller's own token; anything the caller's poll would not get answers
// pinned=false, signed the same way.
func TestCatalogPinAnswersTheLivePinSigned(t *testing.T) {
	a, _ := newMCPServerAPITest(t, true)
	row := pinRow(t, a, "pinned", true, true)
	pinRow(t, a, "unpinned", false, true)
	pinRow(t, a, "disabled", true, false)
	w := pinCall(a, "m-ok", "tenant-a", "pinned", pinBody(pinNonce))
	var got catalogPinAnswer
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if !got.Pinned || got.Gen != 1 || got.Gen != row.Catalog.PinGen || got.URL != row.URL || got.Issuer != row.Catalog.Issuer || got.NoOAuth {
		t.Fatalf("answer %+v", got)
	}
	if got.Sig != CatalogPinSig(pinToken, CatalogPinSigned(pinNonce, "pinned", true, got.Gen, got.URL, got.Issuer, false)) {
		t.Fatal("signature")
	}
	// The signature binds the nonce, the id, the token and every field.
	other := pinNonce[:len(pinNonce)-1] + "B"
	for name, sig := range map[string]string{
		"nonce":  CatalogPinSig(pinToken, CatalogPinSigned(other, "pinned", true, got.Gen, got.URL, got.Issuer, false)),
		"id":     CatalogPinSig(pinToken, CatalogPinSigned(pinNonce, "other", true, got.Gen, got.URL, got.Issuer, false)),
		"token":  CatalogPinSig("m-pin.other", CatalogPinSigned(pinNonce, "pinned", true, got.Gen, got.URL, got.Issuer, false)),
		"gen":    CatalogPinSig(pinToken, CatalogPinSigned(pinNonce, "pinned", true, got.Gen+1, got.URL, got.Issuer, false)),
		"issuer": CatalogPinSig(pinToken, CatalogPinSigned(pinNonce, "pinned", true, got.Gen, got.URL, got.Issuer+"/", false)),
		"url":    CatalogPinSig(pinToken, CatalogPinSigned(pinNonce, "pinned", true, got.Gen, got.URL+"/", got.Issuer, false)),
		"oauth":  CatalogPinSig(pinToken, CatalogPinSigned(pinNonce, "pinned", true, got.Gen, got.URL, got.Issuer, true)),
	} {
		if sig == got.Sig {
			t.Errorf("the signature does not cover the %s", name)
		}
	}
	for name, c := range map[string]struct{ tenant, id string }{
		"unpinned":       {"tenant-a", "unpinned"},
		"disabled":       {"tenant-a", "disabled"},
		"gone":           {"tenant-a", "none"},
		"another tenant": {"tenant-b", "pinned"},
	} {
		w := pinCall(a, "m-ok", c.tenant, c.id, pinBody(pinNonce))
		var ans catalogPinAnswer
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &ans) != nil || ans.Pinned || ans.Gen != 0 || ans.URL != "" || ans.Issuer != "" ||
			ans.Sig != CatalogPinSig(pinToken, CatalogPinSigned(pinNonce, c.id, false, 0, "", "", false)) {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
}

// The body is the nonce and nothing else.
func TestCatalogPinTakesOnlyANonce(t *testing.T) {
	a, _ := newMCPServerAPITest(t, true)
	pinRow(t, a, "pinned", true, true)
	for name, body := range map[string]string{
		"empty":                ``,
		"no nonce":             `{}`,
		"short":                pinBody("AAAAAAAAAAAAAAAAAAAAA"),
		"long":                 pinBody(strings.Repeat("A", 65)),
		"not base64url":        pinBody(strings.Repeat("A", 30) + "+/"),
		"another field":        `{"nonce":"` + pinNonce + `","id":"x"}`,
		"two values":           pinBody(pinNonce) + pinBody(pinNonce),
		"too large":            `{"nonce":"` + pinNonce + `"` + strings.Repeat(" ", 300) + `}`,
		"a brace after":        pinBody(pinNonce) + `}`,
		"a bracket after":      pinBody(pinNonce) + `]`,
		"text after":           pinBody(pinNonce) + `x`,
		"past the bound after": pinBody(pinNonce) + strings.Repeat(" ", 300),
	} {
		if w := pinCall(a, "m-body", "tenant-a", "pinned", body); w.Code != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
	if w := pinCall(a, "m-body", "tenant-a", "pinned", pinBody(pinNonce)+" \n"); w.Code != http.StatusOK {
		t.Errorf("trailing whitespace within the bound: %d %s", w.Code, w.Body)
	}
	for _, n := range []string{strings.Repeat("A", 22), strings.Repeat("a-_9", 16)} {
		if w := pinCall(a, "m-body", "tenant-a", "pinned", pinBody(n)); w.Code != http.StatusOK {
			t.Errorf("%s: %d %s", n, w.Code, w.Body)
		}
	}
}

// Each workspace has its own bound on the checks in flight; spending one's leaves the others
// alone, and a check that ends gives its slot back.
func TestCatalogPinIsBoundedPerWorkspace(t *testing.T) {
	a, _ := newMCPServerAPITest(t, true)
	pinRow(t, a, "pinned", true, true)
	old := catalogPinBounds
	catalogPinBounds = &pinBounds{by: map[string]int{}}
	t.Cleanup(func() { catalogPinBounds = old })
	for i := 0; i < 3*catalogPinInFlight; i++ {
		if w := pinCall(a, "m-seq", "tenant-a", "pinned", pinBody(pinNonce)); w.Code != http.StatusOK {
			t.Fatalf("check %d one at a time: %d", i, w.Code)
		}
	}
	var dones []func()
	for i := 0; i < catalogPinInFlight; i++ {
		done, ok := catalogPinBounds.enter("m-busy")
		if !ok {
			t.Fatalf("slot %d refused", i)
		}
		dones = append(dones, done)
	}
	w := pinCall(a, "m-busy", "tenant-a", "pinned", pinBody(pinNonce))
	if w.Code != http.StatusTooManyRequests || w.Header().Get("Retry-After") != "1" {
		t.Fatalf("over the bound: %d", w.Code)
	}
	if w := pinCall(a, "m-other", "tenant-a", "pinned", pinBody(pinNonce)); w.Code != http.StatusOK {
		t.Fatalf("another workspace: %d", w.Code)
	}
	dones[0]()
	if w := pinCall(a, "m-busy", "tenant-a", "pinned", pinBody(pinNonce)); w.Code != http.StatusOK {
		t.Fatalf("a slot given back: %d", w.Code)
	}
	for _, d := range dones[1:] {
		d()
	}
	catalogPinBounds.mu.Lock()
	left := len(catalogPinBounds.by)
	catalogPinBounds.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d entries left with nothing in flight", left)
	}
}

// A row Distribute leaves out because its headers do not open is not pinned here either.
func TestCatalogPinHidesARowDistributeLeavesOut(t *testing.T) {
	a, _ := newMCPServerAPITest(t, true)
	row := store.MCPServerRow{ID: "broken", TenantID: "tenant-a", Name: "broken", Transport: "http", URL: "https://broken.example/mcp",
		Enabled: true, Auth: mcpAuthOAuth, HeadersEnc: "bm90LWEtdmFsaWQtY2lwaGVydGV4dA==", KeyRef: "tenant-a",
		CreatedAt: store.NowTS(), UpdatedAt: store.NowTS(),
		Catalog: store.MCPServerCatalog{Registry: "https://registry.example", Name: "io.example/broken", Version: "1.0.0",
			URL: "https://broken.example/mcp", Issuer: "https://as.example/realm"}}
	if err := a.store.CreateMCPServer(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	w := pinCall(a, "m-ok", "tenant-a", "broken", pinBody(pinNonce))
	var ans catalogPinAnswer
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &ans) != nil || ans.Pinned ||
		ans.Sig != CatalogPinSig(pinToken, CatalogPinSigned(pinNonce, "broken", false, 0, "", "", false)) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	dw := httptest.NewRecorder()
	a.Distribute(dw, httptest.NewRequest(http.MethodGet, "/internal/mcp-servers", nil), store.MembershipView{TenantID: "tenant-a"})
	if strings.Contains(dw.Body.String(), `"broken"`) {
		t.Fatalf("Distribute serves the row: %s", dw.Body)
	}
}

// agentPinAnswersPath is the answers the Agent's tests verify (catalog_pin.go there): what this
// route writes must be those bytes' values exactly, signature included.
const agentPinAnswersPath = "../../../workspace/agent/internal/mcpreg/testdata/catalog-pin-answers.json"

func TestCatalogPinAnswersMatchTheAgentsFixture(t *testing.T) {
	raw, err := os.ReadFile(agentPinAnswersPath)
	if err != nil {
		t.Fatal(err)
	}
	var fx struct {
		Token string `json:"token"`
		Nonce string `json:"nonce"`
		Cases []struct {
			ID     string         `json:"id"`
			Answer map[string]any `json:"answer"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &fx); err != nil || len(fx.Cases) == 0 {
		t.Fatalf("%v %d", err, len(fx.Cases))
	}
	if fx.Token != pinToken {
		t.Fatalf("the fixture's token %q is not this test's %q", fx.Token, pinToken)
	}
	a, _ := newMCPServerAPITest(t, true)
	pinRow(t, a, "pinned", true, true)
	pinRow(t, a, "unpinned", false, true)
	// A pin whose version signs in without OAuth.
	noOAuth := store.MCPServerRow{ID: "no-oauth", TenantID: "tenant-a", Name: "no-oauth", Transport: "http",
		URL: "https://no-oauth.example/mcp", Enabled: true, CreatedAt: store.NowTS(), UpdatedAt: store.NowTS(),
		Catalog: store.MCPServerCatalog{Registry: "https://registry.example", Name: "io.example/no-oauth", Version: "1.0.0",
			URL: "https://no-oauth.example/mcp", NoOAuth: true}}
	if err := a.store.CreateMCPServer(context.Background(), noOAuth); err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, c := range fx.Cases {
		seen[c.ID] = true
		w := pinCall(a, "m-fx", "tenant-a", c.ID, pinBody(fx.Nonce))
		// Compared as JSON objects, key by key: a decoder matches field names without regard to
		// case, so a struct comparison would not see a renamed key.
		var got map[string]any
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil {
			t.Fatalf("%s: %d %s", c.ID, w.Code, w.Body)
		}
		if !reflect.DeepEqual(got, c.Answer) {
			t.Errorf("%s: the route answers %v, the Agent's fixture %v", c.ID, got, c.Answer)
		}
	}
	for _, id := range []string{"pinned", "unpinned", "no-oauth"} {
		if !seen[id] {
			t.Errorf("the fixture has no %q case", id)
		}
	}
}
