package mcpcatalogsrv

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/k-k1/agent-fleet/control-plane/internal/mcpcatalog"
	"github.com/k-k1/agent-fleet/control-plane/internal/store"
)

// The deleted-version notice (ADR 0150, #6081 phase 4 part 5b): when the daily check first finds a
// version tenant definitions are pinned to deleted from the Registry, or gone (404), each active
// tenant administrator of a tenant holding one is told, once. Only a deletion is told (the
// owner's decision): an issuer on another host, a newer version or a changed badge stays what the
// status shows. Members get nothing, and a member's own definition of the version is not looked at.
const (
	noticeKindDeleted = "mcp-catalog-version-deleted"
	// noticeDeletedServers bounds the definitions one notice names; the rest are counted.
	noticeDeletedServers = 20
	// noticeDeletedMessage bounds the Registry's status message carried; it is the Registry's text.
	noticeDeletedMessage = 300
)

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

// noticeDeleted tells each active tenant administrator of every tenant holding a definition of
// key that ver says the version is gone. Each notice's event id names the version, the tenant and
// (through the store's key) the recipient, so telling it again inserts nothing: a check that runs
// again after a failure part way through finishes the job without telling anyone twice. An error
// means some recipient may not have been told.
func (c *Checker) noticeDeleted(ctx context.Context, key store.MCPCatalogStatusKey, ver store.MCPCatalogVersionRead) error {
	uses, err := c.st.MCPCatalogVersionUses(ctx, key)
	if err != nil {
		return err
	}
	byTenant := map[string][]store.MCPCatalogVersionUse{}
	var tenants []string
	for _, u := range uses {
		if _, ok := byTenant[u.TenantID]; !ok {
			tenants = append(tenants, u.TenantID)
		}
		byTenant[u.TenantID] = append(byTenant[u.TenantID], u)
	}
	sum := sha256.Sum256([]byte(key.Registry + "\n" + key.Name + "\n" + key.Version))
	versionID := hex.EncodeToString(sum[:12])
	msg := []rune(ver.Message)
	if len(msg) > noticeDeletedMessage {
		msg = append(msg[:noticeDeletedMessage], '…')
	}
	var errs []error
	for _, tid := range tenants {
		us := byTenant[tid]
		members, err := c.st.ListMembersByTenant(ctx, tid)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		servers := make([]deletedServer, 0, min(len(us), noticeDeletedServers))
		for _, u := range us[:min(len(us), noticeDeletedServers)] {
			servers = append(servers, deletedServer{ID: u.ServerID, Name: u.Name, Label: u.Label})
		}
		payload, err := json.Marshal(map[string]any{
			"tenantSlug": us[0].TenantSlug, "registry": key.Registry, "name": key.Name, "version": key.Version,
			"status": ver.Status, "statusMessage": string(msg), "servers": servers, "serverCount": len(us)})
		if err != nil {
			return err
		}
		for _, m := range members {
			if m.MemberRole != "tenant_admin" {
				continue
			}
			n := store.Notification{EventID: fmt.Sprintf("%s:%s:%s", noticeKindDeleted, versionID, tid), MembershipID: m.MembershipID,
				Kind: noticeKindDeleted, TargetType: "mcp-catalog-version", TargetID: key.Name + "@" + key.Version,
				DisplayName: key.Name + " " + key.Version, Payload: string(payload), CreatedAt: store.NowTS()}
			if err := c.st.InsertNotification(ctx, n); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}
