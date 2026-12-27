// af-aws-exec's Console login requests (ADR 0102). The notification only says "look": the
// outbox is writable by every agent, so what the toast and the modal show — profile,
// account, role, who asks — always comes from GET /api/aws-login, which the Agent joins
// with Settings. An id the Agent does not list shows nothing.
import { create } from "zustand";
import { api } from "../../core/api/client.ts";
import { getFoldScopeRev } from "../../lib/foldStore.ts";
import { deadlineFrom } from "../cloudlogin/countdown.ts";

export interface AwsLoginWaiter {
  session?: string;
  command?: string;
}

export interface AwsLoginRequest {
  id: string;
  profile: string;
  label: string;
  accountId: string;
  roleName: string;
  waiters: AwsLoginWaiter[];
  firstAt: string;
  lastAt: string;
  /** When the Agent drops the request, on this browser's clock (deadlineFrom); null while a
   *  login attempt for it runs, or when the Agent gave no countdown. */
  deadline?: number | null;
  /** The shared sign-in the login is for (ADR 0125), and the profiles whose runs wait on it;
   *  absent from an Agent that predates sign-ins. */
  signIn?: string;
  profiles?: string[];
}

/** A shared sign-in's login (ADR 0125), as GET /api/aws-login/profiles lists it: one state for
 *  every member. */
export interface AwsSignInState {
  name: string;
  state: string;
  expiresAt?: string;
  expiresInSec?: number;
  expiring?: boolean;
  profiles: string[];
}

/** A Settings profile whose cached login ends soon, as GET /api/aws-login/profiles lists it (#1029). */
export interface AwsProfileExpiry {
  name: string;
  label: string;
  accountId: string;
  roleName: string;
  /** The end the Agent knows, RFC 3339 UTC. The Agent decides "expiring" on its own clock. */
  expiresAt: string;
  /** The same end on this browser's clock, from the Agent's seconds left (deadlineFrom). */
  deadline?: number | null;
}

/** A Settings profile and its login, as GET /api/aws-login/profiles lists it (#1477). */
export interface AwsProfileState {
  name: string;
  label: string;
  accountId: string;
  roleName: string;
  /**
   * "signed_in" | "renew" | "none" — the Agent's reading of the profile's token cache; a
   * role-chaining profile carries its source's. "source_unavailable": a chain whose source is
   * missing or not exported, so there is no login to follow.
   */
  state: string;
  /** The Settings profile a role-chaining profile follows; absent on an SSO profile and from an older Agent. */
  source?: string;
  /** The login's end when it cannot renew, RFC 3339 UTC; "" when no end is known. */
  expiresAt: string;
  expiring: boolean;
  /** expiresAt on this browser's clock, from the Agent's seconds left (deadlineFrom). */
  deadline?: number | null;
  /** The shared sign-in the profile is in (ADR 0125); its state is the sign-in's. */
  signIn?: string;
  /** An SSO profile's access portal (consoleShortcut); absent on a chain and from an older Agent. */
  startUrl?: string;
}

/** What a profile's login modal needs; a subset of both lists, so either can open it. */
export interface AwsLoginTarget {
  name: string;
  label: string;
  accountId: string;
  roleName: string;
}

/** One warning per profile and end: a re-login moves the end, so it can warn again. */
export const expiryKey = (p: AwsProfileExpiry) => p.name + "|" + p.expiresAt;

interface AwsLoginState {
  requests: AwsLoginRequest[];
  /** Requests whose toast the member closed in this tab; the next reload shows them again. */
  hidden: Record<string, true>;
  /** The request whose login modal is open, if any. */
  modal: string | null;
  refresh(): Promise<void>;
  /** Back to the never-asked state: everything here describes the previous tenant's workspace. */
  reset(): void;
  hide(id: string): void;
  open(id: string): void;
  close(): void;
  /** Every Settings profile the Agent last listed; null until it has answered once. */
  profiles: AwsProfileState[] | null;
  /** The shared sign-ins the Agent last listed (ADR 0125), one login state each; [] from an
   *  Agent that predates sign-ins. */
  signIns: AwsSignInState[];
  /** Profiles the Agent lists as expiring. */
  expiring: AwsProfileExpiry[];
  /** Expiry warnings (expiryKey) the member closed in this tab. */
  hiddenExpiry: Record<string, true>;
  /**
   * The profile whose login modal an expiry warning opened, as the Agent listed it then. A
   * snapshot: once open, the modal outlives the warning (the old token may run out while the
   * device code waits), and only closing it clears this.
   */
  profileModal: AwsLoginTarget | null;
  /** Returns the fresh list, or null when the Agent could not be asked (the old list stays). */
  refreshExpiry(): Promise<AwsProfileExpiry[] | null>;
  hideExpiry(key: string): void;
  /** Opens the modal for a profile from the Agent's list (the toast, the WS bar chip). */
  showProfile(p: AwsLoginTarget): void;
  /** Opens the modal for a name from a notification, only if the Agent lists it as expiring. */
  openProfile(name: string): Promise<void>;
  closeProfile(): void;
  /** Profiles a logout is running for; their buttons stay off until it answers. */
  loggingOut: Record<string, true>;
  /**
   * Logs the workspace out of one profile, then re-reads the list. scope is the getFoldScopeRev()
   * the member pressed under: under any other user or tenant the call sends nothing, and an answer
   * that arrives there is dropped ("scope_changed"). A second call while one runs is refused.
   */
  logoutProfile(name: string, scope: number): Promise<AwsLogoutResult>;
}

/** POST api/aws-login/profiles/{name}/logout as the Agent sends it (awsx.ProfileLogoutWire). */
export interface AwsLogoutWire {
  revoked: boolean;
  alreadyEnded?: boolean;
  noToken?: boolean;
  message?: string;
  /** Every profile the logout signed out: the members of a shared sign-in, or the profile alone. */
  profiles: string[];
}

/**
 * The Agent's answer to a logout. revoked is false when AWS could not be told (the workspace
 * is signed out all the same), when there was no login to revoke (noToken), or when the session
 * at AWS had already ended (alreadyEnded: AWS refused to renew the expired login).
 */
export type AwsLogoutResult =
  | { ok: true; revoked: boolean; alreadyEnded: boolean; noToken: boolean; message: string; profiles: string[] }
  | { ok: false; code: string; message: string };

export const useAwsLoginStore = create<AwsLoginState>((set, get) => ({
  requests: [],
  hidden: {},
  modal: null,
  async refresh() {
    const scope = getFoldScopeRev();
    let d: { requests?: (AwsLoginRequest & { expiresInSec?: unknown })[]; error?: unknown } | null = null;
    try {
      d = await api("api/aws-login");
    } catch {
      return; // a dropped connection proves nothing; the next poll asks again
    }
    if (!d || d.error || !Array.isArray(d.requests)) return;
    if (getFoldScopeRev() !== scope) return; // asked as another user, or under another tenant
    const now = Date.now();
    set({ requests: d.requests.map((r) => ({ ...r, deadline: deadlineFrom(r.expiresInSec, now) })) });
  },
  reset() {
    set({ requests: [], hidden: {}, modal: null, profiles: null, signIns: [], expiring: [], hiddenExpiry: {}, profileModal: null });
  },
  hide(id) {
    set((s) => ({ hidden: { ...s.hidden, [id]: true } }));
  },
  open(id) {
    set({ modal: id });
  },
  close() {
    set({ modal: null });
  },
  profiles: null,
  signIns: [],
  expiring: [],
  hiddenExpiry: {},
  profileModal: null,
  async refreshExpiry() {
    const scope = getFoldScopeRev();
    let d: { profiles?: unknown[]; signIns?: unknown; error?: unknown } | null = null;
    try {
      d = await api("api/aws-login/profiles");
    } catch {
      return null;
    }
    if (!d || d.error || !Array.isArray(d.profiles)) return null;
    if (getFoldScopeRev() !== scope) return null; // asked as another user, or under another tenant
    const now = Date.now();
    const profiles: AwsProfileState[] = [];
    for (const raw of d.profiles) {
      const p = raw as Record<string, unknown>;
      if (typeof p?.name !== "string" || !p.name) continue;
      profiles.push({
        name: p.name,
        label: String(p.label ?? ""),
        accountId: String(p.accountId ?? ""),
        roleName: String(p.roleName ?? ""),
        state: String(p.state ?? ""),
        source: typeof p.source === "string" ? p.source : "",
        expiresAt: typeof p.expiresAt === "string" ? p.expiresAt : "",
        expiring: p.expiring === true,
        deadline: deadlineFrom(p.expiresInSec, now),
        ...(typeof p.signIn === "string" && p.signIn ? { signIn: p.signIn } : {}),
        ...(typeof p.startUrl === "string" && p.startUrl ? { startUrl: p.startUrl } : {}),
      });
    }
    const signIns: AwsSignInState[] = [];
    for (const raw of Array.isArray(d.signIns) ? d.signIns : []) {
      const si = raw as Record<string, unknown>;
      if (typeof si?.name !== "string" || !si.name) continue;
      signIns.push({
        name: si.name,
        state: String(si.state ?? ""),
        expiresAt: typeof si.expiresAt === "string" ? si.expiresAt : "",
        expiring: si.expiring === true,
        profiles: Array.isArray(si.profiles) ? si.profiles.filter((x): x is string => typeof x === "string") : [],
      });
    }
    const expiring: AwsProfileExpiry[] = profiles
      .filter((p) => p.expiring && p.expiresAt)
      .map(({ name, label, accountId, roleName, expiresAt, deadline }) => ({ name, label, accountId, roleName, expiresAt, deadline }));
    set({ profiles, signIns, expiring });
    return expiring;
  },
  hideExpiry(key) {
    set((s) => ({ hiddenExpiry: { ...s.hiddenExpiry, [key]: true } }));
  },
  showProfile(p) {
    set({ profileModal: p });
  },
  async openProfile(name) {
    // Only this answer counts: a failed ask leaves the old list, which may name a profile that
    // has since been logged in again or ended.
    const fresh = await get().refreshExpiry();
    const p = fresh?.find((x) => x.name === name);
    if (p) set({ profileModal: p });
  },
  closeProfile() {
    set({ profileModal: null });
  },
  loggingOut: {},
  async logoutProfile(name, scope) {
    // The request carries the tenant selected when it is sent: a press made under another one
    // would sign out a same-named profile of a different workspace.
    if (getFoldScopeRev() !== scope) return { ok: false, code: "scope_changed", message: "" };
    // === true, not truthiness: a profile named "constructor" would read Object.prototype's.
    if (get().loggingOut[name] === true) return { ok: false, code: "busy", message: "" };
    set((s) => ({ loggingOut: { ...s.loggingOut, [name]: true } }));
    let d: (Partial<Record<keyof AwsLogoutWire, unknown>> & { error?: { code?: string; message?: string } }) | null;
    try {
      d = await api(`api/aws-login/profiles/${encodeURIComponent(name)}/logout`, { method: "POST" });
    } catch (e) {
      d = { error: { code: "", message: String((e as Error)?.message || e) } };
    } finally {
      set((s) => {
        const { [name]: _, ...rest } = s.loggingOut;
        return { loggingOut: rest };
      });
    }
    // An answer about the previous workspace says nothing about this one.
    if (getFoldScopeRev() !== scope) return { ok: false, code: "scope_changed", message: "" };
    // Whatever the answer, the cache may have changed under the list.
    void get().refreshExpiry();
    if (!d || d.error) return { ok: false, code: d?.error?.code || "", message: d?.error?.message || "" };
    // An Agent that predates shared sign-ins sends no profiles: the profile alone was signed out.
    const profiles = Array.isArray(d.profiles) ? d.profiles.filter((p): p is string => typeof p === "string") : [name];
    return {
      ok: true,
      revoked: d.revoked === true,
      alreadyEnded: d.alreadyEnded === true,
      noToken: d.noToken === true,
      message: String(d.message ?? ""),
      profiles,
    };
  },
}));

/** Who asks, as one line: the sessions and commands of the waiters, never the account. */
export function waitersLine(r: AwsLoginRequest): string {
  const parts = r.waiters.map((w) => [w.session, w.command].filter(Boolean).join(" · ")).filter(Boolean);
  return Array.from(new Set(parts)).join(", ");
}
