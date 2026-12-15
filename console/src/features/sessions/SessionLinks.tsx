// SessionLinks — a session row's second line (#1062): the pull request of the branch the
// session works on, the work items it is linked to (#3134), and the ports its processes listen
// on. An item opens the work item panel, the same one a ticket link in the mirror opens. A port opens in the workspace's
// default target (subdomain, else browser pane, else lightweight preview — see features/preview).
//
// A line of its own rather than chips beside the title: the rail is narrow and the title is
// already the part that gets cut. A row with neither draws nothing and stays one line, so the
// height is only paid where there is something row-specific to say.
import { useState } from "react";
import { Icon } from "../../ui/Icon.tsx";
import { useT } from "../../lib/i18n/index.ts";
import { PortOpen } from "../preview/PortOpen.tsx";
import { openWorkItemRef } from "../workitems/openUrl.ts";
import { forgeItemPageURL, isForgeProvider } from "../workitems/pageUrl.ts";
import {
  CHECK_ICON,
  LINK_ROLE_ICON,
  PR_FLAG_ICON,
  PR_ICON,
  forgePRURL,
  knownRole,
  linkDone,
  linkPRState,
  prChecks,
  prFlags,
  prItemOf,
  prStateKey,
  rowPorts,
  rowPRURL,
  rowWorkLinks,
  workLinkLabel,
} from "./sessionLinks.ts";
import type { Session, SessionWorkLink } from "../../types/session.ts";

/** Ports drawn before the rest fold behind "+N": one line at the rail's narrowest. */
const PORTS_SHOWN = 3;
/** Linked items drawn before the rest fold behind "+N", for the same reason. */
const LINKS_SHOWN = 2;

/** Whether a row has a link line to draw. */
export function hasSessionLinks(s: Session, running: boolean): boolean {
  return (
    Boolean(s.pr && rowPRURL(s.pr)) ||
    rowWorkLinks(s).length > 0 ||
    (running && Boolean(s.alive) && rowPorts(s.ports).length > 0)
  );
}

/** onTidy, when set, draws the "merged" chip that offers to archive a session whose PRs all
 *  landed (#3131); the row decides when, and confirms before it archives. */
export function SessionLinks({ s, running, onTidy }: { s: Session; running: boolean; onTidy?: () => void }) {
  const tr = useT();
  const [allPorts, setAllPorts] = useState(false);
  const [allLinks, setAllLinks] = useState(false);
  const links = rowWorkLinks(s);
  const pr = s.pr;
  // The chip opens the in-app modal, which keeps its own link to the provider's page.
  const prRef = pr && !pr.provider ? prItemOf(pr.url) : null;
  // A forge's PR has no in-app view yet (its work items are not served), so its chip is a plain
  // link to the forge's own page.
  const prHref = pr && pr.provider ? forgePRURL(pr.url, pr.provider) : null;
  // A port is only worth offering while the Workspace runs: the pane cannot reach it otherwise.
  const ports = running && s.alive ? rowPorts(s.ports) : [];
  if (!(pr && (prRef || prHref)) && links.length === 0 && ports.length === 0) return null;

  return (
    <div className="sess-links" aria-label={tr("srow.links")}>
      {pr && (prRef || prHref) && (() => {
        const key = prStateKey(pr);
        const ci = prChecks(pr);
        const flags = prFlags(pr);
        const title = tr(prRef ? "srow.pr_title" : pr.provider === "gitlab" ? "srow.pr_title_gitlab" : "srow.pr_title_gitea", {
          n: pr.number,
          state: tr(`srow.pr_state.${key}`),
          checks: (ci ? tr(`srow.pr_checks.${ci}`) : "") + flags.map((f) => tr(`srow.pr_flag.${f}`)).join(""),
        });
        const body = (
          <>
            {/* GitLab numbers merge requests as !N, apart from its issues' #N. */}
            <Icon name={PR_ICON[key]} />
            {pr.provider === "gitlab" ? "!" : "#"}
            {pr.number}
            {ci && <Icon name={CHECK_ICON[ci]} className={"sess-pr-ci ci-" + ci} />}
            {flags.map((f) => (
              <Icon key={f} name={PR_FLAG_ICON[f]} className={"sess-pr-flag flag-" + f} />
            ))}
          </>
        );
        return prRef ? (
          <button type="button" className={"sess-pr pr-" + key} onClick={() => openWorkItemRef(prRef)} title={title}>
            {body}
          </button>
        ) : (
          <a className={"sess-pr pr-" + key} href={prHref!} target="_blank" rel="noreferrer noopener" title={title}>
            {body}
          </a>
        );
      })()}
      {links.length > 0 && (
        <span className="sess-items">
          {(allLinks ? links : links.slice(0, LINKS_SHOWN)).map((l) => (
            <WorkLinkChip key={`${l.provider}:${l.key}`} link={l} />
          ))}
          {!allLinks && links.length > LINKS_SHOWN && (
            <button
              type="button"
              className="sess-port sess-port-more"
              title={tr("srow.links_more", { n: links.length - LINKS_SHOWN })}
              onClick={() => setAllLinks(true)}
            >
              +{links.length - LINKS_SHOWN}
            </button>
          )}
        </span>
      )}
      {onTidy && (
        <button type="button" className="sess-tidy" title={tr("srow.prs_merged_hint")} onClick={onTidy}>
          <Icon name="git-merge" />
          {tr("srow.prs_merged")}
          <Icon name="archive" />
        </button>
      )}
      {ports.length > 0 && (
        <span className="sess-ports">
          <Icon name="globe" />
          {(allPorts ? ports : ports.slice(0, PORTS_SHOWN)).map((port) => (
            <PortOpen key={port} port={port} running={running} variant="chip" />
          ))}
          {!allPorts && ports.length > PORTS_SHOWN && (
            <button
              type="button"
              className="sess-port sess-port-more"
              title={tr("srow.ports_more", { n: ports.length - PORTS_SHOWN })}
              onClick={() => setAllPorts(true)}
            >
              +{ports.length - PORTS_SHOWN}
            </button>
          )}
        </span>
      )}
    </div>
  );
}

/** One linked item. The row of the inbox cache is looked up at click time, as the mirror's ticket
 * links do: an item that is not cached opens as a reference stand-in. A forge item is never cached
 * and the Console cannot construct its page (the forge's base URL is the connection's), so the
 * stand-in carries the page the Agent recorded, once it is shown to be that item's. */
function WorkLinkChip({ link }: { link: SessionWorkLink }) {
  const tr = useT();
  const page = isForgeProvider(link.provider) ? forgeItemPageURL(link.provider, link.key, link.url || "") : "";
  const open = () => openWorkItemRef({ provider: link.provider, key: link.key }, page);
  const role = knownRole(link.role);
  // A finished pull request draws its state, not the role it was worked in: the role is over.
  const prState = linkPRState(link);
  const done = linkDone(link);
  const roleText = role ? tr(`srow.link_role.${role}`) : "";
  return (
    <button
      type="button"
      className={"sess-item" + (role ? " role-" + role : "") + (done ? " sess-item--done" : "")}
      title={tr("srow.link_title", {
        key: link.key,
        role: prState ? [roleText, tr(`srow.pr_state.${prState}`)].filter(Boolean).join(" · ") : roleText,
        title: link.title ? ` — ${link.title}` : "",
      })}
      onClick={open}
    >
      <Icon name={done && prState ? PR_ICON[prState] : role ? LINK_ROLE_ICON[role] : "link"} />
      {workLinkLabel(link)}
    </button>
  );
}
