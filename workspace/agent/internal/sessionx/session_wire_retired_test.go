package sessionx

import (
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// The row mirrors the retire mark as a bool, for a stopped session as well as a live one: the
// Console's Schedules rail badges a schedule target that an automatic start would refuse
// (session_retired), and without the flag it cannot tell that target from an ordinary stopped one.
func TestWireSessionCarriesRetiredMark(t *testing.T) {
	withTempHome(t)
	m := session.Meta{Name: "ret1", Dir: t.TempDir(), Kind: session.KindClaude}
	if got := wireSession(m, false); got.Retired {
		t.Fatal("retired = true for a session with no retire mark")
	}
	m.RetiredAt = "2026-11-29T10:00:00+09:00"
	for _, alive := range []bool{false, true} {
		if got := wireSession(m, alive); !got.Retired {
			t.Fatalf("retired = false with RetiredAt set (alive=%v)", alive)
		}
	}
}
