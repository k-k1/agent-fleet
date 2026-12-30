# agent-fleet-dist

[English](README.md) | 日本語 · [agent-fleet.org](https://agent-fleet.org/ja/)

[Agent Fleet](https://github.com/k-k1/agent-fleet) の公式配布リポジトリです。
バイナリ、バンドル、`SHA256SUMS` は [Releases](https://github.com/k-k1/agent-fleet-dist/releases) から取得できます。

## はじめに — どの版を選ぶ？

| 利用環境 | 導入方法 | 準備と詳しい手順 |
|---|---|---|
| WSL2 / 単一ユーザーの Linux | [ネイティブパッケージ（Docker 不要）](#native-版の導入docker-不要wsl2--単一ユーザー-linux) | [ネイティブパッケージを入れる](https://github.com/k-k1/agent-fleet/blob/main/guide/operate/native/install.ja.md) |
| Apple Silicon Mac での個人利用 | Docker Compose の macOS オーバーレイ、または Linux VM 内のネイティブパッケージ | [Apple Silicon Mac で実行する](https://github.com/k-k1/agent-fleet/blob/main/guide/operate/compose/macos.ja.md) |
| 自前の Linux サーバーでのチーム利用 | [Docker Compose](#docker-compose-版の導入チームオンプレ) | [Docker Compose のデプロイを準備する](https://github.com/k-k1/agent-fleet/blob/main/guide/operate/compose/prepare.ja.md) |
| AWS で EC2 1 台にデプロイ | [EC2 1 台で Docker Compose](#ec2-1-台への導入) | [EC2 1 台に構築する](https://github.com/k-k1/agent-fleet/blob/main/guide/operate/aws-ec2-single.ja.md) |
| AWS でワークスペースをタスク単位で分離 | [Amazon ECS](#aws-ecs-への導入チーム自分の-aws-アカウント) | [ECS デプロイメントを準備する](https://github.com/k-k1/agent-fleet/blob/main/guide/operate/aws-ecs/prepare.ja.md) |

導入方法の比較は [デプロイ先を選ぶ](https://github.com/k-k1/agent-fleet/blob/main/guide/operate/choose.ja.md) を参照してください。
初回の CLI 取得には外向きネットワークが必要です。閉域での導入手順は同梱の README を参照してください。

## AWS CloudShell での導入

EC2 1 台と ECS で同じインストーラを使います。対象の AWS アカウントで CloudFormation の
スタックや IAM ロールを作成できる権限を用意してください。利用する AWS サービスに必要な権限は
各構築ガイドを参照してください。Console のホスト名を決め、その名前を含む Route 53 の
公開ホストゾーンを対象アカウントに用意し、ドメインをそのゾーンに委任します。
サインイン用の IdP クライアントを作成し、リダイレクト URI として
`https://<fqdn>/oauth2/callback` を登録してください。`<fqdn>` は Console のホスト名です。
IdP ごとの手順は [サインインの方法を設定する](https://github.com/k-k1/agent-fleet/blob/main/guide/operate/signin/overview.ja.md) を参照してください。

デプロイ先のアカウントとリージョンで AWS CloudShell を開き、次を実行します。

```bash
curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-ecs.sh | bash
```

最初の質問で `ec2-single` か `ecs`（既定）を選びます。インストーラはリリースの
バンドルを `SHA256SUMS` で検証し、Console のホスト名、公開ホストゾーン、IdP クライアント、
最初の管理者、サインインを許可する利用者などをたずねます。シークレットは
Systems Manager Parameter Store に保存されます。生成されたマスターキーは対話実行時に
一度だけ表示されます。無人実行では読み出しコマンドが表示されます。キーは保管庫に保存してください。

中断したデプロイを再開するには、同じコマンドを再実行します。版を指定するには
パイプの右側で `AF_VERSION=x.y.z` を `bash` の前に置き、`x.y.z` をリリースの版番号に置き換えます。
無人実行では `AF_INSTALL_TARGET=ec2-single` または `AF_INSTALL_TARGET=ecs` と、
構築ガイドに記載された他の回答を `AF_INSTALL_*` 変数か `AF_INSTALL_ANSWERS` で指定した
ファイルで渡し、`AF_INSTALL_YES=1` を設定します。

同じインストーラで、デプロイメントの一時停止・再開・撤去もできます。`bash` のあとに
`-s -- pause`、`-s -- resume`、`-s -- teardown` のどれかを付けます。EC2 1 台の構成では、`bash` の前に
`AF_INSTALL_TARGET=ec2-single` も付けます。`--yes` がなければ、
`pause` と `teardown` は計画を表示するだけです。課金が続くものや削除されるものがあるので、
先にガイドを確認してください：[EC2 1 台](https://github.com/k-k1/agent-fleet/blob/main/guide/operate/aws-ec2-single.ja.md)、
[ECS の一時停止と再開](https://github.com/k-k1/agent-fleet/blob/main/guide/operate/aws-ecs/lifecycle.ja.md)、
[ECS の撤去](https://github.com/k-k1/agent-fleet/blob/main/guide/operate/aws-ecs/teardown.ja.md)。

### EC2 1 台への導入

[AWS CloudShell での導入](#aws-cloudshell-での導入) で `ec2-single` を選びます。
1 つの CloudFormation スタックを作成し、インスタンスの初回起動時に Docker Compose 版を導入します。
EC2 1 台への導入と更新は [v0.54.0](https://github.com/k-k1/agent-fleet-dist/releases/tag/v0.54.0) から対応しています。
更新するには、新しい `AF_VERSION` でインストーラを再実行します。Systems Manager の Run Command が
インスタンス上でリリースの `update.sh` を実行します。SSH は不要です。
バンドルの変更で無人更新が停止した場合は、表示された差分を確認してから
`AF_INSTALL_BUNDLE_REVIEWED=1` を付けて再実行します。
詳しい手順は [EC2 1 台に構築する](https://github.com/k-k1/agent-fleet/blob/main/guide/operate/aws-ec2-single.ja.md) を参照してください。

### AWS ECS への導入（チーム・自分の AWS アカウント）

[AWS CloudShell での導入](#aws-cloudshell-での導入) で `ecs` を選びます。
インストーラは複数の CloudFormation スタックを構築し、イメージを GHCR から ECR にコピーします。
ワークスペースの実行先として EC2 スロットプールも選べます。更新するには、新しい
`AF_VERSION` でインストーラを再実行します。ECR にイメージをコピーし、確認後にリリースの
`update.sh` を実行します。詳細は [ECS に構築する](https://github.com/k-k1/agent-fleet/blob/main/guide/operate/aws-ecs/install.ja.md) を参照してください。

## native 版の導入（Docker 不要・WSL2 / 単一ユーザー Linux）

```bash
curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install.sh | bash
af start
# ブラウザで http://localhost:8099 を開く
```

- インストーラは最新リリースの tar を取得し、`SHA256SUMS` で検証してから
  `~/.local/opt/agent-fleet/<版>/` へ展開し、`~/.local/bin/af` に symlink します。
- 更新も同じコマンドです（データは `~/.local/share/agent-fleet` にあり、触りません）。`af update` でその場更新も可能です。
- **自動更新:** インストーラは日次の systemd user timer を有効化し、`af update` で最新版を *stage*（sha256 検証）します。走行中のサービスは再起動しません。適用は都合の良いときに `systemctl --user restart agent-fleet` か Console の「再起動して適用」で行い、実行中セッションを不意に切りません。無効化は `AF_NO_AUTOUPDATE=1 bash install.sh`。
- 版を指定するには、パイプの右側で `AF_VERSION=x.y.z` を `bash` の前に置きます。
  `x.y.z` は先頭の `v` を除いたリリースの版番号に置き換えてください。日次タイマーも固定するには、`systemctl --user edit agent-fleet-update.service` で
  次の 2 行を drop-in として保存します（インストーラーを再実行しても残ります。ユニット本体の編集は失われます）。

  ```ini
  [Service]
  Environment=AF_VERSION=x.y.z
  ```

  `systemctl --user show agent-fleet-update.service -p Environment` で確認できます。
  固定されるのはタイマーだけです。同じ版を保つには、インストーラーの再実行時と
  自分で `af update` を実行するときにも `AF_VERSION=x.y.z` を付けてください。
- 詳細（ホスト要件・air-gap 導入・常駐化・VOICEVOX / ずんだもんによる読み上げ
  （任意）・制約）は tar 同梱の `README.md` を参照してください。

### private リポジトリのクローン（git プロバイダ OAuth）

**設定 → Git ホスティング**から GitHub、Bitbucket、GitLab、Gitea、Forgejo に接続できます。
GitLab、Gitea、Forgejo は、サーバーの HTTPS URL と個人アクセストークンを使います。
必要な権限や独自の証明書を使う場合の手順は、[Git のサービスを接続する](https://github.com/k-k1/agent-fleet/blob/main/guide/user/code/connect-git.ja.md)を参照してください。

GitHub または Bitbucket の「**OAuth で接続**」を使うには、**テナント設定 → 連携 → 連携アプリの OAuth** でアプリを登録します。

| プロバイダ | 入力するもの | 補足 |
|---|---|---|
| **GitHub**（device flow） | `client_id` のみ | OAuth App を作り **「Enable Device Flow」を ON**。client_id は**秘密ではありません**。コールバック URL 不要なので `localhost` でもそのまま動きます。 |
| **Bitbucket**（auth code） | Key と Secret | consumer の Callback URL を `<PUBLIC_BASE_URL>/api/oauth/bitbucket/callback` と完全一致で登録します（画面に貼り付け用の文字列が出ます）。 |

**環境変数はありません。** `GITHUB_OAUTH_CLIENT_ID` や `BITBUCKET_OAUTH_KEY`/`_SECRET`
は読まれません。テナント単位の設定なので、保存した時点で有効になり再起動も要りません。
native 版は単一の `AUTH=dev` ユーザーが super_admin なので、`af start` 直後からこの画面を
開けます。

登録は OAuth
ボタンを使えるようにするためのもので、**未登録でもトークン貼付は使えます**（OAuth は利便性のための機能です）。

フォアグラウンドの `af start` の代わりにサービス常駐させる場合（WSL2 は systemd が
既定で有効）は、`~/.config/systemd/user/agent-fleet.service` を作成します:

```ini
[Unit]
Description=Agent Fleet (native)

[Service]
ExecStart=%h/.local/bin/af start
Restart=on-failure

[Install]
WantedBy=default.target
```

```bash
systemctl --user daemon-reload && systemctl --user enable --now agent-fleet
systemctl --user status agent-fleet          # 期待: Active: active (running)
loginctl enable-linger "$USER"               # WSL セッションを閉じても常駐させる
```

`%h` はホームディレクトリに展開されます。`ExecStart` のパスは上のワンライナー導入
（`~/.local/bin/af` への symlink）に一致します。フォアグラウンドの `af start` が
残っていると port 8099 の bind に失敗するので先に止めてください。

## Docker Compose 版の導入（チーム・オンプレ）

compose バンドル（`agent-fleet-<版>.tar.gz`）は
[Releases](https://github.com/k-k1/agent-fleet-dist/releases) に添付しています。
コンテナイメージは **GHCR**（`ghcr.io/k-k1/agent-fleet/{control-plane,workspace}`）
から取得します（バンドル同梱の `.env.example` が既にそこを指しています）。
ヘルパーがバンドルを取得・検証して展開し、イメージを pull したあと、`.env` まで書きます:

```bash
curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-compose.sh | bash
```

たずねるのは、Console の DNS 名、HTTPS の終端先、IdP のクライアント（Google、または Entra ID・Okta などの
OIDC）、最初の管理者、サインインを許す相手、データのディレクトリです。`AF_MASTER_KEY` と
`AF_COOKIE_SECRET` は生成し（マスターキーは 1 度だけ表示するので保管庫に入れてください）、
`DOCKER_GID` を埋め、`DATA_DIR` を 1000:1000 の持ち物として作り、`docker compose up -d` の
実行と `/healthz` の待機まで提案します。すでにある `.env` はそのまま使います。
DNS レコードと IdP クライアントは、ガイドの「Docker Compose のデプロイを準備する」を見て事前に用意します。

デプロイメント内で HTTPS を終端する場合は、同梱の Caddy を選びます。自前のプロキシやトンネルを使う場合は
`external`（ターミナルがないときは `AF_INSTALL_TLS=external`）を選び、デプロイメントホスト上の
`127.0.0.1:8099` へリクエストを転送します。

ターミナルがないときは、答えを `AF_INSTALL_*` 変数（または `AF_INSTALL_ANSWERS` で指すファイル）で渡します。
一覧は `install-compose.sh` の冒頭と、ガイドの「Docker Compose で構築する」にあります。版を固定するなら
`AF_VERSION=<版>` を前置します。`AF_SKIP_PULL=1` で pull を省け（`docker compose up` がどのみち pull します）、
`AF_SKIP_CONFIG=1` は取得だけを行い、`cp .env.example .env` と編集を手作業に残します。
手動で行う場合は、バンドルをダウンロードしてから `sha256sum -c --ignore-missing SHA256SUMS` で検証し、`tar xzf` で展開します。

レジストリに到達できないホストは、ソースからイメージをビルドして `docker load` して
ください（バンドル同梱の `load-images.sh` と、ソースリポジトリの
`deploy/compose/release.sh --save`）。

同梱の `README.md` が完全な runbook です: 前提条件・鍵生成・TLS / ドメイン設定・
バックアップ / リストア・アップグレード・トラブルシュート。（git プロバイダ OAuth は
`.env` ではなく、Console でテナント毎に登録します。）

## アンインストール / データの消去（native 版）

```bash
# 1. systemd ユーザーユニットを設定していた場合は先に停止・削除
systemctl --user disable --now agent-fleet 2>/dev/null
rm -f ~/.config/systemd/user/agent-fleet.service
# （ユニット未設定なら `af start` を Ctrl-C で止めるだけ）

# 2. データ全消去 — DB・各ワークスペースの home（Claude ログイン含む）・展開済み rootfs
af reset --all

# 3. プログラム本体の削除
rm -f ~/.local/bin/af
rm -rf ~/.local/opt/agent-fleet
```

- 手順 2 と 3 は独立です。**データを残して**アンインストールしたい場合
  （再インストール前など）は手順 2 を飛ばしてください。データはプログラムとは
  別置きの `~/.local/share/agent-fleet`（`WS_DATA` で変更した場合はその場所）に
  あります。
- `af` を先に消してしまった場合は手動で削除します。ワークスペース home 内の
  Go モジュールキャッシュは書き込み禁止になっているため、先に書き込み権を
  戻してください:

  ```bash
  chmod -R u+w ~/.local/share/agent-fleet && rm -rf ~/.local/share/agent-fleet
  ```

## Releases の構成

| tag | 添付 | 用途 |
|---|---|---|
| `v<版>` | `agent-fleet-<版>.tar.gz`（compose バンドル）/ `agent-fleet-native-<版>-linux-{amd64,arm64}.tar.gz`（native）/ `agent-fleet-rootfs-<r>-linux-{amd64,arm64}.tar.zst`（workspace rootfs）/ `SHA256SUMS` | リリース本体。コンテナイメージはここではなく GHCR |
| `rootfs-<r>` | `agent-fleet-rootfs-<r>-linux-amd64.tar.zst` | 過去のリリースのみ: rootfs を別 tag で公開しており、それらの版は今もそこを参照します |
| `ssh-helper-v<semver>` | `af-ssh-helper_<semver>_{linux,darwin,windows}_{amd64,arm64}` / `install.sh` / `install.ps1` / 署名付き `manifest.json` / `SHA256SUMS` | Workspace SSH のヘルパー。本体とは別のスケジュールでリリースします |
| `ssh-helper-channel` | 最新の安定版ヘルパーのインストーラーと署名付きマニフェスト | プレリリース: ヘルパーのインストーラーと `af-ssh-helper update` が読む固定のチャンネルアドレス |

rootfs は native 版が初回起動時に取得するもので、**単体では使いません**（native tar 内の
`rootfs.json` が URL・版・sha256 を指定）。`<r>` は内容ハッシュで、展開済みの rootfs は
`<r>` ごとに保持されるため、rootfs が変わらない更新では追加のダウンロードはありません。取得物は必ず `SHA256SUMS` / `rootfs.json` の sha256 で
検証してください（install.sh と `af start` は自動で行います）。

各版の変更内容は個々のリリースのノートにあります。索引は
[CHANGELOG.ja.md](CHANGELOG.ja.md) です。

## Agent Fleet とは

Agent Fleet は、Claude Code、Codex、GitHub Copilot などのコーディングエージェントを
複数のセッションで並行して動かすセルフホスト型の Console です。ブラウザでセッションを
起動し、チャットミラーやターミナルから進捗を確認して指示を送れます。各利用者は自分の
エージェントアカウントでサインインします。

![Agent Fleet の Console に表示したリポジトリツリー、チャットミラー、コミットグラフ](docs/img/console-ja.webp)

## 画面

| | |
|---|---|
| ![起動ダイアログ。エージェント CLI・モデル・推論 effort・開始モード・worktree で始めるかを選ぶ](docs/img/launch-ja.webp) | ![チャットミラー。エージェントからの質問が、選択肢付きの回答カードとして表示されている](docs/img/mirror-ja.webp) |
| **起動ダイアログ**：エージェント、モデル、推論 effort、開始モード、新しい worktree で始めるか作業コピーのままかを選ぶだけで起動できます。 | **ブラウザから追って操縦**：質問・プラン・許可要求はカードで届き、その場で答えられます。 |
| ![3 ペイン表示。チャットミラー、shell セッションに繋がった稼働中ターミナル、作業ツリーの変更一覧とコミット欄](docs/img/split-ja.webp) | ![ペイン分割。左にブランチレーン付きのコミットグラフ、右に選択したコミットの差分](docs/img/scm-ja.webp) |
| **ペイン分割**：ミラー・ターミナル・変更一覧を並べて表示します。各ペインは別タブへ切り離せます。 | **git はコンソールの中で**：左にコミットグラフ、右にそのコミットの差分を表示します。stage とコミットも、作業コピー・worktree ごとに行えます。 |
| ![使用量タブ。30 日分の機能別トークンを積み上げ棒で表示し、消費トークン・呼び出し・キャッシュ読取・API 換算相当額・未計測の呼び出しの KPI タイル、機能別・エージェント別・モデル別の内訳が並ぶ](docs/img/usage-ja.webp) | ![shell セッションに繋がったターミナルペイン。ビルドと git status を流したところ](docs/img/terminal-ja.webp) |
| **トークンの使い道が見える**：機能別・エージェント別・モデル別に、24時間 / 7日 / 30日の範囲で見られます。トークンを報告しない呼び出しは 0 ではなく「未計測」として別に数えます。 | **ターミナルもそのまま**：素の shell や、ターミナル（CLI）で起動したエージェントのセッションは、稼働中の PTY にアタッチできます。マネージドのセッションはチャットの表示だけです。 |
| ![セッション一覧。稼働中のセッションをリポジトリごとに 1 枚ずつカードで並べ、状態チップ・モデル・コンテキスト使用率が載る](docs/img/overview-ja.webp) | ![フリート俯瞰図。1 セッション 1 レーンを時間軸に描き、子は親の下、セッション間のやり取りは矢印、各レーンに状態チップ](docs/img/fleetgraph-ja.webp) |
| **稼働中のセッションを一望**：1 セッション 1 枚のカードをリポジトリと家系ごとに並べ、あなたの返事を待っているものは色で目立ちます。 | **フリートを時間で見る**：1 セッション 1 レーンで描き、子は親の下に置き、セッション間のやり取りは矢印で示します。一日の中を動かして拡大縮小できます。 |
| ![開始画面。スペースで始める（開いている）・リポジトリで始める・その他の 3 つの区画、プロンプト欄、エージェント・経路・モデルを選ぶ帯、始めるエージェントとモデルを示すボタン](docs/img/start-ja.webp) | ![稼働中ビュー。いま動いているものとあなたを待っているセッションを、リポジトリとスペースごとのカードで並べ、自動実行のキューは下に折りたたまれている](docs/img/active-ja.webp) |
| **スペースかリポジトリで始める**：最初のプロンプトを書き、次に場所を選びます。エージェント・経路・モデルは 1 本の帯で選びます。 | **動いているもの、待っているもの**：リポジトリとスペースごとのカード。自動実行とスケジュール実行は、畳まれた専用の区画に入ります。 |

<sub>スクリーンショットはデモ用データです。英語表示の同じ画面は [README.md](README.md) にあります。</sub>

アシスタントを開くと、対応待ちの内容を毎日のまとめで確認できます。
[アシスタントのガイド](https://github.com/k-k1/agent-fleet/blob/main/guide/user/chat/assistant.ja.md)

複数のリポジトリにまたがる仕事では、指示とリポジトリの一覧をプロジェクトに一度書いておけば、
そこから最初の依頼を付けて始めるセッションに両方が渡ります。[プロジェクトのガイド](https://github.com/k-k1/agent-fleet/blob/main/guide/user/sessions/projects.ja.md)

テナント管理者が Microsoft Entra のアプリを登録すると、エージェントは、サインインしたメンバーとして
Microsoft Teams のチャネルとスレッドを読み、メンバーが 1 件ずつ承認した投稿を送れます。[Microsoft Teams ガイド](https://github.com/k-k1/agent-fleet/blob/main/guide/user/integrations/teams.ja.md)

MCP カタログが有効なら、メンバーは **設定 → MCP サーバー（セッションで使う）**でサーバーを探し、
mcporigin の判定バッジを確認して追加できます。テナント管理者は、メンバーが追加できる範囲を決め、
おすすめリストを適用し、サーバーを配布できます。[MCP カタログから追加する](https://github.com/k-k1/agent-fleet/blob/main/guide/user/integrations/mcp-servers.ja.md#mcp-カタログから追加する)

デプロイメントとテナントで Workspace SSH（プレビュー）を有効にすると、メンバーは小さな `af-ssh-helper` を使い、
デプロイメントの HTTPS アドレス経由で、`ssh`・`sftp`・デスクトップのエージェントアプリから自分のワークスペースに接続できます。[Workspace SSH ガイド](https://github.com/k-k1/agent-fleet/blob/main/guide/user/workspace/ssh.ja.md)

## エージェント種別ごとの機能対応

エージェント種別ごとの対応機能は [エージェントの対応機能](https://github.com/k-k1/agent-fleet/blob/main/guide/ref/agents.ja.md) を参照してください。

## ライセンス / 同梱物について

- Agent Fleet は **Apache License, Version 2.0** で提供されます。
  [LICENSE](LICENSE) と、帰属表示をまとめた [NOTICE](NOTICE) を参照してください。
- **本リポジトリが 1 次配布元です。** 公式のリリースはここでのみ公開されます:
  <https://github.com/k-k1/agent-fleet-dist>。Agent Fleet を再配布する場合、
  Apache-2.0 §4(d) により `NOTICE` の記載（上記 URL を含みます）を引き継ぐ必要が
  あります。受け取った人が原典を辿れるようにするためです。
- 本配布物のイメージと rootfs は **lean 構成**（エージェント CLI を焼き込まない
  ビルド）です。エージェント CLI（Claude Code / Codex / GitHub Copilot /
  Antigravity / Cursor / Grok Build / Kiro / OpenCode / Muse Code）の本体は同梱せず、利用者ごとに
  それぞれの公式配布元から検証済みのピン版を取得し、各自のアカウントでサインインします。
  取得するのは多くがワークスペースの初回起動時で、Kiro（約 855MB）は初めて Kiro
  セッションを起動したとき、Grok Build と Muse Code は利用者が設定画面のカードからインストールしたときです。
  本配布物は、プロプライエタリな CLI を再配布しません。
- 同梱している OSS の帰属表示は、各 tar 内の `NOTICE` を参照してください。

## 免責事項 — エージェントの自律実行について

Agent Fleet は、利用者に代わって動作する AI コーディングエージェントを実行します。
エージェントはコマンドを実行し、ファイルを編集し、リモートリポジトリへ commit / push
します。これには、**無人での実行**（停止中のワークスペースを起こす定時実行）、
**権限確認を省くモード**での実行、**送った文字列をそのまま実行する shell / SSM
セッション**が含まれます。これらの操作は破壊的・不可逆になりうるもので（データの削除、
force push、インフラの変更など）、AI プロバイダやクラウドのアカウントに課金が発生する
こともあります。

接続するワークスペース・認証情報・リポジトリ・インフラ、およびエージェントの動作の
確認は、すべて利用者の責任で行ってください。最小権限の認証情報を使い、バックアップを
保持し、破壊的な操作には承認ゲート（shell コマンドの確認、チャットブリッジの承認 /
却下）を活用することを推奨します。

本ソフトウェアは **Apache License 2.0** の下で配布され、同ライセンスに定めるとおり
**「現状有姿（AS IS）」で、いかなる保証もなく**提供されます。作者および貢献者は、
本ソフトウェアの使用から生じるいかなる損害・データ損失・停止・費用についても
**一切の責任を負いません**（`LICENSE` の第 7〜8 条を参照）。接続するサードパーティの
エージェント CLI・サービスについても同様で、それらの利用は各提供元の規約に従います。
