---
audience: "anyone who wants one session to split work across other sessions"
source_of_truth: "The Console's Settings > Sessions, and the af tool create_session"
---

# Start child sessions from a session

English | [日本語](child-sessions.ja.md)

With the setting on, a running session can start another session, hand it a task, and look after it.
The one it starts is a **child session**. Use it for long side jobs, work in another repository, or work you want a different kind of agent to do.

## How it works

| What you do | What the agent does |
|---|---|
| Turn on "Starting sessions from sessions" in Settings | From the next session started, it can start children |
| Ask "have a codex session write the tests in parallel" (or let it decide) | It starts a child and tells you so and why. The child runs in a new worktree |
| Answer the child's questions and permissions | The child sends its parent one message with the result when it is done |
| Delete or archive children you no longer need | Before its last turn, the parent tells you which children it leaves behind and their state |

For a one-line note between sessions, see [Let sessions message each other](messages.md). This page is for handing over a whole task.

## Turn it on

1. Open **⚙ Settings → Sessions**
2. Turn on **Starting sessions from sessions**
3. Under it, pick **Children per session**: how many children one session can have at a time

![Settings > Sessions: Messages between sessions, Starting sessions from sessions and Tell sessions about their PR's feedback on, Children per session at 3](../../assets/fleet-settings-en-light.webp)

- It is off by default. Once on, it applies **from the next session started**. Running sessions keep the old behaviour until they restart
- Children per session ranges from 1 to 10 and defaults to 3. It counts per parent, so two parents can each have that many
- For the child's closing message to reach the parent, turn on **Messages between sessions** as well

## Have it start a child

A session starts a child on its own when it judges the work splits. You can also ask.

> Have a codex session write the tests in parallel

> Have a session of another agent do this review, with effort set to high

| What can be chosen | Rule |
|---|---|
| Agent | Any kind except shell and ssm. A claude session can start a codex child |
| Model | Any model you have not hidden |
| Effort | The parent can choose. When it also names the model, it picks from that model's effort levels |
| Permission mode | The parent cannot choose. It follows the per-kind default in Settings > Agents |
| Working copy | A new worktree, or a new space when the parent runs in a space. A working copy another session is using cannot be given, except the parent's own or a copy of one of its children when it asks for that explicitly |

Which agents can start children is in the "Starts child sessions and messages other sessions" row of the [agents reference](../../ref/agents.md).

### When the parent runs in a space

A space is a folder with no git repository, so a worktree cannot be made from it. A parent that runs in a space and gives no working copy starts the child in a new space of its own, so two sessions still never share one folder.

- To start the child in a space that already exists, the parent names its folder (the `space` argument). A space that does not exist or is being deleted is refused, as in the Console
- A space where another session is running is refused, like any other working copy in use
- Asking for a worktree from a space is refused with a message that names the `space` argument
- In the **Spaces** section of the Sessions view, the child's new space is shown under the parent's space, joined by the family's colour line, the way a child's worktree hangs under its parent's working copy. When the parent's space is not listed (a search or a working set hides it, or it is gone), the child's space shows at the top level. Only the display is nested: the folders stay side by side under `~/spaces`, and renaming or deleting the parent's space leaves the child's alone

### Share the parent's working copy with the child

Only when the parent asks for it explicitly can a child start in the parent's own working copy.

- Parent and child share one checkout, index and branch
- The child is told not to switch branches, not to stash, and to commit by path
- This works only while the parent is running and the working copy's path has no symlink in it. Otherwise it is refused

### Start a child in another child's working copy

The parent can also ask for a child to start in the working copy of a child it started itself, for example a reviewer in the worktree of the child that implements. The reviewer then reads the implementer's work, commits not yet pushed included, without a second worktree.

- The child whose copy it is may be running or stopped, but not archived. It must have been started at the root of the repository, worktree or space, in a path with no symlink in it, and its worktree must still exist
- Other children of the parent started the same way in that copy may stay there too, and are all named to the new child
- If any other session is running in that working copy or a folder inside it, it is refused. That includes one of the parent's own children started through a symlink. It is also refused when Agent Fleet cannot read which sessions are running
- The new child is told which session it shares the copy with, and that a stopped one may be resumed there
- The child whose copy it is gets a notice from Agent Fleet naming the parent and the new child, and saying what not to do (no branch switch, no stash, no rewriting commits). It arrives when that child is idle; a stopped one gets it once it runs again and is not started for it
- The new child takes one of the parent's child slots

## Watch the children

- Children appear in the left pane, the sessions overview and the fleet graph like any other session
  - In the left pane, the child's worktree sits under the parent's working copy
  - In the sessions overview, the child's card sits right under the parent's and can be collapsed from it
  - In the fleet graph, the child's lane is drawn under the parent's, with the start and the report as arrows
- The child's first instruction carries a **Started by ‹parent›** badge, so it is not mixed up with what you typed
- A child remembers which session started it, through a fork or a recreate too

## What parent and child can do

| | Can | Cannot |
|---|---|---|
| Parent | List the children it started, read their recent output, stop them now, book a stop at the end of the current turn, resume a stopped child, rename it | Add instructions to a child, answer a child's questions, plans or permissions for you, delete or archive |
| Child | Do the task the parent handed over | Start its own children (grandchildren) |
| You | Everything, including deleting and archiving children | — |

- An instruction to a child **never stands in for your approval**. When a permission prompt or a decision only a person can make comes up, the child stops and waits for you
- Commands written in the instruction are just text. The child does not change settings or instruction files because of it
- A child waiting on a question or an approval is not stopped by the end-of-turn booking
- When you rename a child, your name stays. The parent can no longer change it
- To give a child more work, the parent sends it a message ([Let sessions message each other](messages.md))
- To a session it did not start, a parent can only send messages and read output

## What reaches the parent

- **One result message**: the child is asked to send its parent one message when it is done, and no progress reports. With "Messages between sessions" off it does not arrive, so the parent checks the child's state and output itself
- **Stalled-tree notice**: when a running parent and all its live children have been idle for 15 minutes, with no background work and no message still on its way, the parent gets one notice. It names the idle children, so the parent can check whether someone is stuck waiting on someone else. In the conversation it carries the **Stalled-tree notice** badge
- **Missing-tools notice** (a Codex child that runs Managed): if the child's Agent Fleet tools fail to start, the child cannot message its parent at all. The Agent then tries once to tell each of them: the parent right away, the child once its first turn has started. A session that is stopped, or waiting on a question or a booked stop, is not told. The parent reads the child's result from its output instead. In the conversation the notice carries the **Notice** badge

About the stalled-tree notice:

- Only children started by a session count. A session you started from a handoff proposal does not
- Waiting on a question, a plan, a permission or a usage-limit reset does not count as idle
- One notice per quiet spell. The next comes only after one of the children changes state
- Changing the 15 minutes, or turning the notice off, is a deployment setting

## Clear up

- **Children outlive their parent.** When the parent ends, its children keep running. The parent is told to list the children it leaves behind and their state before its last turn, so read that list
- A session that [auto-run](../chat/memo-auto-run.md) started is an ordinary parent. While its children work, its run stays open, and when the run ends they are stopped with it
- Only you can delete or archive a child. Once deleted or archived, it no longer counts towards Children per session
- The same goes for a child left stopped and archived automatically when its time is up ([Stop and resume a session](../sessions/stop-resume.md#leave-a-session-stopped)). Merely stopping it does not take it out of the count
- Each child is one agent: it uses the workspace's memory and spends that agent's usage from your share
- In Settings' **Agent usage**, a child's spend shows separately as **Started by a session**. It is not added to the parent's figures

## Related

- [Let sessions message each other](messages.md)
- [See how sessions relate over time](graph.md)
- [Hand work to the Fleet Operator](operator.md): have it start and direct sessions for you from chat
- [Agents reference](../../ref/agents.md)
