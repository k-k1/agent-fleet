// What the Console keeps in this browser, and what of it a logout removes. lib/memberStore.ts
// removes every `af` key that is not named here as staying, so a key nobody thought about is
// removed, not left. keptStorageKeys.test.ts fails on a key, database or cache in neither list.
//
// A key stays only when keeping it cannot show the next account anything of the previous one.
export const RELEASE_NOTICE_SEEN_KEY = "af.releaseNotice.seen";
/** A logout's mark is its time and a random part (lib/memberStore.ts); it names nobody. In
 *  localStorage each is a key of its own, `af.signed-out.<mark>`, and the newest counts: one shared
 *  value would go to whichever of two logouts wrote last. sessionStorage holds this key. */
export const SIGNED_OUT_KEY = "af.signed-out";
export const SIGNED_OUT_PREFIX = `${SIGNED_OUT_KEY}.`;

/** The server's identity key of the member the stored texts are of (lib/storeOwner.ts). */
export const STORE_OWNER_KEY = "af.store-owner";
/** "this browser has had owners"; it names nobody. */
export const STORE_OWNED_KEY = "af.store-owned";

const KEPT: ReadonlySet<string> = new Set([
  RELEASE_NOTICE_SEEN_KEY,
  SIGNED_OUT_KEY,
  STORE_OWNED_KEY,
  // How this screen is laid out, on this device.
  "af-left-view",
  "af-left-open",
  "af-left-mode",
]);

export const isKeptOnLogout = (k: string): boolean => KEPT.has(k) || k.startsWith(SIGNED_OUT_PREFIX);

/** The settings record also holds the member's own (prompt history, templates, quick replies), so
 *  a logout cuts it down to how this device looks. */
export const DEVICE_SETTINGS = [
  "theme", "mirrorTheme", "sharedTheme", "assistantTheme",
  "topbarColor", "leftpaneColor", "viewerColor", "chatColor", "sharedColor", "assistantColor",
  "textContrast", "paneLayout", "swipeSwitch",
] as const;
export const SETTINGS_RECORD_KEY = "af-display-settings";
/** Whose the settings record is, as "tenant|name" (lib/settings/store.ts). */
export const SETTINGS_OWNER_KEY = "af-display-settings-owner";

/** The member's keys. One ending in `.`, `:` or `-` is a prefix. (The fold flags scoped to a
 *  member and tenant stay all the same: lib/foldStore.ts isScopedFold.) */
export const MEMBER_KEYS: readonly string[] = [
  STORE_OWNER_KEY, SETTINGS_RECORD_KEY, "af-display-settings-owner", "af-display-settings-seal", "af-appearance-tenant:",
  "af-appearance-shuffle:", "af-tenant", "af-tenant-tab", "af-tenant-section", "af-tenant-slug",
  "af.layout2.", "af.popout.", "af.popout.mode", "af.ui-state:", "af.onboarding.dismissed",
  "af.onboarding.track", "af.toastLog", "af-rail-acked", "af.kind-lastused", "af-home-glance",
  "af.signinStart.at.", "af.sessionWaitingAt", "af.workitems.seen.v1", "af.merge-close-source",
  "af.memrail-folded", "af.memo-collapsed", "af.memo-draft", "af.memo-draft-cat", "af.memo-send-keep",
  "af.sendsel.lastSession", "af.chat-draft.", "af.mirror-draft.", "af.mirror-attach.",
  "af.mirror-unconfirmed", "af.mirror-todo-open.", "af.mirror-todo-dismiss.", "af.mirror-files-open.",
  "af.mirror-files-sort.", "af.mirror-marks-open.", "af.mirror-bg-open", "af.mirror-watches-open",
  "af.auq-draft.", "af.auq-carried-draft.", "af.plan-comments", "af.plan-reviewers",
  "af.plan-reviewers-synced", "af.assistant-main-draft.", "af.assistant-signin",
  "af.assistant-unsent.", "af.launch-prompt.", "af.launch-attach.", "af.launch-open.",
  "af.launch-delivery.", "af.project-prompt.", "af.repo-prompts.", "af.repo-effort.",
  "af.repo-lastkind.", "af.repo-model.", "af.repo-startmode.", "af.repo-subdir.",
  "af.recent-models.", "af.bedrock-model.", "af.imagegen-attach-last.", "af.imagegen-draft.",
  "af.imagegen-last-studio.", "af.imagegen-seen.", "af.imagegen-signal.", "af.toolchains.",
  "af-limit-labels-scope:", "af-limit-labels:", "af-files-view", "af-files-home",
  "af-admin-place", "af-settings-scopes", "af-settings-section", "af-settings-views",
  "af-snapshots-show-af", "af.teams_oauth.same_tab", "af.mcp_oauth.done", "af.mcp_oauth.same_tab",
  "af-push-registration", "af-push-release-token", "af-push-sub-id",
  "af-proj-", "af-shared-wc-", "af-shared-proj-", "af-section-", "af-start-section",
  "af-active-expanded", "af-active-groups-folded", "af-active-groups-opened",
];

// In the share cache: one entry per generation under this path, written by the page for the service
// worker, which cannot read localStorage (an entry each, so a late write cannot set it back), and
// the header the worker stamps each entry with (public/sw.js).
export const SHARE_GENERATION_PATH = "/__afshare__/generation/";
export const SHARE_GENERATION_HEADER = "x-af-generation";

/** IndexedDB databases (lib/attachDraft.ts): emptied at a logout. */
export const MEMBER_DATABASES: readonly string[] = ["af-drafts"];
/** CacheStorage: what a share sheet handed over, until the memo composer takes it. */
export const MEMBER_CACHES: readonly string[] = ["af-share-v1"];
/** Stays: it is how the service worker hides a push that is for somebody else
 *  (features/push/pushOwner.ts). */
export const KEPT_CACHES: readonly string[] = ["af-push-owner-v1"];
