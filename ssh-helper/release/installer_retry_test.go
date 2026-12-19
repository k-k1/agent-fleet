package main

import (
	"bufio"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// GitHub's release-asset hop was resetting connections often enough that most installs failed on
// their first download. Both installers try a download again when the transport fails or the
// server answers 408, 429 or 5xx, and only then: a 404, a refused redirect and a failed
// signature, size or checksum check are final, and trying again would only repeat them.

// installer abstracts the two installers for the same test body.
type installer struct {
	name   string
	binary string // the path under /ch/ of the build this installer downloads
	run    func(t *testing.T, f *fixture, extra ...string) shRun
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
			body(t, f, installer{"install.sh", "/ch/" + f.platformName(), func(t *testing.T, f *fixture, extra ...string) shRun {
				return runInstallSh(t, f, f.Channel, append([]string{"AF_SSH_HELPER_RETRY_DELAY=0"}, extra...)...)
			}, 3, true})
		})
	}
	for _, shell := range findPSShells(t) {
		t.Run("install.ps1/"+filepath.Base(shell), func(t *testing.T) {
			f := newFixture(t)
			trustCert(t, f)
			body(t, f, installer{"install.ps1", "/ch/" + f.winName(), func(t *testing.T, f *fixture, extra ...string) shRun {
				return runInstallPS(t, shell, f, "file", f.Channel, append([]string{"AF_SSH_HELPER_RETRY_DELAY=0"}, extra...)...)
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

// firstOnly makes hook act on the first request for path only.
func (f *fixture) firstOnly(path string, hook func(w http.ResponseWriter, r *http.Request)) {
	f.hook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != path || f.hitsFor(path) != 1 {
			return false
		}
		hook(w, r)
		return true
	}
}

// promise answers with the headers of a body of a megabyte and returns the raw connection,
// after writing first bytes of it.
func promise(w http.ResponseWriter, first int) (net.Conn, *bufio.Writer) {
	conn, _, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return nil, nil
	}
	bw := bufio.NewWriter(conn)
	fmt.Fprint(bw, "HTTP/1.1 200 OK\r\nContent-Type: application/octet-stream\r\nContent-Length: 1048576\r\n\r\n")
	bw.Write(make([]byte, first))
	bw.Flush()
	return conn, bw
}

// A body that stops halfway, one that stalls and one that arrives a byte at a time are all
// transport failures: tried again, and a stalled or trickling one given up on after the
// attempt's time limit (here 2 s) instead of holding the install forever.
func TestInstallRetriesABrokenOrStalledBody(t *testing.T) {
	needShellTools(t)
	eachInstaller(t, func(t *testing.T, f *fixture, in installer) {
		stop := make(chan struct{})
		t.Cleanup(func() { close(stop) })
		cases := []struct {
			name  string
			hook  func(w http.ResponseWriter, r *http.Request)
			slow  bool
			extra []string
		}{
			{"cut halfway", func(w http.ResponseWriter, r *http.Request) {
				if conn, _ := promise(w, 100); conn != nil {
					conn.Close()
				}
			}, false, nil},
			{"stalled after the headers", func(w http.ResponseWriter, r *http.Request) {
				if conn, _ := promise(w, 100); conn != nil {
					defer conn.Close()
					select {
					case <-stop:
					case <-time.After(30 * time.Second):
					}
				}
			}, true, nil},
			{"a byte at a time", func(w http.ResponseWriter, r *http.Request) {
				if conn, bw := promise(w, 0); conn != nil {
					defer conn.Close()
					for i := 0; i < 300; i++ {
						bw.WriteByte('x')
						if bw.Flush() != nil {
							return
						}
						select {
						case <-stop:
							return
						case <-time.After(100 * time.Millisecond):
						}
					}
				}
			}, true, nil},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				f.clearHits()
				f.firstOnly(in.binary, c.hook)
				start := time.Now()
				r := in.run(t, f, append([]string{"AF_SSH_HELPER_DOWNLOAD_TIMEOUT=2"}, c.extra...)...)
				if r.err != nil {
					t.Fatalf("an install whose first download of the binary %s failed: %v\n%s", c.name, r.err, r.out)
				}
				if !strings.Contains(r.out, "trying again") {
					t.Errorf("the retry was not announced:\n%s", r.out)
				}
				if n := f.hitsFor(in.binary); n != 2 {
					t.Errorf("the binary was requested %d times, want 2", n)
				}
				if c.slow && time.Since(start) > 25*time.Second {
					t.Errorf("the time limit did not bound the attempt: %v", time.Since(start))
				}
			})
		}
	})
}

// A certificate that is not trusted is a refusal, not a flaky network: one attempt.
func TestInstallDoesNotRetryAnUntrustedCertificate(t *testing.T) {
	needShellTools(t)
	other := newFixture(t) // its CA is not the one that signed f's certificate
	eachInstaller(t, func(t *testing.T, f *fixture, in installer) {
		// f's certificate is the one the test trusts (in Windows' store, or by the CA file);
		// the channel is moved to the other server, whose certificate nothing trusts.
		r := in.run(t, f, "AF_SSH_HELPER_CHANNEL="+other.Channel)
		r.refused(t)
		if !strings.Contains(r.out, "1 attempt)") || strings.Contains(r.out, "trying again") {
			t.Errorf("a certificate refusal was retried:\n%s", r.out)
		}
	})
}

// A redirect to http is refused with the address the installer asked for, never with the target
// (here with a signed-looking query), and without a second request.
func TestInstallRefusalOfAnHTTPRedirectDoesNotShowTheTarget(t *testing.T) {
	needShellTools(t)
	eachInstaller(t, func(t *testing.T, f *fixture, in installer) {
		f.hook = func(w http.ResponseWriter, r *http.Request) bool {
			http.Redirect(w, r, "http://127.0.0.1:1/asset?sp=r&jwt=SECRETTOKEN", http.StatusFound)
			return true
		}
		r := in.run(t, f)
		r.refused(t)
		if !strings.Contains(r.out, f.Channel+"/manifest.json") {
			t.Errorf("the failure does not name the URL that was asked for:\n%s", r.out)
		}
		for _, leak := range []string{"jwt", "SECRETTOKEN", "sp=r", "127.0.0.1:1"} {
			if strings.Contains(r.out, leak) {
				t.Errorf("the failure shows the redirect target (%q):\n%s", leak, r.out)
			}
		}
	})
}

// Settings that are not small plain numbers are ignored, not turned into a failure of the very
// retry they configure.
func TestInstallIgnoresUnusableRetrySettings(t *testing.T) {
	needShellTools(t)
	eachInstaller(t, func(t *testing.T, f *fixture, in installer) {
		for _, v := range []string{"99999999999999999999", "abc", "-5", "09999", "0"} {
			f.clearHits()
			f.resetFirst(1, false)
			r := in.run(t, f, "AF_SSH_HELPER_RETRY_DELAY="+v, "AF_SSH_HELPER_DOWNLOAD_TIMEOUT="+v)
			if r.err != nil {
				t.Errorf("settings %q broke the install: %v\n%s", v, r.err, r.out)
			}
		}
	})
}

// The installer arrives the way a release asset does: GitHub redirects to a signed temporary
// address and serves it as application/octet-stream. The documented one-liners must run it.
func releaseAssetRedirect(f *fixture) {
	f.hook = func(w http.ResponseWriter, r *http.Request) bool {
		switch {
		case r.URL.Path == "/ch/install.sh" || r.URL.Path == "/ch/install.ps1":
			http.Redirect(w, r, "/assets"+strings.TrimPrefix(r.URL.Path, "/ch")+"?sp=r&jwt=SECRETTOKEN&sig=abc", http.StatusFound)
			return true
		case strings.HasPrefix(r.URL.Path, "/assets/"):
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Write(f.files["/ch"+strings.TrimPrefix(r.URL.Path, "/assets")])
			return true
		}
		return false
	}
}

func TestInstallShOneLinerThroughAReleaseAssetRedirect(t *testing.T) {
	needShellTools(t)
	if runtime.GOOS == "windows" {
		t.Skip("install.sh is for macOS and Linux")
	}
	f := newFixture(t)
	releaseAssetRedirect(f)
	home := t.TempDir()
	c := exec.Command("sh", "-c", oneliner(t, "sh", f.Channel))
	c.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "TMPDIR=" + home, "CURL_CA_BUNDLE=" + f.caFile}
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("the one-liner failed through a release-asset redirect: %v\n%s", err, out)
	}
	if f.hitsFor("/assets/install.sh") != 1 {
		t.Error("the installer did not come through the redirect")
	}
	if _, err := os.Stat(filepath.Join(home, ".local", "bin", "af-ssh-helper")); err != nil {
		t.Errorf("not installed: %v", err)
	}
}

func TestInstallPSOneLinerThroughAReleaseAssetRedirect(t *testing.T) {
	eachPS(t, func(t *testing.T, shell string, f *fixture) {
		releaseAssetRedirect(f)
		r := runInstallPS(t, shell, f, "oneliner", f.Channel)
		if r.err != nil {
			t.Fatalf("the one-liner failed through a release-asset redirect: %v\n%s", r.err, r.out)
		}
		if f.hitsFor("/assets/install.ps1") != 1 {
			t.Error("the installer did not come through the redirect")
		}
		if _, err := os.Stat(filepath.Join(r.dir, "af-ssh-helper.exe")); err != nil {
			t.Errorf("not installed: %v", err)
		}
	})
}

// A leading zero is not octal: "08" is eight seconds (dash's arithmetic reads it as an illegal
// octal number and stopped the install after the first failure, without a word), and "000" is no
// wait at all. The time limit takes the same spelling.
func TestInstallReadsALeadingZeroAsDecimal(t *testing.T) {
	needShellTools(t)
	eachInstaller(t, func(t *testing.T, f *fixture, in installer) {
		for _, c := range []struct{ delay, timeout, want string }{
			{"08", "0030", "trying again in 8s"},
			{"000", "0300", "trying again in 0s"},
		} {
			f.clearHits()
			// One refusal by the server, announced the same way by both installers, costs one wait.
			f.firstOnly("/ch/manifest.json", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) })
			r := in.run(t, f, "AF_SSH_HELPER_RETRY_DELAY="+c.delay, "AF_SSH_HELPER_DOWNLOAD_TIMEOUT="+c.timeout)
			if r.err != nil {
				t.Errorf("delay %q, timeout %q broke the install: %v\n%s", c.delay, c.timeout, r.err, r.out)
			}
			if !strings.Contains(r.out, c.want) {
				t.Errorf("delay %q: want %q in the output:\n%s", c.delay, c.want, r.out)
			}
		}
	})
}
