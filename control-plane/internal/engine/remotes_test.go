package engine_test

// Borrowing another deployment's engines: the lifecycle predicates and the declaration (ADR 0079
// decisions 1 and 2).

import (
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/engine"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginedial"
)

// The split itself. `external` answers "nobody starts it" and is the one that produces an
// immediate failure; `notManagedHere` answers "the vessel is somebody else's" and is what almost
// every branch wants. A remote row must answer the second and NOT the first.
func TestEngineLifecyclePredicatesSplit(t *testing.T) {
	for _, c := range []struct {
		lifecycle                        string
		external, remote, notManagedHere bool
	}{
		{"", false, false, false},
		{"external", true, false, true},
		{"remote", false, true, true},
		// Declared, folded, and tolerant of the spelling an operator types — but never inferred.
		{"  REMOTE  ", false, true, true},
		{"External", true, false, true},
		// Anything else is this deployment's own row, which is the safe direction: a typo must not
		// turn into "somebody else runs this" (ADR 0053).
		{"remot", false, false, false},
		{"managed", false, false, false},
	} {
		d := engine.Def{Lifecycle: c.lifecycle}
		if got := d.External(); got != c.external {
			t.Errorf("%q.External() = %v, want %v", c.lifecycle, got, c.external)
		}
		if got := d.Remote(); got != c.remote {
			t.Errorf("%q.remote() = %v, want %v", c.lifecycle, got, c.remote)
		}
		if got := d.NotManagedHere(); got != c.notManagedHere {
			t.Errorf("%q.NotManagedHere() = %v, want %v", c.lifecycle, got, c.notManagedHere)
		}
	}
	// 🔴 The one that matters most, stated on its own because it is the whole reason the predicate
	// was split: a remote row answering external() would inherit ADR 0076 decision 4 and fail
	// every cold start, since EnsureStarted's refusal is the "nobody starts it" answer.
	if (engine.Def{Lifecycle: engine.LifecycleRemote}).External() {
		t.Fatal("a remote row answers external() — it would fail every borrowed cold start")
	}
}

func TestNewEngineRemotesReadsTheDeclaration(t *testing.T) {
	// Nothing declared is the normal case, and it has to stay exactly nil: newEngineRegistry
	// tests `rem != nil` before it starts the poll, and the other call sites lean on nil-safe methods.
	t.Setenv("AF_REMOTE_ENGINE_URL", "")
	t.Setenv("AF_REMOTE_ENGINE_TOKEN", "")
	if engine.NewRemotes(enginedial.Client) != nil {
		t.Fatal("borrowing was configured from an empty environment")
	}
	// Half a declaration is an operator error, not a partial feature: a URL with no credential
	// could only ever be refused 401.
	t.Setenv("AF_REMOTE_ENGINE_URL", "https://af.example.com")
	if engine.NewRemotes(enginedial.Client) != nil {
		t.Fatal("a URL with no token produced a borrowing config")
	}
	t.Setenv("AF_REMOTE_ENGINE_TOKEN", "afei_x.y")
	t.Setenv("AF_REMOTE_ENGINE_KEYS", " image , llm ")
	r := engine.NewRemotes(enginedial.Client)
	if r == nil {
		t.Fatal("a complete declaration produced no borrowing config")
	}
	for key, want := range map[string]bool{"image": true, "llm": true, "LLM": true, "tts": false} {
		if got := r.Wants(key); got != want {
			t.Errorf("wants(%q) = %v, want %v", key, got, want)
		}
	}
	// An empty filter borrows whatever the far fleet offers, which is the answer for an operator
	// who does not want to maintain a second list.
	t.Setenv("AF_REMOTE_ENGINE_KEYS", "")
	if !engine.NewRemotes(enginedial.Client).Wants("anything") {
		t.Error("an empty AF_REMOTE_ENGINE_KEYS did not borrow every role")
	}
}
