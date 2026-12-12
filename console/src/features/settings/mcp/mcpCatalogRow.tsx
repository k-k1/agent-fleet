// What a definition added from the catalog shows on its row (ADR 0150 decisions 1 and 5): where it
// came from, its badge now, and the notices of the daily check (the version deleted or gone, the
// issuer mcporigin observes on another host, a newer version and how its remote differs, a check
// that is stale). The catalog adds; it never maintains: nothing here changes the definition.
import { useT } from "../../../lib/i18n/index.ts";
import type { MsgKey } from "../../../lib/i18n/index.ts";
import { tMaybe } from "../../../lib/i18n/index.ts";
import { fmtDateTime, DATETIME_FULL } from "../../../lib/intl.ts";
import type { ReactNode } from "react";
import { BadgeChip, BadgeView } from "./mcpCatalogBadge.tsx";
import { catalogNotes } from "./mcpCatalogWire.ts";
import type { CatalogNote, CatalogRef, CatalogRefStatus } from "./mcpCatalogWire.ts";

const CHANGE: Record<string, MsgKey> = {
  none: "mcp.catalog_change_none",
  url: "mcp.catalog_change_url",
  host: "mcp.catalog_change_host",
  gone: "mcp.catalog_change_gone",
};

// tenant words the notes for a tenant definition's administrator: its check is the tenants' pool's,
// not a member's claim, and a newer version is adopted with `adopt` (the row's action) rather than
// by removing and adding again.
export function CatalogRowNotes({
  catalogRef: ref,
  status,
  tenant,
  adopt,
}: {
  catalogRef?: CatalogRef;
  status?: CatalogRefStatus;
  tenant?: boolean;
  adopt?: ReactNode;
}) {
  const tr = useT();
  if (!ref) return null;
  const notes = catalogNotes(ref, status);
  const warn = (n: CatalogNote) => n.kind === "lost" || n.kind === "deleted" || n.kind === "missing" || n.kind === "issuer-differs";
  return (
    <div className="mcp-catalog-row" data-testid="mcp-catalog-row">
      <p className="muted mcp-catalog-from">{tr("mcp.catalog_from", { name: ref.name, version: ref.version })}</p>
      {status?.badge && <BadgeView badge={status.badge} remote={status.remote} />}
      {notes.map((n, i) => (
        <div key={n.kind + i} className={"ps-note" + (warn(n) ? " ps-note-warn" : "")} data-note={n.kind}>
          {noteText(n)}
        </div>
      ))}
    </div>
  );
  function noteText(n: CatalogNote) {
    const sep = tr("mcp.catalog_sentence_sep");
    switch (n.kind) {
      case "lost":
        return <>{tMaybe("err.catalog_ref_lost") ?? ""}</>;
      case "deleted":
        return (
          <>
            {tr("mcp.catalog_note_deleted")}
            {n.message && <> {tr("mcp.catalog_note_deleted_msg", { msg: n.message })}</>}
          </>
        );
      case "missing":
        return <>{tr("mcp.catalog_note_missing")}</>;
      case "issuer-differs":
        return <>{tr("mcp.catalog_note_issuer_differs")}</>;
      case "stale":
        return <>{n.since ? tr("mcp.catalog_note_stale", { when: fmtDateTime(n.since, DATETIME_FULL) }) : tr("mcp.catalog_note_stale_never")}</>;
      case "newer":
        return (
          <>
            {tr("mcp.catalog_note_newer", { version: n.version })}
            {CHANGE[n.change] && <>{sep}{tr(CHANGE[n.change])}</>}
            {n.badge && <> <BadgeChip badge={n.badge} /> </>}
            {!n.badge && sep}
            {tenant ? tr("admin.mcp_cat_newer_adopt") : tr("mcp.catalog_note_newer_adopt")}
            {adopt && <> {adopt}</>}
          </>
        );
      case "pending":
        return <>{tr("mcp.catalog_note_pending")}</>;
      case "untracked":
        return <>{tr(tenant ? "admin.mcp_cat_untracked" : "mcp.catalog_note_untracked")}</>;
      case "other-registry":
        return <>{tr("mcp.catalog_note_other_registry")}</>;
    }
  }
}
