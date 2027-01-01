// The first message (ADR 0159 decision 5): fixed text that says what the Assistant reads and where it
// goes, on screen before anything is sent to a model. That it was shown is what turns the summaries on,
// so it is shown again for every new destination.
import { Icon } from "../../ui/Icon.tsx";
import { Button } from "../../ui/Button.tsx";
import { tMaybe, useT } from "../../lib/i18n/index.ts";
import { kindLabel } from "../../lib/sessionkind.ts";
import { useSettingsUI } from "../settings/store.ts";
import { usePopoutMode } from "../../lib/popoutMode.ts";
import type { Destination, Voice } from "./api.ts";

/** Its place among the messages whose end was on screen. */
export const FIRST = "first";

const VENDORS: [string, string][] = [
  ["anthropic", "Anthropic"],
  ["bedrock", "Amazon Web Services"],
];

/** Who receives the text, and by which route. */
export function destinationName(to: Destination): string {
  const vendor = VENDORS.find(([prefix]) => to.route.startsWith(prefix))?.[1] ?? kindLabel(to.kind);
  return `${vendor} (${tMaybe(`cred.route.${to.route}`) ?? to.route})`;
}

export const clock = (hour: number): string => `${String(hour).padStart(2, "0")}:00`;

export const summaryTime = (v: Voice): string => clock(v.hour ?? 8);

export function FirstMessage({ to, voice, turn }: { /** Absent when no model can be used: what it writes has fixed wording then. */ to?: Destination; voice: Voice; turn(off: boolean): Promise<void> }) {
  const tr = useT();
  const alone = usePopoutMode() === "popout"; // no settings dialog there
  const { off, limit, quiet, today } = voice;
  const day = limit !== undefined && !!quiet;
  const hours = (today === undefined ? "" : tr("asst.main.first.cost_today", { n: today })) + (!quiet || quiet.from === quiet.to ? "" : tr("asst.main.first.cost_quiet", { from: clock(quiet.from), to: clock(quiet.to) }));
  const head = tr(to ? "asst.main.first.head" : "asst.main.first.head_day");
  return (
    <section className="asstmain-msg asstmain-card" data-msg={FIRST} aria-label={head}>
      <div className="asstmain-fact">
        <Icon name="sparkle" />
        <div>
          <div className="asstmain-title">{head}</div>
          {to && <p>{tr(day ? "asst.main.first.what_day" : "asst.main.first.what", { time: summaryTime(voice) })}</p>}
          {day && <p>{tr("asst.main.first.day")}</p>}
          <ul>
            {to ? (
              <>
                <li>{tr("asst.main.first.reads")}</li>
                <li>{tr("asst.main.first.to", { to: destinationName(to) })}</li>
                <li>{tr("asst.main.first.sources", { to: destinationName(to) })}</li>
                <li>{day ? tr("asst.main.first.cost_day", { n: limit, quiet: hours }) : tr("asst.main.first.cost")}</li>
              </>
            ) : (
              <>
                <li>{tr("asst.main.first.nowhere")}</li>
                <li>{tr("asst.main.first.most", { n: limit ?? 0, quiet: hours, time: summaryTime(voice) })}</li>
              </>
            )}
          </ul>
          {off && <p className="asstmain-faint">{tr("asst.main.voice.is_off")}</p>}
        </div>
      </div>
      <div className="asstmain-actions">
        <Button small icon={off ? "play" : "debug-pause"} onClick={() => void turn(!off)}>
          {tr(off ? "asst.main.voice.resume" : "asst.main.voice.stop")}
        </Button>
        {!alone && (
          <Button small icon="gear" onClick={() => useSettingsUI.getState().openSettings("assistant")}>
            {tr("asst.main.first.settings")}
          </Button>
        )}
      </div>
    </section>
  );
}
