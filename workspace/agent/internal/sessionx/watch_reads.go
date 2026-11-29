package sessionx

import (
	"bytes"
	"context"
	"encoding/json"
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
	Subject string           `json:"subject"`
	Title   string           `json:"title"`
	State   string           `json:"state"`
	Merge   string           `json:"merge,omitempty"`
	Checks  watch.ViewChecks `json:"checks"`
	Head    string           `json:"head,omitempty"`
	Stale   bool             `json:"stale,omitempty"`
	AgeMS   int64            `json:"age_ms"`
}

type watchReadSender struct {
	mu       sync.Mutex
	sent     map[string]string // subject -> fingerprint of the view the Control Plane last applied
	retryAt  map[string]time.Time
	inflight map[string]bool
	offUntil time.Time
	now      func() time.Time
	// post sends one read and returns the HTTP status (0 when none was made) and how many reads the
	// Control Plane applied to a row.
	post func(ctx context.Context, r watchReadWire) (status, applied int, err error)
	// beforeSend, for tests, runs just before the age is measured.
	beforeSend func()
	// wg lets tests wait for the sends.
	wg sync.WaitGroup
}

func newWatchReadSender() *watchReadSender {
	return &watchReadSender{sent: map[string]string{}, retryAt: map[string]time.Time{}, inflight: map[string]bool{}, now: time.Now, post: postWatchRead}
}

// observe is the engine's OnRead hook.
func (s *watchReadSender) observe(source string, subject watch.SubjectID, v watch.SubjectView, age time.Duration) {
	key := string(subject)
	if source != "github" || !watchSubjectRE.MatchString(key) || !strings.HasPrefix(key, "github:") || v.Title == "" {
		return
	}
	// ReadAt is the engine's own stamp and changes on every read: left out of the fingerprint.
	fpView := v
	fpView.ReadAt = time.Time{}
	fp, _ := json.Marshal(fpView)
	s.mu.Lock()
	if now := s.now(); now.Before(s.offUntil) || now.Before(s.retryAt[key]) || s.inflight[key] || s.sent[key] == string(fp) {
		s.mu.Unlock()
		return
	}
	s.inflight[key] = true
	s.mu.Unlock()
	started := s.now().Add(-age)
	wire := watchReadWire{Subject: key, Title: v.Title, State: v.State, Merge: v.Merge, Checks: v.Checks,
		Head: v.Head, Stale: v.Stale}
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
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
				s.sent, s.retryAt = map[string]string{}, map[string]time.Time{}
			}
			s.sent[key] = string(fp)
			delete(s.retryAt, key)
		case status >= 200 && status < 300 && err == nil:
			// Accepted but nothing changed (no cached row yet, or the row is newer): ask again later.
			if len(s.retryAt) >= watchReadsRememberN {
				s.retryAt = map[string]time.Time{}
			}
			s.retryAt[key] = s.now().Add(watchReadsRetryAfter)
		}
	}()
}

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
	var ack struct {
		Accepted int `json:"accepted"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&ack)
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
