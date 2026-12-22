package main

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"time"
)

// labels are what the server says a device is bound to: the membership id and the tenant's slug.
// They come only from the exchange answer and from /ssh/hostkey answers (ADR 0152 addendum
// 2026-12-22, "What identifies a tenant"), only as a pair, and only when both pass the grammar.
type labels struct{ membership, tenant string }

// parseLabels vets the two fields of an answer. Both absent is an older server (nil, nil); one
// absent or either invalid is an answer the helper does not use.
func parseLabels(membership, tenant string) (*labels, error) {
	if membership == "" && tenant == "" {
		return nil, nil
	}
	if !membershipRE.MatchString(membership) || !slugRE.MatchString(tenant) {
		return nil, failf(exitFailed, "the server's answer names a tenant in a form this helper does not understand")
	}
	return &labels{membership: membership, tenant: tenant}, nil
}

// askLabel reads the label of a device with one signed GET /ssh/hostkey, used only for the two
// fields: it pins nothing. nil with no error means the server answered without them (older server).
func (a *app) askLabel(ctx context.Context, d device, key ed25519.PrivateKey) (*labels, error) {
	ans, err := a.fetchHostKey(ctx, d, key)
	var ns *neverStartedError
	switch {
	case errors.As(err, &ns):
		return ns.label, nil
	case err != nil:
		return nil, err
	}
	return ans.label, nil
}

// labelLegacy writes the label of a device made by helper 0.1.x: the record first, then the claim,
// then the owner line of the origin-only alias, all under the locks, after reading the slot again.
// Nothing is written when anything now disagrees.
func (a *app) labelLegacy(v *view, l labels, epoch string) error {
	sd := v.slot
	ls, err := a.store.lockChain(v.origin, &sd, true, 5*time.Second)
	if err != nil {
		return err
	}
	defer ls.release()
	return a.labelLegacyLocked(v, l, epoch)
}

// sameEpoch is the check every write that follows a network call or a wait starts with: the store
// is the one the command began in. An empty epoch means the command began with nothing to compare.
func (a *app) sameEpoch(epoch string) error {
	if epoch == "" {
		return nil
	}
	if cur, err := a.store.readEpoch(); err != nil || cur != epoch {
		return failf(exitFailed, "the helper's files were reset while the command was waiting (uninstall); nothing was written. Run it again")
	}
	return nil
}

// renameTenantLocked records the tenant's new name in a device's record. The slot and the alias are
// what the device was created under and stay; the caller holds the locks.
func (a *app) renameTenantLocked(d device, tenant string) error {
	sd := a.store.slotOfDevice(d)
	cur, err := a.store.loadRecord(sd)
	if err != nil || cur.DeviceID != d.DeviceID || cur.Fingerprint != d.Fingerprint || cur.Membership != d.Membership {
		return failf(exitFailed, "the device changed while it was being checked; run the command again")
	}
	// A record is rewritten only for a binding that is consistent on disk: the owner line of its name
	// is its own, and a tenant folder's slot.json is its own too (neither missing-and-unreadable nor
	// another binding's). The same judgement as for any other write of this device.
	set := a.store.inspectOrigin(d.Origin)
	if set.ownersErr != nil {
		return failf(exitNotReady, "%v", set.ownersErr)
	}
	if o, has := set.owners[cur.Alias]; has && (o.origin != cur.Origin || o.membership != cur.Membership) {
		return failf(exitRefused, "the name %s belongs to another tenant; nothing was changed", cur.Alias)
	}
	if !cur.isPrimary(a.store) {
		if _, err := a.checkSlotMeta(sd, cur); err != nil {
			return err
		}
	}
	cur.Tenant = tenant
	return a.store.writeRecord(sd, cur)
}

// labelLegacyLocked is labelLegacy for a caller that holds store, origin, slot and known_hosts locks.
func (a *app) labelLegacyLocked(v *view, l labels, epoch string) error {
	sd := v.slot
	if err := a.sameEpoch(epoch); err != nil {
		return err
	}
	set := a.store.inspectOrigin(v.origin)
	pv := set.primary()
	if pv == nil || pv.state != stDevice || pv.rec.DeviceID != v.rec.DeviceID || pv.rec.Fingerprint != v.rec.Fingerprint {
		return failf(exitFailed, "the device changed while it was being labelled; run the command again")
	}
	if pv.rec.Membership != "" {
		if pv.rec.Membership == l.membership {
			return nil
		}
		return failf(exitFailed, "this device is already labelled for another tenant; nothing was changed")
	}
	if set.claim != nil && set.claim.PrimaryMembership != l.membership || set.claimErr != nil {
		return failf(exitFailed, "the address's claim names another tenant than this device's; nothing was changed")
	}
	if o, has := set.owners[pv.rec.Alias]; has && (o.origin != v.origin || o.membership != l.membership) || set.ownersErr != nil {
		return failf(exitFailed, "the alias %s belongs to another tenant; nothing was changed", pv.rec.Alias)
	}
	rec := pv.rec
	rec.Membership, rec.Tenant, rec.Slot = l.membership, l.tenant, l.tenant
	if err := a.store.writeRecord(sd, rec); err != nil {
		return err
	}
	if set.claim == nil {
		if err := a.store.writeClaim(v.origin, originClaim{PrimaryMembership: l.membership, PrimaryTenant: l.tenant}); err != nil {
			return err
		}
	}
	return a.store.setOwnerLocked(rec.Alias, owner{origin: v.origin, membership: l.membership}, "", nil)
}

// labelAll labels every device of a candidate list that has none, one signed call each. A server
// that answers without the fields is an older one: older reports it (nothing is written then).
func (a *app) labelAll(ctx context.Context, cs []candidate, epoch string) (older bool, err error) {
	for _, c := range cs {
		v := c.v
		if v.state != stDevice || !v.usable || v.rec.Membership != "" {
			continue
		}
		key, err := a.store.loadKey(v.rec)
		if err != nil {
			return false, failf(exitNotReady, "refusing to use the device key: %v", err)
		}
		l, err := a.askLabel(ctx, v.rec, key)
		if a.afterFetch != nil {
			a.afterFetch()
		}
		if err != nil {
			return false, err
		}
		if l == nil {
			return true, nil
		}
		if err := a.labelLegacy(v, *l, epoch); err != nil {
			return false, err
		}
	}
	return false, nil
}

// repairSimple writes what an interrupted login, or a label made before the claim, left out of a
// labelled device, and only when nothing conflicts: the claim of a primary that has none, and the
// owner line of an alias that nothing else is pinned or owned under. It reports whether it wrote
// anything. A pin with no owner is left to `trust`, which can check the key.
func (a *app) repairSimple(v *view, epoch string) (bool, error) {
	if v.state != stDevice || v.rec.Membership == "" {
		return false, nil
	}
	sd := v.slot
	ls, err := a.store.lockChain(v.origin, &sd, true, 5*time.Second)
	if err != nil {
		return false, err
	}
	defer ls.release()
	if err := a.sameEpoch(epoch); err != nil {
		return false, err
	}
	set := a.store.inspectOrigin(v.origin)
	var cur *view
	for i := range set.views {
		if set.views[i].slot.dir == sd.dir {
			cur = &set.views[i]
		}
	}
	if cur == nil || cur.state != stDevice || cur.rec.DeviceID != v.rec.DeviceID || cur.rec.Fingerprint != v.rec.Fingerprint {
		return false, failf(exitFailed, "the device changed while it was being checked; run the command again")
	}
	if cur.usable || set.claimErr != nil || set.ownersErr != nil {
		return false, nil
	}
	rec := cur.rec
	wrote := false
	if sd.primary {
		if set.claim == nil {
			if o, has := set.owners[rec.Alias]; has && (o.origin != rec.Origin || o.membership != rec.Membership) {
				return false, nil
			}
			if err := a.store.writeClaim(rec.Origin, originClaim{PrimaryMembership: rec.Membership, PrimaryTenant: rec.Slot}); err != nil {
				return false, err
			}
			set.claim, wrote = &originClaim{PrimaryMembership: rec.Membership, PrimaryTenant: rec.Slot}, true
		} else if set.claim.PrimaryMembership != rec.Membership {
			return false, nil
		}
	} else if have, merr := a.store.readSlotMeta(sd); merr != nil {
		return false, nil // damaged: left as it is; the device stays unused and says why
	} else if have == nil {
		if err := a.ensureSlotMetaLocked(sd, rec); err != nil {
			return false, err
		}
		wrote = true
	} else if have.Origin != rec.Origin || have.Membership != rec.Membership || have.Slug != rec.Slot {
		return false, nil // another binding's: not ours to rewrite
	}
	if o, has := set.owners[rec.Alias]; !has {
		_, _, pinned, err := a.store.pinnedLines(rec.Alias)
		if err != nil {
			return wrote, err
		}
		if !pinned {
			if err := a.store.setOwnerLocked(rec.Alias, owner{origin: rec.Origin, membership: rec.Membership}, "", nil); err != nil {
				return wrote, err
			}
			wrote = true
		}
	} else if o.origin != rec.Origin || o.membership != rec.Membership {
		return wrote, nil
	}
	return wrote, nil
}

// ensureSlotMetaLocked is the repair of a tenant slot's slot.json, decided on what is on disk now
// (the caller holds the slot's lock): none is written; one of this very binding is left alone; one
// that cannot be read, or names another binding, is a refusal and nothing is written. A view made
// before the locks cannot tell "missing" from "damaged", so it is never the basis.
func (a *app) ensureSlotMetaLocked(sd slotDir, rec device) error {
	have, err := a.checkSlotMeta(sd, rec)
	if err != nil {
		return err
	}
	if have == nil {
		return a.store.writeSlotMeta(sd, slotMeta{Origin: rec.Origin, Membership: rec.Membership, Slug: rec.Slot})
	}
	return nil
}

// checkSlotMeta reads slot.json once and refuses one that cannot be read or names another binding
// than the record's; it returns what it read (nil when the file is missing) so that the caller never
// reads it a second time. It writes nothing.
func (a *app) checkSlotMeta(sd slotDir, rec device) (*slotMeta, error) {
	have, err := a.store.readSlotMeta(sd)
	switch {
	case err != nil:
		return nil, failf(exitFailed, "the tenant folder's slot.json cannot be read (%v); nothing was changed. Remove the device with logout and sign in again", err)
	case have != nil && (have.Origin != rec.Origin || have.Membership != rec.Membership || have.Slug != rec.Slot):
		return nil, failf(exitFailed, "the tenant folder's slot.json names another tenant (%s); nothing was changed", have.Slug)
	}
	return have, nil
}

// sayLabelled prints what a command did to a store, so the member can see it.
func (a *app) sayLabelled(v *view, l labels) {
	fmt.Fprintf(a.stdout, "Labelled the device for %s as tenant %s.\n", v.origin, l.tenant)
}
