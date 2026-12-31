import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";
import { useEffect, useState } from "react";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { useWorkspaceStore, wsStartBusy } from "../../../core/store/workspace.ts";
import { EmptyState } from "../../../ui/EmptyState.tsx";
import { Button } from "../../../ui/Button.tsx";
import { useConnections } from "../parts/useConnections.ts";
import { useSettingsUI } from "../store.ts";
import { OnOff } from "../parts/controls.tsx";
import { RegionSelect } from "../parts/RegionSelect.tsx";
import { ProviderCard, StatusPill, Hint, DisconnectButton } from "../parts/providerCard.tsx";
import { useT } from "../../../lib/i18n/index.ts";
import { isOk } from "../api.ts";
import { errText } from "../../../core/api/client.ts";
import { OpsConnRows, OpsLabelFields, OpsSaveButtons, opsLoginFile, useOpsEntries } from "./opsEntries.tsx";
import {
  deleteAwsMcp,
  deleteCloudWatch,
  deleteGrafana,
  deletePagerDuty,
  deleteZabbix,
  listSsmProfilePicks,
  putAwsMcp,
  putCloudWatch,
  putGrafana,
  putPagerDuty,
  putZabbix,
  type AwsMcpConn,
  type AwsProfileBody,
  type CloudWatchConn,
  type GrafanaConn,
  type PagerDutyConn,
  type ZabbixConn,
  type SsmProfilePick,
} from "./connectApi.ts";
import { useReportDirty } from "../parts/dirtyScope.tsx";

// OpsTab is the home for service-operations connections (docs/log/25 Phase 1): external
// monitoring / incident tools the SRE assistant talks to over MCP, plus the AWS MCP
// Server (Agent Toolkit for AWS), which also attaches to interactive sessions. Today:
// PagerDuty, Grafana, CloudWatch, Zabbix and AWS. Credentials are stored container-side
// (encrypted secrets) and injected into the MCP server at spawn by `workspace-agent
// mcp-run` — they never reach the CP. (The two AWS cards store no secret at all: they
// ride the AWS cred chain.)
// The chat-bridge connections (Discord / Slack) moved to their own chat integrations tab
// (ChatTab) — they're notification destinations, not monitoring providers.
export function OpsTab() {
  const tr = useT();
  const wsState = useWorkspaceStore((s) => s.state);
  const running = wsState === "running";
  const startWs = useWorkspaceStore((s) => s.start);
  const { conns, reload } = useConnections();

  // (Re)load when the workspace is running — including a stopped→running
  // transition while the dialog is open (same pattern as useAgentAccess). Without
  // this initial kick, useConnections stays null (stuck on "loading") forever.
  useEffect(() => {
    if (running) reload();
  }, [running, reload]);

  return (
    <div className="conns">
      {!running ? (
        <EmptyState
          icon="debug-disconnect"
          title={tr("ops.ws_required_title")}
          hint={tr("ops.ws_required_hint")}
        >
          <Button icon="play" disabled={wsStartBusy(wsState)} onClick={() => void startWs()}>
            {wsStartBusy(wsState) ? tr("common.starting") : tr("ops.start_ws")}
          </Button>
        </EmptyState>
      ) : !conns ? (
        <p className="muted pad">{tr("common.loading")}</p>
      ) : (
        <>
          <p className="muted ds-note">{tr("ops.intro")}</p>
          <div className="ds-title">{tr("ops.cat_incident")}</div>
          <PagerDutyCard st={conns.pagerduty} reload={reload} />
          <div className="ds-title">{tr("ops.cat_monitoring")}</div>
          <GrafanaCard st={conns.grafana} reload={reload} />
          <CloudWatchCard st={conns.cloudwatch} reload={reload} />
          <ZabbixCard st={conns.zabbix} reload={reload} />
          <div className="ds-title">{tr("ops.cat_cloud")}</div>
          <AWSCard st={conns.aws} reload={reload} />
        </>
      )}
    </div>
  );
}

// PagerDutyCard: paste a PagerDuty API key (read-only key recommended). Optional EU
// host override. On connect the key is stored encrypted; the SRE assistant then gets
// PagerDuty tools on its next message.
function PagerDutyCard({ st, reload }: { st: PagerDutyConn | undefined; reload: () => void }) {
  const tr = useT();
  const toast = useToast();
  const [key, setKey] = useState("");
  const [eu, setEu] = useState(false);
  useReportDirty(key !== "" || eu);
  const [busy, setBusy] = useState(false);

  const save = async () => {
    if (!key.trim()) return;
    setBusy(true);
    try {
      const res = await putPagerDuty({
        apiKey: key.trim(),
        host: eu ? "https://api.eu.pagerduty.com" : "",
      });
      if (res && !isOk(res)) {
        toast(tr("conn.connect_failed", { msg: errText(res.error) }));
        return;
      }
      setKey("");
      setEu(false);
      reload();
    } finally {
      setBusy(false);
    }
  };
  const disconnect = async () => {
    await deletePagerDuty();
    reload();
  };

  return (
    <ProviderCard
      id="pagerduty"
      data-settings-item="ops.pagerduty"
      name="PagerDuty"
      status={<StatusPill on={st?.connected}>{st?.connected ? tr("conn.connected") : tr("conn.disconnected")}</StatusPill>}
    >
      {st?.connected ? (
        <div className="p-who">
          <span className="p-em">{tr("ops.pd_api_key_set")}</span>
          {st.host && <span className="p-pl">EU</span>}
          <DisconnectButton onClick={disconnect} />
        </div>
      ) : (
        <div className="p-body">
          <div className="flow">
            <input {...NO_AUTOFILL}
              className="cinput"
              type="password"
              placeholder={tr("ops.pd_api_key_placeholder")}
              value={key}
              onChange={(e) => setKey(e.target.value)}
            />
            <button disabled={busy || !key.trim()} onClick={save}>
              {tr("conn.connect")}
            </button>
          </div>
          <div className="ps-row" data-settings-item="ops.pagerduty.eu">
            <span className="ps-label">
              {tr("ops.pd_eu_region")}
              <span className="sub">{tr("ops.pd_eu_sub")}</span>
            </span>
            <OnOff value={eu} onChange={setEu} />
          </div>
          <Hint>{tr("ops.pd_hint")}</Hint>
        </div>
      )}
    </ProviderCard>
  );
}

// GrafanaCard: paste a Grafana instance URL + service-account token (Viewer role
// recommended). Works for self-hosted / Grafana Cloud / Amazon Managed Grafana —
// for AMG the URL is the workspace endpoint (https://g-xxxx.grafana-workspace.
// <region>.amazonaws.com) and tokens expire after at most 30 days (re-paste here).
// Several instances or orgs are several connections (opsEntries.tsx).
function GrafanaCard({ st, reload }: { st: GrafanaConn | undefined; reload: () => void }) {
  const tr = useT();
  const [url, setUrl] = useState("");
  const [token, setToken] = useState("");
  const ops = useOpsEntries("grafana", st, reload, deleteGrafana, () => {
    setUrl("");
    setToken("");
  });
  const ok = url.trim() !== "" && token.trim() !== "";
  useReportDirty(ops.formOpen && (url !== "" || token !== ""));

  const save = async () => {
    if (ok) await ops.save({ url: url.trim(), token: token.trim() }, putGrafana);
  };

  return (
    <ProviderCard
      id="grafana"
      data-settings-item="ops.grafana"
      name="Grafana"
      status={<StatusPill on={ops.connected}>{ops.connected ? tr("conn.connected") : tr("conn.disconnected")}</StatusPill>}
    >
      <OpsConnRows ops={ops} render={(e) => <span className="p-em">{e.url || tr("ops.grafana_connected_fallback")}</span>} />
      {ops.formOpen && (
        <div className="p-body">
          <OpsLabelFields ops={ops} existing={ops.entries[0]?.url ?? ""} />
          <div className="flow">
            <input {...NO_AUTOFILL}
              className="cinput"
              type="text"
              placeholder={tr("ops.grafana_url_placeholder")}
              value={url}
              onChange={(e) => setUrl(e.target.value)}
            />
          </div>
          <div className="flow">
            <input {...NO_AUTOFILL}
              className="cinput"
              type="password"
              placeholder={tr("ops.grafana_token_placeholder")}
              value={token}
              onChange={(e) => setToken(e.target.value)}
            />
            <OpsSaveButtons ops={ops} ok={ok} onSave={() => void save()} />
          </div>
          <Hint>{tr("ops.grafana_hint")}</Hint>
        </div>
      )}
    </ProviderCard>
  );
}

// ZabbixCard: a Zabbix 5.0 frontend URL and a read-only Zabbix user with its password (#6132).
// Zabbix 5.0 has no API tokens, so the password is what the server logs in with; it is stored
// encrypted in the workspace and never shown again. Several servers are several connections.
function ZabbixCard({ st, reload }: { st: ZabbixConn | undefined; reload: () => void }) {
  const tr = useT();
  const [url, setUrl] = useState("");
  const [user, setUser] = useState("");
  const [password, setPassword] = useState("");
  const ops = useOpsEntries("zabbix", st, reload, deleteZabbix, () => {
    setUrl("");
    setUser("");
    setPassword("");
  });
  const ok = url.trim() !== "" && user.trim() !== "" && password !== "";
  useReportDirty(ops.formOpen && (url !== "" || user !== "" || password !== ""));

  const save = async () => {
    if (ok) await ops.save({ url: url.trim(), user: user.trim(), password }, putZabbix);
  };

  return (
    <ProviderCard
      id="zabbix"
      data-settings-item="ops.zabbix"
      name="Zabbix"
      status={<StatusPill on={ops.connected}>{ops.connected ? tr("conn.connected") : tr("conn.disconnected")}</StatusPill>}
    >
      <OpsConnRows
        ops={ops}
        render={(e) => (
          <>
            <span className="p-em">{e.url || tr("ops.grafana_connected_fallback")}</span>
            {e.user && <span className="p-pl">{e.user}</span>}
          </>
        )}
      />
      {ops.formOpen && (
        <div className="p-body">
          <OpsLabelFields ops={ops} existing={ops.entries[0]?.url ?? ""} />
          <div className="flow">
            <input {...NO_AUTOFILL}
              className="cinput"
              type="text"
              placeholder={tr("ops.zabbix_url_placeholder")}
              value={url}
              onChange={(e) => setUrl(e.target.value)}
            />
          </div>
          <div className="flow">
            <input {...NO_AUTOFILL}
              className="cinput"
              type="text"
              placeholder={tr("ops.zabbix_user_placeholder")}
              value={user}
              onChange={(e) => setUser(e.target.value)}
            />
            <input {...NO_AUTOFILL}
              className="cinput"
              type="password"
              placeholder={tr("ops.zabbix_password_placeholder")}
              value={password}
              onChange={(e) => setPassword(e.target.value)}
            />
            <OpsSaveButtons ops={ops} ok={ok} onSave={() => void save()} />
          </div>
          <Hint>{tr("ops.zabbix_hint")}</Hint>
        </div>
      )}
    </ProviderCard>
  );
}

// useAWSProfile is the shared half of the two AWS-backed cards (CloudWatch / AWS
// MCP): both point an MCP server at an AWS profile and store no secret. The picker
// lists the user's SSM connection profiles (GET /api/ssm/profiles) and sends their
// non-secret SSO meta along — SSM profiles live in per-session isolated aws configs,
// so the agent generates a durable ops config from the meta (~/.aws/af-ops/<id>.config)
// instead of relying on ~/.aws/config. A manual entry remains for members who
// maintain their own ~/.aws. An expired SSO session just makes the tools error.
function useAWSProfile(formOpen: boolean) {
  const [profiles, setProfiles] = useState<SsmProfilePick[] | null>(null);
  const [sel, setSel] = useState(""); // profile id, or "manual"
  const [manualProfile, setManualProfile] = useState("");
  const [region, setRegion] = useState("");
  useReportDirty(formOpen && (sel !== "" || manualProfile !== "" || region !== ""));

  // Fetched afresh each time the form opens, with nothing to pick until it answers: a profile
  // edited under AWS profiles/SSM since the last open must not be saved with its old meta. The
  // answer to a form that closed meanwhile is dropped.
  useEffect(() => {
    if (!formOpen) return;
    let alive = true;
    setProfiles(null);
    listSsmProfilePicks()
      .then((d) => alive && setProfiles(Array.isArray(d) ? d : []))
      .catch(() => alive && setProfiles([]));
    return () => {
      alive = false;
    };
  }, [formOpen]);

  const picked = sel && sel !== "manual" ? profiles?.find((p) => p.id === sel) : null;
  const manual = sel === "manual" || (profiles !== null && profiles.length === 0);
  const ok = manual ? manualProfile.trim() !== "" : !!picked;

  const pick = (id: string) => {
    setSel(id);
    const p = id !== "manual" ? profiles?.find((x) => x.id === id) : null;
    setRegion(p?.region || "");
  };
  // body() is the request half both cards PUT; each adds its own extra fields.
  const body = (): AwsProfileBody => {
    if (manual) return { profile: manualProfile.trim(), region: region.trim() };
    // `ok` gates every caller, and without `manual` it means a profile is picked.
    const pk = picked as SsmProfilePick;
    return {
      profile: pk.label,
      region: region.trim(),
      startUrl: pk.startUrl || "",
      ssoRegion: pk.ssoRegion || "",
      accountId: pk.accountId || "",
      roleName: pk.roleName || "",
    };
  };
  const reset = () => {
    setSel("");
    setManualProfile("");
    setRegion("");
  };
  return { profiles, sel, manual, ok, pick, manualProfile, setManualProfile, region, setRegion, body, reset };
}

// AWSProfileFields renders that picker: the SSM profile select (or a manual profile
// name when there are none), plus the resource region.
function AWSProfileFields({ p }: { p: ReturnType<typeof useAWSProfile> }) {
  const tr = useT();
  return (
    <>
      {/* Surface the silent SSM dependency: with no profiles we fall back to manual
          entry — point the user at the AWS profiles/SSM tab where profiles are defined. */}
      {p.profiles!.length === 0 && (
        <p className="ps-note">
          {tr("ops.cw_no_profiles")}{" "}
          <button type="button" className="linklike" onClick={() => useSettingsUI.getState().openSettings("ssm")}>
            {tr("ops.cw_open_ssm")}
          </button>
        </p>
      )}
      {p.profiles!.length > 0 && (
        <select className="cinput" value={p.sel} onChange={(e) => p.pick(e.target.value)}>
          <option value="">{tr("ops.cw_profile_select")}</option>
          {p.profiles!.map((x) => (
            <option key={x.id} value={x.id}>
              {x.label}
              {x.accountId ? `（${x.accountId}${x.roleName ? " / " + x.roleName : ""}）` : ""}
            </option>
          ))}
          <option value="manual">{tr("ops.cw_manual_option")}</option>
        </select>
      )}
      {p.manual && (
        <input {...NO_AUTOFILL}
          className="cinput"
          type="text"
          placeholder={tr("ops.cw_manual_placeholder")}
          value={p.manualProfile}
          onChange={(e) => p.setManualProfile(e.target.value)}
        />
      )}
      {/* Keyed by the pick: a profile whose region equals the current value leaves the value
          unchanged, which RegionSelect cannot see, so "Other" would stay open without it. */}
      <RegionSelect key={p.sel} value={p.region} onChange={p.setRegion} emptyLabel={tr("ops.cw_region_placeholder")} />
    </>
  );
}

// AWSProfileChips is what a connected AWS-profile card shows of one connection. The SSO mark
// names the file to `aws sso login` against, which differs per connection.
function AWSProfileChips({ tool, e }: { tool: "cloudwatch" | "aws"; e: { id: string; profile?: string; region?: string; sso?: boolean } }) {
  const tr = useT();
  return (
    <>
      <span className="p-em">{e.profile}</span>
      {e.region && <span className="p-pl">{e.region}</span>}
      {e.sso && (
        <span className="p-pl" title={tr("ops.conn_login_file", { file: opsLoginFile(tool, e.id) })}>
          SSO
        </span>
      )}
    </>
  );
}

// CloudWatchCard: point the CloudWatch MCP at an AWS profile (see useAWSProfile). Several
// accounts are several connections (opsEntries.tsx).
function CloudWatchCard({ st, reload }: { st: CloudWatchConn | undefined; reload: () => void }) {
  const tr = useT();
  // The reset runs on Cancel or after a save, by when `p` exists.
  const ops = useOpsEntries("cloudwatch", st, reload, deleteCloudWatch, () => p.reset());
  const p = useAWSProfile(ops.formOpen);

  const save = async () => {
    if (p.ok) await ops.save(p.body(), putCloudWatch);
  };

  return (
    <ProviderCard
      id="cloudwatch"
      data-settings-item="ops.cloudwatch"
      name="Amazon CloudWatch"
      status={<StatusPill on={ops.connected}>{ops.connected ? tr("conn.connected") : tr("conn.disconnected")}</StatusPill>}
    >
      <OpsConnRows ops={ops} render={(e) => <AWSProfileChips tool="cloudwatch" e={e} />} />
      {ops.formOpen &&
        (p.profiles === null ? (
          <p className="muted pad">{tr("common.loading")}</p>
        ) : (
          <div className="p-body">
            <OpsLabelFields ops={ops} existing={ops.entries[0]?.profile ?? ""} />
            <div className="flow">
              <AWSProfileFields p={p} />
              <OpsSaveButtons ops={ops} ok={p.ok} onSave={() => void save()} />
            </div>
            <Hint>{tr("ops.cw_hint")}</Hint>
          </div>
        ))}
    </ProviderCard>
  );
}

// The regions AWS publishes the MCP Server in. This is the region the SERVICE runs
// in (and what SigV4 signs against) — not where the member's resources live, which
// is the region field of the profile picker above.
const AWS_MCP_ENDPOINTS = ["us-east-1", "eu-central-1"];

// AWSCard: Agent Toolkit for AWS — the AWS-operated MCP Server, reached through the
// official SigV4 stdio proxy (`workspace-agent mcp-run aws`). Same profile story as
// CloudWatch, plus two things this card owns:
//   - the endpoint region (where the MCP service runs, ≠ the resource region);
//   - write tools, off by default. On, the agent can call ~15,000 AWS API actions
//     and run scripts, so it is an explicit choice made here rather than a default
//     that arrives with the connection.
// Unlike the other ops integrations this one also attaches to interactive sessions,
// not just the assistant chat — its tools are for building on AWS. Every connection attaches,
// each as its own server (`aws-<label>` once there are two), so a session picks the account by
// name, as the assistant does.
function AWSCard({ st, reload }: { st: AwsMcpConn | undefined; reload: () => void }) {
  const tr = useT();
  const [endpoint, setEndpoint] = useState(AWS_MCP_ENDPOINTS[0]);
  const [write, setWrite] = useState(false);
  const ops = useOpsEntries("aws", st, reload, deleteAwsMcp, () => {
    p.reset();
    setEndpoint(AWS_MCP_ENDPOINTS[0]);
    setWrite(false);
  });
  const p = useAWSProfile(ops.formOpen);
  useReportDirty(ops.formOpen && (endpoint !== AWS_MCP_ENDPOINTS[0] || write));

  const save = async () => {
    if (p.ok) await ops.save({ ...p.body(), endpoint, write }, putAwsMcp);
  };

  return (
    <ProviderCard
      id="aws"
      data-settings-item="ops.aws"
      name="Agent Toolkit for AWS"
      status={<StatusPill on={ops.connected}>{ops.connected ? tr("conn.connected") : tr("conn.disconnected")}</StatusPill>}
    >
      <OpsConnRows
        ops={ops}
        render={(e) => (
          <>
            <AWSProfileChips tool="aws" e={e} />
            <span className="p-pl">{e.endpoint}</span>
            <span className="p-pl">{e.write ? tr("ops.aws_mode_write") : tr("ops.aws_mode_read")}</span>
          </>
        )}
      />
      {ops.formOpen &&
        (p.profiles === null ? (
          <p className="muted pad">{tr("common.loading")}</p>
        ) : (
          <div className="p-body">
            <OpsLabelFields ops={ops} existing={ops.entries[0]?.profile ?? ""} />
            <div className="flow">
              <AWSProfileFields p={p} />
              <select
                className="cinput"
                value={endpoint}
                onChange={(e) => setEndpoint(e.target.value)}
                style={{ maxWidth: "12em" }}
              >
                {AWS_MCP_ENDPOINTS.map((r) => (
                  <option key={r} value={r}>
                    {tr("ops.aws_endpoint_option", { region: r })}
                  </option>
                ))}
              </select>
              <OpsSaveButtons ops={ops} ok={p.ok} onSave={() => void save()} />
            </div>
            <div className="ps-row" data-settings-item="ops.aws.write">
              <span className="ps-label">
                {tr("ops.aws_write")}
                <span className="sub">{tr("ops.aws_write_sub")}</span>
              </span>
              <OnOff value={write} onChange={setWrite} />
            </div>
            <Hint>{tr("ops.aws_hint")}</Hint>
          </div>
        ))}
    </ProviderCard>
  );
}
