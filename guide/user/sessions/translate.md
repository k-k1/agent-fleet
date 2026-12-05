---
audience: "Anyone who wants to read an agent reply translated into their display language"
source_of_truth: "\"Translate\" in the Console's chat view of a session (the mirror), and ⚙ Settings > \"AI assistance\""
---

# Read an answer in your own language

English | [日本語](translate.ja.md)

When an agent replies in a language you do not read, you can translate just that reply with a single click. Unlike sending another prompt such as "please answer in English", **no session turn is consumed** and the conversation context stays unchanged.

## Translate a reply

1. In the chat view, press **"Translate"** under an answer (a single out-of-session model call translates that reply into your display language).
2. Press **"Original"** to switch back to the agent's original text (no model call is made).

![An answer from Claude written in Japanese. Its bottom row holds the time, token counts, and the "Translate" and "Copy" buttons](../../assets/conv-translate-en-light.webp)

- Replies translate into the Console's display language (or the language fixed under **Reply language** in **⚙ Settings → "Assistant"**, if set to 日本語 or English).
- **Only prose is translated.** Code blocks, commands, file paths, and tool output stay untouched.
- Highlights are attached to the original text and are hidden while viewing a translation.
- Pending question cards also offer **"Translate"**; only the display changes, and submitting still sends the original option.

## When the button appears

| Answer state | Button visibility |
|---|---|
| Written in a language other than your display language | Shown. |
| Written in English with a few Console labels ("Disabled", "On demand", etc.) or product names | Shown. |
| Substantially mixes both languages | Hidden (re-translating readable mixed text adds no value). |
| Inside a session shared by another member | Hidden (translation runs in the session owner's workspace). |

## Token usage and caching

- **Tokens are spent only when you press Translate.** Usage is recorded under `"Answer translation (mirror)"`.
- **Translations persist until the session is deleted.** Re-opening the same text costs nothing and shows the cached translation across panes and mobile devices.
- Changing the translation agent or model causes the next press to translate afresh; translations from the previous combination remain cached if you switch back.

## Change settings

Configure translation under **Answer translation (mirror)** in **⚙ Settings → "AI assistance"**:

| Setting | Behavior |
|---|---|
| **Answer translation (mirror)** off | Hides the **"Translate"** button completely. |
| **Translate automatically** on | Automatically translates replies as turns finish (off by default). |

Automatic translation applies only to replies that arrive while you have the session open; earlier messages already on screen are not translated automatically (the manual button remains available). Among translation settings, only automatic translation consumes tokens without clicking.

## Related

- [Reply to a session](reply.md): chat view and question cards
- [Save a conversation as Markdown](export.md): save a conversation as a file
