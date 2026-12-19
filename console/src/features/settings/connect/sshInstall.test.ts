// The install commands the Console shows must be the ones written in ssh-helper/install/oneliners.md,
// the single place the guide and the Console both follow (#6546, #6561). Without this the two drift:
// a flag changed in the doc would leave the Console handing out the old command.
import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { CHANNEL_PLACEHOLDER, INSTALL_TEMPLATES, detectInstallOs, installCommand } from "./sshInstall.ts";

// src/features/settings/connect/ -> the repository root is five levels up.
const doc = readFileSync(new URL("../../../../../ssh-helper/install/oneliners.md", import.meta.url), "utf8");

/** The first fenced block of `lang` under the `## heading` section: that is the short one-liner;
 *  the "download, read, then run" form comes after it. */
function firstBlock(heading: string, lang: string): string {
  const start = doc.indexOf(`\n## ${heading}\n`);
  if (start < 0) throw new Error(`no "## ${heading}" section in oneliners.md`);
  const rest = doc.slice(start + 1);
  const end = rest.indexOf("\n## ", 3);
  const section = end < 0 ? rest : rest.slice(0, end);
  const m = new RegExp("```" + lang + "\\n([\\s\\S]*?)\\n```").exec(section);
  if (!m) throw new Error(`no \`\`\`${lang} block under "## ${heading}"`);
  return m[1];
}

describe("install commands follow ssh-helper/install/oneliners.md", () => {
  it("macOS and Linux: the template is the documented command", () => {
    expect(INSTALL_TEMPLATES.unix).toBe(firstBlock("macOS and Linux", "sh"));
  });
  it("Windows: the template is the documented command", () => {
    expect(INSTALL_TEMPLATES.windows).toBe(firstBlock("Windows (Windows PowerShell 5.1 and PowerShell 7)", "powershell"));
  });
  it("the document names the placeholder the Console substitutes, and no other", () => {
    for (const t of Object.values(INSTALL_TEMPLATES)) {
      expect(t.match(/<[A-Z_]+>/g)).toEqual([CHANNEL_PLACEHOLDER]);
    }
  });
  it("substitutes the channel URL and nothing else", () => {
    const url = "https://mirror.example/ssh-helper";
    for (const os of ["unix", "windows"] as const) {
      expect(installCommand(os, url)).toBe(INSTALL_TEMPLATES[os].replaceAll(CHANNEL_PLACEHOLDER, url));
      expect(installCommand(os, url)).not.toContain("<");
    }
    expect(installCommand("windows", url)).toBe("irm https://mirror.example/ssh-helper/install.ps1 | iex");
    // A `$&` or `$1` in the URL is text, not a replacement pattern.
    expect(installCommand("windows", "https://x.example/$&")).toBe("irm https://x.example/$&/install.ps1 | iex");
  });
});

describe("the OS the browser reports", () => {
  it("picks Windows for a Windows browser, by userAgentData, platform or user agent", () => {
    expect(detectInstallOs({ userAgentData: { platform: "Windows" }, platform: "Win32" })).toBe("windows");
    expect(detectInstallOs({ platform: "Win32" })).toBe("windows");
    expect(detectInstallOs({ userAgent: "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36" })).toBe("windows");
  });
  it("falls back to macOS/Linux for everything else, and for no answer", () => {
    for (const platform of ["MacIntel", "Linux x86_64", "iPhone", "Darwin", ""]) expect(detectInstallOs({ platform })).toBe("unix");
    expect(detectInstallOs({ userAgentData: { platform: "macOS" }, platform: "Win32" })).toBe("unix");
    expect(detectInstallOs({})).toBe("unix");
    expect(detectInstallOs(undefined)).toBe("unix");
  });
});
