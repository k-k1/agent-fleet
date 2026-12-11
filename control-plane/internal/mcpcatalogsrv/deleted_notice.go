package mcpcatalogsrv

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// The deleted-version notice (ADR 0150, #6081 phase 4 part 5b): while the daily check finds a
// version tenant definitions are pinned to deleted from the Registry, or gone (404), each active
// tenant administrator of a tenant pinning it is told once (store.TellMCPCatalogVersionGone keeps
// who was told for as long as the tenant pins it, past the notices' retention). A tenant that
// pins it later, or an administrator made one later, is told at the next check. Only a deletion
// is told (the owner's decision): an issuer on another host, a newer version or a changed badge
// stays what the status shows. Members are not told, and a member's own definition of the version
// is not looked at. A check that reads the version back ends the deletion: a later one is told
// again.
const (
	noticeKindDeleted = "mcp-catalog-version-deleted"
	// noticeDeletedServers bounds the definitions one notice names; the rest are counted.
	noticeDeletedServers = 20
	// noticeDeletedMessage bounds the Registry's status message carried; it is the Registry's text.
	noticeDeletedMessage = 300
)

// noticeTenants bounds the tenants one check tells. Those left over are told by the next check,
// scheduled after noticeAgain rather than a day later; MCPCatalogVersionUntoldTenants lists only
// tenants with someone left to tell, the one attempted longest ago first.
var noticeTenants = 200

// noticeAgain is when a check that left tenants untold is made again. Leaving some is progress,
// not a failure: it spends none of the row's retries.
const noticeAgain = 15 * time.Minute

// noticeContext gives one row's notices their own deadline, noticeBudget, detached from ctx's
// cancellation. Tests replace it to end the notices at a point they choose instead of on a timer.
var noticeContext = func(ctx context.Context, _ store.MCPCatalogStatusKey) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), noticeBudget)
}

// noticeTenantBudget bounds one tenant's telling within noticeBudget.
var noticeTenantBudget = 2 * time.Second

// noticeBudget bounds one row's notices, apart from the write that records the check: a slow
// store must not leave the check unrecorded and due again at once.
var noticeBudget = 10 * time.Second

// versionGone reports whether a version read says the version is no longer offered: deleted by
// the Registry, or answered 404.
func versionGone(status string) bool {
	return status == string(mcpcatalog.StatusDeleted) || status == statusMissing
}

// deletedServer is one tenant definition a deleted-version notice names.
type deletedServer struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Label string `json:"label,omitempty"`
}

// noticeDeleted tells the administrators of each tenant pinning key that ver says it is gone,
// those not told yet, at most noticeTenants tenants; more reports tenants left over. An error
// means some may not have been told; the check fails and its retry tries again.
func (c *Checker) noticeDeleted(ctx context.Context, key store.MCPCatalogStatusKey, ver store.MCPCatalogVersionRead) (more bool, err error) {
	untold, err := c.st.MCPCatalogVersionUntoldTenants(ctx, key, noticeTenants+1)
	if err != nil || len(untold) == 0 {
		return false, err
	}
	more = len(untold) > noticeTenants
	untold = untold[:min(len(untold), noticeTenants)]
	uses, err := c.st.MCPCatalogVersionUses(ctx, key, untold, noticeDeletedServers)
	if err != nil {
		return more, err
	}
	byTenant := map[string][]store.MCPCatalogVersionUse{}
	for _, u := range uses {
		byTenant[u.TenantID] = append(byTenant[u.TenantID], u)
	}
	sum := sha256.Sum256([]byte(key.Registry + "\n" + key.Name + "\n" + key.Version))
	versionID := hex.EncodeToString(sum[:12])
	msg := []rune(ver.Message)
	if len(msg) > noticeDeletedMessage {
		msg = append(msg[:noticeDeletedMessage], '…')
	}
	at := c.now().UnixMilli()
	var errs []error
	// In the untold list's order, the tenant attempted longest ago first.
	for _, tid := range untold {
		if err := ctx.Err(); err != nil {
			return more, errors.Join(append(errs, err)...)
		}
		us := byTenant[tid]
		if len(us) == 0 {
			continue // its pins went since the list was read
		}
		servers := make([]deletedServer, 0, len(us))
		for _, u := range us {
			servers = append(servers, deletedServer{ID: u.ServerID, Name: u.Name, Label: u.Label})
		}
		payload, err := json.Marshal(map[string]any{
			"tenantSlug": us[0].TenantSlug, "registry": key.Registry, "name": key.Name, "version": key.Version,
			"status": ver.Status, "statusMessage": string(msg), "servers": servers, "serverCount": us[0].Count})
		if err != nil {
			return more, err
		}
		// The delivery record decides who is told; the event id only has to be new for each telling,
		// so a deletion told again after the version came back is not taken for the first one.
		eventID := fmt.Sprintf("%s:%s:%s:%d", noticeKindDeleted, versionID, tid, at)
		// The attempt is dated before the telling, so one that times out still moves the tenant
		// behind the others at the next check (tenants are taken oldest attempt first): tenants
		// that keep timing out cannot hold the rest back. Its own bound keeps one slow tenant from
		// spending the whole deadline of this check.
		if err := c.st.MarkMCPCatalogGoneAttempt(ctx, key, tid, at); err != nil {
			errs = append(errs, err)
			continue
		}
		tctx, tcancel := context.WithTimeout(ctx, noticeTenantBudget)
		_, err = c.st.TellMCPCatalogVersionGone(tctx, key, tid, at, func(string) store.Notification {
			return store.Notification{EventID: eventID, Kind: noticeKindDeleted, TargetType: "mcp-catalog-version",
				TargetID: key.Name + "@" + key.Version, DisplayName: key.Name + " " + key.Version, Payload: string(payload),
				CreatedAt: store.NowTS()}
		})
		tcancel()
		if err != nil {
			errs = append(errs, err)
		}
	}
	return more, errors.Join(errs...)
}
