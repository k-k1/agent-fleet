package memosrv

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/agentkinds"
	"github.com/k-k1/agent-fleet/control-plane/internal/agentsession"
	"github.com/k-k1/agent-fleet/control-plane/internal/memorecipe"
	"github.com/k-k1/agent-fleet/control-plane/internal/memoref"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// --- Send -------------------------------------------------------------------------------------

// memoSendPlan is what a claimed delivery sends: the queue, its category and the messages.
type memoSendPlan struct {
	q store.MemoQueue
	// base is the category's own settings, q with the batch's recipe laid over them.
	base     store.MemoQueue
	c        store.MemoCategory
	messages []store.Memo
}

// Send runs one claimed delivery: wake and wait as a schedule does, reserve the durable key,
// move the delivery to sending, create the session. Every failure before the move to sending is
// provably not sent, and closes the delivery as such. After it, only the Agent's own refusal
// does: anything else leaves it sending for reconciliation.
func (r *QueueRunner) Send(ctx context.Context, d store.MemoDelivery) {
	notSent := func(why string) {
		log.Printf("memo queue: delivery %s not sent: %s", d.ID, why)
		r.closeNotSent(ctx, d, store.DeliveryClaimed)
	}
	plan, ok, err := r.plan(ctx, d)
	if err != nil {
		log.Printf("memo queue: delivery %s: %v", d.ID, err)
		return
	}
	if !ok {
		return // no longer claimed: another worker or reconciliation has it
	}
	if len(plan.messages) == 0 {
		notSent("no message is claimed by it")
		return
	}
	forge := slices.ContainsFunc(plan.messages, func(m store.Memo) bool { return memoref.IsForge(m.RefProvider) })
	if forge && len(plan.messages) != 1 {
		notSent("a GitLab or Gitea / Forgejo reference runs on its own")
		return
	}
	// The batch was formed under the settings of that moment: if the category's defaults changed
	// since, the messages may no longer share a recipe, and none is sent until they are grouped again.
	for _, m := range plan.messages[1:] {
		if memorecipe.Effective(plan.base, m) != memorecipe.Effective(plan.base, plan.messages[0]) {
			notSent("the batch no longer shares one recipe")
			return
		}
	}
	kind := agentkinds.InjectKind(plan.q.AgentKind)
	if err := agentkinds.CheckCreateKind(kind); err != nil {
		notSent("agent kind: " + err.Error())
		return
	}
	if aerr := r.cp.ProvidedRouteRefusal(ctx, d.MembershipID, plan.q.Route); aerr != nil {
		notSent("route: " + aerr.Message)
		return
	}
	identityID, ok, err := r.cp.Store().IdentityIDForMembership(ctx, d.MembershipID)
	if err != nil || !ok {
		notSent("the member is gone")
		return
	}
	res, aerr := r.cp.Resolve(ctx, identityID, d.MembershipID)
	if aerr != nil {
		notSent("resolve membership: " + aerr.Message)
		return
	}
	if on, err := r.cp.Store().GetTenantMemoQueues(ctx, res.MV.TenantID); err != nil || !on {
		notSent("memo queues are off for the tenant")
		return
	}
	if !r.wake(ctx, res, d) {
		return
	}
	if d.Auto && !r.autoAgentReports(ctx, res, d) {
		notSent("the Agent does not send the queue report, so nothing is fired into it by itself")
		return
	}
	if planHasReference(plan) {
		version := r.agentReferenceVersion(ctx, res, d)
		if version < agentsession.QueueRefsVersion {
			notSent("the Agent cannot show a reference, so a delivery that holds one is not sent to it")
			return
		}
		if forge && version < agentsession.QueueForgeRefsVersion {
			r.closeCreateRefusal(ctx, d, store.DeliveryClaimed, store.DeliveryRefusal{
				Status: http.StatusConflict, Code: "queue_forge_refs_unsupported",
				Message: "restart the workspace with an Agent that supports GitLab and Gitea / Forgejo references",
			})
			return
		}
	}
	if planHasCurator(plan) && !r.agentShowsTidy(ctx, res, d) {
		notSent("the Agent cannot take a derived message, so a delivery that holds one is not sent to it")
		return
	}
	if place, _ := memoQueuePlace(plan.c.Repo); place.space != "" && !r.agentRunsSpaces(ctx, res) {
		notSent("the Agent cannot start a run in a space, so a space's delivery is not sent to it")
		return
	}
	// The quota: the running sessions as the Agent counts them now, and, in the move to
	// sending below, every delivery whose session the count may not show yet.
	running, lim, countedAt := 0, 0, store.DeliveryTS(time.Now())
	if !r.cp.NativeRuntime() {
		lim = r.cp.SessionLimit(ctx, res)
	}
	if lim > 0 {
		n, err := r.cp.CountSessions(ctx, res.RT)
		if err != nil {
			notSent("count sessions: " + err.Error())
			return
		}
		running = n
	}
	if err := reserveDeliveryCreate(ctx, r.cp, res, d.ID); err != nil {
		notSent("reserve the key: " + err.Error())
		return
	}
	won, over, err := r.startSending(ctx, d, running, lim, countedAt)
	if err != nil || !won {
		// Lost to reconciliation (or another Control Plane's send): that writer owns it now.
		return
	}
	if over != "" {
		log.Printf("memo queue: delivery %s not sent: %s", d.ID, over)
		return
	}
	status, h, body, err := r.create(ctx, res, memoDeliveryCreateBody(d, plan))
	if err != nil {
		log.Printf("memo queue: delivery %s: create got no answer (%v); reconciliation settles it", d.ID, err)
		return
	}
	key := memoDeliveryKey(d.ID)
	outcome := ""
	if h.Get(agentsession.CreateKeyHeader) == key {
		outcome = h.Get(agentsession.CreateOutcomeHeader)
	}
	switch {
	case outcome == "created" && status >= 200 && status < 300 && sessionNameOf(body) != "":
		r.open(ctx, d, sessionNameOf(body))
	case outcome == "refused" && (status < 200 || status >= 300):
		log.Printf("memo queue: delivery %s: the Agent refused the create (%d %s)", d.ID, status, strings.TrimSpace(string(body)))
		if ref := queueCreateRefusal(status, body); ref != nil {
			ref.Recipe = memoRefusalRecipe(plan.q.AgentKind, plan.q.Model, plan.q.Effort, plan.q.Route)
			r.closeRefused(ctx, d, *ref)
			return
		}
		r.closeNotSent(ctx, d, store.DeliverySending)
	default:
		// An answer that does not carry the create's outcome: the Agent's own refusal of the
		// body before it took the key, or a proxy's error. Neither proves anything, but the
		// abandon answer does, now: not_created closes it as not sent, a create that began is
		// reported, and anything else is left to reconciliation.
		log.Printf("memo queue: delivery %s: create answered %d (outcome %q); asking the Agent", d.ID, status, outcome)
		cur := d
		cur.State = store.DeliverySending
		r.reconcileSending(ctx, &memoMemberView{res: res, liveOK: true}, cur)
	}
}

func planHasReference(p memoSendPlan) bool {
	for _, m := range p.messages {
		if m.RefKey != "" {
			return true
		}
	}
	return false
}

func planHasCurator(p memoSendPlan) bool {
	for _, m := range p.messages {
		if m.Provenance == store.MemoProvenanceCurator {
			return true
		}
	}
	return false
}

// agentShowsTidy checks the capability for a delivery that holds a derived message: the Agent
// must send the queueTidy marker. The answer is recorded on the queue (NoTidyAt), so that a fire
// leaves derived messages where they are while the Agent cannot take them.
func (r *QueueRunner) agentShowsTidy(ctx context.Context, res *Workspace, d store.MemoDelivery) bool {
	cctx, cancel := context.WithTimeout(ctx, AgentCallWait)
	defer cancel()
	env, err := r.cp.AgentSessions(cctx, res.RT)
	if err != nil {
		return false
	}
	at := ""
	if !env.ShowsTidy() {
		at = store.DeliveryTS(time.Now())
	}
	if err := r.cp.Store().SetMemoQueueNoTidy(ctx, d.QueueID, at); err != nil {
		log.Printf("memo queue: queue %s: note the Agent's tidy: %v", d.QueueID, err)
	}
	return env.ShowsTidy()
}

// agentReferenceVersion is the check of a delivery that holds a reference, made after the wake
// and before anything is reserved: the Agent must send the queueRefs marker. It records what it
// found on the queue, so that a fire leaves the references where they are while the Agent
// cannot show them. An Agent that does not answer is no evidence, and nothing is sent.
func (r *QueueRunner) agentReferenceVersion(ctx context.Context, res *Workspace, d store.MemoDelivery) int {
	cctx, cancel := context.WithTimeout(ctx, AgentCallWait)
	defer cancel()
	env, err := r.cp.AgentSessions(cctx, res.RT)
	if err != nil {
		return 0
	}
	at := ""
	if !env.ShowsReferences() {
		at = store.DeliveryTS(time.Now())
	}
	if err := r.cp.Store().SetMemoQueueNoRefs(ctx, d.QueueID, at); err != nil {
		log.Printf("memo queue: queue %s: note the Agent's references: %v", d.QueueID, err)
	}
	return env.QueueRefs
}

// agentRunsSpaces is the check of a space bucket's delivery, made after the wake and before
// anything is reserved: the Agent must send the queueSpace marker, or it would drop the space and
// start the run in home. An Agent that does not answer is no evidence, and nothing is sent.
func (r *QueueRunner) agentRunsSpaces(ctx context.Context, res *Workspace) bool {
	cctx, cancel := context.WithTimeout(ctx, AgentCallWait)
	defer cancel()
	env, err := r.cp.AgentSessions(cctx, res.RT)
	return err == nil && env.RunsSpaces()
}

// startSending moves a claimed delivery to sending, with the quota check in the same
// transaction: running sessions counted at countedAt, plus every other delivery of the member
// whose session that count may miss (sending, or sent or opened since). The membership lock
// orders two sends of one member, on any Control Plane, so the second sees the first. won is
// whether this send owns the delivery; over is set when the quota closed it as not sent.
func (r *QueueRunner) startSending(ctx context.Context, d store.MemoDelivery, running, lim int, countedAt string) (won bool, over string, err error) {
	wctx, cancel := memoWriteCtx(ctx)
	defer cancel()
	err = r.cp.Store().MemoTx(wctx, d.MembershipID, func(tx store.MemoTxOps) error {
		at := store.DeliveryTS(time.Now())
		to, outcome := store.DeliverySending, ""
		if lim > 0 {
			starting, err := tx.CountDeliveriesStartedSince(countedAt, d.ID)
			if err != nil {
				return err
			}
			if running+starting >= lim {
				to, outcome = store.DeliveryClosed, store.DeliveryNotSent
				over = fmt.Sprintf("concurrent session limit reached (%d running, %d starting, max %d)", running, starting, lim)
			}
		}
		ok, err := tx.MoveDelivery(d.ID, store.DeliveryClaimed, to, "", outcome, at)
		if err != nil || !ok {
			return err
		}
		won = true
		if to == store.DeliveryClosed {
			return tx.ReturnDeliveryMessages(d.ID)
		}
		return nil
	})
	return won && err == nil, over, err
}

// plan reads what a claimed delivery sends. ok is false when it is no longer claimed.
func (r *QueueRunner) plan(ctx context.Context, d store.MemoDelivery) (memoSendPlan, bool, error) {
	var p memoSendPlan
	claimed := false
	err := r.cp.Store().MemoTx(ctx, d.MembershipID, func(tx store.MemoTxOps) error {
		cur, ok, err := tx.GetDelivery(d.ID)
		if err != nil || !ok || cur.State != store.DeliveryClaimed {
			return err
		}
		claimed = true
		q, ok, err := tx.GetQueue(cur.QueueID)
		if err != nil || !ok {
			return err
		}
		c, ok, err := tx.GetCategory(cur.QueueID)
		if err != nil || !ok {
			return err
		}
		p.q, p.base, p.c = q, q, c
		rows, err := tx.ListMemosIn(c.Repo, c.Name)
		if err != nil {
			return err
		}
		byID := map[string]store.Memo{}
		for _, m := range rows {
			if m.DeliveryID == d.ID && m.State == store.MemoStateClaimed {
				byID[m.ID] = m
			}
		}
		for _, id := range cur.MessageIDs {
			if m, ok := byID[id]; ok {
				p.messages = append(p.messages, m)
			}
		}
		// The run uses the recipe its messages share (the claim batches only equal ones): the
		// category's settings with the first message's recipe over them.
		if len(p.messages) > 0 {
			p.q = memorecipe.WithRecipe(q, p.messages[0])
		}
		return nil
	})
	return p, claimed, err
}

// wake brings the workspace up and waits for the Agent, the schedule's path: the reaper
// keep-alive is taken before the wake, so a start that overruns cannot have its fresh
// container reclaimed under it. A failure here sent nothing, and closes the delivery as not
// sent. It reports whether the Agent is ready.
func (r *QueueRunner) wake(ctx context.Context, res *Workspace, d store.MemoDelivery) bool {
	if why := r.wakeAndWait(ctx, res); why != "" {
		log.Printf("memo queue: delivery %s not sent: %s", d.ID, why)
		r.closeNotSent(ctx, d, store.DeliveryClaimed)
		return false
	}
	return true
}

// wakeAndWait is the wake of a send and of a tidy run: the keep-alive first, then the start of a
// workspace that is not running, then the wait for the Agent. It answers why it failed, "" when
// the Agent is ready.
func (r *QueueRunner) wakeAndWait(ctx context.Context, res *Workspace) string {
	release, err := r.cp.TrackConnection(ctx, res.WS.ID)
	if err != nil {
		if errors.Is(err, agentsession.ErrWorkspaceStopping) {
			return "the workspace is stopping"
		}
		return "keep-alive: " + err.Error()
	}
	r.waker.ScheduleRelease(release)
	var wakeErr error
	if res.RT.State(ctx) != "running" {
		if aerr := r.waker.StartUnattended(ctx, res); aerr != nil {
			if aerr.Code == "quota_workspaces" {
				return "the tenant is at its running-workspace cap"
			}
			wakeErr = fmt.Errorf("wake: %s", aerr.Message)
		}
	}
	if err := r.waker.AwaitAgentReady(ctx, res.RT); err != nil {
		if wakeErr != nil {
			err = fmt.Errorf("%w (after %v)", err, wakeErr)
		}
		return "agent not ready: " + err.Error()
	}
	if wakeErr != nil {
		_ = r.cp.Store().SetWorkspaceState(ctx, res.WS.ID, "running")
		_ = r.cp.TouchWorkspace(ctx, res.WS.ID)
	}
	return ""
}

// reserveDeliveryCreate records the delivery's key on the Agent before its create is sent, so
// that abandon can later answer "not created" for it. Only an answer that names the key counts:
// an Agent without the route could never settle the key, and a create there could not be
// reconciled, so nothing is sent to it.
func reserveDeliveryCreate(ctx context.Context, cp CP, res *Workspace, deliveryID string) error {
	key := memoDeliveryKey(deliveryID)
	cctx, cancel := context.WithTimeout(ctx, AgentCallWait)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodPost,
		res.RT.Endpoint()+"/sessions-idempotency/"+url.PathEscape(key)+"/reserve", nil)
	if err != nil {
		return err
	}
	if res.RT.Token() != "" {
		req.Header.Set("Authorization", "Bearer "+res.RT.Token())
	}
	resp, err := cp.AgentRelayClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode != http.StatusOK || resp.Header.Get(agentsession.CreateKeyHeader) != key {
		return fmt.Errorf("the Agent answered %s without the key", resp.Status)
	}
	return nil
}

// create posts the session create. An error is no answer at all.
func (r *QueueRunner) create(ctx context.Context, res *Workspace, body []byte) (int, http.Header, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, res.RT.Endpoint()+"/sessions", bytes.NewReader(body))
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if res.RT.Token() != "" {
		req.Header.Set("Authorization", "Bearer "+res.RT.Token())
	}
	resp, err := r.cp.AgentClient().Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return 0, nil, nil, err
	}
	return resp.StatusCode, resp.Header, b, nil
}

// memoDeliveryCreate is the Agent's POST /sessions body for a queue fire (the Agent slice's
// contract, issue #4162). The Agent composes the first prompt from QueueDelivery.
type memoDeliveryCreate struct {
	Dir      string             `json:"dir"`
	Worktree bool               `json:"worktree"`
	Kind     string             `json:"kind"`
	Driver   string             `json:"driver"`
	Model    string             `json:"model"`
	Effort   string             `json:"effort"`
	Route    *memoDeliveryRoute `json:"route,omitempty"`
	// Space names the space a space bucket's sessions start in; Dir is then "" and Worktree
	// false, because the Agent refuses a space combined with either.
	Space              *memoDeliverySpace   `json:"space,omitempty"`
	SpendCapUSD        float64              `json:"spend_cap_usd"`
	IdempotencyKey     string               `json:"idempotency_key"`
	IdempotencyDurable bool                 `json:"idempotency_durable"`
	Source             string               `json:"source"`
	QueueDelivery      memoDeliveryEnvelope `json:"queue_delivery"`
	// WorkItem is the session's work item, so its branch name and link follow the rules of a
	// session started from a work item. Set only when the items carry exactly one reference
	// between them.
	WorkItem *memoDeliveryWorkItem `json:"work_item,omitempty"`
}

// memoDeliveryWorkItem is the Agent's session_create work_item: the same object a launch from a
// work item in the Console sends, without the title, type and labels, which a reference does not
// keep (the item is never copied).
type memoDeliveryWorkItem struct {
	Provider string `json:"provider"`
	Key      string `json:"key"`
	URL      string `json:"url,omitempty"`
}

// memoDeliverySpace is the Agent's session_create space target for an existing space.
type memoDeliverySpace struct {
	Folder string `json:"folder"`
}

type memoDeliveryRoute struct {
	Route string `json:"route"`
}

type memoDeliveryEnvelope struct {
	ID          string             `json:"id"`
	Queue       string             `json:"queue"`
	Label       string             `json:"label"`
	Instruction string             `json:"instruction"`
	Items       []memoDeliveryItem `json:"items"`
}

type memoDeliveryItem struct {
	// Reference is the work item the message points at, absent for none. Only an Agent that
	// sends the queueRefs marker is ever given one.
	Reference      *memoRefWire     `json:"reference,omitempty"`
	ID             string           `json:"id"`
	Kind           string           `json:"kind"`
	Body           string           `json:"body"`
	RefPath        string           `json:"refPath"`
	Attachments    []memoAttachment `json:"attachments"`
	Provenance     string           `json:"provenance"`
	Producer       string           `json:"producer"`
	ProducerOrigin string           `json:"producerOrigin"`
	// SourceProvenance and DerivedFrom are set on a curator item only: the provenance of the notes a
	// tidy run derived it from, and how many there were. Producer and ProducerOrigin are theirs.
	SourceProvenance string `json:"sourceProvenance,omitempty"`
	DerivedFrom      int    `json:"derivedFrom,omitempty"`
}

// memoDeliveryCreateBody builds the create. A queue with a repository gets a new worktree off
// it unless its settings say otherwise: two sessions in one working copy corrupt each other.
// A space has no repository to branch, so its sessions start in the space itself whatever the
// setting says. The common bucket has neither, so its sessions start where the Agent starts them.
func memoDeliveryCreateBody(d store.MemoDelivery, p memoSendPlan) []byte {
	place, _ := memoQueuePlace(p.c.Repo)
	kind := agentkinds.InjectKind(p.q.AgentKind)
	body := memoDeliveryCreate{
		Dir: place.dir, Worktree: p.q.Worktree && place.dir != "", Kind: kind, Driver: agentkinds.InjectDriver(kind),
		Model: p.q.Model, Effort: p.q.Effort, SpendCapUSD: p.q.SpendCapUSD,
		IdempotencyKey: memoDeliveryKey(d.ID), IdempotencyDurable: true, Source: "queue",
		QueueDelivery: memoDeliveryEnvelope{ID: d.ID, Queue: p.c.ID, Label: p.c.Repo + "/" + p.c.Name,
			Instruction: p.q.Instruction, Items: make([]memoDeliveryItem, 0, len(p.messages))},
	}
	if place.space != "" {
		body.Space = &memoDeliverySpace{Folder: place.space}
	}
	if p.q.Route != "" {
		body.Route = &memoDeliveryRoute{Route: p.q.Route}
	}
	refs := 0
	var item *memoDeliveryWorkItem
	for _, m := range p.messages {
		atts := parseMemoAttachments(m.Attachments)
		if atts == nil {
			atts = []memoAttachment{}
		}
		it := memoDeliveryItem{ID: m.ID, Kind: m.Kind, Body: m.Body,
			RefPath: m.RefPath, Attachments: atts, Provenance: memoEffectiveProvenance(m), Producer: m.Producer,
			ProducerOrigin: m.ProducerOrigin, Reference: memoRefToWire(m)}
		if m.Provenance == store.MemoProvenanceCurator {
			it.SourceProvenance, it.DerivedFrom = m.SourceProvenance, len(decodeIDs(m.DerivedFrom))
		}
		body.QueueDelivery.Items = append(body.QueueDelivery.Items, it)
		if m.RefKey != "" {
			refs++
			item = &memoDeliveryWorkItem{Provider: m.RefProvider, Key: m.RefKey}
			if memoref.IsForge(m.RefProvider) {
				item.URL = m.RefURL
			}
		}
	}
	if refs == 1 {
		body.WorkItem = item
	}
	b, _ := json.Marshal(body)
	return b
}
