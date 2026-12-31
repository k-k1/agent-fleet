// The ui-prefs server sync: the debounced save of this tab's changes, the hydrate that merges the
// server copy in, the record of whose copy this browser holds, and the resync across an identity
// switch. Every rule about which key may cross which way is read off the descriptors' scopes
// (prefs.ts). Re-exported from lib/settings.ts.
//
// ui-prefs sync has lost user data before: settingsEquivalence.dom.test.tsx pins what every save stores,
// merge result and timer here, and a change to any of them is a behaviour change, not a refactor.
import { useSyncExternalStore } from "react";
import { api, apiJSON } from "../../core/api/client.ts";
import { isMap, prefsChanges, rebase, sameJSON, valueAt, withChanges, type PrefsChange, type PrefsCopy } from "./edits.ts";
import {
  DEFAULTS,
  isAccumulatedSetting,
  isAgentDefaultedSetting,
  isDeviceLocalSetting,
  isLearnedSetting,
  isMachineWrittenSetting,
  marksDeletion,
  MERGEABLE_KEYS,
  migrateIncoming,
  normalizeMerged,
  sameValue,
  settingMerge,
  type Settings,
} from "./prefs.ts";
import {
  fillRecommendedModelMaps,
  knownLaunchDefaults,
  migrateAiAssistPrefs,
  normalizeAgentLaunchDefaults,
  normalizeAssistantOrder,
} from "./normalize.ts";
import { applyToPage, getSettings, notify, persist, setState, writeRecord } from "./store.ts";

// The notification table pins its device-local cells off a synced key on every hydrate
// (features/notifications/prefs.ts pinSyncedFallbacks). lib/ may not import features/ (ADR 0124),
// so lib/settings.ts hands the function in at load; until then nothing is pinned.
let pinNotifyFallbacks: (s: Settings) => Record<string, boolean> | null = () => null;

export function setNotifyFallbackPinner(fn: (s: Settings) => Record<string, boolean> | null): void {
  pinNotifyFallbacks = fn;
}

// Debounced mirror of the full settings object to the per-user server store. Best
// effort: if the workspace is stopped / agent unreachable, localStorage still holds it.
let saveTimer: ReturnType<typeof setTimeout> | null = null;
let saveInFlight: Promise<void> | null = null;
// Only the newest PUT's answer speaks for the sync state: an older one landing late (or the
// previous owner's, across an identity switch) must not overwrite it.
let saveGen = 0;
// Keys whose save landed, with the landing's number: a read that began before that landing may
// answer with the value from before it, and `unsaved` no longer guards the key once it has landed.
// Only a read started before the landing guards the key against that answer (hydrateUIPrefsOnce);
// emptied when no read is out. The owner's keys only: an identity switch clears it.
const landedAt = new Map<keyof Settings, number>();
// The same for a default stored where nothing was. A read from before holds nothing there; any value
// it does hold is newer, so there is nothing to guard.
const filledAt = new Map<string, number>();
let landedSeq = 0;
// Server-synced keys changed on this tab and not yet confirmed saved, with a per-key change
// count so a save only confirms the version it carried. A hydrate keeps these local values
// over the server's: without that, the only ways out of a failed save were to lose the change
// (server wins) or to PUT the whole tab's state blind over what other devices saved since.
const unsaved = new Map<keyof Settings, number>();
let changeSeq = 0;
// For each unsaved key, the value on screen when the member began to change it. What differs from it
// is this tab's change; the rest of the key follows the server.
const before = new Map<keyof Settings, unknown>();

function dropUnsaved(k: keyof Settings): void {
  unsaved.delete(k);
  before.delete(k);
}

function dropAllUnsaved(): void {
  unsaved.clear();
  before.clear();
}

// The server copy as this tab last knew it, as stored (before any migration or normaliser), and whose
// it is. A save sends what differs from it, so it moves only with what the server is known to hold.
let known: { owner: string; copy: PrefsCopy } | null = null;
// Edits that may have been stored although no answer said so. A later read can show their values,
// which are then this tab's own and not another's.
let unanswered: { changes: PrefsChange[]; at: number }[] = [];
// How many saves ended that way, and how many of them the newest read came after. The next save
// compares with what the server holds now, so it reads first while the two differ.
let unclear = 0;
let unclearRead = 0;

// Longest a request may take, and how long after it was sent it might still be stored: giving up on it
// here does not stop a proxy that has it.
const REQUEST_MS = 30_000;
const LATE_MS = 90_000;
let lateTimer: ReturnType<typeof setTimeout> | null = null;

const young = (u: { at: number }): boolean => Date.now() - u.at < LATE_MS;
// The unanswered edits that would be stored if they arrived now: every value they expect is there.
// One that would not is kept all the same: the member may set the expected value again.
const fits = (copy: PrefsCopy) => unanswered.filter((u) => u.changes.every((c) => sameJSON(valueAt(copy, c.path), c.was)));
const canStillLand = (copy: PrefsCopy) => fits(copy).filter(young);

// Whose settings are in memory; null until a read or an identity switch has settled it. Another tab
// may write its own owner into the shared record (OWNER_KEY) at any time, which says nothing here.
let stateOwner: string | null = null;
// After an identity switch: the settings on screen are still the previous owner's, apart from what
// was changed since (`unsaved`). They stay for the eye until the new owner's copy is read.
let leftover = false;
// Settings of a recorded owner's local copy that the server lacks, read while the user is not known
// (whoami failed at boot). The server answers for whoever is signed in, so they stay on screen and
// are not sent: a save would store them as that member's.
const withheld = new Set<keyof Settings>();
// Whose local copy that was; the settings are that owner's again when whoami names them.
let withheldFrom = "";
// For a withheld setting changed here, what the server held for it at that time.
const heldBase = new Map<string, unknown>();

function releaseWithheld(): void {
  withheld.clear();
  heldBase.clear();
  withheldFrom = "";
}
// Counts identity switches.
let ownerEpoch = 0;

/** Whether this tab's settings have reached the Agent's ui-prefs. The Console applies a change at
 *  once and saves it later, so while a save is failing the screen shows one setting and the Agent
 *  acts on another (a model un-hidden on screen is refused at launch; one hidden still runs) —
 *  the member has to be told, not just the console. */
export type PrefsSyncState = "synced" | "pending" | "failed";
let syncState: PrefsSyncState = "synced";
const syncSubs = new Set<() => void>();

function setSyncState(next: PrefsSyncState): void {
  if (syncState === next) return;
  syncState = next;
  syncSubs.forEach((fn) => fn());
}

export const prefsSyncState = (): PrefsSyncState => syncState;

/** Called on every sync-state change; returns the unsubscribe. */
export function subscribePrefsSync(fn: () => void): () => void {
  syncSubs.add(fn);
  return () => void syncSubs.delete(fn);
}

export function usePrefsSyncState(): PrefsSyncState {
  return useSyncExternalStore(
    (fn) => {
      syncSubs.add(fn);
      return () => void syncSubs.delete(fn);
    },
    prefsSyncState,
    prefsSyncState,
  );
}

/** Called with the keys whose change in this tab was not saved, because another tab or device had
 *  changed the same setting meanwhile. The state already holds that value. Returns the unsubscribe. */
export function subscribePrefsConflict(fn: (keys: (keyof Settings)[]) => void): () => void {
  conflictSubs.add(fn);
  return () => void conflictSubs.delete(fn);
}

const conflictSubs = new Set<(keys: (keyof Settings)[]) => void>();
let conflicts = 0;

function tellConflict(keys: (keyof Settings)[]): void {
  if (!keys.length) return;
  conflicts++;
  conflictSubs.forEach((fn) => fn(keys));
}

/** waitPrefsSaved resolves true once every change made so far has reached the Agent's ui-prefs,
 *  false when the save fails, a change gives way to another tab's, the user or tenant changes, or
 *  ms pass first. For an action whose effect the Agent decides (the
 *  member layer's reset): the page refreshes what the Agent shows only after the Agent can see the
 *  change, and says so when it cannot. */
export function waitPrefsSaved(ms = 15_000): Promise<boolean> {
  return new Promise((resolve) => {
    let unsub = (): void => {};
    const conflictsAtStart = conflicts;
    const epoch = ownerEpoch;
    const timer = setTimeout(() => done(false), ms);
    function done(ok: boolean): void {
      clearTimeout(timer);
      unsub();
      resolve(ok);
    }
    const check = (): void => {
      // "synced" is set only once the last save carrying every unsaved change has landed (the
      // flight's own .then), so it needs no wait for its .finally, which notifies nobody.
      if (conflicts !== conflictsAtStart || ownerEpoch !== epoch) done(false);
      else if (syncState === "synced" && unsaved.size === 0 && !saveTimer) done(true);
      else if (syncState === "failed") done(false);
    };
    unsub = subscribePrefsSync(check);
    check();
  });
}

/** Try again now: read the server copy (the unsaved keys stay local over it), then send. */
export function retryPrefsSync(): void {
  if (saveTimer || saveInFlight) return; // already on its way
  hydrateAttempt = 0;
  void hydrateUIPrefs();
}

// Whose server copy this browser's localStorage was last merged with, as "tenant|user". Read at
// the first hydrate: localStorage outlives a sign-out, so without it a previous account's
// accumulated data (working sets, hidden models, …) cannot be told from this account's
// unsynced data. The source is set by the app shell; unset, or with the user not yet resolved,
// the owner is unknown and every owner-dependent step takes its conservative branch.
const OWNER_KEY = "af-display-settings-owner";
let ownerSource: () => string = () => "";

export function setPrefsOwnerSource(fn: () => string): void {
  ownerSource = fn;
}

// Recorded while the stored settings are one owner's with another's changes on them: nobody's, so
// that a reload in between takes none of them for its own. No owner looks like this (tenant|user).
const MIXED_OWNER = "mixed";

function readStoredOwner(): string {
  try {
    return localStorage.getItem(OWNER_KEY) || "";
  } catch {
    return "";
  }
}

function recordOwner(owner: string): void {
  if (!owner) return;
  try {
    localStorage.setItem(OWNER_KEY, owner);
  } catch {}
}

// Has the server's ui-prefs been read even once? Nothing may be sent before that read succeeds: an
// unhydrated state is only this browser's localStorage or DEFAULTS, not necessarily the user's
// settings, and saving it over the server's
// wipes the real data (learned suggestions, pins, usage tallies, keybindings) with
// defaults. Damage: a GET returning 502 right after a workspace restart, together with an empty
// localStorage, let the learning from a single mirror reply PUT the full default set over the
// server, and it propagated from there to every other device.
let prefsLoaded = false;
// The owner whose server copy the last successful read brought in. prefsLoaded never goes back to
// false, so after a tenant or user switch this is what says the copy in memory is not the new
// owner's yet, however many reads of theirs have failed since.
let readOwner: string | null = null;
// Local changes made before that read succeeded. Sent once, all together, as soon as it does.
let savePending = false;
// Only ever true in tests (set by cancelPrefsTimersForTest); production never calls it.
let testQuiesced = false;
let hydrateRetry: ReturnType<typeof setTimeout> | null = null;
let hydrateAttempt = 0;
// Left unfetched, changes would never sync, so retry a few times independently, starting from a
// short interval. Once those are used up, App's focus / visibilitychange (refreshUIPrefs) picks
// it up.
const HYDRATE_RETRY_MS = [2_000, 5_000, 15_000, 30_000, 60_000];

function scheduleHydrateRetry(): void {
  if (prefsLoaded || hydrateRetry || testQuiesced) return;
  if (hydrateAttempt >= HYDRATE_RETRY_MS.length) {
    // Out of automatic retries with a change still waiting: it has not reached the Agent.
    if (savePending) setSyncState("failed");
    return;
  }
  const wait = HYDRATE_RETRY_MS[hydrateAttempt++];
  hydrateRetry = setTimeout(() => {
    hydrateRetry = null;
    void hydrateUIPrefs();
  }, wait);
}

// Called the moment the server's current values have been read. Pending local changes are sent
// out here, and not before.
function markPrefsLoaded(): void {
  prefsLoaded = true;
  readOwner = stateOwner = ownerSource();
  leftover = false;
  hydrateAttempt = 0;
  if (hydrateRetry) {
    clearTimeout(hydrateRetry);
    hydrateRetry = null;
  }
  if (savePending) {
    savePending = false;
    scheduleServerSave();
  } else if (syncState === "failed" && !saveTimer && !saveInFlight && unsaved.size === 0) {
    // The read that failed is now done and nothing is waiting to go out.
    setSyncState("synced");
  }
}

export function scheduleServerSave(): void {
  if (testQuiesced) return; // between tests: see cancelPrefsTimersForTest
  if (!prefsLoaded) {
    savePending = true;
    // A failure stays shown until something lands; otherwise the change is waiting for the read.
    if (syncState !== "failed") setSyncState("pending");
    scheduleHydrateRetry();
    return;
  }
  if (syncState !== "failed") setSyncState("pending");
  if (saveTimer) clearTimeout(saveTimer);
  saveTimer = setTimeout(() => {
    saveTimer = null;
    const gen = ++saveGen;
    const sentFor = ownerSource();
    // One at a time: a save names the values it expects to find, and those are not known while an
    // earlier one is out.
    const earlier = saveInFlight;
    const flight: Promise<void> = (earlier ? earlier.then(() => sendSave(gen, sentFor)) : sendSave(gen, sentFor))
      .then(() => {
        if (gen !== saveGen || saveTimer) return;
        if (unsaved.size === 0) setSyncState("synced");
        // The user became known while the save was on its way (boot): it stopped, and what waits is
        // still this member's. A real switch has emptied `unsaved` and moved saveGen on.
        else if (ownerSource() !== sentFor) scheduleServerSave();
        // Stored, but an earlier edit may still arrive over it (see lookAgainLater).
        else setSyncState("pending");
      })
      // Swallowing a failure means believing the settings are synced when they are not. A
      // permanent failure such as exceeding the 64 KiB limit (413) is only visible here, so it
      // must always be logged — and shown (usePrefsSyncState).
      .catch((e) => {
        warnPrefsSaveFailed(e);
        if (gen === saveGen) setSyncState("failed");
      })
      .finally(() => {
        if (saveInFlight === flight) saveInFlight = null;
      });
    saveInFlight = flight;
  }, 600);
}

// A request with an end: a hung one must not stall every setting's sync.
function inTime<T>(request: (signal: AbortSignal) => Promise<T>): Promise<T> {
  const stop = new AbortController();
  let timer: ReturnType<typeof setTimeout>;
  const late = new Promise<never>((_, reject) => {
    timer = setTimeout(() => {
      stop.abort();
      reject(new Error("the request took too long"));
    }, REQUEST_MS);
  });
  return Promise.race([request(stop.signal), late]).finally(() => clearTimeout(timer));
}

// How often one save may find the server copy changed under it before it gives up as failed.
const SAVE_TRIES = 4;

// Sends what differs from the server copy, each place with the value known to be there. When one was
// changed meanwhile the Agent stores nothing: the copy is read again, the member's changes are put on
// it (a place somebody else changed keeps that value) and the rest is sent. Throws when it fails.
async function sendSave(gen: number, sentFor: string): Promise<void> {
  // A later save carries everything this one would; after an owner switch nothing here is theirs.
  const superseded = () => gen !== saveGen || ownerSource() !== sentFor;
  let cap = SERVER_PREFS_MAX_BYTES;
  let full = false;
  for (let tries = 0; ; tries++) {
    if (superseded()) return;
    // Nothing known to compare with, or values whose fate is not known: read before the first try.
    if (known?.owner !== sentFor || (tries === 0 && unclear > unclearRead)) {
      const read: { error?: unknown } = {};
      await hydrateUIPrefsOnce({ held: false }, read);
      if (superseded()) return;
      if (read.error || known?.owner !== sentFor) throw read.error ?? new Error("the server copy could not be read");
    }
    const carried = new Map(unsaved);
    for (const k of unsent()) carried.delete(k);
    const state = getSettings();
    const { changes, over } = withinCap(known.copy, changesToSend(known.copy, state), cap);
    if (!changes.length) return landed(carried, state, changes, sentFor);
    if (tries === SAVE_TRIES) {
      if (full) throw { code: "too_large" };
      if (!unsaved.size) return; // only defaults and migrated values are left; the next save takes them
      throw new Error("the settings kept changing elsewhere");
    }
    const sent = { changes, at: Date.now() };
    unanswered.push(sent);
    let err: any;
    try {
      err = (await inTime((signal) => apiJSON("api/env/ui-prefs/edit", "POST", { changes }, undefined, { signal })))?.error;
    } catch (e) {
      err = e;
    }
    if (!err) {
      unanswered = unanswered.filter((u) => u !== sent);
      for (const c of over) carried.delete(c.path[0] as keyof Settings);
      landed(carried, state, changes, sentFor);
      // The rest was saved; what does not fit is this tab's alone, and shown as not saved.
      if (over.length) throw { code: "too_large", keys: over.map((c) => c.path[0]) };
      return;
    }
    if (refused(err)) unanswered = unanswered.filter((u) => u !== sent);
    else unclear++;
    if (superseded()) return;
    if (noEditRoute(err)) return saveWhole(sentFor);
    if (err.code === "too_large" || httpStatus(err) === 413) {
      // Either the copy grew elsewhere, or it is counted differently there: read it, and the second
      // time leave out more.
      if (full) cap = Math.min(cap, storedSize(withChanges(known.copy, changes))) - 1;
      full = true;
    } else if (err.code !== "prefs_conflict") throw err;
    const read: { error?: unknown } = {};
    await hydrateUIPrefsOnce({ held: false }, read);
    if (read.error && !superseded()) throw read.error;
  }
}

// Reads and compares again once the unanswered edits are too old to arrive.
function lookAgainLater(): void {
  if (lateTimer || testQuiesced) return;
  const wait = Math.max(...unanswered.map((u) => u.at)) + LATE_MS - Date.now();
  lateTimer = setTimeout(() => {
    lateTimer = null;
    unclear++; // read first
    scheduleServerSave();
  }, Math.max(wait, 1_000));
}

// Keys the Agent removes from what it stores (retiredPrefKeys in ui_prefs.go).
const AGENT_DROPS = ["memoryReview", "memoryReviewAuto"];

// The bytes the Agent stores for a value: Go writes U+2028 and U+2029 as six-byte escapes.
function storedSize(v: unknown): number {
  if (v === undefined) return 0;
  const text = JSON.stringify(v);
  return new TextEncoder().encode(text).length + 3 * (text.match(/[\u2028\u2029]/g)?.length ?? 0);
}

// The Agent refuses a copy over its cap whole. Two tabs can each stay below it and be over it
// together; the changes that add most are then left out, so that one of them does not keep every
// other setting from being saved.
function withinCap(copy: PrefsCopy, changes: PrefsChange[], cap: number): { changes: PrefsChange[]; over: PrefsChange[] } {
  const size = storedSize;
  copy = { ...copy };
  for (const k of AGENT_DROPS) delete copy[k];
  if (size(withChanges(copy, changes)) <= cap) return { changes, over: [] };
  const grows = (c: PrefsChange): number => size(c.now) - size(c.was);
  const left = [...changes].sort((a, b) => grows(a) - grows(b));
  const over: PrefsChange[] = [];
  while (left.length && size(withChanges(copy, left)) > cap) over.push(left.pop()!);
  // Nothing fits: let the Agent answer.
  return left.length ? { changes: left, over } : { changes, over: [] };
}

const httpStatus = (err: any): number => (typeof err?.status === "number" ? err.status : Number(/^http_(\d{3})$/.exec(String(err?.code))?.[1] ?? 0));

// An answer that says nothing was stored. Any other failure (a proxy's 502, a broken connection) can
// come after the Agent stored the edit.
const refused = (err: any): boolean => err?.code === "prefs_conflict" || err?.code === "too_large" || (httpStatus(err) >= 400 && httpStatus(err) < 500);

// An Agent from before the route. The Console is served by the Control Plane, so it is newer than the
// Agent of a workspace that has not restarted since the update.
const noEditRoute = (err: any): boolean => httpStatus(err) === 404 || httpStatus(err) === 405;

// The withheld settings, but for a single choice made since: that replaces the old value whole.
const unsent = (): (keyof Settings)[] => [...withheld].filter((k) => !unsaved.has(k) || editedInPlace(k));

// Whether a change to the setting keeps the rest of its old value: a list, a map or free text.
const editedInPlace = (k: keyof Settings): boolean =>
  isAccumulatedSetting(k) || typeof DEFAULTS[k] === "object" || k === "workItemBranchTemplate" || k === "defaultModel";

// What turns the server copy into this tab's settings. Keys this Console does not know are left
// alone; what a save takes away is a retired key and one that belongs to a device.
function changesToSend(copy: PrefsCopy, s: Settings): PrefsChange[] {
  const want = JSON.parse(JSON.stringify(serverPrefs(s))) as PrefsCopy;
  for (const k of Object.keys(want)) if (!(k in DEFAULTS)) delete want[k];
  for (const k of unsent()) {
    if (k in copy) want[k] = copy[k];
    else delete want[k];
  }
  const gone = Object.keys(copy).filter((k) => !(k in want) && (RETIRED_SERVER_KEYS.has(k) || k in DEFAULTS));
  return prefsChanges(copy, want, gone);
}

// The server holds `changes` and with them every change in `carried`.
function landed(carried: Map<keyof Settings, number>, sent: Settings, changes: PrefsChange[], sentFor: string): void {
  // Only the owner now signed in counts: a previous owner's save landing after an identity switch
  // says nothing about the new owner's keys.
  const mine = ownerSource() === sentFor;
  if (mine) {
    const seq = ++landedSeq;
    for (const c of changes) {
      const k = c.path[0] as keyof Settings;
      if (c.path.length > 1 || c.was !== undefined || carried.has(k)) landedAt.set(k, seq);
      else filledAt.set(k, seq);
    }
    if (known?.owner === sentFor) known = { owner: sentFor, copy: withChanges(known.copy, changes) };
    // An entry that went without the rest of its key (see withinCap) is no longer a change of this tab.
    for (const { path: [k, name], now } of changes) {
      const key = k as keyof Settings;
      if (name === undefined || carried.has(key) || !unsaved.has(key)) continue;
      const was = before.get(key);
      const next: PrefsCopy = isMap(was) ? { ...was } : {};
      if (now === undefined) delete next[name];
      else next[name] = now;
      before.set(key, next);
    }
  }
  for (const [k, seq] of carried) {
    if (unsaved.get(k) === seq) dropUnsaved(k);
    else if (mine && unsaved.has(k)) before.set(k, sent[k]); // changed again since
  }
  if (mine) guardAgainstLateEdits();
}

// A setting that an unanswered edit would still change counts as unsaved although the server holds
// this tab's value: the edit may arrive after this, and what the tab shows now has to win. Every
// setting of such an edit, whichever of them was saved last: it is stored whole or not at all.
function guardAgainstLateEdits(): void {
  if (!known) return;
  const shown = JSON.parse(JSON.stringify(getSettings()));
  const late = canStillLand(known.copy).flatMap((u) => u.changes).filter((c) => !sameJSON(valueAt(shown, c.path), c.now));
  for (const k of new Set(late.map((c) => c.path[0] as keyof Settings))) {
    if (!(k in DEFAULTS) || unsaved.has(k)) continue;
    before.set(k, getSettings()[k]);
    unsaved.set(k, ++changeSeq);
  }
  if (!late.length) return;
  lookAgainLater();
  if (syncState === "synced") setSyncState("pending");
}

// The save of an Agent without the edit route: the whole object, where the last writer wins.
async function saveWhole(sentFor: string): Promise<void> {
  // A mergeable key changed here is first merged with the server's copy, so a stale tab's save
  // adds to what other tabs and devices saved instead of replacing it.
  if (MERGEABLE_KEYS.some((k) => unsaved.has(k))) await mergeServerCopiesBeforeSave();
  if (ownerSource() !== sentFor) return;
  const carried = new Map(unsaved);
  const state = getSettings();
  // Device-local keys are not sent to the server; they never leave this device.
  const body = serverPrefs(state);
  for (const k of unsent()) {
    if (known?.owner === sentFor && k in known.copy) (body as PrefsCopy)[k] = known.copy[k];
    else delete body[k];
    carried.delete(k);
  }
  const res = await inTime((signal) => apiJSON("api/env/ui-prefs", "PUT", body, undefined, { signal }));
  if (res && typeof res === "object" && res.error) throw res.error;
  if (ownerSource() === sentFor) known = { owner: sentFor, copy: JSON.parse(JSON.stringify(body)) };
  landed(carried, state, Object.keys(body).map((k) => ({ path: [k] })), sentFor);
}

// Longest the pre-save read may hold the PUT back. A hung read must not stall every setting's sync.
const PREMERGE_READ_MS = 5_000;

// Reads the server copy and merges the keys that declare a merge into this tab's state. A failed
// or slow read, or an owner switch while it was in flight, changes nothing; the save then goes
// out as it did before (a later hydrate merges back what it would have kept).
//
// Not atomic: this save compares nothing, so two tabs that save in the same instant can
// both read before either PUT lands and the later PUT wins, losing the other's entry until that
// tab's next hydrate restores it. Likewise an older build that does not know the entry shape
// reads the map as empty and can save {} until a current tab restores it. Both end in choosing a
// repository once more, never in a wrong launch.
async function mergeServerCopiesBeforeSave(): Promise<void> {
  const owner = ownerSource();
  let srv: any;
  let timer: ReturnType<typeof setTimeout> | undefined;
  try {
    srv = await Promise.race([
      api("api/env/ui-prefs"),
      new Promise<never>((_, rej) => {
        timer = setTimeout(() => rej(new Error("premerge read timed out")), PREMERGE_READ_MS);
      }),
    ]);
  } catch {
    return;
  } finally {
    clearTimeout(timer);
  }
  if (ownerSource() !== owner || !srv || typeof srv !== "object" || srv.error) return;
  const cur = getSettings();
  const patch: Record<string, unknown> = {};
  for (const k of MERGEABLE_KEYS) {
    if (!unsaved.has(k) || srv[k] == null) continue;
    const m = settingMerge(k)!(cur[k], srv[k]);
    if (!sameValue(m, cur[k])) patch[k] = m;
  }
  if (!Object.keys(patch).length) return;
  setState({ ...getSettings(), ...patch });
  persist();
  recordOwnerAfterLocalWrite();
  notify();
}

/** Test hook: lift the quiesce set by cancelPrefsTimersForTest when the next test starts. */
export function resumePrefsTimersForTest(): void {
  testQuiesced = false;
}

/** Test hook: cancel the debounced save and the hydrate retry, drop the queued change, and
 *  return what was still pending. A timer left running fires after its test, in another file's
 *  module environment (a different `apiJSON` mock, or none). Never called in production. */
export function cancelPrefsTimersForTest(): { save: boolean; hydrateRetry: boolean } {
  // Until the next test starts, nothing may arm a timer again: an async tail of the finished test
  // (or an afterAll) would otherwise create one that outlives the file.
  testQuiesced = true;
  const pending = { save: saveTimer !== null, hydrateRetry: hydrateRetry !== null };
  if (saveTimer) clearTimeout(saveTimer);
  if (hydrateRetry) clearTimeout(hydrateRetry);
  if (lateTimer) clearTimeout(lateTimer);
  lateTimer = null;
  saveTimer = null;
  hydrateRetry = null;
  savePending = false;
  // An answer still in flight (a GET or PUT this test started) must not re-arm the retry or
  // move the sync state after the test is over.
  hydrateGen++;
  saveGen++;
  return pending;
}

// Registry for src/test/prefsTimersSetup.ts. It cannot import this module itself: a test's
// vi.mock / vi.resetModules decides which instance (and which `api` binding) this file gets, so
// each instance registers its own hook here. Vite folds MODE at build time, so the production
// bundle carries neither the registration nor the hook.
if (import.meta.env.MODE === "test") {
  const key = Symbol.for("af.prefsTimerHooks");
  const g = globalThis as any;
  (g[key] ??= new Set<typeof cancelPrefsTimersForTest>()).add(cancelPrefsTimersForTest);
  const resumeKey = Symbol.for("af.prefsTimerResumeHooks");
  (g[resumeKey] ??= new Set<typeof resumePrefsTimersForTest>()).add(resumePrefsTimersForTest);
}

function warnPrefsSaveFailed(err: unknown): void {
  try {
    console.warn("[settings] failed to save ui-prefs to the server (kept locally)", err);
  } catch {}
}

// The server copy has not been read yet, but a read is running or scheduled. Once the automatic
// retries are used up this turns false, so an unreachable server never blocks a screen for good.
let hydrateInFlight = 0;
const loadingSubs = new Set<() => void>();
const notifyPrefsLoading = (): void => loadingSubs.forEach((fn) => fn());
export const uiPrefsLoading = (): boolean => !prefsLoaded && (hydrateInFlight > 0 || hydrateRetry !== null);

/** Reactive uiPrefsLoading: a screen that must not act on defaults not yet delivered waits on it. */
export function useUIPrefsLoading(): boolean {
  return useSyncExternalStore(
    (fn) => {
      loadingSubs.add(fn);
      return () => void loadingSubs.delete(fn);
    },
    uiPrefsLoading,
    uiPrefsLoading,
  );
}

/** Reactive "a screen that edits a synced key must wait": true until a read has succeeded for the
 * current owner, and while any read is in flight. After a tenant or user switch an edit made before
 * that owner's read has succeeded (a failed read included) is recorded against them and wins over
 * what the read later brings. Unlike useUIPrefsLoading it does not stop at the first success. */
export function useUIPrefsUnsettled(): boolean {
  const get = (): boolean => !prefsLoaded || hydrateInFlight > 0 || readOwner !== ownerSource();
  return useSyncExternalStore(
    (fn) => {
      loadingSubs.add(fn);
      return () => void loadingSubs.delete(fn);
    },
    get,
    get,
  );
}

/** Exported for tests: has the server copy been read at least once this session? */
export const uiPrefsLoaded = (): boolean => prefsLoaded;

// Pull changes made on another device. Never race a local debounced/in-flight save:
// an older server snapshot must not overwrite the value this tab is currently writing.
export async function refreshUIPrefs(): Promise<void> {
  if (saveTimer || saveInFlight) return;
  hydrateAttempt = 0; // back in the foreground = conditions changed; restore the retry budget
  await hydrateUIPrefs();
}

/** refreshUIPrefs that says whether it read: true/false = a read ran (and succeeded or not), null =
 *  skipped because a save is pending or in flight (reading then could hand back the value from
 *  before that save). A caller that needs the answer asks again later. */
export async function refreshUIPrefsChecked(): Promise<boolean | null> {
  if (saveTimer || saveInFlight) return null;
  hydrateAttempt = 0;
  return hydrateUIPrefs();
}

// "Has no content" — null/undefined, empty string, empty array, empty object. Numbers and
// booleans are out of scope: 0 and false are chosen values, not lost ones.
export function isEmptyPref(v: unknown): boolean {
  if (v == null || v === "") return true;
  if (Array.isArray(v)) return v.length === 0;
  if (typeof v === "object") return Object.keys(v as object).length === 0;
  return false;
}

// The Agent's cap on the ui-prefs blob (uiprefs.MaxBytes). A PUT over it is refused whole, so
// every synced setting stops saving — not just the one that grew.
export const SERVER_PREFS_MAX_BYTES = 64 * 1024;
// Room left for the keys that grow without a check of their own (counters, learned suggestions).
const SERVER_PREFS_HEADROOM = 2 * 1024;

/** Whether the server copy would still fit the Agent's cap with `patch` applied. For writers of
 *  user-sized content to refuse a change before it breaks the sync of everything else. */
export function serverPrefsFit(patch: Partial<Settings>): boolean {
  const body = JSON.stringify(serverPrefs({ ...getSettings(), ...patch }));
  return new TextEncoder().encode(body).length <= SERVER_PREFS_MAX_BYTES - SERVER_PREFS_HEADROOM;
}

// serverPrefs is a shallow copy of only the settings that may be stored on the server, i.e.
// everything except the device-local keys.
function serverPrefs(s: Settings): Partial<Settings> {
  const out: Partial<Settings> = {};
  for (const k of Object.keys(s) as (keyof Settings)[]) {
    if (!isDeviceLocalSetting(k)) (out as any)[k] = s[k];
  }
  return out;
}

// Each hydrate's number; only the newest one's answer is merged. api() sends the tenant current at
// call time, so an answer asked before an identity switch is the previous owner's copy, and
// merging it after the switch's resync would show — and could send — that owner's settings as
// the new owner's.
let hydrateGen = 0;

// hydrateUIPrefs pulls the server-stored prefs (if any) and merges the known keys
// over the local state, so a fresh browser inherits the user's settings. Called once
// at boot after the tenant is resolved (App.tsx). Server wins over localStorage —
// EXCEPT device-local keys, which stay whatever this browser's localStorage holds.
export async function hydrateUIPrefs(): Promise<boolean> {
  hydrateInFlight++;
  notifyPrefsLoading();
  try {
    const out = { held: false };
    const ok = await hydrateUIPrefsOnce(out);
    // A key held back over a read that may be newer than its save: ask once more now, a read that
    // begins after the landing cannot be held for it. Not left to the caller, which may have
    // nothing to ask again (the focus refresh) or a retry that a pending save skips (the dialog's):
    // the next save to an older Agent would write the held key's old value over the newer one.
    return out.held ? await hydrateUIPrefsOnce(out) : ok;
  } finally {
    hydrateInFlight--;
    if (hydrateInFlight === 0) {
      landedAt.clear(); // a later read starts after every landing so far
      filledAt.clear();
    }
    notifyPrefsLoading();
  }
}

// `save` is given by a save that reads the copy it is to go over: the changes left go out with it, so
// none is scheduled, and it is told what the read failed with.
async function hydrateUIPrefsOnce(out: { held: boolean }, save?: { error?: unknown }): Promise<boolean> {
  out.held = false;
  const gen = ++hydrateGen;
  const owner = ownerSource();
  const startedAt = landedSeq;
  const unclearAtStart = unclear;
  let answer: any;
  try {
    answer = await inTime((signal) => api("api/env/ui-prefs", { signal }));
  } catch (e) {
    if (save) save.error = e;
    if (gen === hydrateGen) scheduleHydrateRetry();
    return false;
  }
  if (gen !== hydrateGen || ownerSource() !== owner) return false; // superseded or asked as someone else
  // api() does not throw on an HTTP error; it returns {error:{code:"http_502"}} — exactly what
  // the CP does while a workspace is starting. Mistaking "could not fetch" for "the server is
  // empty" lets the next save overwrite the server with defaults, so treat a failure as a
  // failure and leave prefsLoaded unset.
  if (!answer || typeof answer !== "object" || answer.error) {
    if (save) save.error = answer?.error ?? new Error("the server copy could not be read");
    scheduleHydrateRetry();
    return false;
  }
  const wasKnown = known?.owner === owner ? known.copy : null;
  // api() hands out the same object again while the server copy is unchanged, so the migrations below
  // work on a copy of their own: written into it, their values would later read as the server's.
  const raw = answer as PrefsCopy;
  const srv = structuredClone(answer);
  // A key saved here while this read was out: the answer may predate that save.
  const mayPredate = (k: string): boolean => (landedAt.get(k as keyof Settings) ?? 0) > startedAt;
  const copy = { ...raw };
  if (wasKnown) {
    for (const k of new Set([...Object.keys(raw), ...landedAt.keys()])) {
      if (!mayPredate(k)) continue;
      if (k in wasKnown) copy[k] = wasKnown[k];
      else delete copy[k];
    }
    for (const [k, seq] of filledAt) if (seq > startedAt && !(k in copy)) copy[k] = wasKnown[k];
  }
  // This tab has seen a value there, and now it is stored as empty: somebody took the entries away.
  // Without that sight an empty value is more likely a loss (see `accumulated` in prefs.ts).
  // So is a copy that holds nothing at all: the file is gone, nobody cleared every setting.
  const wiped = isEmptyPref(raw);
  const emptied = (k: string): boolean => !wiped && !marksDeletion(k) && !isEmptyPref(valueAt(wasKnown, [k]));
  // The launch defaults have a rule of their own for a map that is gone (see `localRows`).
  const removed = (k: string): boolean => copy[k] == null && k !== "agentLaunchDefaults" && emptied(k);
  known = { owner, copy };
  unclearRead = unclearAtStart;
  // A null value means the server holds nothing for that key: the Agent stores the blob verbatim
  // and its accessors read a null as absent. Taken as a value, it replaced a local map every
  // reader dereferences with null, and the agentLaunchDefaults merge below threw on it. Dropped
  // before the migrations so they see the key as missing too.
  for (const k of Object.keys(srv)) {
    if (srv[k] === null) delete srv[k];
  }
  // Users whose server copy still holds only the old boolean are migrated once to the three-way choice.
  if (!("ttsBackgroundPlayback" in srv) && typeof srv.ttsQuietWhenHidden === "boolean") {
    srv.ttsBackgroundPlayback = srv.ttsQuietWhenHidden ? "quiet" : "normal";
  }
  if ((!('claudeLimitResumeMode' in srv) || srv.claudeLimitResumeMode === "inherit") && typeof srv.rateLimitAutoResume === "boolean") {
    srv.claudeLimitResumeMode = srv.rateLimitAutoResume ? "af" : "off";
  }
  // Users left with only the legacy single pin (assistantAgent) migrate to a priority list with
  // that pin promoted to the front (the same rule as the Agent's assistantAgentOrderPref).
  if (!("assistantAgentOrder" in srv) && typeof srv.assistantAgent === "string" && srv.assistantAgent !== "auto") {
    srv.assistantAgentOrder = normalizeAssistantOrder([srv.assistantAgent]);
  }
  // Split of AI assist generation (same function as load(), hence the same rules). Must run
  // AFTER the single-pin promotion: aiAssistOrder inherits from assistantAgentOrder, so calling
  // it first would leave a user who has only the legacy pin on the default order.
  migrateAiAssistPrefs(srv);
  // Display only — nothing is written back: the Agent reads a missing entry as "recommended"
  // too (ui_prefs.go's aiModelPref / assistantChatModelPref), and a PUT here would be the
  // hydrate-time write the owner-switch guards below forbid.
  fillRecommendedModelMaps(srv);
  // The opencode setting changed from "how to shape the list" to "which billing route to use".
  // Of the legacy values, "hide Zen" means intending to use Go only, so it maps to go; "Go
  // first" and "show all" mean wanting to see both, so they map to zen (the previous
  // appearance). Same rule as the Agent's CatalogPref. Only touch it when the server actually
  // has a value: writing a default into a missing key would let the merge below overwrite the
  // local choice, sending an unsaved selection back to zen every time.
  // migrateIncoming applies each descriptor's migrate (opencodeCatalog's is this one).
  migrateIncoming(srv);
  let changed = false;
  // A key kept over the server's copy because its save landed while this read was out.
  let held = false;
  const merged: Settings = { ...getSettings() };
  // Whose accumulated data this browser holds. Another known owner's is dropped before the merge,
  // so neither restore path below can send it to this account (the identity-switch resync does
  // the same within one page load; this covers a boot after a sign-out). Only a known,
  // matching owner may push back a key the server has never held.
  // Once the settings in memory are known to be this owner's, the record no longer counts: another
  // tab of this browser may have put its own owner there.
  const recorded = readStoredOwner();
  const storedOwner = stateOwner === owner ? owner : recorded;
  const foreign = leftover || storedOwner === MIXED_OWNER || (!!owner && !!storedOwner && storedOwner !== owner);
  // With no record (a copy written before the record existed, or by a browser that never finished
  // a hydrate) only the keys the server has never held are dropped: recording this owner over
  // them would make the next boot push them as this account's, while the empty-server self-heal
  // below keeps working as it did before the record.
  if ((owner && storedOwner !== owner) || storedOwner === MIXED_OWNER) {
    if (storedOwner) dropAllUnsaved();
    for (const k of Object.keys(DEFAULTS) as (keyof Settings)[]) {
      if (!isAccumulatedSetting(k) || (!storedOwner && k in srv)) continue;
      dropUnsaved(k);
      if (!sameValue(merged[k], DEFAULTS[k])) {
        (merged as any)[k] = DEFAULTS[k];
        changed = true;
      }
    }
  }
  const sameOwner = !!owner && storedOwner === owner;
  // If the server lost accumulated data that this device still has, push it back instead of
  // taking the server's value (self-repair).
  let restore = false;
  // Only an edit that fitted the last known copy can have brought about what differs from it now.
  const ownEdits = fits(wasKnown ?? {});
  const sentFor = (k: string): PrefsChange[] => ownEdits.flatMap((u) => u.changes).filter((c) => c.path[0] === k);
  // The member is not known, and this copy is a recorded owner's: it may be shown, not mixed into the
  // server's values.
  const unsure = !owner && !!storedOwner && storedOwner !== MIXED_OWNER;
  if (unsure) withheldFrom = storedOwner;
  // What this owner has where the server holds no value. The Claude model may be in its older key.
  const absent = (k: keyof Settings): unknown =>
    k === "agentLaunchDefaults" && typeof srv.defaultModel === "string" ? normalizeAgentLaunchDefaults({}, srv.defaultModel) : DEFAULTS[k];
  const lost: (keyof Settings)[] = [];
  for (const k of Object.keys(DEFAULTS)) {
    const key = k as keyof Settings;
    if (isDeviceLocalSetting(key)) continue; // device-local keys are never restored
    if (!(k in srv) && removed(k)) {
      const r = unsaved.has(key)
        ? rebase({ before: before.get(key), mine: (merged as any)[k], oldRaw: valueAt(wasKnown, [k]), newRaw: undefined, server: DEFAULTS[key], sent: sentFor(k), known: true }, isLearnedSetting(k))
        : { value: DEFAULTS[key], kept: false, lost: false };
      if (r.lost) lost.push(key);
      if (r.kept) {
        restore = true;
        before.set(key, DEFAULTS[key]);
      } else dropUnsaved(key);
      if (!sameValue(r.value, (merged as any)[k])) {
        (merged as any)[k] = r.value;
        changed = true;
      }
      continue;
    }
    if (!(k in srv) && foreign && !isMachineWrittenSetting(k)) {
      // The previous owner's value, which the next save would store as this one's. What this owner
      // changed since the switch goes over the default instead.
      const value = unsaved.has(key)
        ? rebase({ before: before.get(key), mine: (merged as any)[k], oldRaw: undefined, newRaw: undefined, server: absent(key), sent: [], known: false }).value
        : absent(key);
      if (unsaved.has(key)) restore = true;
      if (!sameValue(value, (merged as any)[k])) {
        (merged as any)[k] = value;
        changed = true;
      }
      continue;
    }
    if (unsure && !sameValue((merged as any)[k], k in srv ? srv[k] : DEFAULTS[key])) {
      // Kept back: what the server lacks or holds empty, and a change made on the recorded copy.
      const lacks = !(k in srv) || (isAccumulatedSetting(key) && isEmptyPref(srv[k]));
      if (lacks || (unsaved.has(key) && editedInPlace(key))) withheld.add(key);
    }
    if (withheld.has(key) && unsaved.has(key) && !heldBase.has(k)) heldBase.set(k, (wasKnown ?? copy)[k]);
    if (withheld.has(key) && k in srv) {
      if (editedInPlace(key)) continue;
      withheld.delete(key);
    }
    if (key === "agentLaunchDefaults" && !(k in srv) && !wasKnown && unsaved.has(key) && typeof srv.defaultModel === "string") {
      // Changed before the first read, over a Claude model the server holds in its older key only.
      const was = before.get(key) as Settings["agentLaunchDefaults"];
      // Only the fields this Console reads: a default route in the local copy is gone on the server.
      const rows = knownLaunchDefaults(was);
      const server = normalizeAgentLaunchDefaults({ ...rows, claude: { ...rows.claude, model: srv.defaultModel } }, srv.defaultModel);
      merged.agentLaunchDefaults = rebase({ before: was, mine: merged.agentLaunchDefaults, oldRaw: undefined, newRaw: undefined, server, sent: [], known: false }).value as Settings["agentLaunchDefaults"];
      before.set(key, server);
      restore = changed = true;
      continue;
    }
    if (!(k in srv)) {
      // A key the server has never held while this device holds a non-default value — say,
      // hidden models set while every save failed. Pushed back only for the recorded owner.
      if (unsaved.has(key) || (sameOwner && isAccumulatedSetting(key) && !sameValue((merged as any)[k], DEFAULTS[key]))) restore = true;
      // A key the Agent reads with its own default when absent: showing this device's value while
      // the server holds none would show one thing and enforce another. The recorded owner's
      // choice goes back to the server; a known other owner's device takes the Agent's answer.
      // With the owner not known yet, neither — the next hydrate decides.
      else if (isAgentDefaultedSetting(key) && !sameValue((merged as any)[k], DEFAULTS[key])) {
        if (sameOwner) restore = true;
        else if (owner) {
          (merged as any)[k] = DEFAULTS[key];
          changed = true;
        }
      }
      continue;
    }
    if (sameValue(srv[k], (merged as any)[k])) {
      dropUnsaved(key); // the server already holds it (a save that landed but answered an error)
      continue;
    }
    // A key merged per entry: the union goes on screen and, when the server lacks part of it, out.
    const mergeFn = settingMerge(key);
    if (mergeFn && !unsure) {
      const m = mergeFn((merged as any)[k], srv[k]);
      if (!sameValue(m, mergeFn(srv[k], srv[k]))) restore = true; // the server copy, read the same way
      if (!sameValue(m, (merged as any)[k])) {
        (merged as any)[k] = m;
        changed = true;
      }
      continue;
    }
    // Changed here and not yet saved (a save pending or failed): what this tab changed stands and
    // goes out with the save below, over the server copy that is otherwise taken as it is. Where
    // another tab or device changed the same thing since, its value stays and the member is told.
    if (unsaved.has(key)) {
      const mine = (merged as any)[k];
      // An answer that may predate this tab's save cannot tell; nor may an emptied copy flatten
      // accumulated data. The Agent compares again when the save goes out.
      if (mayPredate(k) || (isAccumulatedSetting(key) && isEmptyPref(srv[k]) && !isEmptyPref(mine) && !emptied(k))) {
        restore = true;
        continue;
      }
      const server = key === "agentLaunchDefaults" ? normalizeAgentLaunchDefaults(srv[k], typeof srv.defaultModel === "string" ? srv.defaultModel : merged.defaultModel) : srv[k];
      const r = rebase({
        before: before.get(key),
        mine,
        oldRaw: valueAt(wasKnown, [k]),
        newRaw: valueAt(raw, [k]),
        server,
        sent: sentFor(k),
        known: wasKnown !== null,
      }, isLearnedSetting(k));
      if (r.lost) lost.push(key);
      if (r.kept) {
        restore = true;
        before.set(key, server);
      } else dropUnsaved(key);
      if (!sameValue(r.value, mine)) {
        (merged as any)[k] = r.value;
        changed = true;
      }
      continue;
    }
    // Saved here while this read was out: the answer may predate that save, so this tab's value
    // stands. The answer may also be newer than the save (another device wrote after it), which a
    // read cannot tell: the caller is told it did not confirm this key, and asks again.
    if (mayPredate(k)) {
      held = true;
      continue;
    }
    if (isAccumulatedSetting(key) && isEmptyPref(srv[k]) && !isEmptyPref((merged as any)[k]) && !emptied(k)) {
      restore = true;
      continue;
    }
    (merged as any)[k] = srv[k];
    changed = true;
  }
  // Keys this Console does not know (one a newer Console or the Agent's own writers added, such
  // as a member-layer switch) belong to the server copy: the save to an older Agent is a PUT of the
  // whole state, so a key missing from the state is a key it deletes. They are taken from
  // the server as they are, and a local one the server does not hold is dropped: this Console
  // never edits an unknown key, so a local one is either deleted on the server since (another
  // device) or another account's.
  if (adoptServerExtras(merged, srv)) changed = true;
  const serverRows = srv.agentLaunchDefaults;
  const legacyClaudeModel = typeof srv.defaultModel === "string" ? srv.defaultModel : merged.defaultModel;
  // A server written by an older Console has only defaultModel. Do not let the
  // already-normalized local map mask that server-side value during migration.
  // Once the new map exists on the server it is authoritative for every agent.
  // An unsaved local edit stands over the server's map, as the loop above does for other keys.
  // With no map on the server, the local one stands in for the fields this Console reads. The
  // ones it does not read (the default route and its connection) are the server copy's alone: a
  // map deleted on another device must not come back with them, and another account's must
  // never be sent.
  const localRows = knownLaunchDefaults(merged.agentLaunchDefaults);
  const launchLanded = !unsaved.has("agentLaunchDefaults") && mayPredate("agentLaunchDefaults") && !sameValue(srv.agentLaunchDefaults, merged.agentLaunchDefaults);
  if (launchLanded) held = true;
  const rows = unsaved.has("agentLaunchDefaults") || launchLanded
    ? merged.agentLaunchDefaults
    : serverRows && typeof serverRows === "object"
    ? serverRows
    : { ...localRows, claude: { ...localRows.claude, model: legacyClaudeModel } };
  const normalized = normalizeAgentLaunchDefaults(rows, legacyClaudeModel);
  if (JSON.stringify(normalized) !== JSON.stringify(merged.agentLaunchDefaults)) {
    merged.agentLaunchDefaults = normalized;
    changed = true;
  }
  // The notification table's device-local cells must not follow a synced key from here on.
  const pinned = pinNotifyFallbacks(merged);
  if (pinned) {
    merged.notifyDevice = pinned;
    changed = true;
  }
  // Each descriptor's normaliser over the merged value: the Agent enables AF memory only on a
  // boolean true (uiprefs.AgentMemory) and so on, and anything else shown as on would show one
  // thing and enforce another.
  if (normalizeMerged(merged)) changed = true;
  // Reaching here means the server's current values really were read. A pending save flows after
  // this: markPrefsLoaded → scheduleServerSave reads state 600ms later, so the `state = merged`
  // below takes effect first.
  // The record and the copy are written together: another tab may have written the shared copy
  // since this one last did, and recording this owner over that copy would vouch for its values.
  // When the copy is recorded as this owner's already it is left alone: another tab of the same
  // owner may hold a newer unsaved edit there.
  // `merged` was built from the state as it stood here; the write hooks below may take another
  // tab's changes into the state, and those must not be undone by writing or setting `merged`.
  const builtFrom = getSettings();
  // Seeing an edit's values there does not settle it: another device may have set the same ones.
  unanswered = unanswered.filter(young);
  if (owner && recorded !== owner) {
    writeRecord(() => (changed ? withCaughtUp(merged, builtFrom) : getSettings()));
    recordOwner(owner);
  }
  markPrefsLoaded();
  // Accumulated data the server did not have is written back from here to restore it.
  if (restore && !save) scheduleServerSave();
  // false = the read landed but did not confirm every key (see `held`).
  out.held = held;
  if (!changed) {
    guardAgainstLateEdits();
    tellConflict(lost);
    return !held;
  }
  setState(withCaughtUp(merged, builtFrom));
  guardAgainstLateEdits();
  // Values read for a member not known yet must not stand under the recorded owner's name.
  if (!owner && recorded && !wiped) recordOwner(MIXED_OWNER);
  persist();
  // persist() may have taken another tab's changes over `merged`; show what is now the state.
  applyToPage(getSettings());
  notify();
  tellConflict(lost);
  return !held;
}

// Legacy keys a migration above has carried into today's keys. They are the one kind of unknown
// key a save may delete on purpose: kept, they would outlive the migration that retired them.
const RETIRED_SERVER_KEYS = new Set(["ttsQuietWhenHidden", "assistantAgent", "assistantUtilityModels", "autoTitleSuggest"]);

// adoptServerExtras makes `merged`'s unknown keys (not in DEFAULTS) the server copy's, retired
// legacy keys aside. Reports whether anything changed.
function adoptServerExtras(merged: Settings, srv: Record<string, unknown>): boolean {
  const m = merged as unknown as Record<string, unknown>;
  let changed = false;
  for (const k of Object.keys(m)) {
    if (!(k in DEFAULTS) && !(k in srv)) {
      delete m[k];
      changed = true;
    }
  }
  for (const k of Object.keys(srv)) {
    if (!(k in DEFAULTS) && !RETIRED_SERVER_KEYS.has(k) && !sameValue(srv[k], m[k])) {
      m[k] = srv[k];
      changed = true;
    }
  }
  return changed;
}

// withoutExtras is s with only the keys this Console knows.
function withoutExtras(s: Settings): Settings {
  const out = { ...s } as unknown as Record<string, unknown>;
  for (const k of Object.keys(out)) if (!(k in DEFAULTS)) delete out[k];
  return out as unknown as Settings;
}

// `merged` with the keys the state has changed since `builtFrom` (another tab's change caught up
// with by a write hook) taken from the state.
function withCaughtUp(merged: Settings, builtFrom: Settings): Settings {
  const cur = getSettings();
  if (cur === builtFrom) return merged;
  const out = { ...merged } as Record<string, unknown>;
  const now = cur as unknown as Record<string, unknown>;
  const was = builtFrom as unknown as Record<string, unknown>;
  for (const k of Object.keys(now)) if (!sameValue(now[k], was[k])) out[k] = now[k];
  return out as unknown as Settings;
}

// Resync across an identity boundary (a tenant switch, or a user switch inside one tenant).
// ACCUMULATED is designed to protect a non-empty local copy against an empty server value, but
// that premise is about one user's several devices; it must NOT apply just after the owner
// changed while the previous owner's data is still in memory. If it did, the previous owner's
// accumulated data would be written back into the new owner's ui-prefs.json — exactly how
// working sets once leaked into another account. Iterating through isAccumulatedSetting instead
// of listing ACCUMULATED again means keys added to that set later are covered automatically,
// with no per-key fix. The returned Promise is fire-and-forget for the caller (App.tsx), but is
// awaitable so tests can wait for completion.
export function resyncAccumulatedForIdentitySwitch(): Promise<boolean> {
  // Not a switch: whoami only now named the member whose local copy this is. What was kept back is
  // theirs, and so is what they changed meanwhile.
  if (stateOwner === "" && withheldFrom && withheldFrom === ownerSource()) {
    stateOwner = withheldFrom;
    // The server answered for this member all along. Where a kept-back setting was changed here, the
    // copy to compare with is the one from then.
    if (known) known = { owner: stateOwner, copy: { ...known.copy, ...Object.fromEntries(heldBase) } };
    releaseWithheld();
    // Together, as another tab may have written its owner's copy since.
    writeRecord(getSettings);
    recordOwner(stateOwner);
    return hydrateUIPrefs();
  }
  // A pending save (the 600ms debounce) may be carrying the previous owner's values, so drop it
  // rather than send it under the new owner.
  if (saveTimer) {
    clearTimeout(saveTimer);
    saveTimer = null;
  }
  savePending = false;
  // What failed or waited was the previous owner's save; the new owner starts from their own copy,
  // and an answer to the previous owner's PUT still in flight no longer speaks for it.
  saveGen++;
  ownerEpoch++;
  stateOwner = ownerSource();
  leftover = true;
  if (lateTimer) clearTimeout(lateTimer);
  lateTimer = null;
  dropAllUnsaved();
  landedAt.clear();
  filledAt.clear();
  known = null;
  releaseWithheld();
  unanswered = [];
  setSyncState("synced");
  const cleared: Partial<Settings> = {};
  // What is edited in place goes as well: a change to one part of it would take the rest along. The
  // single choices (fonts, language) stay on screen until the read; changing one replaces it whole.
  for (const k of Object.keys(DEFAULTS) as (keyof Settings)[]) {
    if (!isDeviceLocalSetting(k) && editedInPlace(k)) (cleared as any)[k] = DEFAULTS[k];
  }
  // The previous owner's unknown keys go too: the new owner's hydrate brings theirs.
  const cur = getSettings();
  setState(withoutExtras({ ...cur, ...cleared }));
  recordOwner(MIXED_OWNER);
  persist();
  notify();
  // Local is already empty, so the restore guard above does not fire and the new owner's server
  // values are taken as they are, empty or not.
  return hydrateUIPrefs();
}

/** setSettings' half of the bookkeeping: the synced keys it changed wait for a confirmed save.
 *  `was` is the state before the change. */
export function markUnsaved(keys: (keyof Settings)[], was: Settings): void {
  for (const k of keys) {
    if (isDeviceLocalSetting(k)) continue;
    if (!unsaved.has(k)) before.set(k, was[k]);
    unsaved.set(k, ++changeSeq);
  }
}

/** The owner the app shell reports right now ("" while unknown). */
export const currentPrefsOwner = (): string => ownerSource();

// localStorage is shared by every tab, whatever tenant each shows: after a local write the copy
// holds this tab's owner's values, so the record has to say so, or a tab on another tenant would
// later vouch for them as its own. Only once this tab has read its server copy — before that,
// what it holds is not known to be this owner's.
export function recordOwnerAfterLocalWrite(): void {
  if (leftover || withheldFrom) recordOwner(MIXED_OWNER);
  else if (prefsLoaded) recordOwner(ownerSource() || (readStoredOwner() && MIXED_OWNER));
}
