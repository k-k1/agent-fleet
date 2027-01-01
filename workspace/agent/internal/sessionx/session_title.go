// Auto session-title suggestion: once a session has had a couple of exchanges and
// still has no user-set title, a headless `claude -p` call proposes a short title, in
// the Console's display language at that moment (titleLang). The Console shows it as a
// dismissible banner; accepting or
// dismissing latches SuggestedTitleDismissed so a session is offered one at most
// once (v1 has no re-suggestion loop). Gated globally by the AgentsTab session
// "auto title suggestion" (タイトル自動提案) toggle (autoTitleSuggestEnabled, ui_prefs.go).

package sessionx

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/imagegen"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/uiprefs"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

const (
	// minTitleSuggestTurns ≈ "a couple of exchanges" (2 user + 2 assistant turns).
	minTitleSuggestTurns = 4
	// titleIdleThreshold: wait this long after the transcript's last write before
	// generating, so we capture the conversation's settled shape rather than a
	// mid-turn/mid-tool-call snapshot (claude appends the assistant line, then
	// tool_use/tool_result lines, in quick succession within one logical turn).
	titleIdleThreshold = 45 * time.Second
	// titleGenBackoff is the first wait after a failed automatic generation; each further
	// consecutive failure doubles it up to titleGenBackoffMax. Without a wait, a poll every
	// 1.2-3s would retry on every tick forever; without growth, a transcript the model will not
	// title (a content-dependent refusal) cost one call every 5 minutes for as long as the
	// Console stayed open (#2061).
	titleGenBackoff    = 5 * time.Minute
	titleGenBackoffMax = 2 * time.Hour
	// SyncSuggestBudget bounds a suggestion the Console waits for in one silent request: the
	// AWS ingress drops a request that has sent no byte for idle_timeout.timeout_seconds (60 s,
	// deploy/aws/ecs/cfn/30-ingress.yaml), so a model answering at 59 s succeeded here and
	// reached the browser as a gateway error. The margin covers the CP hop in between.
	// TestSyncSuggestBudgetStaysUnderTheIngressIdleTimeout reads the YAML and pins the relation.
	SyncSuggestBudget   = 45 * time.Second
	TitleSuggestTimeout = SyncSuggestBudget
	// autoTitleGenTimeout bounds the background generation (generateSessionTitle), which no
	// request waits on, so the ingress budget above does not apply to it.
	autoTitleGenTimeout = 60 * time.Second
)

// titleGenState tracks, per session name, whether a generation is currently running,
// when the next automatic attempt may start after failures, and how many turns the
// conversation had when it last failed. In-memory only — reset on Agent restart, which just
// means one extra attempt after a restart; harmless.
var (
	titleGenMu    sync.Mutex
	titleGenState = map[string]titleGenEntry{}
)

type titleGenEntry struct {
	inFlight    bool
	nextAttempt time.Time
	fails       int // consecutive automatic failures; sets the backoff length
	failSize    int // transcript size (see titleGenReady) at the last failure
}

// titleGenReady is the cheap (no parse) pre-check called before the expensive full-
// transcript parse, so a session whose generation is running or in backoff never
// pays for a re-parse it can't use. size is any cheap monotonic measure of the transcript (line
// or turn count — the caller's own, used consistently for one session): one larger than at the
// last failure is new input, so it passes even inside the backoff.
func titleGenReady(name string, size int) bool {
	titleGenMu.Lock()
	defer titleGenMu.Unlock()
	e := titleGenState[name]
	return !e.inFlight && (time.Now().After(e.nextAttempt) || size > e.failSize)
}

// titleGenClaim atomically re-checks + claims for the automatic trigger, closing the race
// between two concurrent polls (the Console's 1.2s tick can overlap a slow LLM call) both
// passing titleGenReady and both spawning a generation. A transcript that has grown since
// the last failure starts the backoff over, deadline included: new turns are new input for the
// model. The reset happens once — the next failure records the new size.
func titleGenClaim(name string, size int) bool {
	titleGenMu.Lock()
	defer titleGenMu.Unlock()
	e := titleGenState[name]
	grown := size > e.failSize
	if e.inFlight || (!time.Now().After(e.nextAttempt) && !grown) {
		return false
	}
	if grown {
		e.fails, e.nextAttempt = 0, time.Time{}
	}
	e.inFlight = true
	titleGenState[name] = e
	return true
}

// titleGenClaimManual claims for a user's button press. It refuses only a generation that is
// really running: the failure backoff throttles the automatic trigger, and a person asking
// again must never be told "already in progress" about a wait they cannot see.
func titleGenClaimManual(name string) bool {
	titleGenMu.Lock()
	defer titleGenMu.Unlock()
	e := titleGenState[name]
	if e.inFlight {
		return false
	}
	e.inFlight = true
	titleGenState[name] = e
	return true
}

// titleGenDone releases an automatic claim; a failure doubles the wait (capped).
func titleGenDone(name string, ok bool, size int) {
	titleGenMu.Lock()
	defer titleGenMu.Unlock()
	e := titleGenState[name]
	e.inFlight = false
	if ok {
		e.fails, e.nextAttempt = 0, time.Time{}
	} else {
		wait := titleGenBackoff
		for i := 0; i < e.fails && wait < titleGenBackoffMax; i++ {
			wait *= 2
		}
		e.fails++
		e.failSize = size
		e.nextAttempt = time.Now().Add(min(wait, titleGenBackoffMax))
	}
	titleGenState[name] = e
}

// titleGenReleaseManual releases a manual claim. A success clears the backoff (the model can
// title this conversation after all); a failure leaves the automatic schedule untouched.
func titleGenReleaseManual(name string, ok bool) {
	titleGenMu.Lock()
	defer titleGenMu.Unlock()
	e := titleGenState[name]
	e.inFlight = false
	if ok {
		e.fails, e.nextAttempt = 0, time.Time{}
	}
	titleGenState[name] = e
}

// maybeSuggestTitle is the shared trigger for both /messages paths (claude's line-
// cursor path and the generic codex/opencode path both already parse turns every
// poll — this reuses that instead of adding a server-side ticker; no periodic
// goroutine exists anywhere else in this package). Callers must have already
// checked the cheap session.Meta fields (Title == "", SuggestedTitle == "",
// !SuggestedTitleDismissed) and autoTitleSuggestEnabled() before computing turns.
func maybeSuggestTitle(name string, turns []transcript.Turn, idleFor time.Duration, size int) {
	if len(withoutStudioPersona(turns)) < minTitleSuggestTurns || idleFor < titleIdleThreshold {
		return
	}
	if !titleGenClaim(name, size) {
		return
	}
	go generateSessionTitle(name, turns, size)
}

// generateSessionTitle runs off the request goroutine so it never blocks a poll. It
// re-reads the meta itself (not the caller's snapshot) because the LLM call can take
// tens of seconds, during which the user may have set a title / the suggestion may
// already have been resolved.
func generateSessionTitle(name string, turns []transcript.Turn, size int) {
	ok := false
	defer func() { titleGenDone(name, ok, size) }()
	turns = slices.Clone(turns) // the caller may still be writing them out
	tagInjectedTurns(name, turns)

	ctx, cancel := context.WithTimeout(context.Background(), autoTitleGenTimeout)
	defer cancel()
	ctx = usagex.WithTag(ctx, usagex.Tag{Feature: usagex.FeatureTitleSession, Trigger: usagex.TriggerAuto, Ref: name})
	var item *session.WorkItemRef
	if m, found := session.ReadMeta(name); found {
		item = m.WorkItem
	}
	title, err := titleSuggestLLM(ctx, withWorkItemTurn(turns, item))
	if err != nil || title == "" {
		// ok stays false -> backoff before the next attempt. Never log err: provider errors
		// can carry the model's reply or CLI stderr, which may quote the conversation. An
		// empty title is already logged with the reply length.
		if err != nil {
			log.Printf("title: automatic suggestion for %s failed (%s)", name, titleFailClass(ctx, err))
		}
		return
	}
	ok = true

	// Gone, or resolved by the user while we were generating: write nothing. Under the meta
	// lock, so a lock or a delete that landed during the seconds of generation is not undone.
	UpdateSessionMeta(name, func(m *session.Meta) bool {
		if m.Title != "" || m.SuggestedTitle != "" || m.SuggestedTitleDismissed {
			return false
		}
		m.SuggestedTitle = withWorkItemKey(title, m.WorkItem)
		return true
	})
}

// titleFailClass is the only description of a failure that reaches the log.
func titleFailClass(ctx context.Context, err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "canceled"
	}
	return "provider error"
}

// titleLang picks the language the suggested title is WRITTEN in: the Console display
// language (ui-prefs "locale", Settings > Display language), read live at generation time.
//
// A title is stored text read by this one user in their own session list, so per ADR
// 0033 the deciding axis is "who reads it" — hence the UI language, not the
// conversation's language (an English speaker debugging a Japanese codebase still wants
// an English list). Deliberately NOT retroactive: switching the language later leaves
// existing titles alone (they are the user's data, and re-suggesting is a user action —
// the rename dialog's "ask the AI" (AI に提案してもらう) button regenerates in the new
// language on demand).
func titleLang() string { return uiprefs.Locale() }

// TitleSuggestPersona keeps the headless call laser-focused: no preamble, no quoting, a
// single short line. Third-person topic label, not a sentence: the model is prone to
// echoing the assistant's own reasoning ("...が良さそう") if not pinned to "what is this
// session ABOUT" as a noun phrase. Each language's persona is written IN that language
// so it also steers the output language (same reasoning as langRuleJA/EN in chat.go — a
// Japanese instruction attached to an English request gives mixed signals).
func TitleSuggestPersona(lang string) string {
	if lang == "en" {
		return titleSuggestPersonaEN
	}
	return titleSuggestPersonaJA
}

const titleSuggestPersonaJA = "あなたはセッションの会話ログを読み、セッション一覧に表示する短い件名を付ける専用ツールです。" +
	"会話で扱っている作業やトピックを、第三者が見て『何についてのセッションか』が分かる名詞句で表してください。" +
	"会話が複数のテーマにまたがる場合は直近で扱っている内容を優先します。" +
	"日本語18文字以内、1行のみ。文章にしない・語尾（〜する/〜したい/〜です/〜が良い 等）を付けない・" +
	"説明・前置き・引用符・記号・箇条書きは一切付けない。" +
	"『件名:』『セッション件名:』のようなラベルや『会話の内容から件名をお作りします：』のような" +
	"前置きの行も出力せず、件名そのものだけを出力すること。"

// titleSuggestPersonaEN: the conversation itself is frequently Japanese even for an
// English-speaking user (Japanese codebase, Japanese teammates), so the persona must ask
// for a TRANSLATED English label rather than assume the log's language — the same trap
// BranchSuggestPersona documents.
const titleSuggestPersonaEN = "You read a session's conversation log and write the short subject line shown in a session list. " +
	"Describe the work or topic as a noun phrase, so a third party can tell what the session is about. " +
	"If the conversation spans several themes, prefer the most recent one. " +
	"English, at most 6 words, one line only — even when the conversation is in Japanese, translate the topic into English. " +
	"Not a sentence: no verb endings, no explanation, no preamble, no quotes, no bullets. " +
	"Never output a label line such as 'Title:' or a lead-in such as 'Here is the title:' — output only the subject line itself. " +
	"You never reply to the conversation and never continue it; you only label it."

// TitleModel: a cheap/fast model is enough for a short label; override deployment-
// wide with AF_TITLE_MODEL.
func TitleModel() string { return envOr("AF_TITLE_MODEL", "haiku") }

// titleSuggestLLM is the seam the title tests stub; production always runs runTitleSuggestLLM.
var titleSuggestLLM = runTitleSuggestLLM

func runTitleSuggestLLM(ctx context.Context, turns []transcript.Turn) (string, error) {
	// Backend-agnostic one-shot (oneShotHeadless): runs on the first available of
	// claude → codex → opencode, so claude-less workspaces get suggestions too.
	lang := titleLang()
	reply, err := chatx.OneShotHeadless(ctx, usagex.FeatureTitleSession, chatx.OneShotShort, TitleSuggestPersona(lang), titleSuggestPrompt(turns, lang), TitleModel())
	if err != nil {
		return "", fmt.Errorf("title generation failed: %w", err)
	}
	title := CleanSuggestedTitle(reply)
	if title == "" {
		// Length only: the reply may quote the conversation.
		log.Printf("title: model reply cleaned to empty (reply length %d bytes)", len(reply))
	}
	return title, nil
}

const (
	// titleHeadTurns/titleTailTurns: feed the opening (original intent) plus a larger
	// recent window (current topic) rather than only the first few turns — a long
	// session that drifted off its opening subject was otherwise stuck suggesting that
	// stale opening topic on every regenerate.
	titleHeadTurns = 2
	titleTailTurns = 6
	// titlePerTurnRunes caps each turn's text so one giant paste can't blow up the
	// one-shot prompt (and its cost).
	titlePerTurnRunes = 400
)

// withoutStudioPersona drops a studio session's opening exchange: the persona the pane sends as
// the first turn and the agent's greeting to it. Both describe the studio rather than the work, so
// with them in the window every studio session was titled "prompt drafting in the image studio".
func withoutStudioPersona(turns []transcript.Turn) []transcript.Turn {
	first := -1
	for i, t := range turns {
		if t.Sidechain || t.Compact {
			continue
		}
		if t.Role == "user" {
			first = i
		}
		break
	}
	if first < 0 || !imagegen.IsStudioPersona(turns[first].Text) {
		return turns
	}
	next := first + 1
	for next < len(turns) && turns[next].Role != "user" {
		next++
	}
	return append(append([]transcript.Turn{}, turns[:first]...), turns[next:]...)
}

// workItemTurnRole marks the synthetic turn withWorkItemTurn prepends. It is not a real role:
// writeConversationWindow prints it ahead of the windowed log and outside the head/tail count.
const workItemTurnRole = "work item"

// titleQueueTailTurns is the tail window of a queue run. An unattended implementer's later turns
// are mostly waiting on tests and review rounds, which describe the process, not the work, so the
// item (the session's intent) outweighs them.
const titleQueueTailTurns = 2

// titleRealTurns drops what carries no topic (studio persona, sidechains, compaction, empty
// turns) and reduces the first user turn to its payload when Agent Fleet composed it.
func titleRealTurns(turns []transcript.Turn) (real []transcript.Turn, queueRun bool) {
	turns = withoutStudioPersona(turns)
	real = make([]transcript.Turn, 0, len(turns))
	opening := true
	for _, t := range turns {
		// The studio's signal line is addressed to the agent (ADR 0100 decision 5); a title or a
		// branch name taken from it names the signal instead of the work.
		t.Text = imagegen.StripStudioSignal(t.Text)
		if t.Sidechain || t.Compact {
			continue
		}
		if t.Role == "user" && t.Project && t.Source == TurnSourceNotice {
			// A project's prompt with the Agent's own task names no work (projectPrompt.Opening).
			opening = false
			continue
		}
		if opening && t.Role == "user" {
			opening = false
			t.Text, queueRun = envelopePayload(t.Text)
		} else if t.Project && t.Role == "user" {
			// A first prompt that was sent again can come after other turns.
			t.Text, _ = envelopePayload(t.Text)
		}
		if t.Text == "" {
			continue
		}
		real = append(real, t)
	}
	return real, queueRun
}

// envelopePayload reduces an Agent Fleet-composed opening prompt to what names the work.
// Recognition is by the Agent's own envelope prefixes at the very start of the text, never by
// words a member could type: queueEnvelopeForged and its spawn/peer/mcp counterparts refuse a
// member prompt that opens with one. A queue delivery keeps only the items' quoted lines (the
// envelope, standing instruction, data label and ref note are boilerplate shared by every run of
// the queue); the others lose their envelope line. A project's block is dropped. Any other text is returned unchanged.
func envelopePayload(text string) (payload string, queue bool) {
	if first, rest, ok := strings.Cut(text, "\n"); ok && strings.HasPrefix(first, "[agent-fleet:spawn ") && strings.HasSuffix(first, "]") {
		if task := projectx.WithoutBlock(rest); task != rest {
			return task, false
		}
	}
	text = projectx.WithoutBlock(text)
	if strings.HasPrefix(text, queueEnvelopeOpen) {
		return queueItemsPayload(text), true
	}
	for _, open := range []string{"[agent-fleet:spawn ", "[agent-fleet:peer ", "[agent-fleet:mcp "} {
		if !strings.HasPrefix(text, open) {
			continue
		}
		if i := strings.Index(text, "] "); i > 0 && !strings.Contains(text[:i], "\n") {
			return strings.TrimSpace(text[i+2:]), false
		}
		return text, false
	}
	return text, false
}

// queueFileLineRe matches the line queueFileLine appends in place of items written to a file.
var queueFileLineRe = regexp.MustCompile(`^Queue items: \d+, written to `)

// lastLine returns the last non-blank line of text.
func lastLine(text string) string {
	text = strings.TrimRight(text, " \t\r\n")
	return text[strings.LastIndex(text, "\n")+1:]
}

// queueItemsPayload returns the quoted lines (queueQuote's "> " prefix) under each
// "--- item" header, which is where queueItemsSection puts a reference and the item body.
// The boilerplate before the first header, and the origin lines, are dropped. An items file
// leaves nothing: the prompt then holds no item text at all.
func queueItemsPayload(text string) string {
	// Items that went to a file leave the file line (queueFileLine) as the prompt's last line and no
	// data label at all, so a label the standing instruction quotes would be the only one found
	// below. The delivery form is decided here, from that last line. An item's own lines carry the
	// "> " prefix, so none of them can start with "Queue items: ".
	if queueFileLineRe.MatchString(lastLine(text)) {
		return ""
	}
	// Items follow the data label, which Agent Fleet writes after the member's standing
	// instruction. The last occurrence at a line start is the real one: the instruction may quote
	// anything, and an item's own lines carry the "> " prefix.
	i := strings.LastIndex(text, "\n"+queueDataLabel)
	if i < 0 {
		return ""
	}
	var out []string
	inItem := false
	for _, line := range strings.Split(text[i:], "\n") {
		switch {
		case strings.HasPrefix(line, "--- item "):
			inItem = true
		case inItem && line == ">":
			out = append(out, "")
		case inItem && strings.HasPrefix(line, "> "):
			out = append(out, strings.TrimPrefix(line, "> "))
		default:
			if line == "" {
				continue
			}
			inItem = false
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// withWorkItemTurn prepends the session's work item (key and title when known) so a run whose
// items went to a file, or whose prompt names no work, still gets a meaningful title.
func withWorkItemTurn(turns []transcript.Turn, item *session.WorkItemRef) []transcript.Turn {
	if item == nil || strings.TrimSpace(item.Key) == "" {
		return turns
	}
	// Drop a studio persona first: the synthetic turn would otherwise be the first turn
	// withoutStudioPersona sees and hide it.
	turns = withoutStudioPersona(turns)
	line := strings.TrimSpace(item.Key)
	if t := strings.TrimSpace(item.Title); t != "" {
		line += " " + t
	}
	return append([]transcript.Turn{{Role: workItemTurnRole, Text: line}}, turns...)
}

// titleSuggestPrompt feeds the opening and the most recent real exchanges (skipping
// sidechain/compaction/tool-only turns), weighting the recent topic — so the title
// tracks where the conversation is now, not just where it started.
func titleSuggestPrompt(turns []transcript.Turn, lang string) string {
	real, queueRun := titleRealTurns(turns)

	var b strings.Builder
	// Few-shot anchors the output as a noun-phrase topic label rather than a sentence
	// or the assistant's own reasoning.
	b.WriteString(TitleSuggestInstructions(lang))
	writeConversationWindow(&b, real, queueRun)
	b.WriteString(TitleSuggestFooter(lang))
	return b.String()
}

// TitleSuggestFooter repeats the instruction AFTER the log. Measured need (AF_TITLE_LIVE,
// haiku): with the instruction only at the top, an English instruction wrapped around a
// Japanese log made the model read the log as a live chat and CONTINUE it — it answered
// the user at length and appended the title only at the very end, so CleanSuggestedTitle
// took the first prose line. The trailing reminder (recency, plus an explicit "do not
// continue") pins it back to labelling. Applied to both languages: the same failure is
// latent in Japanese, it just did not reproduce there.
func TitleSuggestFooter(lang string) string {
	if lang == "en" {
		return "--- end of conversation log ---\n" +
			"Now output ONLY the subject line for the log above, on one line. " +
			"Do not reply to the conversation and do not continue it.\n"
	}
	return "--- 会話ログここまで ---\n" +
		"上の会話に付ける件名だけを1行で出力してください。会話への返信や続きは書かないこと。\n"
}

// TitleSuggestInstructions is the instruction block shared by the session and chat
// title prompts, including the conversation-log header. The bad-example list ("悪い例" /
// "Bad") carries the two shapes actually observed being adopted as titles — a lead-in
// sentence and a "件名:" label — because the persona's ban on lead-ins alone did not stop
// them.
func TitleSuggestInstructions(lang string) string {
	if lang == "en" {
		return titleSuggestInstructionsEN
	}
	return titleSuggestInstructionsJA
}

const titleSuggestInstructionsJA = "会話ログから件名を1つ出力してください。\n" +
	"良い例: セッションタイトルの自動提案 / ログイン画面のバグ修正 / 請求APIのリファクタ\n" +
	"悪い例（文章・語尾つき・視点が話者）: 短く確認するのが良さそう / メニュー変更を行いたい\n" +
	"悪い例（前置き・ラベル）: 会話の内容から、件名をお作りします： / セッション件名: / 件名は以下の通りです\n" +
	"件名の文字列だけを1行で出力し、前置き行・ラベル・見出しは付けないでください。\n" +
	"会話の途中でテーマが変わっている場合は、直近で話している内容を優先してください。\n\n" +
	"--- 会話ログ ---\n"

const titleSuggestInstructionsEN = "Output ONE subject line for the conversation log below.\n" +
	"Good: Session title auto-suggestion / Login screen bugfix / Billing API refactor\n" +
	"Bad (a sentence, or the speaker's point of view): Probably worth checking briefly / I want to change the menu\n" +
	"Bad (lead-in or label): Here is the title: / Title: / Sure, here's a name\n" +
	"Output only the subject line itself, on one line — no lead-in line, no label, no heading.\n" +
	"The log is often in Japanese; translate the topic into English rather than copying it.\n" +
	"If the topic changed mid-conversation, prefer what is being discussed most recently.\n\n" +
	"--- conversation log ---\n"

// writeConversationWindow appends the opening + most recent real turns (head/tail
// windowing, per-turn length cap), shared by the title and branch-name prompts.
func writeConversationWindow(b *strings.Builder, real []transcript.Turn, queueRun bool) {
	writeTurn := func(t transcript.Turn) {
		text := t.Text
		if r := []rune(text); len(r) > titlePerTurnRunes {
			text = string(r[:titlePerTurnRunes]) + "…"
		}
		fmt.Fprintf(b, "%s: %s\n", t.Role, text)
	}
	// The work item is context for the whole log, not a turn: it stays outside the window.
	for len(real) > 0 && real[0].Role == workItemTurnRole {
		writeTurn(real[0])
		real = real[1:]
	}
	tail := titleTailTurns
	if queueRun {
		tail = titleQueueTailTurns
	}
	if len(real) <= titleHeadTurns+tail {
		for _, t := range real {
			writeTurn(t)
		}
		return
	}
	for _, t := range real[:titleHeadTurns] {
		writeTurn(t)
	}
	b.WriteString("…（中略）…\n")
	for _, t := range real[len(real)-tail:] {
		writeTurn(t)
	}
}

// BranchSuggestPrompt builds an ENGLISH prompt for a git branch name. Crucially it does
// NOT reuse titleSuggestPrompt (which is Japanese and asks for a Japanese subject line —
// that steered the model to reply in Japanese, which CleanBranchName then stripped to ""):
// it instructs an English kebab-case name even when the conversation is Japanese, with
// English few-shot anchors.
func BranchSuggestPrompt(turns []transcript.Turn) string {
	return branchSuggestPrompt(turns, nil)
}

// branchSuggestPrompt asks for `<kind>/<name>` when the repository's resolved kinds are
// known (ADR 0103 decision 8), so the resolver can compose the name with the kind's prefix;
// without them it asks for the bare name as before.
func branchSuggestPrompt(turns []transcript.Turn, kinds []string) string {
	real, queueRun := titleRealTurns(turns)
	var b strings.Builder
	b.WriteString("Read the conversation log and output ONE git branch name for the task.\n")
	b.WriteString("Rules: English only, lowercase kebab-case (words joined by hyphens), ")
	if len(kinds) > 0 {
		b.WriteString("ASCII letters/digits/hyphens only, max 40 chars, no quotes.\n")
		b.WriteString("Output it as <kind>/<name>, where <kind> is exactly one of: " + strings.Join(kinds, ", ") + ". ")
		b.WriteString("Pick the kind that fits the work (a defect is bugfix; documentation only is docs); when unsure, feature.\n")
	} else {
		b.WriteString("ASCII letters/digits/hyphens only, max 40 chars, no prefixes like 'feature/', no quotes.\n")
	}
	b.WriteString("The conversation is often in Japanese — TRANSLATE the topic into a concise English name. ")
	b.WriteString("Never output Japanese or non-ASCII characters.\n")
	if len(kinds) > 0 {
		b.WriteString("Good: bugfix/login-redirect / refactor/billing-api / feature/session-branch-rename\n")
	} else {
		b.WriteString("Good: fix-login-redirect / refactor-billing-api / session-branch-rename\n")
	}
	b.WriteString("If the conversation drifted, prefer the most recent topic. Output ONLY the name.\n\n")
	b.WriteString("--- conversation log ---\n")
	writeConversationWindow(&b, real, queueRun)
	return b.String()
}

// CleanSuggestedTitle reduces the model's reply to one usable title.
//
// It scans lines rather than taking the first one verbatim: the model does not
// reliably obey the "one line only" rule and often emits a lead-in
// ("会話の内容から、件名をお作りします：") or a label ("セッション件名:") first and the real
// title on a following line — taking line 1 adopted the preamble AS the title (observed
// in the field). Each line is stripped of list/emphasis markers and any "件名:"-style
// label; pure lead-in lines are dropped, and the first survivor wins. Returns "" when
// nothing usable remains, which the callers already treat as "no suggestion" (auto path
// backs off, manual path reports a failure) — better than latching a meaningless title.
func CleanSuggestedTitle(s string) string {
	for i, line := range strings.Split(s, "\n") {
		if i >= titleReplyScanLines {
			break
		}
		cand := titleCandidateLine(line)
		if cand == "" {
			continue
		}
		title, ok := CleanTitle(cand)
		if !ok || title == "" {
			continue
		}
		// TrimSpace: a cut that lands mid-space would leave a trailing blank.
		return strings.TrimSpace(truncateToWidth(title, titleWidthCap))
	}
	return ""
}

// withWorkItemKey puts the launching work item's short key in front of a suggested title, the
// way the Console's titleForItem names the session at launch; without it, accepting a
// suggestion drops the only mention of the ticket from the session list. The key is added here
// rather than asked of the model, so it is exact whatever the model writes. A key the model
// already led with, short or full, is replaced rather than repeated. The key is kept whole and
// the text is cut instead. A key with no room left for text is not added, since cutting it would
// name a different ticket; no provider produces one (GitHub and Bitbucket give "#N", Jira keys
// are short).
func withWorkItemKey(title string, item *session.WorkItemRef) string {
	if item == nil || title == "" {
		return title
	}
	key := workItemShortKey(item.Key)
	if key == "" || truncateToWidth(key, titleWidthCap-2) != key {
		return title
	}
	rest := title
	for _, lead := range []string{strings.TrimSpace(item.Key), key} {
		if r, ok := cutKeyPrefix(title, lead); ok {
			rest = r
			break
		}
	}
	return strings.TrimSpace(truncateToWidth(strings.TrimSpace(key+" "+rest), titleWidthCap))
}

// workItemShortKey mirrors the Console's shortKey (console/src/features/workitems/read.ts):
// "owner/name#45" -> "#45", a GitLab merge request's "host/path!45" -> "!45", and a key with
// neither (Jira) is already short.
func workItemShortKey(key string) string {
	key = strings.TrimSpace(key)
	if i := strings.IndexAny(key, "#!"); i > 0 {
		return key[i:]
	}
	return key
}

// cutKeyPrefix reports whether s opens with key (case-insensitively, as a model may lower-case
// a Jira key) and returns what follows without its separator. The key must end at a word
// boundary, so "#12" never matches a title that opens with "#123".
func cutKeyPrefix(s, key string) (string, bool) {
	// Compare rune for rune: case folding can change a rune's byte length.
	n := 0
	for i := utf8.RuneCountInString(key); i > 0 && n < len(s); i-- {
		_, size := utf8.DecodeRuneInString(s[n:])
		n += size
	}
	if key == "" || !strings.EqualFold(s[:n], key) {
		return "", false
	}
	rest := s[n:]
	if r, _ := utf8.DecodeRuneInString(rest); unicode.IsLetter(r) || unicode.IsDigit(r) {
		return "", false
	}
	return trimKeySeparator(rest), true
}

// trimKeySeparator drops what joins a key to the text ("#1146: x", "#1146 - x") without eating
// the text's own punctuation: a separator counts only right after the key or before a space, so
// "#1146 .NET 8" keeps its ".NET".
func trimKeySeparator(rest string) string {
	const blanks = " 　"
	spaced := strings.TrimLeft(rest, blanks)
	r, size := utf8.DecodeRuneInString(spaced)
	if !strings.ContainsRune(":：.)）、-–—|/", r) {
		return spaced
	}
	after := spaced[size:]
	if trimmed := strings.TrimLeft(after, blanks); spaced == rest || trimmed != after || after == "" {
		return trimmed
	}
	return spaced
}

const (
	// titleReplyScanLines bounds how far into a chatty reply we look for the title;
	// past a few lines it is commentary, not a forgotten title.
	titleReplyScanLines = 8
	// titleMarkerChars are decoration the model wraps a title in (markdown emphasis,
	// headings, code spans). Titles never legitimately contain them, so drop them
	// outright rather than trying to match pairs.
	titleMarkerChars = "*#`"
	// titleQuoteChars wrap an otherwise fine title.
	titleQuoteChars = "\"'「」『』【】《》 　\t"
	// titleWidthCap keeps the applied title well under the session-list label width so
	// it isn't ellipsised in the left pane. Measured in DISPLAY COLUMNS, not runes: the
	// prompt targets ~18 Japanese chars (= 36 columns), and a rune cap of 24 tuned for
	// that chopped English titles mid-word at 24 columns ("Session title auto-sugge").
	titleWidthCap = 48
)

// truncateToWidth cuts s to at most w display columns, counting East-Asian wide runes
// (kana/kanji/fullwidth/emoji) as 2 and everything else as 1.
func truncateToWidth(s string, w int) string {
	used := 0
	for i, r := range s {
		cw := 1
		if isWideRune(r) {
			cw = 2
		}
		if used+cw > w {
			return s[:i]
		}
		used += cw
	}
	return s
}

// isWideRune covers the ranges that actually show up in titles (CJK, kana, Hangul,
// fullwidth forms, emoji) — enough for a display cap, and not worth a new dependency.
func isWideRune(r rune) bool {
	switch {
	case r >= 0x1100 && r <= 0x115F, // Hangul Jamo
		r >= 0x2E80 && r <= 0x303E, // CJK radicals, kana punctuation
		r >= 0x3041 && r <= 0x33FF, // kana, CJK compatibility
		r >= 0x3400 && r <= 0x4DBF, // CJK ext A
		r >= 0x4E00 && r <= 0x9FFF, // CJK unified
		r >= 0xA000 && r <= 0xA4CF, // Yi
		r >= 0xAC00 && r <= 0xD7A3, // Hangul syllables
		r >= 0xF900 && r <= 0xFAFF, // CJK compatibility ideographs
		r >= 0xFE30 && r <= 0xFE6F, // CJK compatibility forms
		r >= 0xFF00 && r <= 0xFF60, // fullwidth forms
		r >= 0xFFE0 && r <= 0xFFE6,
		r >= 0x1F300 && r <= 0x1F9FF, // emoji
		r >= 0x20000 && r <= 0x3FFFD: // CJK ext B+
		return true
	}
	return false
}

// titleLabelWords mark the text before a colon as a LABEL for the title rather than
// part of it ("件名: ...", "セッション件名：...", "Title: ..."). Matched on the pre-colon
// segment only, so a title that merely contains one of these words (e.g.
// "セッションタイトルの自動提案") survives untouched.
var titleLabelWords = []string{"件名", "タイトル", "title", "subject", "見出し"}

// titleAnnounceTails end a sentence ABOUT producing a title ("...件名をお作りします。").
// Only rejected in combination with a label word, so a plain noun-phrase title is never
// caught by them.
var titleAnnounceTails = []string{"ます", "ます。", "です", "です。", "ください", "ください。", "した", "した。"}

// titleLeadInPrefixes catch an ENGLISH announcement with no colon and no label word
// ("Here is a concise name for this session"). The persona asks for Japanese, but a
// wholly-English conversation still pulls English framing out of the model, and the
// Japanese tails above cannot see it. Matched case-insensitively at line start only, so
// an English title is only dropped when it literally opens with a chat filler.
var titleLeadInPrefixes = []string{
	"here is", "here's", "here are", "sure", "certainly", "of course",
	"okay", "ok,", "i suggest", "i'd suggest", "i would suggest", "based on",
}

// titleCandidateLine turns one reply line into a title candidate, or "" if the line is
// decoration/preamble rather than a title.
// stripTitleMarkers drops titleMarkerChars, except a "#" that opens an issue number ("#1146",
// "owner/repo#1146"): that is never markdown, and without it a title that names its work item
// reads as a bare count and cannot be matched to the key withWorkItemKey adds.
func stripTitleMarkers(s string) string {
	var b strings.Builder
	for i, r := range s {
		if strings.ContainsRune(titleMarkerChars, r) && !(r == '#' && isIssueNumber(s[i+1:])) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// isIssueNumber reports whether s opens with digits that are not a list number: "1146 …" and
// "1146. …" are issues, "1. …" is a numbered heading whose "#" is markdown. trimListNumber is
// the one definition of a list number, so the two never disagree about the same line.
func isIssueNumber(s string) bool {
	r, _ := utf8.DecodeRuneInString(s)
	return unicode.IsDigit(r) && trimListNumber(s) == s
}

func titleCandidateLine(line string) string {
	s := stripTitleMarkers(strings.TrimSpace(line))
	s = strings.TrimLeft(s, "-–—>・•●▶ 　\t")
	s = trimListNumber(s)
	s = strings.Trim(s, titleQuoteChars)
	if s == "" {
		return ""
	}

	// "...件名: <title>" -> "<title>"; "...件名:" (nothing after) -> preamble, drop the line.
	if head, rest, ok := cutColon(s); ok && containsAnyFold(head, titleLabelWords) {
		s = strings.Trim(strings.TrimSpace(rest), titleQuoteChars)
		if s == "" {
			return ""
		}
	}
	// Language-independent backstop: a line that still ENDS in a colon is announcing
	// something that follows, never a title itself. This is what catches lead-ins whose
	// wording we don't enumerate — "以下の通りです：", "Here is a suitable name:".
	if strings.HasSuffix(s, ":") || strings.HasSuffix(s, "：") {
		return ""
	}
	// A lead-in with no colon at all ("以下が件名です", "Here is a concise title").
	if containsAnyFold(s, titleLabelWords) && hasAnySuffix(s, titleAnnounceTails) {
		return ""
	}
	if hasAnyPrefixFold(s, titleLeadInPrefixes) {
		return ""
	}
	return strings.TrimSpace(s)
}

// trimListNumber drops a leading "1." / "2)" / "3、" list marker (with its separator),
// leaving a title that legitimately starts with a number ("2段クォータの実装") alone.
func trimListNumber(s string) string {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 0 || i > 2 {
		return s
	}
	rest := s[i:]
	for _, sep := range []string{".", ")", "）", "、", ":", "："} {
		if strings.HasPrefix(rest, sep) {
			return strings.TrimLeft(rest[len(sep):], " 　\t")
		}
	}
	return s
}

// cutColon splits on the first ASCII or full-width colon.
func cutColon(s string) (head, rest string, ok bool) {
	i := strings.IndexAny(s, ":：")
	if i < 0 {
		return "", "", false
	}
	sep := 1
	if s[i] != ':' {
		sep = len("：")
	}
	return s[:i], s[i+sep:], true
}

func containsAnyFold(s string, words []string) bool {
	low := strings.ToLower(s)
	for _, w := range words {
		if strings.Contains(low, w) {
			return true
		}
	}
	return false
}

func hasAnyPrefixFold(s string, prefixes []string) bool {
	low := strings.ToLower(s)
	for _, p := range prefixes {
		if strings.HasPrefix(low, p) {
			return true
		}
	}
	return false
}

func hasAnySuffix(s string, tails []string) bool {
	for _, t := range tails {
		if strings.HasSuffix(s, t) {
			return true
		}
	}
	return false
}

// HandleAcceptSuggestedTitle promotes the pending suggestion to the session's real
// title. Mirrors HandleRecreateSession's read-meta/mutate/write-meta/return-wire
// pattern. Updates Label too (for a later recreate/relaunch's claude --name) but
// does NOT rename the already-running claude process — its --name was fixed at
// launch.
func HandleAcceptSuggestedTitle(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !session.ValidName(name) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	m, ok := UpdateSessionMeta(name, func(m *session.Meta) bool {
		if m.SuggestedTitle == "" {
			return false
		}
		m.Title = m.SuggestedTitle
		m.SuggestedTitle = ""
		m.SuggestedTitleDismissed = true // resolved — v1 never re-suggests for this session
		// Accepting is the user choosing this name out of the banner, so it closes the title to a
		// spawning parent exactly as the rename dialog does. Without it the one title a parent CAN
		// overwrite is the one its child's user just pressed accept on.
		m.TitleSetBy = session.TitleSetByUser
		if AgentOf(m.Kind).Caps().UsesLabel {
			m.Label = sessionLabelFor(m.Dir, m.Title, m.Name)
		}
		return true
	})
	if !ok {
		if m.Name == "" {
			httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session: "+name)
			return
		}
		httpx.WriteErr(w, http.StatusBadRequest, "no_suggestion", "no suggested title to accept")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, wireSession(m, SessionAlive(m)))
}

// errNoTitleContent/errTitleGenBusy are sentinels generateTitleNow returns so
// callers can translate them to the right HTTP status via writeTitleGenErr; any
// other error means the LLM call itself failed.
var (
	errNoTitleContent = errors.New("not enough conversation yet")
	errTitleGenBusy   = errors.New("a title generation is already in progress")
	// errTitleNoUsable: the model answered but nothing usable was left of the reply (empty, or
	// all preamble/labels) — distinct from a CLI failure so the Console can say so.
	errTitleNoUsable = errors.New("title generation produced no usable title")
)

// generateTitleNow runs the headless LLM synchronously under the in-flight guard shared
// with the automatic trigger, so a manual request and a concurrent automatic one can't
// double-fire for the same session. It does not honour the automatic failure backoff.
func generateTitleNow(ctx context.Context, name string, turns []transcript.Turn, item *session.WorkItemRef) (string, error) {
	if len(withoutStudioPersona(turns)) == 0 {
		return "", errNoTitleContent
	}
	if !titleGenClaimManual(name) {
		return "", errTitleGenBusy
	}
	succeeded := false
	defer func() { titleGenReleaseManual(name, succeeded) }()

	ctx = usagex.WithTag(ctx, usagex.Tag{Feature: usagex.FeatureTitleSession, Trigger: usagex.TriggerManual, Ref: name})
	title, err := titleSuggestLLM(ctx, withWorkItemTurn(turns, item))
	if err != nil {
		return "", fmt.Errorf("title generation failed: %w", err)
	}
	if title == "" {
		// The call succeeded but the reply was all preamble/label (CleanSuggestedTitle
		// dropped every line).
		return "", errTitleNoUsable
	}
	succeeded = true
	return withWorkItemKey(title, item), nil
}

func writeTitleGenErr(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errNoTitleContent):
		httpx.WriteErr(w, http.StatusBadRequest, "no_content", "not enough conversation yet to suggest a title")
	case errors.Is(err, errTitleGenBusy):
		httpx.WriteErr(w, http.StatusConflict, "busy", "a title generation is already in progress")
	case errors.Is(err, errTitleNoUsable):
		httpx.WriteErr(w, http.StatusUnprocessableEntity, "title_empty", "the model returned no usable title")
	default:
		httpx.WriteErr(w, http.StatusInternalServerError, "generation_failed", "title generation failed")
	}
}

// HandleSuggestTitle previews a title suggestion WITHOUT touching session.Meta —
// used by the manual rename dialog's "ask the AI" (AI に提案してもらう) button, which just fills
// the text field for the user to edit/accept themselves. Works even when the
// session already has a title (renaming is exactly the case where one already
// exists) and never drives the accept/dismiss banner flow — the banner is offered
// only by the automatic trigger (maybeSuggestTitle).
func HandleSuggestTitle(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !session.ValidName(name) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	if !uiprefs.AutoTitleSuggest() {
		httpx.WriteErr(w, http.StatusBadRequest, "feature_disabled", "auto title suggestion is turned off")
		return
	}
	m, found := session.ReadMeta(name)
	if !found {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session: "+name)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), TitleSuggestTimeout)
	defer cancel()
	title, err := generateTitleNow(ctx, name, sessionTitleTurns(m), m.WorkItem)
	if err != nil {
		writeTitleGenErr(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"suggestedTitle": title})
}

// HandleSetTitle applies a typed title directly (the rename dialog's Save button) — the
// only path that lets the Console set an arbitrary title on an EXISTING session (creation
// already accepts one; accept/regenerate only ever write an LLM-produced string). An empty
// title reverts to the auto label and re-opens the session to future auto-suggestions.
//
// title_set_by names the OTHER writer: a spawning parent renaming its own child
// (rename_child_session, ADR 0073 decision 4). Absent = the user, because the Console is
// what this endpoint was built for and a body that forgot the field must never be read as
// the privileged caller. The parent's write is the one that can be refused
// (SpawnRenameRefusal); the ownership check for it is the MCP tool's.
func HandleSetTitle(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !session.ValidName(name) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	var req struct {
		Title string `json:"title"`
		SetBy string `json:"title_set_by"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&req) != nil {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_json", "invalid request body")
		return
	}
	byParent := req.SetBy == session.TitleSetByParent
	title, ok := CleanTitle(req.Title)
	if !ok {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_title", "title too long or contains control characters")
		return
	}
	// Reverting to the auto label is the user's affordance, not a rename: a parent that sent
	// an empty title has lost the name rather than chosen one, and applying it would replace a
	// title the user may have typed with nothing at all.
	if byParent && title == "" {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_title", "a parent rename needs a non-empty title")
		return
	}
	// The refusal is judged on the meta it would overwrite: a user rename landing between a
	// separate read and the write would otherwise be overwritten by the parent it closes out.
	var refusal *SpawnRefusal
	m, ok := UpdateSessionMeta(name, func(m *session.Meta) bool {
		if byParent {
			if refusal = SpawnRenameRefusal(*m); refusal != nil {
				return false
			}
		}
		m.Title = title
		m.SuggestedTitle = ""
		m.SuggestedTitleDismissed = title != "" // clearing the title re-opens auto-suggestion
		switch {
		case byParent:
			m.TitleSetBy = session.TitleSetByParent
		case title == "":
			m.TitleSetBy = "" // cleared — back to the state a fresh session is in, parent included
		default:
			m.TitleSetBy = session.TitleSetByUser
		}
		if AgentOf(m.Kind).Caps().UsesLabel {
			m.Label = sessionLabelFor(m.Dir, m.Title, m.Name)
		}
		return true
	})
	if !ok {
		if refusal != nil {
			httpx.WriteErr(w, refusal.Status, refusal.Code, refusal.Message)
			return
		}
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session: "+name)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, wireSession(m, SessionAlive(m)))
}

// BranchSuggestPersona pins the headless call to emit a git branch name, NOT a
// Japanese title: lowercase English kebab-case, git-safe, short. The conversation may
// be in Japanese but the branch name must be ASCII (folder/ref charset), so we ask for
// a translation-to-name, not a transcription.
const BranchSuggestPersona = "You name git branches. Read the conversation log and output ONE short branch name " +
	"describing the task, in the form the prompt asks for. Rules: English, lowercase kebab-case (words joined by hyphens), " +
	"ASCII letters/digits/hyphens only, max 40 chars, no leading verb like 'add'/'fix' unless natural, " +
	"no quotes, no explanation. Output only the name."

// BranchKinds is the branch-name resolver's seam: main wires it to the kinds resolved for a
// working copy (ADR 0103 decision 7), which live in package main with the user rules and the
// Bitbucket cache. nil, or an empty answer, means the suggestion carries no kind.
var BranchKinds func(ctx context.Context, dir string) []string

// suggestionKinds are the kinds the AI suggestion may pick from. They add no wait to the model's
// budget: the request is silent until it answers, and the load balancer drops an idle request at
// 60 s. With an already-ended context the resolver answers from its Bitbucket cache at once; a
// model not cached yet is fetched in the background for the next suggestion, and this one uses
// the repository's other rules.
func suggestionKinds(ctx context.Context, dir string) []string {
	if BranchKinds == nil || !gitx.IsGitRepo(dir) {
		return nil
	}
	kctx, cancel := context.WithCancel(ctx)
	cancel()
	return BranchKinds(kctx, dir)
}

// runBranchSuggestLLM asks the title model for a git-safe branch name from the
// conversation, then hard-sanitizes the reply so a chatty model can't produce an
// invalid ref/folder segment. kind is "" unless kinds were offered and the reply picked one.
func runBranchSuggestLLM(ctx context.Context, turns []transcript.Turn, kinds []string, item *session.WorkItemRef) (kind, slug string, err error) {
	turns = withWorkItemTurn(turns, item)
	reply, err := chatx.OneShotHeadless(ctx, usagex.FeatureBranchSuggest, chatx.OneShotShort, BranchSuggestPersona, branchSuggestPrompt(turns, kinds), TitleModel())
	if err != nil {
		return "", "", fmt.Errorf("branch suggestion failed: %w", err)
	}
	kind, slug = SplitSuggestedBranch(reply, kinds)
	return kind, slug, nil
}

// SplitSuggestedBranch reads a `<kind>/<name>` reply. A kind outside kinds is dropped rather
// than kept in the slug: the model was asked for a kind there, so the segment is never part of
// the name. With no kinds offered the whole reply is the slug.
func SplitSuggestedBranch(reply string, kinds []string) (kind, slug string) {
	reply = strings.TrimSpace(reply)
	if i := strings.IndexByte(reply, '\n'); i >= 0 {
		reply = reply[:i]
	}
	if len(kinds) == 0 {
		return "", CleanBranchName(reply)
	}
	head, rest, ok := strings.Cut(reply, "/")
	if !ok {
		return "", CleanBranchName(reply)
	}
	head = strings.ToLower(strings.Trim(strings.TrimSpace(head), "`'\"*"))
	for _, k := range kinds {
		if head == k {
			kind = k
			break
		}
	}
	return kind, CleanBranchName(rest)
}

// CleanBranchName reduces an LLM reply to a git-safe kebab-case name: first line,
// lowercased, non-[a-z0-9] runs collapsed to a single hyphen, trimmed, capped at 40.
// "" when nothing usable remains.
func CleanBranchName(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	s = strings.ToLower(s)
	var b strings.Builder
	lastHyphen := false
	for _, c := range s {
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			b.WriteRune(c)
			lastHyphen = false
		} else if !lastHyphen && b.Len() > 0 {
			b.WriteByte('-')
			lastHyphen = true
		}
	}
	name := strings.Trim(b.String(), "-")
	if r := []rune(name); len(r) > 40 {
		name = strings.Trim(string(r[:40]), "-")
	}
	return name
}

// HandleSessionSuggestBranch proposes a branch name from THIS session's conversation —
// the LLM half of deferred naming (start on temp/<slug>, ask the AI for a real name
// once the task has a shape). Session-scoped (not repo-scoped) so the source is
// unambiguous even when several sessions share one worktree. Preview only: it returns
// the suggestion for the rename modal to fill; it never renames on its own.
func HandleSessionSuggestBranch(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !session.ValidName(name) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	// Branch naming is gated by its own toggle (Settings > AI assistance > "branch name
	// suggestion"), not by the session title suggestion's: sharing one key silenced a
	// feature no label said it controlled.
	if !uiprefs.BranchSuggest() {
		httpx.WriteErr(w, http.StatusBadRequest, errCodeTitleFeatureDisabled, "branch name suggestion is turned off")
		return
	}
	m, ok := session.ReadMeta(name)
	if !ok {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session: "+name)
		return
	}
	// The deadline starts before the transcript parse: the ingress counts that time too.
	ctx, cancel := context.WithTimeout(r.Context(), TitleSuggestTimeout)
	defer cancel()
	turns := sessionTitleTurns(m)
	if len(withoutStudioPersona(turns)) == 0 {
		httpx.WriteErr(w, http.StatusBadRequest, errCodeTitleNoContent, "not enough conversation yet (try after a few exchanges)")
		return
	}
	ctx = usagex.WithTag(ctx, usagex.Tag{Feature: usagex.FeatureBranchSuggest, Trigger: usagex.TriggerManual, Ref: name})
	kind, branch, err := runBranchSuggestLLM(ctx, turns, suggestionKinds(ctx, m.Dir), m.WorkItem)
	if err != nil {
		// Surface the underlying reason (auth/CLI/timeout) instead of a generic string.
		// Deliberately not catalogued: the developer message is shown as-is to keep the
		// detail (err), so no "generation_failed" key is added to i18n.
		httpx.WriteErr(w, http.StatusBadGateway, "generation_failed", "AI title suggestion failed: "+err.Error())
		return
	}
	if branch == "" {
		httpx.WriteErr(w, http.StatusUnprocessableEntity, "empty_result",
			"AI が有効なブランチ名を返しませんでした。手入力してください。")
		return
	}
	// branch stays the bare slug for an older Console, which puts its own chip prefix in front.
	// A newer one passes kind and slug to POST /repos/{name}/branch-name to compose the name.
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"branch": branch, "kind": kind, "slug": branch})
}

// HandleSessionRenameBranch renames the branch of the session's working copy (its
// worktree) via git branch -m. Session-scoped so it pairs with the session-based AI
// suggestion; the rename targets the one shared branch and every session in that dir
// has its recorded start branch updated (so an intentional rename isn't read as drift).
// Refuses a name that collides with an existing local or past-remote branch.
func HandleSessionRenameBranch(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !session.ValidName(name) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	m, ok := session.ReadMeta(name)
	if !ok {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session: "+name)
		return
	}
	dir := m.Dir
	if !gitx.IsGitRepo(dir) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_dir", "session working copy is not a git repo")
		return
	}
	var req gitx.RenameBranchReq
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&req); err != nil {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_request", "invalid JSON body")
		return
	}
	newName := strings.TrimSpace(req.Name)
	if newName == "" || strings.HasPrefix(newName, "-") {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_ref", "branch name is required and must not start with '-'")
		return
	}
	if cur, _ := gitx.GitStatus(dir); newName != cur.Branch {
		if local, remote := gitx.BranchNameStatus(dir, newName); local || remote {
			where := "ローカル"
			if !local {
				where = "リモート"
			}
			httpx.WriteErr(w, http.StatusConflict, "branch_exists",
				fmt.Sprintf("%sに同名ブランチ %q がすでにあります。別の名前にしてください。", where, newName))
			return
		}
	}
	if out, err := gitx.Combined(dir, "branch", "-m", newName); err != nil {
		httpx.WriteErr(w, http.StatusBadGateway, "rename_failed", out)
		return
	}
	updateStartBranch(dir, newName)
	m, _ = session.ReadMeta(name)
	httpx.WriteJSON(w, http.StatusOK, wireSession(m, SessionAlive(m)))
}

// updateStartBranch rewrites the recorded start branch (Meta.Branch) for every session whose
// cwd is at or under dir, after an intentional `git branch -m` on that working copy — so the
// rename isn't mistaken for branch drift (③). Only touches metas that carry a start branch;
// leaves pre-existing ("") ones alone. ListMetas only picks the names: each write re-reads its
// meta under the lock, so a lock set meanwhile is not rolled back (issue #950).
func updateStartBranch(dir, branch string) {
	for _, listed := range session.ListMetas() {
		if listed.Dir != dir && !strings.HasPrefix(listed.Dir, dir+string(os.PathSeparator)) {
			continue
		}
		UpdateSessionMeta(listed.Name, func(m *session.Meta) bool {
			if m.Branch == "" || m.Branch == branch {
				return false
			}
			m.Branch = branch
			return true
		})
	}
}

// sessionTitleTurns fetches the full turn list for a session regardless of kind,
// for the manual suggest action (which needs the whole conversation, not a
// poll window).
func sessionTitleTurns(m session.Meta) (turns []transcript.Turn) {
	defer func() { tagInjectedTurns(m.Name, turns) }()
	if m.Kind == session.KindClaude {
		sid := session.UUID(m.Dir, m.Name)
		lines, _, _ := claude.TranscriptRead(sid)
		return claude.CollectTurns(lines, 0, len(lines))
	}
	td, ok := AgentOf(m.Kind).Transcript(m)
	if !ok {
		return nil
	}
	return td.Turns
}

// HandleDismissSuggestedTitle discards the pending suggestion without adopting it,
// and latches SuggestedTitleDismissed so it is never offered again for this session.
func HandleDismissSuggestedTitle(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if !session.ValidName(name) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return
	}
	m, ok := UpdateSessionMeta(name, func(m *session.Meta) bool {
		m.SuggestedTitle = ""
		m.SuggestedTitleDismissed = true
		return true
	})
	if !ok {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session: "+name)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, wireSession(m, SessionAlive(m)))
}
