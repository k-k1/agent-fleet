package mcpreg

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/grokconfig"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

func grokMCPConfigPath() string {
	return filepath.Join(grokconfig.Home(), "config.toml")
}

func grokServersOnDisk() (map[string]any, error) {
	raw, err := os.ReadFile(grokMCPConfigPath())
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var doc map[string]any
	if err := toml.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	return grokServerTable(doc)
}

func grokServerTable(doc map[string]any) (map[string]any, error) {
	value, exists := doc["mcp_servers"]
	if !exists {
		return nil, nil
	}
	servers, ok := value.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("mcp_servers must be a TOML table")
	}
	return servers, nil
}

func grokEntries() ownEntries {
	servers, _ := grokServersOnDisk()
	out := ownEntries{}
	for name, entry := range servers {
		out.add(name, jsonLaunchLine(entry))
	}
	return out
}

func materializeGrok(defs []ServerDef, prev []string) (written, removed []string, changed bool, err error) {
	if len(defs) == 0 && len(prev) == 0 {
		return nil, nil, false, nil
	}
	err = grokconfig.WithLock(grokconfig.Home(), func() error {
		return grokconfig.EditTOML(grokMCPConfigPath(), func(doc map[string]any) error {
			servers, err := grokServerTable(doc)
			if err != nil {
				return err
			}
			if servers == nil && len(defs) > 0 {
				servers = map[string]any{}
				doc["mcp_servers"] = servers
			}
			// A member can add a builtin's name after the generic preflight read.
			have := make(ownEntries)
			for name, entry := range servers {
				have.add(name, jsonLaunchLine(entry))
			}
			defs, clashed := splitClashes(defs, prev, have)
			if len(clashed) > 0 {
				return fmt.Errorf("Grok MCP names changed during update: %v", clashed)
			}
			for _, name := range goneFrom(prev, defs) {
				if _, ok := servers[name]; ok {
					delete(servers, name)
					removed = append(removed, name)
					changed = true
				}
			}
			for _, d := range defs {
				entry, _ := grokServer(d)
				if !reflect.DeepEqual(servers[d.Name], entry) {
					servers[d.Name] = entry
					changed = true
				}
				written = append(written, d.Name)
			}
			if changed && len(servers) == 0 {
				delete(doc, "mcp_servers")
			}
			return nil
		})
	})
	return written, removed, changed, err
}

// grokServer pairs the native config with its process environment. The variable
// names are stable across launches and depend on the server and field, never
// on the value. Grok forwards only the env explicitly declared for each child.
func grokServer(d ServerDef) (map[string]any, []string) {
	var env []string
	ref := func(field, key, value string) string {
		sum := sha256.Sum256([]byte(strings.Join([]string{d.ID, d.Name, field, key}, "\x00")))
		name := fmt.Sprintf("AF_GROK_MCP_%X", sum[:16])
		env = append(env, name+"="+value)
		return "${" + name + "}"
	}
	refs := func(field string, values map[string]string) map[string]any {
		out := make(map[string]any, len(values))
		for key, value := range values {
			out[key] = ref(field, key, value)
		}
		return out
	}
	entry := map[string]any{"enabled": true}
	if d.Transport == TransportHTTP {
		entry["url"] = ref("url", "", d.URL)
		if len(d.Headers) > 0 {
			entry["headers"] = refs("headers", d.Headers)
		}
	} else {
		entry["command"] = d.Command
		args := anySlice(d.Args)
		if d.Origin != OriginBuiltin {
			entry["command"] = ref("command", "", d.Command)
			for i, arg := range d.Args {
				args[i] = ref("args", strconv.Itoa(i), arg)
			}
		}
		if len(args) > 0 {
			entry["args"] = args
		}
		stdioEnv := refs("env", d.Env)
		for _, name := range extraEnvVars(d) {
			if _, present := stdioEnv[name]; !present {
				stdioEnv[name] = "${" + name + ":-}"
			}
		}
		if len(stdioEnv) > 0 {
			entry["env"] = stdioEnv
		}
	}
	return entry, env
}

// GrokLaunchEnv returns only the variables referenced by entries the Agent owns
// and whose configuration matches the effective registry.
func GrokLaunchEnv() ([]string, error) {
	materializeMu.Lock()
	defer materializeMu.Unlock()

	managed, err := loadManagedNames()
	if err != nil {
		return nil, err
	}
	if len(managed.Kinds[session.KindGrok]) == 0 {
		return nil, nil
	}
	servers, err := grokServersOnDisk()
	if err != nil {
		return nil, err
	}
	defs, err := ForSession(session.KindGrok)
	if err != nil {
		return nil, err
	}
	owned := make(map[string]bool, len(managed.Kinds[session.KindGrok]))
	for _, name := range managed.Kinds[session.KindGrok] {
		owned[name] = true
	}
	var out []string
	for _, d := range defs {
		if !owned[d.Name] {
			continue
		}
		if entry, env := grokServer(d); reflect.DeepEqual(entry, servers[d.Name]) {
			out = append(out, env...)
		}
	}
	sort.Strings(out)
	return out, nil
}
