// SsmLoginModal — drives the SSM SSO handshake for one session WITHOUT attaching
// the terminal yet. Shared by New Session (after create) and the Sessions list
// (resume). Polls /api/sessions/{name}/ssm-login:
//   authorize → shows the device-auth URL + code (manual open — the user must
//               verify the code first; device-code phishing guard)
//   pending   → connecting (the cached-token case goes straight to ready)
//   ready     → onReady(name) so the caller attaches
//   error     → shows the failure
// `start` (resume) first POSTs /start; `force` re-authenticates.
import { useEffect, useLayoutEffect, useRef, useState } from "react";
import type { MutableRefObject } from "react";
import { Modal } from "../../ui/Modal.tsx";
import { Button } from "../../ui/Button.tsx";
import { useT } from "../../lib/i18n/index.ts";
import { DeviceCodeView } from "./DeviceCodeView.tsx";
import { api, raw, rawJSON, sessionDelete } from "../../core/api/client.ts";

interface SsmLoginModalProps {
  name: string;
  start?: boolean;
  force?: boolean;
  onReady: (name: string) => void;
  onCancel: () => void;
}

export function SsmLoginModal({ name, start = false, force = false, onReady, onCancel }: SsmLoginModalProps) {
  const tr = useT();
  // Set by a step that goes with the focus in it, read by the one that takes its place.
  const focusTaken = useRef(false);

  const cancel = async () => {
    // Fresh create (New Session): delete the just-created session (it goes to the trash like
    // every delete, ADR 0101 — a meta-only entry). Resume (`start`): the session already
    // existed — /halt stops it but KEEPS the meta/row, so aborting the login doesn't delete
    // the user's session.
    try {
      await (start
        ? raw(`api/sessions/${encodeURIComponent(name)}/halt`, { method: "POST" })
        : sessionDelete(name, { stop: true }));
    } catch {
      /* best effort */
    }
    onCancel();
  };

  return (
    // A host may change `name` while the dialog is up (the Start hub's queue of sign-ins): the
    // dialog stays, so it keeps its place under whatever was opened over it.
    <Modal
      title={tr("sx.ssm_title", { name })}
      onClose={cancel}
      // Back is held until the cancel has answered. Taken, it would use up the dialog's history
      // entry, and the next sign-in shown here would have none: its back would leave the page.
      onBack={() => {
        void cancel();
        return "hold";
      }}
    >
      {/* Keyed: nothing read or polled for one session, and no focus on its Cancel, reaches the next. */}
      <SsmLoginStep key={name} focusTaken={focusTaken} name={name} start={start} force={force} onReady={onReady} onCancel={cancel} />
    </Modal>
  );
}

function SsmLoginStep({ focusTaken, name, start, force, onReady, onCancel }: Required<SsmLoginModalProps> & { focusTaken: MutableRefObject<boolean> }) {
  const body = useRef<HTMLDivElement>(null);
  const footer = useRef<HTMLElement>(null);
  const [phase, setPhase] = useState("pending");
  const [url, setUrl] = useState("");
  const [code, setCode] = useState("");
  const [error, setError] = useState("");
  const tr = useT();

  // A step that took another's place may have removed the control that had the focus. The dialog
  // gets it then, so the next sign-in is announced and keys start from it. Only then: with the focus
  // on the body, a dialog on top may be the one in use (a touch device focuses nothing by itself).
  // A layout effect, because its cleanup still sees the focus before the contents leave the DOM.
  useLayoutEffect(() => {
    const own = [body.current, footer.current];
    if (focusTaken.current) body.current?.closest<HTMLElement>(".ui-modal")?.focus();
    return () => {
      focusTaken.current = own.some((el) => el?.contains(document.activeElement));
    };
  }, [focusTaken]);

  useEffect(() => {
    let alive = true;
    const poll = async () => {
      if (!alive) return;
      let d = null;
      try {
        d = await api(`api/sessions/${encodeURIComponent(name)}/ssm-login`);
      } catch {
        d = null;
      }
      if (!alive) return;
      if (d && !d.error) {
        if (d.phase === "authorize") {
          if (d.url) setUrl(d.url);
          if (d.code) setCode(d.code);
        }
        if (d.phase === "ready") {
          onReady(name);
          return;
        }
        setPhase(d.phase);
        if (d.phase === "error") {
          setError(d.message || "");
          return;
        }
      }
      if (alive) setTimeout(poll, 1500);
    };
    const run = async () => {
      if (start) {
        try {
          await rawJSON(`api/sessions/${encodeURIComponent(name)}/start${force ? "?force=1" : ""}`, "POST");
        } catch {
          /* the poll surfaces the failure */
        }
      }
      setTimeout(poll, start ? 900 : 600);
    };
    void run();
    return () => {
      alive = false;
    };
    // Once per mount: the parent keys this step by name.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  return (
    <>
      <div className="ui-modal-body" ref={body}>
        {phase === "error" ? (
          <p className="ssm-error">{tr("sx.ssm_login_failed")}{error ? " " + error : ""}</p>
        ) : phase === "authorize" ? (
          <DeviceCodeView url={url} code={code} hint={tr("sx.ssm_verify_hint")} />
        ) : (
          <p className="ui-field-hint">{tr("sx.ssm_connecting")}</p>
        )}
      </div>
      <footer className="ui-modal-foot" ref={footer}>
        <Button variant="ghost" onClick={onCancel}>
          {tr("sx.cancel")}
        </Button>
      </footer>
    </>
  );
}
