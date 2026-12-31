// UI store of the settings screen, which holds the personal and the tenant's pages, and of the Admin
// dialog (zustand).
//
// No modal here owns a history entry: close-on-back is handled by the shared ui/Modal
// (useBackClose). Stacking one more guard on top of Modal's own doubles it, and then ✕/Esc
// does not close but reopens. The admin modal's drill-down levels (tenants→tenant→member)
// are pushed by AdminTab as layers of useBackClose.
import { create } from "zustand";

// Each of the three (personal / tenant / admin) remembers where it was left in localStorage, so
// reopening lands there. First-ever open (nothing stored) uses the modal's entrance: display for
// personal settings, sign-in for tenant settings, the tenant list for admin. Device-local UI
// state — deliberately NOT server-synced. Readers validate what comes back: a key from an older
// build, or a tenant that has since gone, falls back to the entrance.
const SETTINGS_SECTION_KEY = "af-settings-section";
const TENANT_SECTION_KEY = "af-tenant-section";
const TENANT_SLUG_KEY = "af-tenant-slug";
const ADMIN_PLACE_KEY = "af-admin-place";
const SCOPE_SECTIONS_KEY = "af-settings-scopes";
const SECTION_VIEWS_KEY = "af-settings-views";
const SNAPSHOTS_SHOW_AF_KEY = "af-snapshots-show-af";

function readKey(key: string): string {
  try {
    return localStorage.getItem(key) || "";
  } catch {
    return "";
  }
}
function writeKey(key: string, value: string): void {
  try {
    localStorage.setItem(key, value);
  } catch {
    /* storage unavailable — non-fatal */
  }
}

const lastSection = (): string => readKey(SETTINGS_SECTION_KEY);
export function rememberSettingsSection(section: string): void {
  writeKey(SETTINGS_SECTION_KEY, section);
}

/** One entry of a map of strings in localStorage; "" = none stored. */
function readEntry(key: string, name: string): string {
  try {
    const v = JSON.parse(readKey(key) || "null");
    return v && typeof v === "object" && typeof v[name] === "string" ? v[name] : "";
  } catch {
    return "";
  }
}
function writeEntry(key: string, name: string, value: string): void {
  try {
    const v = JSON.parse(readKey(key) || "null");
    writeKey(key, JSON.stringify({ ...(v && typeof v === "object" ? v : {}), [name]: value }));
  } catch {
    writeKey(key, JSON.stringify({ [name]: value }));
  }
}

/** The page last open in each scope of the settings screen; "" = none stored. */
export const lastScopeSection = (scope: string): string => readEntry(SCOPE_SECTIONS_KEY, scope);
export const rememberScopeSection = (scope: string, section: string): void => writeEntry(SCOPE_SECTIONS_KEY, scope, section);

/** The view last left open inside a section that has a view-nav (memory, memorysnapshots),
 *  per section; "" = none stored. Readers validate it against the views the section has. */
export const lastSectionView = (section: string): string => readEntry(SECTION_VIEWS_KEY, section);
export const rememberSectionView = (section: string, view: string): void => writeEntry(SECTION_VIEWS_KEY, section, view);

/** Whether Memory snapshots > History lists the rows Agent Fleet's own memory writes leave
 *  (trigger "agent-memory"). Hidden unless the member turned it on. */
export const lastSnapshotsShowAf = (): boolean => readKey(SNAPSHOTS_SHOW_AF_KEY) === "1";
export function rememberSnapshotsShowAf(on: boolean): void {
  writeKey(SNAPSHOTS_SHOW_AF_KEY, on ? "1" : "0");
}

const lastTenantSection = (): string => readKey(TENANT_SECTION_KEY);
export function rememberTenantSection(section: string): void {
  writeKey(TENANT_SECTION_KEY, section);
}
/** The tenant last picked in tenant settings ("" = none stored). */
export const lastTenantSlug = (): string => readKey(TENANT_SLUG_KEY);
export function rememberTenantSlug(slug: string): void {
  writeKey(TENANT_SLUG_KEY, slug);
}

/** Where the admin modal was left: the root rail item, the open tenant (null = root) and the
 *  rail item inside that tenant. The member drill-down is transient and never stored. */
export interface AdminPlace {
  root: string;
  scope: string | null;
  scopeSection: string;
}
export const ADMIN_PLACE_DEFAULT: AdminPlace = { root: "tenants", scope: null, scopeSection: "limits" };
export function lastAdminPlace(): AdminPlace {
  try {
    const v = JSON.parse(readKey(ADMIN_PLACE_KEY) || "null");
    if (!v || typeof v !== "object") return ADMIN_PLACE_DEFAULT;
    const str = (x: unknown) => (typeof x === "string" ? x : "");
    return {
      root: str(v.root) || ADMIN_PLACE_DEFAULT.root,
      scope: str(v.scope) || null,
      scopeSection: str(v.scopeSection) || ADMIN_PLACE_DEFAULT.scopeSection,
    };
  } catch {
    return ADMIN_PLACE_DEFAULT;
  }
}
export function rememberAdminPlace(place: AdminPlace): void {
  writeKey(ADMIN_PLACE_KEY, JSON.stringify(place));
}

/** A link to an entry of tenant settings or Admin (items/link.ts), with where it opens. */
export interface OrgItemAsk {
  id: string;
  scope: "tenant" | "deployment";
  dialog: "tenant" | "admin";
  /** The page; "" when the id names none, and the dialog stays on the one last open. */
  section: string;
  view?: string;
  /** The tenant the link names; "" = the one last used. */
  slug: string;
}

/** Whose settings the screen shows. Their page keys overlap ("mcp", "usage"), so a page is named by both. */
export type SettingsArea = "personal" | "tenant";
/** A place in the settings screen. Without `slug` it is in the tenant shown; without `userKey` it is
 *  the page itself, not one member's. */
export type SettingsPlace =
  | { area: "personal"; section: string }
  | { area: "tenant"; section: string; slug?: string; userKey?: string };

/** Asked before the settings screen leaves the page it shows, for `to` or, with null, to close.
 *  Answers null when there is nothing to lose, so that the caller goes on in the same tick. */
type LeaveAsk = (to: SettingsPlace | null) => Promise<boolean> | null;
let askLeave: LeaveAsk | null = null;

/** Set by the settings screen while it is mounted; returns what takes it off again. */
export function guardSettingsLeave(ask: LeaveAsk): () => void {
  askLeave = ask;
  return () => {
    if (askLeave === ask) askLeave = null;
  };
}

/** Runs `go` once the page the settings screen shows may be left. Every way to another page, tenant
 *  or member, or out of the screen comes through here: the rail, a link on a page, a toast, Back and
 *  Esc. */
export function leaveSettingsPage(to: SettingsPlace | null, go: () => void): void {
  const answer = askLeave?.(to);
  if (answer) void answer.then((ok) => ok && go());
  else go();
}

interface SettingsUIStore {
  settingsOpen: boolean;
  /** Whose pages the screen shows. */
  settingsArea: SettingsArea;
  /** Counts the requests for a place in the screen, so that one for the place already asked for last
   *  is seen too. The member's own steps in the screen do not count. */
  settingsAsk: number;
  /** The key the screen is mounted under. Asking for a page while Admin covers the screen mounts it
   *  anew, on top: dialogs, and their Esc and Back layers, lie in the order they were mounted. */
  settingsRun: number;
  /** Section to open: the caller's requested section, else the last-opened one
   * (localStorage), else "display". */
  settingsSection: string;
  adminOpen: boolean;
  /** Section of tenant settings to open: the caller's requested section (deep-link), else the last-opened one
   *  (localStorage), else "signin". */
  tenantSection: string;
  /** A member tenant settings should open on (an admin notification's link). The roster
   *  consumes it once the member list is loaded, then clears it. */
  tenantMemberTarget: { slug: string; userKey: string } | null;
  // A notification that links to a tenant's section without a member (the MCP catalog's deleted
  // version notice): the tenant to show. A new object per open, so the same slug opens again.
  tenantSlugTarget: { slug: string } | null;
  /** The card of one integration OAuth app (`provider` is the app's), or the row of one sign-in method
   *  (its id), a notification links to. It names the tenant, because the
   *  view may still show another one's cards when it is set, and it is not settingsTarget, which the
   *  personal settings may be open to take. A new object per open. */
  tenantAppTarget: { slug: string; provider: string } | null;
  clearTenantAppTarget(): void;
  clearTenantMemberTarget(): void;
  /** Getting-started guide modal (re-openable first-run checklist — GuideModal). */
  guideOpen: boolean;
  /** A port the "Expose this port…" entry asked to add to the preview list. Nothing is saved
   *  until the Preview tab's Add strip is confirmed; closing the dialog drops it. */
  previewAddPort: number | null;
  /** An element inside the opened section that should be scrolled into view and flashed, named by
   *  the `data-settings-target` it carries (an agent kind for Settings > Agents). The section
   *  that owns it consumes it once its content exists (useSettingsTarget); null = nothing asked. */
  settingsTarget: string | null;
  /** The view inside the opened section that a "section:view" request named (memorysnapshots:transfer).
   *  The section's view-nav consumes it once; null = nothing asked, so the remembered view wins. */
  settingsView: string | null;
  /** The entry of the settings list a link asked for (items/link.ts). What hides it unfolds, and
   *  parts/useSettingsItemLink.ts scrolls to it and clears this. While the item is not on the page
   *  this stays set, so that it is still found when it appears. A new object per open, so the same
   *  link works twice. */
  settingsItem: { id: string } | null;
  /** As settingsItem, for tenant settings and Admin. Apart from it, because Admin may lie over the
   *  screen, and only the one `dialog` names may take it. Any other way of opening that one, and the
   *  member going to another page in it, drops it. */
  orgItem: OrgItemAsk | null;
  openOrgItem(ask: OrgItemAsk): void;
  clearOrgItem(): void;
  openSettings(section?: string, opts?: { addPort?: number; target?: string; item?: string }): void;
  /** Opens the reports at the one last open. */
  openReports(): void;
  clearSettingsTarget(): void;
  clearSettingsItem(): void;
  clearSettingsView(): void;
  clearPreviewAddPort(): void;
  closeSettings(): void;
  /** Closes the screen, then runs `go`, which shows what the screen would hide. Neither happens
   *  when the member stays with input that is not saved, so never put `go` after closeSettings().
   *  `asked`: the caller has had its answer from leaveSettingsPage, because it had work to do
   *  before the close that must not happen when the member stays. */
  closeSettingsThen(go: () => void, opts?: { asked?: boolean }): void;
  openAdmin(): void;
  closeAdmin(): void;
  openTenantSettings(section?: string, opts?: { slug?: string; userKey?: string; app?: string }): void;
  openGuide(): void;
  closeGuide(): void;
  /** Connections change tick (old connKey): bump after a connect/disconnect so
   * consumers (OnboardingCard, useConnections) refetch. */
  connTick: number;
  bumpConn(): void;
}

const without = (ask: OrgItemAsk | null, dialog: OrgItemAsk["dialog"]) => (ask?.dialog === dialog ? null : ask);

/** What a request may ask of the page it opens. Every request replaces all of it, and closing drops it. */
const NOTHING_ASKED = {
  previewAddPort: null,
  settingsTarget: null,
  settingsView: null,
  settingsItem: null,
  tenantMemberTarget: null,
  tenantSlugTarget: null,
  tenantAppTarget: null,
} satisfies Partial<SettingsUIStore>;

/** Shows `to` in the settings screen, once the page it shows now may be left. */
function show(to: SettingsPlace, ask: Partial<SettingsUIStore>): void {
  const { settingsOpen, adminOpen } = useSettingsUI.getState();
  const covered = settingsOpen && adminOpen;
  leaveSettingsPage(covered ? null : to, () =>
    useSettingsUI.setState((s) => ({
      ...NOTHING_ASKED,
      orgItem: without(s.orgItem, "tenant"),
      ...(to.area === "personal" ? { settingsSection: to.section } : { tenantSection: to.section }),
      ...ask,
      settingsArea: to.area,
      settingsOpen: true,
      settingsAsk: s.settingsAsk + 1,
      settingsRun: s.settingsRun + (covered ? 1 : 0),
    })),
  );
}

export const useSettingsUI = create<SettingsUIStore>((set, get) => ({
  settingsOpen: false,
  settingsArea: "personal",
  settingsAsk: 0,
  settingsRun: 0,
  settingsSection: lastSection() || "display",
  adminOpen: false,
  tenantSection: lastTenantSection() || "signin",
  ...NOTHING_ASKED,
  clearTenantMemberTarget: () => set({ tenantMemberTarget: null }),
  guideOpen: false,
  orgItem: null,

  openSettings(section?: string, opts?: { addPort?: number; target?: string; item?: string }) {
    // "section:view" names a view of a section that has a view-nav (memorysnapshots:transfer).
    const [sec, view] = (section ?? "").split(":");
    section = sec;
    // "connections" is a legacy alias for the merged agents tab (the old connections
    // tab was folded into it), so any caller asking for connections lands there.
    // No explicit section → restore the last-opened one (localStorage), else display.
    const to = section === "connections" ? "agents" : section || lastSection() || "display";
    show(
      { area: "personal", section: to },
      {
        previewAddPort: opts?.addPort ?? null,
        settingsTarget: opts?.target ?? null,
        settingsView: view || null,
        settingsItem: opts?.item ? { id: opts.item } : null,
      },
    );
  },
  openReports() {
    get().openSettings(lastScopeSection("reports") || "usage");
  },
  clearTenantAppTarget() {
    set({ tenantAppTarget: null });
  },
  clearSettingsTarget() {
    set({ settingsTarget: null });
  },
  clearSettingsItem() {
    set({ settingsItem: null });
  },
  openOrgItem(ask: OrgItemAsk) {
    if (ask.dialog === "admin") {
      set({ adminOpen: true, orgItem: ask });
      return;
    }
    show({ area: "tenant", section: ask.section || lastTenantSection() || "signin", slug: ask.slug || undefined }, { orgItem: ask });
  },
  clearOrgItem() {
    set({ orgItem: null });
  },
  clearSettingsView() {
    set({ settingsView: null });
  },
  clearPreviewAddPort() {
    set({ previewAddPort: null });
  },
  closeSettings() {
    get().closeSettingsThen(() => {});
  },
  closeSettingsThen(go, opts) {
    // Close-on-back is handled by ui/Modal (useBackClose); just drop the flag.
    const close = () => {
      set((s) => ({ ...NOTHING_ASKED, settingsOpen: false, orgItem: without(s.orgItem, "tenant") }));
      go();
    };
    if (opts?.asked) close();
    else leaveSettingsPage(null, close);
  },

  // The admin modal rides on the same ui/Modal as the personal settings, so close-on-back is
  // handled by useBackClose (AdminTab stacks the drill-down levels on top of it). Where it was
  // left is restored by AdminTab itself (lastAdminPlace); only openOrgItem asks for a place in it.
  openAdmin() {
    set((s) => ({ adminOpen: true, orgItem: without(s.orgItem, "admin") }));
  },
  closeAdmin() {
    set((s) => ({ adminOpen: false, orgItem: without(s.orgItem, "admin") }));
  },

  // Like personal settings, no explicit section → restore the last-opened one (localStorage), else
  // sign-in (#1100).
  openTenantSettings(section?: string, opts?: { slug?: string; userKey?: string; app?: string }) {
    const { slug, userKey, app } = opts ?? {};
    show(
      { area: "tenant", section: section || lastTenantSection() || "signin", slug, userKey: slug && userKey },
      {
        tenantMemberTarget: slug && userKey ? { slug, userKey } : null,
        tenantSlugTarget: slug && !userKey ? { slug } : null,
        tenantAppTarget: slug && app ? { slug, provider: app } : null,
      },
    );
  },

  // Close-on-back comes from ui/Modal (useBackClose), like the settings dialog.
  openGuide: () => set({ guideOpen: true }),
  closeGuide: () => set({ guideOpen: false }),

  connTick: 0,
  bumpConn: () => set((s) => ({ connTick: s.connTick + 1 })),
}));
