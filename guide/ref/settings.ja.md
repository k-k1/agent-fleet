---
audience: "すべての利用者"
source_of_truth: "個人/テナント設定は Console、デプロイメントの変数は `deploy/compose/.env.example`"
---

# 設定

[English](settings.md) | 日本語

個人、テナント、デプロイメントの各設定について、設定場所と反映のタイミングを確認できます。

| 設定範囲 | 設定する人 | 設定場所 | 適用範囲・タイミング |
|---|---|---|---|
| 個人 | メンバー | アカウントメニュー → **設定** | 即座、または次のセッションから |
| テナント | テナント管理者 | アカウントメニュー → **テナント設定** | そのテナントのメンバーに |
| デプロイメント | デプロイメントの運用担当者 | 環境変数（起動前）| 再起動時 |

個人設定にはテナントの上限が適用され、テナント設定にはデプロイメントの制限が適用されます。設定値と実際に適用される値が異なる場合は、上位の設定範囲を確認してください。

## 個人設定

画面上部のアカウントメニューから「**設定**」を開きます。設定は画面全体に開き、「**作業に戻る**」で元の画面に戻ります。その間もターミナルや実行中の回答は裏で動き続け、送信前の入力も残ります。上部のバーで範囲を選ぶと、その範囲のタブの一覧が表示されます。

| 範囲 | グループ | タブ |
|---|---|---|
| 一般 | 個人設定 | 表示・アカウント・キー操作・読み上げ・通知・利用枠ボード・セッション・アシスタント・AI 補助・画像生成・エージェントへの指示・スキル・エージェントメモリ・メモリのスナップショット・このアプリについて |
| 一般 | ワークスペース | マシン・ツールチェーン・データベース・プレビュー用サブドメイン・内部リポジトリ・書き出し / 取り込み・危険な操作 |
| エージェント | | 接続状態 |
| エージェント | 使っているエージェント・ほかのエージェント | エージェントごとに 1 つのタブ |
| エージェント | 共有のキーと提供元 | 組織が許可している提供元ごとに 1 つのタブ |
| 接続 | | 接続を追加（まだ接続していないサービスを同じ分類で並べる） |
| 接続 | Git | サービスごとに 1 ページ: GitHub・Bitbucket・GitLab / Gitea / Forgejo・Subversion・デフォルトのコミット identity |
| 接続 | チャットと課題 | サービスごとに 1 ページ: Slack・Discord・Microsoft Teams（テナントが提供している場合）・Jira / Confluence |
| 接続 | 運用と監視 | サービスごとに 1 ページ（PagerDuty・Grafana・Zabbix・Amazon CloudWatch・Agent Toolkit for AWS） |
| 接続 | クラウド | AWS プロファイル・SSM ホスト・Google Cloud |
| 接続 | ツール | MCP サーバー |
| 接続 | 外部からのアクセス | MCP トークン・接続済みアプリ（デプロイメントが MCP OAuth を提供している場合）・Workspace SSH（デプロイメントが提供している場合） |
| レポート | | エージェント使用量・サブスク使用量・クラウド費用・稼働時間・MCP 呼び出し数 |

「**テナント**」と「**デプロイメント**」は、それぞれテナント管理者とデプロイメント管理者にだけ表示されます。「テナント」には[テナント設定](#テナント設定)があり、「デプロイメント」には[管理](#管理)があります。「**レポート**」はアカウントメニューからも開けます。

- 最後に開いたタブが記憶され、次に開くとそのタブから表示されます。範囲ごとにも、最後に開いたタブが記憶されます。
- 保存していない入力があるときに別のタブ・テナント・メンバーへ移ったり作業に戻ったりすると、先に確認が表示されます。
- タブの上の検索欄で、タブや個々の設定を、項目名・タブ名・関連する言葉（以前の名前を含む）から探せます。表示言語にかかわらず日本語でも英語でも検索できます。複数の語はすべて一致する必要があり、全角と半角、大文字と小文字、ひらがなとカタカナは区別しません。矢印キーで結果を選び、Enter で開き、Esc で検索を消します。テナント管理者とデプロイメント管理者は、自分の役割で見えるテナント設定と管理のタブや設定もここから探せます。
- スマートフォンでは範囲とタブの一覧 → 詳細の順に開きます。戻る操作で一覧に戻り、もう一度で閉じます。
- 一部のタブは、設定の実体がワークスペースの中にあるため、ワークスペースが動いている必要があります。停止中はその旨と「ワークスペースを起動」ボタンが出ます。
- ブラウザ内に保存される設定と別の PC でも適用される設定は、[設定の保存場所](../user/settings/display.ja.md#どこに保存されるか)を参照してください。

| タブ | 設定内容 | 説明のページ |
|---|---|---|
| 表示 | 言語・地域の形式・タイムゾーン・テーマ・情報密度 | [表示とアカウントを変える](../user/settings/display.ja.md) |
| アカウント | 自分のアカウントに紐づくサインイン方法 | [表示とアカウントを変える](../user/settings/display.ja.md#サインイン方法を追加する) |
| キー操作 | ショートカットと再割り当て | [キーボードとコマンドパレットで操作する](../user/start/shortcuts.ja.md#キーを変える) |
| 読み上げ | 読み上げエンジンと声 | [読み上げを使う](../user/settings/read-aloud.ja.md) |
| 通知 | 通知の対象と配信方法 | [通知を受け取る](../user/settings/notifications.ja.md) |
| 利用枠ボード | 利用上限に対する自分の状況を、このテナントの誰に・どこまで見せるか（デフォルトは非公開）。メンバーが自分に公開している状況 | [使用量の上限の状況を見せ合う](../user/team/usage-limits.ja.md) |
| セッション | エージェントの種類に関係なく全セッションに効く設定。停止中セッションのアーカイブまでの日数・新しいセッションの予算・セッション間メッセージ・セッションからのセッション起動と子セッションの同時本数・PR へのフィードバックをセッションに伝える・過去セッションの検索（`search_sessions` ツール。コマンドパレットの「会話」は設定にかかわらず利用可能） | [セッションを止める・再開する](../user/sessions/stop-resume.ja.md#停止したまま置いておくと)・[使いすぎたセッションを予算で止める](../user/sessions/budget.ja.md)・[セッション同士でやりとりさせる](../user/fleet/messages.ja.md)・[セッションから子セッションを起動する](../user/fleet/child-sessions.ja.md) |
| アシスタント | アシスタントチャットのエージェントとモデル | [アシスタントに質問する](../user/chat/assistant.ja.md#回答の言語とモデルを決める)・[フリート・オペレーターに任せる](../user/fleet/operator.ja.md#自動応答を調整する) |
| AI 補助 | タイトル・ブランチ名・返信候補・編集提案・計画更新・翻訳のデフォルトエージェントとモデル、機能ごとのオン／オフ・エージェント・モデルの上書き | [AI 補助を設定する](../user/chat/purpose-assistants.ja.md#ai-補助を設定する) |
| 画像生成 | セッションの画像生成（`generate_image` ツール）と画像生成の優先順位 | [セッションに画像を作らせる](../user/images/from-session.ja.md) |
| エージェントへの指示 | このワークスペースで起動する全エージェントに足される文 | [エージェントへの指示を設定する](../user/agents/instructions.ja.md) |
| スキル | 各エージェント（Claude・Codex・Grok Build・OpenCode・Muse）の個人スキル。読み込まれるフォルダ、どれが優先されるか、各ファイルの中身。読み取り専用 | [手元の Claude Code の設定を持ち込む](../user/agents/bring-claude-setup.ja.md#スキルの確認) |
| エージェントメモリ | Agent Fleet 自身の共有メモリ。4 つの表示: メモリ（閲覧・検索・作成・編集・ピン留め・忘れさせる・忘却を取り消す・履歴の消去）、変更（変更一覧と元に戻す・忘れさせる）、取り込み・書き出し（カードのハブ：Claude Code・muse・メモリのバンドルからの取り込み、Claude Code への書き戻し、プロジェクトの移動）、設定（セッション用スイッチと同期の状態、外部からの利用） | [エージェントのメモリを見る・直す](../user/memory/overview.ja.md) |
| メモリのスナップショット | エージェント自身のメモリ（各エージェントの種類が持つメモリ）のバージョン管理。3 つの表示: 履歴（この時点に戻すつき。Agent Fleet のメモリの書き込みは頼まない限り隠す）、対象（対象のルートディレクトリ・codex のメモリ・自動スナップショット）、書き出し・取り込み | [スナップショットでメモリを戻す](../user/memory/snapshots.ja.md) |
| このアプリについて | デプロイメントのバージョンとイメージ、Console のビルド、サードパーティのライセンス表示を Markdown ペインで開くリンク | [ライセンスの置き場所](../user/security/licenses.ja.md) |
| 接続状態 | 期限が切れたログイン。エージェントと使えるモデルの提供元の図。エージェントの表（使える・要対応・未接続・オフの状態、今使える提供元、サブスクリプションの残り）。組織のポリシーで使えない保存済みの認証情報の削除と、自分のスイッチのリセット | [エージェントを選ぶ](../user/agents/choose.ja.md#接続する) |
| Claude Code・Codex・OpenCode・Antigravity・GitHub Copilot・Pi・Cursor・Grok Build・Kiro・Muse Code・llama.cpp | 組織が許可しているエージェントごとに 1 つのタブ。使っているものが先に並ぶ：オン／オフ、導入と更新（Grok Build・Kiro・Muse Code）、そのエージェントのログイン（OpenCode は課金の選択と OpenCode だけが使うキーも、llama.cpp は自分のサーバーも）、使えるモデルの提供元と支払い方・状態、動作設定：デフォルトの経路、起動時のデフォルト値（モデル・effort・開始モード・権限確認）、使わないモデル、思考とストリーミングの表示、自動再開、Remote Control、通知、アイドル時の圧縮、約 40 万トークンでの自動圧縮、RTK、Muse Code の contributor モード | [エージェントを選ぶ](../user/agents/choose.ja.md#動作設定を選ぶ)、[認証情報を安全に扱う](../user/security/credentials.ja.md) |
| Anthropic API キー・OpenAI API キー・Gemini API キー・Amazon Bedrock・このデプロイメントのエンジン | 複数のエージェントが使えるキーと接続ごとに 1 つのタブ。支払い方と、使えるエージェントの一覧（読み取り専用）を表示。キーはここで保存・削除する。モデルの経路の印を付けた AWS プロファイルとデプロイメントのエンジンは表示のみ | [エージェントを選ぶ](../user/agents/choose.ja.md#接続する)、[認証情報を安全に扱う](../user/security/credentials.ja.md) |
| GitHub・Bitbucket・GitLab / Gitea / Forgejo・Subversion・デフォルトのコミット identity | 接続または認証情報と、そのサービスでのコミットの作者情報。ほかに設定がないリポジトリで使う作者情報 | [Git のサービスを接続する](../user/code/connect-git.ja.md) |
| PagerDuty・Grafana・Zabbix・Amazon CloudWatch・Agent Toolkit for AWS | 監視ツールごとの接続 | [監視ツールとつなぐ](../user/integrations/ops-monitoring.ja.md) |
| Jira / Confluence | 「課題管理」ビューに課題を出す Jira の接続と、対象のサイト | [課題管理サービスを接続する](../user/integrations/issue-tracker.ja.md) |
| Slack・Discord | チャットブリッジの接続と、投稿する内容 | [Discord・Slack とつなぐ](../user/integrations/chat-bridge.ja.md) |
| Microsoft Teams | Microsoft へのサインイン。テナントにアプリがない場合は出ない | [Microsoft Teams を使う](../user/integrations/teams.ja.md) |
| MCP サーバー | エージェントが使える連携サーバーと、カタログが有効な場合の検索と追加 | [セッションに MCP サーバーを追加する](../user/integrations/mcp-servers.ja.md) |
| AWS プロファイル | `af-aws-exec`、SSM ホスト、AWS の接続がログインに使うプロファイル | [AWS SSO を使う](../user/integrations/aws-sso.ja.md) |
| SSM ホスト | Session Manager でログインする EC2 インスタンス | [SSM で EC2 にログインする](../user/integrations/aws-ssm.ja.md) |
| Google Cloud | `af-gcloud-exec` がコマンドの実行に使う Google Cloud のプロファイル | [Google Cloud を使う](../user/integrations/gcloud.ja.md) |
| MCP トークン | 外部から自分のセッションを動かすためのトークン。エージェントメモリの設定と合わせれば、外部のエージェントから自分の Agent Fleet のメモリを使うためにも使う | [外部の Claude からワークスペースを動かす](../user/outside/external-claude.ja.md) |
| 接続済みアプリ | サインインしてワークスペースにつながったアプリ。それぞれに最近の呼び出しと失効ボタン | [リモートの MCP クライアントをサインインでつなぐ](../user/outside/oauth-client.ja.md) |
| Workspace SSH | `af-ssh-helper` のインストールコマンドと、それでサインインしたパソコン（端末）の一覧と失効、SSH がワークスペースの自動停止を防いでいるかどうかとその更新・終了、ホストキーと変わったときの承認。デプロイメントが Workspace SSH を提供していないときは表示されない | [SSH でワークスペースに接続する](../user/workspace/ssh.ja.md)・[SSH ヘルパーの更新と端末の管理](../user/workspace/ssh-devices.ja.md) |
| エージェント使用量 | 自分のトークン消費（機能別・エージェント別・モデル別） | [料金と使用量を確かめる](../user/agents/usage.ja.md#トークン使用量の内訳) |
| サブスク使用量 | 各サブスクリプション枠の残りの推移（エージェント別） | [使用量の上限の状況を見せ合う](../user/team/usage-limits.ja.md) |
| クラウド費用 | デプロイメントのクラウド費用のうち自分の分 | [稼働時間とクラウド費用を見る](../user/workspace/cost.ja.md#クラウド費用を見る) |
| 稼働時間 | 自分のワークスペースが動いていた時間（24 時間 × 日付のヒートマップ） | [稼働時間とクラウド費用を見る](../user/workspace/cost.ja.md#稼働時間を見る) |
| MCP 呼び出し数 | テナントが配った MCP サーバーへ自分のワークスペースが送ったツール呼び出しの数を日ごとに（金額ではなく回数） | [セッションに MCP サーバーを追加する](../user/integrations/mcp-servers.ja.md#自分の-mcp-呼び出し数を見る) |
| マシン | 自分のワークスペースが動いているインスタンス（種類・アーキテクチャ・vCPU・メモリ・ディスク）、使用状況、メモリ逼迫（測定のみ） | [マシンと使用状況を見る](../user/workspace/machine.ja.md) |
| ツールチェーン | JDK ほかワークスペースごとのツールチェーン、エージェント CLI の更新、サインイン時の自動起動（テナントでオンのときだけ）、イメージの自動更新 | [ツールチェーンを選ぶ](../user/workspace/toolchains.ja.md)、[サインインしたらワークスペースを起動する](../user/workspace/toolchains.ja.md#サインインしたらワークスペースを起動する)、[新しいイメージへ自動で再起動する](../user/workspace/toolchains.ja.md#新しいイメージへ自動で再起動する) |
| データベース | DB を使うテスト用の PostgreSQL / MySQL（導入・開始・停止・作成・リセット） | [データベースを使うテストを動かす](../user/workspace/databases.ja.md#console-から管理する) |
| プレビュー用サブドメイン | 作っているアプリを外から開く URL（発行するデプロイメントのみ） | [プレビュー用のサブドメインを使う](../user/preview/subdomains.ja.md)・[プレビューで Google ログインを試す](../user/preview/dev-signin.ja.md) |
| 内部リポジトリ | デプロイメント自身がホストするリポジトリ | [内蔵の Git を使う](../user/code/internal-git.ja.md) |
| 書き出し / 取り込み | 設定を別のデプロイメントへ持って行く | [設定を書き出す・取り込む](../user/workspace/export-import.ja.md) |
| 危険な操作 | 自分のワークスペースへの破壊的操作 | [ワークスペースを作り直す](../user/workspace/recreate.ja.md) |

### 設定の反映タイミング

| タイミング | 設定 |
|---|---|
| 即時 | 表示・キー操作・読み上げ・通知、接続の追加と削除、停止中セッションのアーカイブ期間（次の一覧更新から）、ツールチェーンのサインイン時の自動起動とイメージの自動更新 |
| 次に起動するセッションから | エージェントの動作設定、エージェントへの指示、セッション間メッセージ、セッションからのセッション起動、過去セッションの検索（オフにすると起動中のセッションからの検索も即時に拒否）、Agent Fleet のメモリ（同じく）、画像生成、MCP サーバー |
| 次のチャット送信から | アシスタントの設定、運用と監視の接続（アシスタントで使う場合） |
| ワークスペースの停止 → 起動 | ツールチェーン（タイムゾーン・言語のバージョン）、マシン（管理者が変えたサイズ・種類） |

### 目的別の設定タブ

| 目的 | タブ |
|---|---|
| 文字が小さい / 配色を変えたい | 表示 |
| 別のサインイン方法でも入れるようにしたい | アカウント |
| Enter で送信したい | キー操作（送信キー） |
| ペインをタブで切り替えたい | 表示（メイン領域の配置） |
| ショートカットを変えたい / ターミナルにキーを渡したい | キー操作 |
| 回答を読み上げてほしい | 読み上げ |
| Slack への通知だけ止めたい | 通知（サービス通知） |
| アシスタントを英語で答えさせたい | アシスタント（回答言語） |
| オペレーターに勝手に進めさせたい / 止めたい | アシスタント（自動進行・自動応答） |
| タイトルや返信候補を AI に作らせたくない | AI 補助（機能ごとのオン／オフ） |
| 補助生成だけ安いモデルで回したい | AI 補助（優先順位・モデル） |
| 毎回同じ前置きをプロンプトに書いている | エージェントへの指示 |
| Claude / Codex にログインしたい | エージェント → Claude Code / Codex |
| 課金されるモデルを選ばせたくない | エージェント → そのエージェント（使わないモデル） |
| 停止したセッションを一覧に長く残したい・早く片付けたい | セッション（停止中セッションのアーカイブ） |
| セッション同士で連絡させたい | セッション（セッション間メッセージ） |
| セッションに過去の会話を検索させたくない | セッション（過去セッションの検索） |
| エージェントが学んだことを種類をまたいで共有したい | エージェントメモリ（設定） |
| セッションにほかのセッションの状況を見せたい | 設定不要（全セッションで利用可能）（[セッションに全体を見せる](../user/fleet/fleet-visibility.ja.md)） |
| 作業中に気づいたことをメモに残させたい | 設定不要（全セッションで利用可能）（[セッションに全体を見せる](../user/fleet/fleet-visibility.ja.md)） |
| private リポジトリを clone したい | 接続 → GitHub など、リポジトリのあるサービス |
| インシデントの調査を手伝わせたい | 接続 → 運用と監視 |
| チケットや Issue から作業を始めたい | 接続 → Jira / Confluence |
| 席を外しても進捗を受け取りたい | 接続 → Slack または Discord |
| 社内ツールを AI から使わせたい | MCP サーバー |
| 手元の Claude から操作したい | 接続 → MCP トークン |
| ワークスペースに SSH で接続したい、紛失したパソコンをサインアウトさせたい | 接続 → Workspace SSH |
| トークンを何に使ったか知りたい | エージェント使用量 |
| 自分のワークスペースにいくらかかっているか知りたい | クラウド費用 |
| ワークスペースがいつ動いていたか知りたい | 稼働時間 |
| 変なことを覚えさせてしまった | エージェントメモリ（メモリ・変更）、メモリのスナップショット（履歴） |
| Java / Node のバージョンを変えたい | ツールチェーン |
| データベースを使うテストの実行 | データベース |
| 作っているアプリを人に見せたい | プレビュー用サブドメイン |
| 別のサーバーに入りたい | SSM ホスト |
| 自分の Google Cloud プロジェクトでコマンドを実行したい | Google Cloud |
| 外部に出せないコードを置きたい | 内部リポジトリ |
| 別の環境へ設定を持っていきたい | 書き出し / 取り込み |
| 環境が壊れた | 危険な操作 |

## テナント設定

「**設定**」の範囲「**テナント**」です。アカウントメニューの「**テナント設定**」から直接開けます。画面上部のバーには、設定を表示しているテナントの名前が常に表示されます。複数のテナントを管理している場合は、そこで別のテナントを選べます。

| タブ | 設定内容 |
|---|---|
| メンバー | 名簿。メンバーごとの資源・セッション・操作 |
| 推論エンジンの利用者 | デプロイメントの自前エンジンを役割（チャット `llm`・画像生成 `image`）ごとに、全メンバーに開くか、チェックしたメンバーだけにするか（デプロイメント管理者がテナントに許した範囲の中で）|
| モデルの利用 | メンバーが使えるものと、だれが止めているか（概要）。認証情報の種類とプロンプトの送り先、個別の変更、承認するセルフホストのサーバーで決めるこのテナントの制限（制限）。提供モデルのメンバーの予算（提供モデルと予算）（[メンバーが使えるモデルを決める](../admin/access/model-access.ja.md)） |
| セッション | いまテナント内で動いている全部 |
| 上限・自動停止 | 効いている上限（**読み取り専用**。決めるのはデプロイメント管理者）と、Web Push がオンのときは、プッシュ通知に質問の文面を入れるか（「プッシュ通知に質問の文面を含める」）|
| 利用枠ボード | テナントのメンバーが利用上限の状況を公開できるかどうか（デフォルトはオン。オンでも各メンバーは自分で選ぶまで非公開）|
| サインイン方法 | 自社の IdP や GitHub 組織を入口にする（承認が必要）|
| サインイン規則 | 効いている参加方式とドメイン（読み取り専用）|
| 接続元の制限 | メンバーがどこから接続してよいか。同じ画面にある **MCP OAuth**の欄で、外のアプリが OAuth でテナントに接続してよいかも決める（[MCP サーバーを全員に配る](../admin/mcp-distribute.ja.md#外部のアプリからの-oauth-接続を止める)）。デプロイメントが Workspace SSH を提供している場合は、メンバーが自分のワークスペースに SSH で接続することを許可するテナントのスイッチ、**Workspace SSH**の欄もある（デフォルトでは無効。[テナントで Workspace SSH を許可する](../admin/access/workspace-ssh.ja.md)）|
| 連携アプリの OAuth | テナント自身の GitHub / Bitbucket OAuth アプリ |
| MCP 配布 | 全メンバーへ渡す連携サーバー、メンバーが MCP カタログから追加できる範囲、おすすめリスト（[MCP サーバーを全員に配る](../admin/mcp-distribute.ja.md)） |
| MCP 呼び出し数 | 配ったサーバーへの各メンバーのツール呼び出しを日付とサーバーごとに、締めと網羅つきで（[MCP 呼び出し数を見る](../admin/mcp-distribute.ja.md#mcp-呼び出し数を見る)）|
| ブランチ命名ルール | 新しいブランチの名前と起点の、テナントとしてのデフォルト（リポジトリのパターンごと・JSON の一覧）。メンバーのワークスペースは 5 分以内に取り込む。**助言のみ**。外れた名前は警告になるだけで、拒否はされない |
| ウォッチのソース | メンバーが自分の MCP サーバーをウォッチのソースにできるか。ブロック（デフォルト）時の設定の拒否とテナント内の全ソースの停止（[MCP サーバーをウォッチのソースに許可する](../admin/watch-sources.ja.md)） |
| アシスタントのソース | メンバーがソースに保存した MCP サーバーをアシスタントが読んでよいか。デフォルトはブロック（[MCP サーバーをアシスタントのソースに許可する](../admin/assistant-sources.ja.md)） |
| メモの自動実行 | メンバーがメモのカテゴリに自動実行の設定を作れるか。ブロック（デフォルト）時は新しい設定の作成を拒否し、既存設定の読み取りと削除を許可。オンにするには、全 Control Plane と Console をこのタブに対応するバージョンに更新。自動実行の開始には、更新済みの Agent とワークスペースの再起動が必要（[メモの自動実行を許可する](../admin/defaults/memo-auto-run.ja.md)） |
| 外部からのメモリ利用 | メンバーが `/mcp`（またはメモリ専用の `/mcp/memory`）経由で Agent Fleet の外のエージェントから自分のメモリを使えるか。許可（デフォルト）ならメンバーが各自で有効にでき、ブロックするとテナント全体からメモリのツールを引き上げる（[外部からのメモリの利用を許可する](../admin/memory-outside.ja.md)） |
| メンバーのデフォルト | 初回のようこそカードの「エージェントを接続」に表示するエージェント（Claude、Codex、opencode、Cursor、Grok Build、Copilot、Kiro、Muse、指定しない）。Console の読み込みごとに取得する案内用の設定で、別のエージェントを接続しても手順は完了（[メンバーのデフォルト値を決める](../admin/defaults/members.ja.md)） |
| 監査 | 誰が・いつ・何を変えたか |
| 稼働時間 | メンバーごとのワークスペース稼働時間（書き出し可）＋テナント全体の時間別ヒートマップ |
| クラウド費用 | テナントのクラウド費用をメンバーごとに。AWS で動くデプロイメントだけ（[稼働時間とクラウド費用を見る](../admin/usage.ja.md#クラウド費用を見る)）|
| 推論エンジンのモデル | 自前エンジンへモデルを足すモデルカタログを開く（デプロイメント管理者がテナントにモデルの取り込みを許した場合だけ。モデルの有効化はデプロイメント管理者のまま）|

## 管理

「**設定**」の範囲「**デプロイメント**」です。デプロイメント管理者にのみ表示されます（[ロール](roles.ja.md)）。アカウントメニューの盾アイコンの「**管理**」から直接開けます。タブの一覧は「**テナント**」「**デプロイメント全体**」「**横断で見る**」に分かれます。

- 「**スロット**」は `ecs-ec2` で使用できます。
- 「**推論エンジン**」と「**API トークン**」は、Control Plane がエンジンパネルを提供するデプロイメントで使用できます。
- 「**クラウド費用**」は AWS のデプロイメントで使用できます。

| 項目 | 設定内容 | 詳細 |
|---|---|---|
| テナント一覧 | テナントの作成。各テナントの上限とアイドル自動停止、自前エンジンの利用可否とモデル取り込みの許可、メンバー | [インストールする](../operate/install.ja.md#7-メンバーを追加する) |
| サインイン方法の登録簿 | テナントが自分で定義したサインイン方法の承認 | [テナント独自のサインインを承認する](../operate/signin/tenant-idp.ja.md) |
| 通信 | ワークスペースからの外向き通信: 観測（log-only）か enforce か、許可リスト、メンバーの申請 | [外向きの通信を制御する](../operate/secure/egress.ja.md) |
| MCP ログイン許可ホスト | MCP OAuth サーバーが信頼するクライアントのホスト（デプロイメント全体）| [MCP のサインインを運用する](../operate/secure/mcp.ja.md#信頼するクライアントのホストを決める) |
| 読み上げ | 音声エンジンのモードと、共通の読み仮名辞書 | [読み上げエンジンを動かす](../operate/engines/read-aloud.ja.md) |
| 見た目 | このデプロイメントの色とラベル。ほかのデプロイメントと見分けるため | [複数のデプロイメントを見分ける](../operate/run/deployment-label.ja.md) |
| 開発用ログイン | プレビュー用サブドメイン上のアプリ向けの、開発用 OIDC IdP のスイッチ | [開発用サインインを使う](../operate/secure/dev-signin.ja.md#開発用-oidc-idp-をオンオフする) |
| 新リリースの通知 | 新しいリリースが出たことを知らせるお知らせのスイッチ（デプロイメント管理者だけ。オフにすると問い合わせない） | [新しいリリースに気づく](../operate/run/upgrade.ja.md#新リリースの通知) |
| モデルの利用 | だれが決めているか（運用者の設定は読むだけ）、全テナント共通の制限、テナントの一覧（各テナントのページでそのテナントへの制限と提供モデルの許可を変える）、提供モデルの接続元 | [メンバーが使えるモデルを決める](../admin/access/model-access.ja.md#デプロイメント管理者向けの設定) |
| 推論エンジン | 自前エンジンのモード・GPU クラス・モデルカタログ・状態と稼働実績 | [自前の GPU で推論エンジンを動かす](../operate/engines/gpu.ja.md) |
| API トークン | モデル取り込み用の Hugging Face と Civitai のトークン、Civitai Red のスイッチ | [推論エンジンにモデルを取り込む](../operate/engines/models.ja.md#トークンを登録する) |
| スロット | `ecs-ec2` のスロットプール: スロットの入れ替え、動かなくなったスロットの強制停止 | [スロットを入れ替える・止める](../operate/aws-ecs/slot-maintenance.ja.md) |
| セッション・稼働時間・クラウド費用・監査・MCP 配布 | テナントの各画面を、全テナント横断で見る | [admin/](../admin/README.ja.md) |

## デプロイメントの変数

環境変数は Control Plane の起動前に設定します。この節には構成に関わる主要な変数を掲載しています。ほとんどの変数は、コメント付きの `deploy/compose/.env.example` で確認できます。

| 変数 | 設定内容 |
|---|---|
| `AF_RUNTIME` | [デプロイ形態](deploy-targets.ja.md)を設定します。不明な値は起動時に拒否されます。 |
| `AUTH` | サインインの方式。`oauth`（CP 内蔵）/ `proxy`（前段のゲートウェイ）/ `dev`（サインインなし・単独）。デフォルト値はありません。未設定の場合、Control Plane は起動を拒否します。ネイティブランタイムでは `dev` を使用します。Docker やクラウドで `dev` を使用するには `AF_ALLOW_INSECURE_DEV_AUTH=1` が必要です。`PUBLIC_BASE_URL` が HTTPS の場合、`dev` は拒否されます。 |
| `DATA_DIR` | すべての永続状態を保存するディレクトリです。バックアップしてください。 |
| `AF_MASTER_KEY` | 保存時の暗号化に使用するルートキーです。キーを失うと保存済みの認証情報は復元できません。 |
| `AF_KEY_CUSTODIAN` | 保存時の暗号鍵の管理方法です。`local`（デフォルト）は `AF_MASTER_KEY` から鍵を導出します。`kms` は AWS KMS を使用し、`AF_KMS_KEY_ID` が必要です。未知の値や設定不足は起動時に拒否されます。[保存時のキーを AWS KMS にする](../operate/keys/kms.ja.md)を参照してください。 |
| `AF_WORKSPACE_DEK` | ホーム単位のデータ暗号鍵を設定します。[ホームごとの暗号鍵](#ホームごとの暗号鍵)を参照してください。 |
| `SUPER_ADMIN_EMAILS` | デプロイメント管理者のメールアドレスを指定します。 |
| `PUBLIC_BASE_URL` | デプロイメントの公開 URL を設定します。OAuth のコールバック URL はこの値から組み立てられます。 |
| `WS_MEMORY` | ワークスペースのデフォルトメモリ上限を設定します。 |
| `AF_PREVIEW_DOMAIN` | プレビュー用サブドメイン（`<ワークスペース>-<ポート>.<ドメイン>`）の親ドメイン。ワイルドカード DNS 名と証明書が必要です。未設定時に利用できるのは、Console のプレビューパスのみです。`AF_COOKIE_SECRET` と `PUBLIC_BASE_URL` も設定します。いずれかが未設定の場合、サインインを検証できないか Console への戻り先がなくなるため、Control Plane が起動時に警告します。 |
| `AF_PREVIEW_GATEWAY_COOKIES` | Control Plane の前に置いた認証ゲートウェイのサインイン cookie の名前。プレビュー用サブドメインがアプリに渡さないようにします。カンマ区切りで、末尾の `*` は前方一致です。oauth2-proxy、AWS ALB、Cloudflare Access、Google IAP、mod_auth_openidc、Authelia のデフォルトの cookie 名は、常に渡しません。ゲートウェイが別の名前を使い、その cookie がプレビュー用ドメインにも届く場合に設定します。Console のプレビューパスは、アプリに cookie を渡しません。 |
| `AF_DEV_IDP` | `0` にすると、開発用ログインを無効に固定し、デプロイメント管理者のスイッチより優先されます。開発用ログインは Console のオリジンで提供される OIDC プロバイダーです。メンバーのアプリはプレビュー用サブドメイン上で Google の代わりに使用できます。未設定の場合は、デフォルトでオンになっている管理者のスイッチに従います。`AF_PREVIEW_DOMAIN` と `PUBLIC_BASE_URL` の設定時にのみ提供されます。 |
| `AF_MCP_ENABLED` | `true` で `/mcp` エンドポイントとメモリ専用の `/mcp/memory`（Personal Access Token）を提供します。それ以外の値（`1` を含む）ではオフです。テナント単位のメモリのスイッチ（[外部からのメモリの利用を許可する](../admin/memory-outside.ja.md)）は別の設定です。対象テナントにのみ適用されます。 |
| `AF_MCP_OAUTH` | `1` で、Control Plane が `/mcp` の OAuth 認可サーバーにもなり、ホスト型のクライアントはメンバーのサインインで接続できます。`AF_MCP_ENABLED=true` と `https` の `PUBLIC_BASE_URL` が必要です。前提のいずれかが欠けると OAuth パスは HTTP 404 を返します。各テナントは自分の分をオフにもできます（[MCP サーバーを全員に配る](../admin/mcp-distribute.ja.md#外部のアプリからの-oauth-接続を止める)）。詳細は [MCP のサインインを運用する](../operate/secure/mcp.ja.md#リモートの-mcp-クライアントを-oauth-でサインインさせる)を参照してください。 |
| `AF_GITHUB_WEBHOOK_SECRET` | このデプロイメントの GitHub App の Webhook シークレット。設定すると、Control Plane は App の配信を `/webhooks/github` で受け付けます（App の Webhook URL は `<PUBLIC_BASE_URL>/webhooks/github`）。受けた配信は、実行中のワークスペースに「公開リポジトリのプルリクエストを早めに確認して」と通知する目的に限り使います。未設定ならこのエンドポイントは存在せず、ウォッチはポーリングだけで動作します。プライベートリポジトリの配信はこの経路では無視します。配信内容はワークスペースに転送しません。 |
| `AF_WEB_PUSH`・`AF_WEB_PUSH_VAPID_PRIVATE_KEY`・`AF_WEB_PUSH_SUBJECT`・`AF_WEB_PUSH_ENDPOINT_HOSTS`・`AF_NOTIFICATION_DRAIN_INTERVAL` | メンバーのスマートフォンやコンピュータへの Web Push。`true` のときだけオンになり、そのときは VAPID の秘密鍵と `mailto:` か `https:` の連絡先が必須です。どちらかが欠けているか形式が違うと、Control Plane は警告をログに出して Web Push なしで動きます。デフォルトはオフです（[Web Push をオンにする](../operate/run/web-push.ja.md)）。 |
| `AF_SSH`、`AF_SSH_HELPER_MIN`、`AF_SSH_HELPER_LATEST`、`AF_SSH_HELPER_INSTALL_URL` | Workspace SSH。`AF_SSH=1` でサインイン、端末、中継を提供し、`https` の `PUBLIC_BASE_URL` が必要です。テナントもそれぞれオプトインする必要があります。`AF_SSH_HELPER_MIN`（通常は未設定）は古いヘルパーを拒否し、`AF_SSH_HELPER_LATEST` は最新のバージョンを案内するだけです。`AF_SSH_HELPER_INSTALL_URL`（通常は未設定）は、Console のインストールコマンドが使うミラーのアドレスで、テンプレートに行はありません（[Workspace SSH を有効にする](../operate/secure/workspace-ssh.ja.md)、[Workspace SSH リファレンス](workspace-ssh.ja.md#環境変数)）。 |
| `AF_MCP_OAUTH_TRUSTED_HOSTS` | MCP OAuth が信頼するクライアントのホスト、または `https://host/path` の URL プレフィックス（カンマ区切り。ホスト名だけなら全パス）。デフォルトは `https://claude.ai/api/mcp/auth_callback`・`claude.com`・`chatgpt.com`、`none` でループバックのクライアントだけ。**管理 → デプロイメント全体 → MCP ログイン許可ホスト**で保存した一覧がこの変数に優先します（[MCP のサインインを運用する](../operate/secure/mcp.ja.md#信頼するクライアントのホストを決める)）。 |
| `AF_MCP_CATALOG`、`AF_MCP_CATALOG_REGISTRY_URL` | メンバーがサーバーを検索して追加する MCP カタログ（mcporigin の判定をバッジで表示）。デフォルトで有効で、無効だったバージョンから更新したデプロイメントでも有効になります。未設定・空・`1`・`true`・`on`・`yes` で有効、`0`・`false`・`off`・`no` で無効です（値の前後の空白と大文字・小文字は区別しません）。それ以外の値は起動時に警告を出して無効のままにするため、書き間違いで有効になることはありません。`AF_MCP_CATALOG_REGISTRY_URL` を設定すると、公式のレジストリの代わりにそのレジストリを読みます。mcporigin が判定するのは公式のレジストリだけなので、そのサーバーは「判定なし」と表示されます（[MCP の接続と OAuth を設定する](../operate/secure/mcp.ja.md#mcp-カタログ)）。 |
| `AF_MCP_CATALOG_FEATURED` | おすすめリスト（テナント管理者が mcporigin の候補リストをカタログ検索の上に適用するもの）だけの切り替え。デフォルトで有効で、`AF_MCP_CATALOG` と同じように読みます。未設定・空・`1`・`true`・`on`・`yes` で有効、`0`・`false`・`off`・`no` で無効、それ以外の値は起動時に警告を出して無効のままにします。無効にすると、Control Plane は候補リストを取得せず、掲載されたバージョンを Registry から先読みせず、自動適用もしません。メンバーにはおすすめリストが表示されず、「**新しいリストを今すぐ確認**」は拒否されます。カタログのほかの機能はそのまま動きます。`AF_MCP_CATALOG` の無効が優先します。ECS では `update.sh --mcp-catalog-featured off`（[MCP の接続と OAuth を設定する](../operate/secure/mcp.ja.md#mcp-カタログ)）。 |
| `AF_MCP_CATALOG_VERIFY` | デフォルトで、mcporigin の候補リストの署名付きマニフェストを検証します。`off` にすると署名を検証せずに候補リストを取り込みます。それ以外の値では検証が必須です。この設定は候補リストにだけ適用されます。 |
| `AF_DATA_DURABLE_REQUIRED` | Control Plane のデータ領域の永続性チェックを制御します。[内部 Git の永続ストレージ](#内部-git-の永続ストレージ)を参照してください。 |
| `AF_EFS_BACKUP` | 手動設定は不要です。`ecs` / `ecs-ec2` で `update.sh` と `standup.sh` が ingress スタックの `EfsBackup` パラメータ（`present`・`off`・`missing`）から設定します。`missing` なら管理画面に「日次の EFS バックアップがない」バナーが表示されます（[アップグレードする](../operate/run/upgrade.ja.md#efs-バックアップの警告)）。 |
| `AF_SESSION_IDLE_TIMEOUT`・`AF_WS_IDLE_TIMEOUT`・`AF_BACKGROUND_HOLD_MAX`・`AF_WORKSPACE_START_DEADLINE` | アイドル状態のセッションとワークスペースを停止するまでの時間です。[上限とデフォルト値](limits.ja.md#デプロイメントで設定する上限)と[アイドル停止と強制停止を使う](../operate/run/idle-stop.ja.md#アイドル自動停止の時間を決める)を参照してください。 |
| `AF_MEMO_QUEUE_REPO_SETTINGS` | メンバーが、メモのカテゴリの自動実行の設定をリポジトリの `.agent-fleet/autorun.yaml` と比べ、違いを承認し、自分の設定を YAML で書き出せるか（[自動実行の設定をリポジトリに置く](../user/chat/memo-auto-run-repo-file.ja.md)）。デフォルトではオンです。`0`、`false`、`no`、`off` で無効化できます。無効時は Console にカードが表示されず、API は HTTP 404 を返します。承認済みの設定は保持されます。それ以外の値ではデフォルトを使用します。 |
| `AF_MEMO_QUEUE_REPO_RECHECK` | リポジトリにある自動実行の設定ファイルの再確認間隔を指定します。[自動実行の設定ファイルの再確認](#自動実行の設定ファイルの再確認)を参照してください。 |

### ホームごとの暗号鍵

`AF_WORKSPACE_DEK` のデフォルトは `derived` です。`random` を指定すると、メンバーのホームごとに AWS KMS で暗号化した専用鍵を使用します。`random` には `AF_KEY_CUSTODIAN=kms` が必要です。

移行済みの認証情報ストアは `AF_MASTER_KEY` から導出した鍵では開けません。KMS キーが無効になると、Control Plane は専用鍵を復号できません。ワークスペースとランタイムにすでに渡した鍵のコピーは引き続き使用できます。

> [!WARNING]
> `random` を無効にしても移行済みのストアは元に戻りません。[ホームごとにキーを分ける](../operate/keys/home-keys.ja.md)を参照してください。

### 内部 Git の永続ストレージ

`AF_DATA_DURABLE_REQUIRED=1` を設定すると、Control Plane のデータ領域（`WS_DATA`）の永続性を検査します。ECS スタックは永続データ用のファイルシステムを用意する場合にこの値を設定します。未設定時は検査を実行しません。

データ領域が `/tmp` 以下、`tmpfs` 上、またはコンテナのルートファイルシステム（`overlay`）上にある場合、内部 Git プロバイダーが無効になります。リポジトリの作成と `/git/` 以下の操作（clone、push、LFS）は HTTP 503 と `git_data_not_durable` を返します。「内部リポジトリ」タブにエラーが表示されます。

Control Plane は警告を記録して起動し、Console とセッションには影響しません。すべてのランタイムで、起動時に一覧にあるのにディスク上にベアリポジトリがない内部リポジトリをログに記録します。リポジトリは削除しません。

### 自動実行の設定ファイルの再確認

`AF_MEMO_QUEUE_REPO_RECHECK` には Go の期間表記（例：`6h`）を使用します。未設定、`0`、解析できない値の場合は無効です。`AF_MEMO_QUEUE_REPO_SETTINGS` がオンの場合にのみ動作します。

Control Plane は「自動で実行する」がオンのカテゴリについて、メンバーとリポジトリの組ごとに 1 回、メンバーのワークスペースで設定ファイルを取得します。次の場合は取得または確認を省略します。

- ワークスペースが停止中の場合は起動せずにスキップします。
- 現在のカテゴリ名と設定を前回確認してから、設定間隔の半分が経過していない場合はスキップします。
- テナントでメモの自動実行がブロックされている場合はスキップします。
- 次の間隔の開始時に読み取り中のメンバーは、その回では待機せずにスキップします。

メンバーごとに並行して確認します。同時の読み取りは全体で最大 6 件、Git ホストごとに最大 2 件です。ホストは、対象リポジトリの最後に応答があった読み取りで報告されたリモートから判定します。Control Plane の起動後に応答がないリポジトリは、追加の 2 件分を共有します。ホスト側の空きを待機している読み取りは、全体の 6 件に含まれません。

> [!NOTE]
> 再確認で設定は適用されません。ファイルに差分やエラーがある場合、Console がカテゴリにバッジを表示できます。読み取りに失敗すると前回の記録が残るため、バッジが表示されなくても一致は確認できません。

### AWS ECS の場合

ECS のスタックは自由形式の環境変数を受け付けません。Control Plane の変数がタスクに届くのは、`30-ingress.yaml`
のパラメータ経由だけです。下のパラメータはどれもデフォルトが空（または `off`）で、空なら環境変数を足さないので、
Control Plane は自分のデフォルト値のままです。

| 変数 | スタックのパラメータ |
|---|---|
| `AF_SESSION_IDLE_TIMEOUT`・`AF_INTERACTION_IDLE_TIMEOUT`・`AF_WS_IDLE_TIMEOUT`・`AF_PRESENCE_IDLE_TIMEOUT`・`AF_BACKGROUND_HOLD_MAX`・`AF_WORKSPACE_START_DEADLINE`・`AF_USAGE_SAMPLE_INTERVAL` | `SessionIdleTimeout`・`InteractionIdleTimeout`・`WsIdleTimeout`・`PresenceIdleTimeout`・`BackgroundHoldMax`・`WorkspaceStartDeadline`・`UsageSampleInterval`（Go の期間表記。`0` でそのタイマーを止める） |
| `AF_GITHUB_LOGIN_CLIENT_ID`・`AF_GITHUB_LABEL_JA`・`AF_GITHUB_LABEL_EN`・`AF_GITHUB_MEMBERSHIP_TTL`・`AF_GITHUB_MEMBERSHIP_GRACE` | `GithubLoginClientId`・`GithubLabelJa`・`GithubLabelEn`・`GithubMembershipTtl`・`GithubMembershipGrace` |
| `AF_LLM_URL`・`AF_COMFY_URL`・`AF_REMOTE_ENGINE_URL`・`AF_REMOTE_ENGINE_KEYS` | `LlmUrl`・`ComfyUrl`・`RemoteEngineUrl`・`RemoteEngineKeys` |
| `AF_GITHUB_LOGIN_CLIENT_SECRET`・`AF_COMFY_API_KEY`・`AF_REMOTE_ENGINE_TOKEN` | スイッチ `GithubLoginSecret`・`ComfyApiKey`・`RemoteEngineToken`（`on`）。値は SSM SecureString の `<SsmPrefix>/github-login-client-secret`・`/comfy-api-key`・`/remote-engine-token` から読むので、事前作成が必要 |
| `AF_WEB_PUSH`・`AF_WEB_PUSH_VAPID_PRIVATE_KEY`・`AF_WEB_PUSH_SUBJECT`・`AF_WEB_PUSH_ENDPOINT_HOSTS`・`AF_NOTIFICATION_DRAIN_INTERVAL` | `WebPush`（`on` で `AF_WEB_PUSH=true` になり、鍵を SSM SecureString `<SsmPrefix>/web-push-vapid-key` から読む）・`WebPushSubject`・`WebPushEndpointHosts`・`NotificationDrainInterval`。後の 3 項目は `WebPush=on` の場合のみ有効 |

パラメータのない変数は、ECS では Control Plane のデフォルト値のままです。`AF_MEMO_QUEUE_REPO_SETTINGS` はオン、`AF_MEMO_QUEUE_REPO_RECHECK` はオフです。

`WS_ENV` には ECS 用のパラメータを意図して用意していません。自由形式の `KEY=VAL` で、シークレットの値も平文の環境変数に載るためです。パラメータは
`30-ingress.yaml` に対する個別の `aws cloudformation deploy` で設定します（`update.sh` が上書きするのは `ImageTag` と、ほかのスタックから読む値（`EfsBackup`、`WorkspaceSubnets`、`EgressProxyAddr`、`EgressTokenSecretArn`、`EgressArchiveBucket`） だけです）。
設定項目の詳細は [CloudFormation のパラメータ](https://github.com/k-k1/agent-fleet/blob/main/deploy/aws/ecs/cfn/PARAMETERS.md#control-plane-timers-github-sign-in-extras-and-lan--borrowed-engines)を参照してください。
LAN のエンジンに ECS から届くのは、VPC にそこへの経路（VPN やピアリング）がある場合だけです。
