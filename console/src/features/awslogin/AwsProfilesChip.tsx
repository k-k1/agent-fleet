// AwsProfilesChip — the WS bar's AWS badge (#1477): how many Settings profiles are signed in,
// and a popover listing each one's login. It answers "which profile is in effect" by saying
// there is none: af-aws-exec takes --profile on every run and each profile has its own SSO
// session, so every signed-in profile is usable at once. A badge that singled one out would
// be the misunderstanding the members asked about.
//
// No interval poll: the bar is always on screen. It asks when the workspace comes up, when the
// popover opens, and once when a known end passes; the expiry notification and the login
// modal refresh the same store (AwsLoginHost, ProfileLoginModal).
import { useEffect, useMemo, useRef, useState } from "react";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { useSettingsUI } from "../settings/store.ts";
import { fmtDateTime, TIME_HM } from "../../lib/intl.ts";
import { useDismiss } from "../../lib/useDismiss.ts";
import { useT, type MsgKey } from "../../lib/i18n/index.ts";
import { Button } from "../../ui/Button.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { useAwsLoginStore, type AwsProfileState } from "./store.ts";
import { useProfileLogout } from "./useProfileLogout.tsx";

const STATE_KEYS: Record<string, { label: MsgKey; title: MsgKey }> = {
  signed_in: { label: "ssm.state_signed_in", title: "ssm.state_signed_in_title" },
  renew: { label: "ssm.state_renew", title: "ssm.state_renew_title" },
  none: { label: "ssm.state_none", title: "ssm.state_none_title" },
  source_unavailable: { label: "wsbar.aws.state_no_source", title: "wsbar.aws.state_no_source_title" },
};
const STATE_ORDER: Record<string, number> = { signed_in: 0, renew: 1 };

// "renew" counts: the CLI renews it on the next use while the portal session lasts, and the
// Agent cannot tell from the cache whether it still does.
export const isActive = (p: AwsProfileState) => p.state === "signed_in" || p.state === "renew";

// What the badge counts is logins: a role-chaining profile has none of its own and follows its
// source's, so it adds nothing to either side of "n/m" — the source row already counts that
// login once, however many chains hang off it. A chain whose source is unavailable is not a
// missing login either (signing in cannot fix it); its row says so.
export const ownsLogin = (p: AwsProfileState) => !p.source;

export function sortProfiles(list: AwsProfileState[]): AwsProfileState[] {
  return [...list].sort(
    (a, b) =>
      (STATE_ORDER[a.state] ?? 2) - (STATE_ORDER[b.state] ?? 2) ||
      (a.label || a.name).localeCompare(b.label || b.name),
  );
}

// IAM Identity Center issuer hosts (…/ssoins-…): an OIDC issuer, not a portal page. Exact names,
// as the Agent's allowedDeviceHosts has them: a company's own vanity domain may well start with
// "identitycenter." and is a real portal. Compared without a trailing root dot, which URL keeps.
const ISSUER_HOSTS = new Set(["identitycenter.amazonaws.com", "identitycenter.amazonaws.com.cn"]);

// The access portal's console shortcut for an SSO profile's account and permission set, or ""
// when there is none to build: a chain's role is not a permission set, an issuer URL is not a
// portal page, and only an https:// portal is ever linked, whatever the Agent sends. Vanity
// domains are not narrowed to AWS's own: the same start URL already decides which hosts the
// device-code login accepts, and the link's title names the host it opens. The link opens the
// browser's own portal session, not the workspace's CLI login, so the row's state does not gate it.
export function consoleShortcut(p: AwsProfileState): string {
  if (p.source || !p.accountId || !p.roleName || !p.startUrl) return "";
  let u: URL;
  try {
    u = new URL(p.startUrl);
  } catch {
    return "";
  }
  if (u.protocol !== "https:" || u.username || u.password || ISSUER_HOSTS.has(u.hostname.replace(/\.$/, ""))) return "";
  const base = u.origin + u.pathname.replace(/\/+$/, "");
  const q = new URLSearchParams({ account_id: p.accountId, role_name: p.roleName });
  return `${base}/#/console?${q}`;
}

// The longest a one-shot refresh waits; setTimeout overflows past ~24.8 days anyway.
const MAX_WAIT_MS = 24 * 3600_000;

// `hidden` / `passive`: as GcpProfilesChip — folded away by the WS bar / a display copy that
// leaves the asks and the expiry timer to the bar's own instance.
export function AwsProfilesChip({ hidden = false, passive = false }: { hidden?: boolean; passive?: boolean } = {}) {
  const tr = useT();
  const running = useWorkspaceStore((s) => s.state) === "running";
  const profiles = useAwsLoginStore((s) => s.profiles);
  const refresh = useAwsLoginStore((s) => s.refreshExpiry);
  const showProfile = useAwsLoginStore((s) => s.showProfile);
  const logout = useProfileLogout();
  const loggingOut = useAwsLoginStore((s) => s.loggingOut);
  const openSettings = useSettingsUI((s) => s.openSettings);
  const [open, setOpen] = useState(false);
  const ref = useRef<HTMLDivElement>(null);
  const shown = running && !!profiles && profiles.length > 0;
  // A popover that vanished with the chip must not keep its dismiss layer: that layer would
  // swallow the next press anywhere on the page.
  useDismiss(ref, open && shown && !hidden, () => setOpen(false));
  useEffect(() => {
    if (!shown || hidden) setOpen(false);
  }, [shown, hidden]);

  // The App-level ask may have run while the workspace was still stopped, which leaves the
  // list empty until something else asks.
  useEffect(() => {
    if (running && !passive) void refresh();
  }, [running, passive, refresh]);

  // A login with a known end turns "not signed in" at that end and nothing notifies then.
  // Picked once per answer, not per render: a render between the end and the refresh would
  // otherwise drop that end from the pick and cancel the refresh. An end already past when
  // the answer came is left out, or the refresh would fire again on every answer.
  const nextEnd = useMemo(() => {
    const now = Date.now();
    return (profiles || [])
      .map((p) => Date.parse(p.expiresAt))
      .filter((t) => Number.isFinite(t) && t > now)
      .reduce((m, t) => Math.min(m, t), Infinity);
  }, [profiles]);
  useEffect(() => {
    if (!running || passive || !Number.isFinite(nextEnd)) return;
    const t = window.setTimeout(() => void refresh(), Math.min(nextEnd - Date.now() + 2000, MAX_WAIT_MS));
    return () => clearTimeout(t);
  }, [running, passive, nextEnd, refresh]);

  if (!shown || !profiles) return null;

  const counted = profiles.filter(ownsLogin);
  const active = counted.filter(isActive);
  const expiring = profiles.some((p) => p.expiring);
  const tone = expiring ? " ws-aws-btn--warn" : active.length === 0 ? " muted ws-aws-btn--muted" : " ws-aws-btn--ok";
  // One signed-in profile is named, since "which one" is the question; more get a count.
  const label = active.length === 1 ? active[0].label || active[0].name : `${active.length}/${counted.length}`;
  const title = expiring
    ? tr("wsbar.aws.chip_expiring")
    : tr("wsbar.aws.chip_title", { active: active.length, total: counted.length });

  return (
    <div className="ws-usage-wrap ws-aws" ref={ref}>
      <Button
        className={"kind-tag ws-usage-btn ws-aws-btn" + tone}
        title={title}
        aria-label={title}
        aria-expanded={open}
        onClick={() => {
          if (!open) void refresh();
          setOpen((o) => !o);
        }}
      >
        <Icon name="brand:aws" />
        <span className="ws-aws-label">{label}</span>
        <Icon name="chevron-down" />
      </Button>
      {open && (
        <div className="ws-usage-pop ws-aws-pop">
          <div className="wu-title">{tr("wsbar.aws.title")}</div>
          <ul className="ws-aws-list">
            {sortProfiles(profiles).map((p) => {
              const st = STATE_KEYS[p.state];
              // A chain's sign-in is its source's: the button and the modal are the source's.
              const src = p.source ? profiles.find((x) => x.name === p.source && ownsLogin(x)) : undefined;
              const loginTarget = src ?? p;
              const end = p.expiresAt && Date.parse(p.expiresAt) > Date.now() ? p.expiresAt : "";
              const consoleURL = consoleShortcut(p);
              return (
                <li key={p.name} className="ws-aws-row">
                  <div className="ws-aws-head">
                    <span className="ws-aws-name" title={p.name}>
                      {p.label || p.name}
                    </span>
                    {st && (
                      <span className={"ws-aws-state ws-aws-state--" + p.state} title={tr(st.title)}>
                        {tr(st.label)}
                      </span>
                    )}
                  </div>
                  <div className="ws-aws-meta muted">
                    {[p.label && p.label !== p.name ? p.name : "", p.accountId, p.roleName].filter(Boolean).join(" · ")}
                  </div>
                  {p.source && (
                    <div className="ws-aws-meta muted ws-aws-follows">
                      {tr("wsbar.aws.follows", { source: src ? src.label || src.name : p.source })}
                    </div>
                  )}
                  {(end || (p.state !== "signed_in" && p.state !== "source_unavailable") || isActive(p)) && (
                    <div className="ws-aws-foot">
                      <span className="ws-aws-foot-info">
                        {end && (
                          <span className={p.expiring ? "ws-aws-foot--warn" : "muted"}>
                            {tr("wsbar.aws.ends", { time: fmtDateTime(end, TIME_HM) })}
                          </span>
                        )}
                        {consoleURL && (
                          <a
                            className="ws-aws-console"
                            href={consoleURL}
                            target="_blank"
                            rel="noopener noreferrer"
                            title={tr("wsbar.aws.open_console_title", { host: new URL(consoleURL).host })}
                            onClick={() => setOpen(false)}
                          >
                            {tr("wsbar.aws.open_console")}
                          </a>
                        )}
                      </span>
                      <span className="ws-aws-actions">
                        {((p.state !== "signed_in" && p.state !== "source_unavailable") || p.expiring) && (
                          <Button
                            variant="ghost"
                            className="ws-aws-login"
                            onClick={() => {
                              setOpen(false);
                              showProfile(loginTarget);
                            }}
                          >
                            {tr("wsbar.aws.login")}
                          </Button>
                        )}
                        {isActive(p) && (ownsLogin(p) || !!src) && (
                          <Button
                            variant="ghost"
                            className="ws-aws-logout"
                            title={tr("awslogin.logout_title")}
                            disabled={loggingOut[p.name] === true}
                            onClick={() => {
                              // The confirm dialog sits outside the popover, whose dismiss
                              // layer would close it on the first press there.
                              setOpen(false);
                              void logout(p);
                            }}
                          >
                            {tr("awslogin.logout")}
                          </Button>
                        )}
                      </span>
                    </div>
                  )}
                </li>
              );
            })}
          </ul>
          <div className="wu-note muted">
            {tr("wsbar.aws.no_default")} <code className="ws-aws-cmd">af-aws-exec --profile {tr("wsbar.aws.cmd_name")}</code>
          </div>
          <Button
            className="wu-manage"
            onClick={() => {
              setOpen(false);
              openSettings("awsprofiles");
            }}
          >
            <Icon name="settings-gear" /> {tr("wsbar.aws.settings")}
          </Button>
        </div>
      )}
    </div>
  );
}
