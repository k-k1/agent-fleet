package assistfacts

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"regexp"
)

// SessionName is the form of a session's name.
var SessionName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

// Place is where a proposed session starts: in the working copy of the session From.
type Place struct {
	From          string `json:"from"`
	WorkingCopyID string `json:"workingCopyId"`
}

// offer is what the Control Plane reads of an Agent's offer (workspace/agent/internal/assistmain).
type offer struct {
	Key     string `json:"key"`
	Version string `json:"version"`
	Folder  string `json:"folder"`
	Launch  struct {
		Place
		Dir        string `json:"dir"`
		Kind       string `json:"kind"`
		Driver     string `json:"driver"`
		Route      string `json:"route"`
		Connection string `json:"connection"`
		Picked     bool   `json:"picked"`
	} `json:"launch"`
}

// shownOffer is an offer with who else will see the session, nil when that cannot be told. The
// Agent's part stays as it is, because the press sends it back and the Agent compares it.
type shownOffer struct {
	Offer    json.RawMessage `json:"offer"`
	Audience []string        `json:"audience"`
}

func shownOffers(ctx context.Context, raw json.RawMessage, audience Audience) (json.RawMessage, error) {
	var offers []json.RawMessage
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &offers); err != nil {
			return nil, fmt.Errorf("offers of the answer: %w", err)
		}
	}
	out := make([]shownOffer, 0, len(offers))
	for _, one := range offers {
		var o offer
		if err := json.Unmarshal(one, &o); err != nil || o.Key == "" || o.Version == "" || o.Launch.From == "" || o.Launch.Kind == "" {
			return nil, fmt.Errorf("an offer without its fields (%v)", err)
		}
		who, err := audience(ctx, o.Launch.Place)
		if err != nil {
			log.Printf("assistant facts: who will see a session beside %s: %v", o.Launch.From, err)
			who = nil
		}
		out = append(out, shownOffer{Offer: one, Audience: who})
	}
	return json.Marshal(out)
}

// Press is what the Control Plane reads of the member's press on "Start".
type Press struct {
	Place
	Kind, Route, Connection string
	Picked                  bool
	Audience                []string
}

// ReadPress reads the body of POST /api/assistant/start. Without an audience the member was not
// shown who will see the session.
func ReadPress(body []byte) (Press, error) {
	var in struct {
		Offer    offer    `json:"offer"`
		Audience []string `json:"audience"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		return Press{}, fmt.Errorf("invalid JSON body")
	}
	l := in.Offer.Launch
	if !SessionName.MatchString(l.From) || l.Kind == "" || in.Audience == nil {
		return Press{}, fmt.Errorf("offer and audience are required")
	}
	return Press{Place: l.Place, Kind: l.Kind, Route: l.Route, Connection: l.Connection, Picked: l.Picked, Audience: in.Audience}, nil
}

// checkThreads refuses threads, or lines about them, that the Console could not draw.
func checkThreads(out mainAnswer) error {
	var threads []struct{ ID, Key, Version, Item, State, Session string }
	if len(out.Threads) > 0 {
		if err := json.Unmarshal(out.Threads, &threads); err != nil {
			return fmt.Errorf("threads of the answer: %w", err)
		}
	}
	for _, t := range threads {
		if t.ID == "" || t.Key == "" || t.Version == "" || t.State == "" {
			return fmt.Errorf("a thread without its fields")
		}
	}
	var messages []struct {
		Kind   string
		Thread *struct{ ID, Event, Session, Display, Item, Reason, Outcome string }
	}
	if err := json.Unmarshal(out.Messages, &messages); err != nil {
		return fmt.Errorf("messages of the answer: %w", err)
	}
	for _, m := range messages {
		if m.Kind == "thread" && (m.Thread == nil || m.Thread.Event == "" || m.Thread.Session == "") {
			return fmt.Errorf("a line about a thread without its fields")
		}
	}
	return nil
}
