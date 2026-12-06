import { useEffect, useRef, useState } from "react";
import { Button } from "../../../ui/Button.tsx";
import { useToast } from "../../../ui/ToastProvider.tsx";
import { useT } from "../../../lib/i18n/index.ts";
import { useSettingsUI } from "../store.ts";
import { parseOAuthReturn, rememberReturn, stripOAuthReturn } from "./mcpOAuth.ts";
import type { OAuthStatus } from "./mcpOAuth.ts";
import { isOk } from "../api.ts";
import { getMcpRegistry } from "./mcpApi.ts";
import { fetchOAuthStatus } from "./mcpOAuthApi.ts";
import { announceSignInDone, labelByName, outcomeKind, outcomeText, signInSubject, takeSameTab } from "./mcpOAuthSignal.ts";
import type { SignInDone } from "./mcpOAuthSignal.ts";

// McpOAuthReturn handles the browser coming back from an MCP server's authorization server
// (`/?mcp_oauth=ok|failed&server=&reason=&registration=`, written by the Control Plane's
// callback). The sign-in normally runs in a tab of its own, so this is that tab: it says how it
// went, tells the tab the member started from (by server id and outcome code only), and says it
// can be closed. It never navigates anywhere on the strength of the query. When the browser
// blocked the new tab the sign-in ran in the Console tab itself (the same-tab marker), and
// the old behaviour applies: a notice, and Settings on the MCP tab. Either way the parameters are
// removed so a reload does not replay the notice. Nothing in the query is shown as received:
// the reason picks one of our own texts.
// How long to wait after window.close() before concluding the browser refused: a tab it will
// close is gone well within this, and one it will not (not opened by script) stays put.
const CLOSE_GRACE_MS = 300;

// resolveSubject names the server a return is about from the Console's own registry and the Agent's
// status, never from the URL. Best effort: any failure, or an id the registry does not hold, reads
// as undefined and the caller keeps the generic sentence.
async function resolveSubject(tr: ReturnType<typeof useT>, id: string): Promise<string | undefined> {
  try {
    const [reg, st] = await Promise.all([
      getMcpRegistry(),
      fetchOAuthStatus(id).catch(() => null),
    ]);
    if (!isOk(reg) || !Array.isArray(reg.servers)) return undefined;
    const own = reg.servers.find((x) => x.id === id);
    if (!own) return undefined;
    return signInSubject(tr, own.label || own.name, st && !("error" in st) ? (st as OAuthStatus) : null, labelByName(reg.servers));
  } catch {
    return undefined;
  }
}

export function McpOAuthReturn({ booted }: { booted: boolean }) {
  const tr = useT();
  const [closeFailed, setCloseFailed] = useState(false);
  const closeTimer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  useEffect(() => () => clearTimeout(closeTimer.current), []);
  const toast = useToast();
  // False once this component is gone; a name still being resolved must not raise a toast or set
  // state then. A ref, not a flag local to the effect: StrictMode runs that effect's cleanup after
  // the first pass has already consumed the URL and the same-tab marker.
  const alive = useRef(true);
  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
    };
  }, []);
  const [shown, setShown] = useState<SignInDone["outcome"] | null>(null);
  // What the return tab's text names, once resolved; until then (and for an unknown id) it is generic.
  const [subject, setSubject] = useState<string | undefined>(undefined);
  // A workspace that could not be reached cannot name the server either, and asking would only delay the failure.
  const subjectOf = (server: string, outcome: SignInDone["outcome"]) =>
    server && outcome !== "workspace_unreachable" ? resolveSubject(tr, server) : Promise.resolve(undefined);
  useEffect(() => {
    if (!booted) return;
    const r = parseOAuthReturn(window.location.search);
    if (!r) return;
    window.history.replaceState(
      window.history.state,
      "",
      window.location.pathname + stripOAuthReturn(window.location.search) + window.location.hash,
    );
    // The Control Plane always names the server on a sign-in that happened; a success without
    // one is a made-up URL, so it is neither announced nor acted on.
    if (r.ok && !r.server) return;
    rememberReturn(r);
    const outcome = r.ok ? "ok" : (r.reason ?? "failed");
    if (takeSameTab()) {
      useSettingsUI.getState().openSettings("mcp");
      const kind = outcomeKind(outcome);
      void subjectOf(r.server, outcome).then((name) => {
        if (alive.current) toast(outcomeText(tr, outcome, name), { kind });
      });
      return;
    }
    if (r.server) {
      announceSignInDone({ server: r.server, outcome });
      void subjectOf(r.server, outcome).then((name) => {
        if (alive.current) setSubject(name);
      });
    }
    setShown(outcome);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [booted]);
  // Only ever called from the button: closing on mount would hide the result before it is read.
  const closeTab = () => {
    window.close();
    clearTimeout(closeTimer.current);
    closeTimer.current = setTimeout(() => {
      if (!window.closed) setCloseFailed(true);
    }, CLOSE_GRACE_MS);
  };
  if (!shown) return null;
  return (
    <div className="mcp-oauth-return" role="dialog" aria-modal="true" data-testid="mcp-oauth-return">
      <div className="mcp-oauth-return-card">
        <strong>{outcomeText(tr, shown, subject)}</strong>
        <p className="muted">{tr("mcp.oauth_return_tab_close")}</p>
        {closeFailed && (
          <p className="muted" role="status" data-testid="mcp-oauth-return-close-failed">
            {tr("mcp.oauth_return_close_failed")}
          </p>
        )}
        <div className="mcp-actions">
          <Button variant="primary" onClick={closeTab}>
            {tr("mcp.oauth_return_close")}
          </Button>
          <Button
            variant="ghost"
            onClick={() => {
              setShown(null);
              useSettingsUI.getState().openSettings("mcp");
            }}
          >
            {tr("mcp.oauth_return_stay")}
          </Button>
        </div>
      </div>
    </div>
  );
}
