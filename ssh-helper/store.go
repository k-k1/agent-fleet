package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// The helper keeps everything in one per-user directory:
//
//	<root>/known_hosts                 the helper's own known_hosts (one line per pinned Workspace)
//	<root>/origins/<slug>/key          the device's ed25519 private key (OpenSSH PEM), user-only
//	<root>/origins/<slug>/device.json  what the sign-in returned
//
// Nothing is written anywhere else except ~/.ssh/config by `config --write`, which is explicit.
type store struct {
	root string
	// warn reports a problem that does not stop the command (stderr in the real helper); nil drops it.
	warn func(string)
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
	// Membership and Tenant label the device with what the server bound it to; both are absent on a
	// device made by helper 0.1.x. Slot is the slug the device was created under, the name its Host
	// block and its folder keep even if the tenant is renamed.
	Membership string `json:"membership,omitempty"`
	Tenant     string `json:"tenant,omitempty"`
	Slot       string `json:"slot,omitempty"`

	// dir is the folder the record was read from (never stored).
	dir string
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
func writeSecret(path string, data []byte) error { return writeSecretVia(path, data, os.Rename) }

// writeSecretVia is writeSecret with the final step chosen by the caller: move puts the finished
// temporary file in place of path, and a failure of it leaves path as it was.
func writeSecretVia(path string, data []byte, move func(from, to string) error) error {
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
	if err := move(name, path); err != nil {
		return err
	}
	ok = true
	return nil
}

const maxPrivateFile = 1 << 20

// readPrivate reads a file of the helper's after judging the handle it opened (see openPrivate).
func readPrivate(path string) ([]byte, error) {
	f, err := openPrivate(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	// One byte more than the limit is an error: a silently cut file would be written back short.
	data, err := io.ReadAll(io.LimitReader(f, maxPrivateFile+1))
	if err == nil && len(data) > maxPrivateFile {
		return nil, fmt.Errorf("%s is larger than %d bytes; refusing to use it", path, maxPrivateFile)
	}
	return data, err
}

// ensureDirs makes the helper's root and, for an origin, its folders, and refuses links and
// folders that others can enter. Only commands that write call it; reading commands use
// checkChain, which never creates anything.
func (s *store) ensureDirs(origin string) error {
	dirs := []string{s.root}
	if origin != "" {
		dirs = append(dirs, filepath.Join(s.root, "origins"), s.originDir(origin))
	}
	if err := os.MkdirAll(filepath.Dir(s.root), 0o700); err != nil {
		return err
	}
	for _, d := range dirs {
		if err := makePrivateDir(d); err != nil {
			return err
		}
		if err := checkPrivateDir(d); err != nil {
			return err
		}
	}
	return nil
}

// checkChain verifies every folder from the helper's root down to dir (root, origins, origin
// folder) without creating any. A folder that is missing is an fs.ErrNotExist error. It runs before
// every read and every delete, so a link or a foreign folder swapped in anywhere under the root is
// never followed.
func (s *store) checkChain(dir string) error {
	if err := checkPrivateDir(s.root); err != nil {
		return err
	}
	rel, err := filepath.Rel(s.root, dir)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%s is outside the helper's folder", dir)
	}
	cur := s.root
	if rel == "." {
		return nil
	}
	for _, part := range strings.Split(rel, string(filepath.Separator)) {
		cur = filepath.Join(cur, part)
		if err := checkPrivateDir(cur); err != nil {
			return err
		}
	}
	return nil
}

// readPrivate reads a file of the helper's after checking the folders above it.
func (s *store) readPrivate(path string) ([]byte, error) {
	if err := s.checkChain(filepath.Dir(path)); err != nil {
		return nil, err
	}
	return readPrivate(path)
}

var (
	errLocked     = errors.New("another af-ssh-helper is working on this")
	errPinChanged = errors.New("the pinned host key changed since it was shown")
)

// lock takes an exclusive lock on a file of the helper's, waiting up to wait (0 = fail at once).
// Release it with the returned function.
func (s *store) lock(dir, name string, wait time.Duration) (func(), error) {
	return s.lockOpt(dir, name, wait, true)
}

// lockOpt is lock with the choice of creating the lock file. Lock files are never deleted by the
// helper: removing one while it is held would let a later process lock a different file of the
// same name and walk past the exclusion.
func (s *store) lockOpt(dir, name string, wait time.Duration, create bool) (func(), error) {
	if err := s.checkChain(dir); err != nil {
		return nil, err
	}
	return lockPath(filepath.Join(dir, name), wait, create)
}

// lockObserver, when set (by tests), is told of every lock taken and given back, so that the lock
// order can be checked.
var lockObserver func(path string, held bool)

// lockPath takes an exclusive lock on a file, opened without following a link and required to be a
// regular file, waiting up to wait.
func lockPath(path string, wait time.Duration, create bool) (func(), error) {
	f, err := openLockFile(path, create)
	if err != nil {
		return nil, err
	}
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	deadline := time.Now().Add(wait)
	for {
		err := tryLock(f)
		if err == nil {
			if lockObserver != nil {
				lockObserver(path, true)
			}
			return func() {
				if lockObserver != nil {
					lockObserver(path, false)
				}
				unlock(f)
				f.Close()
			}, nil
		}
		if !errors.Is(err, errLocked) || !time.Now().Before(deadline) {
			f.Close()
			return nil, err
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// lockOrigin takes the origin folder's login lock: the one rule every writer of an origin's files
// (login, logout, uninstall) works under.
func (s *store) lockOrigin(dir string, wait time.Duration, create bool) (func(), error) {
	rel, err := s.lockOpt(dir, "login.lock", wait, create)
	if errors.Is(err, errLocked) {
		return nil, fmt.Errorf("another af-ssh-helper is working on %s; try again in a moment", dir)
	}
	return rel, err
}

func (s *store) saveDevice(d device, priv ed25519.PrivateKey) error {
	keyPEM, err := encodeKey(priv)
	if err != nil {
		return err
	}
	if err := s.ensureDirs(d.Origin); err != nil {
		return err
	}
	dir := s.originDir(d.Origin)
	if !d.isPrimary(s) {
		dir = d.dir
	}
	if err := writeSecret(filepath.Join(dir, "key"), keyPEM); err != nil {
		return err
	}
	meta, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return err
	}
	return writeSecret(filepath.Join(dir, "device.json"), append(meta, '\n'))
}

// loadKey reads the private key, refusing one that other users could read. A key file in the
// PKCS #8 form (helper 0.1.0) is accepted and rewritten as an OpenSSH key (see upgradeKey), so the
// member's next ssh can read it without signing in again.
func (s *store) loadKey(d device) (ed25519.PrivateKey, error) { return s.loadKeyHeld(d, false) }

// loadKeyLocked is loadKey for a caller that holds the origin's login lock.
func (s *store) loadKeyLocked(d device) (ed25519.PrivateKey, error) { return s.loadKeyHeld(d, true) }

func (s *store) loadKeyHeld(d device, held bool) (ed25519.PrivateKey, error) {
	data, err := s.readPrivate(s.slotOfDevice(d).keyPath())
	if err != nil {
		return nil, err
	}
	priv, legacy, err := parseKeyFile(data)
	if err != nil {
		return nil, err
	}
	if fp := fingerprintOf(sshKeyBlob("ssh-ed25519", priv.Public().(ed25519.PublicKey))); fp != d.Fingerprint {
		return nil, errors.New("the private key does not match the registered device")
	}
	if legacy {
		s.upgradeKey(d, held)
	}
	return priv, nil
}

// removeDevice deletes the files the helper keeps for one origin, and the folder when nothing
// else is in it. It never removes anything it did not create.
func (s *store) removeDevice(origin string) error {
	return s.removeOwned(s.originDir(origin))
}

// removeOwned removes the helper's own files from an origin folder, then the folder if empty.
func (s *store) removeOwned(dir string) error {
	if err := s.checkChain(dir); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	ents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range ents {
		n := e.Name()
		if n == "key" || n == "device.json" || strings.HasPrefix(n, ".tmp-") {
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

// removeSlotFiles removes the helper's files from a slot: the key, the record and temporary
// files, and with all also slot.json. Lock files stay (a held lock file must never be deleted).
func (s *store) removeSlotFiles(sd slotDir, all bool) error {
	if err := s.checkChain(sd.dir); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	ents, err := os.ReadDir(sd.dir)
	if err != nil {
		return err
	}
	for _, e := range ents {
		n := e.Name()
		if n == "key" || n == "device.json" || strings.HasPrefix(n, ".tmp-") || all && n == "slot.json" {
			if err := os.Remove(filepath.Join(sd.dir, n)); err != nil {
				return err
			}
		}
	}
	if !sd.primary {
		if err := os.Remove(sd.dir); err != nil && !errors.Is(err, fs.ErrNotExist) && !isNotEmpty(err) {
			return err
		}
	}
	return nil
}

// removeOwnedFile removes one named file of the helper's; absent is fine.
func (s *store) removeOwnedFile(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func isNotEmpty(err error) bool {
	return errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, fs.ErrExist)
}

// originDirs lists every folder under origins/, including ones whose record is damaged.
func (s *store) originDirs() ([]string, error) {
	if err := s.checkChain(filepath.Join(s.root, "origins")); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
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

// origins lists the addresses that hold a device, sorted.
func (s *store) origins() ([]string, error) { return s.originsWithDevices() }

// --- known_hosts ----------------------------------------------------------------

var errAlreadyPinned = errors.New("a host key is already pinned")

// pinnedLines returns the lines of known_hosts and the key pinned for an alias. A broken line for
// the alias, or two of them, is an error: a pin that cannot be read exactly is not a pin.
func (s *store) pinnedLines(alias string) (lines []string, key string, has bool, err error) {
	data, err := s.readPrivate(s.knownHostsPath())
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
		if strings.HasPrefix(strings.TrimSpace(l), "#") {
			continue
		}
		// Every line must be one plain host name and one exact ssh-ed25519 key. OpenSSH reads the
		// whole file for this host, so a wildcard, a host list, a hashed name, a marker such as
		// @cert-authority or a second key would let some other key be accepted.
		f := strings.Fields(l)
		if len(f) != 3 || !plainKnownHostName(f[0]) {
			return nil, "", false, fmt.Errorf("%s has a line that is not \"<name> ssh-ed25519 <key>\" (%s); fix or remove it", s.knownHostsPath(), truncate(printable([]byte(l)), 40))
		}
		canon, _, perr := parseHostKey(f[1] + " " + f[2])
		if perr != nil {
			return nil, "", false, fmt.Errorf("the pinned key for %s is not a valid ssh-ed25519 key (%v); fix %s by hand", f[0], perr, s.knownHostsPath())
		}
		if f[0] != alias {
			continue
		}
		if has {
			return nil, "", false, fmt.Errorf("known_hosts has more than one line for %s; fix %s by hand", alias, s.knownHostsPath())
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
	return s.pinLocked(alias, key, expectOld)
}

// pinLocked is pin for a caller that holds known_hosts.lock.
func (s *store) pinLocked(alias, key string, expectOld *string) error {
	lines, old, has, err := s.pinnedLines(alias)
	switch {
	case err != nil:
		return err
	case expectOld == nil && has:
		return errAlreadyPinned
	case expectOld != nil && (!has || old != *expectOld):
		return errPinChanged
	}
	out := []byte(strings.Join(append(dropAlias(lines, alias), alias+" "+key), "\n") + "\n")
	// The file that would be written must be one the next read accepts.
	if len(out) > maxPrivateFile {
		return fmt.Errorf("%s would grow past %d bytes; remove old entries by hand first", s.knownHostsPath(), maxPrivateFile)
	}
	return writeSecret(s.knownHostsPath(), out)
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

// plainKnownHostName accepts a single host name with no pattern, list, negation, hash or marker.
func plainKnownHostName(n string) bool {
	return n != "" && len(n) <= 120 && strings.Trim(n, "abcdefghijklmnopqrstuvwxyz0123456789.-") == ""
}

// originOfDir preserves fs.ErrNotExist so uninstall can distinguish an absent device record
// from one whose origin cannot be read.
func (s *store) originOfDir(dir string) (string, error) {
	data, err := s.readPrivate(filepath.Join(dir, "device.json"))
	if err != nil {
		return "", err
	}
	var dev device
	if err := json.Unmarshal(data, &dev); err != nil {
		return "", err
	}
	return dev.Origin, nil
}
