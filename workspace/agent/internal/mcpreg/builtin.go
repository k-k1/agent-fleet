package mcpreg

// Builtin ops integrations (docs/log/25 Phase 1), normalized into ServerDef so the
// registry is ONE list instead of "builtin catalog or registered server" branching
// everywhere (ADR0031 decision 6).
//
// They stay code-defined and not editable: each is launched as
// `workspace-agent mcp-run <id>`, a wrapper that injects the user's stored key as
// env at spawn — so the credential never reaches an MCP config file. That indirection
// is the whole point of the builtins and is not something a user-registered stdio
// definition can express.

import (
	"github.com/k-k1/agent-fleet/workspace/agent/internal/browserx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

const (
	BuiltinAF         = "af"
	BuiltinPagerDuty  = "pagerduty"
	BuiltinGrafana    = "grafana"
	BuiltinCloudWatch = "cloudwatch"
	BuiltinAWS        = "aws"
	BuiltinZabbix     = "zabbix"
	BuiltinTeams      = "teams"
)

// builtinSpec is the code half of a builtin: the mcp-run subcommand and the check
// for "has the user connected the credential this needs".
type builtinSpec struct {
	label   string
	runArgs []string
	ready   func(*secrets.Data) bool
	// targets overrides the default (assistant-only) attachment. Zero value means
	// Targets{Assistant: true}.
	targets Targets
}

var builtinSpecs = map[string]builtinSpec{
	// af is Agent Fleet's own server for sessions (docs/log/51 Phase 3 §self-report fast
	// path plus docs/log/53 §53.8 Chromium Attach View). Unlike the other builtins it holds
	// no connection details, so it is always ready, and it points the other way: it attaches
	// to sessions, not to the assistant. It lives here because of ADR0031 decision 6, "the
	// registry is one list" - wiring our own server outside materialize would hide it from
	// the user and leave it out of name-collision arbitration ("af" is held down in
	// reservedNames anyway).
	BuiltinAF: {
		label:   "Agent Fleet",
		runArgs: []string{"mcp-stdio", "--self-report", "--chromium-attach"},
		ready:   func(*secrets.Data) bool { return true },
		targets: Targets{Session: true},
	},
	BuiltinPagerDuty: {
		label:   "PagerDuty",
		runArgs: []string{"mcp-run", "pagerduty"},
		ready:   func(s *secrets.Data) bool { return s.PagerDuty != nil && s.PagerDuty.APIKey != "" },
	},
	BuiltinGrafana: {
		label: "Grafana",
		ready: func(s *secrets.Data) bool {
			return s.Grafana != nil && s.Grafana.URL != "" && s.Grafana.Token != ""
		},
	},
	BuiltinCloudWatch: {
		label: "CloudWatch",
		ready: func(s *secrets.Data) bool { return s.CloudWatch != nil && s.CloudWatch.Profile != "" },
	},
	// aws is the Agent Toolkit for AWS MCP server (docs/log/25 §AWS MCP). Unlike the other
	// builtins it also attaches to interactive sessions: its tools (documentation search,
	// skill retrieval, API calls) are for building on AWS, which is wanted in a session
	// writing code more than in a consultation chat. The dangerous side (the write tools)
	// stays shut behind the connection's Write opt-in.
	BuiltinAWS: {
		label:   "AWS",
		ready:   func(s *secrets.Data) bool { return s.AWS != nil && s.AWS.Profile != "" },
		targets: Targets{Assistant: true, Session: true},
	},
	// zabbix is the read-only Zabbix 5.0 server Agent Fleet serves itself (#6132,
	// internal/zabbixmcp). It attaches to sessions too: the request was for agents in a session
	// to look up problems and metrics while they work, and the server has no write tool to
	// misuse there.
	BuiltinZabbix: {
		label: "Zabbix",
		ready: func(s *secrets.Data) bool {
			return s.Zabbix != nil && s.Zabbix.URL != "" && s.Zabbix.User != "" && s.Zabbix.Password != ""
		},
		targets: Targets{Assistant: true, Session: true},
	},
	// teams reads Microsoft Teams channels as the member (ADR 0154). It holds no credential: the
	// server asks the Agent, which has the grant. A sign-in that has ended keeps the server, so that
	// its tools can say the member has to connect again.
	BuiltinTeams: {
		label:   "Microsoft Teams",
		runArgs: []string{"mcp-run", "teams"},
		ready:   func(s *secrets.Data) bool { return s.Teams != nil },
		targets: Targets{Assistant: true, Session: true},
	},
}

// IsBuiltin reports whether id names a builtin integration, including one connection of a
// tool that has several (`grafana:<conn id>`, see opsConnDefs).
func IsBuiltin(id string) bool {
	if _, ok := builtinSpecs[id]; ok {
		return true
	}
	_, conn, ok := SplitOpsConnID(id)
	return ok && conn != ""
}

// PeerMessagingEnabled reports whether the session-side af server should also advertise
// the session-to-session messaging tools (docs/log/58 / ADR 0041). package main installs it
// at startup (it reads ui-prefs, which lives there); nil means OFF, which is also the
// product default — peer messaging is opt-in.
//
// A hook rather than a constant because the answer is a user setting that can change
// between materializations, and mcpreg must not grow a dependency on the settings layer.
var PeerMessagingEnabled func() bool

func peerMessagingOn() bool { return PeerMessagingEnabled != nil && PeerMessagingEnabled() }

// ImageGenEnabled is the same hook for the image generation tool (ADR 0069 decision 8), and
// off by default for the same reason peer messaging is: it spends the user's ChatGPT plan
// quota from sessions that are not Codex sessions, invisibly.
//
// The run-arg carries the OPT-IN only, never the agent kind. Threading the kind through here
// would make the af server's argv differ per kind, and the ownership ledger (managed.Kinds),
// the drift tests and BuiltinRunArgs(id) — which has no kind to offer — are all written for
// one af definition per boot. "Advertise generate_image to this session or not" is therefore
// decided where the tool list is built, on every tools/list.
var ImageGenEnabled func() bool

func imageGenOn() bool { return ImageGenEnabled != nil && ImageGenEnabled() }

// FleetSpawnEnabled is the same hook for session steering (ADR 0073 decision 3): starting
// sessions and driving the ones you started. It is a separate switch from observation, not a
// widening of it — stage 1's own wording promises the user that observation adds nothing that
// acts, and riding on that flag would withdraw the promise silently.
var FleetSpawnEnabled func() bool

func fleetSpawnOn() bool { return FleetSpawnEnabled != nil && FleetSpawnEnabled() }

// SessionSearchEnabled is the hook for past-session search (ADR 0110 decision 6). Unlike the
// three above it defaults ON in uiprefs; a nil hook still reads as off, so a process that never
// wired it (a test, a tool) does not advertise a tool nobody decided to offer.
var SessionSearchEnabled func() bool

func sessionSearchOn() bool { return SessionSearchEnabled != nil && SessionSearchEnabled() }

// AgentMemoryEnabled is the hook for the AF memory tools (ADR 0108). Off by default in uiprefs,
// and a nil hook reads as off too.
var AgentMemoryEnabled func() bool

func agentMemoryOn() bool { return AgentMemoryEnabled != nil && AgentMemoryEnabled() }

// BrowserUnavailableFlag tells `mcp-stdio` that this workspace has no browser features, and
// which runtime withholds them. The server then leaves the Chromium tools out of tools/list
// and answers a call to one with browser_unavailable (#1614).
//
// Argv rather than the server reading browserx.UnavailableEnv itself: the env does not reach
// every host's MCP children. codex starts them default-deny (builtinEnvVars), and cursor, kiro
// and copilot are handed an explicit env map, while the argv is written verbatim into every
// kind's config. The Agent's env is fixed for its lifetime, so the flag is too.
const BrowserUnavailableFlag = "--browser-unavailable"

// BrowserUnavailable is the Agent's own answer, the one its browser routes refuse on. A
// variable so tests, here and in the packages that launch the assistant's server, can
// substitute it without touching the process env.
var BrowserUnavailable = browserx.Unavailable

// BrowserUnavailableArgs is the argv tail that carries BrowserUnavailableFlag, or nil when the
// workspace has browser features. Every launcher of `mcp-stdio` appends it, the assistant's
// as well as the sessions' af server.
func BrowserUnavailableArgs() []string {
	if id := BrowserUnavailable(); id != "" {
		return []string{BrowserUnavailableFlag, id}
	}
	return nil
}

// builtinRunArgsFor resolves a builtin's launch args, applying the switches that depend
// on user settings rather than on the spec alone.
func builtinRunArgsFor(id string, spec builtinSpec) []string {
	args := append([]string(nil), spec.runArgs...)
	if id != BuiltinAF {
		return args
	}
	if peerMessagingOn() {
		args = append(args, "--peer-messaging")
	}
	if imageGenOn() {
		args = append(args, "--image-gen")
	}
	if fleetSpawnOn() {
		args = append(args, "--fleet-spawn")
	}
	if sessionSearchOn() {
		args = append(args, "--session-search")
	}
	if agentMemoryOn() {
		args = append(args, "--agent-memory")
	}
	return append(args, BrowserUnavailableArgs()...)
}

// BuiltinRunArgs resolves launch args from an id alone. An aggregate ops id needs
// the registry definition to supply its connection-specific args.
func BuiltinRunArgs(id string) ([]string, bool) {
	if tool, conn, ok := SplitOpsConnID(id); ok && conn != "" {
		return []string{"mcp-run", tool + ":" + conn}, true
	}
	spec, ok := builtinSpecs[id]
	if !ok || len(spec.runArgs) == 0 {
		return nil, false
	}
	return builtinRunArgsFor(id, spec), true
}

// BuiltinReady reports whether the user has configured the credential the builtin
// needs. An unconfigured builtin is simply absent from the effective registry, so an
// assistant holding it just has no ops tools (the pre-registry behavior).
func BuiltinReady(id string, s *secrets.Data) bool {
	if s == nil {
		return false
	}
	if tool, conn, ok := SplitOpsConnID(id); ok && conn != "" {
		for _, c := range opsConns(s, tool) {
			if c.meta.ID == conn {
				return c.ready
			}
		}
		return false
	}
	spec, ok := builtinSpecs[id]
	if !ok {
		return false
	}
	return spec.ready(s)
}

// builtinDefs returns the builtins the user has actually connected, as ServerDefs.
// The default Targets is Assistant-only on purpose: the ops three were assistant
// integrations before the registry existed, and quietly attaching them to every
// interactive session would be a behavior change nobody asked for. Session use goes
// through a user registration — or through a spec that opts in explicitly (af, aws),
// which is safe for those two because neither existed before the registry, so nobody
// has a session whose behavior changes underneath them.
//
// others are the lowercased names of the tenant's and the member's servers: a server named
// after a member's connection label steers clear of them (opsConnDefs), where the fixed builtin
// names keep the precedence they always had.
func builtinDefs(s *secrets.Data, others map[string]bool) []ServerDef {
	var out []ServerDef
	for _, id := range []string{BuiltinAF, BuiltinPagerDuty, BuiltinGrafana, BuiltinCloudWatch, BuiltinAWS, BuiltinZabbix, BuiltinTeams} {
		spec := builtinSpecs[id]
		if d, ok := opsConnDefs(s, id, spec, others); ok {
			out = append(out, d...)
			continue
		}
		if !spec.ready(s) {
			continue
		}
		targets := builtinTargets(spec)
		name := id
		if id == BuiltinAF {
			// af's own server is the one a repository can shadow (docs/log/48 §8.4), so it
			// is the one that gets a per-boot name. Every other builtin keeps its id.
			name = AFServerName()
		}
		out = append(out, ServerDef{
			ID:        id,
			Name:      name,
			Label:     spec.label,
			Origin:    OriginBuiltin,
			Transport: TransportStdio,
			// Materialized into each CLI's own config file, which outlives any single
			// build of the agent — so never a volatile path (paths.ConfigExePath).
			Command: paths.ConfigExePath(),
			Args:    builtinRunArgsFor(id, spec),
			Enabled: true,
			Targets: targets,
		})
	}
	return out
}

// builtinTargets is the spec's attachment, assistant-only when it names none (see builtinDefs).
func builtinTargets(spec builtinSpec) Targets {
	if spec.targets == (Targets{}) {
		return Targets{Assistant: true}
	}
	return spec.targets
}
