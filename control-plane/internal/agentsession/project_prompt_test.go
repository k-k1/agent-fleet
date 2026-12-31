package agentsession

import (
	"encoding/json"
	"testing"
)

// The Console reads the row the Control Plane encodes again, so a field missing here never arrives.
func TestProjectPromptIsRelayedWhole(t *testing.T) {
	for _, row := range []string{
		`{"id":"pp_1","waiting":true,"replaces":""}`,
		`{"id":"pp_1","replaces":"s1","mayHaveArrived":true}`,
		`{"id":"pp_1"}`,
	} {
		var s Session
		if err := json.Unmarshal([]byte(`{"projectPrompt":`+row+`}`), &s); err != nil {
			t.Fatal(err)
		}
		if got, err := json.Marshal(s.ProjectPrompt); err != nil || string(got) != row {
			t.Errorf("relayed %s, %v, want %s", got, err, row)
		}
	}
}
