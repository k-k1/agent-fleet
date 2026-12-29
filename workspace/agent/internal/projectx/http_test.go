package projectx

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
)

// call runs one handler and returns the status and the decoded answer.
func call(t *testing.T, h http.HandlerFunc, body any) (int, map[string]any) {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "/", strings.NewReader(string(b)))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h(w, r)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("%q: %v", w.Body.String(), err)
	}
	return w.Code, out
}

func code(out map[string]any) string {
	e, _ := out["error"].(map[string]any)
	s, _ := e["code"].(string)
	return s
}

func TestRoutes(t *testing.T) {
	h := home(t)
	src := source(t, h, "api")
	dir := clone(t, h, src, "api")

	if _, out := call(t, HandleList, nil); len(out["projects"].([]any)) != 0 {
		t.Errorf("the empty list is %v", out)
	}
	status, out := call(t, HandleCreate, map[string]any{"name": "Checkout", "instructions": "Test both.", "repos": []any{map[string]any{"folder": "api"}}})
	if status != http.StatusCreated {
		t.Fatalf("create: %d %v", status, out)
	}
	id := out["id"].(string)
	if len(out) != 2 || out["revision"] != 1.0 {
		t.Errorf("create answers %v", out)
	}
	_, out = call(t, HandleList, nil)
	repo := out["projects"].([]any)[0].(map[string]any)["repos"].([]any)[0].(map[string]any)
	if repo["folder"] != "api" || repo["state"] != "ok" || len(repo) != 2 {
		t.Errorf("the repository is answered as %v", repo)
	}

	status, out = call(t, HandleUpdate, map[string]any{"id": id, "revision": 1, "name": "Checkout 2", "instructions": "", "repos": []any{map[string]any{"folder": "api"}}})
	if status != http.StatusOK || out["revision"] != 2.0 {
		t.Errorf("update: %d %v", status, out)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	_, out = call(t, HandleList, nil)
	repo = out["projects"].([]any)[0].(map[string]any)["repos"].([]any)[0].(map[string]any)
	if repo["state"] != "missing" {
		t.Errorf("after the folder went: %v", repo)
	}

	for _, c := range []struct {
		name   string
		h      http.HandlerFunc
		body   map[string]any
		status int
		code   string
	}{
		{"an old revision", HandleUpdate, map[string]any{"id": id, "revision": 1, "name": "x", "instructions": "", "repos": []any{}}, 409, "project_changed"},
		{"an unknown id", HandleUpdate, map[string]any{"id": "prj_0", "revision": 1, "name": "x", "instructions": "", "repos": []any{}}, 404, "project_not_found"},
		{"an update without a list", HandleUpdate, map[string]any{"id": id, "revision": 2, "name": "x", "instructions": ""}, 400, "bad_request"},
		{"an update without instructions", HandleUpdate, map[string]any{"id": id, "revision": 2, "name": "x", "repos": []any{}}, 400, "bad_request"},
		{"a create with an id", HandleCreate, map[string]any{"id": id, "name": "x"}, 400, "bad_request"},
		{"an unknown field", HandleCreate, map[string]any{"name": "x", "color": "red"}, 400, "bad_request"},
		{"no name", HandleCreate, map[string]any{"name": " "}, 400, "project_bad_name"},
		{"an escape sequence", HandleCreate, map[string]any{"name": "x", "instructions": "\x1b[A"}, 400, "project_bad_instructions"},
		{"long instructions", HandleCreate, map[string]any{"name": "x", "instructions": strings.Repeat("a", MaxInstructions+1)}, 400, "project_instructions_too_large"},
		{"a missing folder", HandleCreate, map[string]any{"name": "x", "repos": []any{map[string]any{"folder": "api"}}}, 422, "project_repo_missing"},
		{"a delete of an old revision", HandleDelete, map[string]any{"id": id, "revision": 1}, 409, "project_changed"},
	} {
		status, out := call(t, c.h, c.body)
		if status != c.status || code(out) != c.code {
			t.Errorf("%s: %d %v, want %d %s", c.name, status, out, c.status, c.code)
		}
	}
	if _, out := call(t, HandleCreate, map[string]any{"name": "x", "repos": []any{map[string]any{"folder": "api"}}}); out["error"].(map[string]any)["folder"] != "api" {
		t.Errorf("the refusal does not name the folder: %v", out)
	}

	if status, out := call(t, HandleDelete, map[string]any{"id": id, "revision": 2}); status != 200 || out["id"] != id {
		t.Errorf("delete: %d %v", status, out)
	}

	// A store that cannot be read is an error, never an empty list.
	if err := os.WriteFile(storePath(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if status, out := call(t, HandleList, nil); status != 500 || code(out) != "projects_unavailable" {
		t.Errorf("a broken store: %d %v", status, out)
	}
}

func TestLargestInstructionsFit(t *testing.T) {
	home(t)
	status, out := call(t, HandleCreate, map[string]any{"name": "x", "instructions": strings.Repeat("\t", MaxInstructions-1) + "a"})
	if status != http.StatusCreated {
		t.Errorf("%d %v", status, out)
	}
}

// Two projects may have linked one folder at different times: what one knows says nothing about
// the other's entry.
func TestListJudgesEachLink(t *testing.T) {
	h := home(t)
	src := source(t, h, "api")
	dir := clone(t, h, src, "api")
	full, _, err := linkRepo(t.Context(), "api", Repo{}, rootsTimeout)
	if err != nil {
		t.Fatal(err)
	}
	early := full
	early.Identity.Roots = nil // linked while the clone was shallow
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	clone(t, h, src, "api")
	vs := views(t.Context(), []Project{{Repos: []Repo{full}}, {Repos: []Repo{early}}, {}})
	if vs[0].Repos[0].State != RepoOK || vs[1].Repos[0].State != RepoUnconfirmed {
		t.Errorf("%+v", vs)
	}
}

// A listing nobody waits for asks git nothing and leaves no marker in a fresh clone.
func TestListStopsWithItsCaller(t *testing.T) {
	h := home(t)
	dir := clone(t, h, source(t, h, "api"), "api")
	log := h + "/calls"
	swapGit(t, h, `echo "$*" >> "`+log+`"`)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	views(ctx, []Project{{Repos: []Repo{{Folder: "api", WorkingCopyID: "wc_other", Identity: Identity{VCS: vcsGit}}}}})
	if b, err := os.ReadFile(log); err == nil {
		t.Errorf("git was asked:\n%s", b)
	}
	before, _ := os.ReadDir(dir + "/.git")
	gitx.WorkingCopyID(dir) // writes the marker where there is none
	if after, _ := os.ReadDir(dir + "/.git"); len(after) == len(before) {
		t.Error("the listing left a marker")
	}
}

// Slow histories in front must not cost a fast repository what it is recognised by later.
func TestSlowRepositoriesLeaveTimeForTheOthers(t *testing.T) {
	h := home(t)
	src := source(t, h, "api")
	var refs []RepoRef
	for _, f := range []string{"s1", "s2", "s3", "s4", "fast"} {
		clone(t, h, src, f)
		refs = append(refs, RepoRef{Folder: f})
	}
	// Every history is walked once at a normal pace, and is then forgotten.
	p := mustCreate(t, Draft{Name: "p", Repos: refs})
	clear(rootsCache.m)
	swapGit(t, h, `case "$PWD $*" in */repos/s[1-4]*rev-list*) exec sleep 30;; esac`)
	old := rootsTimeout
	rootsTimeout = 3 * time.Second
	t.Cleanup(func() { rootsTimeout = old })

	fresh, err := Create(t.Context(), Draft{Name: "q", Repos: refs})
	if err != nil {
		t.Fatal(err)
	}
	if len(fresh.Repos[0].Identity.Roots) != 0 || len(fresh.Repos[4].Identity.Roots) != 1 {
		t.Errorf("roots: slow %v, fast %v", fresh.Repos[0].Identity.Roots, fresh.Repos[4].Identity.Roots)
	}
	// The history of the linked clone may have changed in place, so without reading it neither
	// what was known nor nothing is right to save.
	refs[0].Relink = true
	var re *RepoError
	if _, err := Update(t.Context(), p.ID, p.Revision, Draft{Name: "p", Repos: refs}); !errors.As(err, &re) || re.Reason != ReasonNoAnswer {
		t.Errorf("linking the same clone again: %v", err)
	}
	if now, err := Get(p.ID); err != nil || len(now.Repos[0].Identity.Roots) != 1 {
		t.Errorf("the stored link: %+v %v", now.Repos, err)
	}
}

// One history that needs more than an equal part of the time gets what the others leave.
func TestSlowHistoryGetsTheTimeLeft(t *testing.T) {
	h := home(t)
	src := source(t, h, "api")
	var refs []RepoRef
	for i := range 8 {
		f := "r" + strconv.Itoa(i)
		clone(t, h, src, f)
		refs = append(refs, RepoRef{Folder: f})
	}
	swapGit(t, h, `case "$PWD $*" in */repos/r0*rev-list*) sleep 4;; esac`)
	old := rootsTimeout
	rootsTimeout = 7 * time.Second // an equal part is 3.5 s
	t.Cleanup(func() { rootsTimeout = old })
	p := mustCreate(t, Draft{Name: "p", Repos: refs})
	for _, r := range p.Repos {
		if len(r.Identity.Roots) != 1 {
			t.Errorf("%s: %v", r.Folder, r.Identity.Roots)
		}
	}
}

// A write whose turn comes after its caller was told it failed is not made.
func TestLateWriteIsNotMade(t *testing.T) {
	home(t)
	p := mustCreate(t, Draft{Name: "p"})
	unlock, err := fstore.Lock(storePath() + ".lock")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- Delete(ctx, p.ID, p.Revision) }()
	select {
	case err := <-done: // while the lock is still held
		if !errors.Is(err, ErrBusy) {
			t.Errorf("a late delete: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("the delete waits for the lock past its deadline")
	}
	unlock()
	if ps, err := List(); err != nil || len(ps) != 1 {
		t.Errorf("after a late delete: %v %v", ps, err)
	}
}

// A second wave of slow histories still links by the marker, within the time of one request.
func TestDeadlineOfTheCallerLeavesTimeToLink(t *testing.T) {
	h := home(t)
	clone(t, h, source(t, h, "api"), "api")
	swapGit(t, h, `case "$*" in *rev-list*) exec sleep 30;; esac`)
	ctx, cancel := context.WithTimeout(t.Context(), lookTimeout-rootsTimeout)
	defer cancel()
	if r, _, err := linkRepo(ctx, "api", Repo{}, rootsTimeout); err != nil || r.WorkingCopyID == "" {
		t.Errorf("%+v %v", r, err)
	}
}
