package assistmain

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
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
	// Terms is the newest first message that was shown. One before dayTerms said that nothing but the
	// summaries calls a model, so it allows no message during the day.
	Terms int `json:"terms,omitempty"`
	// DayFrom is when the messages during the day began. What happened before is not news.
	DayFrom string `json:"dayFrom,omitempty"`
	// Limit is how many messages a day at most, Quiet the hours without any; nil is the default.
	Limit *int   `json:"limit,omitempty"`
	Quiet *Quiet `json:"quiet,omitempty"`
}

// dayTerms is the first message that tells of the messages during the day.
const dayTerms = 2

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

func (v Voice) speaksByDay() bool { return v.speaks(false) && v.Terms >= dayTerms }

func (v Voice) limit() int {
	if v.Limit == nil {
		return defaultLimit
	}
	return min(max(*v.Limit, 0), maxLimit)
}

func (v Voice) hours() Quiet {
	if v.Quiet == nil || !v.Quiet.whole() {
		return defaultQuiet
	}
	return *v.Quiet
}

// quiet reports whether local is in the quiet hours.
func (v Voice) quiet(local time.Time) bool {
	q, h := v.hours(), local.Hour()
	if q.From <= q.To {
		return h >= q.From && h < q.To
	}
	return h >= q.From || h < q.To
}

// speaks reports whether a model may be asked at all, pressed for a press of the member.
func (v Voice) speaks(pressed bool) bool {
	return v.Seen != nil && v.Seen.Whole() && (pressed || !v.Off)
}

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
	// newest that was. Limit and Quiet are those of these messages.
	Terms int   `json:"terms"`
	Shown int   `json:"shown"`
	Limit int   `json:"limit"`
	Quiet Quiet `json:"quiet"`
}

// reaches is false when it is known that a call would not go where the member was told. One that is
// not known yet is settled by the call itself (chatx.OneShotDenyAllTo).
func (w *VoiceView) reaches(v Voice) bool {
	return w != nil && (w.Checking || w.To != nil && v.Seen != nil && *w.To == *v.Seen)
}

// VoiceChange is one change of the voice; an absent field stays as it is.
type VoiceChange struct {
	Seen     *chatx.Destination `json:"seen"`
	Off      *bool              `json:"off"`
	Extracts *bool              `json:"extracts"`
	// Terms goes with Seen: which first message was shown. An older Console names none.
	Terms int    `json:"terms"`
	Limit *int   `json:"limit"`
	Quiet *Quiet `json:"quiet"`
}

func (c VoiceChange) whole() bool {
	return (c.Seen == nil || c.Seen.Whole()) && (c.Limit == nil || *c.Limit >= 0 && *c.Limit <= maxLimit) && (c.Quiet == nil || c.Quiet.whole())
}

func (k *Keeper) voicePath() string { return filepath.Join(filepath.Dir(k.Path()), "voice.json") }

// voice is the record. A damaged one is silent until the member says otherwise: what it said about
// sending text out is not known.
func (k *Keeper) voice() (Voice, error) {
	b, err := os.ReadFile(k.voicePath())
	if errors.Is(err, fs.ErrNotExist) {
		return Voice{}, nil
	}
	if err != nil {
		return Voice{}, fmt.Errorf("the voice could not be read: %w", err)
	}
	var v Voice
	if err := json.Unmarshal(b, &v); err != nil {
		log.Printf("assistant: the voice is damaged and is taken for off: %v", err)
		return Voice{Off: true, NoExtracts: true}, nil
	}
	return v, nil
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
	return v, viewOf(v, to, known)
}

func viewOf(v Voice, to chatx.Destination, known bool) *VoiceView {
	out := &VoiceView{Checking: !known, Off: v.Off, Extracts: !v.NoExtracts,
		Terms: dayTerms, Shown: v.Terms, Limit: v.limit(), Quiet: v.hours()}
	if known && to.Whole() {
		out.To = &to
		out.Seen = v.Seen != nil && *v.Seen == to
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
	v, err := k.voice()
	if err != nil {
		return nil, err
	}
	// A tab can still show the message of a destination that has changed since. It must not take the
	// place of what was shown for the present one.
	to, known := k.To() // once: the answer has to say what was compared
	if c.Seen != nil && known && *c.Seen == to {
		v.Seen, v.Terms = c.Seen, min(max(v.Terms, c.Terms), dayTerms)
	}
	if c.Off != nil {
		v.Off = *c.Off
	}
	if c.Extracts != nil {
		v.NoExtracts = !*c.Extracts
	}
	if c.Limit != nil {
		v.Limit = c.Limit
	}
	if c.Quiet != nil {
		v.Quiet = c.Quiet
	}
	if !v.speaksByDay() {
		v.DayFrom = ""
	} else if v.DayFrom == "" {
		v.DayFrom = k.stamp()
	}
	b, err := json.Marshal(v)
	if err == nil {
		err = fstore.WriteFileAtomic(k.voicePath(), b, 0o600)
	}
	if err != nil {
		return nil, fmt.Errorf("the voice could not be written: %w", err)
	}
	return viewOf(v, to, known), nil
}
