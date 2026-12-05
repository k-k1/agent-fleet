---
audience: "users who want to share Git repositories internally without an external Git service"
source_of_truth: "the Console's Settings > \"Internal repos\""
---

# Use the built-in Git

English | [日本語](internal-git.ja.md)

Host Git repositories inside your tenant without using GitHub or Bitbucket. No external account is required, and tenant members can clone and push between themselves. This works well for prototypes and internal-only code.

Authentication is handled automatically without a separate connection step, and agents run `git push` and `git fetch` without prompting for a token. Because the Control Plane serves this tab directly, you can manage internal repositories even while your workspace is stopped.

## Create a repository

1. Open **⚙ Settings → Internal repos**.
2. Enter a name in **Repository name (e.g. my-repo)** and click **Create**.

![The Internal Git card on "Internal repos". Under the name field and "Create" are prototype-ui and shared-scripts; prototype-ui has "Browse", "Rename" and "Delete", shared-scripts only "Browse"](../../assets/code-internal-repos-en-light.webp)

- Names must start with an alphanumeric character, use only letters, digits, `.`, `_`, and `-`, and be at most 64 characters long.
- Each entry displays the repository name and its clone URL.

## Clone a repository

Click an entry's clone URL to copy it, then clone using either method:

- Under **Repositories → Add** in the Sessions view, choose **Pick from connections** and select it on the **Internal** tab.
- Paste the copied URL into **Enter URL**.

In both cases, follow the steps in [Clone a repository](clone.md).

## Browse files

Click **Browse** to inspect files across branches without cloning.

- Oversized files, binary files, and Git LFS files are not displayed under **Browse**; clone the repository to view them.

## Rename or delete

Use **Rename** on an entry to change its name, or **Delete** to remove it.

- Only the creator or a tenant administrator can rename or delete a repository. Other members do not see these buttons.
- Deletion cannot be undone.
- Renaming updates the clone URL. Existing local working directories keep the old URL; update them with `git remote set-url origin <new URL>`.

## Troubleshooting

### A push is refused

Every push undergoes Git object validation (`receive.fsckObjects`).

| Defect detected | Outcome |
|---|---|
| Cosmetic issues common in imported history (malformed timezones or dates, missing space before email addresses, irregular file modes, etc.) | Produces a warning only; the push succeeds. |
| Unsafe names or paths (`.gitmodules` names containing `../`, paths resembling command flags, tree entries named like `.git`) | Rejected. |
| Any other defect reported by Git | Rejected, even for mirrored history. |

If a push is rejected, share the Git message ID (such as `hasDotgit`) with your administrator.

### Clone dialog displays "Internal repositories are unavailable (disabled in this environment)."

Built-in Git is disabled on this deployment. Check with your administrator.

## Related

- [Clone a repository](clone.md)
- [Connect a Git service](connect-git.md): using GitHub or Bitbucket
