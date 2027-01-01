// "Start" on a proposal (ADR 0159 decision 2): the whole first prompt and every setting the session
// would have, and one press that sends exactly that. Nothing here is folded away while the button is
// there. What cannot be told leaves only "Edit", which opens the launch dialog.
import { useId } from "react";
import type { ReactNode } from "react";
import { create } from "zustand";
import { Icon } from "../../ui/Icon.tsx";
import { Button } from "../../ui/Button.tsx";
import { tCount, tMaybe, useT } from "../../lib/i18n/index.ts";
import { kindLabel } from "../../lib/sessionkind.ts";
import { fmtDateTime } from "../../lib/intl.ts";
import { getFoldScopeRev } from "../../lib/foldStore.ts";
import { usePopoutMode } from "../../lib/popoutMode.ts";
import { useLaunchSeed, useLaunchTarget, useReposStore } from "../repos/store.ts";
import { useSessionUI } from "../sessions/ui.ts";
import { openSessionByName } from "../sessions/open.ts";
import { workItemPageURL } from "../workitems/pageUrl.ts";
import { errText, isTransientErr } from "../../core/api/client.ts";
import { WRITE_REFUSED_CODE } from "../../core/auth/writeRefused.ts";
import { assistantStart } from "./api.ts";
import type { Fact, MainView, Message, ShownOffer, Thread } from "./api.ts";
import { factWhy } from "./facts.ts";

/** The first prompt for work on a pull request, "" when its page cannot be built from its parts. Its
 *  title is other people's text and stays out. */
export function startPrompt(f: Fact, tr: ReturnType<typeof useT>): string {
  const url = f.provider && f.item ? workItemPageURL(f.provider, f.item, f.url ?? "") : "";
  return url && tr("asst.main.start.prompt", { url, why: factWhy(f) });
}

export const offerFor = (f: Fact, view: MainView): ShownOffer | undefined =>
  view.offers?.find((o) => o.offer.key === f.key && o.offer.version === f.version);

export const threadFor = (f: Pick<Fact, "key" | "version">, view: MainView): Thread | undefined =>
  view.threads?.find((t) => t.key === f.key && t.version === f.version);

/** What this page knows of a press before the Agent's record tells. Shared by all places that show the
 *  same fact, and kept while none does: "Edit" would start the work a second time beside it. */
type Pressed = { busy?: boolean; session?: string; failed?: string; unsure?: boolean; sent?: boolean };
export const usePressed = create<Record<string, Pressed>>(() => ({}));

// The start is still going on, or how it went was lost: a refusal of the Agent, but no "no".
const UNSURE = ["assistant_start_in_progress", "assistant_start_unknown"];

/** The connection without the fingerprint of its login. */
const connectionName = (route: string, connection = "") => connection.split(route === "bedrock" ? "#" : "@")[0];

/** `advice` is what a model adds to the first prompt. It is shown with it, and named as such to the
 *  agent that reads it. */
export function Start({ f, advice, shown, thread, opens, reload }: { f: Fact; advice?: string; shown?: ShownOffer; thread?: Thread; opens(session: string): boolean; reload(): Promise<boolean> }) {
  const tr = useT();
  const id = useId();
  const repos = useReposStore((s) => s.repos);
  const alone = usePopoutMode() === "popout";
  const at = [getFoldScopeRev(), f.key, f.version].join("\n");
  const { busy, session, failed, unsure, sent } = usePressed((s) => s[at]) ?? {};
  const put = (p: Pressed) => usePressed.setState({ [at]: p });
  if (thread) return <ThreadState t={thread} opens={opens} />;
  // Started, but the view could not be read again.
  if (session) return <ThreadState t={{ id: "", key: f.key, version: f.version, item: f.item ?? "", state: "running", session }} opens={opens} />;
  const fixed = startPrompt(f, tr);
  const prompt = fixed && advice ? `${fixed}\n\n${tr("asst.main.start.advice", { advice })}` : fixed;
  const check = async () => {
    put({ failed, unsure, busy: true });
    // Without a thread the press can still be under way. "Start" is safe then, because an occurrence
    // starts once, and "Edit" is not: its launch is another one.
    put((await reload()) ? { sent: true } : { failed, unsure });
  };
  if (unsure) {
    return (
      <div className="asstmain-start">
        <Failed text={failed!} />
        <div className="asstmain-actions">
          <Button small icon="refresh" disabled={busy} aria-label={`${tr("asst.main.start.check")}: ${f.item}`} onClick={() => void check()}>
            {tr("asst.main.start.check")}
          </Button>
        </div>
      </div>
    );
  }
  if (!shown || !prompt) return failed ? <Failed text={failed} /> : null;
  const { offer, audience } = shown;
  const { launch } = offer;
  const whole = offer.whole && audience !== null;
  const repo = repos.find((r) => r.path === launch.dir);

  const canEdit = !!repo && !alone && !sent;

  const start = async () => {
    if (usePressed.getState()[at]?.busy) return; // a second press can come before the button is drawn as busy
    put({ busy: true, sent });
    const r = await assistantStart(shown, prompt).catch(() => null);
    let next: Pressed = {};
    if (!r || "error" in r || !r.session) {
      // Without an answer of the Agent's own the session can have been started.
      const e = r && "error" in r && !isTransientErr(r) ? r.error : undefined;
      next = {
        failed: !e ? tr("asst.main.start.no_answer") : e.code === WRITE_REFUSED_CODE ? errText(e) : (tMaybe(`err.${e.code}`) ?? tr("asst.main.start.failed", { why: e.message || e.code || "" })),
        unsure: !e || UNSURE.includes(e.code ?? ""),
        sent,
      };
    } else next = { session: r.session };
    put({ ...next, busy: true });
    await reload();
    put(next);
  };
  const edit = () => {
    useLaunchSeed.getState().set(prompt, f.item ?? "");
    useLaunchTarget.getState().open(repo!, "", true, launch.kind);
  };
  const rows: [string, string][] = [
    [tr("asst.main.start.copy"), [[offer.folder, launch.subdir].filter(Boolean).join("/"), offer.branch && `(${offer.branch})`].filter(Boolean).join(" ") + (offer.beside ? " · " + tCount("asst.main.start.beside", offer.beside) : "")],
    [
      tr("asst.main.start.agent"),
      [kindLabel(launch.kind), launch.model || tr("asst.main.start.model_default"), launch.effort && tr("launch.sum.effort", { v: launch.effort })].filter(Boolean).join(" · "),
    ],
    [tr("asst.main.start.route"), launch.route ? [tMaybe(`cred.route.${launch.route}`) ?? launch.route, connectionName(launch.route, launch.connection)].filter(Boolean).join(" · ") : tr("asst.main.start.not_known")],
    [tr("launch.field.driver"), [tr(launch.driver === "managed" ? "launch.sum.driver_managed" : "launch.sum.driver_terminal"), tr("launch.sum.start_normal")].join(" · ")],
    [tr("launch.field.permissions"), tr(launch.asks ? "launch.sum.permissions_on" : "launch.sum.permissions_skip")],
    [tr("launch.field.budget"), launch.spendCapUsd ? `$${launch.spendCapUsd.toFixed(2)}` : tr("launch.sum.budget_none")],
    [
      tr("asst.main.start.audience"),
      audience === null ? tr("asst.main.start.not_known") : audience.length ? audience.join(tr("asst.main.join")) : tr("asst.main.start.audience_none"),
    ],
  ];
  return (
    <section className="asstmain-start" aria-labelledby={id}>
      <h4 id={id}>{tr("asst.main.start.head")}</h4>
      <p className="asstmain-prompt">{prompt}</p>
      <dl>
        {rows.map(([k, v]) => (
          <div key={k}>
            <dt>{k}</dt>
            <dd>{v}</dd>
          </div>
        ))}
      </dl>
      {!whole && <p className="asstmain-faint">{tr(canEdit ? "asst.main.start.only_edit" : "asst.main.start.cannot")}</p>}
      {failed && <Failed text={failed} />}
      <div className="asstmain-actions">
        {whole && (
          <Button small variant="primary" icon="play" disabled={busy} aria-label={`${tr("asst.main.start.do")}: ${f.item}`} onClick={() => void start()}>
            {tr(busy ? "asst.main.start.busy" : "asst.main.start.do")}
          </Button>
        )}
        {canEdit && (
          <Button small icon="edit" disabled={busy} aria-label={`${tr("asst.main.start.edit")}: ${f.item}`} onClick={edit}>
            {tr("asst.main.start.edit")}
          </Button>
        )}
      </div>
    </section>
  );
}

const Failed = ({ text }: { text: string }) => (
  <p className="asstmain-warn" role="alert">
    {text}
  </p>
);

/** What became of the start, in the place of the button. */
export function ThreadState({ t, opens }: { t: Thread; opens(session: string): boolean }) {
  const tr = useT();
  const state = t.gone ? "gone" : t.archived ? "archived" : t.state;
  return (
    <div className="asstmain-start">
      <p className="asstmain-faint">{tMaybe(`asst.main.thread.${state}`) ?? state}</p>
      <OpenThread session={t.gone ? "" : t.session} archived={t.archived} opens={opens} name={t.item} tr={tr} />
    </div>
  );
}

function OpenThread({ session, archived, opens, name, tr }: { session?: string; archived?: boolean; opens(session: string): boolean; name: string; tr: ReturnType<typeof useT> }) {
  const alone = usePopoutMode() === "popout";
  if (session && archived && !alone) {
    return (
      <div className="asstmain-actions">
        <Button small icon="archive" aria-label={`${tr("asst.main.thread.restore")}: ${name}`} onClick={() => useSessionUI.getState().openArchived(undefined, session)}>
          {tr("asst.main.thread.restore")}
        </Button>
      </div>
    );
  }
  if (!session || !opens(session)) return null;
  return (
    <div className="asstmain-actions">
      <Button small icon="comment-discussion" aria-label={`${tr("asst.main.do.open_session")}: ${name}`} onClick={() => openSessionByName(session)}>
        {tr("asst.main.do.open_session")}
      </Button>
    </div>
  );
}

/** A line about a thread: it started, waits for the member, or its first turn ended. */
export function ThreadMessage({ m, view, opens, children }: { m: Message; view: MainView; opens(session: string): boolean; children?: ReactNode }) {
  const tr = useT();
  const l = m.thread!;
  const now = view.threads?.find((t) => t.id === l.id);
  const what =
    l.event === "waits"
      ? tr("asst.main.thread.line_waits", { why: tMaybe(`asst.main.why.session.${l.reason}`) ?? l.reason ?? "" })
      : l.event === "ended"
        ? (tMaybe(`asst.main.thread.outcome.${l.outcome || "none"}`) ?? tr("asst.main.thread.failed", { why: l.outcome! }))
        : tr("asst.main.thread.line_started");
  return (
    <article className="asstmain-msg">
      <time className="asstmain-time" dateTime={m.at}>
        {fmtDateTime(m.at)}
      </time>
      <div className="asstmain-card">
        <div className="asstmain-fact">
          <Icon name={l.event === "waits" ? "bell" : l.event === "ended" ? "check" : "play"} />
          <div>
            <div className="asstmain-title">{[l.item, l.display !== l.item && l.display].filter(Boolean).join(" · ")}</div>
            <div className="asstmain-why">{what}</div>
          </div>
        </div>
        {children}
        {now?.gone ? (
          <p className="asstmain-faint">{tr("asst.main.thread.gone")}</p>
        ) : (
          <OpenThread session={now?.session ?? l.session} archived={now?.archived} opens={opens} name={l.item} tr={tr} />
        )}
      </div>
    </article>
  );
}
