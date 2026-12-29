package bridge

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/secrets"
)

// StartSender launches the daemon-side delivery loop. One goroutine, a slow
// ticker, sequential sends — the WSS/network side of the bridge must stay in
// the "goroutine + a few MB" budget (docs/log/37 §memory). Providers are rebuilt
// from the secrets store every drain, so connect/disconnect in the Console
// takes effect on the next tick without any registry. requeue runs before each drain and queues what
// could not be queued before (notice.RequeueHeld).
func StartSender(requeue func()) {
	go func() {
		for range time.Tick(3 * time.Second) {
			requeue()
			DrainOnce()
		}
	}()
}

// DrainOnce processes the whole queue once: send each entry through every
// send-capable provider that wants its event group, retry a bounded number of
// times across ticks (attempt count persisted in the entry), drop + log beyond
// maxAttempts. With no provider configured the queue is simply cleared —
// Enqueue writes unconditionally (hook subprocesses can't cheaply know whether
// a bridge is configured) and this is where that decision lives.
func DrainOnce() {
	dir := queueDir()
	names := queueFiles(dir)
	if len(names) == 0 {
		return
	}
	s, err := secrets.Load()
	if err != nil {
		return // store unreadable — leave the queue for the next tick
	}
	provs := Providers(s, cacheDiscordDM, cacheSlackDM)
	if len(provs) == 0 {
		for _, n := range names {
			_ = os.Remove(filepath.Join(dir, n))
		}
		return
	}
	drainWith(provs)
}

// drainWith is the provider-agnostic queue pass (split out for tests). Each provider
// resumes from its own persisted delivery cursor (docs/log/37 de-duplication), so a partial
// failure never re-posts what already landed. An attempt that made ANY progress
// resets the retry counter (a long message that advances every tick can't be dropped
// mid-stream); only a fully-stuck tick counts against maxAttempts.
//
// One event can be queued more than once: whoever tells it repeats it while the marker that it was
// told cannot be written. Only the first copy goes out.
func drainWith(provs []Provider) {
	dir := queueDir()
	seen := map[string]bool{} // of this pass: a copy must not overtake the entry that is being retried
	told := func(id string) bool { return id != "" && (seen[id] || isDone(id)) }
	for _, n := range queueFiles(dir) {
		path := filepath.Join(dir, n)
		q, ok := readQueued(path)
		if !ok {
			continue
		}
		if told(q.ID) {
			_ = os.Remove(path)
			continue
		}
		if q.Kind == "question" && told(q.QuestionID) {
			// The question is told alone, so what is new is the turn's end. The entry lets go of the
			// question's ID: finishing it must not drop the question while that is still retried.
			q.Kind, q.Questions, q.QuestionID = "answer-ready", nil, ""
		}
		seen[q.ID], seen[q.QuestionID] = true, true
		if q.Delivered == nil {
			q.Delivered = map[string]int{}
		}
		allOK := true
		progressed := false
		for _, p := range provs {
			m, ok := q.messageFor(p)
			if !ok {
				continue
			}
			if rs, ok := p.(ResumableSender); ok {
				from := q.Delivered[p.Name()]
				delivered, err := rs.SendFrom(m, from)
				if delivered > from {
					progressed = true
				}
				q.Delivered[p.Name()] = delivered
				if err != nil {
					log.Printf("bridge: %s send %s failed (attempt %d): %v", p.Name(), q.Kind, q.Attempts+1, err)
					allOK = false
				}
				continue
			}
			// Whole-message fallback for a non-resumable provider (a partial failure
			// may duplicate on the provider that succeeded).
			if err := p.Send(m); err != nil {
				log.Printf("bridge: %s send %s failed (attempt %d): %v", p.Name(), q.Kind, q.Attempts+1, err)
				allOK = false
			}
		}
		if allOK {
			finish(path, q)
			continue
		}
		if progressed {
			q.Attempts = 0 // healthy — advanced this tick; don't let a long send hit the cap
		}
		q.Attempts++
		if q.Attempts >= maxAttempts {
			log.Printf("bridge: dropping %s after %d attempts", q.Kind, q.Attempts)
			finish(path, q)
			continue
		}
		rewriteQueued(path, q)
	}
}

// finish removes an entry the sender is done with. The markers come first: an entry that cannot be
// removed is then dropped by the next pass, not sent again.
func finish(path string, q queued) {
	setDone(q.ID)
	setDone(q.QuestionID)
	_ = os.Remove(path)
}

// messageFor is the message as p gets it, false when p gets nothing. A turn that ends on a question is one
// event of two groups: a provider that turned questions off still hears of the turn's end, and one
// that was told of the question gets no more than the turn's text.
func (q *queued) messageFor(p Provider) (Message, bool) {
	m := q.Message
	if m.Target != "" {
		return m, p.Name() == m.Target
	}
	if !m.OnQuestion {
		return m, p.Wants(eventKeyFor(m.Kind))
	}
	kind := q.Kinds[p.Name()]
	if q.Delivered[p.Name()] == 0 { // chosen anew until a part of the message is out
		kind = ""
		switch asks := p.Wants("question"); {
		case m.Kind == "question" && asks:
			kind = m.Kind
		case asks && (m.Kind == "question" || m.Body == "" || !p.Caps().FullText):
		case p.Wants("answer-ready"):
			kind = "answer-ready"
		}
		if q.Kinds == nil {
			q.Kinds = map[string]string{}
		}
		q.Kinds[p.Name()] = kind
	} else if !p.Wants(eventKeyFor(kind)) {
		return m, false
	}
	if kind != m.Kind {
		m.Kind, m.Questions = kind, nil
	}
	return m, kind != ""
}

// TargetReady reports whether a scheduled run may post to the named provider (#1560): the
// connection exists, is not muted, and is bound to its member's own account on that service
// (ADR 0020 decision 5). The binding is what makes the destination the member's: an unbound
// connection posts somewhere nobody has shown to be theirs, so a schedule does not use it.
func TargetReady(name string) bool {
	s, err := secrets.Load()
	if err != nil {
		return false
	}
	return targetReady(s, name)
}

func targetReady(s *secrets.Data, name string) bool {
	switch name {
	case "discord":
		d := s.Discord
		return d != nil && d.Token != "" && !d.NotifyOff && (d.MentionUserID != "" || d.UserID != "")
	case "slack":
		sl := s.Slack
		return sl != nil && sl.BotToken != "" && !sl.NotifyOff && sl.UserID != ""
	}
	return false
}

// rewriteQueued persists the bumped attempt count; if the rewrite fails the
// entry just retries with a stale count — harmless. An entry another process pruned during the
// send stays gone.
func rewriteQueued(path string, q queued) {
	b, err := json.Marshal(q)
	if err != nil {
		return
	}
	_ = fstore.WriteFileAtomicChecked(path, b, 0o600, func() error {
		_, err := os.Lstat(path)
		return err
	})
}

// cacheDiscordDM writes a freshly resolved DM channel id back to the store
// (write-through cache, same pattern as the connections status handlers).
func cacheDiscordDM(channelID string) {
	_ = secrets.Update(func(s *secrets.Data) error {
		if s.Discord != nil {
			s.Discord.DMChannelID = channelID
		}
		return nil
	})
}

// cacheSlackDM is the Slack write-through DM cache (docs/log/37 Slack follow-up).
func cacheSlackDM(channelID string) {
	_ = secrets.Update(func(s *secrets.Data) error {
		if s.Slack != nil {
			s.Slack.DMChannelID = channelID
		}
		return nil
	})
}
