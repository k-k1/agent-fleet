package sessionx

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/branchpr"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpc"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpreg"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/teamsx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/transcript"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/watch"
)

// The watch engine of ADR 0133 as the Agent runs it: one engine, its state on disk, the
// github and bitbucket sources, and a sink that injects notices into the owning session only
// when it is idle and ready on two looks in a row, as the pending peer spool does, and starts a
// stopped owner one at a time.

// watchInterval is the engine's tick. Reads are scheduled per subject by the source's hints; a
// tick only finds the ones that are due, so a short tick costs no requests.
var watchInterval = 5 * time.Second

// Waits for starting a stopped owner: how long a started one may take to become ready before the
// next may be started, and how far apart two starts of the same one are.
const (
	watchWakeWait  = 5 * time.Minute
	watchWakeRetry = 15 * time.Minute
)

var watchStateStore = fstore.JSON[watch.State](paths.AgentStateDir, "watch", ".json")

const watchStateKey = "state"

type watchDiskStore struct{}

func (watchDiskStore) Load() (watch.State, bool) { return watchStateStore.Read(watchStateKey) }
func (watchDiskStore) Save(s watch.State) error  { return watchStateStore.Write(watchStateKey, s) }

// LoadState reads the state once: found, absent (never written), or an error for one that is
// there and cannot be read (watch.StateLoader). An empty or undecodable file is
// watch.ErrStateDamaged, which lets the engine save over it; a failed read is not.
func (watchDiskStore) LoadState() (watch.State, bool, error) {
	st, found, err := watchStateStore.Load(watchStateKey)
	if errors.Is(err, fstore.ErrDamaged) {
		err = fmt.Errorf("%w: %w", watch.ErrStateDamaged, err)
	}
	return st, found, err
}

// Unreadable is true for a state that is there and cannot be read: an empty or cut-off file, one
// that does not decode, or one whose stat failed for any reason but absence. Only a state that
// was never written (not-exist) is a session that holds nothing (watch.StateUnreadable).
func (watchDiskStore) Unreadable() bool {
	fi, err := os.Stat(watchStateStore.Path(watchStateKey))
	if err != nil {
		return !errors.Is(err, os.ErrNotExist)
	}
	if fi.Size() == 0 {
		return true
	}
	_, ok := watchStateStore.Read(watchStateKey)
	return !ok
}

// Side effects, replaceable by tests.
var (
	watchAlive  = SessionAlive
	watchReady  = func(m session.Meta) bool { ready, _ := peerDeliveryReady(m); return ready }
	watchBusy   = managedBusy
	watchInject = injectWaiting
	watchArmed  = injectArmedNotice
	watchStart  = startSessionInProcess
)

var (
	watchEngineOnce sync.Once
	watchEngineInst *watch.Engine
)

// watchEngine is the Agent's engine, built on first use.
func watchEngine() *watch.Engine {
	watchEngineOnce.Do(func() {
		gh := watch.NewGitHub(githubToken, func(rejected string) (string, error) {
			return gitx.RenewRejectedGitHubToken(context.Background(), rejected)
		})
		gh.Threads = watchThreads
		bb := &watch.Bitbucket{Read: watchBitbucketPR}
		gl := watch.NewForge(gitx.ForgeGitLab, watchForgeSite, watchForgePR(gitx.ForgeGitLab))
		gt := watch.NewForge(gitx.ForgeGitea, watchForgeSite, watchForgePR(gitx.ForgeGitea))
		watchEngineInst = watch.New(watchDiskStore{}, newWatchSink(), gh, bb, gl, gt, &watch.Time{}, watch.NewGitHubActions(gh),
			watch.NewGitHubReleases(gh), watch.NewGitHubTags(gh), watch.NewGitHubIssues(gh),
			watch.NewGitHubDiscussions(gh), watch.NewGitHubDiscussion(gh), watch.NewStatus(), &watch.Jira{Get: watchJiraGet},
			watch.NewBitbucketPipelines(bitbucketAuth, renewBitbucketAuth), &watch.FleetSource{Fleet: watchFleet{}}, watchTeams)
		watchTeams.Poke = func(s watch.SubjectID) { watchEngineInst.Poke(teamsx.WatchKind, s) }
		watchEngineInst.SetWaker(cpWaker{})
		watchEngineInst.Barred = watchBarred
		watchEngineInst.OnRead = watchReads().observe
		watchEngineInst.Dynamic = watchMCPSources().Lookup
	})
	return watchEngineInst
}

// watchTeams is the source for mentions in a Microsoft Teams channel (ADR 0155).
var watchTeams = teamsx.NewMentionWatch()

// replyWatches gives teamsx the watches whose replies a member can allow.
type replyWatches struct{}

func (replyWatches) Find(owner, id string) (watch.Subscription, bool) {
	return watchEngine().Find(owner, id)
}
func (replyWatches) SetReplies(owner, id string, until time.Time) bool {
	return watchEngine().SetReplies(owner, id, until)
}
func (replyWatches) Replying() []watch.Subscription { return watchEngine().Replying() }
func (replyWatches) TellsTurns(name string) bool {
	m, ok := session.ReadMeta(name)
	return ok && tellsTurns(m)
}

func init() { teamsx.Watches = replyWatches{} }

// HandleTeamsNews (POST /teams/channel-news) takes what Microsoft reported on a watched channel.
func HandleTeamsNews(w http.ResponseWriter, r *http.Request) {
	watchEngine() // so that the source can poke it
	watchTeams.HandleNews(w, r)
}

// syncTeams keeps the watched Teams channels registered and subscribed.
func syncTeams(ctx context.Context) {
	var subjects []watch.SubjectID
	for _, s := range watchEngine().Subjects() {
		if s.Source == teamsx.WatchKind {
			subjects = append(subjects, s.Subject)
		}
	}
	watchTeams.Sync(ctx, subjects)
	teamsx.SyncReplies(ctx)
}

var (
	watchMCPOnce sync.Once
	watchMCPInst *watch.MCPSources
)

// watchMCPSources are the member's MCP servers that act as watch sources (ADR 0133 §8). They
// run only while the tenant switch is on, and their stdio children get a narrowed environment.
func watchMCPSources() *watch.MCPSources {
	watchMCPOnce.Do(func() {
		mgr := mcpc.NewManager(context.Background())
		mgr.Narrow = true
		watchMCPInst = &watch.MCPSources{
			Allowed: mcpreg.WatchSourcesAllowed,
			Defs:    mcpreg.WatchDefs,
			KindOf: func(name string) string {
				m, ok := session.ReadMeta(name)
				if !ok {
					return ""
				}
				return NormalizeKind(m.Kind)
			},
			Conn: mgr,
		}
	})
	return watchMCPInst
}

// StartWatchEngine runs the engine for the life of the agent.
func StartWatchEngine() {
	go func() {
		time.Sleep(40 * time.Second) // after tmux and the drivers are up
		for {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			watchEngine().Tick(ctx)
			watchSubjectRegistrar().sync(ctx, time.Now())
			cancel()
			time.Sleep(watchInterval)
		}
	}()
	// By itself: it waits for Microsoft, which must not hold up the other watches.
	go func() {
		time.Sleep(40 * time.Second)
		for {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			syncTeams(ctx)
			cancel()
			time.Sleep(watchInterval)
		}
	}()
}

// watchThreads reads a PR's unresolved review threads through the session list's PR cache: the
// answer refreshes the row's entry too, so the list does not ask GitHub for the same PR again
// (ADR 0133 rule 6.2).
func watchThreads(ctx context.Context, repo string, number int) (int, error) {
	k := branchpr.Key{Repo: repo, Number: number}
	got, err := sessionPRs.FetchSince(ctx, []branchpr.Key{k}, watch.PokedSince(ctx))
	switch {
	case branchpr.ErrNotConnected(err):
		return 0, &watch.ErrRefused{Reason: "GitHub is not connected (Settings > Connections)"}
	case err != nil:
		return 0, err
	}
	pr, ok := got[k]
	if !ok {
		return 0, errors.New("GitHub did not answer for the PR's review threads")
	}
	if pr == nil {
		// Not "no threads": GitHub could not show the PR, which must not reset the count.
		return 0, errors.New("GitHub did not return the PR for its review threads")
	}
	return pr.UnresolvedThreads, nil
}

// watchBitbucketPR reads one Bitbucket PR through the session list's Bitbucket cache, so a watch
// and the list's rows share one answer and one budget.
func watchBitbucketPR(ctx context.Context, repo string, number int) (*branchpr.PR, error) {
	k := branchpr.Key{Repo: repo, Number: number}
	// A read a poke brought forward must not use an entry cached before the delivery.
	return sessionBBPRs.FetchOne(ctx, k, watch.PokedSince(ctx))
}

// watchForgePR reads one MR / PR of a forge connected as kind through that host's cache of the
// session rows (session_forge_prs.go), so a watch and the rows share one answer and one budget.
// The cache belongs to the connection's present state: a watch read never revives one made for a
// connection since saved again or removed, and an answer read while the connection changed is
// not used.
func watchForgePR(kind string) func(ctx context.Context, host, baseID, repo string, number int) (*branchpr.PR, error) {
	return func(ctx context.Context, host, baseID, repo string, number int) (*branchpr.PR, error) {
		k, fp, base, err := gitx.ForgeIdentity(host)
		switch {
		case err != nil:
			return nil, err
		case k != kind:
			return nil, watch.ErrForgeNotConnected
		case !watch.SameForgeBase(host, base, baseID):
			return nil, watch.ErrForgeMoved
		}
		c := forgePRCache(host, fp)
		if c == nil {
			return nil, errForgeReadChanged
		}
		key := branchpr.Key{Repo: repo, Number: number}
		// A read a poke brought forward must not use an entry cached before the delivery.
		got, err := c.FetchSince(ctx, []branchpr.Key{key}, watch.PokedSince(ctx))
		if err != nil {
			return nil, err
		}
		// The connection may have been saved again or removed while the call was out: its
		// answer belongs to a credential and base no longer the host's.
		if _, now, _, err := gitx.ForgeIdentity(host); err != nil || now != fp {
			return nil, errForgeReadChanged
		}
		pr, ok := got[key]
		if !ok {
			return nil, errors.New("the forge did not answer for it this time")
		}
		return pr, nil
	}
}

var errForgeReadChanged = errors.New("the forge connection changed while it was read; it is asked again next time")

// watchForgeDefaultRepo is the defaultRepo of dir's origin for a watch source of kind: its path
// and the base URL it is relative to, matched in one lookup ("" when the origin is elsewhere or
// unreadable). err is a store that cannot be read just now.
func watchForgeDefaultRepo(dir, kind string) (string, error) {
	if dir == "" {
		return "", nil
	}
	origin, ok := gitx.GitOriginURL(dir)
	if !ok {
		return "", nil
	}
	k, host, repo, base, err := gitx.ForgeOriginSite(origin)
	if err != nil || k != kind {
		return "", err
	}
	return watch.ForgeDefaultRepo(host, repo, base), nil
}

// watchForgeSite is the kind and base URL of the forge connected at host, for the watch sources.
func watchForgeSite(host string) (kind, base string, err error) {
	kind, _, base, err = gitx.ForgeIdentity(host)
	return kind, base, err
}

// watchSink delivers into the owning session.
type watchSink struct {
	mu        sync.Mutex
	readyOnce map[string]bool // owners that looked ready on the previous look
	waking    string
	wakingAt  time.Time
	wokeAt    map[string]time.Time
}

func newWatchSink() *watchSink {
	return &watchSink{readyOnce: map[string]bool{}, wokeAt: map[string]time.Time{}}
}

func (s *watchSink) OwnerExists(owner string) bool {
	m, ok := session.ReadMeta(owner)
	return ok && !m.Archived
}

// Unreachable reports, without starting anything, an owner Ready would answer Unreachable for:
// its built-ins fall back to the member even while its watches wait. An owner whose meta is gone
// or cannot be read is not one: Ready answers Gone for it, and a built-in of a gone owner goes to
// nobody until its feature retires it.
func (s *watchSink) Unreachable(name string) bool {
	m, ok := session.ReadMeta(name)
	return ok && (m.Archived || !peerTargetAllowed(NormalizeKind(m.Kind)) || isRetired(m))
}

func (s *watchSink) Ready(name string, now time.Time) watch.Readiness {
	s.mu.Lock()
	r, start := s.readyLocked(name, now)
	s.mu.Unlock()
	if start != "" {
		// Outside s.mu: the start handler takes the retire gate, and a retire holds that gate
		// while it ends the owner's subscriptions, which reaches Forget and s.mu.
		s.startOwner(start)
	}
	return r
}

// readyLocked is Ready under s.mu; start names an owner to start once the lock is released.
func (s *watchSink) readyLocked(name string, now time.Time) (r watch.Readiness, start string) {
	m, ok := session.ReadMeta(name)
	if !ok {
		s.forgetLocked(name)
		return watch.Gone, ""
	}
	if m.Archived || !peerTargetAllowed(NormalizeKind(m.Kind)) {
		// A watch a session made ends with that session; one that cannot take a prompt could
		// not have called watch. A built-in falls back to the member.
		s.forgetLocked(name)
		return watch.Unreachable, ""
	}
	if isRetired(m) {
		// Retired (ADR 0137 §6): nothing here starts it. Its session watches end with it; a
		// built-in falls back to the member, as for an archived owner.
		s.forgetLocked(name)
		return watch.Unreachable, ""
	}
	if watchHeldBack(m) {
		s.forgetLocked(name)
		return watch.Wait, ""
	}
	if !watchAlive(m) {
		if s.wakeDue(m, now) {
			start = m.Name
		}
		delete(s.readyOnce, name)
		return watch.Wait, start
	}
	// A live stop-after-turn arm: injectSessionPrompt refuses a notice until the session has
	// stopped (a stopped owner is started for the notice above) or the arm is released. Waiting
	// here keeps the engine from claiming and releasing the event on every tick meanwhile.
	if _, armed := session.StopArmedAt(m, now); armed ||
		m.InitialPromptState == session.InitialPromptPending || watchBusy(m) || !watchReady(m) {
		delete(s.readyOnce, name)
		return watch.Wait, ""
	}
	if s.waking == name {
		s.waking = ""
	}
	if !s.readyOnce[name] {
		s.readyOnce[name] = true
		return watch.Wait, "" // the second look, a tick from now, sends it
	}
	// The last look before the engine claims the event: a turn may have started since.
	if fresh, ok := session.ReadMeta(name); !ok || fresh.Archived || !watchReady(fresh) {
		delete(s.readyOnce, name)
		return watch.Wait, ""
	}
	delete(s.readyOnce, name) // its turn starts with this notice; the next one waits for two looks
	return watch.Ready, ""
}

func (s *watchSink) Inject(sub watch.Subscription, evs []watch.Event) error {
	if len(evs) == 0 {
		return nil
	}
	name := sub.Owner
	// A notice claimed before the retire and delivered after it: injecting into a stopped
	// Managed session resumes it.
	if m, ok := session.ReadMeta(name); ok && isRetired(m) {
		return errors.New("session " + name + " is retired")
	}
	var text string
	var said *transcript.Notice
	if sub.Builtin != "" {
		render, ok := builtinNoticeText[sub.Builtin]
		if !ok {
			return errors.New("no notice wording for built-in " + sub.Builtin)
		}
		text, said = render(sub, evs)
	} else {
		parts := make([]string, 0, len(evs))
		said = &transcript.Notice{Kind: transcript.NoticeWatch}
		if sub.Requester != "" {
			said.Sessions = []string{sub.Requester}
		}
		for _, ev := range evs {
			parts = append(parts, watch.Notice(sub, ev))
			said.Events = append(said.Events, watch.Card(sub, ev))
		}
		text = strings.Join(parts, "\n\n")
	}
	recordNotice(name, text, said)
	since := evs[0].WaitsSince() // the pause can have come and gone since Ready
	for _, ev := range evs[1:] {
		if at := ev.WaitsSince(); at.Before(since) {
			since = at
		}
	}
	inject := func() error { return watchInject(name, text, agents.Origin{Kind: agents.OriginNotice}, since) }
	if m, ok := session.ReadMeta(name); ok && sub.Builtin == "" {
		if arm := teamsx.NoticeOf(name, session.UUID(m.Dir, name), sub, evs); arm != nil {
			inject = func() error { return watchArmed(name, text, arm, since) }
		}
	}
	if err := inject(); err != nil {
		return err
	}
	recordFleetGraphInstruct(name, TurnSourceNotice, "", "", text)
	log.Printf("watch: told %s about %s (%s)", name, evs[0].Subject, watchTypes(evs))
	return nil
}

// Notify puts a built-in's events into the member's notification outbox. Each purpose words its
// own notifications under once keys of its own, so a repeat after a released claim is harmless.
func (s *watchSink) Notify(sub watch.Subscription, evs []watch.Event) error {
	send, ok := builtinMemberNotice[sub.Builtin]
	if !ok {
		return errors.New("no member notification for built-in " + sub.Builtin)
	}
	return send(sub, evs)
}

// The wording of each built-in purpose: into the owner session (the text for the model, and what
// it says as data for the mirror), and for the member. Filled from
// init functions only and read-only afterwards, so the sink reads them without a lock.
var (
	builtinNoticeText   = map[string]func(watch.Subscription, []watch.Event) (string, *transcript.Notice){}
	builtinMemberNotice = map[string]func(watch.Subscription, []watch.Event) error{}
)

func watchTypes(evs []watch.Event) string {
	t := make([]string, 0, len(evs))
	for _, ev := range evs {
		t = append(t, ev.Type)
	}
	return strings.Join(t, ", ")
}

func (s *watchSink) Forget(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.forgetLocked(name)
}

// forgetLocked drops an owner's looks and, when it was the one being started, frees the start
// slot so the next stopped owner does not wait out watchWakeWait for nothing.
func (s *watchSink) forgetLocked(name string) {
	delete(s.readyOnce, name)
	delete(s.wokeAt, name)
	if s.waking == name {
		s.waking = ""
	}
}

// wakeDue decides whether to start a stopped owner now: one start at a time across the Agent,
// never the same owner twice within watchWakeRetry. It only books the decision; startOwner starts.
func (s *watchSink) wakeDue(m session.Meta, now time.Time) bool {
	if s.waking != "" && s.waking != m.Name && now.Sub(s.wakingAt) < watchWakeWait {
		return false
	}
	if at, ok := s.wokeAt[m.Name]; ok && now.Sub(at) < watchWakeRetry {
		return false
	}
	s.waking, s.wakingAt = m.Name, now
	s.wokeAt[m.Name] = now
	for n, at := range s.wokeAt {
		if now.Sub(at) >= watchWakeRetry {
			delete(s.wokeAt, n)
		}
	}
	return true
}

// startOwner starts a stopped owner, without s.mu held.
func (s *watchSink) startOwner(name string) {
	if err := watchStart(name); err != nil {
		log.Printf("watch: could not start %s to deliver a watch event: %v", name, err)
		s.mu.Lock()
		if s.waking == name {
			s.waking = ""
		}
		s.mu.Unlock()
		return
	}
	log.Printf("watch: started %s to deliver a watch event", name)
}

// watchReq is POST /sessions/{name}/watches.
type watchReq struct {
	Source         string   `json:"source"`
	Notify         string   `json:"notify"`
	Ref            string   `json:"ref"`
	Types          []string `json:"types"`
	Until          string   `json:"until"`
	ExpiresInHours int      `json:"expires_in_hours"`
	Wake           bool     `json:"wake"`
}

// HandleWatchCreate (POST /sessions/{name}/watches) subscribes the session to a subject. Like
// every /sessions/{name}/ route, it trusts the Agent token's holder to name itself; the MCP
// tools always pass the calling session's own name.
func HandleWatchCreate(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	m, ok := watchOwner(w, name)
	if !ok {
		return
	}
	var req watchReq
	if !httpx.DecodeJSON(w, r, &req) {
		return
	}
	src := strings.ToLower(strings.TrimSpace(req.Source))
	if src == "" {
		src = "github"
	}
	// A workflow run is its own source (github_actions); a caller who left the source at its
	// github default and passed an Actions reference means that one. A pull request reference
	// never matches, so it is not rerouted.
	repoProvider := src
	if src == "github" && watch.LooksLikeActionsRef(req.Ref) {
		src = watch.ActionsKind
	}
	// New releases and new tags are their own sources as well, so a releases watch cannot be
	// asked for a tag type. No other reference has this shape.
	if src == "github" {
		if k := watch.ReleasesKindOf(req.Ref); k != "" {
			src = k
		}
	}
	// An issue is its own source too: an issue URL names it, and the pull request shapes
	// (owner/repo#N, #N) name it when the watch asks for issue types.
	if src == "github" {
		if k := watch.IssuesKindFor(req.Ref, req.Types); k != "" {
			src = k
		}
	}
	// So are discussions, by their own forms or by a discussion type.
	if src == "github" {
		if k := watch.DiscussionsKindFor(req.Ref, req.Types); k != "" {
			src = k
		}
	}
	// A Jira key never names a pull request: a watch left at the github default that asks for
	// Jira types means the Jira source.
	if src == "github" {
		if k := watch.JiraKindFor(req.Types); k != "" {
			src = k
		}
	}
	if src == "github" {
		if k := teamsx.WatchKindFor(req.Ref, req.Types); k != "" {
			src = k
		}
	}
	// A Bitbucket Pipelines run is likewise its own source. A bitbucket.org pipelines URL names
	// it whatever the caller left the source at; the bare forms (w/r:run/<n>, w/r:pipelines) are
	// the Actions shapes, so they mean Pipelines only with source bitbucket.
	if (src == "github" || src == "bitbucket") && watch.LooksLikePipelinesRef(req.Ref) ||
		src == "bitbucket" && watch.LooksLikePipelinesShortRef(req.Ref) {
		src = watch.PipelinesKind
	}
	// Forgejo speaks Gitea's API and is connected as gitea. A MR / PR page of a connected forge
	// names its source whatever the caller left the source at, as a Pipelines URL does.
	if src == "forgejo" {
		src = gitx.ForgeGitea
	}
	if src == "github" || src == "bitbucket" {
		k, err := watch.ForgePRURLKind(req.Ref, watchForgeSite)
		if err != nil {
			httpx.WriteErr(w, http.StatusBadGateway, "source_failed", "the forge connections cannot be read just now: "+err.Error())
			return
		}
		if k != "" {
			src = k
		}
	}
	defaultRepo := ""
	switch src {
	case gitx.ForgeGitLab, gitx.ForgeGitea:
		repoProvider = ""
		d, err := watchForgeDefaultRepo(m.Dir, src)
		if err != nil {
			httpx.WriteErr(w, http.StatusBadGateway, "source_failed", "the forge connections cannot be read just now: "+err.Error())
			return
		}
		defaultRepo = d
	case watch.ActionsKind, watch.ReleasesKind, watch.TagsKind, watch.IssuesKind, watch.DiscussionsKind, watch.DiscussionKind:
		repoProvider = "github"
	case watch.PipelinesKind:
		repoProvider = "bitbucket"
	}
	// Checked before the multiplication: a huge value would overflow time.Duration into a short,
	// accepted lifetime.
	if req.ExpiresInHours < 0 || req.ExpiresInHours > int(watch.MaxLifetime/time.Hour) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_expiry", "expires_in_hours must be between 1 and 720")
		return
	}
	owner, requester := name, ""
	switch strings.TrimSpace(req.Notify) {
	case "", "self":
	case "parent":
		// The parent is the session that started this one; a handoff's predecessor is not.
		p := stalledTreeParent(m)
		if p == "" {
			httpx.WriteErr(w, http.StatusBadRequest, "no_parent", "notify parent needs a session started by another session")
			return
		}
		if pm, ok := session.ReadMeta(p); !ok || pm.Archived {
			httpx.WriteErr(w, http.StatusBadRequest, "no_parent", "the parent session "+p+" is gone")
			return
		}
		owner, requester = p, name
	default:
		httpx.WriteErr(w, http.StatusBadRequest, "bad_notify", "notify must be self or parent")
		return
	}
	if repoProvider != "" {
		defaultRepo = linkRepoOf(m.Dir, repoProvider)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	sub, err := watchEngine().Subscribe(ctx, watch.Request{
		Owner: owner, Requester: requester, Source: src, Ref: strings.TrimSpace(req.Ref), DefaultRepo: defaultRepo,
		Types: req.Types, Until: strings.TrimSpace(req.Until), Lifetime: time.Duration(req.ExpiresInHours) * time.Hour,
		Wake: req.Wake,
	})
	if err != nil {
		var ref *watch.ErrRefused
		if errors.As(err, &ref) {
			httpx.WriteErr(w, http.StatusBadRequest, "refused", ref.Reason)
			return
		}
		if errors.Is(err, watch.ErrStateUnreadable) {
			httpx.WriteErr(w, http.StatusServiceUnavailable, "state_unreadable", err.Error())
			return
		}
		httpx.WriteErr(w, http.StatusBadGateway, "source_failed", err.Error())
		return
	}
	httpx.WriteJSON(w, http.StatusOK, watchCreateResp{Watch: sub})
}

// HandleWatchList (GET /sessions/{name}/watches) lists the session's watches.
func HandleWatchList(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if _, ok := watchOwner(w, name); !ok {
		return
	}
	httpx.WriteJSON(w, http.StatusOK, watchListResp{Watches: watchEngine().List(name)})
}

// HandleWatchDelete (DELETE /sessions/{name}/watches/{id}) ends one of the session's watches.
func HandleWatchDelete(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if _, ok := watchOwner(w, name); !ok {
		return
	}
	id := r.PathValue("id")
	ended, err := watchEngine().Unsubscribe(name, id)
	if errors.Is(err, watch.ErrStateUnreadable) {
		// Retryable: the watch may exist in the state that cannot be read yet.
		httpx.WriteErr(w, http.StatusServiceUnavailable, "state_unreadable", err.Error())
		return
	}
	if !ended {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "this session has no watch "+id)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, watchDeleteResp{Ended: id})
}

// watchCreateResp is POST /sessions/{name}/watches's answer.
type watchCreateResp struct {
	Watch watch.Subscription `json:"watch"`
}

// watchListResp is GET /sessions/{name}/watches's answer.
type watchListResp struct {
	Watches []watch.Listed `json:"watches"`
}

// watchDeleteResp is DELETE /sessions/{name}/watches/{id}'s answer.
type watchDeleteResp struct {
	Ended string `json:"ended"`
}

func watchOwner(w http.ResponseWriter, name string) (session.Meta, bool) {
	if !session.ValidName(name) {
		httpx.WriteErr(w, http.StatusBadRequest, "bad_name", "invalid session name")
		return session.Meta{}, false
	}
	m, ok := session.ReadMeta(name)
	if !ok || m.Archived {
		httpx.WriteErr(w, http.StatusNotFound, "not_found", "no such session: "+name)
		return session.Meta{}, false
	}
	return m, true
}
