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
	mux.HandleFunc("DELETE /connections/aws/entries/{id}", awsEntries.handleDelete)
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
	for _, f := range []string{"cloudwatch.config", "conn/cloudwatch-" + second["id"].(string) + ".config"} {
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

func readOpsConfig(t *testing.T, home, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(home, ".aws", "af-ops", name+".config"))
	if err != nil {
		return ""
	}
	return string(b)
}

func ssoBody(label, account string) string {
	return `{"label":"` + label + `","profile":"ops","startUrl":"https://sso.example.test/start","ssoRegion":"us-east-1","accountId":"` + account + `","roleName":"ReadOnly"}`
}

// Removing the first SSO-linked connection moves the next one into the front file as well as
// its own, and removes the files no connection rides any more.
func TestOpsEntriesDeleteFirstRewritesItsAWSConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	mux := opsEntriesMux()
	a := opsCall(t, mux, "POST", "/connections/cloudwatch/entries", ssoBody("prod", "111111111111"), 200)["id"].(string)
	b := opsCall(t, mux, "POST", "/connections/cloudwatch/entries", ssoBody("stg", "222222222222"), 200)["id"].(string)
	if !strings.Contains(readOpsConfig(t, home, "cloudwatch"), "111111111111") || !strings.Contains(readOpsConfig(t, home, "conn/cloudwatch-"+b), "222222222222") {
		t.Fatal("configs before the delete do not match the connections")
	}
	opsCall(t, mux, "DELETE", "/connections/cloudwatch/entries/"+a, ``, 200)
	if got := readOpsConfig(t, home, "cloudwatch"); !strings.Contains(got, "222222222222") || strings.Contains(got, "111111111111") {
		t.Fatalf("the first config after deleting the first = %q", got)
	}
	if got := readOpsConfig(t, home, "conn/cloudwatch-"+b); !strings.Contains(got, "222222222222") {
		t.Fatalf("the promoted connection's own config = %q", got)
	}
	if readOpsConfig(t, home, "conn/cloudwatch-"+a) != "" {
		t.Fatal("the removed connection's own config was left behind")
	}
	r := opsCall(t, mux, "DELETE", "/connections/cloudwatch/entries/"+b, ``, 200)
	if readOpsConfig(t, home, "cloudwatch") != "" {
		t.Fatal("the config of the last connection was left behind")
	}
	if conns, ok := r["connections"].([]any); !ok || len(conns) != 0 || r["connected"] != false {
		t.Fatalf("status after the last delete = %v", r)
	}
}

// A store that refuses to save leaves the aws config as the stored connection has it, not as
// the failed edit would have.
func TestOpsEntriesFailedSaveRestoresTheAWSConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AF_SECRET_KEY", "")
	mux := opsEntriesMux()
	opsCall(t, mux, "POST", "/connections/aws/entries", ssoBody("prod", "111111111111"), 200)
	b := opsCall(t, mux, "POST", "/connections/aws/entries", ssoBody("stg", "222222222222"), 200)["id"].(string)
	dir := filepath.Dir(secrets.Path())
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	opsCall(t, mux, "PUT", "/connections/aws/entries/"+b, ssoBody("stg", "333333333333"), 500)
	_ = os.Chmod(dir, 0o700)
	if got := readOpsConfig(t, home, "conn/aws-"+b); !strings.Contains(got, "222222222222") {
		t.Fatalf("config after a failed save = %q", got)
	}
	s, _ := secrets.Load()
	if got := s.AWSConns(); len(got) != 2 || got[1].AccountID != "222222222222" {
		t.Fatalf("store after a failed save = %+v", got)
	}
}

// The one-connection card gives a connection it creates an id of its own: a reference to a
// removed one that answered to "default" must not reach it.
func TestOpsCardCreateGetsItsOwnID(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SECRET_KEY", "")
	if err := secrets.Update(func(d *secrets.Data) error {
		d.Grafana = &secrets.GrafanaCreds{URL: "https://a.example.test", Token: "a"}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s, _ := secrets.Load()
	if g := s.GrafanaConns(); g[0].ID != secrets.PrimaryOpsConnID {
		t.Fatalf("a connection stored before ids = %+v", g)
	}
	serveConn(t, handlePutGrafanaConn, "PUT", "/connections/grafana", `{"url":"https://a2.example.test","token":"a"}`)
	if s, _ = secrets.Load(); s.GrafanaConns()[0].ID != secrets.PrimaryOpsConnID {
		t.Fatal("editing the old connection changed its id")
	}
	serveConn(t, handleDeleteGrafanaConn, "DELETE", "/connections/grafana", "")
	serveConn(t, handlePutGrafanaConn, "PUT", "/connections/grafana", `{"url":"https://b.example.test","token":"b"}`)
	serveConn(t, handlePutCloudWatchConn, "PUT", "/connections/cloudwatch", `{"profile":"p"}`)
	serveConn(t, handlePutAWSMCPConn, "PUT", "/connections/aws", `{"profile":"p"}`)
	s, _ = secrets.Load()
	for tool, id := range map[string]string{"grafana": s.GrafanaConns()[0].ID, "cloudwatch": s.CloudWatchConns()[0].ID, "aws": s.AWSConns()[0].ID} {
		if id == "" || id == secrets.PrimaryOpsConnID {
			t.Errorf("%s created by the card has id %q", tool, id)
		}
	}
}

func TestOpsEntriesGrafanaURLNeedsAHost(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	mux := opsEntriesMux()
	for _, u := range []string{"https:///dashboards", "/", "https://", "https://:443"} {
		if r := opsCall(t, mux, "POST", "/connections/grafana/entries", `{"url":"`+u+`","token":"t"}`, 400); opsErrCode(r) != errCodeConnURLScheme {
			t.Fatalf("%q = %v", u, r)
		}
	}
}

// A folder the login files cannot be written to or removed from does not stop a disconnect or a
// save that needs no login file: on main neither touched the folder.
func TestOpsCardsDoNotDependOnTheLoginFolder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AF_SECRET_KEY", "")
	mux := opsEntriesMux()
	opsCall(t, mux, "POST", "/connections/cloudwatch/entries", ssoBody("", "111111111111"), 200)
	opsCall(t, mux, "POST", "/connections/aws/entries", ssoBody("", "111111111111"), 200)
	dir := filepath.Join(home, ".aws", "af-ops")
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	serveConn(t, handlePutAWSMCPConn, "PUT", "/connections/aws", `{"profile":"manual"}`)
	serveConn(t, handleDeleteCloudWatchConn, "DELETE", "/connections/cloudwatch", "")
	serveConn(t, handleDeleteAWSMCPConn, "DELETE", "/connections/aws", "")
	s, _ := secrets.Load()
	if len(s.CloudWatchConns())+len(s.AWSConns()) != 0 {
		t.Fatalf("left: %+v %+v", s.CloudWatchConns(), s.AWSConns())
	}
	// An SSO-linked save does need its own file, and is refused without it.
	own := filepath.Join(dir, "conn")
	if err := os.Chmod(own, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(own, 0o700) })
	w := httptest.NewRecorder()
	handlePutAWSMCPConn(w, httptest.NewRequest("PUT", "/connections/aws", strings.NewReader(ssoBody("", "222222222222"))))
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("SSO save without its file: %d %s", w.Code, w.Body)
	}
	if s, _ = secrets.Load(); len(s.AWSConns()) != 0 {
		t.Fatal("an SSO save whose file failed was stored")
	}
}

// A refused request whose sync never ran leaves the folder alone, and so does a successful one
// for a file no connection had.
func TestOpsEntriesLeaveForeignFilesAlone(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".aws", "af-ops")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	foreign := filepath.Join(dir, "aws-mine.config")
	if err := os.WriteFile(foreign, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	mux := opsEntriesMux()
	opsCall(t, mux, "POST", "/connections/aws/entries", ssoBody("", "111111111111"), 200)
	opsCall(t, mux, "PUT", "/connections/aws/entries/mine", ssoBody("", "1"), 404)
	opsCall(t, mux, "DELETE", "/connections/cloudwatch/entries/mine", ``, 404)
	if _, err := os.Stat(foreign); err != nil {
		t.Fatalf("a file the Agent did not write was removed: %v", err)
	}
}

// A stop between a sync and its save leaves a login file the store does not hold; the next
// Agent start writes it again from the store.
func TestOpsLoginFilesAreRewrittenAtStart(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	mux := opsEntriesMux()
	opsCall(t, mux, "POST", "/connections/aws/entries", ssoBody("", "111111111111"), 200)
	if err := os.WriteFile(filepath.Join(home, ".aws", "af-ops", "aws.config"), []byte("unsaved"), 0o600); err != nil {
		t.Fatal(err)
	}
	// A connection whose add stopped before its save left a file of its own.
	orphan := filepath.Join(home, ".aws", "af-ops", "conn", "aws-0badf00d.config")
	if err := os.MkdirAll(filepath.Dir(orphan), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(orphan, []byte("unsaved"), 0o600); err != nil {
		t.Fatal(err)
	}
	syncOpsAWSAtStart()
	if _, err := os.Stat(orphan); !os.IsNotExist(err) {
		t.Fatalf("the file of a connection never stored is still there: %v", err)
	}
	if got := readOpsConfig(t, home, "aws"); !strings.Contains(got, "111111111111") {
		t.Fatalf("login file after start = %q", got)
	}
}

// A stale login file that cannot be removed does not refuse an SSO-linked save whose own file
// was written, and neither does another connection's file that cannot be written.
func TestOpsEntriesSaveDespiteOtherFiles(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	mux := opsEntriesMux()
	opsCall(t, mux, "POST", "/connections/aws/entries", ssoBody("prod", "111111111111"), 200)
	b := opsCall(t, mux, "POST", "/connections/aws/entries", ssoBody("stg", "222222222222"), 200)["id"].(string)
	dir := filepath.Join(home, ".aws", "af-ops")
	// A stale entry that cannot be removed: a folder with something in it.
	if err := os.MkdirAll(filepath.Join(dir, "conn", "aws-0badf00d.config", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	// The first connection's file cannot be rewritten.
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	if err := os.WriteFile(filepath.Join(dir, "aws.config"), []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	opsCall(t, mux, "PUT", "/connections/aws/entries/"+b, ssoBody("stg", "333333333333"), 200)
	if got := readOpsConfig(t, home, "conn/aws-"+b); !strings.Contains(got, "333333333333") {
		t.Fatalf("B's login file = %q", got)
	}
	if s, _ := secrets.Load(); s.AWSConns()[1].AccountID != "333333333333" {
		t.Fatalf("B was not saved: %+v", s.AWSConns())
	}
}

// Removing the first connection while the front login file cannot be replaced still disconnects
// it, and the next connection keeps the login file it had.
func TestOpsEntriesDeleteFirstWhenTheFrontFileIsStuck(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	mux := opsEntriesMux()
	a := opsCall(t, mux, "POST", "/connections/aws/entries", ssoBody("prod", "111111111111"), 200)["id"].(string)
	b := opsCall(t, mux, "POST", "/connections/aws/entries", ssoBody("stg", "222222222222"), 200)["id"].(string)
	dir := filepath.Join(home, ".aws", "af-ops")
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	opsCall(t, mux, "DELETE", "/connections/aws/entries/"+a, ``, 200)
	if got := readOpsConfig(t, home, "conn/aws-"+b); !strings.Contains(got, "222222222222") {
		t.Fatalf("B's login file = %q", got)
	}
	if s, _ := secrets.Load(); len(s.AWSConns()) != 1 || s.AWSConns()[0].ID != b {
		t.Fatalf("left: %+v", s.AWSConns())
	}
}

// Turning the AWS write tools off changes nothing in the login file, so the card saves it while
// the folder cannot be written, as it did before several connections.
func TestOpsCardTurnsWriteOffWithAReadOnlyFolder(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	on := strings.TrimSuffix(ssoBody("", "111111111111"), "}") + `,"write":true}`
	serveConn(t, handlePutAWSMCPConn, "PUT", "/connections/aws", on)
	dir := filepath.Join(home, ".aws", "af-ops")
	before := readOpsConfig(t, home, "aws")
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
	serveConn(t, handlePutAWSMCPConn, "PUT", "/connections/aws", ssoBody("", "111111111111"))
	if s, _ := secrets.Load(); s.AWS == nil || s.AWS.Write {
		t.Fatalf("stored: %+v", s.AWS)
	}
	if got := readOpsConfig(t, home, "aws"); got != before || !strings.Contains(got, "111111111111") {
		t.Fatalf("login file = %q, was %q", got, before)
	}
}

// The Console never sees a connection's SSO meta, so an edit naming no profile is a relabel: it
// keeps the stored profile with its SSO meta (and, for AWS, the endpoint and write setting). An
// add naming no profile is still refused.
func TestOpsEntriesRelabelKeepsTheAWSProfile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	mux := opsEntriesMux()
	mux.HandleFunc("PUT /connections/cloudwatch/entries/{id}", cloudwatchEntries.handlePut)
	cw := opsCall(t, mux, "POST", "/connections/cloudwatch/entries", ssoBody("", "000000000000"), 200)
	opsCall(t, mux, "PUT", "/connections/cloudwatch/entries/"+cw["id"].(string), `{"label":"prod"}`, 200)
	a := opsCall(t, mux, "POST", "/connections/aws/entries", `{"profile":"p","region":"eu-west-1","endpoint":"eu-central-1","write":true,"startUrl":"https://sso.example.test/start","ssoRegion":"us-east-1","accountId":"111111111111","roleName":"Admin"}`, 200)
	opsCall(t, mux, "PUT", "/connections/aws/entries/"+a["id"].(string), `{"label":"ops"}`, 200)
	s, _ := secrets.Load()
	if got := s.CloudWatchConns(); len(got) != 1 || got[0].Label != "prod" || got[0].Profile != "ops" || got[0].StartURL == "" || got[0].AccountID != "000000000000" {
		t.Fatalf("cloudwatch after relabel = %+v", got)
	}
	if got := s.AWSConns(); len(got) != 1 || got[0].Label != "ops" || got[0].Profile != "p" || got[0].Region != "eu-west-1" || got[0].Endpoint != "eu-central-1" || !got[0].Write || got[0].StartURL == "" || got[0].AccountID != "111111111111" {
		t.Fatalf("aws after relabel = %+v", got)
	}
	for _, tool := range []string{"cloudwatch", "aws"} {
		if r := opsCall(t, mux, "POST", "/connections/"+tool+"/entries", `{"label":"x"}`, 400); opsErrCode(r) != errCodeConnAWSProfileRequired {
			t.Fatalf("%s add without profile = %v", tool, r)
		}
	}
}
