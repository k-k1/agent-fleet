// How the settings search compares text (ADR 0162 decision 3): width, case and kana do not matter.

/** NFKC folds full and half width, half-width katakana and its voicing marks included; hiragana then
 *  becomes katakana, so either script finds the other. */
export function foldText(s: string): string {
  return s
    .normalize("NFKC")
    .toLowerCase()
    .replace(/[\u3041-\u3096\u309d\u309e]/g, (c) => String.fromCharCode(c.charCodeAt(0) + 0x60));
}

/** The words of a query, folded. A full-width space separates them too (NFKC makes it a space). */
export function queryWords(query: string): string[] {
  return foldText(query).split(/\s+/).filter(Boolean);
}
