package teamsx

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/notice"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
)

// The states of a post. An open one was about to be sent; when the Agent starts and finds one, the
// process ended in between, and nobody knows whether the post arrived.
const (
	postOpen    = "open"
	postSent    = "sent"
	postFailed  = "failed"
	postUnknown = "unknown"

	maxRecords = 200
)

// postRecord says that a post was sent or tried, never what it said.
type postRecord struct {
	ID        string `json:"id"`
	Account   string `json:"account"`
	Directory string `json:"directory"`
	Team      string `json:"team"`
	Channel   string `json:"channel"`
	Root      string `json:"root,omitempty"`
	MessageID string `json:"messageId,omitempty"`
	At        int64  `json:"at"`
	State     string `json:"state"`
	// Permitted: sent under a schedule's permission. The Control Plane settles and tells of it.
	Permitted bool `json:"permitted,omitempty"`
}

var recordMu sync.Mutex

func recordPath() string { return filepath.Join(paths.AgentStateDir(), "teams-posts.json") }

func readRecords() ([]postRecord, error) {
	b, err := os.ReadFile(recordPath())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rs []postRecord
	return rs, json.Unmarshal(b, &rs)
}

// writeRecords drops the oldest records over the limit, but never an open one: the member still has
// to be told of it.
func writeRecords(rs []postRecord) error {
	over := len(rs) - maxRecords
	rs = slices.DeleteFunc(rs, func(r postRecord) bool {
		drop := over > 0 && r.State != postOpen
		if drop {
			over--
		}
		return drop
	})
	b, err := json.Marshal(rs)
	if err != nil {
		return err
	}
	return fstore.WriteFileAtomicChecked(recordPath(), b, 0o600, nil)
}

// putRecord adds r, or replaces the record with its id.
func putRecord(r postRecord) error {
	recordMu.Lock()
	defer recordMu.Unlock()
	rs, err := readRecords()
	if err != nil {
		return err
	}
	for i := range rs {
		if rs[i].ID == r.ID {
			rs[i] = r
			return writeRecords(rs)
		}
	}
	return writeRecords(append(rs, r))
}

// RecoverPosts turns the posts the last Agent left open into unknown ones and tells the member. It
// runs once, before this Agent serves.
func RecoverPosts() {
	recordMu.Lock()
	defer recordMu.Unlock()
	rs, err := readRecords()
	if err != nil {
		log.Printf("teams post: the record of posts is unreadable: %v", err)
		return
	}
	told := false
	for i := range rs {
		if rs[i].State == postOpen && noticeUnknown(rs[i]) == nil {
			rs[i].State, told = postUnknown, true
		}
	}
	if !told {
		return
	}
	if err := writeRecords(rs); err != nil {
		log.Printf("teams post: the record of posts could not be stored: %v", err)
	}
}

// NoticeKindUnknown is the notification that a post may or may not have arrived. Adding or renaming
// it means updating the Console's notification tables at the same time.
const NoticeKindUnknown = "teams-post-unknown"

// putNotice files a notification once; a test replaces it.
var putNotice = notice.PutOnce

// noticeUnknown tells the member where to look. The ids are what the Console builds its link from.
func noticeUnknown(r postRecord) error {
	if r.Permitted {
		return nil
	}
	ev := notice.New(NoticeKindUnknown, "", "", "")
	ev.TargetType = "workspace"
	ev.Payload["directory"], ev.Payload["team"], ev.Payload["channel"] = r.Directory, r.Team, r.Channel
	err := putNotice("teams-post-unknown:"+r.ID, ev)
	if err != nil {
		log.Printf("teams post: the notification could not be stored: %v", err)
	}
	return err
}
