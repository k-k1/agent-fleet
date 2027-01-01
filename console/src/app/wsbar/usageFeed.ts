import { useEffect } from "react";
import { useTenantStore } from "../../core/store/tenant.ts";
import { dropUsageAnswers, subscribeUsage } from "./usageAll.ts";
import { dropUsageReadings, recordUsageReading } from "./usageReadings.ts";
import { REMAINING_SOURCES, USAGE_SOURCES } from "./usageSources.ts";

// A reconnect can bring another member to the same tenant without a page load. Theirs are other
// accounts, and a failed read would keep the former member's figures for good. Subscribed here, not
// in the two modules, because Home's pure functions load those without a store. The guard is for
// tests that stub the store.
useTenantStore.subscribe?.((s, prev) => {
  if (s.identityRev === prev.identityRev) return;
  dropUsageAnswers();
  dropUsageReadings();
});

// The usage poll's owner for the life of the WS bar. The chips subscribe too, but on a phone they
// mount only while the ⋯ popover is open, so a reader of usageReadings.ts (Home) would see
// nothing until the member happened to open it, and nothing new after closing it. The subscriptions
// share the tenant's one hub (usageAll.ts), so this adds no request of its own: chips mounting in
// the same commit still fold into a single /usage/all.
export function useUsageFeed(tenant: string | null): void {
  // Another member on the same tenant: the readings are dropped above, so ask for theirs now.
  const identityRev = useTenantStore((s) => s.identityRev);
  useEffect(() => {
    const offs = [...USAGE_SOURCES, ...REMAINING_SOURCES].map((s) =>
      subscribeUsage(tenant, s.kind, s.endpoint, (d) => recordUsageReading(tenant, s.kind, d)),
    );
    return () => offs.forEach((off) => off());
  }, [tenant, identityRev]);
}
