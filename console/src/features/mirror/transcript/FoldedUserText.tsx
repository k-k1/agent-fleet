import { useEffect, useRef, useState, type ReactNode } from "react";
import { t } from "../../../lib/i18n/index.ts";

export function FoldedUserText({ children }: { children: ReactNode }) {
  const content = useRef<HTMLDivElement>(null);
  const limit = useRef<HTMLDivElement>(null);
  const [long, setLong] = useState(false);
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
  }, [children]);

  return (
    <div className="mt-user-text">
      <div className="mt-user-text-limit" ref={limit} aria-hidden="true" />
      <div className={long && !open ? "mt-user-text-clipped" : undefined} onFocusCapture={() => setOpen(true)}>
        <div ref={content}>{children}</div>
      </div>
      {long && (
        <button type="button" className="ghost mt-user-text-toggle" aria-expanded={open} onClick={() => setOpen(!open)}>
          {t(open ? "mirror.user_text_less" : "mirror.user_text_more")}
        </button>
      )}
    </div>
  );
}
