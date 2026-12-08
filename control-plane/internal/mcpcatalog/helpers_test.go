package mcpcatalog

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// fakeServer is an https test server answering by the exact request URI, as sent on the
// wire, so a test also checks how the client escaped it.
type fakeServer struct {
	*httptest.Server
	mu     sync.Mutex
	routes map[string]http.HandlerFunc
	seen   []string
}

func newFakeServer(t *testing.T) *fakeServer {
	t.Helper()
	fs := &fakeServer{routes: map[string]http.HandlerFunc{}}
	fs.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fs.mu.Lock()
		fs.seen = append(fs.seen, r.RequestURI)
		h, ok := fs.routes[r.RequestURI]
		fs.mu.Unlock()
		if !ok {
			http.Error(w, `{"status":404}`, http.StatusNotFound)
			return
		}
		h(w, r)
	}))
	t.Cleanup(fs.Close)
	return fs
}

func (fs *fakeServer) handle(uri string, h http.HandlerFunc) {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	fs.routes[uri] = h
}

func (fs *fakeServer) json(uri string, body []byte) {
	fs.handle(uri, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	})
}

func (fs *fakeServer) requests() []string {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	return append([]string(nil), fs.seen...)
}

// testFetcher aims a fetcher at the test server with the server's own TLS client. This is
// the only way past the public-only dial, and it exists in tests alone.
func testFetcher(t *testing.T, fs *fakeServer) *fetcher {
	t.Helper()
	u, err := parseBase(fs.URL)
	if err != nil {
		t.Fatal(err)
	}
	return newFetcherWith(u, fs.Client())
}

func testRegistry(t *testing.T, fs *fakeServer) *RegistryClient {
	return &RegistryClient{f: testFetcher(t, fs), official: true, PageLimit: defaultPageLimit, MaxPages: defaultMaxPages}
}

func testOrigin(t *testing.T, fs *fakeServer) *OriginClient {
	return &OriginClient{f: testFetcher(t, fs)}
}

func readTestdata(t *testing.T, rel string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", filepath.FromSlash(rel)))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// mutateJSON decodes b, lets f change it, and encodes it again.
func mutateJSON(t *testing.T, b []byte, f func(m map[string]any)) []byte {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	f(m)
	out, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func escapedName(name string) string { return url.PathEscape(name) }
