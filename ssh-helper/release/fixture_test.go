package main

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fixture is a release channel served over https from memory, signed by a throwaway key.
// The installers must trust only that key: tests alter what the server returns after
// signing, or sign with another key, and expect a refusal with nothing installed.
type fixture struct {
	t        *testing.T
	srv      *httptest.Server
	priv     ed25519.PrivateKey
	pub      ed25519.PublicKey
	version  string
	files    map[string][]byte // path under /ch/ -> body
	hits     atomic.Int32
	caFile   string
	certHash string // SHA-1 thumbprint of the test certificate
	redirect string // when set, every /ch/ request is answered with a redirect there
	winBuild []byte // when set, the windows build for this machine's CPU has this content
	// hook, when set, sees every request first; returning true means it answered.
	hook     func(w http.ResponseWriter, r *http.Request) bool
	mu       sync.Mutex
	pathHits map[string]int
	Channel  string
}

// hitsFor is how many requests the server has seen for a path (the query is not part of it).
func (f *fixture) hitsFor(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.pathHits[path]
}

// resetFirst makes the server drop the connection of the first n requests (of all paths, or of
// each path when perPath is set) with a TCP reset after the TLS handshake, which is how GitHub's
// release-asset hop was failing (curl error 35, .NET "connection was closed"). Later requests
// are served normally.
func (f *fixture) resetFirst(n int, perPath bool) {
	var left atomic.Int32
	left.Store(int32(n))
	f.hook = func(w http.ResponseWriter, r *http.Request) bool {
		if perPath {
			if f.hitsFor(r.URL.Path) > n {
				return false
			}
		} else if left.Add(-1) < 0 {
			return false
		}
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			f.t.Errorf("hijack: %v", err)
			return true
		}
		if tc, ok := conn.(*tls.Conn); ok {
			if raw, ok := tc.NetConn().(*net.TCPConn); ok {
				raw.SetLinger(0)
			}
		}
		conn.Close()
		return true
	}
}

// failFirst answers the first n requests of each path with the given status.
func (f *fixture) failFirst(status, n int) {
	f.hook = func(w http.ResponseWriter, r *http.Request) bool {
		if f.hitsFor(r.URL.Path) > n {
			return false
		}
		http.Error(w, "try later", status)
		return true
	}
}

func (f *fixture) platformName() string { return FileName(f.version, runtime.GOOS, runtime.GOARCH) }
func (f *fixture) winName() string      { return FileName(f.version, "windows", runtime.GOARCH) }

// testCertificate makes a certificate of its own for this run: a fixed one (such as the
// standard library's httptest certificate, whose private key is public) must never be trusted
// by a machine, and the Windows tests do add one to a certificate store.
func testCertificate(t *testing.T) (tls.Certificate, *x509.Certificate) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, _ := rand.Int(rand.Reader, big.NewInt(1<<62))
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "af-ssh-helper installer test " + serial.String()},
		NotBefore:             time.Now().Add(-time.Minute),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		IPAddresses:           []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, _ := x509.ParseCertificate(der)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, cert
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, files: map[string][]byte{}, version: testVersion, pathHits: map[string]int{}}
	f.priv, f.pub = newKey(t)
	tlsCert, cert := testCertificate(t)
	f.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		f.mu.Lock()
		f.pathHits[r.URL.Path]++
		f.mu.Unlock()
		if f.hook != nil && f.hook(w, r) {
			return
		}
		if f.redirect != "" {
			http.Redirect(w, r, f.redirect+r.URL.Path, http.StatusFound)
			return
		}
		b, ok := f.files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		// GitHub serves every release asset, scripts included, as application/octet-stream.
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Write(b)
	}))
	f.srv.TLS = &tls.Config{Certificates: []tls.Certificate{tlsCert}}
	f.srv.StartTLS()
	t.Cleanup(f.srv.Close)
	f.Channel = f.srv.URL + "/ch"
	f.caFile = filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(f.caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw}), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha1.Sum(cert.Raw)
	f.certHash = strings.ToUpper(hex.EncodeToString(sum[:]))
	f.publish(f.priv)
	return f
}

// redirectToHTTP makes the https channel answer with a redirect to a plain-http server and
// returns that server's request counter. A safe installer never makes the second request.
func (f *fixture) redirectToHTTP() *atomic.Int32 {
	var n atomic.Int32
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n.Add(1)
		w.Write(f.files[r.URL.Path])
	}))
	f.t.Cleanup(plain.Close)
	f.redirect = plain.URL
	return &n
}

// publish (re)builds the six fake builds and the manifest and signs them with key. The
// installers served next to them are stamped with the fixture's own key, as the release
// workflow does, whoever signed the manifest.
func (f *fixture) publish(key ed25519.PrivateKey) {
	f.t.Helper()
	dir := fakeFiles(f.t, f.version)
	if f.winBuild != nil {
		if err := os.WriteFile(filepath.Join(dir, f.winName()), f.winBuild, 0o755); err != nil {
			f.t.Fatal(err)
		}
	}
	m, err := BuildManifest(dir, f.version, f.Channel, testReleased)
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
	for _, n := range []string{"install.sh", "install.ps1"} {
		src, err := os.ReadFile(filepath.Join("..", "install", n))
		if err != nil {
			f.t.Fatal(err)
		}
		stamped, err := Stamp(string(src), f.pub, f.Channel)
		if err != nil {
			f.t.Fatal(err)
		}
		f.files["/ch/"+n] = []byte(stamped)
	}
}
