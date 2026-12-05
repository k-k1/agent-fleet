---
audience: "anyone who wants sessions to run on the deployment's llama.cpp engine or on their own llama-server"
source_of_truth: "the llama.cpp card in the Console's Settings > Model credentials, and its behavior in Settings > Agents"
---

# Use lcpp

English | [日本語](lcpp.ja.md)

Use lcpp to run models on the deployment's llama.cpp engine or a custom llama-server. Start from the launch dialog without a vendor account, sign-in or installation.

Select "**Launch llama.cpp**" in the launch dialog to run a session on the deployment engine. If the engine is stopped, it starts on the first turn.

## Enable llama.cpp

"**Use llama.cpp**" on the **llama.cpp** card in **⚙Settings → Agents** enables or disables lcpp. It is on by default.

- Turning it off hides lcpp from the launch screens and rejects launches from other routes.
- Running sessions continue after lcpp is turned off.

## Connect to your own llama-server

To use a llama-server on your own network, enter it under "**Your own connection**" on the **llama.cpp** card in **⚙Settings → Model credentials** (under **Self-hosted**).

![The llama.cpp card on Model credentials: "Your own connection" holds http://192.168.0.10:8080, reported reachable with the model it found, with a "Check connection" button below](../../assets/agents-lcpp-en-light.webp)

1. Enter the URL (`http://192.168.0.10:8080`, say) and, if needed, an API key.
2. Press "**Check connection**". The card shows the build, context window and models.

When a custom endpoint is configured, the following behavior applies.

- The launch dialog lists the models available on the configured server.
- lcpp sessions connect directly to the configured server, bypassing the Control Plane. Engine limits set by the tenant administrator do not apply.
- The "**Chat**" pill at the top of the screen reports that server too: its state (**Connected** / **Not reachable** / **Checking**) and the model it found ([Icons, badges and menus](../../ref/console-ui.md#engine-pills)).

Clear the field to go back to the deployment's engine.

## Behavior

"**Behavior**" on the **llama.cpp** card in **⚙Settings → Agents** picks the default model, the models to exclude and so on ([the common agent settings](choose.md#choose-the-behavior)). It has no RTK setting.

## Before your first session

Before your first session, read [lcpp: what hardware measurement found](../../ref/agents.md#lcpp-what-hardware-measurement-found). In short:

- If the engine instance is stopped, the first turn takes several minutes.
- Use the recommended minimum context window.
- Only a limited number of model families have been verified.

## Notes

- **It runs as Managed only.** It cannot start in Terminal (CLI).
- **Your agent instructions are added to the system prompt every turn.** Running sessions pick them up from the next turn ([Configure agent instructions](instructions.md)).
- **MCP server tools are not loaded until needed.** When their descriptions run past a few thousand characters, it finds and uses what it needs through three tools,
  `tool_search`, `tool_describe` and `tool_call`, instead of sending them all every turn. That keeps a small context window free.
- The history shows the names of the tools actually called. lcpp's own tools (read, edit, bash and so on) are always sent.
- Administrators can enforce on-demand discovery or preloading of all tools across the deployment.

## Troubleshooting

### The first turn does not come back

The engine instance is starting. Check its state on the "**Chat**" pill at the top of the screen. It can take a few minutes.

### "Check failed" appears

Check the URL, the port and the API key. The server must be reachable from the workspace.

## Related

- [Choose an agent](choose.md)
- [Agents reference](../../ref/agents.md)
