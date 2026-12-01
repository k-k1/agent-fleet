package codex

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func TestPrepareFreshLaunchClearsOnlyCodexUserDefaults(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, "codex"))
	path := codexConfigPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(home, "settings.toml")
	const inline = "features = {\n  memories = false,\n}\n"
	const original = "# Keep\n" + inline + "\"model\" = \"\"\"\nluna\"\"\" # Keep too\nmodel_reasoning_effort = 'high'\ntext = \"\"\"\nmodel = 'inside string'\n\"\"\"\n[profiles.work]\nmodel = 'work'\nmodel_reasoning_effort = 'low'\n"
	const want = "# Keep\n" + inline + " # Keep too\n\ntext = \"\"\"\nmodel = 'inside string'\n\"\"\"\n[profiles.work]\nmodel = 'work'\nmodel_reasoning_effort = 'low'\n"
	if err := os.WriteFile(target, []byte(original), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	previous := RememberLaunchDefaults
	t.Cleanup(func() { RememberLaunchDefaults = previous })
	RememberLaunchDefaults = func() bool { return true }
	if err := prepareFreshLaunch(); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != original {
		t.Fatalf("config with remembering enabled = %q, %v; want original", b, err)
	}
	RememberLaunchDefaults = func() bool { return false }
	if err := prepareFreshLaunch(); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != want {
		t.Fatalf("config = %q, %v; want %q", b, err, want)
	}
	if got, err := os.Readlink(path); err != nil || got != target {
		t.Fatalf("config symlink = %q, %v; want %q", got, err, target)
	}
	if info, err := os.Stat(target); err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("config file mode changed: %v, %v", info, err)
	}
}

func TestClearSavedLaunchDefaultsRejectsMalformedConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.toml")
	const original = "model = 'keep'\n[unterminated\n"
	if err := os.WriteFile(path, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := clearSavedLaunchDefaults(path); err == nil || !strings.Contains(err.Error(), "TOML") {
		t.Fatalf("malformed config error = %v", err)
	}
	if b, err := os.ReadFile(path); err != nil || string(b) != original {
		t.Fatalf("malformed config = %q, %v; want original", b, err)
	}
}

func TestTerminalClearsDefaultsOnlyForFreshLaunch(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	path := codexConfigPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(home, "settings.toml")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	previous := RememberLaunchDefaults
	t.Cleanup(func() { RememberLaunchDefaults = previous })
	RememberLaunchDefaults = func() bool { return false }
	for _, tc := range []struct {
		name     string
		fork     string
		resume   string
		wantKeep bool
	}{
		{name: "fresh"},
		{name: "fork", fork: "fork-thread-id", wantKeep: true},
		{name: "resume", resume: "resume-thread-id", wantKeep: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := session.Meta{Name: tc.name, Dir: t.TempDir(), Kind: session.KindCodex, Model: "chosen-model", Effort: "low", ForkFrom: tc.fork}
			if tc.resume != "" {
				RememberSid(session.UUID(m.Dir, m.Name), tc.resume)
			}
			if err := os.WriteFile(path, []byte("model = 'saved-model'\nmodel_reasoning_effort = 'high'\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			plan, err := (agentImpl{}).BuildLaunch(m, agents.LaunchOpts{})
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(plan.Program, "chosen-model") || !strings.Contains(plan.Program, `model_reasoning_effort="low"`) {
				t.Fatal("launch lost the selected model or effort")
			}
			b, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if keep := strings.Contains(string(b), "saved-model") && strings.Contains(string(b), "'high'"); keep != tc.wantKeep {
				t.Fatalf("config = %q, want saved defaults retained: %v", b, tc.wantKeep)
			}
			if link, err := os.Readlink(path); err != nil || link != target {
				t.Fatalf("Codex config symlink changed: %q, %v", link, err)
			}
		})
	}
}

func TestManagedClearsDefaultsOnlyWhenStartingAThread(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	path := codexConfigPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	previousPref := RememberLaunchDefaults
	t.Cleanup(func() { RememberLaunchDefaults = previousPref })
	RememberLaunchDefaults = func() bool { return false }
	mock, client := newMockCodexServer(t)
	const saved = "model = 'saved-model'\nmodel_reasoning_effort = 'high'\n"
	for _, tc := range []struct {
		name, first, last string
	}{
		{"fresh", "thread/start", "thread/start"},
		{"resume", "thread/resume", "thread/resume"},
		{"fork", "thread/fork", "thread/fork"},
		{"no-rollout", "thread/resume", "thread/start"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := session.Meta{Name: "prefs-" + tc.name, Dir: t.TempDir(), Kind: session.KindCodex}
			t.Cleanup(func() {
				handlesMu.Lock()
				delete(handles, m.Name)
				handlesMu.Unlock()
			})
			switch tc.first {
			case "thread/resume":
				RememberSid(session.UUID(m.Dir, m.Name), "prior-thread-id")
			case "thread/fork":
				m.ForkFrom = "parent-thread-id"
			}
			if err := os.WriteFile(path, []byte(saved), 0o600); err != nil {
				t.Fatal(err)
			}
			requests := make(chan string, 2)
			mock.mu.Lock()
			mock.threadRPC = func(method string) (map[string]any, string) {
				requests <- method
				b, err := os.ReadFile(path)
				want := saved
				if method == "thread/start" {
					want = "\n\n"
				}
				if err != nil || string(b) != want {
					t.Errorf("config read by %s = %q, %v; want %q", method, b, err, want)
				}
				if tc.name == "no-rollout" && method == "thread/resume" {
					return nil, "no rollout found"
				}
				return map[string]any{"thread": map[string]string{"id": "thread-" + tc.name}}, ""
			}
			mock.mu.Unlock()
			if _, err := (managedDriver{}).resumeThread(m, client, 1); err != nil {
				t.Fatal(err)
			}
			wantRequests := []string{tc.first}
			if tc.last != tc.first {
				wantRequests = append(wantRequests, tc.last)
			}
			for _, want := range wantRequests {
				select {
				case got := <-requests:
					if got != want {
						t.Fatalf("request = %s, want %s", got, want)
					}
				default:
					t.Fatalf("missing request %s", want)
				}
			}
		})
	}
}

func TestLaunchDefaultsReportsOnlyRootUserKeys(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CODEX_HOME", filepath.Join(home, ".codex"))
	previous := RememberLaunchDefaults
	t.Cleanup(func() { RememberLaunchDefaults = previous })
	RememberLaunchDefaults = func() bool { return true }

	get := func() (int, launchDefaultsBody) {
		t.Helper()
		rec := httptest.NewRecorder()
		HandleLaunchDefaultsGet(rec, httptest.NewRequest(http.MethodGet, "/codex/launch-defaults", nil))
		var body launchDefaultsBody
		if rec.Code == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
		}
		return rec.Code, body
	}

	// No config at all: nothing is inherited, and that is an answer, not an error.
	if code, body := get(); code != http.StatusOK || body != (launchDefaultsBody{Remembered: true}) {
		t.Fatalf("missing config = %d %+v", code, body)
	}

	path := codexConfigPath()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	const cfg = "\"model\" = \"\"\"\ngpt-5.6-luna\"\"\"\nmodel_reasoning_effort = 'high'\ntext = \"model = 'inside string'\"\n[profiles.work]\nmodel = 'work'\n"
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, body := get(); code != http.StatusOK || body != (launchDefaultsBody{Model: "gpt-5.6-luna", Effort: "high", Remembered: true}) {
		t.Fatalf("saved defaults = %d %+v", code, body)
	}

	// TOML 1.1's multiline inline table, which Codex accepts, is not mistaken for a broken file.
	if err := os.WriteFile(path, []byte("features = {\n  memories = false,\n}\nmodel = 'gpt-6-luna'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, body := get(); code != http.StatusOK || body.Model != "gpt-6-luna" {
		t.Fatalf("TOML 1.1 config = %d %+v", code, body)
	}

	// A profile's own pin is not the root key a Terminal picker saves.
	if err := os.WriteFile(path, []byte("[profiles.work]\nmodel = 'work'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, body := get(); code != http.StatusOK || body.Model != "" || body.Effort != "" {
		t.Fatalf("profile-only config = %d %+v", code, body)
	}

	// Remembering off is reported beside the values, which still say what the file holds.
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	RememberLaunchDefaults = func() bool { return false }
	if code, body := get(); code != http.StatusOK || body != (launchDefaultsBody{Model: "gpt-5.6-luna", Effort: "high"}) {
		t.Fatalf("remembering off = %d %+v", code, body)
	}

	// An unreadable config is a failure, not "nothing saved": a syntax error, and a repeated key
	// the streaming parser lets through but Codex refuses.
	RememberLaunchDefaults = func() bool { return true }
	for _, bad := range []string{
		"model = 'x'\n[unterminated\n",
		"model = 'a'\nmodel = 'b'\n",
		"model_reasoning_effort = 'low'\n\"model_reasoning_effort\" = 'high'\n",
		"model = 'a'\n[model]\nx = 1\n",
		"model = 'a'\n[features]\nfoo = 1\nfoo = 2\n",
		"model = 1\n",
	} {
		if err := os.WriteFile(path, []byte(bad), 0o600); err != nil {
			t.Fatal(err)
		}
		if code, _ := get(); code != http.StatusInternalServerError {
			t.Fatalf("malformed config %q = %d; want 500", bad, code)
		}
	}
}
