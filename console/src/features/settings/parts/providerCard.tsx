import { createContext, useContext, useState } from "react";
import type { ReactNode } from "react";
import { Icon } from "../../../ui/Icon.tsx";
import { useT } from "../../../lib/i18n/index.ts";
import { useConfirm } from "../../../ui/ConfirmProvider.tsx";
import { AGENTS } from "../../../agents/registry.ts";
import { BRAND_PREFIX, brandClass } from "../../../lib/brandicons.ts";
import { kindColorClasses } from "../../../lib/sessionkind.ts";

// Shared building blocks for the settings connection cards, used by both the
// agents tab (Claude / Codex / opencode) and the Git tab (GitHub / Bitbucket).
// Presentation only — the per-provider auth logic lives in each tab.

// Colored 2-char badge per provider, matching the session kind badge colors so a
// provider reads the same color wherever it appears. Agent abbreviations come from
// the registry (single source — `short`); the git/ops providers below aren't agents.
export const BADGE_SHORT: Record<string, string> = {
  ...Object.fromEntries(Object.values(AGENTS).map((a) => [a.id, a.short])),
  github: "gh",
  bitbucket: "bb",
  pagerduty: "pd",
  discord: "dc",
  slack: "sl",
  teams: "te",
  grafana: "gf",
  jira: "ji",
  cloudwatch: "cw",
  aws: "aw",
  zabbix: "zb",
  svn: "sv",
  internal: "ig",
  // Model credentials cards with no brand of their own (ADR 0138 D16).
  "provider-keys": "ky",
  "af-engine": "en",
};

// …except where the provider has a mark of its own, which is most of them (lib/brandicons).
// A 26px badge is the roomiest place the Console draws an icon and there is one per card, so
// the logo identifies the connection faster than two letters ever did.
//
// Two sources, because the id means different things on the two sides. An agent's icon is read
// from the registry, so a card cannot disagree with what the same agent shows in the rail;
// note `agy`, whose mark is "antigravity". A service's vendored file is named after the card's
// own id, so the id IS the key and no table is needed.
//
// What stays a monogram: `svn` (the Subversion mark is unreadable at this size — see
// lib/brandicons) and `internal` (internal repositories are not a brand).
const AGENT_BADGE: Record<string, string> = Object.fromEntries(
  Object.values(AGENTS)
    .filter((a) => a.icon.startsWith(BRAND_PREFIX))
    .map((a) => [a.id, a.icon]),
);
const badgeBrand = (id: string): string | null =>
  AGENT_BADGE[id] ?? (brandClass(id) ? BRAND_PREFIX + id : null);

// CopyCode renders a one-time auth code that copies to the clipboard on click. The
// code stays visible (so it can be read), but clicking saves the manual select —
// used for the Codex / GitHub device-flow codes.
export function CopyCode({ children }: { children: ReactNode }) {
  const tr = useT();
  const [copied, setCopied] = useState(false);
  const copy = async () => {
    try {
      await navigator.clipboard.writeText(String(children));
      setCopied(true);
      setTimeout(() => setCopied(false), 1400);
    } catch {
      /* clipboard blocked — the code stays selectable as a fallback */
    }
  };
  return (
    <button type="button" className="oauth-code" title={tr("provider.click_to_copy")} onClick={copy}>
      {children}
      <Icon name={copied ? "check" : "copy"} className="oauth-copy-ic" />
    </button>
  );
}

// DisconnectButton: the per-provider disconnect action shown when a connection is live.
// Confirms first (styled useConfirm — the same dialog SSM/token deletes use), so every
// destructive action in the settings modal asks before it acts.
export function DisconnectButton({ onClick, disabled }: { onClick: () => void; disabled?: boolean }) {
  const tr = useT();
  const askConfirm = useConfirm();
  const handle = async () => {
    const ok = await askConfirm({
      title: tr("provider.disconnect_confirm_title"),
      body: tr("provider.disconnect_confirm_body"),
      confirmLabel: tr("provider.disconnect"),
      danger: true,
    });
    if (ok) onClick();
  };
  return (
    <button
      className="ghost danger conn-disconnect"
      title={tr("provider.disconnect")}
      disabled={disabled}
      onClick={handle}
    >
      {tr("provider.disconnect")}
    </button>
  );
}

// ReauthButton: the per-provider re-authenticate action, shown NEXT TO disconnect while a
// connection is live. Signing in again had no UI at all: the card offers only disconnect and
// connect, so a token that expired server-side (the local credentials still look valid, so
// the card still reads as connected) forced the user to guess that disconnect-then-connect
// was the fix.
//
// Every kind signs in again over its current login, which stays in use until the new sign-in
// completes (the Agent stages it, or the CLI writes only on success), so backing out changes
// nothing. It still asks before acting, the way disconnect does, but is not framed as
// destructive.
export function ReauthButton({ onClick, disabled }: { onClick: () => void; disabled?: boolean }) {
  const tr = useT();
  const askConfirm = useConfirm();
  const handle = async () => {
    const ok = await askConfirm({
      title: tr("provider.reauth_confirm_title"),
      body: tr("provider.reauth_confirm_body"),
      confirmLabel: tr("provider.reauth"),
      danger: false, // the default is danger; this is a recovery action, so use a normal button
    });
    if (ok) onClick();
  };
  return (
    <button className="ghost conn-reauth" title={tr("provider.reauth_title")} disabled={disabled} onClick={handle}>
      {tr("provider.reauth")}
    </button>
  );
}

// ProviderCard is the shared shell: a colored badge + name + status pill, then the
// provider's own description / connect / flow UI (and, for agents, a settings group)
// as children. Replaces the old flat .conn-row so every provider reads the same way.
// True while the connection snapshot has not arrived yet: cards draw at once and show a
// "checking…" chip instead of a connected / not-connected verdict they do not have.
export type ConnPhase = "ok" | "checking" | "failed";
export const ConnChecking = createContext<ConnPhase>("ok");

// CardNote is a line Model credentials adds under a card's head: its "Usable by" (ADR 0138 D6).
// A context rather than a prop, so every card gets it without each one passing it along.
export const CardNote = createContext<ReactNode>(null);

export function ProviderCard({
  id,
  name,
  status,
  children,
  "data-settings-item": item,
}: {
  id: string;
  name: string;
  status: ReactNode;
  children?: ReactNode;
  /** The card's entry in the settings list (../items). */
  "data-settings-item"?: string;
}) {
  const icon = id === "forge" ? "server" : badgeBrand(id);
  const phase = useContext(ConnChecking);
  const note = useContext(CardNote);
  const tr = useT();
  return (
    <div className="p-card" data-settings-target={id} data-settings-item={item}>
      <div className="p-head">
        <span className={"p-badge pb-" + id + " " + kindColorClasses(id, "p-badge")}>
          {icon ? <Icon name={icon} /> : BADGE_SHORT[id]}
        </span>
        <span className="p-name">{name}</span>
        {phase === "ok" ? status : <StatusPill>{tr(phase === "failed" ? "conn.check_failed" : "conn.checking")}</StatusPill>}
      </div>
      {note && <p className="ps-note p-card-note cred-usable">{note}</p>}
      {children}
    </div>
  );
}

// Status pill: connected (green + dot + label) or a muted state (disconnected, or a count).
export function StatusPill({ on, children }: { on?: boolean; children: ReactNode }) {
  return (
    <span className={"p-status" + (on ? " p-status--on" : "")}>
      {on && <span className="p-dot" />}
      {children}
    </span>
  );
}

// Unified hint block (left-bordered, "i" marker) — replaces the ad-hoc .field-help /
// inline notes that each provider used differently.
export function Hint({ children }: { children: ReactNode }) {
  return (
    <div className="p-hint">
      <span className="p-hint-i">i</span>
      <span>{children}</span>
    </div>
  );
}

// IssueLink — a small external link to a provider's fixed credential-issuance page
// (API token / key). Only wired for providers whose issuance URL is DETERMINISTIC —
// not instance- or subdomain-specific (so PagerDuty / Grafana, whose pages are
// relative to the user's instance, don't get one). Matches the .flow-link style the
// cards already use, with the link-external icon from the WS-bar "manage" links.
export function IssueLink({ url, label }: { url: string; label?: string }) {
  const tr = useT();
  return (
    <a href={url} target="_blank" rel="noopener" className="flow-link p-issue">
      <Icon name="link-external" className="p-issue-ic" />
      {label ?? tr("provider.issue_link")}
    </a>
  );
}

// DeviceSteps renders a device-code flow as numbered steps instead of one wrapping
// row, so the order is legible. Two shapes, because providers differ in what the user
// actually does with the code:
//   default (Codex / GitHub) — ①copy the code ②open the link and PASTE it ③wait.
//   confirm (opencode)       — the verification URL already carries the code and the
//                              approval page shows it, so nothing is pasted: ①open the
//                              link ②check the shown code matches, approve ③wait.
// Getting this wrong sends the user hunting for an input field that isn't there.
export function DeviceSteps({
  code,
  url,
  status,
  confirm,
  ended,
}: {
  code?: string;
  url: string;
  status: string;
  confirm?: boolean;
  ended?: boolean; // the flow is over: no spinner, nothing is being waited for
}) {
  const tr = useT();
  let n = 0;
  return (
    <div className="p-steps">
      {code && !confirm && (
        <div className="p-step">
          <span className="p-step-k">{++n}</span>
          <div className="p-step-c">
            <div className="p-step-lbl">{tr("provider.step_copy_code")}</div>
            <CopyCode>{code}</CopyCode>
          </div>
        </div>
      )}
      <div className="p-step">
        <span className="p-step-k">{++n}</span>
        <div className="p-step-c">
          <div className="p-step-lbl">{tr(confirm ? "provider.step_open_link_only" : "provider.step_open_link")}</div>
          <a href={url} target="_blank" rel="noopener" className="flow-link">
            {tr("provider.open_url", { url })}
          </a>
        </div>
      </div>
      {code && confirm && (
        <div className="p-step">
          <span className="p-step-k">{++n}</span>
          <div className="p-step-c">
            <div className="p-step-lbl">{tr("provider.step_confirm_code")}</div>
            <CopyCode>{code}</CopyCode>
          </div>
        </div>
      )}
      <div className="p-step">
        <span className="p-step-k">{++n}</span>
        <div className="p-step-c">
          <div className="p-step-lbl">{tr("provider.step_wait_approval")}</div>
          <span className="p-waiting">
            {!ended && <Icon name="loading" spin />} {status}
          </span>
        </div>
      </div>
    </div>
  );
}
