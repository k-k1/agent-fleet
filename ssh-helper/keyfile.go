package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"golang.org/x/crypto/ssh"
)

// The device key file is read by two parties: this helper, and the member's own ssh, which opens
// it as IdentityFile. Only OpenSSH's own container is loadable by every ssh that members run:
// the OpenSSH for Windows 9.5 that ships with Windows (LibreSSL) rejects an ed25519 PKCS #8 file
// with "Load key ...: invalid format", whereas the OpenSSH container is read by every OpenSSH
// since 6.5 and by every crypto backend.
const (
	pemOpenSSH = "OPENSSH PRIVATE KEY"
	// pemPKCS8 is what helper 0.1.0 wrote. It is still accepted on read and rewritten on use.
	pemPKCS8 = "PRIVATE KEY"
)

// encodeKey is the file form of a device key: an unencrypted OpenSSH private key.
func encodeKey(priv ed25519.PrivateKey) ([]byte, error) {
	blk, err := ssh.MarshalPrivateKey(priv, "")
	if err != nil {
		return nil, err
	}
	return pem.EncodeToMemory(blk), nil
}

// parseKeyFile reads either file form. legacy reports the PKCS #8 form, which the caller should
// replace once it has checked the key is the registered one. It is lenient about what surrounds
// the key, because a key the helper can use should keep working; rewriting is not (isSingleBlock).
func parseKeyFile(data []byte) (priv ed25519.PrivateKey, legacy bool, err error) {
	data = bytes.TrimSpace(data)
	blk, _ := pem.Decode(data)
	if blk == nil {
		return nil, false, errors.New("the private key file is damaged")
	}
	var k any
	switch blk.Type {
	case pemPKCS8:
		legacy = true
		k, err = x509.ParsePKCS8PrivateKey(blk.Bytes)
	case pemOpenSSH:
		k, err = ssh.ParseRawPrivateKey(data)
	default:
		return nil, false, errors.New("the private key file is damaged")
	}
	switch v := k.(type) {
	case ed25519.PrivateKey:
		priv = v
	case *ed25519.PrivateKey:
		priv = *v
	}
	if err != nil || len(priv) != ed25519.PrivateKeySize {
		return nil, false, errors.New("the private key file is not an ed25519 key")
	}
	return priv, legacy, nil
}

// keyLockWait is how long a command waits for the origin's lock before it gives up converting the
// key. Waiting matters: a second ssh that starts while the first converts the file must not read
// the old form that the first is about to replace. Whoever holds the lock for longer is a login or
// a logout, which decides the file's fate itself, and the next command tries again.
var keyLockWait = 3 * time.Second

// replaceKeyFile and flushKeyDir are the two steps after the new bytes are written; tests replace
// them to make each fail.
var (
	replaceKeyFile = replaceFile
	flushKeyDir    = syncDir
)

// flushError marks a key file that was replaced, but whose folder could not be flushed to disk.
type flushError struct{ error }

// isSingleBlock reports whether the file is exactly one PEM block, in the form pem.EncodeToMemory
// writes it (which is how every key file of the helper was written), with only white space around
// it. Only such a file is rewritten: anything else in it, before or after, is not the helper's to
// delete. Comparing the re-encoded block, rather than asking pem.Decode for the text after the
// first block, also catches a damaged block that Decode skips on its way to the next one.
func isSingleBlock(data []byte) bool {
	t := bytes.ReplaceAll(bytes.TrimSpace(data), []byte("\r\n"), []byte("\n"))
	blk, rest := pem.Decode(t)
	if blk == nil || len(blk.Headers) != 0 || len(bytes.TrimSpace(rest)) != 0 {
		return false
	}
	return bytes.Equal(t, bytes.TrimSpace(pem.EncodeToMemory(blk)))
}

// isCanonicalPKCS8 reports whether the file is exactly what helper 0.1.0 wrote for this key: one
// PEM block (isSingleBlock) whose DER is the key's own PKCS #8 encoding. x509.ParsePKCS8PrivateKey
// ignores bytes after the DER, so a block with data appended or attributes added would read as the
// key and then lose that data in the rewrite.
func isCanonicalPKCS8(data []byte, priv ed25519.PrivateKey) bool {
	if !isSingleBlock(data) {
		return false
	}
	blk, _ := pem.Decode(bytes.TrimSpace(data))
	der, err := x509.MarshalPKCS8PrivateKey(priv)
	return err == nil && blk != nil && blk.Type == pemPKCS8 && bytes.Equal(blk.Bytes, der)
}

// upgradeKey rewrites a PKCS #8 key file in place as an OpenSSH key, best effort: the old file is
// a working key for this helper, so a failure only costs the member's own ssh, and is reported on
// stderr rather than failing the command. held says the caller already holds the origin's lock
// (logout, uninstall); otherwise the lock is taken, waiting up to keyLockWait.
func (s *store) upgradeKey(d device, held bool) {
	if !held {
		release, err := s.lockOpt(s.originDir(d.Origin), "login.lock", keyLockWait, true)
		if errors.Is(err, errLocked) {
			return
		}
		if err != nil {
			s.warnf("could not convert the device key to the OpenSSH format: %v", err)
			return
		}
		defer release()
	}
	err := s.rewriteKey(d)
	var fe flushError
	switch {
	case err == nil:
	case errors.As(err, &fe):
		s.warnf("the device key was converted to the OpenSSH format, but its folder could not be flushed to disk: %v", fe.error)
	default:
		s.warnf("could not convert the device key to the OpenSSH format; the old file is left as it was: %v", err)
	}
}

// rewriteKey reads the key file again under the lock, so a login or a concurrent upgrade that
// replaced it is judged by what is there now. The new bytes are parsed back and compared before
// they replace anything: the old file is never given up for one that does not hold the same key.
func (s *store) rewriteKey(d device) error {
	path := filepath.Join(s.originDir(d.Origin), "key")
	data, err := s.readPrivate(path)
	if err != nil {
		return err
	}
	priv, legacy, err := parseKeyFile(data)
	if err != nil || !legacy {
		return err
	}
	if !isCanonicalPKCS8(data, priv) {
		return errors.New("the key file holds more than the key (text around it, another block, or data inside the block); remove the extra content or run: af-ssh-helper logout --local, then login again")
	}
	if fingerprintOf(sshKeyBlob("ssh-ed25519", priv.Public().(ed25519.PublicKey))) != d.Fingerprint {
		return errors.New("the private key does not match the registered device")
	}
	out, err := encodeKey(priv)
	if err != nil {
		return err
	}
	back, backLegacy, err := parseKeyFile(out)
	if err != nil || backLegacy || !back.Equal(priv) {
		return fmt.Errorf("the converted key did not read back as the same key")
	}
	if err := writeSecretVia(path, out, replaceKeyFile); err != nil {
		return err
	}
	if err := flushKeyDir(filepath.Dir(path)); err != nil {
		return flushError{err}
	}
	return nil
}

func (s *store) warnf(format string, args ...any) {
	if s.warn != nil {
		s.warn(fmt.Sprintf(format, args...))
	}
}
