---
audience: "anyone running several sessions at once"
source_of_truth: "The Console's fleet graph pane"
---

# See how sessions relate over time

English | [日本語](graph.ja.md)

Use the fleet graph to see when sessions ran, waited, or stopped, and to trace their relationships and events. The sessions overview shows current state. The graph adds a timeline, with one lane per session and the current time at the right edge of the default view.

## Open the fleet graph

Use any of the following options:

- Select **Graph** in the sessions overview header. Select **List** in the graph header to return to the overview in the same pane.
- Press the leader keys `g f`.
- Select **Open the fleet graph** in the command palette.

Ctrl (⌘)-click or middle-click **Graph** or **List** to open it in a separate pane.

![The fleet graph with session names and states on the left, timeline lanes on the right, and arrows linking sessions](../../assets/fleet-graph-en-light.webp)

## Navigate the timeline

The default view covers the last 24 hours. The time scale stays at the top while scrolling.

| Action | Controls |
|---|---|
| Pan to an earlier or later time | Header arrows, horizontal scroll, or drag |
| Change the time range | Header zoom buttons or a two-finger pinch on mobile |
| Return to the last 24 hours | Reset button in the header |
| Move between lanes | Vertical scroll |

## Session lanes

The left column displays each session's agent icon, name, and state chip. Select the name to open the session beside the graph. Clicking the lane itself is safe while dragging because it does not open the session.

| Lane appearance | State |
|---|---|
| Solid line with a colored activity band that pulses at the right edge | Running, including Working, Waiting on you, and Idle |
| Dotted line from × to the right edge | Stopped and resumable |
| Line ending in × | Archived or deleted |
| Multiple intervals in one lane | Stopped and resumed |

Lanes missing from the list display **Stopped — resumable**, **Archived — restorable**, or **Gone**. The × tooltip identifies when the system detected the stop. This time can be later than the actual stop time.

## Session relationships and events

A child session, fork, or handoff appears directly below its parent. A line connects the parent lane to the point at which the new session started. Select **Collapse child sessions** on the parent to hide its descendants. The **+N** badge counts hidden sessions.

If the parent is outside the visible range or no longer exists, the lane displays "Parent lane … isn't drawn in this figure".

| Arrow | Event |
|---|---|
| Spawned, forked, handoff | Session creation |
| Instruction, report | An instruction or its report |
| Session-to-session message | A [message between sessions](messages.md) with its type, such as request or question |
| Short arrow with a dot at the tip | An external event, identified by color and label: conversation, user, scheduled execution, Discord bridge, Slack bridge, or auto-resume |

Select an arrow to open its conversation or lane.

## Historical data

- Use **Archived** in the header to show or hide archived lanes. The graph shows them by default.
- Stopped sessions are always visible.
- The graph marks three retention boundaries: the end of detailed activity bands and arrows, the end of parent-child history, and the end of approximate start and end positions.
- The timeline and controls remain available in ranges with no recorded data, so you can navigate back.

## Related

- [View sessions as cards](overview.md)
- [Start child sessions from a session](child-sessions.md)
- [Hand off to another session or agent](../sessions/handoff.md)
