---
audience: "anyone who wants to change the Console's language or look, or their sign-in methods"
source_of_truth: "the Console's Settings > \"Display\" and \"Account\" screens"
---

# Change the display and your account

English | [日本語](display.ja.md)

Configure the Console's language, time zone, theme, and fonts. If your organization provides multiple sign-in methods, you can also link an additional method to your account.

## Change the display

Open **⚙ Settings → "Display"**. Changes take effect immediately.

![The "Display" tab of Settings, with the language, region format and time zone, the main area layout and the color theme](../../assets/settings-display-en-light.webp)

| Category | Settings |
|---|---|
| Language and region | "**Language**", "**Region format**" (date and number formatting), "**Time zone**" |
| Main area layout | "**Split panes**" or "**Tabbed grid**" |
| Swiping | "**Switch by swiping**" (Automatic, On, Off) |
| Color theme | Application "**Theme**", "**Text contrast**" (Standard, Strong, Strongest), "**Session theme**", "**Shared session theme**", and background colors for the top bar, left pane, and other areas |
| Japanese font | Japanese font used to render symbols such as ①②③ and ㈱ |
| Terminal | Font and size, "**Ctrl+C / Ctrl+V copy and paste**" |
| File viewer | Font, size, tab width, line numbers, wrap, minimap |
| Markdown | "**Wrap code blocks**" |
| Session chat and reader view | Font and size for each view |
| Progress indicator | "**Cat spinner**" (shows a pixel-art cat instead of the spinner while an agent or the assistant works; on by default) |
| File icons | "**Icon set**" |

- Theme and background colors for the assistant are under **⚙ Settings → "Assistant"** rather than this tab.
- "**Separate appearance per tenant**" appears only when you belong to two or more tenants. It is off by default.
- Layout and theme can also be switched from "**Appearance**" in the top bar.

### Language, region format, and time zone

- "**Region format**" follows the selected display language when set to the default, "**Follow display language**".
- "**Time zone**" follows your current browser when set to the default, "**Follow browser**", updating automatically as you travel. Select a specific zone to pin it.
- The time zone applies to timestamps in the Console (including the session mirror) and in files written by agents (such as Markdown exports). Changes apply immediately without restarting the workspace.
- Under "**Follow browser**", agent-generated text (such as usage-limit reset notices) uses the time zone of the browser that last opened the Console.

The clock of the shell and agents (`TZ`) is configured separately under [Choose your toolchains](../workspace/toolchains.md).

### Switch by swiping

- Swipe up or down the activity bar to switch views, and left or right in the main area to switch sessions.
- "**Automatic**" (the default) turns this on at phone width and on touch devices. If a device is detected wrongly, choose "**On**" or "**Off**" on that device.
- When off, tapping, **≡**, and swiping the left pane open or closed still work.

### Copy and paste in the terminal

- When "**Ctrl+C / Ctrl+V copy and paste**" is on, Ctrl+C copies if text is selected and interrupts the running program otherwise. When off, both keys are sent directly to the program.
- Ctrl+Shift+C and Ctrl+Shift+V always copy and paste regardless of this setting.
- Enter copies selected text regardless of this setting. Selecting with the mouse alone does not copy. See [Use the terminal](../files/terminal.md#copy-and-paste).

## Where it is saved

Settings are stored in two locations depending on the option.

| Storage location | Settings |
|---|---|
| This browser only | Theme, text contrast, session and shared session themes, background colors, main area layout, switch by swiping, and per-tenant appearance setting |
| Server (shared across browsers and devices) | Language, region format, time zone, fonts and sizes, and all other settings |

- Keeping themes per browser lets you use different themes on different devices (for example, office and home monitors).
- The main area layout stores split-pane and tabbed-grid arrangements independently, so switching between them preserves both layouts.

## Add a sign-in method

**⚙ Settings → "Account"** lists the sign-in methods linked to your account (such as Google, Microsoft, or GitHub). Whichever method you use to sign in, you access the same workspace, home directory, and secrets.

1. Under "**Add a sign-in method**", select the button for the method you want to link.
2. Complete sign-in on that provider's screen.
3. Return to the Console; the new method appears in the list.

A sign-in method can be linked only if all of the following conditions are met:

- It asserts the **same email address** as your current account (accounts with different email addresses cannot be merged).
- Your account satisfies that method's access rules (such as GitHub organization membership or allowed email domains).
- It is not already linked to **another user's account**.

This section is available only on deployments that sign in through an IdP. On other deployments, the tab indicates that linking is unavailable.

## Remove a sign-in method

Select "**Remove**" next to a method you no longer use. Your workspace, home directory, and secrets remain intact, and you can link the same method again later.

The following two methods cannot be removed. Hover over the button to view the reason.

| Method that cannot be removed | Reason |
|---|---|
| Method marked "**in use now**" | Sign in with another linked method first, then remove this one. |
| Last remaining method | Removing it would leave no way to sign in and recover access on your own. |

## Troubleshooting

### "Your settings could not be saved to the server"

The change exists only in this browser, and agents continue using the previous settings. Select "**Retry**" at the top of the settings dialog.

### "This email address is already used by another sign-in method on this deployment"

If the sign-in page displays this message, sign in with your usual method first, then link the new method under **⚙ Settings → "Account"**.

### "The address that sign-in method asserted is not the one on your account"

The method you attempted to link returned a different email address. Only a method asserting the same email address can be added.

### "That sign-in method doesn't allow this account"

Your account does not meet that method's access requirements. Contact your administrator regarding organization membership or allowed domains.

## Related

- [Choose your toolchains](../workspace/toolchains.md): time zone for the shell and agents
- [Get notified](notifications.md)
- [Use read-aloud](read-aloud.md)
- [Icons, badges and menus](../../ref/console-ui.md)
