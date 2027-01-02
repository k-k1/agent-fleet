package assistmain

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistfacts"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistsrc"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

const (
	// writeTimeout bounds one call with its probe.
	writeTimeout = 150 * time.Second
	// lostAfter is when a summary that is still being written will not be any more: its Agent ended.
	lostAfter = writeTimeout + time.Minute
	maxReply  = 64 << 10
	// The input of one call.
	maxTold    = 60 // facts, most pressing first
	maxField   = 200
	maxReasons = 8
	// The fields of the reply, in characters.
	maxSentence   = 400
	maxPromptPart = 800
)

// States of what a model writes. A failed one shows the fixed wording.
const (
	SaidWriting = "writing"
	SaidDone    = "done"
	SaidFailed  = "failed"
)

// Said is what a model wrote for a summary. Every string of it is the model's, and can repeat what
// other people wrote: it is drawn as plain text, and no link or action comes from it.
type Said struct {
	State     string     `json:"state"`
	Opening   string     `json:"opening,omitempty"`
	Proposals []Proposal `json:"proposals,omitempty"`
	// From are the sources of everything the call was given, also of what the text does not name.
	From []string `json:"from,omitempty"`
}

// Proposal is what a model says about one fact of the message.
type Proposal struct {
	Key     string `json:"key"`
	Opinion string `json:"opinion,omitempty"`
	Result  string `json:"result,omitempty"`
	// Prompt is what it would add to the first prompt, only for a fact with an offer.
	Prompt string `json:"prompt,omitempty"`
}

func (s *Said) whole() bool {
	return s == nil || slices.Contains([]string{SaidWriting, SaidDone, SaidFailed}, s.State) &&
		!slices.ContainsFunc(s.Proposals, func(p Proposal) bool { return p.Key == "" })
}

// lost reports a summary whose call ended without a word, also for a clock that was set back.
func (m Message) lost(now time.Time) bool {
	if m.Said == nil || m.Said.State != SaidWriting {
		return false
	}
	at, err := time.Parse(time.RFC3339, m.At)
	return err != nil || now.Sub(at) > lostAfter || at.Sub(now) > time.Minute
}

// shown is the messages with the lost ones told as failed, and without what a model added to a first
// prompt from a source that is off now: Start would refuse it.
func (k *Keeper) shown(messages []Message) []Message {
	v, err := k.voice()
	if err != nil {
		v = Voice{NoExtracts: true, hides: hides{Off: allSources}}
	}
	out := slices.Clone(messages)
	var now map[string]bool
	var forms map[string]assistsrc.Item
	if slices.ContainsFunc(out, func(m Message) bool {
		f := m.Found
		return f != nil && len(f.Proposals)+len(f.Listed)+len(f.Others) > 0
	}) {
		now, forms, _ = k.standing() // what cannot be told has lapsed
	}
	to, known := k.To()
	mayTell := known && v.sourcesTo(to)
	for i := range out {
		out[i].Zone, out[i].Covers = "", nil
		if f := out[i].Found; f != nil {
			out[i].Found = lapse(*f, now, forms, v.hides, k.Now())
			// A model's words about a record are shown while the records may still go to a model;
			// when that cannot be told, they may not.
			if !mayTell {
				unsay(out[i].Found.Listed, func(FoundRecord) bool { return true })
				unsay(out[i].Found.Others, func(FoundRecord) bool { return true })
			}
			// Last, as a record can lose the line that was all it had.
			out[i].Found.Listed = slices.DeleteFunc(out[i].Found.Listed, blank)
			out[i].Found.Others = slices.DeleteFunc(out[i].Found.Others, blank)
			if at, err := time.Parse(time.RFC3339, out[i].At); f.State == SaidWriting && (err != nil || k.Now().Sub(at) > findFor) {
				out[i].Found.State = SaidFailed
			}
		}
		if out[i].lost(k.Now()) {
			out[i].Said = &Said{State: SaidFailed}
		}
		if said := out[i].Said; said != nil && len(said.Proposals) > 0 && v.lapsed(said.From) {
			s := *said
			s.Proposals = slices.Clone(s.Proposals)
			for j := range s.Proposals {
				s.Proposals[j].Prompt = ""
			}
			out[i].Said = &s
		}
	}
	return out
}

// Message answers one message as Open would.
func (k *Keeper) Message(id string) (Message, error) {
	unlock, err := k.lock()
	if err != nil {
		return Message{}, err
	}
	defer unlock()
	rec, err := k.load()
	if err != nil {
		return Message{}, err
	}
	i := slices.IndexFunc(rec.Messages, func(m Message) bool { return m.ID == id })
	if i < 0 {
		return Message{}, ErrUnknownMessage
	}
	return k.shown(rec.Messages[i : i+1])[0], nil
}

// due says whether a summary is to be written: the day's own, or the one press asks for. day is set
// for the first alone, and a press before it takes its place. Before hour the day has none of its
// own, unless there never was one: the view shows the last. Today's counts for a day that ended
// meanwhile: yesterday's summary has no place after it. So does tomorrow's, for a member who travelled
// west. A press writes nothing beside a summary that is being written.
func (r record) due(asked, now time.Time, press string, hour int) (day string, due bool) {
	day = asked.Format(time.DateOnly)
	taken := []string{day, now.Format(time.DateOnly), asked.AddDate(0, 0, 1).Format(time.DateOnly)}
	summary := func(m Message) bool { return m.Kind == KindSummary }
	ofDay := func(m Message) bool {
		day := m.Day
		if at, err := time.Parse(time.RFC3339, m.At); day != "" && m.Zone == "" && err == nil {
			day = at.In(asked.Location()).Format(time.DateOnly) // its own is the workspace's
		}
		return slices.Contains(taken, day)
	}
	// By the instant and not by the clock's hour, as the run of the morning: where summer time ends, the
	// clock can read an earlier hour again after the day's hour has come.
	if (!asked.Before(summaryStart(asked, hour)) || !slices.ContainsFunc(r.Messages, summary)) &&
		!slices.ContainsFunc(r.Messages, func(m Message) bool { return summary(m) && ofDay(m) }) {
		return day, true
	}
	return "", press != "" && !slices.ContainsFunc(r.Messages, func(m Message) bool {
		return m.Said != nil && m.Said.State == SaidWriting && !m.lost(now)
	})
}

// covered are the occurrences that need no message any more.
func (r record) covered() map[string]bool {
	out := r.told("")
	for _, m := range r.Messages {
		for _, e := range m.Covers {
			out[e] = true
		}
	}
	return out
}

// pressed: the message of this press is there.
func (r record) pressed(press string) bool {
	return press != "" && slices.ContainsFunc(r.Messages, func(m Message) bool { return m.Press == press })
}

// due is a first look without the lock, so that the extracts are read only for a summary.
func (k *Keeper) due(at time.Time, press string, hour int) bool {
	rec, err := k.load()
	claims, err2 := k.claims()
	if err != nil || err2 != nil {
		return false
	}
	if rec.pressed(press) || claims.pressed(press) {
		press = ""
	}
	_, due := rec.due(at, k.Now().In(at.Location()), press, hour)
	return due
}

// told are the occurrences the messages before id were about.
func (r record) told(id string) map[string]bool {
	out := map[string]bool{}
	for _, m := range r.Messages {
		for _, f := range m.Facts {
			if m.ID != id {
				out[f.Key+"\n"+f.Version] = true
			}
		}
	}
	return out
}

// material is what one call is given.
type material struct {
	facts []Fact
	// since is the summary before this one, for what of the backlog is new.
	since    time.Time
	offers   []Offer
	extracts []assistfacts.Extract
	unsure   []Unsure
	told     map[string]bool
	// hides are those the facts and extracts were chosen by.
	hides hides
	// bred are the sources behind the extracts (Voice.extracts).
	bred []string
	// day is set for a message during the day: from is the beginning (dayVoice.From) and zone the place
	// of the day it was claimed in.
	day  bool
	from string
	zone *time.Location
	// morning is set for the summary that nobody asked for.
	// asked: the member's own request led here. Without it the call passes mayUnasked.
	asked   bool
	morning bool
	// date of the summary, for a morning one.
	date string
}

// allowed reports whether v lets this call go to to.
func (k *Keeper) allowed(v Voice, to chatx.Destination, pressed bool, in material) bool {
	if in.day {
		return v.modelByDay(to) && v.day.From == in.from && !v.quiet(k.Now().In(in.zone))
	}
	return v.speaks(pressed) && *v.Seen == to && (!in.morning || v.modelByDay(to))
}

var errMalformed = errors.New("the reply does not have the agreed form") // without a word of it

// speak makes the call for the message id and stores what came of it. The voice is asked before the
// call and again before the text is shown, because the member can change it in between.
func (k *Keeper) speak(id string, to chatx.Destination, pressed bool, in material) {
	ctx, cancel := context.WithTimeout(context.Background(), writeTimeout)
	defer cancel()
	said, chosen, quoted, err := k.compose(ctx, to, pressed, in)
	if err != nil {
		log.Printf("assistant: summary %s stays in fixed wording: %v", id, err)
	}
	unlock, err2 := k.lock()
	if err2 != nil {
		log.Printf("assistant: summary %s: %v", id, err2)
		return
	}
	defer unlock()
	rec, err2 := k.load()
	i := slices.IndexFunc(rec.Messages, func(m Message) bool { return m.ID == id })
	if err2 != nil || i < 0 {
		log.Printf("assistant: summary %s has no place any more: %v", id, err2)
		return
	}
	m := &rec.Messages[i]
	if m.Said == nil || m.Said.State != SaidWriting {
		return
	}
	if v, verr := k.voice(); err != nil || verr != nil || !k.allowed(v, to, pressed, in) || in.stale(v, quoted, k.Now()) {
		m.Said = &Said{State: SaidFailed}
		// Nobody has read it yet, so its fixed wording leaves out what was hidden meanwhile.
		if waits := v.hides.inSight(in.facts, k.Now()); verr == nil && len(waits) < len(in.facts) {
			shown := named(waits, in.since)
			m.Facts, m.More = shown, beyond(waits, shown)
			if counted(waits) == 0 {
				m.Hidden = len(in.facts)
			}
		}
	} else {
		said.From = in.sources(quoted)
		// A model was told these facts wait. Where "To do" numbers none of them, how things stand is
		// told in fixed wording, and its words stay on the single proposals.
		if !in.day && counted(in.facts) == 0 {
			said.Opening = ""
		}
		m.Said, m.Facts, m.More = &said, chosen, beyond(in.facts, chosen)
	}
	if err := k.save(rec, nil); err != nil {
		log.Printf("assistant: summary %s: %v", id, err)
	}
}

// compose makes the call and reads the reply. quoted: the call held text of a session.
func (k *Keeper) compose(ctx context.Context, to chatx.Destination, pressed bool, in material) (said Said, chosen []Fact, quoted bool, err error) {
	v, err := k.voice()
	if err != nil {
		return Said{}, nil, false, err
	}
	if !k.allowed(v, to, pressed, in) {
		return Said{}, nil, false, errors.New("the member changed when the Assistant writes")
	}
	if !v.quotes() {
		in.extracts = nil
	}
	lang := k.Lang()
	data, ids, quoted, err := k.input(in)
	if err != nil {
		return Said{}, nil, false, err
	}
	// Under the lock of SetVoice: a change that was answered before this holds for the call.
	allowed := func() error {
		var own assistfacts.Snapshot
		if in.day { // the probe before this can take long
			var err error
			if own, err = k.collectFor(ctx, false); err != nil {
				return err
			}
			if now, known := k.To(); !known || now != to { // the collection can take long too
				return errors.New("it would go somewhere else now")
			}
		}
		summaryDay := ""
		if in.morning {
			summaryDay = in.date
		}
		if !in.asked && !k.mayUnasked(ctx, summaryDay) { // before the lock, which it takes
			return errors.New("nobody asked, and the Assistant may not write by itself now")
		}
		unlock, err := k.lock()
		if err != nil {
			return err
		}
		defer unlock()
		v, err := k.voice()
		if err != nil {
			return err
		}
		if in.day {
			rec, err := k.load()
			if err != nil {
				return err
			}
			if _, whole, _ := k.left(in.facts, own.Facts, rec, v); !whole {
				return errors.New("what it is about has changed")
			}
		}
		if !k.allowed(v, to, pressed, in) || in.stale(v, quoted, k.Now()) {
			err = errors.New("the member changed what the Assistant may send")
		}
		return err
	}
	trigger := usagex.TriggerAuto
	if pressed {
		trigger = usagex.TriggerManual
	}
	task := SummaryInstructions(lang)
	if in.day {
		task = DayInstructions(lang)
	}
	reply, err := k.Ask(ctx, to, allowed, trigger, SummaryPersona(lang), task+"\n"+data)
	if err != nil {
		return Said{}, nil, quoted, err
	}
	said, chosen, err = k.read(reply, ids, in.offers)
	return said, chosen, quoted, err
}

// What the model reads, as one line of JSON. A field the scanner refuses is left out.
type (
	toldFact struct {
		ID       string       `json:"id"`
		Kind     string       `json:"kind"`
		Reasons  []string     `json:"reasons"`
		Title    string       `json:"title,omitempty"`
		Item     string       `json:"item,omitempty"`
		Repo     string       `json:"repo,omitempty"`
		Folder   string       `json:"folder,omitempty"`
		Branch   string       `json:"branch,omitempty"`
		Sessions []string     `json:"sessions,omitempty"`
		Since    string       `json:"since"`
		Old      bool         `json:"mayBeOutdated,omitempty"`
		Told     bool         `json:"toldBefore,omitempty"`
		CanStart bool         `json:"canStart,omitempty"`
		Quotes   []toldQuotes `json:"quotes,omitempty"`
	}
	toldQuotes struct {
		Kind string `json:"kind"`
		Text string `json:"text"`
		Cut  bool   `json:"cut,omitempty"`
	}
	toldInput struct {
		Now    string       `json:"now"`
		Facts  []toldFact   `json:"facts"`
		Others []toldQuotes `json:"otherAnswers,omitempty"`
		// NotTold counts the facts beyond maxTold, Unsure names what could not be read.
		NotTold int      `json:"factsNotListed,omitempty"`
		Unsure  []string `json:"notFullyRead,omitempty"`
	}
)

// input is the data of the call, and the facts by the ids it gives them. A key never goes out: it is a
// reference that holds names nobody scanned.
func (k *Keeper) input(in material) (data string, ids map[string]Fact, quoted bool, err error) {
	clean := func(s string) string {
		s, _, _ = assistfacts.Clean(s, k.Problem, maxField)
		return s
	}
	all := func(list []string) []string {
		out := []string{}
		for _, s := range list[:min(len(list), maxReasons)] {
			out = append(out, clean(s))
		}
		return out
	}
	// The model takes a time from here into its text as it stands, so both are of the member's clock: the
	// workspace's can be another, and a Since is in UTC.
	zone := k.Zone()
	local := func(s string) string {
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.In(zone).Format(time.RFC3339)
		}
		return clean(s)
	}
	out := toldInput{Now: k.Now().In(zone).Format(time.RFC3339), Facts: []toldFact{}}
	bySession := map[string][]toldQuotes{}
	var order []string
	for _, e := range in.extracts {
		if e.Text == "" {
			continue
		}
		if bySession[e.Session] == nil {
			order = append(order, e.Session)
		}
		bySession[e.Session] = append(bySession[e.Session], toldQuotes{Kind: e.Kind, Text: e.Text, Cut: e.Cut})
		quoted = true
	}
	ids = map[string]Fact{}
	// A day's message is of new events alone, which the choice of a summary is not for.
	tell := in.facts
	if !in.day {
		tell = candidates(in.facts, in.since)
	}
	for i, f := range tell {
		if i == maxTold {
			out.NotTold = len(tell) - i
			break
		}
		t := toldFact{ID: "f" + strconv.Itoa(i+1), Kind: clean(f.Kind), Reasons: all(f.Reasons), Title: clean(f.Title), Item: clean(f.Item), Repo: clean(f.Repo),
			Folder: clean(f.Folder), Branch: clean(f.Branch), Since: local(f.Since), Old: f.Seen != assistfacts.SeenNow, Told: in.told[f.Key+"\n"+f.Version],
			CanStart: offered(in.offers, f)}
		for _, s := range f.Sessions {
			if d := clean(s.Display); d != "" && len(t.Sessions) < 3 {
				t.Sessions = append(t.Sessions, d)
			}
			t.Quotes = append(t.Quotes, bySession[s.Name]...)
			delete(bySession, s.Name)
		}
		ids[t.ID] = f
		out.Facts = append(out.Facts, t)
	}
	for _, name := range order {
		out.Others = append(out.Others, bySession[name]...)
	}
	for _, u := range in.unsure[:min(len(in.unsure), maxTold)] {
		out.Unsure = append(out.Unsure, clean(u.Source))
	}
	b, err := json.Marshal(out)
	if err != nil {
		return "", nil, false, err
	}
	// Marshal leaves U+0085 raw, which some readers take for the end of the line.
	return strings.ReplaceAll(string(b), "\u0085", `\u0085`), ids, quoted, nil
}

func offered(offers []Offer, f Fact) bool {
	return slices.ContainsFunc(offers, func(o Offer) bool { return o.Key == f.Key && o.Version == f.Version })
}

// read takes the reply apart. A proposal without a fact of the input is dropped, and a field the
// scanner refuses is left out. Without a proposal left there is no summary.
func (k *Keeper) read(reply string, ids map[string]Fact, offers []Offer) (Said, []Fact, error) {
	if len(reply) > maxReply || !utf8.ValidString(reply) {
		return Said{}, nil, errMalformed
	}
	var raw struct {
		Opening   string `json:"opening"`
		Proposals []struct {
			ID      string `json:"id"`
			Opinion string `json:"opinion"`
			Result  string `json:"result"`
			Prompt  string `json:"prompt"`
		} `json:"proposals"`
	}
	if err := json.Unmarshal([]byte(unfence(strings.TrimSpace(reply))), &raw); err != nil {
		return Said{}, nil, errMalformed
	}
	out := Said{State: SaidDone, Opening: k.sentence(raw.Opening)}
	var chosen []Fact
	for _, p := range raw.Proposals {
		f, known := ids[p.ID]
		if !known || len(chosen) == maxProposals {
			continue
		}
		delete(ids, p.ID) // once
		said := Proposal{Key: f.Key, Opinion: k.sentence(p.Opinion), Result: k.sentence(p.Result)}
		if offered(offers, f) {
			said.Prompt = k.own(p.Prompt, false, maxPromptPart)
		}
		chosen, out.Proposals = append(chosen, f), append(out.Proposals, said)
	}
	if len(chosen) == 0 {
		return Said{}, nil, errMalformed
	}
	return out, chosen, nil
}

func (k *Keeper) sentence(s string) string { return k.own(s, true, maxSentence) }

// own is a text of the model's that may be stored, "" for one that may not. It is scanned as it came
// and again as it will be read, because either form can hide a secret from the rules.
func (k *Keeper) own(s string, oneLine bool, max int) string {
	if k.Problem(s) != "" {
		return ""
	}
	// Characters that are not seen, or that turn the text around them.
	s = strings.Map(func(r rune) rune {
		if r != '\n' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			return -1
		}
		return r
	}, s)
	if oneLine {
		s = strings.Join(strings.Fields(s), " ")
	}
	text, cut, _ := assistfacts.Clean(s, k.Problem, max)
	if cut {
		text += "…"
	}
	return text
}

// unfence takes one code fence off a reply that is exactly a fenced block.
func unfence(s string) string {
	inner, ok := strings.CutPrefix(s, "```")
	if inner, closed := strings.CutSuffix(inner, "```"); ok && closed {
		if _, rest, found := strings.Cut(inner, "\n"); found {
			return rest
		}
	}
	return s
}
