package mcpreg

// Per-provider serialization of registry definitions (docs/log/48 §7 / P2). One
// ServerDef list in, the shape each headless CLI's assistant chat expects out — so
// "which servers does this assistant get" is decided once, in the registry, and the
// providers only differ in how they spell it.
//
// The one rule every provider here obeys: a secret VALUE (an env value, a header
// value) must not reach a process ARGV. Argv is readable through /proc for the whole
// uid and can be echoed into a CLI's own crash logs, which is a weaker place than
// the 0600 files docs/log/48 §5.1 commits to. So:
//
//   - claude / opencode / agy take a config FILE the caller writes 0600 (this package
//     only builds the maps),
//   - codex has no config-file override for a single exec, only `-c key=value` argv,
//     so secrets ride the ENVIRONMENT instead: `env_vars` forwards a stdio server's
//     own variables by name, and `env_http_headers` maps a header to a minted
//     variable name. Only the NAMES land in argv.
//
// codex's remote-header support was measured, not assumed (codex-cli 0.145.0,
// 2026-07-27): `codex mcp list --json` round-trips `http_headers` /
// `env_http_headers` on a streamable_http transport, and a live `codex exec` against
// a header-logging listener showed both arriving on the wire. This CONTRADICTS the
// original docs/log/48 §7 note that codex could carry nothing but a bearer token — that
// note described an older CLI and is corrected in the doc.

import (
	"fmt"
	"hash/fnv"
	"os"
	"sort"
	"strings"
)

// ClaudeServers builds claude's `mcpServers` map for --mcp-config.
func ClaudeServers(defs []ServerDef) map[string]any {
	out := map[string]any{}
	for _, d := range defs {
		if d.Transport == TransportHTTP {
			e := map[string]any{"type": "http", "url": d.URL}
			if len(d.Headers) > 0 {
				e["headers"] = anyMap(d.Headers)
			}
			out[d.Name] = e
			continue
		}
		e := map[string]any{"type": "stdio", "command": d.Command}
		if len(d.Args) > 0 {
			e["args"] = anySlice(d.Args)
		}
		if len(d.Env) > 0 {
			e["env"] = anyMap(d.Env)
		}
		out[d.Name] = e
	}
	return out
}

// AgyServers builds agy's mcp_config.json server map. Same claude-derived shape, but
// without the "type" discriminator (agy's gemini-cli lineage infers it from the
// presence of command/url) and with an env overlay every stdio entry inherits — agy
// runs from an isolated HOME and its spawned servers must be pointed back at the
// real one (chat_providers.go chatAgyHome).
func AgyServers(defs []ServerDef, overlay map[string]string) map[string]any {
	out := map[string]any{}
	for _, d := range defs {
		if d.Transport == TransportHTTP {
			e := map[string]any{"url": d.URL}
			if len(d.Headers) > 0 {
				e["headers"] = anyMap(d.Headers)
			}
			out[d.Name] = e
			continue
		}
		env := map[string]string{}
		for k, v := range overlay {
			env[k] = v
		}
		for k, v := range d.Env {
			env[k] = v // the definition wins: it is the server's own contract
		}
		e := map[string]any{"command": d.Command}
		if len(d.Args) > 0 {
			e["args"] = anySlice(d.Args)
		}
		if len(env) > 0 {
			e["env"] = anyMap(env)
		}
		out[d.Name] = e
	}
	return out
}

// OpencodeServers builds opencode's `mcp` map for an opencode.json. opencode folds
// the command and its arguments into ONE array and calls the env "environment"
// (verified against the existing af entry, chat_providers.go opencodeChatDir).
func OpencodeServers(defs []ServerDef) map[string]any {
	out := map[string]any{}
	for _, d := range defs {
		if d.Transport == TransportHTTP {
			e := map[string]any{"type": "remote", "url": d.URL, "enabled": true}
			if len(d.Headers) > 0 {
				e["headers"] = anyMap(d.Headers)
			}
			out[d.Name] = e
			continue
		}
		e := map[string]any{
			"type":    "local",
			"command": anySlice(append([]string{d.Command}, d.Args...)),
			"enabled": true,
		}
		env := d.Env
		if d.ID == BuiltinAF {
			// The child cannot otherwise learn the key opencode registered it under, and the
			// caller plugin stamps only tools under a rotated key (#989): a copy of this command
			// registered as bare `af` — a project config, a stale entry — must not have its
			// model-written stamps believed. mcpx.mcpCallerStampTrusted reads it back.
			env = make(map[string]string, len(d.Env)+1)
			for k, v := range d.Env {
				env[k] = v
			}
			env[AFServerKeyEnv] = d.Name
		}
		if len(env) > 0 {
			e["environment"] = anyMap(env)
		}
		out[d.Name] = e
	}
	return out
}

// AFServerKeyEnv carries, into af's opencode MCP child, the key opencode registered it under.
const AFServerKeyEnv = "AF_MCP_SERVER_KEY"

// IsRotatedAFServerName reports whether name has the per-boot `af_<8 hex>` shape — the one
// the opencode caller plugin recognises af's tools by.
func IsRotatedAFServerName(name string) bool { return afNameRE.MatchString(name) }

// CodexOpts tunes the codex serialization for its consumer.
type CodexOpts struct {
	// Approve pre-approves the servers' tools. codex has its own MCP approval layer;
	// the headless assistant chat has no UI to answer it, so an attached server would
	// report "user cancelled MCP tool call" on every call. Attaching the server to the
	// assistant IS the user's approval there. An interactive session leaves this off —
	// it has a real approver.
	Approve bool
}

// CodexOverrides builds the `-c mcp_servers.…` argv for a codex exec plus the "K=V"
// environment entries that argv refers to. The caller MUST put env on the codex
// process (cmd.Env) — the args alone describe servers whose credentials are missing.
//
// Measured semantics (codex-cli 0.145.0): a stdio MCP child gets a default-deny core
// environment (HOME, PATH, LANG, LC_ALL, PWD, SHELL, SHLVL, TERM, TZ) — anything else
// must be named in `env_vars` (forwarded from codex's own env) or given literally in
// the `env` table. HOME and PATH being in the core set is why a builtin's mcp-run
// wrapper only needs its store key added.
func CodexOverrides(defs []ServerDef, opts CodexOpts) (args []string, env []string) {
	// Passthrough is keyed by the variable name the CHILD expects, which the
	// definition owns — so two servers wanting the same name with different values
	// cannot both be expressed this way. The loser falls back to the literal `env`
	// table (argv-visible) rather than silently receiving the other's secret.
	pass := map[string]string{}
	for _, d := range defs {
		p := "mcp_servers." + d.Name + "."
		if opts.Approve {
			args = append(args, "-c", p+`default_tools_approval_mode="approve"`)
		}
		if d.Transport == TransportHTTP {
			args = append(args, "-c", p+"url="+tomlStr(d.URL))
			if len(d.Headers) > 0 {
				kv := map[string]string{}
				for _, h := range sortedKeys(d.Headers) {
					name := mintedHeaderVar(d.Name, h)
					kv[h] = name
					env = append(env, name+"="+d.Headers[h])
				}
				args = append(args, "-c", p+"env_http_headers="+tomlInlineTable(kv))
			}
			args = append(args, timeoutArg(p, d)...)
			continue
		}
		args = append(args, "-c", p+"command="+tomlStr(d.Command))
		if len(d.Args) > 0 {
			args = append(args, "-c", p+"args="+tomlStrArray(d.Args))
		}
		var forward []string
		literal := map[string]string{}
		for _, k := range sortedKeys(d.Env) {
			if prev, taken := pass[k]; taken && prev != d.Env[k] {
				literal[k] = d.Env[k]
				continue
			}
			pass[k] = d.Env[k]
			forward = append(forward, k)
		}
		forward = append(forward, extraEnvVars(d)...)
		if len(forward) > 0 {
			sort.Strings(forward)
			args = append(args, "-c", p+"env_vars="+tomlStrArray(forward))
		}
		if len(literal) > 0 {
			args = append(args, "-c", p+"env="+tomlInlineTable(literal))
		}
		args = append(args, timeoutArg(p, d)...)
	}
	for k, v := range pass {
		env = append(env, k+"="+v)
	}
	sort.Strings(env)
	return args, env
}

// extraEnvVars names the variables a definition needs forwarded beyond codex's core
// set. Only the builtins have any: their `mcp-run` wrapper opens the encrypted store
// to inject the user's key, so it needs the store key itself. HOME and PATH — the
// other things mcp-run touches — are already in codex's core set (measured 0.145.0),
// so nothing else has to be listed.
//
// It is the same list for every host that scrubs an MCP child's environment, which is why
// ForwardEnvNames exports it: muse does the same scrub and takes its servers on the WIRE, so
// the muse driver reads these names and sends their VALUES (ADR 0095 P2-14). Two copies of
// "what the af server needs to reach the Agent" is how a 401 with no symptom but a missing
// report gets shipped.
//
// Every stdio server, a member's own included, also gets AWS_EC2_METADATA_DISABLED when the
// Agent runs with it (awsx.IsolateWorkloadChain): a host that rebuilds the environment would
// otherwise drop it, and an AWS SDK server with no profile would fall back to the slot's
// instance profile on a slot that does not block IMDS at the network.
func extraEnvVars(d ServerDef) []string {
	return append(builtinEnvVars(d), isolationEnvVars()...)
}

func isolationEnvVars() []string {
	if os.Getenv("AWS_EC2_METADATA_DISABLED") == "" {
		return nil
	}
	return []string{"AWS_EC2_METADATA_DISABLED"}
}

func builtinEnvVars(d ServerDef) []string {
	if d.Origin != OriginBuiltin {
		return nil
	}
	if d.ID == BuiltinAF {
		// The session-side af server (self-report + Chromium Attach View) calls the
		// local Agent REST directly. Codex
		// starts stdio MCP children with a default-deny environment, so both the
		// bearer token and a non-default listen address must be forwarded.
		//
		// The operator's delete_memo and flush_memos are the exception to "local Agent REST":
		// the queue lives in the CP store, so they hairpin out to AF_CP_BASE_URL with the
		// per-membership AF_MEMO_TOKEN (cpMemoDo) — or to AF_CP_INTERNAL_URL where the CP
		// injected one; without it here they would silently fall back to the public base,
		// which a Kubernetes workspace cannot reach. The session's memo tools go through the
		// Agent's relay (memorelay). Both are workspace-level env, present for every other
		// kind by inheritance and dropped only by codex's default-deny.
		// They are listed unconditionally rather than behind the opt-in: this list is
		// resolved once per boot into codex's config, while the opt-in can be toggled
		// afterwards, and a var that is merely forwarded grants nothing on its own — the
		// advertised tool set is still the boundary.
		return []string{"AGENT_TOKEN", "AGENT_ADDR", "AF_SESSION_NAME", "AF_CP_BASE_URL", "AF_CP_INTERNAL_URL", "AF_MEMO_TOKEN"}
	}
	if d.ID == BuiltinTeams {
		// It asks the Agent and opens no store, so it gets no store key.
		return []string{"AGENT_TOKEN", "AGENT_ADDR", "AF_SESSION_NAME"}
	}
	return []string{"AF_SECRET_KEY", "AF_SECRET_KEY_NEXT"}
}

// ForwardEnvNames is extraEnvVars for callers outside this package: the variables a host that
// scrubs its MCP children's environment has to be told about explicitly. Names only — the
// caller decides whether its host takes names (codex's `env_vars`) or values (muse's wire
// `env`).
func ForwardEnvNames(d ServerDef) []string { return extraEnvVars(d) }

// timeoutArg maps the definition's timeouts onto codex's two budgets. codex takes SECONDS as
// a float; a definition carries milliseconds.
func timeoutArg(prefix string, d ServerDef) []string {
	var out []string
	if d.TimeoutMS > 0 {
		out = append(out, "-c", fmt.Sprintf("%sstartup_timeout_sec=%.1f", prefix, float64(d.TimeoutMS)/1000))
	}
	if sec := CodexToolTimeoutSec(d); sec > 0 {
		out = append(out, "-c", fmt.Sprintf("%stool_timeout_sec=%.1f", prefix, sec))
	}
	return out
}

// CodexToolTimeoutSec is the per-CALL budget codex allows an MCP tool, distinct from the
// startup budget above and, until ADR 0069, never written at all.
//
// Measured 2026-09-06 against a dummy stdio server whose one tool sleeps: codex-cli 0.153.4
// answers a 90 s call fine and CUTS a 300 s one — "timed out awaiting tools/call after 300s"
// while the server had replied at 300.0 s — which is the tool_timeout_sec default. Only af's
// own server needs more, because generate_image runs a whole image generation inside the
// call; every other server keeps codex's default rather than being quietly widened.
//
// 600 s leaves margin over the ~235 s reported for a high-quality large image. Whether codex
// also resets this clock on notifications/progress (opencode does — that is what lifts ITS
// 60 s ceiling) was not measured, so the number is not allowed to depend on it.
func CodexToolTimeoutSec(d ServerDef) float64 {
	if d.Origin == OriginBuiltin && d.ID == BuiltinAF {
		return 600
	}
	// A post waits up to elicitWait for the member, and then uploads its files.
	if d.Origin == OriginBuiltin && d.ID == BuiltinTeams {
		return 840
	}
	return 0
}

// mintedHeaderVar names the environment variable a codex remote header reads from.
// The name is derived, not chosen by the user, so it can never collide with a real
// variable or with another server's; the hash disambiguates names that survive
// sanitizing identically ("a-b" and "a_b").
func mintedHeaderVar(server, header string) string {
	h := fnv.New32a()
	_, _ = h.Write([]byte(server + "\x00" + header))
	return fmt.Sprintf("AF_MCP_%s_%08X", envSanitize(header), h.Sum32())
}

func envSanitize(s string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(s) {
		switch {
		case r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

// --- TOML value encoding (codex parses each -c value as TOML) ---------------------

func tomlStr(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`)
	return `"` + r.Replace(s) + `"`
}

func tomlStrArray(vals []string) string {
	parts := make([]string, len(vals))
	for i, v := range vals {
		parts[i] = tomlStr(v)
	}
	return "[" + strings.Join(parts, ",") + "]"
}

// tomlInlineTable renders a string map as `{ "k" = "v", … }`. Keys are quoted so a
// header name with a dash stays one key rather than a dotted path.
func tomlInlineTable(m map[string]string) string {
	parts := make([]string, 0, len(m))
	for _, k := range sortedKeys(m) {
		parts = append(parts, tomlStr(k)+"="+tomlStr(m[k]))
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func anyMap(m map[string]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func anySlice(v []string) []any {
	out := make([]any, len(v))
	for i, s := range v {
		out[i] = s
	}
	return out
}
