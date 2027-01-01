// Editing a profile or a host in place (#1409): the row's Edit opens the form pre-filled and
// saves through PUT on the same id, so the hosts that use a profile keep pointing at it.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { renderToStaticMarkup } from "react-dom/server";
import type { ReactNode } from "react";

type Json = Record<string, unknown>;
const gets: string[] = [];
const writes: { path: string; method: string; body: Json }[] = [];
const toasts: string[] = [];
const confirms: Json[] = [];
let profiles: Json[] = [];
let hosts: Json[] = [];
let writeReply: { ok: boolean; status: number; body: unknown } = { ok: true, status: 200, body: {} };
let confirmAnswer = false;
let states: Json[] = [];
// When set, the next write waits for release() before it answers.
let hold: { release: () => void } | null = null;
let profilesGate: Promise<void> | null = null;
let delHold: { release: () => void } | null = null;
// List GETs that reject (the paths).
const failGet = new Set<string>();
let delReply: { ok: boolean; status: number; body: unknown } = { ok: true, status: 204, body: null };

vi.mock("../../../core/api/client.ts", () => ({
  getTenant: () => "",
  api: vi.fn(async (path: string) => {
    gets.push(path);
    if (failGet.has(path)) throw new Error("HTTP 502");
    if (path === "api/ssm/profiles") {
      if (profilesGate) await profilesGate;
      return profiles;
    }
    if (path === "api/ssm/hosts") return hosts;
    if (path === "api/aws-login/profiles") return { profiles: states };
    if (path === "api/aws-login") return { requests: [] };
    if (path.includes("/attempts/")) return { phase: "done" };
    return {};
  }),
  apiJSON: vi.fn(async () => ({ attempt: "a1" })),
  raw: vi.fn(async (path: string) => {
    if (delHold) await new Promise<void>((r) => (delHold!.release = r));
    if (!delReply.ok) return { ok: false, status: delReply.status, json: async () => delReply.body };
    const id = decodeURIComponent(path.split("/").pop() || "");
    if (path.startsWith("api/ssm/profiles/")) profiles = profiles.filter((p) => p.id !== id);
    if (path.startsWith("api/ssm/hosts/")) hosts = hosts.filter((h) => h.id !== id);
    return { ok: true, status: 204 };
  }),
  rawJSON: vi.fn(async (path: string, method: string, body: Json) => {
    writes.push({ path, method, body });
    if (hold) await new Promise<void>((r) => (hold!.release = r));
    return { ok: writeReply.ok, status: writeReply.status, json: async () => writeReply.body };
  }),
}));
vi.mock("../../../ui/ToastProvider.tsx", () => ({ useToast: () => (m: string) => toasts.push(m) }));
vi.mock("../../../ui/ConfirmProvider.tsx", () => ({
  useConfirm: () => (o: Json) => {
    confirms.push(o);
    return Promise.resolve(confirmAnswer);
  },
}));

const { SsmTestPages } = await import("../../../test/SsmTestPages.tsx");
const { awsProfileName } = await import("./AwsProfiles.tsx");
const { resetReloginMarks } = await import("./reloginMarks.ts");
const { t } = await import("../../../lib/i18n/index.ts");
const { useAwsLoginStore } = await import("../../awslogin/store.ts");

const prod: Json = {
  id: "p1",
  name: "prod",
  label: "prod",
  accountId: "123456789012",
  roleName: "Dev",
  startUrl: "https://example.awsapps.com/start",
  ssoRegion: "ap-northeast-1",
  region: "",
};
const stg: Json = { ...prod, id: "p2", name: "stg", label: "stg" };
const web: Json = { id: "h1", alias: "web-01", profileId: "p1", instanceId: "i-0123456789abcdef0", documentName: "", region: "" };

let root: Root | null = null;
let host: HTMLDivElement;

async function mount(): Promise<void> {
  await act(async () => root!.render(<SsmTestPages />));
  await act(async () => {});
}

const sections = () => Array.from(host.querySelectorAll<HTMLElement>("section.ds-group"));
const rows = (sec: number) => Array.from(sections()[sec].querySelectorAll<HTMLElement>("li.ssm-item"));

function btn(scope: HTMLElement, label: string): HTMLButtonElement {
  const b = Array.from(scope.querySelectorAll("button")).find((x) => x.textContent?.trim() === label);
  if (!b) throw new Error(`no button "${label}" in: ${scope.textContent}`);
  return b as HTMLButtonElement;
}

// The input in the open form whose placeholder is ph.
function input(ph: string): HTMLInputElement {
  const el = host.querySelector<HTMLInputElement>(`.ssm-frm input[placeholder="${ph}"]`);
  if (!el) throw new Error(`no input "${ph}"`);
  return el;
}

async function type(el: HTMLInputElement | HTMLSelectElement, value: string): Promise<void> {
  const proto = el instanceof HTMLSelectElement ? HTMLSelectElement.prototype : HTMLInputElement.prototype;
  await act(async () => {
    Object.getOwnPropertyDescriptor(proto, "value")!.set!.call(el, value);
    el.dispatchEvent(new Event(el instanceof HTMLSelectElement ? "change" : "input", { bubbles: true }));
  });
}

async function click(b: HTMLButtonElement): Promise<void> {
  await act(async () => b.click());
  await act(async () => {});
}

beforeEach(() => {
  gets.length = 0;
  writes.length = 0;
  toasts.length = 0;
  confirms.length = 0;
  useAwsLoginStore.getState().reset(); // no list carried over from an earlier test
  profiles = [prod, stg];
  hosts = [web];
  writeReply = { ok: true, status: 200, body: {} };
  confirmAnswer = false;
  states = [];
  hold = null;
  profilesGate = null;
  delHold = null;
  failGet.clear();
  delReply = { ok: true, status: 204, body: null };
  resetReloginMarks();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});

afterEach(async () => {
  await act(async () => root?.unmount());
  root = null;
  host.remove();
});

describe("AWS profiles and SSM hosts, profile Edit", () => {
  it("opens the form pre-filled and saves through PUT on the same id", async () => {
    await mount();
    await click(btn(rows(0)[0], t("ssm.edit")));
    expect(input("my-profile").value).toBe("prod");
    expect(input("https://my-company.awsapps.com/start").value).toBe("https://example.awsapps.com/start");
    expect(input("AdministratorAccess").value).toBe("Dev");
    // The add toggle is gone while a row is being edited: the two forms share one state.
    expect(sections()[0].textContent).not.toContain(t("ssm.add_profile"));

    await type(input("AdministratorAccess"), " Admin ");
    await type(input("https://my-company.awsapps.com/start"), "https://example.awsapps.com/start/#/console");
    gets.length = 0;
    await click(btn(sections()[0], t("common.save")));
    expect(writes).toEqual([
      {
        path: "api/ssm/profiles/p1",
        method: "PUT",
        body: {
          label: "prod",
          startUrl: "https://example.awsapps.com/start/#/console",
          ssoRegion: "ap-northeast-1",
          accountId: "123456789012",
          roleName: "Admin",
          region: "",
          confirmBeforeUse: false,
          modelRoute: false,
        },
      },
    ]);
    expect(host.querySelector(".ssm-frm")).toBeNull();
    expect(gets).toContain("api/ssm/profiles");
  });

  it("keeps Save off while a required field is invalid, and keeps the form when the CP refuses", async () => {
    await mount();
    await click(btn(rows(0)[0], t("ssm.edit")));
    const save = () => btn(sections()[0], t("common.save"));
    await type(input("https://my-company.awsapps.com/start"), "http://example.awsapps.com/start");
    expect(save().disabled).toBe(true);
    await type(input("https://my-company.awsapps.com/start"), "https://example.awsapps.com/start");
    await type(input("my-profile"), "   ");
    expect(save().disabled).toBe(true);
    await type(input("my-profile"), "prod");
    expect(save().disabled).toBe(false);

    writeReply = { ok: false, status: 400, body: { error: { code: "bad_region", message: "ssoRegion is required" } } };
    await click(save());
    expect(writes.map((w) => w.method)).toEqual(["PUT"]);
    expect(toasts).toEqual([t("ssm.save_failed_http", { status: 400, detail: " — ssoRegion is required" })]);
    expect(input("my-profile").value).toBe("prod");
  });

  it("cancel writes nothing and the next Edit starts from the saved row again", async () => {
    await mount();
    await click(btn(rows(0)[0], t("ssm.edit")));
    await type(input("AdministratorAccess"), "Changed");
    await click(btn(sections()[0], t("common.cancel")));
    expect(writes).toEqual([]);
    expect(host.querySelector(".ssm-frm")).toBeNull();
    expect(rows(0)[0].textContent).toContain("Dev");
    await click(btn(rows(0)[0], t("ssm.edit")));
    expect(input("AdministratorAccess").value).toBe("Dev");
  });

  it("warns when the edit renames the workspace profile or moves it to another portal", async () => {
    await mount();
    await click(btn(rows(0)[0], t("ssm.edit")));
    const warn = () => host.querySelector(".ssm-edit-warn")?.textContent ?? null;
    expect(warn()).toBeNull();
    await type(input("my-profile"), "prod app");
    expect(warn()).toBe(t("ssm.edit_rename_warn", { from: "prod", to: "prod-app" }));
    await type(input("my-profile"), "prod");
    await type(input("https://my-company.awsapps.com/start"), "https://other.awsapps.com/start");
    expect(warn()).toBe(t("ssm.edit_portal_warn"));
  });

  it("does not offer to delete a profile its hosts use, and names them", async () => {
    hosts = [web, { ...web, id: "h2", alias: "db-01" }];
    confirmAnswer = true;
    const del = vi.mocked((await import("../../../core/api/client.ts")).raw);
    del.mockClear();
    await mount();
    await click(btn(rows(0)[0], t("common.delete")));
    expect(toasts).toEqual([t("ssm.profile_in_use", { n: 2, hosts: "web-01, db-01" })]);
    expect(confirms).toEqual([]);
    expect(del).not.toHaveBeenCalled();
    expect(rows(0).length).toBe(2);
    await click(btn(rows(0)[1], t("common.delete")));
    expect(confirms.map((c) => c.body)).toEqual([t("ssm.profile_del_body")]);
  });

  it("refetches the hosts when it refuses locally, so a profile freed elsewhere can then be deleted", async () => {
    confirmAnswer = true;
    const del = vi.mocked((await import("../../../core/api/client.ts")).raw);
    del.mockClear();
    await mount();
    // Another tab moves web-01 off p1 after this page loaded.
    hosts = [];
    gets.length = 0;
    await click(btn(rows(0)[0], t("common.delete")));
    expect(toasts).toEqual([t("ssm.profile_in_use", { n: 1, hosts: "web-01" })]);
    expect(del).not.toHaveBeenCalled();
    expect(gets).toContain("api/ssm/hosts");
    await click(btn(rows(0)[0], t("common.delete")));
    expect(confirms.map((c) => c.body)).toEqual([t("ssm.profile_del_body")]);
    expect(del).toHaveBeenCalledWith("api/ssm/profiles/p1", { method: "DELETE" });
    await settle();
    expect(rows(0).map((r) => r.querySelector(".ssm-alias")?.textContent)).toEqual(["stg"]);
  });

  // The server is the one that decides: a host saved elsewhere since this page loaded holds
  // the profile, and the 409 names it and makes the page fetch it.
  it("shows the server's in-use refusal and fetches the host list it was missing", async () => {
    confirmAnswer = true;
    await mount();
    delReply = {
      ok: false,
      status: 409,
      body: { error: { code: "ssm_profile_in_use", message: "the profile is used by 1 host(s): new-01" }, hosts: ["new-01"] },
    };
    hosts = [web, { ...web, id: "h2", alias: "new-01", profileId: "p2" }];
    gets.length = 0;
    await click(btn(rows(0)[1], t("common.delete")));
    expect(toasts).toEqual([t("ssm.profile_in_use", { n: 1, hosts: "new-01" })]);
    expect(gets).toContain("api/ssm/hosts");
    expect(rows(0).length).toBe(2);
    // Known now, so the next press is refused without asking.
    toasts.length = 0;
    hosts = [web, { ...web, id: "h2", alias: "new-01", profileId: "p2" }];
    await click(btn(rows(0)[1], t("common.delete")));
    expect(confirms.length).toBe(1);
    expect(toasts).toEqual([t("ssm.profile_in_use", { n: 1, hosts: "new-01" })]);
  });
});

describe("AWS profiles and SSM hosts, host Edit", () => {
  it("saves the edited host through PUT, including a new profile", async () => {
    await mount();
    await click(btn(rows(1)[0], t("ssm.edit")));
    const sel = host.querySelector<HTMLSelectElement>(".ssm-frm select")!;
    expect(sel.value).toBe("p1");
    expect(input("admin@web-01").value).toBe("web-01");
    await type(sel, "p2");
    await type(input("i-0123456789abcdef0"), "i-0fedcba9876543210");
    await click(btn(sections()[1], t("common.save")));
    expect(writes).toEqual([
      {
        path: "api/ssm/hosts/h1",
        method: "PUT",
        body: { alias: "web-01", profileId: "p2", instanceId: "i-0fedcba9876543210", documentName: "", region: "" },
      },
    ]);
    expect(host.querySelector(".ssm-frm")).toBeNull();
  });

  it("marks a host whose profile is gone and makes its edit pick one before saving", async () => {
    hosts = [{ ...web, profileId: "deleted" }];
    await mount();
    expect(rows(1)[0].querySelector(".ssm-missing")?.textContent).toBe(t("ssm.profile_missing"));
    await click(btn(rows(1)[0], t("ssm.edit")));
    const save = () => btn(sections()[1], t("common.save"));
    expect(host.querySelector<HTMLSelectElement>(".ssm-frm select")!.value).toBe("");
    expect(save().disabled).toBe(true);
    await type(host.querySelector<HTMLSelectElement>(".ssm-frm select")!, "p1");
    await click(save());
    expect(writes[0].body.profileId).toBe("p1");
  });

  it("cancel writes nothing", async () => {
    await mount();
    await click(btn(rows(1)[0], t("ssm.edit")));
    await type(input("admin@web-01"), "renamed");
    await click(btn(sections()[1], t("common.cancel")));
    expect(writes).toEqual([]);
    expect(rows(1)[0].textContent).toContain("web-01");
  });
});

// Lets pending promises (a held write, a reload) settle inside act.
async function settle(): Promise<void> {
  for (let i = 0; i < 5; i++) await act(async () => {});
}

const disabled = (el: Element | null) => !!el && el.matches(":disabled");

describe("AWS profiles and SSM hosts, edit state stays consistent", () => {
  it("deleting the profile being edited closes its form and brings Add back", async () => {
    profiles = [prod];
    hosts = [];
    confirmAnswer = true;
    await mount();
    await click(btn(rows(0)[0], t("ssm.edit")));
    await click(btn(rows(0)[0], t("common.delete")));
    await settle();
    expect(rows(0)).toEqual([]);
    expect(host.querySelector(".ssm-frm")).toBeNull();
    btn(sections()[0], t("ssm.add_profile"));
  });

  it("deleting the host being edited closes its form and brings Add back", async () => {
    confirmAnswer = true;
    await mount();
    await click(btn(rows(1)[0], t("ssm.edit")));
    await click(btn(rows(1)[0], t("common.delete")));
    await settle();
    expect(rows(1)).toEqual([]);
    expect(host.querySelector(".ssm-frm")).toBeNull();
    btn(sections()[1], t("ssm.add_host"));
  });

  it("locks the profile form and the other rows while a PUT is in flight", async () => {
    await mount();
    await click(btn(rows(0)[0], t("ssm.edit")));
    await type(input("AdministratorAccess"), "Admin");
    hold = { release: () => {} };
    await click(btn(sections()[0], t("common.save")));
    expect(writes.length).toBe(1);
    expect(disabled(input("AdministratorAccess"))).toBe(true);
    expect(btn(sections()[0], t("common.cancel")).disabled).toBe(true);
    expect(btn(rows(0)[1], t("ssm.edit")).disabled).toBe(true);
    expect(btn(rows(0)[1], t("common.delete")).disabled).toBe(true);
    expect(btn(rows(0)[0], t("common.delete")).disabled).toBe(true);
    // A login begun now would be for the portal the CP still holds.
    expect(btn(rows(0)[0], t("ssm.login")).disabled).toBe(true);
    expect(btn(rows(0)[1], t("ssm.login")).disabled).toBe(true);
    // A click on a disabled control does nothing: no second form, no delete prompt.
    await click(btn(rows(0)[1], t("ssm.edit")));
    await click(btn(rows(0)[1], t("common.delete")));
    expect(confirms).toEqual([]);
    expect(input("AdministratorAccess").value).toBe("Admin");
    hold.release();
    await settle();
    expect(host.querySelector(".ssm-frm")).toBeNull();
    expect(btn(rows(0)[1], t("ssm.edit")).disabled).toBe(false);
  });

  it("locks the host form and the other rows while a PUT is in flight", async () => {
    hosts = [web, { ...web, id: "h2", alias: "web-02" }];
    await mount();
    await click(btn(rows(1)[0], t("ssm.edit")));
    hold = { release: () => {} };
    await click(btn(sections()[1], t("common.save")));
    expect(disabled(input("admin@web-01"))).toBe(true);
    expect(disabled(host.querySelector(".ssm-frm select"))).toBe(true);
    expect(btn(sections()[1], t("common.cancel")).disabled).toBe(true);
    expect(btn(rows(1)[1], t("ssm.edit")).disabled).toBe(true);
    expect(btn(rows(1)[1], t("common.delete")).disabled).toBe(true);
    hold.release();
    await settle();
    expect(host.querySelector(".ssm-frm")).toBeNull();
  });

  it("drops a host's picked profile when that profile is deleted while the form is open", async () => {
    confirmAnswer = true;
    hosts = [web, { ...web, id: "h2", alias: "web-02" }];
    await mount();
    await click(btn(rows(1)[0], t("ssm.edit")));
    expect(host.querySelector<HTMLSelectElement>(".ssm-frm select")!.value).toBe("p1");
    // Picked in the open form only, so no saved host holds it and its delete goes through.
    await type(host.querySelector<HTMLSelectElement>(".ssm-frm select")!, "p2");
    // Deleted in another tab; the page reads its lists again after a host is deleted.
    profiles = [prod];
    await click(btn(rows(1)[1], t("common.delete")));
    await settle();
    expect(host.querySelector<HTMLSelectElement>(".ssm-frm select")!.value).toBe("");
    expect(btn(sections()[1], t("common.save")).disabled).toBe(true);
  });

  it("keeps a host's Save off until the profile list has loaded", async () => {
    let open = () => {};
    profilesGate = new Promise<void>((r) => (open = r));
    await mount();
    await click(btn(rows(1)[0], t("ssm.edit")));
    expect(btn(sections()[1], t("common.save")).disabled).toBe(true);
    open();
    await settle();
    expect(host.querySelector<HTMLSelectElement>(".ssm-frm select")!.value).toBe("p1");
    expect(btn(sections()[1], t("common.save")).disabled).toBe(false);
  });
});

describe("AWS profiles and SSM hosts, delete while editing", () => {
  it("holds the profile section still while a DELETE is out, then closes only the deleted row's form", async () => {
    confirmAnswer = true;
    hosts = [];
    await mount();
    await click(btn(rows(0)[0], t("ssm.edit")));
    delHold = { release: () => {} };
    await click(btn(rows(0)[0], t("common.delete")));
    expect(btn(rows(0)[1], t("ssm.edit")).disabled).toBe(true);
    expect(btn(rows(0)[1], t("common.delete")).disabled).toBe(true);
    expect(btn(rows(0)[1], t("ssm.login")).disabled).toBe(true);
    expect(disabled(input("my-profile"))).toBe(true);
    await click(btn(rows(0)[1], t("ssm.edit")));
    expect(input("my-profile").value).toBe("prod");
    delHold.release();
    await settle();
    expect(rows(0).map((r) => r.querySelector(".ssm-alias")?.textContent)).toEqual(["stg"]);
    expect(host.querySelector(".ssm-frm")).toBeNull();
    // Now B can be edited, and nothing from A's delete closes it.
    await click(btn(rows(0)[0], t("ssm.edit")));
    await type(input("AdministratorAccess"), "Draft");
    await settle();
    expect(input("AdministratorAccess").value).toBe("Draft");
  });

  it("holds the host section still while a DELETE is out", async () => {
    confirmAnswer = true;
    hosts = [web, { ...web, id: "h2", alias: "web-02" }];
    await mount();
    await click(btn(rows(1)[0], t("ssm.edit")));
    delHold = { release: () => {} };
    await click(btn(rows(1)[0], t("common.delete")));
    expect(btn(rows(1)[1], t("ssm.edit")).disabled).toBe(true);
    expect(btn(rows(1)[1], t("common.delete")).disabled).toBe(true);
    expect(disabled(input("admin@web-01"))).toBe(true);
    delHold.release();
    await settle();
    expect(rows(1).map((r) => r.querySelector(".ssm-alias")?.textContent)).toEqual(["web-02"]);
    expect(host.querySelector(".ssm-frm")).toBeNull();
    await click(btn(rows(1)[0], t("ssm.edit")));
    await type(input("admin@web-01"), "draft");
    await settle();
    expect(input("admin@web-01").value).toBe("draft");
  });

  it("a refused profile DELETE keeps the row, its draft and its relogin mark, and says why", async () => {
    confirmAnswer = true;
    hosts = [];
    await mount();
    await click(btn(rows(0)[0], t("ssm.edit")));
    await type(input("https://my-company.awsapps.com/start"), "https://other.awsapps.com/start");
    await click(btn(sections()[0], t("common.save")));
    await settle();
    expect(rows(0)[0].querySelector(".ssm-login-state")?.textContent).toBe(t("ssm.state_relogin"));
    await click(btn(rows(0)[0], t("ssm.edit")));
    await type(input("AdministratorAccess"), "Draft");
    delReply = { ok: false, status: 500, body: { error: { code: "internal", message: "db down" } } };
    await click(btn(rows(0)[0], t("common.delete")));
    await settle();
    expect(toasts).toEqual([t("ssm.delete_failed_http", { status: 500, detail: " — db down" })]);
    expect(input("AdministratorAccess").value).toBe("Draft");
    expect(disabled(input("AdministratorAccess"))).toBe(false);
    expect(rows(0)[0].querySelector(".ssm-login-state")?.textContent).toBe(t("ssm.state_relogin"));
  });

  it("a refused host DELETE keeps the row and its draft, and says why", async () => {
    confirmAnswer = true;
    await mount();
    await click(btn(rows(1)[0], t("ssm.edit")));
    await type(input("admin@web-01"), "draft");
    delReply = { ok: false, status: 403, body: null };
    await click(btn(rows(1)[0], t("common.delete")));
    await settle();
    expect(toasts).toEqual([t("ssm.delete_failed_http", { status: 403, detail: "" })]);
    expect(input("admin@web-01").value).toBe("draft");
    expect(btn(sections()[1], t("common.cancel")).disabled).toBe(false);
  });
});

describe("AWS profiles and SSM hosts, list refresh failures", () => {
  it("keeps a profile draft when the profile list fails to refresh", async () => {
    await mount();
    await click(btn(rows(0)[0], t("ssm.edit")));
    await type(input("AdministratorAccess"), "Draft");
    failGet.add("api/ssm/profiles");
    delReply = { ok: false, status: 409, body: { error: { code: "ssm_profile_in_use", message: "in use" }, hosts: ["new-01"] } };
    confirmAnswer = true;
    await click(btn(rows(0)[1], t("common.delete"))); // refused, and the lists are read again
    await settle();
    expect(input("AdministratorAccess").value).toBe("Draft");
    expect(rows(0).length).toBe(2);
    expect(sections()[0].querySelector(".ssm-load-err")?.textContent).toBe(t("ssm.refresh_failed", { msg: "HTTP 502" }));
    // The next good refresh clears the notice.
    failGet.clear();
    await click(btn(rows(0)[1], t("ssm.edit")));
    await click(btn(sections()[0], t("common.save")));
    await settle();
    expect(sections()[0].querySelector(".ssm-load-err")).toBeNull();
  });

  it("keeps a host draft when the host list fails to refresh", async () => {
    hosts = [web, { ...web, id: "h2", alias: "web-02" }];
    await mount();
    await click(btn(rows(1)[0], t("ssm.edit")));
    await type(input("admin@web-01"), "draft");
    failGet.add("api/ssm/hosts");
    confirmAnswer = true;
    await click(btn(rows(1)[1], t("common.delete")));
    await settle();
    expect(input("admin@web-01").value).toBe("draft");
    expect(sections()[1].querySelector(".ssm-load-err")?.textContent).toBe(t("ssm.refresh_failed", { msg: "HTTP 502" }));
  });

  it("tells a failed first load apart from an empty list", async () => {
    failGet.add("api/ssm/profiles");
    hosts = [];
    await mount();
    expect(sections()[0].querySelector(".ssm-load-err")?.textContent).toBe(t("ssm.load_failed", { msg: "HTTP 502" }));
    expect(sections()[0].textContent).not.toContain(t("ssm.profile_empty"));
    expect(sections()[1].textContent).toContain(t("ssm.host_empty"));
    expect(sections()[1].querySelector(".ssm-load-err")).toBeNull();
  });
});

describe("AWS profiles and SSM hosts, login badge after an edit", () => {
  const badge = (i: number) => rows(0)[i].querySelector(".ssm-login-state");

  it("says to log in again after a rename, even while the Agent still reports the old name", async () => {
    states = [{ name: "prod", state: "signed_in" }];
    await mount();
    await click(btn(rows(0)[0], t("ssm.edit")));
    await type(input("my-profile"), "prod app");
    profiles = [{ ...prod, label: "prod app", name: "prod-app" }, stg];
    await click(btn(sections()[0], t("common.save")));
    await settle();
    expect(badge(0)?.textContent).toBe(t("ssm.state_relogin"));
    // Closing and reopening Settings before the next poll keeps it.
    await act(async () => root!.unmount());
    root = createRoot(host);
    await mount();
    expect(badge(0)?.textContent).toBe(t("ssm.state_relogin"));
  });

  it("does not show the old portal's Signed in after a portal edit, until the row logs in", async () => {
    states = [{ name: "prod", state: "signed_in" }];
    await mount();
    expect(badge(0)?.textContent).toBe(t("ssm.state_signed_in"));
    await click(btn(rows(0)[0], t("ssm.edit")));
    await type(input("https://my-company.awsapps.com/start"), "https://other.awsapps.com/start");
    await click(btn(sections()[0], t("common.save")));
    await settle();
    expect(badge(0)?.textContent).toBe(t("ssm.state_relogin"));

    await click(btn(rows(0)[0], t("ssm.login")));
    const modal = document.body.querySelector<HTMLElement>(".ui-modal")!;
    await click(btn(modal, t("awslogin.start")));
    // The attempt's first poll is 300 ms after the start.
    for (let i = 0; i < 20 && !modal.textContent?.includes(t("awslogin.profile_done")); i++) {
      await act(async () => new Promise((r) => setTimeout(r, 100)));
    }
    expect(modal.textContent).toContain(t("awslogin.profile_done"));
    await click(btn(modal, t("awslogin.close")));
    await settle();
    expect(badge(0)?.textContent).toBe(t("ssm.state_signed_in"));
  });

  it("an edit that keeps the name and portal leaves the badge alone", async () => {
    states = [{ name: "prod", state: "signed_in" }];
    await mount();
    await click(btn(rows(0)[0], t("ssm.edit")));
    await type(input("AdministratorAccess"), "Admin");
    await click(btn(sections()[0], t("common.save")));
    await settle();
    expect(badge(0)?.textContent).toBe(t("ssm.state_signed_in"));
  });
});

describe("awsProfileName", () => {
  // Must match the CP's ssmProfileName (control-plane/ssm.go), or the rename warning lies.
  it("maps labels the way the CP does", () => {
    expect(awsProfileName(" prod app ")).toBe("prod-app");
    expect(awsProfileName("a/b:c")).toBe("a-b-c");
    expect(awsProfileName("x.y_z@w-1")).toBe("x.y_z@w-1");
    expect(awsProfileName("日本")).toBe("-");
    expect(awsProfileName("   ")).toBe("ssm");
  });
});

// Regions are picked from a list (#1506); a code the list lacks goes through "Other" and is
// never rewritten by opening and saving the row.
describe("AWS profiles and SSM hosts, region pickers", () => {
  const regionSelects = () => Array.from(host.querySelectorAll<HTMLSelectElement>(".ssm-frm .region-select select"));
  const otherInput = (i: number) => host.querySelectorAll(".ssm-frm .region-select")[i].querySelector<HTMLInputElement>("input");

  it("opens a listed region selected, an empty one on (not set), and saves the picked code", async () => {
    await mount();
    await click(btn(rows(0)[0], t("ssm.edit")));
    const [sso, def] = regionSelects();
    expect(sso.value).toBe("ap-northeast-1");
    expect(def.value).toBe("");
    expect(def.selectedOptions[0].textContent).toBe(t("ssm.region_unset"));
    expect(otherInput(0)).toBeNull();
    await type(def, "us-west-2");
    await click(btn(sections()[0], t("common.save")));
    expect(writes[0].body).toMatchObject({ ssoRegion: "ap-northeast-1", region: "us-west-2" });
  });

  it("opens an unlisted region in Other with the value kept, and saves it unchanged", async () => {
    profiles = [{ ...prod, ssoRegion: "us-gov-west-1", region: "cn-north-1" }, stg];
    await mount();
    await click(btn(rows(0)[0], t("ssm.edit")));
    const [sso, def] = regionSelects();
    expect(sso.selectedOptions[0].textContent).toBe(t("ssm.region_other"));
    expect(def.selectedOptions[0].textContent).toBe(t("ssm.region_other"));
    expect(otherInput(0)!.value).toBe("us-gov-west-1");
    expect(otherInput(1)!.value).toBe("cn-north-1");
    await click(btn(sections()[0], t("common.save")));
    expect(writes[0].body).toMatchObject({ ssoRegion: "us-gov-west-1", region: "cn-north-1" });
  });

  it("keeps Save off on a new profile until an SSO region is picked, and Other takes a typed code", async () => {
    profiles = [];
    hosts = [];
    await mount();
    await click(btn(sections()[0], t("ssm.add_profile")));
    await type(input("my-profile"), "gov");
    await type(input("https://my-company.awsapps.com/start"), "https://example.awsapps.com/start");
    const save = () => btn(host.querySelector<HTMLElement>(".ssm-frm-foot")!, t("ssm.add_profile"));
    const [sso] = regionSelects();
    expect(sso.value).toBe("");
    expect(sso.selectedOptions[0].textContent).toBe(t("ssm.region_select"));
    expect(save().disabled).toBe(true);
    await type(sso, sso.options[sso.options.length - 1].value);
    expect(otherInput(0)).not.toBeNull();
    expect(save().disabled).toBe(true);
    // Typing a listed code into Other keeps the input in place.
    await type(otherInput(0)!, "us-east-1");
    expect(otherInput(0)!.value).toBe("us-east-1");
    await type(otherInput(0)!, "us-gov-east-1");
    expect(save().disabled).toBe(false);
    await click(save());
    expect(writes[0]).toMatchObject({ method: "POST", body: { ssoRegion: "us-gov-east-1", region: "" } });
  });

  it("names the profile's default region on the host's empty choice and keeps an override", async () => {
    profiles = [{ ...prod, region: "eu-west-1" }, stg];
    hosts = [{ ...web, region: "us-east-2" }];
    await mount();
    await click(btn(rows(1)[0], t("ssm.edit")));
    const [hr] = regionSelects();
    expect(hr.value).toBe("us-east-2");
    expect(hr.options[0].textContent).toBe(t("ssm.region_profile_default", { region: "eu-west-1" }));
    await type(hr, "");
    await click(btn(sections()[1], t("common.save")));
    expect(writes[0].body.region).toBe("");
  });
});

// The profile type "assume a role from another Settings profile" (issue #1109).
describe("AWS profiles and SSM hosts, assume-role profile", () => {
  const deploy: Json = {
    id: "p3",
    kind: "assume_role",
    name: "deploy",
    label: "deploy",
    accountId: "210987654321",
    sourceProfileId: "p1",
    roleArn: "arn:aws:iam::210987654321:role/deploy",
    externalId: "ext-1",
    sessionName: "af",
    durationSeconds: 3600,
    startUrl: "",
    ssoRegion: "",
    roleName: "",
    region: "",
  };
  const kindSelect = () => host.querySelector<HTMLSelectElement>(".ssm-frm select")!;
  const sourceSelect = () => Array.from(host.querySelectorAll<HTMLSelectElement>(".ssm-frm select")).find((s) => s.querySelector('option[value="p1"]'))!;

  it("adds one through POST with its own fields and no portal", async () => {
    await mount();
    await click(btn(sections()[0], t("ssm.add_profile")));
    await type(kindSelect(), "assume_role");
    const save = () => btn(host.querySelector<HTMLElement>(".ssm-frm-foot")!, t("ssm.add_profile"));
    expect(save().disabled).toBe(true);
    await type(input("deploy-role"), "deploy");
    // Only sso profiles are offered as a source.
    expect(Array.from(sourceSelect().options).map((o) => o.value)).toEqual(["", "p1", "p2"]);
    await type(sourceSelect(), "p1");
    await type(input("arn:aws:iam::123456789012:role/deploy"), "not-an-arn");
    expect(save().disabled).toBe(true);
    await type(input("arn:aws:iam::123456789012:role/deploy"), "arn:aws:iam::210987654321:role/deploy");
    await type(input("3600"), "60");
    expect(save().disabled).toBe(true);
    await type(input("3600"), "7200");
    expect(save().disabled).toBe(true);
    await type(input("3600"), "3600");
    expect(save().disabled).toBe(false);
    await click(save());
    expect(writes).toEqual([
      {
        path: "api/ssm/profiles",
        method: "POST",
        body: {
          kind: "assume_role",
          label: "deploy",
          sourceProfileId: "p1",
          roleArn: "arn:aws:iam::210987654321:role/deploy",
          externalId: "",
          sessionName: "",
          region: "",
          durationSeconds: 3600,
          confirmBeforeUse: false,
          modelRoute: false,
        },
      },
    ]);
  });

  it("shows the role and its source and logs in to the source", async () => {
    profiles = [prod, stg, deploy];
    states = [{ name: "deploy", state: "signed_in" }];
    await mount();
    const row = rows(0)[2];
    expect(row.textContent).toContain("arn:aws:iam::210987654321:role/deploy");
    expect(row.textContent).toContain(t("ssm.meta_source"));
    expect(btn(row, t("ssm.login")).disabled).toBe(false);
  });

  // A chain has no login of its own and the Agent refuses a logout aimed at it, so its Log out
  // ends the source's login: only after a confirmation that names both the source and the
  // chains that follow it, and never the other way round without one.
  describe("Log out on a chain row", () => {
    const signedIn = () => {
      profiles = [prod, stg, deploy];
      states = [
        { name: "prod", state: "signed_in", label: "prod" },
        { name: "stg", state: "signed_in", label: "stg" },
        { name: "deploy", state: "signed_in", label: "deploy", source: "prod" },
      ];
    };
    const logoutPosts = () => gets.filter((g) => g.endsWith("/logout"));
    const askedText = () => renderToStaticMarkup(<>{confirms[0].body as ReactNode}</>).replace(/&#x27;/g, "'");

    it("names the source it will sign out, and signs out nothing when declined", async () => {
      signedIn();
      await mount();
      await click(btn(rows(0)[2], t("awslogin.logout")));
      expect(askedText()).toContain(t("awslogin.logout_confirm_chain", { profile: "deploy", source: "prod" }));
      expect(logoutPosts()).toEqual([]);
    });

    it("signs out the source, not the chain, once confirmed", async () => {
      signedIn();
      confirmAnswer = true;
      await mount();
      await click(btn(rows(0)[2], t("awslogin.logout")));
      expect(logoutPosts()).toEqual(["api/aws-login/profiles/prod/logout"]);
    });

    it("names the chains that follow a source in the source's own confirmation", async () => {
      signedIn();
      await mount();
      await click(btn(rows(0)[0], t("awslogin.logout")));
      expect(askedText()).toContain(t("awslogin.logout_confirm_followers", { source: "prod", profiles: "deploy" }));
      expect(askedText()).not.toContain("stg"); // stg follows nothing
      expect(logoutPosts()).toEqual([]);
    });

    it("refuses to log out when the profile list cannot be read now, even if an older one is stored", async () => {
      signedIn();
      confirmAnswer = true;
      await mount();
      // The page keeps its states locally, so load the store's list explicitly and pin it.
      await act(async () => {
        await useAwsLoginStore.getState().refreshExpiry();
      });
      expect(useAwsLoginStore.getState().profiles?.map((x) => x.name)).toEqual(["prod", "stg", "deploy"]);
      failGet.add("api/aws-login/profiles");
      await click(btn(rows(0)[0], t("awslogin.logout")));
      expect(confirms).toEqual([]); // refused before asking, not after
      expect(logoutPosts()).toEqual([]);
      expect(toasts).toEqual([t("awslogin.logout_unreadable")]);
    });

    it("offers none while the chain's source is not signed in", async () => {
      profiles = [prod, stg, deploy];
      states = [{ name: "deploy", state: "source_unavailable", source: "prod" }];
      await mount();
      expect(Array.from(rows(0)[2].querySelectorAll("button")).some((b) => b.textContent?.trim() === t("awslogin.logout"))).toBe(false);
    });
  });

  it("will not log in from a chain whose source is gone", async () => {
    profiles = [{ ...deploy, sourceProfileId: "gone" }];
    await mount();
    expect(btn(rows(0)[0], t("ssm.login")).disabled).toBe(true);
  });

  it("refuses to delete a profile that an assume-role profile uses, before asking", async () => {
    profiles = [prod, stg, deploy];
    hosts = [];
    await mount();
    await click(btn(rows(0)[0], t("common.delete")));
    expect(toasts).toEqual([t("ssm.profile_in_use_source", { n: 1, profiles: "deploy" })]);
    expect(confirms).toEqual([]);
  });

  it("says so when the CP refuses the delete for a chain it had not loaded", async () => {
    confirmAnswer = true;
    delReply = {
      ok: false,
      status: 409,
      body: { error: { code: "ssm_profile_in_use", message: "m" }, hosts: [], profiles: ["deploy"] },
    };
    await mount();
    await click(btn(rows(0)[1], t("common.delete")));
    expect(toasts).toEqual([t("ssm.profile_in_use_source", { n: 1, profiles: "deploy" })]);
  });
});

// "Confirm before use" (ADR 0126 decision 4): the form saves the switch explicitly, an edit
// starts from the stored value, and the row says when it is on.
describe("confirm before use", () => {
  it("is saved from the form and shown on the row", async () => {
    profiles = [{ ...prod, confirmBeforeUse: true }, stg];
    await mount();
    expect(rows(0)[0].textContent).toContain(t("ssm.meta_confirm_use"));
    expect(rows(0)[1].textContent).not.toContain(t("ssm.meta_confirm_use"));

    await click(btn(rows(0)[0], t("ssm.edit")));
    const box = host.querySelector<HTMLInputElement>(".ssm-frm .ssm-confirm-use input[type=checkbox]")!;
    expect(box.checked).toBe(true);
    await act(async () => box.click());
    await click(btn(host.querySelector<HTMLElement>(".ssm-frm")!, t("common.save")));
    expect(writes.at(-1)).toMatchObject({ method: "PUT", body: { confirmBeforeUse: false } });

    await click(btn(rows(0)[1], t("ssm.edit")));
    const box2 = host.querySelector<HTMLInputElement>(".ssm-frm .ssm-confirm-use input[type=checkbox]")!;
    expect(box2.checked).toBe(false);
    await act(async () => box2.click());
    await click(btn(host.querySelector<HTMLElement>(".ssm-frm")!, t("common.save")));
    expect(writes.at(-1)).toMatchObject({ method: "PUT", body: { confirmBeforeUse: true } });
  });
});

// The "model route" mark (ADR 0128 decision 11): the form saves it explicitly, an edit starts from
// the stored value, and the row says when it is on. It is its own checkbox, apart from the gate.
describe("model route mark", () => {
  it("is saved from the form and shown on the row", async () => {
    profiles = [{ ...prod, modelRoute: true }, stg];
    await mount();
    expect(rows(0)[0].textContent).toContain(t("ssm.meta_model_route"));
    expect(rows(0)[1].textContent).not.toContain(t("ssm.meta_model_route"));

    const boxOf = () => host.querySelectorAll<HTMLInputElement>(".ssm-frm .ssm-confirm-use input[type=checkbox]")[1];
    await click(btn(rows(0)[0], t("ssm.edit")));
    expect(boxOf().checked).toBe(true);
    await act(async () => boxOf().click());
    await click(btn(host.querySelector<HTMLElement>(".ssm-frm")!, t("common.save")));
    expect(writes.at(-1)).toMatchObject({ method: "PUT", body: { modelRoute: false, confirmBeforeUse: false } });

    await click(btn(rows(0)[1], t("ssm.edit")));
    expect(boxOf().checked).toBe(false);
    await act(async () => boxOf().click());
    await click(btn(host.querySelector<HTMLElement>(".ssm-frm")!, t("common.save")));
    expect(writes.at(-1)).toMatchObject({ method: "PUT", body: { modelRoute: true } });
  });
});
