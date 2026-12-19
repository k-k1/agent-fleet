package main

import (
	"net/http"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// GitHub's release-asset hop was resetting connections often enough that most installs failed on
// their first download. Both installers try a download again when the transport fails or the
// server answers 408, 429 or 5xx, and only then: a 404, a refused redirect and a failed
// signature, size or checksum check are final, and trying again would only repeat them.

// installer abstracts the two installers for the same test body.
type installer struct {
	name   string
	binary string // the path under /ch/ of the build this installer downloads
	run    func(t *testing.T, f *fixture) shRun
	// resets is how many connection resets a download is given and must survive.
	resets int
	// exact says that every request the server counted is an attempt of the installer's, so the
	// requests can be counted. .NET sends a request again on a fresh connection a few times
	// before it reports an error, which the PowerShell installer cannot tell apart from its own
	// retries; that it classifies a reset as worth retrying shows in the test that gives up.
	exact bool
}

func eachInstaller(t *testing.T, body func(t *testing.T, f *fixture, in installer)) {
	if runtime.GOOS != "windows" {
		t.Run("install.sh", func(t *testing.T) {
			f := newFixture(t)
			body(t, f, installer{"install.sh", "/ch/" + f.platformName(), func(t *testing.T, f *fixture) shRun {
				return runInstallSh(t, f, f.Channel, "AF_SSH_HELPER_RETRY_DELAY=0")
			}, 3, true})
		})
	}
	for _, shell := range findPSShells(t) {
		t.Run("install.ps1/"+filepath.Base(shell), func(t *testing.T) {
			f := newFixture(t)
			trustCert(t, f)
			body(t, f, installer{"install.ps1", "/ch/" + f.winName(), func(t *testing.T, f *fixture) shRun {
				return runInstallPS(t, shell, f, "file", f.Channel, "AF_SSH_HELPER_RETRY_DELAY=0")
			}, 2, false})
		})
	}
}

// needShellTools makes the install.sh half of a test skip (fail in CI) when its tools are
// missing, as the PowerShell half does for a missing PowerShell.
func needShellTools(t *testing.T) {
	if runtime.GOOS != "windows" {
		needTool(t, "sh", "curl", "ssh-keygen")
	}
}

// clearHits forgets the requests counted so far and any hook, for a case that starts afresh.
func (f *fixture) clearHits() {
	f.hook = nil
	f.mu.Lock()
	f.pathHits = map[string]int{}
	f.mu.Unlock()
}

func (in installer) paths() []string {
	return []string{"/ch/manifest.json", "/ch/manifest.json.sshsig", in.binary}
}

func TestInstallRetriesATransientFailure(t *testing.T) {
	needShellTools(t)
	eachInstaller(t, func(t *testing.T, f *fixture, in installer) {
		t.Run("reset connections", func(t *testing.T) {
			f.clearHits()
			f.resetFirst(in.resets, false)
			r := in.run(t, f)
			if r.err != nil {
				t.Fatalf("an install that had %d reset connections failed: %v\n%s", in.resets, r.err, r.out)
			}
			if in.exact && !strings.Contains(r.out, "trying again") {
				t.Errorf("the retry was not announced:\n%s", r.out)
			}
			if n := f.hitsFor("/ch/manifest.json"); in.exact && n != in.resets+1 {
				t.Errorf("the manifest was requested %d times, want %d resets and 1 success", n, in.resets)
			}
		})
		t.Run("a reset on every download", func(t *testing.T) {
			f.clearHits()
			f.resetFirst(in.resets, true)
			r := in.run(t, f)
			if r.err != nil {
				t.Fatalf("an install that had %d resets on each download failed: %v\n%s", in.resets, r.err, r.out)
			}
			for _, p := range in.paths() {
				if n := f.hitsFor(p); in.exact && n != in.resets+1 {
					t.Errorf("%s was requested %d times, want %d resets and 1 success", p, n, in.resets)
				}
			}
		})
		for _, status := range []int{http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusInternalServerError, http.StatusBadGateway, http.StatusServiceUnavailable} {
			t.Run(http.StatusText(status), func(t *testing.T) {
				f.clearHits()
				f.failFirst(status, 2)
				if r := in.run(t, f); r.err != nil {
					t.Fatalf("an install that was answered %d twice failed: %v\n%s", status, r.err, r.out)
				}
				for _, p := range in.paths() {
					if n := f.hitsFor(p); n != 3 {
						t.Errorf("%s was requested %d times, want 3", p, n)
					}
				}
			})
		}
	})
}

func TestInstallGivesUpAfterFourAttemptsAndSaysSo(t *testing.T) {
	needShellTools(t)
	eachInstaller(t, func(t *testing.T, f *fixture, in installer) {
		f.resetFirst(1000, false)
		r := in.run(t, f)
		r.refused(t)
		if !strings.Contains(r.out, "4 attempts") {
			t.Errorf("the failure does not say how many attempts were made:\n%s", r.out)
		}
		if n := f.hitsFor("/ch/manifest.json"); n < 4 || (in.exact && n != 4) {
			t.Errorf("the manifest was requested %d times, want 4 attempts", n)
		}
		if n := f.hitsFor("/ch/manifest.json.sshsig"); n != 0 {
			t.Errorf("the signature was requested (%d) after the manifest had failed", n)
		}
	})
}

// What can never get better is not tried again: exactly one request, then a refusal.
func TestInstallDoesNotRetryAFinalAnswer(t *testing.T) {
	needShellTools(t)
	eachInstaller(t, func(t *testing.T, f *fixture, in installer) {
		cases := []struct {
			name  string
			setup func()
			want  string // in the output
			once  []string
			never []string
		}{
			{"404 for the manifest", func() { delete(f.files, "/ch/manifest.json") }, "1 attempt",
				[]string{"/ch/manifest.json"}, []string{"/ch/manifest.json.sshsig"}},
			{"404 for the signature", func() { delete(f.files, "/ch/manifest.json.sshsig") }, "1 attempt",
				[]string{"/ch/manifest.json", "/ch/manifest.json.sshsig"}, nil},
			{"404 for the binary", func() { delete(f.files, in.binary) }, "1 attempt",
				[]string{"/ch/manifest.json", "/ch/manifest.json.sshsig", in.binary}, nil},
			{"403 for the manifest", func() {
				f.hook = func(w http.ResponseWriter, r *http.Request) bool { http.Error(w, "no", 403); return true }
			}, "1 attempt",
				[]string{"/ch/manifest.json"}, []string{"/ch/manifest.json.sshsig"}},
			{"a signature by another key", func() { other, _ := newKey(t); f.publish(other) }, "not signed by the release key",
				[]string{"/ch/manifest.json", "/ch/manifest.json.sshsig"}, []string{in.binary}},
			{"a wrong size", func() { f.files[in.binary] = append(f.files[in.binary], 'x') }, "size",
				[]string{"/ch/manifest.json", "/ch/manifest.json.sshsig", in.binary}, nil},
			{"a wrong checksum", func() {
				b := append([]byte(nil), f.files[in.binary]...)
				b[len(b)-2] ^= 0xff
				f.files[in.binary] = b
			}, "checksum", []string{"/ch/manifest.json", "/ch/manifest.json.sshsig", in.binary}, nil},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				f.publish(f.priv)
				f.clearHits()
				c.setup()
				r := in.run(t, f)
				r.refused(t)
				if !strings.Contains(r.out, c.want) {
					t.Errorf("expected %q in:\n%s", c.want, r.out)
				}
				if strings.Contains(r.out, "trying again") {
					t.Errorf("a final answer was retried:\n%s", r.out)
				}
				for _, p := range c.once {
					if n := f.hitsFor(p); n != 1 {
						t.Errorf("%s was requested %d times, want exactly 1", p, n)
					}
				}
				for _, p := range c.never {
					if n := f.hitsFor(p); n != 0 {
						t.Errorf("%s was requested (%d) although the run was already over", p, n)
					}
				}
			})
		}
	})
}

// A download that is redirected to a signed temporary address (GitHub's release assets are)
// must fail with the address the installer asked for, not with a kilobyte of someone else's
// query string.
func TestInstallFailureNamesTheRequestedURLNotTheRedirectTarget(t *testing.T) {
	needShellTools(t)
	eachInstaller(t, func(t *testing.T, f *fixture, in installer) {
		f.hook = func(w http.ResponseWriter, r *http.Request) bool {
			if strings.HasPrefix(r.URL.Path, "/signed/") {
				http.Error(w, "storage is down", http.StatusServiceUnavailable)
				return true
			}
			if strings.HasPrefix(r.URL.Path, "/ch/") {
				http.Redirect(w, r, "/signed"+r.URL.Path+"?sp=r&jwt=SECRETTOKEN&sig=abcdef", http.StatusFound)
				return true
			}
			return false
		}
		r := in.run(t, f)
		r.refused(t)
		if !strings.Contains(r.out, f.Channel+"/manifest.json") {
			t.Errorf("the failure does not name the URL that was asked for:\n%s", r.out)
		}
		for _, leak := range []string{"jwt", "SECRETTOKEN", "sp=r", "sig=abcdef", "/signed"} {
			if strings.Contains(r.out, leak) {
				t.Errorf("the failure shows the redirect target (%q):\n%s", leak, r.out)
			}
		}
		if !strings.Contains(r.out, "4 attempts") {
			t.Errorf("expected the attempts in the failure:\n%s", r.out)
		}
	})
}
