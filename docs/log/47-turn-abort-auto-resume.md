# 47. 中断ターンの検知と自動再開

決定は [ADR0030](../decisions/0030-turn-abort-auto-resume.ja.md)。

## 1. 何が壊れていたか

claude の TUI セッションで API エラーがターンを切ると **Stop フックが鳴らない**。
その結果 `working → idle` の遷移が記録されず、ペインだけが待機プロンプトに戻る。

> この前提はエラーの種類による。利用上限の 429 では claude はターンを完了として畳み、
> Stop も鳴らす — そこには別の穴があった。§4-5 を参照。

後始末をしていたペインベースの自己修復（`driveState` / `WireLive`）は、
`state != "idle"` かつペインが待機プロンプトなら `status.Remove(sid)` を呼ぶだけで、
`recordSessionNotification` を通らなかった。よって:

- 応答あり通知が出ない
- docs/30 の完了報告が飛ばない（arm が未消費のまま残る）
- Console 上はただの「入力待ち」— 利用者が気づくまで作業が止まる

### 実測（2026-07-26, セッション ssiw5kb）

| 時刻 (JST) | 出来事 |
|---|---|
| 22:58:39 | セッション起動（worktree `agent-fleet@wip-sz3wiph`、報告先 arm 済み） |
| 23:02:57 | 4分17秒のターン中に `API Error: Connection closed mid-response.`／`turn_duration` が最終レコード |
| 直後のポーリング | 自己修復が発火 → `session-status/<sid>.json` 消失 |
| 〜23:24 | 通知 0 件・報告 0 件。`session-report/ssiw5kb.json` は `armed:true` のまま |

`session-exit/ssiw5kb.json` は起動時ベースライン `{}` のままで、プロセスは生存していた
（＝異常終了ではなく「ターンだけが落ちた」）。

## 2. エラーの実分類（フリート全 transcript の `isApiErrorMessage` 16 件）

| 文言 | 件数 | `apiErrorStatus` | 分類 |
|---|---|---|---|
| `API Error: Connection closed mid-response.` | 1 | なし | **retryable** |
| `API Error: Server is temporarily limiting requests (not your usage limit) · Rate limited` | 7 | 429 | **retryable** |
| `You've reached your <model> limit. Run /usage-credits …` | 5 | 429 | **blocked** |
| `Prompt is too long · the request is ~242785 tokens (limit 200000) …` | 3 | 400 | **blocked** |

**ステータスコードだけでは決められない**（429 に両方が同居する）。よって文言を主・
コードを従として判定し、判定不能は blocked に倒す。

> 罠: retryable 側の文言は "(not your **usage limit**)" を含む。素朴な部分一致だと
> 最多の retryable ケースが blocked に落ちるので、`retryableOverrides` を blocked より
> **先に**評価する。回帰テストあり。

### レコード形状

```jsonc
{"type":"assistant","isApiErrorMessage":true,"apiErrorStatus":429,
 "message":{"model":"<synthetic>","content":[{"type":"text","text":"API Error: …"}]}}
```

直後に `system/turn_duration`、以降は再開されるまで実レコード（user/assistant）が続かない。

## 3. 実装

### 3-1. 検知 — `internal/agents/claude/abort.go`

`AbortedTurn(sid) (msg, retryable, ok)` が transcript を末尾から走査する。

- **許可リストで受ける**: `user` / `assistant` 以外（`system` / `file-history-*` /
  `last-prompt` / `custom-title` / `mode` / `permission-mode` / `agent-name` …）は無視。
  除外リストにすると版ごとに増える記帳レコードで壊れるため。
- `isSidechain` はサブエージェントなので本体ターンの終端材料にしない。
- 直近の実レコードが `isApiErrorMessage:true` のときだけ `ok=true`。
  **再開後は末尾が user/assistant に変わるので自然に false へ戻る**（二重報告しない）。

### 3-2. 通知 — 自己修復を seam に載せる

`claude.HealIdle(sid)` が自己修復の後始末を担う:

```
中断ターンあり → agents.MarkTurnEndErr(sid, TurnAborted|TurnFailed, msg)
                 （status に idle を書き、recordSessionNotification を呼ぶ）
それ以外       → status.Remove(sid)（従来どおり無言）
```

`MarkTurnEndErr` は managed driver 用に作った既存 seam。TUI もこれを通すことで
「どの遷移が完了か」の判定は 1 実装のまま。`Remove` ではなく **idle を Persist** する
ので、以降は自己修復条件（`state != "idle"`）を満たさず二度は鳴らない。

差し替え箇所は 2 つ: `internal/agents/claude/claude.go`（WireLive）と
`workspace/agent/agent.go`（driveState の generic 分岐、`normalizeKind` が claude のときのみ）。

### 3-3. 報告 — `StateAborted` / `turn-aborted`

| state | reason | 報告文の主旨 |
|---|---|---|
| `StateAborted` | `turn-aborted` | 再送で直る中断 → **再開させろ** |
| `StateFailed` | `turn-failed` | 原因が解消するまで再送しても同じ → **原因を伝えて相談しろ** |

どちらも kind は `answer-ready`（終端イベント＝arm を消費する）。

### 3-4. 自動再開（アシスタント主導）

報告文に指示を載せ、オペレーターが `send_to_session` で「続けて」を送る。
`send_to_session` は `report_to` を伴うので**再開後の完了報告が再び arm される**。

**送信文の言語**はセッションの直近の出力に合わせるよう指示する。セッション毎の言語
フィールドは無く、日本語で作業中のセッションに英語を送る（逆も）と**以降の応答言語ごと
転ぶ**ため。文面は「中断したので続けてほしい」旨だけにして新しい指示を混ぜない。

**上限**: `maxAutoResumeAttempts = 2`。`session-resume/<name>.json` に連続回数を持ち、
中断報告の配信で加算、クリーンな完了で 0 にリセット。上限超過後の報告文は再開を促さず、
中断が繰り返されている事実を利用者へエスカレーションする。既存の `chatAutoTurnLimit`
（既定 10）が構造的な最終クランプとして併存する。

### 3-5. 設定

設定 > アシスタント「中断時の自動再開」（`assistantAutoResume`、**既定 ON**）。
自動走行と別トグルにした理由は ADR0030 §4。トグルは**報告文の指示だけ**を切り替える
（自動走行と同じ方式）。

## 4. テスト

| 対象 | 内容 |
|---|---|
| `internal/agents/claude/abort_test.go` | 4 分類 + 判定不能、末尾形（記帳レコード後置・再開後・通常完了・空・sidechain）、実コーパスへのドリフト検知（新しい 150 件・`-short` で skip） |
| `session_status_test.go` | `StateAborted` → answer-ready/turn-aborted、`previous` が working/空の両方で発火、question からは発火しない |
| `chat_report_test.go` | ON/OFF/上限超過の文面（言語指示・破壊的操作ガードを含む）、再開カウンタの加算・リセット・セッション独立 |
| Console | 設定既定値・typecheck・i18n 裸和文 lint |

## 4-2. 追補（2026-07-30 / sp2qemx）— 検知の入口をレベルへ

実測で 2 つ穴が出た。

**(a) 検知の入口がマーカーに依存していた。** §3-2 の自己修復 seam は
`WireLive` / `liveStateOf` のヒール分岐の中にあり、その分岐は「マーカーが非 idle」かつ
「ペインが待機表示」で守られている。マーカーは誤ヒール（`HealIdle` の
`status.Remove`）で消えることがあり、消えると `LiveState` が既定の idle を返すので
ゲートは二度と開かない。sp2qemx は転写の末尾に
`API Error: Server error mid-response.` を持ちながら、通知も報告も自動再開も発火せず、
指示 1 件が pending のまま宙に浮いた（docs/51 のリコンサイラは「無マーカーは不明」で
正しく待ち続けるので、ここは救われない）。

対処: 中断そのものは**転写の末尾というレベル**に書かれているので、リコンサイラが毎
tick それを直接読む（`claude.AbortInfo` → `reportSignals.Abort`）。マーカーの状態には
一切依存しない。分類はそのまま報告の reason になり、既存の報告文・自動再開カウンタが
そのまま効く。ヒール経路（`HealIdle`）は残る — 先に気付いた方が報告し、配送は台帳の
行が 1 回に畳む。

- 判定規則は `terminalRecord` / `abortFrom` に括り出して純関数版（`abortedTurnFrom`）と
  共有。実装が 2 つに割れると片方だけ版差で腐る。
- 読むのは末尾だけ（`lastLineWhere` = 末尾 512KiB → 見つからなければ全文）。毎 tick 数 MB
  を読み直さないため。
- 中断が末尾にあるときは**転写の鮮度を busy 証拠から下ろす**。その「新しさ」は中断
  レコード自身のもので、進行中の証拠ではない（下ろさないと報告が毎回 90 秒足止めされる）。
  ペイン／サブエージェントの busy は別の事実なので残す＝再開済みなら報告しない。

**(b) `API Error: Server error mid-response.` が blocked に倒れていた。** retryable
コーパスに `internal server error` しか無く、この合成レコードは `apiErrorStatus`
フィールドごと欠けているので 5xx フォールバックにも掛からなかった。`server error` へ
広げた（`blockedMarkers` を先に見る順序は不変なので、利用上限や認証はここで
retryable に化けない）。

## 4-3. 追補（2026-07-31 / s5jjqv4）— 利用上限モーダルが回復経路を塞ぐ

**症状。** 別ユーザーのセッションが約 16 時間「進行中」に貼り付いた。実測は
claude 2.1.220 / model fable、status マーカーは
`{"state":"working","ts":"2026-07-30T18:08:47+09:00"}` のまま一度も書き換わらず、
転写の最終レコードは同 18:08:48 の合成 assistant（`isApiErrorMessage:true` /
`"You've hit your session limit · resets 7:50pm (Asia/Tokyo)"`）で止まっていた。
claude プロセスは `Sl+` / CPU 1.1% で生存（クラッシュでも OOM でもない）。

**真因は §1 と §4-2 の合わせ技ではなく、その回復経路が塞がれること。** 上限でターンが
切れると Stop hook は鳴らない（§1）。それを直すのが「ペインが待機表示なら `HealIdle`」
だが、claude は上限に当たると `/rate-limit-options` のメニューを出して**キー入力待ちで
停止**する。このメニューは `Esc to cancel`（`modalMarkers`）を必ず含み、入力欄のモード
表示フッタごと画面を置き換えるので、`AtIdlePrompt` は**恒久的に** false を返す。
上限リセット時刻（前夜 19:50）が来ても、メニューは人が消すまで消えないので何も進まない。
偶発ではなく、上限に当たれば必ず再現する。

波及は表示だけではない。通知も docs/30 の完了報告も出ず（arm 未消費）、§3-4 の自動再開も
発火せず、`reaper.go` が `working` を busy と数えるため tier1・tier2 とも効かず**コンテナが
起きっぱなしになる**。管理 API（`/api/admin/*`）にはペイン取得も個別 halt も無いので、
運用側から観測も回復もできなかった。

**対処。**

- `tmuxx.AtRateLimitModal` — メニューの**番号付き選択肢行**（`rateLimitOptionRe`）と
  `Enter to confirm` の 2 点一致で判定する。バナー（`You've hit your session limit …`）は
  転写テキストで、メニューを消した後も画面に残るので判定材料にしない（`isCodexUpdateMenu`
  と同じ罠）。行頭アンカーなのは `resumeMenuRe` と同じ理由 — repo 自身の散文に一致させない。
- `WireLive` / `driveState` はこれを `AtIdlePrompt` より**先に**見る。非 idle のときだけ
  `HealIdle` を呼び（メニューは出たままなので、このガードが無いと毎 poll 通知と報告を
  撃ち続ける）、ライブ状態として `agents.StateBlocked` を返す。
- `StateBlocked`（`"blocked"`）は**ライブのワイヤ状態**で、status ストアには書かない。
  `idle` に寄せるとミラー／オペレーター／定時実行が送ったプロンプトが**メニューの選択操作に
  化ける**（`AgentsViewActive` と同じ誤配達クラス）ので、`session_io.go` は
  `rate_limit_modal` で 409 を返して弾く。どちらの選択肢を選ぶかは課金と待ち時間の判断
  なので自動復帰は試みない。
- `reaper.go` は `blocked` を busy に数えない。`question` と違い人が気づくまで何日でも
  続きうる停止で、ターンは既に終わっているため tier2 に停止させても失う作業は無い。
- `blockedMarkers` に `session limit` を追加。`hit your` なので `reached your` に当たらず、
  `session limit` なので `usage limit` にも当たらず、既定の「判定不能は blocked」に落ちて
  **偶然だけ正解していた**。結論が同じでも意図した分類にしておく。

**テスト。** `testdata/footers/modal_rate_limit.txt`（実キャプチャの会話本文をスクラブ
したもの。他セッションの実作業をコーパスに入れない規約は維持）をゴールデンコーパスへ追加し、
`verdict` に `rateLimit` を足して**全フレーム**で固定した — 誤検知すると走っているターンを
「上限で停止」と読むので、false 側の固定が本体。`TestRateLimitModalDismissed` は
「メニューを消したらバナーが残っていても検出は外れ、idle に戻る」を押さえる。

## 4-4. 追補（2026-07-31）— 上限モーダルの自動解除とリセット時刻での自動再開

§4-3 は貼り付きを**読める**ようにしただけで、止まったままなのは変わらなかった（§5 の
積み残し「第 3 クラス」）。ここがそれを実装する。分類は retryable / blocked の 2 値のまま
（`session limit` は blocked のまま — 時刻が来るまで再送しても同じ結果である事実は変わらない）で、
**「いつ解けるか」を別の軸として足す**。

### 4-4-1. ① メニューの自動解除（設定に関わらず行う）

`tmuxx.DismissRateLimitModal(name)`。既定選択が 1（`❯ 1. Stop and wait for limit to reset`）
のときだけ Enter を送り、**ペインをもう一度読んで**メニューが消えたことを確かめる。

- **なぜ自動で押してよいか。** 課金判断を伴うのは 2（管理者へ増枠を依頼）だけで、1 は
  「待つ＝何も買わない」側。一方でメニューが出ている間セッションは注入も通知も報告も
  受け付けられない（§4-3）。よって 1 の確定は**判断の代行ではなく回復**である。
  2 を選びたい利用者はメニューが出ている間に自分で選べる。
- **既定選択が動いていたら触らない**（`rateLimitDefaultRe`）。Enter はカーソル位置を確定
  するので、人が 2 へ動かしかけている画面で押すと**利用者がしていない依頼を送る**。
  ここが自動化の唯一の危険側なので、ガードをテストで固定した。
- 送っただけで成功と見なさない（`send-keys` が 0 を返しても TUI が受けたとは限らない）。
  失敗は 1 エピソードあたり `maxRateLimitDismissTries=3` 回でやめる — 直らない原因
  （人が触っている・TUI の形が変わった）は叩き続けても直らないので、人待ちの blocked に戻す。

### 4-4-2. ② リセット時刻の確定 — `claude.ResetAt`

材料は独立に 2 つあり、**どちらも単独では足りない**:

| 材料 | 得られるもの | 弱点 |
|---|---|---|
| バナー（転写）`resets 7:50pm (Asia/Tokyo)` | そのセッションが実際に当たった窓の**壁時計** | 日付が無い |
| statusline 捕捉 `af-usage.json` の `resets_at` | 曖昧さの無い **epoch** | アカウント単位・5時間窓と週次窓の**どちらに当たったか分からない**・古いことがある |

→ **バナーで窓を選び、epoch で日付を確定する**（一致判定は ±2 分）。epoch が無ければ
バナーの壁時計から、バナーが読めなければ未来の epoch から決める。どちらも無ければ
**仕込まない** — 当てずっぽうの時刻に起こしても、また上限に当たるだけ。

基準時刻は `now` ではなく**中断レコードの時刻**（バナーが書かれた瞬間）。実測のように
メニューが 16 時間放置されたまま発見されると、`now` 基準では過ぎたリセットが「翌日の
同時刻」に化けてまる一日待つ。過去になった時刻は呼び出し側が `now + 2 分` に丸める。

### 4-4-3. ③ 待ち合わせは CP の定時実行に預ける

①でメニューを消すとセッションは普通の入力待ちになるので、リセットまでの数時間で
idle-reaper が WS ごと停止させる（**させてよい** — ターンは終わっている）。プロセス内
タイマーはそこで死ぬので、待ち合わせは停止中も生きている CP に持たせる（docs/38 の
第一原理そのもの）。既存の定時実行をそのまま使う:

```
spec_kind=once / spec=<リセット時刻> / session_mode=reuse / reuse_target=<セッション名>
wake_policy=wake / overlap_policy=skip / missing_target_policy=fail / report=false
```

- `session_mode=reuse`（docs/38 P6）＝**新規セッションではなく止まったそのセッションへ**
  投入する。文脈を引き継げない別セッションを生やしても再開にならないので
  `missing_target_policy=fail`（消えていたら作り直さない）。
- `wake_policy=wake` が WS を起こす。これが「プロセス内タイマーではなく CP」の理由。
- `overlap_policy=skip` — その時刻に人が既に動かしていたら黙って見送る。
- `report=false` — この投入をオペレーター会話へ報告しない（`owner_conv` が空で報告先が
  無い）。再開したターンが終われば「応答あり」通知は通常どおり出る。上限で止まった事実と
  再開予定時刻は、その前段の 失敗報告（turn-failed）に足す（`rateLimitResumeNote`）—
  そうしないとオペレーターは「対処を相談」で止まり、利用者にはあとから勝手に再開したように
  見える。
  - この `report=false` が、2026-08-18 まで**再開ターンのミラーバッジを消していた**:
    Agent 側の由来記録が `report_to != ""` の枝に入っていたため、報告先の無い発火は
    由来ごと捨てられ、「利用上限がリセットされました…」が無印の user ターンとして
    並んでいた（利用者が自分で打ったようにしか見えない）。修正＝由来の記録を報告の
    有無から切り離す（docs/38「完了報告 OFF の発火にバッジが付いていなかった」）。
    バッジは once スケジュールの発火として「定時実行」になる。
- **Agent が MCP 以外から `/internal/schedules` を叩く初めての経路**（`cpScheduleDo` を
  そのまま使う）。owner_conv は空 = 会話に紐付かないので、Console 起動のセッションでも効く
  （§3-4 の自動再開が会話持ちに限られるのとはここが違う）。

### 4-4-4. 状態とループ

`session-rate-limit/<name>.json`（`fstore`、`session-resume` と同じ理由で Meta に相乗り
しない）が 1 エピソード＝「メニューを見てから予約した再開が過ぎるまで」を持つ。
専用ループ `startRateLimitWatch`（1 分刻み）が回す:

- **一覧ポーリング（`wireSession`）に相乗りしない。** 解除も再開も**誰も見ていないとき**に
  効かなければ意味が無く、読み取り経路に副作用を置くと「画面を開いていれば直る」機能になる。
- 順序は **②→①**。①が成功するとメニューは消え、この検知経路は二度と開かない。仕込み
  損ねた場合だけ、状態ファイルを見て後続の tick がリトライする（上限 5 回）。
- 予約時刻＋30 分を過ぎたら、使い切った once スケジュールを削除して状態を畳む
  （残すと Console の一覧に無効な行が溜まり、次の上限で予約されなくなる）。
- 初回検知時に `rate-limit-reached`、再開プロンプトの配達確認が成功した時点に
  `rate-limit-resumed` を Agent の永続 outbox へ各1回だけ書き、通知センターへ届ける。
  予約時刻だけでは「再開」としない（重複発火・対象消失・overlap・配達失敗を誤通知しない）。
  どちらも対象セッションへのリンクを持ち、外部チャット連携の通知グループには含めない。

### 4-4-5. 設定

設定 > エージェント > Claude > 動作設定「利用上限リセット後の自動再開」
（`rateLimitAutoResume`、**既定 ON**）。アシスタント会話に属する設定ではなく、Console
から直接起動した独立セッションを含む全 Claude TUI セッションに適用するため、この配置とする。
このトグルが左右するのは**②③の一回限りの再開予約だけ**で、①の解除は OFF でも行う
（上記の理由）。予約は `spec_kind=once` で繰り返さず、使用後に削除する。

### 4-4-6. テスト

| 対象 | 内容 |
|---|---|
| `internal/tmuxx/footer_corpus_test.go` | 既定選択ガード: 実キャプチャで真、`❯` を 2 行目へ動かしたフレームで偽（＝増枠依頼を選ばない） |
| `internal/agents/claude/ratelimit_test.go` | バナー解析（12am/12pm 境界・分なし・日付つき・TZ 無し・am/pm 無しは読まない）、窓の選択、放置メニューが翌日に化けないこと、材料無しは決めないこと |
| `rate_limit_resume_test.go` | 予約→解除の順序と冪等、解除リトライの上限、設定 OFF でも解除はすること、独立起動／アシスタント起点のどちらにも同じ処理が走ること、検知／配達確認後の通知が各1回だけ出ること、過去のリセットは最短で回すこと、登録失敗のリトライと打ち切り、エピソードの畳み方 |

## 4-5. 追補（2026-08-05 / s6no6jv）— 上限には**メニューを出さない形**がある

§4-3 / §4-4 が相手にしていたのはアカウントの窓（`/rate-limit-options` メニュー）だけだった。
**モデル別の上限は形が違う**: claude はメニューを出さず、1 行の合成レコードを書いて
ターンを**完了として畳み**、普通の入力欄へ戻る。

```
⎿  You've reached your Fable 5 limit. Run /usage-credits to continue or switch models with /model.
✻ Brewed for 18m 56s
```

転写のレコード（実測）— `error` が構造化されているのが重要で、英文言に依存しない材料はここにしかない:

```json
{"type":"assistant","isSidechain":false,"isApiErrorMessage":true,"apiErrorStatus":429,
 "error":"rate_limit","errorDetails":"429 {\"type\":\"error\",\"error\":{\"type\":\"rate_limit_error\", …}}",
 "message":{"content":[{"text":"You've reached your Fable 5 limit. Run /usage-credits …"}]}}
```

### 4-5-1. なぜ全部すり抜けたか

3 つのゲートが順に閉じていた。

| # | 場所 | 条件 | 実際 |
|---|---|---|---|
| 1 | `rateLimitTick` | `ReadPane().RateLimitMenu` | メニューが無い → エピソードが開かない |
| 2 | `WireLive` / `driveState` の `HealIdle` | `state != "idle"` | Stop が先に idle を書く → 素通り |
| 3 | Stop フック経路（`runSessionStatusHook`） | `AbortInfo` を見ない | 素の `idle` ＝ 応答が完了 として通知 |

②の前提「API エラーでターンが落ちると Stop は鳴らない」（§1）は**この 429 では成立しない**。
claude は `turn_duration` を書き、`Brewed for …` を出し、Stop も鳴らす。実測 `s6no6jv`:
中断レコード 14:57:54.99 → ステータス `{"state":"idle","turnEnd":true,"ts":"14:57:56"}`。
Stop が鳴った証拠は pending-text が消えていること（削除するのは `applyPendingPayloads` ＝
フック経路の 1 箇所だけ）。

docs/51 のリコンサイラ（`collectAbortSignal`）だけは転写末尾をレベルで見るので拾えるが、
**arm 済みセッション限定**。Console から利用者が直接起動したセッションには何も出ない。

### 4-5-2. 直し方

**A. Stop の idle を「どう終わったか」に精緻化する** — `turnEndLabel`（`session_status.go`）。
`state=="idle"` のとき `claude.AbortInfo` を見て、中断なら `StateFailed` / `StateAborted` を
`recordSessionNotification` に渡す。理由は excerpt に載せる（managed の `MarkTurnEndErr` と
同じ契約）。他 kind では `AbortInfo` が claude の `ConfigDir` を見るので自然に素通しになる。

**B. エピソードの入口を 2 経路にする** — `rateLimitTick` はペインでメニューを探し、無ければ
転写末尾を `claude.UsageLimitAbort` で見る。`limitMarkers` は `blockedMarkers` の部分集合
（`reached your` / `usage limit` / `session limit`）＝**待てば解ける上限だけ**。プロンプト超過や
認証エラーで「上限に達した」と通知すると、利用者は来ないリセットを待つことになる。
メニューが無い形では `DismissRateLimitModal` は呼ばない（メニューが無いのに Enter を撃つと、
それはそのまま利用者のプロンプト送信になる）。

**C. モデル別上限では捕捉フォールバックを使わない** — `scheduleRateLimitResume` は
`st.Menu == false` のとき `source` がバナー由来でなければ「時刻を決められなかった」と扱う。
§4-4-2 のフォールバック（statusline 捕捉）が答えるのは**アカウントの 5時間 / 週次の窓**で、
モデル別上限は別の窓だから。実測 s6no6jv では上限に当たった時点で 5時間窓 23% / 週次 75%、
フォールバックはその日の 19:30（5時間窓のリセット）を返す — そこで再開しても同じ上限に当たる。

### 4-5-3. statusline からの事前検知はできない

claude 本体が statusLine へ詰める `rate_limits` は `five_hour` と `seven_day` **だけ**（バイナリ内の
構築コードで確認）。スキーマ自体には `seven_day_opus` / `seven_day_sonnet` と
`model_scoped: [{display_name, utilization, resets_at}]`（"Per-model weekly windows"）が存在するが、
statusline 面には出てこない。よって「上限に近づいている」の予告は現状の捕捉からは作れない。

### 4-5-4. 捕捉が死ぬ経路（実測 2026-08-26・第3次）

WS バーの使用量チップが「5時間 0% / リセット 20:50」を出しているのに、実際のアカウントは
14% だった。真因は 2 段。

1. **設定に自分の exe パスを書いていた。** `settings.json` の `statusLine` が
   `/tmp/af-agent statusline --af-capture` になっていた。13:07 に別セッションが
   `go build -o /tmp/af-agent` して起動し（スモーク検証。`HOME` は差し替えたが
   `CLAUDE_CONFIG_DIR` は**継承されたまま**で、隔離したつもりの書き込みが実 `settings.json` に
   落ちた）、13:10 にそのバイナリを削除。以後 claude は毎レンダー statusLine の exec に失敗し、
   捕捉は 6 時間止まった。**設定はバイナリより長生きする**。
2. **窓明けの前送りが、止まった捕捉を「0%」と言い切っていた。** `adjustWindow` は
   `resets_at` を過ぎた捕捉を「窓が明けた＝消費 0」として % を 0 にし、リセット時刻を次の
   境界へ送る。捕捉が生きている限り妥当だが、**捕捉が死んだ場合と区別がつかない** —
   しかも前送りしたリセット時刻は正しく見える（実測でも 20:50 は実際のリセットと一致した）ので、
   利用者にも我々にも「新鮮な 0%」に見えた。唯一の手掛かりは「取得 6時間前」だけだった。

対処:

| 何を | どこ |
|---|---|
| 揮発パス（`/tmp`・`/var/tmp`・`$AF_WS_SCRATCH`）で走るビルドは、他プログラムの設定に**自分のパスを書かない**（インストール先 `/usr/local/bin/workspace-agent` があればそれを書く） | `internal/paths` `ConfigExePath()` |
| 設定に残った死んだパス（消えた／揮発）を張り直す | `ExeUnusable()` ＋ hooks の `repairStatusHookExe`。hooks の設置判定は**内容一致**（`session-status` を含むか）なので、放置すると古いパスが永久に生き残る — 存在確認は別に要る |
| 起動時だけでなく**セッション起動の直前**にも再確認（WS 再起動なしで直る） | `ensureClaudeSettingsWiring`（`session_tmux.go` / `startManagedSession`） |
| 前送りした窓に `stale` を立て、Console は % ではなく `—` を出す。通知の観測値としても送らない（死んだ捕捉が「上限が解放された」に化ける） | `usageWindow.Stale` / `WsBar` `UsageRow` / `usageResetNotify` |

statusLine の payload 自体は claude 2.1.246 でも `rate_limits.{five_hour,seven_day}` を
そのまま運んでいる（delegate で stdin をダンプして実測）。CLI 更新は無関係だった。

### 4-5-5. テスト

| 対象 | 内容 |
|---|---|
| `internal/agents/claude/abort_test.go` | `UsageLimitAbort` が上限だけを拾う（一時的なレート制限・プロンプト超過・認証・接続断・通常完了は偽） |
| `session_status_test.go` | `turnEndLabel` の 4 ケース、および実物の転写を植えた hook 経路で失敗の理由がブリッジ本文に乗ること（修正を外すと落ちることを確認済み） |
| `rate_limit_resume_test.go` | メニュー無しでもエピソードが開き通知が 1 回だけ出ること・キーを送らないこと、時刻の材料（banner / capture）× 形（メニュー有無）の 4 組 |
| `internal/paths/paths_test.go` | 揮発パスで走るバイナリは `ConfigExePath()` でインストール先に振り替わること・インストール先が無ければ自分のパスに戻ること・`ExeUnusable`（消えた／揮発／区切りを跨がない前方一致） |
| `internal/agents/claude/hooks_test.go` | 消えたバイナリを指す自分の hook が張り直されること・利用者の hook（揮発ディレクトリにあっても）は触らないこと・張り直しが `settings.json` を毎回書き換えないこと |
| `internal/agents/claude/usage_test.go` | `statuslineCmd()` が `/tmp` のテストバイナリでなくインストール先を書くこと・前送りした窓に `stale` が立ち、生きている窓には立たないこと |

## 4-6. 追補（2026-08-05）— 再開の一手目を Agent に移す

§3-4 の自動再開は**アシスタント主導**だった（中断 → 完了報告 → オペレーターが
`send_to_session`）。運用してみて 2 つの問題が残った。

**(a) 会話に紐付かないセッションは進まない。** §5 の積み残しそのもの。実測 2026-08-05:
別ワークスペースの `g3-manage@wip-slpgbbo` が `API Error: Stream idle timeout - no chunks
received` で 15 分走ったターンを落とし、通知は出たが誰も再開させないまま止まっていた。
Console から直接起動したセッションには報告先が無い。

**(b) 会話持ちでも、再開のたびにアシスタントのターンが 1 つ走る。** 中断は「利用者が
既に頼んだ作業を走らせ直すだけ」で判断を含まないのに、判断のための LLM を経由していた。
報告 1 ターン＋再開の送信で、中断 1 回あたり往復ぶんのトークンを払う。

### 4-6-1. 決定 — Agent が先に再送し、打ち切ったときだけ報告する

再開の一手目は Agent 自身が送る（§4-4 で利用上限が既に例外としてそうしている形を、
retryable な中断一般へ広げる）。アシスタントは**打ち切りの受け皿**になる。

| | v1（§3-4） | v2（ここ） |
|---|---|---|
| 1〜2 回目の再開 | 報告 → オペレーターが送信 | **Agent が直接送信**（会話の有無に依らず） |
| 上限（2 回）到達 | 報告文が escalation 文言へ | **そこで初めて報告**（同じ escalation 文言） |
| 会話なしセッション | 何も起きない | 同じに再開される |
| 中断 1 回あたりの報告 | 中断報告＋完了報告の 2 通 | 再開が成功すれば**完了報告 1 通だけ** |

ADR0030 §3 が Agent 直送を避けた第一の理由「誰が何を送ったか見えない」は、docs/37/38 の
注入元記録（`recordInjection` → ミラーのバッジ）で解消済み。再開プロンプトは
`auto-resume` として記録され、ミラーで「自動再開」バッジが付く。第二の理由（破壊的操作の
途中で落ちた場合の判断）は、retryable 限定・連続 2 回・トグルの 3 つで抑える。

### 4-6-2. 実装 — `abort_resume.go`

`rate_limit_resume.go` と同型（専用ループ・エピソードのファイル・差し替え可能な副作用）。

- **30 秒刻みの専用ループ**（`startAbortResumeWatch`）。一覧ポーリングに相乗りしない理由は
  §4-4-3 と同じ — 誰も画面を見ていないときに効かなければ意味が無い。母集団のゲートは
  `ListMetas` だけで、出自も会話への紐付けも見ない。
- **エピソード** = `session-abort-resume/<name>.json`。転写の末尾が retryable な中断で
  ある間だけ開いている。末尾が変われば（再開した・利用者が自分で進めた・正常終了）
  **tick が畳む** — これが「クリーンな完了で再試行の予算が戻る」の実装で、別カウンタを
  持たない。
- **バックオフ**: 1 回目は中断から 30 秒、2 回目は前回から 5 分。即時再送しないのは、
  529 / overloaded の原因が消える前に貴重な再試行を捨てないため。
- **送ってよい状態か**は `promptBlocker`（質問・プラン・許可の待ち）とペイン
  （`Idle && !Busy && !RateLimitMenu`）の両方で見る。**busy を弾くのが肝**: 中断レコードは
  末尾に残り続けるので、利用者が既に手で再開していても転写は中断のままに見える。走って
  いるターンへ「続けて」を撃つと割り込みの指示になる。
- **打ち切り**は 3 通り: `capped`（2 回送っても中断が続く）/ `undeliverable`（3 回届か
  なかった）/ `stale`（30 分進んでいない = 保険）。`capped` では `setAutoResumeAttempts`
  で報告側のカウンタを合わせ、配られる報告が既存の「上限に達した」文面
  （`reportKeyTurnAbortedCapped`）になるようにする。

### 4-6-3. 報告の抑止 — 「遅らせる」のであって握り潰さない

リコンサイラ（docs/51）は毎 tick 転写末尾を読む（§4-2）。自動再開が引き受けている間は
そこで**報告を出さない**。

- 判定は `abortResumeHolds(name, abort, now)`。エピソードが開いていれば抑止、
  打ち切り済み・TTL 超過・設定 OFF・blocked な中断では抑止しない。
- エピソードのファイルが**まだ無い**（sweep 前）ときも、中断が新しいうちは抑止する。
  時刻が読めない中断や古い中断で抑止しないのは、watcher が動いていない場合（機能 OFF・
  Agent が旧版・ループが死んだ）に**報告が永久に出なくなる**のを防ぐため。抑止を片道
  切符にしない。
- 抑止は `reportSignals.AbortHeld` として `evalReportEvidence` の入口で効かせる。Abort の
  証拠を落とすだけでは足りない: 中断でも Stop が鳴る形（§4-5）ではマーカーが先に
  idle+turnEnd になるので、**素の完了として誤報告**してしまう。異常終了（`Exit`）だけは
  抑止より強い — プロセスが死んでいるなら再開する相手が居ない。
- **通知センターへの中断通知は従来どおり出す。** 抑えるのは会話への報告＝アシスタントの
  ターンだけ。利用者から見た可視性は下げない。

### 4-6-4. 再開プロンプトは一語

`続けて（自動再開）` / `continue (auto-resume)`。中断は数十秒前の出来事で会話も作業状態も
そのまま残っているので、それ以上の説明は文脈の重複でしかない（§4-4 の上限再開文が長いのは、
数時間後・ワークスペース再起動後に届くからで事情が違う）。括弧を残す理由は 2 つだけ:
注入元の照合が本文の完全一致であること（素の「続けて」だと利用者の入力が自動再開に見える）と、
転写にもミラーにも「これは自己修復であって新しい指示ではない」と残ること。

### 4-6-5. 分類の材料に `error` を足す（§5 の「次の一手」）

中断レコードには claude 自身の機械可読な分類が入っている（実測: `server_error` /
`rate_limit` / `invalid_request`）。判定順を **文言 → `error` → ステータス** にした。

- 文言が主なのは変わらない。それだけが「上限ではない」という否定を表現できる（§2 の罠）。
- `error` を status より先に見るのは、合成レコードでは `apiErrorStatus` ごと欠けることが
  ある一方 `error` は残っているから。
- `rate_limit` は**何も決めない**。429 は利用上限（blocked）と一時的なレート制限
  （retryable）が同居する軸で、どちらかは文言でしか分からない。未知の値も決めない
  （判定不能は blocked のまま）。
- 今回の `Stream idle timeout - no chunks received` は既に `"timeout"` に当たっていたが、
  既知の形として `"stream idle"` を明示し回帰に入れた。claude 2.1.x の内部番犬（既定
  5 分・`CLAUDE_STREAM_IDLE_TIMEOUT_MS` で延長可）がリトライを使い切った形。

### 4-6-6. 設定

設定 > エージェント > Claude > 動作設定「中断したターンの自動再開」
（`claudeAbortAutoResume`、**既定 ON**）。`rateLimitAutoResume` の隣＝アシスタント会話の
有無に依らず全 claude TUI セッションに効く層。OFF にすると中断は従来どおり即座に報告され、
§3-4 の経路（会話を持つセッションだけオペレーター主導で再開）に戻る。

### 4-6-7. テスト

| 対象 | 内容 |
|---|---|
| `abort_resume_test.go` | バックオフ（すぐ撃たない／撃ち直さない）、上限での打ち切りと報告側カウンタの引き渡し、走行中・質問待ち・モーダル・ペイン不可読では送らないこと、届かない試行の打ち切り、抑止条件 7 通り（未 sweep・古い中断・時刻なし・blocked・OFF・進行中・TTL 超過）、末尾が変わったらエピソードを畳むこと、プロンプトが短く素の一語ではないこと |
| `chat_report_reconcile_test.go` | 抑止中は報告しない／マーカー idle でも完了にしない／異常終了は抑止より強い |
| `chat_report_abort_test.go` | 抑止中は 0 通、打ち切りを書いた瞬間に同じ転写のまま 1 通配られること（片道切符でないこと）。既存の中断報告テストは機能 OFF の経路として残す |
| `internal/agents/claude/abort_test.go` | `stream idle timeout` の 2 形、`error` フィールドの分類（未知文言＋server_error / invalid_request / rate_limit / 未知の値、文言が `error` より強いこと） |

### 4-6-8. OpenCode / Codex managed への適用（2026-08-15）

同じ状態機械を managed の OpenCode / Codex にも適用する。元の prompt や
`turn/start` を再送してはいけない。OpenCode は provider error の `isRetryable`、Codex は
`serverOverloaded` / 接続・stream 系の分類と HTTP 5xx を `TurnAborted` に落とし、Agent が
永続化した中断シグナルを 30 秒後の `続けて（自動再開）` に変換する。

- 認証、残高・利用上限、context overflow は `TurnFailed` のままで自動再開しない。
- 通知センターには中断を即時表示し、会話への完了報告だけを再開中は抑止する。
- managed の再開可否は tmux でなく driver の live state が idle かで判定する。
- 成功時はシグナルとエピソードを閉じ、打ち切り時だけ抑止を外して利用者へ渡す。
- 設定値は後方互換のため既存の `claudeAbortAutoResume` を共用する。

## 4-7. 追補（2026-08-07）— 認証切れの見え方（ミラーの失敗ブロック）

中断そのものではなく、**中断が画面でどう見えるか**の穴。実測（2026-08-06 22:12 UTC・
転写コーパス）:

```jsonc
{"type":"assistant","isApiErrorMessage":true,"apiErrorStatus":401,
 "error":"authentication_failed",
 "message":{"model":"<synthetic>","content":[{"type":"text",
   "text":"Please run /login · API Error: 401 OAuth access token has expired. Re-authenticate to continue."}]}}
```

### 4-7-1. 何が起きていたか

1. **ミラーでは失敗が回答に化けていた。** claude パーサ（`internal/agents/claude/transcript.go`）は
   合成レコードの text ブロックを**普通の text part** として出していたので、Console は
   これを通常の回答と同じ吹き出しで描いていた。codex / opencode は同じ失敗を
   `kind:"error"` の part にしており（各 `errors.go`）、Console の `ErrorBlock`
   （`.mirror-error`）が常時展開の赤ブロックで描く — claude だけがこの語彙に乗って
   いなかった。
2. **本文が Console の利用者に効かない。** 「Please run /login」は CLI 向けの指示で、
   Console から見ている利用者の操作ではない。しかも再認証の UI が無く、設定 >
   エージェント の Claude カードは**接続済みのまま**（`claude auth status` は手元の
   資格情報を見るだけで、サーバ側の失効を知らない）。結果、直し方は「切断してみる」
   しか無かった。
3. **`blockedMarkers` が偶然だけ正解していた。** 本文にあるのは "Re-authenticate" で
   "authentication" には当たらない。401 が既定の blocked に落ちて結論は正しかったが、
   意図した分類ではなかった（§4-5 の "session limit" と同じ形の落とし穴）。

### 4-7-2. 直し方

- `internal/agents/claude/errors.go`（新規）— 合成レコードを label / detail / cause に
  正規化し、`kind:"error"` の part と `[error] …` の平坦形を出す。codex / opencode の
  `errors.go` と同じ形。
- `transcript.Part.Cause`（新規・任意）— **なぜ失敗したかの機械可読な軸**。現状の値は
  `"auth"`（＝サインインし直せば直る）だけ。`Info` はエージェント自身のエラー名で版ごと
  に変わるので、Console が文言一致で導線を出さないための軸を分ける。判定は
  `error`（`authentication_failed`）→ 401 → 文言（`run /login` / `re-authenticate` …）の
  順。403 や 400 は入れない — 再認証しても直らない失敗で「再認証しろ」と出すのは、
  来ないリセットを待たせるのと同じ実害。
- Console `ErrorBlock` — `cause="auth"` のときだけ、何が起きたか（表示言語）と
  **設定 > エージェント を開く「再認証する」ボタン**を、原文の上に挟む。原文は証拠と
  してそのまま残す。
- 設定 > エージェント の Claude カード — 接続済み行に **再認証** を追加。claude は
  自分の `.credentials.json` を所有していて「更新だけ」のコマンドを持たないので、
  中身は logout → 同じ OAuth フローの開き直し（＝これまで手で踏んでいた 切断→接続 を
  1 アクションに）。フロー表示を接続状態より先に見るようにしないと、開いたばかりの
  コード貼り付け欄が `api/connections` の再取得までの一瞬だけ隠れる。
- `blockedMarkers` に `re-authenticate` / `run /login`、`blockedErrorKinds` に
  `authentication_failed` を明示。分類の結論は変わらない（blocked のまま＝自動再開
  しない。再ログインするまで再送は無意味）。

### 4-7-3. テスト

| 対象 | 内容 |
|---|---|
| `internal/agents/claude/errors_test.go` | 実測レコードの label/detail/cause/summary/part、認証判定の3入口（`error`・401・文言）、上限/超過/5xx/403 で `cause` が立たないこと、`parseTurn` が text part ではなく error part を出すこと |
| `internal/agents/claude/abort_test.go` | 認証切れ文言と `authentication_failed` が blocked に落ちること（意図した分類として固定） |

## 4-8. 追補（2026-08-14）— 認証切れを**落ちる前に**識別する（状態と送信ガード）

§4-7 で足したのは**事後**の見え方だった: ターンが 401 で死に、転写に合成レコードが残って
初めて「認証切れだった」と分かる。利用者から上がったのはその手前の穴で、症状はこうだった
（スクリーンショット 2 枚・2026-08-14）:

- 端末には起動直後のバナー `⚠ Your login expires in 1 day · run /login to renew`。
- Console のセッションは **入力待ち**。
- なのにミラーへ送ったプロンプトは **反映待ち** のまま動かない（ターンが 1 つも始まらない）。

### 4-8-1. なぜ気づけなかったか

1. **AF はそのバナーを読んでいなかった**（リポジトリ全体に検出コードが無い）。
2. **CLI の警告は当てにならない。** 2.1.231 のバイナリ実測（起動時ヒント
   `id="oauth-expiry-warning"`）:

   ```js
   if (apiProvider !== "firstParty" || !oauthLogin) return null
   if (typeof refreshTokenExpiresAt !== "number") return null
   if (expiresAt > refreshTokenExpiresAt + 3d) return null
   const left = refreshTokenExpiresAt - now
   if (left > 3d || left <= 0) return null        // ← 期限切れ後は null
   return { daysLeft: ceil(left / 1d) }           // 描くのは daysLeft <= 1 のときだけ
   ```

   つまり出るのは**残り1日以下の15秒**だけで、**切れた後の TUI には何の痕跡も残らない**。
3. **`claude auth status` は期限を返さない**（`--json` / `--text` とも
   `loggedIn/authMethod/apiProvider/email/orgId/orgName/subscriptionType` のみ・実測）。
   §4-7 で書いた「カードの状態表示を根拠にするな」の続きで、期限という軸がそもそも無かった。
4. **入力待ちのまま送信を受けてしまう。** TUI は文字も Enter も受け取るのでミラー側は成功に
   見え、残るのは反映待ちの吹き出しだけ（`pendingEcho` は「送信後に来たエラーターン」で解決
   するが、ターンが 1 つも生まれないこの経路では永久に解決しない）。

### 4-8-2. 直し方 — 資格情報の 2 つの epoch を材料にする

判定材料は claude 自身が見ているのと同じ 2 つ（`$CLAUDE_CONFIG_DIR/.credentials.json`）。
**トークン本体は読まない**（値をログにも DTO にも載せない — 出すのは時刻と真偽だけ）:

| フィールド | 実測 | 意味 |
|---|---|---|
| `claudeAiOauth.expiresAt` | 約8時間 | アクセストークンの期限。refresh で伸びる |
| `claudeAiOauth.refreshTokenExpiresAt` | 約30日 | **サインインし直す期限**。これが切れたらもう伸ばせない |

- `internal/agents/claude/authexpiry.go`（新規）— `Dead`（＝**両方**過ぎた＝確実にターンを
  開始できない）と `Soon`（更新期限まで3日以内）を分ける。**片方（refresh）だけ切れた状態を
  Dead と呼ばない**のは、最後のアクセストークンでまだ数時間動くから — 動いているセッションの
  送信を断つのは誤検知の中で一番高くつく。判断しない（`Known=false`）のは、環境変数トークン
  運転（`CLAUDE_CODE_OAUTH_TOKEN` / `ANTHROPIC_API_KEY`）・`refreshTokenExpiresAt` 欠落・
  `expiresAt > refresh + 3d`（CLI の null 条件そのまま）。読みは stat（パス+mtime+サイズ）で
  キャッシュ — 一覧ポーリング × セッション数で読まれるが、再認証直後に古い判定が残らない。
- **live 状態 `agents.StateAuth`（"auth"）**（新規）— `StateBlocked` と同じ「live 限定・status
  ストアに書かない」種類だが別の値にする。利用者に促す次の一手が正反対だから: 上限は「待て」、
  認証切れは「今すぐ再認証しろ」。`WireLive`（一覧）と `driveState`（ミラー/チャット）の両方で
  同じ判定を行う（片側だけだとバッジと本文が食い違う）。上限メニューと同じく、走っていた
  ことになっているターンは `HealIdle` で畳んでから名乗る（401 では Stop hook が鳴らない）。
- **送信ガード** — `promptBlocker` が claude の認証切れを `auth_expired` (409) で断る。ミラーは
  楽観 echo を消し、下書きを戻し、理由をトーストする（＝反映待ちの吹き出しが残らない）。
  キー操作（`{keys}`/`{seq}`）は塞がない — ペインで `/login` を踏むのは正当な回復手段。
- **接続カード** — `GET /connections` の claude に `expires_at` / `expired` / `days_left` を
  追加。期限切れなら状態ピルは緑の「接続済み」にせず「認証切れ」、3日以内なら「あとN日で
  期限切れ」を隣の **再認証** ボタンと並べて出す。

### 4-8-3. テスト

| 対象 | 内容 |
|---|---|
| `internal/agents/claude/authexpiry_test.go` | 分類（通常/残り1日/残り3日/refresh切れ・access生存/両方切れ/envトークン/サブスクの形でない）、材料欠落は「分からない」であること、ファイル経由の読みと再認証直後にキャッシュが張り付かないこと |
| `session_auth_expiry_state_test.go` | 待機プロンプトのペインでも `driveState` が `auth` を返し working マーカーが畳まれること、生きた資格情報では変わらないこと、`promptBlocker` が `auth_expired` で断ること／断たないこと |
| `console/src/lib/sessionview.test.ts` | 認証切れが idle とも blocked とも別のチップになること |

## 4-9. 追補（2026-08-19）— 上限で止まったセッションが「入力待ち」に見える

利用者報告:「5時間枠などの利用制限に到達したセッションが**入力待ち**になっている。
これを制限解除待ちなどにできないか」。

これは §4-3 の貼り付き（進行中のまま）とは逆側の穴で、**§4-4 と §4-5 を入れた結果として
生まれた**もの。上限モーダルは自動解除され（§4-4 ①）、モデル別上限はそもそもメニューを
出さない（§4-5）ので、どちらの形でもペインは待機プロンプトへ戻る。状態は `idle` になり、
一覧・チャット・ミラーのチップは **入力待ち**＝「正常にターンを終えたセッション」と
区別が付かなくなる。画面から消えていたのは 2 つ:

- **なぜ止まっているのか** — 上限でターンが切れた事実（通知は出るが、一覧の行は何も言わない）
- **いつ動くのか** — §4-4 で予約済みの自動再開時刻（§5 の積み残しに挙げていたもの）

### 4-9-1. 直し方 — 第3の live 状態 `agents.StateLimited`（"limited"）

`StateBlocked` / `StateAuth` と同じ「**live 限定・status ストアに書かない**」種類の値を足す。
3 つを分けるのは、利用者に促す次の一手が違うから: blocked は「ペインで選べ（人が消すまで
動かない）」、auth は「今すぐ再認証しろ（待っても直らない）」、limited は「待て（時刻が来れば
自分で動く）」。

- **判定は 2 つの材料を重ねる**（`rateLimitWaiting`・`rate_limit_resume.go`）:
  ① `session-rate-limit/<name>.json` にエピソードが開いていること、② 転写の末尾がまだ上限で
  切れたターンであること（`claude.UsageLimitAbort`）。片方だけではどちらも嘘をつく —
  ①だけだと利用者がモデルを切り替えて働き始めても待ちを名乗り続け、②だけだと**上限とは
  無縁の claude セッション全部の転写末尾を一覧ポーリングのたびに読む**ことになる。滅多に
  起きない事象の検出を常時コストにしないため、安い状態ファイルで刈ってから転写を見る。
- **消えることを知る別経路は要らない**。上限が解けて次のターンが走れば転写の末尾が変わり、
  次の poll が普通の状態を返す（`StateBlocked` と同じ設計）。
- **読み替えは `wireSession`（一覧）と `driveState`（チャット/ミラー）の両方**。片側だけだと
  バッジと本文が食い違い、どちらが本当か利用者には分からない。エピソードの持ち主が
  package main なので、claude の `WireLive` の中ではなくこの 2 か所で被せる。
- **送信は塞がない**。blocked と違いペインは文字を受け付けるし、モデル別上限の復旧手段
  （`/model` 切替・`/usage-credits`）はそのセッションへの入力そのもの。`promptBlocker` は
  status ストアを見るので、この状態を書かない限り自然にそうなる。
- **再開時刻は表示専用の DTO で運ぶ** — `rateLimitResumeAt`（RFC3339）を Agent の
  `session.Session` → CP の `sessionWire` → Console まで通す。空 = 予約なし（自動再開 OFF・
  時刻を決める材料が無い・モデル別上限 §4-5）で、そのときは時刻なしのチップに落ちる。
  **CP の中継 struct への追加漏れは silent drop** になる（同ファイルの Title / Driver の前科）。
- **codex managed の `usageLimitExceeded` も blocked から limited へ**。あちらには消すべき
  メニューが無く、待てば窓が開く側なのに「操作が必要」と言っていた。
- **reaper（CP）は `limited` を idle と同じに扱う**（tier1 のセッション halt 対象に含める）。
  ターンは終わっていて、待ち合わせは定時実行が持っている（`wake_policy=wake` で起こしてから
  届く）ので畳んでよい — 数時間の待ちでコンテナを起こし続けるのが §4-3 の実害そのものだった。
  `busy`（working / question）には**入れない**。
- **チップ**（`console/src/lib/sessionview.ts`）: 「制限解除待ち · 19:50」／予約が無ければ
  「制限解除待ち」。時刻はその日なら `HH:MM`、別の日なら `MM/DD HH:MM`（週次の窓は数日先に
  落ちうるので、時刻だけだと「あと数分」に読める）。色は question 系を借りて行で読めるように
  しつつ、`limited` クラスで太字だけ戻す — 未回答の質問と同じ強さで並ぶと、本当に対応が要る
  行がその中に埋もれる。

### 4-9-2. 影響（意図した副作用）

`working → idle` の遷移で出していたブラウザ通知「回答が返ってきました」は、上限で切れた
ターンでは**出なくなる**（遷移先が `limited` になるため）。元々この通知は嘘で、正しい事実は
§4-4 の `rate-limit-reached` として通知センターに出ている。同じ理由で、メモの送信先候補
（「入力待ち」のセッション）からも外れる。

### 4-9-3. テスト

| 対象 | 内容 |
|---|---|
| `session_rate_limit_wire_test.go` | エピソード＋転写が上限のときだけ `wireSession` / `driveState` が `limited` を返すこと、再開時刻が載ること、転写が先へ進んだら名乗らないこと、終わったエピソードでは名乗らないこと、**エピソードが無いセッションでは転写を読まないこと**、停止中は 停止中 のままであること |
| `internal/agents/codex/driver_test.go` | managed の `usageLimitExceeded` が `limited` になること（上限以外のエラーは idle のまま） |
| `console/src/lib/sessionview.test.ts` | 制限解除待ちが 入力待ち とも 上限で停止 とも別のチップになること、予約時刻の有無での落とし方、`resumeClock` の当日/別日/壊れた値 |

## 4-10. 追補（2026-08-20）— 上限には**待っても解けない形**がある（支出・残高）

利用者報告（スクリーンショット）: ミラーに出た中断ブロックが

```
エラーで終了  rate_limit (HTTP 429)
You've hit your org's monthly spend limit · run /usage-credits to raise it,
or visit claude.ai/admin-settings/usage
```

で、§4-9 の 制限解除待ち にも該当せず、行は 入力待ち のままだった。

**穴は 2 つあった。** どちらもマーカーの取りこぼしで、既定の blocked に落ちて
**分類だけが偶然正しかった**（コメントが繰り返し警告している型）。フリートの実転写から
実測した文言は次のとおり（`isApiErrorMessage:true` / `apiErrorStatus:429` /
`error:"rate_limit"`）:

| 文言（実測） | 種別 | 直前の扱い |
|---|---|---|
| `You've hit your session limit · resets 7:50pm (Asia/Tokyo)` | 窓（5時間） | エピソードを開く（§4-4） |
| `You've reached your Fable 5 limit. Run /usage-credits …` | 窓（モデル別） | エピソードを開く（§4-5・予約はしない） |
| `You've hit your weekly limit · resets 9am (Asia/Tokyo)` | 窓（週次） | **どのマーカーにも当たらず素通り** |
| `You've hit your org's monthly spend limit · run /usage-credits to raise it …` | **支出** | **同上。窓と混ぜてもいけない** |

### 4-10-1. 種別 — `claude.LimitKind`（window / spend）

`UsageLimitAbort` が真偽ではなく**種別**を返すようにした。同じ 429・同じ
`error:"rate_limit"` で届くのでコードでは分けられず、文言だけが材料になる。

- `spendMarkers` = `spend limit` / `credit balance`。**`/usage-credits` は材料にしない** —
  モデル別の窓の上限も同じコマンドを案内するので、両方に当たって窓まで「増枠が必要」に化ける。
- 支出側を**先に**見る。両方に読める文言が来たとき、待てば解ける側に倒すのが一番高い誤り
  （利用者は来ないリセットを待ち、自動再開は同じ 429 を踏み続ける）。逆向きの誤りは、
  待てば直るものを人が見に来るだけで済む。
- `limitMarkers` に `weekly limit`、`blockedMarkers` に `weekly limit` / `spend limit` を追加。

### 4-10-2. 支出の上限は「待てば解ける」機械にかけない

- **予約しない**（`scheduleRateLimitResume` を通さない）。時刻の問題ではないので、いつ起こしても
  同じ 429 を踏む。
- **`rate-limit-reached` 通知も出さない。** 文言（「利用上限に達しました」）が待てば解ける前提で、
  この形では嘘になる。利用者には**ターンが失敗した通知と報告**が、原文（`…monthly spend limit ·
  run /usage-credits…`）ごと既に届いている。af が足せるのは一覧で見て分かる状態までで、
  そこを二重に鳴らす価値は無い。
- **エピソードは時刻で畳まない。** 窓のエピソードは予約時刻＋猶予（無ければ 12時間 TTL）で
  畳むが、支出の上限は増枠されるまで続く — TTL で消すと**事実より先にチップが消える**。
  畳むのは「生きているセッションの転写の末尾がもう上限ではない」ときだけ
  （`rateLimitFollowUp` の唯一の終了条件）。停止中は残す（再開しても同じ上限のままかもしれない）。

### 4-10-3. 状態 `agents.StateSpendLimit`（"spend_limit"）

live 限定・status ストアに書かない 4 つ目の状態（blocked / auth / limited と同型）。
チップは **「残高上限 — 増枠が必要」**、色は blocked / auth と同じ注意色（人が今やる側）。
`limited` の落ち着いた見え方（太字なし・時刻つき）とは意図的に分ける。表示の種別は
エピソードファイルの記録ではなく**転写から毎回引き直す** — 増枠されて今度は窓の上限に
当たった、のような遷移でも表示が追随する。CP の reaper は `limited` と同様に tier1 の
idle 掃除の対象に含める（`reapableIdle`）。

### 4-10-4. 週次の窓はバナー単独で予約しない

`resets 9am` は壁時計しか書かないので「今日か明日の 9時」としか読めないが、週次の
リセットは数日先にあり得る。明日の 9時に起こすと同じ 429 を踏み、そのたびに新しい
エピソードが予約を引き直す＝**本当のリセットまで毎日 1 ターンずつ焼く**。よって週次の
バナーは、捕捉（statusline の `resets_at`）と**壁時計が一致した**ときだけ答える（日付は
捕捉が決める）。既存の一致判定は「同じ瞬間か」なので数日先には当たらない — 週次だけは
時:分で突き合わせ、捕捉の新しい方（＝週次窓）から見る。

### 4-10-5. テスト

| 対象 | 内容 |
|---|---|
| `internal/agents/claude/abort_test.go` | 実測 5 文言の種別（5時間・モデル別・週次＝window／組織の月次支出・残高不足＝spend）と、上限でないもの（一時的レート制限・プロンプト超過・認証・接続断・通常完了） |
| `internal/agents/claude/ratelimit_test.go` | 週次はバナー単独では決めないこと、捕捉と壁時計が一致すれば数日先でも答えること |
| `rate_limit_resume_test.go` | 支出では予約も解除も通知もしないこと、エピソードが TTL で畳まれないこと、停止中は残し生存中の解消でだけ畳むこと |
| `session_rate_limit_wire_test.go` | `spend_limit` が一覧と本文の両方で出ること、再開時刻を出さないこと、種別が転写から引き直されること |
| `console/src/lib/sessionview.test.ts` | 残高上限が 制限解除待ち とも 入力待ち とも別のチップになること |

## 4-11. 追補（2026-09-08）— 再認証したのに「再認証する」のまま／その後も止まったまま

利用者報告（スクリーンショット付き）:「再認証のエラーが出たとき、再認証した後、
**再認証済みに変化してほしい**」「また、**自動的に再開してほしい**」。

§4-7 で失敗ブロックに「再認証する」の導線を、§4-8 で事前検知と送信ガードを入れたが、
**その後**を誰も見ていなかった。

1. **カードは永久に「再認証する」を出し続ける。** 転写は追記されるだけで書き換わらない
   ので、利用者が設定 > エージェント で再認証して戻ってきても、会話の末尾には赤いブロックと
   「再認証する」ボタンが残ったまま。**直したのに効いていないように見える**。
2. **セッションは死んだところで止まったまま。** 認証切れは blocked ＝ 再送しても同じ
   なので §4-6 の自動再開は正しく手を出さない。しかし**再認証の後は話が別**で、そこから
   先は「続けて」と打てば進む。つまり §4-6 が消したはずの往復（人が手で「続けて」と打つ）
   が、この経路にだけ残っていた。

### 4-11-1. 判定材料 — 「今のログインがそのターンより後に書かれた」

**`claude.AuthOKAt()`**（`authexpiry.go`）＝ `.credentials.json` の **mtime**。ただし
`Expiry.Known && !Dead(now)` のときだけ返し、それ以外はゼロ（＝判定材料が無い）。

★ **「今ログインが有効か」を材料にしてはいけない。** この失敗はサーバ側の失効であることが
多く、**失効しても手元のファイルは健全なまま**（§4-7 / §4-8 の実測どおり `claude auth
status` は手元しか見ない）。だから「有効か」は最初のティックから true で、**あらゆる認証
失敗をその場で「解決済み」と言ってしまう**。偽装できないのは *いつ書かれたか* の方で、
ファイルを書き直すのはサインインし直したときか、リフレッシュが**成功した**とき — 後者も
「ログインは生きている」という同じくらい良い証拠なので、どちらでもよい。

判定はこの一本だけにし、**画面と自動再開の両方が同じ 2 値を比べる**:

```
renewed := AuthOKAt() > 失敗したターンの時刻
```

これを分けると、「カードは直ったと言っているのにセッションは止まったまま」／その逆、
という食い違いが必ず出る。

### 4-11-2. 画面 — 同じカードが「再認証済み」に変わる

- `session.Session.authOkAt`（Agent → CP → Console・表示専用）。**時刻**を運ぶのであって
  真偽ではない。真偽だと過去のターンの失敗が解決済みかを答えられない（上記）。
  停止中のセッションでも送る — 認証切れで死んだセッションのミラーこそ、利用者が
  「効いたか」を見に来る場所。
- `TranscriptCaps.authOkAt` → `authResolved(authOkAt, turn.endTs || turn.ts)`
  （`turnTime.ts`）→ `ErrorBlock resolved`。**片方でも欠けたら false ＝ 導線を出したまま**
  にする。空振りは「直っている設定カードを一度見に行かせる」だけだが、逆は「壊れた
  ログインを直ったと言う」。
- 解決後は**ボタンを出さない**。設定 > エージェント を開いても接続済みのカードがあるだけ
  で、押した人には「これも効かなかった」と読める。失敗そのものは赤いまま（実際に起きた
  こと）で、その下の行だけが緑になる。

### 4-11-3. 自動再開 — `auth_resume.go`（人を待つ側の時計）

`abort_resume.go` と同型だが**待つ相手が違う**: あちらは秒で解ける故障、こちらは人。

- 入口は `claude.AuthAbort(sid)` ＝ **`Abort.Auth`**（`abortFrom` が
  `apiError.isAuth()` で立てる。§4-7 で `cause="auth"` を決めているのと**同じ分類器**）。
  blocked の部分集合で、「待っても解けないが**人の操作**では解ける」のはこれだけ。
- スイープは `abortResumeTick` に相乗り（`authResumeStep`）。転写末尾の読みは
  セッション×スイープで 1 回のままにする。
- **待ちは無期限。TTL は 14 日**。金曜の夜に切れたログインは月曜に更新される — 週末で
  諦めると、この機能が存在する理由そのものの場面を落とす（`abortResumeEpisodeTTL` の
  30 分をそのまま使ってはいけない）。
- 更新を見てから `authResumeSettle`（15 秒）待つ。claude はサインインの途中で
  `.credentials.json` を書くし、ペインがまだ `/login` の最中のこともある。
- 送信可否は `abortResumeReady`（＝`promptBlocker` と ペイン）を再利用。資格情報が死んで
  いる間は `promptBlocker` が `auth` を返して弾くので、**二重に守られている**。
- 再開プロンプトは §4-6-4 と同じ「続けて（自動再開）」— ミラーの 自動再開 バッジに乗る。
- 設定は `claudeAbortAutoResume`（§4-6-6）を共用。**新しいトグルを足していない**: 利用者
  から見て「claude の中断ターンの自動再開」の一種であり、片方だけ切りたいという要望も
  実例も無い。
- 打ち切りは capped（更新後のログインでも同じ認証エラー＝そのログインでは直らない）/
  undeliverable（人がペインを使っている）/ stale。
- **報告は抑止しない**（`AbortResumeHolds` は `Retryable` 限定のまま）。認証切れは何時間も
  何日も続きうるので、その間報告を握るのは §4-6-3 の「遅らせるだけ」の前提から外れる。

### 4-11-4. テスト

| 対象 | 内容 |
|---|---|
| `internal/agents/claude/abort_test.go` | `Abort.Auth` — 実測の 401、文言が未知でも `error` だけで立つこと、上限・プロンプト超過（blocked だが auth でない）、retryable では立たないこと |
| `internal/agents/claude/authexpiry_test.go` | `AuthOKAt` — 資格情報無し／期限切れ／環境トークンでゼロ、書き直しで時刻が進むこと |
| `internal/sessionx/auth_resume_test.go` | 更新前は 24 時間経っても送らないこと、更新＋settle で 1 回だけ送ること、capped / undeliverable、末尾が動けばエピソードが閉じること、retryable には手を出さないこと |
| `console/src/features/mirror/turnTime.test.ts` | `authResolved` — 新しい／古い／同時刻、欠損・壊れた時刻は false、局所オフセットと Z の比較 |
| `console/src/features/mirror/transcript/TranscriptView.dom.test.tsx` | 古いログインではボタンが出て、新しいログインではボタンが消え「再認証済み」が出ること。認証以外の失敗は変わらないこと |
| `control-plane/session_wire_test.go` | 中継で `authOkAt` が落ちないこと |

★**逆側の固定（誤検知）が本体**: `authResumeRenewed` を `true` 固定にすると
`TestAuthResumeWaitsForRenewal` と `TestAuthResumeSendsOnceRenewed` が赤くなることを
確認してから commit した（「0 件」「緑」は先に道具を疑う）。

## 4-12. 追補（2026-09-14 / s4qxfmt）— codex managed も上限リセットで自動再開する

利用者報告: **codex のセッション 3 本が「制限解除待ち」のまま、定時実行の一覧に予約が 1 件も
無い**。読んでみると壊れていたのではなく、**そもそも claude にしか入っていなかった**。

- `rateLimitTick` の先頭が `if NormalizeKind(m.Kind) != session.KindClaude { continue }`。
  予約を作る経路はここ 1 本しか無いので、codex はエピソードすら開かない。
- それでもチップが「制限解除待ち」と出るのは**別経路**だから — §4-9 で足した
  `codex.IsRateLimited`（managed ハンドルの直近ターンの `usageLimitExceeded`）は、その場の
  ターンエラーを読むだけでエピソードも時刻も持たない。だから**時刻なしのチップ**になる。
  表示だけ先に揃えて中身を揃えていなかった、という取り残し。

### 4-12-1. 種別ごとに違うのは 2 つの問いだけ

エピソードの状態機械・通知・リトライ・畳み方は claude 固有の要素を何も含んでいなかったので、
**種別で分けるのは次の 2 つだけ**にして残りは共有する。

| 問い | claude | codex managed |
|---|---|---|
| いま上限で止まっているか（`atUsageLimit`） | ペインのメニュー＋転写末尾（`UsageLimitAbort`） | ハンドルの直近ターンエラー（`IsRateLimited`・ファイルを開かない） |
| いつ解けるか（`usageLimitResetAt`） | バナー／statusline 捕捉（`claude.ResetAt`・§4-5 のバナー限定規則つき） | codex 自身が記録している利用枠の窓（`codex.ResetAt`） |

- **ペインは claude でだけ読む**。メニューを出すのは claude だけなので、他種別で読んでも
  「はい」と答えようが無い tmux 呼び出しが増えるだけ。解除（①）は codex には存在しない。
- **codex は支出・残高の上限（§4-10）を名乗らない**。語彙が `usageLimitExceeded` の 1 つだけ
  なので、`claude.LimitSpend` に落ちる経路が無い。

### 4-12-2. `codex.ResetAt` — 窓は「使い切っている中でいちばん早いリセット」を採る

claude と違って文章を読み解く必要は無い。codex は rollout に、また app-server は push で、
アカウントの窓（5 時間 / 週次）そのものを寄越す（使用量チップと同じ `readUsage`・この経路は
ネットワークを使わない）。判断が要るのは**どちらの窓か**だけ。

- 満杯の判定は `used_percent >= 95`。100 にしないのは、記録が**上限に当たったターンの前**の
  スナップショットだから（最後に書かれた数字は壁の少し手前で止まりうる）。
- 満杯の窓が 2 つあるとき（週が尽きた中の 5 時間窓）は**早い方**を採る。誤りの代償が対称では
  ないため:
  - 早すぎた → 起きて同じ上限に当たり、もう一度予約する。そのときには 5 時間窓はリセット済みで
    率が下がっているので、候補は週次だけになる ＝ **自力で正解に収束する**。
  - 遅すぎた → 1 時間後に開く窓のためにセッションを数日寝かせる。**何も直さない**。
- リセット済みの読み取りは `adjustWindow` が率を 0 にするので、**古い読みは候補に上がらない**
  （＝過去の時刻を予約してしまう経路が原理的に無い）。読める時刻が無ければ何も予約しない
  （当てずっぽうの時刻は §4-4 ②と同じ理由で採らない）。

### 4-12-3. 予約と配達

- `agent_kind` はセッションの種別を送る（定数 `claude` だった）。`missing_target_policy=fail`
  なので CP がそれでセッションを作ることは無いが、**定時実行の一覧が別のエージェント名で並ぶ**
  のは嘘になる。他の欄（`session_mode=reuse` / `reuse_target` / `overlap_policy=skip` /
  `wake_policy=wake` / `report=false`）は §4-4-3 のまま。
- **配達確認後の「自動再開しました」通知は managed 経路にも足した**。
  `notifyRateLimitResumeDelivered` は TUI の `/input` にしか無く、managed は
  `handleManagedInputPrompt`（`h.Send` が返った時点＝この driver の配達証拠）を通るので、
  足さないと codex の再開だけ黙って着地する。
- **一覧の再開時刻**: codex は自分の `WireLive` で既に `limited` と名乗っているので、
  `wireSession` の再解釈は `idle` だけでなく `limited` も入口にし、エピソードの `ResumeAt` を
  載せる。載らなければチップは「時刻なしの制限解除待ち」＝この追補の前の見え方に戻る。

### 4-12-4. 対象は managed だけ

**ターミナル（CLI）の codex は対象外**。rollout に残るのはアカウント全体の率で、それは
「このセッションが上限で止まった」とは別のこと（同じ率は隣のセッションでも同じ値になる）。
エピソードの起点にできる材料が無いので、`rateLimitWatched` は codex では
`DriverKind() == managed` を要求する。opencode 他は両方の材料が無い。

### 4-12-5. 設定

**キーは増やさない** — `rateLimitAutoResume` 1 つが watch 対象の全種別を左右する
（`claudeAbortAutoResume` が §4-6-8 で codex / opencode managed も左右しているのと同じ立て方）。
ワークスペースの 1 つの振る舞いについての設定で、種別ごとに同じ判断をもう一度させる理由が無い。
ただし**同じスイッチを Codex カードにも出す** — codex しか使わない人が Claude カードを開いて
初めて見つける、という置き方だけは実体と合わない。注記は両カードで「同じ設定です」と書く。

### 4-12-6. テスト

| 対象 | 内容 |
|---|---|
| `internal/agents/codex/usage_test.go` | `ResetAt`: 満杯 2 つなら早い方、満杯でない窓は採らない、満杯が無ければ黙る、リセット済みの読みは候補にしない、読みが無ければ黙る |
| `rate_limit_resume_test.go` | codex managed の予約（キーを送らない・claude の転写を読まない・`Source` が窓の名前）、時刻が無ければ予約せず試行だけ数える、`rateLimitWatched` の種別表（tui codex / opencode / copilot は偽）、`agent_kind` がセッションの種別になること、配達後の通知が codex でも出ること |
| `session_rate_limit_wire_test.go` | codex の行が予約時刻を載せること、ハンドルが上限を下ろしたら名乗らないこと、tui codex は何も claim しないこと |

## 4-13. 追補（2026-09-14 / s4qxfmt）— §4-12 の実機 1 回目で出た 2 つの穴

§4-12 を配備した当日、利用者報告: **codex のバッジが「制限解除待ち · 10:25」なのに、codex 自身の
エラーは "try again at 3:26 PM"**。実測（セッション scpigmc・Agent の `/sessions` と
`/codex/usage` を 1 分間隔で採取）で組んだ時系列:

| 時刻 | 起きたこと |
|---|---|
| ~10:23 | 1 回目の上限。当時の読みは 5h 窓 100% ・reset 10:25:53 → **10:25:53 に予約**（当時のデータとしては正しい） |
| 10:25:53 | 予約が発火 → 再開 → そのターンがまた上限で落ちる |
| 10:26:47 | ここから新しい 5 時間窓（これが 100%・15:26:47 まで＝codex が言う 3:26 PM） |
| 10:26〜10:55 | 🔴 **再予約されず、バッジは 10:25 のまま**（穴 A） |
| 10:55:53 | 猶予切れでエピソード再作成 |
| 10:56〜11:01 | 🔴 **`rateLimitResumeAt` は空のまま**。account view は同じ時間ずっと「100%・15:26:47」と答えているのに予約は 0 件（穴 B） |

つまり §4-12 に書いた「早すぎた再開は撃ち直して正しい窓へ収束する」は**成立していなかった**。

### 4-13-1. 穴 A — 使い終わったエピソードが次の上限を飲む

`rateLimitRecover` の巻き直しは `episodeStale`（＝`ResumeAt` + 掃除猶予 30 分）だけで、その内側では
`scheduleRateLimitResume` が `ScheduleID` を握っている限り即 return する。**発火済みの予約が、その
再開が失敗して生まれた次の上限を 30 分吸う**。表示側も `rateLimitWaiting` が過ぎた `ResumeAt` を
そのまま返すので、バッジは過去の時刻を出し続ける。

直し方:

- `episodeSpent`（`ResumeAt` + `rateLimitRebookSettle` = 3 分）を足し、`rateLimitRecover` の
  巻き直し条件に入れる。**この関数が呼ばれている時点でセッションは「いま上限」なので、送った再開が
  効かなかったことは確定している**。
- settle を 0 にしない: 配達より証拠が遅れる（再開ターンが CLI に届いて 1 行書くまで「上限」は真の
  まま）。0 だと、送ったばかりの再開に対して予約を撃ち直す。
- 巻き直すときは**使い終わった once 予約を消す**（id を忘れる直前なので、残すと定時実行の一覧に
  死んだ行が溜まる）。`episodeStale` 側の巻き直しにも同じ漏れがあったので一緒に塞いだ。
- `episodeStale` に畳み込まない: あちらは follow-up 経路で「ファイルを消してよいか」も答えており、
  そこでは「発火したばかりの予約」は猶予が切れるまで触ってはいけない。
- バッジは過ぎた `ResumeAt` を載せない（`futureInstant`）。時刻なしの「制限解除待ち」は真だが、
  「10:25 まで待ち」を 10:41 に出すのは嘘。
- 2026-12-04: この時計の判断は「CP に予約の結果を聞く時点」になった。発火したかどうかは CP が答え、
  届いたかどうかは Agent のターン開始の記録で見る（§4-16、#5693）。

### 4-13-2. 穴 B — `codex.ResetAt` は窓の境界で必ず黙る（本命）

`ResetAt` が見ていたのは `readUsage()` ＝**ローカルの読みだけ**（app-server の push と rollout）。
どちらも「最後に何かが書かれた時点で現在だった窓」を語るので、境界を越えると `adjustWindow` が
率を 0 に潰して reset を次の境界へ送る。**この関数が呼ばれるのはまさにその瞬間**（古い境界で再開が
発火して、また断られた）なので、満杯の窓が 1 つも無くなり、**二度と予約できない**。

本当のことを知っているのは 3 つ目の源 **account view** だけで、これは
「100%・15:26 まで」＝codex が利用者に見せている文言と同じ数字を返し続けていた。

- **読みは「新しい方」ではなく「全部」を見る。** チップ（`pickUsage`）が年齢で選ぶのは
  「いま残りいくつか」を描いているからで、そこでは境界直後の 0% が正解。こちらの問いは
  「出し切っているか、いつまでか」なので、**満杯の窓は、どちらの読みが持っていても証拠**、
  潰れた窓は何も言わない、とする。新しい方を優先すると、境界の直後に push が来ただけで
  潰れた読みが主導権を握る。
- account view は 5 分キャッシュ＋1 エピソードあたり数回なので、叩きすぎの心配は無い
  （claude のチップを殺した 429 の轍は踏まない）。呼び出しは 10 秒で切る（watch の sweep を
  止めないため）。

### 4-13-3. この 2 つを分けて見つけられなかった理由

穴 A だけ直すと「30 分後に巻き直して予約される」と読めてしまうが、実際は穴 B で**巻き直した先でも
予約できない**。実機の 6 サンプル（10:56〜11:01 で `rateLimitResumeAt` が空のまま）を採って初めて
2 つ目が見えた。**「直った」と言う前に、次の予約が入ることまで観測する**。

### 4-13-4. テスト

| 対象 | 内容 |
|---|---|
| `internal/agents/codex/usage_test.go` | 境界をまたいだローカルの読み（潰れている・しかも**より新しい**）より account view の満杯窓を採ること、ChatGPT ログインが無い配備ではローカルだけでも採れること |
| `rate_limit_resume_test.go` | 発火済み＋まだ上限なら新しい時刻で予約し直し、使い終わった予約を消し、試行回数が新品になること／発火直後（settle 内）は撃ち直さないこと／過ぎた `ResumeAt` はチップに載らないこと |

## 5. 積み残し

- 対象は claude TUI のみ（`isApiErrorMessage` は claude 固有）。他 TUI 種別は別シグナルが要る。
- `Cause`（§4-7）を出しているのは claude だけ。codex / opencode の失敗（401・
  `ProviderAuthError` 等）にも同じ導線を出せるが、両者の実測レコードを持っていないので
  憶測で広げていない。印が無ければ従来どおり原文だけが出る。
- ~~会話に紐付いていない（Console 起動の）セッションは §3-4 の自動再開の対象外~~ →
  §4-6 で解消（Agent 自身が再開させるので会話の有無に依らない）。
- 再開プロンプトの言語は表示言語 `uiLocale`（§4-4 / §4-6）。セッション毎の言語を持てば
  決定的にできるが、v1 では持たせていない。
- 認証切れ（§4-8）は**通知を出していない**。資格情報はコンテナに 1 つなので、セッション毎に
  通知すると 1 つの事実で N 個鳴る。ワークスペース単位で 1 回だけ鳴らす器（`usageResetNotify`
  相当）を用意するまでは、チップ・カード・送信の拒否理由の 3 点で伝える。
- 判定は claude のサブスク OAuth（`claudeAiOauth`）だけ。API キー運転・Bedrock/Vertex 経路や
  他 kind の資格情報の期限は見ていない（材料も実測も無い）。
- **サーバ側の失効は依然として事前には分からない**（§4-7 の実測どおり `claude auth status` は
  手元しか見ない）。§4-8 が塞ぐのは「期限が来て切れた」側で、失効・取り消しは今までどおり
  401 の事後検出になる。
- 上限で停止したセッションを Console から**手で**復帰させる導線は無い（自動解除に任せるか、
  ペインで選ぶ）。増枠依頼（選択肢 2）は課金判断を含むので、出すならワンクリック実行では
  なく明示的な確認付きで。
- ~~予約した再開時刻を Console のセッション行に出していない~~ → §4-9 で解消（`limited`
  チップに「制限解除待ち · HH:MM」として出る。予約が無い場合は時刻なし）。
- 支出・残高の上限（§4-10）には**専用の通知が無い**（ターン失敗の通知と報告が原文ごと出るので
  二重に鳴らしていない）。増枠されたことを af から知る手段も無い — 次のターンが通れば転写が
  変わり、チップは自然に消える。
- モデル別上限（§4-5）は**自動再開しない** — リセット時刻を決める材料が無い（バナーが無く、
  statusline 捕捉は別の窓）。復旧はモデル切替か `/usage-credits` で、どちらも課金・選択の
  判断を含むので自動化しない。通知（`rate-limit-reached`）と失敗理由つきの完了報告までが範囲。
- ~~`error` は文言非依存の材料だが、まだ分類には使っていない~~ → §4-6-5 で採用（ただし
  実測で見えた値だけ。`rate_limit` は両義なので何も決めない）。
- §4-12 の対象は claude と **codex managed のみ**。ターミナル（CLI）の codex と opencode は
  「このセッションが上限で止まった」と言える材料が無い（§4-12-4）。opencode 側に
  `usageLimitExceeded` 相当の型付きエラーと、窓のリセット時刻の 2 つが揃えば同じ器に載る。
- ~~§4-12 は**実機で踏んでいない**~~ → 2026-09-14 に踏んで §4-13 の 2 件が出た。ただし通し
  （「止まる → 予約 → その時刻に再開して**続きが走る**」）はまだ 1 回も成立していない — 実機で
  観測できたのは「止まる → 予約 → 再開 → また上限」までで、最後の 1 歩は上限が解けた窓でしか
  確かめられない。
- §4-11 の対象も **claude TUI のみ**。codex / opencode managed の認証失敗は
  `Abort.Auth` を立てる材料（`isApiErrorMessage` 相当）を持っていないので、
  再認証しても止まったままになる。
- §4-11 は**実機で踏んでいない**（認証切れを起こしてから再認証する、という状況を
  作れていない）。固めてあるのは単体の状態機械と描画で、実際のワークスペースで
  「切れる → 再認証 → 勝手に続く」を通した実測はまだ無い。
- §4-11 の判定は資格情報ファイルの mtime なので、**環境トークン運転（`CLAUDE_CODE_OAUTH_TOKEN`
  / `ANTHROPIC_API_KEY`）では常にゼロ** ＝ カードは「再認証する」のままで自動再開もしない。
  材料が無いので黙って何もしない側に倒してある。
- §4-6 の再開は**配達確認をしていない**（§4-4 の上限再開は `confirmPromptDelivery` を通る）。
  注入が TUI に届かなかった場合、転写の末尾が変わらないまま再試行を使い切り、「中断が
  繰り返されている」として報告される — 人へ上がる点は同じだが、理由の説明が実際と少し
  ずれる。配達証拠を見るなら `session_delivery.go` をそのまま使える。
- claude 内部のストリーム番犬（既定 5 分・`CLAUDE_STREAM_IDLE_TIMEOUT_MS` で延長可）は
  触っていない。延ばせば中断そのものは減るが、本当にハングした場合の検知も遅れるので、
  自動再開の保険として要るかは実データを見てから。

## 4-14 早期解除と手動再開（2026-11-01 追記、#3186）

- **早期解除**: 開いた window エピソードで予約済みかつ ResumeAt が先のとき、1 分の巡回が
  codex のアカウントビュー（`accountUsage`、5 分キャッシュ・追加通信なし）を見る。
  観測がエピソード At より後、`limit_reached` が偽、どの window も 95% 未満、予約元の window の
  `resets_at` が予約 ResumeAt より後（window が再始動した）なら、予約を now+2 分へ移す。
  新しい予約を先に作ってから古い予約を取り消す（途中で失敗しても予約が無くならない）。
  Source は `codex:reset-early` になり、これ以降は再度動かない。拒否された場合は §4-13 の
  episodeSpent が従来どおり再予約する。
- **claude の早期解除（#3196）**: 材料は statusline の捕捉 `af-usage.json`（アカウントビューは
  取れない。claude.ai の「無料リセット」自体は OAuth から見えず、窓への効果だけが見える）。
  `ResetAt` が捕捉の epoch で決めた予約は Source に窓を付ける（`banner+capture:5h` /
  `:weekly`、`capture:5h` / `:weekly`）。バナーだけで決めた予約（`banner`）は窓が分からないので
  判定しない。判定は codex と同じ 3 条件 — 予約元の窓の観測が At より後（窓ごとの
  `observedAt`。値が変わらない再描画では進まない）、どの窓も 95% 未満、予約元の窓の
  `resets_at` が ResumeAt より後。statusline は claude セッションが描画している間しか
  動かないので、古い読み・ファイル無し・読めないファイルは「解けていない」に倒す。
  **実機では踏めない**（早期解除を任意に起こせない）。固めてあるのは判定の表テストと
  Source への窓の付与のみ。
- **手動で先に進んだ場合**: 成功したターン（codex: rollout 末尾の task_complete がエラー無しで
  At より後 / claude: 転写末尾が At より後の通常の assistant 記録）があれば、予約を取り消して
  エピソードを捨てる。停止中・上限で待機中なだけでは取り消さない。

## 4-15 claude 自身が上限で畳んだターン（2026-12-02 追記、#5691）

- **形**: claude 2.1.334 は上限に達しても API エラーで切らず、ターンの途中に meta の user 記録
  （`isMeta:true`・`usageLimitNote:"wrap_up"`、"[Usage limit reached; a short grace allowance remains …]"）
  を差し込み、猶予枠の中でモデルに切り上げさせる。ターンは `stop_reason:"end_turn"` で普通に終わり、
  `isApiErrorMessage` もメニューも出ないので、エピソードが開かなかった（実測: キュー実行 #5682 が
  "Held" で止まり、予約 0、手で再開）。利用できるようになると次のプロンプトに
  `usageLimitNote:"release"` が付く。claude 側にこれを止める設定は無い。
- **`near_limit` は上限扱いにしない**: 5 時間枠が 95%〜99.75%（プランによる）で出る
  "[Usage limit approaching. Checkpoint now: …]" は残量があるうちの警告で、その後に仕事を終えたターンと
  途中で止めたターンを転写から見分けられない。上限扱いにすると、終わったキュー実行を保留し、要らない
  再開を送る。
- **判定**（`claude/wrapup.go`）: 転写末尾の窓（`tailLines`）を 1 回だけ読み、API エラー・wrap-up・
  「最新の実記録が正常な `end_turn`」を同じ行から決める（`readLimitTail`。窓に実記録が無いときだけ、
  従来どおりファイル全体へ広げる。wrap-up は広げない。広げたときも窓の中の継続の証拠は見る）。最新の実記録が API エラーでない `end_turn` の
  assistant で、その後に消費されたキュー入力（`queued_command`）も Stop のブロック証拠
  （`hook_blocking_error` の attachment か "Stop hook feedback:" の行、どちらか単独でも）も無く、
  そのターンを遡って `wrap_up` が次のどれよりも先に見つかるときだけ true: 前のターンの終わり
  （`end_turn` / Stop の `stop_hook_summary`。ただし Stop フックがブロックしてターンが続いた分は除く。
  `stop_blocked.go` と同じ証拠で見分ける）、利用者の入力（文字の無い画像だけの入力も含む）、
  別セッションからのメッセージ（`origin.kind:"peer"`、meta でも）、消費されたキュー入力、`release`。
- **`RanTurnSince`**: 畳んだターンの `end_turn` は停止そのもので、その後に走ったターンではない。エピソードの
  `At` は秒に切り詰めるので、同じ秒に検知すると後と読み、予約を取り消して再開を 409 で拒否していた。
  末尾が wrap-up の間は false。判定は同じスナップショットから出し、`end_turn` の後に消費された入力や
  ブロックされた Stop があるときも false（次のターンはまだ終わっていない）。
- **再開時刻**（`WrapUpResetAt`、読むだけ）: 注記は窓を名指ししないので statusline 捕捉で決める。停止より後に
  リセットする窓のうち 95% 以上（`captureFullPct`）のものから**いちばん早い**リセット（codex と同じ理由:
  早すぎた場合は一度 API エラーで止まり、バナーから予約し直す。遅すぎると数日寝かせる）。窓の種別は
  同じ捕捉から返す（`wrapup+capture:5h` / `:weekly`。§4-14 の早期解除が追える）。アカウント不明、今の
  アカウントが台帳の現在のアカウントでない、または停止より後にサインインしたものなら予約しない。
  窓の観測時刻がそのアカウントのサインインより後（`limitepoch.Admit`）の窓だけを使い、捕捉を読んだ後にも
  アカウントと epoch が変わっていないことを確かめる（捕捉は 1 ファイルでアカウントを名指ししない）。
  §4-5-3 の「捕捉で時刻を決めない」はモデル別上限の話で、猶予枠はアカウントの 5h / 週次の窓なので
  当てはまらない。
- **届かなかった再開**: 発火した再開がセッションに届かず同じ停止が見え続けても、同じ停止には予約し直さない
  （§4-16）。種別ごとの停止 ID は持たない: CP の終端結果の後で「エピソードを開いてからターンが始まったか」を
  見れば、API エラーの形と同じ扱いで足りる。
- **キュー**: claude の `ListProbe` を立てた。畳んだターンは普通の Stop で終わるので、巡回がエピソードを
  開くまでの最大 1 分、キュー実行が idle と読まれて完了扱いになり得た。即時の判定でも種別を保つ
  （支出上限は `spendLimit`。`sessionx/session.go`）。
- 実機の確認は本物の上限が要る。

## 4-16 CP の結果で予約の終わりを判断する（2026-12-04 追記、#5693）

§4-13 の `episodeSpent`（予約時刻＋3 分）と `episodeStale`（＋30 分）は「予約が発火した」を時計で推して
いた。これは両側に外れる: 時刻を過ぎた行がまだ CP の tick を待っている（CP が落ちていた・起動中）のに
消してしまう一方、発火した再開がセッションに届かない（停止中・移動中・注入の拒否）と同じ停止が見え続け、
数分ごとに予約し直していた。

- **時計は「CP に聞く時点」になった**。`episodeSpent` / `episodeStale` が真になったら
  `GET /internal/schedules/{id}/outcome`（#5766、ADR 0021 の 2026-12-03 の補足）を読み、
  `rateLimitBookingVerdict`（`sessionx/rate_limit_outcome.go`）が決める。それより前は呼ばない。読みは
  5 秒で切る（巡回はセッションを順に回り、聞いている間はそのセッションのエピソードの鍵を持つ）。
- **答えとして採るのは 2 つだけ**: 200 でこの行の `schedule_id` を持つ JSON と、JSON の 404 `not_found`
  （行が無い）。それ以外（素の 404、Console のページ、200 以外の 2xx、5xx、途中で切れた本文、読めない答え、
  無応答）は「不明」で、
  §4-13 の時計の判断がそのまま残る（ルートの無い古い CP は何も変わらない）。
- **残すのは、セッションがまだその予約を待っているときだけ**: いま上限にいる（recover の経路）か、止まって
  いて停止の後に何も動いていない（再開が起こすはずの）とき。手で進めてから止めたセッションは、従来どおり
  消す（終わった作業のために起こさない）。ここで「動いた」と読むのは Agent 自身の記録（ターン開始と入力）
  と、ポーリングで終わりを読む種別のターン（agy。エピソードを開いた時点の会話 DB の位置
  `OpenedMark` より後のユーザーステップに答えた実行が、失敗せずに終わった。開始フックを失っても残る）だけで、
  種別の粗い記録（下の `RecordedSince`）は使わない。誤って「動いた」と読むと待っている予約を消してしまう
  ため（agy の会話 DB はチェックポイントでも更新されるが、ユーザーステップは増えない）。生きていて上限でないセッションは先へ進んでいるので、scheduler が後で拾うと
  「上限が解けた、続けて」が関係ない作業に入る。そこでは従来どおり消す（`paused` は消さずに手放す）。
  種別の `RanTurnSince` には頼らない（muse には無い）。
- **`pending`**（`scheduler_off` も同じ）: エピソードと行を残す。消さず、予約し直さない。
- **`paused`**: 人が止めている行。消さず、予約し直さない。claude 自身の待機に切り替えたときの取り消し
  （ネイティブ待機）でも消さない（`pending` の行は Agent のものなので、そこでは従来どおり消す）。
- **上限**: `pending` / `paused` で残すのは予約時刻から 2 時間（`rateLimitOutcomeHold`）まで。scheduler が
  止まっている CP や tick しない CP がその後の上限をずっと飲まないため。過ぎたら `pending` は従来どおり
  （消して予約し直す）、`paused` は行を消さずにエピソードだけ手放す（行はもう人のもの）。
- **支出上限へ移ったとき**: 支出上限のエピソードは予約を持たないので、残していた窓の予約は従来どおり消す
  （`paused` は消さずに手放す）。
- **チップ**: CP が「まだ持っている」と答えた予約（`Held`）だけ、時計の期限を過ぎても「制限解除待ち」を
  出し続ける。答えの無い古い CP では従来どおり消える。
- **終端（`fired` / `skipped` / `failed`、行が無い `not_found` も）**: エピソードを開いてから何かがセッションを
  動かしていれば、いまの上限は新しい停止なので従来どおり予約し直す。動いていなければ再開は届かなかった:
  使い終わった行を消し、エピソードに `Unlanded`（退役した時刻）を立てて予約を持たない。同じ停止の間は巡回が
  何もしない（CP にも聞かない）。セッションが動く（新しい停止）か、生きているセッションが上限でなくなると
  終わる。止まっているセッションでは残す（同じ停止のまま戻ってきたときに予約しないため）。
- **「動いた」は 3 つの記録のどれかで見る**: ターン開始（`status.LastTurnStart`。全ドライバが書く）、
  Managed のドライバがターンを始めた入力（`noteDeliveredInput`。上限再開の「再開した」通知と同じ箇所、
  メモリ上。ドライバが開始を報告せずに終わりだけ報告することがあるため。走っているターンの後ろに積まれた
  だけの入力は数えない。エピソードのあるセッションだけ記録し、8 日で捨てる。TUI はフックと転写で足りるので
  記録しない）、種別自身の記録（`RecordedSince`。claude は転写の最後の実記録 `TranscriptTouched`、
  agy は会話 DB の最終書き込み。フックを失ったペインへの直打ちでも残る。ターンでない書き込みも「動いた」と
  読むが、それは main と同じ再予約になるだけ）。
  CP の `fired` は Agent がプロンプトを受け取ったという記録で、Managed では走っているターンの後ろに積まれて
  後で捨てられた場合もある。比べる相手はエピソードを開いた時刻（`OpenedAt`、ナノ秒。`At` は秒に切り詰める
  ので、同じ秒の入力を落とさないため。巡回の開始時刻ではなくそのセッションを処理した時刻: 前のセッションを
  処理している間に始まって止まったターンは、停止そのもの）。これが停止の同一性の代わりになるので、種別ごとの停止 ID
  （#5692 の 2 巡目）は要らない。エピソードを開いた後、発火より前に人が打ってまた上限で断られたターンも
  「動いた」に数えるので、そのときは 1 回だけ余分に予約する（作り直したエピソードはそのターンより後に開く）。
- **`Unlanded` にも上限**: 退役から 12 時間（`rateLimitUnlandedTTL`）を過ぎたら、もう一度予約する。それも
  届かなければまた退役するので、何も動かない停止は 12 時間ごとに 1 回予約される（main は数分ごと）。
  どの記録にも残らない動きの受け皿。
- **残る穴**: 確認の取れなかった配達（502 `delivery_unconfirmed`）は、送る前に書いた仮の working で
  ターン開始が記録されることがあり、そのときは「動いた」と読んで従来どおり予約し直す（§4-13 と同じで、
  悪くはならない）。codex Managed も `turn/start` の RPC の前に開始を書くので同じ。

## 4-17 agy の上限をチップと停止中の行にも出す（2026-12-23 追記、#5383）

agy の上限は一覧（`wireSession`）だけが「制限解除待ち」に読み替えていて、3 か所が食い違っていた。

- **チップ**: `DriveState` は種別自身の判定（agy は会話 DB の idle）をそのまま返し、読み替えまで届かなかった。
  一覧とチップは `limitOverIdle` を共に呼ぶ。ターン終わりの通知は読み替えの前に、種別の idle で済ませる。
  溜まっているピアのメッセージは、agy では limited でも従来どおり配る。バナーはリセット後も画面に残り、
  止めると TTL（24 時間）で捨てることになるため。
- **停止中の行**: agy の `AtLimit` はペインを読むので、停止すると上限も再開時刻も消えた。`StoppedAtLimit` が
  会話 DB の最後のステップ（agy 1.5.20 で実測した `RESOURCE_EXHAUSTED` のエラーステップ）で答える。
  このステップを書かない版では、従来どおり何も出ない。再開が届かず退役したエピソード（`Unlanded`）と、
  時刻を過ぎて CP が `paused` と答えた予約（`HeldPaused`）では上限を名乗らない。拒否のステップは停止中ずっと最後のままなので、名乗ると queue の実行を保留し続ける。
- **停止前に進んでいたセッションの予約**: `RanTurnSince` もペインを読むので、上限の後に別のターンを終えて
  巡回より先に止まると、予約が残り、終わった作業の「続けて」で起こされた。停止中は `CompletedAfterMark`
  （`OpenedMark` より後の入力に答えた実行の正常終了）で判断し、CP に行の状態を聞いてから取り消す。`paused` は消さずに手放し、読めなければ残す。

## 4-18 agy の新しい上限へ予約を付け替える（2026-12-24 追記、#5383）

予約があるあいだ `scheduleRateLimitResume` は何もしないので、モデルを切り替えて続けたあと別の上限で断られても、
予約は最初の上限の時刻のままだった。早すぎれば同じ拒否にもう一度当たり、遅すぎれば解けた後も待ち続ける。

- **2 つの拒否を見分ける**: `UsageLimitTraits.RefusalID`。agy は「会話 ID と最後のユーザーステップ」、つまり断られた
  依頼そのものを返す。バナーのカウントダウンは相対値で、同じ上限でも依頼のたびに文面が変わるので使えない。
  claude / codex / muse は答えを持たず、従来どおり。
- **付け替え**（`rateLimitRebookNewer`）: エピソードの `Refusal` と違う拒否で、リセットが 5 分以上違うときだけ。
  CP に行の状態を聞き、新しい予約を取ってから古い行を消す（§4-14 の早期解除と同じ `replaceRateLimitBooking`）。
  エピソードは新しい拒否の時点で開き直すので、上限到達の通知も 1 回出る。
- **`paused` は消さない**: 人の行なので手放すだけにし、新しい停止には別の予約を取る。CP が答えないとき、
  古い CP で `paused` か分からないときは何もしない。
- **同じリセットの拒否**は予約を残し、`Refusal` だけ書く。カウントダウンの起点は最初に見た時刻（メモリ上）なので、
  Agent の再起動後に同じ拒否を計り直すと時刻が後ろへずれるため。`Refusal` の無い更新前のエピソードでは、
  更新後に最初に見た拒否を比較の基準として書くだけで、その拒否では付け替えない。
- **ペインが会話 DB より遅れているあいだは計らない**: 会話の最後のステップが拒否で、画面のバナーと文面が合わなければ
  `RefusalID` は答えない。古いカウントダウンで新しい拒否を済ませてしまわないため。
- **CP が受け付けて Agent が id を知らない予約**: 頼む前に、新しいエピソードを `Rebook` に書く。途中で止まっても応答を
  失っても、次の巡回はセッションの状態を見るより先に同じ時刻で頼み直す（`finishRateLimitRebook`）。（§4-21 で、頼み直す前に行を探す形に変えた。）CP は 5 分以内の
  要求を再送と見なし、作り済みの行を返す。id が分かってから、終えた作業の予約の取り消しやさらに新しい拒否への
  付け替えを普段どおり行う。CP が新しい予約を受けない間も、手で終えた作業の古い予約は取り消す。CP が 4xx で断ったときと、その時刻を過ぎたとき（行があっても、待っていたリセットの時刻に
  そのまま発火する）は `Rebook` を捨てる。
- **置き換えた行の取り消し**（`cancelReplacedRateLimitSchedule`）: `paused` なら消さない。確かめ方と、古い CP が答えられない
  ときの扱いは §4-20（早期解除の取り消しだけ扱いが違う）。CP が既に配達を始めていた「続けて」は、
  `MovedFrom` と取り消し台帳（削除の確認から 6 時間）で断る。台帳を書けなくても CP が答えれば消し、どちらも駄目なら
  `MovedFrom` を持ったままエピソードを進めない。
- **プロンプトの写しを拒否と読まない**: バナー全文を含む複数行のプロンプトは、`>` の行の下に字下げして描かれる。
  返答が無いまま終わるとそれが最後の行になり、拒否と読んでいた。agy 自身のバナーは左端に出る（1.5.20 で実測）ので、
  写しの位置にあるバナーは、会話 DB の最後のステップが同じ拒否のときだけ数える（通知の下のバナーと同じ確認）。
- **残る穴**: 新しい拒否の直後、巡回より先に止めたセッションはペインが無く、リセットを読めないので古い予約のまま。

## 4-19 断られた agy のターンを失敗として報告する（2026-12-24 追記、#5383）

上限で断られた agy のターンは普通の idle で終わり、通知も完了報告も「応答が完了した」だった。#5381 ではペインの
バナーを失敗の材料にしようとして、一覧・通知・状態の 3 か所が別々の瞬間の画面を読む競合が止まらず、見送っていた。

- **材料は会話 DB だけ**: `turnFailure` が、このターンの入力より後にある最後のステップが拒否
  （`RESOURCE_EXHAUSTED` のエラーステップ）のとき、失敗の理由と `limit` を返す。`recordPolledTurnEnd` と
  `notifyPolledTurnEnd` は同じ関数を読み、一覧の行は記録された終わりを読むので、3 か所の答えは 1 つになる。
  ペインは見ない。このステップを書かない版、入力の印（`TurnMark`）が無いターンは、従来どおり idle で終わる。
- **理由の文面**は決まった句とカウントダウンだけで組み立てる。payload にはサーバの返した他の文字列も入る。
- **queue の実行は待たせる**: CP は `lastTurnEndReason: turn-failed` を 1 回読んだだけで実行を失敗で閉じ、停止中の行では
  上限を名乗っていても閉じる。そこで、その終わりが上限の拒否（`TurnEndLimit`。理由と同じ記録に入れ、片方だけ
  読めることが無いようにする）で、行が上限を名乗る間は理由を行に載せない。拒否の後にセッションが先へ進んで
  いるときも載せない。
- **上限を示すものが他に無い実行**（`refusedRunWaits`。動いていてペインにバナーが見えない、または停止中で待っている
  エピソードが無い）: 従来は idle と読まれ、完了として閉じていた。再開が予約済みなら、会話 DB を根拠に limited と読む。
  予約が無ければ（自動再開オフ、予約の失敗、再開の不着、リセット後の一時停止）、その読みが 5 分続くまで limited とし、
  続いたら理由を出して CP が失敗で閉じる。待ち続けると枠と、同じ種別の他の実行まで止めるため。
  バナーが見えている実行は、従来どおり limited のまま待つ。
- **5 分は連続で数える**（`refusedRuns`、メモリ上）: 上限を示す読みが 1 回あれば数え直す。CP は 1 行で閉じるので、
  拒否からの経過時間で決めると、長く待っている実行がペイン・会話 DB・エピソードの読み取り 1 回の失敗で閉じてしまう。
- **最初のターンの台帳には失敗を書かない**: 待って続きを終えた実行が、後続の条件（`AfterDeliverySatisfies`）と
  ブレーカーで失敗に数えられてしまう。通知も queue の `turn-failed` ではなく、理由を本文にした `answer-ready` にする
  （codex Managed の上限と同じ）。失敗で閉じたときの `turn-failed` は CP が出す。
- **完了キー**: `WriteCompletionKey` は書き込みの失敗を返す。ポーリングの確定（`SettleObservedFailure` と
  `SettlePolledTurnEnd`）はキーが書けなければ working のまま残し、次のポーリングに任せる。フックの終わりは
  二度と来ないので、キーが無くても書く。

## 4-20 人が止めた再開は、先へ進んでも早く解けても消さない（2026-12-24 追記、#6936）

§4-16 の `paused` の扱いは時刻を過ぎた予約だけのもので、時刻前に予約を消す 2 か所は CP に聞いていなかった。
先へ進んだセッションの取り消し（`cancelMovedOnBooking`。動いているセッションが別のターンを終えた）と `rateLimitMoveEarly`（早期解除）は、
人が予定の一覧で一時停止した行も消していた。後者は、代わりに有効な予約まで作っていた。

- **消す前に聞かず、消す要求そのもので確かめる**: `DELETE /internal/schedules/{id}/unless-paused` を足した。CP が
  1 つの SQL で確かめて消し、`paused` なら 409 `schedule_paused` で断る。条件は outcome の `paused` と同じで、テストが
  全ての組み合わせで突き合わせる。引数でなく別の経路にしたのは、古い CP が知らない引数を無視して消してしまうため。
  別の経路なら素の 404・405・Console のページが返り、何も消えない。巡回が予約を手放す削除（`cancelUnlessPaused`、
  `cancelReplacedRateLimitSchedule`）は全てこれを使う。先へ進んだとき、時計で終わりとみなした行、claude 自身の待機への
  切り替え、新しい予約を記録できずに取り下げるときも含む。outcome を先に読む形では、その読み取りだけが失敗したときに
  消せず、終わったセッションを CP が起こした（配達は `/input` より先に `/start` を呼ぶ）。
- **先へ進んだセッションは早期解除に進まない**: 取り消しを台帳に載せられなくても、終わった仕事に新しい予約を取らない。
- **この経路の無い古い CP**: outcome を読んでから従来の DELETE を送る。`paused` なら残す。答えが読めないときは、
  手放した予約（`KeepPaused`）は従来どおり消し、新しい拒否が置き換えた予約（`Unpaused`）は従来どおり残して聞き直す。
- **早期解除では、`paused` の間は何も予約しない**: 人が止めたのはこの停止の再開そのもので、早く解けてもその判断は
  変わらない（§4-18 の新しい拒否は別の停止なので、別の予約を取る）。人が再開すれば次の巡回が前倒しする。
  CP に届かない・古い CP で分からないときも動かさない。最悪でも、もとの時刻に再開する。
- **断られたら、その行は人のもの**: 台帳から外し、人が再開した後の配達も断らない。決着はメモリにも置く
  （`leftPaused`、6 時間）。直後の台帳やエピソードの書き込みが 1 つ失敗し、人が再開してから次の巡回が来ても消さない。
  エピソードが同じ行を改めて予約したときだけ、台帳に残った古い取り消しと一緒に忘れる（`takeUpBooking`）。
  台帳を読み書きできない間は引き受けず、後の巡回で頼み直す。
  停止中のセッションは先に outcome を読むので、`paused` と答えた時点で決着とし、DELETE は送らない。
- **アーカイブ・退役・移動・経路の切り替えは従来どおり無条件に消す**: セッションの側が無くなる（または作り直す）ため。
  （§4-22 で、まだそのセッションの再開である行だけを消す形に変えた。`paused` かどうかは今も見ない。）
  エピソードが先に消えて台帳だけが id を持つ取り消しからも、その時点で条件を外す（`cancelsLeavingPaused`）。
  対象は巡回が手放した予約（`KeepPaused`）だけ。新しい拒否が置き換えた予約（`Unpaused`）は、main と同じく、セッションが
  終わった後も CP に聞き、`paused` なら残す。既に「人のもの」と決着した行も消さない。予定を編集しても id は変わらないので、別の用途の予定かもしれない。409 の
  応答とセッションの終わりが重なったときだけ、決着を書いた後にセッションを見直して消す（`settleAndSaveCancel`）。
  経路の切り替えは対象を 1 回の書き込みで全て記録してから消し始める。巡回の前に
  復元されても消えるように、台帳に書いて決める。書けなかったときと削除は、巡回がセッションの状態を見て決める
  （`sessionGone`）。
- **残る穴**: 古い CP では、聞いてから消すまでの一瞬が残る。早期解除で outcome を読んでから古い行を消すまでに
  人がその行を止めると、古い行は残るが、新しい予約も有効なまま。CP の 409 の応答そのものを失うか、直後に Agent が再起動し、聞き直す前に人が
  行を再開すると、その行は消える。

## 4-21 id を知らない予約を探せるようにする（2026-12-25 追記、#6941）

予約の id は `POST /internal/schedules/limit-resume` の応答でしか分からない。応答を失うか、id を書く前に Agent が止まると、
行を見つける手段は、同じ時刻で頼み直して 5 分の再送の範囲に当たることだけだった。最初の予約、次の巡回より前に
アーカイブ・退役・移動したセッション、時刻を過ぎてもまだ発火していない付け替え先の行（CP は 409 `booking_due`）には効かず、
残った行がセッションをもう一度起こした。コードを読んで見つけたもので、実機では再現していない。

- **要求ごとに `op` を付ける**: Agent が作る乱数の id。要求を送る前にエピソードの `BookingOp` へ書く（`bookUnderOp`）。
  CP は行の `booking_op` に持ち、`GET /internal/schedules/limit-resume?op=…` で引ける。再送で同じ行を返したときは新しい
  `op` に書き換えるので、古い `op` で探しても見つからない。その行は新しい予約のものだからである。
- **`BookingOp` があるのに `ScheduleID` が無い間は、行があるかもしれない**（`bookingUnknown`）: 巡回は他の判断より先に
  行を探す（`findUnknownBooking`）。あれば自分の予約として引き取り、無ければ予約し直す。CP が答えない間は、予約もせず、
  エピソードも捨てない。上限のメニューを閉じるのは待たない。再開の時刻から 2 時間（`rateLimitOutcomeHold`）たっても
  答えが無ければ、`op` を取り消し台帳へ移してエピソードを手放す。
- **付け替え**（`Rebook`）も同じで、頼み直す前に探す。時刻を過ぎた行も見つかる。早期解除も `Rebook` を先に書く形に
  そろえた。行が無ければ、早期解除だけは時刻を今から計り直すため、判断からやり直す。
- **セッションが先に終わったら、台帳が探す**: アーカイブ・一括アーカイブ・退役・移動・経路の切り替えは、id の代わりに
  `op:<op>` を取り消し台帳へ書く。台帳は行を見つけたら id に置き換えて消すので、再試行も、配達中の「続けて」を断るのも、
  id を知っている取り消しと同じになる。CP が「無い」と答えても 2 分（`bookingOpSettle`）は聞き直す。Agent が待つのを
  やめた要求が、その後で確定することがあるため。
- **切り替えや移動が取り消しを記録した後に失敗したら、予約し直す**: 台帳は、決着した `op` もエピソードが名指す間は残す。
  巻き戻しはそれを見て、id を知らない予約も、書いてある時刻で取り直す。`Rebook` を頼み直すときは `op` を新しくする。
  同じ `op` で頼むと、台帳がその新しい行まで消すため。
- **見つけた行が、別の取り消しの途中なら待つ**: 引き取りも忘れもせず、`op` を開いたままにする。
- **停止中の自動アーカイブ**は、id を知らない予約も待つ。
- **この経路の無い古い CP**: 「無い」と同じに扱い、従来どおり再送の範囲に頼る。502 などのエラーページは答えと見なさない。
- **残る穴**: 古い CP。セッションを終えて復元したあと、CP に `op` を聞けないうちにその行が発火すると、id を照合できず
  「続けて」が届く。

## 4-22 セッションの終わりに、別の予定になった行は消さない（2026-12-25 追記、#6993）

予定を編集しても id は変わらない。Agent が覚えている予約の id は、人が作り替えた別の予定を指していることがあり、
セッションの終わり（アーカイブ・退役・移動・経路の切り替え）の削除はそれを確かめずに消していた。起きるのは 2 つの場合。
巡回が手放した予約（`KeepPaused`）の取り消しが 1 度失敗し、その間に人が編集したとき。CP が 409 を返した後、エピソードから
`MovedFrom` を外す書き込みだけが失敗し、後のアーカイブがその id を拾ったとき。

- **消す要求そのもので確かめる**: `DELETE /internal/schedules/{id}/limit-resume?session=…` を足した。CP は、行がそのセッションの
  利用上限の再開である間だけ 1 つの SQL で消し、違えば 409 `not_limit_resume` で残す。`paused` でも消す。条件は
  `schedlimit.IsBooking` と同じで、テストが予定の全ての項目を 1 つずつ変えて突き合わせる。時刻だけを変えた予約は、
  今もそのセッションの再開なので消える。別の経路にした理由は §4-20 と同じ。
- **断られたら、その行は人のもの**: 取り消しは決着とする（`Edited`）。予約としては終わっているので、切り替えや移動の
  巻き戻しは新しく予約し直す。退役の報告では、取り消した再開にも、終えられなかった再開にも数えない。
- **配達は、発火した時の行で見分ける**: 編集しても id は変わらず、文面が「続けて」のままのこともある。このため、
  編集前に発火した予約の遅れた配達と、人の予定の配達は、id と文面では区別できない。CP は配達に `limit_resume`（発火のために
  読んだ行が予約だったか）を載せる。`false` は台帳や経路の切り替えの履歴に関わらず届け、`true` は従来どおり断る。
  載せない古い CP の配達は従来どおり判定する。
- **古い CP**: この経路が無ければ従来どおり消す。行が何になったかを聞く手段が無い。
- **範囲の外**: 巡回がセッションを残したまま手放す削除（`unless-paused`）は、今も `paused` かどうかしか見ない（#7030。§4-23 で直した）。409 の応答と
  台帳の書き込みの間にアーカイブと復元が両方終わると、`paused` の行が一覧に残る（消えるデータは無い）。

## 4-23 巡回が手放す予約も、別の予定になっていれば消さない（2026-12-25 追記、#7030）

§4-22 が直したのはセッションの終わりの削除だけだった。セッションが続いたまま巡回が予約を手放すとき（先へ進んだ、早く解けた、
新しい拒否が置き換えた、時計で終わりとみなした、など）の `unless-paused` は、有効なまま別の予定に作り替えられた行を消していた。
こちらは要求の失敗が無くても起きる。コードを読んで見つけたもので、実機では再現していない。

- **`unless-paused` に `?session=…` を付ける**: CP は、`paused` でなく、かつ、まだそのセッションの利用上限の再開である間だけ、
  1 つの SQL で消す。別の予定になっていれば、`paused` でも 409 `not_limit_resume`、再開のまま `paused` なら従来どおり
  409 `schedule_paused`。条件は §4-20 と §4-22 の SQL をそのまま合わせたもの。
- **別の経路にしなかった理由**: 経路はあるが引数を知らない CP は、引数を無視して従来の条件で消す。別の経路にしても Agent は
  そこへ戻るしかなく、結果は同じになる。引数を付けない古い Agent には、CP は従来どおり答える。
- **断られたら決着**: §4-22 と同じ `Edited`。エピソードは id を手放す。新しい拒否が置き換えた予約（`Unpaused`）は、編集前に
  発火した配達を 6 時間断る。人の予定の配達は `limit_resume: false` で届く。
- **取り消しを台帳に最初に記録できなかったとき**は、行を消せたときと同じ扱いにする。早期解除と、先へ進んだセッションでは、
  記録できるまでエピソードが id を持ち続け、早期解除ではそれが編集前に発火した配達を断る。新しい拒否が置き換えた予約は
  メモリの記録だけで断るので、Agent の再起動で消える。時計で終わりとみなした行は、記録できなくてもエピソードを片付ける。
- **残る穴**: 引数を知らない古い CP では、編集されたまま有効な行は従来どおり消える（`paused` の行は残る）。
