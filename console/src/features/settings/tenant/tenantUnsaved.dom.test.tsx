// What the tenant's pages report as not saved (the settings screen asks before it leaves such a page).
// Each case changes every field of a form by itself and puts it back, so a field added to one of them
// without being reported fails here.
import { act, useState, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

const slot = (instance_type: string, mem_mib: number) => ({ instance_type, mem_mib, vcpu: 2 });
const classes = [
  { id: "standard", label: "Standard", arch: "x86_64", slots: [slot("m.large", 8192), slot("m.xlarge", 16384)] },
  { id: "arm", label: "Arm", arch: "arm64", slots: [slot("g.large", 8192)] },
];
let sizing: Record<string, unknown> = {};
let github: Record<string, unknown> = {};
const TENANT = {
  slug: "acme", name: "Acme", max_workspaces: 5, max_sessions: 4, memo_run_limit: 2, max_lfs_bytes: 1048576, session_idle_timeout: "30m",
  home_hibernate_after: "14d", auto_join_domains: "@acme.example.com", terminal_history_retention_days: 30, allow_engine_llm: false,
};
const jira = { provider: "jira", client_id: "app", has_secret: true, needs_secret: true, scope_groups: ["confluence"], scope_groups_available: ["jira_software", "confluence"] };
const teams = {
  provider: "teams", client_id: "app", directory_id: "dir", has_secret: true, needs_secret: true, secret_can_expire: true,
  secret_expires_on: "2027-01-10",
};
const idp = {
  id: "idp1", name: "entra", kind: "oidc", issuer: "https://idp.example.com", client_id: "cid", trust: "issuer", allowed_domains: "@acme.example.com",
  status: "active", usable: true, has_secret: true, secret_expires_on: "2027-01-10",
};
const defaults = { agent: "claude", launch: { model: "m", budget_usd: 5 }, repos: ["acme/web"], ops: { grafana_url: "https://g.example.com" } };
const answer = (path: string): unknown => {
  const page = /^api\/admin\/tenants\/acme\/(.*)$/.exec(path)?.[1];
  if (page === "network") return { allowed_cidrs: "192.0.2.0/24", editable: true, your_ip: "192.0.2.1" };
  if (page === "mcp-oauth" || page === "ssh") return { enabled: true, served: true };
  if (page === "slot-class") return { editable: true, slot_class: "arm", classes };
  if (page === "branch-rules") return { rules: [{ name: "{key}" }] };
  if (page === "member-defaults") return { defaults };
  if (page === "git-oauth") return { providers: [jira, teams, { provider: "github", builtin: { oauth_app: true, github_app: true }, ...github }] };
  if (page === "idp") return { providers: [idp] };
  if (page === "members") return { members: [] };
  if (path === "api/admin/providers") return { providers: [] };
  if (path === "api/admin/workspace-sizing") return sizing;
  if (path.includes("/stats")) return { running: false };
  if (path.includes("/sessions")) return { sessions: [] };
  return {};
};
/** From a save on, no read is answered: the page has the answer of the save alone. */
let mute = false;
vi.mock("../../../core/api/client.ts", async (importActual) => ({
  ...(await importActual<typeof import("../../../core/api/client.ts")>()),
  api: (path: string) => (mute ? new Promise(() => {}) : Promise.resolve(answer(path))),
  apiJSON: (path: string, _method: string, body: object) => {
    mute = true;
    const app = [jira, teams].find((a) => path.endsWith("/git-oauth/" + a.provider));
    const defaults = path.endsWith("/member-defaults") && { defaults: body };
    return Promise.resolve({ ...(app ?? (answer(path) as object)), ...body, ...defaults });
  },
}));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => () => {} }));
vi.mock("../../../ui/ConfirmProvider.tsx", () => ({ useConfirm: () => async () => true }));

const { DirtyScope } = await import("../parts/dirtyScope.tsx");
const { t } = await import("../../../lib/i18n/index.ts");
const { TenantLimits } = await import("./tenantScope.tsx");
const { TenantLoginRules } = await import("./tenantLoginRules.tsx");
const { TenantNetworkView } = await import("./tenantNetwork.tsx");
const { TenantMCPOAuthView } = await import("./tenantMCPOAuth.tsx");
const { TenantSSHView } = await import("./tenantSSH.tsx");
const { TenantMachineView } = await import("./tenantMachine.tsx");
const { TenantBranchRulesView } = await import("./tenantBranchRules.tsx");
const { TenantMemberDefaultsPanel } = await import("./tenantMemberDefaults.tsx");
const { TenantGitOAuthView } = await import("./tenantGitOAuth.tsx");
const { TenantSignInMethods } = await import("./tenantSignInMethods.tsx");
const { MembersPanel } = await import("./tenantMembers.tsx");
const { MemberView } = await import("./tenantMemberDetail.tsx");
const { McpAdminForm } = await import("../mcp/mcpAdmin.tsx");
const { emptyTenantForm } = await import("../mcp/mcpWire.ts");
const { WorkspaceMcpForm } = await import("../mcp/WorkspaceMcpForm.tsx");
const { DistributeDialog, IssuerConfirmDialog } = await import("../mcp/mcpTenantCatalog.tsx");

let root: Root;
let host: HTMLDivElement;
let dirty = false;
const onChange = (d: boolean) => {
  dirty = d;
};
const none = () => {};
const settle = () => act(async () => void (await new Promise((r) => setTimeout(r, 0))));
type Field = HTMLInputElement | HTMLTextAreaElement | HTMLSelectElement;
const fields = (within: string) => [...document.querySelectorAll<Field>(["input", "textarea", "select"].map((k) => `${within} ${k}:not(:disabled)`).join())];
const set = (el: Field, value: string) =>
  act(async () => {
    Object.getOwnPropertyDescriptor(Object.getPrototypeOf(el), "value")!.set!.call(el, value);
    el.dispatchEvent(new Event(el instanceof HTMLSelectElement ? "change" : "input", { bubbles: true }));
  });
const click = async (sel: string) => {
  await act(async () => document.querySelector<HTMLElement>(sel)!.click());
  await settle();
};
const name = (el: Field) => el.closest("label, .ssm-fld")?.textContent?.slice(0, 40) || el.getAttribute("aria-label") || el.id;

/** Changes the field at `at`, and answers how to put it back. */
async function change(within: string, at: number): Promise<() => Promise<unknown>> {
  const el = fields(within)[at];
  if (el instanceof HTMLInputElement && el.type === "radio") {
    const group = fields(within).filter((f): f is HTMLInputElement => f instanceof HTMLInputElement && f.name === el.name);
    const was = group.findIndex((r) => r.checked);
    await act(async () => (group.find((r) => !r.checked) ?? el).click());
    return () => act(async () => fields(within).filter((f): f is HTMLInputElement => f instanceof HTMLInputElement && f.name === el.name)[was].click());
  }
  if (el instanceof HTMLInputElement && el.type === "checkbox") {
    await act(async () => el.click());
    return () => act(async () => (fields(within)[at] as HTMLInputElement).click());
  }
  const was = el.value;
  const other =
    el instanceof HTMLSelectElement
      ? [...el.options].find((o) => o.value !== was && !o.disabled)!.value
      : el.type === "date" ? "2028-02-03" : el.type === "number" ? String(Number(was || 0) + 1) : was + "x";
  await set(el, other);
  return () => set(fields(within)[at], was);
}

beforeEach(() => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  dirty = mute = false;
  sizing = {};
  github = { source: "custom", client_id: "gh", install_url: "" };
  host = document.body.appendChild(document.createElement("div"));
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

const MEMBER = { user_key: "ann", email: "ann@example.com", role: "member", status: "active", max_sessions: 2, mem_limit: 4096 * 1048576, disk_gb: 30, slot_class: "arm" };
const memberView = <MemberView slug="acme" member={MEMBER as never} isSuper={false} onChanged={none} onRemoved={none} />;
const pool = { runtime: "ecs-ec2", mem_meaning: "slot", disk_meaning: "home", disk_default_gb: 20, slots: classes[0].slots, slot_classes: classes, default_slot_class: "standard" };
const McpForm = () => {
  const [form, setForm] = useState({ ...emptyTenantForm(), id: "S1", name: "wiki", label: "Wiki", url: "https://mcp.example.com/mcp" });
  return <McpAdminForm form={form} setForm={(f) => f && setForm(f as typeof form)} busy={false} onSave={async () => {}} egress={null} onProposed={none} />;
};
const preset = { redirect_uri: "https://cp.example.com/cb", services: [{ id: "gmail", name: "gmail", url: "https://mail.example.com", read_only: ["r"], standard: ["s"], full: ["f"] }] };

// [page, how many fields it has at least, what draws it, where they are, what opens the form]
const forms: [string, number, ReactNode, string?, string?][] = [
  ["the limits", 20, <TenantLimits slug="acme" tenant={TENANT as never} hasPool onChanged={none} />],
  ["the login rules", 2, <TenantLoginRules slug="acme" tenant={TENANT as never} onChanged={none} />],
  ["the network", 1, <TenantNetworkView slug="acme" />],
  ["MCP sign-in", 1, <TenantMCPOAuthView slug="acme" />],
  ["SSH", 1, <TenantSSHView slug="acme" />],
  ["the machine", 1, <TenantMachineView slug="acme" />],
  ["the branch rules", 1, <TenantBranchRulesView slug="acme" />],
  ["the member defaults", 10, <TenantMemberDefaultsPanel slug="acme" />],
  ["an integration app with an expiry day", 4, <TenantGitOAuthView slug="acme" />, '[data-settings-target="teams"]'],
  ["an integration app with scope groups", 4, <TenantGitOAuthView slug="acme" />, '[data-settings-target="jira"]'],
  ["the GitHub app", 3, <TenantGitOAuthView slug="acme" />, '[data-settings-item="tenant.git-oauth.github"]'],
  ["a sign-in method", 11, <TenantSignInMethods slug="acme" isSuper={false} tenant={TENANT as never} />, ".adm-mcp-form", ".allow-acts button"],
  ["a member's size", 4, memberView, ".limit-edit", ".ws-size-edit"],
  ["an MCP server", 5, <McpForm />],
  ["the Workspace MCP servers", 3, <WorkspaceMcpForm slug="acme" preset={preset as never} rows={[]} onSaved={none} onCancel={none} onConflict={async () => {}} />],
  ["a distribution from the catalog", 2, <DistributeDialog slug="acme" source={{ name: "com.example/mcp", version: "1", remoteIndex: 0 }} taken={[]} onClose={none} onDone={none} />, ".ui-modal"],
  ["the confirmation of an issuer", 1, <IssuerConfirmDialog slug="acme" s={{ id: "S1", name: "wiki" } as never} onClose={none} onDone={none} />, ".ui-modal"],
];

describe("a field that was changed is not saved", () => {
  it.each(forms)("%s", async (_page, least, node, within = "body", opener) => {
    await act(async () => root.render(<DirtyScope onChange={onChange}>{node}</DirtyScope>));
    await settle();
    if (opener) await click(opener);
    expect(dirty).toBe(false);
    const count = fields(within).length;
    expect(count).toBeGreaterThanOrEqual(least);
    // Another kind of sign-in method takes the fields of the first one with it, so that field goes last.
    const kind = fields(within).findIndex((f) => name(f)?.startsWith(t("admin.idp_kind")));
    for (const i of [...Array(count).keys()].sort((a, b) => +(a === kind) - +(b === kind))) {
      const what = `${i}: ${name(fields(within)[i])}`;
      const restore = await change(within, i);
      expect([what, dirty]).toEqual([what, true]);
      await restore();
      expect([what, dirty]).toEqual([what, i === kind]);
    }
  });

  it.each([
    ["machine", 1],
    ["disk", 1],
    ["sessions", 2],
  ])("a member's %s where the pool has slots", async (row, least) => {
    sizing = pool;
    await act(async () => root.render(<DirtyScope onChange={onChange}>{memberView}</DirtyScope>));
    await settle();
    await click(`[data-limit="${row}"] .ws-size-edit`);
    expect(dirty).toBe(false);
    expect(fields(".limit-edit").length).toBeGreaterThanOrEqual(least);
    for (let i = 0; i < fields(".limit-edit").length; i++) {
      const restore = await change(".limit-edit", i);
      expect(dirty).toBe(true);
      await restore();
      expect(dirty).toBe(false);
    }
  });

  // jsdom, like a browser, reads "" from a number field that holds "1e".
  it.each(["workspaces", "sessions", "repositories", "lfs", "workspace-memory", "token-days"])("an unfinished number in the limits, where zero is stored: %s", async (item) => {
    await act(async () => root.render(<DirtyScope onChange={onChange}><TenantLimits slug="acme" tenant={{ slug: "acme", name: "Acme" } as never} hasPool onChanged={none} /></DirtyScope>));
    const field = () => document.querySelector<HTMLInputElement>(`[data-settings-item="tenant.limits.${item}"] input`)!;
    expect([field().value, dirty]).toEqual(["0", false]);
    await set(field(), "1e");
    expect([field().value, dirty]).toEqual(["", true]);
    await set(field(), "0");
    expect(dirty).toBe(false);
  });

  it("a member to add, but not the role left chosen after one was added", async () => {
    await act(async () => root.render(<DirtyScope onChange={onChange}><MembersPanel slug="acme" isSuper onOpenMember={none} /></DirtyScope>));
    await settle();
    for (const [i, reported] of [[0, true], [1, true], [2, false]] as const) {
      const restore = await change(".add-member", i);
      expect(dirty).toBe(reported);
      await restore();
      expect(dirty).toBe(false);
    }
  });
});

// The forms that stay on the page after a save; the others close.
describe("a form that was saved has nothing unsaved, before anything is read again", () => {
  const stays = ["the limits", "the login rules", "the network", "MCP sign-in", "SSH", "the machine", "the branch rules", "the member defaults", "an integration app with an expiry day", "an integration app with scope groups", "the GitHub app"];
  it.each(stays)("%s", async (page) => {
    const [, , node, within = "body"] = forms.find(([p]) => p === page)!;
    await act(async () => root.render(<DirtyScope onChange={onChange}>{node}</DirtyScope>));
    await settle();
    const restore = page === "the branch rules" ? null : await change(within, 0);
    if (!restore) await set(fields(within)[0], '[{"name":"x"}]');
    expect(dirty).toBe(true);
    await click(`${within} button.primary`);
    expect([mute, dirty]).toEqual([true, false]);
    // The value from before the save is no longer the stored one.
    if (!restore) return;
    await restore();
    expect(dirty).toBe(true);
  });

  // What a save sends does not differ, so neither before one nor after it is there anything to lose.
  it.each([
    ["an integration app with an expiry day", 0, "app "],
    ["an integration app with an expiry day", 1, " dir"],
    ["the GitHub app", 4, " gh"],
    ["the GitHub app", 5, "https://github.com/apps/acme "],
    ["the login rules", 0, "@acme.example.com "],
    ["the limits", 0, "05"],
    ["the limits", "sessions", "30m "],
  ])("%s: field %s, typed as '%s'", async (page, at, text) => {
    github = { ...github, install_url: "https://github.com/apps/acme" };
    const [, , node, within = "body"] = forms.find(([p]) => p === page)!;
    await act(async () => root.render(<DirtyScope onChange={onChange}>{node}</DirtyScope>));
    await settle();
    const field = () => (typeof at === "number" ? fields(within)[at] : fields(within).find((f) => f.value.trim() === "30m")!);
    const was = field().value;
    expect([was, was === text]).toEqual([String(typeof at === "number" && page === "the limits" ? +text : text.trim()), false]);
    await set(field(), text);
    expect(dirty).toBe(false);
    await click(`${within} button.primary`);
    expect([mute, dirty]).toEqual([true, false]);
    await set(field(), was);
    expect(dirty).toBe(false);
    await set(field(), was + "1");
    expect(dirty).toBe(true);
  });
});
