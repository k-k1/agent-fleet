package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// The helper keeps everything in one per-user directory:
//
//	<root>/known_hosts                 the helper's own known_hosts (one line per pinned Workspace)
//	<root>/origins/<slug>/key          the device's ed25519 private key (PKCS #8 PEM), user-only
//	<root>/origins/<slug>/device.json  what the sign-in returned
//
// Nothing is written anywhere else except ~/.ssh/config by `config --write`, which is explicit.
type store struct {
	root string
}

var errNotSignedIn = errors.New("not signed in")

// device is the record of one signed-in origin.
type device struct {
	Origin      string    `json:"origin"`
	DeviceID    string    `json:"device_id"`
	Name        string    `json:"name"`
	Fingerprint string    `json:"fingerprint"`
	Alias       string    `json:"alias"` // HostKeyAlias and known_hosts name
	Created     time.Time `json:"created"`
}

func (s *store) originDir(origin string) string {
	sum := sha256.Sum256([]byte(origin))
	host := origin[strings.Index(origin, "://")+3:]
	host = strings.Map(func(r rune) rune {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '.' || r == '-' {
			return r
		}
		return '_'
	}, host)
	return filepath.Join(s.root, "origins", host+"-"+hex.EncodeToString(sum[:4]))
}

func (s *store) knownHostsPath() string { return filepath.Join(s.root, "known_hosts") }

// writeSecret writes a file that nobody else can have read: it is created already private (see
// createPrivate), filled, and moved into place, so a crash never leaves a half-written file under
// the real name. The directory is the caller's to have checked.
func writeSecret(path string, data []byte) error {
	tmp, err := createPrivate(filepath.Dir(path))
	if err != nil {
		return err
	}
	name := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(name)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	ok = true
	return nil
}

// readPrivate reads a file of the helper's after judging the handle it opened (see openPrivate).
func readPrivate(path string) ([]byte, error) {
	f, err := openPrivate(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, 1<<20))
}

// ensureDirs makes the helper's root and, for an origin, its folder, refusing links and folders
// that others can enter.
func (s *store) ensureDirs(origin string) error {
	dirs := []string{s.root}
	if origin != "" {
		dirs = append(dirs, filepath.Join(s.root, "origins"), s.originDir(origin))
	}
	if err := os.MkdirAll(filepath.Dir(s.root), 0o700); err != nil {
		return err
	}
	for _, d := range dirs {
		if err := ensurePrivateDir(d); err != nil {
			return err
		}
	}
	return nil
}

var (
	errLocked     = errors.New("another af-ssh-helper is working on this")
	errPinChanged = errors.New("the pinned host key changed since it was shown")
)

// lock takes an exclusive lock on a file of the helper's, waiting up to wait (0 = fail at once).
// Release it with the returned function.
func (s *store) lock(dir, name string, wait time.Duration) (func(), error) {
	if err := ensurePrivateDir(dir); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(wait)
	for {
		err := tryLock(f)
		if err == nil {
			return func() { unlock(f); f.Close() }, nil
		}
		if !errors.Is(err, errLocked) || !time.Now().Before(deadline) {
			f.Close()
			return nil, err
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func (s *store) saveDevice(d device, priv ed25519.PrivateKey) error {
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
		return err
	}
	if err := s.ensureDirs(d.Origin); err != nil {
		return err
	}
	dir := s.originDir(d.Origin)
	if err := writeSecret(filepath.Join(dir, "key"), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})); err != nil {
		return err
	}
	meta, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	return writeSecret(filepath.Join(dir, "device.json"), append(meta, '\n'))
}

func (s *store) loadDevice(origin string) (device, error) {
	data, err := readPrivate(filepath.Join(s.originDir(origin), "device.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return device{}, errNotSignedIn
	}
	if err != nil {
		return device{}, err
	}
	var d device
	if err := json.Unmarshal(data, &d); err != nil {
		return device{}, fmt.Errorf("the device record is damaged: %w", err)
	}
	if d.Origin != origin || !validDeviceID(d.DeviceID) || d.Alias != hostAlias(origin) {
		return device{}, errors.New("the device record does not match this origin")
	}
	return d, nil
}

// loadKey reads the private key, refusing one that other users could read.
func (s *store) loadKey(d device) (ed25519.PrivateKey, error) {
	data, err := readPrivate(filepath.Join(s.originDir(d.Origin), "key"))
	if err != nil {
		return nil, err
	}
	blk, _ := pem.Decode(data)
	if blk == nil || blk.Type != "PRIVATE KEY" {
		return nil, errors.New("the private key file is damaged")
	}
	k, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	priv, ok := k.(ed25519.PrivateKey)
	if err != nil || !ok {
		return nil, errors.New("the private key file is not an ed25519 key")
	}
	if fp := fingerprintOf(sshKeyBlob("ssh-ed25519", priv.Public().(ed25519.PublicKey))); fp != d.Fingerprint {
		return nil, errors.New("the private key does not match the registered device")
	}
	return priv, nil
}

// removeDevice deletes the files the helper keeps for one origin, and the folder when nothing
// else is in it. It never removes anything it did not create.
func (s *store) removeDevice(origin string) error {
	return removeOwned(s.originDir(origin))
}

// removeOwned removes the helper's own files from an origin folder, then the folder if empty.
func removeOwned(dir string) error {
	ents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range ents {
		n := e.Name()
		if n == "key" || n == "device.json" || n == "login.lock" || strings.HasPrefix(n, ".tmp-") {
			if err := os.Remove(filepath.Join(dir, n)); err != nil {
				return err
			}
		}
	}
	if err := os.Remove(dir); err != nil && !errors.Is(err, fs.ErrExist) && !isNotEmpty(err) {
		return err
	}
	return nil
}

func isNotEmpty(err error) bool {
	return errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, fs.ErrExist)
}

// originDirs lists every folder under origins/, including ones whose record is damaged.
func (s *store) originDirs() ([]string, error) {
	ents, err := os.ReadDir(filepath.Join(s.root, "origins"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		if e.IsDir() {
			out = append(out, filepath.Join(s.root, "origins", e.Name()))
		}
	}
	return out, nil
}

// origins lists the signed-in origins, sorted.
func (s *store) origins() ([]string, error) {
	dirs, err := s.originDirs()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, d := range dirs {
		data, err := readPrivate(filepath.Join(d, "device.json"))
		if err != nil {
			continue
		}
		var dev device
		if json.Unmarshal(data, &dev) == nil && dev.Origin != "" {
			out = append(out, dev.Origin)
		}
	}
	sort.Strings(out)
	return out, nil
}

// --- known_hosts ----------------------------------------------------------------

var errAlreadyPinned = errors.New("a host key is already pinned")

// pinnedLines returns the lines of known_hosts and the key pinned for an alias. A broken line for
// the alias, or two of them, is an error: a pin that cannot be read exactly is not a pin.
func (s *store) pinnedLines(alias string) (lines []string, key string, has bool, err error) {
	data, err := readPrivate(s.knownHostsPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, "", false, nil
	}
	if err != nil {
		return nil, "", false, err
	}
	for _, l := range strings.Split(string(data), "\n") {
		if l == "" {
			continue
		}
		lines = append(lines, l)
		f := strings.Fields(l)
		if len(f) == 0 || f[0] != alias {
			continue
		}
		if has {
			return nil, "", false, fmt.Errorf("known_hosts has more than one line for %s; fix %s by hand", alias, s.knownHostsPath())
		}
		if len(f) != 3 {
			return nil, "", false, fmt.Errorf("the pinned key for %s is damaged; fix %s by hand", alias, s.knownHostsPath())
		}
		canon, _, perr := parseHostKey(f[1] + " " + f[2])
		if perr != nil {
			return nil, "", false, fmt.Errorf("the pinned key for %s is not a valid ssh-ed25519 key (%v); fix %s by hand", alias, perr, s.knownHostsPath())
		}
		key, has = canon, true
	}
	return lines, key, has, nil
}

// pinned returns the pinned "type base64" key for an alias.
func (s *store) pinned(alias string) (string, bool, error) {
	_, key, has, err := s.pinnedLines(alias)
	return key, has, err
}

// pin records a host key under an exclusive lock on the whole file, so two helpers cannot both
// believe nothing was pinned, and another origin's update is never lost. With expectOld == nil it
// refuses when the alias already has a key (errAlreadyPinned). Otherwise it replaces the key only
// if it is still *expectOld, the one the member was shown (errPinChanged).
func (s *store) pin(alias, key string, expectOld *string) error {
	if err := s.ensureDirs(""); err != nil {
		return err
	}
	release, err := s.lock(s.root, "known_hosts.lock", 5*time.Second)
	if err != nil {
		return err
	}
	defer release()
	lines, old, has, err := s.pinnedLines(alias)
	switch {
	case err != nil:
		return err
	case expectOld == nil && has:
		return errAlreadyPinned
	case expectOld != nil && (!has || old != *expectOld):
		return errPinChanged
	}
	return writeSecret(s.knownHostsPath(), []byte(strings.Join(append(dropAlias(lines, alias), alias+" "+key), "\n")+"\n"))
}

func dropAlias(lines []string, alias string) []string {
	var out []string
	for _, l := range lines {
		if f := strings.Fields(l); len(f) > 0 && f[0] == alias {
			continue
		}
		out = append(out, l)
	}
	return out
}

// parseHostKey validates a host key line from the server and returns its canonical form and
// fingerprint. Only an exact ssh-ed25519 key passes: the wire form is checked to the last byte, so
// nothing that could start a second known_hosts line or pin a truncated key gets through.
func parseHostKey(line string) (canonical, fingerprint string, err error) {
	f := strings.Fields(line)
	if len(f) != 2 || strings.ContainsAny(line, "\r\n") || f[0] != "ssh-ed25519" {
		return "", "", errors.New("the host key is not an ssh-ed25519 key in the form \"ssh-ed25519 <base64>\"")
	}
	blob, err := base64.StdEncoding.Strict().DecodeString(f[1])
	if err != nil || !bytes.Equal(blob, sshKeyBlob("ssh-ed25519", blobKey(blob))) || len(blob) != 4+11+4+32 {
		return "", "", errors.New("the host key is not a well-formed ssh-ed25519 key")
	}
	return f[0] + " " + f[1], fingerprintOf(blob), nil
}

// blobKey extracts the 32 key bytes of an ed25519 wire blob, or nil when it is too short.
func blobKey(blob []byte) []byte {
	if len(blob) < 4+11+4+32 {
		return nil
	}
	return blob[4+11+4 : 4+11+4+32]
}

// fingerprintOfLine is the fingerprint of an already validated "type base64" key.
func fingerprintOfLine(line string) string {
	_, fp, err := parseHostKey(line)
	if err != nil {
		return "(unreadable)"
	}
	return fp
}
