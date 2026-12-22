package pi

import (
	"errors"
	"strings"
	"unicode"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/credbind"
)

type memberAPIRoute string

const (
	openAIAPI memberAPIRoute = "openai-api"
	geminiAPI memberAPIRoute = "gemini-api"
)

type memberAPIKey struct {
	Route           memberAPIRoute
	Key             string
	BoundConnection string // The saved connection, required when reopening a conversation.
}

func (r memberAPIRoute) provider() (name, keyVariable string) {
	switch r {
	case openAIAPI:
		return "openai", "OPENAI_API_KEY"
	case geminiAPI:
		return "google", "GEMINI_API_KEY"
	default:
		return "", ""
	}
}

func (k memberAPIKey) checkModel(model string) error {
	provider, _ := k.Route.provider()
	if provider == "" {
		return errors.New("unknown pi member API route")
	}
	if k.Key == "" || strings.IndexFunc(k.Key, unicode.IsSpace) >= 0 || strings.ContainsRune(k.Key, 0) {
		return errors.New("pi member API route requires a valid API key")
	}
	prefix, id, ok := strings.Cut(model, "/")
	if !ok || prefix != provider || id == "" || strings.IndexFunc(id, unicode.IsSpace) >= 0 {
		return errors.New("pi model does not belong to the selected member API route")
	}
	return nil
}

func (k memberAPIKey) bind(model string, resume bool) (agents.RouteSelection, error) {
	if err := k.checkModel(model); err != nil {
		return agents.RouteSelection{}, err
	}
	_, variable := k.Route.provider()
	binding := credbind.Key(variable, k.Key)
	if binding == "" {
		return agents.RouteSelection{}, errors.New("pi could not bind the selected API key to this workspace")
	}
	if resume && k.BoundConnection == "" {
		return agents.RouteSelection{}, errors.New("pi conversation has no saved API key connection")
	}
	if k.BoundConnection != "" && k.BoundConnection != binding {
		return agents.RouteSelection{}, errors.New("pi API key connection changed; start a new session or restore the original key")
	}
	return agents.RouteSelection{Route: string(k.Route), Connection: binding}, nil
}

func (k memberAPIKey) env(base []string, name string) []string {
	_, variable := k.Route.provider()
	return agents.WithSessionEnv(append(piSystemEnv(base), variable+"="+k.Key), name)
}

func piSystemEnv(base []string) []string {
	// Allow system settings explicitly so new provider overrides in pi
	// cannot silently become part of a member route's launch environment.
	// The Workspace proxy variables carry the deployment's egress path.
	env := make([]string, 0, len(base)+3)
	for _, entry := range base {
		key, _, ok := strings.Cut(entry, "=")
		if !ok {
			continue
		}
		switch key {
		case "PATH", "HOME", "USER", "LOGNAME", "SHELL", "TERM", "LANG", "LANGUAGE", "TZ",
			"TMPDIR", "TMP", "TEMP", "SSL_CERT_FILE", "SSL_CERT_DIR", "NODE_EXTRA_CA_CERTS",
			"HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy":
			env = append(env, entry)
		default:
			if strings.HasPrefix(key, "LC_") {
				env = append(env, entry)
			}
		}
	}
	return env
}
