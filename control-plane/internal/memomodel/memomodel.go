// Package memomodel checks a memo queue's model against the agent kind it would run under when the
// model is saved. The Control Plane holds no model list: the member's running Agent is asked, and
// only its definite refusal counts. Any other case (no running workspace, an Agent without the
// check, no answer in time) is silent, and the run's own create decides later.
package memomodel

import (
	"encoding/json"
	"errors"
	"net/url"
)

// Run is what a run would be created with, as far as the model check needs it.
type Run struct{ Kind, Model, Route string }

// Path is the Agent's check of r.
func (r Run) Path() string {
	q := url.Values{"model": {r.Model}}
	if r.Route != "" {
		q.Set("route", r.Route)
	}
	return "/agents/" + url.PathEscape(r.Kind) + "/models/check?" + q.Encode()
}

// Refusal reads the Agent's answer to Path: its reason when it is known to refuse the run, ""
// for every other answer, one that does not parse included.
func Refusal(body string) string {
	var a struct {
		Refused bool   `json:"refused"`
		Code    string `json:"code"`
		Message string `json:"message"`
	}
	if json.Unmarshal([]byte(body), &a) != nil || !a.Refused {
		return ""
	}
	if a.Message == "" {
		return a.Code
	}
	return a.Message
}

// Ask asks the Agent about one run and answers its reason for refusing it, "" when it has none.
type Ask func(Run) string

// asksMax bounds the questions of one write. A write asks about one run; a second is only for
// settings that changed between its two attempts.
const asksMax = 2

// Check lets a database transaction depend on the Agent's answer without holding the transaction
// open across the call: Refusal inside it stops the transaction when the answer is not known yet,
// and Do asks outside it and runs it again. The run is therefore always the one the transaction
// itself read.
type Check struct {
	ask     Ask
	answers map[Run]string
	silent  bool
}

// New is a check that asks with ask; a nil ask never refuses.
func New(ask Ask) *Check { return &Check{ask: ask, answers: map[Run]string{}} }

type unanswered struct{ run Run }

func (unanswered) Error() string { return "memomodel: the agent has not been asked yet" }

// Refusal is the Agent's reason for refusing r, "" when it has none. Return err from the
// transaction as it is: Do reads it. Call it before anything the transaction changes outside the
// database, since the transaction may run again.
func (c *Check) Refusal(r Run) (reason string, err error) {
	if c.ask == nil || c.silent || r.Model == "" {
		return c.answers[r], nil
	}
	reason, known := c.answers[r]
	if !known {
		return "", unanswered{r}
	}
	return reason, nil
}

// Do runs tx, and again after each question it stopped on.
func (c *Check) Do(tx func() error) error {
	for range asksMax {
		err := tx()
		var q unanswered
		if !errors.As(err, &q) {
			return err
		}
		c.answers[q.run] = c.ask(q.run)
	}
	c.silent = true
	return tx()
}
