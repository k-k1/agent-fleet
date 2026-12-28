import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { flushSync } from "react-dom";
import {
  getEditableFile,
  putFile,
  suggestEdit,
  type EditableFile,
  type FileProbeResult,
  type PutFileResult,
} from "./api.ts";
import {
  CLEAN_PHASES,
  acceptUnknownRisk,
  adoptRemote,
  applySuggestion,
  beginSave,
  classifyUnknownRemote,
  conflictFound,
  conflictUnavailable,
  createRemoteSnapshot,
  createFileEditorModel,
  discardToBase,
  editBuffer,
  followExternal,
  observeExternal,
  observeUnknown,
  prepareUnknownResave,
  saveFailed,
  saveStateUnknown,
  saveSucceeded,
  setSuggestion,
  startManualMerge,
  type FileEditorModel,
  type RemoteSnapshot,
  type SaveSnapshot,
} from "./model.ts";
import {
  checkSuggestion,
  suggestWindows,
  SUGGEST_MAX_INSTRUCTION_BYTES,
  type EditRange,
  type EditSuggestionEnvelope,
} from "./suggest.ts";
import { RecoveryCoordinator } from "./recovery.ts";
import {
  notifyDirtyEditorChanged,
  registerDirtyEditor,
} from "./dirtyRegistry.ts";
import { errText } from "../../core/api/client.ts";
import { useTenantStore } from "../../core/store/tenant.ts";
import { currentBufferOwner, foreignBufferText, nameBufferOwner, type BufferOwner } from "./bufferOwner.ts";

/** Where the buffer's text comes from and goes to. `path` is the pane's identity for the thing
 *  edited (a file path for the default adapter, any stable key for another).
 *
 *  Contract the model enforces, which the adapter must meet:
 *  - `revision` is `revisionOf(content)` (`sha256:` plus the content hash), never an ETag or a
 *    counter: the model compares it with the hash of the buffer. A store with its own CAS token
 *    keeps the mapping inside the adapter.
 *  - A save on a stale base answers `{ok:false, status:409, error:{code:"revision_conflict"}}`,
 *    which starts the conflict flow (it then calls `load`).
 *  - A save whose outcome is unknown (the store may have committed) must throw, or answer
 *    `write_state_unknown` / an `http_5xx` code; any other `ok:false` is a confirmed failure and
 *    the buffer is kept against the old base without re-reading. */
export interface FileEditorIO {
  /** The buffer may be dropped while a save's outcome cannot be confirmed (the member is asked
   *  first): for a store whose saves of this text are refused if it had landed. */
  discardUnconfirmed?: boolean;
  load(path: string): Promise<EditableFile>;
  save(path: string, content: string, baseRevision: string): Promise<PutFileResult>;
}

/** Working-copy files through the file API; what every caller without an adapter gets. The
 *  calls are made through the imports at call time, never captured. */
export const fileEditorIO: FileEditorIO = {
  load: (path) => getEditableFile(path),
  save: (path, content, baseRevision) => putFile(path, content, baseRevision),
};

interface InitialEditableFile {
  path: string;
  content: string;
  revision: string;
}

// The buffer of one view on one file, kept outside React. A tabbed cell renders only its
// selected view, so switching tabs unmounts the editor; held in component state, unsaved work
// would go with it, and so would its dirty-registry entry, leaving close / reload / logout
// unguarded. A slot outlives its hook while it is dirty or saving: its single registry entry
// keeps the guards on it, their save / discard run on it, and a remount on the same view and
// file picks it up as it stands, a save still in flight included. Idle and unmounted, it is
// dropped.
interface EditorSlot {
  /** "" for the placeholder a hook holds while it has no editable file. */
  key: string;
  path: string;
  model: { current: FileEditorModel | null };
  /** Whose unsaved text the buffer holds: set by the edit that makes it dirty, null while clean. */
  owner: BufferOwner | null;
  saving: { current: Promise<boolean> | null };
  mergeMine: { current: string | null };
  recovery: RecoveryCoordinator;
  mounted: number;
  listeners: Set<(model: FileEditorModel | null) => void>;
  /** Save / discard bound to this slot and to `io`, whatever a hook points at: they serve the
   *  close / reload guards after the hook unmounted or moved to another memory. */
  api: { save(): Promise<boolean>; discard(signal?: AbortSignal): Promise<boolean> } | null;
  /** The adapter this slot was opened with (the latest mounted hook's), for the guard's calls. */
  io: FileEditorIO | null;
  unregister: (() => void) | null;
}

const slots = new Map<string, EditorSlot>();
const slotKey = (paneId: string, path: string) => `${paneId}\u0000${path}`;
useTenantStore.subscribe(() => {
  for (const slot of slots.values()) if (slot.owner) slot.owner = nameBufferOwner(slot.owner);
});

function newSlot(key: string, path: string, model: FileEditorModel | null): EditorSlot {
  return {
    key,
    path,
    model: { current: model },
    owner: null,
    saving: { current: null },
    mergeMine: { current: null },
    recovery: new RecoveryCoordinator(),
    mounted: 0,
    listeners: new Set(),
    api: null,
    io: null,
    unregister: null,
  };
}

/** The slot a render should use. Found slots are reused; a new one enters the map only when a
 *  hook mounts on it, so a render that never commits leaves nothing behind. */
function slotFor(paneId: string, initial: InitialEditableFile | null): EditorSlot {
  if (!initial) return newSlot("", "", null);
  const key = slotKey(paneId, initial.path);
  return slots.get(key) ?? newSlot(key, initial.path, createFileEditorModel(paneId, initial.path, initial.content, initial.revision));
}

function releaseIfIdle(slot: EditorSlot): void {
  if (!slot.key || slot.mounted > 0 || slot.model.current?.dirty || slot.saving.current) return;
  if (slots.get(slot.key) === slot) slots.delete(slot.key);
  slot.recovery.invalidate();
  slot.unregister?.();
  slot.unregister = null;
}

/** The unsaved buffer a pane holds for `path`, shaped as the file it rests on. A caller that can
 *  lose its fetched file (a failed re-read, a retarget) passes this to the hook instead of
 *  `null`: a hook that leaves a slot with unsaved work and no older mount behind it leaves the
 *  close / reload guards with nothing that can save or discard it. The revision is the buffer's
 *  base, so the hook sees no external change in it. */
export function heldEditorBuffer(paneId: string, path: string): InitialEditableFile | null {
  const model = slots.get(slotKey(paneId, path))?.model.current;
  return model?.dirty ? { path, content: model.content, revision: model.baseDiskRevision } : null;
}

/** Why the unsaved buffer a pane holds for `path` cannot be saved as the member signed in now; ""
 *  when it can. */
export const bufferRefusal = (paneId: string, path: string): string => foreignBufferText(slots.get(slotKey(paneId, path))?.owner ?? null);

/** Test hook. */
export function clearEditorSlotsForTests(): void {
  for (const slot of slots.values()) slot.unregister?.();
  slots.clear();
}

/** A ref-shaped view onto one field of the hook's current slot. The hook's callbacks read
 *  their buffer through these, so an unmounted hook's save still lands in the slot it ran on. */
function slotField<T>(slotRef: { current: EditorSlot }, field: (slot: EditorSlot) => { current: T }): { current: T } {
  return {
    get current() {
      return field(slotRef.current).current;
    },
    set current(value: T) {
      field(slotRef.current).current = value;
    },
  };
}

const isCleanForFollow = (model: FileEditorModel): boolean =>
  !model.dirty && CLEAN_PHASES.includes(model.phase);

// Identifier for a suggestion request (docs/log/44 §4.1 requestId). It only has to
// identify which response to merge where, so a counter monotonic within the session is
// enough.
let suggestSeq = 0;

function remoteFromFile(
  file: Awaited<ReturnType<typeof getEditableFile>>,
  fetchedAt = Date.now(),
): RemoteSnapshot {
  return createRemoteSnapshot(
    file.path,
    file.content,
    file.revision,
    fetchedAt,
  );
}

export function useFileEditor(paneId: string, initial: InitialEditableFile | null, io: FileEditorIO = fileEditorIO) {
  // Read at call time: the guards' save / discard outlive a render and must use the adapter of
  // the hook that registered them, not the one of the render that created the callback.
  const ioRef = useRef(io);
  ioRef.current = io;
  const initialPath = initial?.path;
  // Keyed on the path, not the object: a refetch of the same file keeps the buffer.
  // eslint-disable-next-line react-hooks/exhaustive-deps
  const slot = useMemo(() => slotFor(paneId, initial), [paneId, initialPath]);
  const slotRef = useRef(slot);
  slotRef.current = slot;
  const [model, setReactModel] = useState<FileEditorModel | null>(() => slot.model.current);
  const [refs] = useState(() => ({
    model: slotField(slotRef, (s) => s.model),
    saving: slotField(slotRef, (s) => s.saving),
    mergeMine: slotField(slotRef, (s) => s.mergeMine),
    recovery: { get current() { return slotRef.current.recovery; } },
  }));
  const modelRef = refs.model;
  const savingRef = refs.saving;
  const mergeMineRef = refs.mergeMine;
  const recoveryRef = refs.recovery;

  // Writes into a given slot. A save and its recoveries run on the slot the save started on,
  // never on whichever slot the hook points at when the answer arrives: a pane that went to
  // another memory and back would otherwise leave this one in `saving` for good.
  const setModelOn = useCallback((target: EditorSlot, next: FileEditorModel) => {
    // Kept while the buffer stays dirty, whoever types into it next.
    if (!next.dirty) target.owner = null;
    else if (!target.model.current?.dirty) target.owner = currentBufferOwner();
    target.model.current = next;
    notifyDirtyEditorChanged();
    for (const listener of target.listeners) listener(next);
    // Unmounted, this is the guard's save / discard, or a save that outlived the view.
    releaseIfIdle(target);
  }, []);
  const setModel = useCallback((next: FileEditorModel) => setModelOn(slotRef.current, next), [setModelOn]);
  // For a model whose content did not come from the editor surface (a follow, a discard, the
  // remote side of a conflict, a suggestion applied without a surface). It has to reach the surface before this returns: input that lands
  // between the two is typed into the old text but recorded on the new base revision, so a save
  // passes the revision check and overwrites the change that was being taken in.
  const replaceModelOn = useCallback(
    (target: EditorSlot, next: FileEditorModel) => flushSync(() => setModelOn(target, next)),
    [setModelOn],
  );

  const runConflictRecovery = useCallback((owner: EditorSlot, io: FileEditorIO): Promise<void> => {
    const current = owner.model.current;
    if (!current) return Promise.resolve();
    const path = current.path;
    const baseDiskRevision = current.baseDiskRevision;
    return owner.recovery.run(
      `conflict:${path}:${baseDiskRevision}`,
      async () => {
        try {
          const remote = remoteFromFile(await io.load(path));
          if (remote.path !== path) throw new Error("path mismatch");
          return { ok: true as const, remote };
        } catch (error) {
          return { ok: false as const, message: String(error) };
        }
      },
      (result) => {
        const latest = owner.model.current;
        if (
          !latest ||
          latest.path !== path ||
          latest.baseDiskRevision !== baseDiskRevision ||
          !["saving", "conflict", "conflict_remote_unavailable"].includes(latest.phase)
        ) return;
        setModelOn(
          owner,
          result.ok
            ? conflictFound(latest, result.remote)
            : conflictUnavailable(latest, result.message),
        );
      },
    );
  }, [setModelOn]);
  const recoverConflict = useCallback((): Promise<void> => runConflictRecovery(slotRef.current, ioRef.current), [runConflictRecovery]);

  const runUnknownRecovery = useCallback((owner: EditorSlot, io: FileEditorIO, snapshot?: SaveSnapshot): Promise<void> => {
    const current = owner.model.current;
    const sent = snapshot || current?.saveSnapshot;
    if (!current || !sent) return Promise.resolve();
    const path = current.path;
    const snapshotKey = [
      sent.bufferGeneration,
      sent.bufferRevision,
      sent.baseDiskRevision,
    ].join(":");
    return owner.recovery.run(
      `unknown:${path}:${snapshotKey}`,
      async () => {
        try {
          const remote = remoteFromFile(await io.load(path));
          if (remote.path !== path) throw new Error("path mismatch");
          return { ok: true as const, remote };
        } catch (error) {
          return { ok: false as const, message: String(error) };
        }
      },
      (result) => {
        const latest = owner.model.current;
        const latestSnapshot = latest?.saveSnapshot;
        if (
          !latest ||
          latest.path !== path ||
          !latestSnapshot ||
          latestSnapshot.path !== sent.path ||
          latestSnapshot.bufferGeneration !== sent.bufferGeneration ||
          latestSnapshot.bufferRevision !== sent.bufferRevision ||
          latestSnapshot.baseDiskRevision !== sent.baseDiskRevision
        ) return;
        setModelOn(
          owner,
          observeUnknown(
            latest,
            result.ok
              ? classifyUnknownRemote(sent, result.remote)
              : { kind: "unavailable", message: result.message },
          ),
        );
      },
    );
  }, [setModelOn]);
  const recoverUnknown = useCallback(
    (snapshot?: SaveSnapshot): Promise<void> => runUnknownRecovery(slotRef.current, ioRef.current, snapshot),
    [runUnknownRecovery],
  );

  const saveOn = useCallback(async (owner: EditorSlot, io: FileEditorIO): Promise<boolean> => {
    if (owner.saving.current) return owner.saving.current;
    const current = owner.model.current;
    if (!current || !current.dirty) return true;
    let saving: FileEditorModel;
    let snapshot: SaveSnapshot;
    try {
      [saving, snapshot] = beginSave(current);
    } catch {
      return false;
    }
    // Asked with no wait before the send, and here rather than in an adapter: every route that saves
    // (a button, a shortcut, a guard, a resave) ends here.
    const foreign = foreignBufferText(owner.owner);
    if (foreign) {
      setModelOn(owner, saveFailed(current, foreign));
      return false;
    }
    setModelOn(owner, saving);
    // `io` is the adapter of the memory this save is for: the hook may point at another one by the
    // time a recovery read is needed, and that adapter would read the wrong thing.
    const operation = (async () => {
      try {
        const result = await io.save(snapshot.path, snapshot.content, snapshot.baseDiskRevision);
        // The outcome lands on the slot the save started on, whatever the hook points at now.
        if (result.ok) {
          try {
            if (result.path !== snapshot.path) throw new Error("save response path mismatch");
            const next = saveSucceeded(owner.model.current!, snapshot, result.revision);
            if (!next.dirty) owner.mergeMine.current = null;
            setModelOn(owner, next);
          } catch (error) {
            setModelOn(owner, saveStateUnknown(owner.model.current!, snapshot, String(error)));
            await runUnknownRecovery(owner, io, snapshot);
          }
        } else if (result.status === 409 && result.error.code === "revision_conflict") {
          await runConflictRecovery(owner, io);
        } else if (
          result.error.code === "write_state_unknown" ||
          /^http_5\d\d$/.test(result.error.code)
        ) {
          setModelOn(owner, saveStateUnknown(owner.model.current!, snapshot, result.error.message));
          await runUnknownRecovery(owner, io, snapshot);
        } else {
          setModelOn(owner, saveFailed(owner.model.current!, errText(result.error)));
        }
      } catch (error) {
        // A thrown transport failure may have lost a response after the Agent
        // committed the rename. It is never treated as an ordinary failed save.
        setModelOn(owner, saveStateUnknown(owner.model.current!, snapshot, String(error)));
        await runUnknownRecovery(owner, io, snapshot);
      }
      return !owner.model.current?.dirty;
    })();
    owner.saving.current = operation;
    try {
      return await operation;
    } finally {
      owner.saving.current = null;
      releaseIfIdle(owner);
    }
  }, [runConflictRecovery, runUnknownRecovery, setModelOn]);
  const save = useCallback((): Promise<boolean> => saveOn(slotRef.current, ioRef.current), [saveOn]);

  // An edit of one part of the buffer passes a function: it gets the buffer as it is now, which a
  // render's `model` lags while an earlier edit is waiting to be rendered.
  const edit = useCallback((change: string | ((current: string) => string)) => {
    const current = modelRef.current;
    if (!current) return;
    const content = typeof change === "function" ? change(current.content) : change;
    if (current.content === content) return;
    setModel(editBuffer(current, content));
  }, [setModel]);

  const discardOn = useCallback(async (owner: EditorSlot, io: FileEditorIO, signal?: AbortSignal): Promise<boolean> => {
    const requested = owner.model.current;
    if (!requested) return true;
    if (signal?.aborted) return false;
    const path = requested.path;

    try {
      // A PUT cannot be cancelled after the Agent may have committed its rename.
      // Wait for its complete save/recovery path before choosing the disk-backed
      // discard target. The waits themselves are cancellable: when the guard
      // request aborts (Back/cancel while this discard is pending), the
      // navigation was already refused, so the buffer must never be cleaned.
      if (owner.saving.current) await owner.saving.current;
      if (signal?.aborted) return false;
      let current = owner.model.current;
      if (!current || current.path !== path) return false;

      if (
        current.phase === "save_state_unknown" &&
        (!current.unknownObservation || current.unknownObservation.kind === "unavailable")
      ) {
        await runUnknownRecovery(owner, io);
      } else if (current.phase === "conflict_remote_unavailable") {
        await runConflictRecovery(owner, io);
      }
      if (signal?.aborted) return false;
      current = owner.model.current;
      if (!current || current.path !== path) return false;

      // Another discard of the same buffer waited on the same save / read and finished first:
      // the buffer is already clean, which is what this one was asked for.
      if (!current.dirty && current.bufferGeneration !== requested.bufferGeneration) return true;
      // Text typed while the saves and reads above were out is newer than the decision to drop
      // the buffer: it stays, and the guard / button answers "not discarded".
      if (current.bufferGeneration !== requested.bufferGeneration || current.bufferRevision !== requested.bufferRevision) return false;

      owner.mergeMine.current = null;
      replaceModelOn(owner, discardToBase(current, !!io.discardUnconfirmed));
      return true;
    } catch {
      // Without a verified live snapshot, marking the buffer clean would invent
      // a disk base. Keep the guard open so the user can retry or cancel.
      return false;
    }
  }, [runConflictRecovery, runUnknownRecovery, replaceModelOn]);
  const discard = useCallback((signal?: AbortSignal): Promise<boolean> => discardOn(slotRef.current, ioRef.current, signal), [discardOn]);

  useEffect(() => {
    slot.io = io;
  }, [slot, io]);

  // Bound to this slot and its adapter, never to the hook's current pointer: when the hook moves
  // to another memory (or unmounts) a failed save or text added after a send must still be
  // savable / discardable from the guard.
  useEffect(() => {
    slot.api = {
      save: () => saveOn(slot, slot.io ?? ioRef.current),
      discard: (signal) => discardOn(slot, slot.io ?? ioRef.current, signal),
    };
  }, [slot, saveOn, discardOn]);

  useEffect(() => {
    const listener = (next: FileEditorModel | null) => setReactModel(next);
    slot.listeners.add(listener);
    setReactModel(slot.model.current);
    if (!slot.key) return () => {
      slot.listeners.delete(listener);
    };
    if (!slots.has(slot.key)) slots.set(slot.key, slot);
    slot.mounted++;
    if (!slot.unregister) {
      slot.unregister = registerDirtyEditor({
        paneId,
        key: slot.key,
        label: slot.path,
        isDirty: () => !!slot.model.current?.dirty,
        refusal: () => foreignBufferText(slot.owner),
        save: () => slot.api?.save() ?? Promise.resolve(!slot.model.current?.dirty),
        discard: (signal) => slot.api?.discard(signal) ?? false,
      });
    }
    // Back on a buffer kept while the view was away: the file may have moved on since. Same
    // advisory a probe would raise, from the copy the view has just fetched.
    const current = slot.model.current;
    if (initial && current?.dirty && !slot.saving.current && initial.revision !== current.baseDiskRevision) {
      setModel(observeExternal(current, {
        kind: initial.revision === current.bufferRevision ? "same_as_buffer" : "changed",
        revision: initial.revision,
      }));
    }
    return () => {
      slot.listeners.delete(listener);
      slot.mounted--;
      releaseIfIdle(slot);
    };
    // initial is read once, as the copy this mount fetched.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [slot, paneId, setModel]);

  const resaveUnknown = useCallback(async () => {
    const current = modelRef.current;
    if (!current) return false;
    try {
      setModel(prepareUnknownResave(current));
      return await save();
    } catch {
      return false;
    }
  }, [save, setModel]);

  const riskAccept = useCallback(() => {
    const current = modelRef.current;
    if (current) {
      recoveryRef.current?.invalidate();
      setModel(acceptUnknownRisk(current));
    }
  }, [setModel]);

  const takeRemote = useCallback(() => {
    const current = modelRef.current;
    if (current?.conflict) {
      recoveryRef.current?.invalidate();
      mergeMineRef.current = null;
      replaceModelOn(slotRef.current, adoptRemote(current));
    }
  }, [replaceModelOn]);

  // Clean auto-follow (docs/log/44 §7.4): the probe saw a new disk revision and the
  // buffer holds no edits, so fetch the full body and rebuild the model on it.
  // Returns the fetched file when the model actually followed, so the caller
  // can refresh its own copy of the pane data from the same response.
  const followSeq = useRef(0);
  const followFlight = useRef<{ slot: EditorSlot; key: string; promise: Promise<EditableFile | null> } | null>(null);
  const runFollow = useCallback(async (confirmBase: boolean): Promise<EditableFile | null> => {
    // A follow for another observation supersedes this one: its answer may be older than the one
    // already applied, on the success and on the error side alike.
    const seq = ++followSeq.current;
    // The slot this GET was made for: a pane that went to another file and back has a new clean
    // buffer on the same path, which this GET's answer (either side) must not touch.
    const startSlot = slotRef.current;
    const current = modelRef.current;
    if (!current || savingRef.current || !isCleanForFollow(current)) return null;
    const path = current.path;
    try {
      const file = await ioRef.current.load(path);
      const remote = remoteFromFile(file);
      if (remote.path !== path) return null;
      const latest = modelRef.current;
      // Typing or a save that started while the GET was in flight wins; the
      // next probe re-observes and reports the change as an advisory instead.
      if (!latest || slotRef.current !== startSlot || latest.path !== path || savingRef.current || !isCleanForFollow(latest) || seq !== followSeq.current) return null;
      if (remote.revision === latest.baseDiskRevision) {
        if (latest.externalObservation) setModel(observeExternal(latest, null));
        // The buffer already rests on what was read. Only a caller that asked (an edit form held
        // while the body lags) is told so; the others take a returned file as a follow and
        // refresh their data from it.
        return confirmBase ? file : null;
      }
      replaceModelOn(startSlot, followExternal(latest, remote));
      return file;
    } catch (error) {
      const latest = modelRef.current;
      if (!latest || slotRef.current !== startSlot || latest.path !== path || !isCleanForFollow(latest) || seq !== followSeq.current) return null;
      const code = error instanceof Error ? error.message : "";
      // The full GET can disagree with the probe (§7.5): the file may have
      // become uneditable or vanished in between. Those become advisories;
      // transport failures stay silent and the next trigger retries.
      if (code === "not_file" || code === "http_404") {
        setModel(observeExternal(latest, { kind: "missing" }));
      } else if (
        ["binary", "invalid_utf8", "too_large", "unsupported_newline", "read_only_root", "not_editable"].includes(code)
      ) {
        setModel(observeExternal(latest, { kind: "uneditable", reason: code }));
      }
      return null;
    }
  }, [setModel, replaceModelOn]);
  // The same observation of the same file shares the GET in flight: a slow GET that a periodic probe
  // keeps re-asking must still be allowed to finish.
  const followExternalChange = useCallback(
    (observed: string, observation = "", confirmBase = false): Promise<EditableFile | null> => {
      const key = `${modelRef.current?.path}|${observed}|${observation}|${confirmBase}`;
      const flight = followFlight.current;
      // Of this slot only: a pane that went to another file and back has a new buffer, which must
      // not wait for (and take the answer of) a GET made for the old one.
      if (flight && flight.slot === slotRef.current && flight.key === key) return flight.promise;
      const promise = runFollow(confirmBase);
      followFlight.current = { slot: slotRef.current, key, promise };
      void promise.finally(() => {
        if (followFlight.current?.promise === promise) followFlight.current = null;
      });
      return promise;
    },
    [runFollow],
  );

  // Route one probe observation into the model (docs/log/44 §7.3–§7.5). Advisory
  // by contract: apart from the clean auto-follow, the phase never moves.
  const applyProbeResult = useCallback(
    async (result: FileProbeResult, opts?: { confirmBase?: boolean }): Promise<EditableFile | null> => {
      const current = modelRef.current;
      if (!current || savingRef.current) return null;
      // An observation that needs no GET still outranks a follow GET started earlier: that GET's
      // late answer describes an older moment and must not overwrite it.
      if (result.kind !== "unavailable" && !(result.kind === "revision" && isCleanForFollow(current) && result.revision !== current.baseDiskRevision)) {
        followSeq.current++;
        followFlight.current = null;
      }
      switch (result.kind) {
        case "unavailable":
          return null;
        case "missing":
          setModel(observeExternal(current, { kind: "missing" }));
          return null;
        case "uneditable":
          setModel(observeExternal(current, { kind: "uneditable", reason: result.reason }));
          return null;
        case "boundary":
          setModel(observeExternal(current, { kind: "boundary" }));
          return null;
        case "revision": {
          if (result.revision === current.baseDiskRevision) {
            // The disk matches the buffer's base again (our own save, or an
            // external change that was reverted) — retire any stale advisory.
            if (current.externalObservation) setModel(observeExternal(current, null));
            return null;
          }
          if (isCleanForFollow(current)) return followExternalChange(result.revision, result.observation, opts?.confirmBase);
          setModel(
            observeExternal(current, {
              kind: result.revision === current.bufferRevision ? "same_as_buffer" : "changed",
              revision: result.revision,
            }),
          );
          return null;
        }
      }
    },
    [followExternalChange, setModel],
  );

  // The dirty-side "review the diff" action (「差分を確認」, docs/log/44 §7.3): the
  // user asks to see the external change, so fetch the body and open the ordinary
  // conflict UI. This explicit action — never the probe itself — is what may create
  // Conflict.
  const confirmExternalChange = useCallback(async (): Promise<void> => {
    const current = modelRef.current;
    if (!current || current.phase !== "dirty" || savingRef.current) return;
    const path = current.path;
    try {
      const remote = remoteFromFile(await ioRef.current.load(path));
      if (remote.path !== path) throw new Error("path mismatch");
      const latest = modelRef.current;
      if (!latest || latest.path !== path || latest.phase !== "dirty") return;
      if (remote.revision === latest.bufferRevision) {
        setModel(observeExternal(latest, { kind: "same_as_buffer", revision: remote.revision }));
        return;
      }
      if (remote.revision === latest.baseDiskRevision) {
        setModel(observeExternal(latest, null));
        return;
      }
      setModel(conflictFound(latest, remote));
    } catch (error) {
      const latest = modelRef.current;
      if (!latest || latest.path !== path || latest.phase !== "dirty") return;
      setModel(conflictUnavailable(latest, String(error)));
    }
  }, [setModel]);

  // --- AI edit suggestions (docs/log/44 §4 / Phase 4) ---

  const [suggesting, setSuggesting] = useState(false);
  const suggestReqRef = useRef<string | null>(null);

  /** Generates a suggestion from the selection plus an instruction. On success it lands
   *  in model.suggestion and null is returned; on failure a stable code for display is
   *  returned, never an exception, because a suggestion is advisory. A response is only
   *  accepted after re-validating identity (path/requestId) and the three-way revision
   *  match — if the user typed while it was generating, that is `suggestion_stale`. */
  const requestSuggestion = useCallback(
    async (instruction: string, range: EditRange): Promise<string | null> => {
      const current = modelRef.current;
      if (!current || savingRef.current) return "suggestion_invalid";
      const trimmed = instruction.trim();
      if (
        trimmed === "" ||
        new TextEncoder().encode(trimmed).byteLength > SUGGEST_MAX_INSTRUCTION_BYTES
      ) {
        return "instruction_invalid";
      }
      const { from, to } = range;
      if (!Number.isInteger(from) || !Number.isInteger(to) || from < 0 || to < from || to > current.content.length) {
        return "suggestion_invalid";
      }
      const windows = suggestWindows(current.content, range);
      if (!windows) return "selection_too_large";
      const path = current.path;
      const paneIdAtRequest = current.paneId;
      const sourceRevision = current.bufferRevision;
      const requestId = `suggest-${++suggestSeq}`;
      suggestReqRef.current = requestId;
      setSuggesting(true);
      try {
        const result = await suggestEdit({ path, instruction: trimmed, ...windows });
        // Drop silently a response overtaken by a newer request, a file switch or a reject.
        if (suggestReqRef.current !== requestId) return null;
        const latest = modelRef.current;
        if (!latest || latest.path !== path) return null;
        if (!result.ok) return result.code;
        const envelope: EditSuggestionEnvelope = {
          kind: "edit_suggestion",
          version: 1,
          paneId: paneIdAtRequest,
          filePath: path,
          requestId,
          sourceRevision,
          suggestion: {
            summary: result.summary,
            replacement: result.replacement,
            range,
            baseRevision: sourceRevision,
          },
        };
        const check = checkSuggestion(envelope, latest);
        if (!check.ok) return check.code;
        setModel(setSuggestion(latest, envelope));
        return null;
      } finally {
        if (suggestReqRef.current === requestId) {
          suggestReqRef.current = null;
          setSuggesting(false);
        }
      }
    },
    [setModel],
  );

  /** Abandons the in-flight request; its response is discarded if it still arrives. */
  const cancelSuggestion = useCallback(() => {
    suggestReqRef.current = null;
    setSuggesting(false);
  }, []);

  /** Applies a suggestion to the buffer (docs/log/44 §4.3: never issues a PUT). When
   *  applyToView is supplied and returns true, CodeMirror's ranged transaction (one undo
   *  step, already through the validator) -> onChange -> editBuffer advances the text, so
   *  all that is left here is retiring the suggestion. With no editing surface, the model
   *  applies it and content sync takes over. On failure a stable code (`suggestion_stale`
   *  and friends) is returned and the suggestion is kept. */
  const acceptSuggestion = useCallback(
    (applyToView?: (edit: { from: number; to: number; insert: string }) => boolean): string | null => {
      const current = modelRef.current;
      const envelope = current?.suggestion;
      if (!current || !envelope) return "suggestion_invalid";
      const check = checkSuggestion(envelope, current);
      if (!check.ok) return check.code;
      if (applyToView) {
        const { range } = envelope.suggestion;
        if (!applyToView({ from: range.from, to: range.to, insert: envelope.suggestion.replacement })) {
          return "suggestion_invalid";
        }
        setModel(setSuggestion(modelRef.current!, null));
        return null;
      }
      replaceModelOn(slotRef.current, applySuggestion(current));
      return null;
    },
    [setModel, replaceModelOn],
  );

  /** Discards the suggestion. The buffer is left untouched (docs/log/44 §1.3). */
  const rejectSuggestion = useCallback(() => {
    const current = modelRef.current;
    if (current?.suggestion) setModel(setSuggestion(current, null));
  }, [setModel]);

  const manualMerge = useCallback(() => {
    const current = modelRef.current;
    if (current?.conflict) {
      recoveryRef.current?.invalidate();
      mergeMineRef.current = current.content;
      replaceModelOn(slotRef.current, startManualMerge(current));
    }
  }, [replaceModelOn]);

  return {
    model,
    mergeMine: mergeMineRef.current,
    edit,
    save,
    recoverConflict,
    recoverUnknown,
    resaveUnknown,
    riskAccept,
    takeRemote,
    discardRemote: takeRemote,
    manualMerge,
    discard,
    applyProbeResult,
    confirmExternalChange,
    suggesting,
    requestSuggestion,
    cancelSuggestion,
    acceptSuggestion,
    rejectSuggestion,
  };
}
