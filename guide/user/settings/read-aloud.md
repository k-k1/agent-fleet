---
audience: "anyone who wants to hear session and assistant replies read aloud"
source_of_truth: "the Console's Settings > \"Read aloud\" screen"
---

# Use read-aloud

English | [日本語](read-aloud.ja.md)

Have session and assistant replies read aloud so you can follow responses and prompts without watching the screen.

## Start reading aloud

Open **⚙ Settings → "Read aloud"** and set "**Read aloud**" to "**On**". It is off by default.

![The "Read aloud" tab of Settings, with "Read aloud" on, and the playback in the background, voice engine and read-aloud language settings](../../assets/settings-tts-en-light.webp)

- The on/off toggle applies only to this browser. All other settings are stored on the server and shared across your browsers and devices.
- When enabled, new replies in the active pane are read aloud sentence by sentence. Any reply can also be replayed at any time using the turn's "**Read aloud**" button.
- Use "**Playback in the background**" to choose behavior while another browser tab is active: "**Don't play**", "**Lower volume**" (default), or "**Normal**".

## Choose the voice

Configure voice options under the "**Voice**" section.

| Setting | Description |
|---|---|
| Voice engine | Choose from "**Auto**" (default), "**Zundamon**", or "**Polly**". "**Auto**" uses Zundamon (VOICEVOX) for Japanese and AWS Polly for other languages or while the engine is stopped. |
| Read-aloud language | Choose from "**Auto**" (follows display language), "**Japanese**", or "**English**". With "**Auto**" selected as the engine, English text uses Polly. |
| Speaker (Zundamon), Speaker (Polly) | Select the voice for each speech engine. |
| Use a different voice per session | Assigns a voice based on the session name so you can distinguish sessions by ear. On by default. |
| Characters | Configure the characters assigned to sessions along with each character's style and speed. Select ▶ to preview. |
| Vary emotion by content | Switches speech style between sentences about errors/failures and sentences about success/completion. |
| Reading speed | Choose from "**Slow**", "**Normal**", "**Fast**" (default), or "**Faster**". |

- "**Read-aloud language**" is independent of the assistant's "**Reply language**". Switching only chat replies to English does not alter the voice setting.
- On deployments without a VOICEVOX engine, all speech uses Polly and Zundamon options are hidden.
- When the Zundamon engine is stopped, a notice and a "**Call Zundamon**" button appear. Calling it starts playback in about a minute; Polly reads in the meantime.

## Choose when it reads

Configure automatic triggers under the "**Auto read-aloud**" section.

| Setting | Description |
|---|---|
| Auto-read new replies | Reads new replies arriving in the active pane automatically. On by default. |
| Read the work-in-progress quietly | Also reads intermediate tool activity quietly. |
| Read across all open panes | Reads new replies arriving in non-active open panes as well. |
| Summarize long replies before reading | Uses AI to summarize replies longer than roughly 500 characters into two sentences before reading. Requires the workspace to be running. |
| Read confirmations/questions | Reads the prompt and options when a question card, plan approval, or permission request arrives. |

Announcing unwatched sessions by voice is configured separately ([Get notified](notifications.md#be-told-by-voice)).

## Tune how it reads

Adjust pronunciation and caching under the "**How it reads**" section.

| Setting | Description |
|---|---|
| Abbreviate code snippets when reading | Reads only the opening of backtick-delimited code snippets and skips the remainder. |
| Pause after particles | Inserts a brief pause when a Japanese particle (を, は, で, に, と) is followed by kanji. |
| Read English in katakana | Reads English words in katakana pronunciation using Zundamon's voice. |
| Reading dictionary | Specify one entry per line in `written=reading` format. Lines starting with `#` are treated as comments. |

```text
GPT-4=ジーピーティーフォー
神=かみ
```

- Entries in the reading dictionary are applied before other reading rules. A tenant-wide dictionary configured by an administrator applies alongside yours, with your personal entries taking precedence for identical written forms.
- "**Audio cache**" under "**Advanced**" controls how long generated audio is cached so repeated text plays without delay.

## Reset it

Select "**Reset settings to initial state**" at the bottom of the screen to restore all read-aloud settings to their defaults. Your reading dictionary is preserved.

## Troubleshooting

### "This deployment has no VOICEVOX engine" and nothing is read

The voice engine is set to "**Zundamon**", but this deployment does not include a VOICEVOX engine. Switch the voice engine to "**Auto**" or "**Polly**".

### Japanese is read in a Polly voice

Polly reads as a fallback while the Zundamon engine is not running. If the engine is stopped, select "**Call Zundamon**". If the tab says "An administrator has switched Zundamon off", only Polly is available.

### Nothing is heard from another tab

Verify that "**Playback in the background**" is not set to "**Don't play**".

## Related

- [Get notified](notifications.md): announce unwatched sessions by voice
- [Change the display and your account](display.md)
