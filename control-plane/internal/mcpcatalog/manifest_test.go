package mcpcatalog

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"testing"
	"time"
)

func TestManifestSignature(t *testing.T) {
	// Captured together from mcporigin's public v0 endpoints on 2026-12-13.
	z, err := gzip.NewReader(bytes.NewReader(readTestdata(t, "mcporigin/manifest.json.gz")))
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	manifest, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	signature := readTestdata(t, "mcporigin/manifest.json.sigstore.json")
	if err := verifyManifestSignature(manifest, signature); err != nil {
		t.Fatalf("published manifest: %v", err)
	}
	withoutLog := mutateJSON(t, signature, func(b map[string]any) {
		delete(b["verificationMaterial"].(map[string]any), "tlogEntries")
	})
	for _, tc := range []struct {
		name                string
		manifest, signature []byte
	}{
		{"altered manifest", append(bytes.Clone(manifest), '\n'), signature},
		{"no transparency log", manifest, withoutLog},
		{"legacy bundle", manifest, []byte(`{"cert":"public key","base64Signature":"signature"}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := verifyManifestSignature(tc.manifest, tc.signature); err == nil {
				t.Fatal("verification accepted the bundle")
			}
		})
	}
}

func TestShortlistManifestChecks(t *testing.T) {
	shortlist := []byte("original bytes")
	const path = "/v0/shortlist.json"
	valid := fmt.Sprintf(`{"path":%q,"size":%d,"sha256":"%x"}`, path, len(shortlist), sha256.Sum256(shortlist))
	for _, tc := range []struct {
		name, files string
		body        []byte
		wantErr     bool
	}{
		{"matching", valid, shortlist, false},
		{"hash mismatch", valid, []byte("modified bytes"), true},
		{"size mismatch", fmt.Sprintf(`{"path":%q,"size":1,"sha256":"%x"}`, path, sha256.Sum256(shortlist)), shortlist, true},
		{"missing", "", shortlist, true},
		{"duplicate", valid + "," + valid, shortlist, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := fmt.Appendf(nil, `{"generatedAt":"2026-12-13T01:00:00Z","files":[%s]}`, tc.files)
			got, err := shortlistManifest(m, tc.body)
			expected := time.Date(2026, 12, 13, 1, 0, 0, 0, time.UTC)
			if tc.wantErr && !errors.Is(err, ErrMalformed) || !tc.wantErr && (err != nil || !got.Equal(expected)) {
				t.Fatalf("got %q, %v", got, err)
			}
		})
	}
}

func TestShortlistVerificationRetry(t *testing.T) {
	const (
		shortlistPath = "/v0/shortlist.json"
		manifestPath  = "/v0/manifest.json"
		signaturePath = "/v0/manifest.json.sigstore.json"
	)
	for _, tc := range []struct {
		name    string
		missing string
		recover bool
	}{
		{name: "retry repairs publication skew", recover: true},
		{name: "persistent skew"},
		{name: "manifest 404", missing: manifestPath},
		{name: "signature 404", missing: signaturePath},
		{name: "shortlist 404", missing: shortlistPath},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := readTestdata(t, "mcporigin/shortlist.json")
			var header struct{ Info wireInfo }
			if err := decodeJSON(body, &header); err != nil {
				t.Fatal(err)
			}
			makeManifest := func(generatedAt string) []byte {
				return fmt.Appendf(nil, `{"generatedAt":%q,"files":[{"path":%q,"size":%d,"sha256":"%x"}]}`,
					generatedAt, shortlistPath, len(body), sha256.Sum256(body))
			}
			skewed := makeManifest("2026-12-13T01:00:00Z")
			published, err := time.Parse(time.RFC3339, header.Info.GeneratedAt)
			if err != nil {
				t.Fatal(err)
			}
			correct := makeManifest(published.UTC().Format("2006-01-02T15:04:05.999999999-07:00"))
			fs := newFakeServer(t)
			paths := []string{shortlistPath, manifestPath, signaturePath}
			for i, path := range paths {
				fs.handle(path, func(w http.ResponseWriter, r *http.Request) {
					wantHeader := ""
					if len(fs.requests()) > len(paths) {
						wantHeader = "no-cache"
					}
					if got := r.Header.Get("Cache-Control"); got != wantHeader {
						t.Errorf("%s Cache-Control = %q, want %q", path, got, wantHeader)
					}
					if path == tc.missing {
						w.WriteHeader(http.StatusNotFound)
						return
					}
					responses := [][]byte{body, skewed, []byte("signature")}
					if wantHeader == "no-cache" && tc.recover {
						responses[1] = correct
					}
					_, _ = w.Write(responses[i])
				})
			}
			c := testOrigin(t, fs)
			c.verifyManifest = func(_, signature []byte) error {
				if string(signature) != "signature" {
					t.Errorf("wrong signature bytes %q", signature)
				}
				return nil
			}
			s, err := c.Shortlist(context.Background())
			if tc.recover {
				if err != nil || !s.Verified || len(s.Servers) == 0 {
					t.Fatalf("retry failed: %v", err)
				}
			} else if FailureKind(err) != "unverified" || s.Verified || len(s.Servers) != 0 {
				t.Fatalf("unverified publication returned: verified=%v servers=%d err=%v", s.Verified, len(s.Servers), err)
			}
			want := append(append([]string{}, paths...), paths...)
			for i, path := range paths {
				if path == tc.missing {
					want = paths[:i+1]
				}
			}
			if got := fs.requests(); !slices.Equal(got, want) {
				t.Fatalf("requests = %v, want %v", got, want)
			}
		})
	}
}

func TestShortlistVerificationSwitch(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  bool
	}{
		{"", true}, {"of", true}, {" OFF ", false},
	} {
		t.Setenv("AF_MCP_CATALOG_VERIFY", tc.value)
		c, err := NewOriginClient("")
		if err != nil {
			t.Fatal(err)
		}
		if (c.verifyManifest != nil) != tc.want {
			t.Errorf("verification required with %q, want %v", tc.value, tc.want)
		}
	}
}
