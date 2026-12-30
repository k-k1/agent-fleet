// The role an entry names is the one its page draws it for: the search will leave out what the
// reader cannot see, so an entry marked for the wrong role would be offered and lead nowhere.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, describe, expect, it, vi } from "vitest";

const IDP = { id: "idp1", provider_id: "t:sales:entra", name: "entra", issuer: "https://login.example.com", client_id: "cid", trust: "issuer", allowed_domains: "", status: "pending", usable: false };

const app = (provider: string) => ({ provider, client_id: "cid", has_secret: true, needs_secret: true, redirect_uri: "https://af.example/cb" });
const ANSWERS: [end: string, answer: object][] = [
  ["/idp", { providers: [IDP] }],
  ["/git-oauth", { providers: ["github", "bitbucket", "jira", "teams"].map(app) }],
  ["/engine-access", { roles: ["llm", "image"].map((role) => ({ role, tenant_allowed: true, members_only: true })), members: [] }],
  ["/member-defaults", { defaults: { agent: "claude", launch: {}, repos: [], ops: {} } }],
];

vi.mock("../../../core/api/client.ts", () => ({
  api: (path: string) => Promise.resolve(ANSWERS.find(([end]) => path.endsWith(end))?.[1] ?? {}),
  apiJSON: () => Promise.resolve({}),
  rawJSON: () => Promise.resolve(new Response("")),
  errText: (e: { message?: string }) => e?.message || "",
  rel: (p: string) => p,
  getTenant: () => "",
  getUser: () => "",
  setTenant: () => {},
  setUser: () => {},
  isTransientErr: () => false,
}));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));

import { TenantScopeBody } from "../tenant/tenantScope.tsx";
import { t } from "../../../lib/i18n/index.ts";
import { TENANT_ITEMS } from "./tenant.ts";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let root: Root | null = null;

afterEach(() => {
  act(() => root?.unmount());
  root = null;
  document.body.replaceChildren();
});

/** The ids on the page. `inAdmin` is a tenant opened in Admin, on a deployment with a slot pool. */
async function drawn(section: string, isSuper: boolean, inAdmin: boolean): Promise<Set<string>> {
  const host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
  await act(async () => {
    root!.render(
      <TenantScopeBody
        slug="sales"
        tenant={{ slug: "sales", name: "Sales", users: 0, running: 0 }}
        section={section}
        isSuper={isSuper}
        hasPool={inAdmin}
        member={null}
        onOpenMember={() => {}}
        onCloseMember={() => {}}
        onChanged={() => {}}
        onDeleted={inAdmin ? () => {} : undefined}
      />,
    );
  });
  await act(async () => {
    await Promise.resolve();
  });
  return new Set([...host.querySelectorAll("[data-settings-item]")].map((e) => e.getAttribute("data-settings-item")!));
}

const SECTIONS = ["limits", "rules", "signin"];
const ofOperator = (section: string) => TENANT_ITEMS.filter((i) => i.section === section && i.role === "super_admin");

describe.each(SECTIONS)("the %s page of a tenant", (section) => {
  it("keeps the deployment administrator's entries from a tenant administrator", async () => {
    const ids = await drawn(section, false, false);
    expect(ofOperator(section).filter((i) => ids.has(i.id)).map((i) => i.id)).toEqual([]);
  });

  it("draws them for a deployment administrator, and Admin's own only there", async () => {
    const inSettings = await drawn(section, true, false);
    expect(ofOperator(section).filter((i) => inSettings.has(i.id) === !!i.adminOnly).map((i) => i.id)).toEqual([]);
    act(() => root!.unmount());
    const inAdmin = await drawn(section, true, true);
    expect(ofOperator(section).filter((i) => !inAdmin.has(i.id)).map((i) => i.id)).toEqual([]);
  });
});

// The coverage test reads the source, where `ops-${k}` could be any id. Only the page tells which.
describe.each(["rules", "signin", "git-oauth", "engine-access", "member-defaults"])("the %s page of a tenant", (section) => {
  it("draws a tenant administrator's entries under their ids, each on the element with its label", async () => {
    const ids = await drawn(section, false, false);
    const own = TENANT_ITEMS.filter((i) => i.section === section && i.role === "tenant_admin");
    expect(own.length).toBeGreaterThan(1);
    expect(own.filter((i) => !ids.has(i.id)).map((i) => i.id)).toEqual([]);
    for (const i of own) {
      const el = document.querySelector(`[data-settings-item="${i.id}"]`)!;
      const label = typeof i.label === "string" ? t(i.label) : i.label.name;
      expect(`${el.textContent} ${el.getAttribute("aria-label")}`, i.id).toContain(label);
    }
  });
});
