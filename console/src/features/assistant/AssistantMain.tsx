// The Assistant's main conversation (ADR 0159 decision 2): what it said, and "To do" with everything
// that waits. The Agent keeps the messages as facts; the wording is made here (facts.ts).
//
// Opening the view collects the facts again. It never starts the workspace: while that is stopped,
// only what the Control Plane holds is shown, and the view says so.
import { Fragment, useCallback, useContext, useEffect, useId, useRef, useState, useSyncExternalStore } from "react";
import type { FormEvent, KeyboardEvent, ReactNode, RefObject } from "react";
import { ViewHead } from "../../ui/ViewHead.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { Button, IconButton } from "../../ui/Button.tsx";
import { NO_AUTOFILL } from "../../ui/noAutofill.ts";
import { useToast } from "../../ui/ToastProvider.tsx";
import { tCount, useT } from "../../lib/i18n/index.ts";
import { fmtDateTime, relTime } from "../../lib/intl.ts";
import { useSettings } from "../../lib/settings.ts";
import { clearDraft, readDraft, saveDraft } from "../../lib/draft.ts";
import { getTenant, getUser } from "../../core/api/client.ts";
import { useTenantStore } from "../../core/store/tenant.ts";
import { useWorkspaceStore, wsStartBusy } from "../../core/store/workspace.ts";
import { getFoldScopeRev, subscribeFoldScope } from "../../lib/foldStore.ts";
import { usePopoutMode } from "../../lib/popoutMode.ts";
import { useReposStore } from "../repos/store.ts";
import { useSessionsStore } from "../sessions/store.ts";
import { sessionOpenable } from "../sessions/sessionOpenable.ts";
import { useSchedulesOffered } from "../schedules/offered.ts";
import { ViewNav } from "../settings/parts/viewNav.tsx";
import { chatCreate } from "../chat/api.ts";
import { dropUnopened } from "../chat/dropUnopened.ts";
import { openChatAsked } from "../chat/open.ts";
import { assistantHide, assistantMain, assistantMessage, assistantRead, assistantVoice, LOOK, setAssistantVoice, TERMS, wasTold } from "./api.ts";
import { useAssistantAsked, useSettingsChanged } from "./open.ts";
import { messageShown } from "./talk.ts";
import { useNotificationStore } from "../notifications/store.ts";
import { unseenAssistantEventIDs } from "../notifications/read.ts";
import type { Destination, DraftRef, Fact, HideUntil, MainView, May, Message, SaidOf, Source, Thread, ThreadLine, Voice } from "./api.ts";
import { DraftLaunch } from "./DraftLaunch.tsx";
import { foundOf, inMessage, sourceItems } from "./found.ts";
import { FoundPart, FoundTodo, HiddenRecord } from "./Found.tsx";
import { Hide } from "./hide.ts";
import { UnsentDrafts } from "./UnsentDrafts.tsx";
import { FIRST, FirstMessage } from "./FirstMessage.tsx";
import { factActions } from "./actions.ts";
import { Answer, questionFor } from "./Answer.tsx";
import { offerFor, Start, startPrompt, threadFor, ThreadMessage } from "./Start.tsx";
import { counted, factState, factTitle, factWhy, gapSources, gapWhy, groupFacts, isBacklog, KIND_ICONS, kindName, lapsed, outOfSight, sourceName } from "./facts.ts";
import "./assistant.css";

// The guide assistant (workspace/agent/assistants.go: afAssistantID). Until the Assistant answers
// here itself (ADR 0159 step 3), what the member writes goes to a conversation with it.
const AF_ASSISTANT_ID = "af";

/** Each stay under one user and tenant is a view of its own. Comparing names is not enough: after a
 *  switch away and back, or a sign-in as somebody else in the same tenant, a late answer is still
 *  the earlier stay's. */
export function AssistantMain({ headerActions }: { headerActions?: ReactNode }) {
  const rev = useSyncExternalStore(subscribeFoldScope, getFoldScopeRev);
  return <MainOf key={rev} rev={rev} headerActions={headerActions} />;
}

function MainOf({ rev, headerActions }: { rev: number; headerActions?: ReactNode }) {
  const tr = useT();
  const toast = useToast();
  const wsState = useWorkspaceStore((s) => s.state);
  const [view, setView] = useState<MainView | null>(null);
  const [failed, setFailed] = useState(false);
  const [loading, setLoading] = useState(false);
  const [tab, setTab] = useState<"talk" | "todo">("talk");
  // Where "new" began when this view opened. It stays put while the member reads.
  const [newFrom, setNewFrom] = useState<string | null>(null);
  const seq = useRef(0);
  const newest = useRef("");
  // The message the Agent was last told of. It is ahead of the view's readTo until the next load.
  const told = useRef("");
  // The messages whose end has been on screen.
  const ends = useRef(new Set<string>());
  // The destination the first message names, or NOWHERE. It stays on screen after it was recorded as shown.
  const [first, setFirst] = useState<Destination | typeof NOWHERE | null>(null);
  // The destination that was told as shown.
  const shownFor = useRef<typeof first>(null);
  // The press on "New summary" whose outcome is not known yet: pressed again, it is the same one.
  const press = useRef("");
  // It was answered while another summary was being written, and is sent again after that one.
  const queued = useRef(false);
  // The summaries that are followed no longer although the Agent may still say they are being written.
  const dropped = useRef(new Set<string>());
  // Where the member was in the conversation. "To do" and a stopped workspace take it off the screen.
  const place = useRef<Place | null>(null);
  // A load of the member's is under way, and a look that waits for its end.
  const asking = useRef(false);
  const lookAfter = useRef(false);
  const [lookNow, setLookNow] = useState(0);
  // The Agent writes no summary for a look. An older one would take it for a press.
  const knowsLook = useRef(false);
  // Counts the answers to "Later" and the like: a load that was under way meanwhile holds an older state.
  const hides = useRef(0);
  // What the settings answered since the last load began, also before there is a view.
  const changed = useRef<May | undefined>(undefined);
  const [hiding, setHiding] = useState(false);
  // The suggestion whose launch dialog is open.
  const [drafting, setDrafting] = useState<DraftRef | null>(null);
  const prefix = useId();
  const panel = useRef<HTMLDivElement>(null);

  const putVoice = useCallback((v: Voice) => {
    // What it may look at goes with the facts of the last load: this answer can be of before a change.
    setView((now) => now && { ...now, voice: { ...v, ...(now.voice && { sources: now.voice.sources, extracts: now.voice.extracts }) } });
    // The same destination stays the same object: a new one would be reported as shown once more. One
    // that is no longer the destination goes: reporting it would take the place of the present one's.
    const { to } = v;
    if (v.checking) return;
    setFirst((now) => {
      const same = to ? now !== NOWHERE && now?.kind === to.kind && now.route === to.route : now === NOWHERE;
      return same ? now : wasTold(v) ? null : (to ?? NOWHERE);
    });
  }, []);

  const load = useCallback(async (refresh?: string, look?: boolean) => {
    if (rev !== getFoldScopeRev()) return false; // it would go out as the other user's or tenant's
    // A look takes the place of no load of the member's: that one's answer would be thrown away.
    if (look && asking.current) {
      lookAfter.current = true;
      return false;
    }
    asking.current = !look;
    const notices = unseenAssistantEventIDs(useNotificationStore.getState().items, () => true);
    const mine = ++seq.current;
    const hidesThen = hides.current;
    changed.current = undefined;
    setLoading(true);
    const r = await assistantMain(look && knowsLook.current ? LOOK : refresh).catch(() => null);
    if (mine !== seq.current || rev !== getFoldScopeRev()) return false;
    setLoading(false);
    asking.current = false;
    if (lookAfter.current) {
      lookAfter.current = false;
      setLookNow((n) => n + 1);
    }
    if (!r || "error" in r || !Array.isArray(r.facts)) {
      setFailed(true); // what is on screen stays, with its time
      return false;
    }
    // The Control Plane's half alone would take the conversation away; the next look tries again.
    if (look && r.workspace !== "read") return false;
    knowsLook.current = r.voice?.terms !== undefined;
    setFailed(false);
    const messages = r.messages?.map((m) => (dropped.current.has(m.id) ? drop(m) : m));
    const older = hidesThen !== hides.current;
    const may = changed.current as May | undefined; // set while the answer was awaited
    setView((now) => {
      // The Control Plane's facts alone: what is hidden goes on being so.
      if (r.workspace === "failed") return { ...r, hidden: now?.hidden, voice: now?.voice };
      return { ...r, messages, hidden: older ? (now?.hidden ?? r.hidden) : r.hidden, voice: r.voice && { ...r.voice, ...may } };
    });
    if (r.voice) putVoice(r.voice);
    if (r.voice && !wasTold(r.voice)) shownFor.current = null; // another tab can have been told of another one
    // Without a message of its own the press waits for the summary that is being written. With none
    // being written it never gets one (an older Control Plane).
    const other = r.messages?.some((m) => m.said?.state === "writing");
    if (r.messages?.some((m) => m.press === press.current) || (refresh && r.workspace === "read" && !other)) press.current = "";
    if (refresh) queued.current = !!press.current && r.workspace === "read";
    // A message that is there no longer can never be on screen.
    const lost = r.workspace === "read" ? notices.filter((id) => !r.messages?.some((m) => `agent:${m.id}` === id)) : [];
    if (lost.length) void useNotificationStore.getState().markSeen(undefined, lost);
    const last = r.messages?.at(-1)?.id;
    if (r.messages && last && last !== newest.current) {
      newest.current = last;
      setNewFrom(r.messages[readUpTo(r.messages, r.readTo, told.current) + 1]?.id ?? null);
    }
    return r.workspace === "read";
  }, [rev, putVoice]);

  useEffect(() => {
    if (lookNow) void load(undefined, true);
  }, [lookNow, load]);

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
  }, [load, wsState]);

  // A summary that is being written, and a destination that is being found out, are asked for alone:
  // a load collects everything.
  const writing = view?.messages?.find((m) => m.said?.state === "writing")?.id;
  // The sources are read after the summary is written, and take longer.
  const finding = view && view.messages?.find((m) => foundOf(m, view)?.state === "writing")?.id;
  const following = writing ?? finding;
  const checking = !!view?.voice?.checking;
  const [tick, setTick] = useState(0);
  const looks = useRef(0);
  useEffect(() => {
    looks.current = 0;
  }, [following, checking]);
  useEffect(() => {
    if (!following && !checking) return;
    // The Agent ends both by itself. When it no longer answers, or no longer knows the message, the
    // view ends them.
    const giveUp = () => {
      if (following) dropped.current.add(following);
      setView((now) => now && {
        ...now,
        voice: now.voice && { ...now.voice, checking: false },
        messages: now.messages?.map((m) => (m.id === following ? drop(m) : m)),
      });
    };
    let gone = false;
    const ctl = new AbortController();
    const timer = setTimeout(async () => {
      if (!document.hidden) {
        const late = setTimeout(() => ctl.abort(), MAX_WAIT_MS);
        const [m, v] = await Promise.all([
          following ? assistantMessage(following, ctl.signal).catch(() => null) : null,
          checking ? assistantVoice(ctl.signal).catch(() => null) : null,
        ]);
        clearTimeout(late);
        if (gone || rev !== getFoldScopeRev()) return;
        if (++looks.current >= (writing ? MAX_LOOKS : MAX_FIND_LOOKS)) return giveUp();
        if (m && "error" in m && (m.error.status === 404 || m.error.code === "http_404")) {
          giveUp();
          void load();
          return;
        }
        if (m && "id" in m) {
          setView((now) => now && { ...now, messages: now.messages?.map((x) => (x.id === m.id ? m : x)) });
        }
        if (v && "seen" in v) {
          // What was reported while the destination was not known was not recorded.
          if (!v.checking && !wasTold(v)) shownFor.current = null;
          putVoice(v);
        }
      }
      setTick((n) => n + 1);
    }, POLL_MS);
    return () => {
      gone = true;
      clearTimeout(timer);
      ctl.abort();
    };
  }, [following, writing, checking, tick, rev, putVoice, load]);

  // One the view stopped following still holds the press back, until a load says that it ended.
  const holding = view?.messages?.find(unfinished)?.id;
  useEffect(() => {
    if (holding || !queued.current) return;
    queued.current = false;
    if (press.current) void load(press.current);
  }, [holding, load]);

  const changeVoice = async (change: Parameters<typeof setAssistantVoice>[0]) => {
    const v = await setAssistantVoice(change).catch(() => null);
    if (rev !== getFoldScopeRev()) return false;
    if (!v || "error" in v) return false;
    putVoice(v);
    return true;
  };
  const reload = useCallback(() => load(), [load]);
  // One at a time: of two answers it would not be known which state is the later one.
  const hide = async (f: Pick<Fact, "key" | "version">, until: HideUntil) => {
    if (hiding) return;
    setHiding(true);
    const pressed = document.activeElement;
    const r = await assistantHide(f, until).catch(() => null);
    if (rev !== getFoldScopeRev()) return;
    setHiding(false);
    if (!r || "error" in r || !Array.isArray(r.hidden)) {
      toast(tr("asst.main.voice.failed"), { kind: "error" });
      return;
    }
    hides.current++;
    setView((now) => now && { ...now, hidden: r.hidden });
    // The button that was pressed goes away. A member who went on meanwhile stays where they are.
    if (document.activeElement === pressed || document.activeElement === document.body) panel.current?.focus({ preventScroll: true });
  };
  const settingsChanged = useSettingsChanged((s) => s.n);
  const settingsThen = useRef(settingsChanged);
  useEffect(() => {
    if (settingsThen.current === settingsChanged) return;
    settingsThen.current = settingsChanged;
    const { may } = useSettingsChanged.getState();
    if (may) {
      changed.current = may;
      setView((now) => now && { ...now, voice: now.voice && { ...now.voice, ...may } });
    }
    void load(undefined, true);
  }, [settingsChanged, load]);
  const turn = async (off: boolean) => {
    if (!(await changeVoice({ off }))) toast(tr("asst.main.voice.failed"), { kind: "error" });
  };
  const refresh = () => {
    press.current ||= newPress();
    void load(press.current);
  };

  // A thread that waits or ends gets a line at the next load, which the state of its session tells of.
  const threads = view?.threads ?? NONE;
  // One that left the list or came back to it counts too: deleted, put on the shelf, restored.
  const followed = threads.filter((t) => t.session && !t.gone);
  const names = followed.map((t) => t.session).join();
  const states = useSessionsStore((s) =>
    !s.loaded
      ? null
      : followed
          .map((t) => {
            const x = s.sessions.find((y) => y.name === t.session);
            if (!x || t.state !== "running") return !!x;
            // A whole turn can pass between two reads of the list, which its end alone shows.
            return [x.state, x.alive, x.stateSince, x.lastTurnEndAt, x.initialPromptState, x.movedTo].join();
          })
          .join(";"),
  );
  const before = useRef({ names, states });
  useEffect(() => {
    const was = before.current;
    before.current = { names, states };
    if (was.names === names && was.states !== null && states !== null && was.states !== states && !document.hidden) void load(undefined, true);
  }, [names, states, load]);

  // A notification of a message goes with the message's end on screen, whichever of the two came first.
  const markNotices = useCallback(() => {
    const { items, markSeen } = useNotificationStore.getState();
    const ids = rev === getFoldScopeRev() ? unseenAssistantEventIDs(items, (id) => ends.current.has(id)) : [];
    if (ids.length) void markSeen(undefined, ids);
  }, [rev]);
  // A message during the day has no other sign here than its notification. Asked for by the member, the
  // conversation is drawn anew, so that it goes to what is new.
  const noticed = useNotificationStore((s) => unseenAssistantEventIDs(s.items, () => true).join());
  const asked = useAssistantAsked((s) => s.n);
  const goTo = useRef(useAssistantAsked.getState().message);
  const had = useRef({ noticed, asked });
  useEffect(() => {
    const was = had.current;
    had.current = { noticed, asked };
    if (was.asked !== asked) {
      setTab("talk");
      place.current = null;
      goTo.current = useAssistantAsked.getState().message;
    }
    markNotices();
    if (was.asked !== asked) void load();
    else if (noticed && was.noticed !== noticed && !document.hidden) void load(undefined, true);
  }, [noticed, asked, load, markNotices]);

  // Not every message has a notification of the Assistant's. The voice says which is the newest.
  const known = useRef<Message[]>([]);
  known.current = view?.messages ?? [];
  const follows = view?.workspace === "read" && view.voice?.terms !== undefined;
  useEffect(() => {
    if (!follows) return;
    let gone = false;
    const timer = setInterval(async () => {
      if (document.hidden || rev !== getFoldScopeRev()) return;
      const v = await assistantVoice().catch(() => null);
      if (!gone && v && "seen" in v && v.latest && !known.current.some((m) => m.id === v.latest)) void load(undefined, true);
    }, LATEST_MS);
    return () => {
      gone = true;
      clearInterval(timer);
    };
  }, [follows, rev, load]);

  // The ends of these messages are on screen. The record keeps one place, so it moves only over
  // messages that were all seen: one the member jumped over stays unread, and so do those after it.
  const seen = useCallback(
    (ids: string[]) => {
      if (rev !== getFoldScopeRev()) return;
      if (first && ids.includes(FIRST) && shownFor.current !== first) {
        shownFor.current = first;
        const again = () => {
          if (shownFor.current === first) shownFor.current = null; // told again at the next look
        };
        setAssistantVoice({ ...(first !== NOWHERE && { seen: first }), ...(view?.voice?.terms && { terms: TERMS }) }).then((v) => {
          if (rev !== getFoldScopeRev()) return;
          if (v && "seen" in v) putVoice(v);
          else again();
        }, again);
      }
      for (const id of ids) {
        ends.current.add(id);
        messageShown(id);
      }
      markNotices();
      const messages = view?.messages ?? [];
      const from = readUpTo(messages, view?.readTo, told.current);
      let to = from;
      while (to + 1 < messages.length && ends.current.has(messages[to + 1].id)) to++;
      if (to === from) return;
      const id = messages[to].id;
      told.current = id;
      const failed = () => {
        if (told.current === id) told.current = ""; // told again at the next look
      };
      assistantRead(id).then((r) => r && typeof r === "object" && "error" in r && failed(), failed);
    },
    [view, rev, first, putVoice, markNotices],
  );

  const toTodo = () => {
    setTab("todo");
    panel.current?.focus(); // the button that was pressed goes away with its panel
  };

  const items = view ? sourceItems(view) : undefined;
  const count = view ? counted(inSight(view)) + items!.proposals.length + items!.records.length : 0;
  const startWs = useWorkspaceStore((s) => s.start);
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
        <div className="asstmain-tabs">
          <ViewNav
            label={tr("pane.kind.assistant")}
            views={[
              { key: "talk", label: tr("asst.main.tab_talk") },
              { key: "todo", label: tr("asst.main.tab_todo"), count, ariaLabel: `${tr("asst.main.tab_todo")} ${count}` },
            ]}
            value={tab}
            onChange={(v) => setTab(v as "talk" | "todo")}
            prefix={prefix}
          />
        </div>
      </ViewHead>
      {failed && (
        <p className="asstmain-note asstmain-note--warn" role="alert">
          {view ? tr("asst.main.reload_failed", { time: fmtDateTime(view.collectedAt) }) : tr("asst.main.load_failed")}
        </p>
      )}
      {view && view.workspace !== "read" && (
        <div className="asstmain-note">
          <span role="status">{tr(view.workspace === "stopped" ? "asst.main.stopped" : "asst.main.agent_failed")}</span>
          {view.workspace === "stopped" && wsState !== "running" && (
            <div className="asstmain-actions">
              <Button small variant="primary" icon="play" disabled={wsStartBusy(wsState)} onClick={() => void startWs()}>
                {tr(wsStartBusy(wsState) ? "asst.main.start.busy" : "wsbar.start_ws")}
              </Button>
            </div>
          )}
        </div>
      )}
      <UnsentDrafts />
      {!view && !failed && <p className="asstmain-note">{tr("common.loading")}</p>}
      <div className="asstmain-panel" ref={panel} role="tabpanel" id={`${prefix}-panel`} aria-labelledby={`${prefix}-tab-${tab}`} tabIndex={-1}>
        <Hide.Provider value={{ busy: hiding, hide }}>
        {view && tab === "talk" && <Talk key={asked} goTo={goTo} view={view} newFrom={newFrom} place={place} onTodo={toTodo} onSeen={seen} reload={reload} draft={setDrafting} first={view.workspace === "read" && view.voice && first && <FirstMessage key={first === NOWHERE ? first : `${first.kind} ${first.route}`} to={first === NOWHERE ? undefined : first} voice={view.voice} turn={turn} />}>
            {view.workspace === "read" && view.voice && (
              <Foot voice={view.voice} pausedAbove={!!first} busy={loading || !!writing} onRefresh={refresh} turn={turn} />
            )}
          </Talk>}
        {view && tab === "todo" && <Todo view={view} reload={reload} draft={setDrafting} />}
        </Hide.Provider>
        {drafting && <DraftLaunch key={drafting.message + drafting.key} target={drafting} rev={rev} onClose={() => setDrafting(null)} onStarted={() => void load()} />}
        {/* Mounted under both tabs: a press goes on while the member looks at the other one. */}
        <Ask hidden={tab !== "talk"} rev={rev} running={wsState === "running"} />
      </div>
    </div>
  );
}

const inSight = (view: MainView) => view.facts.filter((f) => !outOfSight(f, view));

const NONE: Thread[] = [];
/** No model can be used: the first message tells of the messages in fixed wording. */
const NOWHERE = "nowhere";
const POLL_MS = 3000;
const LATEST_MS = 60_000;
const MAX_LOOKS = 100; // longer than the Agent waits for a call
const MAX_FIND_LOOKS = 320; // longer than it gives the sources and their call
const MAX_WAIT_MS = 10_000;

const drop = (m: Message): Message => ({
  ...m,
  ...(m.said?.state === "writing" && { said: { state: "dropped" } }),
  ...(m.found?.state === "writing" && { found: { ...m.found, state: "dropped" } }),
});
/** The Agent may still write it. */
const unfinished = (m: Message) => m.said?.state === "writing" || m.said?.state === "dropped";

/** Whether something lies over the text of el, or cuts it off at a side. */
function textCovered(el: Element): boolean {
  const range = document.createRange();
  range.selectNodeContents(el);
  if (typeof range.getClientRects !== "function" || typeof document.elementFromPoint !== "function") return false;
  return [...range.getClientRects()].some((b) =>
    [b.left + 1, (b.left + b.right) / 2, b.right - 1].some((x) => !el.contains(document.elementFromPoint(x, (b.top + b.bottom) / 2))),
  );
}

/** The id of one press. randomUUID is missing on a page that is not served over TLS. */
const newPress = () => Array.from(crypto.getRandomValues(new Uint8Array(12)), (b) => b.toString(16).padStart(2, "0")).join("");

/** Below the messages: what the member can ask for. `pausedAbove`: the first message says so already. */
function Foot({ voice, pausedAbove, busy, onRefresh, turn }: { voice: Voice; pausedAbove: boolean; busy: boolean; onRefresh(): void; turn(off: boolean): Promise<void> }) {
  const tr = useT();
  if (!voice.seen) return null;
  return (
    <div className="asstmain-foot">
      <Button small icon="sparkle" disabled={busy} title={tr("asst.main.voice.refresh_hint")} onClick={onRefresh}>
        {tr("asst.main.voice.refresh")}
      </Button>
      {voice.off && !pausedAbove && (
        <>
          <span className="asstmain-faint">{tr("asst.main.voice.is_off")}</span>
          <button type="button" className="linklike" onClick={() => void turn(false)}>
            {tr("asst.main.voice.resume")}
          </button>
        </>
      )}
    </div>
  );
}

/** Whether a session can be opened. One can be deleted, or no longer be one that opens, after the
 *  facts were collected. */
function useOpens(): (name: string) => boolean {
  const sessions = useSessionsStore((s) => s.sessions);
  const loaded = useSessionsStore((s) => s.loaded);
  const running = useWorkspaceStore((s) => s.state === "running");
  return (name) => !loaded || sessions.some((s) => s.name === name && sessionOpenable(s, running));
}

/** The index of the newest message known to be read, -1 for none. A readTo that has left the record
 *  leaves every message that is still there unread. */
const readUpTo = (messages: Message[], ...ids: (string | undefined)[]): number =>
  Math.max(...ids.map((id) => messages.findIndex((m) => m.id === id)));

interface Place {
  top: number;
  /** The newFrom it was under: another one means there are new messages to go to. */
  newFrom: string | null;
}

/** The wait a thread's line is about, in the session wherever that has moved. Not another wait of it,
 *  nor one of a later session of the same name. */
function waitingFact(l: ThreadLine, view: MainView): Fact | undefined {
  const t = view.threads?.find((x) => x.id === l.id);
  if (!t?.session || t.gone) return undefined;
  const f = view.facts.find((x) => x.kind === "session" && x.version === l.waits && x.sessions?.[0]?.name === t.session);
  const q = f && questionFor(f, view);
  return q && q.ask.created !== t.created ? undefined : f;
}

function Talk({ view, newFrom, goTo, place, onTodo, onSeen, reload, draft, first, children }: { view: MainView; newFrom: string | null; goTo: RefObject<string>; place: RefObject<Place | null>; onTodo(): void; onSeen(ids: string[]): void; reload(): Promise<boolean>; draft(ref: DraftRef): void; first?: ReactNode; children?: ReactNode }) {
  const tr = useT();
  const messages = view.messages ?? [];
  const opens = useOpens();
  // Only the newest message about a fact carries its start or its answers. A line that a thread waits
  // is about the fact of its session.
  const waitOf = (m: Message) => (m.thread?.event === "waits" ? waitingFact(m.thread, view) : undefined);
  const latest = new Map(messages.flatMap((m) => [...(m.facts ?? []), waitOf(m)].flatMap((f) => (f ? [[f.key, m.id] as const] : []))));
  const body = useRef<HTMLDivElement>(null);
  const has = messages.length > 0;
  const atEnd = useRef(true);
  // The message that the member asked for by its notification, once it is here.
  const there = messages.some((m) => m.id === goTo.current);
  // The lines of the first message that were on screen. Its end alone does not show where the text goes.
  const lines = useRef(new WeakSet<Element>());
  // At the first message of all, which stands before the unread ones, at the first unread message, or at the end when there is none. A message that arrives later moves
  // only a reader who was at the end.
  useEffect(() => {
    const el = body.current;
    if (!el || !has) return;
    if (there) {
      const at = [...el.querySelectorAll<HTMLElement>("[data-msg]")].find((m) => m.dataset.msg === goTo.current);
      goTo.current = "";
      useAssistantAsked.setState({ message: "" }); // not again by a view that opens later
      at?.scrollIntoView({ block: "start" });
      place.current = { top: el.scrollTop, newFrom };
      return;
    }
    if (place.current && place.current.newFrom === newFrom) {
      el.scrollTop = place.current.top;
      return;
    }
    if (!atEnd.current) return;
    const mark = el.querySelector(`[data-msg="${FIRST}"]`) ?? el.querySelector("[data-new]");
    if (mark) mark.scrollIntoView({ block: "start" });
    else el.scrollTop = el.scrollHeight;
  }, [has, newFrom, place, goTo, there]);
  // A message is read once its end has been on screen: opening shows only the first unread ones. A
  // hidden tab or a pane behind another shows nothing (the latter has no height), and neither does
  // what the phone's drawer or a dialog covers. Nothing tells when a cover goes, so it is looked at
  // again while there is one.
  useEffect(() => {
    const el = body.current;
    if (!el) return;
    let again: ReturnType<typeof setTimeout> | undefined;
    const look = () => {
      clearTimeout(again);
      if (document.hidden || el.clientHeight === 0) return;
      if (has) place.current = { top: el.scrollTop, newFrom };
      atEnd.current = el.scrollTop + el.clientHeight >= el.scrollHeight - 2;
      const { top, bottom, left } = el.getBoundingClientRect();
      const covered = (y: number) =>
        typeof document.elementFromPoint === "function" && !el.contains(document.elementFromPoint(left + el.clientWidth / 2, y));
      let hidden = false;
      for (const li of el.querySelectorAll(`[data-msg="${FIRST}"] li`)) {
        const r = li.getBoundingClientRect();
        if (r.top < top - 1 || r.bottom > bottom + 1) continue;
        if (textCovered(li)) hidden = true;
        else lines.current.add(li);
      }
      const shown = [...el.querySelectorAll<HTMLElement>("[data-msg]")].filter((m) => {
        const end = m.getBoundingClientRect().bottom;
        if (end <= top || end > bottom + 1) return false;
        if (m.dataset.msg === FIRST && [...m.querySelectorAll("li")].some((li) => !lines.current.has(li))) return false;
        if (!covered(Math.min(end, bottom) - 1)) return true;
        hidden = true;
        return false;
      });
      if (hidden) again = setTimeout(look, 500); // one, however many messages are covered
      onSeen(shown.map((m) => m.dataset.msg!));
    };
    look();
    el.addEventListener("scroll", look, { passive: true });
    document.addEventListener("visibilitychange", look);
    const ro = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(look);
    ro?.observe(el);
    return () => {
      clearTimeout(again);
      el.removeEventListener("scroll", look);
      document.removeEventListener("visibilitychange", look);
      ro?.disconnect();
    };
  }, [onSeen, newFrom, has, place]);
  return (
    <div className="asstmain-body" ref={body}>
      {!has && (
        <div className="asstmain-msg">
          <p>{tr(counted(inSight(view)) ? "asst.main.no_talk_some" : counted(view.facts) ? "asst.main.todo_rest" : "asst.main.no_talk")}</p>
          {counted(inSight(view)) > 0 && <Button onClick={onTodo}>{tr("asst.main.to_todo")}</Button>}
        </div>
      )}
      {messages.map((m, i) => (
        <Fragment key={m.id}>
        {m.id === newFrom && first}
        {/* One that is being written has nothing to have read yet. */}
        <div data-msg={unfinished(m) ? undefined : m.id} data-new={m.id === newFrom ? "" : undefined}>
          {m.id === newFrom && i > 0 && <div className="asstmain-new">{tr("asst.main.new")}</div>}
          {m.kind === "thread" && m.thread ? (
            <ThreadMessage m={m} view={view} opens={opens}>
              {latest.get(waitOf(m)?.key ?? "") === m.id && !outOfSight(waitOf(m)!, view) && <Answer key={waitOf(m)!.version} f={waitOf(m)!} view={view} reload={reload} />}
            </ThreadMessage>
          ) : (
            <Summary m={m} view={view} onTodo={onTodo} reload={reload} draft={draft} starts={(key) => latest.get(key) === m.id} />
          )}
        </div>
        </Fragment>
      ))}
      {!messages.some((m) => m.id === newFrom) && first}
      {children}
    </div>
  );
}

function Summary({ m, view, onTodo, reload, draft, starts }: { m: Message; view: MainView; onTodo(): void; reload(): Promise<boolean>; draft(ref: DraftRef): void; starts(key: string): boolean }) {
  const tr = useT();
  const opens = useOpens();
  const found = foundOf(m, view);
  const part = found && inMessage(found, view);
  // The sources can have given something, or not have told everything, where no fact waits.
  const gave = !!part && part.proposals.length + part.listed.length + part.others.length + part.more > 0;
  const untold = !!found && (found.state !== "done" || !!found.problems?.length);
  const facts = m.facts ?? [];
  const more = m.more ?? 0;
  const waiting = counted(facts) + more;
  const unsure = m.unsure ?? [];
  const said = m.said?.state === "done" ? m.said : undefined;
  const opening = m.kind === "day" ? "asst.main.opening_day" : "asst.main.opening";
  return (
    <article className="asstmain-msg">
      <time className="asstmain-time" dateTime={m.at}>
        {fmtDateTime(m.at)}
      </time>
      <p>
        {/* With only the backlog named, a model's opening can say that something waits. */}
        {((waiting || !facts.length) && said?.opening) ||
          // What else there is to tell comes before the backlog.
          (facts.length && waiting ? tCount(opening, waiting) : tr(gave ? "asst.main.found.opening" : unsure.length || untold ? "asst.main.opening_unsure" : m.hidden ? "asst.main.todo_rest" : facts.length ? "asst.main.opening_backlog" : "asst.main.opening_none"))}
      </p>
      {m.said && !said && (
        <p className="asstmain-faint" role="status">
          {tr(m.said.state === "writing" ? "asst.main.said.writing" : "asst.main.said.failed")}
        </p>
      )}
      {facts.map((f) => (
        <Proposal key={f.key} f={f} advises={!!said && !lapsed(said, view)} said={said?.proposals?.find((p) => p.key === f.key)} view={view} reload={reload} starts={starts(f.key)} />
      ))}
      {found && <FoundPart f={found} message={m.id} view={view} opens={opens} draft={draft} onTodo={onTodo} />}
      {said && <p className="asstmain-faint">{tr("asst.main.said.by")}</p>}
      {unsure.length > 0 && (
        <p className="asstmain-faint">
          {tr("asst.main.gaps", {
            names: unsure.map((u) => tr("asst.main.gap_item", { name: sourceName(u.source), why: gapWhy(u.reasons) })).join(tr("asst.main.join")),
          })}
        </p>
      )}
      {more > 0 && (
        <button type="button" className="linklike" onClick={onTodo}>
          {tCount("asst.main.more", more)}
        </button>
      )}
    </article>
  );
}

/** A fact of a message as it was then, with what became of it. The actions follow the present state. */
function Proposal({ f, said, advises, view, reload, starts }: { f: Fact; said?: SaidOf; advises: boolean; view: MainView; reload(): Promise<boolean>; starts: boolean }) {
  const tr = useT();
  const state = factState(f, view);
  const opens = useOpens();
  const hidden = "fact" in state && outOfSight(state.fact, view);
  return (
    <div className={"asstmain-card" + (state.is === "gone" || hidden ? " asstmain-gone" : "")}>
      <FactText f={f} />
      {said?.opinion && <p>{said.opinion}</p>}
      {said?.result && <p className="asstmain-faint">{tr("asst.main.said.result", { result: said.result })}</p>}
      {state.is === "changed" && (
        <p className="asstmain-faint">{tr(!state.now ? "asst.main.changed_last" : state.gaps.length ? "asst.main.changed_partly" : "asst.main.changed", { why: factWhy(state.fact) })}</p>
      )}
      {"fact" in state && (!state.now || state.gaps.length > 0) && <p className="asstmain-faint">{tr("asst.main.last_seen", { time: relTime(state.fact.observedAt) })}</p>}
      {"fact" in state && state.gaps.length > 0 && (
        <p className="asstmain-faint">{tr("asst.main.partly", { why: gapWhy(state.gaps.map((g) => g.reason)) })}</p>
      )}
      {state.is === "gone" && <p className="asstmain-faint">{tr("asst.main.gone")}</p>}
      {state.is === "unknown" && <p className="asstmain-faint">{tr("asst.main.unknown")}</p>}
      {"fact" in state && hidden && <HiddenNote f={state.fact} view={view} />}
      {"fact" in state && !hidden && starts && (
        <Start key={state.fact.key + state.fact.version} f={state.fact} advice={state.is === "same" && advises ? said?.prompt : undefined} shown={offerFor(state.fact, view)} thread={threadFor(state.fact, view)} opens={opens} reload={reload} />
      )}
      {"fact" in state && !hidden && starts && <Answer key={"answer" + state.fact.key + state.fact.version} f={state.fact} view={view} reload={reload} />}
      {"fact" in state && !hidden && (
        <Actions f={state.fact} main={!(starts && (offerFor(state.fact, view) || questionFor(state.fact, view)))}>
          {starts && <HideButtons f={state.fact} view={view} />}
        </Actions>
      )}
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

/** "Later" and "Not needed", from an Agent that keeps them. */
function HideButtons({ f, view }: { f: Fact; view: MainView }) {
  const tr = useT();
  const { busy, hide } = useContext(Hide);
  if (!view.hidden || view.workspace !== "read") return null;
  return (["day", "change"] as const).map((until) => (
    <Button key={until} small variant="ghost" aria-disabled={busy || undefined} title={tr(`asst.main.hide.${until}_hint`)} aria-label={`${tr(`asst.main.hide.${until}`)}: ${factTitle(f)}`} onClick={() => void hide(f, until)}>
      {tr(`asst.main.hide.${until}`)}
    </Button>
  ));
}

/** Why a fact is out of sight, and the way back. */
function HiddenNote({ f, view }: { f: Fact; view: MainView }) {
  const tr = useT();
  const { busy, hide } = useContext(Hide);
  const why = outOfSight(f, view);
  if (!why) return null;
  if (why === "off") return <p className="asstmain-faint">{tr("asst.main.hide.is_off")}</p>;
  return (
    <div className="asstmain-foot">
      <span className="asstmain-faint">{tr(why.until ? "asst.main.hide.is_day" : "asst.main.hide.is_change")}</span>
      <Button small disabled={view.workspace !== "read"} aria-disabled={busy || undefined} aria-label={`${tr("asst.main.hide.undo")}: ${factTitle(f)}`} onClick={() => void hide(f, "")}>
        {tr("asst.main.hide.undo")}
      </Button>
    </div>
  );
}

function Actions({ f, main, children }: { f: Fact; main?: boolean; children?: ReactNode }) {
  const tr = useT();
  const repos = useReposStore((s) => s.repos);
  // A popped-out tab has no left pane and no sign-in dialogs.
  const alone = usePopoutMode() === "popout";
  const schedules = useSchedulesOffered();
  const title = factTitle(f);
  const opens = useOpens();
  return (
    <div className="asstmain-actions">
      {factActions(f, repos, opens).map((a, i) =>
        a.needs && (alone || (a.needs === "schedules" && !schedules)) ? (
          <span key={a.label} className="asstmain-faint">
            {tr(alone ? "asst.main.needs_full" : "asst.main.schedules_off")}
          </span>
        ) : (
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
        ),
      )}
      {children}
    </div>
  );
}

function Todo({ view, reload, draft }: { view: MainView; reload(): Promise<boolean>; draft(ref: DraftRef): void }) {
  const tr = useT();
  const gaps = gapSources(view);
  const inView = inSight(view);
  const facts = inView.filter((f) => !isBacklog(f));
  const backlog = inView.filter(isBacklog);
  const hidden = view.facts.filter((f) => typeof outOfSight(f, view) === "object");
  const opens = useOpens();
  const items = sourceItems(view);
  const found = items.proposals.length + items.records.length + items.others.length;
  const off = view.voice?.sources?.filter((s) => s.off) ?? [];
  const whole = view.workspace === "read" && gaps.length === 0 && !hidden.length && !off.length && !items.hidden.length;
  const unsure = !!gaps.length || !!items.problems.length || view.workspace !== "read";
  const [open, setOpen] = useState(false);
  return (
    <div className="asstmain-body">
      <p className="asstmain-faint">{tr("asst.main.as_of", { time: fmtDateTime(view.collectedAt) })}</p>
      {facts.length === 0 && !found && <p>{tr(whole && !unsure ? "asst.main.todo_none" : unsure ? "asst.main.todo_unsure" : "asst.main.todo_rest")}</p>}
      {groupFacts(facts).map((g) =>
        // Several working copies are one thing to tidy up: one line, the copies inside.
        g.kind === "working_copy" && g.facts.length > 1 ? (
          <section key={g.kind}>
            <Folded label={tCount("asst.main.copies", g.facts.length)} facts={g.facts} view={view} reload={reload} />
          </section>
        ) : (
          <section key={g.kind}>
            <h3 className="asstmain-head">
              {kindName(g.kind)} <span className="asstmain-count">{g.facts.length}</span>
            </h3>
            <FactRows facts={g.facts} view={view} reload={reload} />
          </section>
        ),
      )}
      <FoundTodo items={items} view={view} opens={opens} draft={draft} />
      {backlog.length > 0 && (
        <section>
          <Folded label={tCount("asst.main.backlog", backlog.length)} facts={backlog} view={view} reload={reload} />
        </section>
      )}
      {hidden.length + items.hidden.length > 0 && (
        <section>
          <button type="button" className="linklike" aria-expanded={open} onClick={() => setOpen(!open)}>
            {tCount("asst.main.hide.count", hidden.length + items.hidden.length)}
          </button>
          {open && (
            <ul className="asstmain-list">
              {hidden.map((f) => (
                <li key={f.key}>
                  <FactText f={f} />
                  <HiddenNote f={f} view={view} />
                </li>
              ))}
              {items.hidden.map((r) => (
                <li key={r.key + r.version}>
                  <HiddenRecord r={r} view={view} />
                </li>
              ))}
            </ul>
          )}
        </section>
      )}
      {gaps.length > 0 && <Gaps sources={gaps} />}
      {off.length > 0 && <p className="asstmain-faint">{tr("asst.main.sources.off", { names: off.map((s) => sourceName(s.name)).join(tr("asst.main.join")) })}</p>}
    </div>
  );
}

function FactRows({ facts, view, reload }: { facts: Fact[]; view: MainView; reload(): Promise<boolean> }) {
  const tr = useT();
  return (
    <ul className="asstmain-list">
      {facts.map((f) => (
        <li key={f.key}>
          <FactText f={f} />
          <span className="asstmain-faint">
            {tr("asst.main.since", { time: relTime(f.since) })}
            {f.seen === "last" && " · " + tr("asst.main.last_seen", { time: relTime(f.observedAt) })}
          </span>
          <Answer key={f.version} f={f} view={view} reload={reload} />
          <Actions f={f}>
            <HideButtons f={f} view={view} />
          </Actions>
          <TodoStart f={f} view={view} reload={reload} />
        </li>
      ))}
    </ul>
  );
}

/** Rows behind one line. */
function Folded({ label, ...rows }: { label: string; facts: Fact[]; view: MainView; reload(): Promise<boolean> }) {
  return (
    <details className="asstmain-fold">
      <summary>{label}</summary>
      <FactRows {...rows} />
    </details>
  );
}

/** In a list the start is behind a button of its own. Opened, it shows everything at once. */
function TodoStart({ f, view, reload }: { f: Fact; view: MainView; reload(): Promise<boolean> }) {
  const tr = useT();
  const opens = useOpens();
  const [open, setOpen] = useState(false);
  const thread = threadFor(f, view);
  const shown = offerFor(f, view);
  if (!open && !thread) {
    return shown && startPrompt(f, tr) ? (
      <div className="asstmain-actions">
        <Button small icon="play" aria-expanded={false} aria-label={`${tr("asst.main.start.show")}: ${factTitle(f)}`} onClick={() => setOpen(true)}>
          {tr("asst.main.start.show")}
        </Button>
      </div>
    ) : null;
  }
  return <Start key={f.key + f.version} f={f} shown={shown} thread={thread} opens={opens} reload={reload} />;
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
              {[sourceName(s.name), "subject" in g ? g.subject : ""].filter(Boolean).join(" · ")}: {gapWhy([g.reason])}
            </li>
          )),
        )}
      </ul>
    </details>
  );
}

/** The input field opens a conversation of its own with what was typed as its draft, and the member
 *  sends it there. Nothing of the messages above goes with it. */
function Ask({ hidden, rev, running }: { hidden: boolean; rev: number; running: boolean }) {
  const tr = useT();
  const toast = useToast();
  const modSend = useSettings().mirrorSend !== "enter";
  // One draft for each user and tenant: what was written for one is not for another. Without a user it
  // is not stored, since the next one without a name in this browser can be someone else.
  const [draft] = useState(() => (getUser() ? "af.assistant-main-draft." + JSON.stringify([getUser(), getTenant()]) : null));
  // The Console can start before it learns who is signed in. What was typed by then would be nobody's,
  // and gone once the name is there.
  const known = useTenantStore((s) => s.resolved);
  // Stored only as the member types and cleared only where it is handed over. An effect that writes
  // what is shown, as useDraft has, could put an old state over what another tab wrote meanwhile.
  const [text, setText] = useState(() => readDraft(draft));
  const [busy, setBusy] = useState(false);
  const here = useRef(false);
  useEffect(() => {
    here.current = true;
    return () => {
      here.current = false;
    };
  }, []);
  // Another tab shows the same draft, and one of them handed it to a chat (or emptied it). The news
  // can come late, when something else is stored by then: that is taken over and not wiped.
  const asking = useRef<{ text: string; given: boolean } | null>(null);
  useEffect(() => {
    const gone = (e: StorageEvent) => {
      if (!draft || e.key !== draft || e.newValue !== null) return;
      if (asking.current && asking.current.text === e.oldValue) asking.current.given = true;
      setText((now) => (now === e.oldValue ? readDraft(draft) : now));
    };
    window.addEventListener("storage", gone);
    return () => window.removeEventListener("storage", gone);
  }, [draft]);
  const ready = known && running && !busy && !!text.trim();
  const submit = async (e?: FormEvent) => {
    e?.preventDefault();
    if (!ready) return;
    setBusy(true);
    const mine = (asking.current = { text, given: false });
    // The conversation and the draft stay with whom they are of, and a closed pane opens nothing.
    // Nor is a text asked twice that another tab handed over meanwhile.
    const wanted = () => getFoldScopeRev() === rev && here.current && !mine.given;
    const c = await chatCreate(AF_ASSISTANT_ID).catch(() => null);
    const drop = async () => {
      setBusy(false);
      if (c?.id) await dropUnopened(c, rev);
    };
    if (!wanted()) return drop();
    if (!c?.id) {
      setBusy(false);
      toast(tr("asst.main.ask_failed"));
      return;
    }
    const opened = await openChatAsked(c.id, text, wanted, () => {
      // What was typed meanwhile stays. The chat can have taken this view's place, and a view that is
      // gone no longer writes its draft.
      if (readDraft(draft) === text) clearDraft(draft);
      setText((now) => (now === text ? readDraft(draft) : now));
    });
    if (!opened) return drop();
    setBusy(false);
  };
  const onKey = (e: KeyboardEvent) => {
    if (e.key !== "Enter" || e.nativeEvent.isComposing) return;
    if (modSend ? e.ctrlKey || e.metaKey : !e.shiftKey) void submit(e as unknown as FormEvent);
  };
  return (
    <form className="asstmain-ask" hidden={hidden} onSubmit={(e) => void submit(e)}>
      <textarea
        {...NO_AUTOFILL}
        disabled={!known}
        rows={2}
        value={text}
        aria-label={tr("asst.main.ask_label")}
        placeholder={tr(running ? "asst.main.ask_placeholder" : "asst.main.ask_stopped")}
        onChange={(e) => {
          setText(e.target.value);
          saveDraft(draft, e.target.value);
        }}
        onKeyDown={onKey}
      />
      <Button type="submit" icon="comment" disabled={!ready} title={tr("asst.main.ask_hint")}>
        {tr("asst.main.ask")}
      </Button>
    </form>
  );
}
