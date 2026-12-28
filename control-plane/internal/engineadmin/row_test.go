package engineadmin_test

// The engine row and the job row, as the panel draws them.

import (
	"encoding/json"
	"testing"

	"github.com/k-k1/agent-fleet/control-plane/internal/engineadmin"
	"github.com/k-k1/agent-fleet/control-plane/internal/engineingest"
	"github.com/k-k1/agent-fleet/control-plane/internal/enginemode"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// The one place the reported state must differ from what ECS says. A real cluster keeps
// reporting "running" for the minute or so after desired hits 0, and a panel that echoed that
// back would be telling the administrator the opposite of the button they just pressed —
// the same class of defect as reporting a setting as reality.
func TestEngineDisplayStateDoesNotContradictTheButton(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ raw, mode, want string }{
		{"running", enginemode.Off, "stopping"},
		{"starting", enginemode.Off, "stopping"},
		{"stopped", enginemode.Off, "stopped"},
		{"running", enginemode.On, "running"},
		{"running", enginemode.OnDemand, "running"},
	} {
		if got := engineadmin.DisplayState(tc.raw, tc.mode); got != tc.want {
			t.Errorf("engineadmin.DisplayState(%q, %q) = %q, want %q", tc.raw, tc.mode, got, tc.want)
		}
	}
}

// The panel builds that registration from a job row, so the job row has to say what the file
// was taken in AS. Both halves are silent failures if guessed: a LoRA registered as a checkpoint
// is a row the engine can be told to start with and cannot load, and a text encoder registered
// with no flag becomes the checkpoint of its own row.
func TestIngestJobRowSaysWhatTheFileWasTakenInAs(t *testing.T) {
	t.Parallel()
	job := store.EngineIngestJob{
		ID: "j1", Role: "image", ModelID: "clip-l", S3Key: "image/text_encoders/clip_l.safetensors",
		State: store.EngineIngestDone,
	}
	spec, _ := json.Marshal(engineingest.Request{Kind: "checkpoint", FileFlag: "--clip_l"})
	job.Spec = string(spec)
	row := engineadmin.IngestJobRow(job)
	if row["kind"] != "checkpoint" || row["file_flag"] != "--clip_l" {
		t.Errorf("row = %v, want the kind and the file's role", row)
	}
	// 🔴 And nothing ELSE of the spec reaches the wire. It carries the licence acceptance and
	// the resolved download URL, neither of which a job list is the place for.
	for _, k := range []string{"spec", "AcceptedBy", "accepted_by", "Resolved", "license"} {
		if _, ok := row[k]; ok {
			t.Errorf("the job row leaked %q: %v", k, row)
		}
	}
	// A job taken in before these fields existed decodes with them empty, and says nothing
	// rather than guessing — the form then opens with one fewer answer filled in.
	job.Spec = `{"Role":"image","ModelID":"clip-l"}`
	if row := engineadmin.IngestJobRow(job); row["kind"] != nil || row["file_flag"] != nil {
		t.Errorf("an old job invented an answer: %v", row)
	}
	job.Spec = "not json at all"
	if row := engineadmin.IngestJobRow(job); row["kind"] != nil || row["file_flag"] != nil {
		t.Errorf("an unreadable spec invented an answer: %v", row)
	}
}
