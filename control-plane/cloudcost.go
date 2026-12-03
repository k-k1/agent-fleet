// cloudcost.go — the AWS invoice, attributed per member by cost allocation tag
// (docs/log/67, ADR 0048).
//
// This is NOT usage.go. That one samples workspace occupancy in seconds and exists on
// every runtime; this one reads real money out of Cost Explorer and exists only where
// there is a bill. Keeping them apart is the whole design decision: an estimate derived
// from "seconds × an operator-declared unit price" would go stale silently the first
// time instance types or prices changed, and then the Console would show two costs that
// disagree (decision 2).
//
// Three properties drive everything here:
//
//   - Cost Explorer charges $0.01 PER REQUEST. So the Console never calls it; a poller
//     writes days into cloud_cost_daily and every API reads the table (decision 7).
//   - Recent days are `Estimated` and keep moving for about a day. So the poller
//     re-fetches a trailing window and REPLACES those days rather than accumulating.
//   - Days before the first stored row are not "zero", they are unknowable here. Once a
//     day has left the trailing window the poller never re-reads it, so a backfill the
//     management account runs in AWS after that does not reach the store. The API has to
//     be able to say which is which, because a confident zero here is a lie that never
//     corrects itself.
package main

import (
	"context"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/costexplorer"
	cetypes "github.com/aws/aws-sdk-go-v2/service/costexplorer/types"
	"github.com/k-k1/agent-fleet/control-plane/internal/runtime"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// costMicro is the fixed-point scale for money. Amounts are integers of one millionth
// of the billing currency: Cost Explorer returns strings like "0.0002819758", and a
// month of per-member-per-service rows summed as float64 does not add up to the
// invoice. Money that does not add up is worse than no money at all.
const costMicro = 1_000_000

// The cost allocation tag keys are owned by the adapters (runtime.EC2Tag*). Cost Explorer
// wants the bare key in GroupBy but answers with "af-membership$<value>" (empty value when
// untagged) — spell that in two places and the two drift apart silently.

// costExplorerAPI is the one call this file makes, as a port so the poller is testable
// without AWS (and so nobody adds a second $0.01 call by accident).
type costExplorerAPI interface {
	GetCostAndUsage(context.Context, *costexplorer.GetCostAndUsageInput, ...func(*costexplorer.Options)) (*costexplorer.GetCostAndUsageOutput, error)
	// The two below keep the cost allocation tags switched on (cost_tags.go). They are
	// on the same port because they share the client, the cadence and the failure mode:
	// no permission here looks exactly like "this deployment spent nothing".
	ListCostAllocationTags(context.Context, *costexplorer.ListCostAllocationTagsInput, ...func(*costexplorer.Options)) (*costexplorer.ListCostAllocationTagsOutput, error)
	UpdateCostAllocationTagsStatus(context.Context, *costexplorer.UpdateCostAllocationTagsStatusInput, ...func(*costexplorer.Options)) (*costexplorer.UpdateCostAllocationTagsStatusOutput, error)
}

// cloudCostPoller pulls a trailing window out of Cost Explorer on a slow tick and lands
// it in the store. Modelled on usageSampler next door, with one deliberate difference:
// this one costs money to run, so the interval is hours and the window is small.
type cloudCostPoller struct {
	mgr      *manager
	ce       costExplorerAPI
	interval time.Duration
	// window is how many trailing days are re-fetched each run. It has to cover Cost
	// Explorer's restatement lag (~24h) with room to spare, but every extra day is
	// pure cost in the same single request, so it is days and not weeks.
	window int
	now    func() time.Time
	// lastErr is what the API reports when the poller cannot reach CE at all — an
	// AccessDenied here means the role's effective permissions or the account's Cost
	// Explorer settings keep it out (not launched, member accounts not allowed, an SCP
	// or permissions boundary), and the Console must say that instead of drawing an
	// empty chart.
	lastErr atomic.Value // string
	lastRun atomic.Value // string
	// tagState is the last cost-allocation-tag activation result (costTagState).
	// Read by the API so the Console can say "this axis is not switched on yet"
	// instead of drawing a zero.
	tagState atomic.Value // costTagState
}

// lastError is the poller's most recent failure, or "". Read by the API so an
// AccessDenied (Cost Explorer unavailable to this account) reaches the screen
// instead of looking like "nothing was spent".
func (p *cloudCostPoller) lastError() string {
	v, _ := p.lastErr.Load().(string)
	return v
}

func newCloudCostPoller(mgr *manager, ce costExplorerAPI, interval time.Duration, window int) *cloudCostPoller {
	return &cloudCostPoller{mgr: mgr, ce: ce, interval: interval, window: window, now: time.Now}
}

// startCloudCostPoller attaches the poller when this deployment has an AWS bill, and
// does nothing otherwise. The gate is the runtime's own declaration (CostProfile), not
// an operator switch: a docker deployment has no invoice, and there is nothing to
// configure about that.
//
// Cost Explorer is a global service and only answers in us-east-1, regardless of
// where the workspaces run. Pointing it at the deployment region returns nothing and
// looks exactly like "no spend".
//
// On by default, and no switch of its own: ADR 0044 decision 3 is the precedent — a
// feature shipped off by default never fired once. The cost here is ~$1.2/month of Cost
// Explorer requests, and a deployment that does not want the CP reading its bill
// withholds the IAM permission, which the poller reports rather than hides.
// AF_CLOUD_COST_INTERVAL=0 still stops the loop, like every other CP interval that is
// read with intervalOff.
func startCloudCostPoller(ctx context.Context, mgr *manager) {
	if !mgr.cloudCostProfile().Available {
		return
	}
	iv := intervalOff(os.Getenv("AF_CLOUD_COST_INTERVAL"), 6*time.Hour)
	if iv <= 0 {
		log.Printf("cloud cost: disabled (AF_CLOUD_COST_INTERVAL=0)")
		return
	}
	ac, err := awsConfigFor(ctx, "us-east-1")
	if err != nil {
		log.Printf("cloud cost: no AWS config, cost view will stay empty: %v", err)
		return
	}
	p := newCloudCostPoller(mgr, costexplorer.NewFromConfig(ac), iv, runtime.EnvInt("AF_CLOUD_COST_WINDOW_DAYS", 7))
	mgr.costPoller = p
	go p.run(ctx)
}

func (p *cloudCostPoller) run(ctx context.Context) {
	log.Printf("cloud cost poller: interval=%s window=%dd (Cost Explorer costs $0.01/request)", p.interval, p.window)
	// One immediate pass so a fresh CP does not show an empty screen for six hours.
	p.pollOnce(ctx)
	t := time.NewTicker(p.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			p.pollOnce(ctx)
		}
	}
}

func (p *cloudCostPoller) pollOnce(ctx context.Context) {
	// Before reading the bill, make sure the axes are switched on. Not a one-shot at
	// boot: AWS cannot activate a key it has not discovered yet, so this retries on the
	// same tick until each one lands (cost_tags.go).
	p.ensureCostTagsActive(ctx)
	rows, days, err := p.fetch(ctx)
	p.lastRun.Store(p.now().UTC().Format(time.RFC3339))
	if err != nil {
		p.lastErr.Store(err.Error())
		log.Printf("cloud cost: %v", err)
		return
	}
	p.lastErr.Store("")
	// When the activation state cannot be read (a linked account, where only the payer
	// can see it), the result just fetched is itself the evidence — see noteAttribution
	// in cost_tags.go.
	p.noteAttribution(rows)
	if err := p.mgr.store.PutCloudCost(ctx, days, rows); err != nil {
		log.Printf("cloud cost: storing %d rows: %v", len(rows), err)
		return
	}
	log.Printf("cloud cost: %d rows over %d days", len(rows), len(days))
	p.pollRoles(ctx)
}

// pollRoles fetches and stores the second cut — the shared bucket by af-role.
//
// Separate from the pass above, and deliberately AFTER it: this is the request that can be
// dropped. If it fails, the per-member view is already stored and the shared card simply
// falls back to its service breakdown; the reverse (letting a by-role failure abort the
// invoice everyone is charged from) would be the wrong way round.
func (p *cloudCostPoller) pollRoles(ctx context.Context) {
	rows, days, err := p.fetchByRole(ctx)
	if err != nil {
		// Not stored in lastErr: that field is what the Console prints next to the
		// numbers, and this cut is an extra breakdown, not the numbers.
		log.Printf("cloud cost by role: %v", err)
		return
	}
	if err := p.mgr.store.PutCloudCostByRole(ctx, days, rows); err != nil {
		log.Printf("cloud cost by role: storing %d rows: %v", len(rows), err)
		return
	}
	log.Printf("cloud cost by role: %d rows over %d days", len(rows), len(days))
}

// fetch asks Cost Explorer for the trailing window in ONE request, grouped by
// (af-membership, service).
//
// Two axes is Cost Explorer's hard maximum for GroupBy, and this is the pair that
// answers both questions at once: who, and what for. Both metrics come back in the same
// request too — extra metrics are free, extra requests are not.
//
// `End` is EXCLUSIVE in the Cost Explorer API. Passing today as End means today is
// not in the answer; the window therefore runs to tomorrow so the (estimated, moving)
// current day is included and refreshed on every pass.
func (p *cloudCostPoller) fetch(ctx context.Context) ([]store.CloudCostRow, []string, error) {
	now := p.now().UTC()
	start := now.AddDate(0, 0, -(p.window - 1)).Format(usageDayFmt)
	end := now.AddDate(0, 0, 1).Format(usageDayFmt)

	tenants, err := p.tenantByMembership(ctx)
	if err != nil {
		return nil, nil, err
	}
	// Reserved memberships (the bake's seed and probe) count as shared infrastructure.
	// If the set cannot be resolved we simply do not fold; ingestion continues.
	system, err := p.mgr.systemMembershipIDs(ctx)
	if err != nil {
		log.Printf("cloud cost: system memberships could not be resolved, not folding: %v", err)
	}

	var rows []store.CloudCostRow
	seen := map[string]bool{}
	var page *string
	for {
		out, err := p.ce.GetCostAndUsage(ctx, &costexplorer.GetCostAndUsageInput{
			TimePeriod:    &cetypes.DateInterval{Start: aws.String(start), End: aws.String(end)},
			Granularity:   cetypes.GranularityDaily,
			Metrics:       []string{"UnblendedCost", "AmortizedCost"},
			NextPageToken: page,
			GroupBy: []cetypes.GroupDefinition{
				{Type: cetypes.GroupDefinitionTypeTag, Key: aws.String(runtime.EC2TagMembership)},
				{Type: cetypes.GroupDefinitionTypeDimension, Key: aws.String("SERVICE")},
			},
		})
		if err != nil {
			return nil, nil, fmt.Errorf("cost explorer (%s..%s): %w", start, end, err)
		}
		for _, r := range out.ResultsByTime {
			day := aws.ToString(r.TimePeriod.Start)
			seen[day] = true
			estimated := r.Estimated
			for _, g := range r.Groups {
				row, ok := costRowFrom(day, estimated, g, tenants)
				if ok {
					rows = append(rows, row)
				}
			}
		}
		if out.NextPageToken == nil || aws.ToString(out.NextPageToken) == "" {
			break
		}
		page = out.NextPageToken
	}
	days := make([]string, 0, len(seen))
	for d := range seen {
		days = append(days, d)
	}
	return foldSystemMemberships(rows, system), days, nil
}

// foldSystemMemberships moves the reserved memberships' spend into the SHARED bucket
// (ADR 0048 decision 12). The golden bake's seed and probe are built by the product's ordinary
// Start path, so their workspaces carry `af-membership` like anybody's — and they are not
// anybody. Their money is the deployment keeping its own snapshot warm.
//
// Why the tag is not simply left off at creation instead: `af-membership` is not only a
// cost allocation key, it is the matching key the runtime uses to find a membership's EFS
// access point and home volume again (ensureAccessPoint and friends in
// runtime_ecs_ec2_start.go and runtime_ecs_ec2_release.go).
// An empty value there would either fail to match or collide with the next untagged
// resource. So the tag is written exactly as the product writes it, and the fold happens
// here, at ingest.
//
// The sum is NOT optional. PutCloudCost replaces `(day, membership_id, service)`
// wholesale (ON CONFLICT ... DO UPDATE SET unblended=excluded.unblended), so once two
// groups fold onto the same key, the second write would DELETE the first one's money
// rather than add to it. Cost Explorer hands us the seed and the untagged shared line as
// two separate groups of the same (day, service) all the time.
func foldSystemMemberships(rows []store.CloudCostRow, system map[string]bool) []store.CloudCostRow {
	if len(system) == 0 {
		return rows
	}
	type key struct{ day, membership, service string }
	out := make([]store.CloudCostRow, 0, len(rows))
	at := map[key]int{}
	for _, row := range rows {
		if system[row.MembershipID] {
			row.MembershipID = ""
			row.TenantID = "" // the shared bucket has no tenant: it stays out of per-tenant views
		}
		k := key{row.Day, row.MembershipID, row.Service}
		if i, ok := at[k]; ok {
			out[i].Unblended += row.Unblended
			out[i].Amortized += row.Amortized
			// If either side is still estimated, so is the sum.
			out[i].Estimated = out[i].Estimated || row.Estimated
			continue
		}
		at[k] = len(out)
		out = append(out, row)
	}
	return out
}

// fetchByRole asks Cost Explorer for the SAME window and the SAME money, cut by what it
// was for instead of by whose it was: one more request, grouped by (af-role, service) and
// filtered to exactly the line items that make up the shared bucket.
//
// Why a second request at all. Cost Explorer's GroupBy takes two axes and no more, and the
// first pass has already spent both on (af-membership, service). Nothing derives this from
// what is already stored — an engine's GPU hours and an unclaimed slot's are both
// "Amazon EC2 - Compute" with an empty membership, and no arithmetic on that table can tell
// them apart. It doubles this feature's Cost Explorer bill from ~$1.2 to ~$2.4 a month.
//
// The FILTER is what makes the two tables safe to show on one screen. Without it, a slot a
// member is holding would appear both in their attributed total and under role `slot`, and
// the shared card would add up to more than the shared bucket. With it, the row set here is
// the row set the other pass stored with an empty membership:
//
//   - af-membership ABSENT — the shared bucket proper.
//   - OR af-membership EQUALS one of the reserved system memberships — the golden bake's
//     seed and probe, which carry the tag like anybody but are the deployment keeping its
//     own snapshot warm, and which foldSystemMemberships moves into shared at ingest. When
//     that set cannot be resolved the branch is dropped rather than guessed, and the two
//     totals differ by the seed's spend instead of by everything.
func (p *cloudCostPoller) fetchByRole(ctx context.Context) ([]store.CloudCostRoleRow, []string, error) {
	now := p.now().UTC()
	start := now.AddDate(0, 0, -(p.window - 1)).Format(usageDayFmt)
	end := now.AddDate(0, 0, 1).Format(usageDayFmt)

	system, err := p.mgr.systemMembershipIDs(ctx)
	if err != nil {
		log.Printf("cloud cost by role: system memberships could not be resolved, their spend "+
			"will be missing from the by-role total: %v", err)
	}
	filter := sharedBucketFilter(system)
	var rows []store.CloudCostRoleRow
	seen := map[string]bool{}
	var page *string
	for {
		out, err := p.ce.GetCostAndUsage(ctx, &costexplorer.GetCostAndUsageInput{
			TimePeriod:    &cetypes.DateInterval{Start: aws.String(start), End: aws.String(end)},
			Granularity:   cetypes.GranularityDaily,
			Metrics:       []string{"UnblendedCost", "AmortizedCost"},
			NextPageToken: page,
			// The same expression on every page: a filter that changed mid-pagination
			// would silently answer a different question for the later days.
			Filter: filter,
			GroupBy: []cetypes.GroupDefinition{
				{Type: cetypes.GroupDefinitionTypeTag, Key: aws.String(runtime.EC2TagRole)},
				{Type: cetypes.GroupDefinitionTypeDimension, Key: aws.String("SERVICE")},
			},
		})
		if err != nil {
			return nil, nil, fmt.Errorf("cost explorer by role (%s..%s): %w", start, end, err)
		}
		for _, r := range out.ResultsByTime {
			day := aws.ToString(r.TimePeriod.Start)
			seen[day] = true
			for _, g := range r.Groups {
				if row, ok := costRoleRowFrom(day, r.Estimated, g); ok {
					rows = append(rows, row)
				}
			}
		}
		if out.NextPageToken == nil || aws.ToString(out.NextPageToken) == "" {
			break
		}
		page = out.NextPageToken
	}
	days := make([]string, 0, len(seen))
	for d := range seen {
		days = append(days, d)
	}
	return rows, days, nil
}

// sharedBucketFilter builds the Cost Explorer expression that selects the shared bucket:
// everything without an af-membership, plus the reserved memberships that are folded into
// shared at ingest.
//
// The Or is dropped when there is nothing to add to it. Cost Explorer rejects a Tags filter
// with an empty Values list, and an Or with one branch is the branch — sending either shape
// would fail the whole request over a deployment that simply has no golden bake yet.
func sharedBucketFilter(system map[string]bool) *cetypes.Expression {
	absent := &cetypes.Expression{Tags: &cetypes.TagValues{
		Key:          aws.String(runtime.EC2TagMembership),
		MatchOptions: []cetypes.MatchOption{cetypes.MatchOptionAbsent},
	}}
	if len(system) == 0 {
		return absent
	}
	ids := make([]string, 0, len(system))
	for id := range system {
		ids = append(ids, id)
	}
	sort.Strings(ids) // a map's order would make the request (and its tests) non-deterministic
	return &cetypes.Expression{Or: []cetypes.Expression{
		*absent,
		{Tags: &cetypes.TagValues{
			Key:          aws.String(runtime.EC2TagMembership),
			Values:       ids,
			MatchOptions: []cetypes.MatchOption{cetypes.MatchOptionEquals},
		}},
	}}
}

// costRoleRowFrom turns one by-role Cost Explorer group into a stored row.
//
// Unlike costRowFrom, an EMPTY role is kept and is not an error: "af-role$" with nothing
// after it is NAT, the load balancer, RDS, DNS and tax — the part of the bill that carries
// no role and never can. Dropping it would leave the shared card unable to say what the
// residual is, which is the number a reader most wants next to the engine's.
func costRoleRowFrom(day string, estimated bool, g cetypes.Group) (store.CloudCostRoleRow, bool) {
	if len(g.Keys) < 2 {
		return store.CloudCostRoleRow{}, false
	}
	role := strings.TrimPrefix(g.Keys[0], runtime.EC2TagRole+"$")
	if role == g.Keys[0] {
		// Not the key we asked for — refuse rather than guess, exactly as costRowFrom does.
		return store.CloudCostRoleRow{}, false
	}
	unblended, currency := costAmount(g.Metrics["UnblendedCost"])
	amortized, _ := costAmount(g.Metrics["AmortizedCost"])
	if unblended == 0 && amortized == 0 {
		return store.CloudCostRoleRow{}, false
	}
	return store.CloudCostRoleRow{
		Day: day, Role: role, Service: g.Keys[1],
		Unblended: unblended, Amortized: amortized,
		Currency: currency, Estimated: estimated,
	}, true
}

// costRowFrom turns one Cost Explorer group into a stored row, or reports that it is not
// worth storing.
//
// The group keys arrive as ["af-membership$<value>", "<Service>"]. An untagged line item
// yields "af-membership$" with nothing after the separator — that is the SHARED bucket,
// and it is the majority of the bill, so it is stored deliberately rather than dropped.
//
// Zero-amount groups are skipped: Cost Explorer returns a row for every service it knows
// about, most of them 0, and keeping them would bloat the table and the response for no
// information.
func costRowFrom(day string, estimated bool, g cetypes.Group, tenants map[string]string) (store.CloudCostRow, bool) {
	if len(g.Keys) < 2 {
		return store.CloudCostRow{}, false
	}
	membership := strings.TrimPrefix(g.Keys[0], runtime.EC2TagMembership+"$")
	if membership == g.Keys[0] {
		// Not the tag key we asked for — refuse rather than guess. A silently
		// mis-parsed key would attribute everyone's cost to one fictional member.
		return store.CloudCostRow{}, false
	}
	unblended, currency := costAmount(g.Metrics["UnblendedCost"])
	amortized, _ := costAmount(g.Metrics["AmortizedCost"])
	if unblended == 0 && amortized == 0 {
		return store.CloudCostRow{}, false
	}
	return store.CloudCostRow{
		Day: day, MembershipID: membership, TenantID: tenants[membership],
		Service: g.Keys[1], Unblended: unblended, Amortized: amortized,
		Currency: currency, Estimated: estimated,
	}, true
}

// costAmount parses one Cost Explorer metric into micro-units of its own currency.
// The currency is passed through verbatim and never converted (decision 6) — a converted
// number is no longer the invoice, and the rate would have to come from somewhere that
// nobody would remember to update.
func costAmount(m cetypes.MetricValue) (int64, string) {
	v, err := strconv.ParseFloat(aws.ToString(m.Amount), 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, aws.ToString(m.Unit)
	}
	return int64(math.Round(v * costMicro)), aws.ToString(m.Unit)
}

// tenantByMembership maps each membership to its tenant so a stored row can be scoped
// without a join at read time.
//
// This resolves what the CP knows TODAY. A membership deleted since the spend
// happened has no tenant here, so its money lands with an empty tenant_id and stops
// appearing in tenant-scoped views — correct, if unobvious: that spend is no longer
// anyone's to see, and inventing a tenant for it would put a stranger's cost into a
// tenant_admin's screen.
func (p *cloudCostPoller) tenantByMembership(ctx context.Context) (map[string]string, error) {
	tenants, err := p.mgr.store.ListTenants(ctx)
	if err != nil {
		return nil, fmt.Errorf("list tenants: %w", err)
	}
	out := map[string]string{}
	for _, t := range tenants {
		wss, err := p.mgr.store.ListWorkspaces(ctx, t.ID)
		if err != nil {
			return nil, fmt.Errorf("list workspaces (%s): %w", t.Slug, err)
		}
		for _, ws := range wss {
			out[ws.MembershipID] = ws.TenantID
		}
	}
	return out, nil
}

// --- API ---

// cloudCostMeta is what every cost response carries so the reader can tell an honest
// zero from a gap. None of it is decoration: without `first_day` a member looking at
// last month sees $0.00 and concludes their workspace was free.
type cloudCostMeta struct {
	Currency string `json:"currency"`
	// FirstDay / LastDay is the coverage that actually exists in the store. Anything
	// before FirstDay predates cost allocation being switched on and can never be
	// recovered — activation is not retroactive.
	FirstDay string `json:"first_day,omitempty"`
	LastDay  string `json:"last_day,omitempty"`
	// Estimated marks that the window includes days Cost Explorer has not finalised.
	Estimated bool `json:"estimated"`
	// LagHours is the delay to state next to the numbers rather than in a footnote.
	LagHours int `json:"lag_hours"`
	// Error is a poller failure surfaced to the reader — an AccessDenied means Cost
	// Explorer is unavailable to this account, which looks exactly like "we spent
	// nothing" if it is swallowed.
	Error string `json:"error,omitempty"`
	// Profile lets one response answer "should this screen exist" too.
	Profile runtime.CostProfile `json:"profile"`
	// Tags is which cost allocation axes are actually switched on. A key still
	// `pending` means AWS has not discovered it yet and spend on that axis is missing
	// — and will stay missing, because activation is not retroactive.
	Tags costTagState `json:"tags"`
}

const cloudCostLagHours = 24

func (a adminAPI) cloudCostMeta(ctx context.Context, rows []store.CloudCostRow) cloudCostMeta {
	m := cloudCostMeta{LagHours: cloudCostLagHours, Profile: a.mgr.cloudCostProfile()}
	if first, last, err := a.mgr.store.CloudCostDays(ctx); err == nil {
		m.FirstDay, m.LastDay = first, last
	}
	if a.mgr.costPoller != nil {
		m.Error = a.mgr.costPoller.lastError()
		m.Tags = a.mgr.costPoller.costTags()
	}
	for _, r := range rows {
		if r.Currency != "" {
			m.Currency = r.Currency
		}
		if r.Estimated {
			m.Estimated = true
		}
	}
	return m
}

// cloudCostDay is one point on the member's chart.
type cloudCostDay struct {
	Day       string `json:"day"`
	Unblended int64  `json:"unblended_micro"`
	Estimated bool   `json:"estimated"`
}

// cloudCostService is one row of the "what for" breakdown.
type cloudCostService struct {
	Service   string `json:"service"`
	Unblended int64  `json:"unblended_micro"`
}

// cloudCostRole is one row of the shared bucket's by-role breakdown: an af-role value, the
// group it belongs to, and its money. Both identifiers are stable keys the Console
// translates — never prose, and never an AWS service name.
type cloudCostRole struct {
	Role      string `json:"role"`
	Group     string `json:"group"`
	Unblended int64  `json:"unblended_micro"`
}

// cloudCostGroup is the same money one level up: the four things the shared bill is made
// of. This is what answers "how much are the engines costing us", which the service
// breakdown structurally cannot — an engine's GPU hours and an unclaimed slot's are the
// same AWS service.
type cloudCostGroup struct {
	Group     string `json:"group"`
	Unblended int64  `json:"unblended_micro"`
}

// sharedRoleBreakdown aggregates the by-role rows into the two levels the shared card
// draws. Both are computed here rather than in the Console so that the group a role
// belongs to has exactly one definition (runtime.CostRoleGroup) and the two levels can
// never disagree about a total.
func sharedRoleBreakdown(rows []store.CloudCostRoleRow) ([]cloudCostRole, []cloudCostGroup) {
	byRole := map[string]int64{}
	byGroup := map[string]int64{}
	for _, r := range rows {
		byRole[r.Role] += r.Unblended
		byGroup[runtime.CostRoleGroup(r.Role)] += r.Unblended
	}
	roles := make([]cloudCostRole, 0, len(byRole))
	for role, v := range byRole {
		roles = append(roles, cloudCostRole{Role: role, Group: runtime.CostRoleGroup(role), Unblended: v})
	}
	sort.Slice(roles, func(i, j int) bool { return roles[i].Unblended > roles[j].Unblended })
	groups := make([]cloudCostGroup, 0, len(byGroup))
	for g, v := range byGroup {
		groups = append(groups, cloudCostGroup{Group: g, Unblended: v})
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i].Unblended > groups[j].Unblended })
	return roles, groups
}

// myCloudCost (GET /api/cost/me?from=&to=) — the signed-in member's OWN attributed
// spend, and nothing else.
//
// This number is NOT "what this person costs". It is the spend that carries their
// membership tag, which on the reference deployment is about a fifth of the bill; the
// shared majority (NAT, DNS, load balancer, database, idle pool) is not divided and is
// not included. The Console is required to label it that way (ADR 0048 decision 4), and the
// response deliberately does not expose a deployment total that could be subtracted to
// infer anyone else's.
func (a adminAPI) myCloudCost(w http.ResponseWriter, r *http.Request, _ store.Identity, mv store.MembershipView) {
	a.oneMemberCloudCost(w, r, mv.MembershipID)
}

// memberCloudCost (GET /api/admin/tenants/{slug}/members/{key}/cost?from=&to=) — one
// member's attributed spend, for the admin looking at that member's detail page.
//
// It answers a question the per-member list cannot: the list carries a total per member
// and nothing else, so "is this person's slot running every day including weekends" and
// "is it the home volume or the slot hours" are not derivable from it. Those two
// readings are the reason this belongs next to the stop / disk-quota buttons.
//
// Same body as /api/cost/me on purpose — one aggregation, one shape, so the Console
// can render both with the same component and the two can never drift apart.
//
// The store lookup is scoped by MEMBERSHIP ONLY, deliberately: tenantAdminFor plus
// resolveMember have already proved this member belongs to this tenant, and passing the
// tenant as well would hide spend whose row lost its tenant_id — which happens to anyone
// whose workspace was destroyed (tenantByMembership resolves what exists TODAY). That
// would put a confident $0.00 on the screen of a member who did spend.
func (a adminAPI) memberCloudCost(w http.ResponseWriter, r *http.Request) {
	if _, _, ok := a.tenantAdminFor(w, r, r.PathValue("slug")); !ok {
		return
	}
	mem, _, _, aerr := a.resolveMember(r, r.PathValue("slug"), r.PathValue("key"))
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	a.oneMemberCloudCost(w, r, mem.ID)
}

// oneMemberCloudCost is the shared body of the two endpoints above: the days, the
// services and the total for exactly one membership.
//
// Rows for the SHARED bucket carry an empty membership_id, so filtering by a real
// membership excludes them by construction. That is what keeps a tenant_admin from
// seeing the deployment's own infrastructure bill here (ADR 0048 decision 4) — it is not a
// field this handler has to remember to omit.
func (a adminAPI) oneMemberCloudCost(w http.ResponseWriter, r *http.Request, membershipID string) {
	from, to, aerr := usageRange(r)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	months, aerr := monthsParam(r)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	rows, err := a.mgr.store.ListCloudCost(r.Context(), "", membershipID, from, to)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	byDay := map[string]*cloudCostDay{}
	byService := map[string]int64{}
	var total int64
	for _, row := range rows {
		d, ok := byDay[row.Day]
		if !ok {
			d = &cloudCostDay{Day: row.Day}
			byDay[row.Day] = d
		}
		d.Unblended += row.Unblended
		d.Estimated = d.Estimated || row.Estimated
		byService[row.Service] += row.Unblended
		total += row.Unblended
	}
	meta := a.cloudCostMeta(r.Context(), rows)
	resp := map[string]any{
		"from": from, "to": to,
		"total_micro": total,
		"days":        sortedCostDays(byDay),
		"services":    sortedCostServices(byService),
		"meta":        meta,
	}
	if months > 0 {
		sp := newMonthSpan(months, monthsNow())
		mrows, err := a.mgr.store.ListCloudCost(r.Context(), "", membershipID, sp.From, sp.To)
		if err != nil {
			writeAPIErr(w, internalErr(err))
			return
		}
		resp["monthly"] = monthlyCost(mrows, sp, meta.FirstDay, false, nil)
	}
	writeJSON(w, http.StatusOK, resp)
}

// cloudCost (GET /api/admin/cloud-cost?from=&to=&tenant=&months=&member_limit=) — per-member
// totals for an admin; months=N adds `monthly` and the per-member `monthly_members`.
//
// The SHARED bucket is super_admin only. It is the deployment's own infrastructure
// bill (ALB, RDS, Route53, NAT, the CP's own task), which is information about the
// deployment rather than about a tenant — handing it to a tenant_admin would be reading
// outside their tenant, the same line ADR 0043 decision 24/25 draws.
//
// Reserved memberships (system_tenant.go) are folded into SHARED here as well. Ingestion
// folds them too, but only within the trailing window (7 days by default); older rows
// still carry their membership. Without this, a past month shows a "member" called
// af-golden-seed in the list.
func (a adminAPI) cloudCost(w http.ResponseWriter, r *http.Request) {
	tenantID, ok := a.tenantScope(w, r)
	if !ok {
		return
	}
	from, to, aerr := usageRange(r)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	months, aerr := monthsParam(r)
	if aerr != nil {
		writeAPIErr(w, aerr)
		return
	}
	totals, err := a.mgr.store.CloudCostTotals(r.Context(), tenantID, from, to)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	// If the set cannot be resolved we just do not fold — not worth failing the cost
	// view over.
	system, sysErr := a.mgr.systemMembershipIDs(r.Context())
	deploymentWide := tenantID == "" // tenantScope already proved super_admin for this
	members := make([]map[string]any, 0, len(totals))
	var sharedMicro int64
	var sharedSeen bool
	var attributed int64
	for i := range totals {
		t := totals[i]
		if t.MembershipID == "" || system[t.MembershipID] {
			sharedMicro += t.Unblended
			sharedSeen = true
			continue
		}
		attributed += t.Unblended
		members = append(members, map[string]any{
			"tenant": t.TenantSlug, "membership_id": t.MembershipID,
			"user_key": t.UserKey, "email": t.Email,
			"unblended_micro": t.Unblended, "amortized_micro": t.Amortized,
		})
	}
	rows, err := a.mgr.store.ListCloudCost(r.Context(), tenantID, "", from, to)
	if err != nil {
		writeAPIErr(w, internalErr(err))
		return
	}
	resp := map[string]any{
		"from": from, "to": to,
		"members":          members,
		"attributed_micro": attributed,
		"meta":             a.cloudCostMeta(r.Context(), rows),
	}
	if months > 0 {
		// The same classification as the window totals above: shared and reserved
		// memberships are the shared bucket, and only the deployment-wide super_admin
		// view may carry it. A tenant-scoped query never selects shared rows at all.
		// Unlike the window totals, a failed lookup is an error here: up to 24 months of
		// reserved memberships would otherwise be counted as people's spend.
		if sysErr != nil {
			writeAPIErr(w, internalErr(sysErr))
			return
		}
		memberLimit, aerr := memberLimitParam(r)
		if aerr != nil {
			writeAPIErr(w, aerr)
			return
		}
		sp := newMonthSpan(months, monthsNow())
		mrows, err := a.mgr.store.ListCloudCost(r.Context(), tenantID, "", sp.From, sp.To)
		if err != nil {
			writeAPIErr(w, internalErr(err))
			return
		}
		isShared := func(r store.CloudCostRow) bool { return r.MembershipID == "" || system[r.MembershipID] }
		firstDay := resp["meta"].(cloudCostMeta).FirstDay
		resp["monthly"] = monthlyCost(mrows, sp, firstDay, deploymentWide, isShared)
		// Per member over the same rows: shared and reserved buckets are not people, and a
		// tenant-scoped query never selected another tenant's rows, so the scope is inherited.
		labelTotals, err := a.mgr.store.CloudCostTotals(r.Context(), tenantID, sp.From, sp.To)
		if err != nil {
			writeAPIErr(w, internalErr(err))
			return
		}
		labels := make(map[string]store.CloudCostTotal, len(labelTotals))
		for _, t := range labelTotals {
			labels[t.MembershipID] = t
		}
		resp["monthly_members"], resp["monthly_members_total"] = monthlyCostByMember(mrows, sp, firstDay, isShared, labels, memberLimit)
	}
	if deploymentWide && sharedSeen {
		byService := map[string]int64{}
		sharedRows, err := a.mgr.store.ListCloudCost(r.Context(), "", "", from, to)
		if err != nil {
			writeAPIErr(w, internalErr(err))
			return
		}
		for _, row := range sharedRows {
			if row.MembershipID == "" || system[row.MembershipID] {
				byService[row.Service] += row.Unblended
			}
		}
		resp["shared_micro"] = sharedMicro
		resp["shared_services"] = sortedCostServices(byService)
		// The same money by role. Only here, under the same super_admin gate as the
		// service breakdown: it is the deployment's own infrastructure either way.
		//
		// A deployment whose poller has never landed the second request — an older CP, or
		// one whose extra Cost Explorer call failed — simply has no rows, and the Console
		// draws the service breakdown alone rather than an empty section.
		roleRows, err := a.mgr.store.ListCloudCostByRole(r.Context(), from, to)
		if err != nil {
			writeAPIErr(w, internalErr(err))
			return
		}
		if len(roleRows) > 0 {
			roles, groups := sharedRoleBreakdown(roleRows)
			resp["shared_roles"] = roles
			resp["shared_groups"] = groups
		}
	}
	writeJSON(w, http.StatusOK, resp)
}

func sortedCostDays(byDay map[string]*cloudCostDay) []cloudCostDay {
	out := make([]cloudCostDay, 0, len(byDay))
	for _, d := range byDay {
		out = append(out, *d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Day < out[j].Day })
	return out
}

func sortedCostServices(byService map[string]int64) []cloudCostService {
	out := make([]cloudCostService, 0, len(byService))
	for s, v := range byService {
		out = append(out, cloudCostService{Service: s, Unblended: v})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Unblended > out[j].Unblended })
	return out
}
