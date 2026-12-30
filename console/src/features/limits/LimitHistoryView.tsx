// LimitHistoryView — "Subscription limits" in Settings → Subscription usage (ADR 0148 decision 4, issues #5626, #5662).
//
// What it shows is the member's own history, never the board's: the CP answers it only for the
// membership the session resolves, with the tenant's board on, and with Cache-Control: no-store.
// The rules this view keeps:
//   - it asks again on open, on regaining focus and every 60 s, and every answer belongs to one
//     generation: a late answer from before a tenant switch, a sign-out or a newer read is dropped;
//   - a 403 (board off, membership gone) hides everything at once and forgets the cached account
//     names, and a failed refresh shows nothing stale as if it were current;
//   - the masked account names come from the workspace while it runs and are cached per user and
//     tenant, so a stopped workspace still names its lines; the cache is under the af prefix, which
//     logout's clearLocalState removes.
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { api, apiJSON, errText } from "../../core/api/client.ts";
import { WRITE_REFUSED_CODE } from "../../core/auth/writeRefused.ts";
import { useTenantStore, identityScope } from "../../core/store/tenant.ts";
import { fmtDateTime, TIME_HM, zonedDayKey } from "../../lib/intl.ts";
import { useT } from "../../lib/i18n/index.ts";
import { useInterval } from "../../lib/useInterval.ts";
import { Button } from "../../ui/Button.tsx";
import { useToast } from "../../ui/ToastProvider.tsx";
import { kindLabel } from "../../lib/sessionkind.ts";
import { NO_AUTOFILL } from "../../ui/noAutofill.ts";
import { useSettingsUI } from "../settings/store.ts";
import { useSettingsTarget } from "../settings/parts/useSettingsTarget.ts";
import { LimitHistoryChart } from "./LimitHistoryChart.tsx";
import {
  LIMIT_HISTORY_KINDS,
  accountColorClass,
  accountName,
  forecastText,
  forecastTimeFormatter,
  isHistoryKind,
  forgetScopeLabels,
  rememberScopeMember,
  labelCacheKey,
  panelTitle,
  readLabelCache,
  sortUnits,
  unitModel,
  writeLabelCache,
  type HistoryAnswer,
  type LabelMap,
} from "./limitHistory.ts";
import "./limits.css";

const REFRESH_MS = 60_000;
const TARGET_PREFIX = "limit-history:";

type Status = "loading" | "ready" | "off" | "failed";

export function LimitHistoryView() {
  const tr = useT();
  const toast = useToast();
  const scope = useTenantStore((s) => identityScope(s));
  const scopeRef = useRef(scope);
  scopeRef.current = scope;
  const requested = useSettingsUI((s) => s.settingsTarget);
  const [kind, setKind] = useState<string>(() => (requested?.startsWith(TARGET_PREFIX) ? requested.slice(TARGET_PREFIX.length) : "claude"));
  const [data, setData] = useState<HistoryAnswer | null>(null);
  const [status, setStatus] = useState<Status>("loading");
  const [labels, setLabels] = useState<LabelMap>({});
  const [now, setNow] = useState(() => Date.now());
  const [editing, setEditing] = useState<string | null>(null);
  const [draft, setDraft] = useState("");
  const genRef = useRef(0);
  const aliveRef = useRef(true);
  const labelsBusy = useRef(false);
  const memberRef = useRef<string | null>(null);
  // The generation of the newest history read that was approved and painted: a labels refusal that
  // belongs to an older read than this one is stale, one that does not is the newest word.
  const approvedGen = useRef(0);
  const pendingLabels = useRef<{ member: string; labels: LabelMap } | null>(null);
  const rootRef = useRef<HTMLDivElement>(null);
  // The view's height at the moment another agent was chosen. While that agent's answer is out the
  // charts are gone and the page would shrink, so the scroll container clamps scrollTop and the
  // agent buttons just pressed jump off screen; holding the height keeps them where they were.
  // Only the space is held, never the previous agent's data.
  const [heldHeight, setHeldHeight] = useState<number | null>(null);
  const activeKind = isHistoryKind(kind) ? kind : "claude";
  const kindRef = useRef(activeKind);
  kindRef.current = activeKind;

  // A target such as "limit-history:codex" (the chips' link) selects that agent's panels.
  useEffect(() => {
    if (requested?.startsWith(TARGET_PREFIX)) {
      const k = requested.slice(TARGET_PREFIX.length);
      if (isHistoryKind(k)) setKind(k);
    }
  }, [requested]);
  useSettingsTarget(rootRef, status !== "loading");

  // Hiding also ends every read still in flight: an older 200 that arrives after a refusal must not
  // bring the history back. Only the names cached for this scope's membership are forgotten.
  const hide = useCallback((to: Status) => {
    genRef.current++;
    memberRef.current = null;
    approvedGen.current = 0;
    pendingLabels.current = null;
    setData(null);
    setLabels({});
    setEditing(null);
    forgetScopeLabels(localStorage, scopeRef.current);
    setStatus(to);
  }, []);

  // What one read needs from this view. Every network failure (a refusal, or the promise itself
  // rejecting on a dropped connection) comes back as an error object.
  const read = useCallback(async (path: string) => {
    try {
      return await api(path);
    } catch {
      return { error: { status: 0, message: "" } };
    }
  }, []);

  // showLabels paints the names of one approved membership and caches them for it.
  const showLabels = useCallback((member: string, next: LabelMap) => {
    setLabels(next);
    writeLabelCache(localStorage, labelCacheKey(member), next);
  }, []);

  // The labels answer is judged on its own, when it arrives, against the scope and the generation of
  // the read that asked and against the membership the history on screen was approved for. A refusal
  // hides at once without waiting for the history, unless a history read newer than the one that
  // asked has been approved since (that one is the later word); a success counts only for the same
  // membership's history.
  const onLabels = useCallback(
    (l: Awaited<ReturnType<typeof api>>, at: string, gen: number) => {
      if (!aliveRef.current || scopeRef.current !== at) {
        if (l?.error?.status === 403) forgetScopeLabels(localStorage, at);
        return;
      }
      if (l?.error) {
        if (l.error.status === 403 && approvedGen.current <= gen) hide("off");
        return;
      }
      const member = String(l?.member ?? "");
      if (!member || !l?.labels) return;
      const next: LabelMap = {};
      for (const k of LIMIT_HISTORY_KINDS) if (l.labels[k]) next[k] = l.labels[k];
      if (memberRef.current === member) showLabels(member, next);
      else if (memberRef.current === null) pendingLabels.current = { member, labels: next };
    },
    [hide, showLabels],
  );

  const load = useCallback(async () => {
    const at = scopeRef.current;
    const gen = ++genRef.current;
    // The two reads are independent: the history is painted (or hidden) as soon as it answers, and
    // a slow Agent behind the labels never holds that back. Only one label read runs at a time, so
    // an Agent that stops answering is not asked again every minute.
    if (!labelsBusy.current) {
      labelsBusy.current = true;
      void read("api/usage/account-labels").then((l) => {
        labelsBusy.current = false;
        onLabels(l, at, gen);
      });
    }
    const h = await read(`api/limit-history?kind=${activeKind}`);
    if (!aliveRef.current || scopeRef.current !== at) {
      // The answer belongs to a scope that is gone (another tenant, a sign-out); a refusal in it
      // still means that scope's cached names must not survive.
      if (h?.error?.status === 403) forgetScopeLabels(localStorage, at);
      return;
    }
    // An answer older than a newer read, or than a hide, is dropped whole.
    if (genRef.current !== gen) return;
    if (h?.error) {
      // The board is off, or this membership is gone: nothing is kept on screen, nor cached.
      if (h.error.status === 403) return hide("off");
      // A failed read must not leave an old reading that looks current.
      memberRef.current = null;
      setData(null);
      setLabels({});
      setStatus("failed");
      return;
    }
    const member = String(h.member ?? "");
    memberRef.current = member;
    approvedGen.current = gen;
    rememberScopeMember(localStorage, at, member);
    setData(h as HistoryAnswer);
    setStatus("ready");
    setNow(Date.now());
    // The names cached for this membership show at once; the Agent's own answer replaces them, and
    // one that came in before the history waits for it here.
    const pending = pendingLabels.current;
    pendingLabels.current = null;
    if (pending && pending.member === member) showLabels(member, pending.labels);
    else setLabels(readLabelCache(localStorage, labelCacheKey(member)));
  }, [activeKind, hide, onLabels, read, showLabels]);
  const loadRef = useRef(load);
  loadRef.current = load;

  // A tenant or identity switch (or another agent) starts over: nothing of the previous one stays.
  useEffect(() => {
    memberRef.current = null;
    approvedGen.current = 0;
    pendingLabels.current = null;
    setData(null);
    setStatus("loading");
    setEditing(null);
    setLabels({});
    void load();
  }, [scope, activeKind, load]);

  // The held height ends with the loading it covered, whichever way the answer came out.
  useEffect(() => {
    if (status !== "loading") setHeldHeight(null);
  }, [status]);

  // Leaving the view ends what is in flight: an answer that comes back later paints nothing and
  // writes nothing, a sign-out's cleared cache included.
  useEffect(() => {
    aliveRef.current = true;
    return () => {
      aliveRef.current = false;
      genRef.current++;
    };
  }, []);

  useEffect(() => {
    const onVisible = () => {
      if (document.visibilityState === "visible") void load();
    };
    document.addEventListener("visibilitychange", onVisible);
    window.addEventListener("focus", onVisible);
    return () => {
      document.removeEventListener("visibilitychange", onVisible);
      window.removeEventListener("focus", onVisible);
    };
  }, [load]);
  useInterval(() => {
    if (document.visibilityState !== "hidden") void load();
  }, REFRESH_MS);
  useInterval(() => setNow(Date.now()), 30_000);

  const units = useMemo(() => sortUnits(data?.units ?? []), [data]);
  const accountN = useCallback((n: number) => tr("limits.history.account_n", { n }), [tr]);

  const saveNick = async (key: string, nickname: string | null) => {
    const at = scopeRef.current;
    const savedKind = activeKind;
    let res: Awaited<ReturnType<typeof api>>;
    try {
      res =
        nickname === null
          ? await api(`api/limit-history/labels?kind=${activeKind}&seriesKey=${encodeURIComponent(key)}`, { method: "DELETE" })
          : await apiJSON("api/limit-history/labels", "PUT", { kind: activeKind, seriesKey: key, nickname });
    } catch {
      res = { error: { status: 0, message: "" } };
    }
    if (!aliveRef.current) return;
    // A write refused because another user signed in says nothing about this member's history.
    const shutOut = res?.error?.status === 403 && res.error.code !== WRITE_REFUSED_CODE;
    if (scopeRef.current !== at) {
      if (shutOut) forgetScopeLabels(localStorage, at);
      return;
    }
    if (res?.error) {
      // A refusal ends every read still in flight, so a 200 that was already on its way cannot
      // bring the history back.
      if (shutOut) return hide("off");
      toast(res.error.status === 400 ? tr("limits.history.nick_failed") : errText(res.error));
      return;
    }
    // Another agent may have been chosen while this saved: its own read is already under way, and
    // this one would paint the saved agent's data into the new agent's panels.
    if (kindRef.current !== savedKind) return;
    setEditing(null);
    void loadRef.current();
  };

  return (
    <section
      className="ds-group lh-view"
      data-settings-target={TARGET_PREFIX + activeKind}
      data-settings-item="subscription.history"
      ref={rootRef}
      style={heldHeight !== null && status === "loading" ? { minHeight: heldHeight } : undefined}
    >
      <h4 className="ds-title">{tr("limits.history.title")}</h4>
      <p className="muted ds-note">{tr("limits.history.intro")}</p>
      <div className="lh-kinds" role="group" aria-label={tr("limits.history.kind")}>
        {LIMIT_HISTORY_KINDS.map((k) => (
          <button
            key={k}
            type="button"
            className={"uc-seg" + (k === activeKind ? " uc-seg--active" : "")}
            aria-pressed={k === activeKind}
            onClick={() => {
              if (k === activeKind) return;
              setHeldHeight(rootRef.current?.offsetHeight ?? null);
              setKind(k);
            }}
          >
            {kindLabel(k)}
          </button>
        ))}
      </div>
      {status === "loading" && <p className="muted">{tr("limits.history.loading")}</p>}
      {status === "failed" && <p className="muted">{tr("limits.history.failed")}</p>}
      {status === "off" && <p className="muted">{tr("limits.history.off")}</p>}
      {status === "ready" && data && (
        <>
          {data.accounts.length === 0 && <p className="muted">{tr("limits.history.empty")}</p>}
          {data.truncated && <p className="muted ds-note">{tr("limits.history.truncated")}</p>}
          {data.accounts.length > 0 && (
            <ul className="lh-legend">
              {data.accounts.map((a) => (
                <li key={a.key} className={accountColorClass(a.ordinal)} data-settings-item="subscription.nickname">
                  <span className="lh-swatch" aria-hidden="true" />
                  {editing === a.key ? (
                    <form
                      onSubmit={(e) => {
                        e.preventDefault();
                        if (draft.trim()) void saveNick(a.key, draft.trim());
                      }}
                    >
                      <input
                        value={draft}
                        {...NO_AUTOFILL}
                        maxLength={40}
                        autoFocus
                        aria-label={tr("limits.history.rename_label")}
                        placeholder={tr("limits.history.rename_placeholder")}
                        onChange={(e) => setDraft(e.target.value)}
                      />{" "}
                      <Button type="submit" disabled={!draft.trim()}>
                        {tr("common.save")}
                      </Button>{" "}
                      {a.nickname && (
                        <Button type="button" variant="ghost" onClick={() => void saveNick(a.key, null)}>
                          {tr("limits.history.nick_reset")}
                        </Button>
                      )}{" "}
                      <Button type="button" variant="ghost" onClick={() => setEditing(null)}>
                        {tr("common.cancel")}
                      </Button>
                    </form>
                  ) : (
                    <>
                      <span className="lh-name">{accountName(a, labels[activeKind], accountN)}</span>
                      {a.current && <span className="lh-cur">{tr("limits.history.current")}</span>}
                      <Button
                        type="button"
                        variant="ghost"
                        onClick={() => {
                          setDraft(a.nickname ?? "");
                          setEditing(a.key);
                        }}
                      >
                        {tr("limits.history.rename")}
                      </Button>
                    </>
                  )}
                </li>
              ))}
            </ul>
          )}
          {units.map((u) => {
            const m = unitModel(u, now);
            const text = forecastText(
              tr,
              m.forecast,
              forecastTimeFormatter(now, zonedDayKey, (t) => fmtDateTime(t, TIME_HM), (t) => fmtDateTime(t)),
            );
            return (
              <div key={u.unit} className="lh-panel">
                <h5>
                  {panelTitle(tr, activeKind, u.unit)} · {tr("limits.history.remaining")}
                </h5>
                <LimitHistoryChart model={m} accounts={data.accounts} title={panelTitle(tr, activeKind, u.unit)} />
                <ul className="lh-latest muted ds-note">
                  {m.latest.map((l) => {
                    const acc = data.accounts.find((a) => a.key === l.key);
                    return (
                      <li key={l.key} className={acc ? accountColorClass(acc.ordinal) : undefined}>
                        {tr("limits.history.latest", {
                          name: acc ? accountName(acc, labels[activeKind], accountN) : "",
                          pct: Math.round(l.rem),
                        })}
                      </li>
                    );
                  })}
                </ul>
                {text && <p className="muted ds-note lh-runout">{text}</p>}
              </div>
            );
          })}
          {units.some((u) => u.forecast.state === "forecast") && <p className="muted ds-note">{tr("limits.history.forecast_note")}</p>}
          <p className="muted ds-note">{tr("limits.history.names_note")}</p>
        </>
      )}
    </section>
  );
}
