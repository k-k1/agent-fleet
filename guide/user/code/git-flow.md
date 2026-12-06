---
audience: "users working from issues in a repository that uses git-flow"
source_of_truth: "\"Initialize Git Flow\" in a repository entry's right-click menu"
---

# Initialize Git Flow

English | [日本語](git-flow.ja.md)

Write git-flow configuration into a clone so that branches created from issues start from the development branch with git-flow prefixes. The Console writes the same configuration as `git flow init`.

Because git-flow stores its settings in `.git/config`, they are not copied during `git clone`. Even for repositories using git-flow, a fresh Agent Fleet clone normally has no git-flow settings.

## Initialize

1. In **Repositories** in the Sessions view, right-click the repository entry.
2. Select **Initialize Git Flow**.
3. Review the fields and click **Initialize**.

!["Initialize Git Flow — platform-infra". Production branch main and development branch develop, with the "Only on origin. …" note under it, the feature, release and hotfix prefixes, and empty bugfix and version tag prefixes](../../assets/code-gitflow-en-light.webp)

| Field | Value |
|---|---|
| Production branch, Development branch | Branch names such as `main` and `develop`. |
| Feature prefix, Release prefix, Hotfix prefix | Branch prefixes such as `feature/`. |
| Version tag prefix | Optional tag prefix. |
| Bugfix prefix | Optional. Leave empty to keep any existing setting unchanged. |

- Default field values are derived from existing config, the repository's Bitbucket branching model (if defined), and whether `develop`, `main`, or `master` exists.
- The dialog writes `gitflow.branch.*` and `gitflow.prefix.*`. `support/` is added only when unset.
- Nothing is committed or checked out.
- This menu item appears only on the base working directory entry, not on worktree entries.

## Notes

- All worktrees and sessions for the repository read these settings simultaneously.
- Existing settings that will change are listed before saving, and the button label changes to **Overwrite**.
- Committed `.agent-fleet/branches` or `.gitflow` files take precedence over `.git/config` where fields overlap, as noted in the dialog.
- If the clone contains git-flow-next configuration (`gitflow.version`), that configuration takes precedence.

### When a branch exists only on origin

The `git flow` CLI and Fork require local production and development branches. Saving creates local branches tracking `origin` (equivalent to `git branch --track develop origin/develop`).

- An `Only on origin. …` note appears beneath the field, and the confirmation message lists the created branches.
- Neither branch is checked out.
- Existing local branches are never moved, even if they differ from `origin`.

## Prompted when starting from an issue

When starting work from an issue in a repository whose `origin` has `develop` and no git-flow settings, the launch dialog recommends **Initialize Git Flow…**. It never initializes automatically.

## Troubleshooting

### "… exists neither locally nor on origin. …"

The production or development branch is missing locally and on the remote. Push or fetch the branch first.

### "The settings changed while this dialog was open. …"

Another user or session updated the configuration. The dialog has reloaded the current values; verify them and save again.

### "… was created but could not be set to track origin …"

Saving again will not resolve this. Run the `git branch --set-upstream-to=…` command shown in the dialog inside the repository.

### "Writing stopped part-way …"

Save again to rewrite all settings cleanly.

## Related

- [Launch a session from a repository](launch-from-repo.md)
- [Connect an issue tracker](../integrations/issue-tracker.md): start work from issues
