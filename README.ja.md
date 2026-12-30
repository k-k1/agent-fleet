# Agent Fleet — AI コーディングエージェントのセルフホスト運用基盤

[English](README.md) | 日本語 · [agent-fleet.org](https://agent-fleet.org/ja/)

Agent Fleet は、自組織のインフラで AI コーディングエージェントを実行し、ブラウザからセッションを管理するための運用基盤です。
メンバーはホームディレクトリが永続化される専用のワークスペースで作業します。Git ワークツリーでエージェントを並行実行することも、リポジトリを使わずにスペースでセッションを開始することもできます。ブラウザを閉じたあとも、セッションはサーバー上で実行を続けられます。

Claude Code、Codex CLI、GitHub Copilot CLI、Antigravity CLI、Cursor CLI、Grok Build、Kiro、OpenCode、Muse Code、Pi、および llama.cpp 用の組み込みエージェントに対応しています。
必要に応じて、メンバー自身のエージェントアカウントを使用します。利用できる実行方式と機能はエージェントによって異なります。[エージェントの機能一覧](guide/ref/agents.ja.md)を参照してください。

![Agent Fleet の Console に表示されたリポジトリ、実行中のセッション、会話ミラー、Git のコミットグラフ](docs/img/console-ja.webp)

## リリース版をインストールする

公開パッケージは[配布リポジトリ](https://github.com/k-k1/agent-fleet-dist)から取得できます。
前提条件と各構成の比較は、[デプロイ先を選ぶ](guide/operate/choose.ja.md)を参照してください。

| デプロイ先 | 実行環境 | インストール手順 |
|---|---|---|
| Docker Compose | Docker を実行する Linux ホスト 1 台 | [公開リリースから始める](guide/operate/compose/install.ja.md#1-公開リリースから始める) |
| EC2 1 台（`ec2-single`） | AWS の EC2 インスタンス 1 台で Docker Compose を実行 | [AWS CloudShell から構築する](guide/operate/aws-ec2-single.ja.md#aws-cloudshell-から構築する)。インストーラーは v0.54.0 から `ec2-single` に対応しています。 |
| Amazon ECS（`ecs` / `ecs-ec2`） | AWS 上でワークスペースをタスク単位で分離 | [ECS に構築する](guide/operate/aws-ecs/install.ja.md) |
| ネイティブパッケージ | Docker を使用しない単一ユーザー向けの Linux または WSL2 | [ネイティブパッケージをインストールする](guide/operate/native/install.ja.md) |

Apple Silicon での単一ユーザー利用については、[Mac で実行する](guide/operate/compose/macos.ja.md)を参照してください。
Kubernetes などの構成については、[運用ガイド](guide/operate/README.ja.md)を参照してください。

## エージェントのセッションを操作する

- セッションを並行して実行し、稼働中か応答待ちかを確認できます。Console から質問に回答し、プランを確認し、権限の要求に応答できます。
- アシスタントを開くと、質問やプルリクエスト、未コミットの変更など、対応待ちの内容を毎日のまとめで確認できます。
- レビューを子セッションに委譲し、セッションの関係をフリート俯瞰図で確認できます。
- 複数のリポジトリにまたがる仕事では、指示とリポジトリの一覧を[プロジェクト](guide/user/sessions/projects.ja.md)に一度書いておけば、そこから最初の依頼を付けて始めるセッションに両方が渡ります。
- スケジュールやメモキューからセッションを実行できます。対応するセッションは、使用量の上限がリセットされたときに再開できます。
- スマートフォンのブラウザや、連携した Slack または Discord のスレッドから応答できます。デプロイメント管理者は Web Push 通知を有効にできます。
- オプトインで Agent Fleet のメモリをエージェント間で共有できます。報告されたトークン使用量は機能別、エージェント別、モデル別に確認できます。トークン数が報告されない呼び出しは別に集計します。

チームで使うサービスとも連携できます。

- [Git ホスティング](guide/user/code/connect-git.ja.md): GitHub、Bitbucket、GitLab、Gitea / Forgejo に対応しています。
- [Microsoft Teams](guide/user/integrations/teams.ja.md): テナント管理者が設定すると、エージェントがサインインしたメンバーとしてチャネルとスレッドを読みます。投稿は、デフォルトではメンバーが承認したものだけです。
- [MCP サーバー](guide/user/integrations/mcp-servers.ja.md): 自分で追加できます。MCP カタログが有効なら、カタログから探せます。
- [Workspace SSH](guide/user/workspace/ssh.ja.md)（プレビュー、デフォルトはオフ）: `ssh`、`sftp`、デスクトップのエージェントアプリから自分のワークスペースに接続できます。

![別々の Git ワークツリーでのエージェントの並行実行、スマートフォンからの権限要求への応答、Console のセッション一覧と変更ファイルを示すデモ](docs/img/demo-day-ja.webp)

このデモでは、Console に架空のデータを表示し、Slack のスレッドを再現しています。

## Console の画面

| | |
|---|---|
| ![エージェント、モデル、推論の深さ、Git ワークツリーの選択肢が並ぶ起動ダイアログ](docs/img/launch-ja.webp) | ![選択肢付きの質問カードを表示する会話ミラー](docs/img/mirror-ja.webp) |
| エージェントと設定を選んでセッションを開始します。 | ブラウザでセッションを確認し、質問に回答します。 |
| ![会話ミラー、ターミナル、ファイルの変更を並べた分割ペイン](docs/img/split-ja.webp) | ![Git のコミットグラフと選択したコミットの差分](docs/img/scm-ja.webp) |
| 会話、ターミナル、ファイルの変更を並べて表示します。 | 履歴と差分を確認し、変更をステージしてコミットします。 |
| ![トークンのグラフと内訳を表示する使用量ビュー](docs/img/usage-ja.webp) | ![ビルドと Git の状態を表示するターミナルペイン](docs/img/terminal-ja.webp) |
| 報告されたトークン使用量の推移を確認します。 | シェルや、ターミナル（CLI）で実行するセッションの端末を開きます。 |
| ![稼働中のセッションをリポジトリ別に表示する一覧](docs/img/overview-ja.webp) | ![親セッションと子セッションを時系列で表示するフリート俯瞰図](docs/img/fleetgraph-ja.webp) |
| リポジトリをまたいでセッションの状態を確認します。 | セッションの開始時刻とやり取りを確認します。 |
| ![スペースやリポジトリなどから開始できる開始画面](docs/img/start-ja.webp) | ![稼働中や応答待ちのセッションをリポジトリとスペース別に表示する稼働中ビュー](docs/img/active-ja.webp) |
| スペースやリポジトリでセッションを開始します。 | 稼働中や応答待ちのセッションを確認します。 |

Console の表示言語は、メンバーごとに日本語と英語から選択できます。

## セルフホストとセキュリティ

組織ごとに独立したデプロイメントを運用します。Agent Fleet は、デプロイメントとワークスペースのデータを各組織が管理するインフラに保存します。
エージェントや連携機能は、使用するアカウントや設定に応じて、モデルプロバイダー、Git ホスティング、チャットなどの外部サービスに接続します。

ワークスペースの分離方式はデプロイ先によって異なります。Docker Compose はメンバーごとのコンテナ、ECS はタスク、Kubernetes は Pod を使用します。いずれもワークスペースごとに CPU とメモリを制限します。単一ユーザー向けのネイティブパッケージは bubblewrap のサンドボックスを使用し、cgroup による制限はありません。[デプロイ先の一覧](guide/ref/deploy-targets.ja.md)で各構成の違いを確認できます。

Control Plane やその実行基盤が侵害されると、そのデプロイメント内のワークスペースの分離が破られます。AWS では、組織ごとのデプロイメントに別々の AWS アカウントを使用します。
詳細は[脅威モデル](guide/operate/secure/threat-model.ja.md)と[外向き通信の制御](guide/operate/secure/egress.ja.md)を参照してください。

## ドキュメント

| 対象読者 | 参照先 |
|---|---|
| メンバー | [利用ガイド](guide/user/README.ja.md) |
| チーム管理者 | [テナント管理ガイド](guide/admin/README.ja.md) |
| デプロイメント管理者 | [セルフホストと運用のガイド](guide/operate/README.ja.md) |
| コントリビューター | [コントリビューションガイド（英語）](CONTRIBUTING.md)と[開発者向けドキュメント](docs/README.ja.md) |

ワークスペース、セッション、Git ワークツリーの関係は[用語と全体像](guide/user/start/concepts.ja.md)を参照してください。

## ソースから開発する

[開発ガイド](docs/build/10-development.ja.md)に従い、[`deploy/local/run-dev.sh`](deploy/local/run-dev.sh)でローカルの開発環境を起動できます。
ソースを取得して Compose 用のイメージをビルドし、実行する場合は、[ソースからビルドする](guide/operate/compose/install.ja.md#2-ソースからビルドする開発者向け)を参照してください。

[`workspace/`](workspace/)には Workspace Agent とイメージ、[`control-plane/`](control-plane/)には Control Plane、[`console/`](console/)には Web 版の Console があります。
CLI のバージョン固定と検証方法は、[上流 CLI の破壊検知](docs/build/10-development.ja.md#上流-cli-の破壊検知版ドリフト監視--contract-テスト)を参照してください。

## ライセンス

[Apache License 2.0](LICENSE)。脆弱性の報告方法は[セキュリティポリシー（英語）](SECURITY.md)を参照してください。
