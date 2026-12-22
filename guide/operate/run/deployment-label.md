---
audience: "Deployment administrators running several deployments (production, staging, a laptop)"
source_of_truth: "The Console's \"Admin\" → \"Appearance\", `control-plane/brand.go`"
---

# Set deployment colors and labels

English | [日本語](deployment-label.ja.md)

Set an icon color and an application label to distinguish deployments such as production and staging. These settings affect appearance only. Access permissions and data are unaffected.

## Set the color and label in the Console

Open "**Admin**" from the account menu and pick "**Appearance**" under "**Deployment**". Only deployment administrators (super_admin) can open it.

![Admin's "Appearance". Violet is picked among eight swatches, the label reads staging, and below them are a preview of the title prefixed with staging and the "Save" and "Follow the environment" buttons](../../assets/operate-brand-en-light.webp)

| Field | Effect |
|---|---|
| **Colour** | The color of the favicon, the PWA (home screen) icon and the Android task switcher. Choose from `teal` (the shipped default), `blue`, `violet`, `magenta`, `red`, `orange`, `green` and `slate`. |
| **Label** | A short name put in front of the app name as `[staging] Agent Fleet`, up to 16 characters. It shows in the browser tab, the installed PWA's name, the sign-in screen and the Console's top bar (as a chip in the same color). |

- The label appears before the app name so it remains visible when tab bars or phone launchers truncate the end, as in `[staging] Agent Fle…`.
- The label also names the deployment in the prompt and login banner of [workspace shells](../../user/sessions/terminals.md#tell-which-workspace-you-are-on), from each workspace's next start. A label with letters or digits outside ASCII is not used there; the Console's host name is.
- Saved settings apply from the next request without restarting the Control Plane. The open tab updates immediately.
- Console settings take precedence over the environment. Select "**Follow the environment**" to resume using environment variables.
- "Follow the environment" only appears when this screen has a saved value.

## Set defaults with environment variables

Environment variables set the defaults for a new deployment. The Control Plane uses them when no value is saved in the Console or after you select "Follow the environment".

```
AF_BRAND_COLOR=violet
AF_BRAND_LABEL=staging
```

| Type | Where to set it |
|---|---|
| Docker Compose | `.env` |
| ECS | The stack parameters `BrandColor` / `BrandLabel` |
| The native runtime, `run-dev.sh` | Environment variables |

Restart the Control Plane to apply them. The Control Plane recolors the bundled images as it serves them, so there is no per-environment image to build.
If the color name is unsupported, the Control Plane logs it and starts with `teal`.

## Troubleshooting

A PWA that is already installed keeps the color, icon and name it was installed with.
On Android these are baked into the app, so the browser tab shows the new color while the app's status bar keeps the old one.

Chrome updates the PWA in the background. This can take several days. Reinstall the PWA to apply the change immediately.

1. Long-press the icon and uninstall.
2. Install it again from the browser.

## Related

- [Roles](../../ref/roles.md): what a deployment administrator can do
