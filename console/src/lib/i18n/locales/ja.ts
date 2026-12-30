// 日本語カタログ（ソース・正本）の**合成**。実体はドメイン別に ./ja/*.ts へ分かれている。
// キーは他ロケールの網羅チェックの基準になる（en.ts は Record<keyof typeof ja, string>）。
// 値の {name} 等は t() が vars で置換する。docs/log/28-i18n.md。
//
// なぜ分かれているか（ADR 0067 決定 4）。分割前はここが 4,700 行の 1 ファイルで、文言を
// 足す作業はフロントのほぼ全機能で発生する＝**並列セッションが毎回ここで衝突していた**。
// ドメイン別に切っておけば、各セッションは自分のドメインのファイルにだけ追記する。
//
// ⚠️ このファイルには**キーを 1 つも書かない**。ここに書くと、また全員が触る 1 ファイルに戻る。
// 新しいドメインを足すときだけ import と spread を 1 行ずつ増やす。
// ⚠️ キーの接頭辞とドメインの対応は各ファイル冒頭の「キー接頭辞」に書いてある。既存の
// 接頭辞は必ずその所属ファイルへ足すこと（同じキーが 2 ファイルに在ると後勝ちで無言に化ける）。
import { admin } from "./ja/admin.ts";
import { aiassist } from "./ja/aiassist.ts";
import { assistant } from "./ja/assistant.ts";
import { chat } from "./ja/chat.ts";
import { common } from "./ja/common.ts";
import { engineadmin } from "./ja/engineadmin.ts";
import { engines } from "./ja/engines.ts";
import { errors } from "./ja/errors.ts";
import { fleetgraph } from "./ja/fleetgraph.ts";
import { gallery } from "./ja/gallery.ts";
import { imggen } from "./ja/imggen.ts";
import { projects } from "./ja/projects.ts";
import { limits } from "./ja/limits.ts";
import { inbox } from "./ja/inbox.ts";
import { memo } from "./ja/memo.ts";
import { memory } from "./ja/memory.ts";
import { mirror } from "./ja/mirror.ts";
import { notifications } from "./ja/notifications.ts";
import { ops } from "./ja/ops.ts";
import { repos } from "./ja/repos.ts";
import { schedules } from "./ja/schedules.ts";
import { sessions } from "./ja/sessions.ts";
import { settings } from "./ja/settings.ts";
import { settingsitems } from "./ja/settingsitems.ts";
import { sharing } from "./ja/sharing.ts";
import { tools } from "./ja/tools.ts";
import { usage } from "./ja/usage.ts";
import { viewer } from "./ja/viewer.ts";
import { workitems } from "./ja/workitems.ts";

export const ja = {
  ...common,
  ...errors,
  ...settings,
  ...settingsitems,
  ...tools,
  ...memory,
  ...assistant,
  ...aiassist,
  ...sessions,
  ...mirror,
  ...chat,
  ...repos,
  ...viewer,
  ...admin,
  ...engineadmin,
  ...ops,
  ...usage,
  ...notifications,
  ...workitems,
  ...limits,
  ...sharing,
  ...schedules,
  ...memo,
  ...gallery,
  ...imggen,
  ...projects,
  ...engines,
  ...fleetgraph,
  ...inbox,
};
