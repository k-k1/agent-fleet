// Locale-aware relative-time, date-time and number formatters (docs/log/28 P4 / ADR 0016). The
// hand-written duplicates (relTime x3, date-time x4) are folded into Intl.* and rendered in the
// current locale (getLocale from i18n); JS ships Intl data for both ja and en. Intl objects are
// memoized per locale x options, so a locale switch simply builds them under a new key. Nothing
// here depends on React, so non-React callers (WsBar and friends) can use it directly.
import { bumpFormatRev, getLocale, t } from "./i18n/index.ts";

// Region format and time zone (#2185). Both are member settings pushed in by applyLocale()
// (lib/settings/appearance.ts), like the display language; "auto" is a stored value of its own and
// is resolved here on every call, so a member who travels follows the browser's current zone
// instead of a copy frozen when the setting was saved.
export const FORMAT_AUTO = "auto";
let regionPref = FORMAT_AUTO;
let zonePref = FORMAT_AUTO;

// isValidTimeZone — true when Intl accepts name as an IANA zone. Never throws.
// Memoized per name: building a DateTimeFormat to probe a zone is costly (measured: ~0.2 ms each)
// and this sits under every date format call.
const zoneValidity = new Map<string, boolean>();
export function isValidTimeZone(name: unknown): name is string {
  if (typeof name !== "string" || name === "") return false;
  let ok = zoneValidity.get(name);
  if (ok === undefined) {
    try {
      new Intl.DateTimeFormat("en", { timeZone: name });
      ok = true;
    } catch {
      ok = false;
    }
    zoneValidity.set(name, ok);
  }
  return ok;
}

function isValidRegion(tag: unknown): tag is string {
  if (typeof tag !== "string" || tag === "") return false;
  try {
    return Intl.DateTimeFormat.supportedLocalesOf(tag).length > 0;
  } catch {
    return false;
  }
}

export function setFormatPrefs(region: string, timeZone: string): void {
  if (region === regionPref && timeZone === zonePref) return;
  regionPref = region;
  zonePref = timeZone;
  bumpFormatRev();
}

// formatLocale — the locale dates and numbers are written in: the chosen region format, or the
// display language when it is "auto" or unusable.
export function formatLocale(): string {
  return isValidRegion(regionPref) ? regionPref : getLocale();
}

// The browser zone is re-read at most once per BROWSER_ZONE_TTL_MS: detection builds a formatter,
// too slow per call, while a short TTL still lets a member who travels follow the new zone.
const BROWSER_ZONE_TTL_MS = 1000;
let browserZone = "";
let browserZoneAt = -Infinity;
export function browserTimeZone(): string {
  const now = Date.now();
  if (browserZone && now - browserZoneAt < BROWSER_ZONE_TTL_MS && now >= browserZoneAt) return browserZone;
  try {
    browserZone = Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
  } catch {
    browserZone = "UTC";
  }
  browserZoneAt = now;
  return browserZone;
}

// selectedTimeZone — the explicit zone the member chose, or undefined for "follow the browser"
// (also what a stored name Intl does not know becomes; it must never throw).
export function selectedTimeZone(): string | undefined {
  return isValidTimeZone(zonePref) ? zonePref : undefined;
}

// hasExplicitFormat — true when the member chose a region format or a time zone of their own. A
// caller holding a server-rendered text (in a zone the server picked) keeps that text while this is
// false, and formats the machine timestamp itself once it is true.
export function hasExplicitFormat(): boolean {
  return isValidRegion(regionPref) || selectedTimeZone() !== undefined;
}

// effectiveTimeZone — the IANA zone every timestamp is shown in right now.
export function effectiveTimeZone(): string {
  return selectedTimeZone() ?? browserTimeZone();
}

const rtfCache = new Map<string, Intl.RelativeTimeFormat>();
function rtf(style: Intl.RelativeTimeFormatStyle): Intl.RelativeTimeFormat {
  const loc = getLocale();
  const key = `${loc}:${style}`;
  let f = rtfCache.get(key);
  if (!f) {
    // numeric:"always" avoids word substitutions like "yesterday"/"tomorrow" and keeps the
    // "N days ago" shape the hand-written version had.
    f = new Intl.RelativeTimeFormat(loc, { numeric: "always", style });
    rtfCache.set(key, f);
  }
  return f;
}

const dtfCache = new Map<string, Intl.DateTimeFormat>();
function dtf(opts: Intl.DateTimeFormatOptions): Intl.DateTimeFormat {
  const loc = formatLocale();
  // Always an explicit zone: a formatter built without one freezes the browser's zone at
  // construction, and the cache would keep it after the member travels.
  const zone = effectiveTimeZone();
  const key = loc + ":" + zone + ":" + JSON.stringify(opts);
  let f = dtfCache.get(key);
  if (!f) {
    f = new Intl.DateTimeFormat(loc, { timeZone: zone, ...opts });
    dtfCache.set(key, f);
  }
  return f;
}

const nfCache = new Map<string, Intl.NumberFormat>();
function nf(opts?: Intl.NumberFormatOptions): Intl.NumberFormat {
  const loc = formatLocale();
  const key = loc + ":" + (opts ? JSON.stringify(opts) : "");
  let f = nfCache.get(key);
  if (!f) {
    f = new Intl.NumberFormat(loc, opts);
    nfCache.set(key, f);
  }
  return f;
}

// Normalize the input to epoch milliseconds. A number is taken as milliseconds; callers holding
// unix seconds must multiply by 1000 themselves.
function toMs(when: string | number | Date): number {
  if (when instanceof Date) return when.getTime();
  if (typeof when === "number") return when;
  return new Date(when).getTime();
}

const REL_UNITS: [Intl.RelativeTimeFormatUnit, number][] = [
  ["year", 31536000],
  ["month", 2592000],
  ["day", 86400],
  ["hour", 3600],
  ["minute", 60],
];

// relTime — relative time, past or future. Under 60 seconds renders common.just_now; beyond that
// it walks the Intl.RelativeTimeFormat ladder (year down to minute). A negative difference is the
// past. Invalid values, null and "" all return "".
export function relTime(
  when: string | number | Date | null | undefined,
  now: number = Date.now(),
  style: Intl.RelativeTimeFormatStyle = "long",
): string {
  if (when == null || when === "") return "";
  const ms = toMs(when);
  if (isNaN(ms)) return "";
  const diffSec = Math.round((ms - now) / 1000);
  if (Math.abs(diffSec) < 60) return t("common.just_now");
  for (const [unit, secs] of REL_UNITS) {
    if (Math.abs(diffSec) >= secs) return rtf(style).format(Math.round(diffSec / secs), unit);
  }
  return t("common.just_now");
}

// Default date-time format, equivalent to "M/D HH:MM" (24h). hourCycle:"h23" pins the hour to
// 00-23; hour12:false lets midnight render inconsistently as 24:00. Callers wanting another
// granularity pass opts (TIME_HM / DATETIME_FULL).
const DATETIME_MD: Intl.DateTimeFormatOptions = {
  month: "numeric",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  hourCycle: "h23",
};
// Time only, "HH:MM".
export const TIME_HM: Intl.DateTimeFormatOptions = { hour: "2-digit", minute: "2-digit", hourCycle: "h23" };
// Full date plus hours, minutes and seconds (what Date.toLocaleString used to give).
export const DATETIME_FULL: Intl.DateTimeFormatOptions = {
  year: "numeric",
  month: "numeric",
  day: "numeric",
  hour: "2-digit",
  minute: "2-digit",
  second: "2-digit",
  hourCycle: "h23",
};

// The shapes a bare toLocaleString() / toLocaleTimeString() produce (numeric fields, seconds
// included), for call sites that keep that look but must honour the region format and time zone.
export const DATETIME_LOCALE_DEFAULT: Intl.DateTimeFormatOptions = {
  year: "numeric",
  month: "numeric",
  day: "numeric",
  hour: "numeric",
  minute: "numeric",
  second: "numeric",
};
export const TIME_LOCALE_DEFAULT: Intl.DateTimeFormatOptions = { hour: "numeric", minute: "numeric", second: "numeric" };

// ZonedParts — a calendar reading of an instant, as plain numbers.
export interface ZonedParts {
  year: number;
  month: number; // 1-12
  day: number;
  hour: number; // 0-23
  minute: number;
}

// Machine-readable parts need Latin digits whatever the region format is, so they get their own
// formatter (fixed en-US + latn) instead of dtf().
const partsCache = new Map<string, Intl.DateTimeFormat>();

// zonedParts — year..minute of an instant in the effective time zone, or null when the input is
// not a date. Use it for date math and compact numeric stamps (bucketing, "same day" tests):
// Date#getHours and friends read the browser's zone and ignore the member's setting.
export function zonedParts(when: string | number | Date): ZonedParts | null {
  const ms = toMs(when);
  if (isNaN(ms)) return null;
  const zone = effectiveTimeZone();
  let f = partsCache.get(zone);
  if (!f) {
    f = new Intl.DateTimeFormat("en-US", {
      timeZone: zone,
      numberingSystem: "latn",
      calendar: "gregory",
      year: "numeric",
      month: "numeric",
      day: "numeric",
      hour: "numeric",
      minute: "numeric",
      hourCycle: "h23",
    });
    partsCache.set(zone, f);
  }
  const out: Record<string, number> = {};
  for (const p of f.formatToParts(ms)) if (p.type !== "literal") out[p.type] = parseInt(p.value, 10);
  return { year: out.year, month: out.month, day: out.day, hour: out.hour % 24, minute: out.minute };
}

const pad2 = (n: number) => String(n).padStart(2, "0");

// zonedDayKey — "YYYY-MM-DD" of an instant in the effective time zone (Latin digits, so it is a
// machine key as much as a display string), or "" when the input is not a date. Never use
// toISOString for a local day: that is the UTC day.
export function zonedDayKey(when: string | number | Date): string {
  const p = zonedParts(when);
  return p ? `${String(p.year).padStart(4, "0")}-${pad2(p.month)}-${pad2(p.day)}` : "";
}

// zonedMdHm — "MM-DD HH:MM" in the effective time zone, or "" when the input is not a date.
export function zonedMdHm(when: string | number | Date): string {
  const p = zonedParts(when);
  return p ? `${pad2(p.month)}-${pad2(p.day)} ${pad2(p.hour)}:${pad2(p.minute)}` : "";
}

// shiftDayKey — the "YYYY-MM-DD" key n calendar days after (negative: before) key. Pure calendar
// arithmetic on the key, so a DST change in the zone cannot repeat or skip a date. An
// unparseable key is returned unchanged.
export function shiftDayKey(key: string, n: number): string {
  const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(key);
  if (!m) return key;
  const d = new Date(Date.UTC(+m[1], +m[2] - 1, +m[3] + n));
  return `${String(d.getUTCFullYear()).padStart(4, "0")}-${pad2(d.getUTCMonth() + 1)}-${pad2(d.getUTCDate())}`;
}

// zoneOffsetMinutes — UTC offset of the effective time zone at an instant, in minutes (east is
// positive). Stands in for Date#getTimezoneOffset, which reads the browser's zone and has the
// opposite sign.
export function zoneOffsetMinutes(when: string | number | Date = Date.now()): number {
  const ms = toMs(when);
  const p = zonedParts(ms);
  if (!p) return 0;
  return Math.round((Date.UTC(p.year, p.month - 1, p.day, p.hour, p.minute) - Math.floor(ms / 60000) * 60000) / 60000);
}

// fmtDateTime — absolute date-time. An invalid value is echoed back when the input was a string,
// otherwise "" (the previous implementation's behaviour).
export function fmtDateTime(when: string | number | Date, opts: Intl.DateTimeFormatOptions = DATETIME_MD): string {
  const ms = toMs(when);
  if (isNaN(ms)) return typeof when === "string" ? when : "";
  return dtf(opts).format(ms);
}

// fmtNum — locale-aware numbers (grouping separators and so on). The default matches plain
// toLocaleString, except that it uses the region format (default: the app language) rather than the browser's.
export function fmtNum(n: number, opts?: Intl.NumberFormatOptions): string {
  return nf(opts).format(n);
}

// compareText — locale-aware string comparison for sorting names and keys. A bare a.localeCompare(b)
// depends on the browser's implicit default locale, so compare in the app locale (getLocale)
// explicitly. numeric:true gives "repo2 < repo10" (digits compared as numbers) and
// sensitivity:"base" ignores case and accent differences for a stable order. Safe on ISO date
// strings too — it does not change their ordering.
export function compareText(a: string, b: string): number {
  return a.localeCompare(b, getLocale(), { numeric: true, sensitivity: "base" });
}
