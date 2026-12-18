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
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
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

// writeSecret writes a file that nobody else can have read: it is created empty with the
// narrowest mode, restricted (an access list on Windows), and only then filled, under a temporary
// name so a crash never leaves a half-written file in place of the real one.
func writeSecret(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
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
	if err := restrictToUser(name); err != nil {
		tmp.Close()
		return err
	}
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

func (s *store) saveDevice(d device, priv ed25519.PrivateKey) error {
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	if err != nil {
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
	data, err := os.ReadFile(filepath.Join(s.originDir(origin), "device.json"))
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
	if d.Origin != origin || d.DeviceID == "" || d.Alias == "" {
		return device{}, errors.New("the device record does not match this origin")
	}
	return d, nil
}

// loadKey reads the private key, refusing one that other users could read.
func (s *store) loadKey(d device) (ed25519.PrivateKey, error) {
	path := filepath.Join(s.originDir(d.Origin), "key")
	if err := checkPrivate(path); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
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

// removeDevice deletes the key and the record of one origin.
func (s *store) removeDevice(origin string) error {
	return os.RemoveAll(s.originDir(origin))
}

// origins lists the signed-in origins, sorted.
func (s *store) origins() ([]string, error) {
	ents, err := os.ReadDir(filepath.Join(s.root, "origins"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range ents {
		data, err := os.ReadFile(filepath.Join(s.root, "origins", e.Name(), "device.json"))
		if err != nil {
			continue
		}
		var d device
		if json.Unmarshal(data, &d) == nil && d.Origin != "" {
			out = append(out, d.Origin)
		}
	}
	sort.Strings(out)
	return out, nil
}

// --- known_hosts ----------------------------------------------------------------

var errAlreadyPinned = errors.New("a host key is already pinned")

// pinned returns the pinned "type base64" key for an alias.
func (s *store) pinned(alias string) (string, bool, error) {
	data, err := os.ReadFile(s.knownHostsPath())
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Fields(line)
		if len(f) >= 3 && f[0] == alias {
			return f[1] + " " + f[2], true, nil
		}
	}
	return "", false, nil
}

// pin records a host key. Without replace it refuses when the alias already has one: only an
// approved `trust --replace` may change a pin, never `login` or `connect`.
func (s *store) pin(alias, key string, replace bool) error {
	_, has, err := s.pinned(alias)
	if err != nil {
		return err
	}
	if has && !replace {
		return errAlreadyPinned
	}
	return s.rewriteKnownHosts(func(lines []string) []string {
		return append(dropAlias(lines, alias), alias+" "+key)
	})
}

func (s *store) unpin(alias string) error {
	return s.rewriteKnownHosts(func(lines []string) []string { return dropAlias(lines, alias) })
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

func (s *store) rewriteKnownHosts(edit func([]string) []string) error {
	data, err := os.ReadFile(s.knownHostsPath())
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	var lines []string
	for _, l := range strings.Split(string(data), "\n") {
		if l != "" {
			lines = append(lines, l)
		}
	}
	lines = edit(lines)
	return writeSecret(s.knownHostsPath(), []byte(strings.Join(lines, "\n")+"\n"))
}

// parseHostKey validates a "type base64" host key line from the server and returns its
// canonical form and fingerprint. Nothing that could start a second known_hosts line passes.
func parseHostKey(line string) (canonical, fingerprint string, err error) {
	f := strings.Fields(line)
	if len(f) != 2 || strings.ContainsAny(line, "\r\n") {
		return "", "", errors.New("the host key is not in the form \"<type> <base64>\"")
	}
	if strings.Trim(f[0], "abcdefghijklmnopqrstuvwxyz0123456789@.-") != "" {
		return "", "", errors.New("the host key type is not valid")
	}
	blob, err := base64.StdEncoding.Strict().DecodeString(f[1])
	if err != nil || len(blob) < 8 || len(blob) > 4096 {
		return "", "", errors.New("the host key is not valid base64")
	}
	n := int(blob[0])<<24 | int(blob[1])<<16 | int(blob[2])<<8 | int(blob[3])
	if n != len(f[0]) || len(blob) < 4+n || !bytes.Equal(blob[4:4+n], []byte(f[0])) {
		return "", "", errors.New("the host key type does not match its contents")
	}
	return f[0] + " " + f[1], fingerprintOf(blob), nil
}

// fingerprintOfLine is the fingerprint of an already validated "type base64" key.
func fingerprintOfLine(line string) string {
	_, fp, err := parseHostKey(line)
	if err != nil {
		return "(unreadable)"
	}
	return fp
}
