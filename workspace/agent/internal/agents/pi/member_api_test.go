package pi

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
)

func TestMemberAPIUsesOnlySelectedCredential(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	base := []string{
		"PATH=/usr/bin:/bin", "HOME=/dummy", "LC_ALL=C.UTF-8",
		"HTTP_PROXY=http://proxy.invalid:8080", "HTTPS_PROXY=http://proxy.invalid:8080", "NO_PROXY=localhost,127.0.0.1",
		"http_proxy=http://proxy.invalid:8080", "https_proxy=http://proxy.invalid:8080", "no_proxy=localhost,127.0.0.1",
		"PI_CODING_AGENT_DIR=/other-agent", "OPENAI_API_KEY=other-openai",
		"GEMINI_API_KEY=other-google", "GOOGLE_API_KEY=other-google",
		"OPENAI_BASE_URL=https://other.invalid", "GOOGLE_APPLICATION_CREDENTIALS=/other-creds",
		"AWS_CONTAINER_CREDENTIALS_RELATIVE_URI=/other-creds",
		"AF_ROUTE_ISSUE_TOKEN=other-token", "AF_ENGINE_ISSUE_TOKEN=other-token",
		"AF_SESSION_NAME=other-owner", "AF_WORK_DIR=/other-work",
	}
	for _, tt := range []struct {
		route memberAPIRoute
		env   string
	}{{openAIAPI, "OPENAI_API_KEY"}, {geminiAPI, "GEMINI_API_KEY"}} {
		t.Run(string(tt.route), func(t *testing.T) {
			const name = "pi-api-fixture"
			key := memberAPIKey{Route: tt.route, Key: "selected-fixture"}
			got := key.env(base, name)
			want := []string{
				"PATH=/usr/bin:/bin", "HOME=/dummy", "LC_ALL=C.UTF-8",
				"HTTP_PROXY=http://proxy.invalid:8080", "HTTPS_PROXY=http://proxy.invalid:8080", "NO_PROXY=localhost,127.0.0.1",
				"http_proxy=http://proxy.invalid:8080", "https_proxy=http://proxy.invalid:8080", "no_proxy=localhost,127.0.0.1",
				tt.env + "=selected-fixture", "AF_SESSION_NAME=" + name,
				"AF_WORK_DIR=" + agents.SessionWorkDir(name),
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("unexpected environment for %s fixture: %q", tt.route, got)
			}
		})
	}
}

func TestMemberAPIRejectsMismatchBeforeLaunch(t *testing.T) {
	config := runtimeTestConfig(t, "echo started > unexpected-start")
	key := memberAPIKey{Route: geminiAPI, Key: "selected-fixture"}
	config.MemberAPI = &key
	for _, tt := range []struct {
		route memberAPIRoute
		model string
		key   string
	}{
		{geminiAPI, "google/gemini-4-hydrogen", ""},
		{geminiAPI, "openai/gpt-6-luna", "selected-fixture"},
		{geminiAPI, "google/", "selected-fixture"},
		{openAIAPI, "openai/gpt-6-luna", "key\nother"},
		{"", "google/gemini-4-hydrogen", "selected-fixture"},
	} {
		key.Route, key.Key, config.Model = tt.route, tt.key, tt.model
		child, err := startRuntime(t.Context(), config, nil)
		if err == nil || child != nil {
			t.Errorf("accepted invalid route or credential for %s %s", tt.route, tt.model)
		}
	}
	entries, err := os.ReadDir(config.AgentDir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "pi-fixture" {
		t.Fatalf("rejected launch left files in the private directory: %v, %v", entries, err)
	}
}

func TestMemberAPIResumeRequiresOriginalKey(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, tt := range []struct {
		route memberAPIRoute
		model string
	}{
		{openAIAPI, "openai/gpt-6-luna"},
		{geminiAPI, "google/gemini-4-hydrogen"},
	} {
		t.Run(string(tt.route), func(t *testing.T) {
			const fixture = "member-fixture"
			key := memberAPIKey{Route: tt.route, Key: fixture}
			saved, err := key.bind(tt.model, false)
			if err != nil || saved.Route != string(tt.route) ||
				saved.Connection == "" || strings.Contains(saved.Connection, fixture) {
				t.Fatalf("launch binding is invalid: %+v, %v", saved, err)
			}
			if _, err := key.bind(tt.model, true); err == nil {
				t.Fatal("resume accepted an unbound key")
			}
			key.BoundConnection = saved.Connection
			if got, err := key.bind(tt.model, true); err != nil || got != saved {
				t.Fatalf("resume on the original key = %+v, %v", got, err)
			}
			key.Key = "replacement-fixture"
			if _, err := key.bind(tt.model, true); err == nil {
				t.Fatal("resume accepted a replacement key")
			}
		})
	}
}

func TestMemberAPIRuntimeRejectsReplacedKeyBeforeSpawn(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	config := runtimeTestConfig(t, "echo started > unexpected-start")
	config.Model = "google/gemini-4-hydrogen"
	config.MemberAPI = &memberAPIKey{Route: geminiAPI, Key: "original-fixture"}
	saved, err := config.MemberAPI.bind(config.Model, false)
	if err != nil {
		t.Fatal(err)
	}
	config.Resume = &conversation{ID: "previous", File: "previous.jsonl"}
	if err := os.WriteFile(filepath.Join(config.SessionDir, config.Resume.File), nil, 0600); err != nil {
		t.Fatal(err)
	}
	config.MemberAPI.BoundConnection = saved.Connection
	config.MemberAPI.Key = "replacement-fixture"
	child, err := startRuntime(t.Context(), config, nil)
	if child != nil || err == nil || !strings.Contains(err.Error(), "connection changed") {
		t.Fatalf("startup with a replacement key = %v, %v", child, err)
	}
	if _, err := os.Stat(filepath.Join(config.Dir, "unexpected-start")); !os.IsNotExist(err) {
		t.Fatalf("pi was started with a replacement key: %v", err)
	}
}
