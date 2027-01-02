// The parts of a download that hold what a member typed go through the secret scan (ADR 0160
// decision 8). A flagged field is left out and named; with no scan to ask, the whole part is.
import { LEARNED_PREFS, type BundleSections, type SectionKey } from "./settingsBundle.ts";
import { scanValues } from "./elsewhere.ts";

const SCANNED: SectionKey[] = ["prefs", "learned", "ssm", "gcpProfiles", "instructions", "workspace", "notifications"];

export async function scanned(
  sections: BundleSections,
): Promise<{ sections: BundleSections; unread: SectionKey[]; redacted: string[] }> {
  const out: BundleSections = { ...sections };
  const values: Record<string, unknown> = {};
  for (const part of ["prefs", "learned", "workspace"] as const) {
    for (const [k, v] of Object.entries(sections[part] ?? {})) values[`${part}.${k}`] = v;
  }
  // A cloud row is scanned and left out whole, and named by its place: its label can be the secret.
  sections.ssm?.profiles.forEach((p, i) => (values[`ssm.profiles.${i}`] = p));
  sections.ssm?.hosts.forEach((h, i) => (values[`ssm.hosts.${i}`] = h));
  sections.gcpProfiles?.forEach((p, i) => (values[`gcpProfiles.${i}`] = p));
  if (sections.instructions) values["instructions.text"] = sections.instructions.text;
  if (sections.notifications) values.notifications = sections.notifications;
  if (Object.keys(values).length === 0) return { sections: out, unread: [], redacted: [] };
  const flagged = await scanValues(values);
  if (!flagged) {
    const unread = SCANNED.filter((k) => out[k] !== undefined);
    for (const k of unread) delete out[k];
    return { sections: out, unread, redacted: [] };
  }
  const redacted = [...flagged];
  const without = (part: "prefs" | "learned" | "workspace") => {
    if (!out[part]) return;
    out[part] = Object.fromEntries(Object.entries(out[part]).filter(([k]) => !flagged.includes(`${part}.${k}`)));
  };
  without("prefs");
  without("learned");
  without("workspace");
  if (out.ssm) {
    const gone = new Set(out.ssm.profiles.filter((_, i) => flagged.includes(`ssm.profiles.${i}`)).map((p) => p.label));
    // A row that names a left-out profile would point at nothing, and carry its label along.
    const profiles = out.ssm.profiles.filter((p, i) => {
      if (flagged.includes(`ssm.profiles.${i}`)) return false;
      if (!("source" in p) || !gone.has(p.source as string)) return true;
      redacted.push(`ssm.profiles.${i}`);
      // A role left out with its source takes its own hosts along.
      gone.add(p.label);
      return false;
    });
    const hosts = out.ssm.hosts.filter((h, i) => {
      if (flagged.includes(`ssm.hosts.${i}`)) return false;
      if (!gone.has(h.profile)) return true;
      redacted.push(`ssm.hosts.${i}`);
      return false;
    });
    out.ssm = { profiles, hosts };
  }
  out.gcpProfiles = out.gcpProfiles?.filter((_, i) => !flagged.includes(`gcpProfiles.${i}`));
  if (out.instructions && flagged.includes("instructions.text")) {
    const { text: _, ...rest } = out.instructions;
    out.instructions = rest;
  }
  if (flagged.includes("notifications")) delete out.notifications;
  return { sections: out, unread: [], redacted };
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
