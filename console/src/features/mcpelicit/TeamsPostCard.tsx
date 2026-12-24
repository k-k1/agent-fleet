import { humanSize } from "../../lib/filemeta.ts";
import { Trans } from "../../lib/i18n/Trans.tsx";
import { useT } from "../../lib/i18n/index.ts";
import { fmtDateTime } from "../../lib/intl.ts";
import { Icon } from "../../ui/Icon.tsx";
import { SessionLink } from "../awsconfirm/AwsConfirmCard.tsx";
import { threadBody, visible } from "./format.ts";
import { openFileMode } from "../viewer/openFile.ts";
import { PostBody } from "./PostBody.tsx";
import type { McpElicitation, McpHeldPost } from "./store.ts";

/** TeamsPostCard asks the member whether a session may post to Teams as them (ADR 0154 decision 5):
 *  where, as whom, and the message as it will look, inert and with hidden characters marked. With
 *  `repliesUntil` it asks for the replies of a whole watch instead (ADR 0155 decision 4). */
export function TeamsPostCard({ e, post, showSession, busy, until, go }: {
  e: McpElicitation;
  post: McpHeldPost;
  showSession?: boolean;
  busy: boolean;
  until: string;
  go: (accept: boolean) => void;
}) {
  const tr = useT();
  const chat = post.chat;
  const replies = post.repliesUntil;
  const row = (label: string, value: string) => (
    <tr>
      <th scope="row">{label}</th>
      <td>
        <span className="mcp-elicit-value">{visible(value)}</span>
      </td>
    </tr>
  );
  return (
    <div className="mcp-elicit" role="alert">
      <div className="mcp-elicit-head">
        <Icon name="shield" />
        <span>
          {showSession && e.session ? (
            <Trans k={replies ? "teamsreplies.title_session" : "teamspost.title_session"} vars={{ session: e.session }} components={[<SessionLink name={e.session} />]} />
          ) : (
            tr(replies ? "teamsreplies.title" : showSession ? "teamspost.title_unattributed" : "teamspost.title")
          )}
        </span>
      </div>
      <div className="mcp-elicit-args-scroll">
        <table className="mcp-elicit-args-table">
          <tbody>
            {chat ? (
              <>
                {chat.topic ? row(tr("teamspost.chat"), chat.topic) : null}
                <tr>
                  <th scope="row">{tr("teamspost.people")}</th>
                  <td>
                    {chat.people.map((name, i) => <div key={i} className="mcp-elicit-value">{visible(name)}</div>)}
                    {chat.more ? <div>{tr("teamspost.more_people", { n: chat.more })}</div> : null}
                  </td>
                </tr>
              </>
            ) : (
              <>
                {row(tr("teamspost.team"), post.team)}
                {row(tr("teamspost.channel"), post.channel)}
              </>
            )}
            {post.rootId ? (
              <tr>
                <th scope="row">{tr(chat ? "teamspost.quote" : "teamspost.reply_to")}</th>
                <td>
                  {[post.rootFrom, post.rootSubject, threadBody(post.rootSubject, post.rootText)].map((v, i) =>
                    v ? <div key={i} className="mcp-elicit-value">{i === 1 ? <strong>{visible(v)}</strong> : visible(v)}</div> : null,
                  )}
                </td>
              </tr>
            ) : null}
            {row(tr("teamspost.account"), post.account)}
            {post.subject ? row(tr("teamspost.subject"), post.subject) : null}
            {replies ? row(tr("teamsreplies.who"), tr("teamsreplies.anyone")) : null}
            {replies ? row(tr("teamsreplies.until"), fmtDateTime(replies)) : null}
          </tbody>
        </table>
      </div>
      {chat?.outside ? <div className="mcp-elicit-sub">{tr("teamspost.outside")}</div> : null}
      {post.shared ? <div className="mcp-elicit-sub">{tr("teamspost.shared")}</div> : null}
      {replies ? (
        <ul className="teams-replies-notes">
          <li>{tr("teamsreplies.once")}</li>
          <li>{tr("teamsreplies.unread")}</li>
          <li>{tr("teamsreplies.end")}</li>
        </ul>
      ) : (
        <div className="mcp-elicit-section">
          <div className="mcp-elicit-sub">{tr("teamspost.text")}</div>
          {post.html ? <PostBody html={post.html} /> : <pre className="mcp-elicit-args">{visible(post.text)}</pre>}
        </div>
      )}
      {post.files?.length ? (
        <div className="mcp-elicit-section">
          <div className="mcp-elicit-sub">{tr("teamspost.files")}</div>
          <ul className="teams-post-files">
            {post.files.map((f) => (
              <li key={f.path}>
                <button
                  type="button"
                  className="ghost"
                  title={visible(f.path)}
                  aria-label={tr("teamspost.open_file", { name: visible(f.name) })}
                  onClick={() => openFileMode(f.path, "view")}
                >
                  <Icon name="file" /> {visible(f.name)}
                </button>{" "}
                <span className="mcp-elicit-sub">{humanSize(f.size)}</span>
              </li>
            ))}
          </ul>
        </div>
      ) : null}
      <div className="mcp-elicit-sub">{tr(replies ? "teamsreplies.deadline" : "teamspost.deadline", { time: until })}</div>
      <div className="mcp-elicit-actions">
        <button type="button" className="primary" disabled={busy} onClick={() => go(true)}>
          {tr(replies ? "teamsreplies.allow" : "teamspost.send")}
        </button>
        <button type="button" className="ghost" disabled={busy} onClick={() => go(false)}>
          {tr(replies ? "teamsreplies.decline" : "teamspost.decline")}
        </button>
      </div>
    </div>
  );
}
