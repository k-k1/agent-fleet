package claude

import (
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"
)

const (
	acctUUID = "0f2d9b1e-6a3c-4c1a-9a47-5d3f6b8e2c10"
	devID    = "3b1f5a7c9d2e4f60718293a4b5c6d7e8f9011223344556677889900aabbccdde"
)

func writeClaudeJSON(t *testing.T, root map[string]any) {
	t.Helper()
	b, err := json.Marshal(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(claudeJSONPath(), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func readClaudeJSON(t *testing.T) map[string]any {
	t.Helper()
	b, err := os.ReadFile(claudeJSONPath())
	if err != nil {
		t.Fatal(err)
	}
	root := map[string]any{}
	if err := json.Unmarshal(b, &root); err != nil {
		t.Fatal(err)
	}
	return root
}

func askedOf(root map[string]any) []any {
	l, _ := root[lowerAutoWindowAskedKey].([]any)
	return l
}

// A member config that has signed in but never saw the picker is the one that stalls an unattended
// first prompt: the launch must leave both identities the CLI could key the picker by on its list.
func TestEnsureFolderTrustedSeedsAutocompactPickerAnswer(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	writeClaudeJSON(t, map[string]any{
		"oauthAccount": map[string]any{"accountUuid": acctUUID, "emailAddress": "member@example.com"},
		"userID":       devID,
	})

	ensureFolderTrusted(t.TempDir())

	got := askedOf(readClaudeJSON(t))
	if want := []any{acctUUID, devID}; !reflect.DeepEqual(got, want) {
		t.Fatalf("%s = %v, want %v", lowerAutoWindowAskedKey, got, want)
	}
}

// A config the CLI already answered keeps its list byte for byte in meaning: no duplicate, no
// reorder, nothing dropped, and a second launch is a no-op.
func TestEnsureFolderTrustedKeepsAnsweredAutocompactList(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	prior := []any{"someone-else-1234", acctUUID, devID, "later-entry-5678"}
	writeClaudeJSON(t, map[string]any{
		"oauthAccount":          map[string]any{"accountUuid": acctUUID},
		"userID":                devID,
		lowerAutoWindowAskedKey: prior,
		"lowerAutoWindowToldTo": []any{acctUUID},
	})
	dir := t.TempDir()

	ensureFolderTrusted(dir)
	ensureFolderTrusted(dir)

	root := readClaudeJSON(t)
	if got := askedOf(root); !reflect.DeepEqual(got, prior) {
		t.Fatalf("%s = %v, want it untouched: %v", lowerAutoWindowAskedKey, got, prior)
	}
	if got, _ := root["lowerAutoWindowToldTo"].([]any); !reflect.DeepEqual(got, []any{acctUUID}) {
		t.Fatalf("lowerAutoWindowToldTo = %v, want it untouched", got)
	}
}

// Other members' entries (a shared config dir, an earlier account) survive; only the missing
// identity is appended.
func TestEnsureFolderTrustedAppendsToExistingAutocompactList(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	writeClaudeJSON(t, map[string]any{
		"oauthAccount":          map[string]any{"accountUuid": acctUUID},
		lowerAutoWindowAskedKey: []any{"earlier-account-uuid"},
	})

	ensureFolderTrusted(t.TempDir())

	if got, want := askedOf(readClaudeJSON(t)), []any{"earlier-account-uuid", acctUUID}; !reflect.DeepEqual(got, want) {
		t.Fatalf("%s = %v, want %v", lowerAutoWindowAskedKey, got, want)
	}
}

// Nothing to key the picker by yet (never signed in or started): no key is invented, and an id of
// a shape the CLI would replace is not listed.
func TestMarkAutocompactPickerAnsweredNeedsAnIdentity(t *testing.T) {
	for name, root := range map[string]map[string]any{
		"empty":         {},
		"no account":    {"oauthAccount": map[string]any{"emailAddress": "member@example.com"}},
		"short account": {"oauthAccount": map[string]any{"accountUuid": "short"}},
		"odd userID":    {"userID": strings.Repeat("Z", 64)},
		"short userID":  {"userID": "abcdef"},
	} {
		t.Run(name, func(t *testing.T) {
			if markAutocompactPickerAnswered(root) {
				t.Fatalf("changed %v", root)
			}
			if _, ok := root[lowerAutoWindowAskedKey]; ok {
				t.Fatalf("%s was created: %v", lowerAutoWindowAskedKey, root)
			}
		})
	}
}
