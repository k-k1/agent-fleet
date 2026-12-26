// What the machine picker offers on a slot pool, and what each choice lands on (#7137).
//
// The stored shape stays two values, a class id and a memory number. A row stands for one pair
// of them, so picking a row sets both and neither can be left pointing at the other's old value.
import type { Member, WsSizing, WsSlot, WsSlotClass } from "../parts/adminShared.ts";
import { ladderFor, memberClassID, slotFor } from "../parts/adminShared.ts";

/** A stored machine choice: "" follows the tenant default, 0 MiB is the smallest rung. */
export interface MachinePick {
  slotClass: string;
  memMib: number;
}

export interface MachineBox {
  slot: WsSlot;
  /** undefined where the deployment declares one unnamed ladder. */
  cls?: WsSlotClass;
}

export interface MachineChoices {
  stored: MachinePick;
  /** The stored pair, when no other row stands for it (a memory number between two rungs, a class
   *  without a size, a class that is gone). Without its own row, opening the picker would show
   *  another row as chosen and saving would rewrite what was stored. */
  keep: MachinePick | null;
  follow: MachinePick;
  groups: Array<{ cls?: WsSlotClass; rows: Array<{ pick: MachinePick; slot: WsSlot }> }>;
  /** A stored class id this tenant cannot use: the Control Plane starts another class instead. */
  unusable: string;
}

export const pickKey = (p: MachinePick) => `${p.slotClass}:${p.memMib}`;

export const storedPick = (m: Member): MachinePick => ({
  slotClass: m.slot_class ?? "",
  memMib: Math.trunc((m.mem_limit ?? 0) / 1048576),
});

/** offered is the set this tenant may use; null where the deployment declares no classes. */
export function machineChoices(sizing: WsSizing, offered: WsSlotClass[] | null, m: Member): MachineChoices {
  const stored = storedPick(m);
  const declared = sizing.slot_classes ?? [];
  const classes = offered ? declared.filter((c) => offered.some((o) => o.id === c.id)) : declared;
  // With one unnamed ladder there is no class to choose, so whatever id is stored is left alone.
  const follow: MachinePick = { slotClass: declared.length ? "" : stored.slotClass, memMib: 0 };
  const groups: MachineChoices["groups"] = declared.length
    ? classes.map((cls) => ({
        cls,
        rows: cls.slots.map((slot) => ({ pick: { slotClass: cls.id, memMib: slot.mem_mib }, slot })),
      }))
    : [
        {
          rows: (sizing.slots ?? []).map((slot) => ({
            pick: { slotClass: stored.slotClass, memMib: slot.mem_mib },
            slot,
          })),
        },
      ];
  const known = [follow, ...groups.flatMap((g) => g.rows.map((r) => r.pick))].map(pickKey);
  return {
    stored,
    keep: known.includes(pickKey(stored)) ? null : stored,
    follow,
    groups,
    unusable: declared.length && stored.slotClass && !classes.some((c) => c.id === stored.slotClass) ? stored.slotClass : "",
  };
}

/** The box a choice starts on, before any boost. */
export function boxOf(sizing: WsSizing, m: Member, pick: MachinePick): MachineBox | null {
  // The unchanged class is drawn from what the Control Plane says it resolves to, because a stored
  // id that is gone or not allowed is substituted there.
  const id =
    pick.slotClass === (m.slot_class ?? "") ? memberClassID(m) : pick.slotClass || (m.slot_class_default ?? "");
  const classes = sizing.slot_classes ?? [];
  const cls = classes.find((c) => c.id === (id || sizing.default_slot_class)) ?? classes.find((c) => c.id === sizing.default_slot_class) ?? classes[0];
  // The Control Plane's own answer for the stored choice has the memory caps applied.
  const ns = m.next_start?.source === "stored" && pickKey(pick) === pickKey(storedPick(m)) ? m.next_start : undefined;
  const slot = slotFor(ladderFor(sizing, id), ns ? ns.mem_mib : pick.memMib);
  return slot ? { slot, cls } : null;
}

/** The live boost, if the next start would still use it with this choice. The Control Plane skips
 *  one that belongs to another class or is no bigger than the chosen box (overlaySizeOverrides).
 *  It skips the row without deleting it, so a later choice can bring the same boost back: ns must
 *  be the boost as first read, not what an earlier save on this screen left of it. */
export function boostWith(ns: Member["next_start"], box: MachineBox | null): Member["next_start"] | undefined {
  if (!ns || ns.source === "stored" || !box) return undefined;
  // Written so that an unreadable time counts as expired, as it does in the Control Plane.
  if (ns.until && !(Date.parse(ns.until) > Date.now())) return undefined;
  return ns.slot_class === (box.cls?.id ?? "") && ns.mem_mib > box.slot.mem_mib ? ns : undefined;
}
