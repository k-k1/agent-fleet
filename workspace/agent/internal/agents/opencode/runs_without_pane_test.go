package opencode

import (
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// Every Terminal slot may keep its turn on the shared serve when its pane goes, whatever its mode
// record says (the record is best effort); a Managed slot does not.
func TestRunsWithoutPaneIsTheSharedTerminalSlot(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	shared := session.Meta{Name: "oc1", Dir: home, Kind: session.KindOpencode}
	standalone := session.Meta{Name: "oc2", Dir: home, Kind: session.KindOpencode}
	managed := session.Meta{Name: "oc3", Dir: home, Kind: session.KindOpencode, Driver: session.DriverManaged}
	unknown := session.Meta{Name: "oc4", Dir: home, Kind: session.KindOpencode} // no record
	markSlotMode(session.UUID(home, shared.Name), modeShared)
	markSlotMode(session.UUID(home, standalone.Name), modeStandalone)
	markSlotMode(session.UUID(home, managed.Name), modeShared)
	for _, c := range []struct {
		m    session.Meta
		want bool
	}{{shared, true}, {standalone, true}, {managed, false}, {unknown, true}} {
		if got := (agentImpl{}).RunsWithoutPane(c.m); got != c.want {
			t.Errorf("%s: RunsWithoutPane = %v, want %v", c.m.Name, got, c.want)
		}
	}
}
