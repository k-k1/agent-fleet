---
audience: "新しい CLI コーディングエージェントを統合する人"
source_of_truth: "既存の `internal/agents/<kind>` パッケージ（一番近いものを写す）"
---

# 20. エージェント種別を足す

[English](20-add-an-agent.md) | 日本語

**どの面を埋めるかは、その種別がどの driver を持つかで決まります**。その範囲では面は毎回同じで、
**踏む罠も毎回同じ**です。この章はその両方の一覧です。

コードを書く前に、形は [04 §4.3](04-agent.ja.md)、既存種別が実際に何に対応しているかは
[ref/agents.md](../../guide/ref/agents.ja.md) を読んでください。
事前検証の計画と実装の分け方は [§20.9](#209-候補版の検証から公開まで) を参照してください。

## 20.1 先に 3 つ決める

**1. どの driver を持つか。** **ターミナル（CLI）** 経路は CLI 自身の画面を tmux の pane で動かします。
その種別の `BuildLaunch` が pane のプログラムを返します。**マネージド** 経路は pane を持たず、
`Driver`（`internal/agents/driver.go`）が構造化 API でターンを回します。形は 3 つあり、
どれも今あります。どの種別がどれかは [ref/agents](../../guide/ref/agents.ja.md) です。

- **ターミナルのみ** — `Driver` を持たない。
- **両方** — 下の面をそれぞれの経路について埋めるので手間が増える。
- **マネージドのみ** — `Caps().ManagedOnly` を立てる。`BuildLaunch` は常に
  `ErrNoTerminalRoute` を返し、`POST /sessions/{name}/driver` は `tui` への切替を断り、
  作成時に driver 未指定なら `managed` になる。pane に載せるプログラムがそもそも無い種別
  （Agent の中で動くものなど）に向く形です。

マネージド経路では**プロセスモデル**（`Capabilities.ProcessModel`）も選びます。ワークスペースで
共有する daemon、セッションごとの子プロセス、Agent 自身の中のコード、のどれかです。それぞれを
使う種別と話すプロトコルは [04 §4.3](04-agent.ja.md) の表です。

**2. 会話 ID をどう持つか。** ここが後から**静かに壊れる**決定なので、意識して選ぶこと。
**捕捉型を選ぶ**（CLI が採番し、イベントごとに再記録する）。押し付けるなら**回収経路を同じ変更で
用意する**。その経路の規則と、どの種別がどちらかは [04 §4.2](04-agent.ja.md)（「会話 id: 捕捉型と押し付け型」）
です。

**3. 何をもって動いたと言うか。** CLI の status 出力でもバナーでもありません。
**実プロンプトに実応答が返ること**。これは何度も間違えたので規則にしてあります
（[08 §8.5](08-integrations.ja.md)）。

## 20.2 埋める面

自分の種別が持つ driver の行を埋めます。パスは、別のツリーを名指ししていない限り
`workspace/agent/` の下です。

| 面 | 置き場 | 注意 |
|---|---|---|
| kind 定数と登録 | `internal/session/session.go` の `Kind*` と kind 表（`kindTable`: 順序と製品名）、`internal/agentreg/agentreg.go` の `constructors` にある Agent のコンストラクタ（レジストリのキーはその `Kind()`）、マネージドなら `internal/sessionx/session_turn.go` の `managedDrivers` | **レジストリに無い kind は黙って claude になる**。`NormalizeKind` と `AgentOf` がそこへ落とす |
| capability | 自パッケージの `Caps()`、自 `Driver` の `Capabilities()` | **利用者に見える capability は、通しで駆動するまで立てない**。`Capabilities()` は driver の実装を宣言する（§20.4）。`Caps()` は `GET /agents/kinds` がそのまま配る値でもある（§20.7）。`Tri` のフィールドを未設定のままにすると `unverified` と読まれ、`no` にはならない |
| ターミナル起動 | 自パッケージの `BuildLaunch`（`agents.LaunchPlan` を返す）| 環境変数は `LaunchPlan.Env` に入れ、**コマンドに前置しない**（§20.3）。マネージド専用の種別は `ErrNoTerminalRoute` を返す |
| マネージドの実行系 | 自 `Driver`。`Resume` が `ThreadHandle` を返す | 形はプロセスモデルに従う（[04 §4.3](04-agent.ja.md)）|
| 呼び出し側がどちらの driver を選ぶか | 手で足すものは無い。Agent は driver 未指定を `tui` にするので、**両対応でマネージドで始めたい種別は `Caps().ManagedDefault` を立てる**。コンテナ内の `create_session` はレジストリから、CP の `create_session` と `agentkinds.InjectDriver` は kind カタログのスナップショット（`agentkinds.ManagedDefaultKinds`）から、Console は `GET /api/agents/kinds` から導出する（`console/src/agents/registry.ts` の `managedDriver` / `terminalDriver` はそのゲッターで、読み込み前は `console/src/agents/kindCatalog.ts` の `FALLBACK_KIND_FACTS` が答える） | マネージド専用は Agent が既定を決め、Console は `managedOnly` から `terminalDriver: false` を導出する |
| live 状態 | フック / プラグイン / CLI のストアのポーリング / runtime イベント。状態ストアを超える kind 自身の判定は `capabilities.go` の `agents.LiveStater` | 状態ストアへ正規化する。working / idle / question と、`plan`・`permission`（[04 §4.4](04-agent.ja.md)）。**Stop フックの無い kind は `PolledTurnEnd` を立てる**。立てないと完了報告が届かない |
| transcript | `Agent.Transcript` の裏のリーダー | **CLI が読めて安定した native store を持つなら、それを読む。会話を自前ストアへ複製しない**。パーサは統合しない。そういうストアが無い種別は自分で持つ。[04 §4.3](04-agent.ja.md) の 2 つの例外がそれ |
| サインイン | Agent の `/connections/<kind>/…` ハンドラ、**および** CP で 1 本ずつ名指しで中継するルート（`control-plane/relays_connections.go` の行。ログインフローは `routes.go` の `restLogin`）| CP へのコールバックが要る種別は無い（[08 §8.6](08-integrations.ja.md)）。サインインする相手が無い種別にはフローも無い |
| 資格の置き場と fs denylist | 自パッケージと `fsDeny`（`fs.go`）| CLI が資格情報や状態を書く場所は**ファイルブラウザから隠す** |
| MCP | `internal/mcpreg`: CLI が設定ファイルを読むなら `writerTable` への 1 行（`MaterializedKinds()` はここから導出）、別経路（ワイヤ上・プロセス内）で渡るなら `ServedKinds`。`Caps().MCPClient`。`knownKinds` は `ServedKinds` から、CP の `mcpKnownKinds` は kind カタログのスナップショット（§20.7）から導出される | CLI ごとに設定の形もプレースホルダ方言も違う。設定ファイル型で CLI を CI で動かせる種別は `mcp-config-contract.yml` にも足す |
| エージェントへの指示 | `agent_instructions.go`: `instrSupportedKinds` と種別ごとの適用、または Agent の `agents.InstructionsUnsupported`（理由コードを返す 1 行のメソッド。`cursor/instructions.go`） | Console の配布先一覧は `instrSupportedKinds` とレジストリの `InstructionsUnsupported` の答えから作られる。ユーザー単位の置き場が無い CLI は、**黙って捨てず理由付きで載せる**。システムプロンプトを自分で組む種別は、各層をそこで読む。lcpp は `harness.SystemPrompt` でターンごとにそうしている。こうした種別も `instrSupportedKinds` に載せ、配信方式 `prompt`・パス無し・`Applied` は true とする（行のスイッチがハーネスの読む値そのものになる）。プレビューの case も足す |
| Console の descriptor | `console/src/agents/kindTable.ts` の行（順序・カタログの事実・色）と、`console/src/agents/registry.ts` の descriptor 1 個 | 操作要素は descriptor の `caps` で決まる。driver に関する事実（`managedDriver`、`terminalDriver`）はカタログから読み、読み込み前は kind 表から導いた `FALLBACK_KIND_FACTS` が答える。ただし kind 名で分岐する画面がまだあるので grep する（下記）|
| 版ピン | `workspace/Dockerfile` の ARG、そこで書き出す `versions.json`、CLI マニフェスト `workspace/agent/internal/climanifest/cli-manifest.psv` の 1 行 | [10 §10.2.1](10-development.ja.md)。ベンダーの CLI を動かさない種別にはピンが無い |
| contract ワークフロー | `.github/workflows/` の下に専用ファイル（ワークスペースイメージが CLI やホストをピンする種別）| **エージェント毎に 1 ファイル**。リリース監視に登録する。action が入れる CLI なら `cli-contract.yml`（再利用ワークフロー: インストール、`tested` と赤 contract の記録、caps probe の報告）を呼ぶ薄い caller にする。いちばん近い caller を写し、トリガ・クレデンシャルの確認・テストのスクリプトだけ変える。lcpp はイメージで何もピンせず、代わりに手動の検査を持つ（§20.5）|

この表は kind 名が現れる場所の完全な一覧ではありません。手で持っている一覧がまだあります。
たとえば `internal/sessionx/session_io.go` の bracketed paste を使う種別。使用量の精度・移動先・ワンショットの
答えは、種別自身の宣言（`agents.UsageMeasurer`、`agents.MoveTarget`、`chatBackends` の `runOneShot`。§20.7）です。
`workspace/agent`・`control-plane`・`console/src` を、自分と同じ driver を持つ既存種別の名前で grep し、
当たりを 1 つずつ判断してください。

## 20.3 実際に踏んだ罠

どれも実際にデバッグ時間を払ったものです。最初の 3 つは [04 §4.3](04-agent.ja.md) の起動の契約で、
根拠はそちらにあります。

- ⚠️ **環境変数は `tmux new-session -e` でプロセスに届く**。`LaunchPlan.Env` に入れれば
  `startSessionTmux` が渡します。**秘密をコマンドに前置しない**——前置は `/proc/*/cmdline` と
  tmux の `pane_start_command` に残り、ワークスペース内の何からでも読めます。
- ⚠️ **子プロセスを必ず reap する。**agent は PID 1 ではありません。wait の無い `Start()` は
  PID を**永久に**リークし、漏れるのは決まって失敗経路——「起動タイムアウトで kill して return」。
  2 つの runtime が実際にこれを出荷しました。
- ⚠️ **入れ子スキーマのフックはフラットに書くと、パースは通って二度と鳴らない。**
  エラーもログも出ず、resume が黙って新規会話になります。
- ⚠️ **tmux の target は前方一致**。セッションの target には `session.ExactTarget`（`=<name>`）を使う。
  いつか違うセッションを kill します。`capture-pane` はこの形を受け付けず、pane の target が要ります
  （`internal/tmuxx`）。
- ⚠️ **ピッカーの表示名はモデル id ではない**。ピッカーや MCP の `create_session` など他の呼び出し側が、
  起動経路の受け付けない表示名や略称を送り得るなら、その種別を `HandleCreateSession` の解決
  （`resolveLiveModel`）に足す。これが **clone / worktree の副作用より前に拒否**します。
  起動後に落ちる無効モデルはゴミを残します。拒否できるのはカタログが読めるときだけで、読めないときは
  指定値のまま起動を続けます。どの種別が解決されるかと規則の残りは [04 §4.2](04-agent.ja.md)
  （「その他のセッション操作」）です。
- ⚠️ **無料プランは別の製品**。copilot の Free プランは Auto しか使えず、Auto は `--effort` を拒否します
  （`internal/agents/copilot/program.go`）。cursor の Free プランは名前指定のモデルで起動できません
  （`internal/agents/cursor/models.go`）。無条件に付けたフラグは、**最も切り分けが難しい利用者の
  ところで**起動に失敗します。
- ⚠️ **trust / onboarding のプロンプトは認証ではない**。サインイン済みでもウィザードが出ることが
  あり、未認証と見分けがつきません（[08 §8.5](08-integrations.ja.md)）。
- ⚠️ **モーダルの回答はキー列で。ラベルを打鍵しない。**そして**配送層まで通して検証する**——
  プローブで正しいキー列が Agent に届いていないことがあります（[92](92-driving-a-tui.ja.md)）。

## 20.4 駆動していない capability を立てない

`Caps()` も Console の descriptor の `caps` もドキュメントではありません。Console はこれで操作要素を
出し分け、サーバーはこれで断ります。たとえば `PermissionChoice` の無い種別の作成には
`permission_choice_unsupported` が返ります。このリポジトリが学んだ規則は
**「利用者に見える capability は、実物の実行系で通しで駆動したものだけを立てる」**。実物とは
ベンダーの CLI やホスト、プロセス内で動く種別なら実エンジンです。具体例: 権限確認のスキップを
選べるようにするには、**承認待ちが Console から実際に答えられる**ことが要ります。フラグを外すだけ
ならどの kind でもできますが、**利用者に見えず答えられないダイアログ**で止まったセッションは、
その人から見れば**黙って固まったのと同じ**です。

`Driver` の `Capabilities()` は別の主張で、driver が何を実装しているかの宣言です。テスト以外で
読むのは `GET /sessions/{name}/settings` の 1 か所だけで、`DynamicModel`・`DynamicEffort`・
`DynamicMode` を渡します（`internal/sessionx/session_turn.go`）。違いは muse に出ています。
承認の経路は作られてテスト済みなので driver は `Permissions` を立てますが、ワークスペースの muse
セッションは承認を一度も出さないと実測されたので、`Caps()` の `PermissionChoice` は false です
（`muse/driver.go`・`muse/muse.go`）。Console に届くフィールドは利用者向けの水準で扱います。

逆向きも同じです。**能力が本当に無いなら、操作要素をそもそも出さない。**
押しても何も起きないボタンは、ボタンが無いより悪い。

[ref/agents.md](../../guide/ref/agents.ja.md) をコードと突き合わせる検査は 2 つあり、それぞれ
名指しした行だけを見ます。

- `scripts/docs-check.py`（その `ref` 検査。`docs.yml` がすべての PR で走らせる）は、すべての
  `Kind*` 定数に列があることと、`CAPS_ROWS` の行が `Caps()` と完全一致することを求めます。
  `Caps` のフィールドは `CAPS_ROWS` に載るか、`CAPS_UNMAPPED` で除外理由を持つかのどちらかです。
- `console/src/agents/guideTable.test.ts` は `ROW_TO_CAP` の行を descriptor の `caps` と突き合わせ、
  見ない行は `UNMAPPED_ROWS` に理由付きで挙げます。

どちらも `Driver` の `Capabilities()` は読まず、対応付けの無い行も見ません。そこのセルは
自分で正しくしてください。

## 20.5 検証と、ワークフローをエージェント毎に分ける理由

ローカルのテストでは足りません。CI はピン版をビルドし、self-update するワークスペースは最新版を
走らせ、headless のスモークは TUI を描かないからです。その理由と、だからワークフローを
エージェント毎に 1 ファイルにするのが規則であることは [10 §10.4](10-development.ja.md)
（「上流 CLI の破壊検知」）にあります。

なので、ワークスペースイメージが CLI やホストをピンする種別には**専用の contract ワークフロー**が
要ります。何を検査できるかは種別次第です。多くはテスト用の資格情報で実 CLI を駆動します。
`muse-contract.yml` は資格情報を要さず、ホストのプロトコルスキーマと版表示の形を検査するだけで、
ターンは回しません。

lcpp は例外です。ベンダーの CLI を動かさず、話し相手の llama.cpp サーバーはワークスペースイメージ
ではなくエンジン（配備のもの、または利用者自身のサーバー。[08 §8.6](08-integrations.ja.md)）と
一緒に来るので、どのワークフローもリリース監視も対象にしていません。そのサーバーの API との契約は、
実エンジンに対して手で走らせるオプトインの live テスト（`internal/harness/live_contract_test.go`、
ビルドタグ `contract_manual`）です。

2 時間ごとのリリース監視 `cli-release-watch.yml` に登録し、公開版が変わったら dispatch されるようにします。
`cli-drift.yml` はピンの遅れを報告するだけで、何も dispatch しません。種別は **CLI マニフェスト
（`workspace/agent/internal/climanifest/cli-manifest.psv`、列の意味は先頭のコメント）の 1 行**です。
Dockerfile の ARG、latest の読み先、contract ワークフロー、`setup-agent-cli` の入れ方、watcher が
dispatch するか、必要な secret がそこに入り、ドリフト検知・版上げ・リリース監視・更新 issue・
contract レポート・action はすべてその行を読むので、足すべき一覧はありません。マニフェストに入らない
ものは `deploy/local/cli-drift-check.sh --tables`（CI が実行し、`cli-manifest-stub-test.sh` が各種の
ドリフトを仕込んで確かめる）が検査します: Dockerfile の ARG と `versions.json` のキー、`tools.tsv` の行、
`env_tool_versions.go` の `toolSpecs` の行、`cli-release-watch.yml` の secret 束縛と `cli-drift.yml` の
`CRED_<KIND>`、npm 以外なら drift check の読み取り・action の分岐・`resolve_<kind>`。足りないものは
1 つずつ名指しされます。その 1 行のほかに contract に要るのは次です。

- contract 自身に、成功時に `deploy/local/cli-release-state.sh set tested <kind> <version>` を
  走らせるステップを置く。**これが無いと、監視はそのリリースを実行のたびに新しいと見て、2 時間ごとに dispatch します。** 無人で dispatch される contract は、失敗も `cli-contract-report.sh failure <kind> <version>` で報告してください（ほかの contract を参照）。赤い版の再 dispatch を止めるのがこれです。
  記録する版は、監視がその種別の最新として読む版と同じ形にします。muse の版はビルド ID を含む
  （`1.4.0-R4302.1`）ので、`1.4.0` に削るとエッジが閉じません。

その contract が通ったあとピンを自動で上げさせる
（[10 §10.2.2](10-development.ja.md#1022-エージェント-cli-の版上げの自動化cli-pin-bumpyml)）には、
npm の CLI ならマニフェストの 1 行で足ります。それ以外の入手元は、チェックサムを取得・照合する
`resolve_<kind>` を `deploy/local/cli-pin-bump.sh` に足します。`cli-pin-bump.yml` の `workflow_run` の
一覧には contract の `name:` を足します。

人が動くときの更新 issue（10 §10.2.2）、contract レポートの `prune` と `RED_KINDS`、`cli-drift.yml` の
streak のループも、マニフェストの行から決まります（contract のファイル名、`input` 列の `latest` 入力、
`secrets` 列、`dispatch` 列の `auto` / `manual`）。

無人で dispatch するのは、資格情報を無人で供給できる場合だけです。**対話的な refresh で回転する
資格情報のものは手で dispatch**します。資格情報が未設定のうちに来たリリースも同じ扱いです。
`deploy/local/cli-update-issues.sh` の `dispatch` か `credential` の状態に種別を足し、更新 issue が
人に実行を頼むようにします（[10 §10.2.2](10-development.ja.md#1022-エージェント-cli-の版上げの自動化cli-pin-bumpyml)）。
リリースに気づいただけで「tested」は進みません——「新しい版に気づいた」と「テストが通った」を
混同すると、そのまま回帰が出荷されます。

## 20.6 完了の条件

動いたら完了、ではありません。次が済んで完了です。

1. `Caps()` が実物の実行系で**実際に駆動した内容**と、`Driver` の `Capabilities()` が driver の
   実装と一致している（§20.4）。
2. [ref/agents.md](../../guide/ref/agents.ja.md) の列が埋まり、§20.4 の 2 つの検査が通っている。
3. `guide/user/agents/` にその種別の接続のページ（[Claude を接続する](../../guide/user/agents/claude.ja.md) と同じ形）があり、
   **Console の言葉で**（`console/src/lib/i18n/locales/`）接続の仕方が書いてある。[エージェントを選ぶ](../../guide/user/agents/choose.ja.md) の表にも並んでいる。
4. ワークスペースイメージがその CLI やホストをピンするなら、contract ワークフローが在り、
   リリース監視に登録され、実リリースに対して通っている。そうでなければ、実際に依存している相手に
   対する検査が通っている。ワークフローで走らせられないなら手で走らせる（§20.5）。
5. 蒸し返され得る論点（なぜこの driver か、なぜこの id 戦略か）を決着させたなら、
   [decisions/](../decisions/) に記録が在る。

## 20.7 チェックリスト

触る箇所を 1 行ずつ並べたもので、レビューでそのまま消し込めます。kind の一覧がカタログへ移るにつれて
短くなります（[#1077](https://github.com/k-k1/agent-fleet/issues/1077)）。各行の詳細は §20.2 にあります。

**kind カタログ。** Agent は `GET /agents/kinds`（`workspace/agent/agent_kinds.go`）を配ります。
レジストリのキーごとに 1 件で、`Caps()`、実効の既定 driver、MCP サーバと指示を受け取るかを
持ちます。capability の答えは `yes` / `no` / `unverified` の三値で、利用側は `unverified` を
「未対応」ではなく「不明」として扱います。CP は、問い合わせる Workspace が無いままテナント定義を
検証するので、そのスナップショット `control-plane/internal/agentkinds/catalog.json` を埋め込みます。
手で編集せず、次で作り直します。

```
cd workspace/agent && go test -run TestKindCatalogSnapshot -update-kind-catalog .
```

ルートのカタログにも専用のスナップショット `control-plane/internal/agentroutes/catalog.json`
（ADR 0128）があります。ルート id とそれぞれの資格情報の分類・送り先（ADR 0138 D1c）、レジストリのキーごとに、
その Agent の `RouteAdapter` が宣言するルート（アダプタが無い種別は無し）と **固定ルート**
（`agents.FixedRouter`。経路を選ばないときに種別自身の規則が行き着くルートで、CLI に閉じたログインなど）を持ちます。
モデルを動かす種別はどれも最低 1 つのルートを宣言します（`TestEveryCredentialPathHasARoute`）。新しい種別は
`FixedRoutes()` を実装し、そのログインがカタログに無ければ `internal/routes` にルート id を分類・送り先付きで足します。
あわせて `agents.CredentialResolver` も実装します（`TestEveryKindWithFixedRoutesResolves`）。`ResolveLaunch` は
セッションがどの固定ルートで動くかを答え、資格情報を `internal/credbind` で束ねます
（鍵付きダイジェストで、秘密も素のハッシュも入れません）。作成時にこれがセッションの `launchRoute` として記録されます（ADR 0138 D11）。
`UsableRoutes` はライブの種別カタログが報告する値です。
新しい種別はスナップショットにも 1 行増えるので、同じ要領で作り直します。

```
cd workspace/agent && go test -run TestRouteCatalogSnapshot -update-route-catalog .
```

**新しい種別の配備は Agent が先。** スナップショットの作り直し忘れは `TestKindCatalogSnapshot` が
CI で止めますが、Control Plane が Workspace イメージより古い配備の途中までは見えません。CP は
スナップショットに無い種別の作成を `bad_kind` で断る（`agentkinds.CheckCreateKind`）ので、
スナップショットが古い CP は、新しい Agent なら受け付ける種別でも、更新されるまで断ります。
Agent のイメージを先に、または同時に配備し、その間は断られることを見込んでください。

**必須 — どの種別でも:**

- [ ] `internal/session/session.go` に `Kind*` 定数と `kindTable` の行（登録順、製品名。無ければ `""`）、
      `internal/agentreg` の `constructors` に Agent のコンストラクタ。レジストリのキーは Agent の
      `Kind()` で（`TestRegisteredKindsSpellTheirOwnKind`）、表にあってコンストラクタが無い（またはその逆）と
      `TestConstructorsAndKindTableAgree` と `TestRegistryMatchesTheKindsList` が落ちる。
      `internal/kinds` は表を読むだけで編集は要らない。出荷済みの順序と製品名は
      `TestKindTableMatchesShippedList` と `TestLabels` が固定する
- [ ] `Caps()` の全フィールドを決める。`MCPClient` も含む（`unverified` だと
      `TestMCPClientKindsMatchRegistry` が落ちる）。マネージドで始めたい種別は `ManagedDefault` も
      （CP とコンテナ内の呼び出し側が追従する。集合は `TestManagedDefaultKindFollowsTheRegistry` が固定）
- [ ] カタログのスナップショットを作り直す（`TestKindCatalogSnapshot`）。カタログの形が変わったら
      `testdata/wire.golden` も。続けて、ツールの説明に種別を列挙する両側の MCP ツールの golden も
      （Agent 側はスナップショットから列挙する）。`workspace/agent` で
      `go test ./internal/mcpx -run 'TestToolListGolden|TestToolCallGolden' -update-tool-golden`、
      `control-plane` で同じものを `./internal/mcpsrv` に（パッケージをフラグより前に書く。逆だと
      `go test` はモジュールのルートをビルドしてフラグを拒む）。ここでは Agent のテストを `-count=1` で
      走らせる。CP の `catalog.json` を読むが、テストのキャッシュはその変化を見ないので、キャッシュされた
      `mcpx` は golden が古いまま通る
- [ ] [ref/agents.md](../../guide/ref/agents.ja.md) と `ref/agents.ja.md` の列。`scripts/docs-check.py` が
      `CAPS_ROWS` の行（MCP を含む）を `Caps()` と、日本語の表の印を英語の表と突き合わせる
- [ ] 指示: `agents.Instructions` と `instrSupportedKinds`、または `agents.InstructionsUnsupported`、
      CLI を動かさない種別なら `noInstructionTargets`（`TestInstructionsClassifyEveryRegisteredKind`。
      `agent_instructions_kinds_test.go` の `legacyInstr` に行を足すのは新しい形を固定するときだけ）
- [ ] MCP: `writerTable`（`internal/mcpreg/materialize.go`。`MaterializedKinds()` はここから作る）か `ServedKinds` を `Caps().MCPClient` に合わせる
      （`TestMCPWriterMatchesMCPClientForEveryRegisteredKind`）。
      CP はスナップショット経由で追従する
- [ ] モデル一覧: `internal/agents/<kind>/capabilities.go` の `ListModels`（`agents.ModelLister`）。
      `GET /agents/{kind}/models` がこれを返す（`TestEveryAgentKindListsModels`）
- [ ] Console のフォールバック（`GET /api/agents/kinds` が答えるまで使う）:
      `console/src/agents/kindTable.ts` の自分の行の `managedOnly` / `managedDefault` / `mcpClient`
      （`FALLBACK_KIND_FACTS`・`SESSION_KINDS`・`MCP_KINDS` はここから導く）。
      `kindCatalog.test.ts` がその行をカタログのスナップショットと突き合わせる
- [ ] 種別ごとに実測した一覧。どれも、漏れた種別を名指しするテストが守る:
      使用量の精度（Agent の `agents.UsageMeasurer`。exact / partial / none を全種別が宣言する。
      `TestEveryKindDeclaresItsUsageAccuracy`）、
      移動先（Agent の `agents.MoveTarget`。測定済みか未測定かを、自パッケージの `move_target.go` で宣言する。
      移動先になれない種別は `session_move_kinds_test.go` の `moveRefusals` に載せる。どちらでもない種別はテストが落ちる）、チャットプロバイダか Agent の `agents.NoHeadlessChat`
      （`TestEveryRegisteredKindHasAChatProviderOrIsExcluded`。プロバイダがあれば `chatBackends` の項目に `runOneShot` メソッドを持たせるのがワンショットの宣言のすべて（`oneShotKinds()` はそこから作る）で、`providerResumeHandles` は自分のテストに従う）。
      `providerResumeKinds` は `providerResumeHandles` から作る（この表は各 kind のメッセージカーソル欄も持つ。
      `TestEveryMessageCursorFieldIsListed`）。`TestShippedMoveClassificationHolds` は
      出荷済みの分類をリテラルで固定する。新しい種別はここに行を足さなくてよい
      旧リストとの突き合わせ（`TestInstrUnsupportedMatchesOldList`、`TestMoveTargetDeclarationsMatchOldLists`）は
      固定した時点で存在した種別だけを比べる。新しい種別は宣言の整合で守られるので、どちらも編集不要
- [ ] `wantRuntime`（`internal/sessionx/managed_runtime_test.go`）にどの種別も 1 行。マネージドの
      ランタイムを持たない種別は `nil`（`TestManagedRuntimeDispatchPinned`）
- [ ] スキル: どのエージェント種別も `capabilities.go` に `agents.SkillsLayouter`。固有の仕組みが
      確認できていなければ `SkillsForeignOnly`（`TestSkillsLayoutCoversEveryAgentKind`）

**種別固有 — その機能を持つときだけ:**

- [ ] ターミナル: `BuildLaunch` と貼り付けの判断。リテラルのキーに続く Enter を入力欄が食うなら
      `agents.PromptPaste`、そうでなければ `prompt_paste_test.go` の `literalKinds` に入れる（実測する。
      どちらにも無い種別は `TestPromptPasteClassifiesEveryRegisteredKind` が落とす）。加えて
      `capabilities.go` に `agents.PaneModeReader` と `agents.ModalProbe`
      （`TestPaneModeReaderCoversEveryTerminalKind`、`TestPromptBlockerCoversEveryTerminalKind`）
- [ ] マネージド: `Driver`、`managedDrivers`、Agent に `agents.ManagedRuntime`
      （無いと `TestManagedRuntimeFollowsCaps` が落ちる。`wantRuntime` の行はそのパッケージの関数を
      名指しする）、および `capabilities.go` に `agents.ManagedLifecycler`。Agent は起動時にその種別を
      再接続し、停止時に中断・終了させる。順序は `internal/kinds` の順（`lifecycle_caps_test.go` の
      `handWiredLifecycle` に行を足す）
- [ ] サインインのハンドラと CP の中継。資格情報は `fsDeny` で隠す
- [ ] `GET /connections` の項目: `capabilities.go` に `ConnectionStatus`（`agents.ConnectionStatuser`）、
      `TestHandleConnectionsGetKeySet` のキー一覧にその種別
- [ ] CLI を固定する種別: バージョン固定、契約ワークフロー、リリース監視への登録（§20.5）

**表示だけ — Console:**

- [ ] `console/src/agents/kindTable.ts` の行（位置が表示順。`SessionKind` はリテラルのユニオンのまま）と
      `console/src/agents/registry.ts` の記述子（`caps`。`Record<SessionKind, …>` なので無いとコンパイルが通らない）。記述子が無い種別も汎用アイコンで表示はされるが、Console からは起動できない
- [ ] 色・アイコン・文言。i18n の文字列を両言語で。色は行の `hue.dark` / `hue.light`。ビルドが
      `console/src/styles/tokens.css` の `--kind-<slug>` と `.kind-<slug>` の対応表に展開する（`kindCssMap.test.ts`）ので、
      そのファイルは編集しない
- [ ] `available()`: 接続の要らない種別は `availability.test.ts` の `NEEDS_SIGN_IN` を変え、
      `caps.launchableFromRepo` を持つ種別は `derivedKindLists.test.ts` の `launchable` を変える
      （どちらも今ある kind を固定するだけなので、新しい kind が行を足す必要は無い）
- [ ] 記述子の一覧向けの事実: `caps.liveModels` / `caps.concreteModel`（モデル選択）、
      `caps.skillsCatalog`（設定 > スキル）、`caps.memberDefault`（CP の `memberDefaultAgents` と
      一致させる。`derivedKindLists.test.ts`）、`caps.headlessChat` なら `assistantRank`
      （アシスタントの既定の優先順位）

## 20.8 新しい種別が触るファイルを測る

ADR 0124 の「新しい種別が触るファイル数」は、既存の種別の名前を grep するのではなく、種別を 1 つ
足して測ります（[0124](../decisions/0124-second-refactor.ja.md)、2026-10-29 の追記）。
`scripts/stub-kind-count.sh` は、スタブの種別 `zz`（`scripts/stub-kind/zz.patch`。登録されて
`bash -l` を起動するだけのターミナル専用の種別で、MCP・指示の宛先・サインイン・固定する CLI を
持たない）を使い捨てのクローンに当て、`ref/agents` に列を足し、カタログのスナップショットと両モジュールの
MCP ツールの golden を作り直し、`internal/agents/zz` の外で変わったファイルを分類して並べます。
数値は、テストと Markdown を除いた合計です。

```
scripts/stub-kind-count.sh            # HEAD で数える
scripts/stub-kind-count.sh --verify   # 両 Go モジュール、Console、docs-check も走らせる
```

暫定値（2026-11-01、`instrUnsupported` を `agents.InstructionsUnsupported` へ移した後、#2933）:
`--verify` 無しの実行で、テスト・Markdown 以外 16 ファイル、含めて 21 ファイル（それまでは 17 / 22）。
`--verify` 未実行のため確定値ではありません。

暫定値（2026-11-01、`moveTargetKinds` / `moveUnmeasuredTargets` を `agents.MoveTarget` へ移した後、#2933）:
`--verify` 無しの実行で、テスト・Markdown 以外 15 ファイル、含めて 20 ファイル（それまでは 16 / 21）。

暫定値（2026-11-01、`usageMeasuredByKind` / `noChatProvider` を `agents.UsageMeasurer` /
`agents.NoHeadlessChat` へ移した後、#2933）: テスト・Markdown 以外 15 ファイル（変化なし）、含めて 19 ファイル
（それまでは 20）。編集される Go テストファイルは無くなった。これも `--verify` 未実行。

暫定値（2026-11-02、`internal/kinds` の一覧を `internal/session` の kind 表へ移し、`agentreg` を各 Agent の
`Kind()` で引くようにした後、#2933）: テスト・Markdown 以外 14 ファイル（それまでは 15）、含めて 18 ファイル
（それまでは 19）。スタブが Go の一覧のために編集するのは `session.go` と `agentreg.go`。これも `--verify` 未実行。

暫定値（2026-11-02、`availability.test.ts` と `derivedKindLists.test.ts` が全 kind を並べなくなり、
`SessionKind` を `SESSION_KINDS` から導くようにした後、#2933）: テスト・Markdown 以外 14 ファイル（変化なし）、
含めて 16 ファイル（それまでは 18）。スタブが Console のテストを編集することは無くなった。これも `--verify` 未実行。

暫定値（2026-11-02、`SessionKind`・`SESSION_KINDS`・`FALLBACK_KIND_FACTS`・kind の色トークンを
`console/src/agents/kindTable.ts` から導くようにした後、#2933）: テスト・Markdown 以外 12 ファイル（それまでは 14）、
含めて 14 ファイル（それまでは 16）。スタブが編集するのは Console の kind 表の 1 行で、`session.ts`・`kindCatalog.ts`・
`tokens.css` ではなくなった。これも `--verify` 未実行。

数値として使えるのは、`--verify` が通った実行だけです。パッチが当たらなくなったとき、または
`--verify` で新しいガードが落ちたときはパッチを作り直します。`--keep` で実行し、残したクローンで
`--verify` の各段が通るまで直してから、スクリプトが自分で作る生成物と `ref/agents` の表を除いた差分を
書き戻します。

```
git -C <残したクローン> add -A
git -C <残したクローン> diff --cached -- . ':!control-plane/internal/agentkinds/catalog.json' \
  ':!control-plane/internal/mcpsrv/testdata' ':!workspace/agent/internal/mcpx/testdata' \
  ':!guide/ref/agents.md' ':!guide/ref/agents.ja.md' > scripts/stub-kind/zz.patch
```

## 20.9 候補版の検証から公開まで

1. **配布に使う候補版で測ってから設計を決める。** 版を指定してインストールし、ホーム、設定、
   作業ディレクトリを隔離して、絶対パスで起動します。渡す環境変数と資格情報は検証に必要なものに
   絞ります。配布チャネル、実際に動いた版、プラットフォーム、起動コマンドを記録します。
   提供する実行方式ごとに新規ターン、別プロセスでの再開、ツール実行中の中断を試し、CLI 自身の履歴と
   使用量を確認します。対応予定に含む承認、MCP、プロジェクト設定も実際に試します。Grok の候補版では
   ACP の恒久許可が先頭に来ることを再確認し、ターン完了時とプロセス終了時の両方で
   フックが発火することが分かりました。実測、仕様からの推定、未検証の項目をジャーナルに記録し、
   その結果を設計の根拠にします。
   [Grok の調査 PR](https://github.com/k-k1/agent-fleet/pull/6570) · [Grok の設計](../decisions/0153-grok-agent-kind.ja.md)
2. **検証を独立して回せるようにする。** イベント順、パース、中断、並行更新は再現性のあるテストで
   確認します。プロバイダーが許す場合は、ピン固定した実 CLI をループバック上のテスト用サーバーに接続します。
   専用アカウントでの実機確認では、対応する実行方式ごとにサインイン、実応答、別プロセスからの再開を確認します。
   モデル経路がある場合は、使われた資格情報と台帳の記録を照合し、その資格情報を外すとターンが明示的に
   失敗することを確かめます。サインインは本番と同じプロセス入出力で試し、CI でも実行するならそのランナーでも
   確認します。Grok ではホスト型 CI で PTY のタイムアウトと、アカウント ID の JSON 型の違いが見つかりました。
   検証結果を個別に出したことで、通っていた項目も確認できました。
   [モデル経路の受け入れ条件](../decisions/0128-harness-route-maker.ja.md) · [Grok の CI での発見](https://github.com/k-k1/agent-fleet/pull/6730)
3. **共通部品と実行系を確かめてから種別を公開する。** 共有ドライバを変える場合は同じ変更で既存の呼び出し元も
   検証します。実行系と CLI 固有の読み取りを先に作り、次に Control Plane と Console をつなぎ、カタログと
   ゴールデンを再生成してガイドと対応機能を照合します。有効化前に、対応対象の新しい Workspace で
   インストール、サインイン、モデル選択、初回ターン、停止、再開を利用者と同じ入口から確認します。
   CLI の導入が任意なら lean Workspace も対象に含めます。インストールや初回起動は対応をうたう
   プラットフォームとイメージ構成で試します。Grok では有効化前に lean 向けインストーラーがありましたが、
   設定画面からインストールできるようになったのは有効化後でした。
   [共通 ACP の変更](https://github.com/k-k1/agent-fleet/pull/6645) · [Grok の有効化](https://github.com/k-k1/agent-fleet/pull/6683) · [Grok の設定画面からのインストール](https://github.com/k-k1/agent-fleet/pull/6708)
4. **次の版上げでも同じ検証を回せるようにする。** §20.5 に沿って配布物、contract ワークフロー、
   リリース監視をつなぎます。テスト用の資格情報をどう供給するかに応じて自動実行か手動実行かを選びます。
   再現性のあるテストと実機確認は結果を個別に確認できるようにし、必要な確認を通った版を版上げ
   ワークフローに渡すために記録します。lean Workspace に CLI が残る場合は、イメージの
   ピンが変わったときに導入済みの CLI がどうなるかを確認します。初回導入と導入済みの版の更新は
   別の経路です。先送りした確認はレビューで追える場所に記録します。
   [Grok の contract ワークフロー](../../.github/workflows/grok-contract.yml) · [導入済みの版の更新 Issue](https://github.com/k-k1/agent-fleet/issues/6712)

pi にはこの流れをマネージド用 JSONL RPC に適用します。P1 で種別を公開する前に P0 で候補版を測ります。
項目には `agent_settled` と abort の順序、`auth.json` の更新、ChatGPT サインインと OpenAI API キーの
分離、コンパクションをまたぐネイティブ JSONL の使用量が含まれます。P1 では同じ作業コピーの
2 セッションから呼んだ af MCP がそれぞれのセッションに帰属することを確かめます。
contract では配布する CLI、サインイン、ターン送信を確認し、ピンを更新するたびに資格情報の環境変数も確認します。
[ADR 0136 の各段階の条件](../decisions/0136-pi-agent-kind.ja.md#段階) · [pi の P0](https://github.com/k-k1/agent-fleet/issues/4140)
