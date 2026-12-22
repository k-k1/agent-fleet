// The install commands the Console shows must be the ones written in ssh-helper/install/oneliners.md,
// the single place the guide and the Console both follow (#6546, #6561). Without this the two drift:
// a flag changed in the doc would leave the Console handing out the old command.
import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { CHANNEL_PLACEHOLDER, INSTALL_TEMPLATES, LOGIN_TEMPLATES, LOGIN_TENANT_TEMPLATES, ORIGIN_PLACEHOLDER, TENANT_PLACEHOLDER, isSafeTenantSlug, detectInstallOs, installCommand, isSafeChannelUrl, isSafeHost, loginCommand, safeLoginOrigin } from "./sshInstall.ts";

// src/features/settings/connect/ -> the repository root is five levels up.
const doc = readFileSync(new URL("../../../../../ssh-helper/install/oneliners.md", import.meta.url), "utf8");

// The table the Control Plane's test reads too (TestSSHChannelURLCases): the Console re-checks the
// channel URL the Control Plane served, so the two checks must agree.
const cases = JSON.parse(
  readFileSync(new URL("../../../../../control-plane/testdata/ssh_channel_url_cases.json", import.meta.url), "utf8"),
) as { accept: string[]; reject: string[] };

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

describe("sign-in commands follow ssh-helper/install/oneliners.md", () => {
  it("macOS and Linux: the template is the documented command", () => {
    expect(LOGIN_TEMPLATES.unix).toBe(firstBlock("After the install", "sh"));
  });
  it("Windows: the template is the documented command", () => {
    expect(LOGIN_TEMPLATES.windows).toBe(firstBlock("After the install", "powershell"));
  });
  it("names the origin placeholder and no other", () => {
    for (const t of Object.values(LOGIN_TEMPLATES)) expect(t.match(/<[A-Z_]+>/g)).toEqual([ORIGIN_PLACEHOLDER]);
  });
  it("writes the origin in single quotes and nothing else changes", () => {
    const origin = "https://af.example.com:8443";
    expect(loginCommand("unix", origin)).toBe(`"$HOME/.local/bin/af-ssh-helper" login '${origin}'`);
    expect(loginCommand("windows", origin)).toBe(`& "$env:LOCALAPPDATA\\af-ssh-helper\\bin\\af-ssh-helper.exe" login '${origin}'`);
    // A `$&` in the origin is text, not a replacement pattern.
    expect(loginCommand("unix", "https://x.example/$&")).toContain("login 'https://x.example/$&'");
  });
});

describe("sign-in commands with a tenant follow ssh-helper/install/oneliners.md", () => {
  it("macOS and Linux: the template is the documented command", () => {
    expect(LOGIN_TENANT_TEMPLATES.unix).toBe(firstBlock("When you belong to several tenants", "sh"));
  });
  it("Windows: the template is the documented command", () => {
    expect(LOGIN_TENANT_TEMPLATES.windows).toBe(firstBlock("When you belong to several tenants", "powershell"));
  });
  it("names the origin and tenant placeholders and no other", () => {
    for (const t of Object.values(LOGIN_TENANT_TEMPLATES)) expect(t.match(/<[A-Z_]+>/g)).toEqual([ORIGIN_PLACEHOLDER, TENANT_PLACEHOLDER]);
  });
  it("writes the slug in single quotes after the origin", () => {
    const origin = "https://af.example.com";
    expect(loginCommand("unix", origin, "team-b")).toBe(`"$HOME/.local/bin/af-ssh-helper" login '${origin}' --tenant 'team-b'`);
    expect(loginCommand("windows", origin, "team-b")).toBe(`& "$env:LOCALAPPDATA\\af-ssh-helper\\bin\\af-ssh-helper.exe" login '${origin}' --tenant 'team-b'`);
  });
  it("leaves out a slug that is not a slug, and an empty one", () => {
    const plain = loginCommand("unix", "https://af.example.com");
    for (const bad of ["", "Team-B", "a b", "x';rm -rf ~;'", "-a", "a-", "a".repeat(41), "$(id)", "a\n"]) {
      expect(loginCommand("unix", "https://af.example.com", bad)).toBe(plain);
      expect(isSafeTenantSlug(bad)).toBe(false);
    }
    expect(isSafeTenantSlug("a")).toBe(true);
    expect(isSafeTenantSlug("a".repeat(40))).toBe(true);
  });
});

describe("the OS the browser reports", () => {
  it("picks Windows for a Windows browser, by userAgentData, platform or user agent", () => {
    expect(detectInstallOs({ userAgentData: { platform: "Windows" }, platform: "Win32" })).toBe("windows");
    expect(detectInstallOs({ platform: "Win32" })).toBe("windows");
    expect(detectInstallOs({ userAgent: "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36" })).toBe("windows");
  });
  it("falls back to macOS/Linux for everything else, and for no answer", () => {
    for (const platform of ["MacIntel", "Linux x86_64", "Linux armv8l", "iPhone", "iPad", "Darwin", "CrOS", "Android", "Chrome OS", ""]) {
      expect(detectInstallOs({ platform })).toBe("unix");
    }
    expect(detectInstallOs({ userAgentData: { platform: "Android" }, userAgent: "Mozilla/5.0 (Linux; Android 14)" })).toBe("unix");
    expect(detectInstallOs({ userAgent: "Mozilla/5.0 (X11; CrOS x86_64 14541.0.0) AppleWebKit/537.36" })).toBe("unix");
    // A Linux browser that runs under WSL says Linux: the macOS/Linux tab, and the other tab is a click away.
    expect(detectInstallOs({ platform: "Linux x86_64", userAgent: "Mozilla/5.0 (X11; Linux x86_64) Microsoft-WSL" })).toBe("unix");
    expect(detectInstallOs({ userAgentData: { platform: "macOS" }, platform: "Win32" })).toBe("unix");
    expect(detectInstallOs({})).toBe("unix");
    expect(detectInstallOs(undefined)).toBe("unix");
  });
});

describe("what the Console writes into a shell command", () => {
  it("accepts the channel URLs the Control Plane's table accepts, and only those", () => {
    for (const u of cases.accept) expect(isSafeChannelUrl(u), u).toBe(true);
    for (const u of cases.reject) expect(isSafeChannelUrl(u), JSON.stringify(u)).toBe(false);
    // The Control Plane trims what an operator typed; the Console takes no whitespace at all.
    for (const u of ["https://mirror.example/x\n", "https://mirror.example/x\r", "https://mirror.example/x\t", " https://mirror.example/x", "https://mirror.example/x/"]) {
      expect(isSafeChannelUrl(u), JSON.stringify(u)).toBe(false);
    }
    expect(isSafeChannelUrl("https://mirror.example/" + "a".repeat(512))).toBe(false);
    expect(isSafeChannelUrl("https://" + "a".repeat(64) + ".example/x")).toBe(false);
    for (const v of [undefined, null, 5, {}, ["https://mirror.example"]]) expect(isSafeChannelUrl(v)).toBe(false);
  });
  it("accepts a login origin only as https with a DNS name, a canonical IPv4 address or an IPv6 literal the URL parser round-trips", () => {
    for (const o of ["https://af.example.com", "https://af.example.com:8443", "https://10.0.0.5", "https://localhost",
      "https://[::1]", "https://[::1]:8443", "https://[2001:db8::1]:8443", "https://[fe80::1:2]"]) {
      expect(safeLoginOrigin(o)).toBe(o);
    }
    for (const o of ["http://af.example.com", "http://localhost:3000", "http://[::1]:8443", "https://127.1", "https://af.example.com:0",
      "https://af.example.com:99999", "https://af.example.com/", "https://af.example.com/x", "https://us er.example", "https://a;b.example", "https://a'b.example",
      "https://af.example.com\n", "https://xn--\u3042.example", "https://-a.example", "https://a..example", "",
      // IPv6 literals the browser would not produce or cannot parse
      "https://[::1", "https://[1:2:3]", "https://[::1]:0", "https://[::1]:99999", "https://[::1]/", "https://[::1]x", "https://[::FFFF]",
      "https://[::ffff:1.2.3.4]", "https://[fe80::1%25eth0]", "https://[]", "https://[:::1]", "https://[::1]:443", "https://[2001:0db8::1]"]) {
      expect(safeLoginOrigin(o), JSON.stringify(o)).toBeNull();
    }
  });
  it("reads a numeric last label as an address, which must then be canonical", () => {
    expect(isSafeHost("1.2.3.4")).toBe(true);
    for (const h of ["1.2.3", "01.2.3.4", "1.2.3.256", "1.2.3.4.5", "0x7f.0.0.1", "123", "host.1"]) expect(isSafeHost(h), h).toBe(false);
    expect(isSafeHost("host.example1")).toBe(true);
  });
});
