// Package modelfallback owns every concrete model id the Agent pins in code. Each one is a
// fallback or a fixed preference that the live catalog cannot supply, and each will go stale
// when the vendor moves on — so they live here, with who owns them, where the value came
// from and why discovery cannot provide it, instead of scattered through the features.
//
// scripts/model-id-lint fails CI on a model-id-shaped literal anywhere else in the Go
// modules. Adding an id: put a constant and an Entries row here, and read the constant from
// the feature. The precedence around each value (environment override, user settings,
// catalog) stays with the caller; this package only names the value.
package modelfallback

// Assistant chat (internal/chatx). The user's per-assistant model and Settings > Assistant
// models always win; these apply only when nothing is pinned.
const (
	// ChatClaude is the assistant chat's claude model when nothing pins one. Overridden
	// deployment-wide by AF_CHAT_MODEL.
	ChatClaude = "claude-sonnet-5"
	// ChatCodex is the codex assistant default when the live catalog cannot be read; with a
	// catalog the newest "-luna" it lists is used instead.
	ChatCodex = "gpt-6-luna"
	// ChatOpencode is the opencode assistant default for an account that does not list
	// ChatOpencodeGo: a free model every opencode account can run.
	ChatOpencode = "opencode/nemotron-3-ultra-free"
	// ChatOpencodeGo is preferred over ChatOpencode only when the account's catalog lists it
	// (an OpenCode Go subscription).
	ChatOpencodeGo = "opencode-go/glm-5.2"
	// OneShotOpencodeGo is the opencode pick for one-shot calls (titles, reply chips) when
	// the account's catalog lists it; otherwise the CLI's own default runs.
	OneShotOpencodeGo = "opencode-go/deepseek-v4-flash"
	// ChatAgy is the agy assistant default, as the catalog id `agy models` lists. It is an id
	// and not a display name because the id is what --model takes and the label is not stable:
	// agy 1.6.1 dropped the generation from every label ("Gemini 4 Hydrogen (Medium)" became
	// "Gemini Hydrogen (Medium)") while the id kept it. When the live catalog no longer lists
	// it, the newest row differing only in its version number is used
	// (chatx.newestAgyFamilyModel), and with none of those agy's own default runs.
	ChatAgy = "gemini-4-hydrogen-medium"
)

// Image generation (internal/imagegen). The agy id is the DRIVER model of the turn, not the
// image model, which the CLI's built-in tool chooses itself. The codex route has no pin of its
// own: it takes the newest "-luna" the signed-in account lists and falls back to ChatCodex.
const (
	// ImagegenAgyDriver is overridden deployment-wide by AF_IMAGEGEN_AGY_MODEL.
	ImagegenAgyDriver = "gemini-4-hydrogen-low"
)

// PiGeminiPreview is the sole model accepted for the measured Gemini preview.
const PiGeminiPreview = "google/gemini-4-hydrogen"

// PiOpenAIPreview is the model covered by the pinned Pi OpenAI API contract.
const PiOpenAIPreview = "openai/gpt-6-luna"

// Entry documents one pinned id.
type Entry struct {
	ID string
	// Kind is the agent kind whose CLI receives the id.
	Kind string
	// Owner is the feature that reads it — the place to ask before changing it.
	Owner string
	// Source is where the value came from.
	Source string
	// WhyNotDiscovered says why the live catalog cannot supply it.
	WhyNotDiscovered string
}

// Entries lists every constant above. A test keeps it complete and filled in.
var Entries = []Entry{
	{
		ID: PiGeminiPreview, Kind: "pi", Owner: "Managed Pi Gemini preview (pi.ListModels)",
		Source:           "the hosted Gemini API acceptance probe on Pi 1.10.0 (docs/log/142 and #6763)",
		WhyNotDiscovered: "the preview exposes only its measured candidate; catalog membership does not establish route acceptance",
	},
	{
		ID: PiOpenAIPreview, Kind: "pi", Owner: "Managed Pi OpenAI API preview (pi.ListModels)",
		Source:           "pinned Pi RPC model enumeration",
		WhyNotDiscovered: "the preview limits launches to the candidate covered by the RPC contract",
	},
	{
		ID: ChatClaude, Kind: "claude", Owner: "assistant chat (chatx.chatModel)",
		Source: "product choice: Sonnet keeps assistant chats fast and cheap (feat(chat) 63e6775b7)",
		WhyNotDiscovered: "Claude Code over OAuth has no account-linked catalog; the launch picker only offers tier aliases, " +
			"and a conversation snapshots a concrete id",
	},
	{
		ID: ChatCodex, Kind: "codex", Owner: "assistant chat (chatx.codexNewestLuna) and the codex image route's last-resort driver (imagegen.codexDriver)",
		Source:           "product choice: the high-volume Luna tier for conversation, at the newest generation (gpt-6-luna lists at half of gpt-5.6-luna on input)",
		WhyNotDiscovered: "used only when the codex catalog cannot be read; with a catalog the newest -luna it lists wins (#972)",
	},
	{
		ID: ChatOpencode, Kind: "opencode", Owner: "assistant chat (chatx.recommendedAssistantModelV)",
		Source:           "product choice: a free model every opencode account can run (feat(chat) 172c907f9)",
		WhyNotDiscovered: "the catalog lists models but says nothing about which one suits chat or is an entitlement",
	},
	{
		ID: ChatOpencodeGo, Kind: "opencode", Owner: "assistant chat (chatx.recommendedAssistantModelV)",
		Source:           "product choice for OpenCode Go accounts (feat(chat) 5a28f6c32)",
		WhyNotDiscovered: "a preference among listed models; the catalog has no notion of a recommended row",
	},
	{
		ID: OneShotOpencodeGo, Kind: "opencode", Owner: "one-shot calls: titles, branch names, reply chips (chatx.oneShotRecommendation)",
		Source: "product choice for OpenCode Go accounts (feat(chat) 5a28f6c32)",
		WhyNotDiscovered: "opencode is deliberately not price-ranked: its cheapest rows are short-lived -free promotions " +
			"that are listed but not entitlements",
	},
	{
		ID: ChatAgy, Kind: "agy", Owner: "assistant chat and agy one-shot fallback (chatx.agyNamedModel)",
		Source: "product choice: the Gemini Flash line was the quota-cheapest agy model on Starter (docs/log/32 Track D); " +
			"agy 1.5.21 dropped it, and Hydrogen is taken as its successor without a quota measurement (#5655)",
		WhyNotDiscovered: "a preference among listed models; when the catalog no longer lists it, the newest row of the same family runs",
	},
	{
		ID: ImagegenAgyDriver, Kind: "agy", Owner: "image generation, agy route (imagegen.newAgyProvider)",
		Source: "measured 2026-09-07 with agy 1.1.5 on gemini-3.8-flash-low, the cheapest capable driver (ADR 0069); " +
			"agy 1.5.21 dropped that id, and the Hydrogen low tier replaces it without an image run (#5655)",
		WhyNotDiscovered: "the catalog does not say which model can drive the built-in image tool",
	},
}

// Is reports whether id is one of the pinned values above.
func Is(id string) bool {
	for _, e := range Entries {
		if e.ID == id {
			return true
		}
	}
	return false
}
