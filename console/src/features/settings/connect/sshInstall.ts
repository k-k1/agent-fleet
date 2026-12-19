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

/** The command for one OS family with the channel URL written in. split/join, not replace: a `$`
 *  in the URL is then never read as a replacement pattern. */
export function installCommand(os: InstallOs, channelUrl: string): string {
  return INSTALL_TEMPLATES[os].split(CHANNEL_PLACEHOLDER).join(channelUrl);
}

/** The OS family of the computer the browser runs on. Anything that is not Windows, or that the
 *  browser does not say, gets the macOS/Linux command; the member can switch tabs. `\bwin` and not
 *  `win`: "Darwin" must not read as Windows. */
export function detectInstallOs(nav: { platform?: string; userAgent?: string; userAgentData?: { platform?: string } } | undefined =
  typeof navigator === "undefined" ? undefined : navigator): InstallOs {
  const hint = nav?.userAgentData?.platform || nav?.platform || nav?.userAgent || "";
  return /\bwin(?:dows|32|64|16)?\b/i.test(hint) ? "windows" : "unix";
}
