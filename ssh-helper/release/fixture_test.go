package main

import (
	"crypto/ed25519"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"
)

// fixture is a release channel served over https from memory, signed by a throwaway key.
// The installers must trust only that key: tests alter what the server returns after
// signing, or sign with another key, and expect a refusal with nothing installed.
type fixture struct {
	t       *testing.T
	srv     *httptest.Server
	priv    ed25519.PrivateKey
	pub     ed25519.PublicKey
	files   map[string][]byte // path under /ch/ -> body
	hits    atomic.Int32
	caFile  string
	Channel string
}

func platformName() string {
	goarch := runtime.GOARCH
	return FileName(testVersion, runtime.GOOS, goarch)
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, files: map[string][]byte{}}
	f.priv, f.pub = newKey(t)
	f.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		b, ok := f.files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Write(b)
	}))
	t.Cleanup(f.srv.Close)
	f.Channel = f.srv.URL + "/ch"
	f.caFile = filepath.Join(t.TempDir(), "ca.pem")
	cert := f.srv.Certificate()
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})
	if err := os.WriteFile(f.caFile, pemBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	f.publish(f.priv)
	return f
}

// publish (re)builds the six fake builds and the manifest and signs them with key.
func (f *fixture) publish(key ed25519.PrivateKey) {
	f.t.Helper()
	dir := fakeFiles(f.t, testVersion)
	m, err := BuildManifest(dir, testVersion, f.Channel, testReleased)
	if err != nil {
		f.t.Fatal(err)
	}
	mb, err := m.Marshal()
	if err != nil {
		f.t.Fatal(err)
	}
	f.files = map[string][]byte{
		"/ch/manifest.json":        mb,
		"/ch/manifest.json.sig":    []byte(SignManifest(key, mb) + "\n"),
		"/ch/manifest.json.sshsig": SignSSH(key, mb),
	}
	for _, g := range m.Files {
		b, _ := os.ReadFile(filepath.Join(dir, g.Name))
		f.files["/ch/"+g.Name] = b
	}
}
