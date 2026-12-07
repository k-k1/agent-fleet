package gitx

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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

// deadlineContext ends on demand with DeadlineExceeded, so the time-limit path runs without
// racing a real clock.
type deadlineContext struct {
	context.Context
	done chan struct{}
}

func (c deadlineContext) Done() <-chan struct{} { return c.done }

func (c deadlineContext) Err() error {
	select {
	case <-c.done:
		return context.DeadlineExceeded
	default:
		return nil
	}
}

// lfsDownload is a clone held in the download of one LFS object.
type lfsDownload struct {
	dir     string
	sink    *hookSink
	done    chan error    // gitCloneCtx's result
	dropped chan struct{} // the server saw the connection close
}

// finish waits for the clone to return after its context ended, and checks that git-lfs went
// with it and not only the git that started it.
func (d lfsDownload) finish(t *testing.T) error {
	t.Helper()
	var err error
	select {
	case err = <-d.done:
	case <-time.After(30 * time.Second):
		t.Fatal("the clone did not end")
	}
	select {
	case <-d.dropped:
	case <-time.After(3 * time.Second):
		t.Error("git-lfs is still downloading")
	}
	return err
}

// hangLFSDownload starts a clone against an LFS server that never answers for b.bin, either
// from the start (inPull false) or only once the checkout has failed on a 404 (inPull true),
// and returns when the hanging request has arrived.
func hangLFSDownload(t *testing.T, ctx context.Context, inPull bool) lfsDownload {
	t.Helper()
	src := lfsRemote(t)
	var mu sync.Mutex
	pulling := !inPull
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

	sink := &hookSink{on: "checkout failed", fire: func() {
		mu.Lock()
		pulling = true
		mu.Unlock()
	}}
	dir := filepath.Join(ReposRoot(), "app")
	done := make(chan error, 1)
	go func() { done <- gitCloneCtx(ctx, sink, dir, "file://"+src, "", "") }()

	select {
	case <-blocked:
	case err := <-done:
		t.Fatalf("clone returned before the download hung: %v\n%s", err, sink.Tail())
	case <-time.After(30 * time.Second):
		t.Fatalf("the download never hung\n%s", sink.Tail())
	}
	return lfsDownload{dir: dir, sink: sink, done: done, dropped: dropped}
}

// A cancel discards the copy, whether git is still checking out or the pull is running.
func TestCloneCancelStopsGitLFS(t *testing.T) {
	for name, inPull := range map[string]bool{"during checkout": false, "during pull": true} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			d := hangLFSDownload(t, ctx, inPull)
			cancel()
			err := d.finish(t)
			var inc *LFSIncompleteError
			if err == nil || errors.As(err, &inc) {
				t.Errorf("err = %v, want a discarded clone", err)
			}
			if _, err := os.Stat(d.dir); !os.IsNotExist(err) {
				t.Errorf("%s was left behind (%v)", d.dir, err)
			}
		})
	}
}

// The job's time limit is not a cancel: what was downloaded is kept, and the row says why.
func TestCloneTimeLimitDuringLFSPullKeepsCopy(t *testing.T) {
	ctx := deadlineContext{Context: context.Background(), done: make(chan struct{})}
	d := hangLFSDownload(t, ctx, true)
	close(ctx.done)
	err := d.finish(t)
	var inc *LFSIncompleteError
	if !errors.As(err, &inc) {
		t.Fatalf("err = %v, want LFSIncompleteError", err)
	}
	if !slices.Contains(inc.Files, "b.bin") || !strings.Contains(inc.Detail, "deadline exceeded") {
		t.Errorf("files = %v detail = %q", inc.Files, inc.Detail)
	}
	if !IsGitRepo(d.dir) {
		t.Error("the copy was removed")
	}
}

// The row cannot carry thousands of paths, but it must say how many there are.
func TestCloneCapsTheListedPointers(t *testing.T) {
	src := lfsRemote(t)
	const extra = lfsPointerListMax + 1
	for i := range extra {
		name := fmt.Sprintf("m%03d.bin", i)
		if err := os.WriteFile(filepath.Join(src, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	runIntegrationGit(t, src, "add", "-A")
	runIntegrationGit(t, src, "commit", "-m", "many")
	for i := range extra {
		if err := os.Remove(lfsObject(src, fmt.Sprintf("m%03d.bin", i))); err != nil {
			t.Fatal(err)
		}
	}
	err := gitCloneCtx(context.Background(), &hookSink{}, filepath.Join(ReposRoot(), "app"), "file://"+src, "", "")
	var inc *LFSIncompleteError
	if !errors.As(err, &inc) {
		t.Fatalf("err = %v, want LFSIncompleteError", err)
	}
	if inc.Count != extra || len(inc.Files) != lfsPointerListMax {
		t.Errorf("count = %d listed = %d, want %d and %d", inc.Count, len(inc.Files), extra, lfsPointerListMax)
	}
}
