// The permission to post to Microsoft Teams without a confirmation card (ADR 0154 decision 8), on
// the schedule it belongs to. It is given and stopped by its own calls, never by the form's Save:
// the Control Plane binds it to the version of the schedule the member is looking at.
import { useEffect, useId, useRef, useState } from "react";
import { NO_AUTOFILL } from "../../ui/noAutofill.ts";
import { Button } from "../../ui/Button.tsx";
import { FieldLabel } from "../../ui/FieldLabel.tsx";
import { useToast } from "../../ui/ToastProvider.tsx";
import { useT } from "../../lib/i18n/index.ts";
import { errText } from "../../core/api/client.ts";
import { DATETIME_FULL, fmtDateTime } from "../../lib/intl.ts";
import { teamsDestination, teamsPermission, teamsPermissionGive, teamsPermissionStop } from "./api.ts";
import { isScheduleChanged, type ScheduleDTO } from "./read.ts";
import { readTeamsDestination, readTeamsPermission, teamsSuspendedKey, teamsUnsupported, isTeamsSelf, TEAMS_SELF, type TeamsDestination, type TeamsPermissionInfo } from "./teams.ts";
import { threadBody, visible } from "../mcpelicit/format.ts";

const DEFAULT_DAYS = 30;

interface Props {
  s: ScheduleDTO;
  /** The form holds unsaved edits, or the row moved on: what is shown is not what would be permitted. */
  blocked: boolean;
  onStale?: () => void;
}

export function TeamsPermissionField({ s, blocked, onStale }: Props) {
  const tr = useT();
  const toast = useToast();
  const id = useId();
  const [info, setInfo] = useState<TeamsPermissionInfo | null>(null);
  const [link, setLink] = useState("");
  const [dest, setDest] = useState<TeamsDestination | null>(null);
  const [posts, setPosts] = useState(1);
  const [hours, setHours] = useState(1);
  const [days, setDays] = useState(DEFAULT_DAYS);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const [unread, setUnread] = useState(false);
  const [tries, setTries] = useState(0);
  // The link a check was started for: an answer for an earlier one must not become the destination.
  const wanted = useRef("");

  useEffect(() => {
    let live = true;
    setUnread(false);
    teamsPermission(s.id).then(
      (r) => {
        if (!live) return;
        const next = readTeamsPermission(r);
        setInfo(next);
        setUnread(!next && !teamsUnsupported(r));
      },
      () => live && setUnread(true),
    );
    return () => {
      live = false;
    };
  }, [s.id, s.generation, tries]);

  const legend = (
    <legend>
      <FieldLabel as="span" info={tr("sched.teams_hint")}>
        {tr("sched.teams_title")}
      </FieldLabel>
    </legend>
  );
  // A permission may exist and post, so a failed read must not look like none.
  if (unread)
    return (
      <fieldset className="ui-field sched-teams">
        {legend}
        <div className="ui-field-hint" data-invalid role="alert">{tr("sched.teams_unread")}</div>
        <Button type="button" variant="ghost" onClick={() => setTries((n) => n + 1)}>
          {tr("sched.teams_retry")}
        </Button>
      </fieldset>
    );
  if (!info) return null;
  const p = info.permission;
  // Nothing to stop and nothing to offer. An unfit schedule is told why only where a change of its
  // other settings would help.
  const startsNew = !s.session_mode || s.session_mode === "new";
  if (!p && !info.selfAvailable && (info.unavailable === "teams_unattended_off" || (info.unavailable && !startsNew))) return null;

  const run = async (call: () => Promise<void>) => {
    if (busy) return;
    setBusy(true);
    setError("");
    try {
      await call();
    } catch {
      setError(tr("sched.action_failed"));
    } finally {
      setBusy(false);
    }
  };
  const failed = (res: unknown) => {
    if (isScheduleChanged(res)) {
      onStale?.();
      setError(tr("sched.teams_changed"));
      return;
    }
    setError(errText((res as { error?: unknown } | null)?.error as never) || tr("sched.action_failed"));
  };

  const check = (at: Parameters<typeof teamsDestination>[0]) =>
    run(async () => {
      const asked = JSON.stringify(at);
      wanted.current = asked;
      setDest(null);
      const res = await teamsDestination(at);
      if (wanted.current !== asked) return;
      const d = readTeamsDestination(res);
      if (d) setDest(d);
      else failed(res);
    });

  const give = () =>
    run(async () => {
      if (!dest || blocked) return;
      const res = await teamsPermissionGive(s.id, {
        generation: s.generation ?? 0,
        account_id: dest.accountId,
        team_id: dest.teamId,
        channel_id: dest.channelId,
        root_id: dest.rootId,
        posts_per_run: posts,
        run_seconds: hours * 3600,
        days,
      });
      const next = readTeamsPermission(res);
      if (!next) return failed(res);
      setInfo(next);
      setDest(null);
      setLink("");
      toast(tr("sched.teams_given"), { kind: "success" });
    });

  const stop = () =>
    run(async () => {
      const res = await teamsPermissionStop(s.id);
      const next = readTeamsPermission(res);
      if (!next) return failed(res);
      setInfo(next);
      toast(tr("sched.teams_stopped"), { kind: "success" });
    });

  const most = (perRun: number) => tr("sched.teams_most", { posts: String(perRun * info.runsPerWeek), runs: String(info.runsPerWeek) });
  // The form gives whole hours; the route takes any second, and none of them may be rounded away.
  const mayPostFor = (seconds: number) =>
    seconds % 3600 === 0 ? tr("sched.teams_for_hours", { hours: String(seconds / 3600) }) : tr("sched.teams_for_minutes", { minutes: String(Math.ceil(seconds / 60)) });
  const where = (at: { channelId: string; team: string; channel: string; rootId: string }) =>
    isTeamsSelf(at.channelId) ? tr("sched.teams_where_self") : tr(at.rootId ? "sched.teams_where_thread" : "sched.teams_where_channel", { team: at.team, channel: at.channel });
  const range = (n: number) => Array.from({ length: n }, (_, i) => i + 1);
  const givable = info.unavailable === "";

  return (
    <fieldset className="ui-field sched-teams">
      {legend}

      {p && (
        <div className="sched-teams-current">
          <div>{where(p)}</div>
          <div className="ui-field-hint">
            {tr("sched.teams_as", { account: p.account })} · {most(p.postsPerRun)} · {mayPostFor(p.runSeconds)} · {tr("sched.teams_until", { at: fmtDateTime(p.endsAt, DATETIME_FULL) })}
          </div>
          {p.expired ? (
            <div className="ui-field-hint" data-invalid>{tr("sched.teams_expired")}</div>
          ) : (
            p.suspended && <div className="ui-field-hint" data-invalid>{tr(teamsSuspendedKey(p.suspended))}</div>
          )}
          <div className="sched-teams-link">
            <Button type="button" variant="ghost" disabled={busy} onClick={() => void stop()}>
              {tr("sched.teams_stop")}
            </Button>
            {(isTeamsSelf(p.channelId) ? info.selfAvailable : givable) && (
              <Button type="button" variant="ghost" disabled={busy} onClick={() => void check({ team: p.teamId, channel: p.channelId, message: p.rootId })}>
                {tr("sched.teams_same")}
              </Button>
            )}
          </div>
        </div>
      )}

      {!givable && !info.selfAvailable && <div className="ui-field-hint">{tr(info.unavailable === "teams_unattended_off" ? "sched.teams_off" : "sched.teams_unfit")}</div>}
      {info.selfAvailable && !(p && isTeamsSelf(p.channelId)) && (
        <div className="ui-field">
          <Button type="button" variant="ghost" disabled={busy} onClick={() => void check(TEAMS_SELF)}>
            {tr("sched.teams_self")}
          </Button>
        </div>
      )}
      {givable && (
        <div className="ui-field">
          <label className="ui-field-label" htmlFor={id + "link"}>
            {tr(p ? "sched.teams_link_again" : "sched.teams_link")}
          </label>
          <div className="sched-teams-link">
            <input {...NO_AUTOFILL}
              id={id + "link"}
              type="text"
              value={link}
              spellCheck={false}
              placeholder="https://teams.microsoft.com/l/channel/…"
              onChange={(e) => {
                setLink(e.target.value);
                wanted.current = "";
                setDest(null);
              }}
              onKeyDown={(e) => {
                // Enter here must not submit the schedule's own form.
                if (e.key !== "Enter" || e.nativeEvent.isComposing) return;
                e.preventDefault();
                if (link.trim()) void check({ link: link.trim() });
              }}
            />
            <Button type="button" variant="ghost" disabled={busy || !link.trim()} onClick={() => void check({ link: link.trim() })}>
              {tr("sched.teams_check")}
            </Button>
          </div>
        </div>
      )}
      {dest && (
        <div className="sched-teams-new">
          <div>{where(dest)}</div>
          {dest.rootId && (
            <blockquote className="sched-teams-root">
              {dest.rootFrom && <div>{visible(dest.rootFrom)}</div>}
              {dest.rootSubject && <strong>{visible(dest.rootSubject)}</strong>}
              <div>{visible(threadBody(dest.rootSubject, dest.rootText))}</div>
            </blockquote>
          )}
          <div className="ui-field-hint">{tr("sched.teams_as", { account: dest.account })}</div>
          {isTeamsSelf(dest.channelId) && <div className="ui-field-hint">{tr("sched.teams_self_hint")}</div>}
          {dest.shared && <div className="ui-field-hint" data-invalid>{tr("sched.teams_shared")}</div>}
          <div className="ui-field-row">
            <div className="ui-field sched-narrow">
              <label className="ui-field-label" htmlFor={id + "posts"}>{tr("sched.teams_posts")}</label>
              <select id={id + "posts"} value={posts} onChange={(e) => setPosts(Number(e.target.value))}>
                {range(info.maxPostsPerRun).map((n) => <option key={n} value={n}>{n}</option>)}
              </select>
            </div>
            <div className="ui-field sched-narrow">
              <FieldLabel htmlFor={id + "hours"} info={tr("sched.teams_hours_hint")}>{tr("sched.teams_hours")}</FieldLabel>
              <select id={id + "hours"} value={hours} onChange={(e) => setHours(Number(e.target.value))}>
                {range(info.maxHours).map((n) => <option key={n} value={n}>{n}</option>)}
              </select>
            </div>
            <div className="ui-field sched-narrow">
              <label className="ui-field-label" htmlFor={id + "days"}>{tr("sched.teams_days")}</label>
              <select id={id + "days"} value={days} onChange={(e) => setDays(Number(e.target.value))}>
                {[1, 7, 14, 30, 60, 90].filter((n) => n <= info.maxDays).map((n) => <option key={n} value={n}>{n}</option>)}
              </select>
            </div>
          </div>
          <div className="sched-teams-most">{most(posts)}</div>
          {blocked && <div className="ui-field-hint">{tr("sched.teams_save_first")}</div>}
          <Button type="button" variant="primary" disabled={busy || blocked} onClick={() => void give()}>
            {tr("sched.teams_give")}
          </Button>
        </div>
      )}
      {error && <div className="ui-field-hint" data-invalid role="alert">{error}</div>}
    </fieldset>
  );
}
