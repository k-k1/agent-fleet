package sessionx

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/workspace/agent/internal/agents"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/chatx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/forgehost"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/gitx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/httpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/mcpx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/paths"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/projectx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/routes"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/session"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/spacex"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/status"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/teamsx"
	"github.com/k-k1/agent-fleet/workspace/agent/internal/uiprefs"
)

// createRun is one create as it passes through createSession's stages, in order. Each stage
// either moves the create on or writes its refusal and returns false; the caller then returns
// at once. The order is the contract (session_create_stages_test.go pins it), not the layout.
type createRun struct {
	// w is the response writer. Once claim owns an idempotency key it is the outcome writer, so
	// every answer after the claim carries the outcome headers.
	w   http.ResponseWriter
	r   *http.Request
	req *CreateReq

	// draftStarted records the session under the Assistant's draft the create names.
	draftStarted func(session, created string)
	// spawnParent names the session that raised this create (ADR 0073), "" for every other route.
	spawnParent string
	// spawnTask: that session gave a first task.
	spawnTask bool
	// initialRaised is the raise of this create's pending initial prompt, 0 without one.
	initialRaised initialRaise
	// endAdmission lets a pause of the project be recorded again (publish), nil before that.
	endAdmission func()
	// createdWorktree is the worktree this create ran `git worktree add` for ("" when it reused
	// one or made none); identify records the session's name on it once the name exists.
	createdWorktree string
	// created is what undoWorktree may take back of it.
	created gitx.NewWorktree
	// idemKey is the idempotency key this create owns ("" when nothing is de-duplicated), and
	// committed says its answer has been recorded under it.
	idemKey   string
	committed bool
	// outcome is the writer that saw the answer under idemKey, and asked the recipe the request
	// named: settleClaim keeps both with a refused durable key.
	outcome *createOutcomeWriter
	asked   refusedCreate

	// slot is this create's claim on one of the parent's child slots. Empty for every route
	// that is not a spawn, and then every method is a plain meta write.
	slot *spawnSlot
	// place is the new session's claim under the member's session limit (claimSessionPlace).
	place *quotaClaim
	// title is the cleaned request title, and driver the validated driver ("" = tui).
	title  string
	driver string
	// judgedLaunch is the launch the credential policy resolved and judged (checkRoute), nil when
	// it resolved none; armMeta records it rather than resolving again.
	judgedLaunch *routes.Launch
	// launchCheck is the record's own check (confirmLaunchRecord), asked once the session started.
	launchCheck agents.LaunchCheck
	// deferredDefault is set by checkRoute when the policy's judgement waits for the working
	// directory (judgeDeferredDefault).
	deferredDefault bool
	// fromDefault: req.Route is the member's default route (applyDefaultRoute), not one the
	// request named, so a refusal of it is route_required.
	fromDefault bool
	// queueNamed: the branch in req.NewBranch was named from a queue delivery's work item, not
	// by the sender. A clash it meets later falls back to the throwaway branch instead of
	// failing the delivery.
	queueNamed bool
	// queueRepo is a queue's create that names its repository by dir (queueDirIsRepository).
	queueRepo bool
	// queueDir is the directory queueDirIsRepository checked last, held until the launch is over
	// (boundDir). createSession defers its release.
	queueDir *boundDir
	// defaultFixed is the member's default route when it is one the kind resolves by itself (a
	// fixed route): the create stays empty and checkRoute requires the judged launch to be on it,
	// and on its saved connection when it names one.
	defaultFixed *routes.Selection
	// subdir is the cleaned subdir, checked to exist beneath the resolved working copy.
	subdir string
	// releaseSpace ends this create's reservation of the space it starts in (reserveSpaceLaunch),
	// nil when it holds none. createSession defers it, so it outlasts the meta's publication.
	releaseSpace func()
	// childCopy says this spawn was let into the working copy of a child the parent started.
	childCopy bool
	// childBlock is the project's text for a child that joins its coordinator's project (joinProject).
	childBlock string
	// repositorySession marks a child the coordinator started into its project (Meta.RepositorySessionOf).
	repositorySession bool
	// fromRepository: the caller was a repository session when this create was judged. It has to be
	// one still just before the launch.
	fromRepository bool
	// sharedSiblings are the parent's other children in the working copy this spawn was let into
	// (spawnChildWorkingCopy); each is told once the child exists (queueSharedCopyNotice).
	sharedSiblings []sharedSibling
	// copyLaunchRefusal is what the launch asks again as it reserves the folder
	// (spawnCopyLaunchRefusal, spawnNewWorktreeRefusal); nil when this create is no spawn. launches
	// is the watch it reads, open until that question is answered or the create gives up.
	copyLaunchRefusal func() *SpawnRefusal
	launches          *gitx.LaunchWatch

	// Stage 7's answers: who the session is.
	name                              string
	kind                              string
	label                             string
	ssm                               *session.SSMMeta
	studio                            string
	origin, originConv, originSession string
}

// validateKind is stage 1. It runs first of all, ahead of the idempotency claim: a refused kind
// must leave no ledger entry, and every guard below goes through NormalizeKind, which would turn
// it into claude.
func (c *createRun) validateKind() bool {
	if err := ValidateCreateKind(c.req.Kind); err != nil {
		httpx.WriteErr(c.w, http.StatusBadRequest, "bad_kind", err.Error())
		return false
	}
	return true
}

// validateProject refuses a project named on any other route than the signed launch: a session
// could otherwise put itself, or a child, into one.
func (c *createRun) validateProject() bool {
	if (c.req.ProjectID != "" || c.req.Coordinator) && c.req.projectID == "" {
		httpx.WriteErr(c.w, http.StatusForbidden, "project_launch_only", "a session joins a project only through a launch by the member")
		return false
	}
	return true
}

// claim is stage 2, the idempotency guard (session_idempotency.go): collapse a retried or
// concurrent create onto the first one so a client that timed out mid-launch can't spawn a
// duplicate. A duplicate is answered here from the ledger. When claim returns true and owns a
// key, the caller defers settleClaim.
func (c *createRun) claim() bool {
	// A create from /mcp: the first prompt gets the same envelope a send_to_session does.
	// Applied before the idempotency key is derived, like the spawn envelope below.
	if c.req.mcp != nil && strings.TrimSpace(c.req.InitialPrompt) != "" {
		c.req.InitialPrompt = mcpEnvelope(*c.req.mcp, c.req.InitialPrompt)
	}
	// A create raised by another SESSION (ADR 0073) carries the parent's name, and the whole
	// spawn regime hangs off it. Resolved here; the refusals run further down.
	if origin, _, parent := CreateOrigin(c.req); origin == session.OriginSession {
		c.spawnParent = parent
		c.spawnTask = strings.TrimSpace(c.req.InitialPrompt) != ""
		// The child has to be able to tell this instruction from one its user typed
		// (ADR 0073 decision 14). Applied before the idempotency key is derived, so the key
		// covers what is actually delivered, and here rather than in the calling tool so it
		// cannot be omitted or forged.
		c.req.InitialPrompt = SpawnEnvelope(parent, c.req.InitialPrompt)
	}
	idemKey := createIdempotencyKey(c.req)
	if idemKey == "" {
		return true
	}
	durable := c.req.IdempotencyDurable && strings.TrimSpace(c.req.IdempotencyKey) != ""
	if prev, dup := createLedger.begin(idemKey, durable); dup {
		writeLedgerAnswer(c.w, idemKey, prev)
		return false
	}
	c.idemKey = idemKey
	// This request owns the key, so its answer is the outcome under it: say so in headers
	// a proxy in between would not write (createOutcomeWriter).
	// Only a queue's delivery is asked about its refusal (the Control Plane's reconcileSending).
	c.outcome = &createOutcomeWriter{ResponseWriter: c.w, key: idemKey, keep: durable && c.req.QueueDelivery != nil}
	c.w = c.outcome
	// Read here: the later stages write the resolved model and the default route into the request.
	c.asked = recipeOfCreate(c.req)
	return true
}

// writeLedgerAnswer answers a create whose key the ledger already holds.
func writeLedgerAnswer(w http.ResponseWriter, idemKey string, prev createLedgerEntry) {
	switch prev.state {
	case createDone:
		// The identical create already succeeded — replay that session verbatim.
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(createKeyHeader, idemKey)
		w.Header().Set(createOutcomeHeader, "created")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(prev.body)
	case createAbandoned:
		// The caller gave this key up (abandon) and may have started over.
		httpx.WriteErr(w, http.StatusConflict, "create_abandoned", "this create was abandoned by its caller")
	case createRefused:
		// A refused durable key stays refused, so this answer is as true as the first.
		w.Header().Set(createKeyHeader, idemKey)
		w.Header().Set(createOutcomeHeader, "refused")
		httpx.WriteErr(w, http.StatusConflict, "create_refused", "a create under this key was refused; start over under a new key")
	case createUnknown:
		httpx.WriteErr(w, http.StatusServiceUnavailable, "create_outcome_unknown", "the outcome of an earlier create under this key is unknown")
	default:
		// The first create is still launching (the timed-out client's retry, or a
		// genuine double-fire). Refuse with a distinct code the MCP tool reconciles
		// into the eventual session rather than surfacing as a retryable failure.
		httpx.WriteErr(w, http.StatusConflict, "create_in_progress",
			"同じ内容のセッションを作成中です。完了までお待ちください")
	}
}

// settleClaim clears the key this create owns on any exit that did not commit, so a real
// failure doesn't wedge the key (a completed entry is kept for replay by ledger.fail).
func (c *createRun) settleClaim() {
	if c.idemKey != "" && !c.committed {
		createLedger.fail(c.idemKey, c.asked.answered(c.outcome.status, c.outcome.refusal.Bytes()))
	}
}

// writeCreated finalizes a successful launch: cache the session for idempotent replay, mark the
// key committed (so settleClaim won't clear it), then write the response.
func (c *createRun) writeCreated(m session.Meta) {
	if c.draftStarted != nil {
		c.draftStarted(m.Name, m.CreatedAt)
	}
	body := wireSession(m, true)
	if c.idemKey != "" {
		if b, err := json.Marshal(body); err == nil {
			createLedger.complete(c.idemKey, b)
			c.committed = true
		}
	}
	httpx.WriteJSON(c.w, http.StatusCreated, body)
}

// under lists the projects of the sessions the new one comes from.
func (c *createRun) under() []string {
	if c.spawnParent == "" {
		return c.req.underProjects
	}
	parent, ok := session.ReadMeta(c.spawnParent)
	if !ok {
		return nil
	}
	return projectsOver(parent)
}

// refuseStart is stage 3: the refusals that answer from state that changes, so they run after
// the claim and before any side effect.
func (c *createRun) refuseStart() bool {
	return c.refuseSpawnStart() && c.claimPlace()
}

// claimPlace takes the new session's place under the member's limit. A schedule's own new
// session is not judged, as the Control Plane does not judge it either.
func (c *createRun) claimPlace() bool {
	origin, _, _ := CreateOrigin(c.req)
	claim, ref := claimSessionPlace(NormalizeKind(c.req.Kind), "", origin != session.OriginSchedule)
	if ref != nil {
		c.slot.release() // the caller defers it only once refuseStart has passed
		httpx.WriteErr(c.w, ref.Status, ref.Code, ref.Message)
		return false
	}
	c.place = claim
	return true
}

func (c *createRun) refuseSpawnStart() bool {
	c.slot = &spawnSlot{}
	// Before a working copy is made. The launch asks again (reserveLaunch).
	joins := session.Meta{ProjectID: c.req.ProjectID, UnderProjects: c.under()}
	if ref := pauseRefusal(joins); ref != nil {
		httpx.WriteErr(c.w, ref.Status, ref.Code, ref.Message)
		return false
	}
	// A kind whose CLI failed to install at start and is still absent cannot launch: say why
	// (typically a full home) instead of the generic launch failure further down. After the
	// idempotency claim, like the spawn refusals below and for the same reason: the answer
	// depends on state that changes, so a retry of a create that already succeeded must replay
	// its session (the ledger answered in claim), and a durable key must end as refused through
	// the outcome writer and settleClaim.
	if ref := startRefusal(c.req.Kind); ref != nil {
		httpx.WriteErr(c.w, ref.Status, ref.Code, ref.Message)
		return false
	}
	// The spawn refusals (ADR 0073) run AFTER the idempotency claim and before any side effect
	// (clone / worktree), so a refused spawn leaves nothing behind.
	//
	// After the claim, because they must not answer a RETRY. A client whose create timed out
	// re-sends the same request, and by then the first child exists: run the budget first and
	// the retry is refused as "you already have three" instead of being replayed the session it
	// actually created. The same for a create still in flight — the ledger answers that with
	// create_in_progress, which the calling tool reconciles into the eventual session.
	//
	// The working-copy check is not here: it needs the RESOLVED dir (stage 6), not the raw one.
	if c.spawnParent == "" {
		return true
	}
	if m, ok := session.ReadMeta(c.spawnParent); ok {
		c.fromRepository = m.RepositorySessionOf != ""
	}
	if ref := SpawnCreateRefusal(c.spawnParent, c.req.Kind); ref != nil {
		httpx.WriteErr(c.w, ref.Status, ref.Code, ref.Message)
		return false
	}
	if !c.checkCoordinatorChild() {
		return false
	}
	slot, err := reserveSpawnSlot(c.spawnParent)
	if err != nil {
		httpx.WriteErr(c.w, http.StatusConflict, "spawn_budget", err.Error())
		return false
	}
	// The slot is handed over to the child's meta as that meta is written (spawnSlot.publish
	// — the two are one atomic step). The caller's deferred release is the failure net.
	c.slot = slot
	return true
}

// validateOptions is stage 4's first half: the request fields that need no state at all.
func (c *createRun) validateOptions() bool {
	title, ok := CleanTitle(c.req.Title)
	if !ok {
		httpx.WriteErr(c.w, http.StatusBadRequest, "bad_title", "title is too long (max 80) or contains control characters")
		return false
	}
	c.title = title
	if c.req.Mode != "" && c.req.Mode != "normal" && c.req.Mode != "plan" {
		httpx.WriteErr(c.w, http.StatusBadRequest, "bad_mode", `mode must be "plan" or "normal"`)
		return false
	}
	if c.req.SpendCapUSD != nil {
		if _, ok := session.NormalizeSpendCap(*c.req.SpendCapUSD); !ok {
			httpx.WriteErr(c.w, http.StatusBadRequest, "bad_spend_cap", spendCapRangeMsg)
			return false
		}
	}
	// "Ask for tool approval" is only accepted for kinds whose pending approvals can be
	// answered from the Console (docs/log/76). Ignoring it silently would leave the caller
	// believing the session runs with approvals on, so refusing is the honest answer.
	// Skipping (true) is the historical default and stays allowed for every kind.
	if c.req.SkipPermissions != nil && !*c.req.SkipPermissions && !AgentOf(NormalizeKind(c.req.Kind)).Caps().PermissionChoice {
		httpx.WriteErr(c.w, http.StatusBadRequest, "permission_choice_unsupported",
			"this agent kind cannot surface tool approvals to the Console; skip_permissions must stay true")
		return false
	}
	if c.req.QueueDelivery != nil && hasForgePage(c.req.WorkItem) &&
		(c.req.Space != nil || strings.TrimSpace(c.req.Dir) == "" || strings.TrimSpace(c.req.RemoteURL) != "") {
		refuseOrigin(c.w, errOriginChanged, "")
		return false
	}
	return c.validateSpace()
}

// validateSpace checks CreateReq.Space before any side effect: a space replaces dir, so it is
// refused together with any other way of naming the working directory, and an existing space has
// to exist. The new space itself is made in resolveWorkingCopy.
func (c *createRun) validateSpace() bool {
	sp := c.req.Space
	if sp == nil {
		return true
	}
	if strings.TrimSpace(c.req.Dir) != "" || c.req.Worktree || strings.TrimSpace(c.req.RemoteURL) != "" {
		httpx.WriteErr(c.w, http.StatusBadRequest, "bad_space", "space cannot be combined with dir, worktree or remote_url")
		return false
	}
	if NormalizeKind(c.req.Kind) == session.KindSSM {
		httpx.WriteErr(c.w, http.StatusBadRequest, "bad_space", "an SSM session runs on another host, not in a space")
		return false
	}
	sp.Folder = strings.TrimSpace(sp.Folder)
	if !c.validateSpaceSubdir() {
		return false
	}
	if sp.Folder != "" {
		if strings.TrimSpace(sp.Name) != "" {
			httpx.WriteErr(c.w, http.StatusBadRequest, "bad_space", "name is for a new space; an existing space is named by folder alone")
			return false
		}
		if _, ok := spacex.Lookup(sp.Folder); !ok {
			httpx.WriteErr(c.w, http.StatusNotFound, "space_not_found", "no such space: "+sp.Folder)
			return false
		}
		return true
	}
	name, ok := spacex.CleanName(sp.Name)
	if !ok {
		httpx.WriteErr(c.w, http.StatusBadRequest, "bad_space",
			fmt.Sprintf("space name is too long (max %d) or contains control characters", spacex.NameMaxRunes))
		return false
	}
	sp.Name = name
	return true
}

// resolveDriver is stage 4's second half: driver validation up-front, before any side effect
// (clone / worktree). The default tui is normalized to "" when persisted, keeping metas
// byte-identical to existing ones — except for a kind with no Terminal(CLI) route at all
// (ADR 0093 decision 2), where an unspecified driver has to default to managed instead: leaving
// it "" would silently try to launch a tui session with no pane program.
func (c *createRun) resolveDriver() bool {
	driver := strings.TrimSpace(c.req.Driver)
	if driver == "" && AgentOf(NormalizeKind(c.req.Kind)).Caps().ManagedOnly {
		driver = session.DriverManaged
	}
	switch driver {
	case "", session.DriverTUI:
		driver = ""
	case session.DriverManaged:
		// docs/log/27 P2/P3: only kinds registered in driverOf (opencode / codex); claude
		// is out of scope (ADR 0015). A raw req.Kind can still turn into claude through
		// NormalizeKind further down, so never decide on it — normalize here and keep
		// using the normalized value.
		if _, ok := managedDrivers[NormalizeKind(c.req.Kind)]; !ok {
			httpx.WriteErr(c.w, http.StatusBadRequest, "driver_unsupported",
				msgDriverUnsupported)
			return false
		}
	default:
		httpx.WriteErr(c.w, http.StatusBadRequest, "bad_driver", "unknown driver: "+c.req.Driver)
		return false
	}
	c.driver = driver
	return true
}

// createTraitsOf is kind's agents.CreatePolicy, by exact registry key.
func createTraitsOf(kind string) (agents.CreateTraits, bool) {
	a, _ := RegisteredAgent(kind)
	p, ok := a.(agents.CreatePolicy)
	if !ok {
		return agents.CreateTraits{}, false
	}
	return p.CreateTraits(), true
}

// createRefusal is the kind's agents.CreatePolicy gate: status 0 passes, otherwise the refusal
// to write. The member's setting is checked before the model, as it always was.
func createRefusal(kind, model string) (status int, code, msg string) {
	if status, code, msg := switchRefusal(kind); status != 0 {
		return status, code, msg
	}
	t, ok := createTraitsOf(kind)
	if !ok {
		return 0, "", ""
	}
	if t.RequiresModel && strings.TrimSpace(model) == "" {
		return http.StatusBadRequest, "bad_model", t.ModelRequiredMessage
	}
	return 0, "", ""
}

// prefReaders reads the ui-prefs keys a CreateTraits may name, each with its own default
// (lcppEnabled reads true when unset, museContributorMode false); a test pins that every key
// a registered kind names has a reader here.
var prefReaders = map[string]func() bool{
	"lcppEnabled":         uiprefs.LcppEnabled,
	"museContributorMode": uiprefs.MuseContributorMode,
}

// prefOn reads pref live; an unknown key reads false.
func prefOn(pref string) bool {
	r := prefReaders[pref]
	return r != nil && r()
}

// contributorModeOn is the member's contributor-mode setting for kind. From the setting only,
// never the request: a session can call create_session, and turning the mode on is the member's
// decision (ui_prefs.go's mark gate).
func contributorModeOn(kind string) bool {
	t, ok := createTraitsOf(kind)
	return ok && t.ContributorModePref != "" && prefOn(t.ContributorModePref)
}

// liveCatalog is how a kind with a live model catalog resolves an explicit model at create.
// retired, when set, marks an id the vendor stopped offering so the refusal can say so.
type liveCatalog struct {
	choices func(c *createRun) []agents.ModelChoice
	retired func(id string) bool
}

// refusalText is what a create says of a model that does not resolve against choices (err is
// resolveLiveModel's). A retired model needs its own wording: with the typo message the user never
// reaches the cause, since the id and the billing route are both right and only the vendor stopped
// offering it (opencode's models.go Retired).
func refusalText(requested string, choices []agents.ModelChoice, err error, retired func(id string) bool) string {
	if requested = strings.TrimSpace(requested); retired != nil && retired(requested) {
		return retiredModelError(requested, choices)
	}
	return err.Error()
}

// liveCatalogs is keyed by exact normalized kind; a kind without a row (claude, agy, cursor,
// muse, ...) passes its model through unchecked. A package-local table rather than an agents
// capability: every row reads a test seam owned by this package (codexModelsFn,
// copilotModelsFn, opencodeModelsFn, opencodeRetiredFn, LcppLiveModels), read at call time, and
// an agent package cannot import sessionx to reach them. The rows are the old if/else chain.
var liveCatalogs = map[string]liveCatalog{
	session.KindCodex: {choices: func(*createRun) []agents.ModelChoice {
		return FilterVisibleModels(session.KindCodex, codexModelsFn())
	}},
	session.KindCopilot: {choices: func(*createRun) []agents.ModelChoice {
		return FilterVisibleModels(session.KindCopilot, copilotModelsFn())
	}},
	session.KindOpencode: {
		choices: func(*createRun) []agents.ModelChoice {
			return modelIDChoices(VisibleModelIDs(session.KindOpencode, opencodeModelsFn()))
		},
		retired: func(id string) bool { return opencodeRetiredFn(id) },
	},
	// Membership check only: an explicit id is never rejected because the catalog could not be
	// reached (LcppLiveModels nil, or the engine not answering) -- resolveLiveModel passes an
	// empty catalog straight through (docs/log/109); the "no model at all" case is refused
	// earlier in checkModel.
	session.KindLcpp: {choices: func(c *createRun) []agents.ModelChoice {
		if LcppLiveModels == nil {
			return nil
		}
		return FilterVisibleModels(session.KindLcpp, LcppLiveModels(c.r.Context()))
	}},
}

// modelIDChoices is a list of bare ids as choices: the id is the label.
func modelIDChoices(ids []string) []agents.ModelChoice {
	choices := make([]agents.ModelChoice, 0, len(ids))
	for _, id := range ids {
		choices = append(choices, agents.ModelChoice{ID: id, Label: id})
	}
	return choices
}

// checkModel is stage 5: the model checks, all before any side effect (clone / worktree). It
// leaves c.req.Model resolved against the kind's live catalog where there is one.
func (c *createRun) checkModel() bool {
	// A kind's own create policy (agents.CreatePolicy): lcpp can be switched off by the member's
	// display setting and never launches without a model. Both are refused here, before any
	// side effect, so the Console, the schedule, MCP create_session and a direct POST /sessions
	// all meet the same gate; the order (disabled, then model) is the old one.
	if status, code, msg := createRefusal(NormalizeKind(c.req.Kind), c.req.Model); status != 0 {
		httpx.WriteErr(c.w, status, code, msg)
		return false
	}
	// The member's default route (D11b) is applied before the model checks, so a model is judged
	// against the route the create will run on, as it is for a route the request names.
	if !c.applyDefaultRoute() {
		return false
	}
	// Models the user disabled (ui-prefs hiddenModels — model_deny.go) are refused for every
	// kind, before any side effect (clone / worktree). This create is reached not only from
	// the Console launch flow but from the schedule (CP scheduler) and MCP create_session,
	// and narrowing the catalog alone lets an explicit id through, so this guard is the
	// real one.
	if kind := NormalizeKind(c.req.Kind); ModelHidden(kind, c.req.Model) {
		httpx.WriteErr(c.w, http.StatusBadRequest, "model_hidden", hiddenModelError(strings.TrimSpace(c.req.Model)))
		return false
	}
	// For kinds with a live catalog, drop the hidden models from the candidate set too:
	// resolveLiveModel expands an unambiguous short name into the full id, so without that
	// a short name like "fab" would resolve to an excluded model.
	return c.resolveLiveCatalogModel()
}

// resolveLiveCatalogModel resolves an explicit model against the kind's live catalog, if it has one.
func (c *createRun) resolveLiveCatalogModel() bool {
	// A route that owns its models (agents.RouteModelOwner) checks the model in checkRoute: the
	// kind's catalogue describes its default resolution, not that route.
	if routeOwnsModels(c.req.Kind, c.req.Route) {
		return true
	}
	if cat, ok := liveCatalogs[NormalizeKind(c.req.Kind)]; ok && strings.TrimSpace(c.req.Model) != "" {
		choices := cat.choices(c)
		model, err := resolveLiveModel(c.req.Model, choices)
		if err != nil {
			httpx.WriteErr(c.w, http.StatusBadRequest, "bad_model", refusalText(c.req.Model, choices, err, cat.retired))
			return false
		}
		c.req.Model = model
	}
	return true
}

// errWorktreeTaken is a worktree that appeared between this create's branch checks and its own
// `git worktree add`: another request's. What the launch dialog said about the session does not
// describe it (its uncommitted files can pin another model), and a second agent in it would edit
// the first one's files.
var errWorktreeTaken = errors.New("another request made this worktree first")

// beforeWorktreeAdd runs between a create's branch checks and its `git worktree add`: the window
// another request can use. Tests plant that rival here; nothing else sets it.
var beforeWorktreeAdd = func() {}

// beforeLaunchLook runs between a create's last slow step and the looks made right before its
// process starts. Tests move the coordinator's role here; nothing else sets it.
var beforeLaunchLook = func() {}

// ensureWorktree is gitx.EnsureWorktreeHeld that remembers a worktree this create made, and
// refuses with errWorktreeTaken one it did not make. The parent itself, launched from its own
// branch, is the one copy a create may reuse.
func (c *createRun) ensureWorktree(parent, base, newBranch, folderSeg string) (string, error) {
	if c.queueRepo && !c.queueDir.at(c.queueDir.dir) {
		return "", errQueueDirReplaced // the fetches before this took their time
	}
	madeAt := ""
	if newBranch != "" && hasForgePage(c.req.WorkItem) { // only these creates and a queue's can be undone
		at := base
		if at == "" {
			at = "HEAD"
		}
		madeAt, _ = gitx.Run(parent, "rev-parse", "--verify", at+"^{commit}")
	}
	beforeWorktreeAdd()
	made, created, err := gitx.EnsureWorktreeHeld(parent, base, newBranch, folderSeg)
	dir := made.Dir
	c.createdWorktree = ""
	switch {
	case err != nil:
	case created:
		c.createdWorktree = dir
		if newBranch != "" && c.queueRepo {
			// Read from the worktree itself: the parent can have been replaced since it was looked at,
			// and undoWorktree would take the replacement's commit for a branch that has moved.
			if at, err := made.Head(); err == nil {
				madeAt = at
			}
		}
		made.MadeAt = madeAt
		c.releaseCreated()
		c.created = made
	case !sameDir(dir, parent):
		err = errWorktreeTaken
	}
	return dir, err
}

// errOriginChanged: the working copy's origin is not the repository of the item the create is for.
var errOriginChanged = errors.New("the origin is not the work item's repository")

// errOriginRewritten: git reads the item's repository as origin, and tea, which the first prompt of
// a Gitea / Forgejo item names, another one.
var errOriginRewritten = errors.New("the origin is the work item's repository only after a rewrite")

// refuseOrigin answers a checkOrigin error, and reports whether err is one. left is undoWorktree's.
func refuseOrigin(w http.ResponseWriter, err error, left string) bool {
	switch {
	case errors.Is(err, errOriginChanged):
		httpx.WriteErr(w, http.StatusConflict, "origin_changed",
			"the origin of this working copy cannot be matched to the repository of the work item; check the origin and the connection, then start again"+left)
	case errors.Is(err, errOriginRewritten):
		httpx.WriteErr(w, http.StatusConflict, "origin_rewritten",
			"git reaches the repository of the work item through a url.<base>.insteadOf setting, which tea does not read: it would look the number up elsewhere. Set the URL of origin to that repository itself, then start again"+left)
	default:
		return false
	}
	return true
}

// undoWorktree takes back the worktree this create made. It returns what to add to the refusal: ""
// when nothing is left, else what stays.
func (c *createRun) undoWorktree() string {
	if c.createdWorktree == "" {
		return ""
	}
	c.createdWorktree = ""
	defer c.releaseCreated()
	name := filepath.Base(c.created.Dir)
	err := c.created.Undo()
	if err == nil {
		if c.created.MadeAt == "" {
			return ""
		}
		return fmt.Sprintf(" (the branch %q made for this launch is still there)", c.created.Branch)
	}
	log.Printf("worktree %s: not taken back after a refused create: %v", name, err)
	return fmt.Sprintf(" (the working copy %q made for this launch is still there: %v)", name, err)
}

// releaseCreated lets go of the repository held for undoWorktree, if any.
func (c *createRun) releaseCreated() {
	c.created.Close()
	c.created = gitx.NewWorktree{}
}

func reviewHeadGone(ref string) string {
	why := ""
	if strings.HasPrefix(ref, "refs/merge-requests/") {
		why = " (GitLab removes it 14 days after a merge request is merged or closed)"
	}
	return fmt.Sprintf("origin does not have %s%s; start in an existing working copy instead", ref, why)
}

// checkNewWorktree compares the origin of the worktree a create has just made. It can differ from
// the parent's: git lets a working copy have settings of its own, and the session and its CLI see
// the new one's. left is undoWorktree's.
//
// A queue's repository replaced before the worktree was made is caught here, before the worktree is
// brought forward to origin: undoWorktree keeps one whose branch has moved.
func (c *createRun) checkNewWorktree(dir string) (left string, err error) {
	if c.queueRepo && !c.queueDir.at(c.queueDir.dir) {
		return c.undoWorktree(), errQueueDirReplaced
	}
	if err := checkOrigin(dir, c.req.WorkItem); err != nil {
		return c.undoWorktree(), err
	}
	return "", nil
}

// bringForward moves a new worktree to tip, origin's commit, when it can. The member's unpushed or
// diverged commits are the start they asked for, as in gitx.FastForwardWorktree. fresh says this
// create made dir.
func bringForward(dir, tip string, fresh bool) {
	if tip == "" {
		return
	}
	if err := gitx.FastForwardToCommit(dir, tip, fresh); err != nil {
		log.Printf("worktree %s: fast-forward to origin skipped: %v", filepath.Base(dir), err)
	}
}

// originForge and afterOriginFetch are seams: a test has no server its origin could be on, and plants
// a remote changed while a review is fetched.
var (
	originForge      = gitx.OriginForge
	afterOriginFetch = func() {}
)

// hasForgePage reports whether an item names the server checkOrigin compares an origin with.
func hasForgePage(in *session.WorkItemRef) bool {
	wi := cleanWorkItemRef(in)
	if wi == nil || wi.URL == "" {
		return false
	}
	_, ok := session.ParseForgeLinkKey(wi.Provider, wi.Key)
	return ok
}

// checkOrigin compares the origin of the working copy at dir with the repository the page of a GitLab
// or Gitea / Forgejo item is in. The launch dialog matched the two from a list read
// earlier, and the origin or the connection can have changed since: the session would then read, and
// a review fetch, another repository's item of the same number. An item with no page names no
// server to compare.
func checkOrigin(dir string, in *session.WorkItemRef) error {
	if !hasForgePage(in) {
		return nil
	}
	wi := cleanWorkItemRef(in)
	fk, _ := session.ParseForgeLinkKey(wi.Provider, wi.Key)
	base, placed := forgeLinkBase(wi.Provider, fk, wi.URL)
	at := originForge(dir)
	if !placed || at == nil || at.Kind != wi.Provider || !strings.EqualFold(at.Repo, fk.Repo) {
		return errOriginChanged
	}
	u, err := url.Parse(at.Base)
	here, ok := forgeBasePath(at.Base)
	if err != nil || !ok || forgehost.Canon(u.Host) != fk.Host || !sameForgeBase(here, base) {
		return errOriginChanged
	}
	if at.Kind == gitx.ForgeGitea {
		if raw := gitx.OriginForgeAsWritten(dir); raw == nil || raw.Base != at.Base || !strings.EqualFold(raw.Repo, at.Repo) {
			return errOriginRewritten
		}
	}
	return nil
}

// queueDirIsRepository refuses a queue's create whose dir is not a repository or a worktree
// directly under ~/repos: a queue names a repository by folder, and a symlink or a nested folder
// there could lead it into a space or anywhere else. A space is named by Space, never by dir, and
// the common bucket sends no dir. It runs on the dir as named and again on the dir the session
// will start in, so a link put in place while the working copy is resolved is caught too; a dir
// that cannot be read is refused rather than let through to a later read that may follow a link.
// The directory it accepts is held in c.queueDir, which the later stages compare the path with.
func (c *createRun) queueDirIsRepository() bool {
	if !c.queueRepo {
		return true
	}
	dir := c.req.Dir
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(homeDir(), dir)
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		if hasForgePage(c.req.WorkItem) {
			refuseOrigin(c.w, errOriginChanged, "")
			return false
		}
		httpx.WriteErr(c.w, http.StatusBadRequest, "bad_dir", "dir does not exist: "+dir)
		return false
	}
	// The same dir looked at again is compared with what the first look held; binding it anew would
	// accept whatever repository is there now.
	next := c.queueDir
	if next == nil || next.dir != dir {
		next = bindDir(dir)
	}
	place := PlaceOf(dir).Kind
	valid := (place == session.PlaceRepo || place == session.PlaceWorktree) && next.at(dir)
	// Asked last: the repository checked first has to have been there until the next one is held.
	replaced := c.queueDir != nil && !c.queueDir.at(c.queueDir.dir)
	if valid && !replaced {
		if next != c.queueDir {
			c.releaseQueueDir()
			c.queueDir = next
		}
		return true
	}
	if next != c.queueDir {
		next.close()
	}
	if replaced {
		c.refuseQueueDirReplaced(c.undoWorktree())
		return false
	}
	if hasForgePage(c.req.WorkItem) {
		refuseOrigin(c.w, errOriginChanged, "")
		return false
	}
	httpx.WriteErr(c.w, http.StatusBadRequest, "queue_dir_not_repository",
		"a queue runs in a repository directly under ~/repos, and this is not one: "+c.req.Dir)
	return false
}

// identify is stage 7: the session's name, kind, title default, label, SSM target, studio and
// origin.
func (c *createRun) identify() bool {
	req := c.req
	// Identity is a freshly allocated random slug — NOT the client's name. It (and the
	// sid it derives) can't collide with an archived/pruned session's jsonl, so a new
	// session never accidentally --resumes a past conversation.
	c.name = req.name
	if c.name == "" {
		c.name = allocSessionName(req.Dir)
	} else if _, taken := session.ReadMeta(c.name); taken {
		// A move's booked name is held against every allocation; a meta under it anyway is
		// another session, which a create must never overwrite.
		httpx.WriteErr(c.w, http.StatusConflict, "name_taken", "a session named "+c.name+" already exists")
		return false
	}
	c.place.named(c.name)
	c.kind = NormalizeKind(req.Kind)
	// An SSM session with no client title defaults to "{host alias} @MMDD-HHMM" — a
	// human-meaningful "target + timestamp" name (vs the generic {home-basename} @… fallback).
	if c.kind == session.KindSSM && c.title == "" {
		c.title = ssmDefaultTitle(req.SSMAlias, req.SSMTarget, time.Now())
	}
	if AgentOf(c.kind).Caps().UsesLabel {
		c.label = sessionLabelFor(req.Dir, c.title, c.name)
	}
	if c.kind == session.KindSSM {
		if strings.TrimSpace(req.SSMTarget) == "" {
			httpx.WriteErr(c.w, http.StatusBadRequest, "bad_ssm", "ssm_target (instance id) is required")
			return false
		}
		c.ssm = &session.SSMMeta{
			Profile: req.SSMProfile, Target: req.SSMTarget, Document: req.SSMDocument,
			Region: req.SSMRegion, StartURL: req.SSOStartURL, SSORegion: req.SSORegion,
			AccountID: req.SSOAccountID, RoleName: req.SSORoleName,
			RoleARN: req.SSMRoleARN, SourceProfile: req.SSMSourceProfile, ExternalID: req.SSMExternalID,
			RoleSessionName: req.SSMRoleSessionName, DurationSeconds: req.SSMDurationSeconds,
			SSOSession: req.SSOSession, SSOOwnerID: req.SSOOwnerID,
		}
		if c.ssm.Region == "" {
			c.ssm.Region = c.ssm.SSORegion
		}
	}
	c.studio = strings.TrimSpace(req.Studio)
	if c.studio != "" {
		// A studio is bound by a person pressing "attach an agent" in the studio pane. A session
		// raising a child must not hand it someone's studio: the binding is what the studio's
		// draft tools trust.
		if c.spawnParent != "" {
			httpx.WriteErr(c.w, http.StatusBadRequest, "bad_studio", "a session cannot start a session bound to an image studio")
			return false
		}
		if !paths.ValidIDSegment(c.studio) {
			httpx.WriteErr(c.w, http.StatusBadRequest, "bad_studio", "invalid studio id: "+c.studio)
			return false
		}
	}
	c.origin, c.originConv, c.originSession = CreateOrigin(req)
	if req.lineage != "" {
		c.origin, c.originSession = session.OriginHandoff, req.lineage
	}
	return true
}

// armMeta is stage 8: the meta as it will be published, and the launch task armed for it. The
// studio is bound here, as the last step before the launch.
func (c *createRun) armMeta() (session.Meta, bool) {
	req := c.req
	place := sessionPlaceOf(req.Dir, c.subdir)
	meta := session.Meta{
		Name: c.name, Dir: req.Dir, Subdir: c.subdir, SubdirOwned: c.subdir != "" && req.subdirOwned, Model: req.Model, Effort: req.Effort, Mode: req.Mode, Kind: c.kind, Driver: c.driver, Title: c.title, Color: req.Color, Label: c.label,
		// Validated in validateRoute and checkRoute; nil stays nil, so a create without a
		// selection writes the meta it always did.
		Route:           req.Route.Normalize(),
		SkipPermissions: req.SkipPermissions,
		Place:           place, Repo: repoName(place, req.Dir), Branch: gitx.GitCurrentBranch(req.Dir),
		CreatedAt: time.Now().Format(time.RFC3339), SSM: c.ssm,
		Origin: c.origin, OriginConv: c.originConv, OriginSession: c.originSession,
		Studio: c.studio, WorkItem: cleanWorkItemRef(req.WorkItem), ProjectID: req.projectID, UnderProjects: without(c.under(), req.projectID),

		// From the member's setting only, never the request: a session can call create_session,
		// and turning contributor mode on is the member's decision (ui_prefs.go's mark gate).
		MuseContributorMode: contributorModeOn(c.kind),
	}
	meta.FromMCP = req.AssistantDraft != nil || req.fromMCP
	if c.repositorySession {
		meta.RepositorySessionOf = req.projectID
	}
	if req.coordinator {
		meta.CoordinatorKey = newCoordinatorKey()
	}
	if c.queueRepo {
		// The same directory can have left ~/repos (a ~/repos that is a link, pointed elsewhere).
		if k := PlaceOf(req.Dir).Kind; k != session.PlaceRepo && k != session.PlaceWorktree {
			httpx.WriteErr(c.w, http.StatusBadRequest, "queue_dir_not_repository",
				"a queue runs in a repository directly under ~/repos, and this is not one: "+req.Dir)
			return session.Meta{}, false
		}
	}
	// After the place and the branch above were read: they are the checked directory's only while
	// the path still leads to it.
	if ref := c.placeReplaced(); ref != nil {
		httpx.WriteErr(c.w, ref.Status, ref.Code, ref.Message)
		return session.Meta{}, false
	}
	if c.origin == session.OriginSchedule {
		meta.ScheduleID = cleanScheduleID(req.ScheduleID)
	}
	if c.origin == session.OriginQueue && req.QueueDelivery != nil {
		meta.QueueCategoryID = cleanQueueCategoryID(req.QueueDelivery.Queue)
	}
	applyCreateLinks(&meta, req)
	// After the route has been checked and bound (checkRoute), before anything starts: the record
	// is what the session launches on, the resolution the policy judged when it judged one.
	meta.LaunchRoute, c.launchCheck = judgedOr(c.judgedLaunch, c.launchCheck, meta)
	if req.QueueDelivery != nil {
		meta.QueueDelivery = req.QueueDelivery.ID
	}
	// pending from the first write of the meta: the pane must not offer a resend while the
	// delivery in launch may still be typing (ADR 0100 decision 2).
	if strings.TrimSpace(req.InitialPrompt) != "" {
		meta.InitialPromptState = session.InitialPromptPending
		c.initialRaised = raiseInitialPrompt(c.name)
	}
	// Armed here, before either launch path delivers the initial prompt (docs/log/85): the
	// arm's instant is also the lower bound its completion evidence is cut by, and the launch
	// task is precisely the work it is waiting for the end of.
	if req.StopAfterTurn {
		meta.StopAfterTurnAt, meta.StopArmID = meta.CreatedAt, rand.Text()
	}
	meta.SpendCapUSD = session.DefaultSpendCap()
	if req.SpendCapUSD != nil {
		meta.SpendCapUSD, _ = session.NormalizeSpendCap(*req.SpendCapUSD) // validated in validateOptions
	}
	// docs/log/51 Phase 3, the self-report fast path: add one line to the launch task saying
	// "call af_report when you are done" — only for an instruction that owes a report, i.e.
	// one with report_to. Placed before the managed / tui split so both launch paths carry
	// the same line.
	if req.ReportTo != "" || req.delivery() != nil {
		req.InitialPrompt = withSelfReportHint(req.InitialPrompt, meta)
	}
	c.composeChildPrompt()
	// The studio's own `session` is written BEFORE the session is published or launched (ADR
	// 0100 decision 2 ③): a Managed create sends the persona synchronously in launch, and its
	// first get_image_studio is refused unless the studio already names this session back.
	if c.studio != "" {
		if ref := bindStudioOnCreate(c.studio, meta); ref != nil {
			httpx.WriteErr(c.w, ref.Status, ref.Code, ref.Message)
			return session.Meta{}, false
		}
	}
	return meta, true
}

// publish writes the meta before the first prompt or releasing the folder reservation.
func (c *createRun) publish(m session.Meta) bool {
	if m.CoordinatorKey != "" {
		// From before the record until it has the role: see HandleArchiveSession. The list can show
		// the session by its pane before that, so somebody can be at work on it already.
		unlock, ok := moveOpLock(m.Name)
		if !ok {
			abandonLaunch(m)
			httpx.WriteErr(c.w, http.StatusConflict, "project_prompt_busy", "something else was done to the session while it was being started")
			return false
		}
		defer unlock()
	}
	// Held until the first prompt is on its way (launch): a pause recorded before this is seen here,
	// and one recorded after it finds the session and stops what the prompt has started.
	admission, cancel := context.WithTimeout(c.r.Context(), pauseWrite)
	defer cancel()
	release, err := holdPauses(admission, projectsOver(m), false)
	c.endAdmission = release
	ref := refusedByPause(nil, err)
	if ref == nil {
		ref = pauseRefusal(m)
	}
	if ref != nil {
		abandonLaunch(m)
		httpx.WriteErr(c.w, ref.Status, ref.Code, ref.Message)
		return false
	}
	if !c.storeProjectPrompt(m) {
		return false
	}
	if c.repositorySession {
		if err := repositoryBlocks.Write(m.Name, repositoryBlock{Project: m.ProjectID, Block: projectx.WithMergePermission(c.childBlock, false)}); err != nil {
			log.Printf("keep the role text of %s: %v", m.Name, err) // it only misses it after a compaction
		}
	}
	write := c.slot.publish
	if c.req.name != "" {
		write = writeMoveTargetMeta
	}
	if err := persistLaunchedMeta(m, write); err != nil {
		RemoveProjectPrompt(m.Name)
		httpx.WriteErr(c.w, http.StatusInternalServerError, errCodeMetaWriteFailed, err.Error())
		return false
	}
	if persistedFirst != nil {
		persistedFirst(m)
	}
	return c.appointCreated(m)
}

// persistedFirst is a test seam between a create's record and its first prompt.
var persistedFirst func(session.Meta)

// recordCreator names this session as the creator of the worktree the create made. It runs once
// the session is started and published: a launch refused after `git worktree add` keeps the "no
// session" record gitx wrote at creation, and never names a session that does not exist. A failed
// write only leaves the copy "no session", which clients never treat as proof.
func (c *createRun) recordCreator() {
	if c.createdWorktree == "" {
		return
	}
	// The name can have moved to the trash since publication.
	if _, err := os.Stat(session.MetaPath(c.name)); os.IsNotExist(err) {
		log.Printf("not recording %s as creator of %s: its meta is not on disk", c.name, c.createdWorktree)
		return
	}
	if err := gitx.WriteWorktreeCreator(c.createdWorktree, c.name); err != nil {
		log.Printf("recording %s as creator of %s: %v", c.name, c.createdWorktree, err)
	}
}

// noticeSharedSiblings queues the shared-copy notice for every sibling this spawn shares a working
// copy with. It runs once the child is started and published, so a launch refused after the guard
// tells nobody about a session that does not exist.
func (c *createRun) noticeSharedSiblings() {
	if len(c.sharedSiblings) == 0 {
		return
	}
	names := make([]string, 0, len(c.sharedSiblings))
	for _, s := range c.sharedSiblings {
		names = append(names, s.Name)
	}
	queueSharedCopyNotice(c.spawnParent, c.name, c.req.Dir, names)
}

// handoffRefusal is the package's handoffRefusal, except that a create under a move's lock is
// judged on what is known now: a wait there would hold the source's input closed.
func (c *createRun) handoffRefusal(meta session.Meta) *agents.RouteRefusal {
	if c.req.noProbe {
		return storedLaunchPolicyRefusal(meta)
	}
	return handoffRefusal(meta)
}

// launch is stage 9: start the session, publish its meta, record where its launch task came
// from, deliver that task, and answer the create.
func (c *createRun) launch(meta session.Meta) {
	req, name := c.req, c.name
	defer func() {
		if c.endAdmission != nil {
			c.endAdmission()
		}
	}()
	// The credential the session is about to start on must still be the one judged (checkRoute):
	// the working copy took time, and a login replaced meanwhile is refused, not started. First,
	// so a refused launch arms nothing.
	if ref := c.handoffRefusal(meta); ref != nil {
		unbindStudioAfterFailedLaunch(c.studio, name)
		httpx.WriteErr(c.w, ref.Status, ref.Code, ref.Message)
		return
	}
	// Held until the process and the meta are published (reserveLaunch); a delete deciding
	// before then is refused. A spawn is refused here when another session has started in its
	// working copy since the guard looked, or since its worktree was made.
	releaseLaunch, ref := reserveLaunchIf(meta, nil, c.copyLaunchRefusal)
	c.closeLaunchWatch() // answered; the first prompt below can take long
	if ref != nil {
		unbindStudioAfterFailedLaunch(c.studio, name)
		httpx.WriteErr(c.w, ref.Status, ref.Code, ref.Message)
		return
	}
	defer releaseLaunch()
	// The last look before the process starts, so a CLI is not started (and its project hooks not
	// run) in a directory nobody checked. A replacement after this is caught once it is up.
	beforeLaunchLook()
	if ref := c.coordinatorMoved(); ref != nil {
		unbindStudioAfterFailedLaunch(c.studio, name)
		httpx.WriteErr(c.w, ref.Status, ref.Code, ref.Message)
		return
	}
	if ref := c.placeReplaced(); ref != nil {
		unbindStudioAfterFailedLaunch(c.studio, name)
		httpx.WriteErr(c.w, ref.Status, ref.Code, ref.Message)
		return
	}
	if c.fromRepository {
		if ref := spawnDepthRefusal(c.spawnParent); ref != nil || repositorySessionOf(parentMeta(c.spawnParent)) == "" {
			unbindStudioAfterFailedLaunch(c.studio, name)
			httpx.WriteErr(c.w, http.StatusConflict, "spawn_depth", c.spawnParent+" はリポジトリ担当ではなくなったため、子セッションを起こせません")
			return
		}
	}
	// dropLedger forgets the ledger armed below when the start itself failed, so no session
	// came of the create. Publication failures also discard it; no first prompt was sent.
	dropLedger := func() {}
	teamsRun := req.teamsRun(meta)
	if req.QueueDelivery != nil || teamsRun || req.followed != "" {
		// Before anything can start a turn: the ledger counts the starts that follow
		// (status.FirstTurn). A kind that records no end reason keeps the outcome empty.
		sid := session.UUID(meta.Dir, name)
		status.ArmFirstTurn(sid, liveStateTraits(meta.Kind).PolledTurnEnd)
		dropLedger = func() {
			status.RemoveFirstTurn(sid)
			status.RemoveTurnStart(sid)
			teamsx.CloseRun(name)
		}
		if teamsRun {
			if err := teamsx.ArmRun(name, sid, req.ScheduleID, req.ScheduleSlot, req.TeamsSelf); err != nil {
				// The run then posts with a card, which is the careful side.
				log.Printf("session %s: its leave to post to Teams was not stored: %v", name, err)
			}
		}
	}
	if meta.DriverKind() == session.DriverManaged {
		// managed (docs/log/27 P2): no tmux pane — the driver opens a thread on the shared
		// runtime. The first prompt needs no boot-screen scraping and can just be sent
		// (§10.2-9 — idempotent through ClientMessageID).
		d, _ := driverOf(meta)
		h, err := mcpx.StartManagedSession(d, meta)
		if err != nil {
			discardUnpublishedLaunchOf(meta)
			dropLedger()
			unbindStudioAfterFailedLaunch(c.studio, name)
			writeRuntimeErr(c.w, err)
			return
		}
		if ref := c.placeReplaced(); ref != nil {
			abandonLaunch(meta)
			dropLedger()
			unbindStudioAfterFailedLaunch(c.studio, name)
			httpx.WriteErr(c.w, ref.Status, ref.Code, ref.Message)
			return
		}
		if ref := confirmLaunchRecord(&meta, c.launchCheck); ref != nil {
			abandonLaunch(meta)
			dropLedger()
			unbindStudioAfterFailedLaunch(c.studio, name)
			httpx.WriteErr(c.w, ref.Status, ref.Code, ref.Message)
			return
		}
		stampLaunchRoot(&meta) // the process is up; the meta published is the one that names its root
		if !c.publish(meta) {
			dropLedger()
			unbindStudioAfterFailedLaunch(c.studio, name)
			return
		}
		releaseLaunch()
		c.recordCreator()
		c.noticeSharedSiblings()
		recordFleetGraphBirth(meta)
		req.managed = true
		noteCreateOrigin(name, req, c.spawnParent, c.origin)
		// The row stays either way: a failed launch task is reported as before.
		defer chatx.MarkInstrSent(name, req.instr)
		if p := strings.TrimSpace(req.InitialPrompt); p != "" {
			// The delivery's input carries an id of its own, so the driver's start of exactly this
			// input is what confirms the first turn (status.FirstTurn).
			deliveryID := ""
			if req.QueueDelivery != nil {
				deliveryID = "q_" + req.QueueDelivery.ID
			} else if req.followed != "" {
				deliveryID = "t_" + req.followed
			} else if req.projectPrompt != nil {
				deliveryID = req.projectPrompt.messageID()
			} else if req.AssistantDraft != nil {
				deliveryID = draftPromptIDPrefix + name
			}
			status.MarkFirstTurnDelivering(session.UUID(meta.Dir, name), deliveryID)
			if req.projectPrompt != nil {
				awaitOutcome(meta, *req.projectPrompt)
			}
			// Again, the last thing before the input: starting the runtime takes long enough for the
			// record to change.
			if err := c.draftStillHolds(); err != nil {
				log.Printf("managed initial prompt %s not sent: %v", name, err)
				meta.InitialPromptState = session.InitialPromptFailed
			} else if err := h.Send(agents.TurnInput{Prompt: p, ClientMessageID: deliveryID, OwnTurn: req.projectPrompt != nil || req.AssistantDraft != nil, Draft: req.AssistantDraft, Origin: createTurnOrigin(req, c.spawnParent),
				Instr: req.instr, Schedule: scheduleRefOf(req.Source, req.ScheduleID, req.ScheduleSlot)}); err != nil {
				log.Printf("managed initial prompt %s: %v", name, err)
				meta.InitialPromptState = session.InitialPromptFailed
			} else {
				markSessionWorking(name)
				meta.InitialPromptState = session.InitialPromptDelivered
				if req.projectPrompt != nil || req.AssistantDraft != nil {
					meta.InitialPromptState = session.InitialPromptUnknown // until the runtime has it (noteProjectPromptTaken)
				}
			}
			settleInitialPrompt(name, c.initialRaised, meta.InitialPromptState)
		}
		c.writeCreated(meta)
		return
	}
	if err := launchTmuxFn(meta, req.SSMForceLogin); err != nil {
		discardUnpublishedLaunchOf(meta)
		dropLedger()
		unbindStudioAfterFailedLaunch(c.studio, name)
		writeTmuxLaunchErr(c.w, err)
		return
	}
	if ref := c.placeReplaced(); ref != nil {
		abandonLaunch(meta)
		dropLedger()
		unbindStudioAfterFailedLaunch(c.studio, name)
		httpx.WriteErr(c.w, ref.Status, ref.Code, ref.Message)
		return
	}
	stampLaunchRoot(&meta)
	if !c.publish(meta) {
		dropLedger()
		unbindStudioAfterFailedLaunch(c.studio, name)
		return
	}
	releaseLaunch()
	c.recordCreator()
	c.noticeSharedSiblings()
	recordFleetGraphBirth(meta)

	// BEFORE the delivery below, not after: the record is what the mirror matches the turn
	// against, and the turn can appear first (see noteCreateOrigin).
	noteCreateOrigin(name, req, c.spawnParent, c.origin)
	// Optional launch task: deliver it once the CLI has booted (async — the create
	// response returns the session immediately so the caller can start polling).
	if strings.TrimSpace(req.InitialPrompt) != "" {
		if req.AssistantDraft != nil {
			initialGates.Store(name, c.draftStillHolds)
		}
		// Read here, not in the goroutine: what it was when the launch was made is what delivers.
		deliver, prompt, raised := deliverInitialPromptFn, req.InitialPrompt, c.initialRaised
		go func() {
			defer initialGates.Delete(name)
			deliver(name, prompt, raised)
		}()
	}

	c.writeCreated(meta)
}

// teamsRun says whether the session is a scheduled run that may post to Teams without a card. Another
// kind than one the Agent can follow gets cards.
func (req *CreateReq) teamsRun(meta session.Meta) bool {
	if !req.TeamsRun || req.Source != "schedule" || req.ScheduleID == "" || req.ScheduleSlot == "" {
		return false
	}
	return tellsTurns(meta)
}

// tellsTurns says whether the Agent can tell which session made a call and when a turn of it ended.
func tellsTurns(meta session.Meta) bool {
	a, _ := RegisteredAgent(meta.Kind)
	t, ok := a.(agents.FirstTurnAttributer)
	return ok && t.AttributesFirstTurn(meta.DriverKind())
}

// closeLaunchWatch ends the watch a spawn holds, if any.
func (c *createRun) closeLaunchWatch() {
	if c.launches != nil {
		c.launches.Close()
	}
}

// releaseSpaceLaunch ends the space reservation this create holds, if any.
func (c *createRun) releaseSpaceLaunch() {
	if c.releaseSpace != nil {
		c.releaseSpace()
	}
}
