---
audience: "Docker Compose（Linux ホスト 1 台、または ec2-single スタックの EC2 1 台）でデプロイメントを新しく立てるデプロイメント管理者と、その人から頼まれて準備する人（ホスト・ネットワーク・DNS・IdP の担当者）"
search_keywords: "事前準備, チェックリスト, チェックシート, 必要なもの, 前提条件, 記入例, .env"
source_of_truth: "`deploy/compose/.env.example`、`deploy/compose/Caddyfile`、`deploy/aws/ec2-single/cfn.yaml`（食い違ったら、このページの誤り）"
---

# Docker Compose のデプロイを準備する

[English](prepare.md) | 日本語

Docker Compose のデプロイに必要なホスト、DNS、ファイアウォール、ID プロバイダーを準備します。移行が必要な設定を確認し、インストール前に `.env` の設定値を揃えます。

`install-compose.sh` は Console のホスト名（D-01）、IdP クライアント（D-04）、サインイン許可リスト（D-05）、最初の管理者（D-06）、プロビジョニング方式（D-07）、`DATA_DIR`（D-10）の入力を求めます。シークレット（D-09）は自動で生成し、`DOCKER_GID` も自動で検出します。

各項目の番号は[デプロイメントの決定事項](../../ref/deploy-decisions.ja.md)に対応します。EC2 1 台にデプロイする場合は、[EC2 の要件](#ec2-1-台にデプロイする場合の要件)も確認してください。設定値が揃ったら、[インストールする](../install.ja.md)を確認し、[Docker Compose で構築する](install.ja.md)の手順でインストーラーを実行します。デプロイ当日にバックアップを設定し、初日から実行できるようにします。

## 前提条件と担当者

先にドメイン（D-01）を決定し、以下のリソースを各担当者に依頼してください。DNS レコード、TLS 証明書、リダイレクト URI はドメイン名に依存します。

| 頼むもの | 頼む相手 | 伝えること | 使う場所 |
|---|---|---|---|
| Docker Engine と `docker compose` が動く Linux ホスト | サーバーの管理者 | 同時に動かすワークスペースの分のメモリ。1 つあたりの上限は `WS_MEMORY`（`.env.example` では `5g`、書かないと `1g`）で、管理者がワークスペースごとに上げることもある。人数ごとの目安は [AWS の費用で選ぶ](../choose.ja.md#aws-の費用で選ぶ) | デプロイメント全体 |
| DNS の A / AAAA レコード | DNS の管理者 | Console の名前（D-01）を、ホストのアドレスに向ける。自前のプロキシを前に置くなら、そのプロキシに向ける | `PUBLIC_DOMAIN` |
| メンバーから届く 443 番と、インターネットから届く 80 番・443 番 | ネットワークの管理者 | メンバーはどの場合も HTTPS で Console に来る。同梱の Caddy と Let's Encrypt を使うなら、証明書を取るために、デフォルトの手順では 80 番と 443 番もインターネットに開ける。`tls internal` や自前のプロキシ（D-02）なら、メンバーからの経路だけでよい | `Caddyfile` |
| サインインに使う IdP のクライアント | IdP の管理者 | リダイレクト URI `https://<Console の名前>/oauth2/callback`。IdP ごとにほかに伝えることは [サインインの方法を設定する](../signin/overview.ja.md) | `.env` の IdP の項目 |
| ホストから外への通信 | ネットワークの管理者 | イメージのレジストリ（デフォルトは `ghcr.io`、またはミラー）と、エージェントが使うサービス。外へまったく出られないなら [閉じたネットワークにインストールする](../run/air-gapped.ja.md) | `REGISTRY` |
| ホストのアドレスの許可（相手側に許可リストがあるとき） | 社内のファイアウォールや SaaS の管理者 | ホストの外向きのアドレス（D-13） | 構築の前 |
| バックアップの置き場所 | ストレージの管理者 | 別のボリュームかリモートのストレージ。アーカイブにはメンバーの Claude のサインイン情報が平文で入るため、読める人を絞る（[アーカイブに入るもの](../run/backup-restore.ja.md#バックアップの対象)） | `backup.sh` の `OUT_DIR` |
| キーの保管庫 | パスワード保管庫やシークレットマネージャーの担当者 | データやバックアップとは別の場所 | `AF_MASTER_KEY` |

## 移行が必要な設定

| もの | 変えるとどうなるか |
|---|---|
| `AF_MASTER_KEY`（D-09） | 失うと、保存した認証情報を復号できなくなります。バックアップの復元にも同じキーが必要です。 |
| `DATA_DIR` の絶対パス（D-10） | Control Plane コンテナ内外で同じ絶対パスを使用し、`/tmp` の下は避けます。復元にはディレクトリの末尾名が必要です。パスを変更する場合はデータを移行します（[あとから変更しにくい設定](../choose.ja.md#あとから変更しにくい設定)） |
| 上げたあとの版（D-14） | ダウングレードには対応していません。以前の状態に戻すには、アップグレード前のバックアップから復元します。 |

## 設定チェックリスト

### ホスト

- [ ] ホストの大きさと、ワークスペース 1 つあたりのメモリのデフォルトの上限（`WS_MEMORY`）。管理者がワークスペースごとに設定できる量に上限を設定するなら `AF_MAX_WORKSPACE_MEM`
- [ ] ホストの docker グループの `DOCKER_GID`（`getent group docker | cut -d: -f3`。ヘルパーが埋めます）。違うと、docker ソケットで permission denied になる
- [ ] ホストを操作できる人。Control Plane は Docker ソケットを通じてホストの root と同等になる（[compose のホストを守る](../secure/controls.ja.md#compose-のホストを守る)）

### DNS と TLS

- [ ] D-01 Console の名前（`PUBLIC_DOMAIN` と、`https://<PUBLIC_DOMAIN>` にする `PUBLIC_BASE_URL`）
- [ ] D-02 証明書の取り方。Let's Encrypt（デフォルト）、閉じたネットワークなら `tls internal`、または自前のプロキシで終端する（[`tls internal` を使うか](../install-decisions.ja.md#tls-証明書の選択肢)）。同梱の Caddy なら `.env` に `COMPOSE_PROFILES=caddy` を残す。自前のプロキシなら `COMPOSE_PROFILES=` にすると Control Plane だけが起動する（[自前のプロキシを前に置いているとき](../run/backup-restore.ja.md#外部リバースプロキシを使う場合)）
- [ ] D-12 プレビュー用サブドメイン（`AF_PREVIEW_DOMAIN`）
  - ワイルドカード DNS レコードと証明書を用意します。TLS の終端は `*.<AF_PREVIEW_DOMAIN>` を受け付け、元の `Host` ヘッダーを Control Plane に転送するように設定します。
  - 同梱の `Caddyfile` は Console のホスト名のみを扱い、ワイルドカード証明書は発行しません。[プレビュー用ドメインを別のドメインに置く](../secure/controls.ja.md#プレビュー用ドメインを別のドメインに置く)を参照してください。

### サインイン

- [ ] D-03 `AUTH`: Control Plane が認証する場合は `oauth`、認証ゲートウェイを使用する場合は `proxy`。Control Plane にデフォルト値はなく、`.env.example` は `oauth`
  - SAML のみ対応の IdP には、認証ゲートウェイを配置して `proxy` を使用します。
  - `proxy` では Control Plane が `AUTH_EMAIL_HEADER` で指定したメールアドレスヘッダーを信頼します。アクセス経路をゲートウェイに限定し、ゲートウェイでヘッダーを設定します。
  - DNS はゲートウェイに向け、同梱の Caddy への外部からの直接アクセスを遮断します。
- [ ] D-04 使う IdP。Google（`GOOGLE_OAUTH_CLIENT_ID`・`_SECRET`）、OIDC の IdP（`AF_OIDC_PROVIDERS` と `AF_OIDC_<ID>_*`。いくつでも）、GitHub（`AF_GITHUB_ALLOWED_ORGS`・`GITHUB_OAUTH_CLIENT_ID`・`_SECRET`・`AF_GITHUB_ALLOWED_DOMAINS`）。項目は [インストールする](../install.ja.md#3-サインインの-idp-を設定する) の手順 3 にある
- [ ] D-05 サインインを許すアドレスとドメイン（`AF_OAUTH_ALLOWED_EMAILS`・`AF_OAUTH_ALLOWED_DOMAINS`・`AF_OAUTH_ALLOWED_EMAILS_FILE`）
- [ ] D-06 最初のデプロイメント管理者（`SUPER_ADMIN_EMAILS`）
- [ ] D-07 名簿にない人を入れるか（`AF_PROVISION`。`.env.example` には `invite` が入っている）
- [ ] D-08 テナントを分けるか（構築したあと、Console の **管理**で）

### データとキー

- [ ] D-09 `AF_MASTER_KEY` と `AF_COOKIE_SECRET`（それぞれ 32 バイト以上の乱数。ヘルパーが生成し、マスターキーを 1 度だけ表示します）。`AF_MASTER_KEY` を保管庫に入れる
- [ ] D-10 `DATA_DIR`（デフォルトは `/srv/agent-fleet/data`）。所有者は UID 1000（ヘルパーが作ります。`sudo` はこのディレクトリの作成時のみ使用します）。データベース、メンバー全員のホーム、Caddy の証明書が入る
- [ ] D-11 `backup.sh` をいつ動かすか、どこに書くか（`OUT_DIR`）、何世代残すか（`KEEP`、デフォルトは 7）。アーカイブを作るあいだ Control Plane が止まり、ホームが大きいほど長くなる。ワークスペースは動き続ける（[バックアップを取る](../run/backup-restore.ja.md#バックアップを取る)）

### 外向きの通信

- [ ] D-13 ワークスペースの外向きの通信を記録・制限するか。ワークスペースはホストのアドレスから出る。プロキシだけを出口にするなら柵を有効にする（`.env` に 4 行。デフォルトは無効。[Docker Compose でワークスペースを柵で囲う](../secure/egress.ja.md#docker-compose-の通信を制限する)）

### イメージ

- [ ] D-14 公開イメージ（`REGISTRY`・`VERSION`・`WS_IMAGE` はリリースのバンドルのまま。ヘルパーが取得します）か、開発者向けにソースからビルドするか。レジストリに届かないなら tar で持ち込む（[閉じたネットワークにインストールする](../run/air-gapped.ja.md)）

## デプロイ当日の確認事項

1. ヘルパー（[公開リリースから始める](install.ja.md#1-公開リリースから始める)）か、[同じ手順を手作業で](install.ja.md#手動インストール)実行します。終わると Control Plane が動いた状態で次に進めます。
2. ホストで `curl -s http://127.0.0.1:8099/healthz` が `ok` を返すこと、`https://<PUBLIC_DOMAIN>` に `SUPER_ADMIN_EMAILS` のアカウントでサインインできることを確かめます。
3. ワークスペースを 1 つ起動します。`WS_IMAGE` を先に `docker pull` しておくと、最初の人が数分待たずに済みます。
4. バックアップを cron に入れて一度動かし（自前のプロキシなら [自前のプロキシを前に置いているとき](../run/backup-restore.ja.md#外部リバースプロキシを使う場合) のコマンドで）、[バックアップを確かめる](../run/backup-restore.ja.md#バックアップを検証する) のとおりに確かめます。
5. `.env` の控えを、データとバックアップとは別の場所に置きます。ec2-single ではインスタンスの外に置きます（`.env` は、出荷時のように `DATA_DIR` の外にある限りバックアップに入りません）。中のシークレットは保管庫に入れます。
6. ホストの外向きのアドレスを調べ、許可リストを管理する人に渡します。

## EC2 1 台にデプロイする場合の要件

ec2-single のスタックは、インスタンス、データボリューム、Elastic IP、Route 53 の A レコード、インスタンスロールを作ります。その上で同じ Docker Compose を動かします（[EC2 1 台に構築する](../aws-ec2-single.ja.md)）。CloudShell のインストーラは compose の質問を自分で尋ね、シークレットを生成して SSM に置きます。手で使うときは `.env` を自分で書きます。上の compose の項目に加えて、次を準備します。

| 前提条件 | 詳細 |
|---|---|
| 権限 | AWS CLI と、EC2、Route 53、IAM インスタンスロール、CloudFormation をデプロイし、AMI を示す SSM パラメータを読み取る IAM 権限が必要です。インストーラーは SSM パラメータを書き込み、Run Command を送信します。インポート済みのキーペアを削除するには、SSM の権限も必要です（[キーペアが消えずに `DELETE_FAILED` になるとき](../aws-ec2-single.ja.md#インポートしたキーペアの-deletefailed-を解消する)）。 |
| デフォルトの VPC | テンプレートは VPC を指定しないため、インスタンスはリージョンのデフォルト VPC に配置されます。 |
| SSH の鍵（`PublicKey`）、任意 | ローカルで鍵を生成し、公開鍵のみをスタックに指定します。鍵を指定しない場合は Session Manager を使用します。 |
| ゾーン（`HostedZoneName`） | `Fqdn` を含む既存の Route 53 パブリックホストゾーンを指定します。`example.com.` のように末尾にドットを付けます。スタックはこのゾーンに A レコードを書き込みます。公開 DNS が別のゾーンに委任されている場合は、そのゾーンにも A レコードを追加します（[DNS の委任](../aws-ec2-single.ja.md#dns-の委任)）。 |
| ビルドするマシン（手で使うときだけ） | Docker をインストールした x86_64（amd64）マシンを使用します。インスタンスは amd64 なので、Apple Silicon Mac でビルドしたイメージは実行できません。 |
| SSH できる人（`SSHLocation`） | 接続元 IP を `<IP>/32` の形式で指定します。デフォルトは `0.0.0.0/0` です。 |
| 大きさ（`InstanceType`・`VolumeSizeGb`・`DataVolumeSizeGb`） | デフォルトでは `t3.large`、30 GB のルートボリューム、50 GB のデータボリュームを使用します。`t3.medium` では `WS_MEMORY` を下げます（例: `2g`。[メモリ容量が小さいインスタンス](../aws-ec2-single.ja.md#メモリ容量が小さいインスタンス)）。`DATA_DIR` はデータボリュームに配置されます。 |
| `Persistence` | `retain`（デフォルト）はインスタンスやスタックを削除してもデータボリュームを保持します。`delete` はデータボリュームを同時に削除します。 |

ec2-single では、次もあとから変えられません。

- **スタックを消すとインスタンスも消えます。** `Persistence=delete` ならデータボリュームも消え、`retain` なら外れた状態で残ります。どちらでもバックアップはインスタンスの外に置きます（D-11）。Elastic IP もスタックと一緒に消えるため、作り直すと外向きのアドレスが変わります。
- **スタックを更新すると、インスタンスが置き換わることがあります。** 更新のたびに AMI を引き直し、新しい AMI ならインスタンスが置き換わるため、スタックポリシーがその更新を拒否します。アップグレードはスタックを更新しないインストーラの再実行で行い、スタックを更新する前にはバックアップを取ります（[インスタンスのメタデータを守る](../aws-ec2-single.ja.md#インスタンスのメタデータを守る)）。

## 設定例

次の例を参考に、決定した設定値を記録します。

| 番号・項目 | 場所 | 変数 | 例 |
|---|---|---|---|
| D-01 Console の名前 | `.env` | `PUBLIC_DOMAIN` / `PUBLIC_BASE_URL` | `af.example.com` / `https://af.example.com` |
| D-02 証明書 | `COMPOSE_PROFILES`、`Caddyfile` | | Let's Encrypt（同梱のまま） |
| ホスト | `.env` | `DOCKER_GID` / `WS_MEMORY` | `<getent group docker の値>` / `5g`（デフォルト） |
| D-03 サインイン | `.env` | `AUTH` | `oauth` |
| D-04 IdP | `.env` | `AF_OIDC_PROVIDERS` / `AF_OIDC_ENTRA_ISSUER` / `AF_OIDC_ENTRA_CLIENT_ID` / `AF_OIDC_ENTRA_TRUST` | `entra` / `https://login.microsoftonline.com/<テナントの GUID>/v2.0` / `<アプリケーション ID>` / `issuer` |
| D-05 許可 | `.env` | `AF_OAUTH_ALLOWED_DOMAINS` | `example.co.jp` |
| D-06 管理者 | `.env` | `SUPER_ADMIN_EMAILS` | `admin@example.co.jp` |
| D-07 入れ方 | `.env` | `AF_PROVISION` | `invite` |
| D-10 データ | `.env` | `DATA_DIR` | `/srv/agent-fleet/data`（デフォルト） |
| D-11 バックアップ | cron | `OUT_DIR` / `KEEP` | `/mnt/backups` / `14` |
| D-12 プレビュー | `.env` | `AF_PREVIEW_DOMAIN` | 空（使わない） |
| D-13 柵 | `.env` | `AF_EGRESS_DOCKER_GATEWAY` | 空（無効） |
| D-14 版 | `.env` | `REGISTRY` / `VERSION` / `WS_IMAGE` | `ghcr.io/k-k1/agent-fleet` / `<リリースの版>` / `ghcr.io/k-k1/agent-fleet/workspace:<リリースの版>` |
| D-09 シークレット | `.env` | `AF_MASTER_KEY` / `AF_COOKIE_SECRET` / `AF_OIDC_ENTRA_CLIENT_SECRET` | 生成した値（このページには書かない）。控えを入れた保管庫: `<保管庫の名前>` |

## 関連

- [インストールする](../install.ja.md)
- [Docker Compose で構築する](install.ja.md)
- [EC2 1 台に構築する](../aws-ec2-single.ja.md)
- [デプロイメントで決めること](../../ref/deploy-decisions.ja.md)
- [デプロイ先を選ぶ](../choose.ja.md)
