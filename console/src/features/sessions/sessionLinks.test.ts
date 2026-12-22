import { describe, expect, it } from "vitest";
import { knownRole, linkDone, linkPRState, offersMergedTidy, prChecks, prChecksWordKey, prFlags, prStateKey, prsAllMerged, rowPorts, rowPRURL, rowWorkLinks, safePRURL, forgePRURL, workLinkLabel } from "./sessionLinks.ts";

describe("sessionLinks", () => {
  it("names a draft apart from an open PR", () => {
    expect(prStateKey({ number: 1, state: "open", url: "" })).toBe("open");
    expect(prStateKey({ number: 1, state: "open", draft: true, url: "" })).toBe("draft");
    expect(prStateKey({ number: 1, state: "merged", draft: true, url: "" })).toBe("merged");
    expect(prStateKey({ number: 1, state: "closed", url: "" })).toBe("closed");
  });

  it("shows CI on open PRs only, and never invents green", () => {
    expect(prChecks({ number: 1, state: "open", url: "", checks: "pending" })).toBe("pending");
    expect(prChecks({ number: 1, state: "open", url: "" })).toBeNull();
    expect(prChecks({ number: 1, state: "closed", url: "", checks: "failure" })).toBeNull();
    expect(prFlags({ number: 1, state: "open", url: "", changesRequested: true, conflict: true })).toEqual(["changes", "conflict"]);
    expect(prFlags({ number: 1, state: "open", url: "", conflict: true })).toEqual(["conflict"]);
    expect(prFlags({ number: 1, state: "open", url: "" })).toEqual([]);
    expect(prFlags({ number: 1, state: "closed", url: "", changesRequested: true, conflict: true })).toEqual([]);
  });

  it("words pending checks all held for approval as a wait, never as running (#6464)", () => {
    const pr = { number: 1, state: "open" as const, url: "" };
    expect(prChecksWordKey({ ...pr, checks: "pending", awaitingApproval: true }, "pending")).toBe("srow.pr_checks.approval");
    expect(prChecksWordKey({ ...pr, checks: "pending" }, "pending")).toBe("srow.pr_checks.pending");
    expect(prChecksWordKey({ ...pr, checks: "pending", awaitingApproval: false }, "pending")).toBe("srow.pr_checks.pending");
    // Only a pending mark can be a wait: a result the Agent already settled keeps its own word.
    expect(prChecksWordKey({ ...pr, checks: "failure", awaitingApproval: true }, "failure")).toBe("srow.pr_checks.failure");
    expect(prChecksWordKey({ ...pr, checks: "success", awaitingApproval: true }, "success")).toBe("srow.pr_checks.success");
  });

  it("accepts bitbucket.org pull request pages and rebuilds them", () => {
    expect(safePRURL("https://bitbucket.org/w/r/pull-requests/3")).toBe("https://bitbucket.org/w/r/pull-requests/3");
    expect(safePRURL("https://bitbucket.org/w/r/pull-requests/3/diff?x=1#y")).toBeNull();
    expect(safePRURL("https://bitbucket.org:443/w/r/pull-requests/3?x=1")).toBe("https://bitbucket.org/w/r/pull-requests/3");
    // Each host's own path only: a GitHub path on Bitbucket is not a PR page.
    expect(safePRURL("https://bitbucket.org/w/r/pull/3")).toBeNull();
    expect(safePRURL("https://github.com/o/r/pull-requests/3")).toBeNull();
    expect(safePRURL("https://bitbucket.org.evil.example/w/r/pull-requests/3")).toBeNull();
    expect(safePRURL("https://u:p@bitbucket.org/w/r/pull-requests/3")).toBeNull();
    // A host name that is an Object.prototype key is not a provider.
    expect(safePRURL("https://constructor/w/r/pull-requests/3")).toBeNull();
  });

  it("accepts a connected forge's PR page by its provider, on any host and sub-path", () => {
    expect(forgePRURL("https://gl.example/g/s/p/-/merge_requests/7", "gitlab")).toBe("https://gl.example/g/s/p/-/merge_requests/7");
    expect(forgePRURL("https://gt.example:3443/forge/o/r/pulls/3?x=1#y", "gitea")).toBe("https://gt.example:3443/forge/o/r/pulls/3");
    // Each kind's own path only, never another page of the forge.
    expect(forgePRURL("https://gl.example/g/p/pulls/7", "gitlab")).toBeNull();
    expect(forgePRURL("https://gt.example/o/r/-/merge_requests/3", "gitea")).toBeNull();
    expect(forgePRURL("https://gl.example/g/p/-/merge_requests/7/diffs", "gitlab")).toBeNull();
    expect(forgePRURL("https://gt.example/r/pulls/3", "gitea")).toBeNull();
    expect(forgePRURL("https://gt.example/o/r/pulls/0", "gitea")).toBeNull();
    // https only, no userinfo, and an unknown or prototype-named provider is none.
    expect(forgePRURL("http://gt.example/o/r/pulls/3", "gitea")).toBeNull();
    expect(forgePRURL("https://u:p@gt.example/o/r/pulls/3", "gitea")).toBeNull();
    expect(forgePRURL("javascript:alert(1)//o/r/pulls/3", "gitea")).toBeNull();
    expect(forgePRURL("https://gt.example/o/r/pulls/3", "github")).toBeNull();
    expect(forgePRURL("https://gt.example/o/r/pulls/3", "constructor")).toBeNull();
    // A base path the browser percent-encodes passes; an encoded slash, backslash or dot does not.
    expect(forgePRURL("https://gt.example/my%20forge/o/r/pulls/3", "gitea")).toBe("https://gt.example/my%20forge/o/r/pulls/3");
    expect(forgePRURL("https://gt.example/ギット/o/r/pulls/3", "gitea")).toBe("https://gt.example/%E3%82%AE%E3%83%83%E3%83%88/o/r/pulls/3");
    expect(forgePRURL("https://gt.example/a%2Fb/o/r/pulls/3", "gitea")).toBeNull();
    expect(forgePRURL("https://gt.example/a%2fb/o/r/pulls/3", "gitea")).toBeNull();
    expect(forgePRURL("https://gt.example/a%5Cb/o/r/pulls/3", "gitea")).toBeNull();
    expect(forgePRURL("https://gt.example/a%2Eb/o/r/pulls/3", "gitea")).toBeNull();
    expect(forgePRURL("https://gt.example/x/%2E%2E/o/r/pulls/3", "gitea")).toBeNull();
    expect(forgePRURL("https://gt.example/prefix/../o/r/pulls/3", "gitea")).toBeNull();
    expect(forgePRURL("https://gt.example/./o/r/pulls/3", "gitea")).toBeNull();
    expect(forgePRURL("https://gt.example/o/r/pulls/3?next=/../x", "gitea")).toBe("https://gt.example/o/r/pulls/3");
    expect(forgePRURL("https://gt.example/x\\..\\o/r/pulls/3", "gitea")).toBeNull();
    // Every base path the connection accepts (gitx.ValidForgeBasePath) is kept.
    expect(forgePRURL("https://gt.example/team+git/o/r/pulls/3", "gitea")).toBe("https://gt.example/team+git/o/r/pulls/3");
    expect(forgePRURL("https://gt.example/a~b!c$d&e'f(g)h*i,j;k=l:m@n/o/r/pulls/3", "gitea")).toBe("https://gt.example/a~b!c$d&e'f(g)h*i,j;k=l:m@n/o/r/pulls/3");
    // A row's PR: by provider when the Agent named one, else by host.
    expect(rowPRURL({ url: "https://gt.example/o/r/pulls/3", provider: "gitea" })).toBe("https://gt.example/o/r/pulls/3");
    expect(rowPRURL({ url: "https://gt.example/o/r/pulls/3" })).toBeNull();
    expect(rowPRURL({ url: "https://github.com/o/r/pull/3", provider: "gitea" })).toBeNull();
    expect(rowPRURL({ url: "https://github.com/o/r/pull/3" })).toBe("https://github.com/o/r/pull/3");
  });

  it("does not repeat a Bitbucket row PR as a link, but keeps a GitHub item of the same key", () => {
    const links = rowWorkLinks({
      pr: { number: 3, state: "open", url: "https://bitbucket.org/w/r/pull-requests/3" },
      links: [
        { provider: "bitbucket", key: "W/R#3", role: "working" },
        { provider: "github", key: "w/r#3", role: "watching" },
      ],
    });
    expect(links.map((l) => `${l.provider}:${l.key}`)).toEqual(["github:w/r#3"]);
  });

  it("accepts github.com pull request pages only", () => {
    expect(safePRURL("https://github.com/o/r/pull/1")).toBe("https://github.com/o/r/pull/1");
    expect(safePRURL("http://github.com/o/r/pull/1")).toBeNull();
    expect(safePRURL("https://github.com.evil.example/o/r/pull/1")).toBeNull();
    expect(safePRURL("javascript:alert(1)")).toBeNull();
    expect(safePRURL("")).toBeNull();
    // github.com, but not a pull request page / not the plain origin.
    expect(safePRURL("https://github.com/login/oauth/authorize?client_id=x")).toBeNull();
    expect(safePRURL("https://github.com/o/r/issues/2")).toBeNull();
    expect(safePRURL("https://github.com/o/r/pull/0")).toBeNull();
    expect(safePRURL("https://github.com/o/r/pull/1/files")).toBeNull();
    expect(safePRURL("https://u:p@github.com/o/r/pull/2")).toBeNull();
    expect(safePRURL("https://github.com:444/o/r/pull/2")).toBeNull();
    // The default port spelled out is the same origin; query and fragment are dropped.
    expect(safePRURL("https://github.com:443/o/r/pull/2?x=1#y")).toBe("https://github.com/o/r/pull/2");
  });

  it("drops ports the browser pane would refuse", () => {
    expect(rowPorts([3000, 7700, 0, 70000, 8080])).toEqual([3000, 8080]);
    expect(rowPorts(undefined)).toEqual([]);
  });

  it("orders linked items by role and drops the PR the row already draws", () => {
    const links = rowWorkLinks({
      pr: { number: 7, state: "open", url: "https://github.com/o/r/pull/7" },
      links: [
        { provider: "jira", key: "PROJ-2", role: "watching" },
        { provider: "github", key: "o/r#7", role: "working" },
        { provider: "github", key: "o/r#3", role: "working" },
        { provider: "jira", key: "PROJ-1", role: "started" },
      ],
    });
    expect(links.map((l) => l.key)).toEqual(["PROJ-1", "o/r#3", "PROJ-2"]);
    expect(rowWorkLinks({})).toEqual([]);
  });

  it("puts a merged or closed PR after every item still in flight, whatever its role (#3166)", () => {
    const links = rowWorkLinks({
      links: [
        { provider: "github", key: "o/r#1", role: "created", state: "merged" },
        { provider: "jira", key: "PROJ-2", role: "watching" },
        { provider: "github", key: "o/r#3", role: "working", state: "closed" },
        { provider: "github", key: "o/r#4", role: "working", state: "open" },
      ],
    });
    expect(links.map((l) => l.key)).toEqual(["o/r#4", "PROJ-2", "o/r#1", "o/r#3"]);
    expect([linkDone({ state: "merged" }), linkDone({ state: "closed" }), linkDone({ state: "draft" }), linkDone({})]).toEqual([
      true,
      true,
      false,
      false,
    ]);
    expect([linkPRState({ state: "draft" }), linkPRState({ state: "odd" as never }), linkPRState({})]).toEqual(["draft", null, null]);
  });

  it("compares keys case-insensitively and sorts an unknown role last", () => {
    const links = rowWorkLinks({
      pr: { number: 7, state: "open", url: "https://github.com/O/R/pull/7" },
      links: [
        { provider: "jira", key: "PROJ-3", role: "bogus" as never },
        { provider: "GitHub", key: "o/r#7", role: "working" },
        { provider: "jira", key: "PROJ-2", role: "watching" },
      ],
    });
    expect(links.map((l) => l.key)).toEqual(["PROJ-2", "PROJ-3"]);
    expect(knownRole("watching")).toBe("watching");
    expect(knownRole("bogus")).toBeNull();
    expect(knownRole("constructor")).toBeNull();
  });
});

describe("rowWorkLinks for a GitLab or Gitea / Forgejo session", () => {
  const key = "git.example/g/web!12";
  const at = (base: string) => `https://git.example${base}/g/web/-/merge_requests/12`;
  const started = (url?: string) => ({ provider: "gitlab", key, role: "started" as const, url });
  const pr = { number: 12, url: at(""), state: "open" as const, provider: "gitlab" };

  it("does not repeat the merge request the PR chip names", () => {
    expect(rowWorkLinks({ links: [started(at(""))], pr })).toEqual([]);
    // Another merge request, another server's of the same key, and one whose page is not known stay.
    for (const l of [{ ...started(at("").replace("12", "13")), key: "git.example/g/web!13" }, started(at("/old")), started()]) {
      expect(rowWorkLinks({ links: [l], pr })).toHaveLength(1);
    }
  });
});

describe("prsAllMerged (#3131)", () => {
  const pr = (key: string, role: string, state?: string) => ({ provider: "github", key, role, state }) as never;
  it("counts the PRs the session started from, worked on or created", () => {
    expect(prsAllMerged({ links: [pr("o/r#1", "working", "merged")] })).toBe(true);
    expect(prsAllMerged({ links: [pr("o/r#1", "created", "merged"), pr("o/r#2", "started", "closed")] })).toBe(true);
    expect(prsAllMerged({ links: [pr("o/r#1", "working", "merged"), pr("o/r#2", "working", "draft")] })).toBe(false);
    expect(prsAllMerged({ links: [pr("o/r#2", "working", "closed")] })).toBe(false);
    // Someone else's PR does not count either way.
    expect(prsAllMerged({ links: [pr("o/r#1", "working", "merged"), pr("o/r#2", "watching", "open")] })).toBe(true);
    expect(prsAllMerged({ links: [pr("o/r#2", "reviewing", "merged")] })).toBe(false);
    expect(prsAllMerged({ links: [{ provider: "jira", key: "P-1", role: "working" } as never] })).toBe(false);
    expect(prsAllMerged({})).toBe(false);
  });

  it("is blocked by a forge's open PR on the row, as by GitHub's", () => {
    const links = [pr("o/r#1", "working", "merged")];
    const forge = (state: string) => ({ number: 4, state, url: "https://gl.example/g/r/-/merge_requests/4", provider: "gitlab" }) as never;
    expect(prsAllMerged({ links, pr: forge("open") })).toBe(false);
    expect(prsAllMerged({ links, pr: forge("merged") })).toBe(true);
  });

  it("lets the branch's PR on the row block, never prove a merge", () => {
    const open = { number: 2, state: "open" as const, url: "https://github.com/o/r/pull/2" };
    const merged = { number: 2, state: "merged" as const, url: "https://github.com/o/r/pull/2" };
    // Opened since the last poll: not linked yet, but it is open.
    expect(prsAllMerged({ links: [pr("o/r#1", "working", "merged")], pr: open })).toBe(false);
    // A reviewer sharing its parent's copy only watches the parent's PR: its merge is not this
    // session's, and an unlinked merged PR proves nothing either.
    expect(prsAllMerged({ links: [pr("o/r#2", "watching", "merged")], pr: merged })).toBe(false);
    expect(prsAllMerged({ pr: merged })).toBe(false);
  });

  it("does not take a PR linked before states were as finished", () => {
    const old = { provider: "github", key: "o/r#2", role: "working", url: "https://github.com/o/r/pull/2" } as never;
    const issue = { provider: "github", key: "o/r#3", role: "working", url: "https://github.com/o/r/issues/3" } as never;
    expect(prsAllMerged({ links: [pr("o/r#1", "working", "merged"), old] })).toBe(false);
    expect(prsAllMerged({ links: [pr("o/r#1", "working", "merged"), issue] })).toBe(true);
  });

  it("does not take a launch PR never read as finished", () => {
    const launched = (kind: string) => ({ provider: "github", key: "o/r#2", role: "started", kind }) as never;
    expect(prsAllMerged({ links: [pr("o/r#1", "working", "merged"), launched("pull_request")] })).toBe(false);
    expect(prsAllMerged({ links: [pr("o/r#1", "working", "merged"), launched("issue")] })).toBe(true);
    // A forge link can stay without a state for good, so its launch item is not waited for.
    const forge = { provider: "gitea", key: "git.example/o/r#7", role: "started" as const, kind: "pull_request" as const };
    expect(prsAllMerged({ links: [pr("o/r#1", "working", "merged"), forge] })).toBe(true);
  });

  it("offers the tidy only while nothing is going on in the session", () => {
    const links = [pr("o/r#1", "working", "merged")];
    expect(offersMergedTidy({ links, alive: true, state: "idle" })).toBe(true);
    expect(offersMergedTidy({ links, alive: true, state: "" })).toBe(true);
    expect(offersMergedTidy({ links, alive: false, state: "working" })).toBe(true);
    for (const state of ["working", "question", "plan", "permission"]) expect(offersMergedTidy({ links, alive: true, state })).toBe(false);
    expect(offersMergedTidy({ links, alive: true, state: "idle", locked: true })).toBe(false);
  });
});

describe("workLinkLabel", () => {
  it("drops a forge key's host, which the rail has no room for", () => {
    expect(workLinkLabel({ provider: "gitlab", key: "git.example:8443/grp/sub/proj!12" })).toBe("grp/sub/proj!12");
    expect(workLinkLabel({ provider: "gitea", key: "gitea.example/o/r#5" })).toBe("o/r#5");
    expect(workLinkLabel({ provider: "github", key: "o/r#5" })).toBe("o/r#5");
  });
});
