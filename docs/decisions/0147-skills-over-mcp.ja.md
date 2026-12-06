# 0147. Skills over MCP を 3 つの向きに分ける：登録済みサーバーのスキルは通す、セッションの `af` は当面ファイルのまま、Control Plane の `/mcp` からはツールと同じ条件でスキルを配る

[English](0147-skills-over-mcp.md) | 日本語

- Status: **提案**（2026-12-01）。文書のみで、何も実装していない。背景の事実は 2026-11-30 と 2026-12-01 に、
  チェックアウト `01825eb16` に対して測った、または読んだもの。
- フォローアップ: #5632
- 関連: [0031](0031-mcp-registry.ja.md)（レジストリと接続テスト）/
  [0032](0032-mcp-2026-07-28.ja.md)（この拡張が前提とするプロトコルの世代）/
  [0119](0119-mcp-client-oauth.ja.md)（向き 1 が通る OAuth リレー）/
  [0006](0006-mcp-unified.ja.md)（Control Plane の `/mcp` と PAT のスコープ）/
  [0135](0135-mcp-tool-naming.ja.md)（スキルの本文が参照するツール名）

## 背景

### 拡張仕様

Skills over MCP（SEP-2640、Final。拡張仕様は Beta）は、MCP サーバーがツールと一緒に Agent Skills を配れるようにする。
ここで効くのは次の点。

- 拡張の ID は `io.modelcontextprotocol/skills`。サーバーは **`server/discover`** の応答の
  `capabilities.extensions` で宣言するので、2026-07-28 世代にしか存在しない。`initialize` 世代のセッションには
  スキルは見えない。宣言したサーバーは `skills/list` と `skills/get` を実装しなければならず（MUST）、基本の
  `resources` ケイパビリティも宣言しなければならない（MUST）。`directoryRead`（既定 false）を立てると
  `resources/directory/read` が加わる。
- `skills/list` はページ分割され、キャッシュ可能（`ttlMs`、`cacheScope`）。各エントリは `SKILL.md` の URI、
  JSON にしたフロントマター、`resources` を持つ。`resources` は全ファイルを 1 回ずつ、`sha256:` のダイジェストと
  サイズ付きで並べたもの、または文字列 `"dynamic"`。ファイルは通常の `resources/read` で読む。URI は
  `skill://<skill-path>/<file-path>` で、`<skill-path>` の最後の区切りはフロントマターの `name` と一致する。
- `skills/get` は、一覧に載せたかどうかにかかわらず、サーバーが配るすべてのスキルに応答しなければならず（MUST）、
  配らないスキルには `-32602` を返す。
- ホストはダイジェストを検証し、先読みせず、承認をダイジェストの集合に結び付け、MCP 由来のスキルの
  `allowed-tools` とフックは利用者が承認しない限り無視し、MCP のスキルにローカルのスキルを隠させず、サーバー A の
  スキルにサーバー B を読ませない。スキルの本文は信頼できないモデル入力として扱う。
- スキルには `list_changed` がない。ホストは一覧を取り直して変化に気づく。

### af が動かすクライアント

| 種類 | MCP からスキルを受け取るか | af に効く条件 |
|---|---|---|
| `claude`（固定 2.1.332） | 受け取る。2.1.331 からの公開ベータ | 対話型のターミナルセッションのみ。`claude -p`、Agent SDK、独自の `ANTHROPIC_BASE_URL`、`apiKeyHelper`、`ANTHROPIC_AUTH_TOKEN`、クラウドプロバイダーは対象外。Pro/Max/Ultra の `/login` と長期トークンでは既定でオン。Team/Enterprise の `/login` では組織がオンにするまでオフ（マネージド設定の `disableDirectMcpSkills: false`）。API キーでは順次展開中。名前は `<server>:<skill>` で、承認と `Skill(mcp__<server>__*)` ルールはサーバー名に結び付く。1 サーバーにつき最大 100 スキル。 |
| `opencode`（固定 2.4.3） | 受け取る。`experimental.mcp_skills: true` が必要 | af の OAuth リレー経由で、ローカルの模擬サーバーを使って測った。フラグがオンならスキルが `/api/skill` に出て `SKILL.md` を取得でき、オフならサーバーには接続するがスキルは出ない。モデルのターンは試していない。 |
| `codex`（固定 0.172.0） | 受け取らない | SEP-2640 対応の要望は 2026-11-30 時点で上流に Open のまま。 |
| `agy`、`copilot`、`kiro`、その他 | 不明 | 調べていない。 |

claude には Managed の driver がない（`agents/claude/route.go`）。claude のセッションはすべて Terminal での起動なので、
`claude -p` の除外はセッションには関係しない。`bedrock` と `bedrock-deployment` のルートは AF のルートゲートウェイを
通るクラウドプロバイダーとして claude に届くので、対象外になる。

### af に今あるもの

- **登録済みサーバー。** レジストリ（ADR 0031）が利用者とテナントのサーバーを各 CLI の設定に書き出す。OAuth の
  サーバーはワークスペースのリレーを通り、リレーはバイトをそのまま通す（ADR 0119）。`server/discover`、
  `skills/list`、`skills/get`、`SKILL.md` と参照ファイルの `resources/read` を通信レベルで試し、リレーを変更なしで通った。
- **接続テスト**（`mcpreg.Probe`）は必ず `tools/list` で終わり、ツール数を報告する。Skills と Resources を宣言して
  Tools を宣言しない模擬サーバーは失敗と報告された。
- **セッションの `af` サーバー**（`mcpx/mcp_stdio.go`）は `server/discover` に `tools` ケイパビリティだけを返す。
  設定のキーは Agent の起動ごとに `af_<8 桁の 16 進>` として新しく作られる（`mcpreg/af_server_name.go`）。リポジトリの
  `.mcp.json` に隠されないためである。ツールの集合は起動フラグ（`--self-report`、`--peer-messaging`、
  `--agent-memory` など）でセッションごとに決まる。
- **フリートスキル**（`internal/fleetskills`）は、起動のたびに `workspace/notes/<topic>.md` を
  `af-<topic>/SKILL.md` として claude、codex、opencode の利用者スキル置き場に書く。置き場は利用者ごとで、その利用者の
  全セッションが共有するので、セッションごとに中身を変えられない。
- **Control Plane の `/mcp`**（`control-plane/internal/mcpsrv`）は `server/discover` に `tools` だけを返し、
  `tools/list` を主体のスコープと現在のロールで絞り（`toolsFor`）、`/mcp/memory` ではメモリだけのハンドラーを配る。
  claude.ai のコネクターや手元の CLI が PAT か OAuth でつなぐ。

## 決定

Skills over MCP は、向きごとに 1 つずつ、3 つの別々の作業にする。共通なのはプロトコルだけで、スキルを書くのが誰か、
誰を信頼するか、どのコードが変わるかはすべて違う。1 → 3 の順に作る。向き 2 はここで形を決め、きっかけが来るまで待つ。

### 1. 登録済みサーバー → セッション：スキルを通し、見えるようにする

af は登録済みサーバーのスキルを解析も、キャッシュも、書き換えもせず、独自のスイッチも足さない。仕様でいうホストは
CLI で、仕様が求める仕組みをすでに持っている。ダイジェストの検証、バージョンに結び付いた承認、ローカルのスキルを
隠させない名前付け、そしてオン・オフの判断。claude はそれらを公開ベータで提供し、個人プランでは既定でオン、Team と
Enterprise では組織のスイッチの後ろに置いている。af に 2 つ目のスイッチを置けば、誰にも責任を負わない 2 つ目のホストに
なり、メンバーにとっては機能がオフになっている場所が 1 つ増える。

- **転送：変更なし。** リレーはバイトをそのまま通し、すべてのメソッドを運ぶことを測った。
- **接続テスト。** `mcpreg.Probe` は `server/discover` から `capabilities.extensions` を読む。
  `io.modelcontextprotocol/skills` があれば `skills/list`（最初のページだけ）を呼び、`ProbeResult` に `skillCount` と
  `skills`（名前）を足す。サーバーが `tools` ケイパビリティを宣言していなければ、失敗にせず `tools/list` を飛ばす。
  ツールかスキルのどちらか、または両方を一覧できればサーバーは OK。`initialize` 世代の応答はスキルなしと報告する。
- **Console。** レジストリの行とテスト結果で、ツール数の横にスキル数を出す。スキルの名前も並べ、テナント配布の
  サーバーが全メンバーのセッションに何を入れるかを管理者が見られるようにする。
- **opencode。** af は何も書かない。opencode がこの機能を `experimental.mcp_skills` の後ろに置いている間は、どの
  opencode 利用者とも同じく af のセッションでもオフ。使いたいメンバーは自分の opencode の設定にそのキーを書く。af は
  そのファイルの `mcp` の表だけを編集し、自分が書いていないキーは消さない。opencode が既定でオンにしたら、次の
  バージョン固定でセッションにも入り、af 側は何も変わらない。opencode を上げるたびに既定を確かめ、ガイドの対応表の
  行を直す。
- **claude。** af は Claude 自身のスイッチを上書きしない。Team/Enterprise のログインでは組織が決める。af は設定を
  案内し、`disableDirectMcpSkills` を注入しない。`--managed-settings` がその設定の効く入手元かどうかは測っておらず、
  `crossSessionInbound` で、そこに置いても効かないキーがあることがすでに分かっている。
- **ガイド。** `guide/ref/` の対応表に種類ごとの「MCP サーバーのスキル」の行を足し、短いタスクページを書く。
  どの種類が受け取るか、claude のログインとルートの条件、スキルがエージェントにコードを実行させうること。

### 2. セッションの `af` サーバー → セッション：スキルがセッションを必要とするまでファイルのまま

af 自身の手順の正本はフリートスキルのままにし、`af` サーバーはまだ拡張を宣言しない。

今 MCP で配っても、同じ本文がより少ないエージェントにしか届かない。codex はファイルは読むが MCP のスキルは読まず、
claude は対象外のルートとログインで失い、opencode は試験的なフラグを要する。両方の経路で配れば claude の前に
2 つの写し（`af-agent-fleet` と `af_1a2b3c4d:agent-fleet`）が並び、仕様がホストに避けるよう求める隠し合いになる。
さらにサーバー名が回るので、MCP 側の写しの名前、「このバージョンを許可」の承認、`Skill(mcp__af_…__*)` ルールは、
次に Agent が起動するまでしかもたない。

きっかけは、中身がセッションに依存するスキル。`watch`、ピアメッセージ、エージェントメモリが出ているときにしか
正しくない手順で、利用者ごとのファイルでは表せないもの。それが来たときの形は次のとおり。

- `mcpStdioDiscoverResult` に `extensions: {"io.modelcontextprotocol/skills": {}}` と `resources: {}` を足し、
  `dispatchMCPStdio` に `skills/list`、`skills/get`、`resources/list`、`resources/read` を足す。
- スキルは Agent のバイナリに入れたファイル（`go:embed`）で、それぞれに必要なツールの一覧を af 側で持つ。必要な
  ツールがすべてこのセッションの `mcpStdioToolList()` にあるときだけ配る。`skills/get` と `resources/read` も同じ
  条件で絞り、満たさなければ `-32602` を返す。
- URI は固定の authority `skill://agent-fleet/<name>/…` を使い、設定のキーが回っても中身の同一性は回らない。
  `cacheScope` は `private`。
- すでにファイルで配っているスキルはここでは配らない。1 つの手順の写しは 1 つ。
- 作る前に、サーバー名が回ると claude の Manual モードで起動ごとに承認を求め直すかを測り、それを受け入れるか、
  `af` のキーに固定の別名が要るかを決める。

### 3. Control Plane の `/mcp` → 外部クライアント：ツールと同じスコープでスキルを絞って配る

ファイルにはできないことを Skills over MCP が足すのはここ。claude.ai や手元の claude を af につないだ人は、ツールと
一緒に手順も受け取り、af は両方を一緒に更新できる。

- **宣言。** `mcpDiscoverResult` に拡張（`directoryRead` なし）と `resources: {}` を足す。`initialize` の応答は
  変えない。
- **メソッド。** `dispatchMCPMethod` に `skills/list`（1 ページ。集合は小さい）、`skills/get`、
  `resources/list`（スキルのファイル）、`resources/read` を足す。集合が主体によって変わるので `cacheScope` は
  `private`、`ttlMs` は `tools/list` に合わせる。
- **ソース。** `control-plane/internal/mcpsrv/skills/<name>/` にスキルのディレクトリを置き、`go:embed` で入れる。
  ダイジェストとサイズは起動時に埋め込んだバイト列から 1 回計算する。各スキルには、使うツールを並べた af 側の
  マニフェストのエントリを持たせる。フロントマターには書かない。`metadata` の `io.modelcontextprotocol/` 配下は
  予約されていて、それ以外のキーはモデルに届くため。
- **絞り込み。** スキルが主体に見えるのは、名前を挙げたツールがすべて `toolsFor(ctx, prin)` にあるときだけ。
  `skills/get` と `resources/read` は呼び出しごとに同じ確認をやり直し、主体に見えないスキルには `-32602` を返す。
  降格した PAT はツールを失うのと同時にスキルも失う。`/mcp/memory` は、ツールがすべてメモリのツールである
  スキルだけを配る。
- **本文の決まり。** 英語、`allowed-tools` なし、フックやスクリプトなし、ツール名は接頭辞なし（接頭辞は
  クライアントが付ける。ADR 0135）、ブランド名・ホスト名・テナント名なし。こうすればリリーススキャンが他の
  ファイルと同じく対象にできる。スキルの本文が挙げるツールがすべてマニフェストのエントリにあり、マニフェストの
  ツールがすべて実在することをテストで確かめる。
- **最初のスキル：読み取り 1 つ、書き込み 1 つ。**
  - `check-sessions`（`read`）：セッションを探し（`list_my_sessions`）、どこまで進んだかを読み
    （`get_session_status`、次に `get_session_output`）、動作中・入力待ち・完了・失敗のどれかを一文で答える。
  - `delegate-task`（`write`）：新しいセッションに作業を任せて追う。リポジトリとモデルを選び（`list_repos`、
    `list_models`）、開始し（`create_session`）、`read` のツールで進み具合を読み、答え（`send_to_session`）、
    終わったら止める（`stop_session_after_turn`）。
  `/mcp` には `watch` がないので、どちらのスキルもそれで待つようには書かない。利用者に聞かれたら確かめ直す、と書く。
  `read` スコープしか持たない主体には `check-sessions` だけが見える。`delegate-task` は `write` のツールを挙げているため。
- **書き込みスキルの決まり。** ツール呼び出しに対するクライアント自身の承認を飛ばすようにも、利用者の依頼なしに動く
  ようにも書かない。`create_session` と `send_to_session` の前に、利用者の依頼を言い直して確かめる。削除や消去の
  ツール（`delete_*`、`purge_cleanup_archive`）と管理者用のツールは、最初のスキルのどれにも入れない。
- **記録。** `skills/get` と `resources/read` を既存の呼び出し記録にスキル名付きで残し、どのスキルが誰に読まれたかを
  管理者が見られるようにする。
- **ガイド。** claude.ai や claude を af につなぐページに、Team と Enterprise のプランではコネクターのスキルに
  組織の Owner が **Skills over MCP** をオンにする必要があると書く。

## 採らなかった案

| 案 | 採らなかった理由 |
|---|---|
| 3 つの向きを 1 つの決定にする | 向きごとに信頼とコードが違う。スイッチ 1 つでは、誰も見ていないテナント配布のスキルを先に出すか、af 自身の読み取り専用スキルを理由なく止めるかのどちらかになる |
| af が登録済みサーバーのスキルを解析してキャッシュする（プロキシのホスト） | CLI のダイジェスト検証と承認を二重に持つことになり、ADR 0119 はリレーを転送専用に保っている。測ったとおり今のリレーで動く |
| すべての opencode セッションで `experimental.mcp_skills` をオンにする | opencode の試験的なフラグで、名前も振る舞いもどのリリースでも変わりうる。opencode はこの機能を既定に向けて進めており、af はその既定に先回りせず従う |
| MCP サーバーのスキルをオン・オフする af のテナント設定 | 判断も仕組みも CLI がすでに持っている（決定 1）。claude には組織のスイッチがすでにあり、opencode のスイッチは opencode 自身のフラグ。af の設定は、機能がオフになりうる 3 つ目の場所を足すだけ |
| フリートスキルを今 `af` サーバーに移す | 届く種類が減り（codex、claude の対象外ルート）、サーバー名が回るので承認が壊れる。決定 2 を参照 |
| フリートスキルをファイルと `af` サーバーの両方で配る | claude の一覧に 1 つの手順の写しが 2 つ並ぶ。仕様がホストに黙って許すことを禁じている隠し合い |
| 承認のために `af` サーバーに固定の名前を付ける | 回転が防いでいる `.mcp.json` による隠しを再び開く。先に測る（決定 2） |
| スキルを Control Plane のデータベースに置き、管理者が編集できるようにする | 管理者が、つないでいる全クライアントにモデルへの指示を送れるようになる。リポジトリのファイルなら、スキルの本文はコードと同じくレビューとスキャンを通る。テナントが書くスキルは別の決定にする |
| `/mcp` のスキルをスコープだけで絞る | スコープの順位では、隠したエージェントの種類や降格したロールがどのツールを外すかが分からない。ツール一覧で絞れば、それにすでに答えている唯一の絞り込みを使い回せる |
| `/mcp` で `directoryRead` を立てる | スキルはリソースの完全な集合付きで一覧に出る。ディレクトリ読み取りは、何も得ずにメソッドとテストの面を増やす |

## 結果

- 向き 1 は小さく、他から独立している。プローブ、Console の 2 項目、ガイド。これがなくてもメンバーは claude で
  スキルを配るサーバーを今日から使える。これがあれば登録したものが見える。opencode のメンバーは、opencode が既定で
  オンにしたときに、またはそれより前に自分でフラグを立てて使える。
- 向き 3 は Control Plane に 4 つのメソッドと埋め込みのスキル集合を足す。各スキルはツールについての約束で、
  テストがそれを守るので、ツールの改名はスキルではなくビルドを壊す。
- 向き 2 は今は何もかからず、必要になったときの形が書いてある。
- claude のセッションが登録済みサーバーのスキルを実際に読み込んだかは af からは見えない。決めるのは CLI で、
  af はサーバーが何を差し出しているかを見せるだけ。

## 追記 2026-12-01（#5625）：種類ごとの対応を測った

[log/139](../log/139-skills-over-mcp-agent-support.md) で測った。背景の表を次のとおり正す。

- **claude**：ワークスペースのイメージは `DISABLE_TELEMETRY=1` と `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1`
  を設定しており、どちらか 1 つで MCP スキルに要るフィーチャーフラグの取得が止まる。Remote Control の
  オン・オフにかかわらず、af が起動する claude のセッションは MCP スキルを受け取らない。両方を外すと
  2.1.333 はスキルを一覧に出し、読み込み、使った。結果の「メンバーは claude でスキルを配るサーバーを今日から
  使える」は、af が環境を変えるまで成り立たない。
  **オーナーの判断：** af は自分が起動する claude のセッションで、既定で両方を外す。従来の強化（制限された
  ネットワーク、プライバシーの方針）が要るデプロイは、オプトアウトで両方を設定したままにする。そのときは
  Remote Control も使えない。`DISABLE_ERROR_REPORTING` は設定したまま。セッション間のメッセージは、これらの
  変数ではなく起動時の設定で閉じたままにする。実装は #5632。
- **opencode 2.4.3**：`experimental.mcp_skills` で動く。スキルごとにダイジェストに結び付いた許可を求め、
  `ttlMs` と `cacheScope` のない `resources/read` の結果を拒む。決定 3（作るなら決定 2 も）は `resources/read`
  に両方を付ける。
- **codex 0.172.0、cursor、kiro 3.3.0、muse 1.4.25**：`initialize` 世代のみで、スキルは受け取らない。codex と
  cursor は `tools/list` に `-32601` を返すサーバーを使えなくするので、決定 1 の接続テストは、スキルだけの
  サーバーが見えない種類も示す。
- copilot と agy は測っていない。
