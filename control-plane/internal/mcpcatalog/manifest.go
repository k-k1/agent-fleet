package mcpcatalog

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/sigstore/sigstore-go/pkg/bundle"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/verify"
)

const (
	manifestIssuer = "https://token.actions.githubusercontent.com"
	manifestSigner = "https://github.com/k-k1/mcporigin/.github/workflows/readings.yml@refs/heads/main"
)

// ErrShortlistUnverified means no authenticated shortlist could be taken in.
var ErrShortlistUnverified = errors.New("mcpcatalog: shortlist unavailable (unverified)")

// ShortlistVerificationRequired defaults to verification even for an unrecognized setting.
func ShortlistVerificationRequired() bool {
	return !strings.EqualFold(strings.TrimSpace(os.Getenv("AF_MCP_CATALOG_VERIFY")), "off")
}

//go:embed trusted_root.json
var trustedRootJSON []byte

//go:generate go run ./cmd/refresh-trusted-root

var manifestVerifier = sync.OnceValues(func() (*verify.Verifier, error) {
	trusted, err := root.NewTrustedRootFromJSON(trustedRootJSON)
	if err != nil {
		return nil, err
	}
	return verify.NewVerifier(trusted,
		verify.WithTransparencyLog(1),
		verify.WithObserverTimestamps(1),
		verify.WithSignedCertificateTimestamps(1),
	)
})

func verifyManifestSignature(manifest, signature []byte) error {
	// Only standardized bundles are accepted, and the certificate policy requires
	// a Fulcio certificate for the exact workflow and issuer.
	var b bundle.Bundle
	if err := json.Unmarshal(signature, &b); err != nil {
		return err
	}
	verifier, err := manifestVerifier()
	if err != nil {
		return err
	}
	identity, err := verify.NewShortCertificateIdentity(manifestIssuer, "", manifestSigner, "")
	if err != nil {
		return err
	}
	_, err = verifier.Verify(&b, verify.NewPolicy(verify.WithArtifact(bytes.NewReader(manifest)), verify.WithCertificateIdentity(identity)))
	return err
}

// shortlistManifest checks the decoded HTTP body's original bytes before JSON decoding
// the shortlist. Re-encoding that JSON would hash a different file.
func shortlistManifest(manifest, shortlist []byte) (time.Time, error) {
	var m struct {
		GeneratedAt time.Time `json:"generatedAt"`
		Files       []struct {
			Path   string `json:"path"`
			SHA256 string `json:"sha256"`
			Size   int64  `json:"size"`
		} `json:"files"`
	}
	if err := decodeJSON(manifest, &m); err != nil {
		return time.Time{}, err
	}
	if m.GeneratedAt.IsZero() {
		return time.Time{}, fmt.Errorf("%w: manifest generatedAt missing", ErrMalformed)
	}
	found := false
	for _, entry := range m.Files {
		if entry.Path != "/v0/shortlist.json" {
			continue
		}
		if found {
			return time.Time{}, fmt.Errorf("%w: repeated shortlist entry in manifest", ErrMalformed)
		}
		found = true
		expected, err := hex.DecodeString(entry.SHA256)
		actual := sha256.Sum256(shortlist)
		if err != nil || !bytes.Equal(expected, actual[:]) || entry.Size != int64(len(shortlist)) {
			return time.Time{}, fmt.Errorf("%w: shortlist size or SHA-256 differs from manifest", ErrMalformed)
		}
	}
	if !found {
		return time.Time{}, fmt.Errorf("%w: shortlist missing from manifest", ErrMalformed)
	}
	return m.GeneratedAt, nil
}
