package assistmain

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistfacts"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
)

const (
	// KindThread is a line about a thread: an ordinary session the member started here.
	KindThread = "thread"
	// keepThread is how long a thread is kept at least. After it, the thread goes once its occurrence
	// is over (Ledger.Over): until then the start would be offered again without it.
	keepThread = 90 * 24 * time.Hour
	// maxPrompt bounds a first prompt, which the member has to read before the press.
	maxPrompt = 4000
	maxTitle  = 80
)

// Events of a thread's line.
const (
	EventStarted = "started"
	EventWaits   = "waits"
	EventEnded   = "ended"
)

// States of a thread.
const (
	ThreadStarting = "starting"
	ThreadRunning  = "running"
	ThreadEnded    = "ended"
	ThreadUnknown  = "unknown" // it is not known whether there is a session: never started again
)

// Line is what a message of KindThread says. It is the thread as it was then.
type Line struct {
	ID      string `json:"id"`
	Event   string `json:"event"`
	Session string `json:"session"`
	Display string `json:"display,omitempty"`
	Item    string `json:"item"`
	// Reason is why it waits, Outcome how the turn ended (sessionx.ThreadSight).
	Reason  string `json:"reason,omitempty"`
	Outcome string `json:"outcome,omitempty"`
	// Waits is the version of the wait this line tells of.
	Waits string `json:"waits,omitempty"`
}

// Thread is work the member started by a press. Key and Version name the occurrence of the fact it
// was started from, which it can be started from once.
type Thread struct {
	ID      string `json:"id"`
	Key     string `json:"key"`
	Version string `json:"version"`
	Item    string `json:"item"`
	State   string `json:"state"`
	At      string `json:"at"`
	Session string `json:"session,omitempty"`
	// Told: the line about its start is in the conversation.
	Told bool `json:"told,omitempty"`
	// Created is the session's own CreatedAt: a later session of the same name is another one.
	Created string `json:"created,omitempty"`
	Display string `json:"display,omitempty"`
	// Waits is the version of the newest wait that has a line.
	Waits    string `json:"waits,omitempty"`
	Outcome  string `json:"outcome,omitempty"`
	EndedAt  string `json:"endedAt,omitempty"`
	Archived bool   `json:"archived,omitempty"`
	// Gone: the session was deleted. Its lines stay, without an action.
	Gone bool `json:"gone,omitempty"`
	// From are the sources its first prompt was made from, absent from an earlier Agent.
	From []string `json:"from,omitempty"`
}

func sameThreads(a, b []Thread) bool {
	return slices.EqualFunc(a, b, func(x, y Thread) bool { return reflect.DeepEqual(x, y) })
}

// Offer is a start the member can press for a fact. Everything it is bound to stands here.
type Offer struct {
	Key     string              `json:"key"`
	Version string              `json:"version"`
	Folder  string              `json:"folder"`
	Branch  string              `json:"branch,omitempty"`
	Beside  int                 `json:"beside,omitempty"`
	Launch  sessionx.LaunchLike `json:"launch"`
	// Whole false: something of the launch cannot be told, so it can only be edited.
	Whole bool `json:"whole"`
}

// startable are the reasons that leave work to do. A pull request that is ready has none.
var startable = []string{"checks_failed", "conflict", "changes_requested"}

// offerOf is the start of a fact, false when there is none.
func (k *Keeper) offerOf(f assistfacts.Fact) (Offer, bool) {
	if f.Work == nil || f.Seen != assistfacts.SeenNow || !slices.ContainsFunc(f.Reasons, func(r string) bool { return slices.Contains(startable, r) }) {
		return Offer{}, false
	}
	l, whole := k.Launch(f.Work.Session)
	if l.Dir == "" {
		return Offer{}, false
	}
	return Offer{Key: f.Key, Version: f.Version, Folder: f.Work.Folder, Branch: f.Work.Branch, Beside: f.Work.Beside, Launch: l, Whole: whole && l.Branch == f.Work.Branch}, true
}

func (k *Keeper) offers(facts []assistfacts.Fact, h hides) []Offer {
	out := []Offer{}
	for _, f := range facts {
		if o, ok := k.offerOf(f); ok && !h.off(sourceOf(Fact{Fact: f})) {
			out = append(out, o)
		}
	}
	return out
}

// Press is the member's "Start": the prompt and the offer as they stood on the screen.
type Press struct {
	Prompt string `json:"prompt"`
	Offer  Offer  `json:"offer"`
}

// Pressed is the answer. Receipt names the start in the audit log, once however often it is told.
type Pressed struct {
	Session string `json:"session"`
	Receipt string `json:"audit_receipt"`
}

// Errors of a press after which nothing was started, but for the last two.
var (
	ErrBadPress = errors.New("the prompt is missing or too long")
	ErrStale    = errors.New("the proposal has changed since it was shown")
	ErrStarting = errors.New("the start is under way")
	ErrUnknown  = errors.New("it is not known whether the session was started")
)

// Refused is a start the launch refused.
type Refused struct {
	Status int
	Body   []byte
}

func (r *Refused) Error() string { return "the launch was refused: " + http.StatusText(r.Status) }

// Start starts the thread p shows, once. It compares what the member saw with what holds now, and
// writes the claim before the launch, so that a second press or tab, or a restart in between, does
// not launch again. Only a refusal gives the claim back.
//
// ctx bounds the reading before the launch. The launch itself does not end with the request.
func (k *Keeper) Start(ctx context.Context, p Press) (Pressed, error) {
	if s := strings.TrimSpace(p.Prompt); s == "" || !utf8.ValidString(s) || utf8.RuneCountInString(s) > maxPrompt {
		return Pressed{}, ErrBadPress
	}
	if out, found, err := k.pressed(p.Offer); found || err != nil {
		return out, err
	}
	own, err := k.Collect(ctx, false)
	if err != nil {
		return Pressed{}, err
	}
	at := slices.IndexFunc(own.Facts, func(f assistfacts.Fact) bool { return f.Key == p.Offer.Key })
	if at < 0 {
		return Pressed{}, ErrStale
	}
	fact := own.Facts[at]
	if now, ok := k.offerOf(fact); !ok || !now.Whole || now != p.Offer {
		return Pressed{}, ErrStale
	}
	t := Thread{ID: uuid.NewString(), Key: fact.Key, Version: fact.Version, Item: fact.Item, State: ThreadStarting, At: k.stamp()}
	if out, found, err := k.claim(ctx, &t, p.Prompt, Fact{Fact: fact}); found || err != nil {
		return out, err
	}
	title := []rune(fact.Item)
	code, body := k.Create(p.Offer.Launch, t.ID, string(title[:min(len(title), maxTitle)]), p.Prompt)
	return k.settle(t, code, body)
}

// pressed answers the thread that was started from the same occurrence of the fact.
func (k *Keeper) pressed(o Offer) (Pressed, bool, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	threads, err := k.loadThreads()
	if err != nil {
		return Pressed{}, false, err
	}
	return k.startedIn(threads, o.Key, o.Version)
}

func (k *Keeper) startedIn(threads []Thread, key, version string) (Pressed, bool, error) {
	i := slices.IndexFunc(threads, func(t Thread) bool { return t.Key == key && t.Version == version })
	if i < 0 {
		return Pressed{}, false, nil
	}
	switch t := threads[i]; {
	case t.Session != "":
		return Pressed{Session: t.Session, Receipt: t.ID}, true, nil
	case t.State == ThreadStarting && k.launching[t.ID]:
		return Pressed{}, true, ErrStarting
	default:
		return Pressed{}, true, ErrUnknown
	}
}

// claim writes t down, with the sources prompt was made from, unless the occurrence was started before.
func (k *Keeper) claim(ctx context.Context, t *Thread, prompt string, f Fact) (Pressed, bool, error) {
	unlock, err := k.lock()
	if err != nil {
		return Pressed{}, false, err
	}
	defer unlock()
	threads, err := k.loadThreads()
	if err != nil {
		return Pressed{}, false, err
	}
	if out, found, err := k.startedIn(threads, t.Key, t.Version); found {
		return out, true, err
	}
	v, err := k.voice()
	if err != nil {
		return Pressed{}, false, err
	}
	rec, err := k.load()
	if err != nil {
		return Pressed{}, false, err
	}
	// The member sees it without that part once the view was read again.
	if t.From = rec.madeFrom(prompt, f); v.lapsed(t.From) {
		return Pressed{}, false, ErrStale
	}
	threads = slices.DeleteFunc(threads, func(old Thread) bool {
		at, err := time.Parse(time.RFC3339, old.At)
		return err == nil && k.Now().Sub(at) > keepThread && k.Over(old.Key, old.Version)
	})
	if err := ctx.Err(); err != nil {
		return Pressed{}, false, err
	}
	if err := k.saveThreads(append(threads, *t)); err != nil {
		return Pressed{}, false, err
	}
	if k.launching == nil {
		k.launching = map[string]bool{}
	}
	k.launching[t.ID] = true
	return Pressed{}, false, nil
}

// settle writes down what became of the launch. When it cannot, the claim stays as it is and reads as
// unknown from then on, so nothing starts twice.
func (k *Keeper) settle(t Thread, code int, body []byte) (Pressed, error) {
	name, created, display, bad := sessionx.CreatedLike(body)
	made := code == http.StatusOK || code == http.StatusCreated
	if err := k.write(t, made && bad == nil, code >= 400, name, created, display); err != nil {
		log.Printf("assistant: the start %s could not be written down: %v", t.ID, err)
	}
	switch {
	case made && bad == nil:
		return Pressed{Session: name, Receipt: t.ID}, nil
	case code >= 400:
		return Pressed{}, &Refused{Status: code, Body: body}
	}
	log.Printf("assistant: the start %s has no usable answer (status %d): %v", t.ID, code, bad)
	return Pressed{}, ErrUnknown
}

func (k *Keeper) write(t Thread, made, refused bool, name, created, display string) error {
	unlock, err := k.lock()
	if err != nil {
		k.mu.Lock()
		delete(k.launching, t.ID)
		k.mu.Unlock()
		return err
	}
	defer unlock()
	delete(k.launching, t.ID)
	threads, err := k.loadThreads()
	if err != nil {
		return err
	}
	at := slices.IndexFunc(threads, func(x Thread) bool { return x.ID == t.ID })
	switch {
	case at < 0:
		return errors.New("its claim is gone")
	case refused:
		return k.saveThreads(slices.Delete(threads, at, at+1))
	case !made:
		return nil
	}
	th := &threads[at]
	th.State, th.Session, th.Created, th.Display = ThreadRunning, name, created, display
	return k.saveThreads(threads)
}

// message is t's line about event. Its id is the same each time, because the lines and the threads
// are two files: after a failure between them the event is found again, and told once (say).
func (t Thread) message(event, at string) Message {
	return Message{ID: strings.Join([]string{t.ID, event, t.Waits}, "-"), Kind: KindThread, At: at, Thread: &Line{ID: t.ID, Event: event, Session: t.Session, Display: t.Display, Item: t.Item}}
}

// follow brings the threads up to date and adds a line for each that waits or has ended since it was
// last looked at.
func (k *Keeper) follow(rec *record, facts []Fact) {
	for i := range rec.Threads {
		t := &rec.Threads[i]
		if t.Session != "" && !t.Told {
			t.Told = true
			rec.say(t.message(EventStarted, t.At))
		}
		switch {
		case t.State == ThreadStarting && !k.launching[t.ID]:
			t.State = ThreadUnknown
		case t.Session != "" && !t.Gone:
			k.look(rec, t, facts)
		}
	}
}

func (k *Keeper) look(rec *record, t *Thread, facts []Fact) {
	s := k.Sight(t.Session, t.Created)
	if !s.Read {
		return
	}
	if s.Gone {
		t.Gone = true
		return
	}
	t.Display, t.Archived = s.Display, s.Archived
	if t.State == ThreadRunning {
		if s.Ended {
			t.State, t.Outcome, t.EndedAt = ThreadEnded, s.Outcome, s.EndedAt
			m := t.message(EventEnded, cmp.Or(s.EndedAt, k.stamp()))
			m.Thread.Outcome = s.Outcome
			rec.say(m)
		} else if at := slices.IndexFunc(facts, func(f Fact) bool {
			return waits(f.Fact) && len(f.Sessions) > 0 && f.Sessions[0].Name == t.Session
		}); at >= 0 && facts[at].Version != t.Waits {
			t.Waits = facts[at].Version
			m := t.message(EventWaits, facts[at].Since)
			m.Thread.Reason, m.Thread.Waits = facts[at].Reasons[0], t.Waits
			rec.say(m)
		}
	}
	// Remembered, because a source that is opened again forgets where it went.
	if s.MovedTo != "" {
		t.Session, t.Created = s.MovedTo, s.MovedAt
	}
}

// waits reports a session that needs the member. A turn that failed has its own line, as an end.
func waits(f assistfacts.Fact) bool {
	return f.Kind == assistfacts.KindSession && len(f.Reasons) > 0 && f.Reasons[0] != "turn_failed"
}

// lock keeps every other writer of the record out until unlock: this process's, and that of a second
// Agent, which shares the record while a deployment rolls.
func (k *Keeper) lock() (unlock func(), err error) {
	k.mu.Lock()
	release, err := fstore.Lock(k.Path() + ".lock")
	if err != nil {
		k.mu.Unlock()
		return nil, fmt.Errorf("the main conversation could not be locked: %w", err)
	}
	return func() { release(); k.mu.Unlock() }, nil
}

// threadsPath is a file of its own, because a damaged conversation starts over and the threads must not:
// see loadThreads.
func (k *Keeper) threadsPath() string { return filepath.Join(filepath.Dir(k.Path()), "threads.json") }

// loadThreads fails on a file or a thread it cannot read: without its thread, work that was started
// would be offered again.
func (k *Keeper) loadThreads() (out []Thread, err error) {
	b, err := os.ReadFile(k.threadsPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &out)
	}
	if err == nil && slices.ContainsFunc(out, func(t Thread) bool { return !t.whole() }) {
		err = errors.New("one lacks its fields")
	}
	if err != nil {
		return nil, fmt.Errorf("the threads could not be read: %w", err)
	}
	return out, nil
}

func (k *Keeper) saveThreads(threads []Thread) error {
	b, err := json.Marshal(threads)
	if err == nil {
		err = fstore.WriteFileAtomic(k.threadsPath(), b, 0o600)
	}
	if err != nil {
		return fmt.Errorf("the threads could not be written: %w", err)
	}
	return nil
}

// say appends to the conversation, whose oldest messages go first, unless m is there.
func (r *record) say(m Message) {
	if slices.ContainsFunc(r.Messages, func(old Message) bool { return old.ID == m.ID }) {
		return
	}
	r.said = true
	r.Messages = append(r.Messages, m)
	if over := len(r.Messages) - maxMessages; over > 0 {
		r.Messages = r.Messages[over:]
	}
}

func (k *Keeper) stamp() string { return k.Now().UTC().Format(time.RFC3339) }

func (l *Line) whole() bool {
	return l != nil && l.ID != "" && l.Event != "" && l.Session != "" && l.Item != ""
}

func (t Thread) whole() bool {
	return t.ID != "" && t.Key != "" && t.Version != "" && t.State != "" && (t.Session == "") == (t.Created == "")
}
