// localStorage keys that clearLocalState (sign-out) leaves in place although they carry the
// `af` prefix. Only for facts about the deployment rather than about the signed-in person:
// keeping one cannot show the next account anything of the previous one.
export const RELEASE_NOTICE_SEEN_KEY = "af.releaseNotice.seen";

const KEPT: ReadonlySet<string> = new Set([RELEASE_NOTICE_SEEN_KEY]);

export const isKeptOnLogout = (k: string): boolean => KEPT.has(k);
