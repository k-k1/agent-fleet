import { useTenantStore } from "../../../core/store/tenant.ts";
import {
  useSettings,
  setSetting,
  CODE_FONTS,
  CHAT_FONTS,
  CJK_FONTS,
  CJK_FONT_AUTO,
  CJK_FONT_OFF,
  READER_FONTS,
  fontStack,
  termFontStack,
  chatFontStack,
  readerFontStack,
  ICON_SETS,
  THEMES,
  TEXT_CONTRASTS,
  REGION_THEMES,
  SURFACE_TARGETS,
  LOCALES,
  REGION_FORMATS,
  PANE_LAYOUTS,
  SWIPE_SWITCH_MODES,
} from "../../../lib/settings.ts";
import { FONT_MIN, FONT_MAX } from "../../../lib/viewFont.ts";
import { browserTimeZone, FORMAT_AUTO, isValidTimeZone } from "../../../lib/intl.ts";
import { useT } from "../../../lib/i18n/index.ts";
import type { MsgKey } from "../../../lib/i18n/index.ts";
import type { SwipeSwitch } from "../../../lib/settings/options.ts";
import FileIcon from "../../../ui/FileIcon.tsx";
import { SwatchGrid } from "../../../ui/SwatchGrid.tsx";
import { ShuffleControl } from "../../../ui/ShuffleControl.tsx";
import { Choice, OnOff, Row } from "../parts/controls.tsx";
import type { ChoiceProps } from "../parts/controls.tsx";

// DisplayTab: font + file-viewer preferences (CodeLeaf-inspired), persisted via the
// settings store. Every control is a horizontal selection (segmented buttons /
// chips / stepper) for a consistent feel. Terminal and viewer fonts are separate.
export function DisplayTab() {
  const s = useSettings();
  const tr = useT();
  const showPicker = useTenantStore((x) => x.showPicker);
  return (
    <div className="display-settings">
      <section className="ds-group">
        <Row data-settings-item="display.language" label={tr("settings.language")}>
          <Choice
            value={s.locale}
            options={LOCALES.map((l) => [l.id, l.label])}
            onChange={(v) => setSetting("locale", v)}
          />
        </Row>
        <Row data-settings-item="display.region-format" label={tr("settings.region_format")}>
          <select
            aria-label={tr("settings.region_format")}
            value={s.regionFormat}
            onChange={(e) => setSetting("regionFormat", e.target.value)}
          >
            <option value={FORMAT_AUTO}>{tr("settings.region_format_auto")}</option>
            {REGION_FORMATS.map((r) => (
              <option key={r.id} value={r.id}>
                {r.label}
              </option>
            ))}
          </select>
        </Row>
        <p className="muted ds-note">{tr("settings.region_format_note")}</p>
        <Row data-settings-item="display.time-zone" label={tr("settings.time_zone")}>
          <TimeZoneSelect value={s.timeZone} onChange={(v) => setSetting("timeZone", v)} />
        </Row>
        <p className="muted ds-note">{tr("settings.time_zone_note")}</p>
      </section>
      <section className="ds-group">
        <h4 className="ds-title">{tr("display.pane_layout")}</h4>
        <Row data-settings-item="display.pane-layout" label={tr("display.pane_layout") }>
          <Choice
            value={s.paneLayout}
            options={PANE_LAYOUTS.map((p) => [p.id, tr(p.labelKey)])}
            onChange={(v) => setSetting("paneLayout", v as "split" | "tabs")}
          />
        </Row>
        <p className="muted ds-note">{tr("display.pane_layout_note")}</p>
        <Row data-settings-item="display.swipe-switch" label={tr("display.swipe_switch")}>
          <Choice
            value={s.swipeSwitch}
            options={SWIPE_SWITCH_MODES.map((m) => [m.id, tr(m.labelKey)])}
            onChange={(v) => setSetting("swipeSwitch", v as SwipeSwitch)}
          />
        </Row>
        <p className="muted ds-note">{tr("display.swipe_switch_note")}</p>
      </section>
      <section className="ds-group">
        <h4 className="ds-title">{tr("display.color_theme")}</h4>
        <Row data-settings-item="display.theme" label={tr("display.theme")}>
          <Choice
            value={s.theme}
            options={THEMES.map((x) => [x.id, tr(x.labelKey)])}
            onChange={(v) => setSetting("theme", v)}
          />
        </Row>
        <Row data-settings-item="display.text-contrast" label={tr("display.text_contrast")}>
          <Choice
            value={s.textContrast}
            options={TEXT_CONTRASTS.map((x) => [x.id, tr(x.labelKey)])}
            onChange={(v) => setSetting("textContrast", v as "standard" | "strong" | "strongest")}
          />
        </Row>
        <p className="muted ds-note">{tr("display.text_contrast_note")}</p>
        <Row data-settings-item="display.session-theme" label={tr("display.session_theme")}>
          <Choice
            value={s.mirrorTheme}
            options={REGION_THEMES.map((x) => [x.id, tr(x.labelKey)])}
            onChange={(v) => setSetting("mirrorTheme", v)}
          />
        </Row>
        {/* A shared session (docs/log/59) is a surface for reading someone else's
            conversation. Letting it take a different theme/background from your own mirror
            makes the colour say which of the two you are looking at. */}
        <Row data-settings-item="display.shared-theme" label={tr("display.shared_theme")}>
          <Choice
            value={s.sharedTheme}
            options={REGION_THEMES.map((x) => [x.id, tr(x.labelKey)])}
            onChange={(v) => setSetting("sharedTheme", v)}
          />
        </Row>
        <p className="muted ds-note">{tr("display.region_theme_note")}</p>
        {showPicker && (
          <>
            <Row data-settings-item="display.per-tenant" label={tr("display.per_tenant")}>
              <OnOff value={s.appearancePerTenant} onChange={(v) => setSetting("appearancePerTenant", v)} />
            </Row>
            <p className="muted ds-note">{tr("display.per_tenant_note")}</p>
          </>
        )}
        <Row data-settings-item="display.shuffle" label={tr("display.shuffle")}>
          <ShuffleControl segClass="seg choice-seg" />
        </Row>
        <p className="muted ds-note">{tr("display.shuffle_note")}</p>
        {/* assistantColor + assistantTheme moved to the Assistant tab (its appearance
            lives with its behavior); every other surface color stays here. */}
        {SURFACE_TARGETS.filter((t) => t.key !== "assistantColor").map((t) => (
          <Row data-settings-item={`display.color.${t.key}`} key={t.key} label={tr(t.longKey)}>
            <SwatchGrid theme={s.theme} value={s[t.key]} onChange={(v) => setSetting(t.key, v)} />
          </Row>
        ))}
      </section>

      {/* The Japanese font applies to every surface from this one place (a unicode-range
          @font-face put at the head of --mono and fontStack). It only routes the characters
          that a Latin font does have but draws half-width (①②③ and the like) to the Japanese
          side, so it sits above the per-surface font choice. The terminal is the one exception
          (see termFontStack in settings.ts). */}
      <section className="ds-group">
        <h4 className="ds-title">{tr("display.cjk_font")}</h4>
        <Row data-settings-item="display.cjk-font" label={tr("display.font")}>
          <ChipChoice
            value={s.cjkFont}
            options={CJK_FONTS.map((f) => [f, FONT_LABEL_KEYS[f] ? tr(FONT_LABEL_KEYS[f]) : f])}
            onChange={(v) => setSetting("cjkFont", String(v))}
          />
        </Row>
        <Row label={tr("display.preview")}>
          <span className="cjk-preview">{tr("display.cjk_font_sample")}</span>
        </Row>
        <p className="muted ds-note">{tr("display.cjk_font_note")}</p>
      </section>

      <section className="ds-group">
        <h4 className="ds-title">{tr("display.terminal")}</h4>
        <Row data-settings-item="display.terminal-font" label={tr("display.font")}>
          <FontSelect value={s.termFont} onChange={(v) => setSetting("termFont", v)} stack={termFontStack} />
        </Row>
        <Row data-settings-item="display.terminal-font-size" label={tr("display.font_size")}>
          <Stepper value={s.termSize} onChange={(v) => setSetting("termSize", v)} />
        </Row>
        <Row data-settings-item="display.terminal-copy-paste" label={tr("display.term_ctrl_cv")}>
          <OnOff value={s.termCtrlCV} onChange={(v) => setSetting("termCtrlCV", v)} />
        </Row>
        <p className="muted ds-note">{tr("display.term_ctrl_cv_note")}</p>
      </section>

      <section className="ds-group">
        <h4 className="ds-title">{tr("display.file_viewer")}</h4>
        <Row data-settings-item="display.viewer-font" label={tr("display.font")}>
          <FontSelect value={s.viewerFont} onChange={(v) => setSetting("viewerFont", v)} />
        </Row>
        <Row data-settings-item="display.viewer-font-size" label={tr("display.font_size")}>
          <Stepper value={s.viewerSize} onChange={(v) => setSetting("viewerSize", v)} />
        </Row>
        <Row data-settings-item="display.tab-width" label={tr("display.tab_width")}>
          <Choice value={s.tabSize} options={[[2, "2"], [4, "4"], [8, "8"]]} onChange={(v) => setSetting("tabSize", v)} />
        </Row>
        <Row data-settings-item="display.line-numbers" label={tr("display.line_numbers")}>
          <OnOff value={s.lineNumbers} onChange={(v) => setSetting("lineNumbers", v)} />
        </Row>
        <Row data-settings-item="display.wrap" label={tr("display.wrap")}>
          <OnOff value={s.wrap} onChange={(v) => setSetting("wrap", v)} />
        </Row>
        <Row data-settings-item="display.minimap" label={tr("display.minimap")}>
          <OnOff value={s.minimap} onChange={(v) => setSetting("minimap", v)} />
        </Row>
      </section>

      <section className="ds-group">
        <h4 className="ds-title">{tr("display.markdown")}</h4>
        <Row data-settings-item="display.markdown-wrap" label={tr("display.markdown_wrap")}>
          <OnOff value={s.markdownCodeWrap} onChange={(v) => setSetting("markdownCodeWrap", v)} />
        </Row>
      </section>

      <section className="ds-group">
        <h4 className="ds-title">{tr("display.session_mirror")}</h4>
        <Row data-settings-item="display.session-font" label={tr("display.font")}>
          <FontSelect value={s.chatFont} onChange={(v) => setSetting("chatFont", v)} fonts={CHAT_FONTS} stack={chatFontStack} />
        </Row>
        <Row data-settings-item="display.session-font-size" label={tr("display.font_size")}>
          <Stepper value={s.chatSize} onChange={(v) => setSetting("chatSize", v)} />
        </Row>
      </section>

      <section className="ds-group">
        <h4 className="ds-title">{tr("display.progress")}</h4>
        <Row data-settings-item="display.nyan-spinner" label={tr("display.nyan_spinner")}>
          <OnOff value={s.nyanSpinner} onChange={(v) => setSetting("nyanSpinner", v)} />
        </Row>
        <p className="muted ds-note">{tr("display.nyan_spinner_note")}</p>
      </section>

      <section className="ds-group">
        <h4 className="ds-title">{tr("display.reader_view")}</h4>
        <Row data-settings-item="display.reader-font" label={tr("display.font")}>
          <FontSelect value={s.readerFont} onChange={(v) => setSetting("readerFont", v)} fonts={READER_FONTS} stack={readerFontStack} />
        </Row>
        <Row data-settings-item="display.reader-font-size" label={tr("display.font_size")}>
          <Stepper value={s.readerSize} onChange={(v) => setSetting("readerSize", v)} />
        </Row>
      </section>

      <section className="ds-group">
        <h4 className="ds-title">{tr("display.file_icons")}</h4>
        <Row data-settings-item="display.icon-set" label={tr("display.icon_set")}>
          <ChipChoice
            value={s.iconSet}
            options={ICON_SETS.map((x) => [x.id, tr(x.labelKey)])}
            onChange={(v) => setSetting("iconSet", v)}
          />
        </Row>
        <Row label={tr("display.preview")}>
          <span className="icon-preview">
            {["main.py", "lib.rs", "App.tsx", "style.css", "Dockerfile", "main.go", "data.json", "README.md"].map((n) => (
              <span key={n} className="icon-preview-item" title={n}>
                <FileIcon name={n} /> {n}
              </span>
            ))}
          </span>
        </Row>
      </section>

      <p className="muted ds-note">
        {tr("display.preview")}: <span style={{ fontFamily: fontStack(s.viewerFont) }}>const x = (a) =&gt; a !== 0;</span>
      </p>
    </div>
  );
}

// Generic font names carry a translated display label; brand names (Source Code Pro …)
// pass through. The stored value stays the raw name so fontStack() keeps matching.
// i18n-exempt-start: keys are the raw font values fontStack matches on (the display label comes from font.*, docs/log/28 §2.4)
const FONT_LABEL_KEYS: Record<string, MsgKey> = {
  "システム等幅": "font.sys_mono",
  "システム": "font.sys",
  "セリフ": "font.serif",
  "明朝": "font.mincho",
  "ゴシック": "font.gothic",
  [CJK_FONT_AUTO]: "font.cjk_auto",
  [CJK_FONT_OFF]: "font.cjk_off",
};
// i18n-exempt-end

// FontSelect lays the choices out horizontally, each rendered in its own font so
// the user can compare them at a glance.
function FontSelect({
  value,
  onChange,
  fonts = CODE_FONTS,
  stack = fontStack,
}: {
  value: string;
  onChange: (v: string) => void;
  fonts?: string[];
  stack?: (f: string) => string;
}) {
  const tr = useT();
  return (
    <div className="font-choices">
      {fonts.map((f) => (
        <button
          key={f}
          type="button"
          className={"font-chip" + (f === value ? " font-chip--active" : "")}
          style={{ fontFamily: stack(f) }}
          onClick={() => onChange(f)}
        >
          {FONT_LABEL_KEYS[f] ? tr(FONT_LABEL_KEYS[f]) : f}
        </button>
      ))}
    </div>
  );
}

// ChipChoice lays the options out as wrapping chips (same as FontSelect) so a long
// list doesn't overflow off-screen on a phone, unlike the single-row segmented Choice.
function ChipChoice<T>({ value, options, onChange }: ChoiceProps<T>) {
  return (
    <div className="font-choices">
      {options.map(([v, label]) => (
        <button
          key={String(v)}
          type="button"
          className={"font-chip" + (v === value ? " font-chip--active" : "")}
          onClick={() => onChange(v)}
        >
          {label}
        </button>
      ))}
    </div>
  );
}

// Stepper keeps font size button-driven but allows any size in range.
// The range is shared with lib/viewFont.ts, so the Alt+= / Alt+- shortcuts stop at the same
// bounds.
function Stepper({
  value,
  onChange,
  min = FONT_MIN,
  max = FONT_MAX,
}: {
  value: number;
  onChange: (v: number) => void;
  min?: number;
  max?: number;
}) {
  const tr = useT();
  const set = (n: number) => onChange(Math.min(max, Math.max(min, n)));
  return (
    <div className="stepper">
      <button type="button" onClick={() => set(value - 1)} disabled={value <= min} aria-label={tr("display.smaller")}>
        −
      </button>
      <span className="stepper-val">{value}px</span>
      <button type="button" onClick={() => set(value + 1)} disabled={value >= max} aria-label={tr("display.larger")}>
        ＋
      </button>
    </div>
  );
}

// timeZoneNames — every IANA zone this browser knows. Older engines lack supportedValuesOf, so the
// list degrades to UTC plus the browser's own zone rather than throwing.
function timeZoneNames(): string[] {
  try {
    const f = (Intl as unknown as { supportedValuesOf?: (k: string) => string[] }).supportedValuesOf;
    const names = f ? f("timeZone") : [];
    // supportedValuesOf omits "UTC" on common engines, yet it is the zone most often pinned.
    if (names.length > 0) return names.includes("UTC") ? names : ["UTC", ...names];
  } catch {
    /* fall through */
  }
  return Array.from(new Set(["UTC", browserTimeZone()]));
}

// TimeZoneSelect — "follow the browser" is its own stored value ("auto"), never a copy of today's
// zone. A stored name this browser does not know is listed as-is so the control shows the truth.
function TimeZoneSelect({ value, onChange }: { value: string; onChange: (v: string) => void }) {
  const tr = useT();
  const names = timeZoneNames();
  const extra = value !== FORMAT_AUTO && !names.includes(value);
  return (
    <select aria-label={tr("settings.time_zone")} value={value} onChange={(e) => onChange(e.target.value)}>
      <option value={FORMAT_AUTO}>
        {tr("settings.time_zone_auto")} ({tr("settings.time_zone_current", { zone: browserTimeZone() })})
      </option>
      {extra && <option value={value}>{value}{isValidTimeZone(value) ? "" : " ?"}</option>}
      {names.map((n) => (
        <option key={n} value={n}>
          {n}
        </option>
      ))}
    </select>
  );
}
