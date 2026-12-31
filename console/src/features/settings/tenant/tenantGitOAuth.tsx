// The tenant's git provider OAuth apps (docs/log/71, ADR 0052).
//
// This decides which OAuth app the "connect with OAuth" buttons for GitHub / Bitbucket on a
// member's connections tab talk to. The app lives in the customer's own GitHub org or
// Bitbucket workspace, so the tenant admin owns it — it is not a deployment-wide env setting.
//
// There is no approval step (decision 3). Sign-in methods (tenantLogin) need super_admin
// approval because they grant the power to declare who someone is; these apps only clone, add
// no identity, have a CP-fixed redirect_uri, and hand the token only to the owner's own
// workspace. They take effect the moment they are saved.
//
// GitHub can also use one of two built-in apps shipped with the release instead of the
// tenant's own (issue #1667, ADR 0052 decisions 8/9); its card is GitHubOAuthCard below.
//
// client_secret is write-only. A stored value is never returned, so saving with the field
// empty means "leave unchanged" (the server keeps the same contract).
import { FieldLabel } from "../../../ui/FieldLabel.tsx";
import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";
import { useCallback, useEffect, useRef, useState } from "react";
import { errText, raw } from "../../../core/api/client.ts";
import { isOk } from "../api.ts";
import { getTenantGitOAuth, putGitOAuthApp } from "./tenantApi.ts";
import { Icon } from "../../../ui/Icon.tsx";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { useLocale, useT } from "../../../lib/i18n/index.ts";
import { guideLinkProps } from "../../../lib/guideDocs.ts";
import { flashSettingsTarget } from "../parts/useSettingsTarget.ts";
import { useSettingsUI } from "../store.ts";
import { useReportDirty, useReportEdited } from "../parts/dirtyScope.tsx";

export interface GitOAuthApp {
  provider: string;
  client_id?: string;
  has_secret?: boolean;
  needs_secret?: boolean;
  updated_at?: string;
  redirect_uri?: string;
  // Teams only: the Microsoft Entra directory (tenant) id members sign in to.
  directory_id?: string;
  // Only where the provider's secrets expire (Teams): the day an admin entered, absent when not
  // known, and what the control plane makes of it. "refused" is the provider's own word.
  secret_can_expire?: boolean;
  secret_expires_on?: string;
  // Names the stored secret, so that a date is not saved for one that replaced it meanwhile.
  secret_rev?: string;
  secret_state?: "soon" | "expired" | "refused";
  // Optional scope groups the admin confirms the app grants, and the ones this provider offers.
  scope_groups?: string[];
  scope_groups_available?: string[];
  // Scope names to add to the app, per group ("base" is the always-requested set), straight
  // from the control plane's own constants. Names are not translated, so they live here and
  // not in the i18n strings.
  scope_group_scopes?: { group: string; classic?: string[]; granular?: string[] }[];
  // GitHub only (issue #1667).
  source?: GitHubSource;
  is_default?: boolean;
  install_url?: string;
  app_type?: "oauth_app" | "github_app";
  app_type_by?: "probe" | "token" | "prefix";
  builtin?: { oauth_app: boolean; github_app: boolean; off_by_operator?: boolean };
}

type GitHubSource = "builtin_oauth" | "builtin_app" | "custom" | "none";

// How long one read for a notice may take before it is given up and tried again.
const READ_LIMIT_MS = 15_000;

const RENEW_ANCHOR = { en: "renew-the-client-secret", ja: "クライアントシークレットを更新する" }; // i18n-exempt (a heading id)

const PROVIDER_LABEL: Record<string, string> = { github: "GitHub", bitbucket: "Bitbucket", jira: "Jira", teams: "Microsoft Teams" };

// The fields carry the names the provider's own registration screen uses, so they can be matched up.
const FIELD_NAMES = {
  jira: { id: "tenant.git_oauth_client_id", secret: "tenant.git_oauth_client_secret", hint: "tenant.git_oauth_secret_unit" },
  bitbucket: { id: "tenant.git_oauth_bb_key", secret: "tenant.git_oauth_bb_secret", hint: "tenant.git_oauth_secret_unit" },
  teams: { id: "tenant.git_oauth_teams_client_id", secret: "tenant.git_oauth_teams_secret", hint: "tenant.git_oauth_teams_secret_unit" },
} as const satisfies Record<string, { id: string; secret: string; hint: string }>;

// Where to register: without a destination an admin is stuck on "where do I get a client_id".
// Bitbucket's OAuth consumers live under a workspace (/{workspace}/workspace/settings/api) and
// we do not know the workspace name, so guessing a URL would send them to a 404 — point at the
// procedure documentation instead.
const REGISTER_URL: Record<string, string> = {
  github: "https://github.com/settings/developers",
  bitbucket: "https://support.atlassian.com/bitbucket-cloud/docs/use-oauth-on-bitbucket-cloud/",
  // Jira is Atlassian like Bitbucket but registers elsewhere: 3LO apps live in the Developer
  // Console, and a Bitbucket consumer cannot be reused (docs/log/80 §80.17).
  jira: "https://developer.atlassian.com/console/myapps/",
  teams: "https://entra.microsoft.com/",
};

// The optional scope groups this screen knows how to explain. A group the server offers but this
// build has no text for is not drawn: an unexplained box is one nobody can tick safely.
const SCOPE_GROUP_TEXT = {
  jira_software: {
    label: "tenant.git_oauth_scope_group_jira_software",
    hint: "tenant.git_oauth_scope_group_jira_software_hint",
  },
  confluence: {
    label: "tenant.git_oauth_scope_group_confluence",
    hint: "tenant.git_oauth_scope_group_confluence_hint",
  },
  teams_post: {
    label: "tenant.git_oauth_scope_group_teams_post",
    hint: "tenant.git_oauth_scope_group_teams_post_hint",
  },
  teams_unattended: {
    label: "tenant.git_oauth_scope_group_teams_unattended",
    hint: "tenant.git_oauth_scope_group_teams_unattended_hint",
  },
  teams_files: {
    label: "tenant.git_oauth_scope_group_teams_files",
    hint: "tenant.git_oauth_scope_group_teams_files_hint",
  },
  teams_mentions: {
    label: "tenant.git_oauth_scope_group_teams_mentions",
    hint: "tenant.git_oauth_scope_group_teams_mentions_hint",
  },
  teams_chats: {
    label: "tenant.git_oauth_scope_group_teams_chats",
    hint: "tenant.git_oauth_scope_group_teams_chats_hint",
  },
} as const;
type ScopeGroup = keyof typeof SCOPE_GROUP_TEXT;
// Groups that are only a setting: the app needs no further scope for them.
const NO_SCOPES: ReadonlySet<ScopeGroup> = new Set(["teams_unattended"]);
const isScopeGroup = (g: string): g is ScopeGroup => Object.hasOwn(SCOPE_GROUP_TEXT, g);

// A closed <details> with the scope names of one group; classic and granular are headed apart
// only when both exist.
function ScopeList({ app, group }: { app: GitOAuthApp; group: string }) {
  const tr = useT();
  const entry = (app.scope_group_scopes || []).find((e) => e.group === group);
  // A control plane older than this Console sends no list although the prose points at one;
  // say where the names are instead of leaving "listed below" pointing at nothing.
  if (!entry)
    return (
      <p className="admin-hint">
        {tr("tenant.git_oauth_scopes_missing")}{" "}
        <a {...guideLinkProps("admin/access/oauth-apps")}>{tr("tenant.git_oauth_scopes_guide")}</a>
      </p>
    );
  const classic = entry.classic || [];
  const granular = entry.granular || [];
  const both = classic.length > 0 && granular.length > 0;
  const list = (names: string[]) => (
    <ul>
      {names.map((n) => (
        <li key={n}>
          <code>{n}</code>
        </li>
      ))}
    </ul>
  );
  return (
    <details className="admin-scopes">
      <summary>{tr("tenant.git_oauth_scopes_summary", { n: classic.length + granular.length })}</summary>
      {classic.length > 0 && (
        <>
          {both && <h5>{tr("tenant.git_oauth_scopes_classic")}</h5>}
          {list(classic)}
        </>
      )}
      {granular.length > 0 && (
        <>
          {both && <h5>{tr("tenant.git_oauth_scopes_granular")}</h5>}
          {list(granular)}
        </>
      )}
    </details>
  );
}

export function TenantGitOAuthView({ slug }: { slug: string }) {
  const tr = useT();
  // With the tenant they belong to: the dialog can switch tenants under this view.
  const [loaded, setLoaded] = useState<{ slug: string; apps: GitOAuthApp[] } | null>(null);
  const apps = loaded?.slug === slug ? loaded.apps : null;
  const rootRef = useRef<HTMLDivElement>(null);
  const slugRef = useRef(slug);
  slugRef.current = slug;
  // Answers can arrive out of order. Each read has a number, and one that began before what is on
  // screen was read or saved is dropped.
  // `slug` is the tenant of that list, noted at once: the next answer can come before it is drawn.
  const seq = useRef({ last: 0, shown: 0, slug: "" });

  /** Reads and shows the list; null when it could not be read, its answer was too old to show, or
   * `wanted` turned it down after this tenant's cards had been read. */
  const load = useCallback(async (opts?: RequestInit, wanted?: (apps: GitOAuthApp[]) => boolean): Promise<GitOAuthApp[] | null> => {
    const n = ++seq.current.last;
    try {
      const d = await getTenantGitOAuth(slug, opts);
      if (!isOk(d) || n < seq.current.shown || slugRef.current !== slug) return null;
      const read = d.providers || [];
      // A list that was turned down could take a field away from under an edit. It is not numbered as
      // shown either, so that an earlier read still in flight is kept. With no cards yet it is shown:
      // there is nothing to take away, and it is better than staying on "loading".
      if (wanted && !wanted(read) && seq.current.slug === slug) return null;
      seq.current.shown = n;
      seq.current.slug = slug;
      setLoaded({ slug, apps: read });
      return read;
    } catch {
      return null; // transient; keep the previous values
    }
  }, [slug]);
  useEffect(() => {
    load();
  }, [load]);

  // A notice about one app opens this section on its card. The list is read again first: cards
  // already on screen may be older than what the notice is about. Until it can be read the request
  // stands, and the read is tried again. A list from a control plane that does not know about the
  // expiry (the deployment is being updated) has nothing of what the notice is about either, and it
  // does not replace the cards: they would lose the date field until the next try, and a save in
  // between would leave the date out.
  const target = useSettingsUI((s) => s.tenantAppTarget);
  const clearTarget = useSettingsUI((s) => s.clearTenantAppTarget);
  const [readFor, setReadFor] = useState<typeof target>(null);
  useEffect(() => {
    if (target?.slug !== slug) return;
    let over = false;
    let timer: number | undefined;
    let ctl: AbortController | undefined;
    const knowsExpiry = (read: GitOAuthApp[]) => read.some((a) => a.provider === target.provider && a.secret_can_expire);
    const attempt = async (wait: number) => {
      ctl = new AbortController();
      const limit = window.setTimeout(() => ctl?.abort(), READ_LIMIT_MS);
      const read = await load({ signal: ctl.signal }, knowsExpiry);
      window.clearTimeout(limit);
      if (over) return;
      if (read && knowsExpiry(read)) setReadFor(target);
      else timer = window.setTimeout(() => attempt(Math.min(wait * 2, 60_000)), wait);
    };
    attempt(2_000);
    return () => {
      over = true;
      window.clearTimeout(timer);
      ctl?.abort();
    };
  }, [target, slug, load]);
  const ready = apps !== null;
  useEffect(() => {
    if (!ready || !target || target !== readFor || target.slug !== slug) return;
    clearTarget();
    flashSettingsTarget(rootRef.current, target.provider);
  }, [ready, target, readFor, slug, clearTarget]);

  // The answer to a save is the card as stored. It is shown at once, so that a list which cannot be
  // read afterwards does not leave the old values to be saved again.
  const onSaved = (app: GitOAuthApp) => {
    if (slugRef.current !== slug) return;
    seq.current.shown = ++seq.current.last;
    if (app.provider && app.client_id !== undefined)
      setLoaded((cur) => (cur?.slug === slug ? { slug, apps: cur.apps.map((a) => (a.provider === app.provider ? app : a)) } : cur));
    load();
  };

  if (!apps) return <p className="muted pad">{tr("common.loading")}</p>;
  return (
    <div ref={rootRef}>
      <section className="admin-panel">
        <p className="admin-hint">{tr("tenant.git_oauth_intro")}</p>
        <p className="admin-hint">{tr("tenant.git_oauth_optional")}</p>
      </section>
      {apps.map((app) =>
        app.provider === "github" ? (
          <GitHubOAuthCard key={app.provider} slug={slug} app={app} onChanged={load} />
        ) : (
          <GitOAuthCard key={app.provider} slug={slug} app={app} onChanged={load} onSaved={onSaved} />
        ),
      )}
    </div>
  );
}

function GitOAuthCard({
  slug,
  app,
  onChanged,
  onSaved,
}: {
  slug: string;
  app: GitOAuthApp;
  onChanged: () => void;
  onSaved: (app: GitOAuthApp) => void;
}) {
  const tr = useT();
  const locale = useLocale();
  const toast = useToast();
  const [clientID, setClientID] = useState(app.client_id || "");
  const [secret, setSecret] = useState("");
  // A day belongs to one secret, so the stored secret's and the new one's are entered apart, and the
  // field shows the one that would be saved. storedExpires is null while it is not touched, and then
  // it is not sent: another administrator may have changed the day since this card was read. It keeps
  // the secret it was begun for, because a reload can put another one's under an unfinished edit.
  const [storedExpires, setStoredExpires] = useState<{ day: string; rev?: string } | null>(null);
  const [newExpires, setNewExpires] = useState("");
  const expiresRef = useRef<HTMLInputElement>(null);
  const resetSecret = () => {
    setSecret("");
    setStoredExpires(null);
    setNewExpires("");
  };
  const [directoryID, setDirectoryID] = useState(app.directory_id || "");
  const [groups, setGroups] = useState<string[]>(app.scope_groups || []);
  const [busy, setBusy] = useState(false);
  const [saved, setSaved] = useState(false);
  const storedGroups = (app.scope_groups || []).join(",");
  useEffect(() => {
    setClientID(app.client_id || "");
    setDirectoryID(app.directory_id || "");
    resetSecret();
  }, [app.client_id, app.directory_id, app.provider]);
  useEffect(() => {
    setGroups(storedGroups ? storedGroups.split(",") : []);
  }, [storedGroups]);
  useReportDirty(
    // Trimmed as the save does it: storing the same id again gives nothing to fill the field in with.
    clientID.trim() !== (app.client_id || "") ||
      secret !== "" ||
      (storedExpires !== null && storedExpires.day !== (app.secret_expires_on || "")) ||
      directoryID.trim() !== (app.directory_id || "") ||
      [...groups].sort().join(",") !== [...(app.scope_groups || [])].sort().join(","),
  );

  const base = `api/admin/tenants/${encodeURIComponent(slug)}/git-oauth/${encodeURIComponent(app.provider)}`;
  const registered = !!app.client_id;
  const isTeams = app.provider === "teams";
  const newSecret = !!secret.trim();
  const expires = newSecret ? newExpires : (storedExpires?.day ?? (app.secret_expires_on || ""));
  // What to say under the field: about the new secret while one is being entered, else the stored one.
  const expiryNote = !app.secret_can_expire
    ? null
    : newSecret
      ? !expires && { warn: false, steps: false, text: tr("tenant.git_oauth_secret_expires_new") }
      : !registered
        ? null
        : app.secret_state
          ? { warn: true, steps: true, text: tr(`tenant.git_oauth_secret_${app.secret_state}`, { date: app.secret_expires_on || "" }) }
          : !app.secret_expires_on && { warn: false, steps: false, text: tr("tenant.git_oauth_secret_expires_unknown") };
  const names = FIELD_NAMES[app.provider as keyof typeof FIELD_NAMES] ?? FIELD_NAMES.jira;

  const save = async () => {
    // A date with a part missing reads as empty, which would clear the stored one.
    if (expiresRef.current?.validity.badInput) {
      toast(tr("err.bad_secret_expires_on"), { kind: "warn" });
      return;
    }
    setBusy(true);
    try {
      // The day this save sets, null for none.
      const day = !app.secret_can_expire ? null : newSecret ? newExpires : (storedExpires?.day ?? null);
      const res = await putGitOAuthApp(slug, app.provider, {
        client_id: clientID.trim(),
        client_secret: secret.trim(),
        scope_groups: groups,
        ...(isTeams ? { directory_id: directoryID.trim() } : {}),
        ...(day === null ? {} : { secret_expires_on: day, ...(newSecret ? {} : { secret_rev: storedExpires?.rev }) }),
      });
      if (res && !isOk(res)) {
        toast(errText(res.error), { kind: "warn" });
        if (typeof res.error === "object" && res.error.code === "secret_changed") {
          setStoredExpires(null);
          onChanged();
        }
        return;
      }
      resetSecret();
      // While the deployment is being updated, a save can reach a control plane that does not know the
      // field: it stores the rest and answers without it.
      const set = day !== null && (day !== "" || !newSecret);
      if (set && (!isOk(res) || !res.secret_can_expire || (res.secret_expires_on || "") !== day)) {
        toast(tr("tenant.git_oauth_secret_expires_not_saved"), { kind: "warn" });
        onChanged();
        return;
      }
      setSaved(true);
      setTimeout(() => setSaved(false), 1500);
      if (isOk(res)) onSaved(res);
      else onChanged();
    } finally {
      setBusy(false);
    }
  };
  const remove = async () => {
    setBusy(true);
    try {
      await raw(base, { method: "DELETE" });
      onChanged();
    } finally {
      setBusy(false);
    }
  };

  return (
    <section className="admin-panel admin-fgroup" data-settings-item={`tenant.git-oauth.${app.provider}`} data-settings-target={app.provider}>
      <h4>
        {PROVIDER_LABEL[app.provider] || app.provider}
        <span className="af-note">{registered ? tr("tenant.git_oauth_on") : tr("tenant.git_oauth_off")}</span>
      </h4>
      <div className="admin-fgrid">
        <label className="admin-fld wide">
          <span className="af-cap">{tr(names.id)}</span>
          <input {...NO_AUTOFILL} type="text" value={clientID} onChange={(e) => setClientID(e.target.value)} />
        </label>
        {isTeams && (
          <label className="admin-fld wide">
            <span className="af-cap">{tr("tenant.git_oauth_directory_id")}</span>
            <input {...NO_AUTOFILL} type="text" value={directoryID} onChange={(e) => setDirectoryID(e.target.value)} />
          </label>
        )}
        {/* GitHub uses the device flow and has no secret. Omit the field entirely rather than
            greying it out: never show a field whose contents nobody can guess. */}
        {app.needs_secret && (
          <div className="admin-fld wide">
            <FieldLabel htmlFor={`oauth-secret-${app.provider}`} plain className="af-cap" info={tr(names.hint)}>{tr(names.secret)}</FieldLabel>
            <input {...NO_AUTOFILL} id={`oauth-secret-${app.provider}`}
              type="password"
              placeholder={app.has_secret ? tr("tenant.git_oauth_secret_kept") : ""}
              value={secret}
              onChange={(e) => {
                setSecret(e.target.value);
                // The day entered with a secret that was taken back is not the next one's.
                if (!e.target.value.trim()) setNewExpires("");
              }}
            />
          </div>
        )}
        {app.secret_can_expire && (
          <div className="admin-fld wide">
            <FieldLabel htmlFor={`oauth-secret-expires-${app.provider}`} plain className="af-cap" info={tr("tenant.git_oauth_secret_expires_unit")}>{tr("tenant.git_oauth_secret_expires")}</FieldLabel>
            <input
              ref={expiresRef}
              id={`oauth-secret-expires-${app.provider}`}
              type="date"
              lang={locale}
              value={expires}
              onChange={(e) => {
                const day = e.target.value;
                if (newSecret) setNewExpires(day);
                else setStoredExpires((cur) => ({ day, rev: cur ? cur.rev : app.secret_rev }));
              }}
            />
          </div>
        )}
      </div>
      {expiryNote && (
        <p className={expiryNote.warn ? "admin-hint admin-hint--warn" : "admin-hint"}>
          {expiryNote.text}
          {expiryNote.steps && (
            <>
              {" "}
              <a {...guideLinkProps("admin/access/oauth-apps", RENEW_ANCHOR)}>
                {tr("tenant.git_oauth_secret_steps")}
              </a>
            </>
          )}
        </p>
      )}
      {/* The callback is what gets pasted into the provider's registration screen; withhold it
          and the admin is stuck. An empty URL on a provider that has a callback means
          PUBLIC_BASE_URL is unset, which only the operator can fix — saying so here is the
          difference between that and "registered it, but it does not work". */}
      {app.needs_secret &&
        (app.redirect_uri ? (
          <p className="admin-hint">
            {tr("tenant.git_oauth_redirect")} <code>{app.redirect_uri}</code>
          </p>
        ) : (
          <p className="admin-hint admin-hint--warn">{tr("tenant.git_oauth_no_base_url")}</p>
        ))}
      {app.provider === "github" && <p className="admin-hint">{tr("tenant.git_oauth_gh_device")}</p>}
      {/* Bitbucket puts no scope on the authorize URL: whatever is ticked in the consumer's
          Permissions is what gets granted, so which boxes to tick can only be said here.
          Adding Pull requests: Read later requires every member to reconnect, because existing
          tokens have the old permissions baked in (docs/log/80 §80.19.3). */}
      {app.provider === "bitbucket" && <p className="admin-hint">{tr("tenant.git_oauth_bb_scopes")}</p>}
      {/* A 3LO app defaults to "in development", where only its creator can authorize it. The
          admin who created it can connect, so the check at registration time passes, and every
          other member is stopped by Atlassian's "You don't have access to this app" — which
          happens before the authorize screen, so af gets nothing back and they stay silently
          unconnected. */}
      {app.provider === "jira" && (
        <>
          <p className="admin-hint">{tr("tenant.git_oauth_jira_access")}</p>
          <p className="admin-hint">{tr("tenant.git_oauth_jira_scopes")}</p>
          <ScopeList app={app} group="base" />
          <p className="admin-hint">{tr("tenant.git_oauth_jira_sharing")}</p>
        </>
      )}
      {isTeams && (
        <>
          <p className="admin-hint">{tr("tenant.git_oauth_teams_app")}</p>
          <p className="admin-hint">{tr("tenant.git_oauth_teams_scopes")}</p>
          <ScopeList app={app} group="base" />
        </>
      )}
      {/* A scope group is ticked only after the app has it: Atlassian refuses an authorize request
          naming a scope the app was never given, so ticking first breaks connecting for everyone. */}
      {(app.scope_groups_available || []).filter(isScopeGroup).map((g) => (
        <div key={g}>
          <label className="admin-check">
            <input
              type="checkbox"
              checked={groups.includes(g)}
              onChange={(e) => setGroups((cur) => (e.target.checked ? [...cur, g] : cur.filter((x) => x !== g)))}
            />
            <span>{tr(SCOPE_GROUP_TEXT[g].label)}</span>
          </label>
          <p className="admin-hint">{tr(SCOPE_GROUP_TEXT[g].hint)}</p>
          {!NO_SCOPES.has(g) && <ScopeList app={app} group={g} />}
        </div>
      ))}
      <p className="admin-hint">
        {tr("tenant.git_oauth_where")}{" "}
        <a href={REGISTER_URL[app.provider]} target="_blank" rel="noopener noreferrer">
          {REGISTER_URL[app.provider]}
        </a>
      </p>
      <div className="le-actions">
        <button className="primary" disabled={busy || !clientID.trim() || (isTeams && !directoryID.trim())} onClick={save}>
          {tr("common.save")}
        </button>
        {registered && (
          <button className="ghost" disabled={busy} onClick={remove}>
            {tr("tenant.git_oauth_remove")}
          </button>
        )}
        {saved && (
          <span className="saved-note">
            <Icon name="check" /> {tr("admin.saved")}
          </span>
        )}
      </div>
    </section>
  );
}

// GitHub's card picks WHICH app rather than only taking a client_id (issue #1667): a
// built-in OAuth App, a built-in GitHub App, the tenant's own app, or none. The built-in
// options appear only when this build carries them and the operator has not switched them
// off; one that is selected but unavailable stays listed, disabled, so the screen still
// says why the member has no button.
function GitHubOAuthCard({ slug, app, onChanged }: { slug: string; app: GitOAuthApp; onChanged: () => void }) {
  const tr = useT();
  const toast = useToast();
  const current: GitHubSource = app.source || "custom";
  const [source, setSource] = useState<GitHubSource>(current);
  const [clientID, setClientID] = useState(app.client_id || "");
  const [installURL, setInstallURL] = useState(app.install_url ? appPage(app.install_url) : "");
  const [busy, setBusy] = useState(false);
  const [saved, setSaved] = useState(false);
  useEffect(() => {
    setSource(app.source || "custom");
    setClientID(app.client_id || "");
    setInstallURL(app.install_url ? appPage(app.install_url) : "");
    // is_default too: resetting an explicit row that named the default's own source changes
    // nothing else, and the form would keep an unsaved choice that the next save writes back.
  }, [app.source, app.client_id, app.install_url, app.is_default]);
  // The other fields are drawn, and saved (trimmed), only for the tenant's own app.
  const own = (s: GitHubSource, id: string, url: string) => (s === "custom" ? [s, id.trim(), url.trim()] : [s]);
  const markSaved = useReportEdited(
    own(source, clientID, installURL),
    own(current, app.client_id || "", app.install_url ? appPage(app.install_url) : ""),
  );

  const base = `api/admin/tenants/${encodeURIComponent(slug)}/git-oauth/github`;
  const builtin = app.builtin || { oauth_app: false, github_app: false };
  const offered: GitHubSource[] = [];
  if (builtin.oauth_app || current === "builtin_oauth") offered.push("builtin_oauth");
  if (builtin.github_app || current === "builtin_app") offered.push("builtin_app");
  offered.push("custom", "none");
  const available = (s: GitHubSource) =>
    s === "builtin_oauth" ? builtin.oauth_app : s === "builtin_app" ? builtin.github_app : true;

  const save = async () => {
    setBusy(true);
    try {
      const body: Record<string, string> = { source };
      if (source === "custom") {
        body.client_id = clientID.trim();
        body.install_url = installURL.trim();
      }
      const res = await putGitOAuthApp(slug, "github", body);
      if (res && !isOk(res)) {
        toast(errText(res.error), { kind: "warn" });
        return;
      }
      markSaved();
      setSaved(true);
      setTimeout(() => setSaved(false), 1500);
      onChanged();
    } finally {
      setBusy(false);
    }
  };
  const reset = async () => {
    setBusy(true);
    try {
      await raw(base, { method: "DELETE" });
      onChanged();
    } finally {
      setBusy(false);
    }
  };

  const label = (s: GitHubSource) => tr(`tenant.gh_src_${s}`);
  const canSave = source !== "custom" || !!clientID.trim();
  return (
    <section className="admin-panel admin-fgroup" data-settings-item="tenant.git-oauth.github">
      <h4>
        GitHub
        <span className="af-note">
          {tr("tenant.gh_current", { src: label(current) })}
          {app.is_default ? ` ${tr("tenant.gh_default_note")}` : ""}
        </span>
      </h4>
      <div className="gh-src" role="radiogroup" aria-label={tr("tenant.gh_source_label")}>
        {offered.map((s) => (
          <label key={s} className={available(s) ? "" : "gh-src--off"}>
            <input
              type="radio"
              name={`gh-src-${slug}`}
              checked={source === s}
              disabled={!available(s)}
              onChange={() => setSource(s)}
            />
            <span>
              <span className="gh-src-t">{label(s)}</span>
              <span className="gh-src-s">{tr(`tenant.gh_src_${s}_sub`)}</span>
            </span>
          </label>
        ))}
      </div>
      {builtin.off_by_operator ? (
        <p className="admin-hint">{tr("tenant.gh_builtin_off")}</p>
      ) : (
        (current === "builtin_oauth" || current === "builtin_app") &&
        !available(current) && <p className="admin-hint admin-hint--warn">{tr("tenant.gh_builtin_missing")}</p>
      )}
      {source === "custom" && (
        <>
          <div className="admin-fgrid">
            <label className="admin-fld wide">
              <span className="af-cap">{tr("tenant.git_oauth_client_id")}</span>
              <input {...NO_AUTOFILL} type="text" value={clientID} onChange={(e) => setClientID(e.target.value)} />
            </label>
            <div className="admin-fld wide">
              <FieldLabel htmlFor={`oauth-install-url-${app.provider}`} plain className="af-cap" info={tr("tenant.gh_install_url_unit")}>{tr("tenant.gh_install_url")}</FieldLabel>
              <input id={`oauth-install-url-${app.provider}`} {...NO_AUTOFILL}
                type="text"
                placeholder="https://github.com/apps/…"
                value={installURL}
                onChange={(e) => setInstallURL(e.target.value)}
              />
            </div>
          </div>
          {current === "custom" && app.client_id && clientID.trim() === app.client_id && (
            <p className="admin-hint">
              {tr("tenant.gh_detected", {
                type: tr(`tenant.gh_type_${app.app_type || "unknown"}`),
                how: app.app_type_by ? tr(`tenant.gh_type_by_${app.app_type_by}`) : tr("tenant.gh_type_by_none"),
              })}
            </p>
          )}
          <p className="admin-hint">{tr("tenant.git_oauth_gh_device")}</p>
          <p className="admin-hint">{tr("tenant.gh_github_app_expiry")}</p>
          <p className="admin-hint">
            {tr("tenant.git_oauth_where")}{" "}
            <a href={REGISTER_URL.github} target="_blank" rel="noopener noreferrer">
              {REGISTER_URL.github}
            </a>
          </p>
        </>
      )}
      <div className="le-actions">
        <button className="primary" disabled={busy || !canSave} onClick={save}>
          {tr("common.save")}
        </button>
        {!app.is_default && (
          <button className="ghost" disabled={busy} onClick={reset}>
            {tr("tenant.gh_reset")}
          </button>
        )}
        {saved && (
          <span className="saved-note">
            <Icon name="check" /> {tr("admin.saved")}
          </span>
        )}
      </div>
    </section>
  );
}

// The server returns the install page; the form edits the app page it was entered as.
function appPage(installURL: string): string {
  return installURL.replace(/\/installations\/new$/, "");
}
