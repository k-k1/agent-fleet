package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// The TestKeyFormat* tests need no fake server, so the same ones run on the Windows CI job (ci.yml,
// ssh-helper-install-windows), where the OpenSSH that ships with the OS is the reader that
// rejected helper 0.1.0's key files. That job sets AF_REQUIRE_SSH_KEYGEN so a runner without
// ssh-keygen fails instead of skipping the one check that matters there.

const testKeyOrigin = "https://af.example.test"

// warnLog collects store warnings; loads may run on several goroutines.
type warnLog struct {
	mu   sync.Mutex
	msgs []string
}

func (w *warnLog) add(m string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.msgs = append(w.msgs, m)
}

func (w *warnLog) list() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]string(nil), w.msgs...)
}

// keyFixture is a store with one device whose key has not been written yet.
func keyFixture(t *testing.T) (*store, device, ed25519.PrivateKey, *warnLog) {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	warns := &warnLog{}
	s := &store{root: filepath.Join(t.TempDir(), "af-ssh-helper"), warn: warns.add}
	d := device{Origin: testKeyOrigin, DeviceID: "dev-1", Name: "test", Alias: hostAlias(testKeyOrigin),
		Fingerprint: fingerprintOf(sshKeyBlob("ssh-ed25519", pub)), Created: time.Now()}
	return s, d, priv, warns
}

func keyPath(s *store, d device) string { return filepath.Join(s.originDir(d.Origin), "key") }

// writeLegacyKey writes the key file exactly as helper 0.1.0 did: a PKCS #8 PEM, made here with the
// standard library and not with encodeKey, so it stays the old form whatever the writer does.
func writeLegacyKey(t *testing.T, s *store, d device, priv ed25519.PrivateKey) []byte {
	t.Helper()
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ensureDirs(d.Origin); err != nil {
		t.Fatal(err)
	}
	data := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	if err := writeSecret(keyPath(s, d), data); err != nil {
		t.Fatal(err)
	}
	return data
}

func readKey(t *testing.T, s *store, d device) []byte {
	t.Helper()
	b, err := os.ReadFile(keyPath(s, d))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func isOpenSSHKey(b []byte) bool {
	return bytes.HasPrefix(b, []byte("-----BEGIN OPENSSH PRIVATE KEY-----\n"))
}

func leftovers(t *testing.T, s *store, d device) []string {
	t.Helper()
	ents, err := os.ReadDir(s.originDir(d.Origin))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), ".tmp-") {
			out = append(out, e.Name())
		}
	}
	return out
}

// The file a new device gets is OpenSSH's own container, and the platform's ssh-keygen reads it
// and prints the public key the server registered. The header check is what holds on a Linux
// runner, whose OpenSSL also reads PKCS #8; the ssh-keygen check is what fails on Windows.
func TestKeyFormatNewDeviceKeyIsReadBySSHKeygen(t *testing.T) {
	s, d, priv, _ := keyFixture(t)
	if err := s.saveDevice(d, priv); err != nil {
		t.Fatal(err)
	}
	if got := readKey(t, s, d); !isOpenSSHKey(got) {
		t.Fatalf("the key file is not an OpenSSH private key: starts %q", firstLine(got))
	}
	keygen, err := exec.LookPath("ssh-keygen")
	if err != nil {
		if os.Getenv("AF_REQUIRE_SSH_KEYGEN") != "" {
			t.Fatal("no ssh-keygen, and this job requires one")
		}
		t.Skip("no ssh-keygen")
	}
	out, err := exec.Command(keygen, "-y", "-f", keyPath(s, d)).CombinedOutput()
	if err != nil {
		t.Fatalf("ssh-keygen -y: %v: %s", err, out)
	}
	if got, want := strings.TrimSpace(string(out)), sshPublicLine(priv.Public().(ed25519.PublicKey)); got != want {
		t.Fatalf("ssh-keygen -y = %q, want %q", got, want)
	}
	lout, err := exec.Command(keygen, "-l", "-f", keyPath(s, d)).CombinedOutput()
	if err != nil || !strings.Contains(string(lout), d.Fingerprint) {
		t.Fatalf("ssh-keygen -l = %q (%v), want the registered fingerprint %s", lout, err, d.Fingerprint)
	}
	if got, err := s.loadKey(d); err != nil || !got.Equal(priv) {
		t.Fatalf("loadKey after saveDevice: %v", err)
	}
}

func firstLine(b []byte) string {
	l, _, _ := strings.Cut(string(b), "\n")
	return l
}

// A 0.1.0 file is accepted, rewritten once in place with the same key and permissions, and left
// alone afterwards. ssh-keygen reads the result and prints the registered public key.
func TestKeyFormatLegacyKeyIsRewrittenOnce(t *testing.T) {
	for _, held := range []bool{false, true} {
		name := "unlocked"
		if held {
			name = "caller holds the lock"
		}
		t.Run(name, func(t *testing.T) {
			s, d, priv, warns := keyFixture(t)
			old := writeLegacyKey(t, s, d, priv)
			before, err := os.Stat(keyPath(s, d))
			if err != nil {
				t.Fatal(err)
			}
			load := s.loadKey
			if held {
				release, err := s.lockOrigin(s.originDir(d.Origin), time.Second, true)
				if err != nil {
					t.Fatal(err)
				}
				defer release()
				load = s.loadKeyLocked
			}
			got, err := load(d)
			if err != nil || !got.Equal(priv) {
				t.Fatalf("first load: %v", err)
			}
			now := readKey(t, s, d)
			if bytes.Equal(now, old) || !isOpenSSHKey(now) {
				t.Fatalf("the file was not rewritten as an OpenSSH key: starts %q", firstLine(now))
			}
			after, _ := os.Stat(keyPath(s, d))
			if runtime.GOOS != "windows" && after.Mode() != before.Mode() {
				t.Errorf("mode %v became %v", before.Mode(), after.Mode())
			}
			// Still the device's key: it signs what the registered public key verifies.
			again, err := load(d)
			if err != nil {
				t.Fatal(err)
			}
			msg := []byte("request")
			if !ed25519.Verify(priv.Public().(ed25519.PublicKey), msg, ed25519.Sign(again, msg)) {
				t.Fatal("the rewritten key does not sign for the registered public key")
			}
			if second := readKey(t, s, d); !bytes.Equal(second, now) {
				t.Fatal("the second load changed the file")
			}
			if len(warns.list()) != 0 || len(leftovers(t, s, d)) != 0 {
				t.Errorf("warnings %v, leftovers %v", warns.list(), leftovers(t, s, d))
			}
			if keygen, err := exec.LookPath("ssh-keygen"); err == nil {
				out, err := exec.Command(keygen, "-y", "-f", keyPath(s, d)).CombinedOutput()
				if err != nil || strings.TrimSpace(string(out)) != sshPublicLine(priv.Public().(ed25519.PublicKey)) {
					t.Fatalf("ssh-keygen -y after the rewrite: %v: %s", err, out)
				}
			}
		})
	}
}

// Whatever goes wrong, the old file stays byte for byte and the key stays usable.
func TestKeyFormatUpgradeNeverLosesTheKey(t *testing.T) {
	t.Run("rename fails", func(t *testing.T) {
		s, d, priv, warns := keyFixture(t)
		old := writeLegacyKey(t, s, d, priv)
		renameFile = func(string, string) error { return errors.New("injected") }
		t.Cleanup(func() { renameFile = os.Rename })
		got, err := s.loadKey(d)
		if err != nil || !got.Equal(priv) {
			t.Fatalf("the key must still load: %v", err)
		}
		if !bytes.Equal(readKey(t, s, d), old) {
			t.Fatal("the original changed")
		}
		if len(leftovers(t, s, d)) != 0 {
			t.Errorf("leftover temp files: %v", leftovers(t, s, d))
		}
		if len(warns.list()) != 1 || !strings.Contains((warns.list())[0], "injected") {
			t.Errorf("warnings = %v", warns.list())
		}
	})
	t.Run("corrupt file", func(t *testing.T) {
		s, d, priv, _ := keyFixture(t)
		old := writeLegacyKey(t, s, d, priv)
		bad := append([]byte(nil), old[:len(old)/2]...)
		if err := writeSecret(keyPath(s, d), bad); err != nil {
			t.Fatal(err)
		}
		if _, err := s.loadKey(d); err == nil {
			t.Fatal("a damaged key loaded")
		}
		if !bytes.Equal(readKey(t, s, d), bad) || len(leftovers(t, s, d)) != 0 {
			t.Fatal("a damaged file was touched")
		}
	})
	t.Run("another device's key", func(t *testing.T) {
		s, d, _, _ := keyFixture(t)
		_, other, _ := ed25519.GenerateKey(rand.Reader)
		old := writeLegacyKey(t, s, d, other)
		if _, err := s.loadKey(d); err == nil || !strings.Contains(err.Error(), "does not match") {
			t.Fatalf("err = %v", err)
		}
		if !bytes.Equal(readKey(t, s, d), old) {
			t.Fatal("a key that is not the device's was rewritten")
		}
	})
	t.Run("a login or logout holds the lock", func(t *testing.T) {
		s, d, priv, warns := keyFixture(t)
		old := writeLegacyKey(t, s, d, priv)
		release, err := s.lockOrigin(s.originDir(d.Origin), time.Second, true)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		if got, err := s.loadKey(d); err != nil || !got.Equal(priv) {
			t.Fatalf("the key must still load: %v", err)
		}
		if !bytes.Equal(readKey(t, s, d), old) || len(warns.list()) != 0 {
			t.Fatalf("a busy lock must skip the rewrite quietly (warnings %v)", warns.list())
		}
	})
}

// Several ssh processes start a connect at once on the first use after an update.
func TestKeyFormatConcurrentUpgrade(t *testing.T) {
	s, d, priv, warns := keyFixture(t)
	writeLegacyKey(t, s, d, priv)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got, err := s.loadKey(d); err != nil || !got.Equal(priv) {
				errs <- errors.New("load failed")
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	if !isOpenSSHKey(readKey(t, s, d)) {
		t.Fatal("no process rewrote the file")
	}
	if got, err := s.loadKey(d); err != nil || !got.Equal(priv) || len(leftovers(t, s, d)) != 0 || len(warns.list()) != 0 {
		t.Fatalf("after the race: %v, leftovers %v, warnings %v", err, leftovers(t, s, d), warns.list())
	}
}

// The commands that load the key migrate it: signedIn is the entry of connect and trust, and a
// logout the server does not confirm leaves the key on disk for the member's ssh.
func TestLegacyKeyIsMigratedByCommands(t *testing.T) {
	f := newFake(t, false)
	a, _, _ := testApp(t, f)
	d := loginOK(t, a, f)
	priv, err := a.store.loadKey(d)
	if err != nil {
		t.Fatal(err)
	}
	path := keyPath(a.store, d)
	legacy := func() {
		t.Helper()
		writeLegacyKey(t, a.store, d, priv)
		if isOpenSSHKey(readKey(t, a.store, d)) {
			t.Fatal("fixture is not legacy")
		}
	}
	legacy()
	if _, _, err := a.signedIn(f.origin); err != nil || !isOpenSSHKey(readKey(t, a.store, d)) {
		t.Fatalf("signedIn: %v; the file still starts %q", err, firstLine(readKey(t, a.store, d)))
	}
	legacy()
	f.mu.Lock()
	f.logoutSt = 503
	f.mu.Unlock()
	if rc := a.runArgs("logout", f.origin); rc == 0 {
		t.Fatal("logout reported success")
	}
	if !isOpenSSHKey(readKey(t, a.store, d)) {
		t.Fatalf("logout left %s in the old form", path)
	}
}
