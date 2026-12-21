package usagesvc

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

func TestPiGeminiUsageWritesBoundLedgerRows(t *testing.T) {
	UseIsolatedUsageDir(t)
	m := session.Meta{
		Name: "pi-ledger-fixture", Dir: t.TempDir(), Kind: session.KindPi, Driver: session.DriverManaged,
		Model: "google/gemini-4-hydrogen",
		Route: &routes.Selection{Route: routes.RouteGeminiAPI, Connection: "replacement-fixture"},
	}
	dir := filepath.Join(paths.AgentStateDir(), "pi-sessions", session.UUID(m.Dir, m.Name))
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const manifest = `{"identity":{"id":"conversation","file":"native.jsonl"},"route":{"route":"gemini-api","connection":"original-fixture"},"model":"google/gemini-4-hydrogen"}`
	const native = `{"type":"session","id":"conversation"}
{"type":"message","id":"user","message":{"role":"user","content":"hello"}}
{"type":"message","id":"reply","timestamp":"2026-12-21T00:00:00Z","message":{"role":"assistant","provider":"google","model":"gemini-4-hydrogen","usage":{"input":12,"output":3,"cacheRead":7,"cost":{"total":0.0001}}}}
{"type":"usage","id":"reply","usage":{"output":900}}
{"type":"message","id":
{"type":"usage","id":"compact","timestamp":"2026-12-21T00:00:01Z","provider":"google","model":"gemini-4-hydrogen","usage":{"input":5,"output":2}}
`
	for name, raw := range map[string]string{"conversation.json": manifest, "native.jsonl": native} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	st := readUsageFoldState()
	for _, want := range []int{2, 0} {
		n, _, err := foldSessionUsageLocked(m, &st, false)
		if err != nil || n != want {
			t.Fatalf("fold wrote %d rows, want %d: %v", n, want, err)
		}
	}
	rows := usagex.ReadRows()
	if len(rows) != 2 {
		t.Fatalf("got %d ledger rows", len(rows))
	}
	for i, row := range rows {
		if row.Kind != session.KindPi || row.Route != routes.RouteGeminiAPI || row.Billing != usagex.BillingMetered ||
			row.Connection != "original-fixture" || row.Measured != usagex.MeasuredExact ||
			row.In != []int{12, 5}[i] || row.Out != []int{3, 2}[i] || row.Key == "" {
			t.Errorf("unattributed or incorrect Pi row: %+v", row)
		}
	}
	// A recovered row can appear ahead of existing usage. Its ID, rather than
	// its position or timestamp, determines whether it was already counted.
	repaired := strings.Replace(native, `{"type":"message","id":`+"\n",
		`{"type":"usage","id":"recovered","provider":"google","model":"gemini-4-hydrogen","usage":{"output":9}}`+"\n", 1)
	if repaired == native {
		t.Fatal("fixture did not restore a row")
	}
	if err := os.WriteFile(filepath.Join(dir, "native.jsonl"), []byte(repaired), 0600); err != nil {
		t.Fatal(err)
	}
	if added, _, err := foldSessionUsageLocked(m, &st, false); err != nil || added != 1 {
		t.Fatalf("repaired fold wrote %d rows: %v", added, err)
	}
	rows = usagex.ReadRows()
	if len(rows) != 3 || rows[2].Out != 9 {
		t.Fatalf("repair repeated usage or lost the recovered row: %+v", rows)
	}
}
