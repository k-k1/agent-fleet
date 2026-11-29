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
import { useEffect, useState } from "react";
import { t, useLocale, type MsgKey } from "../../lib/i18n/index.ts";
import { useSettings } from "../../lib/settings.ts";
import { questionTranslateSource, translationMarkers, useQuestionTranslate, type QuestionTranslateView } from "../mirror/questionTranslate.ts";
import { TRANSLATE_MAX_PART_BYTES, targetLang } from "../mirror/translate.ts";
import type { Question } from "../mirror/transcript/types.ts";
import { useTranslate } from "../mirror/useTranslate.ts";
import { argTable } from "./argsTable.ts";
import { ownerKey, type McpElicitation } from "./store.ts";
import type { TranscriptTranslateWiring } from "../mirror/useTranslate.ts";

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

// Heads every request of this card (an inline code line the parser drops, and prose detection
// skips), so its text, and the cache entry for it, can never be the question card's.
export const HEAD = "`MCP.confirm`";

// The server's text goes into the question card's marked layout. A text with a marker's token
// anywhere (a model may move it to a line start) could, once the reply is split back, hand a body to a marker it did not get; a
// reply cannot tell that from a field the model dropped. Such a text is not sent at all (its
// field shows the server's original), rather than repaired.
const MARKER_LINE = /`Q\d+\./;
const clean = (s: string | undefined) => (s && MARKER_LINE.test(s) ? undefined : s);

/** guardReply gives a reply back only when every marker in it was asked for exactly once. A
 *  marker twice, or one the request never had, means the text of the server got a say in the
 *  structure: the whole reply is dropped and the card shows its originals. (A marker missing is
 *  fine; the repair pass and the original cover it.) */
export function guardReply(source: string, reply: string | undefined): string | undefined {
  if (reply === undefined) return undefined;
  const asked = new Set(translationMarkers(source));
  const got = translationMarkers(reply);
  return got.length === new Set(got).size && got.every((m) => asked.has(m)) ? reply : undefined;
}

/** guardTx is tx with every reply read through guardReply. */
function guardTx(tx: TranscriptTranslateWiring | undefined): TranscriptTranslateWiring | undefined {
  return tx && { ...tx, get: (text) => guardReply(text, tx.get(text)) };
}

/** A card position: input index and field index (-1 for an input's message alone); ii -1 is the
 *  description of argument number fi in the arguments table. */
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
      questions.push({ question: clean(input.message) });
      slots.push({ ii, fi: -1 });
      return;
    }
    input.fields.forEach((f, fi) => {
      questions.push({
        header: clean(f.title),
        question: fi === 0 ? clean(input.message) : undefined,
        options: f.options.map((o) => ({ label: catalogLabel(e, o.value) !== undefined ? "" : (clean(o.label) ?? "") })),
      });
      slots.push({ ii, fi });
    });
  });
  // The table's descriptions are the tool's own words about each argument (never a value).
  argTable(e)?.forEach((row, ai) => {
    if (!row.description) return;
    questions.push({ question: clean(row.description) });
    slots.push({ ii: -1, fi: ai });
  });
  return { questions, slots };
}

/** How a shown label came to be: our catalogue's, the member's translation of the server's, or
 *  the server's own words. */
export type LabelKind = "catalog" | "model" | "server";

/** ElicitView is what the card reads its texts through. Every method falls back to the
 *  original (undefined for a text, the server's label for an option), so a field whose
 *  translation is missing or was refused shows what the server wrote. */
export interface ElicitView {
  translate?: QuestionTranslateView;
  /** Translations of the server's words, only while the translation is shown (the card's own
   *  toggle, not the shared store's, decides). */
  message: (ii: number) => string | undefined;
  title: (ii: number, fi: number) => string | undefined;
  /** The translation of argument number ai's description in the table. */
  description: (ai: number) => string | undefined;
  /** Each option of a field as shown, value untouched. Our catalogue's labels do not depend on
   *  the translation (its switch, its toggle, a session): a known value reads the same always. */
  options: (e: McpElicitation, ii: number, fi: number) => Array<{ value: string; label: string; kind: LabelKind }>;
}

// The translation's text for a field, or undefined when it is what was sent (or nothing was
// sent for it): nothing was translated there, and the server's own text shows.
const translated = (got: string | undefined, sent: string | undefined) =>
  got === undefined || got === sent ? undefined : got;

// One request part holds this much (session_translate.go translateMaxPartBytes, mirrored in
// TRANSLATE_MAX_PART_BYTES). A card is only ever offered for translation when its request fits
// in ONE part, with room for the follow-up's extra line: a split request would cut between
// markers (the Agent trims each part's ends) and span several posts, which would go out under
// whichever tenant is current by then. A bigger card keeps the server's text and our catalogue.
const FITS = TRANSLATE_MAX_PART_BYTES - 256;
const fits = (source: string) => new TextEncoder().encode(source).length <= FITS;

export function useElicitView(e: McpElicitation): ElicitView {
  // Which language this card shows once a translation exists. Held per card, never in the shared
  // translation store: two cards with the same text must flip on their own, and flipping must
  // never reach the server.
  const [orig, setOrig] = useState(false);
  const settings = useSettings();
  const locale = useLocale();
  // One language rule for every placement: the answer language when one is fixed, else the
  // Console's locale. A card in a toast has no mirror of its own, but its session still names
  // where a translation can be asked for. A call no session could be named for has none, so its
  // text stays as the server wrote it. The cache is scoped to the tenant and member the card
  // was read for: session names are only unique within one.
  const raw = useTranslate({
    session: e.session || "",
    scope: ownerKey(),
    lang: targetLang(settings.outputLanguage, locale),
    enabled: settings.mirrorTranslateEnabled !== false,
    auto: settings.mirrorAutoTranslate === true,
  });
  const { questions, slots } = elicitQuestions(e);
  const tx = fits(questionTranslateSource(questions, HEAD)) ? guardTx(raw) : undefined;
  const source = tx ? questionTranslateSource(questions, HEAD) : "";
  const held = !!tx && !!source && tx.get(source) !== undefined;
  const base = useQuestionTranslate(tx, questions, "", true, HEAD);
  // A translation that is already held (an earlier press, another card of the same text) is the
  // default: switched on here, which asks for nothing because every text is in hand.
  const baseShown = !!base?.shown;
  const baseShow = base?.show;
  // show, not toggle: two cards of one text mount in the same tick on the same stale snapshot,
  // and a toggle from the second would switch the first one's translation back off.
  useEffect(() => {
    if (held && !baseShown) baseShow?.();
  }, [held, baseShown, baseShow]);
  // One toggle for the whole card. Pressed with the translation not loaded yet it asks for it;
  // after that it only flips which language this card draws.
  const view: QuestionTranslateView | undefined = base && {
    ...base,
    shown: base.shown && !orig,
    toggle: () => {
      if (!base.shown) {
        setOrig(false);
        base.toggle();
      } else setOrig(!orig);
    },
  };
  const shown = !!view?.shown;
  const slot = (ii: number, fi: number) => slots.findIndex((s) => s.ii === ii && s.fi === fi);
  const q = (ii: number, fi: number) => {
    const i = slot(ii, fi);
    return shown && i >= 0 ? { got: view!.questions[i], sent: questions[i] } : undefined;
  };
  return {
    translate: view,
    message: (ii) => {
      const x = q(ii, e.inputs[ii].fields.length ? 0 : -1);
      return x && translated(x.got.question, x.sent.question);
    },
    description: (ai) => {
      const x = q(-1, ai);
      return x && translated(x.got.question, x.sent.question);
    },
    title: (ii, fi) => {
      const x = q(ii, fi);
      return x && translated(x.got.header, x.sent.header);
    },
    options: (e, ii, fi) => {
      const x = q(ii, fi);
      return e.inputs[ii].fields[fi].options.map((o, oi) => {
        // Pressed "Original": the whole card is the server's, our catalogue's labels included.
        const own = orig && view ? undefined : catalogLabel(e, o.value);
        if (own !== undefined) return { value: o.value, label: own, kind: "catalog" as const };
        const m = x && translated(x.got.options?.[oi]?.label, x.sent.options?.[oi]?.label);
        return m === undefined ? { value: o.value, label: o.label, kind: "server" as const } : { value: o.value, label: m, kind: "model" as const };
      });
    },
  };
}
