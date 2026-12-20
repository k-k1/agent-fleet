package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The Console's licence notices (console/scripts/afLicenses.js) are linked from Settings and may
// also be opened by address. A browser shows a text/* response and downloads anything else, so the
// file must not come out as an octet stream or an attachment whatever the host's mime table says
// about ".md" (Go reads /etc/mime.types, which differs per image). The .txt copy is the fallback
// that holds on every host.
func TestStaticServesLicenceNoticesAsText(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"third-party-licenses.md", "third-party-licenses.txt"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("# Third-party licences\n\n### react 19.2.0\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mux := http.NewServeMux()
	registerStatic(mux, config{consoleDir: dir})
	for _, name := range []string{"third-party-licenses.md", "third-party-licenses.txt"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("GET", "/"+name, nil))
		if rec.Code != 200 || !strings.Contains(rec.Body.String(), "react 19.2.0") {
			t.Fatalf("GET /%s = %d %q", name, rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/") || !strings.Contains(ct, "charset=utf-8") {
			t.Errorf("GET /%s Content-Type = %q, want a text/* type with charset=utf-8", name, ct)
		}
		if cd := rec.Header().Get("Content-Disposition"); cd != "" {
			t.Errorf("GET /%s Content-Disposition = %q, a browser would download it", name, cd)
		}
		// Unhashed, so a rebuilt notice is never served from a cache.
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Errorf("GET /%s Cache-Control = %q, want no-store", name, cc)
		}
	}
}
