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

/** Marks begin with a number that only grows; "" is the oldest. */
export const generationAge = (mark: string): number => parseInt(mark, 10) || 0;
