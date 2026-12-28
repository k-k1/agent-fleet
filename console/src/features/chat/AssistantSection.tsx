// AssistantSection — left-rail home for headless-CLI chat (docs/log/19): a "new" (「＋新規」)
// assistant picker popover (templates stay out of the rail) over the
// conversation history list. Picking an assistant opens a DRAFT — nothing is
// persisted until the first message. Port onto the zustand stores.
import { createPortal } from "react-dom";
import { memo, useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from "react";
import type { MouseEvent as RMouseEvent } from "react";
import { Section } from "../../ui/Section.tsx";
import { Icon } from "../../ui/Icon.tsx";
import { WorkSpinner } from "../../ui/WorkSpinner.tsx";
import { useToast } from "../../ui/ToastProvider.tsx";
import { useConfirm } from "../../ui/ConfirmProvider.tsx";
import { useDismiss } from "../../lib/useDismiss.ts";
import { useCloseOnAnchorScroll } from "../../lib/useCloseOnAnchorScroll.ts";
import { useRetryLoad } from "../../lib/retryLoad.ts";
import { isTransientErr, type ApiError } from "../../core/api/client.ts";
import { getFoldScopeRev } from "../../lib/foldStore.ts";
import { useWorkspaceStore } from "../../core/store/workspace.ts";
import { useTenantStore } from "../../core/store/tenant.ts";
import { useMenuRoving } from "../../lib/useMenuRoving.ts";
import { placeFixed } from "../../lib/placeFixed.ts";
import { useLayoutStore } from "../../layout/store.ts";
import { activeChatId, chatPanes, ordClass, paneCount } from "../../layout/badges.ts";
import { convsOf, useChatStore } from "./store.ts";
import { openChat, openAssistantDraft, convTarget, draftTarget } from "./open.ts";
import { AssistantRow } from "../assistant/AssistantRow.tsx";
import { AssistantModal } from "./AssistantModal.tsx";
import { ConversationMenu, refreshConversations } from "./ConversationMenu.tsx";
import { askUntilLeft, UntilLeft } from "./useLeft.ts";
import { assistantName, assistantDesc, assistantSaveError } from "./assistantI18n.ts";
import { useActiveWorkingSet, convInSet } from "../../lib/workingSetsStore.ts";
import { useT } from "../../lib/i18n/index.ts";
import {
  chatList,
  assistantList,
  assistantCreate,
  assistantUpdate,
  assistantDelete,
} from "./api.ts";
import type { ConversationMeta } from "../../types/chat.ts";
import type { Assistant, AssistantInput } from "../../types/assistant.ts";

export const AssistantSection = memo(function AssistantSection() {
  const layout = useLayoutStore((s) => s.layout);
  const setActive = useLayoutStore((s) => s.setActive);
  const openTargetInNew = useLayoutStore((s) => s.openTargetInNew);
  const chatListTick = useChatStore((s) => s.listTick);
  const chatBusy = useChatStore((s) => s.busy);
  const running = useWorkspaceStore((s) => s.state) === "running";
  const tenant = useTenantStore((s) => s.tenant);
  const identityRev = useTenantStore((s) => s.identityRev);
  const multiPane = paneCount(layout) > 1;
  // Which chats are on screen, and which one the focused pane is showing. Ordinal badges
  // stay a split-only affordance, but the open/current marks apply with a single pane too
  // — that's the case where nothing else in the rail said which chat you were talking to.
  const cPanes = chatPanes(layout);
  const currentChat = activeChatId(layout);
  const toast = useToast();
  const askConfirm = useConfirm();
  const tr = useT(); // docs/log/28 P3: re-render builtin assistant names/descriptions on locale switch
  // Conversation metas live in the chat store (not local state) so other surfaces —
  // the markdown conv-slug linkifier — can resolve slugs without mounting this rail.
  const convs = useChatStore((s) => s.convs) ?? [];
  const setConvs = useChatStore((s) => s.setConvs);
  const [assistants, setAssistants] = useState<Assistant[]>([]);
  const [editing, setEditing] = useState<Assistant | null>(null);
  const [creating, setCreating] = useState(false);
  const [pickerOpen, setPickerOpen] = useState(false);
  const pickerRef = useRef<HTMLDivElement>(null);
  const pickerMenuRef = useRef<HTMLDivElement>(null);
  const [menu, setMenu] = useState<{ x: number; y: number; a: Assistant } | null>(null);
  const menuRef = useRef<HTMLUListElement>(null);
  // Right-click / ⋯ menu for a conversation row. The menu itself is the shared
  // ConversationMenu (also opened from a chat tab); `open` is cleared on close rather than
  // dropping the state so the rename dialog it owns stays mounted.
  const [convMenu, setConvMenu] = useState<{ x: number; y: number; c: ConversationMeta; row: HTMLElement | null; anchor?: DOMRect; open: boolean } | null>(null);

  const refresh = useCallback(() => {
    // An answer asked under the previous user or tenant must not repopulate what the change emptied.
    const started = getFoldScopeRev();
    refreshConversations();
    assistantList()
      .then((r) => {
        if (getFoldScopeRev() === started) setAssistants(r.assistants || []);
      })
      .catch(() => {});
  }, []);
  // The list is proxied to the agent, so right after a workspace start it is unreachable and
  // answers {error: http_5xx} — api() resolves that instead of throwing, so the .catch above
  // does not see it. Unlike the other left-rail sections this one has no poller, so treating a
  // transient answer as empty pinned the "no chats yet" text until the next listTick. A
  // transient failure while running is retried with backoff; while stopped (the same 502) the
  // empty result is final. The chatListTick dep re-fetches when a draft becomes a real thread.
  useRetryLoad(
    async (signal) => {
      const started = getFoldScopeRev();
      const [c, a] = await Promise.all([chatList().catch(() => null), assistantList().catch(() => null)]);
      // The scope changes before the effect that aborts this load has run.
      if (signal.aborted || getFoldScopeRev() !== started) return true;
      const stalled = (r: unknown) => r === null || isTransientErr(r); // a throw (network drop) is transient too
      if (running && (stalled(c) || stalled(a))) return false; // agent still booting — retry
      // An answer that is not a good list (an error body, an empty 200) is not "no conversations".
      // While running the list already held stays; while stopped the rail shows none, and the list
      // goes back to "not loaded" so that nothing reads an empty one as fact once the workspace is up.
      const list = convsOf(c);
      if (list) setConvs(list);
      else if (!running) useChatStore.setState({ convs: null });
      setAssistants(a?.assistants || []);
      return true;
    },
    // tenant: the chat list and the assistants are the workspace's, and a switch between two
    // running workspaces bumps neither of the first two. identityRev: the same for another user.
    [chatListTick, running, tenant, identityRev],
  );
  // The assistants are local state: drop the previous owner's until the load above answers.
  // (The conversation list is the store's, which empties itself.)
  useEffect(() => setAssistants([]), [tenant, identityRev]);

  useDismiss([pickerRef, pickerMenuRef], pickerOpen, () => setPickerOpen(false));
  useCloseOnAnchorScroll(pickerRef, pickerOpen, () => setPickerOpen(false));
  // Anchor the popover below the new-chat button, viewport-clamped.
  useLayoutEffect(() => {
    const el = pickerMenuRef.current;
    const anchor = pickerRef.current;
    if (!pickerOpen || !el || !anchor) return;
    el.style.position = "fixed";
    el.style.right = "auto";
    const a = anchor.getBoundingClientRect();
    placeFixed(el, a.right - el.offsetWidth, a.bottom + 4, pickerRef.current?.closest<HTMLElement>(".app-rail"));
  }, [pickerOpen]);

  const openMenu = (e: RMouseEvent, a: Assistant) => {
    e.preventDefault();
    e.stopPropagation();
    setPickerOpen(false);
    setMenu({ x: e.clientX, y: e.clientY, a });
  };
  useDismiss(menuRef, !!menu, () => setMenu(null));
  useMenuRoving(menuRef, !!menu);
  // Opened from a picker row, which is gone by then: the menu belongs to the new-chat button.
  useCloseOnAnchorScroll(pickerRef, !!menu, () => setMenu(null));
  const convRowRef = useRef<HTMLElement | null>(null);
  convRowRef.current = convMenu?.row ?? null;
  useCloseOnAnchorScroll(convRowRef, !!convMenu?.open, () => setConvMenu((m) => (m ? { ...m, open: false } : m)));
  // Clamped every render (no deps): the JSX re-applies the raw cursor coords as
  // inline style on re-renders, which would undo a one-shot clamp near the
  // viewport edge.
  useLayoutEffect(() => {
    if (menu && menuRef.current) placeFixed(menuRef.current, menu.x, menu.y);
  });
  const runMenu = (fn: () => void) => {
    setMenu(null);
    fn();
  };

  const openConvMenu = (e: RMouseEvent, c: ConversationMeta) => {
    e.preventDefault();
    e.stopPropagation();
    setConvMenu({ x: e.clientX, y: e.clientY, c, row: e.currentTarget.closest("li"), open: true });
  };
  // ⋯ kebab: anchor the menu under the button (right-aligned) rather than at a
  // cursor point, so touch users get a two-step delete instead of a mis-tappable
  // trash button.
  const openConvMenuBtn = (e: RMouseEvent, c: ConversationMeta) => {
    e.preventDefault();
    e.stopPropagation();
    const r = e.currentTarget.getBoundingClientRect();
    setConvMenu({ x: r.left, y: r.bottom + 2, c, row: e.currentTarget.closest("li"), anchor: r, open: true });
  };

  // Only started threads are listed — a draft is never persisted (docs/log/19).
  // Working group (docs/log/52): scope the list to the active group's conversations.
  const wset = useActiveWorkingSet();
  const startedConvs = useMemo(
    () => convs.filter((c) => c.message_count > 0 && (!wset || convInSet(wset, c.id))),
    [convs, wset],
  );

  const byId = useMemo(() => {
    const m: Record<string, Assistant> = {};
    for (const a of assistants) m[a.id] = a;
    return m;
  }, [assistants]);

  const startChat = (a: Assistant) => openAssistantDraft(a.id);

  const saveAssistant = async (input: AssistantInput) => {
    // apiJSON resolves a server error as {error} rather than throwing. Treating that as
    // success would close the modal and lose what was typed (the persona, …), so a failure is
    // toasted and re-thrown, leaving AssistantModal open. An assistant_* refusal (validation,
    // not found, built-in) says why in its localized err.<code>.
    const res = await (editing ? assistantUpdate(editing.id, input) : assistantCreate(input)).catch(() => null);
    if (!res || (res as { error?: unknown }).error) {
      const err = (res as { error?: ApiError & { integration?: string } } | null)?.error;
      toast(assistantSaveError(err, editing ? tr("asst.update_failed") : tr("asst.create_failed")));
      throw new Error("assistant save failed");
    }
    refresh();
  };

  const deleteAssistant = async (a: Assistant) => {
    const ok = await askUntilLeft(askConfirm, {
      title: tr("asst.delete_assistant"),
      body: tr("asst.delete_confirm", { name: a.name }),
      confirmLabel: tr("asst.delete"),
      danger: true,
    });
    if (!ok) return;
    try {
      // raw() resolves even on an HTTP error, so without checking res.ok a failure would be
      // silent.
      const res = await assistantDelete(a.id);
      if (!res.ok) {
        toast(tr("asst.delete_failed"));
        return;
      }
      refresh();
    } catch {
      toast(tr("asst.delete_failed"));
    }
  };

  const actions = (
    <div className="assistant-picker-wrap" ref={pickerRef}>
      <button
        type="button"
        className="ui-btn ui-btn-ghost ui-iconbtn"
        title={tr("asst.new_chat")}
        onClick={() => setPickerOpen((o) => !o)}
      >
        <Icon name="add" />
      </button>
      {pickerOpen &&
        createPortal(
          <div className="ui-menu assistant-picker" ref={pickerMenuRef} role="menu" onMouseDown={(e) => e.stopPropagation()}>
            <div className="assistant-picker-label">{tr("asst.new_chat")}</div>
            {assistants.map((a) => (
              <div key={a.id} className="assistant-picker-row">
                <button
                  type="button"
                  className="ui-menu-item assistant-picker-open"
                  title={assistantDesc(a) || assistantName(a)}
                  onClick={(e) => {
                    setPickerOpen(false);
                    if (e.ctrlKey || e.metaKey) openTargetInNew(draftTarget(a.id));
                    else startChat(a);
                  }}
                  onMouseDown={(e) => e.button === 1 && e.preventDefault()}
                  onAuxClick={(e) => {
                    if (e.button === 1) {
                      setPickerOpen(false);
                      openTargetInNew(draftTarget(a.id));
                    }
                  }}
                  onContextMenu={(e) => openMenu(e, a)}
                >
                  <Icon name={a.icon || "comment-discussion"} className="assistant-ic" />
                  <span className="chat-open-title">{assistantName(a)}</span>
                  {a.builtin && <span className="assistant-badge">{tr("asst.builtin_badge")}</span>}
                </button>
                {!a.builtin && (
                  <>
                    <button
                      type="button"
                      className="ui-btn ui-btn-ghost ui-iconbtn"
                      title={tr("asst.edit")}
                      onClick={() => {
                        setPickerOpen(false);
                        setEditing(a);
                      }}
                    >
                      <Icon name="edit" />
                    </button>
                    <button
                      type="button"
                      className="ui-btn ui-btn-ghost ui-iconbtn"
                      title={tr("asst.delete")}
                      onClick={() => {
                        setPickerOpen(false);
                        void deleteAssistant(a);
                      }}
                    >
                      <Icon name="trash" />
                    </button>
                  </>
                )}
              </div>
            ))}
            <div className="ui-menu-sep" aria-hidden="true" />
            <button
              type="button"
              className="ui-menu-item assistant-picker-open"
              onClick={() => {
                setPickerOpen(false);
                setCreating(true);
              }}
            >
              <Icon name="add" className="assistant-ic" />
              <span className="chat-open-title">{tr("asst.create_assistant")}</span>
            </button>
          </div>,
          document.body,
        )}
    </div>
  );

  return (
    <>
      <Section id="assistant" icon="comment-discussion" title={tr("asst.section_title")} count={startedConvs.length} actions={actions}>
        <AssistantRow />
        {startedConvs.length === 0 ? (
          <div className="section-empty">{tr("asst.empty")}</div>
        ) : (
          <ul className="sess-list">
            {startedConvs.map((c) => {
              const a = c.assistant_id ? byId[c.assistant_id] : undefined;
              const opens = cPanes.get(c.id);
              const current = currentChat === c.id;
              return (
                <li
                  key={c.id}
                  className={"chat-row" + (opens?.length ? " is-open" : "") + (current ? " chat-row--active" : "")}
                >
                  <button
                    type="button"
                    className="chat-open"
                    aria-current={current ? "true" : undefined}
                    title={`${c.title}\n${c.slug ? `slug: ${c.slug}\n` : ""}ID: ${c.id}`}
                    onClick={(e) => (e.ctrlKey || e.metaKey ? openTargetInNew(convTarget(c.id)) : openChat(c.id))}
                    onMouseDown={(e) => e.button === 1 && e.preventDefault()}
                    onAuxClick={(e) => e.button === 1 && openTargetInNew(convTarget(c.id))}
                    onContextMenu={(e) => openConvMenu(e, c)}
                  >
                    {/* Same row language as the session rows: a tinted leading
                        icon square + an icon-only state chip (text in tooltip). */}
                    <span className="sess-kic chat-kic">
                      <Icon name={a?.icon || "comment"} />
                    </span>
                    <span className="chat-open-title">{c.title}</span>
                    {c.message_count > 0 && <span className="chat-open-meta">{c.message_count}</span>}
                    {/* Deletion-lock key badge (docs/log/45) — same vocabulary as a session row. */}
                    {c.locked && <Icon name="lock" className="sess-lock" title={tr("asst.locked_hint")} />}
                    {chatBusy[c.id] ? (
                      <span className="session-state session-state--working mini" title={tr("asst.in_progress")}>
                        <WorkSpinner seed={c.id} />
                      </span>
                    ) : (
                      <span className="session-state session-state--on mini" title={tr("asst.waiting")}>
                        <Icon name="check" />
                      </span>
                    )}
                  </button>
                  {multiPane && opens?.length ? (
                    <span className="sess-ords">
                      {opens.map((o) => (
                        <button
                          key={o.id}
                          type="button"
                          className={"rail-ord " + ordClass(o.ordinal)}
                          title={tr("asst.focus_pane", { n: o.ordinal })}
                          onClick={(e) => {
                            e.stopPropagation();
                            setActive(o.id);
                          }}
                        >
                          {o.ordinal}
                        </button>
                      ))}
                    </span>
                  ) : null}
                  <span className="chat-actions">
                    <button type="button" className="chat-menu-btn" title={tr("srow.menu")} aria-haspopup="menu" onClick={(e) => openConvMenuBtn(e, c)}>
                      <Icon name="ellipsis" />
                    </button>
                  </span>
                </li>
              );
            })}
          </ul>
        )}
        {menu && (
          <UntilLeft onLeft={() => setMenu(null)}>
            {createPortal(
              <ul className="ui-menu" ref={menuRef} style={{ left: menu.x, top: menu.y }} role="menu" onMouseDown={(e) => e.stopPropagation()}>
                <li>
                  <button type="button" className="ui-menu-item" onClick={() => runMenu(() => startChat(menu.a))}>
                    <Icon name="comment" /> {tr("asst.new_chat")}
                  </button>
                </li>
                <li>
                  <button type="button" className="ui-menu-item" onClick={() => runMenu(() => openTargetInNew(draftTarget(menu.a.id), true))}>
                    <Icon name="split-horizontal" /> {tr("asst.open_new_pane")}
                  </button>
                </li>
                {!menu.a.builtin && (
                  <>
                    <li className="ui-menu-sep" aria-hidden="true" />
                    <li>
                      <button type="button" className="ui-menu-item" onClick={() => runMenu(() => setEditing(menu.a))}>
                        <Icon name="edit" /> {tr("asst.edit")}
                      </button>
                    </li>
                    <li>
                      <button type="button" className="ui-menu-item danger" onClick={() => runMenu(() => void deleteAssistant(menu.a))}>
                        <Icon name="trash" /> {tr("asst.delete")}
                      </button>
                    </li>
                  </>
                )}
              </ul>,
              document.body,
            )}
          </UntilLeft>
        )}
      </Section>

      {(creating || editing) && (
        <UntilLeft
          onLeft={() => {
            setCreating(false);
            setEditing(null);
          }}
        >
          <AssistantModal
            initial={editing}
            onClose={() => {
              setCreating(false);
              setEditing(null);
            }}
            onSave={saveAssistant}
          />
        </UntilLeft>
      )}
      {convMenu && (
        <UntilLeft onLeft={() => setConvMenu(null)}>
          <ConversationMenu
            c={convMenu.c}
            open={convMenu.open}
            place={(el) => {
              const bounds = el.closest<HTMLElement>(".app-rail");
              if (convMenu.anchor) placeFixed(el, convMenu.anchor.right - el.offsetWidth, convMenu.anchor.bottom + 2, bounds);
              else placeFixed(el, convMenu.x, convMenu.y, bounds);
            }}
            onClose={() => setConvMenu((m) => (m ? { ...m, open: false } : m))}
          />
        </UntilLeft>
      )}
    </>
  );
});
