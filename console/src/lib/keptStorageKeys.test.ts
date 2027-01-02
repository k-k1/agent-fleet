// A new key, database or cache must be named as the member's or as staying: a logout removes by
// these lists (lib/memberStore.ts).
import { describe, expect, it } from "vitest";
import { readdirSync, readFileSync } from "node:fs";
import { join } from "node:path";
import { isKeptOnLogout, KEPT_CACHES, MEMBER_CACHES, MEMBER_DATABASES, MEMBER_KEYS } from "./keptStorageKeys.ts";

// `af…` literals that name no storage: class names, events, tools, headers.
const NOT_STORAGE = new Set(
  `af- af-aws-exec af-brand af-cap af-cjk-font af-cp af-db af-dev-idp af-drawio af-engine af-engine-llm
   af-gcloud-exec af-inputwrap af-mcp-missing af-mcp-oauth af-memory af-memory. af-nav-drawer-close
   af-no-autofill af-note af-open-session af-settings- af-open-tenant-session af-own-find af-south-1 af-ssh-helper
   af-suffix af-teams-oauth af-unit af-val af-ws- af:jump af.mcp-elicit.cards af.prefsTimerHooks
   af.prefsTimerResumeHooks af_read af_session_name af_shared af_stop_after_turn af_unreachable
   af_write af-other-account af-assistant af-open-view`.split(/\s+/),
);

const src = join(__dirname, "..");
// The service worker writes caches too.
const files = [
  ...(readdirSync(src, { recursive: true }) as string[]).filter(
    (f) => /\.tsx?$/.test(f) && !/\.test\.|(^|\/)test\/|i18n\/locales\//.test(f),
  ),
  "../public/sw.js",
];
const code = (f: string) =>
  readFileSync(join(src, f), "utf8").replace(/^\s*\/\*[\s\S]*?\*\//gm, "").replace(/(^|\s)\/\/\s.*$/gm, "");
const named = (k: string) =>
  MEMBER_KEYS.some((m) => k === m || (/[.:-]$/.test(m) && k.startsWith(m))) ||
  MEMBER_DATABASES.includes(k) || MEMBER_CACHES.includes(k) || KEPT_CACHES.includes(k) || isKeptOnLogout(k);
const unlisted = (source: string) =>
  [...source.matchAll(/["'`](af[-._:][^"'`$\s]*)/g)].map((m) => m[1]).filter((k) => !named(k) && !NOT_STORAGE.has(k));

describe("what the browser keeps", () => {
  it("is all named", () => {
    expect(files.length).toBeGreaterThan(100);
    expect(files.flatMap((f) => unlisted(code(f)).map((k) => `${f}: ${k}`))).toEqual([]);
  });

  it("is caught when it is not", () => {
    expect(unlisted(`localStorage.setItem("af.new-draft." + id, text)`)).toEqual(["af.new-draft."]);
    expect(unlisted("const DB_NAME = 'af-notes';")).toEqual(["af-notes"]);
  });

  it("has no store outside the ones a logout clears", () => {
    const using = (re: RegExp) => files.filter((f) => re.test(code(f))).sort();
    expect(using(/indexedDB\.open\(/)).toEqual(["lib/attachDraft.ts"]);
    expect(using(/caches\.open\(/)).toEqual(["../public/sw.js", "features/memo/share.ts", "features/push/pushOwner.ts", "lib/memberStore.ts"]);
    // A key without the `af` prefix would outlive a logout.
    expect(using(/(?:setItem|saveDraft|useDraft)\(\s*["'`](?!af)/)).toEqual([]);
    // Writes that would not go through the methods lib/memberStore.ts holds.
    expect(using(/(?:local|session)Storage(?:\[[^\]]*\]|\.(?!setItem|getItem|removeItem|key\b|length\b)\w+)\s*=[^=]/)).toEqual([]);
    expect(using(/delete\s+(?:local|session)Storage|(?:local|session)Storage\.clear\(/)).toEqual([]);
    // Names as stored carry the generation (lib/generation.ts): enumerate with key(i), which hides it.
    expect(using(/Object\.(?:keys|entries|values)\((?:local|session)Storage|in (?:local|session)Storage\b\)/)).toEqual([]);
  });
});
