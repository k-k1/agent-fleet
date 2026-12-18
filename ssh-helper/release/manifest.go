// Command release builds, signs and checks the release manifest of af-ssh-helper
// (ADR 0152, "Helper releases").
//
// It is a module of its own so that the helper's module graph is not touched, and it uses
// the standard library only. The manifest and signature formats below are shared with the
// helper's `update` command: change them only together with it.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// File is one downloadable build. The field order is the order they are written in, which
// install.sh relies on when it picks a line out of the manifest without a JSON parser.
type File struct {
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	Name   string `json:"name"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

// Manifest is the document that is signed. The signature covers its exact bytes, so
// nothing may re-serialise it after Marshal.
type Manifest struct {
	Version  string `json:"version"`
	Released string `json:"released"`
	Files    []File `json:"files"`
}

var (
	oses   = []string{"linux", "darwin", "windows"}
	arches = []string{"amd64", "arm64"}

	semverRE = regexp.MustCompile(`^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?$`)
	sha256RE = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// FileName is the name of the build for one platform.
func FileName(version, goos, goarch string) string {
	n := "af-ssh-helper_" + version + "_" + goos + "_" + goarch
	if goos == "windows" {
		n += ".exe"
	}
	return n
}

// BuildManifest reads every platform's file from dir and describes it. A missing platform
// is an error: a release that lacks one would leave members on it with nothing to update to.
func BuildManifest(dir, version, baseURL, released string) (*Manifest, error) {
	if !semverRE.MatchString(version) {
		return nil, fmt.Errorf("version %q is not a semantic version", version)
	}
	if _, err := time.Parse(time.RFC3339, released); err != nil {
		return nil, fmt.Errorf("released %q is not RFC 3339: %w", released, err)
	}
	baseURL = strings.TrimRight(baseURL, "/")
	if !strings.HasPrefix(baseURL, "https://") {
		return nil, fmt.Errorf("base URL %q is not https", baseURL)
	}
	m := &Manifest{Version: version, Released: released}
	for _, goos := range oses {
		for _, goarch := range arches {
			name := FileName(version, goos, goarch)
			b, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				return nil, err
			}
			sum := sha256.Sum256(b)
			m.Files = append(m.Files, File{
				OS: goos, Arch: goarch, Name: name, URL: baseURL + "/" + name,
				SHA256: hex.EncodeToString(sum[:]), Size: int64(len(b)),
			})
		}
	}
	return m, m.Validate()
}

// Marshal writes the manifest deterministically: fixed field order, one file per line
// (so a shell script can pick it apart), no HTML escaping of the URLs, a final newline.
func (m *Manifest) Marshal() ([]byte, error) {
	enc := func(v any) ([]byte, error) {
		var b bytes.Buffer
		e := json.NewEncoder(&b)
		e.SetEscapeHTML(false)
		if err := e.Encode(v); err != nil {
			return nil, err
		}
		return bytes.TrimRight(b.Bytes(), "\n"), nil
	}
	ver, err := enc(m.Version)
	if err != nil {
		return nil, err
	}
	rel, err := enc(m.Released)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	fmt.Fprintf(&out, "{\"version\":%s,\"released\":%s,\"files\":[\n", ver, rel)
	for i, f := range m.Files {
		line, err := enc(f)
		if err != nil {
			return nil, err
		}
		out.Write(line)
		if i < len(m.Files)-1 {
			out.WriteByte(',')
		}
		out.WriteByte('\n')
	}
	out.WriteString("]}\n")
	return out.Bytes(), nil
}

// ParseManifest decodes and validates signed bytes. Call it only after the signature held.
func ParseManifest(b []byte) (*Manifest, error) {
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("manifest: %w", err)
	}
	return &m, m.Validate()
}

// Validate checks the contract: every platform exactly once, https URLs, canonical names.
func (m *Manifest) Validate() error {
	if !semverRE.MatchString(m.Version) {
		return fmt.Errorf("manifest: version %q is not a semantic version", m.Version)
	}
	if _, err := time.Parse(time.RFC3339, m.Released); err != nil {
		return fmt.Errorf("manifest: released %q is not RFC 3339", m.Released)
	}
	seen := map[string]bool{}
	for _, f := range m.Files {
		key := f.OS + "/" + f.Arch
		if !contains(oses, f.OS) || !contains(arches, f.Arch) {
			return fmt.Errorf("manifest: unknown platform %s", key)
		}
		if seen[key] {
			return fmt.Errorf("manifest: %s listed twice", key)
		}
		seen[key] = true
		if f.Name != FileName(m.Version, f.OS, f.Arch) {
			return fmt.Errorf("manifest: %s is named %q", key, f.Name)
		}
		if !strings.HasPrefix(f.URL, "https://") {
			return fmt.Errorf("manifest: %s url is not https", key)
		}
		if !sha256RE.MatchString(f.SHA256) {
			return fmt.Errorf("manifest: %s sha256 is not 64 lower-case hex digits", key)
		}
		if f.Size <= 0 {
			return fmt.Errorf("manifest: %s has no size", key)
		}
	}
	for _, goos := range oses {
		for _, goarch := range arches {
			if !seen[goos+"/"+goarch] {
				return fmt.Errorf("manifest: %s/%s is missing", goos, goarch)
			}
		}
	}
	return nil
}

// CheckFiles compares every listed file in dir with its size and checksum.
func (m *Manifest) CheckFiles(dir string) error {
	for _, f := range m.Files {
		b, err := os.ReadFile(filepath.Join(dir, f.Name))
		if err != nil {
			return err
		}
		if int64(len(b)) != f.Size {
			return fmt.Errorf("%s: size %d, manifest says %d", f.Name, len(b), f.Size)
		}
		sum := sha256.Sum256(b)
		if hex.EncodeToString(sum[:]) != f.SHA256 {
			return fmt.Errorf("%s: sha256 differs from the manifest", f.Name)
		}
	}
	return nil
}

// SHA256SUMS lists the given files in `sha256sum -c` format, sorted by name.
func SHA256SUMS(dir string, names []string) ([]byte, error) {
	sort.Strings(names)
	var out bytes.Buffer
	for _, n := range names {
		b, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			return nil, err
		}
		if strings.ContainsAny(n, " \n/") {
			return nil, errors.New("unexpected file name " + n)
		}
		sum := sha256.Sum256(b)
		fmt.Fprintf(&out, "%s  %s\n", hex.EncodeToString(sum[:]), n)
	}
	return out.Bytes(), nil
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}
