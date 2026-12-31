import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";
import type { FormEvent } from "react";
import { Fragment, useCallback, useEffect, useRef, useState } from "react";
import { errText } from "../../../core/api/client.ts";
import { addEgressEntry, putEgressMode, setEgressEntryState } from "./adminApi.ts";
import { getEgressAllowlist, getEgressStats, isOk, type EgressAllowEntry, type EgressStats } from "../api.ts";
import { Icon } from "../../../ui/Icon.tsx";
import { useReportDirty } from "../parts/dirtyScope.tsx";
import { useT } from "../../../lib/i18n/index.ts";
import { MAX_TCP_RANGE, isTcpEntry, parseTcpParts, tcpEntryParts } from "./egressTcp.ts";
import { hostsForKinds, suggestedEgressHosts } from "./egressSuggest.ts";
import { checkEgress } from "../mcp/mcpApi.ts";
import type { EgressCheck } from "../mcp/egressCheck.ts";
import { getAgentKinds } from "../credentials/credentialsApi.ts";
import { parseMemberCatalog } from "../credentials/memberCatalog.ts";

const TCP_ERR_KEY = {
  format: "admin.egress_tcp_err_format",
  host: "admin.egress_tcp_err_host",
  ipv4: "admin.egress_tcp_err_ipv4",
  port: "admin.egress_tcp_err_port",
  width: "admin.egress_tcp_err_width",
  refused: "admin.egress_tcp_err_refused",
} as const;

// A stored entry as the list shows it: a TCP passthrough entry gets a tag and reads as
// host:ports; the full entry stays in the title.
function EntryName({ entry }: { entry: string }) {
  const tr = useT();
  const tcp = tcpEntryParts(entry);
  return (
    <span className="as-name mono" title={entry}>
      {tcp && <span className="egress-tcp-tag">{tr("admin.egress_tcp_tag")}</span>}
      {tcp ? tcp.host + ":" + tcp.ports : entry}
    </span>
  );
}

export function EgressView() {
  const tr = useT();
  const [data, setData] = useState<EgressStats | null>(null);
  const [list, setList] = useState<EgressAllowEntry[] | null>(null);
  // The CP's own hosts: the server always admits them, outside the editable list.
  const [builtin, setBuiltin] = useState<string[]>([]);
  // The agent kinds enabled for this admin and the policy's verdict on the hosts they need; null
  // until answered, and again when the request fails: nothing is suggested without both.
  const [kinds, setKinds] = useState<Set<string> | null>(null);
  const [check, setCheck] = useState<EgressCheck | null>(null);
  const suggestSeq = useRef(0);
  const [err, setErr] = useState("");
  const [days, setDays] = useState(7);
  const [entry, setEntry] = useState("");
  // The add form takes either an HTTP(S) host entry or a TCP passthrough destination.
  const [kind, setKind] = useState<"host" | "tcp">("host");
  const [tcpHost, setTcpHost] = useState("");
  const [tcpPorts, setTcpPorts] = useState("");
  const [addErr, setAddErr] = useState("");
  const [suggestErr, setSuggestErr] = useState("");
  // The policy is being asked: the verdict on show may be stale, so the suggestion's Add is held
  // (and only it: the rest of the tab does not wait for this).
  const [suggestAsking, setSuggestAsking] = useState(false);
  const [reason, setReason] = useState("");
  // Of both forms: what the one not showing holds is still there when the member goes back to it.
  useReportDirty([entry, tcpHost, tcpPorts, reason].some((v) => v.trim() !== ""));
  const [busy, setBusy] = useState(false);

  // Asked afresh on every load (the refresh button included): enabling Antigravity, or adding the
  // host elsewhere, must show without reopening the tab. The newest request wins.
  const loadSuggest = useCallback(async () => {
    const id = ++suggestSeq.current;
    setSuggestAsking(true);
    let k: Set<string> | null = null;
    let c: EgressCheck | null = null;
    try {
      const cat = parseMemberCatalog(await getAgentKinds());
      k = cat?.kinds ? new Set(cat.kinds.keys()) : null;
      const hosts = hostsForKinds(k);
      if (hosts.length) {
        const r = await checkEgress(hosts.map((h) => "host=" + encodeURIComponent(h)).join("&"));
        c = r && isOk(r) ? r : null;
      }
    } catch {
      k = null;
      c = null;
    }
    if (id === suggestSeq.current) {
      setKinds(k);
      setCheck(c);
      setSuggestAsking(false);
    }
  }, []);

  // load() never waits for the suggestion request, so a slow Agent cannot hold the mode toggle
  // or list actions. suggestAsking disables the suggestion's Add while the request is pending.
  const load = useCallback(async () => {
    void loadSuggest();
    setErr("");
    try {
      const [d, al] = await Promise.all([
        getEgressStats(days),
        getEgressAllowlist(),
      ]);
      if (!isOk(d)) {
        setErr(errText(d?.error));
        return;
      }
      setData(d);
      const alOk = isOk(al) ? al : null;
      setList(alOk?.allowlist || []);
      setBuiltin(alOk?.builtin || []);
    } catch {
      setErr(tr("admin.load_error"));
    }
  }, [days, tr, loadSuggest]);
  useEffect(() => {
    load();
  }, [load]);

  const setMode = async (enforce: boolean) => {
    setBusy(true);
    try {
      await putEgressMode(enforce);
      await load();
    } finally {
      setBusy(false);
    }
  };
  // The TCP form is checked with the CP's own rules before anything is sent.
  const tcpParsed = parseTcpParts(tcpHost, tcpPorts);
  const tcpTouched = tcpHost.trim() !== "" && tcpPorts.trim() !== "";
  const tcpProblem =
    kind === "tcp" && tcpTouched && !tcpParsed.ok
      ? tr(TCP_ERR_KEY[tcpParsed.problem], { n: MAX_TCP_RANGE, port: tcpParsed.port ?? 0 })
      : "";
  const addEntry = async (e: FormEvent) => {
    e.preventDefault();
    let v = entry.trim();
    if (kind === "tcp") {
      if (!tcpParsed.ok) return;
      v = tcpParsed.entry;
    }
    if (!v) return;
    setBusy(true);
    setAddErr("");
    try {
      const d = await addEgressEntry(v, reason);
      if (!isOk(d)) {
        setAddErr(tr("admin.egress_add_failed", { msg: errText(d.error) }));
        return;
      }
      setEntry("");
      setTcpHost("");
      setTcpPorts("");
      setReason("");
      await load();
    } finally {
      setBusy(false);
    }
  };
  // Adds a suggested host. The suggestion is withdrawn once the request may have landed (it
  // succeeded, or its answer was lost) and comes back only if the policy, asked again, still
  // refuses the host; its Add stays held while the policy is being asked (suggestAsking), so a
  // second press cannot store the host twice. The error is kept outside the suggestion, which may be gone by then.
  const suggestAdd = async (host: string) => {
    setBusy(true);
    setSuggestErr("");
    try {
      const d = await addEgressEntry(host, tr("admin.egress_suggest_reason"));
      if (!isOk(d)) setSuggestErr(tr("admin.egress_add_failed", { msg: errText(d.error) }));
      else setCheck(null);
    } catch {
      setSuggestErr(tr("admin.egress_add_failed", { msg: tr("admin.load_error") }));
      setCheck(null);
    } finally {
      try {
        await load();
      } finally {
        setBusy(false);
      }
    }
  };
  const setState = async (id: string, state: string) => {
    setBusy(true);
    try {
      await setEgressEntryState(id, state);
      await load();
    } finally {
      setBusy(false);
    }
  };

  const enforce = !!data?.enforce;
  const proposed = (list || []).filter((e) => e.state === "proposed");
  const active = (list || []).filter((e) => e.state === "active");
  const stats = data?.egress || [];
  const suggested = suggestedEgressHosts(kinds, check);

  return (
    <div className="admin-stage egress-view">
      {/* mode toggle */}
      <section className="admin-panel">
        <div className="usage-toolbar">
          <span>{tr("admin.mode_label")}</span>
          {/* "log-only" / "enforce" are the server-side mode identifiers themselves — the
              admin.egress_*_note copy refers to them by the same words — so they are
              deliberately left untranslated. */}
          <span className="seg sm" data-settings-item="deployment.egress.mode">
            <button
              type="button"
              className={"seg-btn" + (!enforce ? " seg-btn--active" : "")}
              disabled={busy}
              onClick={() => setMode(false)}
            >
              log-only
            </button>
            <button
              type="button"
              className={"seg-btn" + (enforce ? " seg-btn--active" : "")}
              disabled={busy}
              onClick={() => setMode(true)}
            >
              enforce
            </button>
          </span>
          <button type="button" className="ghost" title={tr("admin.refresh")} onClick={() => void load()}>
            <Icon name="refresh" />
          </button>
        </div>
        {enforce ? (
          <p className="form-err">{tr("admin.egress_enforce_note")}</p>
        ) : (
          <p className="muted">{tr("admin.egress_logonly_note")}</p>
        )}
        {err && <p className="form-err">{err}</p>}
      </section>

      {/* agent-proposed entries awaiting approval (docs/log/20 M4) */}
      {proposed.length > 0 && (
        <section className="admin-panel" data-settings-item="deployment.egress.proposed">
          <h4>{tr("admin.egress_proposed")}</h4>
          {proposed.map((e) => (
            <Fragment key={e.id}>
            <div className="adm-allow-row">
              <EntryName entry={e.entry} />
              <span className="as-repo muted" title={e.reason}>{e.reason}</span>
              <span className="muted" title={e.added_by}>{e.added_by}</span>
              <span className="allow-acts">
                <button type="button" className="btn xs" disabled={busy} onClick={() => setState(e.id, "active")}>{tr("admin.approve")}</button>
                <button type="button" className="ghost xs" disabled={busy} onClick={() => setState(e.id, "retired")}>{tr("admin.reject")}</button>
              </span>
            </div>
            {isTcpEntry(e.entry) && (
              <div className="ps-note ps-note-warn egress-tcp-flag">
                {tr("admin.egress_tcp_flag", {
                  host: tcpEntryParts(e.entry)?.host ?? e.entry,
                  ports: tcpEntryParts(e.entry)?.ports ?? "",
                })}
              </div>
            )}
            </Fragment>
          ))}
        </section>
      )}

      {/* hosts an enabled agent needs that the product leaves to the admin */}
      {suggested.length > 0 && (
        <section className="admin-panel" data-settings-item="deployment.egress.suggested" data-testid="egress-suggest">
          <h4>{tr("admin.egress_suggest_title")}</h4>
          {suggested.map((h) => (
            <div key={h} className="adm-allow-row">
              <span className="as-name mono" title={h}>{h}</span>
              <span className="as-repo muted">{tr("admin.egress_suggest_agy")}</span>
              <span className="allow-acts">
                <button type="button" className="btn xs" disabled={busy || suggestAsking} onClick={() => void suggestAdd(h)}>{tr("admin.add")}</button>
              </span>
            </div>
          ))}
        </section>
      )}
      {suggestErr && <p className="form-err" data-testid="egress-suggest-err">{suggestErr}</p>}

      {/* active allowlist + add */}
      <section className="admin-panel" data-settings-item="deployment.egress.allowlist">
        <h4>{tr("admin.egress_allowlist")}</h4>
        <form className="egress-add" onSubmit={addEntry}>
          <span className="seg sm">
            <button type="button" className={"seg-btn" + (kind === "host" ? " seg-btn--active" : "")} onClick={() => setKind("host")}>
              {tr("admin.egress_kind_host")}
            </button>
            <button type="button" className={"seg-btn" + (kind === "tcp" ? " seg-btn--active" : "")} onClick={() => setKind("tcp")}>
              {tr("admin.egress_kind_tcp")}
            </button>
          </span>
          {kind === "host" ? (
            <input {...NO_AUTOFILL}
              type="text"
              value={entry}
              onChange={(e) => setEntry(e.target.value)}
              placeholder={tr("admin.egress_entry_ph")}
            />
          ) : (
            <>
              <input {...NO_AUTOFILL}
                type="text"
                value={tcpHost}
                onChange={(e) => setTcpHost(e.target.value)}
                placeholder={tr("admin.egress_tcp_host_ph")}
                aria-label={tr("admin.egress_tcp_host_ph")}
              />
              <input {...NO_AUTOFILL}
                type="text"
                className="egress-tcp-ports"
                value={tcpPorts}
                onChange={(e) => setTcpPorts(e.target.value)}
                placeholder={tr("admin.egress_tcp_ports_ph")}
                aria-label={tr("admin.egress_tcp_ports_ph")}
              />
            </>
          )}
          <input {...NO_AUTOFILL}
            type="text"
            value={reason}
            onChange={(e) => setReason(e.target.value)}
            placeholder={tr("admin.egress_reason_ph")}
          />
          <button
            type="submit"
            className="btn"
            disabled={busy || (kind === "tcp" ? !tcpParsed.ok : !entry.trim())}
          >
            {tr("admin.add")}
          </button>
        </form>
        {kind === "tcp" && <p className="muted egress-tcp-help">{tr("admin.egress_tcp_help")}</p>}
        {tcpProblem && <p className="form-err egress-tcp-err">{tcpProblem}</p>}
        {addErr && <p className="form-err egress-add-err">{addErr}</p>}
        {builtin.map((h) => (
          <div key={"builtin:" + h} className="adm-allow-row">
            <span className="as-name mono" title={h}>{h}</span>
            <span className="as-repo muted" title={tr("admin.egress_builtin_cp")}>{tr("admin.egress_builtin_cp")}</span>
            <span className="muted">{tr("admin.egress_builtin")}</span>
            <span className="allow-acts" />
          </div>
        ))}
        {active.length === 0 ? (
          <p className="muted">{tr("admin.egress_no_entries")}</p>
        ) : (
          active.map((e) => (
            <div key={e.id} className={"adm-allow-row" + (e.invalid_reason ? " adm-allow-invalid" : "")}>
              <EntryName entry={e.entry} />
              {e.invalid_reason ? (
                <span className="as-repo form-err egress-invalid" title={e.invalid_reason}>{tr("admin.egress_invalid_row")}</span>
              ) : (
                <span className="as-repo muted" title={e.reason}>{e.reason}</span>
              )}
              <span className="muted" title={e.added_by}>{e.added_by}</span>
              <span className="allow-acts">
                <button type="button" className="ghost xs" disabled={busy} onClick={() => setState(e.id, "retired")}>{tr("admin.retire")}</button>
              </span>
            </div>
          ))
        )}
      </section>

      {/* observed destinations */}
      <section className="admin-panel">
        <div className="usage-toolbar">
          <h4>{tr("admin.egress_observed")}</h4>
          <label>
            {tr("admin.period")}
            <select value={days} onChange={(e) => setDays(Number(e.target.value))}>
              <option value={1}>{tr("admin.days_1")}</option>
              <option value={7}>{tr("admin.days_7")}</option>
              <option value={30}>{tr("admin.days_30")}</option>
            </select>
          </label>
        </div>
        {data === null ? (
          <p className="muted">{tr("common.loading")}</p>
        ) : stats.length === 0 ? (
          <p className="muted">{tr("admin.egress_no_records")}</p>
        ) : (
          <div className="adm-egress">
            {stats.map((e) => (
              <div key={e.host} className="adm-egress-row">
                <span className="as-name mono" title={e.host}>{e.host}</span>
                <span className="egress-allow">{tr("admin.egress_allowed", { n: e.allowed })}</span>
                {e.blocked > 0 && <span className="egress-block">{e.blocked} {enforce ? tr("admin.egress_blocked") : tr("admin.egress_blocked_candidate")}</span>}
              </div>
            ))}
          </div>
        )}
      </section>
    </div>
  );
}

// --- TTS: administrator toggle for the VOICEVOX engine (docs/log/24 Phase 2) -------
// super_admin only. On AWS this moves the ECS service's desired count between 0 and 1 (started
// on demand, zero cost while stopped). Start to ready takes 1-2 minutes, so a 5s poll tracks
// the "preparing" state meanwhile, and auto routing falls back to Polly JP. Where the engine is
// not ECS-managed (a permanently running docker on dev, say) the toggle only enables or
// disables routing.
