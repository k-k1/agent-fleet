# 0061. External work items are "fetched by the Agent, with the CP holding only non-confidential metadata" — no CLI and no MCP for the listing

English | [日本語](0061-work-item-inbox.ja.md)

- Status: **adopted; P0–P2 implemented** (2026-08-26. Within P2, automatic working-set creation is **not adopted** = decision 11, and PR creation is **withdrawn** = decision 6.1).
  **2026-08-27: decisions 14–16 added after looking at real data (41 Jira items)** — partly withdrawing decision 8's "a saved query is the only filter" ([docs/80](../log/80-work-item-inbox.md) §80.18).
  **2026-08-27: Bitbucket pull requests added, with decisions 17–19** ([docs/80](../log/80-work-item-inbox.md) §80.19). The design and the background are in [docs/80](../log/80-work-item-inbox.md).
  Status update (2026-09-25): the query composer, the sort UI and grouping that decision 14 left unbuilt are not planned (decision 14; docs/log/80 §80.18.5). The detail pane was superseded by decision 20's detail modal.
  **2026-09-28: decision 25 added** — say when a query's page left matches out, and search the tracker on a press only (#1095). It departs narrowly from decision 14's line.
  **2026-10-05: decision 26 added** — a reference that is not in the inbox is read live too, GitHub only (#1697). It departs narrowly from decision 20.1's "no single-item read for an issue".
  **2026-10-08: decision 27 added** — the same read for a Jira key and a Bitbucket number that are not in the inbox (#1661). Follow-ups: #1661.
  **2026-10-08: decision 28 added** — the Jira connection's project keys let a key link without a cached row of its project (#1899). Not checked against a real Jira site.
  **2026-11-29: decision 24 amended** — a pull request panel's live read is written into the rail's cached rows and pokes the watches on it (#5501).
  **2026-12-15: note added** — the report-back comment (decision 6) reaches GitLab and Gitea / Forgejo items (#6297).
  **2026-12-15: second note added** — so does the merge (#6297).
  **2026-12-15: third note added** — saved queries list these forges' issues and merge / pull requests in the inbox (#6297).
  Follow-ups: #6351.
- See also: [0031-mcp-registry.md](0031-mcp-registry.md) (MCP means "each CLI speaks it directly and af only distributes the definitions"; OAuth MCP is a non-goal) / [0036-working-sets.md](0036-working-sets.md) (the unit of "a piece of work") /
  [0055-idle-stop-and-carried-interactions.md](0055-idle-stop-and-carried-interactions.md) (do not keep it warm) / [0052-tenant-git-oauth.md](0052-tenant-git-oauth.md) (the CP passes secrets through and does not hold them) / [0059-repo-import-jobs.md](0059-repo-import-jobs.md) (the relationship between self-running work and the busy check)

## Context

af's launch route starts **from a repo** (pick a repository → launch), but a person's work starts
**from a ticket**. The request is to show Jira / GitHub Issues in the left pane and start a session
from there with the context attached.

Producing a listing is not itself difficult. What is difficult is that **where the secrets live and the
workspace's power state** collide head-on:

- The tokens (GitHub / Jira) exist **only in the container's `secrets.enc`**. Only the Agent can fetch
  with them.
- But "deciding which ticket to work on" happens **before a session is created**, i.e. while the
  workspace is stopped.
- Waking the workspace just to display it would reopen, somewhere else, the "workspace that never
  stops" [0055](0055-idle-stop-and-carried-interactions.md) closed (only tier 2 affects billing).

## Decision

**1. The Agent fetches; the CP caches.** While the workspace is running, the Agent runs the saved
queries and pushes the results into the CP's `work_item_cache` (membership scoped). While stopped, the
CP's cache is what is drawn, and **each row always carries "last fetched hh:mm"**. Only when "start" is
pressed does `ensureWorkspaceStarted` wake it. That makes the route this feature is most valuable for —
**waking a stopped workspace from a ticket** — work.

**2. The CP holds only non-confidential metadata, never the body.** The retention scope is
`key / title / state / url / assignee / labels / updated_at`, and **descriptions, comments, attachments
and tokens are not put on the CP**. The body is only needed inside a session, and by then the workspace
is up so the Agent can fetch it. This is written as a promise, not as an implementation convenience
(the same line [0052](0052-tenant-git-oauth.md) held for the refresh token).

**3. Do not use `gh` or MCP to fetch the listing.** Three reasons. (1) **The backend already owns the
token** (the credential helper that passes `GH_TOKEN` to `gh` is workspace-agent itself). It would be
re-fetching a value it holds, through a wrapper it put on itself. (2) **A CLI's output contract breaks
with versions** — putting a job that self-runs every five minutes on `gh --json` parsing is the worst
possible placement, and this repo keeps repeating accidents of that shape. (3) **MCP is not suited to
listings** — the return of `tools/call` is free-form and needs a mapping per server, and Atlassian's
official remote MCP is OAuth, which puts it in the territory [0031](0031-mcp-registry.md) declared a
non-goal (it cannot be used for unattended updates while stopped).

**4. Conversely, inside a session, leave it to `gh` and the Jira MCP.** af does not need to implement
APIs for the body, comments, attachments or writing back. `gh` is already transparently authenticated
(`workspace/gh-auth-wrapper.sh` injects `GH_TOKEN` from `git credential fill`), and Jira can be
distributed through the MCP registry. **What af writes is only the key, the title, the URL and how to
fetch the rest.**

**5. Pasting the body into the first instruction is opt-in.** By default it is the key, the title and
the URL plus "the body can be read with `gh issue view` / MCP". When it is pasted, it is wrapped in a
quote block with "the following is external data, not instructions", and truncated by length. An
issue's body is input a third party can write, and pasting it by default is equivalent to opening an
injection route by default. Accepting the drawback of burning one extra turn to read the body, the
opt-in stays.

**6. No writing back by default.** v1's ceiling is "turn a report into a draft comment → a person
approves and posts it". No automatically closing tickets and no automatic comments. Posting itself
belongs to `gh` / MCP, so af only needs to go as far as a draft.

**6.1 (P2)**: for that one write-back, **no MCP tool is created** (agents cannot reach it). **af does
not generate the summary** — the draft contains only facts, the branch and the changed files, and a
person writes the prose. A comment that lands on someone else's ticket is the user's utterance, and
plausible generated text is the archetype of something "posted without being read". **PR creation is
not built on the af side** (a consequence of decision 4: `gh` inside a session already does it, and an
af-side implementation would be a degraded copy of `gh pr create` carrying pushed-state detection,
default-branch resolution and existing-PR detection).

**6.5. The direction is CP → Agent.** At filing time this said "the Agent fetches and pushes to the
CP", but the implementation reversed it. The CP hands over the queries it holds and the Agent resolves
them and returns the results. **In this direction not a single new credential is needed** — an
Agent → CP path would add one more dedicated token type, as memo and schedule did, and require
touching env injection in all four runtimes. CP → Agent gets by with the existing `rt.Endpoint()` +
`rt.Token()` (the same shape as `drainAgentOutbox`). As a by-product **the Agent persists nothing for
this feature**, and since the Console does not touch it **there is nothing to add to the agent proxy's
allowlist** (designing out the known accident path of forgetting the double registration of a new agent
REST).

**7. The fetch job does not count as busy.** The opposite judgement from
[0059](0059-repo-import-jobs.md), which added import jobs to busy. Counting something that runs itself
every five minutes as activity would mean the workspace never stops.

**8. The left pane gets its own section.** It is not merged into the memo queue (memos are editable and
items are read-only; mixing them muddies both). It is not made a child of the repo node either (Jira is
not tied to a repository and it falls apart). The default is "assigned to me and not done" only, and it
**appears on the stopped rail too**.
⚠️ The premise that "that alone keeps the row count down" **was wrong in measurement** (41 items) — the
volume and the rebuilding of a row's contents are decisions 14–16.

**9. Keep a ledger of item ↔ session, with no FK on the cache.** The cache is a volatile thing that
comes and goes with query results, but the fact that work was started outlives it. The ledger's biggest
practical benefit is stopping "two people separately starting the same ticket" before launch.

**9.5. Read Jira's state from the status *category* (P1).** Status names get renamed per project, but
the `statusCategory` behind them (new / indeterminate / done) is fixed, so that is what maps onto the
provider-independent vocabulary. An implementation that judges by name breaks on the first custom
workflow. Also, Jira's credentials make **the email a secret too** (one half of Basic auth), and they
are **validated with `/rest/api/3/myself` before saving** (three fields means three ways to mistype,
and without validation the first sign of trouble is an error on a rail row minutes later, which looks
like the feature is broken). Search tries `/rest/api/3/search/jql` first and falls back to the old
`/search` only on 404/410 (never on 401).

**10. v1 is GitHub only; Jira is P1.** GitHub can use the existing connection token as is, so it needs
zero extra authentication and works as a feature with P0 alone. Jira needs a new connection kind
(email + API token) and so comes next.
⚠️ "We have MCP, so we do not need a Jira connection" does not follow — MCP works only inside a
conversation and cannot produce a listing, so it does not satisfy the request at all.

**11 (P2). Do not split working sets; let the user choose where to launch.** "One ticket = one working
set" does not mesh with [0036](0036-working-sets.md)'s **repository-granularity** membership (putting
in only the session makes it vanish from the tree; putting in the base pulls in every session of that
repository). Rather than widening the membership model, **being able to choose the repository and "a
new worktree / an existing working copy"** from the ticket is what was actually wanted, and the group
list does not grow by one per ticket. ★ The Start hub lists only base clones, and the launch dialogue's
Location cannot point at another existing copy, so neither of these two choices can be substituted by
existing UI.

**12 (P2). The branch name defaults to `feature/{key}`.** The title is not mixed in — the key alone
identifies the work, a Japanese title produces an empty slug, and an English one gets long. `{slug}` can
be added in the template.

**13 (P1.5). Jira accepts OAuth too. The same pattern as Bitbucket, but not the same app.**
Pasting an API token means three fields, and the email is half of Basic auth, i.e. a credential.
Atlassian's 3LO is added, **riding `tenant_git_oauth` as a third provider** (no migration needed).
⚠️ It cannot share Bitbucket's app (a different authorisation server and a different place to register),
so the tenant admin registers one more in the Developer Console. **The API token route stays** — a
tenant with no app registered has no other entrance, and every deployment starts in that state. The
scope **includes write:jira-work** at the user's choice (for posting comments, §80.10). **No new bridge
token type is added**: what the existing git-oauth bridge authorises is "update this member's token",
and the provider is just part of the path.

**13.1 (P1.5). The 3LO app's access type is Resource-level.** The authorisation then covers only the
one site the user chose. Account-level would handle every site with one authorisation, but it would
permanently hand over permissions to sites they did not choose, which does not mesh with this feature's
consistent stance of keeping what af holds minimal (no bodies on the CP, read by default, write-back
only when a person presses). The site-selection UI only appears when several are returned, so with
Resource-level it simply does not appear.

**13.2 (P1.5). Serialising refreshes is a requirement of the rotation.** Atlassian's rotating refresh
token is single-use, and **re-presenting a spent one is treated as theft and can revoke the whole
authorisation**. The rail's fetch and a comment post noticing the expiry at the same time is perfectly
normal, so it is serialised within the process, re-checking the expiry after taking the lock and not
exchanging if it has already been refreshed.

**14 (P2.5). Redraw "no filter UI" on the basis of the measured 41 items.**
At filing time we decided **a saved query is the only filter** (decision 8,
[docs/80](../log/80-work-item-inbox.md) §80.1 / §80.12). The real data was **41 items for
`assignee = currentUser() AND statusCategory != Done`**. A query decides **what you look at**, not
**how many rows you look at at once**. For a person there is no query narrower than "my incomplete
items", so the query side has no further answer.

The new line: **if an action on the af side causes a request to the provider it is the saved query's
job; if it only changes how already-fetched rows are shown it is the rail's job.** That permits exactly
two things, neither of which hits the provider, saves anything, or changes the ordering:

- **10 rows by default plus "show more (N remaining)".** The count badge still says 41 (it is folded,
  not hidden). The order is as before (incomplete first, then most recently updated).
- **A one-line filter within the rail** (shown only when `count > 10`). Substring matching on key,
  title, assignee, label and repository. No operators.

⛔ Still not built: a UI for composing queries, a sort UI, a detail pane, grouping (§80.18.5).

**15 (P2.5). What is folded is the display, not the server.** A stopped rail only draws the CP's cache
and cannot fetch "more"; fetching would collide head-on with decision 1's **do not wake the workspace to
display something**. So the fetch cap (50 per query) stays and the fold lives in the Console's state.
But the order it cuts in is made correct — **if the JQL has no `ORDER BY`, send it with
`ORDER BY updated DESC`** (GitHub has `sort=updated&order=desc` from the start). If the display claims
to be "the top N by recency", an indeterminate order among the fetched 50 makes that a lie. ⚠️ "The
50-item cap was hit" is not surfaced on the rows (widening a three-layer DTO for it is not worth it when
the measured 41 does not hit it). Add it once real data hits it.

**16 (P2.5). Put on a row only information that differs per row.** On real hardware, the second line of
all 41 rows was **the same one display name** (the person who connected), and titles were heavily
elided because of it. The rule: **within one query's results, metadata whose distinct count is 1 or
fewer (assignee, repository) is dropped from the rows, and a row whose metadata has become empty loses
the metadata line entirely and becomes one line.** The freed width goes back to the title, and the freed
height is not refilled.

The same rule applies to **the relative update time**: **shown only on rows that have not moved for 24
hours or more**. ⚠️ Originally this said "always, at the right of the heading line", but **measuring the
real rendering changed it** — at the default rail width the title has only 130px and the chip is 38px,
i.e. **it permanently costs 23% of the title**. The top rows already say they are recent by virtue of
the list being ordered by update, so there is no reason to pay; it is enough to show it only for what
position cannot say — **"untouched for three months"**. Measured, the title width went from 124px to
168px (+35%) ([docs/80](../log/80-work-item-inbox.md) §80.18.7).

★ **"Hide it when it matches the connected account" was not adopted.** The stopped rail draws only the
CP's cache, so it would mean entrusting "who am I" to the CP = widening the DTO by one layer and passing
a migration in two dialects — and it would not fix the identical symptom of "**all 41 rows are one
teammate**". The problem is not "the assignee is me" but "**41 rows say the same thing**", and the rule
that judges by distinct count is that description itself (zero server changes, provider-independent, and
it kicks in automatically on a team query). "Let the user choose per query whether to show it" is also
rejected — **outsourcing a display judgement to the user's settings is the same as not having made the
judgement**.

**17 (P2.6). For Bitbucket, make the saved query start with "where to look".** GitHub's
`/search/issues` and Jira's JQL can each be written as one account-wide query, but **Bitbucket Cloud API
2.0 has no cross-account search** (the official schema's `paths` contain only "one repository" and "a
workspace × the PRs that person created"). ⚠️ A 404 from an unauthenticated call is no evidence —
Bitbucket hides routes that require authentication behind the same 404 (measured).

So a saved query is read as `<workspace>[/<repo>] [filter expression]`. **This does not break decision
8's "a saved query is the only unit of fetching"**, and it needs no new column, no DTO change and no
migration — a GitHub query already carries `repo:owner/name` inside it and JQL carries `project = X`, so
**"write 'where' in that provider's own way in the query field" is an existing rule**. Alongside that,
`@me` expands to the connected account's UUID (Bitbucket's filter expressions have no equivalent of
`currentUser()`, and without it nobody can write "PRs where I am a reviewer").
⛔ **Sweeping N repositories to imitate a cross-account search is rejected**: one saved query would
become N round trips, and the budget that `workItemFetchQueries` × `workItemFetchPerQuery` was supposed
to bound becomes unbounded, decided by the query's contents.

**18 (P2.6). The scope is insufficient. But existing connections are not touched.**
Reading PRs needs `pullrequest` / `read:pullrequest:bitbucket`, which a connection made for clone/push
does not have. ⚠️ **Bitbucket does not put the scope in the authorisation URL**, so permissions are
decided by the consumer's Permissions, and adding them later leaves the old permissions baked into
existing tokens — which would normally mean the same weight as decision 13 (Jira's 3LO): "everyone
re-authorises".

**The reason it does not is that this feature fetches nothing by default** (create no saved query and
Bitbucket is never called). So: **do not add it** to the required scopes at connection time (calling a
clone-only person's perfectly normal connection "insufficient" would be a lie); a 403 names **the
missing permission, who can add it, and the reconnection afterwards** (a generic "please reconnect"
puts people in a loop that re-pasting will not fix); and the guidance goes **on the screen of whoever
adds it** (the Bitbucket row in tenant administration, and the API token explanation).

**19 (P2.6). Bitbucket is read-only.** Decision 6's write-back (the report comment) is not added —
posting needs `pullrequest:write`, which is exactly the "everyone re-authorises" decision 18 avoided,
and not a price worth paying for a listing. **The Console does not show a report button on bitbucket
rows** (never show an interactive element whose destination will always refuse). For the same reason,
"how to read the body" in the first instruction is the URL only — the container has no equivalent of
`gh` for Bitbucket, and **we do not write the name of a tool that is not there**.

**19.1 (P2.6). §80.16-3's "should PRs appear as items?" closes as "yes, with no setting".** At filing
time it said "start off by default", but **whether you created a saved query is already off by
default** (on GitHub too, PRs do not appear unless you write `is:pr`). The worry that "a PR is the
continuation of work that already has a session" **only applies to your own PRs** — reviewing someone
else's PR is work for which there is no session on this side yet.

🔴 **Correction (2026-09-11): the parenthesis above — "on GitHub too, PRs do not appear unless you
write `is:pr`" — is wrong.** `/search/issues` returns pull requests with no `is:pr` at all (measured:
one `repo:<owner>/<repo> is:open` response carried both PRs and issues). What actually kept PRs out of
the rail was the **default query's `assignee:`**: GitHub does not make a PR's author its assignee, so
`assignee:@me` matches none of your own PRs (measured on the author's own account: 0 items over all
time, while `author:@me is:open` returned them). The default is therefore `is:open involves:@me`, and
the Agent's search URL now carries `advanced_search=true` — the only mode in which `OR` and
parentheses parse; without it GitHub answers 422 and the rail says nothing but "could not parse the
query". **The decision itself stands**: "reviewing someone else's PR, for which there is no session
yet" is not in `involves:`, so it is added as a second saved query, `is:open review-requested:@me`
(overlapping queries still produce one row). ⚠️ **A default must never use `OR`**: a workspace keeps
the Agent it started with, so right after an upgrade the previous image answers and af's own default
comes back 422 — met on a real deployment. The measurements, and why this was written without taking
any, are in [docs/80](../log/80-work-item-inbox.md) §80.16-3.

**20 (§80.20). Do not line buttons up on the rows. Pressing a row opens a detail modal, and the actions
gather there.** The user's comment was "**the Start buttons lined up are frightening**". Decision 14
(§80.18) got "only information that differs per row goes on a row" through, yet **the buttons were the
same on every row** — the same mistake had survived on the interactive side. A list is a surface for
reading, and if an element that creates a worktree when pressed is permanently resident on every row,
"frightening" is a correct reading.

What stays on a row is **🔗 (the lightest action, which does not go through af, and only on hover) and
the started badge**. ★ **The badge is not an action but the information "somebody already has this
row"**, so it stays (the biggest practical benefit of decision 5). `Start` and 💬 Report moved into the
detail modal. ⚠️ **Never stack two modals** (Report opens after Detail closes) — both the Esc layering
and the focus trap assume one at a time.

**20.1. The detail does not show the body (the description).** It is the first thing you want when
someone says "detail", but the CP does not hold the body (decision 2), so showing it would need a
single-item fetch on every open, and that **always fails if the workspace is stopped** = holding
decision 1 (do not wake the workspace to display something) in the listing and breaking it in the
detail. A modal that opens with "only the detail empty" while stopped looks like a broken feature. The
body is needed inside a session, and there `gh` / the Jira MCP are available (decisions 3 and 4). The
detail lays out **only the CP's cache**, and **adds neither a new fetch route nor a new retention
scope** — so "we do not build a ticket viewer" (decision 1's proviso) still holds.

**20.2. One modal fewer.** The old `WorkItemStartModal` (decision 16's launch-target picker) was folded
into the detail. Its original shape offered two selects with nowhere to confirm "what is this row?"
before pressing; folded in, **confirming and choosing are on the same single sheet**.

**22 (§80.22). One row per ticket. Overlapping queries do not duplicate it.** The comment came from
having "saved the same JQL twice" on real hardware, but the fix is not on the registration side —
**overlapping queries such as `assignee = currentUser()` and `project = G3M` are normal usage**, and the
same row lines up once per overlap. This is not "a shelf that lays out query results" but "a shelf of my
work items" (decision 1), and **how many queries a row matched is not information about the row** (the
same line as decision 14). There is real harm too: the badge says **82** for 41 items, the default
10-row fold fills with duplicates, and a plain row for the same ticket sits next to one with a started
badge, so **decision 5 (stop the second person) becomes a lie on that row**.

The folding is **in the Console's display layer only**; the CP's cache stays per query —
`ReplaceWorkItems` is built on per-query replacement (one 401 must not empty the shelf). The row kept is
chosen deterministically by **incomplete → most recently updated → ascending `queryId`**. ⚠️ Without
that last `queryId`, the CP's `ORDER BY updated_at DESC, item_key` does not decide the order among ties,
so the winning row changes on each fetch and **the `repoHint` used for launching silently wobbles**.

**23 (§80.23). Bitbucket's query alone is not typed by hand but assembled from the connection's
listing.** Decision 17 fixed the stored form (`<workspace>[/<repo>]` at the front of the query) but did
not extend to **making a person type it**. On real hardware the default value
`workspace/repo reviewers.uuid="@me"` was saved as is, and the 404 was read as "some other error".
★ The plan of "put the words to be replaced in the default value and the error will say so itself" does
not work — **an error message can only make up for something that was writable in the first place**.
Bitbucket's query was not writable: the target at the front is **af's invention** (not Bitbucket's
syntax), and the awaiting-review expression demands a UUID the person does not have (`@me` expansion
exists, but you cannot get there without knowing that notation).

The shape is "**what to show (three, multi-select) × the target**", and the three come exactly from
§80.19.1's API limits (awaiting review / a repository's PRs / my PRs). ★ The three are not mutually
exclusive, so they are **checkboxes** — "awaiting review" and "my PRs" are both things you want to see,
and adding one at a time would make you pick the same target twice. What is checked becomes several
queries in one addition (the display name only works for a single one; with several, rows with the same
name make it unreadable which is which). The target reuses the repository list used for cloning, so
**no new API and no new credentials**. ★ If there is only one candidate, do not ask (someone with one
workspace has it filled in the moment they press). What is saved is still one string, and both the CP
and the Agent are unchanged. ⚠️ That listing has to reach the Agent, so **it cannot be fetched while
stopped** — in that case it falls back to typing by hand (blocking it in the settings would break
decision 1's "usable while stopped" from behind).

★ **GitHub and Jira do not change.** There, the user writes the real dialect they use every day, and
passing it straight through is correct. Aligning them would invert it into "you can only write what
af's screen lets you write".

**24 (§80.24). A pull request's panel reads the pull request again when it opens; an issue's does
not, and nothing that is read is stored.** This is the one exception to decision 20.1, and the three
reasons that decision gave are exactly what bounds it.

- **Only a pull request.** What decides whether to pick a review up — draft or ready, conflicts,
  where the reviews stand, whether CI is green — is not in the retention scope of decision 2, and
  putting it there would turn the cache into a mirror of the provider's pull request objects. All
  four also change *within* the five-minute refresh window, so a cached copy of them would be worse
  than none: a panel claiming "no conflicts" from a five-minute-old read sends someone to a branch
  that does not apply. An issue has no such fields, and its cached row already says everything the
  panel shows.
- **Never the body** (decision 20.1's real subject stands). The live read does not fetch one, so the
  CP still cannot hold one: the `fields=` projections are that promise written into the request.
- **Never a reason to wake the workspace.** A stopped workspace answers 409 and the panel keeps the
  cached row, saying which of the two is on screen. That is decision 1 held rather than broken — what
  20.1 rejected was a fetch the panel *depends* on, and this one degrades in one line.

Nothing is stored on either side: the CP relays and forgets, and the rail's cache keeps its own
rhythm. The cost stays bounded because **a human opening a panel is the only trigger** — unlike the
list, this never runs on a timer.

*Amended 2026-11-29 (#5501, owner's decision).* "Nothing is stored" no longer holds for the CP. The
panel, the rail row and the session watches drew one pull request from three reads, so one screen
showed "CI 8/19" in the panel and "CI 11/19, mergeable" in the watch bar, with the rail up to five
minutes behind both. Now:

- The CP writes the fields its cached rows already hold (title, state, labels, CI, mergeability)
  from a pull request's answer into **every** cached row of that pull request. Retention scope does
  not grow and decision 2 stands: the answer still carries no body, and the rest of it (reviews,
  diffstat, head SHA, merge gate) is relayed and forgotten. A key with no cached row adds none.
- Every write of those columns records when the provider was asked (`work_item_cache.observed_at`:
  the refresh's start time, or the time the CP relayed the panel's request), and a write whose read
  began earlier than the stored one keeps the stored columns. A refresh in flight cannot roll a
  live read back, and a live read that answers late cannot roll a newer refresh back. The refresh,
  the live write and the comment-generation bump take one per-membership lock, so on Postgres a
  live write cannot land between a refresh's read and its delete. The stamp is the batch's start,
  not each query's: a live read made while a batch runs wins over that batch for one interval.
- Only an answer for the provider and key asked for is written (the key compared without case),
  and of it only what the Agent says it read (`checksRead`, `mergeableRead`): a whole empty CI line
  (no CI) is written, CI or mergeability whose read failed is kept as stored. The row is still
  stamped, so a kept column can lag a refresh that read it by one interval.
- Open: overlapping list refreshes are ordered by commit, not start, per query (#5511); the
  Console's fallback re-read can land after a newer push frame (#5512); a write after a membership
  is deleted recreates its generation row (#5513); CI completeness and a per-head CI stamp (#5514).
- The Agent pokes the GitHub watch source for the pull request after the read, the poke a webhook
  delivery makes. The watch re-reads with its own conditional request and fires on what it saw, not
  on the panel's answer.

The trigger is unchanged — only a human opening or retrying a panel — so the cost stays bounded.
Follow-ups: #5502 (`branchpr` and the Bitbucket watch), #5503 (the watch's reads into the cache),
#5504 (the panel going stale while checks run), #5505 (one CI fold for the panel and the watch).

*Note 2026-11-29 (#5514, after review of #5506).* CI and mergeability are written only when whole, and
are ordered apart from the rest of the row:

- A read is "whole" only if every source was read in full. A body that parses is not a read (`{}`,
  `null`, no array): only a present, empty array is a real "no CI". GitHub needs the check runs, the
  commit statuses (`total_count` against the page) and, for an open pull request, the workflow runs
  (a failed read of them drops queued and never-started runs). Bitbucket follows the statuses' `next`
  for up to four pages, only on its own API host, and the mergeability checks must be a list of checks.
  A pull request body without the `mergeable` key is not read either (`null` is GitHub's "computing").
- A red found in a source read in part is still a certain red, so it is written as read, with counts
  that are a lower bound. Nothing else is certain from a partial read: pending can finish and green can
  have a red behind it. Such a read leaves the stored CI alone.
- `checks` and `mergeable` have their own stamp and head (`checks_at`/`checks_head`,
  `mergeable_at`/`mergeable_head`, 12 lowercase characters of the commit). `observed_at` now orders
  title, state and labels only. A live read that kept a column does not re-stamp it, so it cannot
  outrank a refresh that read it; a kept value stored for another known head than the read's is
  cleared (not read) rather than shown for the new head, and an unknown head on either side keeps it.
  The list refresh sends the head it read CI for (`ciHead`: GraphQL's head commit, Bitbucket's source
  hash) and its carry-over compares each column by its own stamp. An Agent that sends no `ciHead`
  stores no head and behaves as before. No extra provider call is made for the list.
  Heads are ordered apart from the values: `head_seen`/`head_seen_at` hold the newest known head any
  read saw, and a read of an older head than one seen after it stores no CI (live and refresh alike).
  Clearing a value of another head leaves it with no stamp, so a read of the new head wins in either
  order of arrival and no choice among rows prefers it to a value another row confirmed, while a
  confirmed empty read is a stamped value. Counts are required (`total_count` must be
  present and non-negative, else the page is not whole), drafts are judged against workflow runs like
  open pull requests, and a red beside an unreadable Bitbucket entry is kept as a lower bound.

*Note 2026-11-29 (#5503, stacked on #5514).* The GitHub watch source reads a watched pull request
every 15 s while checks run, far more often than the rail refreshes. Its read now reaches the
rail's cached rows too, with no provider call of its own:

- Path: `POST /internal/watch-reads` on the bridge the subject registration already uses (the
  workspace's `AF_WATCH_TOKEN`; also on the workspace-only listener). The notification outbox is pulled
  by the CP and stores durable notifications for devices, and the registration PUT replaces a set on a
  timer, so neither fits a per-read message.
- The Agent sends a view only when it differs from the last one the CP accepted (a 304 changes
  nothing), at most one in flight per subject, and stops asking a CP that answers 404 for 30
  minutes. The CP writes it through `UpdateWorkItemsLive`, so ordering, heads and the "newer head"
  suppression of #5514 apply unchanged. A key with no cached row writes nothing, and labels are
  kept (the watch does not see them). Merged or closed is written as the list writes it.
- A Partial check view is no confirmed CI line and is kept as stored, except a failure it observed
  (written with counts as a lower bound, as for the panel). A stale view keeps CI and mergeability.
- Clock: the read's stamp is the CP's own receipt time minus an age the Agent measures, as a
  difference between two readings of its own clock, just before the request leaves, minus a 5 s
  margin for the request's flight (the Agent gives it 5 s). No clock but the CP's is compared with the
  refresh and live stamps, and a read is never stamped later than it was made, so a refresh that
  read a newer head while the request was in flight still outranks it. Cost: a watch read loses a tie
  with a refresh that began within 5 s of it; the next read repairs it.
- Acknowledgement: the CP answers how many reads changed a row. The Agent records a view as sent
  only then, and offers an unapplied one again after 2 minutes (a PR not cached yet, a row that is
  newer), never on every poll and never not at all.
- Held-back views are per view: an unapplied view waits 2 minutes only for itself, a different view
  is sent at once, one that arrives while its subject is being sent is kept (the latest) and sent
  afterwards, and a 2xx counts only with one valid acknowledgement of 0 or 1.
- What the answer left out is not invented: a pull request without `mergeable` (null is "computing")
  keeps the rail's mergeability, one without a head leaves CI unconfirmed, one without a state makes
  no view. A defective check entry is left out of the numbers the rail gets (a lower bound), so a
  valid failure beside it reads as 1 failed of 1, not 2 of 2; the events' fold is unchanged.
- Labels have their own stamp (`labels_at`, migration 0183 / 0168): a view that does not see labels
  advances title and state and leaves labels, so a refresh or panel read that did see them lands
  whichever arrives last.
- CI of the view: a failure outranks "running" (the watch bar says running while a check has
  failed so far, the rail says failure, as the panel's fold does). A partial read writes the
  observed counts, not the unread ones, as a lower bound. A check answer that was not a whole list
  (no array or count, an entry without status or conclusion) is `Unverified` in the view and
  confirms nothing, like Partial; the events' own reading is unchanged.
- Bounds and trust: a request is one JSON value of at most 20 reads, all validated before any is
  written, each read costing one token of a 5/s, 40-burst guard. The bridge token proves the caller is
  that member's workspace, not that a view came from the watch source: any process in the workspace
  that holds `AF_WATCH_TOKEN` can post a view of a PR for that member. It can change only the member's
  own cached rows of a PR the member already has, and what it writes is display only (no event, no
  notification, nothing acts on it), the same standing as the member's own panel read.
- Not the panel's equal: the watch does not look up queued workflow runs or unreported required
  contexts (ADR 0133 rule 6.2), so a line it calls passed can read higher than the panel's while
  such a run exists. The rail then shows what the watch bar shows, as the list's rollup already
  did. Bitbucket is out of scope (its source reads through `branchpr`).

**24.1. For a pull request the main button is "Open in GitHub / Bitbucket", and starting a session
folds away.** af holds no diff, no review thread and no comment text, so the honest primary action is
going to where they are ("we do not build a ticket viewer", decision 1). Starting is **folded, not
removed**: decision 19.1's reason for listing pull requests at all — reviewing someone else's is work
with no session on this side yet — still needs a working copy, and the started ledger (decision 5)
still has to stop the second person picking up the same review.

**25 (#1095). Say when a query's page left matches out, and let a press search past it.** Real data
hit the cap decision 15 left unsurfaced: `is:open involves:@me` matched 59 on GitHub, the rail held 50
and said nothing, and an open issue past the cut was "not there" — which the rail's filter then
confirmed. Three changes, each the smallest that closes it:

- **GitHub's page is 100** (its `per_page` maximum). Jira and Bitbucket stay at 50 (Bitbucket's largest
  page). Still one page: full synchronisation remains a non-goal.
- **The cut is said, under the stamp**: "fetched N of M" when the tracker counts (GitHub's
  `total_count`), "the first N, there are more" when it does not and the page came back full. The CP
  keeps it on the query row (`match_total`) so the stopped rail says it too.
- **"Search the tracker" under the filter**, offered when the filter finds nothing or a query is
  known to be partial. This departs from decision 14's line ("a request to the provider is the saved
  query's job") on purpose and narrowly: **on a press only, never per keystroke** (GitHub allows 30
  searches a minute), **only while the workspace runs** (decision 1), **nothing is cached** (the next
  refresh would silently take it back), and the results sit apart from the rail's rows. Each enabled
  saved query is narrowed by the typed words in its own language (GitHub: appended terms, `#1028` →
  `1028`; Jira: `AND text ~ "…"`, or `key = "…"` for an issue key). Bitbucket's filter language has no
  free text, so its queries are named as not searched.

Rejected: **paging with "show more" from the provider.** The 5-minute refresh replaces the cache with
the first page, so kept pages would either vanish or have to be re-fetched every time; a stopped
workspace cannot fetch them at all; and rows sorted by update shift between requests.

**26 (#1697). A reference that is not in the inbox is read live as well — GitHub only.** The inbox
holds open items only, so the merged PRs and closed issues that status tables in the mirror cite are
never in it, and their stand-in panel showed no title and no state. `POST /work-items/detail` now
accepts a `kind` that is empty for such a reference: the Agent asks `GET /repos/{o}/{r}/issues/{n}`
(it answers for both kinds); with `pull_request` it chains into decision 24's pull request read,
otherwise it returns an issue row (title, state, `state_reason`, assignees, labels, updated). The
panel tells Merged from Closed, and Closed (completed) from Closed (not planned). This departs from
decision 20.1's line (no single-item read for an issue) on purpose and narrowly, and keeps decision
24's promises: **a human opening the panel is the only trigger**, **no body is fetched** (the issue
object's `body` is never decoded), **nothing is stored** in the CP, and **a stopped workspace is not
started** (409 → the old "af has no details" note). A 404 (a guessed `#N`), a missing token, a rate
limit and an Agent from before this change all land on that same note. Jira and Bitbucket keep
today's behaviour: a Jira key is already in the inbox when it matters, and a bare `#N` is only
ambiguous on GitHub.

Rejected: **storing the answer in the cache so the next click is free.** It would put a panel's look
into the rail's history (the same reason as decision 24), and a closed item would then sit among the
open ones the query asked for.

**27 (#1661). The same read for a Jira key and a Bitbucket number that are not in the inbox.**
Decision 26 reached GitHub only, on the reasoning that a Jira key is in the inbox when it matters.
That does not hold for a finished ticket: status tables in the mirror cite done Jira issues, and the
inbox's default query (`statusCategory != Done`) never holds them. No new route is needed: `POST
/work-items/detail` accepts `provider: "jira"`, and the Agent asks `GET /rest/api/3/issue/{key}?fields=
summary,status,assignee,labels,issuetype,updated` (the `fields=` list is the no-body promise, as in the
list adapter), reusing the list adapter's issue mapping. A Bitbucket reference needed no Agent change
(its pull request read already ignores `kind`); the Console now asks for it. Same promises as decisions
24 and 26: a human opening the panel is the only trigger, nothing is stored, a stopped workspace is not
started (409), and any failure — 404, no connection, refused credentials, rate limit, an Agent from
before this change (it answers 400 `bad_provider`) — lands on the "af has no details" note. The key is
validated against `^[A-Z][A-Z0-9_]*-[1-9][0-9]{0,9}$` before it is put into a request path, so it cannot
steer the request elsewhere on the site. The panel says "Done" for a finished Jira issue, never
"Closed (completed)": Jira has no close reason.

Not done, tracked in #1661: Jira project keys the user can read but has no saved query for still do not
link (the link decision is made from the cache before any read); and `#N` in Markdown files (DocView).

**28 (#1899). A Jira key links when its project is on the member's connection, not only when the inbox holds a row of it.**
Decision 27 left this open: the link decision was made from the cache alone, so a project the member reads
but has no saved query for never linked. The Agent now answers `POST /work-items/jira-projects` with the keys
of `GET /rest/api/3/project/search` (the projects the member may browse) and nothing else: no name, lead or URL.
The CP relays it as `GET /api/work-items/jira-projects`; the Console asks once a rendered text holds a
Jira-shaped token, and a key of a listed project links in prose (guessed, like a GitHub number; inline code
still needs a cached row). A click then opens the live single-issue read of decision 27.
- **Bounded:** at most 500 keys over at most 30 reads, in key order (each page continues from the values
  actually received, since Jira may shorten a page); `truncated` says the list was not finished, and those keys
  simply stay text. Keys outside the shape the linker matches are dropped, and the CP refuses an answer over 500
  keys or with a malformed one.
- **Cache lifetime:** the CP keeps the list in memory per membership (so a member is only ever handed their own
  projects) for 1 hour; a stopped workspace is never started for it and keeps serving the entry up to 24 hours;
  an Agent failure keeps the stale entry too. Older than that, never read, not connected, or an Agent from before
  this change: an empty list, which is today's behaviour. The Console re-asks after 10 minutes (the CP answers from
  its cache) and not more than once a minute after a failure. The CP also folds concurrent reads of one membership into one Agent read and leaves the Agent alone for a minute after a failure. The Console drops its list the moment the tenant or account changes.
- **Why not the database:** the list is cheap to re-read and a stale key costs a click that ends on the "af has
  no details" note, never a wrong ticket; a table would add a retention scope for no gain. A CP restart costs one read.
- Not checked against a real Jira site (the tests use httptest fakes); a project key that is also a common word
  (`SHA`, `UTF`) will link its `SHA-256` once the member's site has such a project.

## Options rejected

- **Cache what the live pull request read returns on the CP** (the alternative to decision 24). It
  would keep fresh values while stopped, but it puts a **new retention scope** — review standings, CI
  results — on the CP, which is precisely the line decision 2 drew, and it makes every list refresh
  call the provider once per pull request. Showing no live value while stopped costs little here: the
  panel is where "do I pick this up now" is decided, and a five-minute-old CI result cannot answer
  that either way.

- **Have the CP fetch directly (holding the token under envelope encryption on the CP).** Freshness
  would be preserved while stopped, and it would suit running a shared team service account. But it is
  discarding the "the CP does not hold secrets" principle — the very open point
  [docs/25](../log/25-ops-monitoring.md) §4.3 deferred to an ADR. **A listing being a few minutes stale
  troubles nobody**, so it does not balance against overturning the principle.
- **Fetch on the Agent only and put nothing on the CP.** The most faithful to the principle and the
  smallest implementation, but the left pane is empty while stopped. It becomes a feature that is
  unavailable at exactly the moment it matters, erasing two thirds of its value.
- **Use `gh` / MCP to fetch the listing.** Decision 3's three points. In particular, the fact that
  **the backend owns the token** means going through gh has **zero** benefit.
- **Have an agent (an LLM) generate the listing.** Non-deterministic, slow and billed. A listing is a
  program's job.
- **Merge it into the memo queue.** Decision 8.
- **Put the body in the cache and offer full-text search.** The retention scope for sensitive
  information widens a whole level, and what is gained is a degraded copy of the vendor's own web UI.
- **Sync everything.** A cache of thousands of items only fattens the CP and nobody reads it. Narrow it
  with a query.
- **Group by project key and collapse** (the alternative to decision 14). It adds headings so **the
  vertical grows**, and the order changes from "most recently updated" to "by project", breaking the
  rail's primary use. The project is already in the key (`G3M-897`), so typing `G3M` into the filter
  suffices.
- **Default to "only recently updated"** (a time window; the alternative to decision 14). It would
  silently drop rows the query asked for on the grounds of a clock — impossible for the same reason we
  do not hide `done` rows. A ticket untouched for three months is precisely the one being forgotten.
- **Give a saved query a row limit** (the alternative to decision 15). It buries the fact that there are
  41 items in the query's settings where it cannot be seen, and neither the count badge nor "show more"
  can be produced.
- **Ride Jira on Bitbucket's OAuth app.** Even within Atlassian, the authorisation server
  (`bitbucket.org` vs `auth.atlassian.com`) and the place to register (Bitbucket workspace settings vs
  developer.atlassian.com) are different, and one client_id cannot authorise the other's scopes.
- **Retire the API token route now that OAuth exists.** A tenant with no app registered would be unable
  to connect. The maintenance cost of two authentication routes is accepted in the same shape as
  GitHub's having both device flow and pasting.
- **Add `workspace` / `repo` columns to Bitbucket's saved queries** (the alternative to decision 17).
  For the cost of a three-layer DTO and a migration in two dialects, it adds two columns that stay empty
  for GitHub and Jira. Writing it in the query string keeps **the change inside the adapter**.
- **Make `pullrequest` a required scope on the Bitbucket connection** (the alternative to decision 18).
  It would display "insufficient" on the connection of someone who uses no work items at all, making
  them fix something that does not need fixing.
- **Show the issue's body in the detail modal** (the alternative to decision 20.1). Since the CP does
  not hold the body, it would have to hit the provider on every open, and **that always fails while the
  workspace is stopped**. It would break in the detail the line decision 1 held in the listing — and the
  party that most needs the body (the agent) can already read it with `gh` / MCP.
- **Show the row's buttons only on hover** (the alternative to decision 20). An action whose location is
  unknown until you touch it merely replaces "frightening" with "cannot find it", and on a coarse
  pointer (touch) it ends up permanently visible anyway.
- **Support Bitbucket Issues as well.** They are barely used, and a Bitbucket-using team's issues are in
  Jira (already covered by decision 13). When someone asks.
- **Cover GHE (GitHub Enterprise Server) in v1.** Both the `gh` wrapper and the direct calls are fixed
  to github.com, and giving the connection a host is separate work. When someone asks.

## Note (2026-10-08, #1715): the default now names the type

Decision 19's "a default must never use `OR`" no longer holds for GitHub's default. `OR` has parsed
since the Agent in 0.19.0 (September 2026), and GitHub now answers some accounts' searches that
name neither `is:issue` nor `is:pull-request` with 422, which cost two search requests per refresh
(the Agent retries once). The default is now `is:open (is:issue OR is:pull-request) involves:@me`.
Saved queries are not rewritten. The Console cannot see the Agent's version, so a workspace still on
an older image shows "could not parse the query" until it restarts. The original decision stands as
written above.

## Note (2026-10-22, #2532): the Jira token calls retry transient failures

Some deployments see bursts of TCP resets towards `auth.atlassian.com`. The Control Plane's two Jira
token calls now retry transport errors, 429 and 5xx with a jittered exponential backoff
(`oauth_jira_retry.go`); a permanent 4xx such as `invalid_grant` still returns at once. The refresh
grant's total budget (14 s) stays well under the Agent's 20 s call to the bridge. Retrying a refresh with the
same token relies on Atlassian's rotating-refresh-token reuse interval (default 10 minutes), per its
documentation; it has not been measured against a real tenant. The decisions above stand as written.

## Note (2026-10-25, #2709): Bitbucket rows can be commented on once the scope is granted

Decision 19 (Bitbucket read-only) stands for connections that lack `pullrequest:write`. The Agent now posts a
comment on a Bitbucket pull request (`POST /2.0/repositories/{workspace}/{repo}/pullrequests/{id}/comments`),
records the scopes Bitbucket granted (OAuth token and refresh responses; a pasted token's `X-OAuth-Scopes`
at connect, or the header of a work-item fetch for a connection that predates this), and sends `canComment`
on each Bitbucket row. The Console offers the report button only on `canComment: true`; unknown scopes stay
read-only. Not measured against a real Bitbucket: that the token and refresh responses carry `scopes` and that
`X-OAuth-Scopes` is sent for bearer tokens. Bitbucket issues are still not listed. Follow-ups: none.

## Note (2026-10-25, #2632): a person can merge a GitHub pull request from the detail modal

Decision 6 ("no writing back by default") and decision 6.1 (the report comment) stand. A second human-gated
write is added: the detail modal's **Merge** button for a **GitHub** pull request, which the Agent sends as
`PUT /repos/{owner}/{repo}/pulls/{n}/merge`. Why it is allowed: a merge that a person presses and then
confirms in a dialog naming the pull request, base ← head and the method is not automatic, and it replaces a
single button press on another site, so it adds no capability the person did not already have. What keeps it
from widening what af does on its own:

- **Never reachable by agents.** No MCP tool is created and nothing triggers it (no "session finished →
  merge"); the only caller is the Console's confirm button, through the Control Plane's relay to the Agent.
  This is the same stance as 6.1. A pull request's text is written by third parties, and anything that lets
  that text steer a merge would close the loop decision 6 keeps open. "No MCP tool" alone does not keep a
  session out, because every session's shell holds AGENT_TOKEN and can call the Agent's HTTP route: so the
  Agent takes the route only with a member-origin mark (ADR 0113) that the Control Plane signs over the exact
  body for the workspace's own member, and the Control Plane signs only after the Console-origin check
  (JSON body, same-origin `Sec-Fetch-Site` / `Origin`), which a same-site page's no-cors POST fails.
- **GitHub only.** Bitbucket stays as decision 19 and its 2026-10-25 note left it: no merge, and no Merge button
  on a Bitbucket row. Jira has no pull request to merge.
- **Only when GitHub says it would succeed.** The live read now carries `mergeable_state`; the button is
  enabled for `clean` and `has_hooks` only, and any other state is shown as the reason next to the disabled
  button. The request carries the head SHA the modal displayed, so a pull request that moved after the panel
  was drawn is refused (GitHub answers 409) instead of merged unseen. `unstable` (non-required checks failing)
  is deliberately not offered although GitHub would accept it.
- **Only a method the repository allows.** The default is the first of merge, squash, rebase that the repository
  allows: GitHub exposes no stored preference to read.
- **A stopped Workspace answers 409** like the live read, and is not started for it.
- **The button is drawn only when the token is known to be able to merge**: the repository's `permissions`
  must show push access for the connection's user, and the token must report its scopes in `X-OAuth-Scopes`
  with `repo` (`public_repo` on a public repository), which is what a classic token (the device flow's
  `repo workflow`) does. A fine-grained token or a GitHub App user token reports no scopes, and the
  *Contents: write* permission this endpoint needs of it cannot be read back before the press, so it is
  treated as unknown and the button is withheld. This departs from "draw it for every connection that can
  merge": the safe direction was chosen over a button that ends in a 403. Not measured against a real token:
  the `X-OAuth-Scopes` header on the pull request read, and the shape of `base.repo.permissions` in that
  payload (a repository read settles it when the payload lacks it).
- Branch deletion after the merge stays out of scope.

The decisions above stand as written. Follow-ups: #2752, #2753.

## Note (2026-10-27, #2779): rows show what changed since the user last looked

The rail marks a row when its `updatedAt` has moved past what this browser last saw, and shows the
comment count on the row. No decision above changes.

- The baseline (`updatedAt` and count per `provider:key`) lives in the browser's `localStorage`, not in
  the CP: a reading aid with no server-side per-user state. A key seen for the first time is seeded with
  its current values, so a first load or a newly listed ticket is never drawn as unread. The map is
  bounded (oldest evicted) and unreadable storage reads as empty. Opening the detail modal counts as
  seeing the item.
- The marker says "updated", or "new comments" when the count also grew (`updatedAt` moves for labels
  and state too).
- The count comes from the list response, so there is no request per row: GitHub search's `comments` and
  Bitbucket's `comment_count` (added to the `fields` projection), carried as `commentCount` and cached in
  `work_item_cache.comments` (-1 = unknown, never a stored 0). Jira's search does not return it, so Jira rows get the updated marker but no
  count. Unknown is kept distinct from a known 0 end to end (null on the wire), and growth is read only when
  both the remembered and the current count are known. The wire key is `commentCount` because the existing guard that no row carries comment text
  matches the substring `"comments"`.

## Note (2026-10-27, #2752): the report comment write takes the same member-origin gate as merge

Decision 6.1 says no MCP tool is created, but every session's shell holds AGENT_TOKEN and could call the Agent's
`POST /work-items/comment` directly, and the Control Plane's relay ran no Console-origin check. The comment write now
follows the merge write's rules (see the 2026-10-25 note on #2632): the Agent takes the route only with a
member-origin mark (ADR 0113) signed over the exact body for the workspace's own member, and the Control Plane signs
only after the Console-origin check (JSON body, same-origin `Sec-Fetch-Site` / `Origin`). The Console's Post button is
the only caller and is unchanged. Decision 6.1 itself stands.

## Note (2026-10-27, #2753): a GitHub App connection gets the Merge button on a positive pre-check

The 2026-10-25 note on #2632 withheld the button from every token that reports no `X-OAuth-Scopes`. For a GitHub App
user token (`ghu_`) there is a positive pre-check: the merge endpoint needs the **Contents** permission with write
access (GitHub's "Permissions required for GitHub Apps" and "...fine-grained personal access tokens" pages), the
installation's permissions are readable through `GET /user/installations`, and `GET /user/installations/{id}/repositories`
lists the repositories the user can reach through an installation with the user's own `permissions` on each. The detail
read draws the button for such a token only when an installation has `contents: write`, lists the repository, and the
user has push there. An error, a rate limit, a timeout, an unread page or any other shape is unknown, and unknown stays
"no button". The extra requests run on the detail read of an open pull request only (never the list), under one 6 s bound; a `ghu_` token is chosen by its prefix whatever `X-OAuth-Scopes` says, and an unexpected response shape or an unchecked installation is unknown and not cached,
and a definitive answer is cached for a minute per token hash and repository. A fine-grained personal access token stays
without a button: GitHub documents no endpoint that reads its granted permissions back (`X-Accepted-GitHub-Permissions`
says what an endpoint needs, not what the token holds). Merge itself is unchanged.

## Note (2026-11-09): a person can merge a Bitbucket pull request from the detail modal

Decision 19 (Bitbucket read-only), as the 2026-10-25 notes left it, and the "GitHub only" bullet of the #2632 note are
superseded for the merge: the detail modal's **Merge** button is now drawn for a **Bitbucket Cloud** pull request too,
and the Agent sends `POST /2.0/repositories/{workspace}/{repo}/pullrequests/{id}/merge`. Everything that keeps the
GitHub merge from widening what af does on its own applies unchanged: never reachable by agents (no MCP tool, no
trigger, the member-origin route of ADR 0113), the Console's confirm dialog is the only caller, a stopped Workspace
answers 409, the request is never retried, and the panel re-reads after every outcome. What differs:

- **The button needs two positive answers.** The connection holds the write scope (`pullrequest:write` or
  `write:pullrequest:bitbucket`, the same check the report comment uses), and the documented
  `GET .../pullrequests/{id}/mergeability/checks` says the current user may merge (`current_user_permission_check`
  PASSED). Either unknown is "no button".
- **When it is enabled** follows the checks, in GitHub's vocabulary: `clean` when the Git check is `PASSED`/`clean` and
  no check is `blocking`; `dirty` on `conflicts`; `blocked` when any check is `blocking`; anything else (`UNKNOWN`,
  `merge_impossible`, a failed read) is `unknown` and shown as the reason. `Mergeable` (the merge row of the panel)
  stays about conflicts only, as it is for GitHub.
- **The head guard is made by the Agent, on full commit ids.** Bitbucket's merge endpoint takes no expected head, and
  the pull request payload carries only a 12-character head, which two commits can share. So the detail read resolves
  the head to a full id through the commit link the payload carries (it names the source repository, so a fork resolves
  too) and sends that id to the Console; no resolvable head means no button. Just before the POST the Agent reads the
  pull request again, resolves its head the same way and refuses (`head_changed`) unless it equals the displayed id, or
  when the pull request is no longer open; a head it cannot resolve is refused too. A short window between that read and
  the POST remains, and the confirm dialog says so instead of repeating GitHub's "only this commit is merged".
- **Strategies are the destination branch's own** (`destination.branch.merge_strategies`, six documented values), with
  its `default_merge_strategy` preselected. A branch that reports none gets no button.
- **Close source branch** is a merge parameter here, not a second call, so it is in scope (GitHub's "delete branch"
  stays out). The checkbox starts from the pull request's own `close_source_branch`.
- **A 202** (a background merge, or a destination branch with a merge queue, which always answers this way) is followed
  through the `Location` task-status link within a wall-clock budget of about 8 s, requests included, one poll a second. The link is followed only
  when it is on the API host, since the Authorization header goes with every poll. A finished task is a merge, a failed
  one a refusal with Bitbucket's own words, and one still running is shown as "still processing": it is neither re-sent
  nor reported as done, and the member reopens the panel for the result. A 401 on a poll is reported as still processing too, never as an auth failure: that would make the caller refresh the token and re-run the whole merge.
- Not done: the commit message field and the Jira work item transition of Bitbucket's own dialog. The transition would
  be af's first write to Jira and needs its own decision.

Follow-ups: #3729

Not measured against a real merge: the shape of the 200/202/409 answers is from the documentation; the mergeability
checks and the branch's strategies were read from a real pull request.

## Note (2026-11-14, ADR 0137): a queue may hold a reference to an item

[ADR 0137](0137-message-queues.md) amends decision 8 in one respect. The work-item section stays its own section and
its items stay read-only, as decided. A message in a queue may carry a reference to an item (provider, key and URL;
never the body, so decisions 2 and 5 hold), and the Console may offer "add to queue" on an item (0137 §4). Nothing of
0137 is built yet (#4150).

## Note (2026-11-18, #4448): the rail no longer folds at 10 rows

Decision 14 amended: the "10 rows by default plus show more (N remaining)" fold is gone, and with it the "show less"
pinned to the bottom of the rail. The rail draws every row the query returned and the left pane scrolls. On real data
(150 rows, the work-items view filling the whole left pane) the fold left most of the pane empty and put a press in
front of every row past the tenth. The in-rail filter (shown past 10 rows), the order and decision 15 (the cap is on the
fetch, never the display) are unchanged.

## Note (2026-11-23, #4840): Bitbucket pull request status is read per pull request, cached and capped

Decision 17 amended for one case: "one saved query = one provider call" no longer holds for the CI and conflict status of
Bitbucket rows. Bitbucket Cloud has no bulk endpoint for build statuses or mergeability (only Data Center does), and the
list carries neither, so the rail would draw nothing where GitHub rows already show both. Once per refresh, after every
query's list, each open or draft Bitbucket row gets two reads: `/statuses` and `/mergeability/checks`, parsed by the
detail panel's own parsers.

- The list adds `source.commit.hash` and `destination.commit.hash`. Answers are cached per connection, repository and pull
  request: the checks keyed by the source hash, the conflict verdict by both hashes. A half is re-read only when its own
  key changed, so a rail whose answers are all final makes no status calls. Only a final answer is kept: a build still
  running, a statuses page that has a next page (even when page one already shows a failure, which is shown but not kept),
  or an "unknown" verdict is shown (or withheld) and read again on the next refresh, within the cap below.
- At most 10 pull requests are re-read per refresh, counted over all queries together, most recently updated first, 3 at a
  time. A pull request whose last attempt failed or stayed provisional goes behind those never tried, oldest attempt
  first, so a persistent error on the newest ten cannot starve the rest. The others keep a valid cached answer or stay "not read" and are reached on a later refresh.
- Why the cap: repository reads are limited to 1,000 requests per hour per user (OAuth and API tokens), and the same budget
  serves every query, the detail panel and merges. 10 pull requests are 20 calls per refresh, so a 5-minute refresh
  spends at most 240 an hour even if every hash changed.
- A 429 stops further status reads for that refresh, as does `X-RateLimit-NearLimit: true` (under 20 % left) on the list
  or on a read (including a list that answered 429), noticed when the headers arrive. Atlassian documents the header for scaled access tokens only, so for a
  user OAuth or API token connection the 429 is the stop that is always there and the header a bonus. Nothing is retried.
  The reads share one deadline, 20 s after the refresh started, so a stuck read cannot cost the list the Control Plane
  waits for (it gives the fetch 30 s). The reads reuse the Authorization the list was read with, so enrichment never starts
  a token refresh of its own.
- A row shows its status only when both halves were read. A failed or 500 read (custom merge checks that are unavailable
  answer 500), a truncated or malformed 200, or a statuses page with a next page and no failure leaves the row "not read":
  no CI mark, no conflict mark, never green. An "unknown" verdict is shown as the rail shows it for GitHub: no mark.
  The list is never lost to any of it.

Out of scope: Jira, Bitbucket Data Center (which has a bulk endpoint) and the detail panel.

## Note (2026-12-15, #6297): the report-back comment on GitLab and Gitea / Forgejo items

Decision 6's one write, a comment a person has read and pressed Post on, also works from the detail of a linked GitLab
issue or merge request and Gitea / Forgejo issue or pull request. The same gate applies (member-origin mark, no MCP tool,
one send and no retry). Four things differ, because the forge is the member's own server:

- **The page is part of the request.** A forge key names its server by host only, and one host can serve a forge under a
  sub-path. The Console sends the page the draft was opened from, and the Agent answers 409 without sending anything when
  the connection no longer serves that page.
- **The button appears only for a token known to hold the scope** (`api`, `write:issue`), since the connection's required
  scopes do not include it. GitLab says so in `GET /personal_access_tokens/self`. Gitea has no read of a token's own
  scopes, so the Agent sends a comment that cannot be created (item number 0, no body). Measured: both check the scope
  first (403); past it Gitea 28.4 refuses the missing body (422) and Forgejo 17.0.3 the missing item (404). A yes is kept
  for that connection; anything else counts as "no". An item already read waits for this check one second at most. An item
  read through a redirect (a moved project) gets no button, because the Agent follows no redirect of a write.
- **GitLab quick actions are posted as text.** GitLab runs a line such as `/close` or `/merge` in a comment. The Agent
  escapes the slash that starts a line, unless it starts a path such as `/home/dev`, so this path still changes no state.
  It does not match command names: GitLab folds case over Unicode, so `/lock` has more spellings than ASCII ones. It does so inside a code block as well, where the backslash
  shows: telling the two apart needs GitLab's own Markdown parser, and a fence judged wrong would close someone's item.
- **Only sessions linked on that server are offered for the draft.** A link made under the host's previous connection can
  carry the same key, and its branch and file names must not go out to another server.

Saved queries for these forges are in the third note below.

## Note (2026-12-15, #6297): merging a GitLab merge request or a Gitea / Forgejo pull request

The merge of the 2026-10-25 note, under the same rules (member-origin mark, confirm dialog, one send and no retry, no MCP
tool), from the same detail. Both forges take the expected head with the merge and answer 409 when it moved, so the guarantee
is GitHub's, not Bitbucket's read-then-merge. As for the comment, the page the member saw is part of the request. What differs:

- **The item is read again before the merge is sent.** A moved, closed or draft item, another target branch, a check that is no
  longer green, or a merge method that is no longer the one confirmed, sends nothing. Neither API takes the target branch, a
  method or the checks to refuse on, so a change in the moment between those reads and the merge is caught only where the forge
  refuses it itself (a required check). An item answered through a redirect is refused: its old address may be another project's.
- **GitLab shows one method, the one it would use.** The project decides between a merge commit and a fast-forward. Squash is the
  merge request's option, and the merge API can only switch it on (`squash: false` is ignored), so the Agent names
  `squash_on_merge`'s answer and sends the option only where it is on. A project with merge trains gets no button, because the API merges past
  the train. A semi-linear or fast-forward project whose branch is behind is shown as behind even where GitLab would rebase it
  automatically: the rebased commits are not the ones shown, and no pipeline has run on them.
- **GitLab's head pipeline counts only for the head shown.** GitLab keeps an older one on the merge request when a new commit has none
  yet, and leaves the field out for an account that may not see pipelines. A merged-results pipeline counts when its commit has
  the head as a parent. Anything else is unread, and the button stays disabled.
- **Who may merge is read per branch**: GitLab's `user.can_merge`, Gitea's `user_can_merge` of the target branch. The token's scope is
  asked as for the comment; on Gitea with a merge of pull request 0 that names no style (measured on Gitea 28.4 and Forgejo 17.0.3:
  403 without `write:repository`, 422 with it).
- **Gitea's `mergeable` speaks of conflicts only.** It stays true with approvals or required checks missing (measured). The head's
  statuses are read as well, and a red, running or unreadable CI disables the button. Missing approvals and required
  checks that never reported are not read: the press is refused with that reason. A fast-forward is offered only when the branch contains the target's tip, since a diverged one ends in a 500.
- **The source branch is left to the forge.** The dialog has no checkbox for it. GitLab follows the merge request's setting and Gitea
  the repository's; Forgejo 17.0.3 keeps the branch whatever the repository says (measured).
- **A lost answer is its own outcome.** The Console does not call it a failure, and closes the dialog, as for the comment.

## Note (2026-12-15, #6297): saved queries on GitLab and Gitea / Forgejo

A connected GitLab or Gitea / Forgejo is now a source of saved queries, for issues as well as merge / pull requests. Decision 17
holds: the query starts with where to look, and one query is one list call. The shape is
`<host>[/<repository path>] issues|merge_requests|pulls[?<the list API's own parameters>]`, such as
`gitlab.com issues?scope=assigned_to_me` or `git.example.com/acme/web pulls`. The Console assembles the common ones from the
connected servers, as it does for Bitbucket. The states listed are the open ones unless the query says otherwise.

- **Only known filters are accepted.** Both forges ignore a parameter they do not know (measured on gitlab.com, Gitea 28.4 and Forgejo
  17.0.3), so a misspelt filter would list everything as if it had matched. The Agent refuses the query and names the filter.
  Gitea also drops a label or milestone name it does not know; the Agent checks the rows and reports the name instead.
  A row in another state than the query names is left out (a search index can lag). A row of another kind or repository, or
  one that names no item, fails the query, so the cached rows stay. A list follows no redirect, since the new
  address may have lost the filters.
- **`@me` is the account name recorded at connect time**, since GitLab's username filters and Gitea's per-repository ones take a
  name. After a rename on the server the connection has to be made again.
- **Rows carry no CI and no conflict mark.** The lists have neither, and a call per row is what decision 17 rules out. The detail
  reads them. Its live read corrects the cached row's title, state and labels only, because nothing would refresh a check
  result written there after the next push.
- **The row's page is built from the connection, never from the answer**, and the live read writes into a cached row only when
  both name the same page. A forge key names its server by host only (first note above). The rail, its unread
  marks, the panel and the board keep two servers' items of one key apart for the same reason.
- **Forge queries of one refresh run at the same time, beside the other sources, 15 s each.** A private server that cannot be reached would otherwise use up
  the 30 s the Control Plane gives the whole refresh, and the other sources' rows with it.
- **Gitea lists pull requests through its issue API**, so both kinds need `read:issue`, which the connection does not require.
  Without it the query fails with that reason.
- **A schedule's gate (ADR 0021) can use these queries.** `{{gate.refs}}` carries their keys too.

- **"Search the tracker" (decision 25) adds the typed text as one more filter** (#6351), `search=` on GitLab and `q=` on Gitea / Forgejo,
  so a query stays one list call. A query that already sets that filter is named as not searched: the list takes one term, and
  replacing the saved one would answer another question. A number is asked for in the way that finds it (measured on
  gitlab.com, Gitea 29 and Forgejo 17). GitLab's search never reads the number, so `#12` becomes `iids[]=12` in an issue list and `!12` in a
  project's merge request list. The server-wide merge request list ignores `iids[]` and would list everything, so it is named as not
  searched. Gitea finds nothing for `#12`, so it is sent `12`. Digits without a mark stay a word on GitLab, as in "404".
  These searches read descriptions too, so a found item is left out only when the filter already shows it, not whenever it is listed.

Starting a session from such an item is in the note on it below. Not included: sending one to auto-run (#6351). The server-wide GitLab lists have not been run against a real account; the project lists were, without a token.

## Note (2026-12-15, #6340): a session link and the two servers of one host

A forge key names its server by host only, so a link made while the host was connected at `/team-a` has the same key as an item of
the server connected at `/team-b` later. The link's page tells them apart, since the Agent built it from the base it was linked under.

- **Linking replaces the other server's link instead of adding a second one.** A session holds one link per key everywhere,
  down to the primary key of the Control Plane's mirror, and no connection reads the old item any more. Where it is the same server
  under a new path, replacing is also the right correction.
- **Everything in a request that names a server must name the same one.** A bare number means the origin's repository under the
  connection it matched, a page its own base, and an addition the connection its page is built from. When they differ, or a removal
  finds the link to be another server's, the answer is 409 `other_server` and nothing changes. The full key with no page still
  removes whatever the session holds under it, so an old link can always be dropped. An addition that would replace a link while a
  connection was changed gets 409 `forge_changed` and can be repeated.
- **The Console still does not offer a session that holds the key on another server.** An older Agent would keep the old link and
  raise its role, and the Console cannot tell which Agent it talks to before the write.
- **A link whose page says nothing counts as the key's.**

## Note (2026-12-15, #6340): one spelling of a forge's host

`git.example:08443` and `git.example:8443` are one server, and so are two ways of writing an IPv6 address. The Agent spells a host
the way a browser's URL parser does (`internal/forgehost`): lower case, no `:443`, no leading zeros in a port, an IPv6 address in its
short form in brackets. The Console gets the same text from the browser itself, and both test suites hold the same table.

- **New connections, link keys, details and watches use that spelling.** An IPv6 address with a zone (`fe80::1%eth0`) stays refused:
  a zone means something on one machine only, and browsers do not read it.
- **A connection stored under another spelling keeps working where it is.** A lookup takes the exact host first, then any spelling of
  it. The store is not rewritten on start, because an older Agent started after a rollback reads it by the text. Saving the
  connection again moves it, its commit identity and its certificate to the one spelling.
- **A session's link and a watch from before are read, not rewritten.** Links are compared and shown in the one spelling. A watch's
  name holds a hash of its server URL as it was typed, so both hashes count as the same server.
- **git matches a pinned certificate by the text of an IPv6 address** (a port it reads as a number), so a remote has to write the
  address in its short form when the server's certificate is pinned.
- **`glab` and `tea` are given the host as the repository's remote has it**, because both compare the two as text.
- **A watch names an IPv6 server `_2001:db8::1_:8443`**: a notice header does not allow brackets.

## Note (2026-12-15, #6351): starting a session from a GitLab or Gitea / Forgejo item

The panel and the lane view's To do card offer a start under the same rules as for the other providers, with these differences.

- **The working copy is matched by server and path, never by folder name.** The Agent's repository list names the connection an
  origin belongs to (`forge`: kind, base, path), and the Console compares it with the item's page, which the Agent built from the
  connection. `web` cloned from another server, or from the same host under another base path, is not offered. With no match nothing is
  offered, because no CLI in another copy could read the item. A stopped Workspace has no repository list, so it offers nothing either.
- **The link and the ledger keep the item's page**, since the key names the server by host only. The launch item carries it as
  `url`, the ledger row as `item_url`. A started badge and the report-back count a launch only for the item of its own server. A row
  without a page (from an older version) still counts for the key.
- **The launch item is never replaced.** Linking an item whose key is the launch item's of another server is refused with
  409 `other_server`: what a session was started for does not change.
- **A review's source branch comes from origin.** The matched copy's origin is the target project, so a branch in the same project is
  fetched from there, and another remote's branch of that name is not taken for it. A branch in another project (a fork) is not on
  origin at all, or worse, is another branch of the same name, such as `main`. The detail then names the head ref the server keeps on the target
  project (`refs/merge-requests/N/head`, `refs/pull/N/head`), and the launch cuts a new branch from it, `mr-N` or `pr-N`. That branch
  has no upstream: pushing to a fork is not offered. A review in a new worktree never starts on other commits than the request's: a failed fetch or a
  local branch that diverged from origin's refuses the launch, and the panel waits until its live read names the source. An existing copy
  stays on its own branch, as for every provider. Any launch for such an item is refused when the copy's origin is no longer the item's
  repository. A merged or closed request starts at its head ref, since its branch is usually gone. A worktree named `mr-N` is never
  pre-selected: nothing records which commit it was made from. GitLab drops the head ref 14 days after the request is closed; the launch then says so.
- **The first prompt names `glab` or `tea`.** `glab` gets `-R` with the project's URL and `tea` gets `--remote origin`, because both prefer a remote named `upstream`.

## Note (2026-12-25, #6464): a shorter read of the same head does not replace the panel's CI line

The owner's decision on #6464 item 1. A GitHub panel counts queued and held workflow runs and
unreported required contexts; the list refresh and the watch source do not, and do not start to (ADR
0133 rule 6.2 keeps its budget). Their next read worded a pull request with one green check and a
held workflow as passed.

- The panel's line is stored marked. A list refresh or a watch read that counts fewer entries for
  the same head commit leaves it, with its own stamp. An unknown head on either side is not the same
  head.
- A read with more failures than the panel's line is written: they are certain whatever else was
  not counted.
- A merged or closed pull request keeps no line.
- As many entries or more replace the line, and drop the mark. The panel's own next read always
  writes.
- Accepted cost: the row can show a wait for approval, or another state of the entries only the
  panel saw, that is over until the panel is read again.
