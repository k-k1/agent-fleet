// The tenant's featured list (ADR 0150 decision 4), an admin card on the tenant's MCP section: the
// list members see, mcporigin's latest publication as this deployment holds it, the change set an
// apply makes, and the automatic apply. An apply takes the whole list in one step and is bound to
// the publication and the held list the change set was computed from; the first list is always an
// admin's apply. Taking a list in asks the Control Plane to fetch now, which it does only when its
// copy is over an hour old; it never applies anything.
import { useCallback, useEffect, useEffectEvent, useRef, useState } from "react";
import { errText } from "../../../core/api/client.ts";
import { useT } from "../../../lib/i18n/index.ts";
import type { MsgKey } from "../../../lib/i18n/index.ts";
import { fmtDateTime, DATETIME_FULL } from "../../../lib/intl.ts";
import { Icon } from "../../../ui/Icon.tsx";
import { isOk } from "../api.ts";
import type { Reply } from "../api.ts";
import { applyFeatured, getFeaturedAdmin, putFeaturedAuto, takeInFeatured } from "./mcpFeaturedApi.ts";
import { changeKinds, relativeText, remoteKey } from "./mcpFeaturedWire.ts";
import type { FeaturedAdmin, FeaturedChange, FeaturedRemote } from "./mcpFeaturedWire.ts";

type T = ReturnType<typeof useT>;

const TIER: Record<string, MsgKey> = {
  "first-party": "mcp.featured_tier_first-party",
  "third-party": "mcp.featured_tier_third-party",
  unconfirmed: "mcp.featured_tier_unconfirmed",
  warning: "mcp.featured_tier_warning",
};

const CHANGE: Record<string, MsgKey> = {
  version: "mcp.featured_change_version",
  url: "mcp.featured_change_url",
  url_maybe: "mcp.featured_change_url_maybe",
  tier: "mcp.featured_change_tier",
  relative: "mcp.featured_change_relative",
  issuer: "mcp.featured_change_issuer",
  position: "mcp.featured_change_position",
};

const FETCH_POLL_MS = 3000;

function takeInText(tr: T, v: FeaturedAdmin): string | null {
  switch (v.takeIn) {
    case "fetching":
      return null;
    case "fetched":
      return tr("mcp.featured_taken_in_fetched");
    case "failed":
      return tr("mcp.featured_taken_in_failed");
    case "fresh":
      return tr("mcp.featured_taken_in_fresh");
    case "wait": {
      const until = Date.parse(v.nextTakeInAt ?? "");
      if (!Number.isFinite(until)) return tr("mcp.featured_taken_in_skipped");
      return tr("mcp.featured_taken_in_wait", { n: Math.max(1, Math.ceil((until - Date.now()) / 60_000)) });
    }
    default:
      return tr("mcp.featured_taken_in_skipped");
  }
}

const when = (v?: string) => (v ? fmtDateTime(v, DATETIME_FULL) : "");
const tierText = (tr: T, r: FeaturedRemote) => (TIER[r.tier] ? tr(TIER[r.tier]) : r.tier);

function RemoteLine({ r }: { r: FeaturedRemote }) {
  const tr = useT();
  return (
    <span className="mcp-featured-remote">
      <span className="mcp-title">{r.title || r.name}</span> <span className="mcp-id">{r.version}</span>{" "}
      <code className="mcp-catalog-url">{r.url}</code> <span className="mcp-origin" data-tier={r.tier}>{tierText(tr, r)}</span>
      {relativeText(r.relativeTo) && (
        <span className="muted" data-relative>
          {" "}
          {tr("mcp.featured_relative", { who: relativeText(r.relativeTo) })}
        </span>
      )}{" "}
      <span className="muted" data-read-at={r.readAt ?? ""}>
        {r.readAt ? tr("mcp.featured_read_at", { when: when(r.readAt) }) : tr("mcp.featured_not_read")}
      </span>
    </span>
  );
}

// side is what one side of a change shows for kind k.
function side(tr: T, k: string, r: FeaturedRemote): string {
  switch (k) {
    case "version":
      return r.version;
    case "tier":
      return tierText(tr, r);
    case "issuer":
      return r.issuerHost || "—";
    case "relative":
      return relativeText(r.relativeTo) || "—";
    default:
      return r.url;
  }
}

function ChangedLine({ c }: { c: FeaturedChange }) {
  const tr = useT();
  return (
    <li data-change={remoteKey(c.after)}>
      <RemoteLine r={c.after} />
      <ul className="mcp-featured-what">
        {changeKinds(c).map((k) => (
          <li key={k} data-kind={k}>
            {tr(CHANGE[k], { from: side(tr, k, c.before), to: side(tr, k, c.after) })}
          </li>
        ))}
      </ul>
    </li>
  );
}

export function FeaturedCard({ slug }: { slug: string }) {
  const tr = useT();
  const [view, setView] = useState<FeaturedAdmin | null>(null);
  const [err, setErr] = useState("");
  const [said, setSaid] = useState<{ ok: boolean; text: string } | null>(null);
  const [action, setAction] = useState<"fetch" | "apply" | "auto" | null>(null);
  // Set synchronously: two clicks can arrive before the busy render disables the buttons.
  const inFlight = useRef(false);
  // A poll issued before an action cannot replace that action's answer.
  const actionVersion = useRef(0);

  const read = useCallback(async (live: () => boolean = () => true, signal?: AbortSignal) => {
    try {
      const r = await getFeaturedAdmin(slug, signal);
      if (!live()) return;
      if (isOk(r) && r && typeof r === "object" && "tenant" in r) {
        setView(r);
        setErr("");
        return r;
      } else setErr(tr("mcp.featured_load_failed", { msg: errText((r as { error?: never } | null)?.error) }));
    } catch (e) {
      if (live()) setErr(tr("mcp.featured_load_failed", { msg: errText(e instanceof Error ? e.message : String(e)) }));
    }
  }, [slug, tr]);

  useEffect(() => {
    const controller = new AbortController();
    setView(null);
    setSaid(null);
    void read(() => !controller.signal.aborted, controller.signal);
    return () => controller.abort();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [slug]);

  const watchingFetch = view?.fetching === true;
  const currentAttempt = useEffectEvent(() => view?.fetch?.attemptAt);
  useEffect(() => {
    if (!watchingFetch) return;
    // The result can be recorded before the local flight clears, so compare against the
    // attempt we saw when polling began.
    const attemptAt = currentAttempt();
    const controller = new AbortController();
    const poll = async () => {
      if (!inFlight.current) {
        const version = actionVersion.current;
        const live = () => !controller.signal.aborted && actionVersion.current === version;
        const next = await read(live, controller.signal);
        if (live() && next && !next.fetching) {
          if (next.fetch && next.fetch.attemptAt !== attemptAt) {
            const ok = !next.fetch.error;
            setSaid({ ok, text: tr(ok ? "mcp.featured_taken_in_fetched" : "mcp.featured_taken_in_failed") });
          }
          return;
        }
      }
      if (!controller.signal.aborted) timer = window.setTimeout(poll, FETCH_POLL_MS);
    };
    let timer = window.setTimeout(poll, FETCH_POLL_MS);
    return () => {
      window.clearTimeout(timer);
      controller.abort();
    };
  }, [watchingFetch, read, tr]);

  // One action at a time; its answer is the new view. A refusal says why and reads the view again,
  // so a moved list shows its new change set rather than the one the admin reviewed.
  const act = async (
    kind: NonNullable<typeof action>,
    run: () => Promise<Reply<FeaturedAdmin> | null>,
    message: (v: FeaturedAdmin) => string | null,
  ) => {
    if (inFlight.current) return;
    inFlight.current = true;
    actionVersion.current += 1;
    setAction(kind);
    setSaid(null);
    try {
      const r = await run().catch((e: unknown) => ({ error: { message: e instanceof Error ? e.message : String(e) } }));
      if (isOk(r) && r && typeof r === "object" && "tenant" in r) {
        setView(r);
        setErr("");
        const text = message(r);
        if (text) setSaid({ ok: r.takeIn !== "failed", text });
      } else {
        setSaid({ ok: false, text: tr("mcp.featured_failed", { msg: errText((r as { error?: never } | null)?.error) }) });
        await read();
      }
    } finally {
      inFlight.current = false;
      setAction(null);
    }
  };

  const v = view;
  const busy = action !== null;
  const fetching = watchingFetch || action === "fetch";
  const changes = v?.pending ? v.changes : undefined;
  const added = changes?.added ?? [];
  const removed = changes?.removed ?? [];
  const changed = changes?.changed ?? [];
  return (
    <section className="admin-panel mcp-featured-card" data-settings-item="tenant.mcp.featured" data-testid="mcp-featured-card">
      <h4>{tr("mcp.featured_title")}</h4>
      <p className="muted">{tr("mcp.featured_intro")}</p>
      {err && <p className="form-err">{err}</p>}
      {v && (
        <>
          {!v.served && (
            <p className="ps-note" data-testid="mcp-featured-off" data-off={v.featuredOff ? "featured" : "catalog"}>
              {tr(v.featuredOff ? "mcp.featured_switch_off" : "mcp.featured_not_served")}
            </p>
          )}
          <dl className="mcp-featured-facts">
            <dt>{tr("mcp.featured_held")}</dt>
            <dd data-testid="mcp-featured-held">
              {v.held
                ? tr("mcp.featured_held_line", {
                    n: (v.held.remotes ?? []).length,
                    generated: when(v.held.generatedAt),
                    applied: when(v.held.appliedAt),
                    by: v.held.appliedBy,
                  })
                : tr("mcp.featured_held_none")}
            </dd>
            <dt>{tr("mcp.featured_publication")}</dt>
            <dd data-testid="mcp-featured-publication">
              {v.publication
                ? tr("mcp.featured_publication_line", { generated: when(v.publication.generatedAt), fetched: when(v.publication.fetchedAt) })
                : tr("mcp.featured_publication_none")}
              {v.fetch?.error && (
                <span className="ps-note-warn" data-fetch-error={v.fetch.error}>
                  {" "}
                  {tr("mcp.featured_fetch_failed", { when: when(v.fetch.attemptAt), code: v.fetch.error })}
                </span>
              )}
            </dd>
          </dl>
          {v.pending && changes && (
            <div className="mcp-featured-changes" data-testid="mcp-featured-changes">
              <p className="ps-note">{v.held ? tr("mcp.featured_pending") : tr("mcp.featured_pending_first")}</p>
              {added.length > 0 && (
                <>
                  <h5>{tr("mcp.featured_added", { n: added.length })}</h5>
                  <ul data-section="added">
                    {added.map((r) => (
                      <li key={remoteKey(r)}>
                        <RemoteLine r={r} />
                      </li>
                    ))}
                  </ul>
                </>
              )}
              {removed.length > 0 && (
                <>
                  <h5>{tr("mcp.featured_removed", { n: removed.length })}</h5>
                  <ul data-section="removed">
                    {removed.map((r) => (
                      <li key={remoteKey(r)}>
                        <RemoteLine r={r} />
                      </li>
                    ))}
                  </ul>
                </>
              )}
              {changed.length > 0 && (
                <>
                  <h5>{tr("mcp.featured_changed", { n: changed.length })}</h5>
                  <ul data-section="changed">
                    {changed.map((c) => (
                      <ChangedLine key={remoteKey(c.after)} c={c} />
                    ))}
                  </ul>
                </>
              )}
              {added.length + removed.length + changed.length === 0 && <p className="muted">{tr("mcp.featured_no_changes")}</p>}
              <button
                type="button"
                className="primary"
                disabled={busy || !v.publication}
                onClick={() =>
                  v.publication &&
                  void act(
                    "apply",
                    () => applyFeatured(slug, v.publication!.digest, v.held?.digest ?? ""),
                    (n) => tr(n.served ? "mcp.featured_applied" : n.featuredOff ? "mcp.featured_applied_switch_off" : "mcp.featured_applied_off"),
                  )
                }
              >
                {tr("mcp.featured_apply")}
              </button>
            </div>
          )}
          {!v.pending && v.held && <p className="muted">{tr("mcp.featured_up_to_date")}</p>}
          <div className="mcp-featured-acts">
            <button
              type="button"
              className="ghost"
              disabled={busy || fetching || !v.served}
              onClick={() => void act("fetch", () => takeInFeatured(slug), (n) => takeInText(tr, n))}
            >
              {tr("mcp.featured_take_in")}
            </button>
            {fetching && (
              <span className="muted" role="status">
                <Icon name="loading" spin /> {tr("mcp.featured_fetching")}
              </span>
            )}
            <label className="mcp-check" data-settings-item="tenant.mcp.featured-auto">
              <input
                type="checkbox"
                checked={v.autoApply}
                disabled={busy || (!v.held && !v.autoApply)}
                onChange={(e) => {
                  const on = e.target.checked;
                  void act(
                    "auto",
                    () => putFeaturedAuto(slug, on),
                    (n) => tr(
                      !on
                        ? "mcp.featured_auto_off"
                        : n.served
                          ? "mcp.featured_auto_on"
                          : n.featuredOff
                            ? "mcp.featured_auto_on_switch_off"
                            : "mcp.featured_auto_on_off",
                    ),
                  );
                }}
              />
              {tr("mcp.featured_auto")}
            </label>
          </div>
          <p className="muted">{v.held ? tr("mcp.featured_auto_hint") : tr("mcp.featured_auto_first")}</p>
          {v.autoError && (
            <p className="ps-note ps-note-warn" data-auto-error={v.autoError}>
              {tr("mcp.featured_auto_failed", { when: when(v.autoErrorAt), code: v.autoError })}
            </p>
          )}
          {said && (
            <p className={said.ok ? "muted" : "form-err"} role="status">
              {said.text}
            </p>
          )}
        </>
      )}
    </section>
  );
}
