import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";
import { useCallback, useEffect, useRef, useState } from "react";
import { Icon } from "../../../ui/Icon.tsx";
import { useConfirm } from "../../../ui/ConfirmProvider.tsx";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { useT, type MsgKey } from "../../../lib/i18n/index.ts";
import { Field, Meta } from "../parts/mcpForm.tsx";
import { RegionSelect } from "../parts/RegionSelect.tsx";
import { ProfileLoginModal, type LoginProfile } from "../../awslogin/ProfileLoginModal.tsx";
import { useProfileLogout } from "../../awslogin/useProfileLogout.tsx";
import { awsProfileName, validExternalId, validRoleArn, validSessionName } from "./awsRoleChain.ts";
import { useAwsLoginStore } from "../../awslogin/store.ts";
import { useSettingsUI } from "../store.ts";
import { AwsConfigImport } from "./AwsConfigImport.tsx";
import { AwsConfigExport } from "./AwsConfigExport.tsx";
import { isOk } from "../api.ts";
import { loginStates, type ConnectLists, type LoginStates } from "../connect/connectLists.ts";
import { usePageReads, type Answer } from "../connect/useAnswer.ts";
import { RecentCloudRuns } from "../../cloudruns/cloudRuns.tsx";
import { SIGN_IN_NAME_RE, groupable, samePortal, toCandidate, type SsmSignIn } from "./ssmSignIns.ts";
import { ShareSignIn } from "./ShareSignIn.tsx";
import {
  getLoginStates,
  listSsmHosts,
  listSsmProfiles,
  listSsmSignIns,
  type SsmHost,
  type SsmProfile,
  type SsmProfileWrite,
  type SsmSignInWrite,
  type SsmSsoProfileWrite,
} from "./ssmApi.ts";
import { useReportEdited } from "../parts/dirtyScope.tsx";
import { clearRelogin, markRelogin, useReloginMarks } from "./reloginMarks.ts";
import { FieldGroup, deleteRow, pick, postJSON, profileInUse, useRows, type FieldEvent } from "./rowApi.tsx";

// The member's own AWS profiles (docs/log/p3-ssm-session.md): the auth bundle (SSO portal +
// account/role/region) that af-aws-exec, the SSM hosts (SsmHosts.tsx) and the AWS connections share.
// Each maps to a ~/.aws named profile.
// NO AWS secrets are stored or entered here — at session start the in-container aws CLI
// runs `aws sso login` (device-code URL surfaced in the terminal) and caches the
// short-lived token in the workspace home.

/** What GET /api/aws-login/profiles says of each profile and each shared sign-in, by name. */
interface Logins {
  profiles: LoginStates;
  signIns: LoginStates;
}
const NO_LOGINS: Logins = { profiles: {}, signIns: {} };
const loginsOf = (d: { profiles?: unknown; signIns?: unknown }): Logins => ({
  profiles: loginStates(Array.isArray(d.profiles) ? d.profiles : []),
  signIns: loginStates(Array.isArray(d.signIns) ? d.signIns : []),
});

/** The page of the AWS profiles. `lists` is what the list of connections knows: the page starts from it and
 *  tells it what it reads. It reads again when `fresh` changes. */
export function AwsProfiles({ lists, fresh }: { lists?: Pick<ConnectLists, "awsProfiles" | "awsLogins" | "ssmHosts">; fresh?: string }) {
  const tr = useT();
  const { rows: profiles, err, reload: reloadProfiles } = useRows(listSsmProfiles, lists?.awsProfiles, fresh);
  // Only to say which hosts hold a profile back from being deleted.
  const { rows: hosts, reload: reloadHosts } = useRows(listSsmHosts, lists?.ssmHosts, fresh);
  // The member's shared sign-ins (ADR 0125). A failed or older answer leaves none: the profiles
  // still list, each with the sign-in name the CP gives it.
  const [signIns, setSignIns] = useState<SsmSignIn[]>([]);
  const reloadSignIns = useCallback(() => {
    listSsmSignIns()
      .then((d) => {
        if (Array.isArray(d)) setSignIns(d.filter((x) => typeof x?.id === "string" && typeof x?.name === "string"));
      })
      .catch(() => {});
  }, []);
  useEffect(reloadSignIns, [reloadSignIns, fresh]);
  const reload = useCallback(() => {
    reloadProfiles();
    reloadHosts();
    reloadSignIns();
  }, [reloadProfiles, reloadHosts, reloadSignIns]);

  return (
    <div className="ssm-tab">
      <p className="field-help">
        {tr("ssm.intro_1")}
        <b>{tr("ssm.intro_bold")}</b>
        {tr("ssm.intro_2")}
        <code>aws sso login</code>
        {tr("ssm.intro_3")}
      </p>
      <ProfileSection profiles={profiles} signIns={signIns} loadErr={err} hosts={hosts} reload={reload} logins={lists?.awsLogins} fresh={fresh} />
      <RecentCloudRuns provider="aws" />
    </div>
  );
}

// The Agent's login states (GET /api/aws-login/profiles). No time is shown: the cache knows
// only the access token's expiry, which the CLI renews until the portal session ends (#1029).
const STATE_KEYS: Record<string, { label: MsgKey; title: MsgKey }> = {
  signed_in: { label: "ssm.state_signed_in", title: "ssm.state_signed_in_title" },
  renew: { label: "ssm.state_renew", title: "ssm.state_renew_title" },
  none: { label: "ssm.state_none", title: "ssm.state_none_title" },
};

const emptySignIn: Record<string, string> = { name: "", startUrl: "", ssoRegion: "" };
const emptyProfile: Record<string, string> = {
  kind: "sso",
  label: "",
  startUrl: "",
  ssoRegion: "",
  accountId: "",
  roleName: "",
  region: "",
  sourceProfileId: "",
  roleArn: "",
  externalId: "",
  sessionName: "",
  durationSeconds: "",
  // "true" when the profile asks for confirmation before use (ADR 0126); pick() stringifies.
  confirmBeforeUse: "",
  // "true" when the profile is marked as a model route (ADR 0128 decision 11); pick() stringifies.
  modelRoute: "",
  // The shared sign-in (ADR 0125): signInMode "" is a sign-in of its own (today's portal
  // fields), "join" one of the member's sign-ins named by signIn, "new" a new one of that name.
  signIn: "",
  signInMode: "",
  // "1" once the Sign-in choice was changed in this form: only then does a save send signIn.
  signInTouched: "",
};

// The assume-role profile type (issue #1109): no portal of its own, it assumes a role from
// the login of another Settings profile. Field names are the CP's (ssmProfileDTO).
const ASSUME_ROLE = "assume_role";
const isChained = (p: Pick<SsmProfile, "kind"> | undefined): boolean => p?.kind === ASSUME_ROLE;

// The workspace keys a profile's sign-in by its AWS name (sso-session af-<name>), so an edit
// that changes it leaves the profile signed out under its new name.
export { awsProfileName };

// authMoved: the edit points the profile at another portal (start URL or SSO region).
function authMoved(was: { startUrl?: string; ssoRegion?: string }, now: { startUrl: string; ssoRegion: string }): boolean {
  return now.startUrl !== String(was.startUrl || "") || now.ssoRegion !== String(was.ssoRegion || "");
}


/** What the edit form opens with. */
const profileForm = (p: SsmProfile): Record<string, string> => ({ ...pick(p, emptyProfile), signInMode: p.signIn ? "join" : "" });

function ProfileSection({
  profiles,
  signIns,
  loadErr,
  hosts,
  reload,
  logins,
  fresh,
}: {
  profiles: SsmProfile[] | null;
  signIns: SsmSignIn[];
  loadErr: string;
  hosts: SsmHost[] | null;
  reload: () => void;
  logins?: Pick<Answer<LoginStates>, "set" | "lost">;
  fresh?: string;
}) {
  const tr = useT();
  const askConfirm = useConfirm();
  const toast = useToast();
  const [f, setF] = useState<Record<string, string>>(emptyProfile);
  const [open, setOpen] = useState(false);
  const labelRef = useRef<HTMLInputElement>(null);
  const [busy, setBusy] = useState(false);
  // The row being edited; its form replaces the row's details. Never open together with
  // the add form, which shares f.
  const [editing, setEditing] = useState<SsmProfile | null>(null);
  // ids: the profiles a login clears the relogin mark of (every member of a sign-in).
  // next: further members of a sign-in to log in through when the Agent refuses this one as not
  // exported; startNow: the member already pressed Log in.
  const [loginFor, setLoginFor] = useState<
    (LoginProfile & { id: string; ids?: string[]; signIn?: string; next?: (LoginProfile & { id: string })[]; startNow?: boolean }) | null
  >(null);
  // The sign-in whose name and portal are being edited on its header.
  const [editingSignIn, setEditingSignIn] = useState<SsmSignIn | null>(null);
  const [sf, setSf] = useState({ name: "", startUrl: "", ssoRegion: "" });
  // `f` keeps what it held when the sign-in form takes the place of the profile's.
  useReportEdited(f, editing ? profileForm(editing) : open ? emptyProfile : f);
  useReportEdited(sf, editingSignIn ? pick(editingSignIn, emptySignIn) : sf);
  const logout = useProfileLogout();
  const loggingOut = useAwsLoginStore((st) => st.loggingOut);
  const relogin = useReloginMarks();
  // openSettings("awsprofiles:import") opens the ~/.aws/config import (issue #3010) from elsewhere, and
  // "awsprofiles:add" the form for a new profile.
  const requested = useSettingsUI((s) => (s.settingsSection === "awsprofiles" ? s.settingsView : null));
  const [importOpen, setImportOpen] = useState(false);
  const [exportOpen, setExportOpen] = useState(false);
  // "Share one sign-in": the ungrouped profiles ticked for it, and the dialog that moves them.
  const [picked, setPicked] = useState<Set<string>>(new Set());
  // The group is fixed when the dialog opens: its rows leave the ticked set as they move, and the
  // dialog has to keep listing them (with what happened to each) until it is closed.
  const [shareGroup, setShareGroup] = useState<ReturnType<typeof toCandidate>[] | null>(null);
  useEffect(() => {
    if (requested !== "import" && requested !== "add") return;
    if (requested === "import") setImportOpen(true);
    else {
      setOpen(true);
      requestAnimationFrame(() => labelRef.current?.scrollIntoView({ block: "center" }));
    }
    useSettingsUI.getState().clearSettingsView();
  }, [requested]);
  // Each row's login state, and each shared sign-in's (one login for every member), from the Agent
  // (absent while the workspace is stopped). Asked on open, after the login modal closes and when
  // the member comes back to the window; nothing polls.
  const [{ profiles: states, signIns: signInStates }, setLogins] = useState(NO_LOGINS);
  const onLogins = logins?.set;
  const begin = usePageReads(logins?.lost);
  const take = useCallback(
    (d: Parameters<typeof loginsOf>[0]) => {
      const now = loginsOf(d);
      setLogins(now);
      onLogins?.(now.profiles);
    },
    [onLogins],
  );
  const loadStates = useCallback(() => {
    // As after a change: a login or a logout may have come before it, on this page or elsewhere.
    const read = begin(true);
    const failed = () => {
      if (read.failed()) setLogins(NO_LOGINS);
    };
    getLoginStates()
      .then((d) => {
        if (!isOk(d) || !Array.isArray(d.profiles)) failed();
        else if (read.answered()) take(d);
      })
      .catch(failed);
  }, [take, begin]);
  useEffect(loadStates, [loadStates, fresh]);
  useEffect(() => {
    window.addEventListener("focus", loadStates);
    // A login from a notice or from the bar ends while this page is open.
    const off = useAwsLoginStore.subscribe((st, prev) => {
      if (!st.profiles || st.profiles === prev.profiles) return;
      begin(true).answered();
      take(st as { profiles: unknown; signIns: unknown });
    });
    return () => {
      window.removeEventListener("focus", loadStates);
      off();
    };
  }, [loadStates, take, begin]);
  const set = (k: string) => (e: FieldEvent) => setF((p) => ({ ...p, [k]: e.target.value }));
  const setVal = (k: string) => (v: string) => setF((p) => ({ ...p, [k]: v }));
  const chainedForm = f.kind === ASSUME_ROLE;
  const duration = f.durationSeconds.trim();
  const durationOk = duration === "" || (/^\d+$/.test(duration) && Number(duration) >= 900 && Number(duration) <= 3600);
  const joining = f.signInMode === "join";
  const newSignIn = f.signInMode === "new";
  const joined = joining ? signIns.find((x) => x.name === f.signIn) : undefined;
  const portalOk = /^https:\/\//.test(f.startUrl.trim()) && !!f.ssoRegion.trim();
  const valid = chainedForm
    ? f.label.trim() && f.sourceProfileId && validRoleArn(f.roleArn.trim()) && validExternalId(f.externalId.trim()) && validSessionName(f.sessionName.trim()) && durationOk
    : f.label.trim() && (joining ? !!joined : portalOk && (!newSignIn || SIGN_IN_NAME_RE.test(f.signIn.trim())));
  // The profiles an assume-role profile can start from: SSO profiles, never another chained one.
  const sources = (profiles || []).filter((p) => !isChained(p) && p.id !== editing?.id);
  // Why a row cannot log in from here (null when it can; "" when a CP too old to send the
  // name leaves nothing to say). The Agent refuses the same rows; saying so up front beats
  // a failed press. The button is also off while a save or delete is out: a login begun
  // before the PUT lands signs in to the old portal, and its completion would clear the new
  // relogin mark.
  const loginOff = (p: SsmProfile): string | null => {
    if (isChained(p)) {
      // The login is the source profile's; the button logs in to that one.
      const src = (profiles || []).find((x) => x.id === p.sourceProfileId);
      return src && !isChained(src) ? loginOff(src) : tr("ssm.login_off_no_source");
    }
    return !p.name
      ? ""
      : p.nameCollides
        ? tr("ssm.login_off_collides", { name: p.name })
        : !p.accountId || !p.roleName
          ? tr("ssm.login_off_incomplete")
          : null;
  };
  // The profile whose login a row's button starts: the row itself, or a chain's source.
  const loginTarget = (p: SsmProfile): SsmProfile => (isChained(p) ? (profiles || []).find((x) => x.id === p.sourceProfileId) || p : p);

  const close = () => {
    setOpen(false);
    setEditing(null);
    setF(emptyProfile);
  };
  // A row that leaves the list (deleted here or elsewhere) takes its form with it; otherwise
  // the section would keep hiding Add for a form it no longer renders.
  useEffect(() => {
    if (editing && profiles && !profiles.some((p) => p.id === editing.id)) close();
  }, [profiles, editing]);
  const startAdd = () => {
    setEditing(null);
    setEditingSignIn(null);
    setF(emptyProfile);
    setOpen(true);
  };
  const startEdit = (p: SsmProfile) => {
    setOpen(false);
    setEditingSignIn(null);
    setF(profileForm(p));
    setEditing(p);
  };
  // The sign-in the profile is in after the save ("" for its own). An edit that did not touch the
  // Sign-in choice keeps the sign-in the Control Plane holds: the form's copy may be stale (another
  // tab moved the profile), so it is neither sent nor assumed.
  const signInTouched = !editing || f.signInTouched === "1";
  const nextSignIn = chainedForm ? "" : !signInTouched ? String(editing?.signIn || "") : joining || newSignIn ? f.signIn.trim() : "";
  const live = (st: string | undefined) => st === "signed_in" || st === "renew";
  // Whether the saved profile needs a new login before its badge means anything. Joining a sign-in
  // that is signed in uses its login; a new sign-in named after a profile of its own that is
  // signed in now, on the same portal, takes that login over (ADR 0125 decision D). Leaving a
  // sign-in, any other new sign-in, and a rename or portal change of a profile of its own do not.
  const needsLogin = (body: SsmProfileWrite): boolean => {
    if (!editing || chainedForm || isChained(editing)) return false;
    const was = String(editing.signIn || "");
    if (nextSignIn !== was) {
      if (!nextSignIn) return true;
      if (joining) return !live(signInStates[nextSignIn]);
      const named = (profiles || []).find((x) => !isChained(x) && !x.signIn && x.name === nextSignIn);
      return !(named && live(states[named.name]) && !authMoved(named, body as SsmSsoProfileWrite));
    }
    if (nextSignIn) return false;
    return awsProfileName(String(editing.label || "")) !== awsProfileName(String(body.label)) || authMoved(editing, body as SsmSsoProfileWrite);
  };
  // An edit keeps the profile's id, so the hosts that use it follow; delete and re-add
  // would leave them on an id that no longer exists (ssm_host.profile_id has no FK).
  const save = async () => {
    if (!valid) return;
    setBusy(true);
    try {
      const body: SsmProfileWrite = chainedForm
        ? {
            kind: ASSUME_ROLE,
            label: f.label.trim(),
            sourceProfileId: f.sourceProfileId,
            roleArn: f.roleArn.trim(),
            externalId: f.externalId.trim(),
            sessionName: f.sessionName.trim(),
            region: f.region.trim(),
            ...(duration ? { durationSeconds: Number(duration) } : {}),
            confirmBeforeUse: f.confirmBeforeUse === "true",
            modelRoute: f.modelRoute === "true",
          }
        : {
            label: f.label.trim(),
            // Joining takes the sign-in's portal: the CP refuses any other (sign_in_mismatch).
            startUrl: joining ? "" : f.startUrl.trim(),
            ssoRegion: joining ? "" : f.ssoRegion.trim(),
            accountId: f.accountId.trim(),
            roleName: f.roleName.trim(),
            region: f.region.trim(),
            confirmBeforeUse: f.confirmBeforeUse === "true",
            modelRoute: f.modelRoute === "true",
            // A name joins that sign-in or creates it; "" leaves the one the profile was in. Left
            // out when the choice was not touched, so the CP keeps what it holds.
            ...(!signInTouched ? {} : joining || newSignIn ? { signIn: f.signIn.trim() } : editing?.signIn ? { signIn: "" } : {}),
          };
      const ok = editing
        ? await postJSON(`api/ssm/profiles/${encodeURIComponent(editing.id)}`, "PUT", body, toast)
        : await postJSON("api/ssm/profiles", "POST", body, toast);
      if (!ok) return;
      if (editing && needsLogin(body)) {
        markRelogin(editing.id);
      } else if (editing && !chainedForm && nextSignIn !== String(editing.signIn || "")) {
        // Moved into a login that works now: the mark was about the login it left.
        clearRelogin(editing.id);
      }
      close();
      reload();
    } finally {
      setBusy(false);
    }
  };
  const remove = async (id: string) => {
    // The server refuses to delete a profile that hosts use, so say so up front instead of
    // asking to confirm a delete that cannot happen. This list may be stale (the hosts may
    // have moved on in another tab), so refetch it: otherwise the refusal repeats forever and
    // a profile nothing uses any more can never be deleted from this page.
    const using = (hosts || []).filter((h) => h.profileId === id).map((h) => String(h.alias));
    if (using.length > 0) {
      toast(profileInUse(using), { kind: "error" });
      reload();
      return;
    }
    const dependents = (profiles || []).filter((x) => isChained(x) && x.sourceProfileId === id).map((x) => String(x.label));
    if (dependents.length > 0) {
      toast(profileInUse([], dependents), { kind: "error" });
      return;
    }
    const ok = await askConfirm({
      title: tr("ssm.profile_del_title"),
      body: tr("ssm.profile_del_body"),
      confirmLabel: tr("common.delete_confirm"),
      danger: true,
    });
    if (!ok) return;
    // busy holds every row and the form still while the DELETE is out, so no later edit can be
    // started and then lost. The open form closes through the list effect, once the row is gone.
    setBusy(true);
    try {
      const res = await deleteRow(`api/ssm/profiles/${encodeURIComponent(id)}`, toast);
      // Refused for a host this page has not loaded yet: fetch it, so the list shows why.
      if (res === "in_use") reload();
      if (res !== "ok") return;
      clearRelogin(id);
      reload();
    } finally {
      setBusy(false);
    }
  };

  // What an edit changes outside this page: the sign-in is cached per profile name, so a
  // rename starts signed out, and a new portal under the same name would reuse a token
  // issued by the old one.
  const was = editing ? awsProfileName(String(editing.label || "")) : "";
  const now = awsProfileName(f.label);
  // The sign-in this edit leaves the profile in ("" for its own): moving into, out of or between
  // sign-ins changes which login the profile uses, and a member's own name and portal no longer
  // decide it.
  const signInMoved = !!editing && !chainedForm && !isChained(editing) && String(editing.signIn || "") !== nextSignIn;
  const portalChanged =
    !!editing && !chainedForm && !isChained(editing) && !nextSignIn && authMoved(editing, { startUrl: f.startUrl.trim(), ssoRegion: f.ssoRegion.trim() });
  const kindSelect = (
    <Field label={tr("ssm.f_kind")} hint={tr("ssm.f_kind_hint")}>
      <select className="cinput" value={f.kind || "sso"} onChange={set("kind")}>
        <option value="sso">{tr("ssm.kind_sso")}</option>
        <option value={ASSUME_ROLE}>{tr("ssm.kind_assume_role")}</option>
      </select>
    </Field>
  );
  const chainedFields = (
    <FieldGroup>
      {kindSelect}
      <Field label={tr("ssm.f_label")} req hint={tr("ssm.f_label_hint")}>
        <input {...NO_AUTOFILL} ref={labelRef} className="cinput" placeholder="deploy-role" value={f.label} onChange={set("label")} autoFocus />
      </Field>
      <Field label={tr("ssm.f_source")} req wide hint={tr("ssm.f_source_hint")}>
        <select className="cinput" value={f.sourceProfileId} onChange={set("sourceProfileId")}>
          <option value="">{tr("ssm.select_profile")}</option>
          {sources.map((p) => (
            <option key={p.id} value={p.id}>
              {p.label}
            </option>
          ))}
        </select>
      </Field>
      <Field label={tr("ssm.f_role_arn")} req wide hint={tr("ssm.f_role_arn_hint")}>
        <input {...NO_AUTOFILL} className="cinput" placeholder="arn:aws:iam::123456789012:role/deploy" value={f.roleArn} onChange={set("roleArn")} />
      </Field>
      <Field label={tr("ssm.f_external_id")} hint={tr("ssm.f_optional")}>
        <input {...NO_AUTOFILL} className="cinput" value={f.externalId} onChange={set("externalId")} />
      </Field>
      <Field label={tr("ssm.f_session_name")} hint={tr("ssm.f_optional")}>
        <input {...NO_AUTOFILL} className="cinput" placeholder="agent-fleet" value={f.sessionName} onChange={set("sessionName")} />
      </Field>
      <Field label={tr("ssm.f_duration")} hint={tr("ssm.f_duration_hint")}>
        <input {...NO_AUTOFILL} className="cinput" inputMode="numeric" placeholder="3600" value={f.durationSeconds} onChange={set("durationSeconds")} />
      </Field>
      <Field label={tr("ssm.meta_default_region")} hint={tr("ssm.f_default_region_hint")}>
        <RegionSelect value={f.region} onChange={setVal("region")} emptyLabel={tr("ssm.region_unset")} />
      </Field>
    </FieldGroup>
  );
  const form = (
    <div className={"ssm-frm" + (editing ? " ssm-frm-edit" : "")}>
      <fieldset className="ssm-fieldset" disabled={busy}>
        {chainedForm ? chainedFields : (
        <FieldGroup>
          {kindSelect}
          <Field label={tr("ssm.f_label")} req hint={tr("ssm.f_label_hint")}>
            <input {...NO_AUTOFILL}
              ref={labelRef}
              className="cinput"
              placeholder="my-profile"
              value={f.label}
              onChange={set("label")}
              autoFocus
            />
          </Field>
          <Field label={tr("ssm.f_sign_in")} wide hint={tr("ssm.f_sign_in_hint")}>
            <select
              className="cinput ssm-sign-in-select"
              value={newSignIn ? "new" : joining ? "join:" + f.signIn : "own"}
              onChange={(e) => {
                const v = e.target.value;
                setF((p) =>
                  v === "new"
                    ? { ...p, signInMode: "new", signIn: "", signInTouched: "1" }
                    : v.startsWith("join:")
                      ? { ...p, signInMode: "join", signIn: v.slice(5), signInTouched: "1" }
                      : { ...p, signInMode: "", signIn: "", signInTouched: "1" },
                );
              }}
            >
              <option value="own">{tr("ssm.sign_in_own")}</option>
              {signIns.map((si) => (
                <option key={si.id} value={"join:" + si.name}>
                  {si.name}
                </option>
              ))}
              {/* A profile in a sign-in this page has not loaded yet still shows its own. */}
              {joining && !joined && <option value={"join:" + f.signIn}>{f.signIn}</option>}
              <option value="new">{tr("ssm.sign_in_new")}</option>
            </select>
          </Field>
          {newSignIn && (
            <Field label={tr("ssm.f_sign_in_name")} req hint={tr("ssm.f_sign_in_name_hint")}>
              <input {...NO_AUTOFILL} className="cinput ssm-sign-in-name" placeholder="my-company" value={f.signIn} onChange={set("signIn")} />
            </Field>
          )}
          {joining ? (
            joined && (
              <div className="ssm-meta ssm-sign-in-portal">
                <Meta k={tr("ssm.meta_sso_region")} v={joined.ssoRegion} />
                <Meta k="start URL" v={joined.startUrl} wide />
              </div>
            )
          ) : (
            <>
          <Field label={tr("ssm.meta_sso_region")} req hint={tr("ssm.f_sso_region_hint")}>
            <RegionSelect value={f.ssoRegion} onChange={setVal("ssoRegion")} emptyLabel={tr("ssm.region_select")} />
          </Field>
          <Field
            label="start URL"
            req
            wide
            hint={
              <>
                {tr("ssm.f_starturl_hint_1")}
                <code>https://…awsapps.com/start</code>
                {tr("ssm.f_starturl_hint_2")}
              </>
            }
          >
            <input {...NO_AUTOFILL}
              className="cinput"
              placeholder="https://my-company.awsapps.com/start"
              value={f.startUrl}
              onChange={set("startUrl")}
            />
          </Field>
            </>
          )}
          <Field label={tr("ssm.f_account_id")} hint={tr("ssm.f_optional_login_pick")}>
            <input {...NO_AUTOFILL} className="cinput" placeholder="123456789012" value={f.accountId} onChange={set("accountId")} />
          </Field>
          <Field label={tr("ssm.f_role_name")} hint={tr("ssm.f_optional_login_pick")}>
            <input {...NO_AUTOFILL} className="cinput" placeholder="AdministratorAccess" value={f.roleName} onChange={set("roleName")} />
          </Field>
          <Field label={tr("ssm.meta_default_region")} hint={tr("ssm.f_default_region_hint")}>
            <RegionSelect value={f.region} onChange={setVal("region")} emptyLabel={tr("ssm.region_unset")} />
          </Field>
        </FieldGroup>
        )}
        <label className="ssm-confirm-use">
          <input
            type="checkbox"
            checked={f.confirmBeforeUse === "true"}
            onChange={(e) => setF((p) => ({ ...p, confirmBeforeUse: e.target.checked ? "true" : "" }))}
          />
          <span>
            <b>{tr("ssm.f_confirm_use")}</b>
            <span className="field-help">{tr("ssm.f_confirm_use_hint")}</span>
          </span>
        </label>
        <label className="ssm-confirm-use">
          <input
            type="checkbox"
            checked={f.modelRoute === "true"}
            onChange={(e) => setF((p) => ({ ...p, modelRoute: e.target.checked ? "true" : "" }))}
          />
          <span>
            <b>{tr("ssm.f_model_route")}</b>
            <span className="field-help">{tr("ssm.f_model_route_hint")}</span>
          </span>
        </label>
      </fieldset>
      {editing && (
        <div className="field-help ssm-edit-notes">
          {signInMoved ? (
            <p className="ssm-edit-warn ssm-edit-signin-warn">
              {nextSignIn ? tr("ssm.edit_signin_join_warn", { signIn: nextSignIn }) : tr("ssm.edit_signin_leave_warn", { from: String(editing.signIn) })}
            </p>
          ) : !nextSignIn && was !== now ? (
            <p className="ssm-edit-warn">{tr("ssm.edit_rename_warn", { from: was, to: now })}</p>
          ) : (
            portalChanged && <p className="ssm-edit-warn">{tr("ssm.edit_portal_warn")}</p>
          )}
          <p>
            {tr("ssm.edit_profile_note_1")}
            <code>~/.aws/config</code>
            {tr("ssm.edit_profile_note_2")}
          </p>
        </div>
      )}
      <div className="ssm-frm-foot">
        <button className="primary" disabled={busy || !valid} onClick={save}>
          {editing ? tr("common.save") : tr("ssm.add_profile")}
        </button>
        <button className="ghost" disabled={busy} onClick={close}>
          {tr("common.cancel")}
        </button>
        <span className="req-note">
          <b>*</b> {tr("ssm.req_note")}
        </span>
      </div>
    </div>
  );

  // Profiles of a shared sign-in are listed under its header (ADR 0125 decision 6); the rest,
  // chains included, as rows of their own. A sign-in the list of sign-ins does not name (an
  // older or failed answer) still groups its members, with nothing to edit.
  const ungrouped = (profiles || []).filter((p) => isChained(p) || !p.signIn);
  // Ungrouped SSO profiles can be ticked to share one sign-in. Ticks of rows that have since
  // left the list (grouped elsewhere, deleted) are dropped when read.
  const groupables = ungrouped.filter(groupable);
  const shareable = groupables.length >= 2;
  const chosen = groupables.filter((p) => picked.has(p.id)).map(toCandidate);
  const chosenPortalOk = samePortal(chosen);
  const togglePick = (id: string, on: boolean) =>
    setPicked((s) => {
      const n = new Set(s);
      if (on) n.add(id);
      else n.delete(id);
      return n;
    });
  const groups: { si: SsmSignIn; members: SsmProfile[] }[] = signIns.map((si) => ({
    si,
    members: (profiles || []).filter((p) => !isChained(p) && p.signIn === si.name),
  }));
  for (const p of profiles || []) {
    if (isChained(p) || !p.signIn || groups.some((g) => g.si.name === p.signIn)) continue;
    groups.push({
      si: { id: "", name: String(p.signIn), startUrl: String(p.startUrl || ""), ssoRegion: String(p.ssoRegion || ""), createdAt: "", profiles: [] },
      members: (profiles || []).filter((x) => !isChained(x) && x.signIn === p.signIn),
    });
  }

  // The header's own form: the sign-in's name and portal (PUT /api/ssm/sign-ins/{id}).
  const startEditSignIn = (si: SsmSignIn) => {
    setOpen(false);
    setEditing(null);
    setSf({ name: si.name, startUrl: si.startUrl, ssoRegion: si.ssoRegion });
    setEditingSignIn(si);
  };
  const sfValid = SIGN_IN_NAME_RE.test(sf.name.trim()) && /^https:\/\//.test(sf.startUrl.trim()) && !!sf.ssoRegion.trim();
  const saveSignIn = async () => {
    const si = editingSignIn;
    if (!si || !sfValid) return;
    const next: SsmSignInWrite = { name: sf.name.trim(), startUrl: sf.startUrl.trim(), ssoRegion: sf.ssoRegion.trim() };
    const renamed = next.name !== si.name;
    const moved = next.startUrl !== si.startUrl || next.ssoRegion !== si.ssoRegion;
    const members = (profiles || []).filter((p) => !isChained(p) && p.signIn === si.name);
    // Both sign every member out (a rename moves the login to a new key, a new portal makes the
    // old token unusable), so the member says yes to that first.
    if (renamed || moved) {
      const ok = await askConfirm({
        title: tr("ssm.sign_in_save_title", { signIn: si.name }),
        body: (
          <>
            {renamed && <p>{tr("ssm.sign_in_rename_warn", { from: si.name, to: next.name })}</p>}
            {moved && <p>{tr("ssm.sign_in_portal_warn")}</p>}
            <p>{tr("ssm.sign_in_members_out", { profiles: members.map((m) => String(m.label)).join(", ") || "-" })}</p>
          </>
        ),
        confirmLabel: tr("common.save"),
      });
      if (!ok) return;
    }
    setBusy(true);
    try {
      const ok = await postJSON(`api/ssm/sign-ins/${encodeURIComponent(si.id)}`, "PUT", next, toast);
      if (!ok) return;
      if (renamed || moved) markRelogin(...members.map((m) => m.id));
      setEditingSignIn(null);
      reload();
    } finally {
      setBusy(false);
    }
  };
  const signInForm = (
    <div className="ssm-frm ssm-frm-edit ssm-signin-form">
      <fieldset className="ssm-fieldset" disabled={busy}>
        <FieldGroup>
          <Field label={tr("ssm.f_sign_in_name")} req hint={tr("ssm.f_sign_in_name_hint")}>
            <input {...NO_AUTOFILL} className="cinput ssm-signin-name" value={sf.name} onChange={(e) => setSf((x) => ({ ...x, name: e.target.value }))} autoFocus />
          </Field>
          <Field label={tr("ssm.meta_sso_region")} req hint={tr("ssm.f_sso_region_hint")}>
            <RegionSelect value={sf.ssoRegion} onChange={(v) => setSf((x) => ({ ...x, ssoRegion: v }))} emptyLabel={tr("ssm.region_select")} />
          </Field>
          <Field label="start URL" req wide>
            <input {...NO_AUTOFILL}
              className="cinput ssm-signin-url"
              placeholder="https://my-company.awsapps.com/start"
              value={sf.startUrl}
              onChange={(e) => setSf((x) => ({ ...x, startUrl: e.target.value }))}
            />
          </Field>
        </FieldGroup>
      </fieldset>
      <div className="ssm-frm-foot">
        <button className="primary ssm-signin-save" disabled={busy || !sfValid} onClick={saveSignIn}>
          {tr("common.save")}
        </button>
        <button className="ghost" disabled={busy} onClick={() => setEditingSignIn(null)}>
          {tr("common.cancel")}
        </button>
      </div>
    </div>
  );

  // A sign-in's header: its name, portal and one login state, Log in and Log out, and the edit
  // of its name and portal. The login runs as a member the workspace can log in with; the Agent
  // logs in the sign-in's one sso-session, for every member.
  const renderSignIn = (si: SsmSignIn, members: SsmProfile[]) => {
    // Every member the workspace could log in through. The first is tried; one the member's own
    // ~/.aws holds back is refused by the Agent (not_exported), and the next is tried instead.
    const candidates = members.filter((m) => m.name && !m.nameCollides && m.accountId && m.roleName);
    const loginMember = candidates[0];
    const asLogin = (m: SsmProfile) => ({ id: String(m.id), name: String(m.name), label: si.name, accountId: String(m.accountId), roleName: String(m.roleName) });
    const again = members.some((m) => relogin.has(m.id));
    const st = signInStates[si.name];
    return (
      <li key={"sign-in:" + si.name} className="ssm-item ssm-signin">
        <div className="ssm-item-head ssm-signin-head">
          <span className="ssm-alias">{si.name}</span>
          <span className="ssm-signin-tag">{tr("ssm.sign_in_tag", { n: members.length })}</span>
          {again ? (
            <span className="ssm-login-state ssm-login-state--relogin" title={tr("ssm.state_relogin_title")}>
              {tr("ssm.state_relogin")}
            </span>
          ) : (
            STATE_KEYS[st] && (
              <span className={"ssm-login-state ssm-login-state--" + st} title={tr(STATE_KEYS[st].title)}>
                {tr(STATE_KEYS[st].label)}
              </span>
            )
          )}
          <button
            className="ghost ssm-row-action ssm-login ssm-signin-login"
            title={loginMember ? tr("ssm.sign_in_login_title", { signIn: si.name }) : tr("ssm.login_off_incomplete")}
            disabled={busy || !loginMember}
            onClick={() =>
              loginMember &&
              setLoginFor({ ...asLogin(loginMember), ids: members.map((m) => String(m.id)), signIn: si.name, next: candidates.slice(1).map(asLogin) })
            }
          >
            {tr("ssm.login")}
          </button>
          {loginMember && !again && (st === "signed_in" || st === "renew") && (
            <button
              className="ghost ssm-row-action ssm-logout ssm-signin-logout"
              title={tr("awslogin.logout_title")}
              disabled={busy || loggingOut[loginMember.name] === true}
              onClick={() => void logout(loginMember, candidates.slice(1).map((m) => String(m.name))).then((done) => done && loadStates())}
            >
              {tr("awslogin.logout")}
            </button>
          )}
          <button
            className="ghost ssm-row-action ssm-edit ssm-signin-edit"
            title={tr("ssm.sign_in_edit_title")}
            disabled={busy || !si.id || editingSignIn?.id === si.id}
            onClick={() => startEditSignIn(si)}
          >
            {tr("ssm.edit")}
          </button>
        </div>
        {editingSignIn?.id === si.id ? (
          signInForm
        ) : (
          <div className="ssm-meta">
            <Meta k={tr("ssm.meta_sso_region")} v={si.ssoRegion} />
            <Meta k="start URL" v={si.startUrl} wide />
          </div>
        )}
        {members.length > 0 ? (
          <ul className="ssm-list ssm-signin-members">{members.map((m) => renderRow(m, true))}</ul>
        ) : (
          <p className="muted">{tr("ssm.sign_in_empty")}</p>
        )}
      </li>
    );
  };

  // One profile's row. A member of a shared sign-in (grouped) has no login of its own: its
  // header logs in, out and shows the state once for every member, and holds the portal.
  const renderRow = (p: SsmProfile, grouped: boolean) => (
    <li key={p.id} className={"ssm-item" + (grouped ? " ssm-member" : "")}>
      <div className="ssm-item-head">
        {!grouped && shareable && groupable(p) && (
          <input
            type="checkbox"
            className="ssm-share-pick"
            aria-label={tr("ssm.share_pick", { label: String(p.label) })}
            checked={picked.has(p.id)}
            disabled={busy}
            onChange={(e) => togglePick(p.id, e.target.checked)}
          />
        )}
        <span className="ssm-alias">{p.label}</span>
        {grouped ? null : relogin.has(p.id) ? (
          <span className="ssm-login-state ssm-login-state--relogin" title={tr("ssm.state_relogin_title")}>
            {tr("ssm.state_relogin")}
          </span>
        ) : (
          p.name &&
          STATE_KEYS[states[p.name]] && (
          <span
            className={"ssm-login-state ssm-login-state--" + states[p.name]}
            title={tr(STATE_KEYS[states[p.name]].title)}
          >
            {tr(STATE_KEYS[states[p.name]].label)}
          </span>
          )
        )}
        {!grouped && (
          <button
            className="ghost ssm-row-action ssm-login"
            title={loginOff(p) || tr("ssm.login_title")}
            disabled={busy || loginOff(p) !== null}
            onClick={() => {
              const t0 = loginTarget(p);
              setLoginFor({ id: t0.id, name: t0.name, label: t0.label, accountId: t0.accountId, roleName: t0.roleName });
            }}
          >
            {tr("ssm.login")}
          </button>
        )}
        {/* A chain has no login of its own: its button ends the source's (after a confirmation that
            names the source and the chains following it), so it needs a source to end. */}
        {!grouped && p.name && !relogin.has(loginTarget(p).id) && !(isChained(p) && isChained(loginTarget(p))) && (states[p.name] === "signed_in" || states[p.name] === "renew") && (
          <button
            className="ghost ssm-row-action ssm-logout"
            title={tr("awslogin.logout_title")}
            disabled={busy || loggingOut[p.name] === true}
            onClick={() => void logout(p).then((done) => done && loadStates())}
          >
            {tr("awslogin.logout")}
          </button>
        )}
        <button
          className="ghost ssm-row-action ssm-edit"
          title={tr("ssm.edit_profile_title")}
          disabled={busy || editing?.id === p.id}
          onClick={() => startEdit(p)}
        >
          {tr("ssm.edit")}
        </button>
        <button className="ghost danger ssm-row-action ssm-row-action--danger ssm-del" title={tr("common.delete")} disabled={busy} onClick={() => remove(p.id)}>
          {tr("common.delete")}
        </button>
      </div>
      {editing?.id === p.id ? (
        form
      ) : (
        isChained(p) ? (
          <div className="ssm-meta">
            <Meta k={tr("ssm.meta_account")} v={p.accountId} />
            <Meta k={tr("ssm.meta_source")} v={(profiles || []).find((x) => x.id === p.sourceProfileId)?.label || tr("ssm.source_missing")} />
            <Meta k={tr("ssm.meta_default_region")} v={p.region} />
            <Meta k={tr("ssm.f_role_arn")} v={p.roleArn} wide />
            {p.externalId && <Meta k={tr("ssm.f_external_id")} v={p.externalId} />}
            {p.sessionName && <Meta k={tr("ssm.f_session_name")} v={p.sessionName} />}
            {p.durationSeconds ? <Meta k={tr("ssm.f_duration")} v={String(p.durationSeconds)} /> : null}
            {p.confirmBeforeUse === true && <Meta k={tr("ssm.meta_confirm_use")} v={tr("ssm.meta_confirm_use_on")} />}
            {p.modelRoute === true && <Meta k={tr("ssm.meta_model_route")} v={tr("ssm.meta_model_route_on")} />}
          </div>
        ) : (
        <div className="ssm-meta">
          <Meta k={tr("ssm.meta_account")} v={p.accountId} />
          <Meta k={tr("ssm.meta_role")} v={p.roleName} />
          <Meta k={tr("ssm.meta_default_region")} v={p.region} />
          {/* A member's portal is the sign-in's, shown once on its header. */}
          {!grouped && <Meta k={tr("ssm.meta_sso_region")} v={p.ssoRegion} />}
          {!grouped && <Meta k="start URL" v={p.startUrl} wide />}
          {p.confirmBeforeUse === true && <Meta k={tr("ssm.meta_confirm_use")} v={tr("ssm.meta_confirm_use_on")} />}
          {p.modelRoute === true && <Meta k={tr("ssm.meta_model_route")} v={tr("ssm.meta_model_route_on")} />}
        </div>
        )
      )}
    </li>
  );

  return (
    <section className="ds-group" data-settings-item="ssm.profiles">
      <div className="ds-title">{tr("ssm.profile_cat")}</div>
      <div className="field-help">
        {tr("ssm.profile_help_1")}
        <code>~/.aws</code>
        {tr("ssm.profile_help_2")}
      </div>
      {loadErr && <p className="ssm-load-err">{tr(profiles === null ? "ssm.load_failed" : "ssm.refresh_failed", { msg: loadErr })}</p>}
      {profiles === null ? (
        !loadErr && <p className="muted pad">{tr("common.loading")}</p>
      ) : profiles.length === 0 ? (
        <p className="muted">{tr("ssm.profile_empty")}</p>
      ) : (
        <ul className="ssm-list">
          {ungrouped.map((p) => renderRow(p, false))}
          {groups.map(({ si, members }) => renderSignIn(si, members))}
        </ul>
      )}
      {chosen.length > 0 && (
        <div className="flow ssm-share-bar">
          <span className="muted">{tr("ssm.share_bar", { n: chosen.length })}</span>
          <button
            className="ghost ssm-share-open"
            disabled={busy || chosen.length < 2 || !chosenPortalOk}
            title={chosen.length < 2 ? tr("ssm.share_need_two") : !chosenPortalOk ? tr("ssm.share_mixed") : undefined}
            onClick={() => {
              // A login made in another tab since this page loaded counts for the proposal.
              loadStates();
              setShareGroup(chosen);
            }}
          >
            {tr("ssm.share_open")}
          </button>
          {chosen.length >= 2 && !chosenPortalOk && <span className="field-help">{tr("ssm.share_mixed")}</span>}
        </div>
      )}
      {open
        ? form
        : !editing && (
            <div className="flow">
              <button className="ghost ssm-add-toggle" onClick={startAdd}>
                <Icon name="add" /> {tr("ssm.add_profile")}
              </button>
              <button className="ghost ssm-import-toggle" onClick={() => setImportOpen(true)}>
                <Icon name="cloud-upload" /> {tr("ssm.imp_open")}
              </button>
              <button className="ghost ssm-export-toggle" onClick={() => setExportOpen(true)}>
                <Icon name="download" /> {tr("ssm.exp_open")}
              </button>
            </div>
          )}
      {shareGroup && (
        <ShareSignIn
          members={shareGroup}
          others={(profiles || []).filter((p) => groupable(p) && !shareGroup.some((g) => g.id === p.id)).map(toCandidate)}
          signIns={signIns}
          live={(n) => live(states[n])}
          signInLive={(n) => live(signInStates[n])}
          onChanged={(joined, keeps) => {
            // A group that took over no working login starts signed out: say so on its header.
            (keeps ? clearRelogin : markRelogin)(...joined);
            setPicked((s) => new Set([...s].filter((id) => !joined.includes(id))));
            reload();
            loadStates();
          }}
          onClose={() => setShareGroup(null)}
        />
      )}
      {importOpen && <AwsConfigImport onClose={() => setImportOpen(false)} onImported={reload} />}
      {exportOpen && <AwsConfigExport onClose={() => setExportOpen(false)} />}
      {loginFor && (
        <ProfileLoginModal
          key={loginFor.name}
          profile={loginFor}
          startNow={loginFor.startNow}
          onRefused={(code) => {
            if (code !== "not_exported" || !loginFor.signIn || !loginFor.next?.length) return;
            // The next member starts at once only while the Agent still lists it in the sign-in the
            // member pressed Log in for; one moved to another sign-in meanwhile would log that in.
            const cur = loginFor;
            void getLoginStates()
              .then((d) => {
                const ok = isOk(d) ? d : null;
                const inSignIn = (n: string) =>
                  (Array.isArray(ok?.profiles) ? ok.profiles : []).some((x) => x?.name === n && !x?.source && x?.signIn === cur.signIn);
                const left = (cur.next || []).filter((x) => inSignIn(x.name));
                const [nx, ...rest] = left;
                if (nx) setLoginFor((now) => (now === cur ? { ...nx, ids: cur.ids, signIn: cur.signIn, next: rest, startNow: true } : now));
              })
              .catch(() => {});
          }}
          onClose={() => {
            setLoginFor(null);
            loadStates();
          }}
          onLoggedIn={() => clearRelogin(loginFor.id, ...(loginFor.ids || []))}
        />
      )}
    </section>
  );
}
