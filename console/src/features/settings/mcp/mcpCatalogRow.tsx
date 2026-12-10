// What a definition added from the catalog shows on its row (ADR 0150 decisions 1 and 5): where it
// came from, its badge now, and the notices of the daily check (the version deleted or gone, the
// issuer mcporigin observes on another host, a newer version and how its remote differs, a check
// that is stale). The catalog adds; it never maintains: nothing here changes the definition.
import { useT } from "../../../lib/i18n/index.ts";
import type { MsgKey } from "../../../lib/i18n/index.ts";
import { tMaybe } from "../../../lib/i18n/index.ts";
import { fmtDateTime, DATETIME_FULL } from "../../../lib/intl.ts";
import type { McpServer } from "./mcpWire.ts";
import { BadgeChip, BadgeView } from "./mcpCatalogBadge.tsx";
import { catalogNotes } from "./mcpCatalogWire.ts";
import type { CatalogNote, CatalogRefStatus } from "./mcpCatalogWire.ts";

const CHANGE: Record<string, MsgKey> = {
  none: "mcp.catalog_change_none",
  url: "mcp.catalog_change_url",
  host: "mcp.catalog_change_host",
  gone: "mcp.catalog_change_gone",
};

export function CatalogRowNotes({ s, status }: { s: McpServer; status?: CatalogRefStatus }) {
  const tr = useT();
  const ref = s.catalogRef;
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
            {tr("mcp.catalog_note_newer_adopt")}
          </>
        );
      case "pending":
        return <>{tr("mcp.catalog_note_pending")}</>;
      case "untracked":
        return <>{tr("mcp.catalog_note_untracked")}</>;
      case "other-registry":
        return <>{tr("mcp.catalog_note_other_registry")}</>;
    }
  }
}
