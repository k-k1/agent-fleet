---
audience: "anyone who found a bug in Agent Fleet itself or wants to ask for a feature"
source_of_truth: "the issues of Agent Fleet's GitHub repository"
---

# Report a bug or request a feature

English | [日本語](report.ja.md)

Report bugs in Agent Fleet itself or request new features by opening a GitHub issue.

## Choose where to report

| Issue | Where to report |
|---|---|
| Logins, connections, permissions, machine size, or tenant settings | Your team administrator or IT staff |
| Unexpected behavior in Agent Fleet itself (unrelated to team settings) | A GitHub issue |
| Feature requests | A GitHub issue |

If the symptom pages (listed under Related in [Frequently asked questions](faq.md)) do not resolve the problem, include the observed symptoms and any error messages when reporting.

## File an issue

1. Open <https://github.com/k-k1/agent-fleet/issues>.
2. Describe what happened, what you expected, and the exact messages displayed.
3. Submit the issue.

From within a session, you can also ask the agent to "file this bug as an issue".

## Information to remove before posting

**The repository is public.** Before pasting logs, screenshots, or error text, always redact sensitive organizational data. If you ask an agent to file the issue, you can instruct it to strip secrets from logs and error messages first.

- Secrets (tokens, passwords, and keys such as API keys or private keys)
- Internal hostnames and URLs
- Tenant and customer names

Describe your environment generically instead of using real identifiers (for example, "a deployment running on AWS ECS").

## Related

- [Frequently asked questions](faq.md)
