package usagesvc

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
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

func TestPiUpgradesPositionalUsageWithoutRecounting(t *testing.T) {
	t.Run("saved watermark", func(t *testing.T) { testPiUsageUpgrade(t, true, false) })
	t.Run("append survived before watermark", func(t *testing.T) { testPiUsageUpgrade(t, false, false) })
	t.Run("pruned with saved watermark", func(t *testing.T) { testPiUsageUpgrade(t, true, true) })
	t.Run("pruned with rollup only", func(t *testing.T) { testPiUsageUpgrade(t, false, true) })
}

func testPiUsageUpgrade(t *testing.T, savedWatermark, pruned bool) {
	t.Helper()
	UseIsolatedUsageDir(t)
	m := session.Meta{Name: "pi-upgrade", Dir: t.TempDir(), Kind: session.KindPi, Driver: session.DriverManaged,
		Model: "google/gemini-4-hydrogen"}
	dir := filepath.Join(paths.AgentStateDir(), "pi-sessions", session.UUID(m.Dir, m.Name))
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const manifest = `{"identity":{"id":"conversation","file":"native.jsonl"},"route":{"route":"gemini-api","connection":"fixture"},"model":"google/gemini-4-hydrogen"}`
	const first = `{"type":"session","id":"conversation"}
{"type":"usage","id":"prior","timestamp":"2026-12-21T00:00:00Z","provider":"google","model":"gemini-4-hydrogen","usage":{"input":12,"output":3}}
`
	const later = `{"type":"usage","id":"new","timestamp":"2026-12-21T00:00:01Z","provider":"google","model":"gemini-4-hydrogen","usage":{"input":11,"output":4}}
`
	path := filepath.Join(dir, "native.jsonl")
	if err := os.WriteFile(filepath.Join(dir, "conversation.json"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(first), 0600); err != nil {
		t.Fatal(err)
	}
	legacy := sessionx.UsageTurns(m)
	for i := range legacy {
		legacy[i].UsageKey = ""
	}
	st := readUsageFoldState()
	if n, err := foldSessionUsageWithTurns(m, &st, legacy, false); err != nil || n != 1 {
		t.Fatalf("write the positional ledger: rows=%d, err=%v", n, err)
	}
	if !savedWatermark {
		st = readUsageFoldState()
	}
	if pruned {
		day := daysAgo(1)
		raw := filepath.Join(usagex.RawDir(), usagex.RawDays()[0]+".jsonl")
		closed := filepath.Join(usagex.RawDir(), day+".jsonl")
		if err := os.Rename(raw, closed); err != nil {
			t.Fatal(err)
		}
		ensureUsageRollups()
		if rolled := readUsageRollupState().Folded[usageRefKey(m.Name)]; rolled.Idx != 1 {
			t.Fatalf("old positional charge was not rolled up: %+v", rolled)
		}
		if err := os.Remove(closed); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, []byte(first+later), 0600); err != nil {
		t.Fatal(err)
	}
	for _, want := range []int{1, 0} {
		n, _, err := foldSessionUsageLocked(m, &st, false)
		if err != nil || n != want {
			t.Fatalf("fold after upgrade: rows=%d, want %d, err=%v", n, want, err)
		}
	}
	rows := usagex.ReadRows()
	if pruned {
		migration := st.Sessions[m.Name].PiLegacy
		if migration == nil || !migration.Pending || len(rows) != 1 || rows[0].Key == "" || rows[0].Out != 4 {
			t.Fatalf("pruned history was not held separately from new usage: migration=%+v, ledger=%+v", migration, rows)
		}
		return
	}
	if len(rows) != 2 || rows[0].Key != "" || rows[0].Out != 3 || rows[1].Key == "" || rows[1].Out != 4 {
		t.Fatalf("upgrade rewrote billed usage: %+v", rows)
	}
}
