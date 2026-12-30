// The search field at the top of the settings rail. While it holds words, its results stand where the
// pages were; the content pane stays, so results can be opened one after another.
import { useEffect, useId, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { flushSync } from "react-dom";
import { useT } from "../../../lib/i18n/index.ts";
import { mobileMatches } from "../../../lib/device.ts";
import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";
import type { ItemText, SettingsItem } from "../items/types.ts";
import { useOfferedItems } from "./offered.ts";
import { searchSettings, type SearchHit } from "./search.ts";

const idOf = (h: SearchHit) => (h.kind === "page" ? `page:${h.section.key}` : h.item.id);

// The Enter that confirms an IME conversion: some browsers report it with isComposing already
// false, and then only keyCode 229 marks it.
const composing = (e: KeyboardEvent) => e.nativeEvent.isComposing || e.keyCode === 229;

export function SettingsSearch({
  hasPage,
  sectionLabel,
  onPage,
  onItem,
  children,
}: {
  /** Whether the rail has the page. */
  hasPage: (key: string) => boolean;
  sectionLabel: (key: string) => string;
  onPage: (key: string) => void;
  onItem: (item: SettingsItem) => void;
  /** The pages of the rail, drawn while nothing is searched for. */
  children: ReactNode;
}) {
  const tr = useT();
  const [query, setQuery] = useState("");
  /** The chosen result by id; null is the first one. */
  const [picked, setPicked] = useState<string | null>(null);
  const listId = useId();
  const input = useRef<HTMLInputElement>(null);
  /** What had the focus before the search took it; Escape gives it back. */
  const before = useRef<HTMLElement | null>(null);
  // What the deployment and the role have is asked when the search is first used, not on opening.
  const [used, setUsed] = useState(false);
  const itemOffered = useOfferedItems(used);
  const searching = query.trim() !== "";
  const hits = searching ? searchSettings(query, { section: hasPage, item: itemOffered }) : [];
  // Not by place: a late answer about the deployment can take out a result above the choice, and
  // Enter would then open its neighbour. A choice that is itself taken out falls to the first.
  const sel = Math.max(0, hits.findIndex((h) => idOf(h) === picked));
  const selRef = useRef<HTMLDivElement>(null);
  useEffect(() => {
    selRef.current?.scrollIntoView?.({ block: "nearest" });
  }, [sel, query]);

  const open = (hit: SearchHit) => {
    // A phone hides the rail behind the page; the field must not keep the keyboard up there.
    if (mobileMatches()) input.current?.blur();
    if (hit.kind === "page") onPage(hit.section.key);
    else onItem(hit.item);
  };

  const leave = () => {
    // The pages have to be back before the focus moves: what had it may be one of them.
    flushSync(() => {
      setQuery("");
      setPicked(null);
    });
    const from = before.current;
    if (!from) return;
    if (from.isConnected) return from.focus();
    // Gone meanwhile: a page of the rail is drawn anew, and anything in the content went with the
    // page a result left, so the current page's entry stands in for it.
    const rail = input.current?.closest(".settings-rail");
    const key = from.dataset.section;
    rail?.querySelector<HTMLElement>(key ? `[data-section="${key}"]` : ".settings-rail-item--active")?.focus();
  };

  const onKeyDown = (e: KeyboardEvent) => {
    // Both keys stop here: the dialog closes on an Escape that reaches the document.
    if (e.key === "Escape") {
      if (composing(e)) e.stopPropagation();
      else if (query) {
        e.preventDefault();
        e.stopPropagation();
        leave();
      }
      return;
    }
    if (composing(e) || !searching) return;
    if (e.key === "ArrowDown" || e.key === "ArrowUp") {
      e.preventDefault();
      const next = hits[sel + (e.key === "ArrowDown" ? 1 : -1)];
      if (next) setPicked(idOf(next));
    } else if (e.key === "Enter") {
      e.preventDefault();
      if (hits[sel]) open(hits[sel]);
    }
  };

  const text = (x: ItemText) => (typeof x === "string" ? tr(x) : x.name);
  const title = (h: SearchHit) =>
    h.kind === "page" ? tr(h.section.label) : h.item.under ? `${text(h.item.under)}: ${text(h.item.label)}` : text(h.item.label);

  return (
    <>
      <div className="settings-search">
        <input
          ref={input}
          type="search"
          role="combobox"
          aria-label={tr("set.search")}
          aria-expanded={searching}
          aria-controls={searching ? listId : undefined}
          aria-autocomplete="list"
          aria-activedescendant={hits.length ? `${listId}-${sel}` : undefined}
          placeholder={tr("set.search")}
          spellCheck={false}
          {...NO_AUTOFILL}
          value={query}
          onChange={(e) => {
            setQuery(e.target.value);
            setPicked(null);
          }}
          onFocus={(e) => {
            setUsed(true);
            const from = e.relatedTarget as HTMLElement | null;
            if (from) before.current = from;
          }}
          onKeyDown={onKeyDown}
        />
      </div>
      {/* There before the text, or a screen reader does not announce it. */}
      <div role="status">{searching && !hits.length && <p className="settings-search-none">{tr("set.search_none")}</p>}</div>
      {searching ? (
        <div role="listbox" id={listId} aria-label={tr("set.search_results")}>
          {hits.map((h, i) => (
            // Not a button: the focus stays in the field, and Tab goes on to the page.
            <div
              key={idOf(h)}
              id={`${listId}-${i}`}
              ref={i === sel ? selRef : null}
              role="option"
              aria-selected={i === sel}
              data-hit={idOf(h)}
              className={"settings-search-hit" + (i === sel ? " settings-search-hit--sel" : "")}
              onMouseDown={(e) => e.preventDefault()}
              onClick={() => {
                setPicked(idOf(h));
                open(h);
              }}
            >
              <span className="settings-search-title">{title(h)}</span>
              <span className="settings-search-page">
                {h.kind === "page" ? tr("set.search_page") : sectionLabel(h.item.section)}
              </span>
            </div>
          ))}
        </div>
      ) : (
        children
      )}
    </>
  );
}
