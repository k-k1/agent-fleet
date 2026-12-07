package gitx

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// hookSink is a RepoJobSink that lets a test act at a point in git's output.
type hookSink struct {
	mu    sync.Mutex
	buf   bytes.Buffer
	on    string // fire once the output contains this
	fire  func()
	fired bool
}

func (s *hookSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.buf.Write(p)
	if !s.fired && s.fire != nil && strings.Contains(s.buf.String(), s.on) {
		s.fired = true
		s.fire()
	}
	return len(p), nil
}

func (s *hookSink) Tail() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.buf.String()
}

// lfsRemote builds a repository with three LFS files in an isolated HOME and returns its
// directory. The content of each file is its name.
func lfsRemote(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("git-lfs"); err != nil {
		t.Skip("git-lfs not available")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, kv := range [][2]string{
		{"filter.lfs.clean", "git-lfs clean -- %f"},
		{"filter.lfs.smudge", "git-lfs smudge -- %f"},
		{"filter.lfs.process", "git-lfs filter-process"},
		{"filter.lfs.required", "true"},
		{"lfs.transfer.maxretries", "1"}, // the default backs off for a minute on a 404
	} {
		runIntegrationGit(t, home, "config", "--global", kv[0], kv[1])
	}
	src := filepath.Join(home, "src")
	gitInit(t, src)
	if err := os.WriteFile(filepath.Join(src, ".gitattributes"), []byte("*.bin filter=lfs diff=lfs merge=lfs -text\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"a.bin", "b.bin", "c d.bin"} {
		if err := os.WriteFile(filepath.Join(src, n), []byte(n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runIntegrationGit(t, src, "add", "-A")
	runIntegrationGit(t, src, "commit", "-m", "lfs")
	return src
}

// lfsObject is where a repository keeps the LFS object holding content.
func lfsObject(repo, content string) string {
	sum := sha256.Sum256([]byte(content))
	oid := hex.EncodeToString(sum[:])
	return filepath.Join(repo, ".git", "lfs", "objects", oid[:2], oid[2:4], oid)
}

func assertFile(t *testing.T, path, want string) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != want {
		t.Errorf("%s = %q, want %q", filepath.Base(path), b, want)
	}
}

func TestCloneKeepsCopyWhenAnLFSObjectIsMissing(t *testing.T) {
	src := lfsRemote(t)
	if err := os.Remove(lfsObject(src, "b.bin")); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(ReposRoot(), "app")
	err := gitCloneCtx(context.Background(), &hookSink{}, dir, "file://"+src, "main", "work")

	var inc *LFSIncompleteError
	if !errors.As(err, &inc) {
		t.Fatalf("err = %v, want LFSIncompleteError", err)
	}
	if inc.Count != 1 || len(inc.Files) != 1 || inc.Files[0] != "b.bin" {
		t.Errorf("pointers = %d %v, want 1 [b.bin]", inc.Count, inc.Files)
	}
	if inc.Detail == "" {
		t.Error("Detail is empty: the row would not say why")
	}
	assertFile(t, filepath.Join(dir, "a.bin"), "a.bin")
	assertFile(t, filepath.Join(dir, "c d.bin"), "c d.bin")
	if b, _ := os.ReadFile(filepath.Join(dir, "b.bin")); !strings.HasPrefix(string(b), "version https://git-lfs") {
		t.Errorf("b.bin = %q, want a pointer", b)
	}
	if out, err := Run(dir, "status", "--porcelain"); err != nil || out != "" {
		t.Errorf("status = %q (%v), want a clean tree", out, err)
	}
	if out, _ := Run(dir, "symbolic-ref", "--short", "HEAD"); out != "work" {
		t.Errorf("branch = %q, want work", out)
	}
}

// The failure was transient: the pull gets everything, so the clone is simply complete.
func TestCloneSucceedsWhenTheLFSPullRecovers(t *testing.T) {
	src := lfsRemote(t)
	obj := lfsObject(src, "b.bin")
	if err := os.Rename(obj, obj+".away"); err != nil {
		t.Fatal(err)
	}
	sink := &hookSink{on: "checkout failed", fire: func() { _ = os.Rename(obj+".away", obj) }}
	dir := filepath.Join(ReposRoot(), "app")
	if err := gitCloneCtx(context.Background(), sink, dir, "file://"+src, "", ""); err != nil {
		t.Fatalf("clone: %v", err)
	}
	if !sink.fired {
		t.Fatal("the checkout never failed, so nothing was recovered")
	}
	assertFile(t, filepath.Join(dir, "b.bin"), "b.bin")
}

// Without an import job nothing would say the files are pointers, and a session would start on
// them: clone-then-start keeps failing.
func TestCloneWithoutAJobStillRemovesTheCopy(t *testing.T) {
	src := lfsRemote(t)
	if err := os.Remove(lfsObject(src, "b.bin")); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(ReposRoot(), "app")
	if err := gitClone(dir, "file://"+src, "", ""); err == nil {
		t.Fatal("clone succeeded")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("%s was left behind (%v)", dir, err)
	}
}

// Only the LFS smudge is recovered from; any other checkout failure fails as before. The filter
// fails once, so a recovery that did not look at the cause would succeed here.
func TestCloneRemovesTheCopyWhenAnotherFilterFails(t *testing.T) {
	src := lfsRemote(t)
	if err := os.WriteFile(filepath.Join(src, ".gitattributes"), []byte("*.x filter=boom\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "f.x"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	runIntegrationGit(t, src, "add", "-A")
	runIntegrationGit(t, src, "commit", "-m", "boom")
	runIntegrationGit(t, src, "config", "--global", "filter.boom.smudge",
		`sh -c 'if [ -e "$HOME/once" ]; then cat; else : > "$HOME/once"; exit 1; fi'`)
	runIntegrationGit(t, src, "config", "--global", "filter.boom.required", "true")

	dir := filepath.Join(ReposRoot(), "app")
	sink := &hookSink{}
	err := gitCloneCtx(context.Background(), sink, dir, "file://"+src, "", "")
	var inc *LFSIncompleteError
	if err == nil || errors.As(err, &inc) {
		t.Fatalf("err = %v, want a plain failure", err)
	}
	if !strings.Contains(sink.Tail(), "checkout failed") {
		t.Fatalf("not a checkout failure: %s", sink.Tail())
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("%s was left behind (%v)", dir, err)
	}
}

// A cancel during the pull discards the copy, and stops git-lfs and not only the git that
// started it: the server sees the download's connection close.
func TestCloneCancelDuringLFSPullStopsGitLFS(t *testing.T) {
	src := lfsRemote(t)
	var mu sync.Mutex
	pulling := false
	blocked, dropped := make(chan struct{}, 1), make(chan struct{}, 1)
	release := make(chan struct{})
	missing := filepath.Base(lfsObject(src, "b.bin"))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			var req struct {
				Objects []struct {
					OID  string `json:"oid"`
					Size int    `json:"size"`
				} `json:"objects"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			var objs []map[string]any
			for _, o := range req.Objects {
				objs = append(objs, map[string]any{"oid": o.OID, "size": o.Size, "actions": map[string]any{
					"download": map[string]any{"href": "http://" + r.Host + "/o/" + o.OID},
				}})
			}
			w.Header().Set("Content-Type", "application/vnd.git-lfs+json")
			_ = json.NewEncoder(w).Encode(map[string]any{"objects": objs})
			return
		}
		oid := filepath.Base(r.URL.Path)
		if oid != missing {
			http.ServeFile(w, r, filepath.Join(src, ".git", "lfs", "objects", oid[:2], oid[2:4], oid))
			return
		}
		mu.Lock()
		hang := pulling
		mu.Unlock()
		if !hang {
			http.NotFound(w, r)
			return
		}
		select {
		case blocked <- struct{}{}:
		default:
		}
		select {
		case <-r.Context().Done():
			select {
			case dropped <- struct{}{}:
			default:
			}
		case <-release:
		}
	}))
	t.Cleanup(func() { close(release); srv.Close() })
	runIntegrationGit(t, src, "config", "--global", "lfs.url", srv.URL)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sink := &hookSink{on: "checkout failed", fire: func() {
		mu.Lock()
		pulling = true
		mu.Unlock()
	}}
	dir := filepath.Join(ReposRoot(), "app")
	done := make(chan error, 1)
	go func() { done <- gitCloneCtx(ctx, sink, dir, "file://"+src, "", "") }()

	wait := func(c <-chan struct{}, what string) {
		t.Helper()
		select {
		case <-c:
		case err := <-done:
			t.Fatalf("clone returned before %s: %v\n%s", what, err, sink.Tail())
		case <-time.After(30 * time.Second):
			t.Fatalf("timed out waiting for %s\n%s", what, sink.Tail())
		}
	}
	wait(blocked, "the pull reached the server")
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("err = %v, want context.Canceled", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("cancel did not end the clone")
	}
	select {
	case <-dropped:
	case <-time.After(3 * time.Second):
		t.Error("git-lfs is still downloading after the cancel")
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("%s was left behind (%v)", dir, err)
	}
}
