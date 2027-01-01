// Which "Archive finished sessions…" dialog of a schedule is open. A store, so the dialog outlives the
// list it was opened from: that list unmounts once its last run is archived.
import { create } from "zustand";

export interface ArchiveFinishedTarget {
  /** The finished runs it covers, by root session name, as they were when the menu item was chosen. */
  roots: string[];
  /** Every run of the list it was chosen on, and how many of its newest finished ones to keep: asked
   *  again before each request, since a kept one may start running. */
  group: string[];
  keep: number;
}

interface ArchiveFinishedStore {
  target: ArchiveFinishedTarget | null;
  open(t: ArchiveFinishedTarget): void;
  close(): void;
}

export const useArchiveFinishedTarget = create<ArchiveFinishedStore>((set) => ({
  target: null,
  open: (target) => set({ target }),
  close: () => set({ target: null }),
}));
