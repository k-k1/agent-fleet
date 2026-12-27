// The commands that install the Workspace SSH helper (ADR 0152, "Helper releases and installers").
//
// The text of each command is written in ssh-helper/install/oneliners.md, the one place the guide
// and the Console both follow; sshInstall.test.ts reads that file and fails when these templates
// differ from it. Change a command there first, then here. `<CHANNEL_URL>` is the only part that is
// substituted: the https URL of the helper's release channel, which the Control Plane reports
// (GET /api/ssh/helper) because only it knows an operator's mirror.

export type InstallOs = "unix" | "windows";

export const CHANNEL_PLACEHOLDER = "<CHANNEL_URL>";

export const INSTALL_TEMPLATES: Record<InstallOs, string> = {
  unix: "curl -q --proto '=https' --tlsv1.2 --retry 3 --retry-delay 2 -fsSL <CHANNEL_URL>/install.sh | sh",
  windows: "irm <CHANNEL_URL>/install.ps1 | iex",
};

export const ORIGIN_PLACEHOLDER = "<ORIGIN>";

// The sign-in step, as the installers print it when the install directory is not on PATH
// (ssh-helper/install/oneliners.md, "After the install"). The Console cannot read the member's
// PATH, so it always names the helper by its path in the default install directory: the command
// then works in the very terminal that ran the installer. The origin is in single quotes on both
// tabs, which a POSIX shell and PowerShell both take literally; safeLoginOrigin() has already
// refused every origin that holds a quote.
export const LOGIN_TEMPLATES: Record<InstallOs, string> = {
  unix: `"$HOME/.local/bin/af-ssh-helper" login '${ORIGIN_PLACEHOLDER}'`,
  windows: `& "$env:LOCALAPPDATA\\af-ssh-helper\\bin\\af-ssh-helper.exe" login '${ORIGIN_PLACEHOLDER}'`,
};

export const TENANT_PLACEHOLDER = "<TENANT>";

// The same step for a member of several tenants: `--tenant` names the one the Console is showing
// (ssh-helper/install/oneliners.md, "When you belong to several tenants").
export const LOGIN_TENANT_TEMPLATES: Record<InstallOs, string> = {
  unix: `${LOGIN_TEMPLATES.unix} --tenant '${TENANT_PLACEHOLDER}'`,
  windows: `${LOGIN_TEMPLATES.windows} --tenant '${TENANT_PLACEHOLDER}'`,
};

// A tenant slug as the helper and the Control Plane accept it (`tenant_slug`): lower-case letters,
// digits and inner hyphens, 40 at most. Checked here again because the value is written into a shell.
const TENANT_SLUG_RE = /^[a-z0-9](?:[a-z0-9-]{0,38}[a-z0-9])?$/;

export function isSafeTenantSlug(v: unknown): v is string {
  return typeof v === "string" && TENANT_SLUG_RE.test(v);
}

/** The sign-in command for one OS family with the Console's origin written in (see safeLoginOrigin).
 *  With a tenant slug it is the `--tenant` form; a slug that is not a slug is left out, so the
 *  command is the plain one rather than one that carries what a shell could read. */
export function loginCommand(os: InstallOs, origin: string, tenantSlug?: string): string {
  const template = isSafeTenantSlug(tenantSlug) ? LOGIN_TENANT_TEMPLATES[os].split(TENANT_PLACEHOLDER).join(tenantSlug) : LOGIN_TEMPLATES[os];
  return template.split(ORIGIN_PLACEHOLDER).join(origin);
}

/** The command for one OS family with the channel URL written in. split/join, not replace: a `$`
 *  in the URL is then never read as a replacement pattern. */
export function installCommand(os: InstallOs, channelUrl: string): string {
  return INSTALL_TEMPLATES[os].split(CHANNEL_PLACEHOLDER).join(channelUrl);
}

// What a channel URL may be, the same whitelist the Control Plane applies (sshChannelRE and
// sshChannelHostOK in control-plane/internal/sshsrv/helper.go): the value goes unquoted into a shell, so the
// Console checks it again where the command is built instead of trusting the answer it was given.
// `$` without the m flag ends at the very end of the string, a trailing newline included.
const CHANNEL_RE = /^https:\/\/([A-Za-z0-9](?:[A-Za-z0-9.-]*[A-Za-z0-9])?)(?::([0-9]{1,5}))?((?:\/[A-Za-z0-9._~-]+)*)$/;
const DNS_LABEL_RE = /^[A-Za-z0-9](?:[A-Za-z0-9-]*[A-Za-z0-9])?$/;
const IPV4_OCTET_RE = /^(?:0|[1-9][0-9]{0,2})$/;
const MAX_CHANNEL_LEN = 512;

/** A DNS name (labels of 1 to 63 letters, digits and inner hyphens) or an IPv4 address in its
 *  canonical dotted-decimal form. A host whose last label starts with a digit is read as a number by
 *  curl and by browsers (`127.1`, `2130706433`, `0x7f.1`), so it must be the canonical form. */
export function isSafeHost(host: string): boolean {
  if (!host || host.length > 253) return false;
  const labels = host.split(".");
  if (!labels.every((l) => l.length <= 63 && DNS_LABEL_RE.test(l))) return false;
  if (/^[0-9]/.test(labels[labels.length - 1]!)) {
    return labels.length === 4 && labels.every((l) => IPV4_OCTET_RE.test(l) && Number(l) <= 255);
  }
  return true;
}

const portOk = (port: string | undefined) => port === undefined || (Number(port) >= 1 && Number(port) <= 65535);

/** Whether the reported channel URL may be written into a command: https, a safe host, a port in
 *  range, a path of unreserved characters without dot segments, 512 bytes at most. */
export function isSafeChannelUrl(v: unknown): v is string {
  if (typeof v !== "string" || v.length > MAX_CHANNEL_LEN || v.endsWith("/")) return false;
  const m = CHANNEL_RE.exec(v);
  if (!m || !isSafeHost(m[1]!) || !portOk(m[2])) return false;
  return !m[3]!.split("/").some((seg) => seg === "." || seg === "..");
}

/** The Console's own origin in a form that may be written into a shell command, or null: https and
 *  a DNS name, a canonical IPv4 address or a bracketed IPv6 literal, with an optional port. The
 *  WHATWG host syntax allows more than a shell leaves alone, so the host is held to this whitelist;
 *  the brackets of an IPv6 literal are glob characters to a POSIX shell, which is why the origin is
 *  always written in single quotes, and the literal must be one the browser's own URL parser
 *  accepts and serializes back to the same text (lower-case, compressed, default port dropped). */
export function safeLoginOrigin(origin: string): string | null {
  const v6 = /^https:\/\/\[([0-9a-f:]+)\](?::([0-9]{1,5}))?$/.exec(origin);
  if (v6) {
    try {
      const u = new URL(origin);
      return portOk(v6[2]) && u.hostname === `[${v6[1]}]` && u.origin === origin ? origin : null;
    } catch {
      return null;
    }
  }
  const m = /^https:\/\/([A-Za-z0-9.-]+)(?::([0-9]{1,5}))?$/.exec(origin);
  return m && isSafeHost(m[1]!) && portOk(m[2]) ? origin : null;
}

/** The OS family of the computer the browser runs on. Anything that is not Windows, or that the
 *  browser does not say, gets the macOS/Linux command; the member can switch tabs. `\bwin` and not
 *  `win`: "Darwin" must not read as Windows. */
export function detectInstallOs(nav: { platform?: string; userAgent?: string; userAgentData?: { platform?: string } } | undefined =
  typeof navigator === "undefined" ? undefined : navigator): InstallOs {
  const hint = nav?.userAgentData?.platform || nav?.platform || nav?.userAgent || "";
  return /\bwin(?:dows|32|64|16)?\b/i.test(hint) ? "windows" : "unix";
}
