package main

import (
	"bufio"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"testing"
)

// The one-liners pipe the installer into the shell (or into iex), so a transfer that stops
// early hands the interpreter a prefix of the script. A prefix must never act: nothing may be
// requested, written or run. These tests cut the stamped installers at many offsets, and cut
// the real download of the one-liner.

// cutOffsets picks where to cut script, all before limit: every line start, the middle of every
// line, every byte of the last stretch before limit (where a cut lands inside the closing lines)
// and a regular stride through the rest.
func cutOffsets(script string, limit int) []int {
	seen := map[int]bool{}
	add := func(n int) {
		if n >= 0 && n < limit {
			seen[n] = true
		}
	}
	start := 0
	for i := 0; i <= len(script); i++ {
		if i == len(script) || script[i] == '\n' {
			add(start)
			add(start + (i-start)/2)
			start = i + 1
		}
	}
	for n := limit - 120; n < limit; n++ {
		add(n)
	}
	for n := 0; n < limit; n += 37 {
		add(n)
	}
	out := make([]int, 0, len(seen))
	for n := range seen {
		out = append(out, n)
	}
	sort.Ints(out)
	return out
}

// installerText is the committed installer stamped for f.
func installerText(t *testing.T, name string, f *fixture) string {
	t.Helper()
	src, err := os.ReadFile(filepath.Join("..", "install", name))
	if err != nil {
		t.Fatal(err)
	}
	s, err := Stamp(string(src), f.pub, f.Channel)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestInstallShCutAnywhereRunsNothing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh is for macOS and Linux")
	}
	needTool(t, "sh", "curl", "ssh-keygen")
	f := newFixture(t)
	script := installerText(t, "install.sh", f)
	// The call is a brace group, so sh refuses every prefix that stops short of the closing brace
	// (the final newline is not part of it). Only the whole text, with or without that newline,
	// is allowed to act; a bare `main "$@"` ran when the cut fell right after the word main.
	if !strings.HasSuffix(script, "{ main \"$@\" </dev/null; }\n") || strings.Count(script, "main \"$@\"") != 1 {
		t.Fatal("install.sh must end with exactly one call, { main \"$@\" </dev/null; }")
	}
	whole := len(script) - 1 // everything up to and including the closing brace
	root := t.TempDir()
	home, tmp, dir := filepath.Join(root, "home"), filepath.Join(root, "tmp"), filepath.Join(root, "bin")
	os.Mkdir(home, 0o755)
	os.Mkdir(tmp, 0o755)
	run := func(prefix string) {
		c := exec.Command("sh")
		c.Stdin = strings.NewReader(prefix)
		c.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "TMPDIR=" + tmp, "CURL_CA_BUNDLE=" + f.caFile,
			"AF_SSH_HELPER_DIR=" + dir}
		c.CombinedOutput() // the exit status of a cut script does not matter
	}

	// Positive control: the same harness sees an install when the script is whole, so the
	// silence below means something.
	run(script[:whole]) // the closing brace is the last byte that matters
	if _, err := os.Stat(filepath.Join(dir, "af-ssh-helper")); err != nil || f.hits.Load() == 0 {
		t.Fatalf("the whole script did not install (%v, %d requests): the test cannot tell a silent cut from a broken harness", err, f.hits.Load())
	}
	os.RemoveAll(dir)
	hits := f.hits.Load()

	offsets := cutOffsets(script, whole)
	for _, n := range offsets {
		run(script[:n])
		var problems []string
		if got := f.hits.Load(); got != hits {
			problems = append(problems, fmt.Sprintf("%d request(s) to the channel", got-hits))
			hits = got
		}
		if _, err := os.Stat(dir); err == nil {
			problems = append(problems, "the install directory was created")
			os.RemoveAll(dir)
		}
		for _, d := range []string{home, tmp} {
			if es, _ := os.ReadDir(d); len(es) > 0 {
				problems = append(problems, fmt.Sprintf("files in %s: %v", filepath.Base(d), es))
				for _, e := range es {
					os.RemoveAll(filepath.Join(d, e.Name()))
				}
			}
		}
		if len(problems) > 0 {
			end := n
			if end > len(script) {
				end = len(script)
			}
			from := n - 60
			if from < 0 {
				from = 0
			}
			t.Fatalf("a script cut at byte %d of %d acted: %s\nthe cut ends: ...%q", n, len(script), strings.Join(problems, "; "), script[from:end])
		}
	}
	t.Logf("%d cuts, none acted", len(offsets))
}

// cutDownload makes the channel serve body[:keep] of path under a header that promises all of
// it, then drop the connection: what a transfer that dies halfway looks like to the client.
func cutDownload(f *fixture, path string, body []byte, keep int) {
	f.hook = func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != path {
			return false
		}
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			return true
		}
		bw := bufio.NewWriter(rw)
		fmt.Fprintf(bw, "HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: %d\r\n\r\n", len(body))
		bw.Write(body[:keep])
		bw.Flush()
		conn.Close()
		return true
	}
}

// The documented command, fed a download that stops at several places, installs nothing.
func TestInstallShOneLinerOnACutDownloadInstallsNothing(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("install.sh is for macOS and Linux")
	}
	needTool(t, "sh", "curl", "ssh-keygen")
	f := newFixture(t)
	script := f.files["/ch/install.sh"]
	last := strings.LastIndex(string(script), "main")
	// Including cuts inside the last line: before it, inside the word main, right after it, and
	// just before the closing brace.
	for _, keep := range []int{1, len(script) / 3, len(script) / 2, last - 3, last, last + 2, last + len("main"), len(script) - 3, len(script) - 2} {
		f.hook = nil
		cutDownload(f, "/ch/install.sh", script, keep)
		hitsBefore := f.hits.Load()
		home := t.TempDir()
		c := exec.Command("sh", "-c", oneliner(t, "sh", f.Channel))
		c.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "TMPDIR=" + home, "CURL_CA_BUNDLE=" + f.caFile}
		out, _ := c.CombinedOutput()
		if _, err := os.Stat(filepath.Join(home, ".local", "bin", "af-ssh-helper")); err == nil {
			t.Errorf("cut after %d of %d bytes: something was installed\n%s", keep, len(script), out)
		}
		// Only the installer itself was asked for: never the manifest or the binary.
		for _, p := range []string{"/ch/manifest.json", "/ch/manifest.json.sshsig"} {
			if f.hitsFor(p) != 0 {
				t.Errorf("cut after %d of %d bytes: the cut script went on to fetch %s\n%s", keep, len(script), p, out)
			}
		}
		if f.hits.Load() == hitsBefore {
			t.Errorf("cut after %d bytes: the installer was never requested", keep)
		}
	}
}
