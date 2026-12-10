// The catalog badge (ADR 0150 decision 2): mcporigin's verdict as af words it, what it names, the
// two times it carries (when the verdict was published, when the remote was read; never one for the
// other) and the link to the evidence on mcporigin. Not judged is af's own label: no time, no link.
import { useT } from "../../../lib/i18n/index.ts";
import type { MsgKey } from "../../../lib/i18n/index.ts";
import { fmtDateTime, DATETIME_FULL } from "../../../lib/intl.ts";
import type { CatalogBadge, CatalogPolicy, CheckedRemote } from "./mcpCatalogWire.ts";

type T = ReturnType<typeof useT>;

/** The tenant policy's levels, worded. */
export const POLICY_LABEL: Record<CatalogPolicy, MsgKey> = {
  official: "mcp.catalog_policy_official",
  "own-domain": "mcp.catalog_policy_own-domain",
  "not-warning": "mcp.catalog_policy_not-warning",
};

const LABEL: Record<string, MsgKey> = {
  official: "mcp.badge_official",
  "publisher-own-domain": "mcp.badge_publisher-own-domain",
  "third-party": "mcp.badge_third-party",
  warning: "mcp.badge_warning",
  "operator-not-confirmed": "mcp.badge_operator-not-confirmed",
  "not-judged": "mcp.badge_not-judged",
};

/** The badge's one-line label: "Official: Notion", "Publisher's own domain: example.com", … */
export function badgeLabel(tr: T, b: CatalogBadge): string {
  const key = LABEL[b.kind];
  if (!key) return tr("mcp.badge_unknown", { kind: b.kind });
  return tr(key, { org: b.organisationName || b.organisation || "", domain: b.domain || "" });
}

/** What the badge names beyond its label, one line each. mcporigin's reasons are shown as written. */
export function badgeDetails(tr: T, b: CatalogBadge): string[] {
  const out: string[] = [];
  switch (b.kind) {
    case "third-party": {
      const br = b.brand;
      const brand = br?.organisation || br?.term || br?.websiteDomain || br?.integrator;
      if (brand && b.operatorDomain) out.push(tr("mcp.badge_third_party_detail", { brand, operator: b.operatorDomain }));
      break;
    }
    case "warning":
      for (const f of b.warningFacts ?? []) {
        if (f.fact === "lookalike") out.push(tr("mcp.badge_fact_lookalike", { domain: f.domain ?? "", organisation: f.organisation || f.term || "" }));
        else if (f.fact === "status") out.push(tr("mcp.badge_fact_status", { status: f.status ?? "" }));
        else if (f.fact === "issuer") out.push(tr("mcp.badge_fact_issuer", { issuer: f.issuerDomain ?? "", host: f.hostDomain ?? "" }));
      }
      break;
    case "operator-not-confirmed":
      if (b.unconfirmedBy) out.push(tr("mcp.badge_not_confirmed_detail", { why: b.unconfirmedBy }));
      break;
    case "not-judged":
      out.push(tr("mcp.badge_not_judged_detail"));
      break;
  }
  for (const r of b.reasons ?? []) if (r && !out.includes(r)) out.push(r);
  return out;
}

// The shared badge primitive's tones: the two first-party badges read as fine, a Warning as one,
// a Third party as worth a look; Operator not confirmed and Not judged stay neutral.
const tone = (kind: string) =>
  kind === "official" || kind === "publisher-own-domain" ? " ui-badge-ok" : kind === "warning" ? " ui-badge-warn" : kind === "third-party" ? " ui-badge-accent" : "";

/** The badge alone, as a chip. */
export function BadgeChip({ badge }: { badge: CatalogBadge }) {
  const tr = useT();
  return (
    <span className={"ui-badge mcp-badge" + tone(badge.kind)} data-badge={badge.kind}>
      {badgeLabel(tr, badge)}
    </span>
  );
}

/** The badge with what it names, its times, the issuer it observed and the link to mcporigin.
 *  `compareIssuer`: the place compares the sign-in host with mcporigin's (the add, a definition's
 *  row), so a remote without an observed issuer says it was not compared rather than nothing. */
// issuerLine false leaves out where mcporigin saw the sign-in, for a caller that states it against
// another issuer itself (the confirmation of a changed issuer).
export function BadgeView({
  remote,
  badge,
  compareIssuer,
  issuerLine = true,
}: {
  remote?: CheckedRemote;
  badge?: CatalogBadge;
  compareIssuer?: boolean;
  issuerLine?: boolean;
}) {
  const tr = useT();
  const b = badge ?? remote?.badge;
  if (!b) return null;
  const details = badgeDetails(tr, b);
  const judged = b.kind !== "not-judged" && !!remote?.verdictAt;
  return (
    <div className="mcp-badge-view">
      <BadgeChip badge={b} />
      {details.length > 0 && (
        <ul className="mcp-badge-details">
          {details.map((d, i) => (
            <li key={i}>{d}</li>
          ))}
        </ul>
      )}
      {judged && remote && (
        <p className="muted mcp-badge-times">
          {tr("mcp.badge_verdict_at", { when: fmtDateTime(remote.verdictAt!, DATETIME_FULL) })}
          {" · "}
          {remote.readAt ? tr("mcp.badge_read_at", { when: fmtDateTime(remote.readAt, DATETIME_FULL) }) : tr("mcp.badge_not_read")}
          {issuerLine && remote.issuerHost && <> · {tr("mcp.badge_issuer_host", { host: remote.issuerHost })}</>}
          {remote.originUrl && safeOrigin(remote.originUrl) && (
            <>
              {" · "}
              <a href={remote.originUrl} target="_blank" rel="noopener noreferrer">
                {tr("mcp.badge_origin_link")}
              </a>
            </>
          )}
        </p>
      )}
      {issuerLine && compareIssuer && !remote?.issuerHost && <p className="muted mcp-badge-times">{tr("mcp.badge_issuer_not_compared")}</p>}
    </div>
  );
}

/** Only mcporigin's own pages are linked: the field is the Control Plane's, but a link out of the
 *  Console is checked where it is made. */
export const safeOrigin = (u: string): boolean => {
  try {
    const url = new URL(u);
    // Both: a blob: URL reports the https origin it embeds.
    return url.protocol === "https:" && url.origin === "https://mcporigin.dev";
  } catch {
    return false;
  }
};
