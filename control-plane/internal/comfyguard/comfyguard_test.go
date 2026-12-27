package comfyguard

import (
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// A submission answered with an id another membership already holds does not move ownership.
func TestComfyJobOwnersNeverTakeOver(t *testing.T) {
	o := NewOwners()
	o.addPrompt("M-A", "p1")
	o.addPrompt("M-B", "p1")
	if !o.ownsPrompt("M-A", "p1") || o.ownsPrompt("M-B", "p1") {
		t.Fatal("a later submitter took over an existing prompt id")
	}
}

// The owner maps hold a fixed number of entries however fast they are filled.
func TestComfyJobOwnersAreBounded(t *testing.T) {
	o := NewOwners()
	o.max = 20
	for i := 0; i < 500; i++ {
		id := "p" + strings.Repeat("x", i%7) + string(rune('A'+i%26)) + time.Duration(i).String()
		o.addPrompt("M", id)
		o.addFile("M", "output", "af-x", id)
		if len(o.prompts) > o.max || len(o.files) > o.max {
			t.Fatalf("after %d inserts: %d prompts, %d files, cap %d", i+1, len(o.prompts), len(o.files), o.max)
		}
	}
	o.addPrompt("M", "fresh")
	if !o.ownsPrompt("M", "fresh") {
		t.Error("the newest entry was evicted")
	}
}

// Every node class the Agent's workflow builders can emit is in the allow-list. The Agent is a
// separate Go module, so this scans its sources: both literal ClassType values and the class
// names handed to comfyRequestLatent, which builds a node from its argument.
func TestComfyGraphClassesCoverTheAgentTemplates(t *testing.T) {
	files, err := filepath.Glob("../../../workspace/agent/internal/imagegen/comfy*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no Agent workflow sources found (%v)", err)
	}
	re := regexp.MustCompile(`ClassType:\s*"([A-Za-z0-9_]+)"|"class_type":\s*"([A-Za-z0-9_]+)"|comfyRequestLatent\(.*, "([A-Za-z0-9_]+)"\)`)
	seen := map[string]bool{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			for _, c := range m[1:] {
				if c != "" {
					seen[c] = true
				}
			}
		}
	}
	if len(seen) < 30 || !seen["EmptySD3LatentImage"] || !seen["EmptyFlux2LatentImage"] {
		t.Fatalf("the scan found %d classes and missed the dynamic latent ones: %v", len(seen), seen)
	}
	for c := range seen {
		if !graphClasses[c] {
			t.Errorf("the Agent emits node class %s, which the gateway would refuse", c)
		}
	}
}

// Every route that names a job or a file is open to the membership that made it and to nobody
// else, and a route nobody listed is open to no one.
func TestOnlyTheOwnerMayTouchAJob(t *testing.T) {
	o := NewOwners()
	o.addPrompt("M-A", "p1")
	o.addFile("M-A", "output", scopeOf("M-A"), "a.png")
	view := url.Values{"type": {"output"}, "subfolder": {scopeOf("M-A")}, "filename": {"a.png"}}
	for _, c := range []struct {
		method, path string
		query        url.Values
		body         string
		owner        bool // whether the owner gets through
	}{
		{"GET", "history/p1", nil, "", true},
		{"GET", "view", view, "", true},
		{"POST", "queue", nil, `{"delete":["p1"]}`, true},
		{"POST", "interrupt", nil, `{"prompt_id":"p1"}`, true},
		{"GET", "history", nil, "", false},
		{"POST", "queue", nil, `{"clear":true}`, false},
		{"POST", "interrupt", nil, `{}`, false},
		{"POST", "free", nil, `{}`, false},
		{"GET", "object_info", nil, "", false},
	} {
		if d := Check(o, "M-A", c.method, c.path, "", c.query, "", []byte(c.body)); (d.Err == nil) != c.owner {
			t.Errorf("%s %s %s for the owner: %v, want through = %v", c.method, c.path, c.body, d.Err, c.owner)
		}
		if d := Check(o, "M-B", c.method, c.path, "", c.query, "", []byte(c.body)); d.Err == nil || d.Err.Error() == "" {
			t.Errorf("%s %s %s went through for another membership", c.method, c.path, c.body)
		}
	}
}
