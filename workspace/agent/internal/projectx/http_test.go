package projectx

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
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
	p := out["project"].(map[string]any)
	id := p["id"].(string)
	repo := p["repos"].([]any)[0].(map[string]any)
	if repo["folder"] != "api" || repo["state"] != "ok" || len(repo) != 2 {
		t.Errorf("the repository is answered as %v", repo)
	}

	status, out = call(t, HandleUpdate, map[string]any{"id": id, "revision": 1, "name": "Checkout 2", "instructions": "", "repos": []any{map[string]any{"folder": "api"}}})
	if status != http.StatusOK || out["project"].(map[string]any)["revision"] != 2.0 {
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
		{"an old revision", HandleUpdate, map[string]any{"id": id, "revision": 1, "name": "x"}, 409, "project_changed"},
		{"an unknown id", HandleUpdate, map[string]any{"id": "prj_0", "revision": 1, "name": "x"}, 404, "project_not_found"},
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

	if status, out := call(t, HandleDelete, map[string]any{"id": id, "revision": 2}); status != 200 || out["deleted"] != id {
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
