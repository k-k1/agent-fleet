package opencode

import (
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// Only a Terminal slot attached to the shared serve keeps its turn when its pane goes; a
// standalone pane and a Managed slot do not.
func TestRunsWithoutPaneIsTheSharedTerminalSlot(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	shared := session.Meta{Name: "oc1", Dir: home, Kind: session.KindOpencode}
	standalone := session.Meta{Name: "oc2", Dir: home, Kind: session.KindOpencode}
	managed := session.Meta{Name: "oc3", Dir: home, Kind: session.KindOpencode, Driver: session.DriverManaged}
	markSlotMode(session.UUID(home, shared.Name), modeShared)
	markSlotMode(session.UUID(home, standalone.Name), modeStandalone)
	markSlotMode(session.UUID(home, managed.Name), modeShared)
	for _, c := range []struct {
		m    session.Meta
		want bool
	}{{shared, true}, {standalone, false}, {managed, false}} {
		if got := (agentImpl{}).RunsWithoutPane(c.m); got != c.want {
			t.Errorf("%s: RunsWithoutPane = %v, want %v", c.m.Name, got, c.want)
		}
	}
}
