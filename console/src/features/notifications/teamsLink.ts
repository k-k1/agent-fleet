const GUID = /^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$/i;
const CHANNEL = /^19:[A-Za-z0-9_-]{1,200}@thread\.(tacv2|skype)$/;

/** teamsChannelUrl is the address of a Teams channel, or "" for ids of another shape: the payload of
 *  a notification is writable by every agent, so nothing else in it may shape the link. */
export function teamsChannelUrl(payload: Record<string, unknown>): string {
  const { team, channel, directory } = payload;
  if (typeof team !== "string" || typeof channel !== "string" || typeof directory !== "string") return "";
  if (!GUID.test(team) || !GUID.test(directory) || !CHANNEL.test(channel)) return "";
  return `https://teams.microsoft.com/l/channel/${encodeURIComponent(channel)}/channel?groupId=${team}&tenantId=${directory}`;
}
