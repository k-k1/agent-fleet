// Attachment-draft persistence (IndexedDB), the companion of lib/draft.ts. The composers
// already keep the typed text through a close/reopen or a view switch; the files staged
// next to it used to die with the component, which is the same accident — a screenshot
// pasted into the Start working dialog, or dropped on the mirror, was gone as soon as the user went to
// check the branch and came back.
//
// Why IndexedDB and not localStorage (where the text lives): these records carry image
// BYTES. Base64 in localStorage would eat the ~5MB per-origin budget the Console also
// keeps its settings and UI prefs in, and the write that overflows it is somebody else's.
// IndexedDB takes the bytes as they are, with a quota measured in hundreds of MB.
//
// The bytes are stored as ArrayBuffer rather than the Blob/File itself. Both are legal
// IndexedDB values, but a Blob only round-trips through the browser's own structured
// clone: under jsdom + fake-indexeddb the clone silently degrades it to `{}` — the write
// succeeds, the read hands back an empty object, and a test suite that stored a Blob
// could only ever prove the plumbing, never the bytes. ArrayBuffer clones identically
// everywhere, so the tests measure the same thing the browser does.
//
// Every accessor swallows its errors (private mode, quota, a browser without IndexedDB):
// the draft just doesn't persist, exactly as before this file existed.

import { useEffect, useRef, useState } from "react";
import { compareGeneration, generationName, splitGeneration } from "./generation.ts";

const DB_NAME = "af-drafts";
const DB_VERSION = 1;
const STORE = "attachments";
// Abandoned drafts are pruned on the first open of the page session: an attachment nobody
// came back for in two weeks is not a draft anymore, and its bytes are not free.
export const ATTACH_DRAFT_MAX_AGE_MS = 14 * 24 * 60 * 60 * 1000;

/** One stored attachment. `bytes` is absent for a file that is already uploaded and needs
 *  no thumbnail — its bytes live in the session's pasted dir and the chip is icon + name. */
export interface AttachDraftRec {
  /** Chip label: the server-side basename once uploaded, the picked filename before that. */
  name: string;
  /** MIME type, so a restored File is re-uploadable with the right extension. */
  type: string;
  /** Thumbnail-able image (drives both the preview and whether bytes are kept). */
  image: boolean;
  /** Absolute path the agent will read, or "" while the upload has no session yet. */
  path: string;
  bytes?: ArrayBuffer;
}

/** What a composer hands to writeAttachDraft: the record's fields plus the live file the
 *  bytes come from (absent only for a metadata-only chip restored from a draft). */
export interface AttachDraftInput {
  name: string;
  type: string;
  image: boolean;
  path: string;
  file?: File;
}

// Bytes come back from the structured clone, which may have built them in another realm
// (jsdom's window vs node's, a browser's worker): `instanceof ArrayBuffer` is false there
// even though the value is one, and the attachment would silently restore file-less.
const isBytes = (v: unknown): v is ArrayBuffer => Object.prototype.toString.call(v) === "[object ArrayBuffer]";

interface StoredDraft {
  key: string;
  at: number;
  items: AttachDraftRec[];
  data?: unknown;
  deliveryPending?: boolean;
}

const snapshotFilesKey = (key: string) => key + "\u0000files";
const isSnapshotFiles = (key: unknown) => typeof key === "string" && key.endsWith("\u0000files");

let dbPromise: Promise<IDBDatabase | null> | null = null;

// openDB resolves the shared connection, or null when IndexedDB is unusable. The promise
// is cached including the null, so a browser that refuses once isn't asked on every edit.
function openDB(): Promise<IDBDatabase | null> {
  if (dbPromise) return dbPromise;
  dbPromise = new Promise<IDBDatabase | null>((resolve) => {
    try {
      if (typeof indexedDB === "undefined") return resolve(null);
      const req = indexedDB.open(DB_NAME, DB_VERSION);
      req.onupgradeneeded = () => {
        if (!req.result.objectStoreNames.contains(STORE)) req.result.createObjectStore(STORE, { keyPath: "key" });
      };
      req.onsuccess = () => {
        const db = req.result;
        // A newer tab upgraded the schema under us: close and stop using it rather than
        // block that tab's upgrade forever.
        db.onversionchange = () => {
          db.close();
          dbPromise = Promise.resolve(null);
        };
        prune(db);
        resolve(db);
      };
      req.onerror = () => resolve(null);
      req.onblocked = () => resolve(null);
    } catch {
      resolve(null);
    }
  });
  return dbPromise;
}

// prune drops drafts nobody came back for. Best effort — a failure here must never keep
// the caller from reading the draft it actually asked for.
function prune(db: IDBDatabase): void {
  try {
    const cutoff = Date.now() - ATTACH_DRAFT_MAX_AGE_MS;
    const store = db.transaction(STORE, "readwrite").objectStore(STORE);
    const req = store.openCursor();
    req.onsuccess = () => {
      const cur = req.result;
      if (!cur) return;
      const rec = cur.value as StoredDraft;
      const { key, mark } = splitGeneration(String(cur.key));
      // Only what is older than this page's own: a page opened before a logout must leave the
      // next sign-in's drafts alone.
      const ended = compareGeneration(mark, generation) < 0;
      if (!rec || typeof rec.at !== "number" || ended || (rec.at < cutoff && !isSnapshotFiles(key))) {
        cur.delete();
        if (rec?.data !== undefined) store.delete(generationName(snapshotFilesKey(key), mark));
      }
      cur.continue();
    };
  } catch {
    /* ignore */
  }
}

// run performs one store operation. `guard` (checked after the connection is in hand,
// immediately before the transaction opens) lets a superseded write bow out: both the
// byte read and the open are async, so without it "paste, then remove it again" can land
// in either order and the draft restores a chip the user already threw away.
function run<T>(
  mode: IDBTransactionMode,
  fn: (store: IDBObjectStore) => IDBRequest,
  guard?: () => boolean,
): Promise<T | null> {
  return openDB().then(
    (db) =>
      new Promise<T | null>((resolve) => {
        if (!db || (guard && !guard())) return resolve(null);
        if (mode === "readwrite" && sealed) return resolve(null);
        let tx: IDBTransaction | undefined;
        try {
          tx = db.transaction(STORE, mode);
          const req = fn(tx.objectStore(STORE));
          tx.oncomplete = () => resolve(req.result as T);
          req.onerror = () => resolve(null);
          tx.onabort = () => resolve(null);
        } catch {
          // Some writers queue several requests. Abort if a later request could not be queued.
          try { tx?.abort(); } catch { /* The transaction already ended. */ }
          resolve(null);
        }
      }),
  );
}

// A page that has been logged out writes nothing more; lib/memberStore.ts says when, since its
// hold on setItem does not reach a database.
let sealed = false;
export function sealAttachDrafts(on: boolean): void {
  sealed = on;
}

// The generation of this page (lib/generation.ts). Every record is read, written and removed under
// it, so a page that has not heard of a logout reaches only its own.
let generation = "";
export function setDraftGeneration(mark: string): void {
  generation = mark;
}
const stored = (key: string): string => generationName(key, generation);
const storedFiles = (key: string): string => stored(snapshotFilesKey(key));

/** Removes what is from before the last logout (prune does it as the database opens). */
export function pruneAttachDrafts(): Promise<void> {
  return openDB().then(() => {});
}

/** Whether any record of this page's generation is kept. */
export function hasAttachDrafts(): Promise<boolean> {
  return run<IDBValidKey[]>("readonly", (s) => s.getAllKeys()).then(
    (keys) => !!keys?.some((k) => splitGeneration(String(k)).mark === generation),
  );
}

/** Everything of the generations older than `before`, for a logout: not through run(), which a
 *  logged-out page is refused by. */
export function clearAllAttachDrafts(before: string): Promise<void> {
  return openDB().then(
    (db) =>
      new Promise<void>((resolve) => {
        if (!db) return resolve();
        try {
          const tx = db.transaction(STORE, "readwrite");
          const req = tx.objectStore(STORE).openKeyCursor();
          req.onsuccess = () => {
            const cur = req.result;
            if (!cur) return;
            if (compareGeneration(splitGeneration(String(cur.key)).mark, before) < 0) tx.objectStore(STORE).delete(cur.primaryKey);
            cur.continue();
          };
          tx.oncomplete = tx.onabort = () => resolve();
        } catch {
          resolve();
        }
      }),
  );
}

/** readAttachDraft loads a key's staged attachments ([] when none / unavailable). */
export async function readAttachDraft(key: string | null): Promise<AttachDraftRec[]> {
  if (!key) return [];
  const rec = await run<StoredDraft | undefined>("readonly", (s) => s.get(stored(key)));
  const items = rec?.items;
  if (!Array.isArray(items)) return [];
  // Records come back from another page session — treat every field as untrusted so one
  // malformed entry can't take the whole composer down at mount.
  return items
    .filter((it): it is AttachDraftRec => !!it && typeof it.name === "string")
    .map((it) => ({
      name: it.name,
      type: typeof it.type === "string" ? it.type : "",
      image: !!it.image,
      path: typeof it.path === "string" ? it.path : "",
      bytes: isBytes(it.bytes) ? it.bytes : undefined,
    }));
}

// Per-key write ticket: taken by every write and by every clear, so an older write that
// was still reading bytes when the newer one landed knows to drop its result.
const writeSeq = new Map<string, number>();
const takeTicket = (key: string): number => {
  const n = (writeSeq.get(key) ?? 0) + 1;
  writeSeq.set(key, n);
  return n;
};

/** clearAttachDraft forgets a key's staged attachments (sent / launched / abandoned). */
export function clearAttachDraft(key: string | null): Promise<void> {
  if (!key) return Promise.resolve();
  takeTicket(key); // a write still in flight must not resurrect what was just cleared
  return track(key, run("readwrite", (s) => s.delete(stored(key))).then(() => {}));
}

// Read-back cache: a composer rewrites the whole list on every edit, and without this the
// third pasted image would re-read the first two off disk. Keyed by the File, so it dies
// with it.
const bytesOf = new WeakMap<File, Promise<ArrayBuffer | null>>();

function fileBytes(file: File): Promise<ArrayBuffer | null> {
  let p = bytesOf.get(file);
  if (!p) {
    p = file.arrayBuffer().catch(() => null);
    bytesOf.set(file, p);
  }
  return p;
}

/** Read compound drafts for a resolved owner. The prefix ends at the owner boundary. */
export async function readAttachDraftSnapshots(prefix: string): Promise<StoredDraft[]> {
  const records = await run<StoredDraft[]>("readonly", (store) =>
    store.getAll(IDBKeyRange.bound(prefix, prefix + "\uffff", false, true)),
  );
  const cutoff = Date.now() - ATTACH_DRAFT_MAX_AGE_MS;
  const mine = (records ?? []).flatMap((rec) => {
    const { key, mark } = splitGeneration(rec.key);
    return mark === generation ? [{ ...rec, key }] : [];
  });
  const byKey = new Map(mine.map((rec) => [rec.key, rec]));
  return mine
    .filter((rec) => rec.data !== undefined && rec.at >= cutoff)
    .map((rec) => ({ ...rec, items: byKey.get(snapshotFilesKey(rec.key))?.items ?? rec.items }));
}

export async function readAttachDraftDelivery(key: string): Promise<StoredDraft | undefined | null> {
  let items: AttachDraftRec[] | undefined;
  const record = await run<StoredDraft | undefined>("readonly", (store) => {
    const req = store.get(stored(key)) as IDBRequest<StoredDraft | undefined>;
    req.addEventListener("success", () => {
      // A ready draft already has its files in memory. Only an attempt made in
      // another tab needs its uploaded paths read back here.
      if (!req.result?.deliveryPending) return;
      const files = store.get(storedFiles(key)) as IDBRequest<StoredDraft | undefined>;
      files.addEventListener("success", () => { items = files.result?.items; });
    });
    return req;
  });
  return record && { ...record, key, ...(items ? { items } : {}) };
}

/** Commit the initial snapshot atomically. Later edits touch only the part they changed. */
export function writeAttachDraftSnapshot(
  key: string,
  data: unknown,
  files: { file: File; path: string }[] | undefined,
  existingOnly: boolean,
): Promise<boolean> {
  // A prompt edit must not cancel a pending read of a newly attached file.
  const writeKey = existingOnly && files ? snapshotFilesKey(key) : key;
  const ticket = takeTicket(writeKey);
  const current = () => writeSeq.get(writeKey) === ticket;
  const write = async (): Promise<boolean> => {
    const items = await Promise.all((files ?? []).map(async ({ file, path }): Promise<AttachDraftRec> => ({
      name: file.name,
      type: file.type,
      image: file.type.startsWith("image/"),
      path,
      // After upload the same session already has the bytes. Keep its path and file label.
      bytes: path ? undefined : (await fileBytes(file)) ?? undefined,
    })));
    if (!current()) return true;
    if (items.some((it) => !it.path && !it.bytes)) return false;
    const at = Date.now();
    const record = { key: stored(key), at, items: [], data } satisfies StoredDraft;
    const fileRecord = { key: storedFiles(key), at, items } satisfies StoredDraft;
    const result = await run<IDBValidKey | StoredDraft | undefined>("readwrite", (store) => {
      if (!existingOnly) {
        store.put(fileRecord);
        return store.put(record);
      }
      // A tab that was still editing when another cleared the draft must not bring it back.
      const previous = store.get(stored(key)) as IDBRequest<StoredDraft | undefined>;
      previous.addEventListener("success", () => {
        if (!previous.result || previous.result.deliveryPending) return;
        if (files) {
          store.put(fileRecord);
          store.put({ ...previous.result, at });
        } else {
          store.put({ ...previous.result, at, data });
        }
      });
      return previous;
    }, current);
    return !current() || (result != null && (result as StoredDraft).deliveryPending !== true);
  };
  const writing = write();
  void track(key, Promise.all([pendingWrite.get(key), writing]).then(() => {}));
  return writing;
}

// Claim the input once across tabs and keep the exact draft that may reach the session.
// All attachments have already been uploaded, so the saved paths suffice here.
export async function setAttachDraftDelivery(
  key: string,
  attempt?: { data: unknown; files: { file: File; path: string }[] },
): Promise<boolean> {
  let updated = false;
  const result = await run<StoredDraft | undefined>("readwrite", (store) => {
    const req = store.get(stored(key)) as IDBRequest<StoredDraft | undefined>;
    req.addEventListener("success", () => {
      const previous = req.result;
      if (!previous || !!previous.deliveryPending === !!attempt) return;
      const at = Date.now();
      if (attempt) {
        const items = attempt.files.map(({ file, path }) => ({
          name: file.name, type: file.type, image: file.type.startsWith("image/"), path,
        }));
        store.put({ key: storedFiles(key), at, items } satisfies StoredDraft);
      }
      store.put({ ...previous, data: attempt ? attempt.data : previous.data, at, deliveryPending: !!attempt });
      updated = true;
    });
    return req;
  });
  return result != null && updated;
}

export function clearAttachDraftSnapshot(key: string): Promise<boolean> {
  takeTicket(key);
  takeTicket(snapshotFilesKey(key));
  const clearing = run("readwrite", (store) => {
    store.delete(storedFiles(key));
    return store.delete(stored(key));
  }).then((result) => result !== null);
  void track(key, clearing.then(() => {}));
  return clearing;
}

/** Restore a file for a retry. A path-only upload needs a label but never uploads again. */
export function restoreAttachDraftFile(rec: AttachDraftRec): File | null {
  if (typeof rec?.name !== "string" || typeof rec.type !== "string" || typeof rec.path !== "string") return null;
  if (!rec.path && !isBytes(rec.bytes)) return null;
  return new File(isBytes(rec.bytes) ? [rec.bytes] : [], rec.name, { type: rec.type });
}

// writeAttachDraft replaces a key's staged attachments. Bytes are kept only where they
// are the only copy (nothing uploaded yet) or where a thumbnail needs them — an uploaded
// non-image chip is name + icon, and duplicating a 30MB PDF into the browser to draw an
// icon would be a poor trade. So a restored image always has its file, and a file-less
// restored chip is always an uploaded non-image.
//
// An empty list deletes the record; a failed write deletes it too, because a half-written
// draft that restores as something the user never staged is worse than one that doesn't
// restore at all.
export function writeAttachDraft(key: string | null, items: AttachDraftInput[]): Promise<void> {
  const p = doWriteAttachDraft(key, items);
  return key ? track(key, p) : p;
}

// The latest write or clear per key, so a reader that is about to take the draft over (the
// memo stash, #3289) can wait for the bytes a just-closed composer was still reading. Reading
// before it lands sees an older record, and the clear that follows would also cancel the late
// write.
const pendingWrite = new Map<string, Promise<void>>();

function track(key: string, p: Promise<void>): Promise<void> {
  pendingWrite.set(key, p);
  void p.finally(() => {
    if (pendingWrite.get(key) === p) pendingWrite.delete(key);
  });
  return p;
}

/** settleAttachDraft resolves once no write or clear of the key is landing. */
export async function settleAttachDraft(key: string | null): Promise<void> {
  if (!key) return;
  for (let p = pendingWrite.get(key); p; p = pendingWrite.get(key)) await p;
}

/** attachDraftSeq is the key's write generation, or null while a write or clear is still
 *  landing. A reader that takes the draft over reads it between two equal non-null values:
 *  every write and clear takes its ticket synchronously, so an unchanged value proves none
 *  started in between. */
export function attachDraftSeq(key: string | null): number | null {
  if (!key) return 0;
  return pendingWrite.has(key) ? null : (writeSeq.get(key) ?? 0);
}

async function doWriteAttachDraft(key: string | null, items: AttachDraftInput[]): Promise<void> {
  if (!key) return;
  if (!items.length) return clearAttachDraft(key);
  const ticket = takeTicket(key);
  const current = () => writeSeq.get(key) === ticket;
  const recs = (
    await Promise.all(
      items.map(async (it): Promise<AttachDraftRec | null> => {
        const needsBytes = it.image || !it.path;
        const bytes = needsBytes && it.file ? await fileBytes(it.file) : null;
        // Wanted the bytes and couldn't read them (the picked file moved / was replaced
        // on disk): leave the item out entirely rather than store a chip that restores
        // with a broken thumbnail, or — worse, for one not uploaded yet — as a picture of
        // a file that would silently not be sent.
        if (needsBytes && !bytes) return null;
        return {
          name: it.name,
          type: it.type,
          image: it.image,
          path: it.path,
          ...(bytes ? { bytes } : {}),
        };
      }),
    )
  ).filter((r): r is AttachDraftRec => !!r);
  if (!recs.length) return clearAttachDraft(key);
  const ok = await run("readwrite", (s) => s.put({ key: stored(key), at: Date.now(), items: recs } satisfies StoredDraft), current);
  if (ok === null && current()) await clearAttachDraft(key);
}

// resetAttachDraftDB drops the cached connection. Tests only — a new test file installs a
// fresh fake IndexedDB and must not keep talking to the previous one.
export function resetAttachDraftDB(): void {
  dbPromise = null;
}

/** One staged attachment as the composers hold it. `file` is the bytes (missing only for
 *  an already-uploaded non-image restored from a draft), `url` the object URL behind an
 *  image thumbnail ("" when there is nothing to show), `id` a stable React key — the path
 *  is empty before upload and the URL changes on restore, so neither can be one. */
export interface Attachment {
  id: string;
  name: string;
  type: string;
  image: boolean;
  path: string;
  file?: File;
  url: string;
}

let seq = 0;
const nextId = (): string => "at" + ++seq;

// makeAttachment wraps a file in the composer's shape, minting the preview URL for an
// image. `name` defaults to the file's own (Start working stages files before any upload);
// the mirror passes the server-side basename it got back instead.
export function makeAttachment(file: File, opts?: { name?: string; path?: string; image?: boolean }): Attachment {
  const image = opts?.image ?? file.type.startsWith("image/");
  return {
    id: nextId(),
    name: opts?.name || file.name,
    type: file.type,
    image,
    path: opts?.path || "",
    file,
    url: image ? URL.createObjectURL(file) : "",
  };
}

function fromRec(rec: AttachDraftRec): Attachment {
  const file = rec.bytes ? new File([rec.bytes], rec.name, { type: rec.type }) : undefined;
  return {
    id: nextId(),
    name: rec.name,
    type: rec.type,
    image: rec.image,
    path: rec.path,
    file,
    url: rec.image && file ? URL.createObjectURL(file) : "",
  };
}

/** What a composer gets back from useAttachDraft. */
export interface AttachDraft {
  items: Attachment[];
  add: (items: Attachment[]) => void;
  remove: (i: number) => void;
  clear: () => void;
  revive: (items: Attachment[]) => void;
}

// reviveAttachment re-stages an attachment that was cleared for a send that then failed.
// It needs a NEW object URL: leaving the list revoked the old one, and a chip pointing at
// a revoked URL is a broken image where the thumbnail was.
const reviveAttachment = (a: Attachment): Attachment => ({
  ...a,
  id: nextId(),
  url: a.image && a.file ? URL.createObjectURL(a.file) : "",
});

// useAttachDraft is the composer's attachment list, backed by the store above: hydrated
// from `key` on mount and on every key change (session switch / another repo picked in
// the Start hub), written through on every edit, and dropped by clear() when the turn
// was actually sent or the session actually launched.
//
// Two orderings matter and are both handled here:
//   - Hydration is async. Nothing is written back until it has landed for the current key,
//     or the empty initial state would delete the very draft being loaded.
//   - The user can paste while it is still in flight. The restored files are prepended to
//     whatever was staged meanwhile instead of replacing it.
// Object URLs are revoked the moment an item leaves the list (removed, cleared, key
// switched, unmounted), by identity — items are immutable, so a survivor keeps its URL.
export function useAttachDraft(key: string | null): AttachDraft {
  const [items, setItems] = useState<Attachment[]>([]);
  // `ready` is state, not a ref, on purpose: it has to re-run the write-through below when
  // it flips. A file staged while an EMPTY draft was still loading changes nothing else
  // afterwards, so a ref would leave it staged on screen and never written down.
  const [ready, setReady] = useState(false);
  const keyRef = useRef<string | null>(key);

  useEffect(() => {
    keyRef.current = key;
    setReady(false);
    setItems([]); // the previous key's chips are not this key's
    let alive = true;
    void readAttachDraft(key).then((recs) => {
      if (!alive || keyRef.current !== key) return;
      if (recs.length) setItems((prev) => [...recs.map(fromRec), ...prev]);
      setReady(true);
    });
    return () => {
      alive = false;
    };
  }, [key]);

  useEffect(() => {
    if (!ready || keyRef.current !== key) return;
    void writeAttachDraft(key, items);
  }, [items, key, ready]);

  const prevRef = useRef<Attachment[]>([]);
  useEffect(() => {
    const gone = prevRef.current.filter((p) => !items.includes(p));
    prevRef.current = items;
    gone.forEach((a) => a.url && URL.revokeObjectURL(a.url));
  }, [items]);
  useEffect(() => () => prevRef.current.forEach((a) => a.url && URL.revokeObjectURL(a.url)), []);

  const add = (next: Attachment[]) => {
    if (next.length) setItems((prev) => [...prev, ...next]);
  };
  const remove = (i: number) => setItems((prev) => prev.filter((_, idx) => idx !== i));
  // clear() drops the record right away instead of leaning on the write-through effect:
  // the launch path unmounts the modal in the same breath, and an effect that never runs
  // would leave the sent attachments staged for the next launch.
  const clear = () => {
    setItems((prev) => (prev.length ? [] : prev));
    void clearAttachDraft(key);
  };
  // revive puts back what clear() took for a send the session then refused. The composer
  // empties itself the moment the user hits send (the turn is shown as an optimistic echo,
  // not as chips), so without this the files are gone on a failure the text survives —
  // and the user re-sends words that no longer have their screenshot. Anything staged
  // meanwhile is kept: the revived ones go in front, minus paths already back on screen.
  const revive = (gone: Attachment[]) => {
    if (!gone.length) return;
    setItems((prev) => {
      const have = new Set(prev.map((a) => a.path).filter(Boolean));
      const back = gone.filter((a) => !a.path || !have.has(a.path)).map(reviveAttachment);
      return back.length ? [...back, ...prev] : prev;
    });
  };
  return { items, add, remove, clear, revive };
}
