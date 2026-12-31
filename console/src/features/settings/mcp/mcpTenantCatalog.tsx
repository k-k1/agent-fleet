// The tenant administrator's side of the MCP catalog (ADR 0150 decisions 5 and 6): distributing a
// catalog entry as a tenant definition pinned to it, adopting a newer version into a pinned
// definition, and confirming the authorization server a pinned definition moved to. The Control
// Plane decides every one of them on fresh reads and the administrator's own connection test; the
// Console only shows what it answered, and repeats a request with the confirmation token a 409
// mcp_catalog_confirm gave.
import { useEffect, useRef, useState } from "react";
import type { FormEvent } from "react";
import { errText } from "../../../core/api/client.ts";
import { Modal } from "../../../ui/Modal.tsx";
import { Button } from "../../../ui/Button.tsx";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";
import { useT } from "../../../lib/i18n/index.ts";
import type { MsgKey } from "../../../lib/i18n/index.ts";
import { fmtDateTime, DATETIME_FULL } from "../../../lib/intl.ts";
import { isOk } from "../api.ts";
import { NAME_RE } from "./mcpWire.ts";
import type { TenantServer } from "./mcpWire.ts";
import { ProbeView } from "./mcpServerRow.tsx";
import { ModalField } from "./McpCatalog.tsx";
import { BadgeView } from "./mcpCatalogBadge.tsx";
import { CatalogRowNotes } from "./mcpCatalogRow.tsx";
import { confirmTenantCatalogIssuer, distributeFromCatalog, getTenantCatalogStatus } from "./mcpCatalogApi.ts";
import { adoptable, reasonParts, statusById, statusForPin, suggestDefName } from "./mcpCatalogWire.ts";
import type {
  CatalogBadge,
  CatalogConfirmRefusal,
  CatalogRef,
  CatalogRefStatus,
  DistributeAnswer,
  DistributeRequest,
  EgressProposal,
  IssuerConfirmAnswer,
} from "./mcpCatalogWire.ts";
import { useReportEdited } from "../parts/dirtyScope.tsx";

type T = ReturnType<typeof useT>;

/** The daily check's status of the tenant's pinned definitions, by definition id. Read again when
 *  `version` changes (the list was read again). Absent while unread, and on a deployment with the
 *  catalog off (the rows then show where they came from, and nothing of the check). */
export function useTenantCatalogStatus(slug: string, version: number, any: boolean): Map<string, CatalogRefStatus> {
  const [st, setSt] = useState<Map<string, CatalogRefStatus>>(() => new Map());
  useEffect(() => {
    if (!slug || !any) {
      setSt(new Map());
      return;
    }
    let live = true;
    void getTenantCatalogStatus(slug)
      .then((r) => live && setSt(isOk(r) ? statusById(r) : new Map()))
      .catch(() => live && setSt(new Map()));
    return () => {
      live = false;
    };
  }, [slug, version, any]);
  return st;
}

/** Whether a 2xx answer is the server the Control Plane wrote: anything else (an empty or HTML
 *  body from a proxy) is no evidence that the write happened, and is not reported as done. */
const isWritten = (r: unknown): r is { server: { catalogRef: CatalogRef } } => {
  const server = (r as { server?: { catalogRef?: unknown } } | null)?.server;
  return !!server && typeof server === "object" && !!server.catalogRef && typeof server.catalogRef === "object";
};

/** What the egress proposals of a distribution say, as toasts. */
function egressToasts(tr: T, toast: ReturnType<typeof useToast>, egress: EgressProposal[] | undefined) {
  const proposed = (egress ?? []).filter((x) => x.state === "proposed").map((x) => x.host);
  const capped = (egress ?? []).filter((x) => x.state === "capped").map((x) => x.host);
  if (proposed.length) toast(tr("mcp.catalog_egress_proposed", { hosts: proposed.join(", ") }), { kind: "info" });
  if (capped.length) toast(tr("mcp.catalog_egress_capped", { hosts: capped.join(", ") }), { kind: "warn" });
}

/** A pinned definition's catalog part of its admin row: where it came from, the daily check's
 *  notes, the issuer a member reported, and the two actions (adopt the newer version, confirm a new
 *  authorization server). */
export function TenantCatalogRow({
  s,
  status,
  disabled,
  onAdopt,
  onConfirmIssuer,
}: {
  s: TenantServer;
  status?: CatalogRefStatus;
  disabled: boolean;
  onAdopt: (version: string) => void;
  onConfirmIssuer: () => void;
}) {
  const tr = useT();
  const ref = s.catalog_ref;
  if (!ref) return null;
  const st = statusForPin(status, ref);
  const newer = adoptable(st);
  const pending = s.catalog_issuer_pending;
  // Only a definition pinned to an OAuth issuer at its own URL has one to confirm.
  const confirmable = s.auth === "oauth" && !ref.noOAuth && ref.url === s.url;
  return (
    <div className="adm-mcp-catalog" data-testid="adm-mcp-catalog">
      <CatalogRowNotes
        catalogRef={ref}
        status={st}
        tenant
        adopt={
          newer ? (
            <button type="button" className="ghost xs" disabled={disabled} onClick={() => onAdopt(newer.version)}>
              {tr("admin.mcp_cat_adopt_btn", { version: newer.version })}
            </button>
          ) : undefined
        }
      />
      {pending && (
        <div className="ps-note ps-note-warn" data-note="issuer-pending">
          {tr("admin.mcp_cat_issuer_pending", { issuer: pending })}
          {tr("mcp.catalog_sentence_sep")}
          {tr("admin.mcp_cat_issuer_pending_hint")}
        </div>
      )}
      {confirmable && (
        <button type="button" className="ghost xs" disabled={disabled} onClick={onConfirmIssuer} data-testid="adm-mcp-confirm-issuer">
          {tr("admin.mcp_cat_issuer_btn")}
        </button>
      )}
    </div>
  );
}

const FACT: Record<string, MsgKey> = {
  lookalike: "admin.mcp_cat_fact_lookalike",
  status: "admin.mcp_cat_fact_status",
  issuer: "admin.mcp_cat_fact_issuer",
  url: "admin.mcp_cat_fact_url",
};

const COMPARISON: Record<string, MsgKey> = {
  "not-compared": "admin.mcp_cat_check_not_compared",
  "same-host": "admin.mcp_cat_check_same_host",
  "different-host": "admin.mcp_cat_check_different_host",
};

const issuerText = (tr: T, ref: Pick<CatalogRef, "issuer" | "noOAuth"> | undefined): string =>
  !ref ? "" : ref.noOAuth ? tr("admin.mcp_cat_no_oauth") : ref.issuer || tr("admin.mcp_cat_no_issuer");

/** What a 409 mcp_catalog_confirm asks the administrator to confirm: the reference the request
 *  writes (as just read and tested), the pin now for an adoption or an issuer move, the badge, why
 *  it needs a confirmation, and how the issuer compared with mcporigin's observation. */
export function ConfirmPanel({ r }: { r: CatalogConfirmRefusal }) {
  const tr = useT();
  const parts = reasonParts(r.confirm?.reason ?? "");
  const badge: CatalogBadge | undefined = r.badge ?? (r.confirm ? { kind: r.confirm.badge } : undefined);
  const moved = parts.some((p) => p.kind === "issuer-moved");
  return (
    <div className="mcp-catalog-confirm" data-testid="mcp-catalog-confirm" role="alert">
      <p className="ps-note ps-note-warn">{tr("admin.mcp_cat_confirm_lead")}</p>
      {r.target && (
        <dl className="mcp-catalog-target">
          <dt>{tr("admin.mcp_cat_target_entry")}</dt>
          <dd>
            {r.target.name} {r.target.version}
          </dd>
          <dt>URL</dt>
          <dd>
            <code className="mcp-catalog-url">{r.target.url}</code>
          </dd>
          {moved && r.pinned && (
            <>
              <dt>{tr("admin.mcp_cat_issuer_from")}</dt>
              <dd className="mono">{issuerText(tr, r.pinned)}</dd>
            </>
          )}
          <dt>{moved ? tr("admin.mcp_cat_issuer_to") : tr("admin.mcp_cat_issuer")}</dt>
          <dd className="mono">{issuerText(tr, r.target)}</dd>
        </dl>
      )}
      {badge && <BadgeView badge={badge} />}
      <ul className="mcp-catalog-reasons">
        {parts.map((p, i) => (
          <li key={i} data-reason={p.kind}>
            {p.kind === "warning"
              ? tr("admin.mcp_cat_reason_warning", { facts: p.facts.map((f) => (FACT[f] ? tr(FACT[f]) : f)).join(", ") })
              : p.kind === "issuer-host"
                ? tr("admin.mcp_cat_reason_issuer_host")
                : p.kind === "issuer-moved"
                  ? tr("admin.mcp_cat_reason_issuer_moved")
                  : tr("admin.mcp_cat_reason_badge")}
          </li>
        ))}
      </ul>
      {r.issuerCheck && COMPARISON[r.issuerCheck.comparison] && (
        <p className="muted" data-issuer-check={r.issuerCheck.comparison}>
          {tr(COMPARISON[r.issuerCheck.comparison], {
            observed: r.issuerCheck.observedIssuer ?? "",
            when: r.issuerCheck.observedAt ? fmtDateTime(r.issuerCheck.observedAt, DATETIME_FULL) : "",
          })}
          {r.issuerCheck.comparison === "not-compared" && r.issuerCheck.observedIssuer && (
            <>
              {" "}
              {tr("admin.mcp_cat_check_observed", {
                observed: r.issuerCheck.observedIssuer,
                when: r.issuerCheck.observedAt ? fmtDateTime(r.issuerCheck.observedAt, DATETIME_FULL) : "",
              })}
            </>
          )}
        </p>
      )}
    </div>
  );
}

/** What a distribution starts from: a catalog entry's remote, as the search showed it. */
export interface DistributeSource {
  name: string;
  version: string;
  remoteIndex: number;
  title?: string;
  url?: string;
  badge?: CatalogBadge;
}

/** The dialog of a distribution or an adoption. A new definition is named and placed here; an
 *  adoption keeps the definition's own. The first request runs the connection test; one that needs
 *  a confirmation shows what it is about, and the confirm repeats the request with its token. */
export function DistributeDialog({
  slug,
  source,
  adopt,
  taken,
  onClose,
  onDone,
}: {
  slug: string;
  source: DistributeSource;
  adopt?: TenantServer;
  taken: readonly string[];
  onClose: () => void;
  onDone: () => void;
}) {
  const tr = useT();
  const toast = useToast();
  const [defName, setDefName] = useState(() => suggestDefName(source.name, taken));
  const [label, setLabel] = useState(source.title ?? "");
  const [assistant, setAssistant] = useState(true);
  const [session, setSession] = useState(true);
  const [busy, setBusy] = useState(false);
  // Set synchronously: two submit events can arrive before the busy render disables the button.
  const inFlight = useRef(false);
  // The request a confirmation is about: its token is bound to it, so the confirm repeats exactly
  // that request, never whatever the fields hold now.
  const [asked, setAsked] = useState<{ req: DistributeRequest; refusal: CatalogConfirmRefusal } | null>(null);
  const [refusal, setRefusal] = useState<CatalogConfirmRefusal | null>(null);
  const [problem, setProblem] = useState("");
  useReportEdited([defName, label, assistant, session]);
  const nameOk = NAME_RE.test(defName);
  const token = asked?.refusal.confirm?.token;
  const locked = busy || !!token;

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (inFlight.current) return;
    let req: DistributeRequest;
    if (asked && token) {
      req = { ...asked.req, confirm: token };
    } else {
      if (!adopt && !nameOk) {
        setProblem(tr("mcp.f_name_bad"));
        return;
      }
      if (!adopt && !assistant && !session) {
        setProblem(tr("admin.mcp_cat_targets_none"));
        return;
      }
      req = {
        name: source.name,
        version: source.version,
        remoteIndex: source.remoteIndex,
        ...(adopt
          ? { adoptId: adopt.id }
          : { defName, ...(label.trim() ? { label: label.trim() } : {}), targets: { assistant, session } }),
      };
    }
    inFlight.current = true;
    setProblem("");
    setBusy(true);
    try {
      const r = await distributeFromCatalog(slug, req);
      if (r && "error" in r) {
        const rf = r as CatalogConfirmRefusal;
        if (rf.error.code === "mcp_catalog_confirm" && rf.confirm?.token) {
          const { confirm: _old, ...base } = req;
          setAsked({ req: base, refusal: rf });
          setRefusal(null);
        } else {
          setAsked(null);
          setRefusal(rf);
        }
        return;
      }
      if (!isWritten(r)) {
        setAsked(null);
        setRefusal({ error: { code: "http_0" } });
        return;
      }
      const done = r as DistributeAnswer;
      const shown = adopt ? adopt.label || adopt.name : (req.label ?? req.defName ?? defName);
      toast(tr(done.adopted ? "admin.mcp_cat_adopted" : "admin.mcp_cat_distributed", { name: shown, version: source.version }), {
        kind: "success",
      });
      egressToasts(tr, toast, done.egress);
      onDone();
    } catch (ex) {
      setAsked(null);
      setRefusal({ error: { message: ex instanceof Error ? ex.message : String(ex) } });
    } finally {
      inFlight.current = false;
      setBusy(false);
    }
  };

  const probe = refusal?.error.probe ?? refusal?.probe;
  return (
    <Modal
      title={
        adopt
          ? tr("admin.mcp_cat_adopt_title", { name: adopt.label || adopt.name, version: source.version })
          : tr("admin.mcp_cat_distribute_title", { name: source.title || source.name })
      }
      onClose={() => !busy && onClose()}
      lockClose={busy}
      as="form"
      onSubmit={(e) => void submit(e)}
      className="mcp-catalog-add"
    >
      <div className="ui-modal-body">
        {source.url && <code className="mcp-catalog-url">{source.url}</code>}
        {source.badge && <BadgeView badge={source.badge} />}
        <p className="field-help">{tr(adopt ? "admin.mcp_cat_adopt_note" : "admin.mcp_cat_distribute_note")}</p>
        {!adopt && (
          <>
            <ModalField label={tr("mcp.f_name")} req hint={tr("mcp.f_name_hint")}>
              <input
                type="text"
                value={defName}
                aria-label={tr("mcp.f_name")}
                aria-invalid={!nameOk}
                spellCheck={false}
                disabled={locked}
                {...NO_AUTOFILL}
                onChange={(e) => setDefName(e.target.value)}
              />
            </ModalField>
            <ModalField label={tr("mcp.f_label")} hint={tr("mcp.f_label_hint")}>
              <input
                type="text"
                value={label}
                aria-label={tr("mcp.f_label")}
                disabled={locked}
                {...NO_AUTOFILL}
                onChange={(e) => setLabel(e.target.value)}
              />
            </ModalField>
            <fieldset className="mcp-catalog-targets">
              <legend>{tr("admin.mcp_cat_targets")}</legend>
              <label>
                <input type="checkbox" checked={assistant} disabled={locked} onChange={(e) => setAssistant(e.target.checked)} />{" "}
                {tr("admin.mcp_cat_target_assistant")}
              </label>
              <label>
                <input type="checkbox" checked={session} disabled={locked} onChange={(e) => setSession(e.target.checked)} />{" "}
                {tr("admin.mcp_cat_target_session")}
              </label>
            </fieldset>
          </>
        )}
        {problem && (
          <p className="ssm-load-err" role="alert">
            {problem}
          </p>
        )}
        {token && asked ? (
          <ConfirmPanel r={asked.refusal} />
        ) : (
          refusal && (
            <div className="mcp-catalog-refusal" role="alert">
              <p className="ps-note ps-note-warn">{tr("admin.mcp_cat_failed", { msg: errText(refusal.error) })}</p>
              {probe && <ProbeView probe={probe} hideSignInHint />}
            </div>
          )
        )}
      </div>
      <footer className="ui-modal-foot">
        <Button variant="ghost" disabled={busy} onClick={onClose}>
          {tr("common.cancel")}
        </Button>
        <Button variant="primary" type="submit" disabled={busy}>
          {busy
            ? tr("admin.mcp_cat_testing")
            : token
              ? tr("admin.mcp_cat_confirm_submit")
              : tr(adopt ? "admin.mcp_cat_adopt_submit" : "admin.mcp_cat_distribute_submit")}
        </Button>
      </footer>
    </Modal>
  );
}

/** The confirmation of a pinned definition's new authorization server. The issuer named starts as
 *  the one a member reported, which is a hint and nothing more: the administrator's own connection
 *  test must select exactly the issuer named, and a confirmation shows what it found before
 *  anything is written. */
export function IssuerConfirmDialog({
  slug,
  s,
  onClose,
  onDone,
}: {
  slug: string;
  s: TenantServer;
  onClose: () => void;
  onDone: () => void;
}) {
  const tr = useT();
  const toast = useToast();
  const pendingHint = s.catalog_issuer_pending ?? "";
  const [issuer, setIssuer] = useState(pendingHint);
  useReportEdited(issuer);
  const [busy, setBusy] = useState(false);
  const inFlight = useRef(false);
  // The issuer a confirmation is about: the confirm repeats it with the token, whatever the field holds.
  const [asked, setAsked] = useState<{ issuer: string; refusal: CatalogConfirmRefusal } | null>(null);
  const [refusal, setRefusal] = useState<CatalogConfirmRefusal | null>(null);
  const token = asked?.refusal.confirm?.token;
  const locked = busy || !!token;

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    const named = asked && token ? asked.issuer : issuer.trim();
    if (inFlight.current || !named) return;
    inFlight.current = true;
    setBusy(true);
    try {
      const r = await confirmTenantCatalogIssuer(slug, s.id, named, token);
      if (r && "error" in r) {
        const rf = r as CatalogConfirmRefusal;
        if (rf.error.code === "mcp_catalog_confirm" && rf.confirm?.token) {
          setAsked({ issuer: named, refusal: rf });
          setRefusal(null);
        } else {
          setAsked(null);
          setRefusal(rf);
        }
        return;
      }
      if (!isWritten(r)) {
        setAsked(null);
        setRefusal({ error: { code: "http_0" } });
        return;
      }
      const done = r as IssuerConfirmAnswer;
      toast(tr("admin.mcp_cat_issuer_confirmed", { name: s.label || s.name, issuer: done.server.catalogRef.issuer ?? named }), {
        kind: "success",
      });
      onDone();
    } catch (ex) {
      setAsked(null);
      setRefusal({ error: { message: ex instanceof Error ? ex.message : String(ex) } });
    } finally {
      inFlight.current = false;
      setBusy(false);
    }
  };
  // A stale refusal names the issuer the administrator's own test selected: shown so that a
  // mistyped or missing issuer can be corrected, never taken over by itself.
  const selected = refusal?.error.code === "mcp_catalog_issuer_stale" ? refusal.issuer : undefined;

  const probe = refusal?.error.probe ?? refusal?.probe;
  return (
    <Modal
      title={tr("admin.mcp_cat_issuer_title", { name: s.label || s.name })}
      onClose={() => !busy && onClose()}
      lockClose={busy}
      as="form"
      onSubmit={(e) => void submit(e)}
      className="mcp-catalog-add"
    >
      <div className="ui-modal-body">
        <p className="field-help">{tr("admin.mcp_cat_issuer_note")}</p>
        {pendingHint && <p className="muted">{tr("admin.mcp_cat_issuer_prefilled")}</p>}
        <p className="muted">
          {tr("admin.mcp_cat_issuer_now")} <span className="mono">{issuerText(tr, s.catalog_ref)}</span>
        </p>
        <ModalField label={tr("admin.mcp_cat_issuer_field")} req hint={tr("admin.mcp_cat_issuer_field_hint")}>
          <input
            type="url"
            value={issuer}
            aria-label={tr("admin.mcp_cat_issuer_field")}
            placeholder="https://"
            spellCheck={false}
            disabled={locked}
            {...NO_AUTOFILL}
            onChange={(e) => setIssuer(e.target.value)}
          />
        </ModalField>
        {token && asked ? (
          <ConfirmPanel r={asked.refusal} />
        ) : (
          refusal && (
            <div className="mcp-catalog-refusal" role="alert">
              <p className="ps-note ps-note-warn">{tr("admin.mcp_cat_failed", { msg: errText(refusal.error) })}</p>
              {selected && (
                <p className="muted" data-testid="adm-mcp-issuer-selected">
                  {tr("admin.mcp_cat_issuer_selected")} <span className="mono">{selected}</span>
                </p>
              )}
              {probe && <ProbeView probe={probe} hideSignInHint />}
            </div>
          )
        )}
      </div>
      <footer className="ui-modal-foot">
        <Button variant="ghost" disabled={busy} onClick={onClose}>
          {tr("common.cancel")}
        </Button>
        <Button variant="primary" type="submit" disabled={busy || !(token || issuer.trim())}>
          {busy ? tr("admin.mcp_cat_testing") : token ? tr("admin.mcp_cat_confirm_submit") : tr("admin.mcp_cat_issuer_submit")}
        </Button>
      </footer>
    </Modal>
  );
}
