package opencode

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/jsonc"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

// chatConfigKeys are the parts of the member's configuration a chat keeps: which models there
// are and which one answers. Everything else (mcp, plugin, agent, tools, ...) stays out.
var chatConfigKeys = []string{"provider", "providers", "model", "small_model", "enabled_providers", "disabled_providers"}

// MemberModelConfig is the providers and models of the member's own opencode configuration, for
// a run that does not read that configuration itself. Provider policies come along, since
// dropping them would widen what the run may use. The result can hold literal API keys, so it is
// for a child's environment and is not written to disk.
func MemberModelConfig() map[string]any {
	dir := paths.OpencodeConfigDir()
	if x := foreignConfigRoot(); x != "" {
		dir = filepath.Join(x, "opencode")
	}
	out := map[string]any{}
	var policies, expPolicies []any
	for _, f := range append(configFilesIn(dir), configFilesIn(filepath.Join(paths.HomeDir(), ".opencode"))...) {
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		var cfg map[string]any
		if err := json.Unmarshal(jsonc.Strip(b), &cfg); err != nil {
			log.Printf("opencode chat: %s cannot be read (%v); its providers are not used", f, err)
			continue
		}
		absoluteFileRefs(cfg, filepath.Dir(f))
		for _, k := range chatConfigKeys {
			if v, ok := cfg[k]; ok {
				out[k] = mergeConfig(out[k], v)
			}
		}
		policies = append(policies, providerPolicies(cfg["policies"])...)
		if exp, ok := cfg["experimental"].(map[string]any); ok {
			expPolicies = append(expPolicies, providerPolicies(exp["policies"])...)
		}
	}
	if len(policies) > 0 {
		out["policies"] = policies
	}
	if len(expPolicies) > 0 {
		out["experimental"] = map[string]any{"policies": expPolicies}
	}
	return out
}

// mergeConfig lays over on base, object by object.
func mergeConfig(base, over any) any {
	b, ok1 := base.(map[string]any)
	o, ok2 := over.(map[string]any)
	if !ok1 || !ok2 {
		return over
	}
	for k, v := range o {
		b[k] = mergeConfig(b[k], v)
	}
	return b
}

// providerPolicies are the rules of a policies list that a chat keeps: those about providers, and
// any denial that reaches them. A wildcard allow stays out, as it would allow tools too.
func providerPolicies(v any) []any {
	list, _ := v.([]any)
	var out []any
	for _, e := range list {
		m, _ := e.(map[string]any)
		a, _ := m["action"].(string)
		if strings.HasPrefix(a, "provider") || m["effect"] == "deny" && reachesProvider(m) {
			out = append(out, e)
		}
	}
	return out
}

var fileRefRE = regexp.MustCompile(`\{file:([^}]+)\}`)

// absoluteFileRefs rewrites the {file:...} references of a config file in dir so that they still
// point at the same files from the inline configuration, which has no directory of its own.
func absoluteFileRefs(v any, dir string) any {
	switch t := v.(type) {
	case map[string]any:
		for k, e := range t {
			t[k] = absoluteFileRefs(e, dir)
		}
	case []any:
		for i, e := range t {
			t[i] = absoluteFileRefs(e, dir)
		}
	case string:
		return fileRefRE.ReplaceAllStringFunc(t, func(ref string) string {
			p := fileRefRE.FindStringSubmatch(ref)[1]
			if rest, ok := strings.CutPrefix(p, "~/"); ok {
				p = filepath.Join(paths.HomeDir(), rest)
			} else if !filepath.IsAbs(p) {
				p = filepath.Join(dir, p)
			}
			return "{file:" + p + "}"
		})
	}
	return v
}
