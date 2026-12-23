---
audience: "anyone who wants to check what agents cost and how much they used"
source_of_truth: "the usage chips on the Console's workspace toolbar, and Settings > Agent usage"
---

# Check prices and usage

English | [日本語](usage.ja.md)

Use the Console to view model list prices, remaining plan quota, conversation context usage and token usage by source. Enable RTK to reduce token usage from command output.

## Usage metrics

| Metric | Location |
|---|---|
| Model list price | The model lists of the launch dialog and the settings |
| Remaining plan quota | The usage chips on the workspace toolbar |
| Conversation context usage | The "Context" gauge in the session view |
| Token usage breakdown | ⚙Settings → Agent usage |
| RTK token savings | "rtk savings" in ⚙Settings → Agent usage |

## Model list prices

Model lists show each model's **API list price** (input / output per million tokens) and its context length.
Under the selected model, the cache-read rate and the release date appear too.

- The list prices come from models.dev and apply to metered API usage.
- For Claude, Codex and Antigravity subscriptions, these prices do not reflect subscription charges. For OpenCode, the prices reflect OpenCode's rates.
- Models codex has announced it will retire, and models models.dev marks deprecated, carry "**Retiring**".
- They are not shown for cursor, muse and lcpp models, or for claude tier names (Opus and so on). A full claude ID you registered does show them.

## Remaining quota

Agents that report account quota have a **usage chip** on the workspace toolbar. For supported agents, see the "Usage / remaining-quota chip" row in the [Agents reference](../../ref/agents.md).

- By default, the toolbar keeps the two most recently used agents visible. Open "**+N**" on the right to see the remaining usage chips.
- Folded chips continue to update, so opening "+N" does not trigger another fetch.
- An agent near its quota limit (for example, 95% or more) or with a pending Full reset can appear even if it was not used recently.
- On a phone they stack inside "⋯" and do not fold.

Choose how a chip is shown under "**On the WS bar**" in its dropdown.

| Option | Display behavior |
|---|---|
| Always show | Shows the chip on the toolbar, including when the agent has not been used recently. |
| Auto (default) | Shows the chip on the toolbar only while the agent is among the most recently used. |
| Always fold | Keeps the chip inside "+N", including when the agent approaches the quota limit. |

To keep a third chip on the bar all the time, choose "**Always show**".

## Context usage

Agents with a context gauge show a "**Context**" gauge (`ctx` when narrow) at the top of the session view.

- Hover it for the tokens in use and the limit. Agents that report a breakdown also show cache reuse, new cache, and uncached tokens.
- Near the limit it warns "**May be auto-compacted soon**".
- The chat view also shows how token use moved turn by turn.

Check the gauge if an agent appears to lose earlier context during a long task. See the "Context usage gauge" row in the [Agents reference](../../ref/agents.md) for supported agents.

In a Workspace with the Pi preview enabled, the gauge shows a single context token total against the model’s window. While Pi is running, it uses the latest reading from Pi. For a stopped session in a running Workspace, it uses the last valid reading from saved history. The gauge is hidden when a reading is unavailable, for example just after compaction.

## Token usage breakdown

**⚙Settings → Agent usage** reports token use for sessions and background features, including title suggestions, summarized handoffs and reply suggestions. Both use the same metrics.

![Agent usage: the period, split and metric choices, the totals such as tokens spent, a time series by feature, and breakdowns by feature, agent and model](../../assets/agents-usage-en-light.webp)

| Item | Choices |
|---|---|
| Period | 24 hours, 7 days, 30 days |
| Split by | Feature, Agent, Model, Session origin, Trigger |
| Metric | Tokens spent, Calls, Cache read, API-equivalent cost (est.) |

- Click a series in the chart to filter to it. There is also a "**Feature × model**" table.
- "**What is measurable**" lists calls that report no tokens as counted only. That does not mean they used nothing.

### API-equivalent cost

The **API-equivalent cost (est.)**, marked with `≈`, estimates the cost of metered API usage by applying each model's published rate to the recorded tokens. Subscription billing is separate.

- Cache writes are priced at 1.25 times the rate, cache reads at 0.1 times.
- Rates for Anthropic models come from a built-in table, the rest from the models.dev catalog. The Agent fetches the catalog daily and falls back to OpenCode's local copy if the fetch fails. Use through opencode is priced at opencode's rates.
- Hover an amount to see which rate was used and where it came from. For claude's auxiliary calls and opencode sessions, the amount the agent reported appears too (it is not added to the estimate).
- Models missing from the catalog are not estimated. It says "N% of the consumption (… tokens) runs on models with no price on file", and that share is left out of the estimate.
- The catalog's date shows too. A newer catalog changes past estimates as well.

### Cursor token tracking

Terminal (CLI) cursor sessions record their tokens per turn and show "**Tokens: partial**".

- The figures are cursor's own report.
- A turn on Auto is recorded under the model name `default`.
- Managed cursor sessions are not counted.

### Grok Build token tracking

Managed and Terminal (CLI) sessions record tokens for turns that report usage. In **Agent usage**, select **Agent** under **Split by** and filter to `grok`. Coverage is partial, and Terminal (CLI) records tokens for normal turn completions.

See [Connect Grok Build](grok.md) for the connection and launch steps.

## Save tokens with RTK

Many agent cards have an "**RTK (token savings)**" on / off. It rewrites the commands an agent runs
so that their output uses fewer tokens.

How it works differs by agent.

- With command rewriting, RTK applies to every command.
- With an instruction in `AGENTS.md`, the agent decides whether to use rtk for each command (best effort).

For the behavior of each agent, see the "RTK (token savings)" row of the [Agents reference](../../ref/agents.md) and its footnote.

- A workspace image without RTK displays "**This workspace has no rtk.**"
- See the savings under "**rtk savings**" in ⚙Settings → Agent usage: the total, the average saving rate and the number of commands, by day, week or month.

## Related

- [Choose an agent](choose.md)
- [See running time and cloud cost](../workspace/cost.md): what the workspace itself costs
