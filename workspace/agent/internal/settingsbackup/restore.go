package settingsbackup

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/mdblock"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/memoryx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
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
		Step *float64 `json:"step"`
	} `json:"values"`
	JSON  string `json:"json"`
	Never bool   `json:"never"`
}

// Local is what the Agent can tell by itself about a value, given by the caller so that this
// package need not know the agents.
type Local struct {
	// RoutesOf are the routes a kind of agent takes.
	RoutesOf func(kind string) []string
	// Catalog is what a stored opencode catalogue value means: an old or unknown one is read as
	// another.
	Catalog func(stored string) string
}

// CheckRestore reports the first change of a restore that may not be written. confirmed are the ids
// of the member-only items the member confirmed.
func CheckRestore(prefs []uiprefs.Change, in *userinstr.Changes, confirmed []string, local Local) error {
	for _, c := range prefs {
		if err := checkPref(c, confirmed, local); err != nil {
			return err
		}
	}
	if err := checkEffortComes(prefs); err != nil {
		return err
	}
	// The markers bound Fleet's own blocks in the files the text is delivered into: inside the
	// member's text, the next delivery would cut at them.
	if in != nil && in.Text != nil && in.Text.Now != nil {
		start, end := mdblock.Markers("")
		for _, m := range []string{start, end} {
			if strings.Contains(*in.Text.Now, strings.TrimSuffix(m, " -->")) {
				return fmt.Errorf("instructions.text holds a marker of Agent Fleet's own: %w", ErrNotRestorable)
			}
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

// checkEffortComes holds a change of an agent's default model to carry the effort that goes with
// it, as choosing a model in Settings resets it: otherwise the old one stays, unchecked.
func checkEffortComes(prefs []uiprefs.Change) error {
	for _, c := range prefs {
		if len(c.Path) != 3 || c.Path[0] != "agentLaunchDefaults" || c.Path[2] != "model" || bytes.Equal(c.Was, c.Now) {
			continue
		}
		effort := []string{c.Path[0], c.Path[1], "effort"}
		has := func(p []string) bool { return slices.Equal(p, effort) }
		if slices.ContainsFunc(items().Restore, func(r restoreRule) bool { return has(r.Path) }) &&
			!slices.ContainsFunc(prefs, func(o uiprefs.Change) bool { return has(o.Path) }) {
			return fmt.Errorf("%s comes with its effort: %w", strings.Join(c.Path, "."), ErrNotRestorable)
		}
	}
	return nil
}

// checkPref holds one change to the rules of its place.
func checkPref(c uiprefs.Change, confirmed []string, local Local) error {
	at := strings.Join(c.Path, ".")
	var now any
	// No value would remove the setting, which no file says.
	if len(c.Now) == 0 || json.Unmarshal(c.Now, &now) != nil || now == nil {
		return fmt.Errorf("%s: %w", at, ErrNotRestorable)
	}
	if at == "opencodeCatalog" {
		return checkCatalog(c, now, confirmed, local.Catalog)
	}
	// Said apart: the member can choose this route again on the agent's page.
	if needsAWSProfile(c.Path, now) {
		return fmt.Errorf("%s needs an AWS profile, which a file cannot bring: %w", at, ErrNotRestorable)
	}
	for _, r := range items().Restore {
		if !slices.Equal(r.Path, c.Path) {
			continue
		}
		if r.Never || !r.holds(now, local) {
			break
		}
		// An item without one of the other two classes counts as member only.
		if r.Class != "ordinary" && r.Class != "careful" && !slices.Contains(confirmed, r.ID) {
			return fmt.Errorf("%s: %w", at, ErrUnconfirmed)
		}
		return nil
	}
	return fmt.Errorf("%s: %w", at, ErrNotRestorable)
}

// checkCatalog is the one preference that holds two items: whether opencode may be used ("off" or
// not) and what it is used with. Each one the change alters needs its confirmation.
func checkCatalog(c uiprefs.Change, now any, confirmed []string, meaning func(string) string) error {
	stored := ""
	if len(c.Was) > 0 {
		var v any
		if json.Unmarshal(c.Was, &v) == nil {
			stored, _ = v.(string)
		}
	}
	// Judged by what the stored value means, as the Agent and the screen read it.
	was := meaning(stored)
	var enabled, usage restoreRule
	for _, r := range items().Restore {
		if slices.Equal(r.Path, c.Path) {
			switch r.Values.Type {
			case "switch":
				enabled = r
			case "choice":
				usage = r
			}
		}
	}
	to, ok := now.(string)
	if !ok || enabled.ID == "" || usage.ID == "" || to != "off" && !slices.Contains(usage.Values.Of, now) {
		return fmt.Errorf("opencodeCatalog: %w", ErrNotRestorable)
	}
	var need []string
	if (was == "off") != (to == "off") {
		need = append(need, enabled.ID)
	}
	if to != "off" && to != was {
		need = append(need, usage.ID)
	}
	for _, id := range need {
		if !slices.Contains(confirmed, id) {
			return fmt.Errorf("%s: %w", id, ErrUnconfirmed)
		}
	}
	return nil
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

// What a model or effort name can look like. Which ones exist is read from the CLIs and their
// services at the time of a launch, which is where a name that does not fails.
var (
	modelName  = regexp.MustCompile(`^[A-Za-z0-9._:/@\[\]+-]{0,200}$`)
	effortName = regexp.MustCompile(`^[a-z-]{0,20}$`)
)

func (r restoreRule) holds(v any, local Local) bool {
	if r.JSON != "" && jsonKind(v) != r.JSON {
		return false
	}
	offered := func(v any) bool { return slices.ContainsFunc(r.Values.Of, func(o any) bool { return o == v }) }
	switch r.Values.Type {
	case "switch":
		return jsonKind(v) == "boolean"
	case "number":
		n, ok := v.(float64)
		if !ok || r.Values.Min != nil && n < *r.Values.Min || r.Values.Max != nil && n > *r.Values.Max {
			return false
		}
		if r.Values.Min == nil || r.Values.Step == nil {
			return true
		}
		steps := (n - *r.Values.Min) / *r.Values.Step
		return math.Abs(steps-math.Round(steps)) < 1e-6
	case "text":
		return jsonKind(v) == "string"
	case "choice":
		return offered(v)
	case "order":
		all, ok := v.([]any)
		return ok && !slices.ContainsFunc(all, func(e any) bool { return jsonKind(e) != "string" || !offered(e) })
	case "live":
		if r.Path[len(r.Path)-1] == "route" {
			return len(r.Path) == 3 && isRoute(r.Path[1], v, local.RoutesOf)
		}
		s, ok := v.(string)
		if r.Path[len(r.Path)-1] == "effort" {
			return ok && effortName.MatchString(s)
		}
		return ok && modelName.MatchString(s)
	case "list":
		return listHolds(r.Path[0], v, r.Values.Of)
	}
	return false
}

// listHolds knows each list by name: one it does not know is not restored.
func listHolds(key string, v any, offered []any) bool {
	isString := func(e any) bool { return jsonKind(e) == "string" }
	each := func(ok func(any) bool) bool {
		m, is := v.(map[string]any)
		if !is {
			return false
		}
		for _, e := range m {
			if !ok(e) {
				return false
			}
		}
		return true
	}
	switch key {
	case "claudeCustomModels":
		all, ok := v.([]any)
		return ok && !slices.ContainsFunc(all, func(e any) bool {
			s, ok := e.(string)
			return !ok || s == "" || !modelName.MatchString(s)
		})
	case "keybindings", "ssmHostColors":
		return each(isString)
	case "ttsVoicePool":
		return each(func(e any) bool {
			m, ok := e.(map[string]any)
			for k, x := range m {
				want := map[string]string{"use": "boolean", "style": "string", "speed": "number"}[k]
				ok = ok && want != "" && jsonKind(x) == want && (k != "speed" || slices.Contains(offered, x))
			}
			return ok
		})
	}
	return false
}

// Normalize puts the route selections of a restore into the form routes reads them in, in place.
// Called once, before CheckRestore, so that every check and the write see the same value: one check
// trimming and another not lets a padded name through.
func Normalize(prefs []uiprefs.Change) {
	for i, c := range prefs {
		var m map[string]any
		if !isRoutePath(c.Path) || json.Unmarshal(c.Now, &m) != nil {
			continue
		}
		for k, v := range m {
			if s, ok := v.(string); ok {
				m[k] = strings.TrimSpace(s)
			}
		}
		if b, err := json.Marshal(m); err == nil {
			prefs[i].Now = b
		}
	}
}

func isRoutePath(path []string) bool {
	return len(path) == 3 && path[0] == "agentLaunchDefaults" && path[2] == "route"
}

// needsAWSProfile reports a default route that runs on an AWS profile: without its connection a
// launch fails.
func needsAWSProfile(path []string, v any) bool {
	if !isRoutePath(path) {
		return false
	}
	m, _ := v.(map[string]any)
	id, _ := m["route"].(string)
	r, known := routes.Lookup(id)
	return known && r.Credential == routes.TierAWSProfile
}

// isRoute is {route} naming a route this agent can run on. A connection is an id of the member's own
// that nothing here can check, so a route with one is not restored.
func isRoute(kind string, v any, routesOf func(string) []string) bool {
	m, ok := v.(map[string]any)
	id, isString := m["route"].(string)
	if !ok || !isString || len(m) != 1 {
		return false
	}
	code, err := routes.CheckStatic(kind, &routes.Selection{Route: id}, routesOf(kind))
	return code == "" && err == nil
}

// Preserves reports whether the copy made of before keeps every value the write to after replaces:
// the copy leaves out a field the secret scan flags, and that one must then stay as it is.
func Preserves(before, after State) bool {
	prefs, in := held(before)
	next, nextIn := held(after)
	for k, v := range prefs {
		if !reflect.DeepEqual(v, next[k]) && flagged(k, v) {
			return false
		}
	}
	return in.Text == nil || reflect.DeepEqual(in.Text, nextIn.Text) || !memoryx.LooksSecret(*in.Text)
}
