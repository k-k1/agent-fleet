// McpCatalog — the member's MCP catalog on the MCP tab (ADR 0150 decisions 1, 2, 5, 6): a search of
// the official MCP Registry with mcporigin's badge on every remote, Operator not confirmed and Not
// judged behind a "show all" toggle, and an add that the Control Plane decides on fresh reads (the
// search is for display only). The policy shown is the tenant's; it steers the catalog and is not a
// boundary: the plain URL form below stays open whatever it says.
import { useCallback, useEffect, useRef, useState } from "react";
import type { FormEvent, ReactNode } from "react";
import { errText } from "../../../core/api/client.ts";
import { Modal } from "../../../ui/Modal.tsx";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";
import { useT } from "../../../lib/i18n/index.ts";
import type { MsgKey } from "../../../lib/i18n/index.ts";
import { isOk } from "../api.ts";
import { Button } from "../../../ui/Button.tsx";
import { NAME_RE } from "./mcpWire.ts";
import type { McpServer } from "./mcpWire.ts";
import { ProbeView } from "./mcpServerRow.tsx";
import { addFromCatalog, getCatalogInfo, searchCatalog } from "./mcpCatalogApi.ts";
import { BadgeView, POLICY_LABEL } from "./mcpCatalogBadge.tsx";
import { FeaturedList, useFeatured } from "./mcpFeaturedList.tsx";
import { distributeBlocker, headerValues, maskValues, refusalProbe, shownEntries, shownRemotes, suggestDefName } from "./mcpCatalogWire.ts";
import type { DistributeBlocker } from "./mcpCatalogWire.ts";
import type { CatalogAddRefusal, CatalogEntry, CatalogInfo, CatalogPolicy, CatalogRemote, CatalogSearch } from "./mcpCatalogWire.ts";

type T = ReturnType<typeof useT>;

const NOT_ADDABLE: Record<string, MsgKey> = {
  deleted: "mcp.catalog_na_deleted",
  warning: "mcp.catalog_na_warning",
  variables: "mcp.catalog_na_variables",
  headers: "mcp.catalog_na_headers",
  "verdict-url": "mcp.catalog_na_verdict-url",
};

/** Why an administrator cannot distribute a remote: the administrator's own blocker, never the
 *  member's policy or Warning reason (neither applies to a distribution). */
const NOT_DISTRIBUTABLE: Record<DistributeBlocker, MsgKey> = {
  deleted: "mcp.catalog_na_deleted",
  "verdict-url": "mcp.catalog_na_verdict-url",
  variables: "mcp.catalog_na_variables",
  headers: "admin.mcp_cat_na_headers",
};

/** Why a remote cannot be added, in words; the policy reason names the level the tenant allows. */
export function notAddableText(tr: T, r: CatalogRemote, policy: CatalogPolicy): string {
  if (r.notAddable === "policy") return tr("mcp.catalog_na_policy", { level: tr(POLICY_LABEL[policy] ?? POLICY_LABEL.official) });
  const key = r.notAddable ? NOT_ADDABLE[r.notAddable] : undefined;
  return tr(key ?? "mcp.catalog_na_unknown");
}

/** The catalog's state for this member: null while it is read, "off" when the deployment has it
 *  off (the tab then offers nothing), or the tenant's policy. A read that fails is treated as off:
 *  the plain form is always there, and a catalog that cannot answer its own info would not search. */
export function useCatalogInfo(enabled: boolean): CatalogInfo | "off" | null {
  const [info, setInfo] = useState<CatalogInfo | "off" | null>(null);
  useEffect(() => {
    if (!enabled) return;
    let live = true;
    void getCatalogInfo()
      .then((r) => {
        if (!live) return;
        setInfo(isOk(r) && r.enabled ? r : "off");
      })
      .catch(() => live && setInfo("off"));
    return () => {
      live = false;
    };
  }, [enabled]);
  return info;
}

// The publisher's website is the Registry's word, not a judged address: it is shown as text, never as
// a link that would read as checked next to an Official badge.
const websiteText = (u?: string): string | undefined => {
  if (!u) return undefined;
  try {
    const url = new URL(u);
    return url.protocol === "https:" || url.protocol === "http:" ? url.href : undefined;
  } catch {
    return undefined;
  }
};

// onDistribute makes this the tenant administrator's search (ADR 0150 decision 6): any remote the
// Registry still offers can be distributed, Warning included, and the member policy does not
// apply; the Control Plane decides on fresh reads and asks for a confirmation where one is needed.
export function McpCatalog({
  info,
  servers,
  onAdded,
  onClose,
  onDistribute,
}: {
  info: CatalogInfo;
  servers: readonly McpServer[];
  onAdded: () => void;
  onClose: () => void;
  onDistribute?: (entry: CatalogEntry, remote: CatalogRemote) => void;
}) {
  const tr = useT();
  const [q, setQ] = useState("");
  const [busy, setBusy] = useState(false);
  const [result, setResult] = useState<CatalogSearch | null>(null);
  const [err, setErr] = useState("");
  const [showAll, setShowAll] = useState(false);
  const [adding, setAdding] = useState<{ entry: CatalogEntry; remote: CatalogRemote } | null>(null);
  // Only the newest search may write the result: an older one answering late would replace it.
  const seq = useRef(0);
  const abort = useRef<AbortController | null>(null);
  useEffect(() => () => abort.current?.abort(), []);

  const search = useCallback(
    async (e?: FormEvent) => {
      e?.preventDefault();
      const query = q.trim();
      if (!query) return;
      const mine = ++seq.current;
      abort.current?.abort();
      const ctl = new AbortController();
      abort.current = ctl;
      setBusy(true);
      setErr("");
      try {
        const r = await searchCatalog(query, ctl.signal);
        if (mine !== seq.current) return;
        if (isOk(r)) {
          setResult({ ...r, entries: Array.isArray(r.entries) ? r.entries : [] });
          setShowAll(false);
        } else {
          setResult(null);
          setErr(errText(r?.error));
        }
      } catch (ex) {
        if (mine !== seq.current || ctl.signal.aborted) return;
        setResult(null);
        setErr(errText(ex instanceof Error ? ex.message : String(ex)));
      } finally {
        if (mine === seq.current) setBusy(false);
      }
    },
    [q],
  );

  const featured = useFeatured(true);
  const entries = result ? shownEntries(result, showAll) : [];
  // The policy the results were judged by, said with the default note of the same read: an admin
  // may have changed it since the tab opened.
  const policy = result ? result.policy : info.policy;
  const isDefault = result ? result.policyIsDefault === true : info.policyIsDefault;
  return (
    <section className="mcp-catalog" data-settings-item="mcp.catalog" aria-label={tr("mcp.catalog_title")}>
      <div className="mcp-catalog-head">
        <h4>{tr("mcp.catalog_title")}</h4>
        <button type="button" className="ghost mcp-btn" onClick={onClose}>
          {tr("mcp.catalog_close")}
        </button>
      </div>
      <p className="muted ds-note">{tr(onDistribute ? "admin.mcp_cat_intro" : "mcp.catalog_intro")}</p>
      {!onDistribute && (
        <p className="ds-note mcp-catalog-policy" data-testid="mcp-catalog-policy">
          {tr("mcp.catalog_policy_line", { level: tr(POLICY_LABEL[policy] ?? POLICY_LABEL.official) })}
          {isDefault && <>{tr("mcp.catalog_sentence_sep")}{tr("mcp.catalog_policy_default_note")}</>}
        </p>
      )}
      <form className="mcp-catalog-search" onSubmit={(e) => void search(e)} role="search">
        <input
          className="cinput"
          type="search"
          value={q}
          maxLength={100}
          placeholder={tr("mcp.catalog_search_placeholder")}
          aria-label={tr("mcp.catalog_search_label")}
          {...NO_AUTOFILL}
          onChange={(e) => setQ(e.target.value)}
        />
        <button type="submit" className="primary" disabled={busy || q.trim().length < 2}>
          {busy ? tr("mcp.catalog_searching") : tr("mcp.catalog_search")}
        </button>
      </form>
      {err && (
        <p className="ps-note ps-note-warn" role="alert">
          {err}
        </p>
      )}
      {!result && featured && (
        <FeaturedList
          list={featured}
          render={(e) => (
            <EntryItem key={e.name + "@" + e.version} e={e} remotes={e.remotes} policy={featured.policy} onAdd={(remote) => setAdding({ entry: e, remote })} />
          )}
        />
      )}
      {result && (
        <div className="mcp-catalog-results" aria-busy={busy}>
          {result.truncated && <p className="ps-note">{tr("mcp.catalog_truncated")}</p>}
          {result.hiddenCount > 0 && (
            <p className="muted mcp-catalog-hidden">
              {!showAll && tr("mcp.catalog_hidden_note", { n: result.hiddenCount })}{" "}
              <button type="button" className="ghost mcp-btn" aria-pressed={showAll} onClick={() => setShowAll((v) => !v)}>
                {showAll ? tr("mcp.catalog_show_fewer") : tr("mcp.catalog_show_all", { n: result.hiddenCount })}
              </button>
            </p>
          )}
          {entries.length === 0 ? (
            <p className="muted">{tr("mcp.catalog_no_results")}</p>
          ) : (
            <ul className="ssm-list mcp-catalog-list">
              {entries.map((e) => (
                <EntryItem
                  key={e.name + "@" + e.version}
                  e={e}
                  remotes={shownRemotes(e, showAll)}
                  policy={policy}
                  onAdd={(remote) => setAdding({ entry: e, remote })}
                  onDistribute={onDistribute && ((remote) => onDistribute(e, remote))}
                />
              ))}
            </ul>
          )}
        </div>
      )}
      {adding && (
        <AddDialog
          entry={adding.entry}
          remote={adding.remote}
          taken={servers.map((s) => s.name)}
          onClose={() => setAdding(null)}
          onAdded={() => {
            setAdding(null);
            onAdded();
          }}
        />
      )}
    </section>
  );
}

function EntryItem({
  e,
  remotes,
  policy,
  onAdd,
  onDistribute,
}: {
  e: CatalogEntry;
  remotes: CatalogRemote[];
  policy: CatalogPolicy;
  onAdd: (r: CatalogRemote) => void;
  onDistribute?: (r: CatalogRemote) => void;
}) {
  const tr = useT();
  const site = websiteText(e.websiteUrl);
  return (
    <li className="ssm-item mcp-catalog-entry" data-entry={e.name}>
      <div className="ssm-item-head mcp-catalog-entry-head">
        <span className="ssm-alias mcp-title">{e.title || e.name}</span>
        {e.title && <span className="mcp-id">{e.name}</span>}
        <span className="mcp-id">{e.version}</span>
      </div>
      {e.description && <p className="muted mcp-catalog-desc">{e.description}</p>}
      {site && (
        <p className="muted mcp-catalog-desc" data-website>
          {tr("mcp.catalog_website", { url: site })}
        </p>
      )}
      {e.status === "deprecated" && <p className="ps-note ps-note-warn">{tr("mcp.catalog_status_deprecated")}</p>}
      {e.status === "deleted" && <p className="ps-note ps-note-warn">{tr("mcp.catalog_status_deleted")}</p>}
      {e.statusMessage && <p className="muted">{e.statusMessage}</p>}
      {!e.official && <p className="ps-note">{tr("mcp.catalog_other_registry")}</p>}
      {e.originUnavailable && <p className="ps-note">{tr("mcp.catalog_origin_unavailable")}</p>}
      {e.remotes.length === 0 && <p className="muted">{tr("mcp.catalog_no_remotes")}</p>}
      <ul className="mcp-catalog-remotes">
        {remotes.map((r) => (
          <li key={r.index} className="mcp-catalog-remote" data-remote={r.index}>
            <code className="mcp-catalog-url">{r.url}</code>
            <BadgeView remote={r} />
            {onDistribute ? (
              distributeBlocker(e, r) === null ? (
                <button type="button" className="ghost mcp-btn" onClick={() => onDistribute(r)}>
                  {tr("admin.mcp_cat_distribute_btn")}
                </button>
              ) : (
                <p className="muted mcp-catalog-na" data-not-distributable={distributeBlocker(e, r)}>
                  {tr(NOT_DISTRIBUTABLE[distributeBlocker(e, r)!])}
                </p>
              )
            ) : r.addable ? (
              <button type="button" className="ghost mcp-btn" onClick={() => onAdd(r)}>
                {tr("mcp.catalog_add_btn")}
              </button>
            ) : (
              <p className="muted mcp-catalog-na" data-not-addable={r.notAddable}>
                {notAddableText(tr, r, policy)}
              </p>
            )}
          </li>
        ))}
      </ul>
      {!!e.remotesOmitted && <p className="muted">{tr("mcp.catalog_remotes_omitted", { n: e.remotesOmitted })}</p>}
    </li>
  );
}

function AddDialog({
  entry,
  remote,
  taken,
  onClose,
  onAdded,
}: {
  entry: CatalogEntry;
  remote: CatalogRemote;
  taken: string[];
  onClose: () => void;
  onAdded: () => void;
}) {
  const tr = useT();
  const toast = useToast();
  const [defName, setDefName] = useState(() => suggestDefName(entry.name, taken));
  const [label, setLabel] = useState(entry.title ?? "");
  const [typed, setTyped] = useState<ReadonlyMap<string, string>>(() => new Map());
  // The header values the last add sent: masked out of whatever its answer shows.
  const [sent, setSent] = useState<string[]>([]);
  const [busy, setBusy] = useState(false);
  const [refusal, setRefusal] = useState<CatalogAddRefusal | null>(null);
  const [problem, setProblem] = useState("");
  const declared = remote.headers ?? [];
  const nameOk = NAME_RE.test(defName);

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (busy) return;
    const { headers, missing } = headerValues(declared, typed);
    if (!nameOk) {
      setProblem(tr("mcp.f_name_bad"));
      return;
    }
    if (missing.length > 0) {
      setProblem(tr("mcp.catalog_add_missing", { names: missing.join(", ") }));
      return;
    }
    setProblem("");
    setRefusal(null);
    setSent(Object.values(headers));
    setBusy(true);
    try {
      const r = await addFromCatalog({
        name: entry.name,
        version: entry.version,
        remoteIndex: remote.index,
        defName,
        ...(label.trim() ? { label: label.trim() } : {}),
        ...(Object.keys(headers).length ? { headers } : {}),
      });
      if (!r || "error" in r) {
        setRefusal((r as CatalogAddRefusal | null) ?? { error: { code: "http_0" } });
        return;
      }
      const shown = label.trim() || defName;
      toast(tr(r.incomplete ? "mcp.catalog_added_incomplete" : "mcp.catalog_added", { name: shown }), { kind: "success" });
      const proposed = (r.egress ?? []).filter((x) => x.state === "proposed").map((x) => x.host);
      const capped = (r.egress ?? []).filter((x) => x.state === "capped").map((x) => x.host);
      if (proposed.length) toast(tr("mcp.catalog_egress_proposed", { hosts: proposed.join(", ") }), { kind: "info" });
      if (capped.length) toast(tr("mcp.catalog_egress_capped", { hosts: capped.join(", ") }), { kind: "warn" });
      onAdded();
    } catch (ex) {
      setRefusal({ error: { message: ex instanceof Error ? ex.message : String(ex) } });
    } finally {
      setBusy(false);
    }
  };

  const shownRefusal = refusal ? maskValues(refusal, sent) : null;
  const probe = shownRefusal ? refusalProbe(shownRefusal) : undefined;
  return (
    <Modal
      title={tr("mcp.catalog_add_title", { name: entry.title || entry.name })}
      onClose={() => !busy && onClose()}
      lockClose={busy}
      as="form"
      onSubmit={(e) => void submit(e)}
      className="mcp-catalog-add"
    >
      <div className="ui-modal-body">
        <code className="mcp-catalog-url">{remote.url}</code>
        <BadgeView remote={remote} compareIssuer />
        <p className="field-help">{tr("mcp.catalog_add_note")}</p>
        <ModalField label={tr("mcp.f_name")} req hint={tr("mcp.f_name_hint")}>
          <input
            type="text"
            value={defName}
            aria-label={tr("mcp.f_name")}
            aria-invalid={!nameOk}
            spellCheck={false}
            {...NO_AUTOFILL}
            onChange={(e) => setDefName(e.target.value)}
          />
        </ModalField>
        <ModalField label={tr("mcp.f_label")} hint={tr("mcp.f_label_hint")}>
          <input type="text" value={label} aria-label={tr("mcp.f_label")} {...NO_AUTOFILL} onChange={(e) => setLabel(e.target.value)} />
        </ModalField>
        {declared.length > 0 && (
          <fieldset className="mcp-catalog-headers">
            <legend>{tr("mcp.catalog_add_headers")}</legend>
            {declared.map((h) => (
              <ModalField
                key={h.name}
                label={
                  <>
                    {h.name}
                    {h.isRequired && <span className="muted"> ({tr("mcp.catalog_add_required")})</span>}
                  </>
                }
                hint={h.description}
              >
                <input
                  type={h.isSecret ? "password" : "text"}
                  value={typed.get(h.name) ?? ""}
                  aria-label={h.name}
                  spellCheck={false}
                  {...NO_AUTOFILL}
                  onChange={(e) => {
                    const v = e.target.value;
                    setTyped((t) => new Map(t).set(h.name, v));
                  }}
                />
              </ModalField>
            ))}
          </fieldset>
        )}
        {problem && (
          <p className="ssm-load-err" role="alert">
            {problem}
          </p>
        )}
        {refusal && (
          <div className="mcp-catalog-refusal" role="alert">
            <p className="ps-note ps-note-warn">{tr("mcp.catalog_add_failed", { msg: errText(shownRefusal?.error) })}</p>
            {probe && <ProbeView probe={probe} hideSignInHint />}
          </div>
        )}
      </div>
      <footer className="ui-modal-foot">
        <Button variant="ghost" disabled={busy} onClick={onClose}>
          {tr("common.cancel")}
        </Button>
        <Button variant="primary" type="submit" disabled={busy}>
          {busy ? tr("mcp.catalog_adding") : tr("mcp.catalog_add_submit")}
        </Button>
      </footer>
    </Modal>
  );
}

/** A field in the shared modal look: the settings form's Field is styled only inside Settings, and
 *  the dialog renders outside it. */
export function ModalField({ label, req, hint, children }: { label: ReactNode; req?: boolean; hint?: ReactNode; children: ReactNode }) {
  return (
    <label className="ui-field">
      <span className="ui-field-label">
        {label}
        {req && <span className="req"> *</span>}
      </span>
      {children}
      {hint && <span className="ui-field-hint">{hint}</span>}
    </label>
  );
}
