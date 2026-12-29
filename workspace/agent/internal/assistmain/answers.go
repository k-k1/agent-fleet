package assistmain

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/assistfacts"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/sessionx"
)

// AnswerOffer is a question the member can answer with one press. Key and Version name its fact.
type AnswerOffer struct {
	Key     string            `json:"key"`
	Version string            `json:"version"`
	Ask     sessionx.AskOffer `json:"ask"`
}

// answerWait bounds the wait for a session that is being moved or stopped.
const answerWait = 30 * time.Second

// answerSettles is how long a question may count as waiting after its answer was sent.
const answerSettles = time.Minute

// States of an answer.
const (
	AnswerSent    = "sent"    // the runtime took it, which for some says only that it was written to them
	AnswerUnknown = "unknown" // it is not known whether it arrived: never sent again
)

// Answer is what the member pressed for one asking, which takes one press.
type Answer struct {
	ID      string `json:"id"`
	Session string `json:"session"`
	Created string `json:"created"`
	AskID   string `json:"askId"`
	Label   string `json:"label"`
	State   string `json:"state"`
	At      string `json:"at"`
}

func (a Answer) to(o sessionx.AskOffer) bool {
	return a.Session == o.Session && a.Created == o.Created && a.AskID == o.AskID
}

func (a Answer) whole() bool {
	return a.ID != "" && a.Session != "" && a.Created != "" && a.AskID != "" && (a.State == AnswerSent || a.State == AnswerUnknown)
}

// Given is an answer the member pressed for a question that still counts as waiting.
type Given struct {
	Key     string `json:"key"`
	Version string `json:"version"`
	Label   string `json:"label"`
	State   string `json:"state"`
}

// AnswerPress is the member's press on an option: the question as it stood on the screen, and which
// of its choices (from 0) with the label that was on the button.
type AnswerPress struct {
	Ask    sessionx.AskOffer `json:"ask"`
	Choice int               `json:"choice"`
	Label  string            `json:"label"`
}

// Answered is the answer to a press. Receipt names it in the audit log.
type Answered struct {
	Session string `json:"session"`
	State   string `json:"state"`
	Receipt string `json:"audit_receipt"`
}

// Errors of a press on an option, after which this press sent nothing.
var (
	ErrBadAnswer = errors.New("the question and one of its choices are required")
	ErrGiven     = errors.New("this question was already answered here")
)

func (k *Keeper) answersPath() string { return filepath.Join(filepath.Dir(k.Path()), "answers.json") }

// questions are the offers of the facts, and what was pressed for those that were answered.
func (k *Keeper) questions(facts []assistfacts.Fact) ([]AnswerOffer, []Given) {
	offers, given := []AnswerOffer{}, []Given{}
	answers, err := k.loadAnswers()
	if err != nil {
		log.Printf("assistant: %v", err)
		return offers, given // each question can still be answered in its session
	}
	var lost []string
	for _, f := range facts {
		if f.Answer == nil || f.Seen != assistfacts.SeenNow {
			continue
		}
		if i := slices.IndexFunc(answers, func(a Answer) bool { return a.to(*f.Answer) }); i >= 0 {
			state := answers[i].State
			if at, err := time.Parse(time.RFC3339, answers[i].At); state == AnswerSent && (err != nil || k.Now().Sub(at) > answerSettles) {
				state, lost = AnswerUnknown, append(lost, answers[i].ID) // it was sent, and the question waits still
			}
			given = append(given, Given{Key: f.Key, Version: f.Version, Label: answers[i].Label, State: state})
			continue
		}
		offers = append(offers, AnswerOffer{Key: f.Key, Version: f.Version, Ask: *f.Answer})
	}
	if len(lost) > 0 { // written down too: an unknown one is kept (claimAnswer)
		if err := k.changeAnswers(func(all []Answer) ([]Answer, error) {
			for i := range all {
				if slices.Contains(lost, all[i].ID) {
					all[i].State = AnswerUnknown
				}
			}
			return all, nil
		}); err != nil {
			log.Printf("assistant: %v", err)
		}
	}
	return offers, given
}

// Answer sends the member's answer once. The press is written down as unknown before it is sent, so
// that neither a second press nor another Agent process sends it again after a crash.
func (k *Keeper) Answer(ctx context.Context, p AnswerPress) (Answered, error) {
	if p.Choice < 0 || p.Choice >= len(p.Ask.Choices) || p.Ask.Choices[p.Choice].Label != p.Label ||
		p.Ask.Session == "" || p.Ask.Created == "" || p.Ask.AskID == "" {
		return Answered{}, ErrBadAnswer
	}
	a := Answer{ID: uuid.NewString(), Session: p.Ask.Session, Created: p.Ask.Created, AskID: p.Ask.AskID, Label: p.Label, State: AnswerUnknown, At: k.stamp()}
	if err := k.claimAnswer(a, p.Ask); err != nil {
		return Answered{}, err
	}
	// Written down, it is carried through also when the member's page has gone.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), answerWait)
	defer cancel()
	err := k.Reply(ctx, p.Ask, p.Choice)
	switch {
	case err == nil:
		a.State = AnswerSent
	case !errors.Is(err, sessionx.ErrAskUnknown): // nothing was answered
		if werr := k.changeAnswers(func(all []Answer) ([]Answer, error) {
			return slices.DeleteFunc(all, func(x Answer) bool { return x.ID == a.ID }), nil
		}); werr != nil {
			log.Printf("assistant: the answer %s that was not sent stays written down: %v", a.ID, werr)
		}
		return Answered{}, err
	}
	if a.State == AnswerSent {
		if err := k.changeAnswers(func(all []Answer) ([]Answer, error) {
			for i := range all {
				if all[i].ID == a.ID {
					all[i].State = AnswerSent
				}
			}
			return all, nil
		}); err != nil {
			log.Printf("assistant: the answer %s could not be written down: %v", a.ID, err)
		}
	}
	return Answered{Session: a.Session, State: a.State, Receipt: a.ID}, nil
}

func (k *Keeper) claimAnswer(a Answer, ask sessionx.AskOffer) error {
	return k.changeAnswers(func(all []Answer) ([]Answer, error) {
		if slices.ContainsFunc(all, func(x Answer) bool { return x.to(ask) }) {
			return nil, ErrGiven
		}
		// One whose outcome is not known stays: its asking may wait still, also in a session that comes
		// back from the trash.
		all = slices.DeleteFunc(all, func(x Answer) bool {
			at, err := time.Parse(time.RFC3339, x.At)
			return err == nil && k.Now().Sub(at) > keepThread && x.State == AnswerSent
		})
		return append(all, a), nil
	})
}

func (k *Keeper) changeAnswers(change func([]Answer) ([]Answer, error)) error {
	path := k.answersPath()
	// A lock of its own: an answer must not wait for the conversation, nor that for an answer.
	unlock, err := fstore.Lock(path + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	all, err := k.loadAnswers()
	if err != nil {
		return err
	}
	if all, err = change(all); err != nil {
		return err
	}
	b, err := json.Marshal(all)
	if err == nil {
		err = fstore.WriteFileAtomic(path, b, 0o600)
	}
	if err != nil {
		return fmt.Errorf("the answers could not be written: %w", err)
	}
	return nil
}

func (k *Keeper) loadAnswers() (out []Answer, err error) {
	b, err := os.ReadFile(k.answersPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err == nil {
		err = json.Unmarshal(b, &out)
	}
	if err == nil && slices.ContainsFunc(out, func(a Answer) bool { return !a.whole() }) {
		err = errors.New("one lacks its fields")
	}
	if err != nil {
		return nil, fmt.Errorf("the answers could not be read: %w", err)
	}
	return out, nil
}
