package sessionx

import (
	"errors"
	"strings"
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

type afMissingSend struct {
	to, text string
	origin   agents.Origin
}

func stageAFMissing(t *testing.T, alive map[string]bool, fail error) *[]afMissingSend {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("AF_SESSIONS_DIR", t.TempDir())
	var sent []afMissingSend
	oi, oa := afMissingInject, afMissingAlive
	afMissingInject = func(name, prompt string, origin agents.Origin) error {
		if fail != nil {
			return fail
		}
		sent = append(sent, afMissingSend{name, prompt, origin})
		return nil
	}
	afMissingAlive = func(m session.Meta) bool { return alive[m.Name] }
	t.Cleanup(func() { afMissingInject, afMissingAlive = oi, oa })
	return &sent
}

func writeAFMissingMeta(name, parent string) {
	m := session.Meta{Name: name, Kind: session.KindCodex, Driver: session.DriverManaged, Dir: "/tmp", OriginSession: parent}
	if parent != "" {
		m.Origin = session.OriginSession
	}
	session.WriteMeta(m)
}

// The driver's report must reach sessionx: without the seam filled, a failure is a log line only.
func TestAFServerFailedSeamIsWired(t *testing.T) {
	if codex.AFServerFailed == nil {
		t.Fatal("codex.AFServerFailed is nil: a codex thread that loses its af server stays silent (#5803)")
	}
}

// A child started with create_session tells both: itself, so its model stops reaching for the
// tools, and the parent, which is the one waiting for a report that cannot come.
func TestAFMissingTellsTheSessionAndItsParent(t *testing.T) {
	sent := stageAFMissing(t, map[string]bool{"parent01": true, "child01": true}, nil)
	writeAFMissingMeta("parent01", "")
	writeAFMissingMeta("child01", "parent01")

	tellAFServerMissing("child01", "af_0123abcd", "MCP client for `af_0123abcd` timed out\nafter 30 seconds")

	if len(*sent) != 2 {
		t.Fatalf("sends = %+v, want one to the child and one to its parent", *sent)
	}
	self, parent := (*sent)[0], (*sent)[1]
	if self.to != "child01" || parent.to != "parent01" {
		t.Fatalf("targets = %s, %s; want child01 then parent01", self.to, parent.to)
	}
	for _, s := range *sent {
		if s.origin.Kind != agents.OriginNotice {
			t.Fatalf("origin = %q, want an Agent notice (it is not the user typing)", s.origin.Kind)
		}
		if !strings.HasPrefix(s.text, "[agent-fleet:notice kind=af-mcp-missing reply=none] ") {
			t.Fatalf("notice opens with %q", s.text)
		}
		if !strings.Contains(s.text, "af_0123abcd") || !strings.Contains(s.text, "timed out after 30 seconds") {
			t.Fatalf("notice does not name the server and the reason on one line: %q", s.text)
		}
	}
	if !strings.Contains(parent.text, "get_session_output(child01)") {
		t.Fatalf("parent notice does not say how to read the child: %q", parent.text)
	}
}

// A session nobody started has no parent to tell; a stopped parent is not woken for this.
func TestAFMissingSkipsAMissingOrStoppedParent(t *testing.T) {
	sent := stageAFMissing(t, map[string]bool{"solo01": true, "child02": true}, nil)
	writeAFMissingMeta("solo01", "")
	writeAFMissingMeta("parent02", "")
	writeAFMissingMeta("child02", "parent02")

	tellAFServerMissing("solo01", "af_0123abcd", "x")
	tellAFServerMissing("child02", "af_0123abcd", "x")

	var to []string
	for _, s := range *sent {
		to = append(to, s.to)
	}
	if strings.Join(to, ",") != "solo01,child02" {
		t.Fatalf("told %v, want only the two live sessions themselves", to)
	}
}

// Delivery is best effort: a refusal is logged, and the parent is still told.
func TestAFMissingSurvivesARefusedSend(t *testing.T) {
	stageAFMissing(t, map[string]bool{"parent03": true, "child03": true}, errors.New("question pending"))
	writeAFMissingMeta("parent03", "")
	writeAFMissingMeta("child03", "parent03")
	tellAFServerMissing("child03", "af_0123abcd", "x") // must not panic or block
}
