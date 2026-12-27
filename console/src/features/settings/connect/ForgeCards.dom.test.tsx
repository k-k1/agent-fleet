// The GitLab and Gitea / Forgejo cards (#5793): a connect always probes the server first, a
// server the system trusts is saved straight away, an untrusted one is saved only after the
// member trusts the certificate shown (and then with that PEM), and a certificate pinning
// cannot fix is refused with its chain on screen.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { t } from "../../../lib/i18n/index.ts";

const apiMock = vi.fn();
const apiJSONMock = vi.fn();
const rawMock = vi.fn();
vi.mock("../../../core/api/client.ts", () => ({
  api: (...a: unknown[]) => apiMock(...a),
  apiJSON: (...a: unknown[]) => apiJSONMock(...a),
  raw: (...a: unknown[]) => rawMock(...a),
  errText: (e: unknown) => String(e),
  getTenant: () => "",
  setTenant: () => {},
}));

const { GitTab } = await import("./GitTab.tsx");
const { useWorkspaceStore } = await import("../../../core/store/workspace.ts");
const { ToastProvider } = await import("../../../ui/ToastProvider.tsx");
const { ConfirmProvider } = await import("../../../ui/ConfirmProvider.tsx");

let root: Root | null = null;
let host: HTMLDivElement;
let forges: unknown[] = [];

const settle = async () =>
  act(async () => {
    for (let i = 0; i < 5; i++) await Promise.resolve();
  });

async function render(): Promise<void> {
  await act(async () => {
    root!.render(
      <ToastProvider>
        <ConfirmProvider>
          <GitTab />
        </ConfirmProvider>
      </ToastProvider>,
    );
  });
  await settle();
}

// Scoped to the forge cards: the GitHub card's "connect with a token" also contains the
// connect label.
const button = (label: string) =>
  [...host.querySelectorAll<HTMLButtonElement>('[data-settings-target="forge"] button, [data-settings-target="gitlab"] button, [data-settings-target="gitea"] button')].find(
    (b) => (b.textContent || "").trim() === label || (b.querySelector(".p-opt-t")?.textContent || "") === label,
  );

async function type(input: HTMLInputElement, value: string) {
  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
  await act(async () => {
    setter.call(input, value);
    input.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

async function fill(kind: "GitLab" | "Gitea / Forgejo", url: string | null, token: string) {
  await act(async () => button(kind)!.click());
  const [urlInput, tokenInput] = [...host.querySelectorAll<HTMLInputElement>('[data-settings-target] .p-body .flow input')].slice(-2);
  if (url !== null) await type(urlInput, url);
  await type(tokenInput, token);
  await act(async () => button(t("conn.connect"))!.click());
  await settle();
}

const chain = [
  { subject: "CN=git.example.test", issuer: "CN=Example CA", sha256: "AA11", not_after: "2030-01-01T00:00:00Z", self_signed: false },
  { subject: "CN=Example CA", issuer: "CN=Example CA", sha256: "BB22", not_after: "2035-01-01T00:00:00Z", self_signed: true },
];

beforeEach(() => {
  forges = [];
  apiMock.mockReset();
  apiJSONMock.mockReset();
  rawMock.mockReset();
  apiMock.mockImplementation((p: string) =>
    p === "api/git-oauth"
      ? Promise.resolve({ github: { configured: false }, bitbucket: { configured: false } })
      : Promise.resolve({ github: { connected: false }, bitbucket: { connected: false }, forges }),
  );
  useWorkspaceStore.setState({ state: "running" });
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root?.unmount());
  root = null;
  host.remove();
});

describe("GitLab / Gitea cards", () => {
  it("shows matching brand marks on the connected cards and their add-server options", async () => {
    forges = [
      { host: "gitlab.com", kind: "gitlab", base_url: "https://gitlab.com", connected: true },
      { host: "git.example.test", kind: "gitea", base_url: "https://git.example.test", connected: true },
    ];
    await render();

    expect(host.querySelector('[data-settings-target="forge"] .p-badge .codicon-server[aria-hidden="true"]')).not.toBeNull();

    for (const [kind, label] of [["gitlab", "GitLab"], ["gitea", "Gitea / Forgejo"]]) {
      const icon = `.bi-service-${kind}[aria-hidden="true"]`;
      expect(host.querySelector(`[data-settings-target="${kind}"] .p-badge ${icon}`)).not.toBeNull();
      expect(button(label)?.querySelector(icon)).toBeInstanceOf(HTMLElement);
    }
  });

  it("connects gitlab.com, prefilled, without asking about a certificate the system trusts", async () => {
    apiJSONMock.mockImplementation(async (path: string, _m: string, body: Record<string, unknown>) => {
      if (path === "api/connections/git-forge/probe")
        return { base_url: "https://gitlab.com", host: "gitlab.com", trusted: true, chain: [chain[0]] };
      forges = [{ host: "gitlab.com", kind: "gitlab", base_url: "https://gitlab.com", connected: true, username: "tanuki" }];
      return { connected: true, host: "gitlab.com", kind: body.kind, base_url: body.base_url, username: "tanuki" };
    });
    await render();
    await fill("GitLab", null, "glpat-x");

    expect(apiJSONMock).toHaveBeenCalledWith("api/connections/git-forge/probe", "POST", {
      kind: "gitlab",
      base_url: "https://gitlab.com",
    });
    expect(apiJSONMock).toHaveBeenCalledWith("api/connections/git/gitlab.com", "PUT", {
      kind: "gitlab",
      base_url: "https://gitlab.com",
      token: "glpat-x",
    });
    expect(host.textContent).toContain("tanuki");
    expect(host.textContent).not.toContain(t("git.forge_trust_intro", { host: "gitlab.com" }));
  });

  describe("a write's answer, while the reload is still out", () => {
    const tanuki = { host: "gitlab.com", kind: "gitlab", base_url: "https://gitlab.com", connected: true, username: "tanuki", commitName: "Tanuki", ca_sha256: "CC33" };
    const card = () => host.querySelector('[data-settings-target="gitlab"]');
    const disconnect = async () => {
      await act(async () => card()!.querySelector<HTMLButtonElement>(".p-who button")!.click());
      const confirm = [...document.querySelectorAll<HTMLButtonElement>(".ui-confirm-actions button")].find(
        (b) => (b.textContent || "").trim() === t("provider.disconnect"),
      );
      await act(async () => confirm!.click());
      await settle();
    };
    const holdReloads = () => {
      const out: Array<(v: unknown) => void> = [];
      apiMock.mockImplementation(() => new Promise((r) => out.push(r)));
      return out;
    };
    const answerPut = (put: () => unknown) =>
      apiJSONMock.mockImplementation(async (path: string) =>
        path === "api/connections/git-forge/probe"
          ? { base_url: "https://gitlab.com", host: "gitlab.com", trusted: true, chain: [chain[0]] }
          : put(),
      );
    const connected = { connected: true, host: "gitlab.com", kind: "gitlab", base_url: "https://gitlab.com", username: "tanuki" };

    it("shows the connect as the Agent lists it, then the reload's list", async () => {
      answerPut(() => ({ ...connected, forges: [tanuki] }));
      await render();
      const reloads = holdReloads();
      await fill("GitLab", null, "glpat-x");
      expect(card()?.textContent).toContain("tanuki");
      expect(card()?.textContent).toContain("CC33");
      expect(card()?.querySelector<HTMLInputElement>('input[autocomplete="name"]')?.value).toBe("Tanuki");

      expect(reloads).toHaveLength(1);
      await act(async () => reloads[0]({ forges: [{ ...tanuki, username: "renamed" }] }));
      await settle();
      expect(card()?.textContent).toContain("renamed");
    });

    it("takes the card away on a disconnect, and keeps it when the disconnect fails", async () => {
      forges = [tanuki];
      await render();
      const reloads = holdReloads();
      rawMock.mockResolvedValueOnce({ ok: false, json: async () => ({ error: { code: "store_failed" } }) });
      await disconnect();
      expect(card()).not.toBeNull();
      rawMock.mockResolvedValueOnce({ ok: true, json: async () => ({ disconnected: "gitlab.com", forges: [] }) });
      await disconnect();
      expect(rawMock).toHaveBeenLastCalledWith("api/connections/git/gitlab.com", { method: "DELETE" });
      expect(card()).toBeNull();
      expect(reloads).toHaveLength(2);
    });

    // Which of two overlapping writes the Agent stored last is not known here, whichever answered
    // last: neither answer is shown, and the reload's list stands.
    for (const last of ["connect", "disconnect"]) {
      it(`leaves overlapping writes to the reload when the ${last} answers last`, async () => {
        forges = [tanuki];
        let put: (v: unknown) => void = () => {};
        let del: (v: unknown) => void = () => {};
        answerPut(() => new Promise((r) => (put = r)));
        rawMock.mockImplementationOnce(() => new Promise((r) => (del = r)));
        await render();
        const reloads = holdReloads();
        await fill("GitLab", null, "glpat-x"); // reconnecting the listed server
        await disconnect();
        const answers = [
          () => put({ ...connected, forges: [{ ...tanuki, username: "from-put" }] }),
          () => del({ ok: true, json: async () => ({ disconnected: "gitlab.com", forges: [] }) }),
        ];
        if (last === "connect") answers.reverse();
        for (const answer of answers) {
          await act(async () => answer());
          await settle();
          expect(host.querySelector(".p-who")?.textContent).toContain("tanuki");
        }
        await act(async () => reloads[reloads.length - 1]({ forges: [{ ...tanuki, username: "stored" }] }));
        await settle();
        expect(host.querySelector(".p-who")?.textContent).toContain("stored");
      });
    }

    it("does not lay an answer over a list that was fetched while the write was out", async () => {
      const other = { ...tanuki, host: "git.example.test", kind: "gitea", base_url: "https://git.example.test", commitName: "Old" };
      forges = [tanuki, other];
      let del: (v: unknown) => void = () => {};
      rawMock.mockImplementationOnce(() => new Promise((r) => (del = r)));
      await render();
      await disconnect();
      forges = [{ ...other, commitName: "New" }];
      act(() => root!.unmount()); // the tab opened again: its GET brings the newer list
      root = createRoot(host);
      await render();
      holdReloads();
      await act(async () => del({ ok: true, json: async () => ({ disconnected: "gitlab.com", forges: [other] }) }));
      await settle();
      expect(host.querySelector<HTMLInputElement>('[data-settings-target="gitea"] input[autocomplete="name"]')?.value).toBe("New");
    });
  });

  it("pins the certificate the member trusted, and only after they say so", async () => {
    apiJSONMock.mockImplementation(async (path: string) => {
      if (path === "api/connections/git-forge/probe")
        return {
          base_url: "https://git.example.test:8443/forge",
          host: "git.example.test:8443",
          trusted: false,
          chain,
          anchor_pem: "-----BEGIN CERTIFICATE-----\nCA\n-----END CERTIFICATE-----\n",
          anchor_sha256: "BB22",
        };
      return { connected: true, host: "git.example.test:8443", kind: "gitea", base_url: "https://git.example.test:8443/forge", username: "me" };
    });
    await render();
    await fill("Gitea / Forgejo", "https://git.example.test:8443/forge", "tok");

    // Nothing is saved yet: the chain is on screen, the anchor in bold.
    expect(apiJSONMock).toHaveBeenCalledTimes(1);
    expect(host.textContent).toContain("BB22");
    expect(host.querySelector(".forge-anchor")?.textContent).toContain("BB22");

    await act(async () => button(t("git.forge_trust_connect"))!.click());
    await settle();
    expect(apiJSONMock).toHaveBeenLastCalledWith("api/connections/git/git.example.test%3A8443", "PUT", {
      kind: "gitea",
      base_url: "https://git.example.test:8443/forge",
      token: "tok",
      ca_pem: "-----BEGIN CERTIFICATE-----\nCA\n-----END CERTIFICATE-----\n",
    });
  });

  it("refuses a certificate pinning cannot fix, and offers no way to trust it", async () => {
    apiJSONMock.mockImplementation(async () => ({
      error: { code: "cert_unpinnable", message: "x509: certificate is valid for other.test" },
      probe: { base_url: "https://git.example.test", host: "git.example.test", trusted: false, chain },
    }));
    await render();
    await fill("Gitea / Forgejo", "https://git.example.test", "tok");

    expect(host.textContent).toContain("certificate is valid for other.test");
    expect(host.textContent).toContain("AA11");
    expect(button(t("git.forge_trust_connect"))).toBeUndefined();
    expect(apiJSONMock).toHaveBeenCalledTimes(1);
  });

  const card = (kind: "gitlab" | "gitea") => host.querySelector(`[data-settings-target="${kind}"]`)!;
  const tokenLinks = (kind: "gitlab" | "gitea") =>
    [...card(kind).querySelectorAll<HTMLAnchorElement>("a.p-issue")].map((a) => [a.textContent, a.href]);

  it("prefills `api` on the GitLab token page unless the member picks the narrow link", async () => {
    await render();
    await act(async () => button("GitLab")!.click());

    const page = "https://gitlab.com/-/user_settings/personal_access_tokens?name=Agent+Fleet&scopes=";
    expect(tokenLinks("gitlab")).toEqual([
      [t("git.forge_gitlab_link_api"), `${page}api`],
      [t("git.forge_gitlab_link_narrow"), `${page}read_api,read_repository,write_repository`],
    ]);
    const hint = card("gitlab").querySelector(".p-hint")!;
    expect(hint.textContent).toContain(t("git.forge_gitlab_scopes_note"));
    expect([...hint.querySelectorAll("code")].map((c) => c.textContent)).toEqual(["api", "read_api", "read_repository", "write_repository"]);
  });

  it("names the issue scopes on the Gitea / Forgejo card", async () => {
    await render();
    await act(async () => button("Gitea / Forgejo")!.click());
    await type(card("gitea").querySelector<HTMLInputElement>(".p-body .flow input")!, "https://git.example.test/forge");

    expect(tokenLinks("gitea")).toEqual([[t("provider.issue_link"), "https://git.example.test/forge/user/settings/applications"]]);
    const codes = [...card("gitea").querySelectorAll(".p-hint code")].map((c) => c.textContent);
    expect(codes).toEqual(["read:user", "write:repository", "write:issue", "read:issue"]);
  });

  it("shows a connected server with its pinned fingerprint and commit identity", async () => {
    forges = [
      {
        host: "git.example.test",
        kind: "gitea",
        base_url: "https://git.example.test",
        connected: true,
        username: "me",
        commitName: "Me",
        ca_sha256: "BB22",
      },
    ];
    await render();
    expect(host.textContent).toContain("Gitea / Forgejo (git.example.test)");
    expect(host.textContent).toContain(t("git.forge_pinned"));
    expect(host.textContent).toContain("BB22");
    expect(host.querySelector<HTMLInputElement>('.git-identity input[autocomplete="name"]')?.value).toBe("Me");
  });
});
