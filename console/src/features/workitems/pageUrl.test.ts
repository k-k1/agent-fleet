// A cached row's URL is linked only when it is that item's own page.
import { describe, expect, it } from "vitest";
import { canonForgeHost, forgeItemPageURL, forgePageBase, reposOfForgeItem, workItemKeyId, workItemPageURL } from "./pageUrl.ts";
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

  it("keeps the page of a server at an IPv6 address, however the key spells it", () => {
    const page = "https://[2001:db8::1]:8443/team/o/r/pulls/6";
    expect(forgeItemPageURL("gitea", "[2001:db8::1]:8443/o/r#6", page)).toBe(page);
    expect(forgeItemPageURL("gitea", "[2001:db8:0:0::1]:08443/o/r#6", "https://[2001:DB8::1]:8443/team/o/r/pulls/6?x=1")).toBe(page);
    expect(forgePageBase("gitlab", "[2001:db8::1]/g/p!3", "https://[2001:db8::1]/g/p/-/merge_requests/3")).toBe("https://[2001:db8::1]");
    for (const [key, url] of [
      ["[2001:db8::1]:8443/o/r#6", "https://[2001:db8::2]:8443/o/r/pulls/6"],
      ["[2001:db8::1]:8443/o/r#6", "https://[2001:db8::1]/o/r/pulls/6"],
      ["[fe80::1%25eth0]/o/r#6", "https://[fe80::1]/o/r/pulls/6"],
      ["[::::]/o/r#6", "https://[::]/o/r/pulls/6"],
    ]) {
      expect(forgeItemPageURL("gitea", key, url), `${key} ${url}`).toBe("");
    }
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

// The Agent's forgehost.Canon must give the browser's spelling: its TestCanon has these same rows.
describe("canonForgeHost", () => {
  it("spells a host as the Agent does", () => {
    for (const [host, want] of [
      ["Git.Example", "git.example"],
      ["git.example:443", "git.example"],
      ["git.example:0443", "git.example"],
      ["git.example:08443", "git.example:8443"],
      ["git.example:00008443", "git.example:8443"],
      ["[2001:DB8:0:0::1]:08443", "[2001:db8::1]:8443"],
      ["[2001:db8:0:1:0:0:0:1]", "[2001:db8:0:1::1]"],
      ["[2001:db8:0:1:1:1:1:1]", "[2001:db8:0:1:1:1:1:1]"],
      ["[::1]:443", "[::1]"],
      ["[::ffff:192.0.2.1]", "[::ffff:c000:201]"],
      ["[0:0:0:0:0:ffff:0:0]:8443", "[::ffff:0:0]:8443"],
      // not a host and a port, or a name the browser would change
      ["git.example:65536", "git.example:65536"],
      ["git.example:00", "git.example:00"],
      ["[2001:DB8:0::1]:0", "[2001:db8:0::1]:0"],
      ["[::1]?", "[::1]?"],
      ["[::1]:443#", "[::1]:443#"],
      ["[::1]/", "[::1]/"],
      ["u@git.example", "u@git.example"],
      ["a:b:1", "a:b:1"],
      ["[2001:db8::1", "[2001:db8::1"],
      ["1.2", "1.2"],
    ]) {
      expect(canonForgeHost(host), host).toBe(want);
    }
  });

  it("compares keys by the server they name", () => {
    expect(workItemKeyId("gitea", "Git.example:08443/O/R#5")).toBe("git.example:8443/o/r#5");
    expect(workItemKeyId("gitlab", "[2001:DB8:0::1]/g/p!5")).toBe("[2001:db8::1]/g/p!5");
    // Only a forge's key starts with a host.
    expect(workItemKeyId("github", "1:08443/R#5")).toBe("1:08443/r#5");
    expect(workItemKeyId("jira", "PROJ-1")).toBe("proj-1");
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

describe("reposOfForgeItem", () => {
  const item = { provider: "gitea", key: "git.example:8443/O/web#5", url: "https://git.example:8443/team-a/O/web/issues/5" };
  type Copy = { name: string; forge?: { kind: string; base: string; repo: string } };
  const copy = (name: string, base: string, repo = "o/Web", kind = "gitea"): Copy => ({ name, forge: { kind, base, repo } });

  it("takes the copies of the item's repository on the item's server, whatever their folder", () => {
    const repos: Copy[] = [
      copy("site", "https://git.example:8443/team-a/"),
      copy("web", "https://git.example:8443/team-b"), // the same host and path under another base
      copy("web2", "https://other.example/team-a"),
      copy("web3", "https://git.example/team-a"),
      copy("web4", "https://git.example:8443/team-a", "o/web2"),
      copy("web5", "https://git.example:8443/team-a", "o/web", "gitlab"),
      { name: "web6" }, // an older Agent, or no connection
    ];
    expect(reposOfForgeItem(item, repos).map((r) => r.name)).toEqual(["site"]);
  });

  it("takes none when the item's page is not known", () => {
    const repos = [copy("web", "https://git.example:8443/team-a"), copy("bad", "not a url")];
    expect(reposOfForgeItem({ ...item, url: "" }, repos)).toEqual([]);
    expect(reposOfForgeItem({ ...item, url: "https://git.example:8443/team-a/O/web/issues/6" }, repos)).toEqual([]);
    expect(reposOfForgeItem({ provider: "github", key: "o/web#5", url: "https://github.com/o/web/issues/5" }, repos)).toEqual([]);
  });
});
