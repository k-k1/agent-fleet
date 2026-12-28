package assistmain

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistfacts"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
)

const (
	// KindThread is a line about a thread: an ordinary session the member started here.
	KindThread = "thread"
	// maxThreads caps the threads kept. Only ended ones are dropped.
	maxThreads = 100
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

func (k *Keeper) offers(facts []assistfacts.Fact) []Offer {
	out := []Offer{}
	for _, f := range facts {
		if o, ok := k.offerOf(f); ok {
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
	own, err := k.Collect(ctx)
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
	if out, found, err := k.claim(ctx, t, own.Facts); found || err != nil {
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
	rec, err := k.load()
	if err != nil {
		return Pressed{}, false, err
	}
	return k.startedIn(rec, o.Key, o.Version)
}

func (k *Keeper) startedIn(rec record, key, version string) (Pressed, bool, error) {
	i := slices.IndexFunc(rec.Threads, func(t Thread) bool { return t.Key == key && t.Version == version })
	if i < 0 {
		return Pressed{}, false, nil
	}
	switch t := rec.Threads[i]; {
	case t.Session != "":
		return Pressed{Session: t.Session, Receipt: t.ID}, true, nil
	case t.State == ThreadStarting && k.launching[t.ID]:
		return Pressed{}, true, ErrStarting
	default:
		return Pressed{}, true, ErrUnknown
	}
}

// claim writes t down unless the occurrence was started before. facts are the present ones: a thread
// of one of them stays in the record, since its start would be offered again without it.
func (k *Keeper) claim(ctx context.Context, t Thread, facts []assistfacts.Fact) (Pressed, bool, error) {
	unlock, err := k.lock()
	if err != nil {
		return Pressed{}, false, err
	}
	defer unlock()
	rec, err := k.load()
	if err != nil {
		return Pressed{}, false, err
	}
	if out, found, err := k.startedIn(rec, t.Key, t.Version); found {
		return out, true, err
	}
	rec.Threads = append(rec.Threads, t)
	for i := 0; len(rec.Threads) > maxThreads && i < len(rec.Threads); {
		old := rec.Threads[i]
		present := slices.ContainsFunc(facts, func(f assistfacts.Fact) bool { return f.Key == old.Key && f.Version == old.Version })
		if (old.State == ThreadEnded || old.Gone) && !present {
			rec.Threads = slices.Delete(rec.Threads, i, i+1)
		} else {
			i++
		}
	}
	if err := k.save(rec, ctx.Err); err != nil {
		return Pressed{}, false, err
	}
	if k.launching == nil {
		k.launching = map[string]bool{}
	}
	k.launching[t.ID] = true
	return Pressed{}, false, nil
}

// settle writes down what became of the launch.
func (k *Keeper) settle(t Thread, code int, body []byte) (Pressed, error) {
	unlock, err := k.lock()
	if err != nil { // the claim stands on disk, so nothing starts twice
		log.Printf("assistant: the start %s is settled without the lock: %v", t.ID, err)
		k.mu.Lock()
		unlock = k.mu.Unlock
	}
	defer unlock()
	delete(k.launching, t.ID)
	name, created, display, bad := sessionx.CreatedLike(body)
	made := code == http.StatusOK || code == http.StatusCreated
	rec, err := k.load()
	if err == nil {
		at := slices.IndexFunc(rec.Threads, func(x Thread) bool { return x.ID == t.ID })
		switch {
		case at < 0:
			err = errors.New("its claim is gone from the record")
		case made && bad == nil:
			th := &rec.Threads[at]
			th.State, th.Session, th.Created, th.Display = ThreadRunning, name, created, display
			rec.say(th.message(EventStarted, k.stamp()))
			err = k.save(rec, nil)
		case code >= 400:
			rec.Threads = slices.Delete(rec.Threads, at, at+1)
			err = k.save(rec, nil)
		}
	}
	if err != nil {
		// The claim stays as it is and reads as unknown from now on, so nothing starts twice.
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

func (t Thread) message(event, at string) Message {
	return Message{ID: newID(), Kind: KindThread, At: at, Thread: &Line{ID: t.ID, Event: event, Session: t.Session, Display: t.Display, Item: t.Item}}
}

// follow brings the threads up to date and adds a line for each that waits or has ended since it was
// last looked at. It reports whether anything changed.
func (k *Keeper) follow(rec *record, facts []assistfacts.Fact) (changed bool) {
	for i := range rec.Threads {
		t := &rec.Threads[i]
		was := *t
		switch {
		case t.State == ThreadStarting && !k.launching[t.ID]:
			t.State = ThreadUnknown
		case t.Session != "" && !t.Gone:
			k.look(rec, t, facts)
		}
		changed = changed || *t != was
	}
	return changed
}

func (k *Keeper) look(rec *record, t *Thread, facts []assistfacts.Fact) {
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
		} else if at := slices.IndexFunc(facts, func(f assistfacts.Fact) bool {
			return waits(f) && len(f.Sessions) > 0 && f.Sessions[0].Name == t.Session
		}); at >= 0 && facts[at].Version != t.Waits {
			t.Waits = facts[at].Version
			m := t.message(EventWaits, facts[at].Since)
			m.Thread.Reason = facts[at].Reasons[0]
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
	path := k.Path() + ".lock"
	if err = os.MkdirAll(filepath.Dir(path), 0o700); err == nil {
		var f *os.File
		if f, err = os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600); err == nil {
			if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err == nil {
				return func() { _ = f.Close(); k.mu.Unlock() }, nil // closing releases it
			}
			_ = f.Close()
		}
	}
	k.mu.Unlock()
	return nil, fmt.Errorf("the main conversation could not be locked: %w", err)
}

// say appends to the conversation, whose oldest messages go first.
func (r *record) say(m Message) {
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
