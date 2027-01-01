package settingsbackup

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/uiprefs"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/userinstr"
)

// What a restore from a file may write (ADR 0160 decisions 2 and 9). The screen shows a file a
// session may have written, so every rule is held here and none is taken from the request.

// ErrNotRestorable is a change no rule allows: a place that is never restored or not listed, or a
// value it cannot hold.
var ErrNotRestorable = errors.New("cannot be restored from a file")

// ErrUnconfirmed is a member-only item the member did not confirm by itself.
var ErrUnconfirmed = errors.New("needs its own confirmation")

type restoreRule struct {
	Path   []string `json:"path"`
	ID     string   `json:"id"`
	Class  string   `json:"class"`
	Values struct {
		Type string   `json:"type"`
		Of   []any    `json:"of"`
		Min  *float64 `json:"min"`
		Max  *float64 `json:"max"`
	} `json:"values"`
	JSON  string `json:"json"`
	Never bool   `json:"never"`
}

// CheckRestore reports the first change of a restore that may not be written. confirmed are the ids
// of the member-only items the member confirmed.
func CheckRestore(prefs []uiprefs.Change, in *userinstr.Changes, confirmed []string) error {
	for _, c := range prefs {
		if err := checkPref(c, confirmed); err != nil {
			return err
		}
	}
	if in == nil {
		return nil
	}
	var named []string
	if in.Text != nil {
		named = append(named, "text")
	}
	if in.Enabled != nil {
		named = append(named, "enabled")
	}
	if len(in.Targets) > 0 {
		named = append(named, "targets")
	}
	for _, field := range named {
		i := slices.IndexFunc(items().Instructions, func(l listed) bool { return l.Key == field && classed(l) })
		if i < 0 {
			return fmt.Errorf("instructions.%s: %w", field, ErrNotRestorable)
		}
		for _, item := range items().Instructions[i].Items {
			if item.Class == "member" && !slices.Contains(confirmed, item.ID) {
				return fmt.Errorf("%s: %w", item.ID, ErrUnconfirmed)
			}
		}
	}
	return nil
}

// checkPref holds one change to the rules of its place. Two items may share a place: the value has
// to suit one of them.
func checkPref(c uiprefs.Change, confirmed []string) error {
	at := strings.Join(c.Path, ".")
	var now any
	// No value would remove the setting, which no file says.
	if len(c.Now) == 0 || json.Unmarshal(c.Now, &now) != nil || now == nil {
		return fmt.Errorf("%s: %w", at, ErrNotRestorable)
	}
	err := ErrNotRestorable
	for _, r := range items().Restore {
		if !slices.Equal(r.Path, c.Path) {
			continue
		}
		if r.Never {
			return fmt.Errorf("%s: %w", at, ErrNotRestorable)
		}
		if !r.holds(now) {
			continue
		}
		// An item without one of the other two classes counts as member only.
		if r.Class != "ordinary" && r.Class != "careful" && !slices.Contains(confirmed, r.ID) {
			err = ErrUnconfirmed
			continue
		}
		return nil
	}
	return fmt.Errorf("%s: %w", at, err)
}

func jsonKind(v any) string {
	switch v.(type) {
	case bool:
		return "boolean"
	case float64:
		return "number"
	case string:
		return "string"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return ""
}

func (r restoreRule) holds(v any) bool {
	if r.JSON != "" && jsonKind(v) != r.JSON {
		return false
	}
	offered := func(v any) bool { return slices.ContainsFunc(r.Values.Of, func(o any) bool { return o == v }) }
	switch r.Values.Type {
	case "switch", "boolean":
		return jsonKind(v) == "boolean"
	case "number":
		n, ok := v.(float64)
		return ok && (r.Values.Min == nil || n >= *r.Values.Min) && (r.Values.Max == nil || n <= *r.Values.Max)
	case "string":
		return jsonKind(v) == "string"
	case "choice":
		k := jsonKind(v)
		if k != "string" && k != "number" && k != "boolean" {
			return false
		}
		return len(r.Values.Of) == 0 || offered(v)
	case "order":
		all, ok := v.([]any)
		return ok && !slices.ContainsFunc(all, func(e any) bool {
			return jsonKind(e) != "string" || len(r.Values.Of) > 0 && !offered(e)
		})
	case "live": // a name the picker reads from elsewhere
		if r.Path[len(r.Path)-1] == "route" {
			return isRoute(v)
		}
		return jsonKind(v) == "string"
	case "list", "object", "array":
		// A whole preference was held to its kind above; one agent's part of a list is a list.
		if r.JSON == "" {
			all, ok := v.([]any)
			return ok && !slices.ContainsFunc(all, func(e any) bool { return jsonKind(e) != "string" })
		}
		return true
	}
	return false
}

// isRoute is {route, connection?}, and nothing else that could ride along.
func isRoute(v any) bool {
	m, ok := v.(map[string]any)
	if !ok || jsonKind(m["route"]) != "string" {
		return false
	}
	for k, x := range m {
		if k != "route" && (k != "connection" || jsonKind(x) != "string") {
			return false
		}
	}
	return true
}
