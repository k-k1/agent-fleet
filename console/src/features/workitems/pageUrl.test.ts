// A cached row's URL is linked only when it is that item's own page.
import { describe, expect, it } from "vitest";
import { forgeItemPageURL, forgePageBase, workItemPageURL } from "./pageUrl.ts";
import { promptForItem, readWorkItemDetail, readWorkItems } from "./read.ts";

describe("forgeItemPageURL", () => {
  it("keeps the page the Agent built for a GitLab or Gitea item, under any base path", () => {
    expect(workItemPageURL("gitlab", "git.example:8443/grp/sub/proj#3", "https://git.example:8443/gitlab/grp/sub/proj/-/issues/3")).toBe(
      "https://git.example:8443/gitlab/grp/sub/proj/-/issues/3",
    );
    expect(forgeItemPageURL("gitlab", "gitlab.com/grp/proj!12", "https://gitlab.com/grp/proj/-/merge_requests/12?x=1#f")).toBe(
      "https://gitlab.com/grp/proj/-/merge_requests/12",
    );
    expect(forgeItemPageURL("gitea", "gitea.example/o/r#5", "https://gitea.example/o/r/issues/5")).toBe("https://gitea.example/o/r/issues/5");
    // Gitea's live read names a pull request by its own page.
    expect(forgeItemPageURL("gitea", "gitea.example/o/r#6", "https://gitea.example/o/r/pulls/6")).toBe("https://gitea.example/o/r/pulls/6");
  });

  it("matches the key's port as a number, as the browser writes it", () => {
    expect(forgeItemPageURL("gitlab", "git.example:08443/g/p#1", "https://git.example:8443/g/p/-/issues/1")).toBe(
      "https://git.example:8443/g/p/-/issues/1",
    );
    expect(forgeItemPageURL("gitlab", "git.example/g/p#1", "https://git.example:443/g/p/-/issues/1")).toBe("https://git.example/g/p/-/issues/1");
    expect(forgeItemPageURL("gitlab", "git.example:8443/g/p#1", "https://git.example/g/p/-/issues/1")).toBe("");
  });

  it("names the server a page is under, so two bases of one key differ", () => {
    expect(forgePageBase("gitea", "gitea.example/o/r#6", "https://gitea.example/team-a/o/r/issues/6")).toBe("https://gitea.example/team-a");
    expect(forgePageBase("gitea", "gitea.example/o/r#6", "https://gitea.example/team-a/o/r/pulls/6")).toBe("https://gitea.example/team-a");
    expect(forgePageBase("gitea", "gitea.example/o/r#6", "https://gitea.example/o/r/pulls/6")).toBe("https://gitea.example");
    expect(forgePageBase("gitea", "gitea.example/o/r#6", "https://evil.example/o/r/pulls/6")).toBe("");
  });

  it("refuses a page that is not the key's item", () => {
    for (const [provider, key, url] of [
      // another host, another number, another kind of page
      ["gitlab", "gitlab.com/grp/proj#3", "https://evil.example/grp/proj/-/issues/3"],
      ["gitlab", "gitlab.com/grp/proj#3", "https://gitlab.com/grp/proj/-/issues/4"],
      ["gitlab", "gitlab.com/grp/proj#3", "https://gitlab.com/grp/proj/-/merge_requests/3"],
      ["gitlab", "gitlab.com/grp/proj!3", "https://gitlab.com/grp/proj/-/issues/3"],
      // a repository that only ends like the key's
      ["gitlab", "gitlab.com/grp/proj#3", "https://gitlab.com/xgrp/proj/-/issues/3"],
      ["gitea", "gitea.example/o/r!6", "https://gitea.example/o/r/pulls/6"],
      ["gitea", "gitea.example/o/r#6", "http://gitea.example/o/r/pulls/6"],
      ["gitea", "gitea.example/o/r#6", "https://u:p@gitea.example/o/r/pulls/6"],
      // dot segments and encoded separators resolve to another page than the one checked
      ["gitea", "gitea.example/o/r#6", "https://gitea.example/x/../o/r/pulls/6"],
      ["gitea", "gitea.example/o/r#6", "https://gitea.example/x%2f/o/r/pulls/6"],
      ["gitea", "gitea.example/o/r#6", "https://gitea.example/x\\/o/r/pulls/6"],
      ["github", "gitea.example/o/r#6", "https://gitea.example/o/r/pulls/6"],
      ["gitea", "o/r#6", "https://gitea.example/o/r/pulls/6"],
    ]) {
      expect(forgeItemPageURL(provider, key, url), `${provider} ${key} ${url}`).toBe("");
    }
  });
});

describe("workItemPageURL", () => {
  it("keeps the item's own page on each tracker", () => {
    expect(workItemPageURL("github", "acme/web#45", "https://github.com/acme/web/issues/45")).toBe("https://github.com/acme/web/issues/45");
    expect(workItemPageURL("github", "acme/web#518", "https://github.com/acme/web/pull/518")).toBe("https://github.com/acme/web/pull/518");
    expect(workItemPageURL("bitbucket", "acme/web#7", "https://bitbucket.org/acme/web/pull-requests/7")).toBe("https://bitbucket.org/acme/web/pull-requests/7");
    expect(workItemPageURL("jira", "PROJ-123", "https://x.atlassian.net/browse/PROJ-123")).toBe("https://x.atlassian.net/browse/PROJ-123");
  });

  it("keeps the shapes real trackers use: a dotted repository, a Jira site with a port, a one-letter project", () => {
    expect(workItemPageURL("github", "acme.org/web_app.js#1", "https://github.com/acme.org/web_app.js/issues/1")).toBe("https://github.com/acme.org/web_app.js/issues/1");
    expect(workItemPageURL("jira", "PROJ-1", "https://jira.example:8443/browse/PROJ-1")).toBe("https://jira.example:8443/browse/PROJ-1");
    expect(workItemPageURL("jira", "K-3", "https://x.atlassian.net/browse/K-3")).toBe("https://x.atlassian.net/browse/K-3");
  });

  it("compares the repository case-blind, as both hosts do, and keeps the page's spelling", () => {
    expect(workItemPageURL("github", "acme/web#45", "https://github.com/Acme/Web/issues/45")).toBe("https://github.com/Acme/Web/issues/45");
  });

  it("drops a query, a fragment and a trailing slash", () => {
    expect(workItemPageURL("github", "acme/web#45", "https://github.com/acme/web/issues/45/?x=1#frag")).toBe("https://github.com/acme/web/issues/45");
    expect(workItemPageURL("jira", "PROJ-1", "https://x.atlassian.net/browse/PROJ-1?focusedId=2#c")).toBe("https://x.atlassian.net/browse/PROJ-1");
  });

  it("refuses another item's page", () => {
    expect(workItemPageURL("github", "acme/web#45", "https://github.com/acme/web/issues/46")).toBe("");
    expect(workItemPageURL("github", "acme/web#45", "https://github.com/other/web/issues/45")).toBe("");
    expect(workItemPageURL("bitbucket", "acme/web#7", "https://bitbucket.org/acme/web/pull-requests/8")).toBe("");
    expect(workItemPageURL("jira", "PROJ-1", "https://x.atlassian.net/browse/PROJ-12")).toBe("");
    expect(workItemPageURL("jira", "PROJ-1", "https://x.atlassian.net/browse/proj-1")).toBe("");
  });

  it("refuses a page that is not an item page", () => {
    expect(workItemPageURL("github", "acme/web#45", "https://github.com/acme/web/issues/45/files")).toBe("");
    expect(workItemPageURL("github", "acme/web#45", "https://github.com/acme/web")).toBe("");
    expect(workItemPageURL("bitbucket", "acme/web#7", "https://bitbucket.org/acme/web/issues/7")).toBe("");
    expect(workItemPageURL("jira", "PROJ-1", "https://x.atlassian.net/jira/browse/PROJ-1")).toBe("");
    expect(workItemPageURL("jira", "PROJ-1", "https://x.atlassian.net/secure/PROJ-1")).toBe("");
  });

  it("refuses another host, scheme, port or a userinfo", () => {
    expect(workItemPageURL("github", "acme/web#45", "https://evil.example/acme/web/issues/45")).toBe("");
    expect(workItemPageURL("github", "acme/web#45", "https://bitbucket.org/acme/web/pull-requests/45")).toBe("");
    expect(workItemPageURL("bitbucket", "acme/web#7", "https://github.com/acme/web/pull/7")).toBe("");
    expect(workItemPageURL("github", "acme/web#45", "http://github.com/acme/web/issues/45")).toBe("");
    expect(workItemPageURL("github", "acme/web#45", "https://github.com:8443/acme/web/issues/45")).toBe("");
    expect(workItemPageURL("github", "acme/web#45", "https://u:p@github.com/acme/web/issues/45")).toBe("");
    expect(workItemPageURL("jira", "PROJ-1", "javascript:alert(1)//browse/PROJ-1")).toBe("");
    expect(workItemPageURL("jira", "PROJ-1", "http://x.atlassian.net/browse/PROJ-1")).toBe("");
    expect(workItemPageURL("jira", "PROJ-1", "https://u@x.atlassian.net/browse/PROJ-1")).toBe("");
  });

  it("refuses what is no URL, an unknown provider and a key with no repository", () => {
    expect(workItemPageURL("github", "acme/web#45", "")).toBe("");
    expect(workItemPageURL("github", "acme/web#45", "github.com/acme/web/issues/45")).toBe("");
    expect(workItemPageURL("gitlab", "acme/web#45", "https://github.com/acme/web/issues/45")).toBe("");
    expect(workItemPageURL("github", "#45", "https://github.com/acme/web/issues/45")).toBe("");
    expect(workItemPageURL("jira", "not a key", "https://x.atlassian.net/browse/not a key")).toBe("");
  });
});

describe("the rows and the detail read through it", () => {
  const raw = (url: string) => ({ provider: "github", kind: "issue", key: "acme/web#45", title: "t", url });

  it("keeps a row's own page and empties any other", () => {
    const { payload } = readWorkItems({
      items: [raw("https://github.com/acme/web/issues/45"), raw("https://evil.example/acme/web/issues/45")],
      queries: [],
    });
    expect(payload!.items.map((i) => i.url)).toEqual(["https://github.com/acme/web/issues/45", ""]);
  });

  it("empties a detail URL that is not the item's page", () => {
    expect(readWorkItemDetail({ ...raw("https://github.com/acme/web/issues/46"), kind: "pr" }).detail!.url).toBe("");
    expect(readWorkItemDetail(raw("https://github.com/acme/web/issues/45")).detail!.url).toBe("https://github.com/acme/web/issues/45");
  });

  it("leaves the URL line out of a launch prompt when there is none", () => {
    const { payload } = readWorkItems({ items: [raw("https://evil.example/x")], queries: [] });
    expect(promptForItem(payload!.items[0])).not.toMatch(/evil|https?:/);
  });
});
