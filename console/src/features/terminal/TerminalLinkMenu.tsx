import { useEffect, useLayoutEffect, useRef, useState } from "react";
import type { RefObject } from "react";
import { createPortal } from "react-dom";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { useT } from "../../lib/i18n/index.ts";
import { placeFixed } from "../../lib/placeFixed.ts";
import { useDismiss } from "../../lib/useDismiss.ts";
import { useMenuRoving } from "../../lib/useMenuRoving.ts";
import { TERMINAL_LINK_MENU_EVENT, type TerminalLinkMenuRequest } from "../../terminal/linkMenu.ts";
import { Icon } from "../../ui/Icon.tsx";
import { toast } from "../../ui/toast.ts";
import { loopbackTarget } from "../browser/target.ts";
import { openPort, usePortState } from "../preview/PortOpen.tsx";

export function TerminalLinkMenuHost({ terminalRef }: { terminalRef: RefObject<HTMLElement | null> }) {
  const [menu, setMenu] = useState<TerminalLinkMenuRequest | null>(null);
  useEffect(() => {
    const terminal = terminalRef.current;
    const open = (e: Event) => setMenu((e as CustomEvent<TerminalLinkMenuRequest>).detail);
    terminal?.addEventListener(TERMINAL_LINK_MENU_EVENT, open);
    return () => terminal?.removeEventListener(TERMINAL_LINK_MENU_EVENT, open);
  }, [terminalRef]);
  return menu && <TerminalLinkMenu menu={menu} onClose={() => setMenu(null)} />;
}

function TerminalLinkMenu({ menu, onClose }: { menu: TerminalLinkMenuRequest; onClose: () => void }) {
  const tr = useT();
  const ref = useRef<HTMLUListElement>(null);
  const { url, paste } = menu;
  const local = url ? loopbackTarget(url) : null;
  const running = useWorkspaceStore((s) => s.state === "running");
  const { targets } = usePortState(local?.port ?? 0, running && !!local);
  useDismiss(ref, true, onClose);
  useMenuRoving(ref, true);
  useLayoutEffect(() => {
    if (ref.current) placeFixed(ref.current, menu.x, menu.y);
  });
  useEffect(() => {
    window.addEventListener("blur", onClose);
    return () => window.removeEventListener("blur", onClose);
  }, [onClose]);

  const clipboardFailed = () => toast(tr("term.copy_failed"), { kind: "error", key: "term-clipboard" });
  const copy = () => {
    onClose();
    if (!navigator.clipboard?.writeText) return clipboardFailed();
    void navigator.clipboard.writeText(url!).then(
      () => toast(tr("term.copied"), { kind: "success", key: "term-clipboard", duration: 1500 }),
      clipboardFailed,
    );
  };
  const openBrowser = () => {
    onClose();
    if (local) openPort(targets.state.subdomain === "" ? "subdomain" : "light", local.port, local.path);
    else window.open(url, "_blank", "noopener");
  };

  return createPortal(
    <ul className="ui-menu" role="menu" ref={ref}>
      {paste && (
        <li>
          <button type="button" className="ui-menu-item" role="menuitem" onClick={() => {
            onClose();
            paste(); // synchronous: iOS reads the clipboard only inside the tap
          }}>
            <Icon name="clippy" /> {tr("term.paste")}
          </button>
        </li>
      )}
      {url && (
        <>
        <li>
          <button type="button" className="ui-menu-item" role="menuitem" onClick={copy}>
            <Icon name="copy" /> {tr("term.link.copy")}
          </button>
        </li>
        <li>
          <button
            type="button"
            className="ui-menu-item"
            role="menuitem"
            disabled={!!local && !!targets.state.light}
            title={local && targets.state.light ? tr(`portopen.unavailable.${targets.state.light}`) : undefined}
            onClick={openBrowser}
          >
            <Icon name="link-external" /> {tr("term.link.open_browser")}
          </button>
        </li>
        {local && targets.state.pane === "" && (
          <li>
            <button type="button" className="ui-menu-item" role="menuitem" onClick={() => {
              onClose();
              openPort("pane", local.port, local.path, true);
            }}>
              <Icon name="browser" /> {tr("term.link.open_pane")}
            </button>
          </li>
        )}
        </>
      )}
    </ul>,
    document.body,
  );
}
