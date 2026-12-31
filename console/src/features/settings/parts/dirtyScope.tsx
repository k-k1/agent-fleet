// Which views of a tabbed page hold edits not saved yet. Each editor reports its own state with
// useReportDirty; the nearest DirtyScope (one per view) folds them into one flag for the tab's
// mark. A scope inside another reports on to it, so the settings screen knows of every view's edits.
// An editor outside any scope reports to nothing, so the editors work the same anywhere.
import { createContext, useCallback, useContext, useEffect, useId, useState, type ReactNode } from "react";

type Report = (id: string, dirty: boolean) => void;

const DirtyContext = createContext<Report | null>(null);

/** useReportDirty tells the enclosing DirtyScope whether this editor has unsaved edits. An
 *  editor that unmounts (a reload after a save, a switch to another tenant) stops counting. */
export function useReportDirty(dirty: boolean) {
  const report = useContext(DirtyContext);
  const id = useId();
  useEffect(() => {
    report?.(id, dirty);
  }, [report, id, dirty]);
  useEffect(() => () => report?.(id, false), [report, id]);
}

/** useReportEdited reports a form as edited while its input differs from what it opened with. `draft`
 *  is that input, as anything JSON can hold; `saved` is what to compare with where the form stays on
 *  the page after a save, or fills in what it has read only later.
 *
 *  It answers what a save calls once it went through. A form whose stored values come back only with
 *  a later read, which can be slow or fail, is compared with what that save sent until they do. */
export function useReportEdited(draft: unknown, saved?: unknown): () => void {
  const now = JSON.stringify(draft);
  const [opened] = useState(now);
  const stored = saved === undefined ? opened : JSON.stringify(saved);
  const [sent, setSent] = useState<{ draft: string; over: string } | null>(null);
  if (sent && sent.over !== stored) setSent(null);
  useReportDirty(now !== (sent?.over === stored ? sent.draft : stored));
  return () => setSent({ draft: now, over: stored });
}

/** DirtyScope calls onChange with whether any editor inside it is dirty, each time that changes. */
export function DirtyScope({ onChange, children }: { onChange: (dirty: boolean) => void; children: ReactNode }) {
  const [dirty, setDirty] = useState<ReadonlySet<string>>(() => new Set());
  const report = useCallback<Report>((id, d) => {
    setDirty((prev) => {
      if (prev.has(id) === d) return prev;
      const next = new Set(prev);
      if (d) next.add(id);
      else next.delete(id);
      return next;
    });
  }, []);
  const any = dirty.size > 0;
  useReportDirty(any);
  useEffect(() => {
    onChange(any);
  }, [any, onChange]);
  return <DirtyContext.Provider value={report}>{children}</DirtyContext.Provider>;
}
