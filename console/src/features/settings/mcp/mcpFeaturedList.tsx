// The featured list a member sees above the catalog search (ADR 0150 decision 4): the list the
// tenant's admins applied, each remote read again from the Registry at the exact version listed.
// Entries are rendered by the catalog's own row (render), so badges and the add are the search's.
import { Fragment, useEffect, useState } from "react";
import type { ReactNode } from "react";
import { useT } from "../../../lib/i18n/index.ts";
import { fmtDateTime, DATETIME_FULL } from "../../../lib/intl.ts";
import { isOk } from "../api.ts";
import { getFeatured } from "./mcpFeaturedApi.ts";
import { featuredEntry } from "./mcpFeaturedWire.ts";
import type { CatalogEntry } from "./mcpCatalogWire.ts";
import type { FeaturedMember } from "./mcpFeaturedWire.ts";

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

export function FeaturedList({ list, render }: { list: FeaturedMember; render: (e: CatalogEntry) => ReactNode }) {
  const tr = useT();
  const items = list.items ?? [];
  if (items.length === 0 && !list.leftOut) return null;
  return (
    <div className="mcp-featured" data-testid="mcp-featured">
      <h5>{tr("mcp.featured_member_title")}</h5>
      <p className="muted ds-note">
        {tr("mcp.featured_member_intro", { when: list.generatedAt ? fmtDateTime(list.generatedAt, DATETIME_FULL) : "" })}
      </p>
      <ul className="ssm-list mcp-catalog-list">
        {items.map((it) => {
          const e = featuredEntry(it);
          if (e) return <Fragment key={it.name + "@" + it.version}>{render(e)}</Fragment>;
          return (
            <li key={it.name + "@" + it.version} className="ssm-item mcp-catalog-entry" data-entry={it.name} data-featured-unread>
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
    </div>
  );
}
