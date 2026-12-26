package agentkinds

import (
	"regexp"
	"strings"
)

// InjectKind defaults a blank agent kind to claude.
func InjectKind(kind string) string {
	if strings.TrimSpace(kind) == "" {
		return "claude"
	}
	return kind
}

// managedDefaultKinds are the kinds a scheduled launch asks the managed driver for, derived
// from the kind catalog snapshot. lcpp and muse (managed-only) are in it: the Agent defaults
// them to managed anyway, so naming it changes nothing there. An older Agent that does not
// register them folds the kind to claude: an empty driver would have launched a claude TUI,
// managed is refused (driver_unsupported) — a refusal is the right answer to a kind it cannot run.
var managedDefaultKinds = ManagedDefaultKinds()

// InjectDriver mirrors the Agent-side rule: managed-driver kinds run paneless. The match is
// exact, so an alternate spelling gets no driver (the Agent falls it back to claude).
func InjectDriver(kind string) string {
	if managedDefaultKinds[kind] {
		return "managed"
	}
	return ""
}

// MaxLaunchBudgetUSD is the most a launch may be allowed to spend.
const MaxLaunchBudgetUSD = 10000

var (
	// LaunchModelRe is what a launch may name as its model.
	// A model id is a short token (claude-opus-4-7, gpt-5.2, bedrock-style ids with : and /).
	// Spaces and parentheses are for agy's older CLI, whose id is its display name
	// ("Gemini 3.5 Flash (Medium)", workspace/agent/internal/agents/agy/models.go); it may not
	// end in a space. console/src/features/repos/tenantLaunchDefaults.ts holds the same pattern.
	LaunchModelRe = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9._:/@#\[\]() -]{0,98}[A-Za-z0-9._:/@#\[\]()-])?$`)
	launchToken   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/@+-]{0,127}$`)
)

// ValidLaunchToken reports whether s can be a kind, model or effort of a launch; "" names none.
func ValidLaunchToken(s string) bool { return s == "" || launchToken.MatchString(s) }
