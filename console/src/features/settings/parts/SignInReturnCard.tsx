import { useEffect, useRef, useState } from "react";
import { Button } from "../../../ui/Button.tsx";
import { useT } from "../../../lib/i18n/index.ts";

// How long to wait after window.close() before concluding the browser refused: a tab it will
// close is gone well within this, and one it will not (not opened by script) stays put.
const CLOSE_GRACE_MS = 300;

// SignInReturnCard is what the tab a sign-in ran in shows once it is over: how it went, and that the
// tab can be closed. onStay turns this tab into the Console instead.
export function SignInReturnCard({ testId, text, onStay }: { testId: string; text: string; onStay: () => void }) {
  const tr = useT();
  const [closeFailed, setCloseFailed] = useState(false);
  const closeTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  useEffect(() => () => clearTimeout(closeTimer.current), []);
  // Only ever called from the button: closing on mount would hide the result before it is read.
  const closeTab = () => {
    window.close();
    clearTimeout(closeTimer.current);
    closeTimer.current = setTimeout(() => {
      if (!window.closed) setCloseFailed(true);
    }, CLOSE_GRACE_MS);
  };
  return (
    <div className="mcp-oauth-return" role="dialog" aria-modal="true" data-testid={testId}>
      <div className="mcp-oauth-return-card">
        <strong>{text}</strong>
        <p className="muted">{tr("mcp.oauth_return_tab_close")}</p>
        {closeFailed && (
          <p className="muted" role="status" data-testid={`${testId}-close-failed`}>
            {tr("mcp.oauth_return_close_failed")}
          </p>
        )}
        <div className="mcp-actions">
          <Button variant="primary" onClick={closeTab}>
            {tr("mcp.oauth_return_close")}
          </Button>
          <Button variant="ghost" onClick={onStay}>
            {tr("mcp.oauth_return_stay")}
          </Button>
        </div>
      </div>
    </div>
  );
}
