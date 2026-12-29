package assistmain

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"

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
	out := &VoiceView{Checking: !known, Off: v.Off, Extracts: !v.NoExtracts}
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
		v.Seen = c.Seen
	}
	if c.Off != nil {
		v.Off = *c.Off
	}
	if c.Extracts != nil {
		v.NoExtracts = !*c.Extracts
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
