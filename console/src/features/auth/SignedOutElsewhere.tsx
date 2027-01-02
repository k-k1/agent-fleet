// The cover of a tab whose member logged out in another one (lib/memberStore.ts). Mounted beside
// App, so it covers every screen of it, and it cannot be dismissed: what is behind is the ended
// sign-in's. Its one way on is a reload, which asks the Control Plane who is there now. It releases
// no push subscription: the tab that logged out did, and the one stored now may be somebody else's.
import { useEffect, useRef, useSyncExternalStore } from "react";
import { createPortal } from "react-dom";
import { useT } from "../../lib/i18n/index.ts";
import { isSignedOutElsewhere, subscribeSignedOutElsewhere } from "../../lib/memberStore.ts";
import { Button } from "../../ui/Button.tsx";
import "./signedOut.css";

export function SignedOutElsewhere() {
  const out = useSyncExternalStore(subscribeSignedOutElsewhere, isSignedOutElsewhere);
  return out ? <Cover /> : null;
}

function Cover() {
  const tr = useT();
  const ref = useRef<HTMLDivElement>(null);
  // Nothing behind may take the keyboard, also what is portalled into the body later.
  useEffect(() => {
    const hold = () => {
      for (const el of Array.from(document.body.children)) if (el !== ref.current) el.setAttribute("inert", "");
    };
    hold();
    const watch = new MutationObserver(hold);
    watch.observe(document.body, { childList: true });
    return () => {
      watch.disconnect();
      for (const el of Array.from(document.body.children)) el.removeAttribute("inert");
    };
  }, []);
  return createPortal(
    <div ref={ref} className="signed-out" role="alertdialog" aria-labelledby="signed-out-title">
      <h1 id="signed-out-title">{tr("auth.signed_out_title")}</h1>
      <p>{tr("auth.signed_out_body")}</p>
      <Button variant="primary" autoFocus onClick={() => location.reload()}>
        {tr("auth.signed_out_reload")}
      </Button>
    </div>,
    document.body,
  );
}
