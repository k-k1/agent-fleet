package copilot

import (
	"strings"
	"unicode/utf8"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
)

// A copilot TUI without a working sign-in still draws its composer, so PaneMode reads it as ready,
// and writes nothing to events.jsonl: the pane is the only place the failure shows. It does not
// retry by itself either; it stays that way until /login or a restart. Every string below was
// captured on 1.0.128 (testdata/signin); no wording is guessed, so a failure copilot words
// differently is not caught.

var (
	_ agents.SubmitGate          = agentImpl{}
	_ agents.EmptyComposerReader = agentImpl{}
	_ agents.TypedDraftReader    = agentImpl{}
)

const (
	// The status line with no credential at all, and the last sentence of the one a rejected
	// token gets ("Authentication token found but could not be validated.").
	signedOutLine  = "Please use /login to sign in to use Copilot"
	rejectedLine   = "Authentication token found but could not be validated."
	rejectedAdvice = "Use /login to re-authenticate."
	loadFailedRow  = " ✗ Failed to load models: Error:"
	listFailedRow  = " ! Error loading model list"
	// A submitted prompt as the conversation shows it. "● " rows are not used for this: copilot
	// also draws its own notices with them, at any time.
	turnRow         = " ❯ "
	composerPrompt  = "❯"
	minComposerRule = 20
)

// composerBox splits a captured pane at the composer: above is every row over its top rule,
// draft the text between the rules.
func composerBox(pane string) (above []string, draft string, ok bool) {
	lines, top, bottom, ok := composerRules(pane)
	if !ok {
		return nil, "", false
	}
	draft = strings.TrimPrefix(strings.Join(lines[top+1:bottom], "\n"), composerPrompt)
	return lines[:top], strings.TrimSpace(draft), true
}

// composerRules finds the composer's two rules. They start in column 0 and the composer indents
// its continuation rows, so typed text is never taken for the frame. The dialogs that draw rules
// of their own indent the rows between them, so they are not a composer either.
func composerRules(pane string) (lines []string, top, bottom int, ok bool) {
	lines = strings.Split(strings.TrimRight(pane, "\n"), "\n")
	bottom, top = -1, -1
	for i := len(lines) - 1; i >= 0; i-- {
		if !composerRule(lines[i]) {
			continue
		}
		if bottom < 0 {
			bottom = i
			continue
		}
		top = i
		break
	}
	ok = top >= 0 && bottom-top >= 2 && strings.HasPrefix(lines[top+1], composerPrompt)
	return lines, top, bottom, ok
}

func composerRule(line string) bool {
	t := strings.TrimRight(line, " ")
	return utf8.RuneCountInString(t) >= minComposerRule && strings.Trim(t, "─") == ""
}

// statusSlot is the text copilot keeps between the conversation and the working-directory rows
// above the composer, unwrapped. It alone is drawn from column 0 there: the directory rows and
// every row of the conversation are indented, so a reply quoting a sign-in message is not one.
func statusSlot(above []string) string {
	i := len(above) - 1
	rows := 0
	for i >= 0 && strings.HasPrefix(above[i], " ") && strings.TrimSpace(above[i]) != "" {
		i--
		rows++
	}
	if rows == 0 {
		return ""
	}
	end := i + 1
	for i >= 0 && strings.TrimSpace(above[i]) != "" && !strings.HasPrefix(above[i], " ") {
		i--
	}
	return strings.Join(strings.Fields(strings.Join(above[i+1:end], " ")), " ")
}

// standingRow reports a row starting with prefix that no turn has followed. A failure that a
// turn came after has been recovered from (/login), and only scrolls further up.
func standingRow(above []string, prefix string) bool {
	for i := len(above) - 1; i >= 0; i-- {
		if strings.HasPrefix(above[i], prefix) {
			return true
		}
		if strings.HasPrefix(above[i], turnRow) {
			return false
		}
	}
	return false
}

// SignedOut is agents.SubmitGate: a submit is answered "You must be logged in to send messages"
// and the prompt is gone. The line stays even once a token is available again.
func (agentImpl) SignedOut(pane string) bool {
	above, _, ok := composerBox(pane)
	if !ok {
		return false
	}
	s := statusSlot(above)
	return strings.Contains(s, signedOutLine) ||
		(strings.Contains(s, rejectedLine) && strings.Contains(s, rejectedAdvice))
}

// PromptStuck is agents.SubmitGate: with a token that resolves but no model list, the submit
// fails and the prompt stays in the composer. The error row alone is not enough, since a reply
// can quote it in the same column; a held draft under it is. (A latest reply quoting it word for
// word, with a draft typed under it, still reads as stuck.)
func (agentImpl) PromptStuck(pane string) bool {
	above, draft, ok := composerBox(pane)
	return ok && draft != "" && standingRow(above, loadFailedRow)
}

// SubmitDoubtful is agents.SubmitGate: the model list failed at start, or a submit already has.
func (agentImpl) SubmitDoubtful(pane string) bool {
	above, _, ok := composerBox(pane)
	return ok && (standingRow(above, listFailedRow) || standingRow(above, loadFailedRow))
}

// ComposerDraft is agents.SubmitGate.
func (agentImpl) ComposerDraft(pane string) (string, bool) {
	_, draft, ok := composerBox(pane)
	return draft, ok
}

// ComposerEmpty is agents.EmptyComposerReader.
func (agentImpl) ComposerEmpty(frame string) bool {
	_, draft, ok := composerBox(agents.AnsiRe.ReplaceAllString(frame, ""))
	return ok && draft == ""
}

// TypedDraft is agents.TypedDraftReader. The composer draws no placeholder (measured on 1.0.128).
func (agentImpl) TypedDraft(_ session.Meta, frame string) string {
	_, draft, _ := composerBox(agents.AnsiRe.ReplaceAllString(frame, ""))
	first, _, _ := strings.Cut(draft, "\n")
	return first
}

// SubmitRefusal is agents.SubmitGate. The code has its own entry in the Console's catalogues.
// The remedy never names /login, although copilot's own screen does: a Workspace has no keychain,
// so /login ends in offering to keep the token in a plain-text file (#6621).
// The copy step comes before the restart: a stuck prompt (PromptStuck) is refused with this message
// while it is still only in the composer.
func (agentImpl) SubmitRefusal() (string, string) {
	return "copilot_sign_in", "Copilot がサインインできていないか、モデル一覧を取得できないため、送信していません。" +
		"GitHub 接続と Copilot のプランを確認し、端末の入力欄に文面が残っていればコピーして控えてから、セッションを停止して再開してください / " +
		"Copilot is not signed in or cannot load its models, so the prompt was not submitted; " +
		"check the GitHub connection and Copilot plan, copy any text left in the terminal's input box, " +
		"then stop and resume the session"
}
