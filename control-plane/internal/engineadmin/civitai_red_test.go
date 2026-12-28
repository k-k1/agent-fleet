package engineadmin_test

import (
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/engineadmin"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginerun/enginetest"
)

// The shipped default is that the source does not exist, and the administrator's row only has a
// say where the deployment offers it at all. The list the Console draws its tabs from follows
// the same answer, which is the point of having one.
func TestCivitaiRedGateHasTwoLevels(t *testing.T) {
	st := enginetest.SettingsStore(t)
	for _, tc := range []struct {
		name    string
		offered bool
		row     string
		wantOn  bool
		wantSrc int
	}{
		{"a standard build offers nothing", false, "", false, 2},
		{"an off row cannot switch on what is not offered", false, "on", false, 2},
		{"offered and unchosen is on: the stack already asked", true, "", true, 3},
		{"offered and switched off", true, "off", false, 2},
		{"offered and switched back on", true, "on", true, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.row == "" {
				if err := st.DeleteSetting(t.Context(), engineadmin.CivitaiRedSetting); err != nil {
					t.Fatalf("clear: %v", err)
				}
			} else if err := st.SetSetting(t.Context(), engineadmin.CivitaiRedSetting, tc.row); err != nil {
				t.Fatalf("set: %v", err)
			}
			g := engineadmin.CivitaiRed{Settings: st, Offered: tc.offered}
			if got := g.On(t.Context()); got != tc.wantOn {
				t.Errorf("on = %v, want %v", got, tc.wantOn)
			}
			if got := g.Sources(t.Context()); len(got) != tc.wantSrc {
				t.Errorf("sources = %v, want %d of them", got, tc.wantSrc)
			}
			if got := g.Available(); got != tc.offered {
				t.Errorf("available = %v, want %v", got, tc.offered)
			}
		})
	}
}
