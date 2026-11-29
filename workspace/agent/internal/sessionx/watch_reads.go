package sessionx

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/cpurl"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/redirectpolicy"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
)

// The watch source's reads of a watched GitHub pull request, sent to the Control Plane so the
// member's cached rail rows of it are as fresh as the watch bar (#5503, ADR 0061 decision 24).
//
// Path: POST /internal/watch-reads on the bridge the subject registration already uses (the same
// AF_WATCH_TOKEN, the same listener). The notification outbox is pulled by the Control Plane and
// stores durable notifications for devices, which a view of a PR is not, and the subject
// registration PUT replaces a set on a timer, which a per-read message is not.
//
// No provider call is made for it: the view is what the poll already read. A send is made only
// when the view changed from the last one the Control Plane accepted (a 304 changes nothing, so
// a quiet PR sends nothing), at most one is in flight per subject, and a failed send is simply
// repeated by the next read because nothing was recorded. A view is recorded as sent only when the
// Control Plane says it changed a row: a PR with no cached row yet, or a read older than the row,
// is asked again after watchReadsRetryAfter, not on every poll and not never. A Control Plane that
// predates the route answers 404 or 405 and is not asked again for a while.
//
// The read's age is taken again just before the request leaves, so the wait for a goroutine or a
// connection does not make an old read look new; the Control Plane subtracts a margin for the
// request's own transit.

const (
	watchReadsTimeout    = 5 * time.Second
	watchReadsRetryAfter = 2 * time.Minute
	watchReadsOffFor     = 30 * time.Minute
	watchReadsRememberN  = 400
)

type watchReadWire struct {
	Subject     string           `json:"subject"`
	Title       string           `json:"title"`
	State       string           `json:"state"`
	Merge       string           `json:"merge,omitempty"`
	Checks      watch.ViewChecks `json:"checks"`
	Head        string           `json:"head,omitempty"`
	Stale       bool             `json:"stale,omitempty"`
	MergeUnread bool             `json:"merge_unread,omitempty"`
	AgeMS       int64            `json:"age_ms"`
}

type watchReadSender struct {
	mu   sync.Mutex
	sent map[string]string // subject -> fingerprint of the view the Control Plane last applied
	// retry holds, per subject, the view the Control Plane did not apply and when to offer exactly
	// that view again. A different view is not held back by it.
	retry map[string]watchReadRetry
	// inflight is the fingerprint being sent per subject. A different view that arrives meanwhile
	// is kept (the latest only) and handled when the send is over, so it is not lost.
	inflight map[string]string
	queued   map[string]watchReadQueued
	offUntil time.Time
	now      func() time.Time
	// post sends one read and returns the HTTP status (0 when none was made) and how many reads the
	// Control Plane applied to a row (0 or 1 for one read). An answer that is not a whole, valid
	// acknowledgement is an error.
	post func(ctx context.Context, r watchReadWire) (status, applied int, err error)
	// beforeSend, for tests, runs just before the age is measured.
	beforeSend func()
	// wg lets tests wait for the sends.
	wg sync.WaitGroup
}

type watchReadRetry struct {
	fp string
	at time.Time
}

type watchReadQueued struct {
	source  string
	subject watch.SubjectID
	view    watch.SubjectView
	started time.Time
}

func newWatchReadSender() *watchReadSender {
	return &watchReadSender{sent: map[string]string{}, retry: map[string]watchReadRetry{}, inflight: map[string]string{},
		queued: map[string]watchReadQueued{}, now: time.Now, post: postWatchRead}
}

// observe is the engine's OnRead hook.
func (s *watchReadSender) observe(source string, subject watch.SubjectID, v watch.SubjectView, age time.Duration) {
	key := string(subject)
	if source != "github" || !watchSubjectRE.MatchString(key) || !strings.HasPrefix(key, "github:") || v.Title == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.offerLocked(watchReadQueued{source, subject, v, s.now().Add(-age)})
}

// offerLocked decides what to do with the newest view of a subject, under s.mu. A send in flight
// comes first: the view only replaces whatever was waiting behind it (always the latest, so an
// A, B, A sequence leaves A and not the B in between), and is judged against what the Control
// Plane has applied when that send is over. Otherwise it is dropped when it is what the Control
// Plane last applied or what it is being held back from, and sent when not. The send slot is taken
// in the same hold of the lock that took the view out of the queue, so a poll that arrives between
// the two cannot be overwritten by an older one.
func (s *watchReadSender) offerLocked(q watchReadQueued) {
	key := string(q.subject)
	now := s.now()
	if now.Before(s.offUntil) {
		return
	}
	if _, busy := s.inflight[key]; busy {
		s.queued[key] = q
		return
	}
	// ReadAt is the engine's own stamp and changes on every read: left out of the fingerprint.
	fpView := q.view
	fpView.ReadAt = time.Time{}
	fpb, _ := json.Marshal(fpView)
	fp := string(fpb)
	if s.sent[key] == fp {
		return
	}
	if r, ok := s.retry[key]; ok && r.fp == fp && now.Before(r.at) {
		return
	}
	s.inflight[key] = fp
	wire := watchReadWire{Subject: key, Title: q.view.Title, State: q.view.State, Merge: q.view.Merge, Checks: q.view.Checks,
		Head: q.view.Head, Stale: q.view.Stale, MergeUnread: q.view.MergeUnread}
	s.wg.Add(1)
	go s.send(wire, fp, q.started)
}

func (s *watchReadSender) send(wire watchReadWire, fp string, started time.Time) {
	defer s.wg.Done()
	key := wire.Subject
	ctx, cancel := context.WithTimeout(context.Background(), watchReadsTimeout)
	defer cancel()
	if s.beforeSend != nil {
		s.beforeSend()
	}
	wire.AgeMS = max(s.now().Sub(started).Milliseconds(), 0) // measured as the request leaves
	status, applied, err := s.post(ctx, wire)
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.inflight, key)
	switch {
	case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
		s.offUntil = s.now().Add(watchReadsOffFor)
	case status >= 200 && status < 300 && err == nil && applied > 0:
		if len(s.sent) >= watchReadsRememberN {
			s.sent, s.retry = map[string]string{}, map[string]watchReadRetry{}
		}
		s.sent[key] = fp
		delete(s.retry, key)
	case status >= 200 && status < 300:
		// Answered but not applied (no cached row yet, the row is newer, or the answer was not a
		// valid acknowledgement): offer this view again later, not on every poll.
		if len(s.retry) >= watchReadsRememberN {
			s.retry = map[string]watchReadRetry{}
		}
		s.retry[key] = watchReadRetry{fp, s.now().Add(watchReadsRetryAfter)}
	}
	if q, ok := s.queued[key]; ok {
		delete(s.queued, key)
		s.offerLocked(q)
	}
}

var errBadWatchReadAck = errors.New("the control plane's answer to a watch read was not a valid acknowledgement")

// postWatchRead makes one request. Without the bridge (no public URL or no token) it does nothing
// and reports status 0.
func postWatchRead(ctx context.Context, r watchReadWire) (status, applied int, err error) {
	base, token := cpurl.Request(), os.Getenv("AF_WATCH_TOKEN")
	if base == "" || token == "" {
		return 0, 0, nil
	}
	body, _ := json.Marshal(map[string][]watchReadWire{"reads": {r}})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/internal/watch-reads", bytes.NewReader(body))
	if err != nil {
		return 0, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := redirectpolicy.Client(0).Do(req)
	if err != nil {
		return 0, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))
		return resp.StatusCode, 0, nil
	}
	// A 2xx counts only with a whole, valid acknowledgement: one JSON value, nothing after it, and
	// accepted 0 or 1 for the one read sent.
	var ack struct {
		Accepted int `json:"accepted"`
	}
	dec := json.NewDecoder(io.LimitReader(resp.Body, 4<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&ack); err != nil || dec.Decode(&struct{}{}) != io.EOF || ack.Accepted < 0 || ack.Accepted > 1 {
		return resp.StatusCode, 0, errBadWatchReadAck
	}
	return resp.StatusCode, ack.Accepted, nil
}

var (
	watchReadSenderOnce sync.Once
	watchReadSenderInst *watchReadSender
)

func watchReads() *watchReadSender {
	watchReadSenderOnce.Do(func() { watchReadSenderInst = newWatchReadSender() })
	return watchReadSenderInst
}
