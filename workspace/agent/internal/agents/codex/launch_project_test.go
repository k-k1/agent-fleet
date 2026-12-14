package codex

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/spacex"
)

// launchHome is an isolated HOME with its own CODEX_HOME.
func launchHome(t *testing.T) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	t.Setenv("GIT_CONFIG_GLOBAL", "/dev/null")
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	return home
}

func writeTree(t *testing.T, file, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.invalid"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// launchRepo is ~/repos/<name> on branch main.
func launchRepo(t *testing.T, name string) string {
	t.Helper()
	dir := filepath.Join(gitx.ReposRoot(), name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "init", "-q", "-b", "main")
	return dir
}

func commitFile(t *testing.T, repo, rel, body string) {
	t.Helper()
	writeTree(t, filepath.Join(repo, rel), body)
	gitIn(t, repo, "add", "-A")
	gitIn(t, repo, "commit", "-qm", rel)
}

func launchAnswer(t *testing.T, q url.Values) launchDefaultsBody {
	t.Helper()
	rec := httptest.NewRecorder()
	HandleLaunchDefaultsGet(rec, httptest.NewRequest(http.MethodGet, "/codex/launch-defaults?"+q.Encode(), nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d %s", q.Encode(), rec.Code, rec.Body)
	}
	var body launchDefaultsBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	return body
}

// project is the part of an answer the launch directory decides.
func project(t *testing.T, kv ...string) [3]string {
	t.Helper()
	q := url.Values{}
	for i := 0; i < len(kv); i += 2 {
		q.Set(kv[i], kv[i+1])
	}
	b := launchAnswer(t, q)
	return [3]string{b.ProjectModel, b.ProjectEffort, b.Unknown}
}

func want(t *testing.T, got [3]string, model, effort, unknown string) {
	t.Helper()
	if got != [3]string{model, effort, unknown} {
		t.Fatalf("project model/effort/unknown = %q, want %q", got, [3]string{model, effort, unknown})
	}
}

func TestLaunchDefaultsProjectLayersInPlace(t *testing.T) {
	home := launchHome(t)
	repo := launchRepo(t, "app")
	writeTree(t, filepath.Join(home, ".codex", "config.toml"), "model = 'user'\n")
	// Above the working copy's root: not a layer of this project.
	writeTree(t, filepath.Join(gitx.ReposRoot(), ".codex", "config.toml"), "model = 'above'\nmodel_reasoning_effort = 'above'\n")
	writeTree(t, filepath.Join(repo, "pkg", "api", "x"), "")
	want(t, project(t, "repo", "app"), "", "", "")

	writeTree(t, filepath.Join(repo, ".codex", "config.toml"), "model = 'root'\nmodel_reasoning_effort = 'high'\n")
	want(t, project(t, "repo", "app"), "root", "high", "")
	// The nearest layer wins per key, and untracked files count in place.
	writeTree(t, filepath.Join(repo, "pkg", ".codex", "config.toml"), "model = 'pkg'\n")
	want(t, project(t, "repo", "app", "subdir", "pkg/api"), "pkg", "high", "")
	want(t, project(t, "repo", "app"), "root", "high", "")
	// A .codex that is a plain file holds no layer.
	writeTree(t, filepath.Join(repo, "pkg", "api", ".codex"), "")
	want(t, project(t, "repo", "app", "subdir", "pkg/api"), "pkg", "high", "")
	// A subdir reached through a link is read where Codex will run.
	if err := os.Symlink(filepath.Join(repo, "pkg", "api"), filepath.Join(repo, "link")); err != nil {
		t.Fatal(err)
	}
	want(t, project(t, "repo", "app", "subdir", "link"), "pkg", "high", "")

	// The user layer is reported as before, beside the project's.
	if b := launchAnswer(t, url.Values{"repo": {"app"}}); b.Model != "user" {
		t.Fatalf("user model = %q", b.Model)
	}
}

func TestLaunchDefaultsProjectConfigItCannotName(t *testing.T) {
	launchHome(t)
	repo := launchRepo(t, "app")
	file := filepath.Join(repo, ".codex", "config.toml")
	for name, body := range map[string]string{
		"syntax":    "model = \n",
		"number":    "model = 5\n",
		"effort":    "model_reasoning_effort = true\n",
		"empty":     "model = ''\n",
		"too large": "model = 'x'\n#" + strings.Repeat("x", maxProjectConfig) + "\n",
	} {
		t.Run(name, func(t *testing.T) {
			writeTree(t, file, body)
			want(t, project(t, "repo", "app"), "", "", unknownProject)
		})
	}
	// A link to something that is not a file is never read.
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/null", file); err != nil {
		t.Fatal(err)
	}
	want(t, project(t, "repo", "app"), "", "", unknownProject)
	// Opening a FIFO must not wait for a writer.
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(file, 0o600); err != nil {
		t.Fatal(err)
	}
	want(t, project(t, "repo", "app"), "", "", unknownProject)
	// A link out of the repository is followed, as Codex follows it.
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "shared.toml")
	writeTree(t, outside, "model = 'linked'\n")
	if err := os.Symlink(outside, file); err != nil {
		t.Fatal(err)
	}
	want(t, project(t, "repo", "app"), "linked", "", "")

	want(t, project(t, "repo", "gone"), "", "", unknownProject)
	want(t, project(t, "repo", "app", "subdir", "../.."), "", "", unknownProject)
}

func TestLaunchDefaultsTrustMarkersAndProfile(t *testing.T) {
	home := launchHome(t)
	repo := launchRepo(t, "app")
	writeTree(t, filepath.Join(repo, ".codex", "config.toml"), "model = 'root'\n")
	user := filepath.Join(home, ".codex", "config.toml")
	entry := func(dir, level string) string { return "[projects.\"" + dir + "\"]\ntrust_level = \"" + level + "\"\n" }

	writeTree(t, user, entry(repo, "trusted"))
	want(t, project(t, "repo", "app"), "root", "", "")
	writeTree(t, user, entry(repo, "untrusted"))
	want(t, project(t, "repo", "app"), "", "", unknownProject)
	// A new worktree inherits the trust of the repository it is made from.
	gitIn(t, repo, "add", "-A")
	gitIn(t, repo, "commit", "-qm", "config")
	want(t, project(t, "repo", "app", "worktree", "1"), "", "", unknownProject)
	// With nothing pinned, the entry changes nothing.
	if err := os.Remove(filepath.Join(repo, ".codex", "config.toml")); err != nil {
		t.Fatal(err)
	}
	want(t, project(t, "repo", "app"), "", "", "")

	// A linked worktree is governed by its own entry and by the main repository's.
	writeTree(t, filepath.Join(repo, ".codex", "config.toml"), "model = 'root'\n")
	linked := filepath.Join(gitx.ReposRoot(), "app@side")
	gitIn(t, repo, "worktree", "add", "-q", linked, "-b", "side")
	for _, dir := range []string{repo, linked} {
		writeTree(t, user, entry(dir, "untrusted"))
		want(t, project(t, "repo", "app@side"), "", "", unknownProject)
		want(t, project(t, "repo", "app@side", "worktree", "1"), "", "", unknownProject)
	}
	writeTree(t, user, "")
	want(t, project(t, "repo", "app@side", "worktree", "1"), "root", "", "")

	writeTree(t, user, "project_root_markers = [\"go.mod\"]\n")
	want(t, project(t, "repo", "app"), "", "", unknownProject)

	// Codex refuses to load a config with the legacy key, so nothing is named from it.
	writeTree(t, filepath.Join(repo, ".codex", "config.toml"), "model = 'root'\n")
	writeTree(t, user, "model = 'user'\nprofile = \"p\"\n[profiles.p]\nmodel = 'p-model'\n")
	want(t, project(t, "repo", "app"), "", "", unknownProfile)
	// A profile table nothing selects is inert.
	writeTree(t, user, "[profiles.p]\nmodel = 'p-model'\n")
	want(t, project(t, "repo", "app"), "root", "", "")
}

func TestLaunchDefaultsHomeAndSpaces(t *testing.T) {
	home := launchHome(t)
	// Home's only .codex is the user layer itself.
	writeTree(t, filepath.Join(home, ".codex", "config.toml"), "model = 'user'\n")
	want(t, project(t), "", "", "")

	space, err := spacex.Create("")
	if err != nil {
		t.Fatal(err)
	}
	want(t, project(t, "space", space.Folder), "", "", "")
	writeTree(t, filepath.Join(space.Dir, ".codex", "config.toml"), "model = 'space'\n")
	want(t, project(t, "space", space.Folder), "space", "", "")
	want(t, project(t, "space", "no-such-space"), "", "", unknownProject)
	want(t, project(t, "space", ".."), "", "", unknownProject)
	// A folder made by hand, or a link to a space, is no space: the create refuses both.
	writeTree(t, filepath.Join(spacex.Root(), "by-hand", ".codex", "config.toml"), "model = 'hand'\n")
	want(t, project(t, "space", "by-hand"), "", "", unknownProject)
	if err := os.Symlink(space.Dir, filepath.Join(spacex.Root(), "linked")); err != nil {
		t.Fatal(err)
	}
	want(t, project(t, "space", "linked"), "", "", unknownProject)
	// A preview writes nothing: a missing marker stays missing.
	marker := filepath.Join(space.Dir, spacex.MarkerFile)
	body, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	want(t, project(t, "space", space.Folder), "", "", unknownProject)
	if _, err := os.Lstat(marker); !os.IsNotExist(err) {
		t.Fatalf("the preview restored the space marker: %v", err)
	}
	writeTree(t, marker, string(body))
	// Custom root markers can put an ancestor's layer on a space too.
	writeTree(t, filepath.Join(home, ".codex", "config.toml"), "project_root_markers = [\"go.mod\"]\n")
	want(t, project(t, "space", space.Folder), "", "", unknownProject)
	writeTree(t, filepath.Join(home, ".codex", "config.toml"), "model = 'user'\n")

	// A home that is itself a repository puts ~/.codex on the walk up: it stays the user layer.
	if err := os.Remove(filepath.Join(space.Dir, ".codex", "config.toml")); err != nil {
		t.Fatal(err)
	}
	gitIn(t, home, "init", "-q")
	want(t, project(t, "space", space.Folder), "", "", "")
}

// A new worktree gets the committed files of the commit it starts from, not the parent's
// working tree: the create forks from the base, then fast-forwards it to origin's.
func TestLaunchDefaultsProjectLayersForNewWorktree(t *testing.T) {
	launchHome(t)
	repo := launchRepo(t, "app")
	const cfg = ".codex/config.toml"
	commitFile(t, repo, "pkg/x", "x")
	gitIn(t, repo, "branch", "plain")
	commitFile(t, repo, cfg, "model = 'main'\nmodel_reasoning_effort = 'low'\n")
	commitFile(t, repo, "pkg/"+cfg, "model = 'main-pkg'\n")
	wt := func(kv ...string) [3]string {
		return project(t, append([]string{"repo", "app", "worktree", "1"}, kv...)...)
	}

	// Uncommitted edits stay behind.
	writeTree(t, filepath.Join(repo, cfg), "model = 'dirty'\n")
	want(t, project(t, "repo", "app"), "dirty", "", "")
	want(t, wt(), "main", "low", "")
	want(t, wt("subdir", "pkg"), "main-pkg", "low", "")
	want(t, wt("ref", "plain"), "", "", "")
	gitIn(t, repo, "checkout", "-q", "--", cfg)

	// origin's tip ahead of the local base: the create fast-forwards to it.
	gitIn(t, repo, "checkout", "-q", "-b", "upstream")
	commitFile(t, repo, cfg, "model = 'origin'\n")
	gitIn(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	gitIn(t, repo, "checkout", "-q", "main")
	asFetched := func(kv ...string) bool {
		q := url.Values{"repo": {"app"}, "worktree": {"1"}}
		for i := 0; i < len(kv); i += 2 {
			q.Set(kv[i], kv[i+1])
		}
		return launchAnswer(t, q).ProjectAsFetched
	}
	// A tracking ref left without an origin is never pulled.
	want(t, wt(), "main", "low", "")
	gitIn(t, repo, "remote", "add", "origin", t.TempDir())
	if !asFetched() {
		t.Fatal("a pin only the fetched tip has is not marked")
	}
	want(t, wt(), "origin", "", "")
	want(t, wt("ref", "main"), "origin", "", "")
	// Unpushed local work diverged from origin: the local base stands.
	commitFile(t, repo, cfg, "model = 'unpushed'\n")
	want(t, wt("ref", "main"), "unpushed", "", "")
	if asFetched("ref", "main") {
		t.Fatal("a base that stays where it is must not be marked")
	}

	// A base only origin has.
	gitIn(t, repo, "update-ref", "refs/remotes/origin/remote-only", "upstream")
	want(t, wt("ref", "remote-only"), "origin", "", "")
	want(t, wt("ref", "remote-only", "existing", "1"), "origin", "", "")

	// An existing branch is checked out, then pulled from its upstream.
	gitIn(t, repo, "branch", "work", "plain")
	want(t, wt("ref", "work", "existing", "1"), "", "", "")
	gitIn(t, repo, "update-ref", "refs/remotes/origin/work", "upstream")
	gitIn(t, repo, "branch", "-q", "--set-upstream-to=origin/work", "work")
	want(t, wt("ref", "work", "existing", "1"), "origin", "", "")
	if !asFetched("ref", "work", "existing", "1") {
		t.Fatal("a pin only the upstream has is not marked")
	}

	want(t, wt("ref", "no-such-branch"), "", "", unknownProject)
	want(t, wt("ref", "--all"), "", "", unknownProject)
	want(t, wt("existing", "1"), "", "", unknownProject)
	want(t, wt("subdir", "no-such-dir"), "", "", unknownProject)

	commitFile(t, repo, cfg, "model = \n")
	want(t, wt(), "", "", unknownProject)
	commitFile(t, repo, cfg, "model = 'x'\n#"+strings.Repeat("x", maxProjectConfig)+"\n")
	want(t, wt(), "", "", unknownProject)
}

// With no local branch, an existing-branch worktree takes the branch from whichever remote git
// guesses, which need not be origin.
func TestLaunchDefaultsGuessesTheRemoteAsWorktreeAddDoes(t *testing.T) {
	launchHome(t)
	other := launchRepo(t, "other")
	commitFile(t, other, ".codex/config.toml", "model = 'other'\n")
	repo := launchRepo(t, "app")
	commitFile(t, repo, ".codex/config.toml", "model = 'main'\n")
	gitIn(t, repo, "remote", "add", "fork", other)
	gitIn(t, repo, "fetch", "-q", "fork")
	gitIn(t, repo, "update-ref", "refs/remotes/fork/feat", "refs/remotes/fork/main")
	wt := func() [3]string {
		return project(t, "repo", "app", "worktree", "1", "existing", "1", "ref", "feat")
	}
	// One remote has it, and it is not origin.
	want(t, wt(), "other", "", "")
	gitIn(t, repo, "remote", "add", "origin", t.TempDir())
	gitIn(t, repo, "update-ref", "refs/remotes/origin/feat", "HEAD")
	// Two have it: the add fails, unless checkout.defaultRemote picks one.
	want(t, wt(), "", "", unknownProject)
	gitIn(t, repo, "config", "checkout.defaultRemote", "fork")
	want(t, wt(), "other", "", "")
	gitIn(t, repo, "config", "checkout.defaultRemote", "origin")
	want(t, wt(), "main", "", "")

	// A tag of the same name is a commit of its own, so git guesses no remote at all.
	commitFile(t, repo, ".codex/config.toml", "model = 'tagged'\n")
	gitIn(t, repo, "tag", "feat")
	gitIn(t, repo, "reset", "-q", "--hard", "HEAD~1")
	want(t, wt(), "tagged", "", "")
	// Against the command the create runs.
	added := filepath.Join(t.TempDir(), "added")
	gitIn(t, repo, "worktree", "add", "-q", added, "feat")
	if b, err := os.ReadFile(filepath.Join(added, ".codex", "config.toml")); err != nil || string(b) != "model = 'tagged'\n" {
		t.Fatalf("git worktree add checked out %q, %v", b, err)
	}
}

// A blob a partial clone left on the remote is not fetched for a preview.
func TestLaunchDefaultsPartialCloneFetchesNothing(t *testing.T) {
	launchHome(t)
	origin := launchRepo(t, "origin")
	commitFile(t, origin, ".codex/config.toml", "model = 'remote'\n")
	gitIn(t, origin, "config", "uploadpack.allowFilter", "true")
	gitIn(t, gitx.ReposRoot(), "clone", "-q", "--filter=blob:none", "--no-checkout", "file://"+origin, "partial")
	partial := filepath.Join(gitx.ReposRoot(), "partial")
	missing := func() bool {
		cmd := exec.Command("git", "-C", partial, "cat-file", "-e", "HEAD:.codex/config.toml")
		cmd.Env = append(os.Environ(), "GIT_NO_LAZY_FETCH=1")
		return cmd.Run() != nil
	}
	if !missing() {
		t.Fatal("the clone already holds the blob; the case measures nothing")
	}
	want(t, project(t, "repo", "partial", "worktree", "1"), "", "", unknownProject)
	if !missing() {
		t.Fatal("the preview fetched the blob")
	}
}

func TestLaunchDefaultsNewWorktreeSymlinks(t *testing.T) {
	launchHome(t)
	for name, link := range map[string][2]string{
		"config": {".codex/config.toml", "../real.toml"},
		// A link whose target text happens to read as a config.
		"text":   {".codex/config.toml", "model='text'"},
		"dot":    {".codex", "cfg"},
		"subdir": {"sub", "cfg"},
	} {
		t.Run(name, func(t *testing.T) {
			repo := launchRepo(t, name)
			writeTree(t, filepath.Join(repo, "real.toml"), "model = 'real'\n")
			writeTree(t, filepath.Join(repo, "cfg", "config.toml"), "model = 'cfg'\n")
			if err := os.MkdirAll(filepath.Dir(filepath.Join(repo, link[0])), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(link[1], filepath.Join(repo, link[0])); err != nil {
				t.Fatal(err)
			}
			gitIn(t, repo, "add", "-A")
			gitIn(t, repo, "commit", "-qm", "link")
			q := []string{"repo", name, "worktree", "1"}
			if name == "subdir" {
				q = append(q, "subdir", "sub")
			}
			want(t, project(t, q...), "", "", unknownProject)
		})
	}
}

// A new space is empty, but the layers above it apply to the session in it.
func TestLaunchDefaultsNewSpace(t *testing.T) {
	home := launchHome(t)
	writeTree(t, filepath.Join(home, ".codex", "config.toml"), "model = 'user'\n")
	want(t, project(t, "new_space", "1"), "", "", "")
	// No repository above: ~/spaces/.codex is no layer of a folder below it.
	writeTree(t, filepath.Join(spacex.Root(), ".codex", "config.toml"), "model = 'spaces'\n")
	want(t, project(t, "new_space", "1"), "", "", "")
	gitIn(t, spacex.Root(), "init", "-q")
	want(t, project(t, "new_space", "1"), "spaces", "", "")
	// Home has no new-space layers, and no dialog asks for them there.
	want(t, project(t), "", "", "")

	user := filepath.Join(home, ".codex", "config.toml")
	writeTree(t, user, "[projects.\""+spacex.Root()+"\"]\ntrust_level = \"untrusted\"\n")
	want(t, project(t, "new_space", "1"), "", "", unknownProject)
	writeTree(t, user, "project_root_markers = [\"go.mod\"]\n")
	want(t, project(t, "new_space", "1"), "", "", unknownProject)
}

// A new worktree's folder can have a trust entry of its own, left by an earlier worktree there.
func TestLaunchDefaultsTrustOfTheNewWorktreeFolder(t *testing.T) {
	home := launchHome(t)
	// ~/repos reached through a link: Codex may have recorded either spelling.
	real := filepath.Join(home, "disk")
	if err := os.MkdirAll(real, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, gitx.ReposRoot()); err != nil {
		t.Fatal(err)
	}
	repo := launchRepo(t, "app")
	commitFile(t, repo, "pkg/.codex/config.toml", "model = 'pkg'\n")
	commitFile(t, repo, ".codex/config.toml", "model = 'root'\n")
	gitIn(t, repo, "branch", "feature/x")
	user := filepath.Join(home, ".codex", "config.toml")
	wt := func(kv ...string) [3]string {
		return project(t, append([]string{"repo", "app", "worktree", "1"}, kv...)...)
	}
	for _, entry := range []string{
		filepath.Join(gitx.ReposRoot(), "app@feature-x"),
		filepath.Join(real, "app@feature-x"),
	} {
		writeTree(t, user, "[projects.\""+entry+"\"]\ntrust_level = \"untrusted\"\n")
		want(t, wt("branch", "feature/x"), "", "", unknownProject)
		want(t, wt("existing", "1", "ref", "feature/x"), "", "", unknownProject)
		// Another name, or one the Agent mints, gets another folder.
		want(t, wt("branch", "feature/y"), "root", "", "")
		want(t, wt(), "root", "", "")
		want(t, wt("ref", "feature/x"), "root", "", "")
	}
	writeTree(t, user, "[projects.\""+filepath.Join(gitx.ReposRoot(), "app@y", "pkg")+"\"]\ntrust_level = \"untrusted\"\n")
	want(t, wt("branch", "y", "subdir", "pkg"), "", "", unknownProject)
	want(t, wt("branch", "y"), "root", "", "")
}

// With a custom fetch refspec, a ref left at the standard location is not the remote's tip: git
// records the branch where the refspec says, or nowhere.
func TestLaunchDefaultsCustomFetchRefspec(t *testing.T) {
	launchHome(t)
	const cfg = ".codex/config.toml"
	origin := launchRepo(t, "origin")
	commitFile(t, origin, cfg, "model = 'base'\n")
	gitIn(t, origin, "branch", "feat")
	gitIn(t, gitx.ReposRoot(), "clone", "-q", origin, "app")
	repo := filepath.Join(gitx.ReposRoot(), "app")
	// The clone's refs/remotes/origin/* now age: origin moves, fetched into mirror/ only.
	gitIn(t, repo, "config", "remote.origin.fetch", "+refs/heads/*:refs/remotes/mirror/*")
	commitFile(t, origin, cfg, "model = 'mapped'\n")
	gitIn(t, origin, "checkout", "-q", "feat")
	commitFile(t, origin, cfg, "model = 'mapped-feat'\n")
	gitIn(t, origin, "checkout", "-q", "main")
	gitIn(t, repo, "fetch", "-q", "origin")
	// Make the leftovers differ from the local base, so reading one would show.
	gitIn(t, repo, "checkout", "-q", "-b", "stale")
	commitFile(t, repo, cfg, "model = 'leftover'\n")
	gitIn(t, repo, "update-ref", "refs/remotes/origin/main", "HEAD")
	gitIn(t, repo, "update-ref", "refs/remotes/origin/feat", "HEAD")
	gitIn(t, repo, "checkout", "-q", "main")

	wt := func(kv ...string) [3]string {
		return project(t, append([]string{"repo", "app", "worktree", "1"}, kv...)...)
	}
	feat := func() [3]string { return wt("existing", "1", "ref", "feat") }
	want(t, wt("ref", "main"), "mapped", "", "")
	want(t, feat(), "mapped-feat", "", "")
	// Against the command the create runs.
	added := filepath.Join(t.TempDir(), "added")
	gitIn(t, repo, "worktree", "add", "-q", added, "feat")
	if b, err := os.ReadFile(filepath.Join(added, cfg)); err != nil || string(b) != "model = 'mapped-feat'\n" {
		t.Fatalf("git worktree add checked out %q, %v", b, err)
	}
	gitIn(t, repo, "worktree", "remove", added)
	gitIn(t, repo, "branch", "-qD", "feat")

	// Refspecs that leave a branch out: the leftover says nothing, and the add finds no branch.
	for name, specs := range map[string][]string{
		"other branch only": {"+refs/heads/other:refs/remotes/origin/other"},
		"excluded":          {"+refs/heads/*:refs/remotes/mirror/*", "^refs/heads/main", "^refs/heads/feat"},
	} {
		t.Run(name, func(t *testing.T) {
			gitIn(t, repo, "config", "--unset-all", "remote.origin.fetch")
			for _, s := range specs {
				gitIn(t, repo, "config", "--add", "remote.origin.fetch", s)
			}
			want(t, wt("ref", "main"), "base", "", "")
			want(t, feat(), "", "", unknownProject)
		})
	}
	// A refspec naming one branch maps it like a glob does.
	gitIn(t, repo, "config", "--unset-all", "remote.origin.fetch")
	gitIn(t, repo, "config", "--add", "remote.origin.fetch", "+refs/heads/main:refs/remotes/mirror/main")
	want(t, wt("ref", "main"), "mapped", "", "")
}
