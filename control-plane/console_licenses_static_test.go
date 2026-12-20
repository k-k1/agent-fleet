package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The Console's licence notices (console/scripts/afLicenses.js) are linked from Settings, where the
// Markdown pane fetches the .md, and the same bytes are published as .txt for a browser to show when
// the address is opened directly. Both must be served 200 with their text, unhashed (no-store) and
// without a download header. What a browser does with the Content-Type is the .txt's job: Go reads
// the host's mime table for ".md" (/etc/mime.types), which differs per image and may map it to
// something a browser downloads, so only the .txt is held to a text type.
func TestStaticServesLicenceNotices(t *testing.T) {
	dir := t.TempDir()
	const body = "# Third-party licences\n\n### react 19.2.0\n"
	for _, name := range []string{"third-party-licenses.md", "third-party-licenses.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	registerStatic(mux, config{consoleDir: dir})
	for _, name := range []string{"third-party-licenses.md", "third-party-licenses.txt"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", "/"+name, nil))
		if rec.Code != 200 || rec.Body.String() != body {
			t.Fatalf("GET /%s = %d %q", name, rec.Code, rec.Body.String())
		}
		if cd := rec.Header().Get("Content-Disposition"); cd != "" {
			t.Errorf("GET /%s Content-Disposition = %q, a browser would download it", name, cd)
		}
		// Unhashed, so a rebuilt notice is never served from a cache.
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("GET /%s Cache-Control = %q, want no-store", name, cc)
		}
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/third-party-licenses.txt", nil))
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") || !strings.Contains(ct, "charset=utf-8") {
		t.Errorf("the .txt copy Content-Type = %q, want text/plain with charset=utf-8", ct)
	}
}
