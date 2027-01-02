// IdentityGate mounts the Console only once it is known whose the stored texts are
// (lib/storeOwner.ts): before that, another member's drafts must not be drawn.
import { useEffect, useRef, useState, type ReactNode } from "react";
import { api, isTransientErr } from "../../core/api/client.ts";
import { handOverWhoami } from "../../core/store/tenant.ts";
import { useT } from "../../lib/i18n/index.ts";
import { claimStore } from "../../lib/storeOwner.ts";
import { Button } from "../../ui/Button.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { AuthExpiredModal } from "./AuthExpiredModal.tsx";
import "./signedOut.css";

export function IdentityGate({ children, reload = () => location.reload() }: { children: ReactNode; reload?: () => void }) {
  const tr = useT();
  const [open, setOpen] = useState(false);
  const [failed, setFailed] = useState(false);
  const retry = useRef<() => void>(() => {});
  const started = useRef(false);

  useEffect(() => {
    if (started.current) return;
    started.current = true;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let tries = 0;
    let asking = false;
    const ask = async () => {
      if (asking) return;
      asking = true;
      clearTimeout(timer);
      const who = await api("api/whoami").catch(() => null);
      // An expired sign-in or a backend that is unwell says nothing about who this is; any other
      // refusal is a deployment that cannot say, which is left as it was.
      if (!who || isTransientErr(who) || who.error?.status === 401) {
        setFailed(true);
        timer = setTimeout(() => void ask(), Math.min(5000, 700 * 2 ** Math.min(tries++, 3)));
      } else if (!who.error && !(await claimStore(who))) {
        reload();
        return; // the reload is on its way
      } else {
        handOverWhoami(who);
        setOpen(true);
      }
      asking = false;
    };
    retry.current = () => void ask();
    void ask();
  }, [reload]);

  if (open) return <>{children}</>;
  return (
    <>
      <div className="identity-wait" role="status">
        <Icon name="loading" spin />
        {failed && (
          <>
            <p>{tr("auth.identity_failed")}</p>
            <Button onClick={() => retry.current()}>{tr("auth.identity_retry")}</Button>
          </>
        )}
      </div>
      <AuthExpiredModal />
    </>
  );
}
