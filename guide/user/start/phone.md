---
audience: "users checking progress or replying from a phone"
source_of_truth: "the Console opened at phone width"
---

# Use it on a phone

English | [日本語](phone.ja.md)

You can open the Console in a mobile browser to check session progress, answer prompts, and send short replies. For complex editing, use a desktop browser.

![The Console at phone width. ≡ and the top bar at the top, below them the workspace action bar with ⋯, and a session's conversation with a question card filling the screen](../../assets/start-phone-en-light.webp)

## Open the left pane

- Press **≡** at the top left to open the left pane. Selecting an item closes it automatically and the session fills the screen.
- Swipe right from the left edge of the screen to open it; swipe left while open to close it.
- The browser's back gesture opens it again.

## Step through the sessions

Swipe right to switch to the next running session down in the left-pane list, or swipe left to move one entry up.

- An indicator briefly shows your position (for example, "2/3 session name"). Swiping past either end wraps around.
- `shell` and SSM sessions are skipped. When a working set is selected, swiping cycles only through that set.
- A right swipe starting at the left edge opens the left pane instead; start away from the edge to switch sessions.
- Swiping over horizontally scrollable areas (input boxes, the browser pane, or code blocks) does not switch sessions.

### On a tablet

The same swipes work on a tablet.

- Swipe right or left in the main area to switch sessions. With several panes open, the pane you swipe on changes, and sessions already open in another pane are skipped.
- To close the left pane with a swipe, start the left swipe on the left pane itself, or on the dimmed area when the pane floats over the main area.
- Slide a finger up or down the activity bar to switch views while the left pane is open.
- To turn these swipes on or off for a device, use [Switch by swiping](../settings/display.md#switch-by-swiping).

## Operate the terminal

In a Terminal (CLI) session or a shell, an auxiliary key row sits below the terminal.

| Key | Sends |
|---|---|
| `Esc` `Tab` | Esc, Tab |
| `←` `↑` `↓` `→` | Arrow keys |
| `^C` | Ctrl+C (interrupts the running command) |
| `⏎` | Enter |

- Keys are sent without opening the soft keyboard.
- Swipe vertically with one finger on the terminal to scroll through past output. In full-screen apps such as `vim`, this scrolls inside the app.

## Install it and get push notifications

Adding the Console to your home screen lets you launch it like an app and receive push notifications when a session is waiting for a reply while the Console is closed.

1. Open the Console in your phone's browser and sign in.
2. **iPhone / iPad**: In Safari, press the Share button and choose **Add to Home Screen**, then reopen the Console from the new icon. Push notifications work on iOS 16.4 or later only when opened from that icon.
3. **Android**: In Chrome, open the menu and choose **Install app** (or **Add to Home screen**).
4. In the Console, open **⚙ Settings → Notifications** and turn on **"Push notifications on this device"**. Allow notifications when prompted.

For detailed settings, supported notification types, and removing a device, see [Get notified](../settings/notifications.md#get-push-notifications-on-your-phone). This option is hidden on deployments where Web Push is not enabled by the administrator.

## Action bar and notifications

- On narrow screens, **"Split down"** and **"Close all"** move from the workspace action bar into its **⋯** menu.
- **Home**, **Sessions overview**, and **Images** appear on the activity bar that slides out with the left pane.
- Slide a finger up or down the activity bar to switch views. The selection follows the finger (down selects the next icon) and keeps moving until you lift it. When the icons do not all fit on screen, the bar scrolls instead.
- Notifications appear directly below the top bar without covering the input box. Tap outside to dismiss them; notifications with action buttons such as **"Update"** close only with **×**.
- **At a glance** on Home starts collapsed by default.

## Related

- [Find your way around the screen](console-tour.md)
- [Get notified](../settings/notifications.md): push notifications to a phone
- [Reply to a session](../sessions/reply.md)
- [Use the terminal](../files/terminal.md): copy and paste in the terminal
