package chatx

// What "recommended" resolves to, decided here and nowhere else (Issue #972). The Console used
// to carry its own copy of these rules (aiModelRow.tsx's recommendedModelId) to draw
// "推奨（現在: X）"; the two drifted, so it now draws X from RecommendedModels via
// GET /agents/{kind}/models instead of re-deriving it.
//
// Two rules, by what the tier needs (docs/log/84):
//
//   - short (titles, branch names, reply chips) — the CHEAPEST model the account lists, ranked
//     by the models.dev list price (modelListPrice). Any model will do for a label, so price is
//     the whole question, and ranking the live catalog follows every new generation without a
//     source edit: the fixed ids and name markers ("mini", "flash") this replaced had gone
//     stale — codex's catalog no longer lists any "mini", so its short tier ran on whatever
//     the CLI defaulted to.
//   - chat / prose — a fixed tier by NAME, newest version first (codex: the newest "-luna").
//     Quality matters there, and a price ranking would quietly pick the weakest model.
//
// What is never recommended differs by rule, on purpose: codex's own `upgrade` (retiring) notice
// excludes a model from both; models.dev's `status: deprecated` only from the short tier's price
// ranking (a deprecated row has no usable price). codex's catalog is the authority for what
// codex serves, and models.dev's openai rows describe the API, not the ChatGPT-backed CLI.
//
// Every rule degrades to the fixed id it replaced when the catalog or the prices are missing,
// so no price data means today's behaviour, never an empty pick where there used to be one.

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/agy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/codex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/muse"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/uiprefs"
)

// The live catalogs the rules read. Variables so this package's tests can answer for them: the
// real ones exec the CLI, and a test that did so would pass or fail by what is installed on the
// machine running it (memory: test-path-leaks-real-binary).
var (
	codexModels    = codex.Models
	codexRetiring  = codex.Retiring
	agyModels      = agy.Models
	museSafeModels = muse.SafeExecModels
)

// visibility is one reading of the hidden-models setting, applied to candidates: the saved one
// (prefsVisibility — the run paths), or a list a request supplies (explicitVisibility — the
// Console asking for its current, possibly unsaved, setting). Rules take it as a parameter so
// one answer is computed against one reading throughout.
type visibility struct {
	explicit     bool
	hidden       []string // effective list (fail-safe applied) when explicit
	claudeCustom []string // claude's registered models when explicit
}

var prefsVisibility = visibility{}

func explicitVisibility(kind string, raw, claudeCustom []string) visibility {
	return visibility{explicit: true, hidden: deps.EffectiveHidden(kind, raw, claudeCustom), claudeCustom: claudeCustom}
}

// claudeCustomModels is the registered-models list this reading was computed with.
func (v visibility) claudeCustomModels() []string {
	if !v.explicit {
		return uiprefs.ClaudeCustomModels()
	}
	return v.claudeCustom
}

func (v visibility) model(kind, m string) string {
	if !v.explicit {
		return visibleModel(kind, m)
	}
	if deps.ModelHiddenIn(v.hidden, m) {
		return ""
	}
	return m
}

func (v visibility) ids(kind string, ids []string) []string {
	if !v.explicit {
		return visibleModelIDs(kind, ids)
	}
	return slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return deps.ModelHiddenIn(v.hidden, id) })
}

func (v visibility) list(kind string, l []agents.ModelChoice) []agents.ModelChoice {
	if !v.explicit {
		return filterVisibleModels(kind, l)
	}
	return slices.DeleteFunc(slices.Clone(l), func(c agents.ModelChoice) bool { return deps.ModelHiddenIn(v.hidden, c.ID) })
}

// RecommendedSet is what "recommended" resolves to for one kind, per tier — exactly the ids the
// run paths pass as --model ("" = no flag, the CLI's own default).
type RecommendedSet struct {
	Chat  string `json:"chat"`
	Prose string `json:"prose"`
	Short string `json:"short"`
}

// RecommendedModels answers for GET /agents/{kind}/models. It calls the same functions the run
// paths call, so the screen cannot show one model while another runs.
func RecommendedModels(kind string) RecommendedSet {
	return recommendedModels(prefsVisibility, kind)
}

// RecommendedModelsWithHidden answers for a hidden-models list and claude's registered models the
// caller supplies (raw, as the Console holds them) instead of the ones saved in ui-prefs — GET
// /agents/{kind}/models?hidden=…&custom=….
// The Console asks with its current setting, so the answer is exactly for what its screen shows,
// whether or not its debounced save has reached this Agent yet (#972 review, rounds 3–5: every
// scheme that matched a saved-prefs answer to the screen's setting after the fact had a race).
func RecommendedModelsWithHidden(kind string, raw, claudeCustom []string) RecommendedSet {
	return recommendedModels(explicitVisibility(kind, raw, claudeCustom), kind)
}

func recommendedModels(v visibility, kind string) RecommendedSet {
	chat := recommendedAssistantModelV(v, kind)
	if kind == session.KindMuse {
		// museChatModel's own fallback: the newest non-contributor row (ADR 0095 P2-21).
		chat = museSafeOneShotModel(v)
	}
	return RecommendedSet{
		Chat:  chat,
		Prose: recommendedOneShotModelV(v, kind, OneShotProse),
		Short: recommendedOneShotModelV(v, kind, OneShotShort),
	}
}

// museSafeOneShotModel is the model a muse one-shot or chat turn runs on when the member chose
// none: the newest non-contributor row they have not hidden. "" when every safe row is hidden or
// the catalog is unreadable — the caller refuses then, because the alternative is the
// contributor row (clamp 8), which "models not to use" must not push AF into choosing.
func museSafeOneShotModel(v visibility) string {
	for _, id := range museSafeModels() {
		if m := v.model(session.KindMuse, id); m != "" {
			return m
		}
	}
	return ""
}

// claude's tier aliases in the order each purpose prefers them. claude has no "let the CLI pick"
// entry the member could see (its picker is the four aliases), and its chat always passes
// --model, so a hidden first choice moves to the next tier rather than to an unnamed CLI default
// that may itself be the hidden model (#972 review, round 4). Hiding all four is ignored by the
// hidden-models fail-safe (model_deny.go), so the first one is always the answer then.
var (
	claudeChatTiers  = []string{"sonnet", "opus", "haiku", "fable"}
	claudeShortTiers = []string{"haiku", "sonnet", "opus", "fable"}
)

// With every alias hidden, the fail-safe keeps the list in force only while a registered model
// is left (sessionx.EffectiveHidden), so that model is the answer — never a hidden alias (#972
// review, round 6). tiers[0] remains only for a state no reading of the setting produces.
func claudeFirstVisible(v visibility, tiers []string) string {
	for _, t := range tiers {
		if m := v.model(session.KindClaude, t); m != "" {
			return m
		}
	}
	for _, id := range v.claudeCustomModels() {
		if m := v.model(session.KindClaude, id); m != "" {
			return m
		}
	}
	return tiers[0]
}

// codexRecommendIDs is codex's live catalog as a recommendation may use it: minus hidden models
// and minus the ones codex itself announces are retiring. listed says whether the catalog could
// be read at all — an empty result from a readable catalog means "nothing qualifies", which must
// not be answered with a fixed id that may be retiring or absent (#972 review, round 2).
func codexRecommendIDs(v visibility) (ids []string, listed bool) {
	list := codexModels()
	// nil = never read (codex.Models returns its last good list, nil before the first); a read
	// that succeeded with nothing to list is an empty non-nil slice — still "listed", where the
	// fixed id must not come back (#972 review, round 3).
	ids = v.ids(session.KindCodex, modelChoiceIDs(list))
	return slices.DeleteFunc(ids, codexRetiring), list != nil
}

// codexNewestLuna is codex's chat / prose recommendation: the newest "-luna" in the catalog,
// "" when the catalog lists none that qualifies, and the fixed defaultCodexChatModel only when
// the catalog cannot be read (the CLI not logged in yet, say).
func codexNewestLuna(v visibility) string {
	ids, listed := codexRecommendIDs(v)
	if m := newestTierModel(ids, "gpt-", "luna"); m != "" || listed {
		return m
	}
	return v.model(session.KindCodex, defaultCodexChatModel)
}

// agyRecommendIDs is agy's live catalog minus hidden models.
func agyRecommendIDs(v visibility) []string {
	return v.ids(session.KindAgy, modelChoiceIDs(agyModels()))
}

// agyNamedModel resolves a fixed agy model NAME (defaultAgyChatModel, a catalog id; an override may
// be a display name) to the id the live catalog lists it under. agy ≥1.1.19 lists "<id>\t<display name>"
// (gemini-3.5-flash-medium / "Gemini 3.5 Flash (Medium)"), and the run path passes only
// catalog ids as --model (agyChatModel) — so answering with the display name showed "Gemini 3.5
// Flash (Medium)" while the CLI default ran (#972 review, round 2). A readable catalog without
// that model falls back to the newest row of the same family (newestAgyFamilyModel), then ""
// (the CLI default, which is what runs); an unreadable one keeps the name, as before, which older
// agy builds accept as-is.
func agyNamedModel(v visibility, name string) string {
	return agyNamedModelIn(v, agyModels(), name)
}

// agyNamedModelIn is agyNamedModel against a catalog the caller already read, so one decision
// costs one read (agy.Models may spawn the CLI for 15 s when its cache is stale).
func agyNamedModelIn(v visibility, all []agents.ModelChoice, name string) string {
	if len(all) == 0 {
		return v.model(session.KindAgy, name)
	}
	visible := v.list(session.KindAgy, all)
	for _, m := range visible {
		if strings.EqualFold(m.ID, name) || strings.EqualFold(m.Label, name) {
			return m.ID
		}
	}
	return newestAgyFamilyModel(visible, name)
}

// agyVersionRe finds the version in an agy model id or display name: the first number standing
// on its own ("Gemini 3.8 Flash", "gemini-3.8-flash-low"). A number glued to letters is part of
// the name, not a version — gpt-oss-20b and gpt-oss-120b are different models, not two releases
// of one — and every number after the version must match exactly, so "4-5" and "4-6" style ids
// are never treated as one family.
var agyVersionRe = regexp.MustCompile(`(^|[^0-9A-Za-z.])(\d+(?:\.\d+)*)([^0-9A-Za-z.]|$)`)

// agyFamily is s with its version replaced by "#", lower-cased, and the version itself; ok is
// false when s carries no version.
func agyFamily(s string) (family string, ver []int, ok bool) {
	loc := agyVersionRe.FindStringSubmatchIndex(s)
	if loc == nil {
		return "", nil, false
	}
	family = strings.ToLower(s[:loc[4]] + "#" + s[loc[5]:])
	return family, agyVersion(s[loc[4]:loc[5]]), true
}

// newestAgyFamilyModel answers the newest catalog row that is name with only its version
// number changed — "Gemini 3.5 Flash (Medium)" finds "Gemini 3.8 Flash (Medium)", and the id
// "gemini-3.5-flash-medium" finds "gemini-3.8-flash-medium" — and "" when there is none.
//
// Without it a version bump upstream silently moved agy one-shots and chats onto the CLI's own
// default, both for the built-in pick and for a model the member chose in Settings: measured
// 2026-11-09, agy 1.5.3 listed 3.8 Flash only, its default was Gemini 4 Argon, whose separate
// small quota ran out after a day of mirror translations while Flash still had most of its own.
// agyStripVersion removes the standalone generation/version token from an agy model id or display
// name so a stored pre-1.6.1 display name ("Gemini 4 Hydrogen (Medium)") still matches a
// generation-less catalog label ("Gemini Hydrogen (Medium)").
func agyStripVersion(s string) string {
	loc := agyVersionRe.FindStringSubmatchIndex(s)
	if loc == nil {
		return strings.ToLower(strings.TrimSpace(s))
	}
	before := s[:loc[4]]
	after := s[loc[5]:]
	if before != "" && after != "" && before[len(before)-1] == after[0] && (after[0] == ' ' || after[0] == '-' || after[0] == '_') {
		after = after[1:]
	}
	return strings.ToLower(strings.TrimSpace(before + after))
}

func newestAgyFamilyModel(catalog []agents.ModelChoice, name string) string {
	if want, _, ok := agyFamily(name); ok {
		best, bestVer := "", []int(nil)
		for _, m := range catalog {
			var ver []int
			if f, v, ok := agyFamily(m.Label); ok && f == want {
				ver = v
			} else if f, v, ok := agyFamily(m.ID); ok && f == want {
				ver = v
			} else {
				continue
			}
			if best == "" || slices.Compare(ver, bestVer) > 0 {
				best, bestVer = m.ID, ver
			}
		}
		if best != "" {
			return best
		}
	}
	wantStripped := agyStripVersion(name)
	if wantStripped == "" {
		return ""
	}
	best, bestVer := "", []int(nil)
	for _, m := range catalog {
		if agyStripVersion(m.Label) != wantStripped && agyStripVersion(m.ID) != wantStripped {
			continue
		}
		var ver []int
		if _, v, ok := agyFamily(m.ID); ok {
			ver = v
		} else if _, v, ok := agyFamily(m.Label); ok {
			ver = v
		}
		if best == "" || slices.Compare(ver, bestVer) > 0 {
			best, bestVer = m.ID, ver
		}
	}
	return best
}

func agyVersion(s string) []int {
	var out []int
	for _, p := range strings.Split(s, ".") {
		n, _ := strconv.Atoi(p)
		out = append(out, n)
	}
	return out
}

// cheapestListedModel returns the id in ids with the lowest modelListPrice, "" when none is
// priced. Ties (agy lists one model once per reasoning effort, all at one price) go to the
// lowest effort — a label needs no reasoning — and then to catalog order, so the answer does
// not wander between calls.
func cheapestListedModel(kind string, ids []string) string {
	best, bestPrice, bestEffort := "", 0.0, 0
	for _, id := range ids {
		if id == "" {
			continue
		}
		p, ok := modelListPrice(kind, id)
		if !ok {
			continue
		}
		e := effortRank(id)
		if best == "" || p < bestPrice || (p == bestPrice && e < bestEffort) {
			best, bestPrice, bestEffort = id, p, e
		}
	}
	return best
}

// CheapestAgyModel is the cheapest priced model in list that "Models to exclude" leaves, ""
// when none is priced: the agy image route's driver once its pin is no longer listed
// (imagegen.AgyFallbackDriver). Unlike the short tier it never falls back to the chat pin — a
// driver with nothing cheap to name leaves the choice to agy's own default.
func CheapestAgyModel(list []agents.ModelChoice) string {
	return cheapestListedModel(session.KindAgy, prefsVisibility.ids(session.KindAgy, modelChoiceIDs(list)))
}

// agyEffortRank is effortRank of an agy row, read from its id and, when the id names no effort,
// from its display name ("Gemini 4 Neon (Medium)").
func agyEffortRank(c agents.ModelChoice) int {
	if e := effortRank(c.ID); e != effortRank("") {
		return e
	}
	return effortRank(c.Label)
}

// effortRank orders effort variants of one model, lowest first; an id naming no effort sits in
// the middle.
func effortRank(id string) int {
	s := strings.ToLower(id)
	switch {
	case strings.Contains(s, "minimal"):
		return 0
	case strings.Contains(s, "low"):
		return 1
	case strings.Contains(s, "medium"):
		return 3
	case strings.Contains(s, "high"):
		return 4
	}
	return 2
}

// newestTierModel is codex.NewestTierModel; see there.
func newestTierModel(ids []string, prefix, tier string) string {
	return codex.NewestTierModel(ids, prefix, tier)
}
