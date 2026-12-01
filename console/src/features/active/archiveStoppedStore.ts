// Which "Archive stopped sessions in worktrees…" dialog is open (#5354). A store rather than local
// state so the heading menu opens it and a session's own menu can open the same dialog scoped to
// its worktree.
import { create } from "zustand";

export interface ArchiveStoppedTarget {
  /** The Active heading's key (ActiveGroup.key): the repository whose worktrees are listed. */
  groupKey: string;
  /** The heading's name, for the dialog's title. */
  label: string;
  /** Narrows the dialog to one worktree folder and preselects it. */
  folder?: string;
}

interface ArchiveStoppedStore {
  target: ArchiveStoppedTarget | null;
  open(t: ArchiveStoppedTarget): void;
  close(): void;
}

export const useArchiveStoppedTarget = create<ArchiveStoppedStore>((set) => ({
  target: null,
  open: (target) => set({ target }),
  close: () => set({ target: null }),
}));
