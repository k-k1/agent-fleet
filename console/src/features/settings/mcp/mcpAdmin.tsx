// Admin surface for the MCP servers distributed to a tenant.
//
// The CP opens /api/admin/mcp-servers* to tenant_admin (and super_admin), so this view has
// to be reachable from tenant settings as well as from a tenant opened under Deployment.
import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";
import { Fragment, useCallback, useEffect, useRef, useState } from "react";
import { errText } from "../../../core/api/client.ts";
import { Icon } from "../../../ui/Icon.tsx";
import { ConfirmDialog } from "../../../ui/ConfirmDialog.tsx";
import { kindLabel } from "../../../lib/sessionkind.ts";
import { useT } from "../../../lib/i18n/index.ts";
// Tenant MCP distribution reuses the member tab's wire contract (docs/log/48 P4), so the
// name rule, the masked round-trip and the "remote only" shape are pinned by
// mcpWire.test.ts rather than by this component.
import {
  NAME_RE,
  useMcpKinds,
  advancedIsDefault,
  bodyOfTenant,
  hasStoredBearer,
  switchAuth,
  isInsecureRemote,
  withDerivedId,
  emptyTenantForm,
  tenantFormOf,
  tenantHostMoved,
  tenantUrlPatch,
  tenantFormValid,
  tenantOAuthClientValid,
  tenantOAuthSecretReentry,
  tenantScopesValid,
  tenantCallLimit,
} from "./mcpWire.ts";
import { deleteTenantMcpServer, listTenantMcpServers, saveTenantMcpServer } from "./mcpApi.ts";
import type { WorkspaceMcpPreset } from "./mcpApi.ts";
import { WorkspaceMcpForm } from "./WorkspaceMcpForm.tsx";
import { isOk } from "../api.ts";
import type { TenantForm, TenantServer } from "./mcpWire.ts";
// Same field furniture as the member tab's form (McpTab), so the two MCP forms stay
// one design instead of two.
import { Field, CheckRow, Check, AuthFields, AdvancedSection, advancedSummary } from "../parts/mcpForm.tsx";
// Egress allowlist tie-in (docs/log/48 §9). It matters more here than on the member tab: a
// distributed server that the proxy blocks is broken for EVERY member of the tenant.
import { EgressNote, useEgressCheck } from "./EgressNote.tsx";
import { hostsOf } from "./egressCheck.ts";
import type { EgressCheck } from "./egressCheck.ts";
import type { Tenant } from "../parts/adminShared.ts";
import { CatalogPolicyCard } from "./mcpCatalogPolicy.tsx";
import { FeaturedCard } from "./mcpFeaturedAdmin.tsx";
import { McpCatalog, useCatalogInfo } from "./McpCatalog.tsx";
import { DistributeDialog, IssuerConfirmDialog, TenantCatalogRow, useTenantCatalogStatus } from "./mcpTenantCatalog.tsx";
import type { DistributeSource } from "./mcpTenantCatalog.tsx";
import { useReportEdited } from "../parts/dirtyScope.tsx";

// --- Tenant-distributed MCP servers (docs/log/48 P4 + ADR0031) -------------------------
//
// A tenant_admin registers a REMOTE MCP server once and every member of that tenant gets
// it in their workspace — assistants and interactive sessions both. There is deliberately
// no stdio option: distributing a command means the admin runs arbitrary code in every
// member's container, so ADR0031 decision 2 keeps the columns out of the CP table entirely
// rather than relying on a form that omits the field.
//
// Header values are write-only from here: they come back masked ("***") and sending them
// back unchanged keeps the stored value. The secret that CANNOT be protected is the one
// distributed with values — every member can read it in their own container — which is
// what the "each member supplies the value" toggle (user_secret) exists to avoid. An OAuth
// server distributes no credential at all: each member signs in for themselves (ADR 0119).

export function McpAdminView({ tenants }: { tenants: Tenant[] }) {
  const tr = useT();
  const [slug, setSlug] = useState(tenants[0]?.slug || "");
  const [rows, setRows] = useState<TenantServer[] | null>(null);
  const [preset, setPreset] = useState<WorkspaceMcpPreset | undefined>();
  const [presetOpen, setPresetOpen] = useState(false);
  const [err, setErr] = useState("");
  const [form, setForm] = useState<TenantForm | null>(null);
  const [busy, setBusy] = useState(false);
  const [confirmDel, setConfirmDel] = useState<TenantServer | null>(null);
  // The catalog (ADR 0150): its search, a distribution or adoption under way, and an issuer
  // confirmation. listGen counts the list's reads, so the daily check's status is read with it.
  const [catalogOpen, setCatalogOpen] = useState(false);
  const [dist, setDist] = useState<{ source: DistributeSource; adopt?: TenantServer } | null>(null);
  const [issuerFor, setIssuerFor] = useState<TenantServer | null>(null);
  const [listGen, setListGen] = useState(0);
  const catalogInfo = useCatalogInfo(true);
  const catalogStatus = useTenantCatalogStatus(slug, listGen, !!rows?.some((r) => r.catalog_ref));
  const loadVersion = useRef(0);
  const { check: egress, recheck: recheckEgress } = useEgressCheck(
    hostsOf([...(rows || []).map((s) => s.url), form?.url]),
  );

  const load = useCallback(async () => {
    if (!slug) return;
    const version = ++loadVersion.current;
    setErr("");
    try {
      const d = await listTenantMcpServers(slug);
      if (version !== loadVersion.current) return;
      if (d && !isOk(d)) {
        setErr(errText(d.error));
        setRows((current) => current ?? []);
        return;
      }
      if (!d) throw new TypeError("empty reply body");
      setRows(d.servers || []);
      setListGen((g) => g + 1);
      if (d.google_workspace) setPreset(d.google_workspace);
    } catch {
      if (version === loadVersion.current) setErr(tr("admin.load_error"));
    }
  }, [slug, tr]);
  useEffect(() => {
    load();
    return () => { loadVersion.current++; };
  }, [load]);

  const selectTenant = (next: string) => {
    loadVersion.current++;
    setSlug(next);
    setRows(null);
    setPreset(undefined);
    setForm(null);
    setConfirmDel(null);
    setCatalogOpen(false);
    setDist(null);
    setIssuerFor(null);
  };

  const save = async (f: TenantForm) => {
    setBusy(true);
    try {
      const d = await saveTenantMcpServer(f.id, bodyOfTenant(f, slug));
      if (d && !isOk(d)) {
        setErr(errText(d.error));
        return;
      }
      setForm(null);
      setErr("");
      await load();
    } finally {
      setBusy(false);
    }
  };

  const remove = async (s: TenantServer) => {
    setBusy(true);
    try {
      const d = await deleteTenantMcpServer(s.id, slug);
      if (d && !isOk(d)) setErr(errText(d.error));
      await load();
    } finally {
      setBusy(false);
      setConfirmDel(null);
    }
  };

  return (
    <div className="admin-stage mcp-admin">
      <section className="admin-panel">
        <div className="usage-toolbar">
          {/* Where only one tenant is passed in (the settings screen) there is nothing to
              choose. A single-option select is decoration wearing the face of a control, so
              don't render it. */}
          {tenants.length > 1 && (
            <label>
              {tr("admin.tenant")}
              <select value={slug} disabled={busy || presetOpen} onChange={(e) => selectTenant(e.target.value)}>
                {tenants.map((t) => (
                  <option key={t.slug} value={t.slug}>
                    {t.name}
                  </option>
                ))}
              </select>
            </label>
          )}
          <button type="button" className="ghost" title={tr("admin.refresh")} onClick={load}>
            <Icon name="refresh" />
          </button>
        </div>
        <p className="muted">{tr("admin.mcp_intro")}</p>
        {err && <p className="form-err">{err}</p>}
      </section>

      {slug && <CatalogPolicyCard key={slug} slug={slug} />}
      {slug && <FeaturedCard key={"featured-" + slug} slug={slug} />}

      <section className="admin-panel" data-settings-item="tenant.mcp.servers">
        <h4>{tr("admin.mcp_distributed")}</h4>
        {rows === null ? (
          <p className="muted">{tr("common.loading")}</p>
        ) : rows.length === 0 ? (
          <p className="muted">{tr("admin.mcp_none")}</p>
        ) : (
          rows.map((s) =>
            form && form.id === s.id ? (
              <McpAdminForm
                key={s.id}
                form={form}
                setForm={setForm}
                busy={busy}
                onSave={save}
                egress={egress}
                onProposed={recheckEgress}
              />
            ) : (
              <Fragment key={s.id}>
                <div className={"adm-mcp-row" + (s.enabled ? "" : " adm-mcp-row--off")}>
                  <span className={"as-name" + (s.label ? "" : " mono")} title={s.name}>
                    {s.label || s.name}
                  </span>
                  <span className="as-repo muted" title={s.url}>
                    {s.label ? s.name + " · " + s.url : s.url}
                  </span>
                  {s.user_secret && (
                    <span className="mcp-origin mcp-origin-tenant">{tr("admin.mcp_user_secret_badge")}</span>
                  )}
                  {s.auth === "oauth" && (
                    <span className="mcp-origin mcp-origin-tenant">{tr("admin.mcp_oauth_badge")}</span>
                  )}
                  {s.catalog_ref && <span className="mcp-origin mcp-origin-tenant">{tr("admin.mcp_cat_badge")}</span>}
                  {!s.enabled && <span className="muted">{tr("admin.mcp_disabled")}</span>}
                  <span className="allow-acts">
                    <button type="button" className="ghost xs" disabled={busy || presetOpen} onClick={() => setForm(tenantFormOf(s))}>
                      {tr("mcp.edit")}
                    </button>
                    <button type="button" className="ghost xs danger" disabled={busy || presetOpen} onClick={() => setConfirmDel(s)}>
                      {tr("common.delete")}
                    </button>
                  </span>
                </div>
                <TenantCatalogRow
                  s={s}
                  status={catalogStatus.get(s.id)}
                  disabled={busy || presetOpen || !!form}
                  onAdopt={(version) =>
                    s.catalog_ref &&
                    setDist({
                      source: { name: s.catalog_ref.name, version, remoteIndex: s.catalog_ref.remoteIndex, title: s.label },
                      adopt: s,
                    })
                  }
                  onConfirmIssuer={() => setIssuerFor(s)}
                />
                <EgressNote
                  url={s.url}
                  check={egress}
                  defaultReason={tr("mcp.egress_reason_for", { name: s.name })}
                  onProposed={recheckEgress}
                />
              </Fragment>
            ),
          )
        )}
        {form && form.id === "" ? (
          <McpAdminForm
            form={form}
            setForm={setForm}
            busy={busy}
            onSave={save}
            egress={egress}
            onProposed={recheckEgress}
          />
        ) : !form && !presetOpen && (
          <div className="le-actions">
            <button type="button" className="ghost" disabled={!slug} onClick={() => setForm(emptyTenantForm())}>
              <Icon name="add" /> {tr("admin.mcp_add")}
            </button>
            {preset && (
              <button type="button" className="ghost" disabled={busy} onClick={() => setPresetOpen(true)}>
                <Icon name="add" /> {tr("admin.mcp_workspace")}
              </button>
            )}
            {catalogInfo && catalogInfo !== "off" && !catalogOpen && (
              <button type="button" className="ghost" disabled={!slug || busy} onClick={() => setCatalogOpen(true)}>
                <Icon name="add" /> {tr("admin.mcp_cat_open")}
              </button>
            )}
          </div>
        )}
        {catalogOpen && catalogInfo && catalogInfo !== "off" && (
          <McpCatalog
            info={catalogInfo}
            servers={[]}
            onAdded={() => undefined}
            onClose={() => setCatalogOpen(false)}
            onDistribute={(entry, remote) =>
              setDist({
                source: {
                  name: entry.name,
                  version: entry.version,
                  remoteIndex: remote.index,
                  title: entry.title,
                  url: remote.url,
                  badge: remote.badge,
                },
              })
            }
          />
        )}
        {presetOpen && preset && (
          <WorkspaceMcpForm slug={slug} preset={preset} rows={rows || []} onConflict={load}
            onCancel={() => setPresetOpen(false)} onSaved={() => { setPresetOpen(false); void load(); }} />
        )}
      </section>

      {dist && (
        <DistributeDialog
          slug={slug}
          source={dist.source}
          adopt={dist.adopt}
          taken={(rows || []).map((r) => r.name)}
          onClose={() => setDist(null)}
          onDone={() => {
            setDist(null);
            setCatalogOpen(false);
            void load();
          }}
        />
      )}
      {issuerFor && (
        <IssuerConfirmDialog
          slug={slug}
          s={issuerFor}
          onClose={() => setIssuerFor(null)}
          onDone={() => {
            setIssuerFor(null);
            void load();
          }}
        />
      )}
      {confirmDel && (
        <ConfirmDialog
          title={tr("admin.mcp_del_title")}
          confirmLabel={tr("common.delete_confirm")}
          danger
          busy={busy}
          onConfirm={() => void remove(confirmDel)}
          onCancel={() => setConfirmDel(null)}
        >
          {tr("admin.mcp_del_body", { name: confirmDel.name })}
        </ConfirmDialog>
      )}
    </div>
  );
}

// TenantClientFields — the client the tenant registered at the server's authorization server
// (ADR 0119 decision 9), optional. Without one, each member's sign-in registers on its own. With a
// secret, the secret never leaves the control plane, which then runs the token requests.
function TenantClientFields({ form, patch }: { form: TenantForm; patch: (p: Partial<TenantForm>) => void }) {
  const tr = useT();
  const reentry = tenantOAuthSecretReentry(form);
  const issuerBad = form.oauthClientId.trim() !== "" && !reentry && !tenantOAuthClientValid(form);
  return (
    <>
      <Field label={tr("admin.mcp_oauth_client_id")} hint={tr("admin.mcp_oauth_client_id_hint")}>
        <input
          className="cinput mono"
          {...NO_AUTOFILL}
          value={form.oauthClientId}
          onChange={(e) => patch({ oauthClientId: e.target.value })}
        />
      </Field>
      <Field
        label={tr("admin.mcp_oauth_issuer")}
        hint={issuerBad ? <span className="ps-note-warn">{tr("admin.mcp_oauth_issuer_bad")}</span> : tr("admin.mcp_oauth_issuer_hint")}
      >
        <input {...NO_AUTOFILL}
          className="cinput"
          placeholder="https://"
          value={form.oauthIssuer}
          disabled={form.pinned}
          onChange={(e) => patch({ oauthIssuer: e.target.value })}
        />
      </Field>
      {form.oauthClientId.trim() !== "" && (
        <Field
          label={tr("admin.mcp_oauth_secret")}
          wide
          hint={
            reentry ? (
              <span className="ps-note-warn">{tr("admin.mcp_oauth_secret_reenter")}</span>
            ) : (
              tr("admin.mcp_oauth_secret_hint")
            )
          }
        >
          <input
            className="cinput"
            type="password"
            {...NO_AUTOFILL}
            placeholder={form.oauthSecretStored && !form.oauthSecretDrop && !reentry ? tr("mcp.token_kept") : ""}
            value={form.oauthSecret}
            onChange={(e) => patch({ oauthSecret: e.target.value })}
          />
          {form.oauthSecretStored && (
            <CheckRow>
              <Check checked={form.oauthSecretDrop} onChange={(v) => patch({ oauthSecretDrop: v, oauthSecret: "" })}>
                {tr("admin.mcp_oauth_secret_drop")}
              </Check>
            </CheckRow>
          )}
        </Field>
      )}
    </>
  );
}

// TenantCallLimitField — the per-member daily call limit of an OAuth server (ADR 0149 decision 5),
// optional. Empty is no limit.
function TenantCallLimitField({ form, patch }: { form: TenantForm; patch: (p: Partial<TenantForm>) => void }) {
  const tr = useT();
  const valid = tenantCallLimit(form) !== undefined;
  return (
    <Field
      label={tr("admin.mcp_call_limit")}
      wide
      hint={
        valid ? (
          <span id="adm-mcp-call-limit-hint">{tr("admin.mcp_call_limit_hint")}</span>
        ) : (
          <span id="adm-mcp-call-limit-hint" className="ps-note-warn">
            {tr("admin.mcp_call_limit_bad")}
          </span>
        )
      }
    >
      <input {...NO_AUTOFILL}
        className="cinput"
        inputMode="numeric"
        aria-describedby="adm-mcp-call-limit-hint"
        aria-invalid={!valid}
        placeholder={tr("admin.mcp_call_limit_placeholder")}
        value={form.dailyCallLimit}
        onChange={(e) => patch({ dailyCallLimit: e.target.value })}
      />
    </Field>
  );
}

// TenantScopesField — the scopes the members' sign-in requests (ADR 0146 decision 2), optional.
// Empty asks for what the server names, which for a server whose tool list is public can be every
// scope it supports.
function TenantScopesField({ form, patch }: { form: TenantForm; patch: (p: Partial<TenantForm>) => void }) {
  const tr = useT();
  const valid = tenantScopesValid(form);
  return (
    <Field
      label={tr("admin.mcp_oauth_scopes")}
      wide
      hint={
        valid ? (
          <span id="adm-mcp-scopes-hint">{tr("admin.mcp_oauth_scopes_hint")}</span>
        ) : (
          <span id="adm-mcp-scopes-hint" className="ps-note-warn">
            {tr("admin.mcp_oauth_scopes_bad")}
          </span>
        )
      }
    >
      <textarea
        className="cinput mono"
        rows={3}
        spellCheck={false}
        {...NO_AUTOFILL}
        aria-label={tr("admin.mcp_oauth_scopes")}
        aria-describedby="adm-mcp-scopes-hint"
        aria-invalid={!valid}
        value={form.oauthScopes}
        onChange={(e) => patch({ oauthScopes: e.target.value })}
      />
    </Field>
  );
}

// McpAdminForm — the tenant distribution form. Remote only by construction (see
// bodyOfTenant): there is no transport switch to get wrong.
export function McpAdminForm({
  form,
  setForm,
  busy,
  onSave,
  egress,
  onProposed,
}: {
  form: TenantForm;
  setForm: (f: TenantForm | null) => void;
  busy: boolean;
  onSave: (f: TenantForm) => Promise<void>;
  egress: EgressCheck | null;
  onProposed: () => void;
}) {
  const tr = useT();
  // Opens once, at mount: an existing distribution whose advanced values are not the defaults.
  const [advOpen] = useState(() => form.id !== "" && !advancedIsDefault(form, false));
  useReportEdited({ ...form, nameEdited: false }); // not input: it stays set once the ID was typed
  const patch = (part: Partial<TenantForm>) => setForm(withDerivedId({ ...form, ...part }));
  const valid = tenantFormValid(form);
  const kinds = useMcpKinds();
  const nameBad = form.name.trim() !== "" && !NAME_RE.test(form.name.trim());

  return (
    <div className="ssm-frm mcp-frm adm-mcp-form">
      <div className="ssm-fgroup">
        <p className="ssm-fg-title">{form.id ? tr("admin.mcp_edit_title") : tr("admin.mcp_add")}</p>
        <div className="ssm-fgrid">
          <Field label={tr("mcp.f_label")} hint={tr("mcp.f_label_hint")}>
            <input {...NO_AUTOFILL}
              className="cinput"
              placeholder={tr("mcp.f_label_placeholder")}
              value={form.label}
              onChange={(e) => patch({ label: e.target.value })}
              autoFocus
            />
          </Field>
          <Field label={tr("mcp.f_name")} req hint={nameBad ? tr("mcp.f_name_bad") : tr("mcp.f_name_hint")}>
            <input {...NO_AUTOFILL}
              className="cinput mono"
              placeholder="wiki"
              value={form.name}
              onChange={(e) => patch({ name: e.target.value, nameEdited: true })}
            />
          </Field>
          <Field
            label="URL"
            req
            wide
            hint={
              isInsecureRemote(form.url) ? (
                <span className="ps-note-warn">{tr("mcp.url_http_warn")}</span>
              ) : (
                tr("admin.mcp_url_hint")
              )
            }
          >
            <input {...NO_AUTOFILL}
              className="cinput"
              placeholder="https://"
              value={form.url}
              readOnly={form.pinned}
              onChange={(e) => patch(tenantUrlPatch(form, e.target.value))}
            />
            {form.pinned && <span className="ui-field-hint" data-testid="adm-mcp-pinned-hint">{tr("admin.mcp_cat_pinned_hint")}</span>}
          </Field>
          {tenantHostMoved(form) && !form.userSecret && form.auth !== "oauth" && form.headers.length > 0 && (
            <span className="ps-note-warn">{tr("admin.mcp_headers_host_moved")}</span>
          )}

          {/* The credential decision comes BEFORE the authentication, because it decides what
              the rows even ask for (name+value vs name only). OAuth distributes no credential,
              so there is nothing to decide. */}
          {/* A pinned row's credential policy and sign-in stay as distributed: the URL, the auth
              and the OAuth issuer are what the store refuses to change (409 mcp_catalog_pinned). */}
          <fieldset className="adm-mcp-auth" disabled={form.pinned}>
          {form.auth !== "oauth" && (
            <Field label={tr("admin.mcp_secret_policy")} wide hint={tr("admin.mcp_user_secret_hint")}>
              <CheckRow>
                <Check checked={form.userSecret} onChange={(v) => patch({ userSecret: v })}>
                  {tr("admin.mcp_user_secret")}
                </Check>
              </CheckRow>
            </Field>
          )}
          <AuthFields
            auth={form.auth}
            onAuth={(auth) => patch({
              ...switchAuth(form, auth, form.userSecret),
              relayElicitation: auth === "oauth" && form.relayElicitation,
              groupLabel: auth === "oauth" ? form.groupLabel : "",
              dailyCallLimit: auth === "oauth" ? form.dailyCallLimit : "",
            })}
            token={form.token}
            onToken={(token) => patch({ token })}
            rows={form.headers}
            onRows={(headers) => patch({ headers })}
            tokenStored={hasStoredBearer(form.headers)}
            namesOnly={form.userSecret}
            oauthNote={tr("admin.mcp_oauth_note")}
            headersHint={form.userSecret ? tr("admin.mcp_headers_names_hint") : tr("admin.mcp_headers_hint")}
          />
          </fieldset>
          {form.auth === "oauth" && (
            <>
              <TenantClientFields form={form} patch={patch} />
              <TenantScopesField form={form} patch={patch} />
              <Field label={tr("admin.mcp_group_label")} wide hint={tr("admin.mcp_group_label_hint")}>
                <input {...NO_AUTOFILL}
                  className="cinput"
                  placeholder={tr("admin.mcp_group_label_placeholder")}
                  value={form.groupLabel}
                  onChange={(e) => patch({ groupLabel: e.target.value })}
                />
              </Field>
              <TenantCallLimitField form={form} patch={patch} />
              <Field label={tr("admin.mcp_elicitation")} wide hint={tr("admin.mcp_elicitation_hint")}>
                <CheckRow>
                  <Check checked={form.relayElicitation} onChange={(v) => patch({ relayElicitation: v })}>
                    {tr("admin.mcp_elicitation_on")}
                  </Check>
                </CheckRow>
              </Field>
            </>
          )}

          <AdvancedSection
            defaultOpen={advOpen}
            summary={advancedSummary(tr, form, kindLabel, false)}
          >
            {/* Deliberately NOT marked required: both off is a legal staging state
                (stored, distributed to nothing) — see secrets.MCPTargets. */}
            <Field label={tr("mcp.f_targets")} wide hint={tr("mcp.f_targets_hint")}>
              <CheckRow>
                <Check checked={form.assistant} onChange={(v) => patch({ assistant: v })}>
                  {tr("mcp.target_assistant")}
                </Check>
                <Check checked={form.session} onChange={(v) => patch({ session: v })}>
                  {tr("mcp.target_session")}
                </Check>
              </CheckRow>
            </Field>
            <Field label={tr("mcp.f_kinds")} wide hint={tr("mcp.f_kinds_hint")}>
              <CheckRow>
                {kinds.map((k) => (
                  <Check
                    key={k}
                    checked={form.kinds.includes(k)}
                    onChange={() =>
                      patch({ kinds: form.kinds.includes(k) ? form.kinds.filter((x) => x !== k) : [...form.kinds, k] })
                    }
                  >
                    {kindLabel(k)}
                  </Check>
                ))}
              </CheckRow>
            </Field>
            <Field label={tr("mcp.f_enabled")} wide hint={tr("admin.mcp_enabled_hint")}>
              <CheckRow>
                <Check checked={form.enabled} onChange={(v) => patch({ enabled: v })}>
                  {tr("mcp.enabled_on")}
                </Check>
              </CheckRow>
            </Field>
          </AdvancedSection>
        </div>
        <EgressNote
          url={form.url}
          check={egress}
          defaultReason={tr("mcp.egress_reason_for", { name: form.name.trim() || form.url.trim() })}
          onProposed={onProposed}
        />
        <p className="ps-note">{tr("admin.mcp_restart_note")}</p>
      </div>
      <div className="ssm-frm-foot">
        <button type="button" className="primary" disabled={busy || !valid} onClick={() => void onSave(form)}>
          {form.id ? tr("common.save") : tr("admin.mcp_save_add")}
        </button>
        <button type="button" className="ghost" onClick={() => setForm(null)}>
          {tr("common.cancel")}
        </button>
        <span className="req-note">
          <b>*</b> {tr("ssm.req_note")}
        </span>
      </div>
    </div>
  );
}
