package assistmain

// The second part of a summary: what the member's MCP sources answered (ADR 0159 decision 7). It has
// a model call of its own, which is given the records of the sources and none of the facts: a model
// given both could use a mail and name only a pull request as where it got that from.

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistsrc"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sendgen"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/usagex"
)

const (
	// The input of the call, and what the record keeps of it.
	maxItems     = 40
	maxItemText  = 1200
	maxListed    = 8
	maxSuggested = 6
	maxTitleText = 120
	maxSeen      = 200
	maxOthers    = maxItems
	maxOtherText = 200
	// maxLine bounds a model's line about one record.
	maxLine = 160
	// copiedRun is how many letters and digits in a row of a record make a draft a copy of it.
	copiedRun    = 30
	copiedRecord = 1 // a record shorter than copiedRun, quoted whole
	copiedValue  = 8 // a value of a JSON record; shorter ones are states and names drafts use
	// findFor is how long the sources and the call may take, after which the part is taken for lost.
	findFor = 15 * time.Minute
)

// mcpResult marks, among the sources of a thread, text an MCP server answered. No extract of such a
// session goes to a model: a mail discussed in it would come back as a fact of Agent Fleet.
const mcpResult = "mcp_result"

// MCPSources is the part of assistsrc.Service a summary uses.
type MCPSources interface {
	HasWork() (bool, error)
	Refresh(ctx context.Context) ([]assistsrc.Outcome, error)
	Daily(ctx context.Context, paused func() bool) ([]assistsrc.Outcome, error)
	Items(max int) ([]assistsrc.Item, error)
	Readable() (map[string]int64, error)
}

// Found is what a summary holds of the sources.
type Found struct {
	State string `json:"state"` // SaidWriting, SaidDone or SaidFailed
	// Problems are the sources that did not give a result, and why: none of them is "nothing to do".
	Problems []SourceProblem `json:"problems,omitempty"`
	// Reads counts the sources that gave a result. 0 is said: a summary is written also when none
	// did. Absent from a summary of an earlier Agent and while the sources are being read.
	Reads *int `json:"reads,omitempty"`
	// Listed are new records in fixed wording, when no model wrote about them.
	Listed []FoundRecord `json:"listed,omitempty"`
	// Given are the sources whose records the call for them was given, each with its save. Every
	// proposal is made from all of them, whichever record it names (ADR 0159 decision 2).
	Given map[string]int64 `json:"given,omitempty"`
	// Proposals are what a model suggests, each for one record.
	Proposals []Suggestion `json:"proposals,omitempty"`
	// Others are records no proposal or list names, for "To do". The newest summary with sources holds
	// them, what earlier ones still held included. Hidden ones stay in it: the Console leaves them out
	// of sight and can show them again.
	Others []FoundRecord `json:"others,omitempty"`
	// Seen are the records the part was made of, as key and version. Kept, not shown.
	Seen []string `json:"seen,omitempty"`
	// Read is what the sources gave this summary, by source id the save of it that was read, and
	// ReadDone that they were read at all. Kept, not shown: an Agent that ended in between goes on
	// from this and never from what some earlier read left.
	Read     map[string]string `json:"read,omitempty"`
	ReadDone bool              `json:"readDone,omitempty"`
}

// SourceProblem is a source that gave nothing to this summary.
type SourceProblem struct {
	Server string `json:"server"`
	Tool   string `json:"tool"`
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}

// FoundRecord is one record as it was when the part was made. Quote is the part of it that was
// scanned, and that a model was given when one wrote.
type FoundRecord struct {
	SourceID string `json:"sourceId"`
	// SavedAt tells one save of the source from the next: a record of another save is another record.
	SavedAt int64  `json:"savedAt"`
	Server  string `json:"server"`
	Tool    string `json:"tool"`
	Key     string `json:"key"`
	Version string `json:"version"`
	Quote   string `json:"quote"`
	Cut     bool   `json:"cut,omitempty"`
	Link    string `json:"link,omitempty"`
	// Plain is the Agent's readable form of the record; Quote is only what the member may open.
	Plain *assistsrc.Plain `json:"plain,omitempty"`
	// Line is a model's one line about the record, drawn as plain text. Matters: under what the
	// member wants from the server. You: only the member can do what it asks.
	Line    string `json:"line,omitempty"`
	Matters bool   `json:"matters,omitempty"`
	You     bool   `json:"you,omitempty"`
	// LineOf are the sources whose records the call for Line was given, each with its save: a line
	// may say something of any of them, so it holds only while all stand. Kept, not shown.
	LineOf map[string]int64 `json:"lineOf,omitempty"`
	// ByResult: "Not needed" holds only while the whole result stays the same.
	ByResult bool `json:"byResult,omitempty"`
}

// Suggestion is what a model says about one record. Every string but those of the record is the
// model's: it is drawn as plain text, and its only action is the launch dialog.
type Suggestion struct {
	FoundRecord
	Title   string `json:"title"`
	Opinion string `json:"opinion,omitempty"`
	Result  string `json:"result,omitempty"`
	// Prompt is the draft the launch dialog opens with, empty once it has lapsed.
	Prompt string `json:"prompt,omitempty"`
	// Top: among the message's three. The others stand in "To do".
	Top bool `json:"top,omitempty"`
	// Lapsed: the record changed, that cannot be told, or its source is off, deleted or stopped.
	Lapsed bool `json:"lapsed,omitempty"`
}

func (f *Found) whole() bool {
	return f == nil || slices.Contains([]string{SaidWriting, SaidDone, SaidFailed}, f.State) &&
		!slices.ContainsFunc(f.Proposals, func(s Suggestion) bool { return s.Key == "" || s.Version == "" || s.Title == "" }) &&
		!slices.ContainsFunc(f.Listed, func(r FoundRecord) bool { return r.Key == "" || r.Version == "" })
}

// hasSources reports whether there is anything to read. One that cannot be told counts as some: the
// part then says that it could not be read.
func (k *Keeper) hasSources() bool {
	if k.MCP == nil {
		return false
	}
	has, err := k.MCP.HasWork()
	return err != nil || has
}

// paused is the member's pause on what the Assistant starts by itself (ADR 0159 decision 12), also
// true when that cannot be read.
func (k *Keeper) paused() bool {
	v, err := k.voice()
	return err != nil || v.Off
}

// run is what the second part of a summary is made under.
type run struct {
	// pressed: for a press of Refresh, which reads every source. Anything else is the daily run, also
	// when an opened view writes its summary: its read and its call pass mayUnasked, for the summary
	// of date.
	pressed bool
	date    string
}

// mayFind is the gate of what the sources of a summary do by themselves. Not under the keeper's lock.
func (k *Keeper) mayFind(ctx context.Context, r run) bool {
	return r.pressed || k.mayUnasked(ctx, r.date)
}

// find reads the sources and writes the second part of the summary id.
func (k *Keeper) find(id string, pressed bool, date string) {
	by := run{pressed: pressed, date: date}
	ctx, cancel := context.WithTimeout(context.Background(), findFor)
	defer cancel()
	var out []assistsrc.Outcome
	var err error
	if pressed {
		out, err = k.MCP.Refresh(ctx)
	} else {
		if !k.mayFind(ctx, by) {
			k.dropFound(id) // nothing is read, so the summary has no second part
			return
		}
		// Asked before each source and right before its call: the switches can be withdrawn while a
		// server is waited for. The pause here is read first: nothing follows the Control Plane's answer.
		out, err = k.MCP.Daily(ctx, func() bool { return k.paused() || !k.lastWord(ctx, by) })
	}
	if err != nil {
		log.Printf("assistant: the sources of summary %s: %v", id, err)
		k.storeFound(id, pressed, Found{State: SaidFailed, Problems: []SourceProblem{{Status: assistsrc.StatusFailed, Reason: assistsrc.ReasonFailed}}})
		return
	}
	var problems []SourceProblem
	// The reads themselves say which result is theirs: one written since is another read's.
	read := map[string]string{}
	for _, o := range out {
		// Read a moment ago: its result is that of this minute.
		if o.Status == assistsrc.StatusRead || o.Reason == assistsrc.ReasonTooSoon && o.Mark != "" {
			read[o.SourceID] = o.Mark
			continue
		}
		problems = append(problems, SourceProblem{Server: o.Server, Tool: o.Tool, Status: o.Status, Reason: o.Reason})
	}
	reads := len(read)
	found := Found{State: SaidWriting, Problems: problems, Reads: &reads, Read: read, ReadDone: true}
	if err := k.noteRead(id, found); err != nil {
		log.Printf("assistant: summary %s: %v", id, err)
		return
	}
	k.writeFound(ctx, id, by, found)
}

// dropFound takes the part that was never made out of its summary.
func (k *Keeper) dropFound(id string) {
	unlock, err := k.lock()
	if err != nil {
		log.Printf("assistant: summary %s: %v", id, err)
		return
	}
	defer unlock()
	rec, err := k.load()
	i := slices.IndexFunc(rec.Messages, func(m Message) bool { return m.ID == id })
	if err != nil || i < 0 || rec.Messages[i].Found == nil || rec.Messages[i].Found.State != SaidWriting {
		return
	}
	rec.Messages[i].Found = nil
	if err := k.save(rec, nil); err != nil {
		log.Printf("assistant: summary %s: %v", id, err)
	}
}

// noteRead keeps what was read with its summary, before anything is made of it.
func (k *Keeper) noteRead(id string, found Found) error {
	unlock, err := k.lock()
	if err != nil {
		return err
	}
	defer unlock()
	rec, err := k.load()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(rec.Messages, func(m Message) bool { return m.ID == id })
	if i < 0 || rec.Messages[i].Found == nil || rec.Messages[i].Found.State != SaidWriting {
		return ErrUnknownMessage
	}
	rec.Messages[i].Found = &found
	return k.save(rec, nil)
}

// writeFound makes the second part from the stored results of what found.Read names, and the one call
// for it. A source the read failed, skipped or stopped gives no record.
func (k *Keeper) writeFound(ctx context.Context, id string, by run, found Found) {
	pressed := by.pressed
	found.State = SaidDone
	items, err := k.MCP.Items(maxItemText)
	if err != nil {
		log.Printf("assistant: the sources of summary %s: %v", id, err)
		found.State = SaidFailed
		k.storeFound(id, pressed, found)
		return
	}
	fresh, err := k.fresh(id, items, found.Read)
	if err != nil {
		log.Printf("assistant: summary %s: %v", id, err)
		found.State = SaidFailed
		k.storeFound(id, pressed, found)
		return
	}
	if len(fresh) == 0 {
		k.storeFound(id, pressed, found)
		return
	}
	// The records closest to the member's words come first where no model orders them.
	slices.SortStableFunc(fresh, func(a, b assistsrc.Item) int { return closeness(b) - closeness(a) })
	proposals, lines, err := k.suggest(ctx, id, by, fresh)
	switch {
	case errors.Is(err, errFindClaimed):
		return // whoever claimed it writes the part
	case errors.Is(err, errNoCall):
		log.Printf("assistant: summary %s lists its sources in fixed wording: %v", id, err)
		found.Listed = listed(fresh)
	case err != nil:
		log.Printf("assistant: the call for the sources of summary %s: %v", id, err)
		found.Listed, found.State = listed(fresh), SaidFailed
	default:
		found.Proposals, found.Given = proposals, map[string]int64{}
		for _, it := range fresh {
			found.Given[it.SourceID] = it.SavedAt
		}
	}
	proposed := func(r FoundRecord) bool {
		return slices.ContainsFunc(found.Proposals, func(p Suggestion) bool { return p.ident() == r.ident() })
	}
	// The model's lines, in the order it gave them: what matters is listed, the rest is not.
	for _, l := range lines {
		r := record1(l.item)
		if proposed(r) {
			continue
		}
		r.Line, r.Matters, r.You, r.LineOf = l.line, l.matters, l.you, found.Given
		if r.Matters && len(found.Listed) < maxListed {
			found.Listed = append(found.Listed, r)
		} else {
			found.Others = append(found.Others, shortened(r))
		}
	}
	for _, it := range fresh {
		r := record1(it)
		named := func(x FoundRecord) bool { return x.ident() == r.ident() }
		if !proposed(r) && !slices.ContainsFunc(found.Listed, named) && !slices.ContainsFunc(found.Others, named) {
			found.Others = append(found.Others, shortened(r))
		}
	}
	k.storeFound(id, pressed, found)
}

func shortened(r FoundRecord) FoundRecord {
	if rs := []rune(r.Quote); len(rs) > maxOtherText {
		r.Quote, r.Cut = string(rs[:maxOtherText]), true
	}
	return r
}

// ident is what makes two records the same one as it stood.
func (r FoundRecord) ident() string {
	return r.SourceID + "\n" + strconv.FormatInt(r.SavedAt, 10) + "\n" + r.Key + "\n" + r.Version
}

// fresh are the items of the sources read now that no earlier summary was made of and the member did
// not hide, at most maxItems.
func (k *Keeper) fresh(id string, items []assistsrc.Item, read map[string]string) ([]assistsrc.Item, error) {
	unlock, err := k.lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	rec, err := k.load()
	if err != nil {
		return nil, err
	}
	h, err := k.readHides()
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, m := range rec.Messages {
		if m.ID != id && m.Found != nil {
			for _, s := range m.Found.Seen {
				seen[s] = true
			}
		}
	}
	var out []assistsrc.Item
	for _, it := range items {
		if len(out) == maxItems {
			break
		}
		if mark, ok := read[it.SourceID]; ok && mark == it.Mark && !seen[it.Key+"\n"+it.Version] && !h.hidden(itemFact(it.Key, it.Version), k.Now()) {
			out = append(out, it)
		}
	}
	return out, nil
}

// itemFact is a record as hides knows things: by key and version alone.
func itemFact(key, version string) (f Fact) {
	f.Key, f.Version = key, version
	return f
}

func record1(it assistsrc.Item) FoundRecord {
	return FoundRecord{SourceID: it.SourceID, SavedAt: it.SavedAt, Server: it.Server, Tool: it.Tool, Key: it.Key, Version: it.Version,
		Quote: it.Raw, Cut: it.Cut, Link: it.Link, ByResult: it.KeyedByResult, Plain: &it.Plain}
}

// listed are the records shown by themselves when no model wrote: only ones that can be read.
func listed(items []assistsrc.Item) (out []FoundRecord) {
	for _, it := range items {
		if it.Plain.Readable() && len(out) < maxListed {
			out = append(out, record1(it))
		}
	}
	return out
}

// closeness counts the pairs of letters of the member's words that the record's readable form has.
func closeness(it assistsrc.Item) (n int) {
	have := strings.ToLower(it.Plain.Title + " " + it.Plain.Who + " " + it.Plain.Text)
	words := []rune(strings.ToLower(it.Words))
	seen := map[string]bool{}
	for i := 0; i+1 < len(words); i++ {
		pair := string(words[i : i+2])
		if !seen[pair] && unicode.IsLetter(words[i]) && unicode.IsLetter(words[i+1]) && strings.Contains(have, pair) {
			n++
		}
		seen[pair] = true
	}
	return n
}

// errNoCall: no model may be asked now, which is a normal state.
var errNoCall = errors.New("no model may be asked")

// suggest claims and makes the one call for the sources of summary id.
func (k *Keeper) suggest(ctx context.Context, id string, by run, items []assistsrc.Item) ([]Suggestion, []recordLine, error) {
	pressed := by.pressed
	v, err := k.voice()
	if err != nil {
		return nil, nil, err
	}
	to, known := k.To()
	if !v.speaks(pressed) || known && *v.Seen != to || !v.sourcesTo(*v.Seen) {
		return nil, nil, errNoCall
	}
	to = *v.Seen
	data, ids, err := k.itemInput(items)
	if err != nil {
		return nil, nil, err
	}
	if !k.mayFind(ctx, by) {
		return nil, nil, errNoCall
	}
	if err := k.claimFind(id); err != nil {
		return nil, nil, err
	}
	// Right before the text goes out: the member's choices, the tenant switch and the records, which
	// the store gives only while their sources may be used.
	refused := false
	// allowed reads everything that can wait first, asks the Control Plane last, and after its answer
	// only compares the count of writes made here meanwhile: any of them refuses, for good.
	allowed := func() error {
		mark, err := sendgen.All(ctx)
		if err != nil {
			return err
		}
		now, ok := k.usable()
		if !ok {
			return errors.New("whether the records may be used cannot be told")
		}
		for _, it := range ids {
			if !now[record1(it).ident()] {
				return errors.New("a record that would go out may not be used any more")
			}
		}
		if err := k.stillWants(pressed, to, ids); err != nil {
			return err
		}
		if !k.lastWord(ctx, by) || !mark.Stayed() { // not under the lock
			refused = true
			return errNoCall
		}
		return nil
	}
	trigger := usagex.TriggerAuto
	if pressed {
		trigger = usagex.TriggerManual
	}
	lang := k.Lang()
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	reply, err := k.Ask(ctx, to, allowed, trigger, SourcePersona(lang), SourceInstructions(lang)+"\n"+data)
	if refused {
		return nil, nil, errNoCall
	}
	if err != nil {
		return nil, nil, err
	}
	return k.readSuggestions(reply, ids)
}

// stillWants is what the member says of this send, as the files stand, under the lock of SetVoice.
func (k *Keeper) stillWants(pressed bool, to chatx.Destination, ids map[string]assistsrc.Item) error {
	unlock, err := k.lock()
	if err != nil {
		return err
	}
	defer unlock()
	v, err := k.voice()
	if err != nil {
		return err
	}
	if !v.speaks(pressed) || !v.sourcesTo(to) {
		return errors.New("the member changed what the Assistant may send")
	}
	for _, it := range ids {
		if v.hides.hidden(itemFact(it.Key, it.Version), k.Now()) {
			return errors.New("a record that would go out was hidden")
		}
	}
	return nil
}

var errFindClaimed = errors.New("the call for these sources was made or may have been")

// claimFind stores, before the call, that it is made: whatever becomes of it, it is not made again.
func (k *Keeper) claimFind(id string) error {
	unlock, err := k.lock()
	if err != nil {
		return err
	}
	defer unlock()
	all, err := k.claims()
	if err != nil {
		return err
	}
	rec, err := k.load()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(rec.Messages, func(m Message) bool { return m.ID == id })
	if i < 0 {
		return ErrUnknownMessage
	}
	if c, ok := all.sources(rec.Messages[i].Day, rec.Messages[i].Press); ok {
		if c.ID == id {
			return errFindClaimed
		}
		return errNoCall // another summary of this day or press had the call
	}
	return k.saveClaims(append(slices.Clone(all), claim{ID: id, Day: rec.Messages[i].Day, Press: rec.Messages[i].Press, Sources: true}))
}

// What the model reads of the sources, as one line of JSON.
type (
	toldRecord struct {
		ID     string `json:"id"`
		Server string `json:"server"`
		Tool   string `json:"tool"`
		Text   string `json:"text"`
		Cut    bool   `json:"cut,omitempty"`
	}
	toldWish struct {
		Server string `json:"server"`
		Wants  string `json:"wants"`
	}
	toldRecords struct {
		Now string `json:"now"`
		// Wishes are the member's own words about what they want from a server.
		Wishes  []toldWish   `json:"wishes,omitempty"`
		Records []toldRecord `json:"records"`
	}
)

func (k *Keeper) itemInput(items []assistsrc.Item) (string, map[string]assistsrc.Item, error) {
	out := toldRecords{Now: k.Now().In(k.Zone()).Format(time.RFC3339), Records: []toldRecord{}}
	ids := map[string]assistsrc.Item{}
	for i, it := range items {
		t := toldRecord{ID: "r" + strconv.Itoa(i+1), Server: k.sentence(it.Server), Tool: k.sentence(it.Tool), Text: it.Text, Cut: it.TextCut}
		if w := (toldWish{Server: t.Server, Wants: it.Words}); it.Words != "" && k.Problem(it.Words) == "" && !slices.Contains(out.Wishes, w) {
			out.Wishes = append(out.Wishes, w)
		}
		ids[t.ID] = it
		out.Records = append(out.Records, t)
	}
	b, err := json.Marshal(out)
	if err != nil {
		return "", nil, err
	}
	return strings.ReplaceAll(string(b), "\u0085", `\u0085`), ids, nil
}

// readSuggestions takes the reply apart. One without a record of the input, or without a title that
// may be shown, is dropped. No proposal at all is an answer: nothing there asks for work.
func (k *Keeper) readSuggestions(reply string, ids map[string]assistsrc.Item) ([]Suggestion, []recordLine, error) {
	if len(reply) > maxReply {
		return nil, nil, errMalformed
	}
	var raw struct {
		Lines []struct {
			ID      string `json:"id"`
			Line    string `json:"line"`
			Matters bool   `json:"matters"`
			You     bool   `json:"you"`
		} `json:"lines"`
		Proposals []struct {
			ID      string `json:"id"`
			Title   string `json:"title"`
			Opinion string `json:"opinion"`
			Result  string `json:"result"`
			Prompt  string `json:"prompt"`
		} `json:"proposals"`
	}
	if err := json.Unmarshal([]byte(unfence(strings.TrimSpace(reply))), &raw); err != nil || raw.Proposals == nil {
		return nil, nil, errMalformed
	}
	all := slices.Collect(maps.Values(ids))
	lines := []recordLine{}
	told := map[string]bool{}
	for _, l := range raw.Lines {
		it, known := ids[l.ID]
		line := k.own(l.Line, true, maxLine)
		if known && line != "" && !told[l.ID] {
			told[l.ID] = true
			lines = append(lines, recordLine{item: it, line: line, matters: l.Matters, you: l.You})
		}
	}
	out := []Suggestion{}
	for _, p := range raw.Proposals {
		it, known := ids[p.ID]
		title := k.own(p.Title, true, maxTitleText)
		if !known || title == "" || len(out) == maxSuggested {
			continue
		}
		prompt := k.own(p.Prompt, false, maxPromptPart)
		if copies(prompt, all) {
			// A first prompt never carries the text of a source. The record is still one the model
			// picked out, so it stays as a line.
			if !told[p.ID] {
				told[p.ID] = true
				lines = append([]recordLine{{item: it, line: title, matters: true}}, lines...)
			}
			continue
		}
		delete(ids, p.ID) // once
		s := Suggestion{FoundRecord: record1(it), Title: title, Opinion: k.sentence(p.Opinion),
			Result: k.sentence(p.Result), Prompt: prompt}
		out = append(out, s)
	}
	return out, lines, nil
}

// recordLine is what the model's reply says of one record of its input.
type recordLine struct {
	item         assistsrc.Item
	line         string
	matters, you bool
}

// storeFound puts the part into its message and joins the two answers to at most three proposals.
// What came to be unusable or hidden while it was made is not newly shown.
func (k *Keeper) storeFound(id string, pressed bool, found Found) {
	now, ok := k.usable()
	unlock, err := k.lock()
	if err != nil {
		log.Printf("assistant: summary %s: %v", id, err)
		return
	}
	defer unlock()
	rec, err := k.load()
	if err != nil {
		log.Printf("assistant: summary %s: %v", id, err)
		return
	}
	i := slices.IndexFunc(rec.Messages, func(m Message) bool { return m.ID == id })
	if i < 0 || rec.Messages[i].Found == nil || rec.Messages[i].Found.State != SaidWriting {
		return
	}
	v, err := k.voice()
	if err != nil {
		log.Printf("assistant: summary %s: %v", id, err)
		return
	}
	stays := func(r FoundRecord) bool {
		return ok && now[r.ident()] && !v.hides.hidden(itemFact(r.Key, r.Version), k.Now())
	}
	gone := func(r FoundRecord) bool { return !stays(r) }
	if len(found.Proposals) > 0 && (!v.speaks(pressed) || v.Seen == nil || !v.sourcesTo(*v.Seen)) {
		for _, p := range found.Proposals {
			found.Others = append(found.Others, shortened(p.FoundRecord))
		}
		found.Proposals = nil
	}
	if !v.speaks(pressed) || v.Seen == nil || !v.sourcesTo(*v.Seen) {
		unsay(found.Listed, func(FoundRecord) bool { return true })
		unsay(found.Others, func(FoundRecord) bool { return true })
	}
	// A source of the input that may not be used any more takes every line and proposal with it.
	lost := func(r FoundRecord) bool { return !ok || !stillRead(r.LineOf, now) }
	unsay(found.Listed, lost)
	unsay(found.Others, lost)
	if !stillRead(found.Given, now) {
		for _, p := range found.Proposals {
			found.Others = append(found.Others, shortened(p.FoundRecord))
		}
		found.Proposals = nil
	}
	found.Proposals = slices.DeleteFunc(found.Proposals, func(p Suggestion) bool { return gone(p.FoundRecord) })
	found.Listed = slices.DeleteFunc(found.Listed, gone)
	found.Others = slices.DeleteFunc(found.Others, gone)
	found.Seen = nil
	for _, p := range found.Proposals {
		found.Seen = append(found.Seen, p.Key+"\n"+p.Version)
	}
	for _, r := range append(slices.Clone(found.Listed), found.Others...) {
		found.Seen = append(found.Seen, r.Key+"\n"+r.Version)
	}
	// What an earlier summary still held for "To do" moves here.
	for j := range rec.Messages {
		f := rec.Messages[j].Found
		if j == i || f == nil || len(f.Others) == 0 {
			continue
		}
		for _, r := range f.Others {
			// A hidden one stays, unshown: it is in Seen, so nothing would bring it back.
			if (!ok || now[r.ident()]) && len(found.Others) < maxOthers && !slices.ContainsFunc(found.Others, func(x FoundRecord) bool { return x.ident() == r.ident() }) {
				found.Others = append(found.Others, r)
			}
		}
		moved := *f
		moved.Others = nil
		rec.Messages[j].Found = &moved
	}
	found.Seen = found.Seen[:min(len(found.Seen), maxSeen)]
	m := &rec.Messages[i]
	m.Found = &found
	join3(m)
	if err := k.save(rec, nil); err != nil {
		log.Printf("assistant: summary %s: %v", id, err)
	}
}

// copies reports whether text holds a run of a record's own words, a short record in whole, or in
// whole a value of one that is JSON. The model is asked not to, and that is a request: this is what
// keeps a source's text out of a first prompt.
func copies(text string, items []assistsrc.Item) bool {
	letters := func(s string) []rune {
		return []rune(strings.Map(func(r rune) rune {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				return unicode.ToLower(r)
			}
			return -1
		}, s))
	}
	t := letters(text)
	whole := func(s string, least int) bool {
		l := letters(s)
		return len(l) >= least && len(l) < copiedRun && strings.Contains(string(t), string(l))
	}
	var value func(any) bool
	value = func(v any) bool {
		switch x := v.(type) {
		case string:
			return whole(x, copiedValue)
		case []any:
			return slices.ContainsFunc(x, value)
		case map[string]any:
			return slices.ContainsFunc(slices.Collect(maps.Values(x)), value)
		}
		return false
	}
	for _, it := range items {
		var v any
		if json.Unmarshal([]byte(it.Raw), &v) == nil {
			if value(v) {
				return true
			}
		}
		if slices.ContainsFunc(it.Values, func(s string) bool { return whole(s, copiedValue) }) {
			return true
		}
		// Only a whole record is a copy however short it is: a value such as "a" is in any draft.
		if whole(it.Raw, copiedRecord) || whole(it.Text, copiedRecord) {
			return true
		}
		for _, given := range append([]string{it.Raw, it.Text}, it.Values...) {
			src := string(letters(given))
			for i := 0; i+copiedRun <= len(t); i++ {
				if strings.Contains(src, string(t[i:i+copiedRun])) {
					return true
				}
			}
		}
	}
	return false
}

// join3 leaves the message at most three proposals of both answers: those about facts, and at least
// one about a record when there is one. A fact that gives way is left to "To do".
func join3(m *Message) {
	f := m.Found
	if f == nil || len(f.Proposals) == 0 {
		return
	}
	src := min(len(f.Proposals), max(1, maxProposals-len(m.Facts)))
	for j := range f.Proposals {
		f.Proposals[j].Top = j < src
	}
	keep := maxProposals - src
	if len(m.Facts) <= keep {
		return
	}
	m.More += len(m.Facts) - keep
	m.Facts = m.Facts[:keep:keep]
	if m.Said != nil {
		s := *m.Said
		s.Proposals = slices.DeleteFunc(slices.Clone(s.Proposals), func(p Proposal) bool {
			return !slices.ContainsFunc(m.Facts, func(f Fact) bool { return f.Key == p.Key })
		})
		m.Said = &s
	}
}

// Resume makes the second part of today's summary that an Agent that ended in between left open: from
// what it read when it got that far, else by reading. Its call is not made again once claimed.
func (k *Keeper) Resume(ctx context.Context) error {
	if k.MCP == nil {
		return nil
	}
	unlock, err := k.lock()
	if err != nil {
		return err
	}
	// Under the lock, which a summary is stored and counted under: one seen here as open and not
	// counted has nobody working on it.
	if k.finding.Load() > 0 {
		unlock()
		return nil
	}
	rec, err := k.load()
	claims, err2 := k.claims()
	unlock()
	if err := errors.Join(err, err2); err != nil {
		return err
	}
	today := k.localOf(k.Now()).Format(time.DateOnly)
	for _, m := range rec.Messages {
		if m.Found == nil || m.Found.State != SaidWriting || m.Day != today {
			continue
		}
		pressed := m.Press != ""
		if c, ok := claims.sources(m.Day, m.Press); ok && c.ID == m.ID {
			f := *m.Found
			f.State = SaidFailed
			k.storeFound(m.ID, pressed, f)
			continue
		}
		if !m.Found.ReadDone {
			// A press was the member's request; the daily run's is not, and passes the gate again.
			k.find(m.ID, pressed, m.Day)
			continue
		}
		k.writeFound(ctx, m.ID, run{pressed: pressed, date: m.Day}, *m.Found)
	}
	return nil
}

// sourceIdent is how usable names a source: no record's ident has its one line break.
func sourceIdent(id string, savedAt int64) string { return id + "\n" + strconv.FormatInt(savedAt, 10) }

// stillRead reports whether every source of given may still be used.
func stillRead(given map[string]int64, now map[string]bool) bool {
	for id, saved := range given {
		if !now[sourceIdent(id, saved)] {
			return false
		}
	}
	return true
}

// usable are the records the sources give now, by key and version, and the sources; ok is false when that cannot be
// told, and then every draft has lapsed.
func (k *Keeper) usable() (map[string]bool, bool) {
	if k.MCP == nil {
		return nil, false
	}
	items, err := k.MCP.Items(maxItemText)
	if err != nil {
		return nil, false
	}
	// Asked after the records: a source stopped between the two looks takes its records with it.
	sources, err := k.MCP.Readable()
	if err != nil {
		return nil, false
	}
	out := map[string]bool{}
	for _, it := range items {
		if saved, ok := sources[it.SourceID]; ok && saved == it.SavedAt {
			out[record1(it).ident()] = true
		}
	}
	for id, saved := range sources {
		out[sourceIdent(id, saved)] = true
	}
	return out, true
}

// lapse is f as it is shown: without what is only kept, and with no draft of a record that cannot be
// told to stand as it did.
func lapse(f Found, now map[string]bool, h hides, at time.Time) *Found {
	f.Seen, f.Read, f.ReadDone = nil, nil, false
	stands := stillRead(f.Given, now)
	f.Given = nil
	// Records stored without a readable form get one from what was stored of them.
	f.Listed, f.Others = readable(f.Listed), readable(f.Others)
	for _, list := range [][]FoundRecord{f.Listed, f.Others} {
		unsay(list, func(r FoundRecord) bool { return !stillRead(r.LineOf, now) })
		for i := range list {
			list[i].LineOf = nil
		}
	}
	f.Proposals = slices.Clone(f.Proposals)
	for i := range f.Proposals {
		s := &f.Proposals[i]
		s.Plain = plainOf(s.FoundRecord)
		if !stands || !now[s.ident()] {
			s.Lapsed, s.Prompt = true, ""
		}
		// "Later" and "Not needed" take it out of the three, as they take a fact out.
		s.Top = s.Top && !s.Lapsed && !h.hidden(itemFact(s.Key, s.Version), at)
	}
	return &f
}

func plainOf(r FoundRecord) *assistsrc.Plain {
	if r.Plain != nil {
		return r.Plain
	}
	p := assistsrc.Plainly(r.Quote)
	return &p
}

func readable(records []FoundRecord) []FoundRecord {
	records = slices.Clone(records)
	for i := range records {
		records[i].Plain = plainOf(records[i])
	}
	return records
}

// unsay takes the model's line off the records that may not keep it.
func unsay(records []FoundRecord, may func(FoundRecord) bool) {
	for i := range records {
		if r := &records[i]; r.Line != "" && may(*r) {
			r.Line, r.Matters, r.You, r.LineOf = "", false, false, nil
		}
	}
}

// ErrLapsed: the draft may not be started from any more.
var ErrLapsed = errors.New("the draft has lapsed")

// Draft is what the launch dialog opens with.
type Draft struct {
	Title  string `json:"title"`
	Prompt string `json:"prompt"`
	// Quote is the part of the record the model was given, as it was when the draft was made.
	Quote   string `json:"quote"`
	Cut     bool   `json:"cut,omitempty"`
	Link    string `json:"link,omitempty"`
	Version string `json:"version"`
}

// draftOf is the suggestion of message for the record key, when it may be started from: its source
// gives the same record now and the member did not turn the Assistant's sources away.
func (k *Keeper) draftOf(message, key string) (Suggestion, error) {
	// No lock: it is asked under a driver's handle lock (agents.DraftHolds), while a holder of k.lock
	// may be waiting for that one. The record is written atomically.
	rec, err := k.load()
	if err != nil {
		return Suggestion{}, err
	}
	i := slices.IndexFunc(rec.Messages, func(m Message) bool { return m.ID == message && m.Found != nil })
	if i < 0 {
		return Suggestion{}, ErrUnknownMessage
	}
	j := slices.IndexFunc(rec.Messages[i].Found.Proposals, func(s Suggestion) bool { return s.Key == key })
	if j < 0 {
		return Suggestion{}, ErrUnknownMessage
	}
	s := rec.Messages[i].Found.Proposals[j]
	now, ok := k.usable()
	if !ok || !now[s.ident()] || !stillRead(rec.Messages[i].Found.Given, now) {
		return Suggestion{}, ErrLapsed
	}
	return s, nil
}

// Draft answers the draft of one suggestion, for the launch dialog that opens.
func (k *Keeper) Draft(message, key string) (Draft, error) {
	s, err := k.draftOf(message, key)
	if err != nil {
		return Draft{}, err
	}
	return Draft{Title: s.Title, Prompt: firstPrompt(k.Lang(), s), Quote: s.Quote, Cut: s.Cut, Link: s.Link, Version: s.Version}, nil
}

// firstPrompt is the draft with a link to its source and none of the source's text.
func firstPrompt(lang string, s Suggestion) string {
	at := s.Link
	if at == "" {
		at = s.Server + " (" + s.Tool + ")"
	}
	line := "出典: " + at
	if lang == "en" {
		line = "Source: " + at
	}
	return strings.TrimSpace(strings.TrimSpace(s.Prompt) + "\n\n" + line)
}

// StartingDraft is asked by the launch itself, so that a draft lapses where the session is started
// and not only in the dialog. The returned function records the session that was started.
func (k *Keeper) StartingDraft(message, key string) (func(session, created string), error) {
	s, err := k.draftOf(message, key)
	if err != nil {
		return nil, err
	}
	return func(session, created string) {
		if err := k.addDraftThread(s, session, created); err != nil {
			log.Printf("assistant: the thread of session %s: %v", session, err)
		}
	}, nil
}

// addDraftThread records the session a draft started. Its From keeps what it was told out of the
// extracts.
func (k *Keeper) addDraftThread(s Suggestion, session, created string) error {
	unlock, err := k.lock()
	if err != nil {
		return err
	}
	defer unlock()
	threads, err := k.loadThreads()
	if err != nil {
		return err
	}
	threads = append(threads, Thread{ID: newID(), Key: s.Key, Version: s.Version, Item: s.Title, State: ThreadRunning,
		At: k.stamp(), Session: session, Created: created, From: []string{mcpResult}})
	return k.saveThreads(threads)
}
