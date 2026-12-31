// The search field at the top of the settings rail. While it holds words, its results stand where the
// pages were; the content pane stays, so results can be opened one after another.
import { useEffect, useId, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { flushSync } from "react-dom";
import { useT } from "../../../lib/i18n/index.ts";
import { mobileMatches } from "../../../lib/device.ts";
import { NO_AUTOFILL } from "../../../ui/noAutofill.ts";
import { orgPageId } from "../items/link.ts";
import { itemText, itemTitle } from "../items/title.ts";
import { useOffered } from "./offered.ts";
import { searchSettings, type SearchHit } from "./search.ts";

const pageOf = (h: SearchHit) => (h.scope ? orgPageId(h.scope, h.section.key) : h.section.key);
const idOf = (h: SearchHit) => (h.kind === "page" ? `page:${pageOf(h)}` : h.item.id);
const PAGES = { tenant: "tenant.title", deployment: "admin.title" } as const;

// The Enter that confirms an IME conversion: some browsers report it with isComposing already
// false, and then only keyCode 229 marks it.
const composing = (e: KeyboardEvent) => e.nativeEvent.isComposing || e.keyCode === 229;

export function SettingsSearch({
  hasPage,
  cost,
  onPage,
  onLink,
  children,
}: {
  /** Whether the rail has the page. */
  hasPage: (key: string) => boolean;
  /** Whether the deployment has a cost page; undefined = not known. */
  cost: boolean | undefined;
  /** Opens a page of the rail. */
  onPage: (key: string) => void;
  /** Opens a setting, or a page of tenant settings or Admin, by its address, in the
   *  tenant named or, with "", the one last used. */
  onLink: (id: string, tenant: string) => void;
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
  const offered = useOffered(used, hasPage, cost);
  const searching = query.trim() !== "";
  const hits = searching ? searchSettings(query, offered) : [];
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
    if (hit.kind === "item") onLink(hit.item.id, offered.tenantOf(hit));
    else if (hit.scope) onLink(pageOf(hit), offered.tenantOf(hit));
    else onPage(hit.section.key);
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
    // Both keys stop here: the screen closes on an Escape that reaches the document.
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

  const title = (h: SearchHit) => (h.kind === "page" ? itemText(tr, h.section.label) : itemTitle(tr, h.item));
  // Where the result is. The names alone do not tell: the member's own pages, a tenant's and the
  // deployment's each have one on MCP servers.
  const place = (h: SearchHit) => {
    const pages = h.scope && tr(PAGES[h.scope]);
    if (h.kind === "page") return pages ?? tr("set.search_page");
    return pages ? `${pages} › ${itemText(tr, h.section.label)}` : itemText(tr, h.section.label);
  };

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
              <span className="settings-search-page">{place(h)}</span>
            </div>
          ))}
        </div>
      ) : (
        children
      )}
    </>
  );
}
