import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import { t } from "../../../lib/i18n/index.ts";

export function FoldedUserText({ children }: { children: ReactNode }) {
  const content = useRef<HTMLDivElement>(null);
  const contentId = useId();
  const limit = useRef<HTMLDivElement>(null);
  // Markdown fills its DOM in a passive effect; keep the height bounded until measured.
  const [long, setLong] = useState<boolean | null>(null);
  const [open, setOpen] = useState(false);

  useEffect(() => {
    const measure = () => {
      if (content.current && limit.current)
        setLong(content.current.offsetHeight > limit.current.offsetHeight + 1);
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    if (content.current) observer.observe(content.current);
    if (limit.current) observer.observe(limit.current);
    return () => observer.disconnect();
  }, []);

  return (
    <div className="mt-user-text">
      <div className="mt-user-text-limit" ref={limit} aria-hidden="true" />
      <div id={contentId} className={long !== false && !open ? `mt-user-text-clipped${long ? " mt-user-text-fade" : ""}` : undefined} onFocusCapture={() => setOpen(true)}>
        <div ref={content}>{children}</div>
      </div>
      {long && (
        <button type="button" className="ghost mt-user-text-toggle" aria-expanded={open} aria-controls={contentId} onClick={() => setOpen(!open)}>
          {t(open ? "mirror.user_text_less" : "mirror.user_text_more")}
        </button>
      )}
    </div>
  );
}
