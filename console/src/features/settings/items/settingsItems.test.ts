// The settings list covers every control of personal settings (ADR 0160 decision 1); orgItems.test.ts
// does the same for tenant settings and Admin. Read this when
// it fails on a control you added:
//
//  1. Add an entry to ./personal.ts, ./agents.ts, ./connections.ts or ./workspace.ts.
//  2. Put `data-settings-item="<id>"` on the element that holds the control and its label.
//
// A control that sets nothing (a retry, a link to another page, a filter on a list) goes into
// NOT_ITEMS below, with the reason.
import { existsSync, readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { ja } from "../../../lib/i18n/locales/ja.ts";
import { en } from "../../../lib/i18n/locales/en.ts";
import { DEFAULTS, TTS_RESET, type Settings } from "../../../lib/settings/prefs.ts";
import { SettingsScan, unexplained, type NotItem } from "../../../test/settingsItemScan.ts";
import { CARD_KINDS, PROVIDER_IDS } from "../agents/agentPages.ts";
import { ADD_CONNECTION, CONNECT_GROUPS, CONNECT_IDS, type ConnectGroup } from "../connect/connectPages.ts";
import { AGENT_SECTIONS } from "./agents.ts";
import { CONNECT_SECTIONS, PROVIDER_SECTIONS } from "./connections.ts";
import { DEPLOYMENT_ITEMS, DEPLOYMENT_SECTIONS } from "./deployment.ts";
import { SETTINGS_ITEMS, SETTINGS_SECTIONS, type SettingsItem } from "./index.ts";
import { TENANT_ITEMS, TENANT_SECTIONS } from "./tenant.ts";

const SRC = new URL("../../../", import.meta.url);
const DIALOG = "features/settings/SettingsScreen.tsx";
const read = (file: string) => {
  const url = new URL(file, SRC);
  return existsSync(url) ? readFileSync(url, "utf8") : undefined;
};

const byId = new Map(SETTINGS_ITEMS.map((i) => [i.id, i]));
const coverOf = (id: RegExp) => {
  const hit = SETTINGS_ITEMS.filter((i) => id.test(i.id));
  if (!hit.length) return undefined;
  if (hit.some((i) => i.values.type === "none")) return "area";
  return hit.some((i) => i.values.type === "list") ? "list" : "value";
};
// The dialogs and toasts a page opens: their buttons answer the control that opened them.
// The pages of a tenant and of the deployment, which the same screen shows, are orgItems.test.ts's.
const SKIP = new Set(["ui/Modal.tsx", "ui/ToastProvider.tsx", "ui/ConfirmProvider.tsx", "ui/ConfirmDialog.tsx", "features/settings/tenant/useTenantPages.tsx", "features/settings/admin/useAdminPages.tsx"]);
// The one model of an agent: a list for claude, a combo for the others, in two branches.
const SINGLE = new Set(["ui/ModelPicker.tsx#ModelPicker"]);
// What a keyboard command runs.
const LOADS = new Set(["features/sessions/attentionJump.ts"]);
const scanOf = (reader = read) => new SettingsScan({ read: reader, dialogs: new Set([DIALOG]), coverOf, skip: SKIP, single: SINGLE, loads: LOADS });

const S = "features/settings/";
/** Controls that set nothing. `source` is a part of the control's own tag; one that no longer
 *  matches fails, so the list cannot outlive the code. */
const NOT_ITEMS: NotItem[] = [
  ...[
    "agents/AccessNotice.tsx#AccessNotice",
    "personal/InstructionsTab.tsx#Instructions",
    "personal/SkillsTab.tsx#SkillsTab",
    "memory/MemoryTab.tsx#MemoryTab",
    "memory/MemorySnapshotsTab.tsx#MemorySnapshotsTab",
  ].map((at) => ({ at: S + at, source: "void startWs()", why: "starts the Workspace the page needs" })),
  { at: S + "agents/AccessNotice.tsx#AccessNotice", source: "access.refresh()", why: "reads the page again" },
  { at: S + "memory/MemorySnapshotsTab.tsx#MemorySnapshotsTab", source: "setReload(", why: "reads the page again" },
  { at: S + "personal/NotificationTable.tsx#NotificationTable", source: "setGroup(g)", why: "picks which table is shown; nothing is saved" },
  { at: "features/push/PushSection.tsx#PushSection", source: "loadPrefs()", why: "reads the page again" },
  { at: "features/limits/LimitBoardView.tsx#LimitBoardView", source: "onClick={more}", why: "reads more of the list" },
  { at: "features/limits/LimitBoardView.tsx#LimitBoardView", source: "onClick={save}", why: "saves limits.audience, limits.members and limits.level" },
  { at: S + "agents/AgentsOverview.tsx#AgentsOverview", source: "open(k)", why: "goes to another page" },
  { at: S + "agents/AgentMapView.tsx#AgentMapView", source: "open(", why: "goes to another page" },
  { at: S + "agents/AgentMapView.tsx#AgentMapView", source: "setAll(", why: "picks what the diagram shows; nothing is saved" },
  { at: S + "agents/AgentProviders.tsx#AgentProviders", source: 'openSettings(shared)', why: "goes to another page" },
  { at: S + "connect/ConnectFilter.tsx#ConnectFilter", source: "<Choice", why: "picks what the list shows; nothing is saved" },
  { at: S + "credentials/ProviderPage.tsx#ProviderPage", source: "openSettings(kind)", why: "goes to another page" },
  { at: S + "memory/ExternalMemoryHelpLink.tsx#ExternalMemoryHelpLink", source: 'openSettings("tokens")', why: "goes to another page" },
  { at: S + "connect/TokenCapabilities.tsx#TokenCapabilities", source: 'openSettings("memory:settings")', why: "goes to another page" },
  { at: S + "connect/ConnectFrame.tsx#ConnectFrame", source: "<DirectionNote", why: "goes to another page" },
  { at: S + "memory/MemoryTab.tsx#MemoryTab", source: "closeSettingsThen(", why: "goes to the memory view" },
  { at: S + "memory/MemoryTab.tsx#MemoryTab", source: "<ViewNav", why: "switches the view of the page" },
  { at: S + "memory/MemorySnapshotsTab.tsx#MemorySnapshotsTab", source: "<ViewNav", why: "switches the view of the page" },
  { at: S + "memory/views/AgentMemoryStatus.tsx#AgentMemoryStatus", source: "onOpenSettings", why: "switches the view of the page" },
  { at: DIALOG + "#SettingsScreen", source: "pick(key)", why: "goes to another page" },
  { at: S + "search/SettingsSearch.tsx#SettingsSearch", source: "<input", why: "searches the settings" },
  { at: S + "search/SettingsSearch.tsx#SettingsSearch", source: "open(h)", why: "goes to a page or item" },
  { at: DIALOG + "#SettingsScreen", source: "pickScope(k)", why: "goes to another scope" },
  { at: DIALOG + "#SettingsScreen", source: "onClick={closeSettings}", why: "goes back to the work" },
  { at: DIALOG + "#SettingsScreen", source: "onClick={toRail}", why: "goes back to the list of pages" },
  { at: DIALOG + "#SettingsScreen", source: "<SectionBoundary", why: "draws a retry when a page fails" },
  { at: S + "PrefsSyncBanner.tsx#PrefsSyncBanner", source: "retryPrefsSync", why: "sends the changes again" },
  { at: S + "personal/InstructionsTab.tsx#Instructions", source: "setPeek(null)", why: "closes the text shown" },
  { at: S + "personal/TtsTab.tsx#EngineState", source: "onClick={wake}", why: "wakes the sleeping speech engine, as reading aloud does" },
  { at: "lib/authExpiredToast.tsx#AuthExpiredToast", source: "openAgentsSettings(kind)", why: "a toast, reached through its trigger" },
  ...["setFwId", "setVariantByFw((m)", "onChange={(e) => setVariantByFw", "setPortPick", "setPreview(", "setValues("].map((source) => ({
    at: S + "workspace/DevIdpSection.tsx#Examples",
    source,
    why: "picks the sample code shown",
  })),
  { at: S + "workspace/DevIdpSection.tsx#CodeBox", source: "copy(fileText", why: "copies the sample code" },
  ...["setRef(", "goToCrumb(-1)", "goToCrumb(i)", "openEntry(e)"].map((source) => ({
    at: S + "workspace/InternalRepoBrowser.tsx#InternalRepoBrowser",
    source,
    why: "looks through a repository's files",
  })),
  ...(
    [
      ["useGcpLoginAttempt.tsx#GcpLoginAttemptView", "window.open(a.url"],
      ["useGcpLoginAttempt.tsx#CodeForm", 'id="gcp-login-code"'],
      ["useGcpLoginAttempt.tsx#CodeForm", 'type="submit"'],
      ["GcpProfileLoginModal.tsx#GcpProfileLoginModal", "onClick={onClose}"],
      ["GcpProfileLoginModal.tsx#GcpProfileLoginModal", "onClick={a.start}"],
    ] as const
  ).map(([at, source]) => ({ at: "features/gcplogin/" + at, source, why: "the sign-in opened from gcp.profiles" })),
];

const isPage = new Set(SETTINGS_ITEMS.filter((i) => i.page).map((i) => i.section));

const check = (scan: SettingsScan) => unexplained(scan, DIALOG, isPage, NOT_ITEMS);

/** The real tree with one file changed; the change must take. */
function changed(file: string, from: string, to: string): (f: string) => string | undefined {
  const text = read(file)!;
  expect(text.split(from).length, `${file} no longer holds ${from}`).toBe(2);
  return (f) => (f === file ? text.replace(from, to) : read(f));
}

describe("every control in personal settings has an entry", () => {
  const scan = scanOf();
  const { missing, used } = check(scan);
  const { anchors, problems } = scan.anchors();

  it("finds the entry of every control", () => {
    expect(missing).toEqual([]);
  });

  it("names only entries that exist, on elements that reach the page and hold one value each", () => {
    expect(problems).toEqual([]);
  });

  it("draws every entry", () => {
    const undrawn = SETTINGS_ITEMS.filter((i) => !i.page && !anchors.some((a) => a.id.test(i.id)));
    expect(undrawn.map((i) => i.id)).toEqual([]);
  });

  it("keeps no reason for a control that is gone", () => {
    expect(NOT_ITEMS.filter((x) => !used.has(x)).map((x) => `${x.at} ${x.source}`)).toEqual([]);
  });

  it("reads every page of the dialog", () => {
    const pages = [...scan.pages(DIALOG).keys()].filter(Boolean).flatMap((k) => (k === "isAgentPage" ? CARD_KINDS : k === "isProviderPage" ? PROVIDER_IDS : k === "isConnectPage" ? CONNECT_IDS : [k]));
    expect(pages.sort()).toEqual(SETTINGS_SECTIONS.map((s) => s.key).sort());
  });
});

// Each case reads the whole tree again, which takes seconds on a busy host.
describe("a control left out on purpose", { timeout: 30_000 }, () => {
  const missingWith = (file: string, from: string, to: string) => check(scanOf(changed(file, from, to))).missing;

  it("is reported when its row loses its id", () => {
    const missing = missingWith(S + "personal/DisplayTab.tsx", ' data-settings-item="display.theme"', "");
    expect(missing).toHaveLength(1);
    expect(missing[0]).toContain(S + "personal/DisplayTab.tsx");
  });

  it("is reported when a native control is added to a page", () => {
    const line = '<p className="ds-hint">{tr("instr.intro")}</p>';
    const missing = missingWith(S + "personal/InstructionsTab.tsx", line, line + '<input type="checkbox" id="left-out" />');
    expect(missing).toEqual([expect.stringContaining('id="left-out"')]);
  });

  it("is reported when a switch is added inside a form's entry", () => {
    const at = '<div className="danger-zone-row" data-settings-item="danger.recreate">';
    const file = S + "workspace/DangerTab.tsx";
    const source = changed(file, at, at + "<OnOff value={true} onChange={() => {}} />");
    const withImport = (f: string) => (f === file ? 'import { OnOff } from "../parts/controls.tsx";\n' + source(f) : source(f));
    expect(check(scanOf(withImport)).missing).toEqual([expect.stringContaining("<OnOff")]);
  });

  it("is reported when that switch comes inside a shared part", () => {
    const file = S + "workspace/DangerTab.tsx";
    const at = '<div className="danger-zone-row" data-settings-item="danger.recreate">';
    const page = changed(file, at, at + "<Part />");
    const part = 'import { OnOff } from "../features/settings/parts/controls.tsx";\nexport const Part = () => <OnOff value={true} onChange={() => {}} />;';
    const reader = (f: string) => (f === "ui/Part.tsx" ? part : f === file ? 'import { Part } from "../../../ui/Part.tsx";\n' + page(f) : page(f));
    expect(check(scanOf(reader)).missing).toEqual([expect.stringContaining("<OnOff")]);
  });

  it("is reported when a switch is added to a report page", () => {
    const file = S + "personal/AboutTab.tsx";
    const at = '<div className="display-settings about-tab">';
    const source = changed(file, at, at + "<OnOff value={true} onChange={() => {}} />");
    const withImport = (f: string) => (f === file ? 'import { OnOff } from "../parts/controls.tsx";\n' + source(f) : source(f));
    expect(check(scanOf(withImport)).missing).toEqual([expect.stringContaining("<OnOff")]);
  });

  const problemsWith = (reader: (f: string) => string | undefined) => {
    const scan = scanOf(reader);
    check(scan);
    return scan.anchors().problems;
  };

  it("is reported when it joins the row of another setting", () => {
    const file = S + "personal/DisplayTab.tsx";
    const row = '<Row data-settings-item="display.theme" label={tr("display.theme")}>';
    for (const control of ["<OnOff value={true} onChange={() => {}} />", '<input type="checkbox" />']) {
      expect(problemsWith(changed(file, row, row + control))).toEqual([expect.stringContaining("2 controls under one value")]);
    }
  });

  it("is reported behind an import without its extension", () => {
    const file = S + "personal/InstructionsTab.tsx";
    const line = '<p className="ds-hint">{tr("instr.intro")}</p>';
    const page = changed(file, line, line + "<Extra />");
    const withExtra = (f: string) =>
      f === file ? 'import { Extra } from "./Extra";\n' + page(f) : f === S + "personal/Extra.tsx" ? "export const Extra = () => <input id=\"left-out\" />;" : page(f);
    expect(check(scanOf(withExtra)).missing).toEqual([expect.stringContaining("left-out")]);
  });

  it("is reported beside a page, in the dialog itself", () => {
    const page = '{section === "display" && <DisplayTab />}';
    const bare = '<input id="left-out" />';
    for (const to of [`{section === "display" && <><DisplayTab />${bare}</>}`, page + bare]) {
      expect(check(scanOf(changed(DIALOG, page, to))).missing).toEqual([expect.stringContaining("left-out")]);
    }
  });

  it("is reported when it joins another setting inside a shared part", () => {
    const file = S + "personal/DisplayTab.tsx";
    const row = '<Row data-settings-item="display.theme" label={tr("display.theme")}>';
    const page = changed(file, row, '<Row data-settings-item="display.theme" label={tr("display.theme")}><Pair /></Row>' + "<Row>");
    const part = "export const Pair = () => <><input type=\"checkbox\" /><input type=\"checkbox\" /></>;";
    const reader = (f: string) => (f === "ui/Pair.tsx" ? part : f === file ? 'import { Pair } from "../../../ui/Pair.tsx";\n' + page(f) : page(f));
    expect(problemsWith(reader)).toEqual([expect.stringContaining("2 controls under one value")]);
  });

  it("is reported when it joins the row a shared part draws with its caller's id", () => {
    const row = "<Row data-settings-item={item} label={agentOf(kind).assistantName}>";
    const problems = problemsWith(changed(S + "parts/aiModelRow.tsx", row, row + '<input type="checkbox" />'));
    expect(problems.length).toBeGreaterThan(1); // once for each use of the part
    expect(problems.filter((p) => !/2 controls under one value, <AiModelRow/.test(p))).toEqual([]);
  });

  it("is reported when a component is loaded on demand, through a barrel too", () => {
    const file = S + "personal/InstructionsTab.tsx";
    const line = '<p className="ds-hint">{tr("instr.intro")}</p>';
    const page = changed(file, line, line + "<Extra />");
    const reader = (f: string) => {
      if (f === file) return 'const Extra = lazy(() => import("./Extra"));\n' + page(f);
      return f === S + "personal/Extra/index.ts" ? 'export { default } from "./Extra.tsx";' : page(f);
    };
    expect(problemsWith(reader)).toEqual([expect.stringContaining("loaded on demand")]);
  });

  it("is reported when a component cannot be followed", () => {
    const file = S + "personal/InstructionsTab.tsx";
    const line = '<p className="ds-hint">{tr("instr.intro")}</p>';
    for (const [head, use] of [
      ['import { Gone } from "./Gone.tsx";', "<Gone />"],
      ['import * as controls from "../parts/controls.tsx";', "<controls.OnOff />"],
    ]) {
      const page = changed(file, line, line + use);
      expect(problemsWith((f) => (f === file ? head + "\n" + page(f) : page(f)))).toEqual([expect.stringContaining("cannot follow")]);
    }
  });

  it("is reported when the id has no entry", () => {
    const scan = scanOf(changed(S + "personal/DisplayTab.tsx", 'item="display.theme"', 'item="display.no-such"'));
    expect(check(scan).missing).toHaveLength(1);
    expect(scan.anchors().problems).toEqual([expect.stringContaining("display.no-such")]);
  });
});

describe("the entries", () => {
  it("have ids of their own, made of their page and a name", () => {
    expect(byId.size).toBe(SETTINGS_ITEMS.length);
    expect(SETTINGS_ITEMS.filter((i) => !/^[a-z]+(\.[\w-]+)+$/.test(i.id)).map((i) => i.id)).toEqual([]);
  });

  it("are on a page of the rail, whose order and names the list repeats", () => {
    const rail = /export const GROUPS[\s\S]*?\n\];/.exec(read(DIALOG)!)![0];
    const lists = { AGENT_SECTIONS, PROVIDER_SECTIONS };
    const items = [...rail.matchAll(/\[(?:"(\w+)"|(ADD_CONNECTION)), "([\w.]+)"\]|(AGENT_SECTIONS|PROVIDER_SECTIONS)\.map|connectItems\("(\w+)"\)/g)].flatMap(([, key, add, label, list, group]) => {
      if (list) return lists[list as keyof typeof lists].map((s) => [s.key, s.label]);
      if (group) return CONNECT_GROUPS[group as ConnectGroup].map((id) => [id, CONNECT_SECTIONS.find((s) => s.key === id)!.label]);
      return [[add ? ADD_CONNECTION : key, label]];
    });
    expect(items.length).toBeGreaterThan(30);
    expect(SETTINGS_SECTIONS.map((s) => [s.key, s.label])).toEqual(items);
    const keys = new Set(SETTINGS_SECTIONS.map((s) => s.key));
    expect(SETTINGS_ITEMS.filter((i) => !keys.has(i.section)).map((i) => i.id)).toEqual([]);
    expect([...keys].filter((k) => !SETTINGS_ITEMS.some((i) => i.section === k))).toEqual([]);
  });

  it("have a label and search words in both languages", () => {
    const empty: string[] = [];
    for (const cat of [ja, en] as Record<string, string>[]) {
      const has = (key: string) => !!cat[key]?.trim();
      for (const i of SETTINGS_ITEMS) {
        for (const x of [i.label, i.under]) if (x && !(typeof x === "string" ? has(x) : x.name.trim())) empty.push(`${i.id} ${JSON.stringify(x)}`);
        if (!i.words.length) empty.push(`${i.id} words`);
      }
      for (const words of [...SETTINGS_ITEMS.flatMap((i) => i.words), ...SETTINGS_SECTIONS.map((s) => s.words)]) {
        if (!cat[words]?.split(",").every((w) => w.trim())) empty.push(words);
      }
    }
    expect([...new Set(empty)]).toEqual([]);
  });

  it("use every list of search words", () => {
    const items = [...SETTINGS_ITEMS, ...TENANT_ITEMS, ...DEPLOYMENT_ITEMS];
    const sections = [...SETTINGS_SECTIONS, ...TENANT_SECTIONS, ...DEPLOYMENT_SECTIONS];
    const used = new Set<string>([...items.flatMap((i) => i.words), ...sections.map((s) => s.words)]);
    expect(Object.keys(ja).filter((k) => k.startsWith("setw.") && !used.has(k))).toEqual([]);
  });

  it("reset only entries that exist", () => {
    expect(SETTINGS_ITEMS.flatMap((i) => (i.resets ?? []).filter((r) => !byId.has(r) || r === i.id).map((r) => `${i.id} -> ${r}`))).toEqual([]);
  });

  it("say of an action that writes preferences which entries it changes", () => {
    for (const a of SETTINGS_ITEMS.filter((i) => i.values.type === "none" && i.keys)) {
      const changes = SETTINGS_ITEMS.filter((i) => i !== a && i.values.type !== "none" && i.keys?.every((k) => a.keys!.includes(k)));
      expect([...(a.resets ?? [])].sort(), a.id).toEqual(changes.map((i) => i.id).sort());
    }
    expect([...byId.get("tts.reset")!.keys!].sort()).toEqual(Object.keys(TTS_RESET).sort());
  });

  it("put nothing but the member's own class on a sign-in, a connection or an action", () => {
    // The colour of a host's terminal is a preference, beside the host.
    const loose = SETTINGS_ITEMS.filter((i) => i.class !== "member" && i.id !== "ssm.host-color" && ["credentials", ...CONNECT_IDS, "danger", "skills", "instructions"].includes(i.id.startsWith("credentials.") ? "credentials" : i.section));
    expect(loose.map((i) => i.id)).toEqual([]);
  });

  it("keep connections, tokens and keys out of a file", () => {
    const secret = SETTINGS_ITEMS.filter((i) => i.file !== "no" && (CONNECT_IDS as readonly string[]).includes(i.section) && !i.id.startsWith("ssm.") && !i.id.startsWith("gcp."));
    expect(secret.map((i) => i.id)).toEqual([]);
    expect(SETTINGS_ITEMS.filter((i) => i.file !== "no" && i.id.startsWith("assistant.source.")).map((i) => i.id)).toEqual([]);
  });
});

/** Preferences no control in Settings writes. */
const NOT_A_CONTROL: Partial<Record<keyof Settings, string>> = {
  browserTimeZone: "this browser's own zone, published for the server",
  defaultModel: "a copy of agents.claude.model for older Consoles",
  usageResetNotify: "the old switch behind the notification table's usage-reset row",
  agentSkillCuration: "has no control",
  workItemBranchTemplate: "has no control",
  workItemRepoMap: "learned when a session is launched",
  ssmHostUsage: "counted when a host is opened",
  launchHistory: "the prompts sent",
  launchTemplates: "edited in the launch dialog",
  workingSets: "edited in the left pane",
  workingSetActive: "chosen in the left pane",
  railViewsOff: "chosen in the activity bar's menu",
  usageChipsPinned: "chosen in the usage chip's menu",
  usageChipsFolded: "chosen in the usage chip's menu",
  readerVertical: "chosen in the reader",
  readerVoice: "chosen in the reader",
};

/** A default that is not a value its control offers. */
const UNSET: Record<string, string> = {
  "credentials.opencode.enabled": "off", // one key for the switch and the route below it
  "credentials.opencode.usage": "off", // credentials.opencode.enabled is off
  "agents.claude.resume-after-limit": "inherit", // not chosen yet: follows the older shared switch
};

describe("the preferences", () => {
  const named = new Set(SETTINGS_ITEMS.flatMap((i) => i.keys ?? []));

  it("are each written by an entry, or listed as no setting of the dialog", () => {
    const keys = Object.keys(DEFAULTS) as (keyof Settings)[];
    expect(keys.filter((k) => !named.has(k) && !NOT_A_CONTROL[k])).toEqual([]);
    expect(Object.keys(NOT_A_CONTROL).filter((k) => named.has(k as keyof Settings) || !(k in DEFAULTS))).toEqual([]);
  });

  it("are held where the key's scope says", () => {
    // Only an action may write to more than one place.
    const mixed = SETTINGS_ITEMS.filter((i) => i.holder === "mixed");
    expect(mixed.map((i) => i.id)).toEqual(["tts.reset"]);
    for (const i of mixed) expect(new Set(i.resets!.map((r) => byId.get(r)!.holder))).toEqual(new Set(["browser", "prefs"]));
    expect(SETTINGS_ITEMS.filter((i) => i.holder === "prefs" && !i.keys?.length).map((i) => i.id)).toEqual([]);
  });

  // The default is the one value known here to be good; a range or a list of choices that leaves it
  // out is wrong.
  it("have a default their entry allows", () => {
    const allows = ({ id, values }: SettingsItem, v: unknown): boolean => {
      if (id in UNSET) return UNSET[id] === v;
      if (values.type === "choice") return values.of.includes(v as string);
      if (values.type === "number") return typeof v === "number" && v >= values.min && v <= values.max;
      if (values.type === "switch") return typeof v === "boolean";
      return true;
    };
    const plain = SETTINGS_ITEMS.filter((i) => i.keys?.length === 1 && typeof DEFAULTS[i.keys[0]] !== "object");
    expect(plain.length).toBeGreaterThan(40);
    expect(plain.filter((i) => !allows(i, DEFAULTS[i.keys![0]])).map((i) => `${i.id}: ${String(DEFAULTS[i.keys![0]])}`)).toEqual([]);
  });
});
