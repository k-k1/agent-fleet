import { describe, expect, it } from "vitest";
import { teamsPostUrl } from "./teamsLink.ts";

const ids = {
  directory: "2432b57b-0abd-43db-aa7b-16eadd115d34",
  team: "fbe2bf47-16c8-47cf-b4a5-4b9b187c508b",
  channel: "19:4a95f7d8db4c4e7fae857bcebe0623e6@thread.tacv2",
};

describe("the link of an unknown Teams post", () => {
  it("leads to the channel", () => {
    const chat = { ...ids, team: "chat", channel: "19:a_b@unq.gbl.spaces" };
    expect(teamsPostUrl(chat)).toBe(`https://teams.microsoft.com/l/chat/19%3Aa_b%40unq.gbl.spaces/0?tenantId=${ids.directory}`);
    expect(teamsPostUrl({ ...chat, channel: ids.channel })).toBe("");
    expect(teamsPostUrl({ ...chat, team: ids.team })).toBe("");
    expect(teamsPostUrl(ids)).toBe(
      `https://teams.microsoft.com/l/channel/19%3A4a95f7d8db4c4e7fae857bcebe0623e6%40thread.tacv2/channel?groupId=${ids.team}&tenantId=${ids.directory}`,
    );
  });
  it("is empty for ids of another shape", () => {
    for (const bad of [{}, { ...ids, team: "x&y=1" }, { ...ids, channel: "https://evil.example" }, { ...ids, directory: 5 }, { ...ids, channel: ids.channel + "/.." }])
      expect(teamsPostUrl(bad)).toBe("");
  });
});
