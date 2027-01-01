import type { ReactNode } from "react";
import { useT, type MsgKey } from "../../../lib/i18n/index.ts";
import { AccessNotice } from "../agents/AccessNotice.tsx";
import { CONNECT_SECTIONS } from "../items/connections.ts";
import { itemText } from "../items/title.ts";
import { ConnectStateLabel } from "./ConnectStateLabel.tsx";
import type { ConnectAccess } from "./connectAccess.ts";
import type { ConnectId } from "./connectPages.ts";
import { connectState } from "./connectState.ts";
import { connectUses } from "./connectUses.ts";

const ABOUT: Partial<Record<ConnectId, MsgKey>> = {
  forges: "git.forge_desc",
  svn: "git.svn_hint",
  gitidentity: "git.global_identity_help",
  slack: "chat.intro",
  discord: "chat.intro",
  teams: "teams.hint",
  jira: "tracker.intro",
};

/** What every service's page has around its own parts, in the order of ADR 0162 decision 8: the name and the
 *  state, then account, ways to connect and settings (`children`), then what uses the connection. */
export function ConnectFrame({ id, access, children }: { id: ConnectId; access: ConnectAccess; children?: ReactNode }) {
  const tr = useT();
  const about = ABOUT[id];
  const state = connectState(id, access);
  return (
    <div className="conns agent-page" data-connect-page={id}>
      <h3 className="agent-page-name conn-page-name">
        <span>{itemText(tr, CONNECT_SECTIONS.find((s) => s.key === id)!.label)}</span>
        <ConnectStateLabel state={state} />
      </h3>
      {about && <p className="field-help">{tr(about)}</p>}
      <AccessNotice access={access} phase={state.is === "unknown" ? state.why : "ok"} stopped="provpage.ws_required" checking="conn.checking_note" />
      {children}
      <ConnectSection title="connpage.uses">
        <ul className="conn-uses">
          {connectUses(tr, id).map((use) => (
            <li key={use}>{use}</li>
          ))}
        </ul>
      </ConnectSection>
    </div>
  );
}

/** One part of a service's page under its heading. */
export function ConnectSection({ title, children }: { title: MsgKey; children: ReactNode }) {
  const tr = useT();
  return (
    <section className="ds-group">
      <h4 className="ds-title">{tr(title)}</h4>
      {children}
    </section>
  );
}

/** The bordered box the parts of a page stand in. */
export function ConnectBox({ children }: { children: ReactNode }) {
  return <div className="p-card conn-box">{children}</div>;
}
