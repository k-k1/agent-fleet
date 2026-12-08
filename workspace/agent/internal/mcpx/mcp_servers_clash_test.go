package mcpx

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// GET /mcp-servers puts `clashes` on the builtin row whose name a CLI's own config holds, and
// on no other row: a registered server takes its name over.
func TestServersGetCarriesClashes(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("AF_SECRET_KEY", "")
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(home, "claude-cfg"))
	t.Setenv("CODEX_HOME", filepath.Join(home, "codex-home"))
	t.Setenv("COPILOT_HOME", filepath.Join(home, "copilot-home"))
	if err := secrets.Update(func(d *secrets.Data) error {
		d.AWS = &secrets.AWSConn{AWSProfileRef: secrets.AWSProfileRef{Profile: "ops"}}
		d.MCP = []mcpreg.ServerDef{{ID: "mcp-1", Name: "wiki", Origin: mcpreg.OriginUser,
			Transport: mcpreg.TransportStdio, Command: "wiki", Enabled: true,
			Targets: mcpreg.Targets{Session: true}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "claude-cfg", ".claude.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"mcpServers":{"aws":{"command":"mine"},"wiki":{"command":"mine"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	HandleServersGet(w, httptest.NewRequest(http.MethodGet, "/mcp-servers", nil))
	var body struct {
		Servers []map[string]json.RawMessage `json:"servers"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != 200 {
		t.Fatalf("%d %v", w.Code, err)
	}
	var seen []string
	for _, row := range body.Servers {
		var name string
		_ = json.Unmarshal(row["name"], &name)
		seen = append(seen, name)
		got, ok := row["clashes"]
		if name == "aws" {
			if string(got) != `["claude"]` {
				t.Errorf("aws clashes = %s", got)
			}
		} else if ok {
			t.Errorf("%s has clashes = %s", name, got)
		}
	}
	if !slices.Contains(seen, "aws") || !slices.Contains(seen, "wiki") {
		t.Fatalf("rows = %v", seen)
	}
}
