package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

func opsEntriesMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /connections/grafana/entries", grafanaEntries.handleAdd)
	mux.HandleFunc("PUT /connections/grafana/entries/{id}", grafanaEntries.handlePut)
	mux.HandleFunc("DELETE /connections/grafana/entries/{id}", grafanaEntries.handleDelete)
	mux.HandleFunc("POST /connections/cloudwatch/entries", cloudwatchEntries.handleAdd)
	mux.HandleFunc("DELETE /connections/cloudwatch/entries/{id}", cloudwatchEntries.handleDelete)
	mux.HandleFunc("POST /connections/aws/entries", awsEntries.handleAdd)
	mux.HandleFunc("PUT /connections/aws/entries/{id}", awsEntries.handlePut)
	return mux
}

// opsCall sends one request and decodes the answer; it fails the test unless the status is want.
func opsCall(t *testing.T, mux *http.ServeMux, method, path, body string, want int) map[string]any {
	t.Helper()
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	if w.Code != want {
		t.Fatalf("%s %s %s: %d %s, want %d", method, path, body, w.Code, w.Body, want)
	}
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return out
}

func opsErrCode(m map[string]any) string {
	e, _ := m["error"].(map[string]any)
	c, _ := e["code"].(string)
	return c
}

// Adding a second connection needs a label on every one; once both are labelled each is
// listed with its id and label, the first one still the card's.
func TestOpsEntriesAddNeedsLabelsOnceThereAreTwo(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	mux := opsEntriesMux()
	first := opsCall(t, mux, "POST", "/connections/grafana/entries", `{"url":"https://prod.example.test","token":"p"}`, 200)
	firstID, _ := first["id"].(string)
	if firstID == "" || first["connected"] != true {
		t.Fatalf("first add = %v", first)
	}
	r := opsCall(t, mux, "POST", "/connections/grafana/entries", `{"label":"stg","url":"https://stg.example.test","token":"s"}`, 400)
	if opsErrCode(r) != errCodeConnOpsLabelRequired {
		t.Fatalf("second add with the first unlabelled = %v", r)
	}
	if s, _ := secrets.Load(); len(s.GrafanaConns()) != 1 {
		t.Fatalf("a refused add was stored: %+v", s.GrafanaConns())
	}
	opsCall(t, mux, "PUT", "/connections/grafana/entries/"+firstID, `{"label":"prod","url":"https://prod.example.test"}`, 200)
	r = opsCall(t, mux, "POST", "/connections/grafana/entries", `{"label":"stg","url":"https://stg.example.test","token":"s"}`, 200)
	conns, _ := r["connections"].([]any)
	if len(conns) != 2 || r["url"] != "https://prod.example.test" {
		t.Fatalf("after the second add = %v", r)
	}
	for i, l := range []string{"prod", "stg"} {
		c := conns[i].(map[string]any)
		if c["label"] != l || c["id"] == "" || c["token"] != nil || c["connected"] != nil {
			t.Fatalf("connection %d = %v", i, c)
		}
	}
	if conns[1].(map[string]any)["id"] != r["id"] {
		t.Fatalf("answered id %v is not the added connection's", r["id"])
	}
	s, _ := secrets.Load()
	if g := s.GrafanaConns(); len(g) != 2 || g[0].Token != "p" || g[1].Token != "s" {
		t.Fatalf("stored = %+v", g)
	}
}

// A relabel keeps the stored token; a new URL without a token is refused, so the token never
// goes to an address it was not entered for.
func TestOpsEntriesGrafanaEditKeepsTokenOnlyForTheSameURL(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	mux := opsEntriesMux()
	id := opsCall(t, mux, "POST", "/connections/grafana/entries", `{"label":"prod","url":"https://prod.example.test","token":"p"}`, 200)["id"].(string)
	opsCall(t, mux, "PUT", "/connections/grafana/entries/"+id, `{"label":"main"}`, 200)
	s, _ := secrets.Load()
	if g := s.GrafanaConns(); len(g) != 1 || g[0].Label != "main" || g[0].Token != "p" || g[0].URL != "https://prod.example.test" || g[0].ID != id {
		t.Fatalf("after relabel = %+v", g)
	}
	r := opsCall(t, mux, "PUT", "/connections/grafana/entries/"+id, `{"label":"main","url":"https://elsewhere.example.test"}`, 400)
	if opsErrCode(r) != errCodeConnGrafanaFields {
		t.Fatalf("new URL without token = %v", r)
	}
	r = opsCall(t, mux, "POST", "/connections/grafana/entries", `{"label":"x","url":"ftp://a"}`, 400)
	if opsErrCode(r) != errCodeConnURLScheme {
		t.Fatalf("bad scheme = %v", r)
	}
}

func TestOpsEntriesLabelAndIDRefusals(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	mux := opsEntriesMux()
	opsCall(t, mux, "POST", "/connections/grafana/entries", `{"label":"prod","url":"https://a.example.test","token":"a"}`, 200)
	if r := opsCall(t, mux, "POST", "/connections/grafana/entries", `{"label":"Prod","url":"https://b.example.test","token":"b"}`, 409); opsErrCode(r) != errCodeConnOpsLabelTaken {
		t.Fatalf("taken label = %v", r)
	}
	if r := opsCall(t, mux, "POST", "/connections/grafana/entries", `{"label":"a b","url":"https://b.example.test","token":"b"}`, 400); opsErrCode(r) != errCodeConnOpsLabelInvalid {
		t.Fatalf("invalid label = %v", r)
	}
	if r := opsCall(t, mux, "PUT", "/connections/grafana/entries/0000aaaa", `{"label":"x"}`, 404); opsErrCode(r) != errCodeConnOpsNotFound {
		t.Fatalf("unknown id = %v", r)
	}
	if r := opsCall(t, mux, "PUT", "/connections/grafana/entries/Bad..", `{"label":"x"}`, 404); opsErrCode(r) != errCodeConnOpsNotFound {
		t.Fatalf("malformed id = %v", r)
	}
	if r := opsCall(t, mux, "DELETE", "/connections/grafana/entries/0000aaaa", ``, 404); opsErrCode(r) != errCodeConnOpsNotFound {
		t.Fatalf("delete unknown = %v", r)
	}
}

// Removing one connection leaves the others, and removing the first moves the next one up to
// where the card reads it.
func TestOpsEntriesDeleteOneLeavesTheOthers(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	seedTwoOpsConns(t)
	mux := opsEntriesMux()
	s, _ := secrets.Load()
	g := s.GrafanaConns()
	r := opsCall(t, mux, "DELETE", "/connections/grafana/entries/"+g[0].ID, ``, 200)
	if r["url"] != "https://stg" || len(r["connections"].([]any)) != 1 {
		t.Fatalf("after deleting the first = %v", r)
	}
	s, _ = secrets.Load()
	if got := s.GrafanaConns(); len(got) != 1 || got[0] != g[1] {
		t.Fatalf("stored = %+v", got)
	}
	if len(s.CloudWatchConns()) != 2 || len(s.AWSConns()) != 2 {
		t.Fatal("deleting a Grafana connection touched another tool")
	}
	cw := s.CloudWatchConns()
	opsCall(t, mux, "DELETE", "/connections/cloudwatch/entries/"+cw[1].ID, ``, 200)
	if s, _ = secrets.Load(); len(s.CloudWatchConns()) != 1 || s.CloudWatchConns()[0] != cw[0] {
		t.Fatalf("cloudwatch = %+v", s.CloudWatchConns())
	}
}

// An SSO-linked connection gets its aws config at connect time, under the name mcp-run gives
// it: the tool's own file for the first connection, one of its own for any other.
func TestOpsEntriesWriteTheAWSConfigOfEachConnection(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	mux := opsEntriesMux()
	sso := `"startUrl":"https://sso.example.test/start","ssoRegion":"us-east-1","accountId":"000000000000","roleName":"ReadOnly"`
	opsCall(t, mux, "POST", "/connections/cloudwatch/entries", `{"label":"prod","profile":"prod",`+sso+`}`, 200)
	second := opsCall(t, mux, "POST", "/connections/cloudwatch/entries", `{"label":"stg","profile":"stg",`+sso+`}`, 200)
	dir := filepath.Join(home, ".aws", "af-ops")
	for _, f := range []string{"cloudwatch.config", "cloudwatch-" + second["id"].(string) + ".config"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Fatalf("config %s: %v", f, err)
		}
	}
	a := opsCall(t, mux, "POST", "/connections/aws/entries", `{"profile":"p","endpoint":"eu-central-1","write":true}`, 200)
	opsCall(t, mux, "PUT", "/connections/aws/entries/"+a["id"].(string), `{"profile":"q"}`, 200)
	s, _ := secrets.Load()
	if got := s.AWSConns(); len(got) != 1 || got[0].Profile != "q" || got[0].Write || got[0].Endpoint != "us-east-1" {
		t.Fatalf("aws after replace = %+v", got)
	}
}
