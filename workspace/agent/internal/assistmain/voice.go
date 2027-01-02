package assistmain

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"
)

// Voice is what the member was told and chose about the Assistant's own messages (ADR 0159 decisions
// 5 and 12). The zero value sends nothing to a model: nobody was told where it goes.
type Voice struct {
	// Seen is the destination the first message named when the Console showed it.
	Seen *chatx.Destination `json:"seen,omitempty"`
	// Off stops what the Assistant writes by itself. "New summary" still works.
	Off bool `json:"off,omitempty"`
	// NoExtracts keeps the text of the member's sessions out of a call.
	NoExtracts bool `json:"noExtracts,omitempty"`
	// day is kept in a file of its own: an older Agent that saves this one drops what it does not know.
	day dayVoice
	// hides has its own file for the same reason.
	hides hides
	// summary has one too.
	summary summaryVoice
}

// summaryVoice is what the member chose about the day's summary.
type summaryVoice struct {
	// Hour is when it is written, in the member's time zone; nil is the default.
	Hour *int `json:"hour,omitempty"`
	// Held is the version of the Control Plane's switches that was applied.
	Held int64 `json:"held,omitempty"`
}

const defaultSummaryHour = 8

// dayVoice is what the member was told and chose about the messages during the day.
type dayVoice struct {
	// Told: a first message that announces them was shown, For the destination it named. Without one the
	// messages have fixed wording: the first message before dayTerms said that nothing but the summaries
	// calls a model.
	Told bool               `json:"told,omitempty"`
	For  *chatx.Destination `json:"for,omitempty"`
	// From is when they began. What happened before is not news, and each beginning has its own.
	From string `json:"from,omitempty"`
	// SourcesTold: a message of sourceTerms was shown, SourcesFor the destination it named. An older
	// Console never sets them, so nothing of a source is sent for a member it told.
	SourcesTold bool               `json:"sourcesTold,omitempty"`
	SourcesFor  *chatx.Destination `json:"sourcesFor,omitempty"`
	// Limit is how many a day at most, Quiet the hours without any; nil is the default.
	Limit *int   `json:"limit,omitempty"`
	Quiet *Quiet `json:"quiet,omitempty"`
}

// dayTerms is the first message that tells of the messages during the day, sourceTerms the one that
// also tells that the answers of MCP sources go out, in a call of their own.
const (
	dayTerms    = 2
	sourceTerms = 3
)

const (
	defaultLimit = 5
	maxLimit     = 20
)

var defaultQuiet = Quiet{From: 22, To: 8}

// Quiet is a span of whole hours of the member's day, From up to but not including To. It can pass
// midnight; the same hour twice is no span.
type Quiet struct {
	From int `json:"from"`
	To   int `json:"to"`
}

func (q Quiet) whole() bool { return q.From >= 0 && q.From < 24 && q.To >= 0 && q.To < 24 }

func (v Voice) speaksByDay() bool { return !v.Off && v.day.Told }

// modelByDay reports whether a model may write a message during the day, by way of to.
func (v Voice) modelByDay(to chatx.Destination) bool {
	return v.speaksByDay() && v.speaks(false) && *v.Seen == to && v.day.For != nil && *v.day.For == to
}

func (v Voice) limit() int {
	if v.day.Limit == nil {
		return defaultLimit
	}
	return min(max(*v.day.Limit, 0), maxLimit)
}

func (v Voice) hours() Quiet {
	if v.day.Quiet == nil || !v.day.Quiet.whole() {
		return defaultQuiet
	}
	return *v.day.Quiet
}

// summaryHour is the hour of the member's day from which the day has its summary.
func (v Voice) summaryHour() int {
	if h := v.summary.Hour; h != nil && *h >= 0 && *h < 24 {
		return *h
	}
	return defaultSummaryHour
}

// quiet reports whether local is in the quiet hours.
func (v Voice) quiet(local time.Time) bool {
	q, h := v.hours(), local.Hour()
	if q.From <= q.To {
		return h >= q.From && h < q.To
	}
	return h >= q.From || h < q.To
}

// quietNext is the first instant from local on that quiet holds for, and the zero time when the
// member has no quiet hours. It asks quiet itself, so a clock change cannot part the two: where the
// hour they begin at is skipped, they begin at the jump.
func (v Voice) quietNext(local time.Time) time.Time {
	if v.quiet(local) {
		return local
	}
	// Every zone's offset is a multiple of a quarter hour, so a local hour begins on one.
	const step = 15 * time.Minute
	for t := local.Truncate(step).Add(step); t.Sub(local) < 72*time.Hour; t = t.Add(step) {
		if v.quiet(t) {
			return t
		}
	}
	return time.Time{}
}

// speaks reports whether a model may be asked at all, pressed for a press of the member.
func (v Voice) speaks(pressed bool) bool {
	return v.Seen != nil && v.Seen.Whole() && (pressed || !v.Off)
}

// sourcesTo reports whether the member was told that what their sources answer goes to to.
func (v Voice) sourcesTo(to chatx.Destination) bool {
	return v.Seen != nil && *v.Seen == to && v.day.SourcesFor != nil && *v.day.SourcesFor == to
}

// told: a first message was shown, so the member knows what is read.
func (v Voice) told() bool { return v.Seen != nil || v.day.Told }

// VoiceView is the voice as the Console shows it.
type VoiceView struct {
	// To is where a call would go now, nil when none can be made. Checking: not known yet.
	To       *chatx.Destination `json:"to,omitempty"`
	Checking bool               `json:"checking,omitempty"`
	// Seen: the member was shown the first message for To.
	Seen     bool `json:"seen"`
	Off      bool `json:"off"`
	Extracts bool `json:"extracts"`
	// Terms is the first message this Agent needs shown for the messages during the day, Shown the
	// newest that was for To, or for none when no call can be made. Limit and Quiet are those of these messages.
	Terms int   `json:"terms"`
	Shown int   `json:"shown"`
	Limit int   `json:"limit"`
	Quiet Quiet `json:"quiet"`
	// Today is the limit of the day that has begun, when that is another one.
	Today *int `json:"today,omitempty"`
	// Hour is when the day's summary is written. An Agent where it cannot be chosen sends none.
	Hour int `json:"hour"`
	// CanStart: the Control Plane can be told to start this workspace for the summary, in Zone.
	CanStart bool   `json:"canStart,omitempty"`
	Zone     string `json:"zone,omitempty"`
	// Sources are those the member can turn off.
	Sources []SourceChoice `json:"sources"`
	// Latest is the newest message, by which an open view knows that it is behind. Of GET alone.
	Latest string `json:"latest,omitempty"`
}

// reaches is false when it is known that a call would not go where the member was told. One that is
// not known yet is settled by the call itself (chatx.OneShotDenyAllTo).
func (w *VoiceView) reaches(v Voice) bool {
	return w != nil && (w.Checking || w.To != nil && v.Seen != nil && *w.To == *v.Seen)
}

// SourceChoice is a source of the facts and whether it is off.
type SourceChoice struct {
	Name string `json:"name"`
	Off  bool   `json:"off"`
}

// SourceChange turns a source off or on. Without Off it says neither.
type SourceChange struct {
	Name string `json:"name"`
	Off  *bool  `json:"off"`
}

// VoiceChange is one change of the voice; an absent field stays as it is.
type VoiceChange struct {
	Seen     *chatx.Destination `json:"seen"`
	Off      *bool              `json:"off"`
	Extracts *bool              `json:"extracts"`
	// Terms is which first message was shown, for Seen or, without it, for no destination at all. An
	// older Console names none.
	Terms int    `json:"terms"`
	Limit *int   `json:"limit"`
	Quiet *Quiet `json:"quiet"`
	// Hour is when the day's summary is written.
	Hour *int `json:"hour"`
	// Source turns one source off or on.
	Source *SourceChange `json:"source"`
}

func (c VoiceChange) whole() bool {
	// The hour comes alone: beside another file's change, one could be written and the other not.
	if c.Hour != nil && c != (VoiceChange{Hour: c.Hour}) {
		return false
	}
	return (c.Source == nil || c.Source.Off != nil && slices.Contains(allSources, c.Source.Name)) && (c.Seen == nil || c.Seen.Whole()) && (c.Limit == nil || *c.Limit >= 0 && *c.Limit <= maxLimit) && (c.Quiet == nil || c.Quiet.whole()) && (c.Hour == nil || *c.Hour >= 0 && *c.Hour < 24)
}

func (k *Keeper) voicePath() string { return filepath.Join(filepath.Dir(k.Path()), "voice.json") }

func (k *Keeper) dayVoicePath() string {
	return filepath.Join(filepath.Dir(k.Path()), "day-voice.json")
}

// readDayVoice reads a damaged file as "not told yet": the first message is shown once more.
func (k *Keeper) readDayVoice(out *dayVoice) error {
	b, err := os.ReadFile(k.dayVoicePath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("the voice of the day could not be read: %w", err)
	}
	if err := json.Unmarshal(b, out); err != nil {
		log.Printf("assistant: the voice of the day is damaged and starts over: %v", err)
		*out = dayVoice{}
	}
	return nil
}

func (k *Keeper) summaryVoicePath() string {
	return filepath.Join(filepath.Dir(k.Path()), "summary-voice.json")
}

// summaryVoice reads what was chosen, nothing when the file is damaged or cannot be read: the hour says
// nothing about what may leave the workspace, so it must not take the other settings down with it.
func (k *Keeper) summaryVoice() (out summaryVoice) {
	b, err := os.ReadFile(k.summaryVoicePath())
	if errors.Is(err, fs.ErrNotExist) {
		return out
	}
	if err == nil {
		err = json.Unmarshal(b, &out)
	}
	if err != nil {
		log.Printf("assistant: the voice of the summary is not used: %v", err)
		return summaryVoice{}
	}
	return out
}

func (k *Keeper) saveSummaryVoice(s summaryVoice) error {
	defer sendgen.Decide()()
	b, err := json.Marshal(s)
	if err == nil {
		err = fstore.WriteFileAtomic(k.summaryVoicePath(), b, 0o600)
	}
	if err != nil {
		return fmt.Errorf("the voice of the summary could not be written: %w", err)
	}
	return nil
}

// voice is the record. A damaged one is silent until the member says otherwise: what it said about
// sending text out is not known.
func (k *Keeper) voice() (Voice, error) {
	b, err := os.ReadFile(k.voicePath())
	if errors.Is(err, fs.ErrNotExist) {
		b, err = []byte(`{}`), nil
	}
	if err != nil {
		return Voice{}, fmt.Errorf("the voice could not be read: %w", err)
	}
	var v Voice
	if err := json.Unmarshal(b, &v); err != nil {
		log.Printf("assistant: the voice is damaged and is taken for off: %v", err)
		v = Voice{Off: true, NoExtracts: true}
	}
	v.summary = k.summaryVoice()
	if err := k.readDayVoice(&v.day); err != nil {
		return v, err
	}
	v.hides, err = k.readHides()
	return v, err
}

// voiceNow is the voice for a view. When the record cannot be read the view has none, and the zero
// Voice beside it sends nothing.
func (k *Keeper) voiceNow() (Voice, *VoiceView) {
	v, err := k.voice()
	if err != nil {
		log.Printf("assistant: %v", err)
		return Voice{}, nil
	}
	to, known := k.To()
	return v, k.viewOf(v, to, known)
}

func (k *Keeper) viewOf(v Voice, to chatx.Destination, known bool) *VoiceView {
	out := &VoiceView{Checking: !known, Off: v.Off, Extracts: !v.NoExtracts,
		Terms: sourceTerms, Limit: v.limit(), Quiet: v.hours(), Hour: v.summaryHour()}
	if k.bridged.Load() {
		out.CanStart, out.Zone = true, k.zoneName()
	}
	if known && to.Whole() {
		out.To = &to
		out.Seen = v.Seen != nil && *v.Seen == to
	}
	if v.day.Told && (out.To == nil || v.day.For != nil && *v.day.For == to) {
		out.Shown = dayTerms
		if v.day.SourcesTold && (out.To == nil || v.day.SourcesFor != nil && *v.day.SourcesFor == to) {
			out.Shown = sourceTerms
		}
	}
	out.Sources = v.hides.choices()
	if d, err := k.dayBook(); err == nil {
		if d = d.at(k.Now(), k.localOf(k.Now()).Location(), v); d.Limit != out.Limit {
			out.Today = &d.Limit
		}
	}
	return out
}

// SetVoice makes one change.
func (k *Keeper) SetVoice(c VoiceChange) (*VoiceView, error) {
	unlock, err := k.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	return k.setVoice(c)
}

// setVoice is SetVoice for a caller that holds the lock.
func (k *Keeper) setVoice(c VoiceChange) (*VoiceView, error) {
	v, err := k.voice()
	if err != nil {
		return nil, err
	}
	// The day that has begun keeps what it began with.
	if v.speaksByDay() {
		if _, err := k.today(v, k.Now()); err != nil {
			log.Printf("assistant: %v", err)
		}
	}
	to, known := k.To() // once: the answer has to say what was compared
	// A tab can still show the message of a destination that has changed since. It must not take the
	// place of what was shown for the present one.
	if c.Seen != nil && known && *c.Seen == to {
		v.Seen = c.Seen
		if c.Terms >= dayTerms {
			v.day.Told, v.day.For = true, c.Seen
		}
		if c.Terms >= sourceTerms {
			v.day.SourcesTold, v.day.SourcesFor = true, c.Seen
		}
	}
	if c.Seen == nil && c.Terms >= dayTerms && known && !to.Whole() {
		v.day.Told = true
		if c.Terms >= sourceTerms {
			v.day.SourcesTold, v.day.SourcesFor = true, nil
		}
	}
	if c.Off != nil {
		v.Off = *c.Off
	}
	if c.Extracts != nil {
		v.NoExtracts = !*c.Extracts
	}
	if c.Limit != nil {
		v.day.Limit = c.Limit
	}
	if c.Quiet != nil {
		v.day.Quiet = c.Quiet
	}
	if c.Hour != nil {
		v.summary.Hour = c.Hour
		if err := k.saveSummaryVoice(v.summary); err != nil {
			return nil, err
		}
		return k.viewOf(v, to, known), nil // it comes alone (whole)
	}
	if c.Source != nil {
		v.hides.Off = slices.DeleteFunc(slices.Clone(v.hides.Off), func(s string) bool { return s == c.Source.Name })
		if *c.Source.Off {
			v.hides.Off = append(v.hides.Off, c.Source.Name)
		}
		v.hides.broken = false
		if err := k.saveHides(v.hides); err != nil {
			return nil, err
		}
		if c == (VoiceChange{Source: c.Source}) { // it holds now: no other file can make it read as failed
			return k.viewOf(v, to, known), nil
		}
	}
	switch {
	case !v.speaksByDay():
		v.day.From = ""
	case v.day.From == "":
		v.day.From = k.Now().UTC().Format(time.RFC3339Nano)
		defer func() { // after the lock: what stands now is told apart from what comes next
			select {
			case k.wake <- struct{}{}:
			default:
			}
		}()
	}
	defer sendgen.Decide()()
	// The day's file first: with it alone the switch still has its old value.
	for _, f := range []struct {
		path string
		v    any
	}{{k.dayVoicePath(), v.day}, {k.voicePath(), v}} {
		b, err := json.Marshal(f.v)
		if err == nil {
			err = fstore.WriteFileAtomic(f.path, b, 0o600)
		}
		if err != nil {
			return nil, fmt.Errorf("the voice could not be written: %w", err)
		}
	}
	return k.viewOf(v, to, known), nil
}
