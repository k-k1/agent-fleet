---
audience: "Control Plane を変える人"
source_of_truth: "コード（本書は地図と設計意図）"
---

# 03. Control Plane

[English](03-control-plane.md) | 日本語

CP は Workspace の外側で動く唯一の常駐バックエンド（Go 単一バイナリ）。ブラウザは常に CP とだけ話し、
**CP は tmux にも working copy にも直接触れない**。Workspace の中のことは必ず Agent 経由
（[01 §1.3](01-architecture.ja.md)）。内部 git プロバイダの bare リポジトリは CP 自身が持つ。本書は
「CP に何が住んでいて、どう繋がるか」。ワイヤ契約は [05](05-api.ja.md)、セキュリティ設計は [07](07-security.ja.md)。

## 3.1 責務地図

- **Console の配信** — `CONSOLE_DIR` のビルド成果物を `/`（catch-all）で配る。入口のファイル
  （`index.html`・`version.json`・`sw.js`・manifest）は `no-store` なので、デプロイは次の読み込みで
  反映される。`/assets/` 配下のコンテンツハッシュ付きファイルは `public, max-age=31536000, immutable`
  （`registerStatic`）。配備にブランド色があれば、favicon・PWA アイコン・manifest を配信時に塗り替える
  （`brand.go`）。
- **authGate（L1 認証）** — `AUTH=oauth` では CP 自身がエッジ: 全リクエストで署名 cookie を検証し、
  許可リストも毎回確かめ直す（cookie の期限前でも退職者を締め出すため）。**受信した identity ヘッダは
  削除し、検証済みの値を入れ直す**。fail-closed。`dev` と `proxy` にゲートは無い（[07 §7.3](07-security.ja.md)）。
- **identity / tenant 解決** — 検証済み email → identity。`X-AF-Tenant`（ヘッダを付けられないブラウザ
  経路では query の `tenant`）を membership と突き合わせる。未知 identity のプロビジョニング
  （`AF_PROVISION`、`auto` か `invite`）と配備管理者ロール（`SUPER_ADMIN_EMAILS`。起動時に、載っていない
  人を降格もする）もここ（§3.2）。
- **Workspace ライフサイクル** — membership 1 件 = Workspace 1 つ: 払い出し・start・stop・recreate・
  clean-home と、状態の DB 同期。実行基盤は Runtime アダプタ越し（§3.3）。
- **Agent 中継** — REST / SSE / terminal WS / browser REST+WS / preview の 5 経路
  （[05 §5.3](05-api.ja.md)）。**REST 中継は許可リスト**: 中継する経路はどれも CP が登録したルート
  （中継表 `relays_*.go` の行か、`routes.go` で包んで登録したもの）で、CP にルートの無い Agent エンドポイントには
  ブラウザから届かない。preview は `AF_PREVIEW_DOMAIN` があれば Workspace ごとのサブドメインでも答える
  （[decisions/0062](../decisions/0062-preview-subdomain.ja.md)）。
- **Console へのプッシュ経路** — `GET /api/events` は CP 自身の SSE。workspace・sessions・stats・
  notifications・engines のポーリングを 1 本の接続に畳み、JSON が変わったストリームだけを送る。
  idle-stop の活性には数えない。
- **Workspace → CP のブリッジ** — `/internal/` 配下のエンドポイントで、Agent は CP が起動時に注入した
  membership ごとのトークンで呼ぶ（§3.4）: memo・スケジュール・テナント MCP レジストリ・ドキュメント・
  エンジントークン・git OAuth の更新・AWS プロファイル。
- **MetadataStore** — SQLite が既定（`AF_DB`）、`AF_DATABASE_URL` か `AF_DB_HOST` があれば Postgres
  （[06](06-data.ja.md)）。
- **監査** — 選ばれた変更系の中継・admin API・MCP write・システムジョブが記録する。書き込み点は
  [05 §5.5](05-api.ja.md)、設計は [07 §7.7](07-security.ja.md)。
- **MCP サーバ** — member / admin ツールを外部クライアントに公開（§3.5）。
- **内蔵 git プロバイダ** — bare リポジトリ + smart HTTP + LFS を CP 自身がホストする（**Agent 非経由**・
  [91](91-internal-git.ja.md)）。
- **egress 統制** — forward proxy への policy 配布・観測イベントの集約・admin と member の API（§3.8）。
- **memo キュー** — membership 単位のメモと一括送信。メモの本文とカテゴリの CRUD は **CP 完結**なので Workspace
  停止中も使える。flush と画像の添付は Agent が要る（§3.6）。
- **定時実行（scheduler）** — スケジュール定義を CP の DB に持ち、goroutine が発火させる（tz は埋め込み
  IANA DB で DST 込みで解決）。作成は `/internal/schedules`（`AF_SCHEDULE_TOKEN`）経由で、オペレーターの
  会話が自然文を spec に訳して使う。Console の `/api/schedules` は一覧・編集・一時停止・再開・即時実行・
  削除はできるが作成はできない（[decisions/0021](../decisions/0021-scheduled-execution.ja.md)）。
- **通知** — Agent の outbox を取得時に CP ストアへ drain し、一覧と既読状態を出す
  （`/api/notifications`、保持 7 日）。
- **テナント MCP レジストリ** — tenant_admin が全メンバーへ配る MCP サーバ定義
  （`/api/admin/mcp-servers`。Agent は `/internal/mcp-servers` を poll する）。メンバー個人の登録は
  Agent 側で合成され、CP は中継するだけ（[decisions/0031](../decisions/0031-mcp-registry.ja.md)）。
- **自前エンジン** — エンジン表とモデルカタログ、Workspace がエンジンに届くためのゲートウェイ、
  エンジンの起動と停止（§3.9）。
- **読み上げ** — CP 自身が VOICEVOX か Polly を呼ぶ（`/api/tts/*`）。AWS では VOICEVOX はオンデマンドの
  ECS サービスで、エンジンと同じコントローラが動かす（[decisions/0070](../decisions/0070-tts-ondemand-engine.ja.md)）。
- **コストと使用量** — 全ターゲットでの占有秒と、請求書がある配備ではメンバー別に按分した AWS の請求額
  （§3.7、[decisions/0048](../decisions/0048-member-cloud-cost.ja.md)）。
- **メンバーをまたぐ機能** — CP が規則を持ち、中身は持ち主の Agent に聞く: セッション共有（共有規則は
  毎リクエスト DB で評価する）・引き継ぎの申し出（[decisions/0057](../decisions/0057-member-handoff.ja.md)）・
  作業項目の受信箱（CP は保存クエリと秘密でないメタデータのキャッシュを持ち、取得は Agent が自分の
  プロバイダトークンで行う。[decisions/0061](../decisions/0061-work-item-inbox.ja.md)）。
- **バックグラウンドジョブ** — reaper・usage サンプラー・クラウドコストのポーラー・git GC・監査
  sweep・ecs-ec2 のプールのジョブ（§3.7）。

いくつかの機能は **Agent 側のもの**で、CP は中継するだけ: 掃除（cleanup）・エージェントメモリ管理
（[decisions/0022](../decisions/0022-agent-memory-management.ja.md)）・セッションのごみ箱
（[decisions/0101](../decisions/0101-session-delete-via-trash.ja.md)）・画像生成のジョブとスタジオ
（[decisions/0081](../decisions/0081-image-generation-pane.ja.md)・
[0100](../decisions/0100-image-generation-studio.ja.md)）。

実装ファイルへの対応は [90-code-map](90-code-map.ja.md)。

## 3.2 リクエストの一生

メンバーの API 呼び出しは同じ前段を通る（認可の原則・エラー形は [05 §5.4](05-api.ja.md) が正）。
以下は完全形で、メンバー向け `/api` の標準ラッパー `withResolved` の手順。CP 完結のルート — memo の
CRUD・スケジュール・保存済みの作業項目クエリ — は `withMembership` を使い、手順 3 で止まって Runtime を
作らない。memo の flush と memo の画像のルートは Agent が要るので `withResolved`。テナントすら要らない
ルート（PAT・テナントの選択）は `withIdentity` で、手順 2 で止まる。preview には専用のラッパー
（`withPreviewResolved`）がある。新しいタブはテナントのヘッダを付けられないため。

1. **authGate**（oauth モードのみ）— cookie 検証と email 注入。除外はそれぞれのルートの隣で宣言する
   （`exemptExact` / `exemptPrefix`）: ログインと OAuth の経路、`/healthz` と `/readyz`、それに自前で
   認証する面 — `/mcp`（Bearer PAT）・`/git/`（git トークンの Basic 認証）・`/internal/`（用途別の
   ブリッジトークン）・`/engine/`（エンジンのセッショントークン）（[07 §7.3](07-security.ja.md)）。
2. **identity 解決** — email → identity（dev は固定の `DEV_USER`）。membership の無い人は、自動参加
   ドメインが合うテナントに入るか、既定テナントへ自動プロビジョン（`AF_PROVISION=auto`）されるか、
   拒否される（`invite`）。
   サインイン中とは別のユーザーを名指しした書き込み（`X-AF-User`）は、これより前、認証ゲートのすぐ内側で
   断っている（`writegate.CheckUser`、[05 §5.4](05-api.ja.md#54-横断規約)）。
3. **membership 検証** — `X-AF-Tenant`、次に query のフォールバック。
4. **Workspace runtime 解決** — membership → workspace 行（無ければ払い出し、§3.3）→ DEK の unwrap
   （§3.4）→ factory で Runtime を構築（メモリにキャッシュするが DB が正）。
5. **処理または中継** — CP 完結の面はここで答え、それ以外は 5 経路のどれかで Agent へ
   （[05 §5.3](05-api.ja.md)）。

idle-stop の活性の時計を進めるのは、コードが `touchWorkspace` を呼ぶ箇所で、経路ごとに決まっている —
中継を通る書き込み・ストリーム・接続・preview のアクセス・明示的な起動・attention ビーコン・スケジュールの
起床など。読み取りは原則として**数えない** — 例えば中継される `GET` / `HEAD`、`/api/events`、CP 自身が
答える読み取りやポーリング（`GET /api/workspace`・memo の一覧）。これらは例で、網羅ではない。だから
開きっぱなしの Console が Workspace を温め続けることは無い。

Workspace が running でないときに要求が何に出会うかは経路で違う（[05 §5.3](05-api.ja.md)）。一般の REST
中継（`agentProxyAPI.rest`）は状態を確かめずに接続し、Agent に届かなければ `502`。端末は先に確かめて
`409 workspace_starting` か `409 workspace_stopped` を返し、ログインのフローは `running` になるまで
`409 workspace_starting` で断る。**Workspace の起動は Agent を待たない**:
`POST /api/workspace/start` は起動が確定した時点のライブな状態を返す。ECS ではタスクが収束するまで
`starting` と読め、Console がポーリングを続ける。

**次の一歩で Agent を要する要求** — セッションの作成・fork・再開（`POST /api/sessions`・`…/fork`・
`…/start`）、持ち越した回答（`…/carried-answer`）、SSM ノードの検索 — は、停止中の Workspace を自分で
起こし（`AF_AUTOSTART`、既定 on）、`ensureWorkspaceReady` で Agent を待つ: 既定 55 秒
（`AF_AGENT_READY_WAIT_SEC`）で、起動自体の待ちも数えるよう要求の到着時点から測る。過ぎれば
`409 workspace_starting` を返し、起動は裏で続くので再試行が通る。この待ちは ingress のアイドル
タイムアウト（AWS のロードバランサで 60 秒）より短くなければならず、超えると呼び出し側には 409 でなく
504 が届く。セッションの作成と fork はセッション上限の**前に**待つ。上限は Agent の生きているセッションを
数えるので、Agent が起きていないと数えられない。端末の接続・attention ビーコン・読み取り系は
Workspace を起こさない。

## 3.3 manager と Runtime 抽象

- **manager** が membership ごとの資材を初回に払い出し DB へ永続する: 名前（`af-ws-<slug>-<key>`・
  `af-net-<slug>-<key>`・`<WS_DATA>/<slug>/<key>`。既定テナントは slug 無しの `af-ws-<key>` 形を保つ —
  **既存デプロイとの互換のため**。`manager.workspaceNames`）、Agent ポート（`WS_AGENT_PORT` から採番）、
  `AGENT_TOKEN`。CP 再起動では DB の行が正で、状態は実行基盤から読み取り、作り直さない。
- **`Runtime` / `RuntimeFactory`** が実行基盤を抽象化し、**全呼び出し点** — handler・reaper・admin・MCP —
  が factory 経由で構築する。`AF_RUNTIME` で `docker`（既定。`local` も可）・`native`（`wsl`）・
  `ecs`（`aws`）・`ecs-ec2` のどれかを選び（`runtime.NewFactory`）、それ以外は起動時に失敗する。
  それぞれで何ができるかは [ref/deploy-targets](../../guide/ref/deploy-targets.ja.md)、選び方は
  [09](09-deploy.ja.md)。
- **`Start` は Agent の応答でなく、起動の確定で返る**（`Runtime` interface の契約）。ローカルのアダプタは
  `/healthz` を礼儀程度に待ち、ECS はサービスを確定させて非同期に収束させる。`State` は `running`・
  `starting`・`stopped`・`none` を返し、`starting` の Workspace は再 Start も idle-stop もしてはならない。
  準備が間に合わないのはエラーではない。`docker` の Start は停止済みの残骸を消し、home と Claude の
  設定をマウントし、トークンと鍵を env に入れて現行イメージを起動する。
- **Stop は二段の graceful stop**: SIGTERM → 猶予（`AF_STOP_GRACE_SEC`、30 秒）→ SIGKILL。Agent には
  意図的に*短い*猶予（`AGENT_STOP_GRACE_SEC`）を渡し、pane を中断して tmux を先に終わらせる。
- **ライフサイクル操作は Workspace ごとに直列化する** — start・stop・recreate・clean-home はローカルの
  ロックと DB のリースを取るので、同時のリクエストも別の CP レプリカも「確かめてから起動」の間に
  割り込めない。
- **接続追跡** — long-lived 接続の数・セッション別アタッチ・最後に記録された活性（§3.2）・最後の端末キー入力を
  メモリに記録し、他のレプリカ向けに更新式の presence リースを DB へ出す。reaper はこれを読む（§3.7）。
  端末はキー入力がある間だけ presence に数え（`AF_PRESENCE_IDLE_TIMEOUT`、30 分）、ブラウザペインは
  見えている間だけ数える。`POST /api/workspace/attention` は、入力せずに読んでいる人のための Console の
  ビーコン。

## 3.4 起動時の配線: 鍵とトークン

暗号設計そのもの（封筒暗号・鍵導出・crypto-shred の限界）は [07 §7.6](07-security.ja.md)。ここは配線だけ:

- **boot 時**: `AF_MASTER_KEY` をハッシュして master 鍵とし、鍵カストディアン（`localCustodian`）を
  構成する。無ければ暗号は一切無い（開発専用）。
- **Workspace 解決時**: 包まれた DEK をカストディアンで unwrap し（初回はレガシー DEK を導出して包んで
  保存する — 既存ストアを再暗号化しないための互換点）、平文 DEK を `AF_SECRET_KEY` として注入する。
  **Agent は暗号方式に無関心で、鍵の出自を知らない。**
- **ブリッジトークン**も同時に注入する（`workspaceExtraEnv`）: 用途ごとに membership 単位のトークンが 1 つ —
  `AF_INTERNAL_GIT_TOKEN`・`AF_MEMO_TOKEN`・`AF_SCHEDULE_TOKEN`・`AF_MCP_TOKEN`・`AF_DOCS_TOKEN`・
  `AF_ENGINE_ISSUE_TOKEN`・`AF_GIT_OAUTH_TOKEN`・`AF_AWS_PROFILES_TOKEN`・`AF_BRANCH_RULES_TOKEN`・`AF_SESSION_LIMIT_TOKEN`・`AF_ASSISTANT_TOKEN`（`AF_PROVIDED_ROUTES=1` のときは `AF_ROUTE_ISSUE_TOKEN` も）、それに `AF_CP_BASE_URL`。
  どれも決定的（master 鍵から導いた鍵、無ければ `WS_DATA` に置いた乱数の鍵による membership id の
  HMAC）なので、起動のたびに注入し直しても何も変わらない。**それぞれ自分のエンドポイントしか開けない**:
  memo のトークンが漏れても、テナントの MCP の秘密は読めない。`PUBLIC_BASE_URL` が無ければどれも
  注入しない。コンテナが CP に届く宛先がそれだから。

## 3.5 MCP サーバ

設計と決定は [decisions/0006](../decisions/0006-mcp-unified.ja.md)。`/mcp` は `AF_MCP_ENABLED=true` の
ときだけ登録する。

- **トランスポート**は Streamable HTTP の最小形: POST の JSON-RPC 2.0（単発 + batch）に JSON で応答し、
  SSE は無い。プロトコルの両世代に応える: ステートレスな 2026-07-28 版（`server/discover`、版は各要求の
  `_meta`）と、旧来の `initialize` ハンドシェイク。**エッジは `/mcp` を Bearer のまま素通しする必要がある。**
- **認証は PAT**（Console で発行・DB はハッシュのみ・[06](06-data.ja.md)）。スコープ（`read` か `write`）は
  発行時に固定され、発行者自身の上限で頭打ち。**role は呼び出しごとに live で解決**し、tenant はトークンで
  固定でクライアントからは受け取らない。
- **member ツール**（`internal/mcpsrv/mcp.go` の `memberTools()`）— 自分のセッションの観測と操縦（一覧・
  状態・出力・送信・作成・停止・再開）、掃除とそのアーカイブ、使用量、リポジトリとモデル、memo キュー。
  目的は「手元の Claude が自分の遠隔セッションを駆動する」こと。
- **admin ツール**（`adminTools()`）— read（Workspace・使用量・セッション・監査ログ・egress の統計と
  許可リスト）と write（Workspace やセッションの停止・メンバーの上限設定・許可リスト変更の提案）。
  `super_admin` かそのテナントの `tenant_admin` に見え、write は監査ログに `actor_kind=mcp` で残る。
- **dangerous ツール**（鍵ローテ・recreate・idle な Workspace の一括停止）は予定しない。求める声が無く、
  エージェントにそれをさせてよいかは、作る前にそれ自体の決定が要る（[decisions/0006](../decisions/0006-mcp-unified.ja.md)）。

## 3.6 memo キュー

溜めて一括でセッションへ送るメモ（テーブルは [06](06-data.ja.md)）。

- **メモの本文とカテゴリの CRUD は CP 完結**: membership 解決だけで済み、**Workspace を起動しない** —
  停止中でも別端末から追加・整理できる。グルーピングは repo × category の 2 段。
- **画像の添付はコンテナの中に置く**: メモは参照を持つだけで、`POST /api/memos/paste-image`・
  `GET /api/memos/images/{file}`・`GET`/`POST /api/memos/images/gc`・`POST /api/memos/images/hold` は Agent へ中継する。
  削除のあと Console は、メモの一覧と自分の入力欄が使う画像を挙げて掃除（`gc`）を頼む。Agent は残りを消すが、
  保存または解放から 10 分以内のファイルと、未送信の下書きが**保持**しているファイルは残す。Console は先に Agent の時計を
  読み（`GET …/gc`。キャッシュしない `{now: <Unix ミリ秒>}`）、それから一覧を読んで、その時刻を `listedAt` として送る。Agent は
  10 分以上前・未来の日時・日時なしの一覧を断る（409 `stale_keep_list`）ので、途中で凍結したタブが、その間に保存されたメモの
  画像を消すことはない。時計が得られないとき（Workspace が停止中、または Agent がこの経路より古い）、Console は掃除をしない。入力欄はアップロードと
  同時に保持を取り（`?hold=1`）、画像を外したとき・メモを追加したとき・ページを閉じたときに解放する。解放されないまま
  ページが消えた下書きの保持は、最後に更新できた時点から 7 日で切れ、それを見つけた掃除が同じ 10 分を数え始める。中継した `POST` は操作として数えられ、放置された
  Workspace を動かし続けてしまうので、Console はタイマーでは更新せず、人がタブに戻ったとき、入力欄に書いたとき、表示中の Workspace が起動または切り替わったときだけ更新する。
- **flush**（`POST /api/memos/flush`）は id のリストを受け（「レポ全体」「カテゴリ」「これら」を 1 つの
  表現で扱う）、category 見出しで 1 メッセージに連結し、対象セッションの input へ**1 回だけ**送り、
  送信済みと打刻する。送信には Agent が要るので、flush は runtime を解決する。
- **コンテナ内のオペレーター**は同じ handler に `/internal/memos` から `AF_MEMO_TOKEN` で届く。
- **保持**: 送信済みは送信時に消さず 7 日残し、一覧取得時に lazy に掃除する。
- **キュー**（[decisions/0137](../decisions/0137-message-queues.ja.md) の段 1a）: 設定のある
  カテゴリ（`GET /api/memo-queues`、`PUT` / `DELETE /api/memo-queues/{categoryId}`）がキューで、
  テナントのスイッチ（`/api/admin/tenants/{slug}/memo-queues`、既定 off）が off の間は `PUT` を拒む。
  `PUT` はフォームを開いたときの `revision`（設定のハッシュ。キューの答えに必ず入り、設定が無ければ `""`）を送り、
  そのあと設定が変わっていれば `409 memo_queue_settings_stale` を受け取る。スイッチを on にするのはすべての CP がこのバイナリになってから（[06](06-data.ja.md)）。
  その中のメモは状態を持つメッセージになる。要求が来た面 — Console・トークン面・`/mcp` — は
  ルートの登録時に決まり、provenance と入るときの状態を決める（`pending` は、Console からの
  メンバー自身のメモと、キューの `acceptOwnSessions` スイッチが on のときの、中継された
  `producerOrigin` がちょうど `user` であるトークン面の作成。ほかは `held`で、`/mcp` と、空や未知の
  origin もそう）。スイッチは `memo_queue.accept_own_sessions`（マイグレーション 0139 と 0124）で、
  既定は off、書けるのは設定の PUT だけ（省略は off）。スイッチで `pending` になったメッセージは、
  press と同じく release（ハッシュ・時刻・`release_*` の写し）を記録し、さらに
  `memo.released_by = 'setting'` を持つ。一覧の答えでは `releasedBy`、release とともに消える。
  記録された provenance が `workspace`・origin が `user` の pending メッセージへの、スイッチが on の
  キューの中でのトークン面からの変更は `pending` のまま release を取り直す。更新は呼び出し元の
  身元を運ばないので、規則が読めるのは記録された origin だけ。下の上限はスイッチが on でも効く。スイッチの変更は既存の行に触れず、`user` セッションが移した plain ノートは作成と同じく入り、held の移動は状態を変えず、すでに pending への press は何も変えない。
  `POST /api/memos/release` は held を `pending` に
  全部か無しで移す。1 件ずつ、その行自身への条件付き書き込みで、カードに見せた内容ハッシュも
  条件にする。設定と解放は Console だけ。トークン面と `/mcp` からは、キューのメッセージを
  flush も削除もできず、解放済みを編集すると `held` に戻り、キューの改名・統合・削除はできず、
  キューへの作成には上限がある（16 KiB、`[agent-fleet:` で始まる本文は不可、同じ本文が待って
  いればそれを返す、1 分 30 件）。
- **整理（Tidy）**（[decisions/0137](../decisions/0137-message-queues.ja.md) §8、段 5、slice S1）: 「発火の前の整理」の
  Control Plane 側の核。返答を適用するルートはまだない（dispatcher の自動実行は次の項目）。
  *設定*: `PUT /api/memo-queues/{categoryId}` は `tidy`（bool、省略は off）と `tidyDestinations`（カテゴリ id、最大 10、
  重複は除く。各 id は自分のこのキュー以外のキューで、そうでなければ `400 memo_queue_bad_settings`）を受ける。
  `GET /api/memo-queues` は `tidy`、`tidyDestinations`（キューの設定が消えた id は出さない）、読み取り専用の
  `noTidyAt`（整理できない Agent を見つけた発火だけが立てる）を返す。メモの答えには `derivedFrom`（元の id）、
  `sourceProvenance`、`tidyRunId`、`tidyFrom`（`{id, repo, name}`。1 件の作成・更新の答えと、消えたカテゴリでは repo と
  name が空）、`releasedBy: "tidy"` が加わる。*操作*: モデルの返答は `{"operations":[merge|split|move|keep ...]}`。
  `control-plane/internal/memotidy` が純粋な検証器で（上限はすべて名前付き定数: 操作は 80 まで、merge の元は 2〜10、
  split の部分は 2〜5、本文は 1 バイト〜16 KiB、merge の本文と split の部分の合計は元より 1 KiB までしか長くならず、
  1 回の run が読むメッセージは 40、提示する宛先は 100 まで、1 日 10 回。40 や 100 を超える入力は run 全体を理由 `bad_shape` で `dropped` にする）、1 つでも違反があれば返答全体を拒む。merge と split は plain なテキストノート（ファイル・添付・参照なし）
  だけで、merge は 1 つのグループの元だけ。グループは（provenance、producer、producer origin）で、`curator` のメッセージは
  `source_provenance` で読む。*適用*（`internal/memosrv/tidy.go` の `memoTidyApply`、1 つの `MemoTx`）: 入力のメッセージはすべて、
  まだそのキューにあり、`pending`（手動のときは `pending` か `held`）で、未送信・未 claim・flush 中でなく、run が読んだ
  ハッシュのままでなければならない。そうでなければ run は理由 `stale_input` で `dropped` になり何も変わらない。
  merge と split の元は `superseded` になり、`sent_at`（7 日の掃除が拾うため）と run の id が付く。派生メッセージは
  `provenance='curator'`、`source_provenance`、元の producer、`derived_from`、元の状態（1 つでも `held` なら `held`）、
  最も古い `created_at`、`released_by='tidy'`、見た印つき。move は適用時に保存されたキューの設定を読む: キューでない
  カテゴリならプレーンなノート、`tidy_destinations` にあるキューならそこで `pending`（`held` は `held` のまま）、
  それ以外のキューなら `tidy_from` つきの `held`。結果にかかわらず入力は見た印がつく（`memo.tidy_seen_hash` = run が
  読んだハッシュ。あとで編集か移動があればハッシュが変わり、書き込みなしで未見に戻る）。*run の記録*: `memo_tidy_run`
  （状態は `running`・`applied`・`kept`・`dropped`・`skipped`・`failed`・`undone`。id・ハッシュ・件数だけで本文は持たない）。
  ユニークインデックスがメンバーごとに `running` を 1 つに制限する。*取り消し*: `POST /api/memo-tidy-runs/{runId}/undo`
  （Console だけ。トークン面と `/mcp` にはない）は `200 {"run", "restored":[memo], "removed":["id"]}` か、
  `409 memo_tidy_not_undoable`（`error.blocked: [{"id","why"}]`。`why` は `claimed`（claim 済みか flush 中）、`sent`、
  `changed`、`gone`、`later_run`、`duplicate_ref`）。全部か無しで、適用済みでない run では `blocked` が空。派生行は削除され、
  元と移したメッセージは元の状態に戻る（`pending` に戻るのは、保存した release がまだ合い、カテゴリがまだキューのときだけ。
  そうでなければ `held`、キューでなければプレーンなノート）。run は `undone`。
  `GET /api/memo-queues/{categoryId}/tidy-runs` は `{"runs":[{id, trigger, state, reason, createdAt, finishedAt, undoneAt,
  merged, split, moved, held, sourceIds, resultIds, movedIds, undoable, blocked}], "usedToday", "dailyCap"}`（新しい 20 件。
  `held` は `held` に着いた移動の数）。*ほかの書き込み経路*: superseded の行はロックされたままで、undo 以外では
  `held` にも `pending` にもならない（store が拒む: `ErrMemoSuperseded`）。手での送信は `409 memo_locked`、設定やカテゴリの
  削除は送信済みノートにし、派生メッセージはほかと同じに編集・移動・release できる（プレーンなカテゴリからキューへの移動は
  `held` で入る）。整理のスイッチは壁ではなくガードレール: 返答はワークスペースの中で作られるので、Agent の代わりに答え
  られるコードは、この上限の中で派生メッセージの本文を選べる。マイグレーションは 0142（SQLite）と 0127（Postgres）。
- **整理の手動実行**（[decisions/0137](../decisions/0137-message-queues.ja.md) §8、段 5、slice S5。コードは `internal/memosrv/tidy.go` の
  `applyTidy`）: `POST /api/memo-tidy/apply`。Console だけ（トークン面と `/mcp` にはない）。Console が `POST /api/chat/ask` で
  提案をもらってプレビューを見せ、承認すると `{"repo","category","items":[{"id","contentHash"}],"operations":[...]}` を
  送る。1 回の呼び出しで自動実行のカテゴリ 1 つ。操作は契約のもの（`merge`・`split`・`move`・`keep`、id だけ）。Agent は
  呼ばず、カテゴリの `tidy` 設定も読まない。items はプレビューが見せたとおりのメッセージで、違うもの（ハッシュ、`pending` か
  `held` でない、claim 済み、送信済み、flush 中）が 1 つでもあれば、run を作る前に全体を断る。移動先は自動実行と同じ
  `memoTidyDestinations` が決める（一覧にある移動先、続いてキュー自身のリポジトリのカテゴリ。キュー自身は含めず、最大 100）。
  呼び出しは `Trigger: "manual"`・`RunID: ""` の `memoTidyApply` なので、効果は自動実行とまったく同じ。答え:
  `200 {"run", "memos"}`（run は run 一覧と同じ形。memos は置き換え済みになった元、派生メッセージ、移したメッセージ。何も
  変えなかった run でも同じ）、`409 memo_tidy_stale`（`error.stale` に違うものの id。run は残らない。読み取りと apply の
  ロックのあいだの変化も同じ答えで、apply が `stale_input` として見つける。こちらは `dropped` の run が残り、入力に見た印がつく）、`400 memo_tidy_invalid`（`error.tidyCode` に
  検証の code。読めない operations は `bad_shape`。run は `dropped` で記録され入力は見た印がつくが、`bad_shape` は run に
  届かない）、`409 memo_tidy_busy`（メンバーのもう 1 つの run が実行中）、`404`（自動実行のカテゴリでない、またはそこにない
  メモ）、`400 bad_request`（items が無い、重複、41 件以上）。*1 日の上限*: 手動の run は上限で断られず、
  `CountMemoTidyRunsSince` も手動を数えないので、人が押した分は自動実行の 10 回を減らさない（上限はモデル呼び出しを
  抑えるもので、この経路は呼ばない）。run 一覧には trigger `manual` で出て、取り消しは同じ route。
- **整理の自動実行**（[decisions/0137](../decisions/0137-message-queues.ja.md) §8、段 5、slice S3。コードは
  `internal/memosrv/tidy_run.go` と `internal/memosrv/dispatch.go` の `fireQueue`）: キューに `tidy` が入るまで、配備先では動かない（入れられる
  のは Console の設定 PUT だけ）。*tick のどこにあるか*: settle（突き合わせと close）、dispatch、送信、そして dispatch が
  返したジョブ（wake と整理の run。tick の fire スロットで動く）。dispatch はメンバーごとに、後始末、古い run の引き継ぎ
  （`takeOverTidy`: ロックなしの読み取りで、期限を過ぎた run があるときだけトランザクション）、続いてキューごとに
  `fireQueue`（待ちの一番古いメッセージの順）。`fireQueue` の `MemoTx` の中で、`memoWaitingFor` が発火を許したあと、
  `memoReserveAndClaim` の前に、`tidy` が on で、Agent が整理でき、見ていない `pending` メッセージ（`tidy_seen_hash` が内容の
  ハッシュと違う）を持つキューは、claim せずに run を予約し（`reserveTidy`、状態 `running`）、ジョブを返す。claim は次の
  tick。Agent が整理できるとは、動いているワークスペースが今の `GET /sessions` で `queueTidy >= 1` を見せること。止まって
  いて誰も尋ねていないワークスペースでは、キューの `no_tidy_at` が空であること（ジョブが wake のあとにマーカーを読む）。
  見ていないものがない、24 時間にそのキューで 10 回予約済み（`memotidy.DailyCap`、メンバーのロックの内側で数える）、
  Agent が整理できない、のいずれかなら run を作らず、そのまま発火する。「今すぐ実行」は整理しない。*同時に 1 つ*:
  メンバーの `running` は 1 つ（ユニークインデックス。`tidy` が on のキューは、run が動いている間 `memoWaitingFor` が
  `tidying` を返し、整理も発火もしない）。1 tick に予約するのは 2 つまで（`memoTidyRunsPerTick`）、超えたキューは次の
  tick を待つ。`memoTidyTakeoverAfter`（10 分 = 冷たい起動の待ち最大 5 分 + セッション読み取り 15 秒 + 150 秒の呼び出し + 余裕）を過ぎた run は、それに出会った次の
  tick が理由 `takeover` の `failed` で終え、入力を見た印にする。最初のプロセスの遅い apply は
  `errMemoTidyNotRunning` になり何も書かない。*入力*: 一番古い `pending` から最大 40 件、本文 96 KiB（`memoTidyTextBytes`）
  まで。残りは見た印をつけてそのまま発火し、選んだ中に見ていないものがなければ run は予約しない。*ジョブ*（`runTidy`）:
  送信と同じ keep-alive つきの wake（`wakeAndWait`。`wake` と共有）、`GET /sessions`、続いて `agentLongCallClient` で
  150 秒（`memoTidyCallWait`）の期限つきの `POST /memos/tidy`、`Content-Type: application/json`: `trigger: "auto"`、上限は
  10 / 5 / 16384 / 80、古い順の items（`group` は実効的な元の provenance・producer・producer origin ごとに 1 つの数で、派生
  メッセージは `source_provenance` で読む。`merge` はプレーンなテキストノートだけ、`move` は run がすでに移したものを false）、
  宛先はキュー自身のリポジトリのカテゴリ（`queue` は true か false）と列挙された `tidyDestinations`（別リポジトリも可）。
  キュー自身は含めず、最大 100。返答は `memotidy.Parse` と、run の id・送った items・出した宛先の id を渡した
  `memoTidyApply` を通る。*コード*（ステータスではなく `error.code` で分ける）: 拒否された 200 と `422 tidy_malformed` は
  `dropped`（理由は拒否のコードか `tidy_malformed`）、`409 tidy_busy`・`503 deny_all_unavailable`・`503 policy_unconfirmed`・
  `403 route_forbidden`・`403 agent_disabled`・`400 bad_tidy_request` は、そのコードを理由に `skipped`、`502`/`500 tidy_failed`・
  `504 tidy_timeout`・切れたか失われた呼び出し（`timeout`、`call_failed`）・その他の答え（`agent_error`）は `failed`、wake の
  あとにマーカーがない・Agent に届かない・wake の失敗は `skipped`（`no_marker`、`agent_unreachable`、`wake_failed`）。apply
  以外の終わり方はすべて入力を丸ごと見た印にし、メッセージもキューの行も変えないので、次の tick は元のものを発火する。
  *`no_tidy_at`* を立てるのは、マーカーを見せない動いているワークスペース（`no_refs_at` と同じく毎 tick）、wake のあとに
  マーカーを読めなかったジョブ、`503 deny_all_unavailable`、マーカーのない Agent への派生メッセージの送信。マーカーを
  見せる動いているワークスペースが消し（だから `deny_all_unavailable` のあとは次の run でまた立つ）、マーカーを見つけた
  送信も消す。設定の PUT は触らない。*派生（`curator`）メッセージが送れる*: item は `provenance: "curator"`、
  `sourceProvenance`、`derivedFrom`（元の数）、元の producer と producer origin を持ち、テキストだけ
  （`memoCuratorItemProblem` が壊れたものを拒む）。自動の claim は `no_tidy_at` が立っている間それを `pending` に残し、
  送信は wake のあとにマーカーを確かめ、なければ何も送らない。*待ちの理由*に `tidying` と `no_tidy`（待っているものが
  すべて派生で Agent が受けられない）が加わる。Console は知らない理由を捨てる。*しきい値のキュー*は N 件で開いたあと、
  予約が draining にするので、merge で N 件を下回っても残りは発火する。
- **配信**（decisions/0137 §6、段 1c）: 配信はキューの 1 回の発火。閉じていない配信は 1 つずつ
  キューの `maxActive` の枠を 1 つ占め、メンバー全体の上限 4 にも数える。
  `POST /api/memo-queues/{categoryId}/fire`（Console だけ）は 1 つの `MemoTx` で枠を予約し、
  古い順に `batch` 件までの `pending`（`sent_at` が空、`send_token` が無く、解放ハッシュが内容
  ハッシュと一致するもの。一致しないものは `held` に戻す）を確保して、`claimed` の配信を 202 で
  返す。待っているものが無い・空き枠が無い・テナントのスイッチが off・指示が無い・`max_sessions`
  の上限（動いているセッションと未送信の配信の和）のとき、Agent が拒むメッセージがあるとき
  （`memo_queue_item_invalid`: 64 KiB を超える本文、21 件以上の添付、4 KiB を超えるパス）は拒む。
  `enabled` は関係しない。`POST /api/memo-queues/{categoryId}/fire/{memoId}`（#4919）は名前を指定した 1 件
  だけの同じ操作で、同じ検査を通る。実行できないメモは `memo_queue_memo_not_ready` と理由で断り、
  ほかのメモに置き換えない。カテゴリにないメモは 404（キューの上限より先に確かめる）。古い
  レプリカが 404 を返して何も始めないよう、本文ではなく別のルートにしてある。上限は `sending` へ移す書き込みでも membership のロックの下で数え直すので、
  同じメンバーの 2 つの送信が両方通ることはない。送信は
  スケジューラの次の tick（§3.7）で行う: スケジュールと同じく起こして待ち、Agent に耐久キー
  `q_<配信>` を予約し、配信の状態への条件付き書き込みで `sending` に移し、`source: "queue"`・
  `queue_delivery`・`idempotency_durable` と `~/repos/<repo>` からの新しい worktree でセッションを
  作る。答えが来れば配信はそのセッション名で `open`、メッセージは `delivered`。create の結果を
  持たない答え（Agent による本文の拒否や、プロキシのエラー）は、その場で下の abandon の答えで決める。
  `GET /api/memo-queues/{categoryId}/deliveries` は新しい順に 50 件。セッションの行は
  `queueDelivery` を、メモは自分を確保した配信（`deliveryId`）を運ぶ。
  `POST /api/memo-queues/{categoryId}/deliveries/{id}/end`（Console だけ、メンバーシップで絞る）は、
  open の配信を人の言葉で終える。1 つの `MemoTx` で `open` から `closed` へ、outcome は `ended`
  （`aborted` ではない。セッションはアーカイブしない）に動かし、act mark なしで retire を待ち状態にするので、
  retire のパスがセッションの木を止める。答えは配信（200）。すでに closed の配信はそのまま答えるので、
  2 回目の押下や tick との競合は何も書かない。別メンバー・別キューの配信は `404 not_found`、
  まだ `claimed` / `sending` のものは `409 delivery_not_open`。
  **差し戻し**（[decisions/0137](../decisions/0137-message-queues.ja.md) 2026-11-19 追記の B、`internal/memosrv/defer.go`、
  `store_memo_defer.go`、migration 0146 / pg 0131）。`POST /internal/memo-deliveries/{id}/defer`（token の面。Agent の
  `POST /memos/defer` が中継する）は `{session, reason, notBefore, cancel, at}` を受け、依頼を配信に記録するだけ
  （`defer_reason`・`defer_not_before`・`defer_at` は Agent の時計）。配信が `open` でなければ `409 delivery_not_open`、
  `session` を指していなければ `409 delivery_not_yours`、キューの batch が 1 で配信のメッセージが 1 件でなければ `409 defer_needs_batch_1`、
  理由なし・1 KiB 超・`notBefore` が 10 分後から 7 日後の外（既定 1 時間後。境界から 1 分以内は境界へ寄せる）・`at` が
  この時計から 10 分超ずれていれば `400 bad_defer`。後の呼び出しが置き換え、`cancel` が取り下げる。適用するのは、動いて
  いる Agent の報告での clean な閉じ（`memoCloseClean`）だけで、閉じる前の tick でロックの外で読む。木のセッションの
  `lastTurnStartAt` が `defer_at` より後、`POST /memos/pr-snapshot` `{session, since: defer_at}` が `closed` 以外の PR を
  返す、Agent に `queueDefer` / `queuePRs` が無いか答えが無い、のどれかなら依頼は捨てられ（`defer_result` は `turn`・
  `pr`・`unread`）、閉じは `clean`。そうでなければ outcome は `deferred` で、`clean` と同じく retire を求める。その retire が
  `confirmed` になり、その後で読んだ一覧と PR の答えにも後のターンも PR も無いときだけ（`settleDeferred`。`released`・
  `done`・`fault` は `defer_result` が `released`。どの取り消しも outcome を `clean` に書き直すので、それまで待つ側は
  実行中と読む）、戻す遷移（`ReturnDelivered`）が `delivery_id` がその配信で状態が `delivered` か `unconfirmed` のメッセージを `pending` に戻す
  （`sent_at`・`delivery_id` を消し、解放のコピーを書き直し、`not_before` を設定）。前回の解放から 3 回目の差し戻しは
  `held`（`held_reason` は `deferred`、解放は消える）。キューの別のメッセージが同じ参照を `held` / `pending` /
  `claimed` で持っていれば、そのメッセージは動かさず `return_blocked` に載せる。ワークスペース停止中の保持報告からの
  閉じはそうした配信を `open` のまま残し、settle の起動は動いている Agent にしか片付けられない配信として数える。
  breaker（`RecentTurnDeliveries`）は `deferred` を飛ばす。メッセージは `not_before` を過ぎてから適格
  （`memoafter.Deferred`、`store.memoNotBeforeSQL`）で、待っているメッセージがすべてそれを待つときキューの待ち理由は
  `until` 付きの `deferred`。整理はそうしたメッセージを残すだけ。解放（と、`held` を `pending` にする Console の書き込み）
  は `not_before`・`defer_count`・`defer_reasons` を消す。`POST /api/memo-queues/{categoryId}/deliveries/{id}/return`
  （Console だけ）は閉じた配信の「キューに戻す」で、同じ遷移で `not_before` と回数を消す。`409 delivery_not_closed`、
  参照を持つメッセージを示す `409 memo_ref_taken`（何も戻さない）、`409 nothing_to_return`。`returned_at` を記録する。
  メモは `notBefore` と `deferCount` を持ち、`deferReasons` は `GET /api/memos` にだけ載る（token の面と `/mcp` には
  載せない。セッションの理由が後のセッションに届かないように）。配信は `defer {reason, notBefore, at, result}`・
  `returnBlocked`・`returnedAt` を持つ。
- **開始日時（`startAfter`）**（ADR 0137 の付記 2026-11-22、#4777、`internal/memoafter/startafter.go`）。`memo.start_after`
  （固定幅の UTC、無しは `""`、移行 0152 / pg 0137）は、メッセージを取れる最も早い時刻。`not_before` と違って中身であり、
  作成と更新がどの面でも受ける（REST の `startAfter`、`add_memo` / `update_memo` の `startAfter`。オフセット付きの
  RFC 3339 でなければ `400 memo_start_after_invalid`、過ぎた時刻は外す、60 日先まで、更新では省略で据え置き・`""` で外す）。
  あるときだけ `memoContentHash` に足し、CHECK 付きの `release_start_after` に写し、承認は消さない。取り出しは両方の時刻を
  待つ（`memoafter.Waits`、`store.memoNotBeforeSQL`）。待っているメッセージがすべて開始日時を待ち、差し戻されたものが
  無いとき待ち理由は `until` 付きの `scheduled` で、`detail.scheduled` が数える。整理はそうしたメッセージを残し、
  どのキューからも出たメッセージでは消える。Agent の中継は、未来の時刻を送ったのに答えに無い作成・更新を「残らなかった」
  と返す（古い Control Plane）。

- **実行レシピ（`agentKind`・`model`・`effort`・`route`）**（ADR 0137 の付記 2026-11-23、#4845、`internal/memorecipe`）。
  `memo.recipe`（正規化した JSON。なしは `""`。migration 0156 / pg 0141）がカテゴリの実行設定を項目ごとに上書きする
  （別のエージェントを指定したメッセージは、カテゴリのモデル・effort・route を引き継がない。支出上限はカテゴリのまま）。
  作成と更新はどの面でも受ける（REST、`add_memo` / `update_memo`。キュー設定と同じ検査で、外れたら
  REST では `400 memo_recipe_invalid`（`/mcp` では `isError` のツール結果）。キューのないメモへの指定も同じ。更新では省略で据え置き、`""` で外す）。設定したときだけ
  `memoContentHash` に足し、`release_recipe` に CHECK 付きで写す。取り出しは実効レシピが同じメッセージだけを
  バッチにし（最も古い対象が決める）、配信の作成本体はそれを使い、整理は保存されたレシピの違うメッセージをマージせず、
  継続は自分で書かなければ引き継ぐ。
  モデルを指定した作成と更新、エージェント・モデル・route を変える設定の保存（Console の PUT と、設定ファイルの承認）は、
  実効のエージェントがそのモデルを動かせないと利用者の Agent が答えたとき、REST では `400 memo_model_unavailable` で断る（`/mcp` では Agent の理由を
  添えた `isError` のツール結果。`internal/memomodel`、#6335）。Control Plane はモデル一覧を持たず、動いている Agent に
  `GET /agents/{kind}/models/check` で聞く（トランザクションの外で、1 回の照会は最長 6 秒、1 回の書き込みで最大 2 回。
  2 回目は 1 回目の間に設定が変わったとき）。照会は検査の最後なので、待っているメッセージを返すだけの作成では聞かない。
  停止中のワークスペース、古い Agent、答えが返らないときは保存を通す。Agent が全部そろっていると言えない一覧
  （言えるのは、取得したばかりの Codex の一覧と、起動し終えた OpenCode の一覧だけ）、今の作成ならキャッシュした一覧で
  受け付けるモデル、モデルを自分で持つ route（利用者が保存した既定の route も、ポリシーで適用されていない間も含む）も同じ。
  その場合は作成時に決まり、再試行でも同じ理由・同じレシピで断られたメッセージは承認待ちに戻る。

- **型付きの参照**（[decisions/0137](../decisions/0137-message-queues.ja.md) §4、step 3 の Control Plane 側）。
  メッセージは作業項目への指し先を持てる。本文は写さない。Agent（step 3b、実装済み）と Console（step 3c）はこの契約の上に作る。
  - *wire。* `reference` は `{"provider": "github", "key": "acme/app#12", "url": "https://github.com/acme/app/issues/12"}`
    の object で、無ければ出ない。`POST /api/memos`・`POST /internal/memos`（作成）と、両方の `PATCH`（無ければそのまま、
    完全な object で設定、`{}` か 3 項目とも空で外す、`null` は無いのと同じ）が読み、`GET /api/memos`・`GET /internal/memos` の
    各 memo に載る。ホストされた `/mcp` の memo ツール（`add_memo`・`update_memo`）も同じ `reference` を同じ意味と同じ検証で受け取り、`held` で入る。参照を持つメッセージは `text` で、`body` が空でよいのは
    参照があるときだけ（画像だけは従来どおり）。保存は `memo.ref_provider`・`ref_key`・`ref_url` の 3 列で、無ければ `''`
    （移行 0138、Postgres は 0123）。
  - *検証*（`400 memo_ref_invalid`）。3 つそろうか、3 つとも無いか。`provider` は小文字にし、セッションを始められるもの
    （`github`・`jira`・`bitbucket`）だけ。`key` は `github`・`bitbucket` が `owner/repo#N`（小文字にする。`#N` だけは不可）、`jira` が
    `PROJ-12`（大文字にする）で、200 バイトまで。`url` は host のある http / https で、空白なし、2048 バイトまで。
    保存されるのは正規化した形。
  - *状態と由来は経路のもの*（§3）。Console は `pending`、token 面と `/mcp` は `held` で release の 1 回の押下を待つ。
    セッションからの参照だけのメッセージも免除しない（ADR の未決 2 は未決のまま）。release の hash（`memoContentHash`）は
    参照を含め、参照の無いメッセージの hash は従来と同じ。token 面や `/mcp` からの参照の設定・変更・解除は、本文の変更と
    同じく release 済みを `held` に戻す。Console からの同じ変更は `pending` のまま hash を取り直す。pending の行は
    `release_ref_*` に写しを持ち、他の内容と同じく CHECK で守られる。
  - *キューごと・(provider, key) ごとに開いているメッセージは 1 つ。* 開いている = `held`・`pending`・`claimed`（発火できる、
    または発火中）。`unconfirmed`・`delivered`・`superseded` は閉じている（`unconfirmed` は自動では発火されず、人が見る）ので、
    同じ項目をまた追加できる。`github`・`bitbucket` の key は大文字小文字を区別せず比べる。強制は、メンバーの lock の中の
    トランザクションで行う（メンバーの memo 書き込みは既に直列化されるので、SQLite でも Postgres でも複数の Control Plane
    プロセスをまたいで効く）。検査を飛ばす書き手のために、開いている行への部分 UNIQUE index `idx_memo_open_ref`
    （membership・repo・category・provider・key）が二重目の守り。
    - *作成* で、そのキューに既に開いている参照を足しても、エラーにしない。既存のメッセージを `201` でなく `200` と
      `"existing": true` で返す。何も足さず、token 面の回数制限にも数えない。繰り返しても安全。
    - *更新* で参照を設定・変更した結果、または別のキューのカテゴリへ移した結果が、開いているものと重なれば
      `409 memo_ref_duplicate`（どのメッセージが持つかをメッセージに書く）。
    - *カテゴリがキューになる* とき、同じ参照で両方が開くことになる 2 つのメモがあれば、また *rename で統合* するとき、移す行が
      残る側の行（または移す行どうし）と重なれば、同じ `409 memo_ref_duplicate` で全体を断り、何も動かさない。どちらを捨てるかは
      メンバーが決める。送信済みのメモは `delivered` になり数えない。メッセージを `pending` に戻す場合（送られなかった配信が
      claimed を返す）は、`claimed` も開いているので重ならない。
  - *発火。* Agent の `POST /sessions` が受ける `queue_delivery.items[]` の item に `"reference": {"provider","key","url"}` が
    加わる（無ければ出ない。`body` は `""` でありうる）。配信の item が持つ参照がちょうど 1 つのとき、create に
    `"work_item": {"provider": "github", "key": "acme/app#12"}` も載せる。Agent の `session_create` が作業項目からの起動で
    既に受け取る object で（title・type・labels は参照が保たないので送らない）、セッションの作業項目のリンクは作業項目の規則に従う。ブランチは Agent の側にある: キューの create はブランチを送らず、Agent が `work_item` からメンバーの命名規則で名前を付ける（[04](04-agent.ja.md) のキューの create）。
    0 個か 2 個以上なら `work_item` は無く、セッションは Agent の `temp/<slug>` ブランチのままになる。
  - *マーカー。* Agent が参照を持つ item の prompt を組めるとき、`GET /sessions` が `"queueRefs": 1` を返す（`queueReport` とは
    別の数で、そちらは 1 のまま）。参照を含む配信は、これの無い Agent には送らない。step 3b より前の Agent には無い。
    送信は wake のあと、key を予約する前に Agent に尋ねる。無ければ配信は `not_sent` で閉じ、メッセージは元の `pending` に戻り、
    キューの `noRefsAt` が立つ。立っている間、自動の発火は参照を持つメッセージをそのままにして残りを発火し、「今すぐ送る」は
    もう一度試し、参照だけが待っているときキューの `waiting` は `{"reason": "no_references"}` になる。動いている Workspace の
    Agent がマーカーを送ると dispatcher が `noRefsAt` を外す。`noRefsAt` はキューの JSON に `noReportAt` と並ぶ。断られた送信は
    他の not sent と同じくキューを back-off させる。
  - *手動送信の文面。* 手動で送るメッセージの参照は `buildFlushMessage` が `作業項目: <key> (<url>)` の行にする。Console 自身の
    組み立て（`composeMemoMessage`）をそろえるのは step 3c。
- **前提（`after`）**（ADR 0137 の 2026-11-19 追記 A の step 1、`internal/memoafter`）。メッセージの `after` は、待つ相手となる
  同じキューのメッセージの id の JSON 配列（`memo.after_ids`、なしは `""`、最大 10）。作成は id か参照のキーを受け取り（キーは
  書き込みの時点で、そのキューでその参照を持つ `superseded` でない最新のメッセージに解決する）、更新も同じで、なし = 据え置き、
  `[]` = 外す。全経路（Console、Agent の中継経由のトークン面、`/mcp` の `add_memo` / `update_memo`）で同じ。前提は
  `(created_at, position, id)` でそのメッセージより前にあり、循環しないこと。それ以外、キューの外のメッセージ、リストを持ったままの
  別カテゴリへの移動は `400 memo_after_invalid`。リストは `memoContentHash` の一部（空でないときだけ足すので既存の解放は変わらない）で、
  解放の写し（CHECK 付きの `release_after_ids`）にも入る。*満たされた* は: 配信（手動送信でなく）で `delivered` になり、
  その配信が `clean` で閉じ、期限超過で retire されておらず、さらに「最初のターンが記録されて悪くなく、PR スナップショットが
  `none` か `merged`」または「最初のターンが記録されず、スナップショットが `merged`」（`store.AfterDeliverySatisfies`）。**PR
  スナップショット** は配信に持つ（`pr_snapshot`、`pr_state` = `""`/`waiting`/`none`/`merged`/`closed`/`gone`、`pr_read_at`、
  `pr_tried_at`、`pr_changed_at`、migration 0145 / pg 0130）。settle パスが、`queuePRs` を送る稼働中の Agent に
  `POST /memos/pr-snapshot` で聞く（初回は `{session, since: closed_at, forges: true}`、以後は `{since, prs: [{provider,key,url}], forges: true}` で番号指定。
  `forges` は、答えに GitLab と Gitea / Forgejo の PR があってもこの Control Plane が読めることを示す）。
  pending のメッセージが待つ配信ごとに最短 10 分おき（`ListPRSnapshotsDue`）。Agent はセッションのブランチの PR と
  `started`/`created`/`working` の PR リンクを、`since` より後のプロバイダの答えだけで返す（`branchpr.Cache.FetchSince`）。答えには
  必ず `X-AF-PR-Snapshot: 1` が付く。`[]` は「PR なし」。エラー、マーカーなし、ヘッダなしの答えは何も決めない。スナップショット前の
  `404 pr_snapshot_no_session` は `gone`。`none`・`merged`・`closed`・`gone` は確定で、`none` と `gone` はまだ答えのない配信にしか
  書かれない。開いているキューの pending がすべてスナップショットだけを待ち、枠が空き、ワークスペースが停止しているとき、
  dispatcher は起こしてよい（`memo_pr_wake`、メンバーごとに 1 時間に 1 回・1 日 24 回まで、24 時間変化のないスナップショットのため
  には起こさない、監査 `workspace.queue_pr_wake`）。この起動は配信ではないので、1 日の発火数にも `CountMemberWakesSince` にも
  入らない。メッセージが待つスナップショットが 24 時間変わらなければ 1 回通知する（`memo-queue-pr-stale`）。dispatcher の
  `ListQueuePendingStats` は同じ規則を SQL で書いて（`store.memoEligibleSQL`）`Count` の横に `Eligible` を数える。`Eligible` が
  しきい値を開き claim が取る数で、`Count` は drain を続ける。待っているメッセージは枠を使わず、claim（押した場合も）は飛ばす。
  毎 tick、前提がもう満たされえない pending のメッセージ（aborted・unknown などの clean でない閉じ方、悪い最初のターン（結果の記録がない短いものは先に答えを待つ）、期限超過の
  retire、マージされずにクローズされた PR（`pr_closed`）、スナップショット前にセッションが消えた（`session_gone`）、閉じてから
  24 時間たっても最初のターンも PR もない（`no_pr`）、`unconfirmed`、削除、移動、superseded、手動送信）は `held` に戻り、
  `memo.held_reason`（`{"after","reason","at"}`、`held` を出る書き込みで消える）を持つ。pending になってから `max_task_hours` を
  超えて待っているものは 1 回通知する（`memo-queue-blocked`）。一覧は held と pending のメッセージに `afterStatus`
  （`[{id,label,state,reason,prs}]`、`prs` は理由 `pr` と `pr_closed` のとき）と `heldReason` を返す。キューの `waiting` に `prerequisites`（`detail.blocked`）が加わり、
  `below_threshold` にも `detail.blocked` が付く。sweep は、同じキューの held か pending のメッセージが指す `delivered` を消さない。
  整理は、前提を持つ・前提になっているメッセージを残すだけ（`keep_only`）。

## 3.7 バックグラウンドジョブ

いずれも CP 内の goroutine。間隔は env で、`0` は無効化。

- **メッセージキューの配信**はスケジューラの tick（`AF_SCHEDULER_INTERVAL`）に乗るので、
  `AF_SCHEDULER_INTERVAL=0` ならキューの送信も止まる。各 tick はまず 60 秒以内で片付ける:
  発火の持ち時間（起動待ちのタイムアウト + 10 分）より古い `claimed` は `not_sent` で閉じる。
  同じく古い `sending` は Agent の `POST /sessions-idempotency/{key}/abandon` の答えで決める
  （200 は open、202 は保持、404 `not_created` は `not_sent` で閉じる。その応答の
  `refused` がレシピを理由にした作成の拒否を示すなら、作成の応答を読めたときと同じに扱い、拒否を
  残して、繰り返しならメッセージを保留にする（#6341）。503 はその `queueDelivery`
  を持つセッションを探し、あれば open、無ければ `unknown` で閉じてメッセージは `unconfirmed`、
  答えが無ければ保持）。`open` は**占有の規則**（下）で決める。
  Workspace が止まっている間、`sending` は枠を保持する。
  動いているのに Agent が答えない Workspace や、起動中・停止中の Workspace では何も閉じない。
  そのあと、キューの送信は最大 2 本まで、tick の並列 4 発火をスケジュールと分け合う。配信の状態の
  移動はすべてその状態への条件付き書き込みなので、遅れた送信と照合のどちらか一方だけが動く。

  **占有の規則**（[decisions/0137](../decisions/0137-message-queues.ja.md) §6 の表）。
  `GET /sessions` に `queueReport: 1` を載せる Agent の Workspace では、`open` の配信は、
  その木（配信のセッションと、`origin == "session"` で `originSession` の連鎖がそこへ着く
  全セッション。深さを問わない。辿るときに名前を覚えるので循環は終わる）のどれかが
  保持されている間、枠を持つ: 機械が働いている（`machine`）、人が動く必要がある。運ぶ対話つきで
  停止中も含む（`person`）、利用上限を待っている。`limited` か予約済みの `rateLimitResumeAt`（`limit`）、
  `wakers` が 0 でない（`wakers`）、`wakersUnknown` が立っている、または状態が分からない（`unknown`）。
  木の中のアーカイブ済みセッションは何も保持しない。次の 2 つは保持ではなく理由も残さないが、その
  読み取りで配信を閉じさせない: アイドルの親がまだ読んでいない子の回答（#4643）と、木のセッション宛てで
  まだ届いていない peer メッセージ（`pendingPeers`、#5270）。後者は、最新のものを積んだ時刻と、
  行が報告するセッションの最後のターン終了（明示的な停止で消え、そのときはキュー時刻だけで数える）の
  遅い方から 15 分まで。そういうメッセージを見た読み取りは clean な読み取りの回数を 0 に戻すので、閉じる
  には、それの無い読み取りが 2 回続く必要がある。Workspace の停止中は保存した理由だけが効き、配送中の
  メッセージは理由を残さない。どれにも当たらない読み取りが 2 回続いたとき
  `clean` で閉じ、セッションがアーカイブされたか Agent の一覧から消えたとき `aborted` で閉じる。
  読み取りは先に配信へ保存する（`held_by`・`held_session`・`held_seen_at`・`idle_ticks`・
  `progress_seen_at`）。membership のロックの後ろで書き、clean な読み取りの回数は保存済みの行から
  数える。読み取りは始める前にデータベースが番号を振り（`read_gen`）、保存済み（`held_gen`）より
  古い番号の読み取りは断るので、時計は順序を決めない。閉じるのも同じトランザクション。2 回の読み取りの間に作られた watch や、
  別の Control Plane が保存した新しい読み取りは、これで閉じるのを止める。**Workspace が止まって
  いる間や Agent が答えない間は、読めた報告だけが答えを変える**: 最後に保持されていた配信は
  ミラーが何と言っても open のまま、何も保持されていなかった配信は、ミラーがそのセッションの稼働中
  や運ぶ対話を示さない限り 2 回目の tick でミラーから閉じる。`queueReport` を送らない Agent
  （別の数を送る Agent も）は、報告のいらない規則のまま（アーカイブ・削除・運ぶ対話なしの停止・
  2 tick 続けての idle）で、何も retire しない。

  **閉じたら止める。** クリーンな close は同じトランザクションで `retire_pending` を立てる。
  以後の tick は、それが立った閉じた配信について、Workspace が動いていて `queueReport` を返す間
  `POST /sessions/{name}/retire` を呼ぶ。終わらせるのは Agent 自身の言葉で、
  `memo_delivery.retire_result` に残す: `complete: true`（`confirmed`）、root が `released`
  （retire が始まったあとに人がそのセッションを起動した。もう人のもの）、root の下の一部だけが
  released で残りは止まっている（`done`）、成功した報告がそのセッションをもう載せていない（`gone`）、
  409 `retire_not_root`（`fault`。ログに残し、繰り返さない。配信のセッションは必ず root）。
  404 は確認にならず、503 `retire_wait_cancelled` やタイムアウトは後の tick で繰り返す
  （Agent は root ごとに 1 度に 1 つの retire しか走らせず、呼び出しが待たされることがある）。
  止まった Workspace は起こさない。また機械が働き出したセッションも他と同じく retire する
  （失敗した retire のあとで watch が再発火した場合と見分けがつかないため）。時間では終わらない。
  読み取りから Agent が retire を始めるまでの間に人が再開したセッションは Agent が守る:
  エンベロープの `actMark` を報告と一緒に保存し（`memo_delivery.act_mark`。`ObserveDelivery` が残りと
  一緒に書く）、retire はすべて、判断の元になった報告の `{"ifNoActSince": mark}` を付けて送る。
  クリーンな close の保存済み報告（動いている Workspace の読み取りも、止まっている Workspace の保存済み報告も）と、
  overdue の retire の最初の試行時の保存済み報告である。この mark は `memo_delivery.retire_act_mark` に固定され
  （close か overdue の最初の試行が設定し、progress を見たら消す）、確認できない再試行は毎回同じ値を送る。
  overdue の配信は open のまま `act_mark` を新しい読み取りで上書きし続けるため。overdue の固定は、判断した
  報告の世代（`retire_gen`。0 は未固定、固定された mark の 0 は「mark なし」の固定）に対する 1 回の条件付き書込みで、
  先に新しい報告が保存されたら何も送らず次の tick でやり直す。progress は固定を消し、試行の完了記録も同じ世代で条件付ける。その読み取りのあとに人が起動・入力したセッションは
  `released`（root）か `done`（root の下）で返り、どちらも従来どおり保留中の retire を終わらせる。
  `actMark` を送らない Agent には body を付けない。
  エンベロープの `actIncarnation`（その mark を配った Agent のカウンタの実行を指す識別子。#4265）は mark と一緒に保存し
  （`memo_delivery.act_incarnation`）、一緒に固定し（`retire_act_incarnation`。progress で一緒に消える）、retire の body に
  `{"ifNoActSince": mark, "actIncarnation": id}` として載せる。保存した識別子が無い（古い Agent、またはアップグレード前の行）
  ときは載せず、従来どおり。Control Plane は組を保存して送るだけで、固定した組は Agent が再起動しても mark と同じく固定の
  まま。Agent がセッションごとに判断する（現在の実行で記録された人の操作は、以前の実行の一覧より後）。古い Control Plane が
  同じ DB にいると、古いほうは `act_mark` だけを書いて識別子を書かないので組が食い違いうるが、Agent は同じ規則で読む
  （最悪でも従来どおり番号で比べる）。
  `aborted` の close は何も retire しない。

  **Overdue。** キューの `maxTaskHours`（1〜72、既定 12）より長く open の配信には `overdue_at` を
  付け、メンバーへ通知を 1 件出す（kind `memo-delivery-overdue`、`EventID` は
  `memo-overdue-<配信>` なので 2 つの Control Plane でも 1 回）。Agent が報告するかどうかにかかわらず
  全配信が対象。Overdue だけでは何も空かない。報告が読めて、木のどのセッションも 1 時間
  進捗を見せなかった（busy の行で進捗が新しい、または `busyProgressLapse` より若い
  バックグラウンドジョブ）ときに木を retire し、Agent が確認する（`retired_at`。あとで進捗が
  見えたら消す）まで tick ごとに繰り返す。枠は、報告が木に何も保持が無いと言った時点で通常の規則が
  空ける。人の返事を待つセッションは設計どおり占有のまま。配信のセッションの最初のターン
  （`queueTurn`）は、現れたときに配信へ写す。配信の DTO には `heldBy`・`heldSession`・
  `overdueAt`・`firstTurn` が付く。

  **dispatcher**（[decisions/0137](../decisions/0137-message-queues.ja.md) §6・§7。settle のあと、
  tick のキュー用 2 枠のうち settle の送信が残した分で、45 秒の持ち時間で動く）。「今すぐ送る」と
  同じ `memoReserveAndClaim` を membership の行のロックの下で通してキューが自分で発火するので、
  2 つの Control Plane が空き枠より多く確保することはなく、条件はすべて保存した状態から読む
  （メモリには持たない）。発火するのは、テナントのスイッチが on で、`enabled`、`paused` でなく、
  開いていて、`pending` があり、同じ agent kind のキューに属するセッションで利用上限を待っているもの
  （`held_by = limit`）がメンバーに無いとき。**開く条件**: 常時、窓（`openCron` が直近 `openMinutes`
  以内に当たっている。IANA ゾーン `tz`、空なら UTC）、閾値（`openAfter` 件が pending で、1 分間
  何も追加・リリースされていない。そのあと pending が空になるまで `draining` を行に残す）。**上限**:
  `maxFiresPerDay`（既定 20、1〜200）は直近 24 時間に作った配信を数え、claim の中で読む。決済だけの
  起こしも含む。**順序**: 最も長く待つメッセージを持つメンバー、メンバーの中では最も古い
  メッセージのキュー、1 ラウンドにつきメンバー 1 発火。**バックオフ**: 未送信で閉じた配信（Agent が拒否、起こしに失敗、
  上限に当たった）があるとキューは待つ。5 分から始め、続くたびに倍にして 4 時間まで。キューの新しい
  配信から読む。**サーキットブレーカー**: 最初のターンが
  記録されていて、最後の再開（`breaker_after`）より後に作られた直近 2 つの配信が、どちらも失敗・
  中断・クリーンな終わりなしの 1 分以内の終了だったとき（結果の記録がない短いターンは、最後の答えが `Done:` なら
  悪いと数えない（`store.TurnBad`）。閉じて答えの読み取りを 1 回試すまでは未確定として読み飛ばす（`breakerRun`））、キューを止め（`paused`・`paused_reason`）、
  1 回だけ通知する（`memo-queue-paused`）。`POST /api/memo-queues/{id}/resume` で戻す。一時停止が止める
  のは自動の発火で、「今すぐ送る」は止めない。**`queueReport` を送らない Agent** には自動では
  発火しない: 動いている Workspace は読んで `no_report_at` を立て（キューの DTO に出る）、止まって
  いるものは読まない。自動で撃った配信（`memo_delivery.auto`）は起こしたあとに確かめ、報告が無ければ
  メッセージを戻す。**pending があるのに何も始まらない理由**:
  `GET /api/memo-queues` はキューごとに `waiting: {reason, until?, detail?}` を足す（実行できるとき、
  待っているものが無いとき、古い CP からは無い）。保存はしない。発火してよいかを決める関数は
  `memoWaitingFor`（`internal/memosrv/dispatch.go`）の 1 つで、dispatcher は membership のロックの中で、一覧は
  ロックを取らない `MemoRead` で呼ぶ。理由はこの順に調べ、最初に当てはまったものを返す:
  `tenant_off`、`disabled`、`no_report`、`paused`、`window_closed`（`until` = 窓の次の開始。キューの
  タイムゾーン）、`below_threshold`（`detail.needed`・`detail.waiting`）、`quiet_minute`（`until` =
  静かな 1 分の終わり）、`daily_cap`（`until` = 直近 24 時間の数が上限を下回るまでに古い実行が抜ける時刻）、
  `backoff`（`until` = バックオフの終わり）、`usage_limit`（`detail.agentKind`）、`no_place`
  （`detail.by` = `category` か `member`）。セッション数のクォータ不足はこの中に入らない。**決済だけの起こし**: pending があるキューの全枠が、止まった Workspace の
  `sending` か、retire を待つ overdue の配信で埋まっているとき、Workspace を起こす（tick の発火枠の
  1 つで、キューごとに 10 分に 1 回まで、Workspace ごとに tick に 1 回まで。tick の送信がキューの枠を
  使い切っていても起こす）。結果 `wake` の閉じた配信として記録し、その日の発火に数え、一覧には出さない。
  **通知**（それぞれ `EventID` で 1 回）: `memo-queue-paused`、`memo-queue-waiting`（全枠が人の返事待ちの
  セッションで埋まっている。配信の組ごと）、`memo-delivery-unconfirmed`。**ロックの後ろでの再確認**: 自動発火の claim と決済の起こしの記録は、
  テナントの行を取り（スイッチを off にする側はそれを待つ）、スイッチ・キュー（`enabled`・`paused`・上限）・
  未送信のバックオフ・利用上限を membership のトランザクションの中で読み直すので、tick が先に読んだ
  ものでセッションが始まることはない。利用上限は `memo_delivery.limit_kinds`（木のどのセッションでも
  上限待ちのものの kind。最も強い理由だけを持つ `held_by` とは別に持つ）を読むので、上限待ちの親に
  動いている子がいても kind は保持され、kind を変えたキューは古い kind に止められない。ブレーカーの
  pause も現在の `breaker_after` から membership のトランザクションで決め、resume も同じ中で行うので、
  resume より前の失敗で決めた pause が後から入ることはない。`draining` は pending が 0 になる
  トランザクションの中で終わる（`MemoTx` は commit の前に確かめる）ので、空の瞬間のあとに足した
  メッセージは新しいバッチになる。pause は、メッセージが残る間 draining を残し、resume で続きを流す。
  **起こしの上限など**: 決済の起こしは 1 tick に最大 2 つ（tick はそれを待つ）、同じ Workspace は、
  どのキューが頼んでも 10 分に 1 回まで（メンバー単位で、membership のロックの中で数える）。最後の
  pending を claim して drain を終わらせたバッチが未送信で戻ったときは、キューを draining に戻す
  （`memo_delivery.drain`）ので、通り越した閾値をまた待つことはない。配信が閉じたあとに最初のターンが
  見えたセッション（先にアーカイブ・停止した）は、閉じてから 1 日、閉じた配信へ写すのでブレーカーが
  数える。届いた配信は試す前に、パスの期限を引き継がない context で `turn_tried_at` を付け（このパスには 20 秒の専用の持ち時間がある）、最も前に試したものから順に読むので、いつまでも埋まらない 50 件が残りを止めることはない。最初のターンを見る前に削除されたセッションは読むものが無く、その配信は数えない。drain の印は共通の claim が付けるので、手動の発火で最後のバッチが戻っても drain は戻る。**idle の
  回数と `gone`**: 2 回目の clear は、保存済みの行自身が clear（`held_by` が空）のときだけ数えるので、
  古い Control Plane の idle の回数が 1 回の clear で閉じさせることはない。保留中の retire が `gone` で
  終わるのは、閉じたあとに行った読み取りのときだけ（tick のキャッシュに root が無いときは読み直す）。
  **削除ガード**: 有効な
  キューはスケジュールと同じようにリポジトリの削除を止める（`schedule_in_use`）。**版が混在するとき**:
  古い Control Plane は自分では発火せず、その設定 PUT は新しい列を 1 つも書かないので、設定も状態も
  （一時停止も）そのまま残り、古い版が作ったキューは今までの既定値（常時開・1 日 20 回）になる。新しい
  Control Plane の PUT は設定を置き換え、状態には触れない。

- **reaper（idle-stop）** — `AF_IDLE_SWEEP_INTERVAL`（1 分）。**既定で有効**: セッションは 1 時間で
  （`AF_SESSION_IDLE_TIMEOUT`）、人の判断待ち — 質問・プラン承認・許可 — のセッションは
  `AF_INTERACTION_IDLE_TIMEOUT` で（未設定ならセッションの値）、Workspace は 2 時間で
  （`AF_WS_IDLE_TIMEOUT`）idle になる。これらは配備の既定値で、テナントの limits がそれぞれを `0` も
  含めて上書きする。4 段:
  - **tier 1** は、アタッチされていない idle なセッションを halt する — `shell` と `ssm` 以外の全 kind
    （この 2 つは halt が実行中のジョブを殺すため対象外）。再開できる。
  - **tier 2** は、presence（§3.3）が無く、Workspace を引き留めるセッションも、走っているリポジトリの
    取り込みや画像ジョブも無く、記録された活性（§3.2）からタイムアウトを過ぎた Workspace を止める。`starting` の
    Workspace には触らない。reaper は見たものを公開するので、管理画面の「なぜ止まらないか」は reaper
    自身の答えになる。
  - **tier 3**（ecs-ec2 のみ）は、`AF_ECS_EC2_HIBERNATE_AFTER_SEC` より長く止まっている Workspace の
    home を休眠させる: EBS ボリュームをスナップショットして削除し、次の起動で戻す。既定 off。
  - **tier 4**（ecs-ec2 のみ）は、Workspace が何をしていても `AF_ECS_EC2_BACKUP_EVERY_SEC` ごとに home を
    別のアベイラビリティゾーンへ写す。既定 off。
- **usage サンプラー** — `AF_USAGE_SAMPLE_INTERVAL`（5 分）ごとに、running な Workspace の占有秒を日次と
  時間単位のバケツへ加算する。稼働ヒートマップの元にもなる。モデルの資格情報は利用者持ちなので、
  **運用者のコストはトークンでなく占有時間**で、それをこれが測る。`0` で止まる。同じ巡回が `starting` の
  上限も執行する（`start_deadline.go`）: 最後の起動とこの CP が初めて見た時点の遅い方から
  `AF_WORKSPACE_START_DEADLINE`（30 分）経っても `starting` のままでタスクも動いていない（アダプタの
  `runtime.TaskCounter`、無ければエージェントの応答で判断）Workspace を、明示の停止と同じライフサイクルの柵の
  下で停止する。背景で起動を続けるアダプタ（`runtime.LaunchBudgeter`、ecs-ec2）は上限を自分の予算まで引き
  上げる。停止は巡回から切り離して同時に 2 件まで、1 件 2 分以内で走らせる。空いた枠は、柵を越えた最後の
  試行が最も古い期限超過 Workspace から順に回すので、全件に順番が届く。柵が塞がっていた回は試行に数えず、
  その Workspace は次のサンプルで先頭に並ぶ。そこに届くのは収束し得ない起動だけ（ECS が配置を拒むタスク
  など）。`AF_WORKSPACE_START_DEADLINE` を `0` にすれば無効。サンプラーを止めてもこれは止まる。
- **クラウドコストのポーラー** — 請求書のある runtime（AWS のターゲット）では、`AF_CLOUD_COST_INTERVAL`
  （6 時間）ごとに Cost Explorer を直近 `AF_CLOUD_COST_WINDOW_DAYS`（7 日）分読み、コスト配分タグで
  メンバー別に按分する。`docker` と `native` では何もせず、コストの画面も無い。`0` で止まる。
- **git GC** — `AF_GIT_GC_INTERVAL`（24 時間）ごとに内蔵 git の bare で `git gc --auto` を走らせ、
  `AF_LFS_GC_GRACE`（14 日）より古い LFS の孤児を prune する（進行中の push と競合しない）。オブジェクトが
  ディスクに届かなかった台帳の行も、同じ猶予期間を過ぎたら消す。**共有ホストの
  RAM を守るため逐次実行**（[91](91-internal-git.ja.md)）。`0` で止まる。
- **scheduler** — `AF_SCHEDULER_INTERVAL`（1 分）ごとに期限の来たスケジュールを発火させ、スケジュールごとの
  ゆらぎ（`AF_SCHEDULE_JITTER`、2 分）で散らす。発火は停止中の Workspace を CLI の自己更新無しで起こし、
  `AF_SCHEDULE_WAKE_TIMEOUT`（起動予算の 300 秒）まで待ち、`AF_SCHEDULE_SETTLE` の間 keep-alive を保つ。
  `0` で止まり、何も発火せず Console はスケジュールの欄を隠す。
- **監査 sweep** — `AF_CLAUDE_AUDIT_INTERVAL`、opt-in で既定 off。コンテナ内で claude がすることは CP の
  proxy を通らないので見えない。Agent → CP 方向は意図的に塞いであるので **CP が pull する**: running な
  claude セッションの transcript を読み、書き込み・編集・コマンドを監査する（`actor_kind=claude`）。
  セッションごとの cursor で進み、**初めて見たセッションは baseline を取るだけ** — 過去を遡って監査しない。
- **ecs-ec2 のプール** — ドリフト sweeper（`AF_ECS_EC2_SWEEP_SEC`、5 分）がスロット・ボリューム・所有者
  タグを AWS から導き直し、落ちた CP がやりかけたことを終わらせる。golden スナップショットの自動焼き
  （`AF_ECS_EC2_GOLDEN_AUTOBAKE`、on）は、Workspace イメージが変わると、新しい home の元になる
  スナップショットを焼き直す。idle-stop の有無に関わらず動く。
- **エンジン** — ロールごとのコントローラ・エンジン表の再読込・借用カタログのポーリング（§3.9）。
- **metrics は常駐ジョブでなく on-demand。** CP が Workspace と同じホストにいれば `/proc` とコンテナの
  cgroup を直接読み、そうでなければ（ECS）Agent に聞く。ホスト全体の統計は配備管理者に限る — あるテナントが
  他のテナントの負荷を推し量れないように。

## 3.8 egress 統制の CP 側

設計と段階運用 — log-only → allowlist → enforce — は [07 §7.8](07-security.ja.md)。CP に住んでいるもの:

- **egress-proxy サブコマンド** — `control-plane egress-proxy` で同じバイナリが forward proxy として動く
  （FQDN 判定・TLS 非復号・`AF_EGRESS_LISTEN`、`:3128`）。許可リストに無いホストを遮断するのは
  enforce のときだけで、loopback・link-local（クラウドのメタデータのアドレスを含む）・unspecified の宛先は
  どのモードでも拒否する。
- **egress-agent サブコマンド** — `control-plane egress-agent` は ADR
  [0122](../decisions/0122-egress-gateway.ja.md) の egress ゲートウェイ上の小さなエージェント（決定 4、
  `internal/egressagent`）。policy から Squid の許可ファイルとモードの include を書き、変わったとき
  （と起動時に 1 回）Squid を再読込する。Squid のログは保存したファイルオフセットから ingest へ送る。1 行が 1 イベントで、
  `id` は行の位置。前提にする Squid の設定行とログ形式はパッケージの doc にある。
- **policy 配布** — `GET /internal/egress/policy` が実効の許可リストとモードを proxy とゲートウェイの
  エージェントへ返す。
- **ingest** — `POST /internal/egress`（`AF_EGRESS_TOKEN`）で観測イベントを受けて日次に集計する。
  would-block は日 × ホストで重複を除き、監査ログにも記録する。`id` を持つイベント（egress ゲートウェイが
  送るもの。ADR [0122](../decisions/0122-egress-gateway.ja.md)）は `at`・`source`・`dest` と一緒に生のまま
  保存し、何度再送されても 1 回だけ保存・集計する。
- **保持期間** — 生のイベントは `AF_EGRESS_EVENT_RETENTION_DAYS` 日（既定 30、`0` で無期限）保持する。
  purger（CP lease で常に 1 台だけ、10 分ごと）が、それより古いイベントと、それより前に終わった
  `workspace_address` の閉じた行を 5000 行ずつのバッチで削除する。開いた行は消さない。`egress_daily` には
  触れない。`id` による重複排除は行が残っている間しか効かないので、ingest は `at` が保持期間より古い
  イベントを保存も集計もしない（ログに出し、応答は 204 のまま）。purge 済みのイベントの再送が
  二重に数えられることはない。ここでの下限とは「purge 済みの基準時刻」で、DB（`cp_counter` の
  `egress-event-floor` 行）に保持する。各 purge が削除の前に引き上げ、`RecordEgressEvent` が同じ
  トランザクションで読むので、どの CP でも、時計や保持期間の設定によらず効き、下がることもない。
  保持期間を延ばしたり `0` にしても、purge 済みのイベントは戻らない。address の行は、イベントの
  削除がエラーなく終わった後にだけ消す。
- **アーカイブ（任意）** — `AF_EGRESS_ARCHIVE_URL`（`s3://bucket/prefix`、`gs://bucket/prefix`、またはマウントしたボリューム用の
  `file:///絶対パス`。空で無効）を設定すると、purger は削除の前にアーカイブする。保存するのは丸 1 日（UTC）
  だけなので、カットオフは「現在 − 保持期間」以前で最も新しい UTC 0 時になる（実質、保持期間は最大 24
  時間長くなる）。下限もその 0 時まで、アーカイブを読む前に引き上げる。オブジェクトは 1 日 1 つ、
  `<prefix>/egress/yyyy=YYYY/mm=MM/dd=DD/events-YYYY-MM-DD.jsonl.gz`。gzip した JSON Lines で、
  `header` 行（スキーマ版・日付）、その日に区間が触れる `address` 行、`(at, id)` 順の `event` 行、
  最後に `manifest` 行（行数、id と時刻の範囲）。件数は行を流し終えるまで分からないので manifest は
  最後に置く（1 日は数百万行。5000 行ずつページングして一時ファイルに書き、メモリには載せない）。
  manifest がない、または件数が合わないオブジェクトは壊れている。オブジェクトは「完全に在る」か
  「無い」かのどちらかで（S3 は 1 回の PutObject を HeadObject の長さで確認、GCS は `ifGenerationMatch=0` の 1 回のアップロードを CRC32C 付きで送り、保存後の長さと CRC32C を突き合わせる、ローカルは一時ファイル →
  fsync → rename）、途中までのオブジェクトは存在しえない。オブジェクトがある日は読み戻して検証（header・件数・gzip チェックサム）し、書き直さない。書き込みと
  削除の間のクラッシュや、途中で打ち切られた削除の後の再実行は、書き込みを飛ばして削除する（書き直す
  と、完全な 1 日を残りの一部で置き換えてしまう）。壊れた既存オブジェクト（0 バイト、途中まで、header
  不一致）はその日で purge を止め、CP が自分で上書きすることはない。運用者が消す。
  **アーカイブに失敗した（または確認できない）日は、その日以降も削除しない。** それより前の日は削除し、
  次の実行（10 分後）で再試行する。address の行は下限では書き込みを止められない（日のオブジェクトを
  書いた後に届く行や、終了時刻が変わる行がある）ので、削除する閉じた行は直前に address 補遺オブジェクト
  （`<prefix>/egress/addresses/yyyy=/mm=/dd=/addresses-<sha256>.jsonl.gz`、kind は `addresses`）として
  保存し、その行のその版だけを削除する（その後に変わった行は次の実行に残す）。日のオブジェクトは、
  その日に触れる address 行をその時点の内容で持つので、読み戻しでは正規化が要る（後述）。既存の日の
  オブジェクトは、DB にまだ残るその日のイベントとも `(at, id)` 順（id はバイト順）でマージ照合し、
  1 件でも欠けるか内容が違えば purge を止める。形式の整った部分的な日で削除が通ることはない。
  削除が途中で打ち切られて一部だけ残る日は通る。必要な権限は prefix への `s3:PutObject` と
  `s3:GetObject`、バケットへの `s3:ListBucket`。後者がないと、存在しないキーへの HeadObject が 404
  でなく 403 になり、最初の日で止まる。GCS はバケットへの `roles/storage.objectCreator` と
  `roles/storage.objectViewer`（作成と取得のみ。一覧・削除・上書きはしない）で、認証は Application Default
  Credentials のみ（GKE では Workload Identity。設定からキーファイルは読まない）。GCS の保存先は既存のキーを
  置き換えない。既にあるキーへの Put は事前条件に失敗し、常にエラーになる（そこにあるオブジェクトの長さと CRC32C が
  同じでも同様。最初の試行が届いていた再試行はそう見え、CRC32C の衝突もそう見える）。次の実行が `Exists` でそのキーを
  見つけ、他の保存先と同じくアーカイバが DB と突き合わせて検証する。ローカルは、Put のたびと既存オブジェクトの読み戻しのたびに、ファイルとそこからファイルシステムのルートまでの全ディレクトリを
  fsync する。fsync の失敗は次の実行がやり直し、読めるだけのファイルを永続化の証拠とはしない。
  URL が不正なら、アーカイブなしで消すのではなく CP が起動時に止まる。
  **読み戻しはオフライン**: 日ごとのオブジェクトと address 補遺をダウンロードし、その `address` 行を `(ref, address, from)`
  ごとに 1 行にまとめ（`until` は 0 以外の最小値、0 は未終了。store は終了時刻を短くする方向にしか動かさず、
  日のオブジェクトに残る古い open の写しは、補遺が記録した終了後もイベントに一致し続けてしまう）、その行へ
  各イベントを source と時刻（`from <= at < until`）で帰属させる。アーカイブしたイベントを
  ingest し直すことはない。ingest は保持期間または下限より古いイベントを引き続き拒否するので、
  アーカイブと `egress_daily` が二重に数えることはない。
- **帰属** — `AF_EGRESS_TOKEN` があるとき、レコーダー（CP lease で常に 1 台だけ）が `AF_EGRESS_ADDRESS_INTERVAL`（既定 60s）ごとに、
  各 Workspace のランタイムへ持っているアドレス（ECS タスクの ENI、ポッドの IP、ユーザー別ネットワーク上の
  コンテナのアドレス）を尋ね、期間として残す。docker と Kubernetes の Stop は、消した後には読めるものが
  残らないので、消す直前にアドレスを渡す。DescribeTasks が MISSING と答えた ECS のタスクは、15 分間は
  開いたままにしてから閉じる。`GET /api/admin/egress/events` は生のイベントをアドレスと時刻で
  その期間と突き合わせ、帰属済み・曖昧・帰属不明・基盤（送信元が `AF_EGRESS_INFRA_CIDRS` の範囲内）の
  いずれかとして返す。
- **admin API** — `/api/admin/egress*`、`super_admin` のみ: 統計・許可リスト（active / proposed /
  retired）・log-only / enforce の切替。
- **member の面** — `GET /api/egress/check` は Workspace がそのホストに届くかを答え、
  `POST /api/egress/propose` は*提案*のエントリを出す。承認は配備管理者の仕事のまま。

コンテナ側の配線は `AF_EGRESS_PROXY_ADDR` があるときだけで、どのターゲットでも全 Workspace に proxy の env を注入する
（各ターゲットが何を受け取り、何を proxy の対象から外すかは [07 §7.8](07-security.ja.md)）。
**既定は off で、何も変わらない**。

## 3.9 自前エンジン

エンジンとは何か、どのターゲットに何があるかは [01 §1.3](01-architecture.ja.md) と
[ref/deploy-targets](../../guide/ref/deploy-targets.ja.md)。配備のエンジン表にあるエンジンは CP が持ち、
**Workspace がそれと直接話すことは無い**（[decisions/0071](../decisions/0071-self-hosted-inference-engines.ja.md)）。
例外はメンバー自身の llama.cpp サーバ（lcpp の接続として設定したもの）で、Agent がその URL に自分で
つなぎ、CP は関わらない。設定されていれば配備のエンジンより優先される（[08](08-integrations.ja.md)）。

- **エンジン表** — ロール（`llm`・`image`・`comfy`）ごとに 1 行で、プロバイダ（`llamacpp`・`comfy`・
  `openai-compat`）とライフサイクルを持つ: この配備自身の ECS サービス、`external`（ここでは誰も起動しない
  URL）、`remote`（別の配備のもの）。AWS では `AF_ENGINES_SSM_PARAM`、インラインなら `AF_ENGINES_JSON`
  から読み、`docker` と `native` では `AF_LLM_URL` と `AF_COMFY_URL` が `external` の行を足す
  （[decisions/0076](../decisions/0076-external-image-engine-on-lan.ja.md)）。SSM の形は 10 秒ごとに読み直すが、
  その場で効くのはオファーの並びとキャパシティプロバイダだけ。
- **モデルカタログ** — モデルは表の項目でなく DB の行（[decisions/0072](../decisions/0072-engine-model-catalog.ja.md)）。
  CP は Hugging Face か Civitai の出所を解決し、S3 へ書く取り込みタスクを起動する。CP 自身は S3 を
  読むだけ。エンジンが読み込むアクティブセットを公開する。
- **ゲートウェイ** — `/engine/{key}/v1/*`（と `GET /engine/{key}/props`）。エンジン表があるときだけ
  登録する。Workspace は発行用トークン（`AF_ENGINE_ISSUE_TOKEN`）を持ち、`POST /internal/engine/token` で
  有効 30 日のトークンに替える。これは membership とエンジンのキー 1 つに縛られ、呼び出し側が
  セッションを指定したときはその 1 セッションにも縛られる。指定しない経路（opencode の共有 Managed
  デーモン・画像生成・起動時の問い合わせ）ではワークスペース全体に効く。モデルが読めるのはこの
  2 つ目のトークンで、opencode は `AF_ENGINE_TOKEN` として受け取る。membership がまだ有効か、
  テナントがそのエンジンを使えるかは、呼び出しのたびに確かめ直す。
- **コールドスタート** — ストリーミングの要求にはすぐ 200 を返してハートビートで保つ。非ストリーミングの
  要求は `AF_ENGINE_PLAIN_HOLD`（45 秒、借りたエンジンは 75 秒）保持してから、`Retry-After` 付きの
  `503 engine_waking` で答え、エンジンはそのまま起き続ける。45 秒はロードバランサの 60 秒のアイドル
  タイムアウトに応答を収めるため。
- **起動と停止** — ロールごとのコントローラが ECS サービスを 0 と 1 の間で動かし（`off`・`on`・
  `ondemand`）、Admin → 推論エンジンでロールごとに設定したアイドル時間で止める（既定値は
  `AF_ENGINE_<KEY>_*_SEC`）。`ecs-ec2` で行がオファーを宣言していれば、CP は GPU インスタンスを自分で
  買う: オファーごとに `CreateFleet(type=instant)` を 1 回、宣言の順に。自分の箱はタグで探し直す
  （[decisions/0077](../decisions/0077-engine-boxes-bought-by-cp.ja.md)）。Spot のオファーは配備管理者が受け
  入れてから使う（[decisions/0075](../decisions/0075-engine-purchase-offers.ja.md)）。インスタンスクラスは
  [decisions/0074](../decisions/0074-engine-instance-classes.ja.md)。
- **借用** — `AF_REMOTE_ENGINE_URL` と `AF_REMOTE_ENGINE_TOKEN`（貸し手が `POST /api/admin/engines/issue-token`
  で発行するトークン）があれば、CP は貸し手のカタログを 2 分ごとに取り込み、セッショントークンを貸し手から
  買う（[decisions/0079](../decisions/0079-remote-engine-from-another-deployment.ja.md)）。
- **API** — 管理者向けは `/api/admin/engines…`、メンバー向けは `GET /api/engines/status` と `/api/events`
  の `engines` ストリーム、Agent と借り手の配備向けは `GET /internal/engine/catalog`。
