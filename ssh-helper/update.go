package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The release manifest and its signature are defined here and are what the release pipeline
// produces (#6561):
//
//	manifest.json      {"version":"1.2.3","released":"<RFC 3339>","files":[{"os","arch","name","url","sha256","size"}]}
//	manifest.json.sig  base64 of an ed25519 signature over releaseSignPrefix + the exact manifest bytes
//
// updateLockWait is how long an install waits for another update of the same program.
var updateLockWait = time.Minute

const (
	releaseSignPrefix = "af-ssh-helper-release/v1\n"

	maxManifestBytes = 1 << 20
	maxSigBytes      = 4 << 10
	maxBinaryBytes   = 256 << 20
	manifestTimeout  = 30 * time.Second
	downloadTimeout  = 10 * time.Minute
)

type releaseFile struct {
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	Name   string `json:"name"`
	URL    string `json:"url"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type releaseManifest struct {
	Version  string        `json:"version"`
	Released string        `json:"released"`
	Files    []releaseFile `json:"files"`
}

// verifyManifest checks the detached signature over the exact manifest bytes, then parses them.
func verifyManifest(pub ed25519.PublicKey, manifest, sigB64 []byte) (releaseManifest, error) {
	sig, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(sigB64)))
	if err != nil || len(sig) != ed25519.SignatureSize {
		return releaseManifest{}, errors.New("the manifest signature is malformed")
	}
	if !ed25519.Verify(pub, append([]byte(releaseSignPrefix), manifest...), sig) {
		return releaseManifest{}, errors.New("the manifest signature does not verify; refusing to update")
	}
	var m releaseManifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		return releaseManifest{}, fmt.Errorf("the manifest is not valid JSON: %w", err)
	}
	if _, ok := parseSemver(m.Version); !ok {
		return releaseManifest{}, fmt.Errorf("the manifest's version %q is not a semantic version", safeVersion(m.Version))
	}
	return m, nil
}

// expectedName is the file name the release pipeline gives a build.
func expectedName(version, goos, goarch string) string {
	n := "af-ssh-helper_" + version + "_" + goos + "_" + goarch
	if goos == "windows" {
		n += ".exe"
	}
	return n
}

// pickFile finds this platform's file and validates every field that is about to be used.
func (m releaseManifest) pickFile(goos, goarch string) (releaseFile, error) {
	for _, f := range m.Files {
		if f.OS != goos || f.Arch != goarch {
			continue
		}
		if f.Name != expectedName(m.Version, goos, goarch) {
			return releaseFile{}, errors.New("the manifest's file name is not the expected one")
		}
		u, err := url.Parse(f.URL)
		if err != nil || u.Scheme != "https" || u.Host == "" {
			return releaseFile{}, errors.New("the manifest's download address is not https")
		}
		if h, err := hex.DecodeString(f.SHA256); err != nil || len(h) != sha256.Size {
			return releaseFile{}, errors.New("the manifest's checksum is not a SHA-256")
		}
		if f.Size <= 0 || f.Size > maxBinaryBytes {
			return releaseFile{}, errors.New("the manifest's file size is not acceptable")
		}
		return f, nil
	}
	return releaseFile{}, fmt.Errorf("this release has no build for %s/%s", goos, goarch)
}

func (a *app) updateHTTP() *http.Client {
	if a.updateClient != nil {
		return a.updateClient
	}
	return &http.Client{
		Timeout: downloadTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if req.URL.Scheme != "https" || len(via) > 5 {
				return errRefusedRedirect
			}
			return nil
		},
	}
}

// identity asks for the bytes as they are. Without it Go requests gzip itself and decodes the
// answer on the way, and then a decoder that stops on a damaged stream and a connection that
// ended early both read as "unexpected EOF", though only the second is the network's. The signed
// manifest and the checksum are over the plain bytes anyway: an answer that comes back compressed
// anyway fails them, and that is final.
func identity(req *http.Request) { req.Header.Set("Accept-Encoding", "identity") }

// errRefusedRedirect is what the client's redirect policy returns. It is final: a redirect away
// from https is not a flaky network.
var errRefusedRedirect = errors.New("refusing a redirect that is not https")

// fetchLimited GETs an https URL and reads at most max bytes; one byte more is an error. A
// transport failure or a 408, 429 or 5xx answer is tried again (see withRetry); every other
// failure is final.
func (a *app) fetchLimited(ctx context.Context, rawURL string, max int64, timeout time.Duration) ([]byte, error) {
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "https" {
		return nil, errors.New("the update address must be https")
	}
	var data []byte
	err = a.withRetry(ctx, func() error {
		var err error
		data, err = a.fetchOnce(ctx, rawURL, max, timeout)
		return err
	})
	return data, err
}

// fetchOnce is one attempt at fetchLimited, with its own timeout.
func (a *app) fetchOnce(ctx context.Context, rawURL string, max int64, timeout time.Duration) ([]byte, error) {
	attemptCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	identity(req)
	resp, err := a.updateHTTP().Do(req)
	if err != nil {
		return nil, classifyTransport(ctx, stripURL(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, statusFailure("the update server", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return nil, classifyTransport(ctx, err)
	}
	if int64(len(data)) > max {
		return nil, errors.New("the update server's answer is too large")
	}
	return data, nil
}

// cmdUpdate replaces this binary with the newest release of its channel. It is a command of its
// own and nothing else ever calls it: a running connect is never interrupted by an update.
func (a *app) cmdUpdate(ctx context.Context, args []string) error {
	var check bool
	pos, err := parseFlags(args, map[string]*bool{"check": &check}, nil)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return a.usageError("update [--check]")
	}
	if a.releaseKey == "" {
		return failf(exitFailed, "this binary was built without a release key, so it cannot verify or install updates; install a release build instead")
	}
	raw, err := base64.StdEncoding.DecodeString(a.releaseKey)
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return failf(exitFailed, "the release key compiled into this binary is not an ed25519 public key")
	}
	if a.updateURL == "" {
		return failf(exitFailed, "this binary has no update channel; set AF_SSH_HELPER_UPDATE_URL to the https address of manifest.json")
	}
	if _, ok := parseSemver(a.version); !ok {
		return failf(exitFailed, "this is a development build (%s); it is not updated", a.version)
	}
	// Identify the installed program before any network wait: whatever is installed when the
	// install happens must still be this one.
	if a.exe == "" {
		return failf(exitFailed, "cannot tell where this program is installed")
	}
	before, err := os.Stat(a.exe)
	if err != nil {
		return failf(exitFailed, "cannot read %s: %v", visible(a.exe), err)
	}
	// The file at the path must still be the program this process started from: if a newer one
	// was installed after we began running, "unchanged since now" would be measured against it.
	if a.startInfo == nil {
		return a.failThen(exitFailed, "cannot tell which program this process started from.", "Run update again:", a.args...)
	}
	if !sameProgram(a.startInfo, before) {
		return a.failThen(exitFailed, visible(a.exe)+" was replaced after this program started.", "Run update again:", a.args...)
	}
	manifest, err := a.fetchLimited(ctx, a.updateURL, maxManifestBytes, manifestTimeout)
	if err != nil {
		return a.updateFailed(exitNetwork, fmt.Errorf("cannot fetch the release manifest: %w", err))
	}
	sig, err := a.fetchLimited(ctx, a.updateURL+".sig", maxSigBytes, manifestTimeout)
	if err != nil {
		return a.updateFailed(exitNetwork, fmt.Errorf("cannot fetch the manifest signature: %w", err))
	}
	m, err := verifyManifest(ed25519.PublicKey(raw), manifest, sig)
	if err != nil {
		return failf(exitRefused, "%v", err)
	}
	if !newerThan(m.Version, a.version) {
		fmt.Fprintf(a.stdout, "OK  af-ssh-helper %s is up to date (newest release: %s).\n", a.version, m.Version)
		return nil
	}
	f, err := m.pickFile(a.goos, a.goarch)
	if err != nil {
		return failf(exitFailed, "%v", err)
	}
	if check {
		a.newerHelper(m.Version).show(a.stdout)
		return nil
	}
	tmp, err := a.download(ctx, f, filepath.Dir(a.exe), a.exe)
	if err != nil {
		var nf *netFailure
		if errors.As(err, &nf) {
			return a.updateFailed(exitNetwork, err)
		}
		return failf(exitFailed, "%v", err)
	}
	// Two updates may run at once, from different channels. Whoever installs second must find the
	// program as it was when it started, or an older release could overwrite a newer one.
	release, err := lockPath(updateLockPath(a.exe), updateLockWait, true)
	if err != nil {
		_ = os.Remove(tmp)
		return failf(exitFailed, "another update is running: %v", err)
	}
	defer release()
	if now, err := os.Stat(a.exe); err != nil || !sameProgram(before, now) {
		_ = os.Remove(tmp)
		return a.failThen(exitFailed, visible(a.exe)+" changed while the update was downloading (another update?).", "Run update again:", a.args...)
	}
	if err := replaceBinary(a.goos, a.exe, tmp); err != nil {
		_ = os.Remove(tmp)
		return failf(exitFailed, "cannot replace %s: %v", visible(a.exe), err)
	}
	fmt.Fprintf(a.stdout, "OK  Updated af-ssh-helper %s -> %s.\n", a.version, m.Version)
	return nil
}

// updateFailed ends an update with err, and says that another run usually works when the network
// is what failed.
func (a *app) updateFailed(code int, err error) error {
	out := failf(code, "%v", err)
	var nf *netFailure
	if errors.As(err, &nf) {
		return a.then(out, "Running update again usually works:", a.args...)
	}
	return out
}

// download fetches a release file next to the binary and returns its path once size and SHA-256
// match the signed manifest. Nothing that fails either check is left on disk. A transport failure
// is tried again from byte zero into a new temporary file: no attempt resumes another, and only a
// complete, verified file is ever returned.
func (a *app) download(ctx context.Context, f releaseFile, dir, like string) (string, error) {
	var name string
	err := a.withRetry(ctx, func() error {
		var err error
		name, err = a.downloadOnce(ctx, f, dir, like)
		return err
	})
	if err != nil {
		var nf *netFailure
		if errors.As(err, &nf) {
			return "", fmt.Errorf("cannot download the update: %w", err)
		}
		return "", err
	}
	return name, nil
}

// downloadOnce is one attempt at download, with its own timeout.
func (a *app) downloadOnce(ctx context.Context, f releaseFile, dir, like string) (string, error) {
	attemptCtx, cancel := context.WithTimeout(ctx, downloadTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(attemptCtx, http.MethodGet, f.URL, nil)
	if err != nil {
		return "", err
	}
	identity(req)
	resp, err := a.updateHTTP().Do(req)
	if err != nil {
		return "", downloadFailure(classifyTransport(ctx, stripURL(err)))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", statusFailure("the download server", resp.StatusCode)
	}
	if resp.ContentLength > f.Size {
		return "", errors.New("the download is larger than the manifest says")
	}
	tmp, err := os.CreateTemp(dir, ".af-ssh-helper-update-*")
	if err != nil {
		return "", fmt.Errorf("cannot write next to the program (%v); run the update where you can write to %s", err, dir)
	}
	name := tmp.Name()
	ok := false
	// Close before Remove: Windows will not delete a file that is still open. A deferred close
	// also covers a panic while reading.
	defer func() {
		if !ok {
			_ = tmp.Close()
			_ = os.Remove(name)
		}
	}()
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(readTagged{resp.Body}, f.Size+1))
	if err != nil {
		var rf *readFailure
		if errors.As(err, &rf) {
			return "", downloadFailure(classifyTransport(ctx, rf.err))
		}
		return "", fmt.Errorf("cannot write the download: %w", err)
	}
	if n != f.Size {
		return "", fmt.Errorf("the download is %d bytes, the manifest says %d", n, f.Size)
	}
	if hex.EncodeToString(h.Sum(nil)) != strings.ToLower(f.SHA256) {
		return "", errors.New("the download's checksum does not match the manifest; refusing to install it")
	}
	mode := os.FileMode(0o755)
	if fi, err := os.Stat(like); err == nil {
		mode = fi.Mode().Perm() | 0o111
	}
	if err := tmp.Chmod(mode); err != nil {
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	ok = true
	return name, nil
}

// downloadFailure names the step for a final failure; a network failure is named once the
// attempts are used up, in download.
func downloadFailure(err error) error {
	var nf *netFailure
	if errors.As(err, &nf) {
		return err
	}
	return fmt.Errorf("cannot download the update: %w", err)
}

// sameProgram is true when two stats describe the same installed file, unchanged.
func sameProgram(a, b os.FileInfo) bool {
	if a == nil || b == nil {
		return false
	}
	return os.SameFile(a, b) && a.ModTime().Equal(b.ModTime()) && a.Size() == b.Size()
}
