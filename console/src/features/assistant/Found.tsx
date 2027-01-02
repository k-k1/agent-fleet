// The sources' part of the Assistant's screen (ADR 0159 decision 7). Everything of a record is data
// of a source and everything of a suggestion a model's: drawn as text. A suggestion's only action is
// the launch dialog; a record has none.
import { useContext } from "react";
import { Button } from "../../ui/Button.tsx";
import { tCount, tMaybe, useT } from "../../lib/i18n/index.ts";
import { usePopoutMode } from "../../lib/popoutMode.ts";
import type { DraftRef, Found, FoundRecord, MainView, SourceProblem, Suggestion } from "./api.ts";
import { oneLine, hiddenAs, inMessage, linkHost } from "./found.ts";
import type { SourceItems } from "./found.ts";
import { Hide } from "./hide.ts";
import { threadFor, ThreadState } from "./Start.tsx";

export interface FoundActions {
  view: MainView;
  opens(session: string): boolean;
  draft(ref: DraftRef): void;
}

export function SourceLink({ link }: { link?: string }) {
  const tr = useT();
  const host = linkHost(link);
  if (!host) return null;
  return (
    <a className="asstmain-link" href={link} target="_blank" rel="noopener noreferrer">
      {tr("asst.main.found.link", { host })}
    </a>
  );
}

/** What was kept of a record, in its readable fields, and the tool that was read. The record as the
 *  server sent it is never drawn; one with nothing readable has no details. */
export function Details({ plain, tool }: { plain?: FoundRecord["plain"]; tool?: string }) {
  const tr = useT();
  if (!plain?.title && !plain?.text) return null;
  return (
    <details className="asstmain-details">
      <summary>{tr("asst.main.found.details")}</summary>
      {plain.title && <div className="asstmain-title">{plain.title}</div>}
      {plain.who && <p className="asstmain-faint">{plain.who}</p>}
      {plain.when && <p className="asstmain-faint">{plain.when}</p>}
      {plain.text && <blockquote className="asstmain-quote">{plain.text}</blockquote>}
      {tool && <p className="asstmain-faint">{tool}</p>}
    </details>
  );
}

const origin = (r: { server: string; tool: string }) => [r.server, r.tool].filter(Boolean).join(" · ");

/** "Later" and "Not needed" on a record, or the way back for a hidden one. */
function HideRecord({ r, name, view }: { r: FoundRecord; name: string; view: MainView }) {
  const tr = useT();
  const { busy, hide } = useContext(Hide);
  if (!view.hidden || view.workspace !== "read") return null;
  const hidden = hiddenAs(r, view);
  if (hidden) {
    return (
      <div className="asstmain-foot">
        <span className="asstmain-faint">{tr(hidden.until ? "asst.main.hide.is_day" : r.byResult ? "asst.main.found.is_result" : "asst.main.found.is_change")}</span>
        <Button small aria-disabled={busy || undefined} aria-label={`${tr("asst.main.hide.undo")}: ${name}`} onClick={() => void hide(r, "")}>
          {tr("asst.main.hide.undo")}
        </Button>
      </div>
    );
  }
  return (
    <>
      <Button small variant="ghost" aria-disabled={busy || undefined} title={tr("asst.main.hide.day_hint")} aria-label={`${tr("asst.main.hide.day")}: ${name}`} onClick={() => void hide(r, "day")}>
        {tr("asst.main.hide.day")}
      </Button>
      <Button small variant="ghost" aria-disabled={busy || undefined} title={tr(r.byResult ? "asst.main.found.by_result" : "asst.main.found.change_hint")} aria-label={`${tr("asst.main.hide.change")}: ${name}`} onClick={() => void hide(r, "change")}>
        {tr("asst.main.hide.change")}
      </Button>
    </>
  );
}

function SuggestionCard({ s, message, view, opens, draft }: FoundActions & { s: Suggestion; message: string }) {
  const tr = useT();
  // A popped-out tab has no place to start a session from.
  const alone = usePopoutMode() === "popout";
  const thread = threadFor(s, view);
  return (
    <div className="asstmain-card">
      <div className="asstmain-title">{s.title}</div>
      <p className="asstmain-faint">{tr("asst.main.found.suggestion", { from: s.server })}</p>
      {s.opinion && <p>{s.opinion}</p>}
      {s.result && <p className="asstmain-faint">{tr("asst.main.said.result", { result: s.result })}</p>}
      <SourceLink link={s.link} />
      <Details plain={s.plain} tool={s.tool} />
      {s.byResult && <p className="asstmain-faint">{tr("asst.main.found.by_result")}</p>}
      {thread && <ThreadState t={thread} opens={opens} />}
      <div className="asstmain-actions">
        {!thread && !!s.prompt && (alone ? (
          <span className="asstmain-faint">{tr("asst.main.needs_full")}</span>
        ) : (
          <Button small icon="play" variant="primary" disabled={view.workspace !== "read"} aria-label={`${tr("asst.main.found.open")}: ${s.title}`} onClick={() => draft({ message, key: s.key })}>
            {tr("asst.main.found.open")}
          </Button>
        ))}
        <HideRecord r={s} name={s.title} view={view} />
      </div>
    </div>
  );
}

/** A record of its own: a model's line about it, else the Agent's readable form. */
function Record({ r, view }: { r: FoundRecord; view: MainView }) {
  const tr = useT();
  const from = r.server;
  const p = r.plain;
  const by = [p?.who, p?.when].filter(Boolean).join(" · ");
  return (
    <div className="asstmain-card">
      <p className="asstmain-faint">
        {tr("asst.main.found.record", { from })}
        {r.you && <span className="asstmain-you">{tr("asst.main.found.you")}</span>}
      </p>
      {r.line ? (
        <p>{r.line}</p>
      ) : (
        <>
          {p?.title && <div className="asstmain-title">{p.title}</div>}
          {by && <p className="asstmain-faint">{by}</p>}
          {p?.text && <p className="asstmain-snippet">{p.text}</p>}
        </>
      )}
      <SourceLink link={r.link} />
      {r.byResult && <p className="asstmain-faint">{tr("asst.main.found.by_result")}</p>}
      <Details plain={r.plain} tool={r.tool} />
      <div className="asstmain-actions">
        <HideRecord r={r} name={oneLine(r) || from} view={view} />
      </div>
    </div>
  );
}

/** The records without a card, folded into one line. */
function Others({ records, view }: { records: FoundRecord[]; view: MainView }) {
  const tr = useT();
  if (!records.length) return null;
  return (
    <details className="asstmain-others">
      <summary>{tCount("asst.main.found.others", records.length)}</summary>
      <ul>
        {records.map((r) => {
          const line = oneLine(r);
          return (
            <li key={r.key + r.version}>
              <details>
                <summary>
                  {line}
                  {r.you && <span className="asstmain-you">{tr("asst.main.found.you")}</span>}
                </summary>
                <p className="asstmain-faint">{tr("asst.main.found.record", { from: r.server })}</p>
                <SourceLink link={r.link} />
                <Details plain={r.plain} tool={r.tool} />
                <div className="asstmain-actions">
                  <HideRecord r={r} name={line} view={view} />
                </div>
              </details>
            </li>
          );
        })}
      </ul>
    </details>
  );
}

function Problems({ problems }: { problems: SourceProblem[] }) {
  const tr = useT();
  if (!problems.length) return null;
  return (
    <ul className="asstmain-problems">
      {problems.map((p, i) => {
        const why = tMaybe(`asst.main.found.reason.${p.reason}`) ?? tMaybe(`asst.main.found.status.${p.status}`) ?? p.status;
        return <li key={i}>{tr("asst.main.found.problem", { from: origin(p) || tr("asst.main.found.sources"), why })}</li>;
      })}
    </ul>
  );
}

export function FoundPart({ f, message, onTodo, ...a }: FoundActions & { f: Found; message: string; onTodo(): void }) {
  const tr = useT();
  const { proposals, listed, others, more, lapsed } = inMessage(f, a.view);
  return (
    <div className="asstmain-found">
      {f.state !== "done" && (
        <p className="asstmain-faint" role="status">
          {tr(f.state === "writing" ? "asst.main.found.writing" : "asst.main.found.failed")}
        </p>
      )}
      <Problems problems={f.problems ?? []} />
      {proposals.map((s) => (
        <SuggestionCard key={s.key + s.version} s={s} message={message} {...a} />
      ))}
      {listed.map((r) => (
        <Record key={r.key + r.version} r={r} view={a.view} />
      ))}
      <Others records={others} view={a.view} />
      {lapsed > 0 && <p className="asstmain-faint">{tCount("asst.main.found.lapsed", lapsed)}</p>}
      {more > 0 && (
        <button type="button" className="linklike asstmain-found-more" onClick={onTodo}>
          {tCount("asst.main.found.more", more)}
        </button>
      )}
    </div>
  );
}

/** The sources' section of "To do". */
export function FoundTodo({ items, ...a }: FoundActions & { items: SourceItems }) {
  const tr = useT();
  // The folded records are not counted: their row has its own number.
  const n = items.proposals.length + items.records.length;
  // With no card there is no number: a 0 above the folded row reads as nothing there.
  if (!n && !items.others.length && !items.problems.length) return null;
  return (
    <section>
      <h3 className="asstmain-head">
        {tr("asst.main.found.head")} {n > 0 && <span className="asstmain-count">{n}</span>}
      </h3>
      <Problems problems={items.problems} />
      {items.proposals.map(({ message, s }) => (
        <SuggestionCard key={s.key + s.version} s={s} message={message} {...a} />
      ))}
      {items.records.map((r) => (
        <Record key={r.key + r.version} r={r} view={a.view} />
      ))}
      <Others records={items.others} view={a.view} />
    </section>
  );
}

/** A hidden record in the list of what is hidden. */
export function HiddenRecord({ r, view }: { r: FoundRecord; view: MainView }) {
  return (
    <>
      <div className="asstmain-title">{"title" in r ? String((r as Suggestion).title) : oneLine(r)}</div>
      <HideRecord r={r} name={r.server} view={view} />
    </>
  );
}
