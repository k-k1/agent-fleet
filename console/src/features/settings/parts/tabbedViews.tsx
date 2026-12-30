// A settings page split into views by a ViewNav, with every view kept mounted. Only the active
// view is shown; the others are hidden, never unmounted, so a draft or a refusal in one view
// survives a switch to another, and the tab of a view with unsaved edits carries a mark.
import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { useT } from "../../../lib/i18n/index.ts";
import { useSettingsUI } from "../store.ts";
import { DirtyScope } from "./dirtyScope.tsx";
import { ViewNav } from "./viewNav.tsx";

export interface TabbedView {
  key: string;
  label: string;
  node: ReactNode;
  /** false keeps the view mounted but leaves its tab out, for a view whose content decides
   *  whether it exists (provided routes on a CP that does not serve them). */
  shown?: boolean;
}

// What a view may ask of the page it sits on: switch to another view (a banner that points at the
// tab where its cause can be changed), and whether it is the one showing (a view that reads a lot
// waits until it is first opened). Outside a TabbedViews, there is nowhere to switch to and every
// view counts as showing.
const TabsContext = createContext<{
  show: (key: string) => void;
  has: (key: string) => boolean;
  dirty: () => boolean;
} | null>(null);
const ActiveContext = createContext(true);

/** useShowView: switch to the view `key`, or null where there is no such view to switch to. */
export function useShowView(key: string): (() => void) | null {
  const tabs = useContext(TabsContext);
  return tabs && tabs.has(key) ? () => tabs.show(key) : null;
}

/** usePageDirty: whether any view of the page holds unsaved edits, for a view about to leave the
 *  page (which drops them). False outside a TabbedViews. */
export function usePageDirty(): () => boolean {
  const tabs = useContext(TabsContext);
  return () => !!tabs?.dirty();
}

/** useViewActive: whether the view holding the caller is the one showing. */
export const useViewActive = () => useContext(ActiveContext);

/** `page` is the page's place in the settings list ("tenant.model-access"): a link to an item on it
 *  opens the item's view. */
export function TabbedViews({ label, prefix, page, views }: { label: string; prefix: string; page?: string; views: readonly TabbedView[] }) {
  const tr = useT();
  const [dirty, setDirty] = useState<Record<string, boolean>>({});
  // A view holding unsaved edits keeps its tab even when it says it should not exist, so the
  // edits are never left where no tab leads.
  const hasTab = (v: TabbedView) => v.shown !== false || !!dirty[v.key];
  const shown = views.filter(hasTab);
  const asked = useSettingsUI((s) => (page && s.orgItem?.view && `${s.orgItem.scope}.${s.orgItem.section}` === page ? s.orgItem : null));
  // From the first render, or what a link asks for would be drawn in a hidden view first.
  const [picked, setPicked] = useState(asked?.view ?? views[0]?.key ?? "");
  useEffect(() => {
    if (asked?.view) setPicked(asked.view);
  }, [asked]);
  // Someone who goes to another view has left what a link asked for on this page.
  const pick = useCallback(
    (key: string) => {
      const { orgItem, clearOrgItem } = useSettingsUI.getState();
      if (orgItem && `${orgItem.scope}.${orgItem.section}` === page) clearOrgItem();
      setPicked(key);
    },
    [page],
  );
  const value = shown.some((v) => v.key === picked) ? picked : (shown[0]?.key ?? "");
  const keys = views.map((v) => v.key).join("\n");
  // One stable callback per view: DirtyScope re-reports whenever its onChange changes.
  const onDirty = useMemo(
    () =>
      Object.fromEntries(
        keys.split("\n").map((k) => [k, (d: boolean) => setDirty((p) => (!!p[k] === d ? p : { ...p, [k]: d }))]),
      ),
    [keys],
  );
  // A switch asked for from inside a view moves the focus to the new view's tab: the button that
  // asked is now in a hidden view, and the focus would otherwise fall back to the page.
  const focusNext = useRef<string | null>(null);
  // Read at the moment a view asks, so the context itself need not change with every edit.
  const dirtyRef = useRef(dirty);
  dirtyRef.current = dirty;
  useEffect(() => {
    if (focusNext.current !== value) return;
    focusNext.current = null;
    document.getElementById(`${prefix}-tab-${value}`)?.focus();
  }, [value, prefix]);
  const tabs = useMemo(
    () => ({
      show: (k: string) => {
        focusNext.current = k;
        pick(k);
      },
      has: (k: string) => shown.some((v) => v.key === k),
      dirty: () => Object.values(dirtyRef.current).some(Boolean),
    }),
    // shown is rebuilt each render; its keys are what matter.
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [shown.map((v) => v.key).join("\n"), pick],
  );
  return (
    <TabsContext.Provider value={tabs}>
      <ViewNav
        label={label}
        prefix={prefix}
        panelPerView
        dirtyLabel={tr("common.unsaved_changes")}
        views={shown.map((v) => ({ key: v.key, label: v.label, dirty: !!dirty[v.key] }))}
        value={value}
        onChange={pick}
      />
      {views.map((v) => (
        <div
          key={v.key}
          role="tabpanel"
          id={`${prefix}-panel-${v.key}`}
          // A view without a tab names none: the id would point at nothing.
          aria-labelledby={hasTab(v) ? `${prefix}-tab-${v.key}` : undefined}
          hidden={v.key !== value}
          data-view={v.key}
          className="tabbed-view"
        >
          <ActiveContext.Provider value={v.key === value}>
            <DirtyScope onChange={onDirty[v.key]}>{v.node}</DirtyScope>
          </ActiveContext.Provider>
        </div>
      ))}
    </TabsContext.Provider>
  );
}
