package chatx

import (
	"testing"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// A catalog in which agy has retired the default's whole family, as 1.5.21 did with Gemini 3.8
// Flash (#5655): neither the pinned name nor a newer row of its family is listed.
var agyCatalogFamilyGone = []string{"gemini-9-carbon-medium", "gemini-9-neon-medium", "gemini-9-neon-low", "gemini-9-neon-high"}

// The chat default lands on the cheapest priced row at its own effort, not on agy's default,
// and not on a cheaper row of another effort (a label's pick, not a conversation's).
func TestAgyChatDefaultMovesToTheCheapestAtItsEffort(t *testing.T) {
	useCatalogs(t, nil, agyCatalogFamilyGone, nil, map[string]float64{
		"agy/gemini-9-carbon-medium": 2.0, "agy/gemini-9-neon-medium": 1.0,
		"agy/gemini-9-neon-low": 0.5, "agy/gemini-9-neon-high": 1.0,
	})
	if got := recommendedAssistantModel(session.KindAgy); got != "gemini-9-neon-medium" {
		t.Fatalf("agy chat = %q, want the cheapest medium row", got)
	}
}

// Without prices nothing says which row is cheap, so the CLI default stays, as before.
func TestAgyChatDefaultWithoutPricesIsTheCLIDefault(t *testing.T) {
	useCatalogs(t, nil, agyCatalogFamilyGone, nil, map[string]float64{})
	if got := recommendedAssistantModel(session.KindAgy); got != "" {
		t.Fatalf("agy chat without prices = %q, want \"\"", got)
	}
}

// A hidden row is never the fallback, however cheap.
func TestAgyChatDefaultSkipsHiddenRows(t *testing.T) {
	useCatalogs(t, nil, agyCatalogFamilyGone, nil, map[string]float64{
		"agy/gemini-9-carbon-medium": 2.0, "agy/gemini-9-neon-medium": 1.0,
	})
	v := visibility{explicit: true, hidden: []string{"gemini-9-neon-medium"}}
	if got := recommendedAssistantModelV(v, session.KindAgy); got != "gemini-9-carbon-medium" {
		t.Fatalf("agy chat with the cheapest hidden = %q, want the next medium row", got)
	}
}

// The default itself still wins while it is listed, and an unreadable catalog keeps the id.
func TestAgyChatDefaultKeepsAListedPin(t *testing.T) {
	useCatalogs(t, nil, append([]string{defaultAgyChatModel}, agyCatalogFamilyGone...), nil, map[string]float64{
		"agy/gemini-9-neon-medium": 0.1,
	})
	if got := recommendedAssistantModel(session.KindAgy); got != defaultAgyChatModel {
		t.Fatalf("agy chat = %q, want the listed default", got)
	}
	useCatalogs(t, nil, nil, nil, nil)
	if got := recommendedAssistantModel(session.KindAgy); got != defaultAgyChatModel {
		t.Fatalf("agy chat with no catalog = %q, want the default name", got)
	}
}

// A two-column row whose id names no effort is judged by its display name.
func TestAgyChatDefaultReadsTheEffortFromTheLabel(t *testing.T) {
	useCatalogs(t, nil, nil, nil, map[string]float64{"agy/gemini-9-neon": 1.0, "agy/gemini-9-carbon": 0.5})
	agyModels = func() []agents.ModelChoice {
		return []agents.ModelChoice{
			{ID: "gemini-9-neon", Label: "Gemini 9 Neon (Medium)"},
			{ID: "gemini-9-carbon", Label: "Gemini 9 Carbon (Low)"},
		}
	}
	if got := recommendedAssistantModel(session.KindAgy); got != "gemini-9-neon" {
		t.Fatalf("agy chat = %q, want the medium row named by its label", got)
	}
}

// The image driver's fallback: the cheapest priced row, never the chat pin, and never a row
// "Models to exclude" removed.
func TestCheapestAgyModel(t *testing.T) {
	list := []agents.ModelChoice{
		{ID: "gemini-9-neon-medium", Label: "Gemini 9 Neon (Medium)"},
		{ID: "gemini-9-neon-low", Label: "Gemini 9 Neon (Low)"},
	}
	useCatalogs(t, nil, nil, nil, map[string]float64{})
	if got := CheapestAgyModel(list); got != "" {
		t.Fatalf("no prices: %q, want \"\" (agy's own default, not the chat pin)", got)
	}
	useCatalogs(t, nil, nil, nil, map[string]float64{"agy/gemini-9-neon-medium": 1.0, "agy/gemini-9-neon-low": 1.0})
	if got := CheapestAgyModel(list); got != "gemini-9-neon-low" {
		t.Fatalf("tie: %q, want the low effort", got)
	}
}

// One recommendation reads the catalog once: a stale cache whose refresh times out would
// otherwise cost two 15 s CLI spawns.
func TestAgyChatDefaultReadsTheCatalogOnce(t *testing.T) {
	useCatalogs(t, nil, agyCatalogFamilyGone, nil, map[string]float64{"agy/gemini-9-neon-medium": 1.0})
	inner, reads := agyModels, 0
	agyModels = func() []agents.ModelChoice { reads++; return inner() }
	if got := recommendedAssistantModel(session.KindAgy); got != "gemini-9-neon-medium" || reads != 1 {
		t.Fatalf("agy chat = %q after %d catalog reads, want gemini-9-neon-medium after 1", got, reads)
	}
}

// agy 1.6.1 lists labels without the generation ("Gemini Hydrogen (Medium)") while the ids keep
// it. The pin is an id, so it still resolves to its own row instead of falling through to the
// cheapest-row fallback or the CLI default.
func TestAgyChatDefaultResolvesAgainstGenerationlessLabels(t *testing.T) {
	useCatalogs(t, nil, nil, nil, map[string]float64{"agy/gemini-4-carbon-medium": 0.01})
	agyModels = func() []agents.ModelChoice {
		return []agents.ModelChoice{
			{ID: "gemini-4-carbon-medium", Label: "Gemini Carbon (Medium)"},
			{ID: "gemini-4-hydrogen-high", Label: "Gemini Hydrogen (High)"},
			{ID: "gemini-4-hydrogen-medium", Label: "Gemini Hydrogen (Medium)"},
			{ID: "gemini-4-hydrogen-low", Label: "Gemini Hydrogen (Low)"},
		}
	}
	if got := recommendedAssistantModel(session.KindAgy); got != "gemini-4-hydrogen-medium" {
		t.Fatalf("agy chat = %q, want the pinned Hydrogen Medium row", got)
	}
	// A later generation of the same family is followed through the id.
	agyModels = func() []agents.ModelChoice {
		return []agents.ModelChoice{{ID: "gemini-5-hydrogen-medium", Label: "Gemini Hydrogen (Medium)"}}
	}
	if got := recommendedAssistantModel(session.KindAgy); got != "gemini-5-hydrogen-medium" {
		t.Fatalf("agy chat after a generation bump = %q", got)
	}
}

// The one-shot recommendation shares the pin: with no prices it still lands on the pinned row of
// a generation-less catalog rather than the CLI default.
func TestAgyOneShotDefaultResolvesAgainstGenerationlessLabels(t *testing.T) {
	useCatalogs(t, nil, nil, nil, map[string]float64{})
	agyModels = func() []agents.ModelChoice {
		return []agents.ModelChoice{
			{ID: "gemini-4-carbon-medium", Label: "Gemini Carbon (Medium)"},
			{ID: "gemini-4-hydrogen-medium", Label: "Gemini Hydrogen (Medium)"},
			{ID: "gemini-4-hydrogen-low", Label: "Gemini Hydrogen (Low)"},
		}
	}
	if got := recommendedUtilityModel(session.KindAgy); got != "gemini-4-hydrogen-medium" {
		t.Fatalf("agy one-shot = %q, want the pinned Hydrogen Medium row", got)
	}
}
