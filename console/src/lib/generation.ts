// The generation a stored item of a member belongs to: the mark of the last logout when the page
// that wrote it started (lib/memberStore.ts). It is part of the physical name, so that a page of an
// ended sign-in can neither overwrite nor remove what a later one keeps under the same key.
const SEP = "\u0001";

/** "" is the generation before the first logout, whose names carry nothing. */
export const generationName = (key: string, mark: string): string => (mark ? key + SEP + mark : key);

export function splitGeneration(name: string): { key: string; mark: string } {
  const at = name.lastIndexOf(SEP);
  return at < 0 ? { key: name, mark: "" } : { key: name.slice(0, at), mark: name.slice(at + 1) };
}

/** One order for all marks, "" oldest: by the number they begin with, then by the whole text, so
 *  that two logouts of the same millisecond are ordered too. public/sw.js has a copy. */
export function compareGeneration(a: string, b: string): number {
  const by = (parseInt(a, 10) || 0) - (parseInt(b, 10) || 0);
  return by || (a < b ? -1 : a > b ? 1 : 0);
}

export const newestGeneration = (marks: string[]): string =>
  marks.reduce((newest, m) => (compareGeneration(m, newest) > 0 ? m : newest), "");
