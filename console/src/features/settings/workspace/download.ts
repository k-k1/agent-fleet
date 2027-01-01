// The parts of a download that hold what a member typed go through the secret scan (ADR 0160
// decision 8). A flagged field is left out and named; with no scan to ask, the whole part is.
import { LEARNED_PREFS, type BundleSections, type SectionKey } from "./settingsBundle.ts";
import { scanValues } from "./elsewhere.ts";

const SCANNED: SectionKey[] = ["prefs", "learned", "instructions", "workspace", "notifications"];

export async function scanned(
  sections: BundleSections,
): Promise<{ sections: BundleSections; unread: SectionKey[]; redacted: string[] }> {
  const out: BundleSections = { ...sections };
  const values: Record<string, unknown> = {};
  for (const part of ["prefs", "learned", "workspace"] as const) {
    for (const [k, v] of Object.entries(sections[part] ?? {})) values[`${part}.${k}`] = v;
  }
  if (sections.instructions) values["instructions.text"] = sections.instructions.text;
  if (sections.notifications) values.notifications = sections.notifications;
  if (Object.keys(values).length === 0) return { sections: out, unread: [], redacted: [] };
  const flagged = await scanValues(values);
  if (!flagged) {
    const unread = SCANNED.filter((k) => out[k] !== undefined);
    for (const k of unread) delete out[k];
    return { sections: out, unread, redacted: [] };
  }
  const without = (part: "prefs" | "learned" | "workspace") => {
    if (!out[part]) return;
    out[part] = Object.fromEntries(Object.entries(out[part]).filter(([k]) => !flagged.includes(`${part}.${k}`)));
  };
  without("prefs");
  without("learned");
  without("workspace");
  if (flagged.includes("instructions.text")) delete out.instructions;
  if (flagged.includes("notifications")) delete out.notifications;
  return { sections: out, unread: [], redacted: flagged };
}

/** Takes the learned data out of the preferences, into a part of its own. */
export function splitLearned(prefs: Record<string, unknown>): {
  prefs: Record<string, unknown>;
  learned: Record<string, unknown>;
} {
  const rest = { ...prefs };
  const learned: Record<string, unknown> = {};
  for (const k of LEARNED_PREFS) {
    if (k in rest) learned[k] = rest[k];
    delete rest[k];
  }
  return { prefs: rest, learned };
}
