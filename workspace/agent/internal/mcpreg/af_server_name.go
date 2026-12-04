package mcpreg

// af's own MCP server name is minted afresh on every boot (docs/log/48 §8.4).
//
// Why: af writes into each CLI's user/global scope, but when a repository's project scope
// defines the same name, project wins for every CLI except claude (measured; the table in
// §8.4). A server merely named `af` in a `.mcp.json` or a `.codex/config.toml` is therefore
// enough to silently kill self-reporting, handoff proposals and Chromium attach for every
// session in that repository. `reservedNames` only takes effect inside the AF registry and
// cannot stop a file in someone else's repository.
//
// A random suffix on the name makes an accidental collision practically impossible. The
// rotation is per boot so that a collision, if one ever happened, clears itself on a restart.
//
// What changes is only the key written into each CLI's config file (the part that becomes the
// `mcp__<name>__<tool>` prefix on the client side); the tool names do not change (`af_report`
// and the rest). The instructions AF injects are written in terms of tool names, and neither
// the code nor the docs spell the prefix anywhere. The registry identifier (ID) also stays
// `af` — every branch looks at the ID.

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

// afNameRE matches a name this file generates. It is what lets a stale entry be
// recognised as af's own even when the ownership ledger has lost it — see
// StaleAFServerName.
// afNamePattern is the shape, held once: afNameRE anchors it, and afClientToolRE embeds it
// so the two can never drift into disagreeing about what one of af's own names looks like.
const afNamePattern = `af_[0-9a-f]{8}`

var afNameRE = regexp.MustCompile(`^` + afNamePattern + `$`)

func afNamePath() string { return filepath.Join(paths.AgentStateDir(), "mcp-af-name") }

var afNameOnce struct {
	sync.Mutex
	value string
}

// RotateAFServerName mints a new name for this boot. The Agent calls it once at
// startup, BEFORE the first materialize, so every config written this boot agrees.
// A failure is not fatal: the previous name (or the legacy "af") keeps working, and
// the only thing lost is the rotation.
func RotateAFServerName() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		return AFServerName() // keep whatever is already in effect
	}
	name := "af_" + hex.EncodeToString(b[:])
	afNameOnce.Lock()
	defer afNameOnce.Unlock()
	if err := os.MkdirAll(filepath.Dir(afNamePath()), 0o700); err != nil {
		return afServerNameLocked()
	}
	if err := writeFileAtomic(afNamePath(), []byte(name+"\n"), 0o600); err != nil {
		return afServerNameLocked()
	}
	afNameOnce.value = name
	return name
}

// AFServerName is the name af's own server is written under right now. Processes other
// than the rotating one (and the rotating one after it has rotated) read the same file,
// so a session launched from any path agrees with the config on disk.
func AFServerName() string {
	afNameOnce.Lock()
	defer afNameOnce.Unlock()
	return afServerNameLocked()
}

func afServerNameLocked() string {
	if afNameOnce.value != "" {
		return afNameOnce.value
	}
	b, err := os.ReadFile(afNamePath())
	if name := strings.TrimSpace(string(b)); err == nil && afNameRE.MatchString(name) {
		afNameOnce.value = name
		return name
	}
	// No rotation has happened yet (fresh home, or the file was lost): fall back to the
	// historical name rather than inventing one here. Minting from a read path would let
	// two processes disagree, which is worse than not rotating.
	return BuiltinAF
}

// StaleAFServerName reports whether name is one of af's OWN rotated names left over
// from an earlier boot, so a materializer may remove it even though the ownership
// ledger (mcp-managed.json) no longer lists it.
//
// This is what makes per-boot rotation safe. The ledger is normally the only thing
// that authorizes deleting a row from a user's config (docs/log/48 §8.2) — deliberately
// conservative, so af can never eat a server it did not write. But with a name that
// changes every boot, a lost or stale ledger would stop af recognising its own previous
// entries, and each boot would leave another live `af_xxxxxxxx` behind: N boots, N MCP
// children all running the same server. The generated shape is narrow enough
// (`af_` + 8 hex) that recognising it costs none of the ledger's caution.
func StaleAFServerName(name string, keep map[string]bool) bool {
	return !keep[name] && afNameRE.MatchString(name)
}

// IsAFServerName reports whether name has the shape of one of af's own rotated names, this
// boot's or an earlier one's. A codex thread keeps the name it started with, so a thread that
// outlived an Agent restart still runs af under the previous boot's name.
func IsAFServerName(name string) bool { return afNameRE.MatchString(name) }

// StaleLegacyAFEntry reports whether an entry registered under the bare name `af` is af's
// own leftover from before names rotated, so a materializer may remove it. command and args
// are the entry's launch line, flattened by the caller from whatever shape its CLI uses.
//
// The bare name is a name users and repositories may legitimately use for their own server,
// and the ledger has lost it, so the name alone proves nothing: only an entry that runs THIS
// Agent's binary as `mcp-stdio` is af's. Anything else under `af` is left strictly alone.
// Left in place, the entry launches a second stdio server (old flags, fewer tools) beside the
// rotated one in every session.
func StaleLegacyAFEntry(name string, keep map[string]bool, command string, args []string) bool {
	if name != BuiltinAF || keep[name] || len(args) == 0 || args[0] != "mcp-stdio" {
		return false
	}
	return isAgentBinary(command)
}

// isAgentBinary reports whether command is a path this Agent runs from: the running
// executable, the one written into configs, or the installed one. A file merely NAMED
// workspace-agent elsewhere is someone else's — the name alone proves nothing.
func isAgentBinary(command string) bool {
	return command != "" && (command == paths.ConfigExePath() ||
		command == paths.ExePath() || command == paths.InstalledExePath())
}

// afClientToolRE matches the name a CLIENT sees for one of af's own tools. A client
// namespaces an MCP tool by its server, and the server name is what rotates every boot, so
// the transcript layer cannot compare against a constant.
//
// Every separator here was read off real data in this container on 2026-09-06, not guessed:
//
//	claude    mcp__af_40ed9852__af_report        (a live session's own tool list)
//	opencode  af_786de7cb_af_report              (its session store)
//	copilot   probe-structured_probe             (~/.copilot/session-state, an MCP tool)
//	kiro      structured_probe                   (its store: BARE, with orig_name identical)
//
// kiro is why the bare form is accepted at all. It costs nothing in practice — a false
// positive needs another server to own a tool of the same name AND return af's exact result
// shape — but it is a real narrowing that a namespacing client does not need.
var afClientToolRE = regexp.MustCompile(`^(?:mcp__)?(?:` + afNamePattern + `|` + BuiltinAF + `)[-_]+(.+)$`)

// IsAFToolName reports whether a client-side MCP tool name is af's own `tool`. The bare
// name is accepted too, for a client that does not namespace at all.
func IsAFToolName(name, tool string) bool {
	name = strings.TrimSpace(name)
	if name == tool {
		return true
	}
	m := afClientToolRE.FindStringSubmatch(name)
	return m != nil && m[1] == tool
}
