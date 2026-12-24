---
audience: "anyone who wants to run Pi in sessions"
source_of_truth: "the Console's Settings > Model credentials, the Pi card in Settings > Agents, and the approval card in a Pi session"
---

# Connect Pi

English | [日本語](pi.ja.md)

Run Pi in Managed sessions on a Gemini API key, an OpenAI API key or a ChatGPT subscription. Pi asks for your approval before every tool call. It comes with the workspace image, so there is nothing to install.

## Connect

Open **⚙Settings → Model credentials** and set up at least one of these routes. A route is offered only if your organization allows it.

| Route | Billing | Procedure | Model |
|---|---|---|---|
| Gemini API | Per use | Save a Gemini API key under Google | Gemini 4 Hydrogen |
| OpenAI API | Per use | Save an OpenAI API key under OpenAI | GPT-6 Luna |
| ChatGPT Subscription | Your ChatGPT account | [Sign in on the "Pi · ChatGPT" card](#sign-in-with-chatgpt) | Chosen from your account's list |

Once a route is set up, Pi appears in the launch menu.

### Sign in with ChatGPT

This sign-in is separate from the one codex uses, so sign in here even if codex is connected.

1. Press "**Connect**" on the "**Pi · ChatGPT**" card and sign in to ChatGPT in the tab that opens.
2. If the browser shows a success page, select "**Done**" on the card.
3. If the last page cannot be opened, which is usual when the workspace runs on another computer, copy the full URL from the browser's address bar and select "**Complete with copied URL**".

If the browser does not allow reading the clipboard, paste the URL into "**Final redirect URL**" and select "**Done**".

## Start a session

Select Pi in the launch dialog, then the route and the model. Pi has no default route: a launch without one is refused.

The session keeps the route and the key or account it was started with. It never moves to another route by itself.

## Approve tool calls

Pi waits on a card in the conversation before each tool call, including reading and editing files and running commands.

- "**Allow**" runs that one call. The next call asks again.
- "**Deny**" stops that call only, and the session keeps going.
- There is no setting to skip the approvals.
- An allowed command runs with the same access as you have in the workspace. Read it before you allow it.

## Notes

- **It runs as Managed only.** It cannot start in Terminal (CLI).
- **MCP servers are not available in Pi sessions**, including Agent Fleet's own tools: agent memory, child sessions and messages between sessions.
- Images and other attachments, plan mode, scheduled runs, the chat bridge and handoff to another session are not supported. [The capability table](../../ref/agents.md#capabilities) compares the agents.
- Type `/skill:` to choose a skill ([Call a skill or a command](../sessions/skills.md)).
- Your [agent instructions](instructions.md) apply from the next start of the session.
- When a ChatGPT usage limit stops a turn, the session does not resume by itself.

## Troubleshooting

### Pi is not in the launch menu

- Check that a key is saved or the "**Pi · ChatGPT**" card says "**Connected**".
- Check that "**Use this agent**" is on for Pi in **⚙Settings → Agents**.
- Ask your administrator whether your organization allows Pi and the route.

### A stopped session does not start again

A session starts again only with the key or account it was started with. After you replaced or removed the key, or signed in again or with another account on the "**Pi · ChatGPT**" card, start a new session. For an API key, you can also save the original key again.

## Related

- [Choose an agent](choose.md)
- [Agents reference](../../ref/agents.md)
