// The in-memory settings and their localStorage copy. One instance per page: everything that
// reads or replaces the state goes through here, so lib/settings.ts and sync.ts share it without
// importing each other.
import { applyCjkFont, applyLocale, applyTheme } from "./appearance.ts";
import { fillRecommendedModelMaps, migrateAiAssistPrefs, normalizeAgentLaunchDefaults } from "./normalize.ts";
import { DEFAULT_MODEL } from "./options.ts";
import { DEFAULTS, settingsFromStored, type Settings } from "./prefs.ts";

export const KEY = "af-display-settings";

function load(): Settings {
  try {
    const saved = JSON.parse(localStorage.getItem(KEY) || "{}");
    // A null reads as a missing key, as in hydrateUIPrefs(): kept, it reaches readers that
    // dereference a map or array and the next save sends it to the server. No setting is nullable.
    // Known keys only: an unknown key is kept verbatim until the next PUT (a newer Console may
    // store a nullable value there).
    for (const k of Object.keys(DEFAULTS)) {
      if (saved[k] === null) delete saved[k];
    }
    // Migrate the old ON/OFF setting to the three-way choice; an explicit new setting wins.
    if (!("ttsBackgroundPlayback" in saved) && typeof saved.ttsQuietWhenHidden === "boolean") {
      saved.ttsBackgroundPlayback = saved.ttsQuietWhenHidden ? "quiet" : "normal";
    }
    delete saved.ttsQuietWhenHidden;
    // Split of AI assist generation (one key per title-suggestion feature, two separate
    // priority/model lists, an independent read-aloud language). Runs the same function as
    // hydrateUIPrefs().
    migrateAiAssistPrefs(saved);
    fillRecommendedModelMaps(saved);
    const legacyClaudeModel = typeof saved.defaultModel === "string" ? saved.defaultModel : DEFAULT_MODEL;
    const rows = saved.agentLaunchDefaults && typeof saved.agentLaunchDefaults === "object"
      ? saved.agentLaunchDefaults
      : {};
    return {
      ...settingsFromStored(saved),
      agentLaunchDefaults: normalizeAgentLaunchDefaults(rows, legacyClaudeModel),
    };
  } catch {
    return { ...DEFAULTS };
  }
}

// Whose values the stored copy holds, as "tenant|user": localStorage outlives a sign-out, and every
// tab writes the one copy, whatever tenant it shows.
export const OWNER_KEY = "af-display-settings-owner";
// The stored settings are one owner's with another's changes on them, or being replaced: nobody's,
// so that no later start takes them for its own. No owner looks like this.
export const MIXED_OWNER = "mixed";

export function readStoredOwner(): string {
  try {
    return localStorage.getItem(OWNER_KEY) || "";
  } catch {
    return "";
  }
}

const ownerBeforeLoad = readStoredOwner();
let state = load();
/** The owner of the copy this page started from. Taken with it: another tab may replace both later.
 *  "" = the copy has no record. */
export const loadedOwner = readStoredOwner() === ownerBeforeLoad ? ownerBeforeLoad : MIXED_OWNER;
const subs = new Set<() => void>();

export function getSettings(): Settings {
  return state;
}

export function setState(next: Settings): void {
  state = next;
}

// Run around every write of the record (lib/settings.ts installs them): `before` takes what the
// other tabs stored since this one last looked, so a write never puts their changes back with this
// tab's older values; `after` notes the record as written.
let beforeWrite = (): void => {};
let afterWrite = (): void => {};

export function setRecordWriteHooks(before: () => void, after: () => void): void {
  beforeWrite = before;
  afterWrite = after;
}

// Who the state belongs to right now, for the record ("" = write none); sync.ts installs it.
let ownerOfState = (): string => "";

export function setOwnerOfState(fn: () => string): void {
  ownerOfState = fn;
}

// The copy and its owner. A write that fails half way (quota, a closed tab) must not leave one
// owner's settings under another's name, so the copy is nobody's while it is being replaced.
function store(value: Settings): void {
  const owner = ownerOfState();
  const moves = owner !== readStoredOwner();
  if (moves) localStorage.setItem(OWNER_KEY, MIXED_OWNER);
  localStorage.setItem(KEY, JSON.stringify(value));
  if (moves && owner !== MIXED_OWNER) localStorage.setItem(OWNER_KEY, owner);
}

/** Write `value` (default: the current state) as the record, between the two hooks. A caller
 *  that built `value` from an earlier state passes `build` instead, called after `before`. */
export function writeRecord(build: () => Settings = () => state): void {
  // The write itself must happen even if catching up fails (a subscriber throwing on notify).
  try {
    beforeWrite();
  } finally {
    try {
      store(build());
    } catch {}
    afterWrite();
  }
}

export function persist(): void {
  writeRecord();
}

export function notify(): void {
  subs.forEach((fn) => fn());
}

export function subscribe(fn: () => void): () => void {
  subs.add(fn);
  return () => {
    subs.delete(fn);
  };
}

// The same three places apply all three: first paint, on change, after a server hydrate.
export function applyToPage(s: Settings): void {
  applyTheme(s);
  applyLocale(s);
  applyCjkFont(s);
}

applyToPage(state);
