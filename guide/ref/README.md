---
audience: "everyone — this is the one shelf all four readers share"
source_of_truth: "this shelf, for capability facts (the axes are checked against the code)"
---

# Reference — what Agent Fleet can do

English | [日本語](README.ja.md)

Every other shelf links here instead of restating what the product supports, so each
fact has one copy, readable from four directions.

| Table | Ask it |
|---|---|
| [features.md](features.md) | What can it do at all, and who can do it? |
| [agents.md](agents.md) | Can *this agent* do it? |
| [repos.md](repos.md) | Can it do it against *this repository provider*? |
| [deploy-targets.md](deploy-targets.md) | Is it there on *this deployment target*? |
| [deploy-decisions.md](deploy-decisions.md) | What must be decided before standing up a deployment, and where does *this target* set it? |
| [roles.md](roles.md) | May *this role* do it? |
| [settings.md](settings.md) | Where is it configured, and what is the variable? |
| [limits.md](limits.md) | What is the default, and what is the ceiling? |
| [cli/](cli/README.md) | What does this `af-` command do, and what are its options? |
| [workspace-image.md](workspace-image.md) | Which tools does a workspace have, at which version, and under which licence? |
| [mcp/](mcp/README.md) | Which MCP tool does what, and is it offered to a session, an assistant or an outside client? |
| [aws-profiles.md](aws-profiles.md) | What are the detailed rules for importing AWS profiles, shared sign-ins and roles? |
| [aws-ssm.md](aws-ssm.md) | How is an SSM host's region chosen, and what are the rules for searching AWS and importing ~/.ssh/config? |
| [bedrock-route.md](bedrock-route.md) | How do I run claude or opencode on Amazon Bedrock with an AWS profile, and why was a call refused? |
| [glossary.md](glossary.md) | What is this word, on screen and in the code? |
| [browser-pane.md](browser-pane.md) | How do I show a running web app to a person? |
| [console-ui.md](console-ui.md) | What does this mark or menu item on the screen mean? |
| [Release history](../../deploy/release/notes/SUMMARY.md) | When did it ship? Which release fixed it? |

## How to read these tables

**When another page's prose and one of these tables disagree, the table wins.**

- **They do not invent numbers.** A limit nobody measures is written as "read the
  screen", never as a plausible-looking default ([limits.md](limits.md)).
- **A dash is not always "impossible".** In [features.md](features.md) a dash in the
  Details column means no page describes the steps yet, not that the feature is
  missing.
