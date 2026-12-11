export interface SearchTerm {
  text: string;
  excluded: boolean;
  literal: boolean;
}

/** The Agent's searchquery.Parse uses the same separators and leading-hyphen rules. */
export function parseSearchQuery(query: string): SearchTerm[] {
  return query.split(/[\p{White_Space}\uFEFF]+/u).filter((word) => word && word !== "-").map((word) => {
    const literal = word.startsWith("\\-");
    const excluded = word.startsWith("-");
    return { text: (literal || excluded ? word.slice(1) : word).toLowerCase(), excluded, literal };
  });
}

export function matchesSearch(terms: readonly SearchTerm[], matches: (term: SearchTerm) => boolean): boolean {
  return terms.every((term) => matches(term) !== term.excluded);
}

export function matchesSearchText(terms: readonly SearchTerm[], text: string): boolean {
  const lower = text.toLowerCase();
  return matchesSearch(terms, (term) => lower.includes(term.text));
}
