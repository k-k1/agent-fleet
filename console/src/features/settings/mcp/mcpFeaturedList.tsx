// The featured list a member sees above the catalog search (ADR 0150 decision 4): the list the
// tenant's admins applied, each remote read again from the Registry at the exact version listed.
// Entries are rendered by the catalog's own row (render), so badges and the add are the search's;
// each says, dated, how mcporigin listed it, apart from its current badge.
import { Fragment, useEffect, useState } from "react";
import type { ReactNode } from "react";
import { useT } from "../../../lib/i18n/index.ts";
import type { MsgKey } from "../../../lib/i18n/index.ts";
import { fmtDateTime, DATETIME_FULL } from "../../../lib/intl.ts";
import { isOk } from "../api.ts";
import { getFeatured } from "./mcpFeaturedApi.ts";
import { featuredEntry, relativeText, remoteKey } from "./mcpFeaturedWire.ts";
import type { CatalogEntry } from "./mcpCatalogWire.ts";
import type { FeaturedListed, FeaturedMember } from "./mcpFeaturedWire.ts";

/** The tenant's featured list, or null while unread, when none is held, or when it cannot be read
 *  (the search below is unaffected). */
export function useFeatured(enabled: boolean): FeaturedMember | null {
  const [list, setList] = useState<FeaturedMember | null>(null);
  useEffect(() => {
    if (!enabled) return;
    let live = true;
    void getFeatured()
      .then((r) => live && setList(isOk(r) && r && typeof r === "object" && r.held ? r : null))
      .catch(() => live && setList(null));
    return () => {
      live = false;
    };
  }, [enabled]);
  return list;
}

export const TIER_LABEL: Record<string, MsgKey> = {
  "first-party": "mcp.featured_tier_first-party",
  "third-party": "mcp.featured_tier_third-party",
  unconfirmed: "mcp.featured_tier_unconfirmed",
  warning: "mcp.featured_tier_warning",
};

const when = (v?: string) => (v ? fmtDateTime(v, DATETIME_FULL) : "");

function ListedLine({ l }: { l: FeaturedListed }) {
  const tr = useT();
  const tier = TIER_LABEL[l.tier] ? tr(TIER_LABEL[l.tier]) : l.tier;
  const rel = relativeText(l.relativeTo);
  return (
    <p className="muted mcp-featured-listed" data-listed={l.tier}>
      {tr("mcp.featured_listed", { tier: rel ? `${tier} (${rel})` : tier, published: when(l.publishedAt) })}{" "}
      {l.readAt ? tr("mcp.featured_listed_read", { when: when(l.readAt) }) : tr("mcp.featured_listed_not_read")}
    </p>
  );
}

export function FeaturedList({ list, render }: { list: FeaturedMember; render: (e: CatalogEntry) => ReactNode }) {
  const tr = useT();
  const items = list.items ?? [];
  const unmatched = list.unmatched ?? 0;
  if (items.length === 0 && !list.leftOut && !unmatched) return null;
  return (
    <div className="mcp-featured" data-testid="mcp-featured">
      <h5>{tr("mcp.featured_member_title")}</h5>
      <p className="muted ds-note">
        {tr("mcp.featured_member_intro", { when: list.generatedAt ? fmtDateTime(list.generatedAt, DATETIME_FULL) : "" })}
      </p>
      <ul className="ssm-list mcp-catalog-list">
        {items.map((it) => {
          const key = remoteKey(it);
          const e = featuredEntry(it);
          if (e)
            return (
              <Fragment key={key}>
                <li className="mcp-featured-item" data-featured={key}>
                  {it.listed && <ListedLine l={it.listed} />}
                  <ul className="ssm-list">{render(e)}</ul>
                </li>
              </Fragment>
            );
          return (
            <li key={key} className="ssm-item mcp-catalog-entry" data-entry={it.name} data-featured={key} data-featured-unread>
              <div className="ssm-item-head mcp-catalog-entry-head">
                <span className="ssm-alias mcp-title">{it.title || it.name}</span>
                <span className="mcp-id">{it.version}</span>
              </div>
              <p className="muted">{it.overBound ? tr("mcp.featured_over_bound") : tr("mcp.featured_unavailable")}</p>
            </li>
          );
        })}
      </ul>
      {list.leftOut > 0 && <p className="muted" data-testid="mcp-featured-left-out">{tr("mcp.featured_left_out", { n: list.leftOut })}</p>}
      {unmatched > 0 && <p className="muted" data-testid="mcp-featured-unmatched">{tr("mcp.featured_unmatched", { n: unmatched })}</p>}
    </div>
  );
}
