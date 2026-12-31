package sessionx

// Injected prompts that did not come from the user's own keyboard land in the CLI
// transcript as ordinary user turns — indistinguishable from what the user typed in
// the composer or the raw terminal. Two sources inject this way:
//   - the fleet operator (docs/log/30 ②): an af_write assistant's create_session
//     initial_prompt / send_to_session, tagged Source="operator".
//   - the chat bridge (docs/log/37 P2a): a Discord (later Slack) thread reply routed back
//     into the session, tagged Source="discord" / "slack".
// To let the mirror tell them apart from self-typed input, we remember each injected
// prompt's text AND its origin per session and, when serving the transcript, tag the
// matching user turn with that origin (transcript.Turn.Source → a Console badge).

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents/claude"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fleetgraph"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
)

// Turn origins recorded here (transcript.Turn.Source values). "" = the user's own input.
const (
	TurnSourceOperator = "operator" // fleet operator injected (docs/log/30 ②)
	TurnSourceDiscord  = "discord"  // chat bridge — Discord thread reply (docs/log/37 P2a)
	TurnSourceSlack    = "slack"    // chat bridge — Slack (P2 follow-up)
	TurnSourceSchedule = "schedule" // scheduled execution fired it (docs/log/38 — CP scheduler create/reuse send)
	// TurnSourceScheduleManual is a schedule fired by run-now — same pipeline as "schedule"
	// but user-initiated, so the mirror can badge scheduled vs manual distinctly (docs/log/38).
	TurnSourceScheduleManual = "schedule-manual"
	// TurnSourceAutoResume is the Agent's own nudge after a retryable cut-off (docs/log/47
	// §4-6). It gets its own badge because it is not anyone's instruction but self-repair after
	// an interruption: a "continue" that neither the user nor the operator sent is the worst
	// thing to find unattributed in the mirror.
	TurnSourceAutoResume = "auto-resume"
	// TurnSourceNotice is the Agent's stalled-tree notice to a parent session (stalled_tree.go):
	// an automated message, not anyone's instruction, so it must not read as typed input.
	TurnSourceNotice = "notice"
	// turnSourcePeer is another SESSION's message (docs/log/58 / ADR 0041). It needs its own
	// badge for the same reason as auto-resume, only more urgently: when an instruction that
	// neither the user nor the operator sent appears in the mirror, without this badge there is
	// no way to tell it came from a session in a neighbouring worktree. This badge is the only
	// visualization of a peer arrival, so omitting it makes the path invisible to humans.
	//
	// The spelling lives in internal/transcript because the transcript parser sets this value
	// directly for arrivals over claude's own cross-session channel (those bypass AF, so this
	// injection store holds nothing for them; docs/log/58 §58.16). Writing "peer" separately on
	// each side would make the badge appear on some paths and not others.
	turnSourcePeer = transcript.SourcePeer
	// TurnSourceSpawn is the first instruction of a session another SESSION started
	// (ADR 0073 decision 14). Same need as the peer badge, at the one moment a session has no
	// history to read it against: without it the launch task of a spawned child renders as
	// input its user typed, because a session-spawned create carries no report_to and an empty
	// Source reads as the user's own. It is recorded ONLY for origin=session, so no other
	// create route changes shape.
	TurnSourceSpawn = "spawn"
	// TurnSourceMCP is a prompt a hosted assistant or PAT client sent over the CP's /mcp
	// (#2542). Stamped from the route (session_mcp.go), never from the body.
	TurnSourceMCP = "mcp"
	// TurnSourceQueue is the first prompt of a session a message queue's delivery started
	// (ADR 0137 §5). Stamped only by a create that carries a queue delivery (session_queue.go).
	TurnSourceQueue = "queue"
)

// injectionSource maps a caller-supplied source onto the recordable vocabulary. The
// /input and create_session wire fields are reachable by any client, so an unknown
// value degrades to "operator" (the pre-existing meaning of a report_to-carrying
// injection) instead of minting arbitrary badge strings in the Console.
func injectionSource(s string) string {
	switch s {
	case TurnSourceSchedule, TurnSourceScheduleManual:
		return s
	default:
		return TurnSourceOperator
	}
}

// scheduleInjectionSource returns the schedule origin a caller declared, or "" when the
// source is not a schedule at all.
//
// Why this is needed next to injectionSource(): that one falls back to operator for an
// unknown/empty value, so it cannot decide anything that must be independent of report_to
// (plain Console input would get an operator badge too). Separating them was necessary: while
// the origin was recorded only inside report_to != "", schedule injections with completion
// reporting OFF lost their badge entirely. report_to is set only when report=true (CP
// scheduleReportTo), the Console's completion-report checkbox defaults to OFF, and auto-resume
// after a usage limit always sends report=false. The source had been arriving all along and
// was discarded on the unrelated condition of whether a report was wanted.
func scheduleInjectionSource(s string) string {
	switch s {
	case TurnSourceSchedule, TurnSourceScheduleManual:
		return s
	default:
		return ""
	}
}

// badgeOriginOf decides in one place which badge an injection gets in the mirror. "" means
// the user typed it themselves, i.e. no badge.
//
// The per-path (TUI / managed) switches are merged here so the recording can be moved ahead of
// delivery (see the warning below). Moving only one path would make the same badge appear for
// some kinds and not others.
func badgeOriginOf(peerFrom, reportTo, source string) string {
	switch {
	case peerFrom != "":
		return turnSourcePeer
	case source == TurnSourceMCP:
		return TurnSourceMCP
	case source == TurnSourceSpawn:
		// A spawned child's launch task (ADR 0073). Ahead of the report_to branch because it
		// is decided by the source alone: a session-spawned create has no report_to, so
		// falling through would drop the badge exactly where it is the only provenance.
		return TurnSourceSpawn
	case reportTo != "":
		return injectionSource(source)
	default:
		// Only scheduled runs with reporting OFF land here (anything else is "" = plain input).
		return scheduleInjectionSource(source)
	}
}

// maxOperatorInjections caps the per-session record. Membership is all the tagging needs,
// so we keep the newest N distinct texts (a long-lived session steered many times stays
// bounded).
const maxOperatorInjections = 100

// injectedPrompt is one remembered injection: the prompt text (the tagging key) plus the
// origin to stamp onto the matching user turn.
type injectedPrompt struct {
	Text   string `json:"text"`
	Source string `json:"source"`
	// Notice is what an Agent notice says, as data (transcript.Notice). A record an older Agent
	// wrote has none, and the mirror shows the turn's text.
	Notice *transcript.Notice `json:"notice,omitempty"`
	// Block is the part of Text that a project put in front of the task (session_project.go).
	Block string `json:"block,omitempty"`
	// Files are the attachments a Managed input took beside Text: the log of some kinds has them
	// in the turn (agents.AttachmentEcho).
	Files []string `json:"files,omitempty"`
}

// injectionStore holds, per session, the distinct prompt texts injected into it and their
// origins. A SEPARATE file from Meta (same reasoning as the report link): several code
// paths touch session state and Meta is one clobber-prone blob. (Format note: this replaced
// an earlier []string operator-only store — an old file simply fails to decode into the new
// shape and is treated as empty, which only drops badges on in-flight sessions at upgrade.)
var injectionStore = fstore.JSON[[]injectedPrompt](paths.AgentStateDir, "session-injections", ".json")

// SessionInjectionsPath is the file of a session's injected prompts, which the trash carries: a
// restored session has its badges and folds from it.
func SessionInjectionsPath(name string) string { return injectionStore.Path(name) }

// RemoveSessionInjections drops a deleted session's injected prompts. Call it once the meta is
// gone: from then on storeInjection writes nothing for the name.
func RemoveSessionInjections(name string) error { return injectionStore.Delete(name) }

// OrphanInjections names the sessions that have a record of injected prompts and no meta. A meta
// that was set aside as broken counts as one: a person can repair it and rename it back
// (SetAsideBrokenMetas). A session directory that cannot be listed, or is not there, is an error:
// every record would look orphaned.
func OrphanInjections() ([]string, error) {
	// The records first: a session created in between has its meta before its record.
	records, err := os.ReadDir(injectionStore.Dir())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	metas, err := os.ReadDir(session.MetaDir())
	if err != nil {
		return nil, err
	}
	known := make(map[string]bool, len(metas))
	for _, e := range metas {
		if name, rest, ok := strings.Cut(e.Name(), ".json"); ok && (rest == "" || strings.HasPrefix(rest, brokenMetaSuffix)) {
			known[name] = true
		}
	}
	var orphans []string
	for _, e := range records {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if ok && !e.IsDir() && session.ValidName(name) && !known[name] {
			orphans = append(orphans, name)
		}
	}
	return orphans, nil
}

// RemoveOrphanInjections drops the record of name unless the session has a meta by now, and
// reports whether it did.
func RemoveOrphanInjections(name string) (removed bool, err error) {
	sessionLockMu.Lock()
	defer sessionLockMu.Unlock()
	if _, st := session.ReadMetaState(name); st != session.MetaAbsent {
		return false, nil
	}
	if err := injectionStore.Delete(name); err != nil {
		return false, err
	}
	return true, nil
}

// ClearStagedInjections removes the unfinished copies a killed Agent left in the store: a record
// being written, and one a restore from the trash had staged. They hold the same text, and
// nothing reads or replaces them. Call it at Agent start, before a request can start a restore.
func ClearStagedInjections() error {
	sessionLockMu.Lock() // held by every write of a record
	defer sessionLockMu.Unlock()
	var errs []error
	for dir, prefix := range map[string]string{
		filepath.Join(injectionStore.Dir(), fstore.StagingSubdir): "",
		injectionStore.Dir(): ".restore-",
	} {
		staged, err := os.ReadDir(dir)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
		for _, e := range staged {
			if e.IsDir() || !strings.HasPrefix(e.Name(), prefix) {
				continue
			}
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// recordInjection remembers a prompt injected into a session, tagged with its origin, so the
// transcript can attribute the matching user turn. Deduped by text and files (a resend needn't
// duplicate; a re-injection from a different source updates the origin) and capped (newest
// kept). files are the attachments that go beside the text, none when the text names them.
//
// Always call this BEFORE the injection itself. Tagging re-reads this file on every request,
// so if the record lands after the transcript's user line, a poll arriving in that gap returns
// the same turn with no origin. The mirror never re-fetches a turn it already has (increments
// carry only what is newer than since), so a turn once delivered plain stays unbadged until
// the screen is reopened. A peer send always waits for delivery confirmation (i.e. for the
// user line to appear in the transcript), so recording afterwards opens that gap structurally
// — measured: 524ms.
func recordInjection(name, text, source string, files ...string) {
	text = strings.TrimSpace(text)
	var n *transcript.Notice
	if scheduleInjectionSource(source) != "" && isLimitResumeNotice(text) {
		// The usage-limit resume arrives through /input as a schedule's prompt, so this is the
		// one notice recognised by its text: the fixed wording behind the Agent's own prefix.
		n = &transcript.Notice{Kind: transcript.NoticeLimitResume}
	}
	storeInjection(name, injectedPrompt{Text: text, Source: source, Notice: n, Files: files})
}

// recordNotice is recordInjection for an Agent notice, with what it says as data for the mirror.
func recordNotice(name, text string, n *transcript.Notice) {
	storeInjection(name, injectedPrompt{Text: strings.TrimSpace(text), Source: TurnSourceNotice, Notice: n})
}

// storeInjection adds one record under the meta lock. The lock serializes the read-modify-write
// (concurrent injections would drop each other's record), and a delete takes it to remove the
// meta: a record stored after that would leave the prompt's text behind for good.
func storeInjection(name string, in injectedPrompt) {
	if !session.ValidName(name) || in.Text == "" {
		return
	}
	sessionLockMu.Lock()
	defer sessionLockMu.Unlock()
	if _, st := session.ReadMetaState(name); st == session.MetaAbsent {
		return
	}
	list, _ := injectionStore.Read(name)
	// The same input again moves to the end: the latest origin wins, also over a record of the
	// same text with other files.
	list = slices.DeleteFunc(list, func(e injectedPrompt) bool { return e.Text == in.Text && slices.Equal(e.Files, in.Files) })
	list = append(list, in)
	if len(list) > maxOperatorInjections {
		list = list[len(list)-maxOperatorInjections:]
	}
	_ = injectionStore.Write(name, list)
}

// copyProjectInjection gives a fork the record of the project's text in the conversation it copied,
// so that the text is folded there too (tagInjectedTurns).
func copyProjectInjection(from, to string) {
	list, _ := injectionStore.Read(from)
	for _, e := range withFirstPrompt(from, list) {
		if e.Block != "" {
			storeInjection(to, e)
		}
	}
}

// recordOperatorInjection is the operator-origin convenience wrapper (docs/log/30 ②), kept so
// the several operator-injection call sites read unchanged.
func recordOperatorInjection(name, text string) { recordInjection(name, text, TurnSourceOperator) }

// fleetGraphActorFor derives an InstructEvent's `from` (ADR 0096 decision 4) from the
// SAME TurnSource* vocabulary recordInjection's callers already classify by — one
// switch, so the graph and the mirror badge can never disagree about who sent a prompt.
// reportTo and spawnParent are each non-empty only at the one or two call sites that
// actually have them; every other caller passes "".
func fleetGraphActorFor(source, reportTo, spawnParent string) string {
	switch source {
	case TurnSourceOperator:
		if reportTo == "" {
			return "" // no conversation to attribute to — drop rather than mis-attribute
		}
		return "conv:" + reportTo
	case TurnSourceSchedule, TurnSourceScheduleManual:
		return "schedule"
	case TurnSourceDiscord:
		return "bridge:discord"
	case TurnSourceSlack:
		return "bridge:slack"
	case TurnSourceSpawn:
		return spawnParent // the parent session — a real lane, not a special ActorId spelling
	case TurnSourceMCP:
		return "" // a connection, not a lane or the member: drop rather than mis-attribute
	case TurnSourceAutoResume, TurnSourceNotice:
		return "agent" // AF's own nudge, never the user (docs/log/47 §4-6)
	default:
		return ""
	}
}

// recordFleetGraphInstruct appends the graph's instruct line for a prompt about to be
// delivered (ADR 0096 write site ⑦). Peer sends are recorded separately by
// RecordPeer (session_input.go, where peer_intent is still in scope) — this only ever
// fires for source != "peer".
func recordFleetGraphInstruct(to, source, reportTo, spawnParent, excerpt string) {
	from := fleetGraphActorFor(source, reportTo, spawnParent)
	if from == "" || to == "" {
		return
	}
	fleetgraph.RecordInstruct(from, to, source, excerpt)
}

// operatorInjections returns the distinct prompt texts recorded for a session (nil when
// none). Used by tests.
func operatorInjections(name string) []string {
	list, _ := injectionStore.Read(name)
	out := make([]string, 0, len(list))
	for _, e := range list {
		out = append(out, e.Text)
	}
	return out
}

// tagInjectedTurns stamps each user turn whose text matches a recorded injection with that
// injection's origin (transcript.Turn.Source). A cheap no-op when nothing was injected (the
// common case: one file read, then return).
//
// Slash-command / skill injections need a second matching form: the injected text is the
// raw "/scout arg" the sender posted, but claude logs the turn as a
// `<command-name>/<command-message>` tag block (either tag first — measured on 2.1.215,
// skills are message-first), so an exact text compare never hits and the badge silently
// vanished for every injected slash command. claude.CommandSlashForm recovers "/name args" from the
// tag block so those turns tag too.
func tagInjectedTurns(name string, turns []transcript.Turn) {
	if len(turns) == 0 {
		return
	}
	list, _ := injectionStore.Read(name)
	if list = withFirstPrompt(name, list); len(list) == 0 {
		return
	}
	var echo agents.AttachmentEcho
	if m, ok := session.ReadMeta(name); ok {
		echo, _ = registeredCap[agents.AttachmentEcho](m.Kind)
	}
	byText := make(map[string]injectedPrompt, len(list))
	for _, e := range list {
		// Such a turn also names the files (findWithFiles). Without them the text can be the
		// project's block alone, which is what a member who quotes it writes.
		if echo != nil && e.Block != "" && len(e.Files) > 0 {
			continue
		}
		byText[e.Text] = e
		// claude is typed the shaped form (claude.ShapePrompt), so that is what its turn records.
		if q := claude.ShapePrompt(e.Text); q != e.Text {
			byText[q] = e
		}
	}
	find := func(text string) (injectedPrompt, bool) {
		rec, hit := byText[text]
		if !hit {
			if slash := claude.CommandSlashForm(text); slash != "" {
				rec, hit = byText[slash]
			}
		}
		if !hit {
			// A held operator or scheduled prompt delivered after a restart carries a queue-time
			// mark the recorded text does not (agents.MarkHeldInstruction).
			if orig, ok := agents.StripHeldMark(text); ok {
				rec, hit = byText[strings.TrimSpace(orig)]
			}
		}
		return rec, hit
	}
	// A Managed input's attachments travel beside its text, so the turn some kinds log is not the
	// recorded text. Only what a record's own files add is taken off: the member may write the
	// same words.
	findWithFiles := func(text string) (injectedPrompt, bool) {
		if echo == nil {
			return injectedPrompt{}, false
		}
		for i := len(list) - 1; i >= 0; i-- {
			prompt, ok := echo.PromptOfTurn(text, list[i].Files)
			if !ok {
				continue
			}
			// As logged first: the recorded text may itself end in a held mark.
			orig, held := agents.StripHeldMark(prompt)
			if prompt == list[i].Text || held && strings.TrimSpace(orig) == list[i].Text {
				return list[i], true
			}
		}
		return injectedPrompt{}, false
	}
	for i := range turns {
		if turns[i].Role != "user" {
			continue
		}
		text := strings.TrimSpace(turns[i].Text)
		rec, hit := find(text)
		if !hit {
			rec, hit = findWithFiles(text)
		}
		if hit {
			turns[i].Source, turns[i].Notice, turns[i].Project = rec.Source, rec.Notice, rec.Block != ""
		}
	}
}

// withFirstPrompt adds a project's first prompt to the records of name when it is not among them:
// later input can have pushed it out, or it could not be written.
func withFirstPrompt(name string, list []injectedPrompt) []injectedPrompt {
	m, found := session.ReadMeta(name)
	if !found {
		return list
	}
	p, ok := readFirstPrompt(m)
	if !ok || p.Block == "" || p.Attempts == 0 {
		return list
	}
	// In both forms: the execution method can have changed since it was sent.
	for _, managed := range []bool{false, true} {
		in := p.injection(p.prompt(m.Kind, managed), managed)
		if !slices.ContainsFunc(list, func(e injectedPrompt) bool { return e.Text == in.Text && slices.Equal(e.Files, in.Files) }) {
			list = append([]injectedPrompt{in}, list...)
		}
	}
	return list
}

// turnOrigin is the TurnInput origin for an injection whose badge is badge (badgeOriginOf's
// vocabulary; "" = unmarked, which is the member's own input). from names the sending session
// of a peer message or the parent of a spawn. The two vocabularies are spelled alike on purpose
// (TestTurnOriginMatchesBadgeVocabulary): the driver's origin and the mirror's badge must not
// disagree about the same input.
func turnOrigin(badge, from string) agents.Origin {
	switch badge {
	case "":
		return agents.Origin{Kind: agents.OriginMember}
	case turnSourcePeer, TurnSourceSpawn:
		return agents.Origin{Kind: badge, From: from}
	default:
		return agents.Origin{Kind: badge}
	}
}
