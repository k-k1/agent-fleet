import { useState, type CSSProperties } from "react";
import { useT } from "../../../lib/i18n/index.ts";
import { kindDisplayName } from "../../../lib/sessionkind.ts";
import { PROVIDER_NAME } from "../items/connections.ts";
import { itemText } from "../items/title.ts";
import { useSettingsUI } from "../store.ts";
import type { AgentAccess } from "./agentAccess.ts";
import { agentMap, providerName, type AgentLink, type MapProvider } from "./agentMap.ts";
import { isProviderPage } from "./agentPages.ts";
import { PAYER_LABEL, payerOf, type Payer } from "./PayerLabel.tsx";

const PAYERS = Object.keys(PAYER_LABEL) as Payer[];
const payerClass = (route: string) => `agent-map-payer--${payerOf(route) ?? "other"}`;
const lineClass = (l: Pick<AgentLink, "state" | "own">) =>
  (l.own ? " agent-map-line--own" : "") + (l.state === "unknown" ? " agent-map-line--unknown" : l.state === "usable" ? "" : " agent-map-line--idle");

/**
 * AgentMapView draws which agent runs on which provider (ADR 0162 decision 6). It is for reading and
 * moving around: a name opens its page, and nothing is connected by drawing. The lines are hidden from
 * a screen reader, because the table under it says the same in words.
 */
export function AgentMapView({ access }: { access: AgentAccess }) {
  const tr = useT();
  const [all, setAll] = useState(false);
  const [hot, setHot] = useState<string | null>(null);
  const shared = agentMap(access, true);
  const every = agentMap(access, false);
  // With nothing shared, or nothing else, the two choices would show the same or nothing at all.
  const choice = shared.links.length > 0 && shared.links.length < every.links.length;
  const { agents, providers, links } = choice && !all ? shared : every;
  if (links.length === 0) return null;

  // Each side shares out the whole height evenly, as the names beside it do.
  const at = (i: number, n: number) => ((i + 0.5) * 100) / n;
  const open = (page: string) => useSettingsUI.getState().openSettings(page);
  const pageName = ({ page }: MapProvider) => (isProviderPage(page) ? itemText(tr, PROVIDER_NAME[page]) : kindDisplayName(page));
  const light = (key: string) => ({
    onMouseEnter: () => setHot(key),
    onMouseLeave: () => setHot(null),
    onFocus: () => setHot(key),
    onBlur: () => setHot(null),
  });
  const line = (cls: string) => (
    <svg className="agent-map-key-line" viewBox="0 0 28 6" aria-hidden="true">
      <path className={"agent-map-line" + cls} d="M0 3H28" />
    </svg>
  );
  return (
    <section className="agent-map" data-testid="agent-map">
      {choice && (
        <div className="seg choice-seg" role="group" aria-label={tr("agentpage.map_range")}>
          {[false, true].map((v) => (
            <button key={String(v)} type="button" className={"seg-btn" + (all === v ? " seg-btn--active" : "")} aria-pressed={all === v} onClick={() => setAll(v)}>
              {tr(v ? "agentpage.map_all" : "agentpage.map_shared")}
            </button>
          ))}
        </div>
      )}
      <ul className="agent-map-key">
        {PAYERS.filter((p) => links.some((l) => payerOf(l.route) === p)).map((p) => (
          <li key={p}>
            <i className={`agent-map-dot agent-map-payer--${p}`} aria-hidden="true" />
            {tr(PAYER_LABEL[p])}
          </li>
        ))}
        {links.some((l) => l.own) && <li>{line(" agent-map-line--own")} {tr("agentpage.own")}</li>}
        {links.some((l) => l.state !== "usable" && l.state !== "unknown") && <li>{line(" agent-map-line--idle")} {tr("agentpage.map_idle")}</li>}
        {links.some((l) => l.state === "unknown") && <li>{line(" agent-map-line--unknown")} {tr("agentpage.state_unknown")}</li>}
      </ul>
      <div className="agent-map-heads">
        <span>{tr("agentpage.col_agent")}</span>
        <span>{tr("agentpage.map_providers")}</span>
      </div>
      <div className="agent-map-flow" style={{ "--rows": Math.max(agents.length, providers.length) } as CSSProperties}>
        <div className="agent-map-side agent-map-side--agents">
          {agents.map((k) => (
            <button key={k} type="button" className="agent-map-name" data-map-agent={k} onClick={() => open(k)} {...light(k)}>
              <span>{kindDisplayName(k)}</span>
              <i className="agent-map-dot" aria-hidden="true" />
            </button>
          ))}
        </div>
        <svg className="agent-map-lines" viewBox="0 0 100 100" preserveAspectRatio="none" aria-hidden="true">
          {/* What can be used now lies on top. */}
          {[...links]
            .sort((a, b) => Number(a.state === "usable") - Number(b.state === "usable"))
            .map((l) => {
              const from = at(agents.indexOf(l.kind), agents.length);
              const to = at(providers.findIndex((p) => p.route === l.route), providers.length);
              const dim = hot !== null && hot !== l.kind && hot !== l.route;
              return (
                <path
                  key={l.kind + " " + l.route}
                  data-link={`${l.kind} ${l.route}`}
                  className={`agent-map-line ${payerClass(l.route)}${lineClass(l)}${dim ? " agent-map-line--dim" : ""}`}
                  d={`M0 ${from}C50 ${from} 50 ${to} 100 ${to}`}
                />
              );
            })}
        </svg>
        <div className="agent-map-side">
          {providers.map((p) => (
            <button
              key={p.route}
              type="button"
              className="agent-map-name"
              data-map-provider={p.route}
              title={tr("agentpage.open", { name: pageName(p) })}
              onClick={() => open(p.page)}
              {...light(p.route)}
            >
              <i className={`agent-map-dot ${payerClass(p.route)}`} aria-hidden="true" />
              <span>{providerName(tr, p.route)}</span>
            </button>
          ))}
        </div>
      </div>
      <p className="ps-note">{tr("agentpage.map_note")}</p>
    </section>
  );
}
