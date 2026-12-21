package mcpcatalog

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// changesBody is a changes.json as mcporigin publishes it (measured on the live file of
// 2026-12-21: keys info, summary, changes; info.compared and info.previous.generatedAt), with the
// parts a test varies filled in.
func changesBody(info, rows string) []byte {
	return []byte(`{"info":` + info + `,"summary":{"added":1,"removed":0,"changed":1},"changes":[` + rows + `]}`)
}

const changesInfo = `{"schemaVersion":3,"specVersion":"0.24-draft","generatedAt":"2026-12-21T03:26:25Z",` +
	`"source":"https://registry.modelcontextprotocol.io","compared":true,` +
	`"previous":{"generatedAt":"2026-12-20T03:26:24Z"},"specVersionChanged":false,"overlayChanged":false}`

const changesRows = `{"name":"ai.allgas/mcp","url":"https://mcp.allgas.ai/mcp","change":"added",` +
	`"after":{"index":0,"version":"3.1.1","tier":"first-party","relativeTo":{"domain":"allgas.ai"}}},` +
	`{"name":"app.crawlie/crawlie","url":"https://crawlie.app/mcp","change":"removed",` +
	`"before":{"index":0,"version":"0.1.0","tier":"warning","warningBy":"issuer"}},` +
	`{"name":"ai.allgas/mcp","url":"https://other.allgas.ai/mcp","change":"changed",` +
	`"before":{"index":1,"version":"3.1.1","tier":"unconfirmed","unconfirmedBy":"x"},"after":{"index":1,"version":"3.1.1","tier":"warning","warningBy":"issuer"}}`

func serveChanges(t *testing.T, body []byte) *OriginClient {
	t.Helper()
	fs := newFakeServer(t)
	fs.json("/v0/changes.json", body)
	return testOrigin(t, fs)
}

func TestChangesKeepsTheNamesOfTheRows(t *testing.T) {
	got, err := serveChanges(t, changesBody(changesInfo, changesRows)).Changes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !got.Complete() {
		t.Fatalf("a compared publication with no omitted rows is complete: %+v", got)
	}
	if want := time.Date(2026, 12, 21, 3, 26, 25, 0, time.UTC); !got.GeneratedAt.Equal(want) {
		t.Fatalf("generatedAt = %v", got.GeneratedAt)
	}
	if want := time.Date(2026, 12, 20, 3, 26, 24, 0, time.UTC); !got.PreviousGeneratedAt.Equal(want) {
		t.Fatalf("previous = %v", got.PreviousGeneratedAt)
	}
	if len(got.Names) != 2 {
		t.Fatalf("names = %v, want the two names once each", got.Names)
	}
	for _, n := range []string{"ai.allgas/mcp", "app.crawlie/crawlie"} {
		if _, ok := got.Names[n]; !ok {
			t.Errorf("%s is not in %v", n, got.Names)
		}
	}
}

func TestChangesIsNotCompleteWhenTheComparisonIsNot(t *testing.T) {
	cases := map[string]string{
		"not compared":     strings.Replace(changesInfo, `"compared":true`, `"compared":false`, 1),
		"no previous":      strings.Replace(changesInfo, `"previous":{"generatedAt":"2026-12-20T03:26:24Z"},`, ``, 1),
		"rows omitted n":   strings.Replace(changesInfo, `"compared":true`, `"compared":true,"rowsOmitted":12`, 1),
		"rows omitted t":   strings.Replace(changesInfo, `"compared":true`, `"compared":true,"rowsOmitted":true`, 1),
		"rows omitted str": strings.Replace(changesInfo, `"compared":true`, `"compared":true,"rowsOmitted":{"rows":3}`, 1),
	}
	for name, info := range cases {
		got, err := serveChanges(t, changesBody(info, changesRows)).Changes(context.Background())
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got.Complete() {
			t.Errorf("%s: complete, want a gap: %+v", name, got)
		}
	}
	// rowsOmitted that says none were omitted is not a gap, wherever the file puts it.
	for name, body := range map[string][]byte{
		"info zero":    changesBody(strings.Replace(changesInfo, `"compared":true`, `"compared":true,"rowsOmitted":0`, 1), changesRows),
		"info false":   changesBody(strings.Replace(changesInfo, `"compared":true`, `"compared":true,"rowsOmitted":false`, 1), changesRows),
		"info null":    changesBody(strings.Replace(changesInfo, `"compared":true`, `"compared":true,"rowsOmitted":null`, 1), changesRows),
		"summary zero": []byte(`{"info":` + changesInfo + `,"summary":{"rowsOmitted":0},"changes":[]}`),
	} {
		got, err := serveChanges(t, body).Changes(context.Background())
		if err != nil || !got.Complete() {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
	// Omitted rows named in the summary or at the top are a gap too.
	for name, body := range map[string][]byte{
		"summary": []byte(`{"info":` + changesInfo + `,"summary":{"rowsOmitted":5},"changes":[]}`),
		"top":     []byte(`{"info":` + changesInfo + `,"rowsOmitted":5,"changes":[]}`),
	} {
		got, err := serveChanges(t, body).Changes(context.Background())
		if err != nil || got.Complete() {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
}

func TestChangesKeysInAnyOrder(t *testing.T) {
	body := []byte(`{"changes":[` + changesRows + `],"extra":{"a":[1,2]},"info":` + changesInfo + `}`)
	got, err := serveChanges(t, body).Changes(context.Background())
	if err != nil || !got.Complete() || len(got.Names) != 2 {
		t.Fatalf("%+v, %v", got, err)
	}
}

func TestChangesRefusesWhatItCannotVouchFor(t *testing.T) {
	wrongSchema := strings.Replace(changesInfo, `"schemaVersion":3`, `"schemaVersion":4`, 1)
	otherSource := strings.Replace(changesInfo, `https://registry.modelcontextprotocol.io`, `https://example.com`, 1)
	cases := map[string][]byte{
		"truncated":         []byte(`{"info":` + changesInfo + `,"changes":[{"name":"a/b"`),
		"not an object":     []byte(`[1]`),
		"no info":           []byte(`{"changes":[]}`),
		"schema version":    changesBody(wrongSchema, changesRows),
		"source":            changesBody(otherSource, changesRows),
		"changes not array": []byte(`{"info":` + changesInfo + `,"changes":{"a":1}}`),
		"row not object":    []byte(`{"info":` + changesInfo + `,"changes":[7]}`),
		"bad previous time": changesBody(strings.Replace(changesInfo, `2026-12-20T03:26:24Z`, `yesterday`, 1), changesRows),
		"no changes key":    []byte(`{"info":` + changesInfo + `,"summary":{"added":10}}`),
		"data after":        append(changesBody(changesInfo, changesRows), []byte(` {"x":1}`)...),
	}
	for name, body := range cases {
		if _, err := serveChanges(t, body).Changes(context.Background()); !errors.Is(err, ErrMalformed) {
			t.Errorf("%s: err = %v, want ErrMalformed", name, err)
		}
	}
}

func TestChangesNotFoundAndServerErrors(t *testing.T) {
	fs := newFakeServer(t)
	if _, err := testOrigin(t, fs).Changes(context.Background()); !errors.Is(err, ErrNotFound) {
		t.Fatalf("404: err = %v", err)
	}
	fs.handle("/v0/changes.json", func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "x", http.StatusBadGateway) })
	var se *StatusError
	if _, err := testOrigin(t, fs).Changes(context.Background()); !errors.As(err, &se) || se.Code != http.StatusBadGateway {
		t.Fatalf("502: err = %v", err)
	}
}

// A file over the cap is an error, not the part that fits: a list cut short would read as a
// complete one with fewer names.
func TestChangesOverTheCapIsAnError(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"info":` + changesInfo + `,"changes":[`)
	row := `{"name":"a/b","url":"https://x.example/mcp","change":"added","after":{"index":0,"version":"1","tier":"unconfirmed","unconfirmedBy":"` +
		strings.Repeat("x", 1<<16) + `"}},`
	for b.Len() < maxChangesBytes+1<<10 {
		b.WriteString(row)
	}
	b.WriteString(`{"name":"z/z"}]}`)
	if _, err := serveChanges(t, []byte(b.String())).Changes(context.Background()); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
}

// A file over DefaultMaxBytes but inside its own cap is read, which is the reason it has one.
func TestChangesReadsMoreThanTheFetchCap(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"info":` + changesInfo + `,"changes":[`)
	pad := strings.Repeat("x", 1<<10)
	n := 0
	for b.Len() < DefaultMaxBytes+1<<20 {
		fmt.Fprintf(&b, `{"name":"n%d/s","url":"https://x.example/mcp","change":"added","after":{"index":0,"version":"1","tier":"unconfirmed","unconfirmedBy":"%s"}},`, n, pad)
		n++
	}
	b.WriteString(`{"name":"last/s"}]}`)
	got, err := serveChanges(t, []byte(b.String())).Changes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Names) != n+1 {
		t.Fatalf("names = %d, want %d", len(got.Names), n+1)
	}
}

func TestChangesNameBounds(t *testing.T) {
	rows := `{"name":""},{"name":"` + strings.Repeat("n", maxIDBytes+1) + `"},{"name":"ok/one"}`
	got, err := serveChanges(t, changesBody(changesInfo, rows)).Changes(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := got.Names["ok/one"]; !ok || len(got.Names) != 1 {
		t.Fatalf("names = %v, want only the usable one", got.Names)
	}
}

func TestChangesRequestIsTheStaticFile(t *testing.T) {
	fs := newFakeServer(t)
	fs.json("/v0/changes.json", changesBody(changesInfo, changesRows))
	if _, err := testOrigin(t, fs).Changes(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := fs.requests(); len(got) != 1 || got[0] != "/v0/changes.json" {
		t.Fatalf("requests %q", got)
	}
}

// The deadline of the read is the request's own (changesTimeout), not the Client.Timeout the
// production client carries for its short requests: a read longer than that must go through.
func TestChangesIsNotCutByTheClientTimeout(t *testing.T) {
	fs := newFakeServer(t)
	fs.handle("/v0/changes.json", func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(150 * time.Millisecond)
		_, _ = w.Write(changesBody(changesInfo, changesRows))
	})
	u, err := parseBase(fs.URL)
	if err != nil {
		t.Fatal(err)
	}
	hc := *fs.Client()
	hc.Timeout = 20 * time.Millisecond
	c := &OriginClient{f: newFetcherWith(u, &hc)}
	if _, err := c.Changes(context.Background()); err != nil {
		t.Fatalf("a read inside changesTimeout failed: %v", err)
	}
}
