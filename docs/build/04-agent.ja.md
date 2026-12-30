---
audience: "Workspace Agent、またはエージェント種別を変える人"
source_of_truth: "コード（本書は地図と設計意図）"
---

# 04. Workspace Agent と Workspace イメージ

[English](04-agent.md) | 日本語

## 4.1 位置づけ

各 Workspace の中で常駐する Go プロセス。非特権ユーザー（`USER dev`）として、ゾンビを回収する init の
配下で動く（docker は `--init`、ECS 系は `InitProcessEnabled`。`native` はコンテナが無いので init も無い）。
**CP から見た唯一の実行主体**で、runtime・tmux・作業コピー・ファイルシステム・CLI エージェントに触るのは
必ず Agent。CP は中継するだけ（[05](05-api.ja.md)）。

- `GET /healthz` を除く全エンドポイントは `httpx.RequireToken`（`AGENT_TOKEN` との Bearer 照合）の
  内側にある（[07 §7.5](07-security.ja.md)）。`AGENT_TOKEN` が未設定だと照合は無効になる。これは
  手元の開発専用。
- Workspace のネットワーク名前空間を共有しているので、Workspace 内のサービスへ loopback で届く。
  使っているのはプレビューの中継（`/proxy/{port}/…`、`handlePreview`）と BrowserManager の
  ナビゲーション（§4.10）。

## 4.2 セッションモデル

**1 セッション = 会話・作業ディレクトリ・設定・実行状態を束ねる論理スロット**。`kind` はエージェント種別、
`driver` は制御経路。

- **tmux セッションを持つのは `driver=tui` だけ**。名前は kind を問わず `claude_<name>`
  （`session.TmuxName`）。
- `driver=managed` のセッションはペインを持たない。どのプロセスで動くかは kind の managed driver
  次第（§4.3）で、Workspace で共有するデーモン、セッションごとの子プロセス、Agent 内のコードの
  いずれか。
- 内部 id は決定的で、ディレクトリと名前から `session.UUID` で作る。**エージェント自身の会話 id は
  別に保存する。**
- **名前はサーバーが割り当てる**（`allocSessionName`）。作成要求の名前は無視される。二重作成を
  避けたい呼び出し側は `idempotency_key` を送り、`GET /sessions-idempotency/{key}` で引ける。
  メッセージキューの作成が永続キーを取ったあとにレシピを理由に拒否されたとき（400 の `bad_model`・
  `model_hidden`・`bad_route`・`route_unsupported`・`route_model_mismatch`）、キーはその応答を残し、
  照会と `POST .../abandon` の 404 `not_created` が `refused` として載せる（`status`・`code`・`message` と、
  要求が名指しした `kind`・`model`・`effort`・`route`）。それ以外の拒否済みのキー（別の理由の
  拒否、レシピが 4 KiB か応答が 1 MiB を超えるもの、古い Agent が記録したもの）は `refused` なしで答える。

### メタデータと一覧

- **メタデータは `~/.local/state/agent-fleet/sessions` に保存する**（`session.MetaDir`。
  `AF_SESSIONS_DIR` で上書き可）。home ボリューム上にあり、ファイルブラウザからは隠れている。
  だから **Stop → Start を跨いで一覧と再開が生きる**。
  - **meta は原子的に書く。** `WriteMeta`（ベストエフォート、fsync なし）も `WriteMetaChecked`（fsync あり、
    エラーを返す）も、同じディレクトリに `.meta-*.tmp`（mode 0600）を書いて、削除ガードの下で
    `<name>.json` へ rename する。読み手は古い meta か新しい meta のどちらかを見て、空や途中で切れたファイルは見ない。
    ディレクトリを歩く処理は `*.json` だけを拾うので、一時ファイルはセッションではなく、クラッシュで残ったものも無視される。
  - **判断する読み手は「無い」と「読めない」を区別する。** `session.ReadMetaState` と `ListMetasChecked` は
    無い / 読めない / 読めた を返す（表示用の `ReadMeta` と `ListMetas` はそのまま）。retire（木の一覧を含む）、
    自動の `/start`、人の操作の記録は、存在するのに読めない meta を疑いとして扱う（下の retire を参照）。
- **停止したセッションは TTL を過ぎると自動でアーカイブへ移る。消しはしない**
  （[decisions/0097](../decisions/0097-session-retention.ja.md)）。
  - TTL は利用者の設定（`sessionStoppedArchiveDays`。「しない」も選べる）、無ければ
    `AF_SESSION_STOPPED_TTL`、無ければ 7 日（`session.StoppedTTL`）。
  - ロックされたセッションは対象外。
  - 掃引は一覧ハンドラの中で走る。タイマーは無い。
- **セッションには予算を付けられる**（`Meta.SpendCapUSD`、#1054）。報告リコンサイラの tick が、
  予算付きで動いているセッションの会話記録を値付けし（`usage_spend.go`、10 秒キャッシュ）、推定が
  予算に達したら stop-after-turn を arm し、2 倍（`SpendCapHardFactor`）で即座に止める。起動時に
  指定が無いときの既定は ui-prefs の `sessionSpendCapUsd`
  （[ADR 0029 追記](../decisions/0029-usage-accounting.ja.md)）。
- **一覧はメタデータ駆動で、driver ごとの生存状態を重ねる**（`HandleListSessions`）。managed は
  runtime のハンドル、tui は tmux を見る。
  - メタデータの無い `claude_*` の tmux セッション（孤児）も列挙する。kind はペインの起動コマンドから
    推定する（`tmuxx.PaneKind`。分かるのは claude・codex・opencode で、それ以外は `shell` 扱い）。
  - 「動いているのに一覧に出ない」手詰まりを意図して封じている。
- **CP は一覧を DB へミラーする**（`sessionsPayload`、`store.ReplaceSessions`）。Workspace が停止中か
  Agent に届かないときは、CP がミラーを `alive:false` で返す（[06 §6.3](06-data.ja.md)）。

### 止める・消す・戻す

| 操作 | エンドポイント | 効果 |
|---|---|---|
| halt | `POST /sessions/{name}/halt` | driver を止め、メタデータは残す。停止中として一覧に残り、再開できる |
| retire | `POST /sessions/{name}/retire` | セッションを再び起動しうるものを Agent が持っている分すべて終わらせ、そのセッションが始めたセッションにも同じことをして、全部を halt する。下記 |
| 削除 | `DELETE /sessions/{name}[?stop=1]`、または旧名の `POST /sessions/{name}/stop` | セッションを**ごみ箱へ移す**（`trashSession`、[decisions/0101](../decisions/0101-session-delete-via-trash.ja.md)）。下記 |
| archive / restore | `POST /sessions/{name}/archive`・`…/restore` | 行を隠す／停止中として戻す。棚への印と、それに続く手元の後片付け（保留中の入力・未配達の peer メッセージ・グラフの行）はセッションのライフサイクルゲートを持ったまま行い、restore はゲートを排他で取る（10 秒以内に取れないとき、またはリクエストが終わっていたときは `503 restore_busy`）。だから restore は後片付けの全体より前か後にしか入らない。ゲートの外で行うのは利用上限の予約の取り消しだけ。単体の archive はゲートを共有で持ち、取れないとき（移動済み・ルート切り替え中・メタが読めない・移動が 10 秒を超えて持っている）はこれまでどおりゲートなしで進める。restore が後片付けと順序づけられないのはこの場合だけ。作業コピーの復元は削除ゲートと cleanup ロックを持ったまま動くので、対象から外れたセッションは待たずに飛ばし、セッション全体で 2 秒の待ちを共有する。それを過ぎるとゲートが塞がったセッションは失敗（復元は未完了となり、もう一度実行する）、空いているセッションはそのまま取る。アーカイブ中のセッションへの `/start` と、そこへの Managed の入力（ランタイムが動いていても）は `409 session_archived` で断る。先に restore する（#5590）。`?unless_run_child=1` を付けると（Console の「終了した実行を片付ける」）、その実行が下で始めたセッション（origin=session の辺を、セッション一覧と同じく queue の移動を反映して、アーカイブ済みのものも通ってたどる）が棚の外にある間は `409 run_child_listed` で、読めないセッションのメタがあれば `503 session_list_unreadable` で断る。判定は何かを畳む前に 1 回、棚への印の直前にメタのロックの中でもう 1 回行うので、子の restore とは順序がつく（#5646） |
| archive stopped | `POST /sessions/archive-stopped` `{"names":[…]}` | 名前を挙げたセッションを、まだ停止中のときだけアーカイブする。判定はセッションのライフサイクルゲート（`lifegate.Lock`）を排他で持って行う（起動の経路はマネージドの再接続や引き継ぎ提案の新規作成も含めて、これを共有で持つ）ので、Console のプレビュー後に再開したセッションは止めずに飛ばす。ロック中・shell / SSM・移動中、route switch 中や retire 済みのセッションは飛ばす。停止を証明できないもの（`unverified`。ペインが無くても共有サーバーでターンが続きうる OpenCode の Terminal すべてと、Managed すべて。halt はランタイムがターンを終えたことを確かめずにハンドルを捨てるし、ランタイムは Agent より長生きしうるから）も飛ばす。利用者の応答待ち（持ち越した、または保留中のやり取り。読めないものも含む。未実行または読めない引き継ぎ）も飛ばす。判定のあいだは何も持ち越さず、何も消さない。tmux が応答しなければ、そのセッションは何も書かずに failed にする。セッションごとの結果（`archived`／理由付きの `skipped`／`failed`）と件数を返す。1 回 100 件・15 秒まで。棚に移した分の使用量制限の予約は、ロックが 0.5 秒以内に空けば応答の前に取り消しを記録する（空かなければ裏で記録する）。取り消しの送信は裏で行う（#5354） |
| recreate | `POST /sessions/{name}/recreate` | 旧スロットをアーカイブし、同じディレクトリ・kind・driver・設定で新しい会話を始める。起動に失敗したら旧スロットを戻す |
| lock | `POST /sessions/{name}/lock` | 削除と TTL アーカイブを断る（403）。archive はできる |

- **ごみ箱**はメタデータと転写のアーカイブを書き、それからメタデータを消す。
  - 動いているセッションは `?stop=1`（と `/stop`）なら先に halt する。付けないと
    `409 session_running` で断る。
  - ロック中は断る（403）。移している最中に再開したものは `session_resumed` で、何も消さない。
  - `POST /cleanup/archives/{id}/restore` でごみ箱から戻す。
  - **削除は作業コピーに触らない**。だから戻したセッションが消えたフォルダへ戻ることはない。
- **セッションを畳む経路はどれも、持ち越し中の作業を先に昇格させる**（`PromoteCarriedFor`。
  kill やハンドル破棄より前）。そういう経路を新しく足すときも同じにすること。
- **セッションを再び起動しうるものと retire**（ADR 0137 §6）。halt は watch・タイマー・予約済みの
  利用上限の再開を残し、どれもセッションを起動し直す。生きている行も停止中の行も、まだ持っているものを
  行に載せる。
  - `wakers: {watches, timers}` は、セッションが持ち、まだそれを起動するか入力を入れうる購読の数。
    組み込みの PR 購読と、通知を配達している最中のものは数える。メンバー宛ての組み込みは数えない。
    `notify: parent` の watch は親に数える。`timers` は期限のあるもの。両方 0 なら項目ごと出さない。
    watch の状態を読めないときは `wakers` を付けず `wakersUnknown: true` を付ける。確信のない 0 は
    返さない（`Engine.Wakers`、`internal/watch/owner.go`）。
  - `pendingPeers: {count, newestAt}` は、セッション宛てでまだ届いていない peer メッセージの数。
    pending スプール（利用者の回答待ち）、そこから取り出して `/input` に渡している最中の 1 通、
    Managed の実行系がまだ受け取っていない held の peer 入力を数える。`newestAt` は最新のものを
    積んだ時刻。Managed の実行系へ渡している 1 通は、実行系がターンの後ろに積むと `/input` が戻るまで
    二重に数えることがあるので、数は上限である。スプールのファイルやディレクトリが在るのに読めないときは、
    その更新時刻に積まれた 1 通として数える。更新時刻も読めないもの（親ディレクトリの検索権限が失われた）は
    見えない。スプールは稼働状態より先に読むので、行を組み立てる間に pending スプールから届いたメッセージは、
    その行に残るか、始めたターンが行に出る。held の入力にはこの保証が一瞬だけ無い。Managed のドライバは
    実行系に渡すと決めた時点（`TurnQueue.Commit`）で held スプールから外し、codex・opencode・muse・copilot
    では行の状態がターンを示すのはその後（記録したターン開始、serve の active なセッション、ホストの
    `turn/started`、CLI のイベントログ）なので、その間に組み立てた行にはどちらも出ない。lcpp・cursor・kiro は
    行が読む開始中の状態を先に記録する。キューの実行は続けて 2 回何も無い読み取りで閉じるので、効くのは
    その瞬間がメッセージを積んでから最初の読み取りに当たったときだけである。無ければ項目ごと出さない
    （`pendingPeersOf`、`internal/sessionx/peer_pending.go`、#5270、#5281）。
  - `GET /sessions` は `sessions` の隣に `"queueReport": 1` を載せる。Control Plane が、何も持たないから
    `wakers` を省く Agent と、何も言わない古い Agent を見分けるため。
    同じ応答は、配信の prompt を参照つき item に対して組み、下のとおりブランチを決める Agent では
    `"queueRefs": 1` も載せる。Control Plane は参照を含む配信を、これを送る Agent にだけ送る（`queueRefsVersion`）。
  - **参照つきのキューの create**（ADR 0137 §4、`session_queue.go`・`session_queue_branch.go`）。item は
    `reference: {provider, key, url}` を持てる（3 項目そろえる。欠ければ `bad_queue_delivery` で断る）。prompt は
    それをメンバーのメモの隣に引用つきのデータ行として示し、参照だけの item も空には出さない。データのラベルの後ろに
    Agent Fleet 自身の 1 文を足し、項目は取得されていないこと、`gh`・`jira`・`bkt` で自分で読むことを伝える。
    standing instruction はメンバーのもので、item はデータのまま。`work_item` を持ち、worktree を求め、
    ブランチを指定しない create は、メンバーの命名規則がその項目に与えるブランチ名（`QueueBranchName`。`branch_name`
    ツールの背後のリゾルバーに配線。既定は `feature/<番号>` か `feature/PROJ-7`）とその規則の base を使う。Console の
    作業項目からの起動が送るのと同じ。項目の title は分からないので、slug が要る規則は名前を返さない。そのブランチが既に
    ある（前回の実行）ときは、Console の「既存のブランチで作業」が同じ衝突に対してするのと同じくチェックアウトする。
    別の作業コピーが持っている、git が名前を断る、リゾルバーが名前を返さない場合は、使い捨ての `temp/<slug>` で始める。
    名前のために配信を失敗させない。`work_item` の無い create や、自分のブランチを持つ create は変わらない。
  - **memo relay**（`internal/memorelay`）は create と update の `reference` を Control Plane の 3 通りの意味で
    転送する: 無い（または `null`）は据え置き、`{}` は外す、完全な object は設定。ツール（`add_memo`・`update_memo`）は
    Control Plane の答えをそのまま返すので、セッションは `existing` と state を見る。参照を送ったのに答えに参照が無い
    呼び出しは、参照が保たれなかったと伝えるエラーを返す（古い Control Plane はこの項目を無視する）。
  - **tidy**（ADR 0137 §8、`internal/memotidy`）。`GET /sessions` は `"queueTidy": 1` を載せる。これは
    `POST /memos/tidy` があることと、配信が `curator` item を持てることの両方を表す
    （`queueTidyVersion`。Control Plane は `>=` で読む）。
    `POST /memos/tidy`（Agent token。Control Plane の中継なし）は `{run, trigger:"auto", queue:{id,label},
    items:[{id, kind:"text"|"file", text, file, group, merge, move}], destinations:[{id, name, queue}],
    limits:{mergeSources, splitParts, textBytes, operations}}` を取り、`200 {run, operations, kind, model}` を返す。
    `operations` は `merge{ids,text}`・`split{id,texts}`・`move{id,to}`・`keep{id}`。`chatx.OneShotDenyAll` を
    1 回だけ呼び（usage の feature は `memo.tidy`、prose tier、trigger は `auto`）、ツールを持つ呼び出しへの
    フォールバックも再試行もしない。prompt は固定のペルソナと作業文のあとに、キュー・item・宛先を 1 行の
    JSON として置く。キューの standing instruction と run id は入れない。40 件、本文 96 KiB、重複する id、
    `auto` 以外の trigger、10 / 5 / 16 KiB / 80 を超える limits は `400 bad_tidy_request`。返答は JSON object 1 つ
    （コードフェンス 1 つで囲むのは可）で 256 KiB 以下、未知のキーも後続のデータも無く、各 operation の形と
    `limits` に収まること。規則は Control Plane がもう一度検証する。コード: `409 tidy_busy`（ワークスペースで
    同時に 1 回）、`422 tidy_malformed`、`502 tidy_failed`（呼び出しの失敗、または実行自身の出力が deny-all の
    姿勢を示さなかった。返答は捨てる）、`503 deny_all_unavailable`（`errors.Is(err, chatx.ErrDenyAllUnavailable)`
    のときだけ。モデルに何も届かず、ledger の行も無い）、`504 tidy_timeout`（handler 全体を probe 込みで 120 秒
    で区切る）、資格情報ポリシーの `403 route_forbidden` / `503 policy_unconfirmed` / `403 agent_disabled` はそのまま（最後は解決と起動の間に kind が切られたときだけ）、prompt を組めないときの `500 tidy_failed`（検証済みの要求では届かないガード）。エラーのとき
    返答の本文は返さず、ログにも書かない。
    `provenance: "curator"` の配信 item は `sourceProvenance`（`member`・`workspace`・`mcp`）、`derivedFrom`
    （元のメモの数、1〜100）、元の `producer` / `producerOrigin` を持つ。参照・パス・添付の無いテキストのメモで、
    この 2 項目は他の provenance では断る。出所の行はこの項目だけから作る（「tidied by Agent Fleet from 3 notes
    your user added in the Console」）。本文は他の item と同じく引用されたデータのまま。
  - **PR スナップショット**（ADR 0137 追記 2026-11-19 の A の段 2、`internal/sessionx/queue_pr_snapshot.go`）。
    `GET /sessions` は `"queuePRs": 1` を載せる（`queuePRsVersion`、`>=` で読む）。`POST /memos/pr-snapshot`
    （Agent token。Control Plane の中継なし）は初回は `{session, since}` を取り、セッションの作業コピーが今いる
    ブランチと開始時のブランチの PR、および `started`・`created`・`working` で持つ PR リンクを返す。以後は
    `{since, prs:[{provider,key,url}]}` を取り、それらの PR を番号で返す（セッションは要らない）。接続済みの
    GitLab・Gitea / Forgejo の PR は、要求に `forges: true` があるときだけ含める（読めない Control Plane は答え全体を
    捨てるため）。キーはリンクと同じ `<host>/<path>!N` か `<host>/<path>#N` で、`url` がどのベースパスのものかを示す。
    今は接続されていないサーバー、別のベースパスで接続されているサーバーは `503`。答えは
    `200 {prs:[{provider,key,state,url}], readAt}` で、`[]` は PR なし。`since` より後に送った問い合わせへの
    プロバイダの答えだけで作る（`branchpr.Cache.FetchSince`）。プロバイダが答えなかったキー、プロバイダのエラー、
    名前を付けられない PR、meta・作業コピー・origin を読めないときは `503`（`pr_snapshot_unanswered` /
    `pr_snapshot_unreadable`）、meta が無いときは `404 pr_snapshot_no_session`、不正な body は
    `400 bad_pr_snapshot_request`。どの答えにも `X-AF-PR-Snapshot: 1` が付く。
  - **差し戻し**（ADR 0137 2026-11-19 追記の B）。`GET /sessions` は `"queueDefer": 1`（`queueDeferVersion`、`>=` で読む）
    と、各行の `lastTurnStartAt`（セッションの最新ターンが始まった時刻、このホストの時計）を載せる。`status.TurnStart`
    がファイル `session-turn-start/<sid>.json` に、sid ごとのロックの下で最初のターン台帳と同じ開始の規則で書き、停止を
    越えて残し、最初のターンの孤児と一緒に掃除する。このファイルを書くのは開始だけで、後から分かる確認と完了は、その開始の名を
    付けた別のファイル（`session-turn-outcome/<sid>@<開始>.confirmed` / `.completed`）に置く。止まっていた書き手が古い開始を
    書き戻すことはなく、次の開始がそれらを自分のファイルへ写すので、ロールバック後の古い Agent も読める。
    MCP ツール `defer_queue_item(reason, not_before, cancel)` は meta に
    `queueDelivery` があるセッションにだけ広告する。ツールは自分のセッション名で `POST /memos/defer`
    （`memorelay.HandleDefer`）を呼び、中継は meta が指す配信について `{session, reason, notBefore, cancel, at}` を
    Control Plane の `POST /internal/memo-deliveries/{delivery}/defer` に送る（`at` はこのホストでの呼び出し時刻）。配信の
    無いセッションは `409 no_queue_delivery`。Control Plane の答えはそのまま返す。
  - `POST /sessions/{name}/retire` は、そのセッションと、それが始めた全セッション（深さを問わない。
    `origin == "session"` と `originSession` の連鎖で、`spendDescendants` と同じ辿り方）について、
    上のものを全部終わらせ、予約済みの再開を取り消し、halt する。答えは、セッションの一覧、それぞれで
    終わらせたもの、終わらせられなかったもの（Control Plane が確認しなかった取り消しで、再試行される）と、retire の最中に人が start したセッション。後者は `released: true` で実際の状態（`running`）を返し、`stopped` とは言わない。retire はそれとその下を一切触らず、答えの `complete` は false になる。
    2 回目は同じセッションを返し、それ以上は何も終わらせない。MCP ツールは無い。
    retire は root 専用で、他のセッションが始めたセッションには、root の名前を添えた
    `409 retire_not_root` を返す。だから 2 つの retire の木は交わらず、意図が別の root の retire の
    印に出会うことはない（Control Plane が retire するのは配達自身のセッションで、それは常に root）。
    1 つの root の retire は、意図から終わりまで同時に 1 つだけ走り、起動時の回復も同じ root ごとの
    ロックを取る。2 つ目の要求は、1 つ目が終わるまで待ってから走る。待っている間（またはロックが空いた瞬間）に期限が切れた要求は `503 retire_wait_cancelled` を返し、何もしない。意図の無い印は終わった retire で、回復は触らない。
  - **act mark と条件付き retire**（issue #4218）。Control Plane は少し前に読んだ一覧から retire する。
    その間に人が起動した・入力したセッションを止めてはならない。両者の順序は Agent 全体で 1 つの数が決める。
    `GET /sessions` は、何かを読む*前*に新しい数を取り、`queueReport` の隣に `"actMark": n` として返す
    （上限をディスクに書けなかったときは付けない）。数は再利用されず、再起動後も下がらない。ディスクに上限
    （`act-mark/mark.json`。ひとかたまり先まで上げる）を持ち、配った数は常にそれ未満で、再起動はその上限と
    時計の高いほうから始める。act は、一覧が新しい数を取るのと同じロックの下で*現在の*数を読み、セッションの
    retire gate の**読み取り側**の下で meta の `personActMark` に書く（数とセッションごとに高々 1 回。
    数が変わっていないキー入力は map の参照だけでディスクに書かない）。だから「その一覧のあとの act」は
    ちょうど `personActMark >= n` になる。順序はこの数だけで決め、時計も、セッションの状態からの推測も使わない。
    端末ペインのキー入力は、この書込みを待たない（#7069）。書込みは全セッションの meta が共有するロックの下の fsync で、
    一覧の応答のあとの最初のキーが受け持つため、ディスクが混むと fsync が終わるまでそのキーが届かなかった。キーは
    読み取り側の下でメモリに記録して先へ進み、meta へはゴルーチン（セッションごとに同時には 1 つまで）が書く。retire は両者の
    大きいほうで判断する。Agent が落ちた時点で書き終えていなかった act は失われ、それより前に決まり再起動のあとで
    実行された retire は、セッションを停止する（通常の、再開できる停止）。
    `POST /sessions/{name}/retire` は任意の body `{"ifNoActSince": n}` を取る。各メンバーの gate の中で、
    何かを印す前に、印が付いておらず `personActMark >= n` のメンバーを、この retire から release する。
    retire が始まったあとの人の start と同じ書込み（`retireClearedID` = この retire の id）なので、
    `releasedFrom` / `releasedAncestor` と、その下を除く辿り方は 1 本の経路。答えは実際の状態つきの
    `released: true`、released の root は retire を終わらせ、`complete` は false。この retire がすでに印した
    メンバーは見直さない（印のあとの act は、retire 済みのセッションに届いたことになる）。だから retire と
    競った act は、released か、retire 済みのセッションに act が届くか、の 2 つのどちらかで終わる。
    条件は retire の意図（`ifNoActSince`）に残るので、起動時の回復も同じ条件を適用する。body なし、または 0 は
    従来どおりの retire。
    act に数えるもの（迷ったら act）: 自動でない `POST /start`（自動とは、Agent 内部の印、または Control Plane のスケジューラが付ける
    `?origin=automatic`。何も言わない呼び出しは意図した操作に数える。古い Control Plane が Console の Start を中継するものも含む）、出どころのフィールド（任意の値の `source`・`peer_from`・`peer_intent`・`report_to`・
    `schedule_id`・`schedule_slot`・`schedule_delivery`・`/mcp` の印）を一切持たない `/input`
    （`inputCarriesOrigin`。mirror の `typedByMember` ではない。prompt・keys・seq とも）、`/turn` の start と steer、
    `/respond`・`/answer`・許可とプランの判断（自動プランレビューは `expect_plan` を付けるので含まない）、
    carried の回答（停止したセッションへのものは人の開始で、retire gate の読み取り側の下で `/start` と同じ順:
    操作の記録、起動、自分の起動のあとで引退の印を外す。起動が失敗すれば印はそのまま、印を外せなければ
    `retire_clear_failed`）、driver の切替と route の切替（この 2 つは `/start` を通らないので、
    起動の間 retire gate の読み取り側を持ち、retire が印したセッションには `409 session_retired` を返す。先に再開する）、
    チャットブリッジの返信とボタン（member の origin で `injectSessionPrompt`）、ターミナルペインのキー入力
    （`/ws/pty`。ライフサイクル gate を取る前に記録する）。ただし focus 報告（`ESC [ I`・`ESC [ O` を 1 つ以上）だけの
    書込みは act に数えない（ブラウザのタブを切り替えると送られ、それで誰も触っていないセッションを release
    してはならない）。例外はこれだけ。バイト列の文法ではターミナルの他の返答とキーを区別できず
    （xterm.js は Shift+F3 を `ESC [ 1 ; 2 R` で送り、文法上はカーソル位置報告）、この 2 つの列を出す xterm.js の
    キーは無い。ほかの書込みはすべて act で、focus 報告にバイトが続くもの、2 回の書込みに分かれたものも含む。
    限界: bracketed paste が無効のとき、リテラルの `ESC [ I` / `ESC [ O` を貼り付けると focus 報告と同じ
    バイト列になり、数えられない。gate の読み取り側が取れないことは印の証拠ではなく
    （待っている retire は、長い `/start` が読み取り側を持つ間も新しい reader を止める）、meta の retired は
    以前の retire のものかもしれない。だからキーは読み取り側で記録できるまで保留し（その時点で retire が印した
    セッションに届く。「retire 済みのセッションに act が届く」状態）、30 秒で捨てる。
    数えないもの: watch の起動、プランレビュー役の start、出どころを持つ入力（peer・schedule・`/mcp`・notice・
    auto-resume・キュー配信の prompt）。Agent 自身のカウンタより大きい `ifNoActSince`（古い状態ファイルの復元）は
    ここで順序を証明できないので act と読み、木は release する（retire しない）。単調性の保証は状態ファイルが
    残っている間のもの。古い `act-mark/mark.json` を復元しただけでは、これだけで単調性が壊れるわけではない。再起動は復元した上限と時計の
    高いほうから始まるため。ただし復元前に配った番号が、両方より大きいとき（時計がそれより後ろにある、または
    時計より先に予約したブロックの中で復元した）に再利用されうる。その番号の retire は、再利用された番号と区別できない。
    この穴は **incarnation**（#4265）で塞ぐ。カウンタを読み込むたび（Agent の起動ごと）に作る、メモリの中だけの
    ランダムな値。状態ファイルを作るときには作らない: 古いコピーは同じ識別子を持つので、復元に気づけない。プロセスの
    中だけにある値は復元できない。一覧は `"actIncarnation"` として `actMark` の隣に載せ（mark を送るときだけ）、
    Control Plane が retire の body の `actIncarnation` で返し、人の操作は mark の隣に記録する（meta の
    `personActIncarnation`。別の実行の操作は、この実行の識別子に書き直すが、番号は高いほうを残す。番号だけで比べる側にも、一覧より後の操作に見えるように）。不一致で断ることはせず、木の各セッションを
    それ自身の meta が知っていることで判断する（`actAfterList`）。**(a)** 識別子が無い、またはこの実行のもの:
    従来どおり番号で比べる。**(b)** 一覧が別の実行のもので、操作はこの実行で記録された: 以前の実行の一覧は
    このプロセスの起動前に取ったものなので、操作はそれより後。番号に関係なく release する（復元の場合に当たる。復元後の
    実行で再利用された番号が配られる。retire が保留のまま再起動したあと、人がセッションを起動した通常の場合も同じ）。
    **(c)** 一覧が別の実行のもので、操作がその実行の識別子を持つ: 同じ実行なので番号で比べる。**(d)** 操作が第三の識別子、
    または識別子なし（アップグレード前に記録）: 従来どおり番号で比べる。(d) が残る穴で、retire が保留のまま 2 回再起動し、
    かつカウンタが巻き戻った場合に限る。識別子の無い retire（古い Control Plane）は (a)。retire の intent も識別子を持つので、
    再起動後の回復も同じ規則で各セッションを判断する。
  - **読めない meta は疑いとして扱う。** retire は、判断も、印または release の書込みも、meta ロックの下で
    その更新が読んだ meta に対する 1 回の checked な更新で行い、購読を終わらせて停止するのは印を確実に書いたあとだけ
    （印や release が書けない、または更新の中で meta が読めない場合は、何も終わらせず止めず、`unended` に載せる）。meta が存在するのに読めないメンバー、または
    祖先の meta が読めないメンバーは、その回は印も停止もせず `unended` に載せる（`complete` は false になり、
    Control Plane は繰り返す）。起動時の回復は、読めない root の意図を残す。木を歩く一覧も同じで、
    ディレクトリ内の読めないファイルは子かもしれないので、root の `unended` に名前を載せ、`complete` にはしない。
    meta が読めない root の retire は 404 ではなく `503 meta_unreadable`。そのセッションの自動の `/start` は
    `409 session_retired` で断り（最初からライフサイクルゲートで読めなかった場合も同じ。人の起動は `503 meta_unreadable`）、購読も禁止する。人の操作の記録（`recordPersonAct`）は、読めないときに
    「記録済み」とは読まずエラーを返す。
  - **ずっと壊れている meta は Agent 起動時に脇へ退ける**（`SetAsideBrokenMetas`。`serve()` で、何も起動せず
    リクエストも受ける前に行う）。読めない `*.json` で、同名の tmux セッションが無いものは、その場で
    `<name>.json.broken-<unix 秒>` に rename し（削除はしない。この名前はどの走査にも拾われない）、1 行ログを出す。
    以後どの読み手にもそのセッションは「無い」と見え、retire の `complete` を妨げなくなる。直すときは中身を修復して
    `<name>.json` に戻す。そのセッションはまたセッションになり、与えられたことのない retire の印は持たない。
    tmux セッションがあるものはそのまま残してログに出す（Agent が説明できないものが動いているので疑いのまま）。
    tmux の問い合わせは、exit 1 かつ tmux 自身の「can't find session」「no server running」「ソケットが無い」のメッセージのときだけ「無い」とし、タイムアウト・他の終了コード・「Permission denied」などは「動いているかもしれない」として残す。
    再起動後に Agent が引き継ぐ Managed ランタイム（opencode の `serve` daemon と codex の app-server。
    `MayBeRunning` は、接続拒否か unix ソケット無しのときだけ「動いていない」と答える）が 1 つでも動いているかもしれないときは、
    退避全体を見送り、疑いのまま残した個数を 1 行ログに出す。他の Managed の kind は Agent 自身の stdio 子プロセスか
    プロセス無しなので引き継ぎ対象にならない。引き継げるランタイムを増やすときは、`serve()` の `SetAsideBrokenMetas` の
    呼び出しに probe を足す。上の実行時の扱いは緩めない。
  - meta の `retiredAt` が、終わらせたものを終わったままにする。付けた瞬間から、
    watch の sink は起動も注入もせず、Managed への入力は、自動の出どころのものを `409 session_retired`
    で断り（意図した出どころのものはセッションを起動する。下記）、自動の `/start` も断り、子の枠も取らせず、エンジンは新しい購読と組み込みを断り、予約された
    利用上限の再開も断る。retire の意図（root と retire id）はディスクに残り、途中で終わった retire は（子孫ごと）次の起動で
    Agent が完了させる。各メンバーは gate の中で読む。その retire の印があれば続きをやり、人の start が
    同じ meta 書込みで残す墓標（`retireClearedID`）があれば触らず、どちらも無ければ未到達として初めて印を付ける。
    利用上限の予約経路は印の付いたセッションを断るので、retire は episode にあるものを取り消す。ロックの順は、ライフサイクル gate → retire gate。`POST /sessions/{name}/start` が外すので、利用者が Console から再開すれば
    普通のセッションに戻る。
  - **停止中の Terminal セッションへの入力。** tmux セッションが無いセッションへの
    `POST /sessions/{name}/input` は `409 not_running` を返す。自動実行が停止した（引退の印がある）ときは
    `409 session_retired`。`{"prompt", "when_ready": true}` も同じで、以前は `202` を返し、黙って待ったあとで
    プロンプトを捨てていた。`when_ready` を断るのは、進行中の起動が無いときだけ（`launching`。
    `startSessionTmux` と、経路・実行方式の切り替えハンドラが印を付ける）。起動そのもの（`startSessionTmux`）以降と、経路・実行方式の
    切り替えの全期間は受け付けてペインを待つ。作成の起動前と、開始がライフサイクルゲートを待つ間は印が付かない。
    `202` で `initialPromptState` は（すでに delivered か pending でなければ）pending になり、あきらめると
    `failed` に落ち着く。meta がまだ無い場合と delivered 済みの場合、あきらめはログにだけ残る。state を確定するのは
    pending にした配達だけで、pending の間の後続の送信や運ばれた答えは確定しない。後の開始まで
    プロンプトを保持することはしない。MCP の `send_to_session` は `session_retired` でも `not_running` と同様に再開する。
  - **引退したセッションを再び起動するもの**（#4249。ADR 0137 §6、2026-11-16 の追記）。意図した操作は起動して印を
    外す。利用者本人の操作（開始、運ばれた答え、Managed セッションに打ったメッセージ）と、利用者自身のセッションや
    接続の操作（peer・オペレーターのメッセージ、`resume_session`）である。自動で起きるもの（スケジュール、watch や
    タイマーの通知、予約した利用上限の再開、プルリクエストのフィードバック、プランレビューのレビュアー）は決して
    起動せず、`409 session_retired` で断り、印は残る。2 つの実行方式で規則は同じ。
    - `POST /start` が自動なのは、リクエストに Agent 内部の印があるか、クエリが `origin=automatic`
      （`StartOriginQuery`、`startIsAutomatic`）のとき。それ以外は、知らない値も含めて意図した操作。自動の start は
      操作を記録せず、引退したセッションでは断られる。これより古い Control Plane はパラメータを送らない（スケジュールの
      start は従来どおり意図した操作に読まれる）。これより古い Agent はパラメータを無視する。
    - 引退して停止した Managed セッションへの入力（`resumeManagedAs`）が意図したものなのは、利用者が打った
      （出どころのフィールドなし。`discord`・`slack`）、peer が送った（`peer_from`）、オペレーターが送った（`source` が
      `operator`、または `report_to` 付きで `source` なし）、`/mcp` から来た（ルートが付ける `source` `mcp`）とき。
      自動なのは、`schedule_id`・`schedule_slot`・`schedule_delivery`、またはそれ以外の `source`（`schedule`・
      `schedule-manual`・`notice`・`auto-resume`・`queue`・`spawn`・知らない値）を持つとき。迷ったら意図した操作に
      しない（`deliberateInput`・`deliberateOrigin`）。セッション自身のプランレビュー（auto 有効）のために Agent が
      動かすレビュアーの peer メッセージは自動（`planReviewerAutoReply`）。根拠は、レビュアーの項目に auto のループがあること
      （今有効かどうかではない）なので、断られた・保留された・遅れた再送も出どころは変わらない。停止中のセッションへの peer
      メッセージの前に行う start は送り手を伝え（`?peer_from=`、`StartPeerFromQuery`）、同じように断られる。プランレビュー
      自身がレビュアーへ送るフォローアップは、本文に関わらず自動（`autoInputKey`）。
    - 意図した Managed 入力は `/start` の順序に従い、`resumeManagedAs` の中で取るセッションの retire gate の読み取り側を、
      確認から起動の終わりまで持つ。操作を記録し、起動し、そのあとで印を外す。起動に失敗すれば印は残る。読めない meta は
      疑わしい扱い（断る。起動しない）。印を外せなければ `/start` と同じく `retire_clear_failed`。ロックの順はライフサイクル
      gate → retire gate で、読み取り側を 1 つの経路で 2 度取らない。稼働中のセッション、または引退していない停止中の
      セッションへのメッセージは今までどおりの扱い: 利用者本人の素の `/input` と `/turn` の start/steer は `notePersonAct` が
      act に記録し、出どころ付き（peer・オペレーター・`/mcp`）のメッセージは記録しない。出どころ付きのメッセージが act を残すのは、
      引退したセッションを起動するときだけ。
    - メッセージを届けない操作は、引退して停止した Managed セッションでは断られたまま: 割り込み、キューの編集、
      id による interaction への返答、設定の読み書き、チャットブリッジのボタン選択。
- **キュー配信の最初のターンの終わり方**（ADR 0137 §7）: `queueDelivery` を持つセッションの行に
  `queueTurn: {outcome, ms, endedAt}`。`outcome` は `clean`・`turn-failed`・`turn-aborted`
  （スケジュール実行が記録する値）で、理由を記録しない kind では空。専用の台帳（`status.FirstTurn`）に
  持つ。プロンプトを配る前に用意し、ターンの開始がちょうど 1 回あった後の最初の終了で確定する
  （driver が自分で始めたターンは、記録の状態によらず開始 1 回と数える。create の楽観的な working 書込みを
  確認できるのは、配達入力自身（ClientMessageID）の開始だけで、それ以外の開始・id の無い開始・未確認の
  まま Agent が再起動した場合は ledger を void にする。最初の prompt id も保持する）。
  だから停止で消えず、後のターンが書き換えることもない。それを示せないとき（開始か終了を見逃した、
  間の停止で status が消えた）は、項目を出さないままにする。
  人が中断した最初のターンは `turn-aborted` と読ませ、ブレーカーが数える。Managed driver の
  cancelled の終了は開いている台帳に印を付ける（`status.NoteFirstTurnCancelled`。status の終了理由は
  空のまま）。Esc で Stop フックが走らない Terminal の claude は、ペインの自己修復（`claude.HealIdle`）が
  transcript の `[Request interrupted by user…]` から確定する（ターン開始より古い記録は使わない）。
  そのような根拠がない kind は項目が無いか outcome が空のままで、ブレーカーの 1 分の規則が受け持つ（実行の最後の答えが `Done:` なら悪いと数えない）。

### 再開

- `POST /sessions/{name}/start` は、停止中のセッションを接続せずに再開する。両 driver 共通。
- managed のセッションは driver の `Resume` で開き直す。やり方はプロセスモデルに従う。
  - codex と opencode は、native の id を共有デーモンで resume する。
  - copilot・cursor・kiro・muse は、セッションごとの子を起動し、スロットに記録した会話を開き直す。
  - lcpp は、Agent の中でスロット自身のストアを開く。

  Agent の起動時には、各 kind の `ReconcileManaged` が生きているハンドルを組み直す。
- **エージェント種別は、作業ディレクトリが消えていると再開できない**。home へはフォールバックしない。
  `shell` はフォールバックし、`ssm` は常に home で始まる。
- ⚠️ **claude が再開できるのは、JSONL に本物の user か assistant の行があるときだけ**
  （`claude.JSONLResumable`）。Remote Control が ON だと、**会話の前に `bridge-session` の行が 1 行
  書かれる**。だから「ファイルがある＝再開できる」とすると `--resume` が即死する。再開できない
  ファイルは捨てて、`--session-id` で新しく始める。
  - 関連: entrypoint は新規 Workspace に **Remote Control OFF**（`remoteControlAtStartup: false`）を
    置く。既存の設定ファイルにキーが無ければ一度だけ補う。**利用者が明示した値はそのまま尊重する**。
- ⚠️ **claude は自分で起動し直すことがあり、そのとき session id を落とす。**
  フルスクリーン TUI への切替、サインイン後の再起動、モデル切替などで起きる。再起動の argv は
  **設定系フラグだけ**から組み直されるので、構造上 `--session-id` も `--name` も入らない
  （2.1.239 で実測: 起動コマンドには両方あったのに、生きているプロセスにはどちらも無かった）。
  - **id を失った claude は、ランダムな id でまっさらな会話を始める**。決定的な id の転写は二度と
    現れない。
  - 手当てが無いと、ミラーは「まだ会話はありません」のまま固まり、状態も別の id で書かれる。
    **Console からセッションが丸ごと消え**、使用量・中断検知・報告も一緒に落ちる。
  - 対処は `claude-sid` **台帳**（`internal/agents/claude/sid.go`、`agents.SidStore`）で、
    スロットを claude の実 id へ対応づける。hook が名乗ったときに `AF_SESSION_NAME` を手掛かりに
    記録する。
  - **この変数は tmux セッションの環境にあるので、再起動を跨いで残る**。作業ディレクトリの一致の
    ような当て推量ではなくこれを選んだのはそのため。転写の場所も `--resume` の相手も `LiveSID()` を
    通して決める。

### 会話 id: 捕捉型と押し付け型

会話 id の持ち方は 2 系統あり、壊れ方が違う。

- **捕捉型**: CLI が採番した id を**イベントのたびに**記録し直す。CLI が別のセッションへ移っても、
  次のイベントで追従する。
  - codex（hook）、opencode（plugin）、agy と kiro（ディスク探索）。
  - 実測でドリフト 0（codex 58/58、opencode 16/16）。
- **押し付け型**: 我々が採番した id を渡し、以後はそれが使われている前提ですべてを引く。
  **CLI がその id を使わなくなった瞬間に、静かに壊れる**（上の claude の例）。
  - claude と copilot（`--session-id`）、cursor（`--resume`）。
- muse は開始時は押し付け型。AF が UUIDv7 を採番し、MSP の `session/start` がそれをそのまま採用する。
  ただし AF が記録するのはその応答が返した id とパスで（`internal/agents/muse` の `museSession`）、
  保存される id は前提ではなくホストの答えである。それを持つストアのキーはスロット。
- lcpp はどちらでもない。ストアのキーがスロットそのもの。

**id を押し付ける kind を足すときは、回収経路も必ず一緒に出すこと。**

- claude には上の hook 由来の台帳がある。状態 hook を持たない copilot と cursor はディスクから拾い
  直す（`ResolveImposedSID`、`internal/agents/imposedsid.go`）。
- 回収が走るのは、押し付けた id が CLI 側のどこにも無いときだけ。
- 候補を採るのは、ディレクトリが一致し、スロットより後に作られ、他のスロットが取っていない候補が
  **ちょうど 1 つ**のときだけ。**曖昧なら何もしない**。他人の会話を映すのは、固まったままより悪い。
- 手掛かりは、copilot が `session-state/<id>/workspace.yaml` の `cwd` と `created_at`。cursor は
  `projects/<cwd のスラグ>/agent-transcripts/<chatId>/` で、作成時刻はそのディレクトリの mtime
  （追記では動かない。実測）。

### その他のセッション操作

- ⚠️ **tmux のターゲット指定は前方一致**。`claude_foo` が `claude_foo-sh` に一致し、取り違えや
  誤 kill が起きうる。**このリポジトリのターゲット参照はすべて完全一致形**（`session.ExactTarget`、
  `=name`）。`capture-pane` や `send-keys` のようなペイン単位のコマンドは先にペイン id を引く
  （`tmuxx.SessionPaneID`）。`=name` ではペインを指せないため。
- **fork**（`POST /sessions/{name}/fork`）は会話を引き継いだ新しいスロットを分岐させる。kind と driver
  は元と同じ。
  - 任意のボディ `{"at": <anchorId>, "include": bool}` を付けると、**過去の発言の時点**から分岐する。
    アンカーは `transcript.Turn.AnchorID`（kind ごとの不透明な id）で、できるかどうかは各 kind の
    `ForkAtResolver` が答える（`agents.ErrForkAtRoute` → `fork_at_unsupported`）。
  - 実現手段は kind で割れる。
    - codex と opencode は runtime の公式パラメータを使うので、managed が要る。
    - muse は runtime の切り取り点を使う。
    - claude と copilot は転写の写しを切り詰める。TUI でも動く。
    - lcpp は自分のストアを切り詰める。
  - どの kind が fork できるかは [ref/agents](../../guide/ref/agents.ja.md)。
- **driver の切替**（`POST /sessions/{name}/driver`）は、同じ会話を止めてもう一方の driver で再開する。
  両方の driver を持つ kind が対象。ターンの実行中は断る（`409 busy_switch`）。kind・ディレクトリ・
  native の id は保つ。
  - codex を managed から Terminal へ移すのは停止したセッションだけ（`409 codex_stop_first`）。直接起動の
    codex TUI は共有 app-server が読み込んでいるスレッドを開けず、サーバーは最後の購読者が離れて約 70 秒後に
    スレッドを下ろす。そこで `DropHandle` は writer に加えて読み取り専用のオブザーバにもスレッドを手放させ、
    まだ読み込まれているスレッドを resume する Terminal 起動は `409 codex_releasing` で断る
    （`codex/release.go`。`thread/loaded/list` を 1 回読む）。
- **作成時のモデル解決**（`resolveLiveModel`。codex・copilot・opencode・lcpp）は、指定されたモデルを
  live のカタログに照らし、ピッカーの表示名や一意な略称を完全な識別子へ展開する。
  - **曖昧か使えないモデルは、clone や worktree の前に `400 bad_model` で断る**。「起動してから無効な
    モデルで落ちる」罠を封じるため。lcpp は空のモデルも断る。
  - 利用者が隠したモデルは、kind を問わず断る（`model_hidden`）。
  - カタログを読めないとき（オフライン、CLI 未導入）は指定値をそのまま使い、起動を続ける。
  - ⚠️ Free プランの copilot は**カタログが無く auto だけ**で、**auto は `--effort` を受け付けない**。
    だから起動コードは**具体的なモデルのときだけ**このフラグを渡す。auto に付けると起動に失敗し、
    Free の利用者が毎回踏む。Console の `useEffortOptions` もその場合は既定だけを出す。
- **タイトルとブランチ**: `POST /sessions/{name}/title/{suggest,accept,dismiss,set}` は会話から表示名を
  提案し、設定する（作り直しも `suggest`）。`suggest-branch` は会話からブランチ名を提案し、
  `rename-branch` がそれを適用する。

## 4.3 エージェント種別を統合する型

kind は `internal/session/session.go` の `Kind*` 定数で、claude・codex・cursor・opencode・agy・copilot・
kiro・lcpp・muse と、shell・ssm。どれが Managed・ターミナル（CLI）・両方に対応するかは
[ref/agents](../../guide/ref/agents.ja.md)。**足し方は [20 エージェント種別の追加](20-add-an-agent.ja.md)**。
この節は型の説明。

### managed driver と既定の出どころ

managed driver は `managedDrivers`（`internal/sessionx/session_turn.go`）に登録され、それぞれ
`Capabilities.ProcessModel`（`internal/agents/<kind>/driver.go`）でプロセスモデルを宣言する。

| `ProcessModel` | kind | 何が動くか |
|---|---|---|
| `shared-daemon` | codex、opencode | Workspace に 1 つのデーモン（codex の app server、`opencode serve`）。セッションはその上のスレッド |
| `per-session-child` | copilot、cursor、kiro、muse | セッションごとに子プロセス 1 つ。copilot・cursor・kiro は ACP（`acp.go`）、muse は MSP（`internal/msp`） |
| `in-process` | lcpp | Agent 内のコード。子プロセスは無い |

- **Agent 自身は、driver 未指定を `tui` にする**。例外は `Caps().ManagedOnly` の kind（lcpp、muse）で、
  こちらは `managed` になる（`HandleCreateSession`）。
- **利用者が見る「既定は Managed」は呼び出し側が決めている**。Console の起動 UI は、registry の項目が
  `managedDriver: true` の kind（`console/src/agents/registry.ts`）を managed で起動する。コンテナ内
  MCP の `create_session` は codex・opencode・copilot・cursor・kiro に `managed` を送る（`mcp_fleet_spawn.go` の `create_session`）。
  CP 側の呼び出し元も同じで、CP の MCP の `create_session`（`control-plane/internal/mcpsrv/mcp.go`）と
  スケジューラの `agentkinds.InjectDriver`（`control-plane/internal/agentkinds/launch.go`）がこれらに `managed` を送る。
  driver 無しの素の `POST /sessions` は `tui` になる。
- 両方の driver を持つ kind を足すときは、4 つの呼び出し側すべてに足すこと。

### 新しい kind が埋める面

**kind は対応する driver の面を埋める**。面は毎回同じ。どれもコード上の契約で、以下では claude・
codex・opencode を実例に使う。
どの kind がどの driver に対応するか、利用者が各 kind にどうログインするかは
[ref/agents](../../guide/ref/agents.ja.md)（ログインは
[サインイン方法](../../guide/ref/agents.ja.md#サインイン方法)の節）。ログインのフローは
[08](08-integrations.ja.md)。

- **tmux での起動と id の持ち方**（Terminal の経路を持つ kind）: kind の `BuildLaunch` が
  `agents.LaunchPlan` を返す。id を捕捉するか押し付けるかを先に決めること（§4.2）。managed 専用の kind
  （`Caps().ManagedOnly`: lcpp、muse）にこの面は無く、`BuildLaunch` は常に `ErrNoTerminalRoute` で
  断る。
  - claude は押し付ける。新しいスロットは `--session-id`、既存のスロットは `LiveSID()` を通した
    `--resume`。ほかに `--name`・`--model`・`--fork-session`。
  - codex は捕捉する。`codex resume <id>` か `codex fork <id>` を直接起動し、共有の app server は
    経由しない。id は hook が記録し直す。
  - opencode は捕捉する。`opencode --session <id>` で、id は plugin が記録し直す。
- **managed での起動**: `managedDrivers` に登録した `Driver`。何を動かすかは `ProcessModel`（上の表）
  に従う。
  - codex: 共有 app server の `thread/start` / `thread/resume`
  - opencode: 共有サーバーの v1 session API とイベントストリーム
  - lcpp は外部の API を呼ばない。`Resume` が Agent の中でハンドルを作り、自分のストアを開く。
- **会話の正本と転写の読み元**: どちらも kind ごとに決め、読み元には kind 自前の転写リーダーを
  付ける（§4.7）。
  - claude・codex・opencode: 両 driver とも、CLI の native のストアが正本で読み元でもある。
    claude の JSONL、codex の rollout JSONL、opencode の SQLite（`message` / `part`）。
  - lcpp: 自分のストアが正本で読み元でもある。会話の写しはほかに無い。
  - muse: **会話の正本は muse のホスト**。転写は、live の item ストリームから我々のストアへ書いた
    **表示用のミラー**から読む（`muse/transcript.go`）。ミラーを置くのは、転写がローカルのディスク
    読みでなければならず、ホストを起動してはいけないため。ホストのディスク上のログは内部の
    runtime 形式で、安定の約束も無い。ミラーの書き込みに失敗しても、セッションは止めない。
    Agent が見ていない間に走ったターン（ターンの途中で Agent が落ちた場合）はホストには残るが、
    ミラーには無い。ホストの `session/read` から埋めるのは #1197。
- **live 状態**は kind が出すものを状態ストアへ正規化する（§4.4）。
  - claude: hook と tmux のプローブ
  - codex: managed では runtime のイベント。TUI では working / idle を hook で、取りこぼしたターン
    終了と保留中の質問を rollout で拾う。
  - opencode: managed ではサーバーのイベント、TUI では plugin
- **資格情報の置き場**は、kind が状態を書くほかの場所と合わせて、ファイルシステムの denylist
  （`fsDeny`、§4.6）に入れること。
  - claude: `CLAUDE_CONFIG_DIR`（閲覧できる home の外へ退避）
  - codex: `~/.codex`
  - opencode: プロバイダキーは暗号化ストアに置き、opencode 自身の OAuth サインインは
    `~/.local/share/opencode` の下。キーは TUI のセッションへは `LaunchPlan.Env` で届く。共有の
    `opencode serve` はプロセスの環境（`cmd.Env`）として受け取り、起動時に一度だけ読む。だから
    キーの変更はデーモンの再起動を待つ。再起動は Console が勧める（設定 → エージェント、
    `POST /connections/opencode/serve/restart`）。実行中のターンを drain し、タイムアウト時点で
    まだ動いているものは打ち切るので、Agent が自分の判断で行うことはない。

- ⚠️ **環境変数は `tmux new-session -e` でプロセスへ届ける**（`agents.LaunchPlan.Env`、適用は
  `startSessionTmux`）。**秘密をコマンドの前置にしてはいけない**。前置は `/proc/*/cmdline` と tmux の
  `pane_start_command` に載り、Workspace の中の何からでも読める。前置にするのは秘密でない
  ツールチェーンの export（`toolchainShellPrefix`: `JAVA_HOME`・node・`TZ`）だけ。
- ⚠️ **子プロセスは必ず回収する。** Agent は PID 1 ではないので誰も回収してくれず、Wait されない子は
  `<defunct>` のまま PID を永久に漏らす。
  - `Run`・`Output`・`CombinedOutput` は中で Wait するので安全。
  - **自分で起動する（`cmd.Start`、`pty.Start`）なら、失敗を含むすべての経路で Wait に到達させること。**
  - 漏れやすいのは「起動タイムアウトで kill して return」する経路で、codex と opencode のデーモンで
    実際に起きた。
  - ログインフロー共通の `agents.Flow.Close()` は kill も Wait もする（`internal/agents/flow_test.go`）。
- ⚠️ **codex の hook は claude と同じ入れ子のスキーマ**（`hooks.<Event>=[{hooks=[{type,command}]}]`）。
  平らに書くと**パースは通るが黙って発火しない**。その結果 resume が新しい会話を始めてしまう。
- **rtk（トークン節約のプロキシ）の配線は kind ごとに違う**（`agent_rtk.go`）。イメージに rtk が
  あるときだけ。
  - claude: `PreToolUse`/`Bash` の hook
  - opencode: コマンドを書き換える plugin
  - copilot: `preToolUse` の hook
  - codex と agy: **`AGENTS.md` の指示ブロックで、ベストエフォートでしかない**

  オン・オフはその成果物の有無で表す。codex・opencode・agy・copilot は永続設定（`rtk.json`、
  `GET/PUT /agents/rtk`）が正で、起動時に適用し直す。claude は設定ファイルの hook そのもの。

### managed の境界

- 境界は `internal/agents/driver.go` の `Driver`・`ThreadHandle`・`Capabilities` 型。
- `POST /sessions/{name}/turn` は driver に依存しない。managed は構造化 API へ、TUI はキー入力の経路へ
  振り分ける。
- `/respond` と `/settings` は managed だけ。TUI のセッションには
  `501 respond_unsupported` / `settings_unsupported` を返す。
- **CLI が読める native のストアを持つなら、会話の本文を独自のストアへ複製しない。** native の
  ストアが読みの正本のままで、転写は出口で正規化する
  （[decisions/0015](../decisions/0015-agent-managed-driver.ja.md)）。例外は上に書いた lcpp（ストアが
  会話そのもの）と muse（ストアはホストの会話の表示用ミラー）
  （[decisions/0093](../decisions/0093-lcpp-agent-kind.ja.md)、
  [0095](../decisions/0095-muse-agent-kind.ja.md)）。

## 4.4 状態バッジ

- 保存される状態（`internal/status`）は **working / idle / question**。question を細かくした `plan`
  （承認待ちの計画）と `permission`（承認待ちのツール）もある。
- ターンの終わりには遷移ラベルも付く。通知には使うが、保存される状態ではない: `failed`・`aborted`・
  `blocked`・`auth`・`limited`・`spend_limit`（`internal/agents/notify.go`）。
- 保存先はセッションごとに 1 ファイルで、`~/.local/state/agent-fleet/session-status/` の下。

**hook は `session-status` サブコマンドを呼ぶ**（`RunSessionStatusHook`）。

- claude は状態を渡し、id は hook の stdin から読む。
- opencode の plugin は状態と id を渡す。
- codex は状態・id・`codex` を渡す。

**claude の hook**:

- `UserPromptSubmit` → working
- `Stop` → idle
- `PreToolUse` の matcher `AskUserQuestion` → question、`ExitPlanMode` → plan
- `permission_prompt` の通知 → permission
- `PreModelSwitch` → `permissionDecision: "allow"` を出力するだけの `printf`。`/model` が claude の「Switch model?」
  キャッシュ警告ダイアログで止まらなくなる（#1920。バイナリ解析による推定で、実機では未確認）。effort 変更のダイアログはこのフックを通らないため対象外。
- `MessageDisplay` → `message`（状態は変えない）。流れてくる返答を行ごとに記録する。保留中の質問カードが質問の上に出す文章と、
  ターンの実行中に `/messages?live=1` が返す「書いている途中の返答」の元になる（`status/livetext.go`、#1250）。

**hook は加算でマージする**。起動時と、claude を起動する直前に行う（`EnsureStatusHooks`）。
**`PreToolUse` は matcher 単位で登録する**ので、rtk の hook（`Bash`）と状態の hook が共存し、
**片方を切り替えてももう片方を壊さない**。

managed driver はどれも runtime のイベントから同じストアへ書く。Console は 4 秒ごとにポーリングして
バッジを描き、人の手が要る遷移（working → idle、question への遷移）でブラウザ通知を出す。

### 端末通知（OSC 9 / 99 / 777）

プログラムは OSC 9（iTerm2）・OSC 99（kitty）・OSC 777 `notify`（rxvt / Ghostty）で端末にデスクトップ
通知を頼める。**そのバイト列を見られるのは `pipe-pane` の記録係（`record-terminal`）だけ**。接続用の
WebSocket が運ぶのは tmux の再描画で、tmux はこのシーケンスを飲み込む。記録係はストリームを走査し
（`internal/oscnotify`）、送信箱に `terminal-notification` イベントを置く（`sessionx.TerminalNotifier`）。
tmux 3.5a で実測: 素の OSC も tmux のパススルー包み（`ESC P tmux; … ESC \`）も、`pipe-pane` へバイト
単位でそのまま届く。

- **通知ではないもの:** `OSC 9;<数字>…` は ConEmu の制御群（`9;4` は agy と opencode が毎ターン出す
  進捗バー、`9;9` はシェルの cwd）。kitty の `p=?` は機能の問い合わせ。
- **hook で状態を出す kind では捨てる**（claude・codex・opencode。`terminalNotifyHasHooks`）。
  回答完了・質問・承認はすでに hook が送信箱に入れているので、OSC の通知は同じ瞬間を二度知らせる
  ことになる。cmux も同じ規則で、claude の `preferredNotifChannel` を `notifications_disabled` に
  している。
- **セッションごとに間引く**: 30 秒以内の同じ文面は捨て、1 分に 5 件まで。
- 解釈するのは 7 ビットの導入子と終端子だけ。0x9c/0x9d は日本語の UTF-8 の継続バイトで、C1 制御
  ではない。

各 kind が出しうるもの（バイナリを読んだ結果。2026-09-27。実機での捕捉はしていない）:

| kind（版） | 出すもの | 備考 |
|---|---|---|
| claude 2.1.283 | 既定では何も出さない | `preferredNotifChannel=auto` は端末から方式を選び、tmux の下では何も見つけない。`iterm2` / `kitty` / `ghostty` を選ぶと OSC 9 / 99 / 777 を出し、`$TMUX` があれば tmux のパススルーで包む。こちらでは変えない（hook が正）。 |
| codex 0.157.1 | 既定では何も出さない | `tui.notifications` と `notification_method = osc9 \| bel`。有効にしない（hook が正）。 |
| opencode | OSC 9;4 の進捗。OSC 99 は `p=?` の問い合わせの後ろにある | tmux は問い合わせに答えない。 |
| agy | OSC 9;4 の進捗だけ | 入力待ちの間は通知しない（`agents/agy/pending.go`）。 |
| copilot、cursor、kiro | 見つからない | — |
| shell | 利用者が動かすもの次第 | 一番の受益者。 |

**claude の `PushNotification` ツールは hook から受ける。** このツール（2.1.286。
`tengu_kairos_push_notifications` フラグの裏で既定はオフ）は手元の通知を `preferredNotifChannel`
経由でしか出さず（＝OSC。上のとおり捨てる）、claude の Notification hook もこれには発火しない。
そこで `EnsureStatusHooks` が matcher `PushNotification` の `PostToolUse` に
`workspace-agent session-push-notification` を足し、`tool_input.message` を
`proto: "claude-push"` の `terminal-notification` として送信箱に入れる
（`sessionx.recordPushNotification`）。cmux と同じやり方。

- `tool_response.disabledReason` が `user_present` か `config_off` なら**送らない**。claude 自身が
  何も通知せずに戻る場合だから。`no_transport` は*モバイル*プッシュが無いだけで手元の通知は出て
  いるので、転送する。
- **一度だけ届く。** OSC 経路は claude を捨てるので二経路が両方届けることはない。1 回の呼び出しで
  hook が二度発火しても（別プロセスで並行しても）、`tool_use_id` を鍵にした `notice.PutOnce` が
  吸収する（確認・Put・印の書き込みをファイルロックの下で行い、印は Put の後に書く。途中で
  殺されたプロセスは再送の余地を残し、通知を失わせない）。
- **`session-status` の状態ではなく専用のサブコマンド。** `settings.json` が古い Agent を指すことが
  ある（`paths.ConfigExePath` はインストール済みのバイナリを選ぶ）。古い `session-status` は知らない語も
  そのまま状態として書く（実測: `state:"push"`）。古いディスパッチャは知らないサブコマンドを
  exit 2 で断り、何も書かない。
- **想定外のペイロードでは何もしない**（文面が無ければイベントも無い）。形（`tool_input`
  `{message, status}`、`tool_response` `{message, pushSent, localSent, disabledReason, sentAt}`）は
  バイナリから読んだもので、実際の呼び出しを捕捉したものではない。
- セッションの状態は変えない。同じツールにも、ほかのツールと同様に `PostToolUse` の心拍が発火する。

## 4.5 チャットとアシスタント（headless CLI）

- **チャットは tmux セッションではない。** Agent 内の並列サブシステムで、CLI を headless で自前の
  会話ストア（`~/.config/agent-fleet/chats/<id>.json`）と組にして動かし、SSE で流す
  （`POST /chat/conversations/{id}/stream`、[05](05-api.ja.md)）。バックエンドは `chatx.ChatProviders`
  で、claude・codex・opencode・agy・cursor・lcpp・muse。
- **claude の資格情報は、対話セッションと同じ 1 ファイル**（`CLAUDE_CONFIG_DIR`）。
  - 以前の symlink と書き戻しの方式は廃止した。refresh は一時ファイルと rename で書くので、**リンクが
    実ファイルに化け**、2 つのプロセスが別々の refresh token を持ちえた。
  - 利用者とプロジェクトの設定は `--setting-sources ""` で、ほかの MCP の項目はサーバーを付けるとき
    `--strict-mcp-config` で締め出す。
  - 旧専用 config ディレクトリの転写は、一度だけ作成のみで移す（`migrateLegacyChatClaudeProjects`）。
- **フォールバックは見える。** 会話の `agent` は希望した値。各メッセージの `agent` と会話の
  `active_agent` には**実際に動いたバックエンド**を記録する。ストリームは最初に `agent` フレームを
  送るので、UI は切替に即座に追従し、嘘をつかない。
- **コンテナ内の stdio MCP サーバー**（`workspace-agent mcp-stdio`）をチャットに付ける。トークンも
  egress も要らず、身元は Workspace そのもの。
  - claude には `--mcp-config`、codex には `-c mcp_servers.af.*`、opencode には `OPENCODE_CONFIG`、
    agy にはサーバー一覧で渡す。cursor・lcpp・muse のチャットには付かない。
  - **既定は読み取りだけ**。`--write` で書き込み系が加わる。
    セッションの起動・操作・停止・削除、メモ、スケジュール、ブラウザ操作、掃除など。
  - ツールは 1 つずつ、ファミリーのファイルに `toolSpec` として置く（`internal/mcpx/mcp_toolspec.go`）。
    面ごとのスキーマ、呼び出し側のゲート、引数の読み方、ハンドラーをまとめて持ち、広告する一覧と
    振り分けはそこから導く。
  - **ゲートは見えるツールの集合で、権限プロンプトではない。** CP の MCP エンドポイントとは、意図して
    実装もスコープも分けている。
- **対話 CLI には、もっと狭い 2 本目のサーバーを置く**。`mcpreg` の組み込み `af` で、
  `mcp-stdio --self-report --chromium-attach` を起動する。
  - 自己報告のツール（`af_report`・`af_stop_after_turn`・`propose_session_handoff`）は常に広告する。
  - 小さな観測用のツール（セッションの状態と使用量、メモ）も常に広告する。`branch_name` も常に
    広告し、ブランチ名リゾルバー（`POST /repos/{name}/branch-name`）に、既定では呼び出し元自身の
    作業コピーについて尋ねる。Chromium アタッチの 7 本は `--chromium-attach` で付く。
  - 利用者の設定で `--peer-messaging`・`--image-gen`・`--fleet-spawn`・`--session-search`・`--agent-memory`
    が加わる（`builtinRunArgsFor`）。`--session-search` は既定でオンで、`search_sessions` を広告する
    （ADR 0110）。`--agent-memory` は既定でオフで、`memory_*` の 5 本を広告する（ADR 0108）。呼び出し元の
    セッション名を付けて Agent のループバック専用ルート `/agents/memory/entries` を呼び、その名前が記録する
    書き手とプロジェクトの範囲を決める。スイッチがオフの間、それらのルートは断る。
  - 広告していないツールは、呼ばれても断る（`mcpAdvertised`）。
- **codex の無人承認**: headless のチャットには承認 UI が無い。`-a never` に加えて、付けた MCP
  サーバーを `default_tools_approval_mode="approve"` にする。無いと呼び出しがすべて取り消される。
  **読み取り専用のサンドボックス（`-s read-only`）は保つ**ので、MCP は動くがシェルやファイルの変更は
  できない。
- **アシスタント**（`/assistants*`）は、persona・モデル・知識・ツールの範囲（`af_read`・`af_write`・
  `none`）を持つテンプレート。問い合わせ（`ask_assistant`）は**ツールを強制的に切った** 1 ターンで
  動く。1 ホップで副作用なし、を指示でなく構造で保証する。
- **モデル解決**（`ResolveChatModel`）は作成時にモデルを会話へスナップショットし、以後書き換えない。
  プロバイダが既定を変えても再現性を守るため。
  - 順序は、明示のモデル、利用者のエージェント別の行（ui-prefs の `assistantModels`）、live の
    カタログから選ぶ推奨モデル（`recommendedAssistantModel`）。
  - ただし**会話が持つモデルは 1 本で、作成時のエージェント向け**。実際に別のバックエンドが動くとき
    （フォールバック、途中切替）は、`chatModelFor` が*その* CLI の設定から選び直す。**保存値を
    そのまま渡すと、他社のモデル id を食わせることになる。**
- **会話の途中でのエージェント切替**は `PATCH /chat/conversations/{id}` の `agent`（`title` も受ける）。
  ターンの実行中は断り（409）、headless チャットの無い kind も断る（400）。
  - ピン留めとモデルを差し替え、お知らせを 1 行足すだけ。**バックエンドごとの resume ハンドルと
    メッセージカーソルは残す**ので、戻せば native のセッションが続きから使える。
  - 相手のバックエンドが見ていない履歴は次の送信で再生する（`syncProviderPrompt`）。フォールバックと
    同じ経路。
- **`POST /chat/ask`** はステートレスな助言 1 ターンで、ツールは常に off。アシスタントを名指しした
  リクエスト（id、次に完全一致の名前）はその persona・モデル・knowledge を載せ、存在しない名前は
  `404 chat_assistant_not_found`。名指ししないリクエスト（Console のメモ整理と読み上げ要約）は素のターン
  になる: アシスタントの persona も knowledge も無く（汎用のチャット persona と出力ルールは付く）、使える headless エージェントの既定とそのモデル既定で動く。

### 刷新後のアシスタントが使う事実

`GET /assistant/facts`（`internal/assistfacts`、[ADR 0159](../decisions/0159-assistant-renewal.ja.md)
の決定 3）は、利用者を待っているものを返す。セッション、未保存の作業がある作業コピー、プルリクエスト、
切れたサインインの 4 種類。モデルは動かさない。次のメインの会話が同じ収集を読む。このルート自体を呼ぶものは無い。

- **読めなかったものは省かずに伝える。** 6 つの `sources` は、読めたかどうかと、欠けているもの
  （`unreadable`・`never_measured`・`stale`・`busy`）を持つ。一覧が空なだけでは「やることが無い」を意味しない。
- **事実は `key`（対象）と `version`（今回の発生）を持つ。** `AgentStateDir` の
  `assistant-facts/versions.json` に記録し、いったん消えて戻った状態には別の version を付ける。
  欠け、読み取りの失敗、判定できなかった条件では、発生は終わらない。
- **抜粋は `?extracts=1` のときだけ返す。** 回答待ちの質問か計画、続いて、休んでいるセッションの
  1 日以内の最終回答を新しい順に。合わせて 20 件までで、残りは `extractsLeft` が数える。
  回答のために読むログは 40 本までで、Agent がターンを見たセッションを先に読む。それを超えたセッションは、
  回答の有無が分からないまま数に入る。全文を検査してから
  切り詰め、検出があれば全文を落とす。事実の文字列（タイトル・フォルダ・ブランチ・表示名・URL）は検査して
  いないので、モデルや通知に渡す前にそれぞれ `assistfacts.Clean` を通す。
- **最終回答は、ターンが完了したというエージェント自身の記録からだけ引用する**
  （`agents.FinalAnswerReader`）。記録と本文は一度に読む。

  | 種別 | 最新のターンの記録 | 本文 |
  |---|---|---|
  | claude | `end_turn` と、それを閉じる、フックに止められていない Stop の要約 | `end_turn` の記録 |
  | codex（マネージドのみ） | エラーの無い `task_complete` | その `last_agent_message` |
  | opencode（マネージドのみ） | `succeeded` の `idle` | その直前の、finish が `stop` の assistant メッセージ |
  | muse | Agent が保存した `completed` の終端 | そのターンの最後のメッセージ（短縮されていないもの） |

  CLI がターンの脇に書くもの（手動の圧縮、ローカルのコマンド、モデルの切り替え）は読み飛ばす。読むのは
  そのセッションに記録された会話だけで、同じディレクトリの別の会話は読まない。
  agy・copilot・cursor・grok・kiro・lcpp・pi には回答の抜粋が無い。そうした記録を読む処理が無いため。
  ターミナルの codex と opencode にも無い。画面が、記録とは別の会話を表示していることがあるため（#7401）。
  中断・失敗・実行中・次のターンに追い越されたターンと、claude が使用上限で畳んだターンも引用しない。
- **Agent 自身のターンの記録は、回答を取り下げるためだけに使う。** ログより新しいターンを知っているときに
  取り下げ、フォークには自分のターンがあることを求める。本文が無い理由は `missing` が示す
  （`unproven`・`unreadable`・`withheld`）。示すのは、1 日以内のターンの開始か終了を Agent が見たセッションだけ。
  その記録が無いセッションは、引用するものが無ければ載せない。
- **セッション一覧のポーリングも兼ねる。** 副作用は `GET /sessions` と同じで、停止したセッションに印を付け、
  ここで初めて見えたターンの終わりを通知し、プルリクエストを裏で更新する。tmux かセッションの記録を
  一覧できないときは、そのどれも行わずに止まる。

### メインの会話

`internal/assistmain` は、刷新後のアシスタントが話したことを残す
（[ADR 0159](../decisions/0159-assistant-renewal.ja.md) の決定 2）。`POST /assistant/main` は
Control Plane の事実を受け取って Agent 自身の事実と合わせ、メッセージ、待っているものすべて（決まった順）、
両側の `sources` を返す。`POST /assistant/read` はどこまで読んだかを記録し、前には戻らない。

- **まとめは、メンバーの現地の日付で 1 日 1 通。8:00 から書く。** 挙げる事実は
  最大 3 件で、残りは件数だけを持つ。`dayTerms` の版の最初の案内が画面に出ていて、止められていなければ、`RunDay` が 8 時台に、
  画面が開いていなくても書く。このとき Agent は、Control Plane の事実を自分で取りに行く（`GET /internal/assistant-facts`）。
  取れない間は書かない。片側だけのまとめが、その日の場所を取ってしまうため。それ以外のときは、8:00 を過ぎて最初に画面を開いたときに書く。
  それより前に開いたときは、前回のまとめを見せる。自分で書いたまとめは、待っているものがあれば通知する。静かな時間に当たるときは、明けてから通知する。
  まとめの材料になった出来事は、「やること」に残したものも含めて、日中にもう一度は伝えない。その一覧と、その日のタイムゾーンは、まとめと一緒に保存する。タイムゾーンを変えても、始まった日が終わるまでは変わらない。日付は要求を受けた時点のもので、日付をまたいだ
  収集が翌日のまとめの場所を取ることはない。
- **モデルが書くのは、そう案内した送り先に限る。** Console は送り先（エージェントの種類とモデルの経路）を
  名指しした固定の最初の案内を出し、画面に出たことを署名付きの `POST /assistant/voice` で伝える。それまでの
  あいだ、別の送り先になったとき、メンバーが止めているとき、呼び出しに失敗したときは、決まった文になる。
  `chatx.OneShotDenyAllTo` は、その呼び出しのために解決した経路と送り先をもう一度比べ、事前確認のあと、
  文を渡す直前にメンバーの選択ももう一度確かめる。要求には Control Plane のメンバー由来の署名が要る。
  署名が無ければ（古い Control Plane や、ワークスペースのセッションから）、会話は返すがモデルは書かない。
- **呼び出しの前に、予約を残す。** メッセージは呼び出しの前に、決まった文のまま（`said.state` が `writing`）
  保存し、呼び出しは応答と並行して動く。経過は `GET /assistant/messages/{id}` で、事実を集め直さずに読める。
  失敗したものと、途中で Agent が終わったものは `failed` と読み、二度と呼び出さない。予約は、
  決まった文で受けた操作の分も含めて `assistant-main/claims.json` に、会話と分けて残す。壊れた会話は空から始まり、古い Agent は知らない項目を落として
  保存するため。このファイルを読めないあいだは、モデルは書かない。「新しいまとめ」は操作の
  id を `refresh` で送る。同じ id が何度届いても書くのは 1 通で、毎日のまとめを止めていても使える。
- **呼び出しにはツールが無く、渡すものも返るものもデータとして扱う。** 事実には `key` ではなくその場限りの
  id を付け、セッションの抜粋（メンバーが切っていれば渡さない）と、前のメッセージで伝えたかどうかを添える。返答は
  書き出しと、最大 3 件の提案。入力に無い事実を指す提案は捨て、各項目は保存の前に検査し、リンクと操作は
  事実だけから作る。最初の指示への追記は、開始の候補がある事実にだけ残し、Console が決まった指示の下に全文を見せる。
  呼び出しの途中で止めたり、抜粋を切ったり、送り先が変わったりしたときは、返った文を捨てる。
- **日中は `RunDay` が 2 分ごとに見て、新しい出来事について多くても 1 通だけ書く。** 対象は、チェックの失敗、コンフリクト、
  マージできるようになったプルリクエスト、切れたサインイン、失敗したターン（一緒に起きたことを 1 通にするため 3 分待つ）と、
  15 分待っているセッション。`dayTerms` の版の最初の案内が画面に出るまでは、収集もしない。前の版は「まとめのほかには
  呼び出さない」と案内していたため。モデルが書くのは、その案内が名指しした送り先に限る。それ以外のときと、使えるモデルが
  無いときは、決まった文になる。呼び出しの前に、出来事（key と version）と 1 日の上限の枠を `assistant-main/day.json` に予約する。
  メッセージは、呼び出しのあとに事実を集め直してから保存する。途中で Agent が終わると 1 通失われるが、二重には書かない。
  モデルに渡した事実のどれかが変わっていれば、返った文は捨て、残りを決まった文で伝える。事前確認のあと、
  文を渡す直前にも集め直す。収集や通知に失敗したときと、情報源を読み直せなかったときは、モデルを
  呼び直さずに次の回でやり直す。メンバーがオンにしてから最初に見たときにすでにあったものは、新しい出来事として扱わない。上限を超えた出来事は、次の日以降も「やること」に並ぶだけになる。
  1 日の日付・タイムゾーン・上限は、その日の始まりに決まる。静かな時間には書かない。画面に出ているセッション
  （操作している人がいる間、Console が `POST /assistant/screen` で伝え、メモリに 90 秒だけ残す）と、スレッドの行がすでに伝えた出来事についても書かない。
- **日中のメッセージの通知（`assistant-message`）は、ほかに通知の無い出来事を含むときだけ出す。** 止められたセッション、
  AWS と Google Cloud 以外のサインイン、それにプルリクエストのフィードバックがオフのときのチェックの失敗とコンフリクトがこれにあたる。
  通知にメッセージの文は入れない。Console は、そのメッセージが画面に出た時点で既読にする。
  ほかのメッセージは、開いている画面が `GET /assistant/voice` の `latest` で気づき、`refresh` を `look` にして読み直す。このときまとめは書かない。
- **案内したことと選んだことは `assistant-main/voice.json`。** 日中のメッセージの分は、古い Agent が知らない項目を落として
  保存するため、隣の `day-voice.json` に分ける。 壊れていれば「止めている」と読み、読めない
  ときは何も送らない。
- **メンバーが隠したものは `assistant-main/hidden.json`** に残す。中身は、1 回ごとの出来事（署名付きの `POST /assistant/hide`。
  `key` と `version` で指し、「あとで」はメンバーの次の日の 0 時まで、「不要」は `version` が変わるまで）と、オフにした情報源
  （`POST /assistant/voice` の `source`）。どちらも新しいメッセージに入れず、モデルにも渡さない。文を渡す直前と、返答を保存する前にも
  確かめ、渡したものをあとで隠したときは返った文を捨てる。抜粋を渡した呼び出しは、何かが新しく隠されただけでも捨てる（取った 1 日の枠は戻らない）。隠した事実が指すセッションの抜粋も渡さない。応答にはこれらの事実も残し、`hidden` と `voice.sources` を添える。Control Plane は、自分の事実が欠けた応答を
  受け付けないため。分けて見せるのは Console。壊れたファイルは、すべてオフと読む。読めないあいだは、会話を返さない。
- **文には、元になった情報源の名前を残す**（まとめとスレッドの `from`）。そのどれかがオフになったら、モデルが最初の指示に
  足した文は見せず、それを含んだままの操作は古いものとして断り、その指示で始めたセッションの抜粋もモデルに渡さない。
  `from` には事実ごとの短いハッシュも入る（200 件まで。超えたら、どれかを隠しているだけで触れているものとして扱う）。あとで隠した事実に触れているかもしれない指示で始めたセッションの抜粋も、モデルに渡さない。
  「開始」ではこれを確かめない。メンバーが指示を読んでから押すため。`from` の無い、古い Agent の文は、すべての情報源から作ったものとして扱う。
- **モデルが書いた部分を除き、メッセージが持つのは文ではなく事実。** 文は Console（`features/assistant/facts.ts`）が表示言語で作り、
  いまの事実と `key`・`version` で比べる。
- **すべてを伝えられなかった情報源は、欠けの理由と一緒にまとめにも名前を残す。** その情報源について
  「何もない」とは言わない。
- **メッセージは、末尾が画面に出たときに既読になる。** 飛ばしたメッセージは、戻って読むまで、その後の
  ものと一緒に未読のまま残る。Console が自分で Agent に伝えるので、この呼び出しはワークスペースを動かし
  続ける活動には数えず、ワークスペースを作ることもない（中継表の `passive`）。
- **「開始」は 1 回だけ、見せたとおりに動く。** 開始の候補（`offers`）が出るのは、チェックの失敗、
  コンフリクト、変更の依頼のどれかがあるプルリクエストで、そのブランチを出している作業コピーが 1 つに決まり、
  そこに作業中のセッションが無いとき。設定は、そのプルリクエストの最も新しいセッションから取る
  （`sessionx.LaunchLikeOf`）。`POST /assistant/start` はメンバー由来の署名が要る経路で、事実を集め直し、
  候補のどこかが違えば何も始めない。起動の前に記録を書き、それを取り消すのは断られたときだけ。結果が
  分からないものは繰り返さない。
- **回答ボタンは、1 回の問いに 1 回だけ答える。** 会話の中で答えられる質問（`questions`）は、1 問だけで、
  選ぶのが 1 つで、文をすべて見せられるもの（`sessionx.AskOfferOf`）。動作中のマネージドのセッションに限る。
  ターミナルでは回答がキー入力になり、届いたときの画面に入ってしまうため。ツールの実行可否を尋ねるもの、
  プレビュー付きのもの、複数の質問のフォームは、セッションで答える。
  `POST /assistant/answer` はメンバー由来の署名が要る経路。Agent は回答を届ける場所で、
  セッションの同一性、その問いの id、文のすべてを比べ、セッションを再開することはない
  （`sessionx.AnswerAsk`）。1 回の問いに対し、ドライバーが受け取る回答は 1 つ。
  操作は送る前に `assistant-main/answers.json` へ書く。断られたものは取り消し、結果が分からないものは二度と送らない（`given`）。送ったあとも問いが 1 分以上
  待っていれば、回答済みとは表示しない。
- **スレッドは普通のセッション。** 始まったとき、待っているとき、終わったときに会話へ 1 行足す。書くのは
  画面を開いたとき。終わりは最初の指示のターンの終わり（`status.ReadFirstTurn`）。移動したセッションは、
  代わりになったセッションまで追う。
- **記録は `AgentStateDir` の `assistant-main/conversation.json`** で、新しい 200 通まで。壊れたメッセージは除き、JSON として読めない
  ファイルは最初から作り直す。読めないファイルは空の記録とは扱わず、エラーにする。
- **スレッドは同じ場所の `threads.json`** に 90 日、その後も開始の元になった出来事が続くあいだは残す。
  このファイルか、中のスレッドが 1 つでも読めないときは、会話は見せるが何も開始できない。
- **配備の入れ替え中は、2 つの Agent が同じディレクトリを使うことがある。** 2 つのファイルと事実の収集は、
  ファイルのロックで互いから守る（`fstore.Lock`）。ロックを知らない古い Agent は `main.json` と
  `ledger.json` に書き続けるので、この 2 つは新しいファイルが無いあいだだけ読む。

### prompt をどの言語で書くか

決めるのは読み手です（[decisions/0033](../decisions/0033-stored-text-locale.ja.md)）。
**生成物を人が読む** prompt だけを表示言語で分岐します。

| prompt の性質 | 扱い |
|---|---|
| 生成物を利用者が読む（回答・要約・タイトル・返信候補・報告） | ロケールで分岐し、両言語をそれぞれの言語で書く（persona と指示文の関数は `lang` を受ける） |
| モデルだけが読む（ツールの説明・内部の判定指示） | そのまま。モデルはどちらの言語でも解する。2 本目を同期し続ける手間のほうが高くつく |
| 表示と指示を兼ねる（報告カードの本文） | 先に分離する。丸ごと訳すとオペレーターへの指示まで変わる |

- **生成物の言語は別の軸です。** 分岐で変わるのは指示文で、生成物を何語で書くかではありません。
  返信候補は会話の言語で書きます——候補はそのままそのセッションへ送られるので、言語を変えると
  相手セッションの言語まで反転します。要約と計画は会話の主要言語を保ち、チャットブリッジは
  Console ではなく接続の通知言語に従います。これらを一律に表示言語へ倒すと、元の不具合を
  逆向きに作ります。
- **オペレーターの persona は機械翻訳しません。** プロンプトインジェクション対策の条項を含むので、
  誤訳はそのまま防御の穴になります。両言語で段落の数と順序をそろえ、
  `TestOperatorPersonaInjectionGuardParity` が防御条項を日英のペアで固定しています。
- **Console の語をそのまま使います。** 計画の英語見出しはチャット入力のプレースホルダ
  （`chat.plan.placeholder`）と同じです。食い違うと、計画を更新するたびに見出しが入れ替わります。
- **新しく分岐した prompt は `workspace/agent/prompt_lang_test.go` に 1 行足します。** 英語側に
  ひらがな・全角カタカナ・CJK 統合漢字・和文の約物・全角の英数字や記号が 1 文字でもあれば
  落ちる検査で、つい書いてしまう `・` や全角括弧も拾います。足し忘れると、英語の Console に
  だけ日本語が残ります。

## 4.6 git とファイルシステム

- **リポジトリ**: clone は `GIT_TERMINAL_PROMPT=0` で即座に失敗させ、名前はパターンで検査する。ほかに
  status（`git status --porcelain=v2`）・branches・checkout・fetch・fast-forward・delete。
  - clone 後の submodule はベストエフォートで、SSH の URL を HTTPS へ書き換える。
  - **親の clone は意図して再帰しない**。SSH で登録された submodule があると clone ごと失敗するため。
- **submodule の同期**（`internal/gitx/git_submodule.go`）は、worktree 自身の git ディレクトリ
  （`.git/worktrees/<wt>/modules/…`）へ取得する。親とは別のクローンになる。
  - **実測（git 2.39）: 取得中の submodule update を kill すると、submodule は恒久的に固まる。**
    git ディレクトリに HEAD が無く、作業ツリーは空。以後の update は "Unable to find current
    revision" で失敗し続け、**しかも何も知らせない**。status はクリーンで、submodule の一覧も健全に
    見える。
  - だから規則はこうなる。
    1. 起動の予算（`submoduleWaitTimeout`、10 秒）を過ぎたら、Agent は**待つのをやめるが kill は
       しない**。update は裏で続き、結果はログと通知に出る。git を kill するのは 60 分の
       `submoduleHardTimeout` だけで、そのとき残る固まりは次の起動が直す。
    2. submodule 無しで起動したら、ログに加えて**通知もする**（`submodule-sync`）。
    3. すでに固まった submodule は、実測で唯一効いた手順で直す。`fetch` で転送を終わらせ、記録された
       リビジョンを `checkout --detach --force` する。**作業ツリーが空のものしか触らないので、
       ローカルの変更は壊さない。** 再利用する worktree も同じように同期し直す。
- **親からの種付け**（`git_submodule_seed.go`）が、その別クローンのコストをほぼ消す。
  - **実測（git 2.47）: submodule の remote を到達不能にすると、新しい worktree の update は失敗
    する**。同じディスクの親が全オブジェクトを持っていても使われない。2 つのストアをつなぐものが
    無いため。
  - そこで update の前に、各 submodule を親の `.git/modules/<name>` からローカルに clone する。
    **実測: 41 MB の submodule が remote オフラインのまま 0.23 秒**。オブジェクトは親とハードリンク
    なので、worktree のストアは 41 MB でなく 168 KB。worktree を N 本作っても submodule の容量は
    N 倍にならない。
  - `protocol.file.allow=always` は**その 1 回の呼び出しにだけ**、しかも Agent が自分で組み立てた
    パスにだけ付ける。`.gitmodules` 由来の URL には決して付けない。CVE-2022-39253 はそちらの話。
  - URL の差し替えは設定に書かず `-c` で渡す。**設定ファイルは親と兄弟の worktree 全部の共有物**
    なので、そこにローカルパスを書くと、ほかのコピーの fetch まで向きが変わる。
  - 終わったら submodule の origin を本来の remote へ戻す。値は設定から取る。`git submodule sync` は
    `.gitmodules` を読み直し、SSH→HTTPS の書き換えを潰してしまう。
  - 親が持っていないものは、そのあとの通常の update に任せる。
  - **入れ子の submodule も降りて種付けする**（最大 8 段）。入れ子のオブジェクトは親 submodule 自身の
    ストアの下にある。1 回では済まない。入れ子は親 submodule の中でしか宣言されておらず、その親を
    clone するまで存在しないため。
  - submodule は `--jobs 4` で取得する。git の既定は 1 で、完全に直列。
- **再帰の update は、`--init` が無いと入れ子に届かない。**
  - 実測（git 2.47）: 付けないと、`update --recursive` はトップレベルを clone して中へ降りる。そこで
    入れ子が未 init なのを見て、**exit 0・出力なしでスキップする**。空のディレクトリが残り、
    `submodule status --recursive` を見るまで誰も気づかない。
  - 先に `submodule init` を走らせても代わりにならない。展開できるのはトップレベルの `.gitmodules`
    だけで、入れ子のものは親 submodule を checkout するまで読めない。
  - 入れ子向けの SSH→HTTPS 書き換え規則（`submoduleInsteadOfArgs`）が届くようになったのも、これの
    おかげ。
- **SCM の読み書き**: changes・diff・log・graph・show・stage・unstage・discard・commit。リビジョンは
  16 進で検査し、応答にはサイズ上限がある。
- **ファイルシステム API**（home を根にしたツリー・ファイル・アップロード・リネームなど）は、
  トラバーサルを防ぎ、シンボリックリンクを解決した後のパスも検査し、サイズに上限を設け、バイナリを
  判定する。
- **denylist**（`fs.go` の `fsDeny`）は、資格情報やエージェントの状態を持つ場所を一覧から隠し、直接の
  アクセスも断る（400）。
  - エージェント各自のディレクトリ（claude・codex・opencode・agy・copilot・cursor・kiro・muse）
  - この製品の設定と状態（`.config/agent-fleet`・`.local/state/agent-fleet`・
    `.local/share/agent-fleet`）
  - `.ssh`・`.git-credentials`・`.aws`（SSO のトークンキャッシュと生成した設定）

  例外は 1 つで、codex が生成した画像だけは読める。
- **LFS** はイメージにシステム全体で入っているので、clone と checkout は普通に smudge する。smudge
  されずに残ったポインタはファイル API が検出し、ビュアーがバッジを出す。
- git の認証は 1 本の資格情報ヘルパー（`workspace-agent cred`）が、その都度復号して渡す
  （[07 §7.6](07-security.ja.md)）。

## 4.7 転写と使用量

- 転写は**末尾のウィンドウと、後ろ向きのページング**で返す（`GET /sessions/{name}/messages`、
  [decisions/0009](../decisions/0009-transcript-paging.ja.md)）。
- kind ごとに自分の保存形式を読むリーダーがあり、どれも共通のターン形に揃える。**パーサは意図して
  統合しない。**
- **ターンが変えたファイル**は、転写の編集呼び出しから取る（`transcript.FileEditsInTurn`）。codex の
  rollout はシェルコマンドが書いたファイルの名前を残さないので、マネージドの codex ドライバは
  ターンの前後で作業コピーも比べる（`internal/turnchange`）。両者は
  `internal/sessionx/session_turnchanges.go` で合わせる
  （[decisions/0049](../decisions/0049-session-changed-files.ja.md)）。Agent の環境変数
  `AF_CODEX_TURN_CHANGES=0` で比較を止められる。
- 使用量の出どころは kind ごとに違う。
  - `GET /claude/usage` と `/codex/usage`: CLI のローカル記録と、claude は捕捉したステータスライン
  - `/copilot/usage`: GitHub の API
  - `/muse/usage`: runtime が最後に報告した値
  - `/connections/agy/usage`

  セッションを横断する台帳は `/sessions/usage` と `/usage/series`。

## 4.8 秘密情報（Agent の責務）

Agent は暗号化ストア `secrets.enc`（AES-256-GCM、0600。ロックの下で一時ファイルと rename で書く）を
持つ。

- **資格情報は、平文のファイルを作らないサブコマンドで渡す**: git の資格情報ヘルパー
  `workspace-agent cred`。`bitbucket-cred` はその別名。
- 鍵 `AF_SECRET_KEY` は CP が起動時に注入する。どう用意されたかに Agent は関心を持たない
  （[07 §7.6](07-security.ja.md)）。
- 鍵が無いとき（マスターキーの無い CP は注入しない）は、同じ経路で平文の `secrets.json` を書く。
- 古い平文の資格情報は、起動時にストアへ取り込んで消す（`migrateLegacySecrets`）。

**ここに意図して置かない物が 1 つある: git プロバイダの OAuth クライアントシークレット**
（[decisions/0052](../decisions/0052-tenant-git-oauth.ja.md) の決定 7）。

- これは*テナントの*資格情報。CP に置けば、**メンバー全員の**ストアへ写さずに済む。
- Agent は CP に refresh を代行させる（`POST /internal/git-oauth/bitbucket/refresh`。Jira も同じ）。
  **利用者本人の refresh token はここに残る。**
- ブリッジの座標（`AF_CP_BASE_URL`・`AF_GIT_OAUTH_TOKEN`）は、環境変数から読まず、起動時に暗号化
  ストアへ写す（`seedGitOAuthBridge`）。**資格情報ヘルパーは git が起動する別プロセスで、その環境
  変数は保証できない。** 内部 git プロバイダのトークンも同じ扱い（`seedInternalGit`）。

## 4.9 Workspace イメージと entrypoint

`workspace/Dockerfile` はマルチステージで、`golang:*-trixie` でビルドし、`node:24-trixie-slim` に載せる
（Debian 13、[decisions/0068](../decisions/0068-debian-13-base.ja.md)）。**イメージと Agent は全デプロイ
ターゲット共通**で、それが分割の要点（[09](09-deploy.ja.md)）。

- **エージェント CLI の入り方は 2 通り**で、**配布の既定は lean**（`BAKE_AGENT_CLIS=0`、
  [decisions/0037](../decisions/0037-registry-policy.ja.md)）。
  - **lean**: claude・opencode・codex・copilot・cursor・agy・rtk を**イメージに焼かない**。
    プロプライエタリなソフトを再配布しない安全な既定。
    - entrypoint が初回起動時に、**ピンした版を公式の配布元から `~/.local` へ入れる**。
    - home は永続なので、2 回目以降は黙ってスキップする。
    - ネットワークが無いのは警告で、失敗ではない。次の起動で入れ直す。
    - 利用者が自己更新を選んでいなければ、勝手に更新した CLI をピンへ戻す。
    - kiro（展開後約 855 MB）と muse はそこからも外し、必要になったときに入れる。kiro は起動時の
      ガード（`install-kiro --if-needed`）が、muse は接続カード（`install-muse`）が入れる。
  - **焼き込み**（`BAKE_AGENT_CLIS=1`）: 初回起動を速くしたいデプロイ向けの明示的なノブ。
- **版のピンはどちらの経路でも同じビルド引数**（`CLAUDE_CODE_VERSION`・`CODEX_VERSION`…。上げる手順は
  [10 §10.2.1](10-development.ja.md)）。
  - **ノブに関係なく、すべてのピンを `/usr/local/share/agent-fleet/versions.json` に書き出す**。
    エージェント CLI、ツールチェーン、データベースサーバーまで含む。
  - これを読むのは `GET /env/tool-versions`（設定 → ツールチェーン「ツールのバージョン」）、
    スモークテスト、初回導入。
  - 運用ツール系の MCP サーバーのうち 2 つは、**実行して版を訊けない**。片方は `--version` で
    サーバーが起動してしまい、もう片方には版のフラグが無い。だから版は導入済みパッケージの
    メタデータから読む（`toolSpec.PyDist`、`uvToolVersion`）。**同じ性質のサーバーを足すときも同じ
    扱いにすること。**
- **共通ツール**（`BAKE_OPTIONAL_TOOLS=1`、既定）:
  - Go ツールチェーン（`GO_VERSION`。`go.mod` と歩調を合わせる）
  - build-essential と python3（pip は利用者の領域へ入れられる）
  - git-lfs・tzdata と定番のコマンド
  - 版を固定した Debian の Chromium と日本語フォント

  `BAKE_OPTIONAL_TOOLS=0` は `native` 向けの軽いルートファイルシステムで、これらを必要時に入れる
  （`install-chromium` など）。
- **Chromium はサンドボックスを保つ。**
  - setuid のサンドボックスヘルパーはビルド時に検証する。ほかの setuid・setgid ビットはイメージから
    すべて外す。
  - Chromium は `--disable-dev-shm-usage` で起動する。
  - docker の runtime は、ヘルパーが名前空間を作れるよう bounding set に `SYS_ADMIN` を足す。`dev` に
    実効ケーパビリティは無い。ECS の runtime は何も足さない。
- **JDK はイメージの外にあり、置き場は 2 つ。**
  - Temurin の JDK を集めた共有ディレクトリ。docker では `/usr/lib/jvm` に読み取り専用でマウントする
    （⚠️ そのディレクトリを作るとき、JDK の `cacerts` のシンボリックリンクを実体化しておかないと、
    トラストストアが空になる）。
  - `~/.local/share/agent-fleet/jvm`。`workspace-agent install-jdk` が入れる。ECS では何もマウント
    しないので、ここが唯一の置き場。

  `JAVA_HOME` は 設定 → ツールチェーン の選択に従い、探索は Workspace 自身のアーキテクチャを優先する
  （`jvmSearchDirs`）。同じメジャーが両方の置き場にあれば新しいパッチの方を選ぶので、`install-jdk` を
  もう一度走らせればその版を更新できる（`javaHomeFor`。entrypoint は同じ規則を書き直さず
  `workspace-agent java-home` に聞く）。Node は `workspace-agent install-node` が版ごとに nvm の配置へ入れる。
- **レイヤの順序**: 重くてめったに変わらないレイヤを前に置く。よく変わるコピー（Agent のバイナリ・
  entrypoint・plugin・notes）は最後にまとめ、小さな修正でキャッシュを壊さない。`CMD` は絶対パスの
  `/usr/local/bin/workspace-agent` なので、`~/.local/bin` のコピーには乗っ取られない。
- **entrypoint は無いものだけを置く**:
  - claude の `settings.json`（権限スキップの確認、Remote Control、通知、rtk の hook）
  - `~/.gradle/gradle.properties`（メモリの限られたホスト向けの控えめな値）

  そのあとは設定 UI が正。毎回の起動で値を押し付けると UI と喧嘩する。
- **entrypoint が毎回の起動で当て直すもの**:
  - opencode の plugin
  - opencode の `permission=allow`
  - cursor の更新チャネル
  - kiro の自動更新スイッチ
- **home より長く残る keep ボリュームがある環境**（`AF_WS_KEEP`。ecs-ec2 と kubernetes）では、entrypoint は
  最初に最上位の認証情報をそこへのリンクにし、続けてリンクにできないサインインのために
  `workspace-agent keep-sign-ins`（`internal/keepsignins`）を実行する。サインインを足すときは、ここと CP の
  `homeKeepSignIns` の両方に書く（テストが突き合わせる）。
- **Workspace の利用ガイドは entrypoint でなく Agent が配る**
  （[decisions/0042](../decisions/0042-user-instructions.ja.md)）。
  - claude はイメージの managed policy `/etc/claude-code/CLAUDE.md` を読む。
  - `reconcileAgentInstructions()` が codex・opencode・agy・muse の `AGENTS.md` へ、**マーカーの間に**
    ガイドを合成する。マーカーの外には触らない。以前の単純なコピーは毎回の起動でファイルを丸ごと
    上書きし、利用者が書き足した内容を消していた。
  - copilot と kiro には専用のファイル（`agent-fleet-guide.*`）で渡す。
  - **cursor にはローカルの利用者スコープが無く、渡せない。**
  - トピックファイル（`workspace/notes/`）は `/usr/local/share/agent-fleet/notes/` に入り、claude・
    codex・opencode・muse ではスキルとしても登録する（`fleetskills.Apply`）。
  - ⚠️ `workspace/.dockerignore` は `**/*.md` を除外している。ガイド・トピックファイル・アシスタントの
    知識（唯一の `//go:embed` の入力）には、それぞれ `!` の例外が要る。
- **タイムゾーン**: ツールチェーン設定の `timezone`（既定 `Asia/Tokyo`）を entrypoint が `TZ` として
  export する。知らないゾーンは警告して UTC にする。反映は次の Stop → Start。
- **利用ガイドはマウントするか、取得する**（[decisions/0064](../decisions/0064-docs-three-audiences.ja.md)）。
  - 全メンバーが同じツリーを受け取る。`guide/` の棚とルートの README（`control-plane/internal/guidestage`
    の `roots`）。開発者向けの文書は配らない。
  - docker と native では、CP がそのツリーを用意し（`guidestage.Stage`）、
    `/usr/local/share/agent-fleet/docs` に読み取り専用でマウントする。
  - ECS のタスクには CP が書けるホストのパスが無いので、Agent が起動時に同じツリーを取得する。
    メンバーシップごとの `AF_DOCS_TOKEN` で `GET /internal/docs`（`control-plane/docs_bridge.go`）を
    呼ぶ（`docs_sync.go`）。
  - **マウントが常に勝つ**。docs ディレクトリが空でなければ取得で上書きしない。
  - アーカイブは信用しない。
    - 通常ファイルだけ
    - 絶対パスと `..` は拒否
    - ファイル数と総サイズに上限
    - 展開はステージングのディレクトリへ行い、gzip を最後まで読めたときだけ本番へ rename する。
      途中で切れたダウンロードが「半分だけの docs」として見えることはない。
  - そのため、イメージのマウント点は `dev` の所有にしてある。
- claude の自己更新は `~/.local` の中だけで、焼き込んだ版は固定。古い home パスで宙に浮いた起動
  リンクは entrypoint が直す。
- **変更の反映**: イメージか entrypoint に触れたら、イメージを作り直し、Workspace を Stop → Start する
  （[10](10-development.ja.md)）。

## 4.10 BrowserManager

`BrowserManager`（`internal/browserx`）は Workspace ごとに Chromium のプロセスを 1 つ、必要になった
ときに起動し、CDP のパイプで動かす。ブラウザ id ごとに独立したブラウザコンテキストとページを持つ。

- **面**: `POST /browser/pages`、`GET` と `DELETE /browser/pages/{id}`、WebSocket の
  `GET /ws/browser?id=`。
- **断るもの**: Agent 自身のポートと、loopback 以外へのトップレベルのナビゲーション
  （`allowedTopLevelBrowserURL`）。サブリソースは Workspace の egress ポリシーの下で普通の外部ホストへ
  出てよいが、管理用のエンドポイントには決して出さない。コンテナホストの別名、クラウドの
  メタデータホスト、CP、リンクローカルのアドレスがそれにあたる（`forbiddenBrowserResource`）。
- **ワイヤプロトコル**（バージョン 1）は最初に `ready` フレームを送る。以後は状態・ナビゲーション・
  コンソール・エラーをテキストで、**生の JPEG をバイナリで**送る。
- **Console から受け付けるのは** viewport（ピンチズーム付き）・ポインタ・ホイール・キーとテキスト・
  ナビゲーション・可視性・コピーだけ。**生のデバッグプロトコルは決して出さない。**
- 利用者から見える上限は [ref/limits.md](../../guide/ref/limits.ja.md)。既定値は Workspace ごとに
  調整できる（`AF_BROWSER_MAX_FPS`・`AF_BROWSER_PAGE_LIMIT`・`AF_BROWSER_DETACHED_GRACE_SEC`・
  `AF_BROWSER_JPEG_QUALITY`）。使われていない Chromium は `AF_BROWSER_IDLE_SEC` 後に止める。
- **フレームレートは送信の間引きでなく、キャプチャの時点で効かせる。** 容量 1 フレームのワーカーが
  確認応答を遅らせるので、Chromium はキャプチャとエンコードの段階で抑えられ、捨てるフレームを作ら
  ない。
- パイプにはメッセージとキューの固定上限がある（1 メッセージ 8 MiB、キューは 256 件か 32 MiB）。
  **必須のイベントで上限に達したら、キューを伸ばさずにブラウザを終了し、ページを `crashed` にする。**

詳細は [decisions/0018](../decisions/0018-container-browser-pane.ja.md)。

**他者が起動した Chromium へのアタッチ**は別のマネージャー
（[decisions/0038](../decisions/0038-chromium-attach-view.ja.md)）。

- 面は `/browser/attach-targets`・`/browser/attachments*`・`GET /ws/browser-attachments` で、MCP の
  `attach_chromium` 系ツールの裏にある。
- 操作モードは `view-only`・`user-control`・`locked`。MCP ツールは view-only で始まり、利用者の
  クリックは効かない。HTTP のハンドオフは `user-control` で始まる。
- 対象はポートでなく、Chromium の `DevToolsActivePort` の 2 行目にある GUID で識別する。使い回された
  ポートで、他セッションのブラウザへ黙ってアタッチしないため。
- デタッチしても対象は閉じない。

## 4.11 tmux サーバーのスコープと第 2 インスタンスの隔離

> **この節がある理由。** 統合テスト（[decisions/0008](../decisions/0008-antigravity-cli-agent-kind.ja.md)）で、
> 別ポートで起動した 2 つ目の Agent が、終了時に**共有のデフォルトソケットへ `kill-server` を実行**した。
> **無関係に動いていたセッションが 4 回全滅し**、開発者自身のものも含まれていた。

**恒久対応:**

- 本番は 1 Workspace に 1 Agent で、デフォルトソケットの tmux サーバーを作るのは Agent だけ。以前の
  終了処理はそれを前提にしていた。**同じ環境に 2 つ目のインスタンスがいる瞬間に、その前提は崩れる。**
- **`kill-server` は Agent の製品コードで全面禁止。**
  - 終了時に kill するのは**このインスタンスが所有するセッションだけ**。自分のメタデータと生きている
    ものの積（`ownedLiveSessions`）を、完全一致のターゲットで。
  - **自分のメタデータが無い生きたセッションには触らない。** 「別インスタンスの作業」と「メタデータを
    失った孤児」を見分けられないため。
  - 本番では、所有セッションを消せばサーバーは自然に終わり、以前と同じ終状態になる。
- **tmux の実行はすべて `tmuxx.Cmd` に集める。** `AF_TMUX_SOCKET=<name>` を設定すると、全呼び出しが
  `tmux -L <name>` になる。デフォルトソケットからも、**継承した `$TMUX` からも**切り離された専用
  サーバー。
- この 2 つは `workspace/agent/tmux_guard_test.go` の仕掛け線テストが守る。禁止した呼び出しと、
  集約の迂回を検出する。

**第 2 インスタンスを安全に起動する方法**（コンテナ内のテスト、手元のデバッグ）。**ソケット・
メタデータのディレクトリ・ポートを分けること。どれかを共有すると本物と衝突する。**
さらに `HOME` を分け、共有の CLI デーモンに繋がせず、空の環境から起動する。

```sh
d=$(mktemp -d) && mkdir "$d/home"
env -i PATH="$PATH" TERM="${TERM:-xterm-256color}" LANG=C.UTF-8 \
  HOME="$d/home" \
  AF_TMUX_SOCKET=af-e2e-$$ \
  AF_SESSIONS_DIR="$d/sessions" \
  AGENT_ADDR=:7710 AGENT_TOKEN=test-token \
  AF_CODEX_APP_SERVER_DISABLE=1 AF_OPENCODE_SERVE_DISABLE=1 \
  ./workspace-agent
```

- **ソケット**: ⚠️ `AF_TMUX_SOCKET` 無しで tmux のペインの中（いつもの開発セッション）から起動すると、
  **`$TMUX` を継承して確実に共有サーバーへ向く**。事故の直接の原因。
- **メタデータのディレクトリ**: 共有すると、2 つ目のインスタンスが本物のセッションを自分のものと
  思い込み、**終了時に止めてしまう**（所有の判定はメタデータが根拠）。
- **ポート**: Agent は起動処理の前に `AGENT_ADDR` を bind し、使用中なら終了する。衝突は中途半端に
  起動せず、すぐ失敗する。
- **home**: 起動処理は home のあちこちのファイルを書き換える。状態の移行、全 CLI の指示ファイルの
  合成、状態 hook の再登録、全 CLI の設定にある `af` MCP サーバーの名前の付け替え。本物の home で
  2 つ目を動かすと、本物のセッションの設定を書き換えてしまう。
- **共有デーモン**: Agent は起動時、既定のアドレス（`ws://127.0.0.1:7798`）で待ち受けている codex
  app-server があればそれを採用する。書き手の接続を開き、そのデーモンが読み込んでいる全スレッドに
  観察役を付ける。本物のインスタンスのセッションも例外ではない（実測: フラグ無しで起動した第 2
  インスタンスが 5 本を観察した）。opencode serve のデーモン（`http://127.0.0.1:7799`）も、
  マネージドの opencode セッションが 1 つでもあれば同じように届く。`AF_CODEX_APP_SERVER_DISABLE=1`
  と `AF_OPENCODE_SERVE_DISABLE=1` で両方から切り離す。ターミナル（CLI）の codex・opencode
  セッションはこれらが無くても動く。
- **環境変数**: `env -i` は列挙した変数だけを渡す。セッションのシェルから起動すると、そうしなければ
  第 2 インスタンスはそのシェルの Control Plane の URL とトークン（`AF_CP_BASE_URL`・
  `AF_MCP_TOKEN` など）や、`CLAUDE_CONFIG_DIR`・`CODEX_HOME` のような CLI の状態ディレクトリを
  継承する。これらは `HOME` に関係なく本物のインスタンスの状態を指す。
- 後片付けは `tmux -L af-e2e-$$ kill-server` で、**自分のソケットに対してだけ**行う。共有のソケットへ
  `kill-server` を打つのは禁止。
- テストも同じように隔離する。tmux を直接叩くテストは専用の `-L` ソケットを使い、製品コードを通す
  テストは `t.Setenv` で `AF_TMUX_SOCKET` を設定する。
