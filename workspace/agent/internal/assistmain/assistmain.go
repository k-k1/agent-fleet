// Package assistmain keeps the renewed Assistant's main conversation (ADR 0159 decision 2): what
// the Assistant said, for display. No model reads it. It joins the facts the Control Plane hands
// down with the Agent's own (assistfacts), and records one summary a day of what waits.
//
// A summary holds its facts and no sentence: the Console words them, in the language the member
// reads now. It is not rewritten when a fact changes; the Console compares it with the present facts.
package assistmain

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistfacts"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
)

const (
	// maxProposals is how many facts a summary names. The rest is in "To do".
	maxProposals = 3
	// maxMessages caps the record; the oldest go first.
	maxMessages = 200
)

// KindSummary is the daily summary.
const KindSummary = "summary"

// Fact is a fact of either side. The fields beside the Agent's own are the Control Plane's
// (control-plane/internal/assistfacts), which only pass through here.
type Fact struct {
	assistfacts.Fact
	ItemKind string    `json:"itemKind,omitempty"`
	Repo     string    `json:"repo,omitempty"`
	Started  []Started `json:"started,omitempty"`
	Detail   string    `json:"detail,omitempty"`
	Messages int       `json:"messages,omitempty"`
}

// Started is a session once started for a work item.
type Started struct {
	Session string `json:"session"`
	At      string `json:"at"`
}

// Message is one thing the Assistant said.
type Message struct {
	ID   string `json:"id"`
	Kind string `json:"kind"`
	At   string `json:"at"`
	// Day is the local date a summary is of. There is one summary a day.
	Day string `json:"day,omitempty"`
	// Zone is the one that Day is of, absent from an Agent that took the workspace's. Covers are the
	// events the summary of a day was written with, also those it left to "To do": they make no message of
	// their own. Kept with the summary, so that both are stored or neither. Neither is shown.
	Zone   string   `json:"zone,omitempty"`
	Covers []string `json:"covers,omitempty"`
	// Facts are what it proposes, as they were then, most pressing first.
	Facts []Fact `json:"facts"`
	// More counts the facts it left to "To do".
	More int `json:"more,omitempty"`
	// Hidden is how many the member had hidden, told when nothing else waited.
	Hidden int `json:"hidden,omitempty"`
	// Unsure names the sources that did not tell everything, so that a short summary is not taken
	// for a quiet day.
	Unsure []Unsure `json:"unsure,omitempty"`
	// Thread is set for KindThread alone.
	Thread *Line `json:"thread,omitempty"`
	// Said is what a model wrote for a summary, nil for one in fixed wording.
	Said *Said `json:"said,omitempty"`
	// Press names the press on "New summary" that asked for it: one press writes one.
	Press string `json:"press,omitempty"`
	// Found is what the member's MCP sources gave a summary, nil without sources.
	Found *Found `json:"found,omitempty"`
}

// Unsure is a source that did not tell everything, and the reasons its gaps gave.
type Unsure struct {
	Source  string   `json:"source"`
	Reasons []string `json:"reasons"`
}

// lookPress is the refresh of a view that reads again by itself: only a member who opens it, or presses,
// gets a summary. It takes the place of a press because an older Control Plane hands that down too.
const lookPress = "look"

// Handed is what the Control Plane sends: its half of the facts, and the member's press on
// "New summary" when this is one.
type Handed struct {
	Facts   []Fact               `json:"facts"`
	Sources []assistfacts.Source `json:"sources"`
	Refresh string               `json:"refresh,omitempty"`
	// signed: the member's own request, by the Control Plane's mark. Any other, from an older Control
	// Plane or a session of the workspace, moves no model.
	signed bool
	// morning: the Agent's own run at the member's hour, which nobody asked for, and from the beginning
	// (dayVoice.From) it is of. began is when that run started: it decides the date and whether the
	// hour has come, because the collection can run past midnight.
	morning bool
	from    string
	began   time.Time
}

// View is the answer: the conversation, and everything that waits now.
type View struct {
	CollectedAt string               `json:"collectedAt"`
	Messages    []Message            `json:"messages"`
	ReadTo      string               `json:"readTo"`
	Facts       []Fact               `json:"facts"`
	Sources     []assistfacts.Source `json:"sources"`
	// Offers are the starts the facts allow now, Threads what was started.
	Offers  []Offer  `json:"offers"`
	Threads []Thread `json:"threads"`
	// Questions are those one press can answer, Given what was pressed for the ones still waiting.
	Questions []AnswerOffer `json:"questions"`
	Given     []Given       `json:"given"`
	// Hidden are those of Facts that the member hid. Which sources are off, whose facts are here too, is
	// in Voice.
	Hidden []Hidden `json:"hidden"`
	// Voice is absent when its record could not be read.
	Voice *VoiceView `json:"voice,omitempty"`
}

// record is what is kept: Messages and ReadTo, the newest message the member has seen, in one file,
// Threads in another (threadsPath).
type record struct {
	Messages []Message `json:"messages"`
	ReadTo   string    `json:"readTo,omitempty"`
	Threads  []Thread  `json:"-"`
	said     bool      // a message is new
}

// Keeper owns the record.
type Keeper struct {
	Path func() string
	// Seed is the record of an Agent from before the threads, read while there is none at Path. Such an
	// Agent, which can still write while a deployment rolls, drops the lines about threads.
	Seed    func() string
	Now     func() time.Time
	Collect func(ctx context.Context, extracts bool) (assistfacts.Snapshot, error)
	// Launch, Create and Sight are sessionx.LaunchLikeOf, CreateLike and ThreadOf.
	Launch func(session string) (sessionx.LaunchLike, bool)
	Create func(l sessionx.LaunchLike, id, title, prompt string) (code int, body []byte)
	Sight  func(session, created string) sessionx.ThreadSight
	// Reply is sessionx.AnswerAsk.
	Reply func(ctx context.Context, o sessionx.AskOffer, choice int) error
	// Over is assistfacts.Ledger.Over.
	Over func(key, version string) bool
	// To is where a model call would go now; ok is false while that is not known yet. Ask makes the
	// one call, to that destination or not at all, and asks allowed right before the text goes out. Problem is the scanner of assistfacts.Clean, Lang
	// the language the member reads.
	To      func() (to chatx.Destination, ok bool)
	Ask     func(ctx context.Context, to chatx.Destination, allowed func() error, trigger, persona, prompt string) (string, error)
	Problem func(string) string
	Lang    func() string

	// FromCP asks the Control Plane for its half, for the summary that nobody opened the view for.
	FromCP func(ctx context.Context) (Handed, error)
	// SwitchesFromCP reports the time zone to the Control Plane and asks for the switches it holds, nil
	// where it cannot be asked.
	SwitchesFromCP func(ctx context.Context, zone string) (Switches, error)
	// booked is the summary this workspace was started for, nil for any other start.
	booked atomic.Pointer[booking]
	// heard is the last answer of SwitchesFromCP, nil before the first.
	heard atomic.Pointer[Switches]
	// bridged: the Control Plane answered that question, so it can be told to start this workspace.
	bridged atomic.Bool

	// MCP are the member's sources, nil where there are none to read.
	MCP MCPSources
	// finding counts the summaries whose sources are being read or written about.
	finding atomic.Int32

	// Zone is the member's time zone, OnScreen whether they look at a session now, and Notify puts the
	// notification of a message during the day.
	Zone     func() *time.Location
	OnScreen func(session string) bool
	Notify   func(id string, until time.Time) error
	// Notified reports whether the event of f by reason has a notification of its own: a second one
	// would tell it twice.
	Notified func(f Fact, reason string) bool

	mu sync.Mutex
	// launching are the starts this process has under way.
	launching map[string]bool
	writes    sync.WaitGroup // the calls under way, for tests
	// Of Day alone, which runs once at a time: a message that waits to be checked and stored, and the
	// ids whose notification could not be put.
	draft *draft
	// wake has RunDay look at once.
	wake   chan struct{}
	unsent []unsent
}

func recordPath() string {
	return filepath.Join(paths.AgentStateDir(), "assistant-main", "conversation.json")
}
func seedPath() string { return filepath.Join(paths.AgentStateDir(), "assistant-main", "main.json") }

// ErrUnknownMessage: the message to mark as read is not in the record.
var ErrUnknownMessage = errors.New("no such message")

// Open collects the facts and answers the conversation, with today's summary written if there is
// none yet and the member's hour has passed. The day is the member's at the time of asking: a collection
// that runs past midnight speaks of the day before, and must not take the place of the new day's summary.
//
// A model writes the summary only when the member may be written to (Voice). Its claim is stored
// first, then its message in fixed wording: whatever becomes of the call, it is not made again.
func (k *Keeper) Open(ctx context.Context, handed Handed) (View, error) {
	v, _, err := k.open(ctx, handed)
	return v, err
}

// open is Open. daily is the day's summary when this call wrote it, also beside an error that came after.
func (k *Keeper) open(ctx context.Context, handed Handed) (v View, daily *Message, err error) {
	asked := k.Now()
	voice, voiceView := k.voiceNow()
	of := asked // the instant whose date the summary is of
	if handed.morning {
		of = handed.began
	}
	at := k.localOf(of)
	press, look := handed.Refresh, handed.Refresh == lookPress
	if look {
		press = ""
	}
	if !handed.signed {
		press = ""
	}
	may := func() bool {
		if handed.morning { // only the first message that tells of it allows a call without the member
			return voice.Seen != nil && voice.modelByDay(*voice.Seen) && voiceView.reaches(voice)
		}
		return handed.signed && voice.speaks(press != "") && voiceView.reaches(voice)
	}
	own, err := k.Collect(ctx, may() && voice.quotes() && !look && k.due(at, press, voice.summaryHour()))
	if err != nil {
		return View{}, nil, err
	}
	// After the facts, which take a while, and before the claim. Asked again right before the model.
	if handed.morning && !k.mayUnasked(ctx, at.Format(time.DateOnly)) {
		return View{}, nil, nil
	}
	facts := append(asFacts(own.Facts), handed.Facts...)
	slices.SortStableFunc(facts, func(a, b Fact) int { return rank(a) - rank(b) })
	v = View{CollectedAt: own.CollectedAt, Facts: facts, Sources: append(slices.Clone(own.Sources), handed.Sources...), Voice: voiceView}
	v.Questions, v.Given = k.questions(own.Facts)

	unlock, err := k.lock()
	if err != nil {
		return View{}, nil, err
	}
	defer unlock()
	at = k.localOf(of) // a summary stored meanwhile can have settled the day
	now, err := k.voice()
	if handed.morning && (err != nil || !now.speaksByDay() || now.day.From != handed.from) {
		return View{}, nil, err // turned off during the collection, and maybe on again
	}
	if handed.morning && !morningAt(at, now.summaryHour()) {
		return View{}, nil, nil // the hour was moved during the collection
	}
	hour := now.summaryHour()
	if err != nil {
		log.Printf("assistant: %v", err)
		voice = Voice{} // no model: what may go to it is not known
	}
	// It can have changed during the collection. Without it a summary could name what the member hid.
	if now.hides, err = k.readHides(); err != nil {
		return View{}, nil, err
	}
	voice.hides = now.hides
	if v.Voice != nil {
		v.Voice.Sources = now.hides.choices()
	} else if len(now.hides.Off) > 0 {
		return View{}, nil, errors.New("the view cannot tell which sources are off")
	}
	v.Offers = k.offers(own.Facts, now.hides)
	waits := now.hides.inSight(facts, k.Now())
	rec, err := k.load()
	if err != nil {
		return View{}, nil, err
	}
	v.Hidden = now.hides.among(append(slices.Clone(facts), suggested(rec.Messages)...), k.Now())
	// Before the summary: what a thread did came first.
	threadsChanged, unthreaded := false, false
	if rec.Threads, err = k.loadThreads(); err != nil {
		// The conversation stays readable. Nothing can be started without the threads.
		log.Printf("assistant: %v", err)
		v.Offers, unthreaded = []Offer{}, true
	} else {
		was := slices.Clone(rec.Threads)
		k.follow(&rec, now.hides.inSight(asFacts(own.Facts), k.Now()))
		threadsChanged = !sameThreads(was, rec.Threads)
	}
	claims, err := k.claims()
	if err != nil {
		log.Printf("assistant: %v", err) // the summary keeps its fixed wording
	}
	if rec.pressed(press) || claims.pressed(press) {
		press = "" // sent again: no more than a look
	}
	// Checked here too: a claim of a request that was given up would cost the day its summary.
	if err := ctx.Err(); err != nil {
		return View{}, nil, fmt.Errorf("the main conversation could not be written: %w", err)
	}
	var writing *Message
	claimed, finding := false, ""
	since := rec.lastSummary() // before this one is said
	if day, due := rec.due(at, k.Now().In(at.Location()), press, hour); due && !look {
		shown := named(waits, since)
		m := Message{ID: newID(), Kind: KindSummary, At: asked.UTC().Format(time.RFC3339), Day: day, Press: press,
			Facts: shown, More: beyond(waits, shown), Unsure: unsure(v.Sources, now.hides, counted(waits) == 0)}
		if counted(waits) == 0 {
			m.Hidden = len(v.Hidden)
		}
		if err == nil && len(waits) > 0 && may() && !(press == "" && claims.day(day)) {
			m.Said, writing = &Said{State: SaidWriting}, &m
		}
		// Before the message: without its claim nothing may be shown as being written. A press is
		// claimed in fixed wording too, or it would count as a new one on another day.
		if err == nil && (writing != nil || press != "") {
			if err := k.saveClaims(append(slices.Clone(claims), claim{ID: m.ID, Day: day, Press: press})); err != nil {
				log.Printf("assistant: %v", err)
				m.Said, writing = nil, nil
			} else {
				claimed = true
			}
		}
		// The day's summary and "New summary" read the sources; opening the view at another time does
		// not. Unasked, only once the member was told what is read and while nothing is paused. Whether
		// a model gets the answers is decided apart, before the call.
		unasked := (handed.morning || handed.signed && press == "") && voice.told() && !voice.Off
		if (unasked || handed.signed && press != "") && k.hasSources() {
			m.Found, finding = &Found{State: SaidWriting}, m.ID
		}
		if day != "" {
			m.Zone, m.Covers = at.Location().String(), covers(own.Facts, k.Now())
			daily = &m
		}
		rec.say(m)
	}
	if rec.said {
		// Checked last thing before the record is replaced: a summary nobody was shown would stand
		// for the whole day, and the waits before it (the collection, the lock, the disk) are long.
		if err := k.save(rec, ctx.Err); err != nil {
			if claimed { // no call was made, and the same press may come again
				if err := k.saveClaims(claims); err != nil {
					log.Printf("assistant: %v", err)
				}
			}
			return View{}, nil, err
		}
	}
	if writing != nil || finding != "" {
		// Taken here: v is the result, which a return below replaces.
		asked := !handed.morning && handed.signed
		var in material
		if writing != nil {
			in = material{facts: waits, since: since, offers: v.Offers, unsure: writing.Unsure, told: rec.told(writing.ID), asked: asked, morning: handed.morning, date: at.Format(time.DateOnly), hides: now.hides}
			if !unthreaded { // what the sessions were started with is not known then
				in.extracts, in.bred = voice.extracts(own.Extracts, facts, rec.Threads, k.Now())
			}
		}
		k.writes.Add(1)
		if finding != "" {
			k.finding.Add(1)
		}
		// One after the other: the facts of the first do not wait for a slow source.
		go func() {
			defer k.writes.Done()
			if writing != nil {
				k.speak(writing.ID, *voice.Seen, press != "", in)
			}
			if finding != "" {
				defer k.finding.Add(-1)
				k.find(finding, press != "", at.Format(time.DateOnly))
			}
		}()
	}
	// After the lines about them: the other way round, a request given up in between loses a line.
	if threadsChanged {
		if err := k.saveThreads(rec.Threads); err != nil {
			return View{}, daily, err
		}
	}
	v.Messages, v.ReadTo, v.Threads = k.shown(rec.Messages), rec.ReadTo, append([]Thread{}, rec.Threads...)
	return v, daily, nil
}

// Read records that the member has seen the conversation up to id. It never goes back, because two
// tabs can show different parts of it.
func (k *Keeper) Read(id string) error {
	unlock, err := k.lock()
	if err != nil {
		return err
	}
	defer unlock()
	rec, err := k.load()
	if err != nil {
		return err
	}
	at := func(id string) int { return slices.IndexFunc(rec.Messages, func(m Message) bool { return m.ID == id }) }
	to := at(id)
	if to < 0 {
		return ErrUnknownMessage
	}
	if to <= at(rec.ReadTo) {
		return nil
	}
	rec.ReadTo = id
	return k.save(rec, nil)
}

func (k *Keeper) load() (record, error) {
	b, err := os.ReadFile(k.Path())
	if errors.Is(err, fs.ErrNotExist) && k.Seed != nil {
		b, err = os.ReadFile(k.Seed())
	}
	if errors.Is(err, fs.ErrNotExist) {
		return record{}, nil
	}
	if err != nil {
		return record{}, fmt.Errorf("the main conversation could not be read: %w", err)
	}
	var file struct {
		Messages []json.RawMessage `json:"messages"`
		ReadTo   json.RawMessage   `json:"readTo"`
	}
	if err := json.Unmarshal(b, &file); err != nil {
		// It does not mend by itself, and refusing would leave the member without the Assistant.
		log.Printf("assistant: the main conversation is damaged and starts over: %v", err)
		return record{}, nil
	}
	var readTo string
	if err := json.Unmarshal(file.ReadTo, &readTo); err != nil && len(file.ReadTo) > 0 {
		log.Printf("assistant: the read mark of the main conversation is damaged and starts over: %v", err)
		readTo = ""
	}
	return mended(file.Messages, readTo), nil
}

// mended is the record without its damaged messages. The Control Plane refuses an answer with one of
// them whole (checkAnswer), so a single one would hide the conversation until it left the record.
func mended(raws []json.RawMessage, readTo string) record {
	out := record{ReadTo: readTo}
	ids := map[string]bool{}
	for _, raw := range raws {
		var m Message
		err := json.Unmarshal(raw, &m) // a field of another type leaves the others, the id too
		if err == nil && !m.Said.whole() {
			m.Said = &Said{State: SaidFailed} // of a newer Agent: its facts still stand in fixed wording
		}
		if err != nil || !m.whole() || ids[m.ID] {
			if readTo != "" && m.ID == readTo && !ids[m.ID] { // what is before it was read too
				out.ReadTo = ""
				if n := len(out.Messages); n > 0 {
					out.ReadTo = out.Messages[n-1].ID
				}
			}
			continue
		}
		ids[m.ID] = true
		out.Messages = append(out.Messages, m)
	}
	if n := len(raws) - len(out.Messages); n > 0 {
		log.Printf("assistant: %d damaged messages of the main conversation are left out", n)
	}
	return out
}

func (m Message) whole() bool {
	return m.ID != "" && m.Kind != "" && m.At != "" && (m.Kind != KindThread || m.Thread.whole()) &&
		!slices.ContainsFunc(m.Facts, func(f Fact) bool {
			return f.Key == "" || f.Version == "" || f.Kind == "" || f.Seen == "" || f.Since == "" || f.ObservedAt == "" || len(f.Reasons) == 0
		}) &&
		!slices.ContainsFunc(m.Unsure, func(u Unsure) bool { return u.Source == "" || len(u.Reasons) == 0 }) &&
		m.Found.whole()
}

func (k *Keeper) save(rec record, check func() error) error {
	defer sendgen.Basis()() // a draft is judged from the message that holds it
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	if err := fstore.WriteFileAtomicChecked(k.Path(), b, 0o600, check); err != nil {
		return fmt.Errorf("the main conversation could not be written: %w", err)
	}
	return nil
}

// unsure leaves out what is off, unless the message says that nothing waits.
func unsure(sources []assistfacts.Source, h hides, none bool) (out []Unsure) {
	for _, s := range sources {
		var why []string
		if h.off(s.Name) {
			if none {
				out = append(out, Unsure{Source: s.Name, Reasons: []string{"off"}})
			}
			continue
		}
		if !s.Read {
			why = append(why, assistfacts.GapUnreadable)
		}
		for _, g := range s.Gaps {
			if !slices.Contains(why, g.Reason) {
				why = append(why, g.Reason)
			}
		}
		if len(why) > 0 {
			out = append(out, Unsure{Source: s.Name, Reasons: why})
		}
	}
	return out
}

// ranks is the fixed order: who waits for an answer, then what is broken, then what is finished and
// needs a last step, then work to take up. An unknown reason of a newer Control Plane comes last.
var ranks = [][]string{
	{"session:question", "session:plan", "session:permission"},
	{"session:blocked", "session:spend_limit", "session:turn_failed"},
	{"sign_in:"},
	{"schedule:approval", "queue:unconfirmed", "queue:held"},
	{"schedule:failed", "schedule:skipped", "queue:"},
	{"pull_request:checks_failed", "pull_request:conflict", "pull_request:changes_requested"},
	{"pull_request:ready"},
	{"working_copy:"},
	{"work_item:in_progress"},
	{"work_item:"},
}

// suggested are the records the messages propose, as hides knows things.
func suggested(messages []Message) (out []Fact) {
	for _, m := range messages {
		if m.Found != nil {
			for _, s := range m.Found.Proposals {
				out = append(out, itemFact(s.Key, s.Version))
			}
			for _, r := range slices.Concat(m.Found.Listed, m.Found.Others) {
				out = append(out, itemFact(r.Key, r.Version))
			}
		}
	}
	return out
}

// rank is the place of f's most pressing reason in ranks. An entry that ends in ":" takes every
// reason of its kind that has no place of its own.
func rank(f Fact) int {
	best := len(ranks)
	for _, r := range f.Reasons {
		place := len(ranks)
		for i, names := range ranks {
			if slices.Contains(names, f.Kind+":"+r) {
				place = i
				break
			}
			if slices.Contains(names, f.Kind+":") {
				place = i
			}
		}
		best = min(best, place)
	}
	return best
}

func newID() string {
	var b [9]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
