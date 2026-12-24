// The tenant git provider OAuth surface (docs/log/71, ADR 0052). Three things are pinned:
//   1. client_secret is write-only. The stored value is never returned, so saving with the
//      field empty PUTs it as "leave unchanged" — otherwise every edit of client_id would
//      silently wipe the secret and the next connection would fail with invalid_client.
//   2. Providers with no secret (GitHub, device flow) get no field at all. Never show a field
//      whose contents nobody can guess.
//   3. The callback URL is shown, because it is what the admin pastes into the provider's own
//      registration; without it the registration cannot be completed.
import { describe, it, expect, afterEach, beforeEach, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";

const api = vi.fn();
const apiJSON = vi.fn();
const raw = vi.fn();
const toast = vi.fn();
vi.mock("../../../core/api/client.ts", () => ({
  api: (...args: unknown[]) => api(...args),
  apiJSON: (...args: unknown[]) => apiJSON(...args),
  raw: (...args: unknown[]) => raw(...args),
  errText: (e: { message?: string }) => e?.message || "",
}));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => toast }));

import { setLocale, t } from "../../../lib/i18n/index.ts";
import { useSettingsUI } from "../store.ts";
import { TenantGitOAuthView } from "./tenantGitOAuth.tsx";

let root: Root | null = null;
let host: HTMLDivElement | null = null;

const LISTED = {
  providers: [
    { provider: "github", client_id: "Iv1.app", has_secret: false, needs_secret: false },
    {
      provider: "bitbucket",
      client_id: "key-1",
      has_secret: true,
      needs_secret: true,
      redirect_uri: "https://af.example/api/oauth/bitbucket/callback",
    },
  ],
};

const CONFLUENCE_CLASSIC = ["read:confluence-content.all", "search:confluence", "write:confluence-file"];
const CONFLUENCE_GRANULAR = ["read:page:confluence", "write:page:confluence", "read:space:confluence"];
const SCOPE_LISTS = [
  { group: "base", classic: ["read:jira-work", "write:jira-work"] },
  { group: "jira_software", granular: ["read:board-scope:jira-software", "read:jql:jira"] },
  { group: "confluence", classic: CONFLUENCE_CLASSIC, granular: CONFLUENCE_GRANULAR },
];

async function mount() {
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(<TenantGitOAuthView slug="acme" />);
  });
  await act(async () => {
    await Promise.resolve();
  });
}

const groups = () => Array.from(document.querySelectorAll<HTMLElement>(".admin-fgroup"));
const groupFor = (name: string) => groups().find((g) => (g.querySelector("h4")?.textContent || "").includes(name))!;
const buttonIn = (el: HTMLElement, text: string) =>
  Array.from(el.querySelectorAll<HTMLButtonElement>("button")).find((b) => (b.textContent || "").includes(text))!;

async function typeInto(el: HTMLInputElement, value: string) {
  const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
  await act(async () => {
    setter.call(el, value);
    el.dispatchEvent(new Event("input", { bubbles: true }));
  });
}

beforeEach(() => {
  setLocale("ja");
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  api.mockReset();
  apiJSON.mockReset();
  raw.mockReset();
  toast.mockReset();
});

afterEach(() => {
  act(() => root?.unmount());
  delete (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT;
  host?.remove();
  root = null;
  host = null;
});

describe("git provider OAuth", () => {
  it("shows the secret field only where it is needed, and shows the callback URL", async () => {
    api.mockResolvedValue(LISTED);
    await mount();
    expect(api).toHaveBeenCalledWith("api/admin/tenants/acme/git-oauth");
    expect(groupFor("GitHub").querySelectorAll('input[type="password"]').length).toBe(0);
    expect(groupFor("Bitbucket").querySelectorAll('input[type="password"]').length).toBe(1);
    expect(document.body.textContent).toContain("https://af.example/api/oauth/bitbucket/callback");
  });

  it("does not clear the stored secret when saving with the field left empty", async () => {
    api.mockResolvedValue(LISTED);
    apiJSON.mockResolvedValue({ provider: "bitbucket", client_id: "key-2", has_secret: true });
    await mount();
    const bb = groupFor("Bitbucket");
    await typeInto(bb.querySelector<HTMLInputElement>('input[type="text"]')!, "key-2");
    await act(async () => buttonIn(bb, "保存").click());
    // Sending client_secret as the empty string is the server contract for "keep what is stored".
    expect(apiJSON).toHaveBeenCalledWith("api/admin/tenants/acme/git-oauth/bitbucket", "PUT", {
      client_id: "key-2",
      client_secret: "",
      scope_groups: [],
    });
  });

  // The Jira Software scopes are requested only once the admin confirms the app grants them;
  // ticking the box before the Developer Console has them would stop every member connecting.
  it("offers the Jira Software scope group unticked, and saves it once ticked", async () => {
    api.mockResolvedValue({
      providers: [
        {
          provider: "jira",
          client_id: "cid-1",
          has_secret: true,
          needs_secret: true,
          redirect_uri: "https://af.example/api/oauth/jira/callback",
          scope_groups_available: ["jira_software", "from_a_newer_server"],
          scope_group_scopes: SCOPE_LISTS,
        },
      ],
    });
    apiJSON.mockResolvedValue({ provider: "jira", client_id: "cid-1", scope_groups: ["jira_software"] });
    await mount();
    const jira = groupFor("Jira");
    const boxes = jira.querySelectorAll<HTMLInputElement>('input[type="checkbox"]');
    // A group this build cannot explain is not drawn.
    expect(boxes.length).toBe(1);
    expect(boxes[0].checked).toBe(false);
    expect(jira.textContent).toContain("Jira Software");
    expect(jira.textContent).toContain("read:board-scope:jira-software");
    await act(async () => boxes[0].click());
    await act(async () => buttonIn(jira, "保存").click());
    expect(apiJSON).toHaveBeenCalledWith("api/admin/tenants/acme/git-oauth/jira", "PUT", {
      client_id: "cid-1",
      client_secret: "",
      scope_groups: ["jira_software"],
    });
  });

  it("asks Teams for a directory id, sends it, and leaves posting unticked", async () => {
    api.mockResolvedValue({
      providers: [
        {
          provider: "teams",
          client_id: "",
          needs_secret: true,
          redirect_uri: "https://af.example/oauth2/teams/callback",
          scope_groups_available: ["teams_post", "teams_unattended", "teams_mentions"],
          scope_group_scopes: [
            { group: "base", classic: ["ChannelMessage.Read.All"] },
            { group: "teams_post", classic: ["ChannelMessage.Send"] },
            { group: "teams_mentions", classic: ["Chat.Read"] },
          ],
        },
      ],
    });
    apiJSON.mockResolvedValue({ provider: "teams" });
    await mount();
    const card = groupFor("Microsoft Teams");
    // Entra's own names, and nothing about another provider.
    for (const k of ["tenant.git_oauth_teams_client_id", "tenant.git_oauth_teams_secret", "tenant.git_oauth_teams_secret_unit"] as const)
      expect(card.textContent).toContain(t(k));
    expect(card.textContent).not.toContain("Bitbucket");
    expect(card.textContent).toContain("https://af.example/oauth2/teams/callback");
    expect([...card.querySelectorAll<HTMLInputElement>('input[type="checkbox"]')].map((b) => b.checked)).toEqual([false, false, false]);
    expect(card.textContent).toContain("Chat.Read");
    // The second box is a setting alone: no scope list, so no word of a missing one either.
    expect(card.querySelectorAll("details").length).toBe(3);
    const [client, directory] = card.querySelectorAll<HTMLInputElement>('input[type="text"]');
    await typeInto(client, "cid-1");
    expect(buttonIn(card, "保存").disabled).toBe(true);
    await typeInto(directory, " 11111111-2222-3333-4444-555555555555 ");
    await act(async () => buttonIn(card, "保存").click());
    expect(apiJSON).toHaveBeenCalledWith("api/admin/tenants/acme/git-oauth/teams", "PUT", {
      client_id: "cid-1",
      client_secret: "",
      scope_groups: [],
      directory_id: "11111111-2222-3333-4444-555555555555",
    });
  });

  it("offers the Confluence scope group next to Jira Software and saves each independently", async () => {
    api.mockResolvedValue({
      providers: [
        {
          provider: "jira",
          client_id: "cid-1",
          has_secret: true,
          needs_secret: true,
          scope_groups_available: ["jira_software", "confluence"],
          scope_group_scopes: SCOPE_LISTS,
        },
      ],
    });
    apiJSON.mockResolvedValue({ provider: "jira", client_id: "cid-1", scope_groups: ["confluence"] });
    await mount();
    const jira = groupFor("Jira");
    const boxes = jira.querySelectorAll<HTMLInputElement>('input[type="checkbox"]');
    expect(boxes.length).toBe(2);
    expect(jira.textContent).toContain("search:confluence");
    await act(async () => boxes[1].click());
    await act(async () => buttonIn(jira, "保存").click());
    expect(apiJSON).toHaveBeenCalledWith("api/admin/tenants/acme/git-oauth/jira", "PUT", {
      client_id: "cid-1",
      client_secret: "",
      scope_groups: ["confluence"],
    });
  });

  it("shows a stored scope group as ticked", async () => {
    api.mockResolvedValue({
      providers: [
        {
          provider: "jira",
          client_id: "cid-1",
          has_secret: true,
          needs_secret: true,
          scope_groups: ["jira_software"],
          scope_groups_available: ["jira_software"],
        },
      ],
    });
    await mount();
    expect(groupFor("Jira").querySelector<HTMLInputElement>('input[type="checkbox"]')!.checked).toBe(true);
  });

  it("blocks the save when client_id is empty, so no empty row is created", async () => {
    api.mockResolvedValue({
      providers: [{ provider: "github", client_id: "", has_secret: false, needs_secret: false }],
    });
    await mount();
    expect(buttonIn(groupFor("GitHub"), "保存").disabled).toBe(true);
    // An unregistered row gets no delete button (「削除」).
    expect(
      Array.from(document.querySelectorAll("button")).some((b) => (b.textContent || "").includes("削除")),
    ).toBe(false);
  });

  it("names the cause (PUBLIC_BASE_URL unset) when a callback is required but there is no URL", async () => {
    // Staying silent here leaves "registered it, but OAuth fails". Only the operator can fix
    // it; a tenant admin re-entering the settings changes nothing.
    api.mockResolvedValue({
      providers: [{ provider: "bitbucket", client_id: "key-1", has_secret: true, needs_secret: true }],
    });
    await mount();
    expect(groupFor("Bitbucket").querySelector(".admin-hint.admin-hint--warn")).not.toBeNull();
    expect(document.body.textContent).toContain("PUBLIC_BASE_URL");
  });

  it("sends DELETE and reloads on delete", async () => {
    api.mockResolvedValue(LISTED);
    raw.mockResolvedValue({});
    await mount();
    api.mockClear();
    await act(async () => buttonIn(groupFor("Bitbucket"), "削除").click());
    expect(raw).toHaveBeenCalledWith("api/admin/tenants/acme/git-oauth/bitbucket", { method: "DELETE" });
    expect(api).toHaveBeenCalledWith("api/admin/tenants/acme/git-oauth");
  });
});

// Issue #1667: GitHub's card chooses WHICH app — built-in OAuth App, built-in GitHub App, the
// tenant's own, or none — and shows what the tenant's own client_id was detected as.
describe("GitHub app source", () => {
  const github = (over: Record<string, unknown>) => ({
    providers: [{ provider: "github", has_secret: false, needs_secret: false, ...over }],
  });
  const radios = () => Array.from(groupFor("GitHub").querySelectorAll<HTMLInputElement>('input[type="radio"]'));
  const radioLabel = (text: string) =>
    Array.from(groupFor("GitHub").querySelectorAll<HTMLLabelElement>(".gh-src label")).find((l) =>
      (l.textContent || "").includes(text),
    )!;

  it("offers the built-in apps this build carries and saves the choice without a client_id", async () => {
    api.mockResolvedValue(
      github({ source: "builtin_oauth", is_default: true, builtin: { oauth_app: true, github_app: true } }),
    );
    apiJSON.mockResolvedValue({ provider: "github", source: "builtin_app" });
    await mount();
    expect(radios().length).toBe(4);
    expect(groupFor("GitHub").textContent).toContain("（デフォルト）");
    // The default is not a row, so there is nothing to reset.
    expect(buttonIn(groupFor("GitHub"), "デフォルトに戻す")).toBeUndefined();
    // No client_id field unless the tenant's own app is chosen.
    expect(groupFor("GitHub").querySelector('input[type="text"]')).toBeNull();
    await act(async () => radioLabel("組み込みの GitHub App").querySelector("input")!.click());
    await act(async () => buttonIn(groupFor("GitHub"), "保存").click());
    expect(apiJSON).toHaveBeenCalledWith("api/admin/tenants/acme/git-oauth/github", "PUT", { source: "builtin_app" });
  });

  it("hides built-in apps the build lacks, but keeps a selected one visible and disabled", async () => {
    api.mockResolvedValue(github({ source: "builtin_app", builtin: { oauth_app: false, github_app: false } }));
    await mount();
    expect(radioLabel("組み込みの OAuth App")).toBeUndefined();
    const app = radioLabel("組み込みの GitHub App");
    expect(app.querySelector("input")!.disabled).toBe(true);
    expect(groupFor("GitHub").querySelector(".admin-hint.admin-hint--warn")).not.toBeNull();
  });

  it("says when the operator switched the built-in apps off", async () => {
    api.mockResolvedValue(
      github({ source: "custom", client_id: "Iv23x", builtin: { oauth_app: false, github_app: false, off_by_operator: true } }),
    );
    await mount();
    expect(groupFor("GitHub").textContent).toContain("AF_GITHUB_BUILTIN_APPS=off");
  });

  it("sends the tenant's own client_id with its install page, and shows how its kind was learnt", async () => {
    api.mockResolvedValue(
      github({
        source: "custom",
        client_id: "Iv23x",
        app_type: "github_app",
        app_type_by: "prefix",
        install_url: "https://github.com/apps/acme/installations/new",
        builtin: { oauth_app: false, github_app: false },
      }),
    );
    apiJSON.mockResolvedValue({ provider: "github", source: "custom" });
    await mount();
    const gh = groupFor("GitHub");
    expect(gh.textContent).toContain("GitHub App");
    expect(gh.textContent).toContain("推定");
    const [idInput, urlInput] = Array.from(gh.querySelectorAll<HTMLInputElement>('input[type="text"]'));
    // The form edits the app page; the install suffix the server adds is not echoed back.
    expect(urlInput.value).toBe("https://github.com/apps/acme");
    await typeInto(idInput, "Iv23y");
    // The detection belongs to the saved client_id, not to what is being typed.
    expect(groupFor("GitHub").textContent).not.toContain("推定");
    await act(async () => buttonIn(groupFor("GitHub"), "保存").click());
    expect(apiJSON).toHaveBeenCalledWith("api/admin/tenants/acme/git-oauth/github", "PUT", {
      source: "custom",
      client_id: "Iv23y",
      install_url: "https://github.com/apps/acme",
    });
  });

  it("drops an unsaved choice when the row is reset to a default with the same source", async () => {
    const builtin = { oauth_app: true, github_app: true };
    api.mockResolvedValueOnce(github({ source: "builtin_oauth", builtin }));
    raw.mockResolvedValue({});
    await mount();
    await act(async () => radioLabel("使わない").querySelector("input")!.click());
    // After the reset only is_default differs from what the card held.
    api.mockResolvedValueOnce(github({ source: "builtin_oauth", is_default: true, builtin }));
    await act(async () => buttonIn(groupFor("GitHub"), "デフォルトに戻す").click());
    await act(async () => {
      await Promise.resolve();
    });
    expect(radioLabel("組み込みの OAuth App").querySelector("input")!.checked).toBe(true);
    expect(radioLabel("使わない").querySelector("input")!.checked).toBe(false);
  });

  // The names come from the control plane; the prose around them carries none, in either
  // locale, so the two cannot disagree about what the app needs.
  for (const loc of ["en", "ja"] as const) {
    it(`lists each group's scopes in a closed <details>, ${loc}, and keeps names out of the prose`, async () => {
      setLocale(loc);
      api.mockResolvedValue({
        providers: [
          {
            provider: "jira",
            client_id: "cid-1",
            has_secret: true,
            needs_secret: true,
            scope_groups_available: ["jira_software", "confluence"],
            scope_group_scopes: SCOPE_LISTS,
          },
        ],
      });
      await mount();
      const lists = Array.from(document.querySelectorAll<HTMLDetailsElement>("details.admin-scopes"));
      expect(lists.length).toBe(3);
      expect(lists.every((d) => !d.open)).toBe(true);
      const conf = lists[2];
      expect(conf.querySelector("summary")!.textContent).toContain("6");
      expect(Array.from(conf.querySelectorAll("li code")).map((c) => c.textContent)).toEqual([
        ...CONFLUENCE_CLASSIC,
        ...CONFLUENCE_GRANULAR,
      ]);
      expect(conf.querySelectorAll("h5").length).toBe(2);
      expect(lists[1].querySelectorAll("h5").length).toBe(0);
      for (const p of document.querySelectorAll(".admin-hint")) {
        expect(p.textContent).not.toMatch(/[a-z]+:[a-z-]+:(confluence|jira)|read:jira-work|search:confluence/);
      }
    });
  }

  for (const loc of ["en", "ja"] as const) {
    it(`an older control plane without scope_group_scopes still gets the checkbox and a pointer to the guide, ${loc}`, async () => {
      setLocale(loc);
      api.mockResolvedValue({
        providers: [
          {
            provider: "jira",
            client_id: "cid-1",
            has_secret: true,
            needs_secret: true,
            scope_groups_available: ["jira_software", "confluence"],
          },
        ],
      });
      await mount();
      expect(document.querySelectorAll('input[type="checkbox"]').length).toBe(2);
      expect(document.querySelectorAll("details.admin-scopes").length).toBe(0);
      const links = [...document.querySelectorAll<HTMLAnchorElement>("p.admin-hint a")].filter((a) =>
        a.href.includes("/docs/"),
      );
      expect(links.length).toBeGreaterThan(0);
      for (const a of links) {
        expect(a.getAttribute("href")).toBe(
          `https://agent-fleet.org/docs/${loc === "ja" ? "ja/" : ""}admin/access/oauth-apps/`,
        );
        expect(a.target).toBe("_blank");
        expect(a.textContent).toBe(t("tenant.git_oauth_scopes_guide"));
      }
    });
  }
});

// The client_secret and install-page explanations sit behind the ⓘ of their own field
// (docs/CONVENTIONS.md §13), not in a loose caption below it.

// Elements outside `panel` whose text still carries the explanation: a copy left behind as a
// caption or hint next to the field. Ancestors of the panel contain it by construction.
function looseCopies(root: ParentNode, panel: HTMLElement, text: string): Element[] {
  return Array.from(root.querySelectorAll("*")).filter(
    (el) => !el.contains(panel) && !panel.contains(el) && (el.textContent || "").includes(text),
  );
}
describe("moved field explanations", () => {
  // Pairs one input with its ⓘ, checks the panel's text and open/close, and that no copy of the
  // explanation is left outside the panel.
  async function checkPairing(input: HTMLInputElement, labelKey: Parameters<typeof t>[0], hintKey: Parameters<typeof t>[0]) {
    expect(input.labels?.length).toBe(1);
    expect(input.labels![0].textContent).toBe(t(labelKey));
    const row = input.closest(".admin-fld")!;
    const btn = row.querySelector<HTMLButtonElement>("button.ui-field-info")!;
    expect(btn).toBeTruthy();
    const panel = document.getElementById(btn.getAttribute("aria-controls")!)!;
    expect(row.contains(panel)).toBe(true);
    expect(panel.textContent).toBe(t(hintKey));
    expect(panel.hidden).toBe(true);
    // The label belongs to the input: clicking it must not toggle the explanation.
    await act(async () => input.labels![0].click());
    expect(panel.hidden).toBe(true);
    await act(async () => btn.click());
    expect(panel.hidden).toBe(false);
    await act(async () => btn.click());
    expect(panel.hidden).toBe(true);
    // A single ⓘ per field, and no leftover caption repeating the text outside the panel.
    expect(row.querySelectorAll("button.ui-field-info").length).toBe(1);
    expect(row.querySelector(".af-unit")).toBeNull();
    expect(looseCopies(input.closest(".admin-fgroup")!, panel, t(hintKey))).toEqual([]);
  }

  it("pairs the client secret with its own explanation", async () => {
    api.mockResolvedValue(LISTED);
    await mount();
    const secret = groupFor("Bitbucket").querySelector<HTMLInputElement>('input[type="password"]')!;
    expect(secret.id).toBe("oauth-secret-bitbucket");
    await checkPairing(secret, "tenant.git_oauth_bb_secret", "tenant.git_oauth_secret_unit");
  });

  it("pairs the GitHub App install page with its own explanation, and leaves the client_id plain", async () => {
    api.mockResolvedValue({
      providers: [{ provider: "github", source: "custom", client_id: "Iv23x", has_secret: false, needs_secret: false }],
    });
    await mount();
    const gh = groupFor("GitHub");
    const url = gh.querySelector<HTMLInputElement>("#oauth-install-url-github")!;
    expect(url).toBeTruthy();
    await checkPairing(url, "tenant.gh_install_url", "tenant.gh_install_url_unit");
    // The client_id field has no explanation to move, so it draws no ⓘ.
    const [idInput] = Array.from(gh.querySelectorAll<HTMLInputElement>('input[type="text"]'));
    expect(idInput.closest(".admin-fld")!.querySelector("button.ui-field-info")).toBeNull();
  });
});

// The expiry date of a Teams client secret (#6966): shown and marked for the stored secret, and asked
// for again with a new one, because the stored date is the old secret's.
describe("client secret expiry", () => {
  const teams = (over: Record<string, unknown>) => ({
    providers: [{ provider: "teams", client_id: "cid", directory_id: "dir", has_secret: true, needs_secret: true, secret_can_expire: true, secret_rev: "rev-1", ...over }],
  });
  const dateIn = (el: HTMLElement) => el.querySelector<HTMLInputElement>('input[type="date"]');
  const sent = () => apiJSON.mock.calls[0][2] as Record<string, unknown>;

  it("shows the date, and sends it only when it was edited", async () => {
    api.mockResolvedValue(teams({ secret_expires_on: "2028-01-10" }));
    apiJSON.mockResolvedValue({ provider: "teams" });
    await mount();
    const card = groupFor("Microsoft Teams");
    expect(dateIn(card)!.value).toBe("2028-01-10");
    expect(card.querySelector(".admin-hint--warn")?.textContent || "").not.toContain("2028-01-10");
    expect(card.textContent).not.toContain(t("tenant.git_oauth_secret_expires_unknown"));
    await act(async () => buttonIn(card, "保存").click());
    // Another administrator may have entered a date since: an untouched one is not this save's to set.
    expect(sent()).not.toHaveProperty("secret_expires_on");
    await typeInto(dateIn(card)!, "2028-01-20");
    await act(async () => buttonIn(card, "保存").click());
    expect(apiJSON.mock.calls[1][2]).toMatchObject({ client_secret: "", secret_expires_on: "2028-01-20", secret_rev: "rev-1" });
    await typeInto(dateIn(card)!, "");
    await act(async () => buttonIn(card, "保存").click());
    expect(apiJSON.mock.calls[2][2]).toMatchObject({ secret_expires_on: "", secret_rev: "rev-1" });
  });

  it("keeps a date typed for the new secret and one typed for the stored secret apart", async () => {
    api.mockResolvedValue(teams({ secret_expires_on: "2027-01-10" }));
    apiJSON.mockResolvedValue({ provider: "teams" });
    await mount();
    const card = groupFor("Microsoft Teams");
    const secret = card.querySelector<HTMLInputElement>('input[type="password"]')!;
    await typeInto(secret, "new-secret");
    await typeInto(dateIn(card)!, "2029-01-01");
    await typeInto(secret, "");
    expect(dateIn(card)!.value).toBe("2027-01-10");
    await act(async () => buttonIn(card, "保存").click());
    expect(sent()).not.toHaveProperty("secret_expires_on");

    await typeInto(dateIn(card)!, "2027-02-10");
    await typeInto(secret, "new-secret");
    expect(dateIn(card)!.value).toBe("");
    await act(async () => buttonIn(card, "保存").click());
    expect(apiJSON.mock.calls[1][2]).toMatchObject({ client_secret: "new-secret", secret_expires_on: "" });
  });

  it("does not carry a withdrawn secret's date over to the next one", async () => {
    api.mockResolvedValue(teams({ secret_expires_on: "2027-01-10" }));
    apiJSON.mockResolvedValue(teams({}).providers[0]);
    await mount();
    const card = groupFor("Microsoft Teams");
    const secret = card.querySelector<HTMLInputElement>('input[type="password"]')!;
    await typeInto(secret, "second");
    await typeInto(dateIn(card)!, "2029-01-01");
    await typeInto(secret, "");
    await typeInto(secret, "third");
    expect(dateIn(card)!.value).toBe("");
    expect(card.textContent).toContain(t("tenant.git_oauth_secret_expires_new"));
  });

  it("sends an unfinished edit with the secret it was begun for", async () => {
    const jira = { provider: "jira", client_id: "j", has_secret: true, needs_secret: true };
    const list = (over: Record<string, unknown>) => ({ providers: [jira, ...teams(over).providers] });
    api.mockResolvedValueOnce(list({ secret_expires_on: "2027-01-10" }));
    // Somebody replaced the secret; saving the other card reads the list again.
    api.mockResolvedValue(list({ secret_expires_on: "2029-01-01", secret_rev: "rev-2" }));
    apiJSON.mockResolvedValue(jira);
    await mount();
    await typeInto(dateIn(groupFor("Microsoft Teams"))!, "2027-02-10");
    await act(async () => buttonIn(groupFor("Jira"), "保存").click());
    await typeInto(dateIn(groupFor("Microsoft Teams"))!, "2027-02-11");
    await act(async () => buttonIn(groupFor("Microsoft Teams"), "保存").click());
    expect(apiJSON.mock.calls[1][2]).toMatchObject({ secret_expires_on: "2027-02-11", secret_rev: "rev-1" });
  });

  it("says so when an older control plane took the save and dropped the date", async () => {
    api.mockResolvedValue(teams({ secret_expires_on: "2027-01-10" }));
    apiJSON.mockResolvedValue({ provider: "teams", client_id: "cid", directory_id: "dir", has_secret: true, needs_secret: true });
    await mount();
    const card = groupFor("Microsoft Teams");
    const saved = t("admin.saved");
    for (const day of ["2027-02-10", ""]) {
      toast.mockClear();
      await typeInto(dateIn(card)!, day);
      await act(async () => buttonIn(card, "保存").click());
      expect(toast).toHaveBeenCalledWith(t("tenant.git_oauth_secret_expires_not_saved"), { kind: "warn" });
      expect(card.textContent).not.toContain(saved);
    }
    toast.mockClear();
    await act(async () => buttonIn(card, "保存").click());
    expect(toast).not.toHaveBeenCalled();
    expect(card.textContent).toContain(saved);
  });

  it("does not take a half-typed date for a cleared one", async () => {
    api.mockResolvedValue(teams({ secret_expires_on: "2027-01-10" }));
    apiJSON.mockResolvedValue(teams({}).providers[0]);
    await mount();
    const card = groupFor("Microsoft Teams");
    const date = dateIn(card)!;
    // What a browser reports while a part of the date is missing.
    let bad = true;
    Object.defineProperty(date, "validity", { get: () => ({ badInput: bad }) });
    await typeInto(date, "");
    await act(async () => buttonIn(card, "保存").click());
    expect(apiJSON).not.toHaveBeenCalled();
    expect(toast).toHaveBeenCalledWith(t("err.bad_secret_expires_on"), { kind: "warn" });
    bad = false;
    await act(async () => buttonIn(card, "保存").click());
    expect(sent()).toMatchObject({ secret_expires_on: "" });
  });

  it("drops a list read before the save that arrives after it", async () => {
    const before = teams({ secret_expires_on: "2027-01-10" });
    const after = teams({ secret_expires_on: "2029-01-01", secret_rev: "rev-2" });
    api.mockResolvedValueOnce(before);
    await mount();
    let late!: (v: unknown) => void;
    api.mockReturnValueOnce(new Promise((r) => (late = r)));
    await act(async () => useSettingsUI.getState().openTenantSettings("git-oauth", { slug: "acme", app: "teams" }));
    api.mockResolvedValue(after);
    apiJSON.mockResolvedValue(after.providers[0]);
    const card = groupFor("Microsoft Teams");
    await typeInto(card.querySelector<HTMLInputElement>('input[type="password"]')!, "new-secret");
    await typeInto(dateIn(card)!, "2029-01-01");
    await act(async () => buttonIn(card, "保存").click());
    await act(async () => late(before));
    expect(dateIn(card)!.value).toBe("2029-01-01");
    useSettingsUI.getState().closeTenantSettings();
  });

  it("shows what the save stored although the list cannot be read afterwards", async () => {
    api.mockResolvedValueOnce(teams({ secret_expires_on: "2027-01-10", secret_state: "soon" }));
    api.mockRejectedValue(new Error("offline"));
    apiJSON.mockResolvedValue(teams({ secret_expires_on: "2029-01-01", secret_rev: "rev-2" }).providers[0]);
    await mount();
    const card = groupFor("Microsoft Teams");
    await typeInto(card.querySelector<HTMLInputElement>('input[type="password"]')!, "new-secret");
    await typeInto(dateIn(card)!, "2029-01-01");
    await act(async () => buttonIn(card, "保存").click());
    expect(dateIn(card)!.value).toBe("2029-01-01");
    expect(card.textContent).not.toContain("2027-01-10");
    await typeInto(dateIn(card)!, "2029-01-02");
    await act(async () => buttonIn(card, "保存").click());
    expect(apiJSON.mock.calls[1][2]).toMatchObject({ secret_rev: "rev-2" });
  });

  it("reads the card again when the secret was replaced meanwhile", async () => {
    api.mockResolvedValueOnce(teams({ secret_expires_on: "2027-01-10" }));
    api.mockResolvedValue(teams({ secret_expires_on: "2029-01-01", secret_rev: "rev-2" }));
    apiJSON.mockResolvedValue({ error: { code: "secret_changed", message: "changed" } });
    await mount();
    const card = groupFor("Microsoft Teams");
    await typeInto(dateIn(card)!, "2027-02-10");
    await act(async () => buttonIn(card, "保存").click());
    expect(toast).toHaveBeenCalled();
    expect(dateIn(card)!.value).toBe("2029-01-01");
  });

  it("marks a secret that expires soon, has expired or was refused, with a link to the steps", async () => {
    for (const state of ["soon", "expired", "refused"] as const) {
      api.mockResolvedValue(teams({ secret_expires_on: "2027-01-10", secret_state: state }));
      await mount();
      const card = groupFor("Microsoft Teams");
      const want = t(`tenant.git_oauth_secret_${state}`, { date: "2027-01-10" });
      const note = Array.from(card.querySelectorAll(".admin-hint--warn")).find((p) => (p.textContent || "").includes(want));
      expect(note, state).toBeTruthy();
      expect(note!.querySelector("a")!.getAttribute("href")).toContain("/admin/access/oauth-apps/#");
      act(() => root?.unmount());
      host?.remove();
    }
  });

  it("asks for the date of a new secret instead of keeping the old one's", async () => {
    api.mockResolvedValue(teams({ secret_expires_on: "2027-01-10", secret_state: "soon" }));
    apiJSON.mockResolvedValue({ provider: "teams" });
    await mount();
    const card = groupFor("Microsoft Teams");
    const secret = card.querySelector<HTMLInputElement>('input[type="password"]')!;
    await typeInto(secret, "new-secret");
    expect(dateIn(card)!.value).toBe("");
    expect(card.textContent).toContain(t("tenant.git_oauth_secret_expires_new"));
    // Changing one's mind brings the stored date back.
    await typeInto(secret, "");
    expect(dateIn(card)!.value).toBe("2027-01-10");
    await typeInto(secret, "new-secret");
    await typeInto(dateIn(card)!, "2028-02-01");
    expect(card.textContent).not.toContain(t("tenant.git_oauth_secret_expires_new"));
    await act(async () => buttonIn(card, "保存").click());
    expect(sent()).toMatchObject({ client_secret: "new-secret", secret_expires_on: "2028-02-01" });
  });

  it("says when the date is not known, and only for an app whose secret expires", async () => {
    api.mockResolvedValue(teams({}));
    await mount();
    expect(groupFor("Microsoft Teams").textContent).toContain(t("tenant.git_oauth_secret_expires_unknown"));
    act(() => root?.unmount());
    host?.remove();
    api.mockResolvedValue(LISTED);
    await mount();
    expect(dateIn(groupFor("Bitbucket"))).toBeNull();
  });
});
