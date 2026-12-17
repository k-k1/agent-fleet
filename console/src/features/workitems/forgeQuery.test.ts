import { describe, expect, it } from "vitest";
import { forgeQueries, forgeQueryHasSearch } from "./forgeQuery.ts";

describe("forgeQueries", () => {
  it("writes the lists the Agent parses, in one order", () => {
    expect(forgeQueries("gitlab", "gitlab.com", ["repo_requests", "repo_issues", "authored", "reviewing", "assigned"], "grp/sub/web")).toEqual([
      "gitlab.com issues?scope=assigned_to_me",
      "gitlab.com merge_requests?scope=all&reviewer_username=@me",
      "gitlab.com merge_requests?scope=created_by_me",
      "gitlab.com/grp/sub/web issues",
      "gitlab.com/grp/sub/web merge_requests",
    ]);
    expect(forgeQueries("gitea", "git.example:3000", ["assigned", "reviewing", "authored", "repo_issues", "repo_requests"], "acme/web")).toEqual([
      "git.example:3000 issues?assigned=true",
      "git.example:3000 pulls?review_requested=true",
      "git.example:3000 pulls?created=true",
      "git.example:3000/acme/web issues",
      "git.example:3000/acme/web pulls",
    ]);
  });

  it("builds nothing while a chosen intent still misses its server or repository", () => {
    expect(forgeQueries("gitlab", "", ["assigned"], "")).toEqual([]);
    expect(forgeQueries("gitlab", "gitlab.com", ["assigned", "repo_issues"], "")).toEqual([]);
    expect(forgeQueries("gitlab", "gitlab.com", [], "")).toEqual([]);
  });
});

describe("forgeQueryHasSearch", () => {
  it("reads the search term of the query's own forge only", () => {
    expect(forgeQueryHasSearch("gitlab", "gitlab.com issues?scope=all&search=login")).toBe(true);
    expect(forgeQueryHasSearch("gitea", "git.example issues?q=login")).toBe(true);
    expect(forgeQueryHasSearch("gitlab", "gitlab.com issues?labels=search")).toBe(false);
    expect(forgeQueryHasSearch("gitlab", "gitlab.com/acme/search issues")).toBe(false);
  });
});
