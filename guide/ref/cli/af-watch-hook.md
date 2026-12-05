---
audience: "anyone looking up af-watch-hook's options, output and exact behaviour"
source_of_truth: "af-watch-hook --help, from the workspace-agent in the workspace"
---

# af-watch-hook

English | [日本語](af-watch-hook.ja.md)

`af-watch-hook` registers a webhook on a private GitHub or Bitbucket Cloud repository to notify pull request watches immediately. See [Webhooks](../../user/fleet/pr-feedback.md#webhooks).

## Synopsis

```sh
af-watch-hook add github|bitbucket <owner/name>
af-watch-hook list
af-watch-hook rm <id>
af-watch-hook --help
```

## Commands

| Command | Behavior |
|---|---|
| `add` | Creates a hook at the Control Plane, then installs it at the repository using the member’s connection. If the repository refuses the installation, the command deletes the Control Plane hook. |
| `list` | Lists the member’s hooks with their ID, source, repository and creation time. |
| `rm` | Deletes the webhook at the repository, then retires the Control Plane hook. |

## Webhook configuration

| Setting | GitHub | Bitbucket Cloud |
|---|---|---|
| Content | JSON | JSON |
| Signature | `X-Hub-Signature-256` (HMAC-SHA256 with the hook secret) | `X-Hub-Signature` (HMAC-SHA256 with the hook secret) |
| Events | `pull_request`, `pull_request_review`, `pull_request_review_comment`, `pull_request_review_thread`, `issue_comment`, `check_run`, `check_suite`, `workflow_run` | `pullrequest:*` (created, updated, approved, fulfilled, rejected, comments, change requests) |
| Connection | GitHub connection | Bitbucket connection (OAuth or API token) |

## Behavior

- The Control Plane returns the secret once. The command passes it only to the repository’s webhook settings and never displays it.
- Repository administrator permissions are required. On Bitbucket Cloud, the token needs `read:webhook:bitbucket` and `write:webhook:bitbucket` for `add`, and `delete:webhook:bitbucket` for `rm`.
- If the token lacks the required scopes, `add` exits with status 1, lists the required scopes and leaves no Control Plane hook.
- Running `add` again for the same repository prints the existing hook ID without changing the hook.
- `rm` always retires the Control Plane hook, including when deletion at the repository fails because of a missing token or insufficient permissions. In that case, the warning provides the URL for manual deletion. Verification rejects any notifications from the remaining webhook until it is removed.
- Each member can register up to 20 hooks.

## Exit status

| Code | Meaning |
|---|---|
| 0 | Success, including an existing registration |
| 1 | Failure with an explanatory message |
| 2 | Usage error |
