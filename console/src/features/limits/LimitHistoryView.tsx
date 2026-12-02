// LimitHistoryView — "Subscription limits" in Settings → Usage (ADR 0148 decision 4, issue #5626).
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
import { useTenantStore, identityScope } from "../../core/store/tenant.ts";
import { fmtDateTime, TIME_HM } from "../../lib/intl.ts";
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
  isHistoryKind,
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
  const tenant = useTenantStore((s) => s.tenant);
  const user = useTenantStore((s) => s.whoami?.email || s.whoami?.user || "");
  const scopeRef = useRef(scope);
  scopeRef.current = scope;
  const cacheKey = labelCacheKey(user, tenant);
  const requested = useSettingsUI((s) => s.settingsTarget);
  const [kind, setKind] = useState<string>(() => (requested?.startsWith(TARGET_PREFIX) ? requested.slice(TARGET_PREFIX.length) : "claude"));
  const [data, setData] = useState<HistoryAnswer | null>(null);
  const [status, setStatus] = useState<Status>("loading");
  const [labels, setLabels] = useState<LabelMap>(() => readLabelCache(localStorage, cacheKey));
  const [now, setNow] = useState(() => Date.now());
  const [editing, setEditing] = useState<string | null>(null);
  const [draft, setDraft] = useState("");
  const genRef = useRef(0);
  const rootRef = useRef<HTMLDivElement>(null);
  const activeKind = isHistoryKind(kind) ? kind : "claude";

  // A target such as "limit-history:codex" (the chips' link) selects that agent's panels.
  useEffect(() => {
    if (requested?.startsWith(TARGET_PREFIX)) {
      const k = requested.slice(TARGET_PREFIX.length);
      if (isHistoryKind(k)) setKind(k);
    }
  }, [requested]);
  useSettingsTarget(rootRef, status !== "loading");

  const hide = useCallback(
    (to: Status) => {
      setData(null);
      setLabels({});
      try {
        localStorage.removeItem(cacheKey);
      } catch {
        /* storage unavailable */
      }
      setStatus(to);
    },
    [cacheKey],
  );

  const load = useCallback(async () => {
    const at = scopeRef.current;
    const gen = ++genRef.current;
    const [h, l] = await Promise.all([api(`api/limit-history?kind=${activeKind}`), api("api/usage/account-labels")]);
    // Every answer belongs to one generation of one scope; an older one is dropped whole.
    if (scopeRef.current !== at || genRef.current !== gen) return;
    if (h?.error) {
      // The board is off, or this membership is gone: nothing is kept on screen, nor cached.
      if (h.error.status === 403) return hide("off");
      // A failed refresh must not leave an old reading that looks current.
      setData(null);
      setStatus("failed");
      return;
    }
    if (l?.error?.status === 403) return hide("off");
    setData(h as HistoryAnswer);
    setStatus("ready");
    setNow(Date.now());
    // The workspace was stopped or the Agent did not answer: keep the names already cached.
    if (!l?.error && l?.labels) {
      const next: LabelMap = {};
      for (const k of LIMIT_HISTORY_KINDS) if (l.labels[k]) next[k] = l.labels[k];
      setLabels(next);
      writeLabelCache(localStorage, cacheKey, next);
    }
  }, [activeKind, cacheKey, hide]);

  // A tenant or identity switch (or another agent) starts over: nothing of the previous one stays.
  useEffect(() => {
    setData(null);
    setStatus("loading");
    setEditing(null);
    setLabels(readLabelCache(localStorage, cacheKey));
    void load();
  }, [scope, activeKind, load, cacheKey]);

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
    const res =
      nickname === null
        ? await api(`api/limit-history/labels?kind=${activeKind}&seriesKey=${encodeURIComponent(key)}`, { method: "DELETE" })
        : await apiJSON("api/limit-history/labels", "PUT", { kind: activeKind, seriesKey: key, nickname });
    if (scopeRef.current !== at) return;
    if (res?.error) {
      if (res.error.status === 403) return hide("off");
      toast(res.error.status === 400 ? tr("limits.history.nick_failed") : errText(res.error));
      return;
    }
    setEditing(null);
    void load();
  };

  return (
    <section className="ds-group lh-view" data-settings-target={TARGET_PREFIX + activeKind} ref={rootRef}>
      <h4 className="ds-title">{tr("limits.history.title")}</h4>
      <p className="muted ds-note">{tr("limits.history.intro")}</p>
      <div className="lh-kinds" role="group" aria-label={tr("limits.history.kind")}>
        {LIMIT_HISTORY_KINDS.map((k) => (
          <button
            key={k}
            type="button"
            className={"uc-seg" + (k === activeKind ? " uc-seg--active" : "")}
            aria-pressed={k === activeKind}
            onClick={() => setKind(k)}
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
                <li key={a.key} className={accountColorClass(a.ordinal)}>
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
            const text = forecastText(tr, m.forecast, (t) => fmtDateTime(t, TIME_HM));
            return (
              <div key={u.unit} className="lh-panel">
                <h5>
                  {panelTitle(tr, activeKind, u.unit)} · {tr("limits.history.remaining")}
                </h5>
                <LimitHistoryChart model={m} accounts={data.accounts} title={panelTitle(tr, activeKind, u.unit)} />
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
