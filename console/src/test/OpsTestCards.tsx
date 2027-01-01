// The cards of every operations service side by side, over the one connections snapshot they share.
// Import it after the test's own vi.mock of the API client.
import { useEffect } from "react";
import { AWSCard, CloudWatchCard, GrafanaCard, PagerDutyCard, ZabbixCard } from "../features/settings/connect/OpsCards.tsx";
import { useConnections } from "../features/settings/parts/useConnections.ts";

export function OpsTestCards() {
  const { conns, reload } = useConnections();
  useEffect(() => {
    reload();
  }, [reload]);
  if (!conns) return null;
  return (
    <>
      <div data-card="pagerduty"><PagerDutyCard st={conns.pagerduty} reload={reload} /></div>
      <div data-card="grafana"><GrafanaCard st={conns.grafana} reload={reload} /></div>
      <div data-card="cloudwatch"><CloudWatchCard st={conns.cloudwatch} reload={reload} /></div>
      <div data-card="zabbix"><ZabbixCard st={conns.zabbix} reload={reload} /></div>
      <div data-card="aws"><AWSCard st={conns.aws} reload={reload} /></div>
    </>
  );
}
