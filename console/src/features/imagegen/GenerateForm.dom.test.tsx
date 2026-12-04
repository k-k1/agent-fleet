// The two rules of ADR 0081 that only a rendered form can prove.
//
//  1. **What a family does not read is disabled, from the AGENT's word** (decision 4). The
//     table lives in the Agent; the Console must never grow a second one, so the test drives
//     `knobs` and nothing else. An ABSENT `knobs` is an old Agent and must leave the form
//     usable — greying everything out on an old workspace is the failure this direction
//     avoids.
//  2. **Trigger chips follow the LoRA selection** (decision 7). They are derived from what is
//     ticked, so unticking a LoRA takes away the words it brought and nothing else — the
//     failure being guarded is a stored chip list that outlives its LoRA.
import { t } from "../../lib/i18n/index.ts";
import { afterEach, describe, expect, it } from "vitest";
import { useState } from "react";
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { GenerateForm } from "./parts/GenerateForm.tsx";
import { emptyDraft, type ImagegenDraft } from "./draft.ts";
import { resolveFleetProvider, type ImagegenLora, type ImagegenModel, type ImagegenProvider } from "./wire.ts";

let host: HTMLDivElement;
let root: Root;

const SDXL: ImagegenModel = {
  id: "sdxl-base",
  family: "sdxl",
  knobs: ["steps", "cfg", "sampler", "scheduler", "negative", "strength"],
  ops: ["generate", "edit", "inpaint"],
};
// flux1 reads neither cfg nor a negative prompt; klein reads no scheduler either.
const FLUX: ImagegenModel = { id: "flux1-dev", family: "flux1", knobs: ["steps", "sampler", "scheduler", "strength"] };
const OLD: ImagegenModel = { id: "legacy", family: "sdxl" };
// ADR 0094: edit-only, no strength, no size candidates.
const QWEN_EDIT: ImagegenModel = {
  id: "qwen-edit-row",
  family: "qwen-image-edit-2509",
  knobs: ["steps", "cfg", "sampler", "scheduler", "negative"],
  ops: ["edit"],
  sizes: [],
};

const LORAS: ImagegenLora[] = [
  { name: "detail", baseModel: "sdxl", trained_words: ["add_detail"], weight: 0.7 },
  { name: "neon", baseModel: "sdxl", trained_words: ["neon_glow", "night"] },
];

function Harness({
  model,
  initial,
  fleetProviders = [],
}: {
  model: ImagegenModel;
  initial?: Partial<ImagegenDraft>;
  fleetProviders?: ImagegenProvider[];
}) {
  const [draft, setDraft] = useState<ImagegenDraft>({ ...emptyDraft(), model: model.id, ...initial });
  return (
    <GenerateForm
      draft={draft}
      patch={(p) => setDraft((d) => ({ ...d, ...p }))}
      fleetProviders={fleetProviders}
      provider={resolveFleetProvider(fleetProviders, draft.providerId)}
      models={[model]}
      loras={LORAS}
      model={model}
      samplers={["euler", "dpmpp_2m"]}
      schedulers={["simple", "karras"]}
      loraWeightMax={2}
      alwaysNegative="nsfw"
      busy={false}
      trialFull={false}
      queueFull={false}
      onTrial={() => {}}
      onEnqueue={() => {}}
    />
  );
}

const render = async (model: ImagegenModel, initial?: Partial<ImagegenDraft>, fleetProviders?: ImagegenProvider[]) => {
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
  await act(async () => {
    root.render(<Harness model={model} initial={initial} fleetProviders={fleetProviders} />);
  });
};

/** A field is located by the knob's own label text, not by index: the grid's order is
 *  layout, and pinning it here would make every future field a failing test. */
const fieldByLabel = (label: string): HTMLElement | null => {
  for (const l of host.querySelectorAll("label.igen-field")) {
    if (l.querySelector(".igen-label")?.textContent?.trim() === label) {
      return l.querySelector("input, select, textarea");
    }
  }
  return null;
};

const chips = (): string[] => [...host.querySelectorAll(".igen-triggers .igen-chip")].map((c) => c.textContent!.trim());

afterEach(async () => {
  await act(async () => root.unmount());
  document.body.innerHTML = "";
});

describe("knobs に無い欄", () => {
  it("sdxl は 4 つとも触れる", async () => {
    await render(SDXL);
    for (const k of ["steps", "cfg", "sampler", "scheduler"]) {
      expect((fieldByLabel(k) as HTMLInputElement).disabled, k).toBe(false);
    }
    expect((host.querySelector(".igen-negative") as HTMLTextAreaElement).disabled).toBe(false);
  });

  it("flux1 は cfg とネガティブが無効で、理由が出る", async () => {
    await render(FLUX);
    expect((fieldByLabel("cfg") as HTMLInputElement).disabled).toBe(true);
    expect((fieldByLabel("steps") as HTMLInputElement).disabled).toBe(false);
    expect((host.querySelector(".igen-negative") as HTMLTextAreaElement).disabled).toBe(true);
    expect(host.textContent).toContain("flux1");
  });

  it("knobs を送らない古い Agent では全部使える（画面を殺さない）", async () => {
    await render(OLD);
    expect((fieldByLabel("cfg") as HTMLInputElement).disabled).toBe(false);
    expect((host.querySelector(".igen-negative") as HTMLTextAreaElement).disabled).toBe(false);
  });
});

// #1035: clip skip (sd15/sdxl), guidance (flux1) and shift (anima) are one family's each, so they
// are drawn where the Agent lists them and not greyed out on every other family.
describe("1 族だけの摘み", () => {
  const FLUX_G: ImagegenModel = { ...FLUX, knobs: ["steps", "guidance", "sampler", "scheduler", "strength"], params: { guidance: 3.5 } };
  const ANIMA: ImagegenModel = { id: "anima", family: "anima", knobs: ["steps", "cfg", "sampler", "scheduler", "shift", "negative"] };
  const SDXL_CS: ImagegenModel = { ...SDXL, knobs: [...SDXL.knobs!, "clip_skip"] };

  it("宣言した族にだけ欄が出る", async () => {
    await render(FLUX_G);
    expect((fieldByLabel("guidance") as HTMLInputElement).disabled).toBe(false);
    expect((fieldByLabel("guidance") as HTMLInputElement).placeholder).toContain("3.5");
    expect(fieldByLabel("shift")).toBeNull();
    expect(fieldByLabel("clip skip")).toBeNull();
  });

  it("anima は shift、sdxl は clip skip", async () => {
    await render(ANIMA);
    expect((fieldByLabel("shift") as HTMLInputElement).disabled).toBe(false);
    expect(fieldByLabel("guidance")).toBeNull();
    await act(async () => root.unmount());
    await render(SDXL_CS);
    expect((fieldByLabel("clip skip") as HTMLInputElement).disabled).toBe(false);
    expect(fieldByLabel("shift")).toBeNull();
  });

  it("古い Agent には出さない（適用されない値を打たせない）", async () => {
    await render(OLD);
    for (const k of ["guidance", "shift", "clip skip"]) expect(fieldByLabel(k), k).toBeNull();
  });

  it("読まない族へ持ち越した値は、無効の欄として見えたまま残る", async () => {
    await render(SDXL, { guidance: "5" });
    const f = fieldByLabel("guidance") as HTMLInputElement;
    expect(f.disabled).toBe(true);
    expect(f.value).toBe("5");
  });
});

describe("管理者のネガティブ", () => {
  it("固定のチップとして出て、テキスト欄には混ざらない", async () => {
    const withRow = { ...SDXL, negative: "worst quality" };
    await render(withRow);
    const fixed = [...host.querySelectorAll(".igen-fixed .igen-chip")].map((c) => c.textContent!.trim());
    expect(fixed.join(" ")).toContain("worst quality");
    expect(fixed.join(" ")).toContain("nsfw");
    expect((host.querySelector(".igen-negative") as HTMLTextAreaElement).value).toBe("");
  });
});

describe("トリガー語のチップ", () => {
  const tick = async (name: string) => {
    const box = [...host.querySelectorAll<HTMLInputElement>(".igen-lora-pick input")].find(
      (b) => b.parentElement?.textContent?.includes(name),
    )!;
    await act(async () => {
      box.click();
    });
  };

  it("選ぶと出て、外すとその LoRA の分だけ消える", async () => {
    await render(SDXL);
    expect(chips()).toEqual([]);
    await tick("detail");
    expect(chips()).toEqual(["add_detail"]);
    await tick("neon");
    expect(chips().sort()).toEqual(["add_detail", "neon_glow", "night"]);
    await tick("detail");
    expect(chips().sort()).toEqual(["neon_glow", "night"]);
  });

  // 選ぶ前の「何が付いてくるか」。チップは選んだ後の答えで、選ぶかどうかを決めている最中には
  // 何も答えていなかった。ticked になったらチップ側が同じ語を押せる形で持つので、行からは消す
  // （押せない同じ一覧が 2 つ並ぶのは 1 つより悪い）。
  it("選ぶ前に行へ出て、選んだらチップに入れ替わる", async () => {
    await render(SDXL);
    const rowOf = (name: string) =>
      [...host.querySelectorAll(".igen-lora")].find((r) => r.querySelector(".igen-lora-pick")?.textContent?.includes(name))!;
    expect(rowOf("neon").querySelector(".igen-lora-trigger")?.textContent).toContain("neon_glow");
    expect(rowOf("neon").querySelector(".igen-lora-trigger")?.textContent).toContain("night");
    await tick("neon");
    expect(rowOf("neon").querySelector(".igen-lora-trigger")).toBeNull();
    expect(chips().sort()).toEqual(["neon_glow", "night"]);
  });

  it("チップは押されるまでプロンプトへ入らない（勝手に足さない）", async () => {
    await render(SDXL);
    await tick("detail");
    const box = host.querySelector(".igen-prompt") as HTMLTextAreaElement;
    expect(box.value).toBe("");
    await act(async () => {
      (host.querySelector(".igen-triggers .igen-chip") as HTMLButtonElement).click();
    });
    expect((host.querySelector(".igen-prompt") as HTMLTextAreaElement).value).toBe("add_detail");
  });
});

const sizeChips = () => [...host.querySelectorAll<HTMLButtonElement>(".igen-size-chips .igen-chip")];
const pressedChip = () => sizeChips().find((b) => b.getAttribute("aria-pressed") === "true")?.textContent?.trim();

describe("編集のときの大きさ", () => {
  it("元画像の寸法が勝つので無効になり、理由が出る", async () => {
    await render(SDXL, { op: "edit" });
    expect(sizeChips().length).toBeGreaterThan(0);
    expect(sizeChips().every((b) => b.disabled)).toBe(true);
    expect(host.querySelector(".igen-size")!.textContent).toMatch(/元画像の大きさ|input's own dimensions/);
  });

  // ADR 0094 決定 4: sizes が空の族は disabled ではなく、欄そのものを描かない。
  it("qwen-image-edit-2509 は sizes が空なので欄ごと出ない", async () => {
    await render(QWEN_EDIT, { op: "edit" });
    expect(host.querySelector(".igen-size")).toBeNull();
  });
});

// The size is chips by orientation over the row's own list; draft.size keeps its WxH form.
describe("大きさのチップ", () => {
  const clickChip = async (label: RegExp) => {
    const b = sizeChips().find((c) => label.test(c.textContent || ""))!;
    await act(async () => b.click());
  };
  const alt = () => host.querySelector<HTMLSelectElement>(".igen-size-alt");

  it("既定・縦・正方形・横が出て、未指定なら既定が押されている", async () => {
    await render(SDXL);
    expect(sizeChips().map((b) => b.textContent?.trim())).toEqual(["モデルのデフォルト", "縦", "正方形", "横"]);
    expect(pressedChip()).toBe("モデルのデフォルト");
    expect(alt(), "nothing picked: no dimension list").toBeNull();
  });

  it("縦を押すとその形の最初の寸法になり、同じ形の候補が選べる", async () => {
    await render(SDXL);
    await clickChip(/^縦$/);
    expect(pressedChip()).toBe("縦");
    // DEFAULT_SIZES lists 896x1152 before 832x1216.
    expect(alt()!.value).toBe("896x1152");
    expect([...alt()!.options].map((o) => o.value)).toEqual(["896x1152", "832x1216"]);
    await clickChip(/^正方形$/);
    // One square candidate: shown as text, no select.
    expect(alt()).toBeNull();
    expect(host.querySelector(".igen-size")!.textContent).toContain("1024x1024");
    await clickChip(/デフォルト/);
    expect(pressedChip()).toBe("モデルのデフォルト");
  });

  it("一覧に無い寸法（エージェントの値）も形のチップに乗り、値は残る", async () => {
    await render(SDXL, { size: "768x1344" });
    expect(pressedChip()).toBe("縦");
    expect(alt()!.value).toBe("768x1344");
    expect([...alt()!.options].map((o) => o.value)).toEqual(["768x1344", "896x1152", "832x1216"]);
  });
});

// The folded details say what a press would use (the launch modal's rule).
describe("詳細の要約行", () => {
  const summary = () => host.querySelector(".igen-advanced-sum")!.textContent;
  const PARAMS: ImagegenModel = { ...SDXL, params: { steps: 15, cfg: 5 } };

  it("未入力ならモデルの既定を示し、seed の決め方も出る", async () => {
    await render(PARAMS);
    expect(host.querySelector<HTMLDetailsElement>(".igen-advanced")!.open, "folded by default").toBe(false);
    expect(summary()).toBe("デフォルト 15 steps · デフォルト cfg 5 · sampler デフォルト · scheduler デフォルト · 毎回ランダム");
  });

  it("入力した値がそのまま出る", async () => {
    await render(PARAMS, { steps: "30", cfg: "7", sampler: "euler", seedPolicy: "fixed", seed: "42", batchSize: 2 });
    expect(summary()).toBe("30 steps · cfg 7 · euler · scheduler デフォルト · seed 42 · 1 回 2 枚");
  });

  it("族が読まない摘みは要約にも出ない", async () => {
    await render(FLUX);
    expect(summary()).not.toContain("cfg");
    expect(summary()).toContain("steps");
  });

  // Review #9: the line follows the same rule as the request (draftParams): a typed value is
  // sent, an empty one leaves the model's default in force, and a knob the family does not read
  // is not on the line at all.
  const SAMPLED: ImagegenModel = { ...SDXL, params: { sampler: "dpmpp_2m", scheduler: "karras" } };

  it("sampler も scheduler も未入力ならモデル既定の両方が出る", async () => {
    await render(SAMPLED);
    expect(summary()).toContain("デフォルト dpmpp_2m");
    expect(summary()).toContain("デフォルト karras");
  });

  it("scheduler だけ入力しても既定の sampler は残る", async () => {
    await render(SAMPLED, { scheduler: "simple" });
    expect(summary()).toContain("デフォルト dpmpp_2m");
    expect(summary()).toContain("simple");
    expect(summary()).not.toContain("karras");
  });

  it("sampler を読まない族ではモデル既定の sampler も出ない", async () => {
    const NO_SAMPLER: ImagegenModel = { ...SAMPLED, knobs: ["steps", "scheduler"] };
    await render(NO_SAMPLER);
    expect(summary()).not.toContain("dpmpp_2m");
    expect(summary()).toContain("デフォルト karras");
  });

  // #1035 × review #9: the one-family knobs follow the same rule — declared by the family: typed
  // or default; not declared (a carried-over value the Agent will not apply): not on the line.
  it("guidance を読む族は既定の guidance が出て、入力するとその値になる", async () => {
    const FLUX_G: ImagegenModel = { ...FLUX, knobs: ["steps", "guidance", "sampler", "scheduler"], params: { guidance: 3.5 } };
    await render(FLUX_G);
    expect(summary()).toContain("デフォルト guidance 3.5");
    await render(FLUX_G, { guidance: "4" });
    expect(summary()).toContain("guidance 4");
    expect(summary()).not.toContain("3.5");
  });

  it("読まない族へ持ち越した guidance・shift・clip skip は要約に出ない", async () => {
    await render(SDXL, { guidance: "5", shift: "3", clipSkip: "2" });
    expect(summary()).not.toMatch(/guidance|shift|clip skip/);
  });

  it("shift と clip skip は宣言した族で出る（既定が無ければ「既定」）", async () => {
    await render({ id: "anima", family: "anima", knobs: ["steps", "shift"], params: { shift: 3 } });
    expect(summary()).toContain("デフォルト shift 3");
    await render({ ...SDXL, knobs: [...SDXL.knobs!, "clip_skip"] });
    expect(summary()).toContain("clip skip デフォルト");
  });

  it("操作が生成以外なら先頭に出る", async () => {
    await render(SDXL, { op: "edit" });
    expect(summary()?.startsWith("編集")).toBe(true);
  });
});

// ADR 0094 decision 12: the op selector and the strength slider both read the AGENT's per-model
// word (`ops`, `knobs`), the same rule the other knobs already follow — absent means an old
// Agent and the form stays fully usable.
describe("ADR 0094: 編集専用モデルの op と strength", () => {
  const opOptions = (): string[] => {
    const select = [...host.querySelectorAll("select")].find((s) =>
      [...s.options].some((o) => o.value === "generate" || o.value === "edit"),
    ) as HTMLSelectElement;
    return [...select.options].map((o) => o.value);
  };

  it("model.ops が edit だけなら選択肢も edit だけ", async () => {
    await render(QWEN_EDIT, { op: "edit" });
    expect(opOptions()).toEqual(["edit"]);
  });

  it("model.ops が無ければ（古い Agent）3 つとも選べる", async () => {
    await render(OLD);
    expect(opOptions()).toEqual(["generate", "edit", "inpaint"]);
  });

  it("model.ops のある行では 3 つとも選べる（この行は generate/edit/inpaint すべて対応）", async () => {
    await render(SDXL);
    expect(opOptions()).toEqual(["generate", "edit", "inpaint"]);
  });

  it("strength を読まない族はスライダーごと出ない", async () => {
    await render(QWEN_EDIT, { op: "edit" });
    expect(host.textContent).not.toContain("元画像をどれだけ変えるか");
    expect(host.textContent).not.toContain("How much of the input to change");
  });

  it("strength を読む族はスライダーが出る（陽性対照）", async () => {
    await render(SDXL, { op: "edit" });
    const label = fieldByLabel("元画像をどれだけ変えるか") ?? fieldByLabel("How much of the input to change");
    expect(label).not.toBeNull();
  });
});

// ADR 0082 P1, unresolved question 2: two fleet rows must be choosable, not silently collapsed
// into "the first one" — but one row is not a choice, so the picker must not clutter the form
// on every ordinary, single-engine deployment (which is most of them).
describe("fleet が複数あるときの選択", () => {
  const IMAGE: ImagegenProvider = { id: "image", fleet: true, kind: "comfy" };
  const LAN: ImagegenProvider = { id: "comfy-lan", fleet: true, kind: "comfy" };

  const providerField = () => fieldByLabel("エンジン") ?? fieldByLabel("Engine");

  it("1 本しか無ければピッカーごと出さない", async () => {
    await render(SDXL, {}, [IMAGE]);
    expect(providerField()).toBeNull();
  });

  it("0 本でも出さない", async () => {
    await render(SDXL, {}, []);
    expect(providerField()).toBeNull();
  });

  it("2 本あれば選べる。値はそれぞれの行のキー", async () => {
    await render(SDXL, {}, [IMAGE, LAN]);
    const select = providerField() as HTMLSelectElement;
    expect(select).not.toBeNull();
    const values = [...select.options].map((o) => o.value);
    expect(values).toEqual(["image", "comfy-lan"]);
  });

  it("何も選んでいなければ最初の行が既定（今までと同じ挙動）", async () => {
    await render(SDXL, {}, [IMAGE, LAN]);
    expect((providerField() as HTMLSelectElement).value).toBe("image");
  });

  it("選ぶと draft.providerId に積まれ、選択が反映される", async () => {
    let seen: ImagegenDraft | null = null;
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
    function Probe() {
      const [draft, setDraft] = useState<ImagegenDraft>({ ...emptyDraft(), model: SDXL.id });
      seen = draft;
      return (
        <GenerateForm
          draft={draft}
          patch={(p) => setDraft((d) => ({ ...d, ...p }))}
          fleetProviders={[IMAGE, LAN]}
          provider={resolveFleetProvider([IMAGE, LAN], draft.providerId)}
          models={[SDXL]}
          loras={[]}
          model={SDXL}
          samplers={[]}
          schedulers={[]}
          loraWeightMax={2}
          alwaysNegative=""
          busy={false}
          trialFull={false}
          queueFull={false}
          onTrial={() => {}}
          onEnqueue={() => {}}
        />
      );
    }
    await act(async () => {
      root.render(<Probe />);
    });
    const select = providerField() as HTMLSelectElement;
    await act(async () => {
      select.value = "comfy-lan";
      select.dispatchEvent(new Event("change", { bubbles: true }));
    });
    expect(seen!.providerId).toBe("comfy-lan");
    expect((providerField() as HTMLSelectElement).value).toBe("comfy-lan");
  });

  // A row a stored draft named that no longer exists (removed, or a different deployment's
  // draft) must read the same as "no choice" — the first ready row — never as an error.
  it("消えた行を選んでいた draft は最初の行に読み替わる", async () => {
    await render(SDXL, { providerId: "gone" }, [IMAGE, LAN]);
    expect((providerField() as HTMLSelectElement).value).toBe("image");
  });
});

// 🔴 The option's TEXT is the name and its VALUE is the id (ADR 0090). A member never sees an S3
// key, so the id buys them nothing — and after ADR 0089 a catalogue routinely holds two sizes of
// one model, whose ids differ by a few characters and say nothing about which is which. The value
// must not move: it is what the generation names.
describe("モデルの選択肢 (ADR 0090)", () => {
  const NAMED: ImagegenModel = { ...SDXL, id: "qwen-image_q8", label: "unsloth/Qwen-Image-GGUF Q8_0" };

  it("draws the label and still sends the id", async () => {
    await render(NAMED);
    const option = document.querySelector<HTMLOptionElement>(`option[value="${NAMED.id}"]`)!;
    expect(option).toBeTruthy();
    expect(option.textContent).toBe("unsloth/Qwen-Image-GGUF Q8_0");
    expect(option.value).toBe("qwen-image_q8");
  });

  it("falls back to the id for a model the catalogue composed no name for", async () => {
    await render(SDXL);
    expect(document.querySelector<HTMLOptionElement>(`option[value="${SDXL.id}"]`)!.textContent).toBe("sdxl-base");
  });
});

// ADR 0094 decision 5 (P3): the number of reference pictures is the chosen MODEL's, and the form
// has to hold it — the Agent's own refusal reaches a queued job as a failed job rather than as a
// message beside the field the member would have to change. The instruction-edit families read
// two; everything else, and every Agent from before the ADR, reads one.
describe("参照画像の枚数 (ADR 0094 decision 5)", () => {
  const TWO: ImagegenModel = { ...QWEN_EDIT, max_inputs: 2 };
  const addRow = () => host.querySelector(".igen-inputs .igen-row");
  const listed = () => [...host.querySelectorAll(".igen-input-list li span[title]")].map((s) => s.getAttribute("title"));

  it("2 枚読む族は 2 枚目まで足せて、そこで入力欄が消える", async () => {
    await render(TWO, { op: "edit", inputs: ["a.png"] });
    expect(listed()).toEqual(["a.png"]);
    expect(addRow(), "one of two: the field is still offered").toBeTruthy();

    await render(TWO, { op: "edit", inputs: ["a.png", "b.png"] });
    expect(listed()).toEqual(["a.png", "b.png"]);
    expect(addRow(), "two of two: offering a third is offering a refusal").toBeFalsy();
  });

  it("枚数を言わない Agent では 1 枚で止まる", async () => {
    await render(QWEN_EDIT, { op: "edit", inputs: [] });
    expect(addRow(), "no picture yet: the field is offered").toBeTruthy();

    await render(QWEN_EDIT, { op: "edit", inputs: ["a.png"] });
    expect(addRow(), "absent max_inputs must mean 1, the shape every route had").toBeFalsy();
  });
});

// ADR 0081 decision 9's own words: painting a mask needs a canvas this Console does not have, but
// "a mask file passed by path works from day one". Until now it did not — the op selector offered
// `inpaint` (every family claims it, and ADR 0094 added the instruction-edit pair) while nothing
// in this feature ever set `mask`, so pressing it queued a job that failed at the Agent with
// "inpaint needs a mask image". The member read that in the job list, not beside the field.
describe("ADR 0081 決定 9: inpaint のマスク", () => {
  const maskField = () =>
    [...host.querySelectorAll(".igen-inputs")].find(
      (d) => d.querySelector(".igen-label")?.textContent?.includes("マスク"),
    ) ?? null;
  const enqueue = () =>
    [...host.querySelectorAll("button")].find((b) => b.className.includes("ui-btn-primary")) as HTMLButtonElement;
  const trial = () =>
    [...host.querySelectorAll("button")].find((b) => b.textContent?.includes("テスト生成")) as HTMLButtonElement | undefined;

  it("inpaint のときだけマスクの欄が出る", async () => {
    await render(SDXL, { op: "generate" });
    expect(maskField(), "generate has nothing to mask").toBeNull();
    await render(SDXL, { op: "edit" });
    expect(maskField(), "an edit has nowhere to put one — the Agent ignores it").toBeNull();
    await render(SDXL, { op: "inpaint" });
    expect(maskField(), "inpaint is the one op that needs it").not.toBeNull();
  });

  it("マスクが無いうちは投入も試しも押せない", async () => {
    await render(SDXL, { op: "inpaint", inputs: ["photo.png"] });
    expect(enqueue().disabled, "queuing without a mask is a job that fails at the Agent").toBe(true);
    expect(trial()?.disabled, "a trial is a real run too").toBe(true);

    // The positive control: the SAME form with a mask releases both, so what is held above is the
    // mask and not something else about an inpaint.
    await render(SDXL, { op: "inpaint", inputs: ["photo.png"], mask: "m.png" });
    expect(enqueue().disabled).toBe(false);
    expect(trial()?.disabled).toBe(false);
  });

  it("マスクは 1 枚で、そこで入力欄が消える", async () => {
    await render(SDXL, { op: "inpaint", mask: "" });
    expect(maskField()!.querySelector(".igen-row"), "no mask yet: the field is offered").toBeTruthy();
    await render(SDXL, { op: "inpaint", mask: "m.png" });
    expect(maskField()!.querySelector(".igen-row"), "one is the ceiling: offering a second is offering a refusal")
      .toBeFalsy();
  });

  it("参照画像とマスクは別の欄で、同時に出る（取り違えの陰性対照）", async () => {
    await render(SDXL, { op: "inpaint", inputs: ["photo.png"], mask: "m.png" });
    const pickers = [...host.querySelectorAll(".igen-inputs")];
    expect(pickers.length, "two pickers, not one doing double duty").toBe(2);
    const shown = pickers.map((p) => [...p.querySelectorAll("li span[title]")].map((s) => s.getAttribute("title")));
    expect(shown).toEqual([["photo.png"], ["m.png"]]);
  });

  it("the jobs explanation sits behind the field's ⓘ", async () => {
    await render(SDXL);
    const panel = [...host.querySelectorAll<HTMLElement>(".ui-field-info-panel")].find((p) => p.textContent === t("imggen.jobs_hint"));
    expect(panel?.hidden).toBe(true);
    expect(host.querySelector(".igen-hint")?.textContent).not.toContain(t("imggen.jobs_hint"));
    act(() => (panel!.previousElementSibling!.querySelector(".ui-field-info") as HTMLButtonElement).click());
    expect(panel?.hidden).toBe(false);
  });

  it("gives each rendered form its own jobs-field id, so a label focuses its own input", async () => {
    await render(SDXL);
    const second = document.createElement("div");
    document.body.appendChild(second);
    const root2 = createRoot(second);
    await act(async () => {
      root2.render(<Harness model={SDXL} />);
    });
    const labels = [...document.querySelectorAll<HTMLLabelElement>("label.igen-label")].filter((l) => l.textContent === t("imggen.jobs"));
    expect(labels).toHaveLength(2);
    expect(labels[0].htmlFor).not.toBe(labels[1].htmlFor);
    for (const l of labels) expect(document.getElementById(l.htmlFor)?.tagName).toBe("INPUT");
    expect(labels[1].control).toBe(second.querySelector(`#${CSS.escape(labels[1].htmlFor)}`));
    await act(async () => root2.unmount());
  });
});
