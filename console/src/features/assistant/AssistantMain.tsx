// The Assistant's main conversation (ADR 0159 decision 2): what it said, and "To do" with everything
// that waits. The Agent keeps the messages as facts; the wording is made here (facts.ts).
//
// Opening the view collects the facts again. It never starts the workspace: while that is stopped,
// only what the Control Plane holds is shown, and the view says so.
import { useCallback, useEffect, useRef, useState } from "react";
import type { FormEvent, KeyboardEvent, ReactNode } from "react";
import { ViewHead } from "../../ui/ViewHead.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { Button, IconButton } from "../../ui/Button.tsx";
import { NO_AUTOFILL } from "../../ui/noAutofill.ts";
import { useToast } from "../../ui/ToastProvider.tsx";
import { tCount, useT } from "../../lib/i18n/index.ts";
import { fmtDateTime, relTime } from "../../lib/intl.ts";
import { useSettings } from "../../lib/settings.ts";
import { useDraft } from "../../lib/draft.ts";
import { getTenant } from "../../core/api/client.ts";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { useTenantStore } from "../../core/store/tenant.ts";
import { chatCreate } from "../chat/api.ts";
import { openChat } from "../chat/open.ts";
import { assistantMain, assistantRead } from "./api.ts";
import type { Fact, MainView, Message, Source } from "./api.ts";
import { factActions } from "./actions.ts";
import { factState, factTitle, factWhy, gapSources, gapWhy, groupFacts, KIND_ICONS, kindName, sourceName } from "./facts.ts";
import "./assistant.css";

// The guide assistant (workspace/agent/assistants.go: afAssistantID). Until the Assistant answers
// here itself (ADR 0159 step 3), what the member writes goes to a conversation with it.
const AF_ASSISTANT_ID = "af";

export function AssistantMain({ headerActions }: { headerActions?: ReactNode }) {
  const tr = useT();
  const wsState = useWorkspaceStore((s) => s.state);
  const tenant = useTenantStore((s) => s.tenant);
  const [view, setView] = useState<MainView | null>(null);
  const [failed, setFailed] = useState(false);
  const [loading, setLoading] = useState(false);
  const [tab, setTab] = useState<"talk" | "todo">("talk");
  // Where "new" began when this view opened. It stays put while the member reads.
  const [newFrom, setNewFrom] = useState<string | null>(null);
  const seq = useRef(0);
  const opened = useRef(false);

  const load = useCallback(async () => {
    const mine = ++seq.current;
    const asked = getTenant();
    setLoading(true);
    const r = await assistantMain().catch(() => null);
    if (mine !== seq.current || asked !== getTenant()) return;
    setLoading(false);
    if (!r || "error" in r || !Array.isArray(r.facts)) {
      setFailed(true); // what is on screen stays, with its time
      return;
    }
    setFailed(false);
    setView(r);
    if (!opened.current && r.messages?.length) {
      opened.current = true;
      setNewFrom(firstUnread(r.messages, r.readTo));
    }
  }, []);

  // Another tenant's conversation must not stay on screen while its own loads.
  useEffect(() => {
    setView(null);
    setNewFrom(null);
    opened.current = false;
  }, [tenant]);
  useEffect(() => {
    void load();
    const seen = () => {
      if (!document.hidden) void load();
    };
    document.addEventListener("visibilitychange", seen);
    return () => {
      seq.current++;
      document.removeEventListener("visibilitychange", seen);
    };
  }, [load, wsState, tenant]);

  // On every new view, not only on a new message: one that loaded in a hidden tab is read when the
  // tab is looked at, and that is a reload with the same messages.
  useEffect(() => {
    const last = view?.messages?.at(-1)?.id;
    if (tab === "talk" && last && last !== view?.readTo && !document.hidden) void assistantRead(last).catch(() => {});
  }, [tab, view]);

  const count = view?.facts.length ?? 0;
  return (
    <div className="asstmain">
      <ViewHead
        actions={
          <>
            <IconButton icon="refresh" label={tr("asst.main.reload")} spin={loading} disabled={loading} onClick={() => void load()} />
            {headerActions}
          </>
        }
      >
        <span className="view-title">
          <Icon name="sparkle" /> {tr("pane.kind.assistant")}
        </span>
        <span className="asstmain-tabs" role="tablist">
          {(["talk", "todo"] as const).map((id) => (
            <button key={id} type="button" role="tab" aria-selected={tab === id} className="asstmain-tab" onClick={() => setTab(id)}>
              {tr(id === "talk" ? "asst.main.tab_talk" : "asst.main.tab_todo")}
              {id === "todo" && view && <span className="asstmain-count">{count}</span>}
            </button>
          ))}
        </span>
      </ViewHead>
      {failed && (
        <p className="asstmain-note asstmain-note--warn" role="alert">
          {view ? tr("asst.main.reload_failed", { time: fmtDateTime(view.collectedAt) }) : tr("asst.main.load_failed")}
        </p>
      )}
      {view && view.workspace !== "read" && (
        <p className="asstmain-note" role="status">
          {tr(view.workspace === "stopped" ? "asst.main.stopped" : "asst.main.agent_failed")}
        </p>
      )}
      {!view && !failed && <p className="asstmain-note">{tr("common.loading")}</p>}
      {view && tab === "talk" && <Talk view={view} newFrom={newFrom} onTodo={() => setTab("todo")} />}
      {view && tab === "todo" && <Todo view={view} />}
      {tab === "talk" && <Ask running={wsState === "running"} />}
    </div>
  );
}

function firstUnread(messages: Message[], readTo?: string): string | null {
  const at = messages.findIndex((m) => m.id === readTo);
  return messages[at + 1]?.id ?? null;
}

function Talk({ view, newFrom, onTodo }: { view: MainView; newFrom: string | null; onTodo(): void }) {
  const tr = useT();
  const messages = view.messages ?? [];
  const body = useRef<HTMLDivElement>(null);
  const has = messages.length > 0;
  // At the first unread message, or at the end when there is none.
  useEffect(() => {
    const el = body.current;
    if (!el || !has) return;
    const mark = el.querySelector("[data-new]");
    if (mark) mark.scrollIntoView({ block: "start" });
    else el.scrollTop = el.scrollHeight;
  }, [has, newFrom]);
  return (
    <div className="asstmain-body" ref={body} role="tabpanel">
      {!has && (
        <div className="asstmain-msg">
          <p>{tr(view.facts.length ? "asst.main.no_talk_some" : "asst.main.no_talk")}</p>
          {view.facts.length > 0 && <Button onClick={onTodo}>{tr("asst.main.to_todo")}</Button>}
        </div>
      )}
      {messages.map((m, i) => (
        <div key={m.id} data-new={m.id === newFrom ? "" : undefined}>
          {m.id === newFrom && i > 0 && <div className="asstmain-new">{tr("asst.main.new")}</div>}
          <Summary m={m} view={view} onTodo={onTodo} />
        </div>
      ))}
    </div>
  );
}

function Summary({ m, view, onTodo }: { m: Message; view: MainView; onTodo(): void }) {
  const tr = useT();
  const facts = m.facts ?? [];
  const more = m.more ?? 0;
  const unread = m.unread ?? [];
  return (
    <article className="asstmain-msg">
      <time className="asstmain-time" dateTime={m.at}>
        {fmtDateTime(m.at)}
      </time>
      <p>
        {facts.length
          ? tCount("asst.main.opening", facts.length + more)
          : tr(unread.length ? "asst.main.opening_unsure" : "asst.main.opening_none")}
      </p>
      {facts.map((f) => (
        <Proposal key={f.key} f={f} view={view} />
      ))}
      {unread.length > 0 && <p className="asstmain-faint">{tr("asst.main.unread", { names: unread.map(sourceName).join(tr("asst.main.join")) })}</p>}
      {more > 0 && (
        <button type="button" className="linklike" onClick={onTodo}>
          {tCount("asst.main.more", more)}
        </button>
      )}
    </article>
  );
}

/** A fact of a message as it was then, with what became of it. The actions follow the present state. */
function Proposal({ f, view }: { f: Fact; view: MainView }) {
  const tr = useT();
  const state = factState(f, view);
  return (
    <div className={"asstmain-card" + (state.is === "gone" ? " asstmain-gone" : "")}>
      <FactText f={f} />
      {state.is === "changed" && <p className="asstmain-faint">{tr("asst.main.changed", { why: factWhy(state.fact) })}</p>}
      {state.is === "gone" && <p className="asstmain-faint">{tr("asst.main.gone")}</p>}
      {state.is === "unknown" && <p className="asstmain-faint">{tr("asst.main.unknown")}</p>}
      {"fact" in state && <Actions f={state.fact} main />}
    </div>
  );
}

function FactText({ f }: { f: Fact }) {
  return (
    <div className="asstmain-fact">
      <Icon name={KIND_ICONS[f.kind] ?? "circle-outline"} title={kindName(f.kind)} />
      <div>
        <div className="asstmain-title">{factTitle(f)}</div>
        <div className="asstmain-why">{factWhy(f)}</div>
      </div>
    </div>
  );
}

function Actions({ f, main }: { f: Fact; main?: boolean }) {
  const tr = useT();
  const title = factTitle(f);
  return (
    <div className="asstmain-actions">
      {factActions(f).map((a, i) => (
        <Button
          key={a.label}
          small
          icon={a.icon}
          variant={main && i === 0 ? "primary" : "default"}
          aria-label={`${tr(a.label)}: ${title}`}
          onClick={a.run}
        >
          {tr(a.label)}
        </Button>
      ))}
    </div>
  );
}

function Todo({ view }: { view: MainView }) {
  const tr = useT();
  const gaps = gapSources(view.sources);
  const whole = view.workspace === "read" && gaps.length === 0;
  return (
    <div className="asstmain-body" role="tabpanel">
      <p className="asstmain-faint">{tr("asst.main.as_of", { time: fmtDateTime(view.collectedAt) })}</p>
      {view.facts.length === 0 && <p>{tr(whole ? "asst.main.todo_none" : "asst.main.todo_unsure")}</p>}
      {groupFacts(view.facts).map((g) => (
        <section key={g.kind}>
          <h3 className="asstmain-head">
            {kindName(g.kind)} <span className="asstmain-count">{g.facts.length}</span>
          </h3>
          <ul className="asstmain-list">
            {g.facts.map((f) => (
              <li key={f.key}>
                <FactText f={f} />
                <span className="asstmain-faint">
                  {tr("asst.main.since", { time: relTime(f.since) })}
                  {f.seen === "last" && " · " + tr("asst.main.last_seen", { time: relTime(f.observedAt) })}
                </span>
                <Actions f={f} />
              </li>
            ))}
          </ul>
        </section>
      ))}
      {gaps.length > 0 && <Gaps sources={gaps} />}
    </div>
  );
}

function Gaps({ sources }: { sources: Source[] }) {
  const tr = useT();
  return (
    <details className="asstmain-gaps">
      <summary>{tr("asst.main.gaps", { names: sources.map((s) => sourceName(s.name)).join(tr("asst.main.join")) })}</summary>
      <ul>
        {sources.flatMap((s) =>
          (s.gaps?.length ? s.gaps : [{ reason: "unreadable" }]).map((g, i) => (
            <li key={s.name + i}>
              {[sourceName(s.name), "subject" in g ? g.subject : ""].filter(Boolean).join(" · ")}: {gapWhy(g)}
            </li>
          )),
        )}
      </ul>
    </details>
  );
}

/** The input field opens a conversation of its own with what was typed as its draft, and the member
 *  sends it there. Nothing of the messages above goes with it. */
function Ask({ running }: { running: boolean }) {
  const tr = useT();
  const toast = useToast();
  const modSend = useSettings().mirrorSend !== "enter";
  const [text, setText] = useDraft("af.assistant-main-draft");
  const [busy, setBusy] = useState(false);
  const ready = running && !busy && !!text.trim();
  const submit = async (e?: FormEvent) => {
    e?.preventDefault();
    if (!ready) return;
    setBusy(true);
    const c = await chatCreate(AF_ASSISTANT_ID).catch(() => null);
    setBusy(false);
    if (!c?.id) {
      toast(tr("asst.main.ask_failed"));
      return;
    }
    setText("");
    openChat(c.id, text);
  };
  const onKey = (e: KeyboardEvent) => {
    if (e.key !== "Enter" || e.nativeEvent.isComposing) return;
    if (modSend ? e.ctrlKey || e.metaKey : !e.shiftKey) void submit(e as unknown as FormEvent);
  };
  return (
    <form className="asstmain-ask" onSubmit={(e) => void submit(e)}>
      <textarea
        {...NO_AUTOFILL}
        rows={2}
        value={text}
        aria-label={tr("asst.main.ask_label")}
        placeholder={tr(running ? "asst.main.ask_placeholder" : "asst.main.ask_stopped")}
        onChange={(e) => setText(e.target.value)}
        onKeyDown={onKey}
      />
      <Button type="submit" icon="comment" disabled={!ready} title={tr("asst.main.ask_hint")}>
        {tr("asst.main.ask")}
      </Button>
    </form>
  );
}
