// mcpelicit/translate — what the confirmation card shows of the server's own words, in the
// reader's language (#5449).
//
// Two sources, kept apart on purpose:
//
//   - Google's known choice values get a label from OUR catalogue (en/ja). It costs no model run
//     and cannot be bent by a translation, but it only stands for a value on a server we can
//     tell is Google's (googleapis.com origin): another server may give ALLOW_ONCE any meaning
//     and any label, and its own wording is then what the member has to read.
//   - Everything else the server wrote (message, field title, other labels) goes through the
//     member's own translation, the question card's (questionTranslate.ts, useTranslate). No
//     translation is shared between members or kept by the Control Plane: a shared translation
//     of an approval prompt would let one bad result show "Don't allow" as "Allow" to everyone.
//
// Display only. The answer is built from each option's `value` (McpElicitCard toChoices), never
// from a label, and the tool, server, origin and arguments never pass through here.
import { t, useLocale, type MsgKey } from "../../lib/i18n/index.ts";
import { useSettings } from "../../lib/settings.ts";
import { useQuestionTranslate, type QuestionTranslateView } from "../mirror/questionTranslate.ts";
import { targetLang } from "../mirror/translate.ts";
import type { Question } from "../mirror/transcript/types.ts";
import { useTranslate } from "../mirror/useTranslate.ts";
import type { McpElicitation, McpElicitField } from "./store.ts";

// Values Google's confirmation forms are known to offer (ADR 0146). The per-email value ("Always
// allow for this email") is not listed: its exact spelling has not been read from a live form
// (see the #5449 live check), and a guessed value would only ever be dead weight. Until it is
// known, that option goes through the translation like any unknown one.
const KNOWN_CHOICES: Record<string, MsgKey> = {
  ALLOW_ONCE: "mcpelicit.choice.allow_once",
  DENY_ONCE: "mcpelicit.choice.deny_once",
  ALLOW_TOOL_ALWAYS: "mcpelicit.choice.allow_tool_always",
};

/** isGoogleServer reports whether the call went to a Google API host. The origin is the
 *  relay's own reading of the server's URL (scheme, host, port), not anything the server says. */
export function isGoogleServer(origin: string | undefined): boolean {
  if (!origin) return false;
  try {
    const u = new URL(origin);
    return u.protocol === "https:" && (u.hostname === "googleapis.com" || u.hostname.endsWith(".googleapis.com"));
  } catch {
    return false;
  }
}

/** catalogLabel is our label for a known choice value on a Google server, else undefined. */
export function catalogLabel(e: McpElicitation, value: string): string | undefined {
  if (!isGoogleServer(e.origin) || !Object.hasOwn(KNOWN_CHOICES, value)) return undefined;
  return t(KNOWN_CHOICES[value]);
}

/** A card position: input index and field index (-1 for an input's message alone). */
type Slot = { ii: number; fi: number };

/** elicitQuestions lays the card out as the question card's shape, one entry per field (an
 *  input with no fields gets one for its message), so the question card's marked request, reply
 *  parsing and repair of dropped fields apply unchanged. Options we label ourselves go out
 *  empty and are never asked of the model. `slots` maps each entry back to the card. */
export function elicitQuestions(e: McpElicitation): { questions: Question[]; slots: Slot[] } {
  const questions: Question[] = [];
  const slots: Slot[] = [];
  e.inputs.forEach((input, ii) => {
    if (!input.fields.length) {
      questions.push({ question: input.message });
      slots.push({ ii, fi: -1 });
      return;
    }
    input.fields.forEach((f, fi) => {
      questions.push({
        header: f.title,
        question: fi === 0 ? input.message : undefined,
        options: f.options.map((o) => ({ label: catalogLabel(e, o.value) !== undefined ? "" : o.label })),
      });
      slots.push({ ii, fi });
    });
  });
  return { questions, slots };
}

/** ElicitView is what the card reads its texts through. Every method falls back to the
 *  original, so a field whose translation is missing shows what the server wrote. */
export interface ElicitView {
  translate?: QuestionTranslateView;
  message: (ii: number) => string | undefined;
  title: (ii: number, fi: number) => string | undefined;
  /** The field with each option's label as shown (a catalogue label, a translated one, or the
   *  server's own). Values are untouched. */
  field: (e: McpElicitation, ii: number, fi: number) => McpElicitField;
}

export function useElicitView(e: McpElicitation): ElicitView {
  const settings = useSettings();
  const locale = useLocale();
  // One language rule for every placement: the answer language when one is fixed, else the
  // Console's locale. A card in a toast has no mirror of its own, but its session still names
  // where a translation can be asked for. A call no session could be named for has none, so its
  // text stays as the server wrote it (the known labels still read in the Console's language).
  const tx = useTranslate({
    session: e.session || "",
    lang: targetLang(settings.outputLanguage, locale),
    enabled: settings.mirrorTranslateEnabled !== false,
    auto: settings.mirrorAutoTranslate === true,
  });
  const { questions, slots } = elicitQuestions(e);
  const view = useQuestionTranslate(tx, questions);
  const shown = !view || view.shown; // nothing to toggle: the catalogue's labels are all there is
  const at = (ii: number, fi: number) => {
    const i = slots.findIndex((s) => s.ii === ii && s.fi === fi);
    return i < 0 || !view?.shown ? undefined : view.questions[i];
  };
  return {
    translate: view,
    message: (ii) => {
      const i = slots.findIndex((s) => s.ii === ii && (s.fi <= 0));
      return i < 0 || !view?.shown ? undefined : view.questions[i].question;
    },
    title: (ii, fi) => at(ii, fi)?.header,
    field: (e, ii, fi) => {
      const f = e.inputs[ii].fields[fi];
      const q = at(ii, fi);
      return {
        ...f,
        options: f.options.map((o, oi) => {
          const own = shown ? catalogLabel(e, o.value) : undefined;
          return { value: o.value, label: own ?? q?.options?.[oi]?.label ?? o.label };
        }),
      };
    },
  };
}
