---
audience: "anyone who wants to run Pi in sessions"
source_of_truth: "the Pi page and the shared keys' pages in the Console's Settings > Agents, and the approval card in a Pi session"
---

# Connect Pi

English | [日本語](pi.ja.md)

Run Pi in Managed sessions on a Gemini API key, an OpenAI API key or a ChatGPT subscription. Pi asks for your approval before every tool call. It comes with the workspace image, so there is nothing to install.

## Connect

Set up at least one of these routes in **⚙Settings → Agents**. A route is offered only if your organization allows it.

| Route | Billing | Procedure | Model |
|---|---|---|---|
| Gemini API | Per use | Save the key on the **Gemini API key** page, under "Shared keys and providers" | Gemini 4 Hydrogen |
| OpenAI API | Per use | Save the key on the **OpenAI API key** page, under "Shared keys and providers" | GPT-6 Luna |
| ChatGPT Subscription | Your ChatGPT account | [Sign in on the **Pi** page](#sign-in-with-chatgpt) | Chosen from your account's list |

Once a route is set up, Pi appears in the launch menu.

### Sign in with ChatGPT

This sign-in is separate from the one codex uses, so sign in here even if codex is connected.

1. Open **⚙Settings → Agents → Pi** and press "**Connect**" on the "**Pi · ChatGPT**" card. When you are connected already, the button is "**Re-authenticate**".
2. Open the sign-in link that appears on the card, and sign in to ChatGPT.
3. If the browser shows a success page, select "**Done**" on the card.
4. If the last page cannot be opened, which is usual when the workspace runs on another computer, copy the full URL from the browser's address bar and select "**Complete with copied URL**".

If the browser does not allow reading the clipboard, paste the URL into "**Final redirect URL**" and select "**Done**".

## Start a session

Select Pi in the launch dialog, then the route and the model. To have a route selected for you, set "**Default route**" for Pi in **⚙Settings → Agents**. Without it, choose the route at each launch.

The session keeps the route and the API key or ChatGPT sign-in it was started with. It never moves to another route by itself.

## Attach files and images

Add a file with **＋** beside the message box, by pasting it, or by dropping it on the conversation. The launch dialog takes attachments for the first message too.

- The message gives Pi the path of each file. When Pi tries to open one with its read tool, it asks you to approve that call. "**Allow**" lets it read the file. "**Deny**" stops that call, and Pi does not get the contents from it.
- On all three routes (Gemini API, OpenAI API and ChatGPT Subscription), an image read this way reaches a model that accepts images.

## Approve tool calls

Pi waits on a card in the conversation before each tool call, including reading and editing files and running commands.

- "**Allow**" runs that one call. The next call asks again.
- "**Deny**" stops that call only, and the session keeps going.
- "**Stop**", below the card, ends the whole turn without running the waiting call.
- There is no setting to skip the approvals.
- An allowed command runs with the same access as you have in the workspace. Read it before you allow it.

## Notes

- **It runs as Managed only.** It cannot start in Terminal (CLI).
- **MCP servers are not available in Pi sessions**, including Agent Fleet's own tools: agent memory, child sessions and messages between sessions.
- Plan mode, scheduled runs, the chat bridge and handoff to another session are not supported. [The capability table](../../ref/agents.md#capabilities) compares the agents.
- Type `/skill:` to choose a skill ([Call a skill or a command](../sessions/skills.md)).
- Your [agent instructions](instructions.md) apply from the next start of the session.
- When a ChatGPT usage limit stops a turn, the turn does not resume by itself.

## Troubleshooting

### Pi is not in the launch menu

- Check that a key is saved or the "**Pi · ChatGPT**" card says "**Connected**".
- Check that "**Use this agent**" is on in **⚙Settings → Agents → Pi**.
- Ask your administrator whether your organization allows Pi and the route.

### A stopped session does not start again

A session is tied to the API key or the ChatGPT sign-in it was started with.

- **API key**: after you replaced or removed the key, save the original one again, or start a new session.
- **ChatGPT**: every new sign-in on the "**Pi · ChatGPT**" card is a new connection, even with the same account. Start a new session.

## Related

- [Choose an agent](choose.md)
- [Agents reference](../../ref/agents.md)
