// IdentityGate mounts the Console only once it is known whose the stored texts are
// (lib/storeOwner.ts): before that, another member's drafts must not be drawn.
import { useEffect, useRef, useState, type ReactNode } from "react";
import { api } from "../../core/api/client.ts";
import { isAuthExpired } from "../../core/auth/authExpired.ts";
import { handOverWhoami } from "../../core/store/tenant.ts";
import { useT } from "../../lib/i18n/index.ts";
import { claimStore } from "../../lib/storeOwner.ts";
import { Button } from "../../ui/Button.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { AuthExpiredModal } from "./AuthExpiredModal.tsx";
import "./signedOut.css";

/** Longer than this and the request is given up, so that a hung one cannot hold the spinner. */
export const WHOAMI_TIMEOUT_MS = 10_000;

interface Props {
  children: ReactNode;
  /** Runs once the identity is settled, before the Console mounts: whatever consumes stored data. */
  onOpen?: () => void;
  reload?: () => void;
}

export function IdentityGate({ children, onOpen, reload = () => location.reload() }: Props) {
  const tr = useT();
  const [open, setOpen] = useState(false);
  const [failed, setFailed] = useState(false);
  const retry = useRef<() => void>(() => {});
  const calls = useRef({ onOpen, reload });
  calls.current = { onOpen, reload };

  useEffect(() => {
    let gone = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    let request: AbortController | undefined;
    let tries = 0;
    const ask = async () => {
      clearTimeout(timer);
      request?.abort();
      const mine = (request = new AbortController());
      const limit = setTimeout(() => mine.abort(), WHOAMI_TIMEOUT_MS);
      const who = await api("api/whoami", { signal: mine.signal }).catch(() => null);
      clearTimeout(limit);
      if (gone || mine !== request) return; // replaced by a retry
      // A refusal says nothing about who this is. Only a successful answer without an identity
      // (a deployment without sign-in) is left as it was.
      if (!who || who.error) {
        setFailed(true);
        timer = setTimeout(() => void ask(), Math.min(5000, 700 * 2 ** Math.min(tries++, 3)));
        return;
      }
      // Signed in again elsewhere after a 401: the page's expired latch cannot be taken back.
      if (isAuthExpired() || !(await claimStore(who))) return calls.current.reload();
      if (gone) return;
      handOverWhoami(who);
      calls.current.onOpen?.();
      setOpen(true);
    };
    retry.current = () => void ask();
    void ask();
    return () => {
      gone = true;
      clearTimeout(timer);
      request?.abort();
    };
  }, []);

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
