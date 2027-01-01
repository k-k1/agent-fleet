import { useRef } from "react";
import { useT, type MsgKey } from "../../../lib/i18n/index.ts";
import { AccessNotice } from "../agents/AccessNotice.tsx";
import { itemText } from "../items/title.ts";
import type { ItemText } from "../items/types.ts";
import { useSettingsTarget } from "../parts/useSettingsTarget.ts";
import { useSettingsUI } from "../store.ts";
import type { ConnectAccess } from "./connectAccess.ts";
import { isConnectPage } from "./connectPages.ts";
import { connectState, isListed, listPhase } from "./connectState.ts";
import { connectUses } from "./connectUses.ts";

export interface ConnectRailGroup {
  key: string;
  label: string;
  items: [string, ItemText][];
}

/** AddConnectionPage offers the services that are known to be not connected, in the groups of the rail
 *  (ADR 0162 decision 8). It also names those the rail lists: a link from before the services had pages of
 *  their own ends here, and cannot say whether the one it meant is connected. */
export function AddConnectionPage({ access, groups }: { access: ConnectAccess; groups: ConnectRailGroup[] }) {
  const tr = useT();
  const phase = listPhase(access);
  const rootRef = useRef<HTMLDivElement>(null);
  useSettingsTarget(rootRef, phase !== "checking");
  const open = (key: string) => useSettingsUI.getState().openSettings(key);
  return (
    <div className="conns agent-page" ref={rootRef}>
      <h3 className="agent-page-name">{tr("connpage.add")}</h3>
      <p className="field-help">{tr("connpage.add_intro")}</p>
      <AccessNotice access={access} phase={phase} stopped="connpage.add_ws_required" checking="conn.checking_note" />
      {groups.map((g) => {
        const services = g.items.map(([key, label]) => ({ key, name: itemText(tr, label), state: isConnectPage(key) ? connectState(key, access) : null }));
        const listed = services.filter((s) => s.state && isListed(s.state));
        // Whether the tenant has the app Teams needs is a read of its own: it is not offered before the answer.
        const addable = services.filter((s) => !s.state || (s.state.is === "none" && !(s.key === "teams" && access.appsPending)));
        if (listed.length + addable.length === 0) return null;
        return (
          <section key={g.key} className="ds-group" data-settings-target={g.key}>
            <h4 className="ds-title">{tr(g.label as MsgKey)}</h4>
            {addable.length > 0 && (
              <div className="p-opts conn-add">
                {addable.map((s) => (
                  <button key={s.key} type="button" className="p-opt" data-add={s.key} onClick={() => open(s.key)}>
                    <span className="p-opt-t">{s.name}</span>
                    {isConnectPage(s.key) && <span className="p-opt-s">{connectUses(tr, s.key).join(" · ")}</span>}
                  </button>
                ))}
              </div>
            )}
            {listed.length > 0 && (
              <p className="conn-add-listed">
                {tr("connpage.add_listed")}{" "}
                {listed.map((s, i) => (
                  <span key={s.key}>
                    {i > 0 && " · "}
                    <button type="button" className="linklike" data-listed={s.key} onClick={() => open(s.key)}>
                      {s.name}
                    </button>
                  </span>
                ))}
              </p>
            )}
          </section>
        );
      })}
    </div>
  );
}
