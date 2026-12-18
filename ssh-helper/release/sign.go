package main

import (
	"crypto/ed25519"
	"crypto/sha512"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
)

// The raw signature is what the helper's `update` checks: ed25519 over sigPrefix + the exact
// manifest bytes, base64 in manifest.json.sig. The prefix keeps a signature made for the
// manifest from being valid for any other document the same key may sign.
const sigPrefix = "af-ssh-helper-release/v1\n"

// SSHNamespace and SSHPrincipal name the SSHSIG form of the same signature, which the
// installers verify with `ssh-keygen -Y verify`. macOS ships LibreSSL, which cannot verify
// ed25519, and every machine that can use the helper has OpenSSH.
const (
	SSHNamespace = "af-ssh-helper-release@v1"
	SSHPrincipal = "af-ssh-helper-release"
)

// ParseSeed decodes a base64 ed25519 seed (32 bytes) into a private key.
func ParseSeed(s string) (ed25519.PrivateKey, error) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil || len(b) != ed25519.SeedSize {
		return nil, errors.New("the signing key is not a base64 ed25519 seed (32 bytes)")
	}
	return ed25519.NewKeyFromSeed(b), nil
}

// ParsePublic decodes a base64 raw ed25519 public key (32 bytes).
func ParsePublic(s string) (ed25519.PublicKey, error) {
	b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil || len(b) != ed25519.PublicKeySize {
		return nil, errors.New("the public key is not a base64 ed25519 key (32 bytes)")
	}
	return ed25519.PublicKey(b), nil
}

// SignManifest returns the contents of manifest.json.sig.
func SignManifest(priv ed25519.PrivateKey, manifest []byte) string {
	return base64.StdEncoding.EncodeToString(ed25519.Sign(priv, []byte(sigPrefix+string(manifest))))
}

// VerifyManifest checks manifest.json.sig against the exact manifest bytes.
func VerifyManifest(pub ed25519.PublicKey, manifest []byte, sigB64 string) error {
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(sigB64))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return errors.New("signature is not a base64 ed25519 signature")
	}
	if !ed25519.Verify(pub, []byte(sigPrefix+string(manifest)), sig) {
		return errors.New("manifest signature does not match the release key")
	}
	return nil
}

func sshString(b []byte) []byte {
	out := binary.BigEndian.AppendUint32(nil, uint32(len(b)))
	return append(out, b...)
}

// SSHPublicBlob is the base64 body of an `ssh-ed25519 <blob>` public key line.
func SSHPublicBlob(pub ed25519.PublicKey) string {
	blob := append(sshString([]byte("ssh-ed25519")), sshString(pub)...)
	return base64.StdEncoding.EncodeToString(blob)
}

// sshSigned is the data an SSHSIG signature covers (PROTOCOL.sshsig).
func sshSigned(manifest []byte) []byte {
	h := sha512.Sum512(manifest)
	d := []byte("SSHSIG")
	d = append(d, sshString([]byte(SSHNamespace))...)
	d = append(d, sshString(nil)...)
	d = append(d, sshString([]byte("sha512"))...)
	return append(d, sshString(h[:])...)
}

// SignSSH returns the armored SSHSIG signature (manifest.json.sshsig) of the manifest.
func SignSSH(priv ed25519.PrivateKey, manifest []byte) []byte {
	pub := priv.Public().(ed25519.PublicKey)
	sig := ed25519.Sign(priv, sshSigned(manifest))
	sigBlob := append(sshString([]byte("ssh-ed25519")), sshString(sig)...)
	pubBlob := append(sshString([]byte("ssh-ed25519")), sshString(pub)...)

	b := []byte("SSHSIG")
	b = binary.BigEndian.AppendUint32(b, 1)
	b = append(b, sshString(pubBlob)...)
	b = append(b, sshString([]byte(SSHNamespace))...)
	b = append(b, sshString(nil)...)
	b = append(b, sshString([]byte("sha512"))...)
	b = append(b, sshString(sigBlob)...)

	enc := base64.StdEncoding.EncodeToString(b)
	var out strings.Builder
	out.WriteString("-----BEGIN SSH SIGNATURE-----\n")
	for len(enc) > 70 {
		out.WriteString(enc[:70] + "\n")
		enc = enc[70:]
	}
	out.WriteString(enc + "\n-----END SSH SIGNATURE-----\n")
	return []byte(out.String())
}

// AllowedSigners is the file `ssh-keygen -Y verify -f` reads for this key.
func AllowedSigners(pub ed25519.PublicKey) string {
	return fmt.Sprintf("%s namespaces=%q ssh-ed25519 %s\n", SSHPrincipal, SSHNamespace, SSHPublicBlob(pub))
}

type sshReader struct{ b []byte }

func (r *sshReader) bytes(n int) ([]byte, bool) {
	if len(r.b) < n {
		return nil, false
	}
	v := r.b[:n]
	r.b = r.b[n:]
	return v, true
}

func (r *sshReader) str() ([]byte, bool) {
	l, ok := r.bytes(4)
	if !ok {
		return nil, false
	}
	return r.bytes(int(binary.BigEndian.Uint32(l)))
}

// VerifySSH checks an armored SSHSIG signature the way ssh-keygen does, for this key only.
func VerifySSH(pub ed25519.PublicKey, manifest, armored []byte) error {
	bad := errors.New("manifest.json.sshsig does not verify")
	s := strings.TrimSpace(string(armored))
	s = strings.TrimPrefix(s, "-----BEGIN SSH SIGNATURE-----")
	s = strings.TrimSuffix(s, "-----END SSH SIGNATURE-----")
	raw, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(s), ""))
	if err != nil || len(raw) < 10 || string(raw[:6]) != "SSHSIG" || binary.BigEndian.Uint32(raw[6:10]) != 1 {
		return bad
	}
	r := &sshReader{raw[10:]}
	pk, ok1 := r.str()
	ns, ok2 := r.str()
	_, ok3 := r.str()
	alg, ok4 := r.str()
	sb, ok5 := r.str()
	if !(ok1 && ok2 && ok3 && ok4 && ok5) || string(ns) != SSHNamespace || string(alg) != "sha512" {
		return bad
	}
	if string(pk) != string(append(sshString([]byte("ssh-ed25519")), sshString(pub)...)) {
		return bad
	}
	sr := &sshReader{sb}
	if kind, ok := sr.str(); !ok || string(kind) != "ssh-ed25519" {
		return bad
	}
	sig, ok := sr.str()
	if !ok || !ed25519.Verify(pub, sshSigned(manifest), sig) {
		return bad
	}
	return nil
}
