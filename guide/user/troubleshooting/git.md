---
audience: "anyone whose clone, push or submodule fetch does not work"
source_of_truth: "the Console's Settings > Connections and the clone screen"
---

# Fix a failed clone or Git authentication

English | [日本語](git.ja.md)

Diagnose and resolve failures when cloning a repository, authenticating to a private repository, or fetching submodules.

## Cloning fails

- **Verify the Git connection.** Accessing a private repository requires connecting its service (GitHub, Bitbucket, GitLab, Gitea or Forgejo) first. Under **⚙ Settings → Connections**, a service that is not connected is under **"Add a connection"** instead of in the list ([Connect a Git service](../code/connect-git.md)).
- **Check the repository URL and branch name for typos.**
- Even if submodule fetching fails, the parent clone still succeeds. See the submodule section below for recovery.

## A private repository gives an authentication error

Under **⚙ Settings → Connections**, confirm that the service shows **"Connected"**.

- If it is not connected, connect using OAuth or a token. Once connected, cloning and pushing work without entering a token manually.
- If it is connected and still fails, read the message on the service card. Fixes for **"GitHub could not renew this connection: …"** or rejected Bitbucket tokens are in [Connect a Git service](../code/connect-git.md#troubleshooting).

## A session says the submodules are missing or broken

Large submodules may still be downloading when the session starts. Fetching continues in the background, and a notification arrives upon completion.

- A partially fetched submodule is automatically repaired the next time a session starts in that working directory.
- To repair it immediately, open a terminal in that working directory and run `git submodule update --init --recursive`.

See [Clone a repository](../code/clone.md#troubleshooting) for details.

## Related

- [Connect a Git service](../code/connect-git.md)
- [Clone a repository](../code/clone.md)
- [Use the built-in Git](../code/internal-git.md)
