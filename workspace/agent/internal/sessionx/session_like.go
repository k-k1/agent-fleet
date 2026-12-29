package sessionx

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/tmuxx"
)

// LaunchLike is a launch in the working copy of an earlier session and with its settings, every one
// of them resolved: the Assistant shows it before the member's one press and compares it again after
// it (ADR 0159 decision 2). It starts in normal mode, also when the earlier session planned.
type LaunchLike struct {
	From          string `json:"from"`
	Dir           string `json:"dir"`
	WorkingCopyID string `json:"workingCopyId"`
	Subdir        string `json:"subdir,omitempty"`
	Kind          string `json:"kind"`
	Model         string `json:"model,omitempty"`
	Effort        string `json:"effort,omitempty"`
	Driver        string `json:"driver"`
	// Route is what the launch runs on. Connection goes with a route the earlier session was given;
	// without Picked the kind chooses the route by itself, and Route is what it chooses now.
	Route      string `json:"route"`
	Connection string `json:"connection,omitempty"`
	Picked     bool   `json:"picked,omitempty"`
	// Folder is where Dir and Subdir lead now, links resolved.
	Folder string `json:"folder,omitempty"`
	// Account is the binding of the login the route runs on now, without its value, "" when the kind
	// cannot tell it.
	Account string `json:"account,omitempty"`
	// Branch is what the working copy has checked out.
	Branch string `json:"branch,omitempty"`
	// SpendCapUSD is the member's default for new sessions, 0 for none.
	SpendCapUSD float64 `json:"spendCapUsd,omitempty"`
	// Asks says that the session asks before it uses a tool.
	Asks bool `json:"asks"`
}

// bindBudget bounds the check of a picked route's connection.
const bindBudget = 2 * time.Second

// LaunchLikeOf is the launch a new session like name would be. ok is false when it cannot be told in
// full: the session or its folder is gone, the working copy has no id, or its route is not known.
func LaunchLikeOf(name string) (l LaunchLike, ok bool) {
	m, found := session.ReadMeta(name)
	if !found || m.Dir == "" || !modelKind(m.Kind) {
		return LaunchLike{}, false
	}
	l = LaunchLike{From: name, Dir: m.Dir, WorkingCopyID: gitx.WorkingCopyID(m.Dir), Subdir: m.Subdir, Kind: NormalizeKind(m.Kind),
		Model: m.Model, Effort: m.Effort, Driver: m.DriverKind(), Branch: gitx.GitCurrentBranch(m.Dir), SpendCapUSD: session.DefaultSpendCap(), Asks: !agents.SkipPermissions(m)}
	sel, told := m.Route.Normalize(), true
	if sel == nil {
		sel, told = defaultRouteFor(l.Kind)
	}
	if sel != nil {
		// Bound to the login behind it now, which the create then holds it to.
		ctx, cancel := context.WithTimeout(context.Background(), bindBudget)
		defer cancel()
		bound, ref := bindSelection(ctx, l.Kind, *sel, l.Model)
		if ref != nil {
			bound, told = *sel, false
		}
		l.Route, l.Connection, l.Picked = bound.Route, bound.Connection, true
		if a, known := RegisteredAgent(l.Kind); known {
			l.Account = launchOfSelection(a, bound).Binding // a subscription's connection names no login
		}
	} else if a, known := RegisteredAgent(l.Kind); known {
		if cr, resolves := a.(agents.CredentialResolver); resolves {
			m.Route, m.LaunchRoute, m.Mode = nil, nil, ""
			now, _ := withinBudget(l.Kind+" ResolveLaunch", func() routes.Launch { return cr.ResolveLaunch(m) })
			l.Route, l.Account = now.Route, now.Binding
		}
	}
	// The folder as it is now: a link inside the copy can lead out of it, or elsewhere since.
	root, err := filepath.EvalSymlinks(m.Dir)
	if err == nil {
		l.Folder, err = filepath.EvalSymlinks(filepath.Join(m.Dir, m.Subdir))
	}
	told = told && err == nil && (l.Folder == root || strings.HasPrefix(l.Folder, root+string(filepath.Separator)))
	return l, told && l.WorkingCopyID != "" && l.Route != "" && filepath.IsAbs(l.Dir)
}

// defaultRouteFor is what applyDefaultRoute makes of a create that names no route: the member's
// default under a restriction, nil when the kind chooses by itself. told is false where that default
// is refused, or where the create is only held to it.
func defaultRouteFor(kind string) (sel *routes.Selection, told bool) {
	p, restricted := restrictingPolicy()
	if !restricted {
		return nil, true
	}
	def := defaultRouteOf(kind)
	if def == nil {
		return nil, true
	}
	if !p.Allows(def.Route) || !slices.Contains(routesOf(kind), def.Route) || checkRouteStatic(kind, def) != nil {
		return nil, false
	}
	return def, true
}

// openOutcomes are the refusals after which there can be a session all the same: its process ran
// and could not be stopped, or an earlier create under the key was cut off.
var openOutcomes = []string{errCodeMetaWriteFailed, "create_outcome_unknown"}

// CreateLike starts the session l describes with prompt as its first instruction, which is the
// member's own, and follows the turn it starts (ThreadOf). id names the start and must be new.
// The answer is that of POST /sessions; a status of 0 leaves open whether there is a session.
func CreateLike(l LaunchLike, id, title, prompt string) (code int, body []byte) {
	m, _ := session.ReadMeta(l.From)
	req := CreateReq{Kind: l.Kind, Dir: l.Dir, Subdir: l.Subdir, subdirOwned: m.SubdirOwned && m.Subdir == l.Subdir, Model: l.Model,
		Effort: l.Effort, Driver: l.Driver, Mode: "normal", Title: title, InitialPrompt: prompt, IdempotencyKey: "assistant:" + id, followed: id, SpendCapUSD: &l.SpendCapUSD}
	if l.Picked {
		req.Route = &routes.Selection{Route: l.Route, Connection: l.Connection}
	}
	if AgentOf(l.Kind).Caps().PermissionChoice {
		skip := !l.Asks
		req.SkipPermissions = &skip
	}
	defer func() {
		if p := recover(); p != nil {
			log.Printf("assistant: a start panicked: %v", p)
			code, body = 0, nil
		}
	}()
	code, body = createChatTarget(req)
	var refused struct {
		Error struct{ Code string } `json:"error"`
	}
	if code >= 400 && json.Unmarshal(body, &refused) == nil && slices.Contains(openOutcomes, refused.Error.Code) {
		return 0, body
	}
	return code, body
}

// ThreadSight is what is known of a session started by CreateLike.
type ThreadSight struct {
	// Read is false when nothing can be said now.
	Read bool
	// Gone: there is no such session any more.
	Gone bool
	// Archived: it is on the shelf and can be restored.
	Archived bool
	Display  string
	// MovedTo is the session that took its place, with MovedAt as its CreatedAt.
	MovedTo, MovedAt string
	// Ended: the work of the first instruction has an outcome, or can no longer get one. A turn that
	// left a question open does not end it (status.FirstWork).
	Ended   bool
	Outcome string
	EndedAt string
}

// Outcomes of a thread's turn beside those of status.FirstTurn. "" is an end whose way is not
// recorded for the kind.
const (
	ThreadNotDelivered = "not-delivered" // the first instruction never went in
	ThreadUnseen       = "unseen"        // the end was not seen: stopped, moved or overtaken by another turn
)

// ThreadOf reads a session started by CreateLike. created is its CreatedAt, so that another session
// under the name is not taken for it.
func ThreadOf(name, created string) ThreadSight {
	m, state := session.ReadMetaState(name)
	switch {
	case state == session.MetaUnreadable:
		return ThreadSight{}
	case state == session.MetaAbsent || m.CreatedAt != created:
		return ThreadSight{Read: true, Gone: true}
	}
	s := ThreadSight{Read: true, Display: session.Display(m), Archived: m.Archived}
	if m.MovedTo != "" {
		if to, st := session.ReadMetaState(m.MovedTo); st == session.MetaOK {
			s.MovedTo, s.MovedAt = m.MovedTo, to.CreatedAt
		}
	}
	sid := session.UUID(m.Dir, m.Name)
	work := status.FirstWork(sid)
	if work.Unread {
		if id, known := openQuestion(m); known {
			status.SettleUnread(sid, work.Turn, id)
			work = status.FirstWork(sid)
		}
	}
	switch {
	case work.Ended && !work.Unseen:
		s.Ended, s.Outcome, s.EndedAt = true, work.Outcome, work.At
	case work.Asking && s.MovedTo == "":
	case m.InitialPromptState == session.InitialPromptFailed:
		s.Ended, s.Outcome = true, ThreadNotDelivered
	case m.InitialPromptState == session.InitialPromptUnknown || work.Unseen || s.MovedTo != "":
		s.Ended, s.Outcome = true, ThreadUnseen
	}
	return s
}

// CreatedLike reads the session out of CreateLike's answer.
func CreatedLike(body []byte) (name, created, display string, err error) {
	var made struct{ Name, CreatedAt, Display string }
	if err = json.Unmarshal(body, &made); err == nil && (made.Name == "" || made.CreatedAt == "") {
		err = fmt.Errorf("an answer without a session")
	}
	return made.Name, made.CreatedAt, made.Display, err
}

// loseQuestionWithPane ends the wait for a question of a Terminal session whose pane is gone. A
// Managed one comes back with its thread. tmux is asked again, because the list takes a failed probe
// for "nothing runs", and what is lost here stays lost.
//
// It reports false when tmux could not say.
func loseQuestionWithPane(m session.Meta) bool {
	sid := session.UUID(m.Dir, m.Name)
	if m.DriverKind() == session.DriverManaged {
		return true
	}
	work := status.FirstWork(sid) // before the look at tmux: a question put after it is not lost
	if !work.Asking {
		return true
	}
	live, err := tmuxx.LiveSessionNamesChecked()
	if err == nil && !live[m.Name] {
		status.LoseQuestion(sid, work.Question)
	}
	return err == nil
}
