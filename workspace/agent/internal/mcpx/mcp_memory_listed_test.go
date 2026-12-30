package mcpx

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/memoryx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// listedEnv makes the calling session one of a project that lists proj, web and api. It answers
// the ids that the search shows for web and api, and a setter for the list.
func listedEnv(t *testing.T) (web, api string, list func(names ...string)) {
	t.Helper()
	memoryTestEnv(t)
	repos := filepath.Join(os.Getenv("HOME"), "repos")
	old, exists := memoryx.ListedRepos, memoryx.ProjectExists
	t.Cleanup(func() { memoryx.ListedRepos, memoryx.ProjectExists = old, exists })
	memoryx.ProjectExists = func(id string) bool { return id == "prj_1" }
	list = func(names ...string) {
		memoryx.ListedRepos = func(_ context.Context, project string) (out []memoryx.ListedRepo) {
			if project != "prj_1" {
				t.Errorf("asked for project %q", project)
			}
			for _, n := range names {
				out = append(out, memoryx.ListedRepo{Dir: filepath.Join(repos, n), Still: func() bool { return true }})
			}
			return out
		}
	}
	for _, n := range []string{"proj", "web", "api"} {
		if err := os.MkdirAll(filepath.Join(repos, n), 0o700); err != nil {
			t.Fatal(err)
		}
		session.WriteMeta(session.Meta{Name: "in-" + n, Dir: filepath.Join(repos, n), Kind: "codex"})
	}
	as := func(name string, f func()) {
		was := mcpSourceSession
		mcpSourceSession = name
		defer func() { mcpSourceSession = was }()
		f()
	}
	save := func(name, body string) {
		t.Helper()
		if r := callMemoryTool(t, "memory_save", map[string]any{"name": name, "description": "about " + name, "body": body}); r.IsError {
			t.Fatal(r.Text)
		}
	}
	as("in-web", func() { save("web-only", "webword"); save("both", "sharedword web") })
	as("in-api", func() { save("both", "sharedword api") })
	as("in-proj", func() { save("own", "sharedword own") })
	session.WriteMeta(session.Meta{Name: "owner01", Dir: filepath.Join(repos, "proj"), Kind: "claude", ProjectID: "prj_1"})
	list("proj", "web", "api")
	ids := regexp.MustCompile(`- (\w+), repository (\S+)`).FindAllStringSubmatch(callMemoryTool(t, "memory_index", nil).Text, -1)
	if len(ids) != 2 || ids[0][1] != "web" || ids[1][1] != "api" {
		t.Fatalf("the index names the other repositories as %v", ids)
	}
	return ids[0][2], ids[1][2], list
}

func wantText(t *testing.T, r branchToolResult, isErr bool, parts ...string) {
	t.Helper()
	if r.IsError != isErr {
		t.Fatalf("isError = %v: %s", r.IsError, r.Text)
	}
	for _, p := range parts {
		if !strings.Contains(r.Text, p) {
			t.Errorf("%q is missing in:\n%s", p, r.Text)
		}
	}
}

func TestMemoryOfListedRepositoriesIsRead(t *testing.T) {
	web, api, list := listedEnv(t)
	if text := callMemoryTool(t, "memory_index", nil).Text; !strings.Contains(text, "own") || strings.Contains(text, "web-only") {
		t.Errorf("the index is not the session's own: %s", text)
	}
	wantText(t, callMemoryTool(t, "memory_search", map[string]any{"query": "sharedword"}), false,
		"[project web, repository "+web+"] both", "[project api, repository "+api+"] both", "[project proj, repository ")
	wantText(t, callMemoryTool(t, "memory_read", map[string]any{"name": "web-only"}), false, "webword", "repository: "+web+" (web)")
	wantText(t, callMemoryTool(t, "memory_read", map[string]any{"name": "both"}), true, web+" (web)", api+" (api)")
	wantText(t, callMemoryTool(t, "memory_read", map[string]any{"name": "both", "repository": api}), false, "sharedword api")
	wantText(t, callMemoryTool(t, "memory_read", map[string]any{"name": "web-only", "scope": "project"}), true, "memory_not_found")
	wantText(t, callMemoryTool(t, "memory_read", map[string]any{"name": "web-only", "scope": "user", "repository": web}), true, "disagree")

	// Off the list, only what the list added is gone.
	list("api")
	wantText(t, callMemoryTool(t, "memory_read", map[string]any{"name": "web-only"}), true, "memory_not_found")
	wantText(t, callMemoryTool(t, "memory_read", map[string]any{"name": "web-only", "repository": web}), true, "memory_bad_request")
	wantText(t, callMemoryTool(t, "memory_read", map[string]any{"name": "own"}), false, "sharedword own")
}

func TestMemoryOfListedRepositoriesIsWritten(t *testing.T) {
	web, _, _ := listedEnv(t)
	// Without the id a write means the session's own repository, which has no such memory.
	wantText(t, callMemoryTool(t, "memory_forget", map[string]any{"name": "web-only", "revision": 1}), true, "memory_not_found")
	wantText(t, callMemoryTool(t, "memory_save", map[string]any{"name": "web-only", "description": "d", "body": "webword two", "revision": 1, "repository": web}), false)
	wantText(t, callMemoryTool(t, "memory_patch", map[string]any{"name": "web-only", "revision": 2, "repository": web,
		"edits": []map[string]any{{"old": "two", "new": "three"}}}), false)
	wantText(t, callMemoryTool(t, "memory_feedback", map[string]any{"name": "web-only", "revision": 3, "repository": web, "verdict": "stale", "note": "gone"}), false)
	wantText(t, callMemoryTool(t, "memory_read", map[string]any{"name": "web-only", "repository": web}), false, "webword three", "suspect")
	wantText(t, callMemoryTool(t, "memory_save", map[string]any{"name": "x", "description": "d", "body": "b", "scope": "user", "repository": web}), true, "disagree")
	wantText(t, callMemoryTool(t, "memory_save", map[string]any{"name": "x", "description": "d", "body": "b", "scope": "users", "repository": web}), true, "scope must be")
	mcpSourceSession = "in-web" // the repository's own session sees the change
	wantText(t, callMemoryTool(t, "memory_read", map[string]any{"name": "web-only"}), false, "webword three")
}

func TestMemoryOfAProjectSessionOutsideAnyRepository(t *testing.T) {
	web, _, _ := listedEnv(t)
	session.WriteMeta(session.Meta{Name: "owner01", Dir: os.Getenv("HOME"), Kind: "claude", ProjectID: "prj_1"})
	if text := callMemoryTool(t, "memory_index", nil).Text; strings.Contains(text, "user scope only") {
		t.Errorf("index = %s", text)
	}
	save := map[string]any{"name": "new", "description": "d", "body": "b"}
	wantText(t, callMemoryTool(t, "memory_save", save), true, "memory_no_project", web+" (web)")
	save["repository"] = web
	wantText(t, callMemoryTool(t, "memory_save", save), false)
	delete(save, "repository")
	save["scope"] = "user"
	wantText(t, callMemoryTool(t, "memory_save", save), false)
}

func TestMemoryOfOtherSessionsNamesNoRepository(t *testing.T) {
	web, _, _ := listedEnv(t)
	memoryx.ListedRepos = func(context.Context, string) []memoryx.ListedRepo {
		t.Error("asked for the list of a session without a project")
		return nil
	}
	// The id of a deleted project, which its sessions keep, is no project either.
	session.WriteMeta(session.Meta{Name: "owner01", Dir: filepath.Join(os.Getenv("HOME"), "repos", "proj"), Kind: "claude", ProjectID: "prj_gone"})
	if text := callMemoryTool(t, "memory_read", map[string]any{"name": "own"}).Text; strings.Contains(text, "repository") {
		t.Errorf("read = %s", text)
	}
	mcpSourceSession = "in-proj"
	if text := callMemoryTool(t, "memory_search", map[string]any{"query": "sharedword"}).Text; strings.Contains(text, "repository") || !strings.Contains(text, "[project] own") {
		t.Errorf("search = %s", text)
	}
	wantText(t, callMemoryTool(t, "memory_read", map[string]any{"name": "both", "repository": web}), true, "memory_bad_request")
}
