---
audience: "ワークスペースから外への通信を絞るデプロイメント管理者（super_admin）"
source_of_truth: "Console の 管理 >「通信」、Control Plane の egress の許可リスト（`control-plane/internal/egresssrv`）"
---

# 外向きの通信を制御する

[English](egress.md) | 日本語

ワークスペースからインターネットへの通信を記録し、確認済みの宛先を許可リストに登録して通信を制限します。操作にはデプロイメント管理者（super_admin）権限が必要です。

フォワードプロキシは CONNECT と SNI の宛先名で判定します。TLS は復号しません。

> [!WARNING]
> `log-only` で必要な宛先を確認してから `enforce` に切り替えてください。許可リストを準備せずに切り替えると、エージェントの更新や MCP サーバーへの接続など、必要な通信もブロックされます。

## 通信管理画面を開く

**管理 → デプロイメント全体 → 通信**を開きます。上から、モード、提案中（要承認）、有効なエージェントに必要なホスト（有効なエージェントに必要なホストが許可されていないときだけ）、許可リスト（追加分）、観測された宛先が並びます。

![管理の「通信」。モードは log-only で、提案中（要承認）に MCP サーバーのための申請が 1 件、有効なエージェントに必要なホストに 1 件、許可リスト（追加分）に組み込みの Control Plane のホストと 2 件、観測された宛先に許可と遮断候補の件数が並ぶ](../../assets/operate-egress-ja-light.webp)

## 1. log-only で観測する

デフォルトのモードは **log-only**です。通信を止めずに宛先を記録し、「観測された宛先」にホストごとの「許可」と「遮断候補」の件数を出します。
まずここで、何がどこへ出ているかをつかみます。期間は 1 日、7 日、30 日から選べます。

件数は目安です。

- タイムアウトのあとに送り直された報告は、二重に数えられることがあります。
- Control Plane に届かない間、プロキシが保持できるのは 5000 宛先までです。あふれた分は監査ログの `egress.dropped` に出ます。
- プロキシを再起動すると、メモリ上に保持していた分は消えます。

観測結果に表示されないホストも利用されている可能性があります。`enforce` に切り替える前に、監査ログの `egress.dropped` を確認してください。

## 2. 許可リストを構成する

観測を見ながら、正当な宛先を「許可リスト（追加分）」に足していきます。

1. **HTTP(S) ホスト**を選び、`host` か `.suffix.example.com` の形で入力します。
2. 必要なら理由を書き、**追加**を押します。
3. 不要になったエントリは **取消**で外します。

許可リストはバージョン管理され、状態は `active`、`proposed`、`retired` のどれかです。AI は提案するだけで、承認するのは人です。

### デフォルトで許可される宛先

| 宛先 | 扱い |
|---|---|
| 製品のデフォルト | ワークスペース自身のインストーラ（JDK、Node.js、Go、gcloud、MySQL、Postgres、Chromium）と、起動時に入れて更新するエージェントの CLI（Claude、Cursor、Kiro、muse、Antigravity）の取得元。追加分がなくても有効なので、enforce でも 設定 › ツールチェーン と起動時の導入は動きます。 |
| エージェント CLI の実行時の宛先 | ログイン・推論・モデル一覧のための正確なホスト（と接尾辞 `.claude.com`）: Claude Code、codex（`chatgpt.com`・`auth.openai.com`・`api.openai.com`）、Antigravity（`daily-cloudcode-pa.googleapis.com`・`cloudcode-pa.googleapis.com`・`accounts.google.com`・`oauth2.googleapis.com`）、opencode（`models.dev`・`opencode.ai`・`models.opencode.ai`・`console.opencode.ai`）、Gradle と Maven（`plugins.gradle.org`・`services.gradle.org`・`repo.maven.apache.org`）、および Copilot・Cursor・Kiro・muse のドキュメント由来のホスト。各ホストのエージェントの種類・宛先・実測かどうかは `control-plane/testdata/runtime-egress-hosts.txt` にあります。 |
| Git ホスティング | `github.com`、`bitbucket.org`、`gitlab.com` と、git やダウンロードを配信するそれぞれのホスト。セルフマネージドの GitLab や Gitea・Forgejo のサーバーはデフォルトに入っていません。メンバーが 設定 › Git ホスティング で接続する前に、そのホストを追加してください。 |
| このデプロイメントの Control Plane | 公開 URL と、設定していれば内部 URL のホスト。「**組み込み**」として出て、取り消せません。ワークスペースは egress の経路を通って Control Plane に届くためです。 |

- `www.googleapis.com` もデフォルトに入っていません。Cloud Storage のアップロード API も提供しており、`storage.googleapis.com` と同じ危険があるためです。Antigravity のログインを使うワークスペースがあるときに足してください。
- `graph.microsoft.com` はデフォルトに入っていません。ファイルのアップロードも受け付けるホストだからです。テナントが Microsoft Teams を使うときに足してください。サインインは Control Plane が処理するため、ワークスペースに `login.microsoftonline.com` は不要です。
- Cursor はログインの宛先を `accounts.spacexsi.com` に移しています。このホストはまだデフォルトに入っていません。入るまでは、enforce で Cursor を使うワークスペースがあるときに足してください。
- Antigravity の付随通信（`www.gstatic.com`、`lh3.googleusercontent.com`、`play.googleapis.com`、`antigravity-unleash.goog`: 画像、アバター、テレメトリ、機能フラグ）は意図して外してあります。enforce で Antigravity が動かないときは、Egress の記録に出たホストを足してください。
- 実測で通信を確認したのは一覧で measured と付けたホストだけです。残りはベンダーのドキュメント由来で、enforce ではまだ動かしていません。
- `storage.googleapis.com` はデフォルトに入っていません。誰でもアップロードでき、デフォルトにすると閉じたい管理者が外せなくなるためです。Antigravity（初回の導入と更新）や x64 の Chromium を使うワークスペースがあるときに足してください。
- enforce で入っていないときは、失敗でそれと分かります。設定 › ツールチェーンは「通信ポリシーで遮断」と示し、起動の拒否と Chromium の導入エラーはホストを伝え、この画面は Antigravity が有効のあいだ提案します。
- AWS の egress ゲートウェイでは、接続を開いたあとで判定するため、この拒否がネットワークエラーと表示されることがあります。
- 組み込みのエントリはホスト全体（どのポート・パスも）を許します。Control Plane には、ほかのサービスと共有しないホスト名を付けてください。
- 組み込みのエントリでも、ゲートウェイのそのほかの拒否（ほかのポート、内部アドレス）は外れません。

Control Plane の URL が IPv6 のアドレスのとき（`https://[2001:db8::5]`）は、次のとおりです。

- 小文字・省略形のアドレスとして、角括弧ありとなしの両方でゲートウェイに渡ります。
- ゾーン ID 付き、IPv4 射影・IPv4 互換、ループバック・リンクローカル・マルチキャストのアドレスは許可されず、Control Plane が起動時に警告をログに出します。
- IPv6 で実際に Control Plane まで届くかは、まだ確かめていません。ワークスペースから届くことを確かめてください。
- 自分で足すエントリはホスト名と `.suffix` だけで、IPv6 のアドレスは手では足せません。

### HTTP 以外の宛先を許可する（AWS の egress ゲートウェイだけ）

SSH の git やデータベースは HTTP ではないので、ホストのエントリでは通りません。**TCP ポート**を選び、ホストとポートを入れます。

| 入力 | 例 |
|---|---|
| ホスト | 完全なホスト名か、公開の IPv4 アドレス 1 つ（`git.example.com`・`203.0.113.7`）。ワイルドカードと `.suffix` は使えません。 |
| ポート | 1 つ（`22`）か範囲（`11000-11999`）。範囲は 2048 ポートまで。53、80、443、853、3128 は使えません。 |

- enforce では、TCP のエントリにない宛先は止まります。log-only では通して、遮断候補として記録します。
- 承認すると、すべてのワークスペースからそのホストのそのポートへ、HTTP 以外のアクセスが開きます。ゲートウェイは、そのホストが解決されるアドレスのそのポートだけを通します。
- 宛先側のファイアウォールで、ゲートウェイの egress アドレスを通しておきます。

> [!WARNING]
> **止められた TCP の接続も、最初はつながったように見えます。** ゲートウェイは接続をいったん受けて宛先を読んでから切るので、`nc -z` や `connect()` は成功し、そのあとの読み書きが EOF かリセット（`Connection reset by peer`）で失敗します。
> 「つながった」を「許可された」と読まず、「通信」の記録か、ゲートウェイの `/var/log/squid/af-tcp.log` の `deny` の行で確かめてください。

設定と制約は [外向きの通信をゲートウェイで制御する](../aws-ecs/egress-gateway.ja.md) にあります。

## メンバーの申請を承認する

メンバーが 設定 > 接続 > MCP サーバー（セッションで使う） で登録したサーバーの宛先が許可リストにないと、メンバーはその場で許可を申請できます。

- 申請は「**提案中（要承認）**」に、宛先、理由、申請者の順で並びます。
- **承認**で許可リストに入り、**却下**で退けます。
- デプロイメント管理者が承認または却下するまで、メンバーの画面には「管理者の承認待ち」と出ます。
- TCP の申請には、承認すると何が開くかの注意が添えられます。

## 3. enforce に切り替える

許可リストが固まったら、モードを **enforce**にします。以降、許可リストにない宛先は止まります。

- log-only のうちに、「観測された宛先」の遮断候補をなくしておくと、スムーズに切り替えられます。
- 切り替える前に、監査ログの `egress.dropped` を確かめます（[1. log-only で観測する](#1-log-only-で観測する)）。

## デプロイ形態ごとの制御範囲

Control Plane に `AF_EGRESS_PROXY_ADDR` を設定すると、すべてのワークスペースに `http_proxy`、`https_proxy`、`no_proxy`（と大文字の同名の変数）が渡ります。デフォルトはオフです。
変数に従うプログラムはプロキシを通りますが、**変数を無視するプロセスはそのまま外へ出ます**。

| デプロイ形態と条件 | `enforce` の適用範囲 |
|---|---|
| AWS（`ecs`・`ecs-ec2`）で `00-network` の `EgressRoute=gateway` | 効きます。ワークスペースのルートテーブルが egress ゲートウェイを通り、ほかの出口がありません。 |
| Docker Compose で egress のネットワーク制限を有効にした場合（[下記](#docker-compose-の通信を制限する)） | ワークスペースはプロキシを経由して外部に接続します。外部への直接の経路はありません。プロキシ経由では、ホストの許可がすべてのポートに及びます（[制約](#docker-compose-の通信を制限する)）。 |
| それ以外 | 効きません。プロキシだけを出口に残すネットワークやセキュリティグループのルールは、まだ用意していません。観測して許可リストを育てる段階まで使えます。 |

- egress ゲートウェイは新しく、テスト用のデプロイメントでだけ確かめています。本番ではまだ使っていません（[デプロイ先を選ぶ](../choose.ja.md#aws-の外向きの経路を選ぶ)）。
- ゲートウェイの判定は、クライアントが送る名前（HTTP の Host、TLS の SNI）で行います。そのほかの制約は `SECURITY.md` にあります。
- Control Plane の内部アドレス（`AF_CP_INTERNAL_URL`）は、docker・Kubernetes・ecs・ecs-ec2 でプロキシの対象から外れます。Docker Compose のネットワーク制限を有効にした場合は、プロキシを通ります。
- ecs・ecs-ec2 ではプロキシがリンクローカル宛てを拒むので、タスクとインスタンスのメタデータのアドレス（`169.254.170.2`・`169.254.169.254`）も対象から外れます。

## Docker Compose の通信を制限する

Docker Compose のデプロイメントで、プロキシをワークスペースの唯一の出口にします。
対象は、Linux の rootful Docker で、Control Plane がホストネットワークにある構成です。デフォルトはオフです。

> [!WARNING]
> **ネットワーク制限はデフォルトでオフで、これからも利用者が選んで有効にします。** 有効にすると、既存のデプロイメントの、外への直接の HTTP 以外の接続がすべて止まります。止まっても困らないデプロイメントで試し、設定した 4 行をすぐ削除できるようにしておいてください。Docker Engine 20.10.24 と 28.5.2 で動かして確かめました。違いは下の制約にあります。

| 手順 | 動作 |
|---|---|
| `.env` の 4 変数の設定と `docker compose --profile egress up -d` の実行 | `egress` サービス（プロキシ）が起動し、Control Plane がネットワーク制限を有効化して起動します。 |
| Console からの各ワークスペースの停止と起動 | ネットワークが外への経路なしで作り直され、プロキシが接続されます。 |

ネットワーク制限は、ほかの出口を無くすだけです。プロキシが何を通すかは、これまでどおりモードが決めます。log-only ではすべて通して記録し、[enforce](#3-enforce-に切り替える) で許可リストにない宛先を止めます。
`docker restart` ではネットワークは作り直されません。Console の停止と起動を使います。

```bash
# .env
AF_EGRESS_DOCKER_GATEWAY=af-egress
AF_EGRESS_PROXY_ADDR=af-egress:3128
AF_EGRESS_TOKEN=<openssl rand -hex 32>
COMPOSE_PROFILES=egress
```

| 変数 | 設定値 |
|---|---|
| `AF_EGRESS_DOCKER_GATEWAY` | プロキシのコンテナ名を指定します。設定するとネットワーク制限が有効になります。 |
| `AF_EGRESS_PROXY_ADDR` | 同じ名前とプロキシのポートを指定します。ワークスペースにプロキシ変数として渡ります。名前が違うと Control Plane は起動を拒否します。 |
| `AF_EGRESS_TOKEN` | Control Plane とプロキシが共有するシークレットを指定します。プロキシの報告に使います。 |
| `COMPOSE_PROFILES` | `egress` を指定すると、`docker compose up -d` でプロキシも起動します。同梱の Caddy で HTTPS を終端する場合は `COMPOSE_PROFILES=caddy,egress` にすると、両方のサービスが起動します。 |

### ネットワーク制限と例外

- 外部への直接接続には失敗し、その試行は記録されません。この制限は、ホストのゲートウェイアドレスで待ち受けるサービスへの接続や、明示的にプロキシを使う接続には適用されません。
- プロキシは非 HTTP 通信の `CONNECT` も受け付け、ポートにかかわらずホスト名で判定します。
- `enforce` では、許可されたホストのすべてのポートに接続できます。たとえば、組み込みで許可されている `github.com` に Git over SSH で接続するには、`ProxyCommand nc -X connect -x af-egress:3128 %h %p` を使用できます。
- `log-only` では、すべてのホストとポートへのプロキシ接続を許可します。
- どちらのモードでも、プロキシを使用しないデータベース接続や外部 DNS サーバーへの問い合わせは失敗します。
- Docker Compose の許可リストはホストの全ポートに適用されるため、ポートを個別に許可する必要はありません。AWS の egress ゲートウェイでは、ホストの許可が HTTP(S) に限られ、非 HTTP ポートには [TCP ポートの許可](#http-以外の宛先を許可するaws-の-egress-ゲートウェイだけ)が必要です。
- Docker Engine 20.10.24 では、組み込みリゾルバーが外部 DNS 名の問い合わせを転送します。内部コンテナにはデフォルトルートも存在するため、外部への直接接続は即時エラーではなくタイムアウトになります。ネットワーク制限は引き続き適用されます。
- Docker Engine 28.5.2 では、これらの転送やデフォルトルートは確認されていません。
- プロキシはワークスペースのネットワーク宛ての接続を拒否するので、ワークスペース同士をつなぐことはありません。
- ホスト自身がネットワークのゲートウェイアドレスで待ち受けているものには、引き続き届きます。

> [!WARNING]
> このネットワーク制限を DNS クエリ経由のデータ流出対策として使用しないでください。

### プロキシの運用

| 項目 | 設定と動作 |
|---|---|
| プロキシの報告 | プロキシは `PUBLIC_BASE_URL` へ報告し、モードと許可リストもそこから読みます。`PUBLIC_BASE_URL` の設定が必要です。コンテナから届かない場合は、`AF_EGRESS_INGEST_URL` と `AF_EGRESS_POLICY_URL` に届くアドレスを設定します。 |
| プロキシの更新 | `egress` コンテナを作り直すと、すべてのワークスペースのネットワークから外れます。Control Plane が 30 秒ほどで付け直します。付け直しに成功してもログには記録されません。 |
| モードや許可リストの変更 | プロキシは Control Plane に問い合わせているので、反映まで最大 30 秒かかります。 |
| Control Plane のログ | `docker egress fence:` の行が、見つからない、または接続できないプロキシのコンテナを知らせます。プロキシが利用できない間は、ワークスペースは起動しません。 |
| 無効化 | 4 行を消して `docker compose up -d` を実行し、各ワークスペースを停止して起動します。`af-egress` コンテナは `docker compose stop egress` で停止するまで実行されます。 |

プロキシは、Control Plane に届かない間、最後に受け取ったモードで動きます。起動した直後のプロキシは、`.env` に `AF_EGRESS_ENFORCE=1` がなければ log-only です。

ネットワーク制限を有効にしていて、`AF_EGRESS_PROXY_ADDR` がないか別のホストを指している場合、または Control Plane がホストネットワークにない場合（Mac 用の overlay）、Control Plane は起動を拒否します。

## ログの保持とアーカイブ

egress ゲートウェイが接続を記録する構成（AWS で `EgressRoute=gateway`）では、接続ごとにワークスペースと結び付けた記録も残ります。
画面に出るのはホストごとの件数だけで、接続ごとの記録は `GET /api/admin/egress/events`（super_admin）で読めます。

| 設定 | 効果 |
|---|---|
| `AF_EGRESS_EVENT_RETENTION_DAYS` | 接続ごとの記録を残す日数。デフォルトは 30 日で、`0` にすると消しません。ホストごとの件数は残ります。 |
| `AF_EGRESS_ARCHIVE_URL` | 消す前に、過ぎた日（UTC）ごとの記録を保存する先。`s3://bucket/prefix`、`gs://bucket/prefix`、`file:///dir` のどれかで、デフォルトは空（保存しない）です。 |

保存先の用意は形態ごとに違います。

- **AWS**: データスタックの `EgressArchive` パラメータを使います。
- **GKE**: `deploy/gcp/gke` の `egress_archive = true` で非公開のバケットを作ります（既存のバケットなら `egress_archive_existing_bucket`）。`cp.env` に入れる行は Terraform の出力 `egress_archive_env` にあり、追記ではなく既存の行を置き換えます。
- Control Plane の Google サービスアカウントには、**そのバケットだけ**に `roles/storage.objectCreator` と `roles/storage.objectViewer` を付けます。viewer がないと、書いた日を Control Plane が確かめられず、削除がその日で止まります。
- GKE のバケットの中身は、`egress_archive_retention_days` を指定しない限り期限切れになりません。

## 関連

- [MCP 接続と OAuth を構成する](mcp.ja.md)：MCP サーバーの登録と許可リストの関係
- [MCP サーバーを全員に配る](../../admin/mcp-distribute.ja.md)：テナント管理者の側
- [デプロイ先を選ぶ](../choose.ja.md#aws-の外向きの経路を選ぶ)：AWS の外向きの経路
- [外向きの通信をゲートウェイで制御する](../aws-ecs/egress-gateway.ja.md)：egress ゲートウェイの設定
