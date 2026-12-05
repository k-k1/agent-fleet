---
audience: "Docker Compose（Linux ホスト 1 台、または ec2-single スタックの EC2 1 台）で配備を新しく立てる配備管理者と、その人から頼まれて準備する人（ホスト・ネットワーク・DNS・IdP の担当者）"
search_keywords: "事前準備, チェックリスト, チェックシート, 必要なもの, 前提条件, 記入例, .env"
source_of_truth: "`deploy/compose/.env.example`、`deploy/compose/Caddyfile`、`deploy/aws/ec2-single/cfn.yaml`（食い違ったら、このページの誤り）"
---

# Docker Compose での配備を準備する

[English](prepare.md) | 日本語

Docker Compose で Agent Fleet を立てる前に、ほかの人に頼むもの、あとから変えられないもの、決めることを 1 ページで確かめます。
すべて埋まったら、[インストールする](../install.ja.md) と [Docker Compose で構築する](install.ja.md) のコマンドに進みます。構築は `install-compose.sh` ヘルパーから始まります。
ヘルパーがたずねるのは、Console の名前（D-01）、IdP のクライアント（D-04）、サインインを許す相手（D-05）、最初の管理者（D-06）、受け入れの方針（D-07）、`DATA_DIR`（D-10）です。シークレット（D-09）の生成と `DOCKER_GID` の確認はヘルパーが行います。実行する前に、これらの答えを手元に揃えておきます。EC2 1 台で立てるときは、下の [EC2 1 台で立てるとき](#ec2-1-台で立てるとき) もあわせて読みます。

## 全体像

| やること | 起きること |
|---|---|
| ドメインを決め、ほかの人に準備を頼む | 構築の日までに、ホスト・DNS・開けるポート・IdP のクライアントがそろう |
| あとから変えられないものを先に決める | 作り直しが要らなくなる |
| チェックリストを埋める | `.env` に入れる値がそろう |
| 構築した日にしかできないことを、その日にする | 初日からバックアップが取られる |

項目の番号（D-01 など）は [配備で決めること](../../ref/deploy-decisions.ja.md) の番号です。選び方はそこからたどれます。

## 先に頼んでおくもの

ほかの人の作業が要り、時間がかかるものです。DNS のレコード、証明書、リダイレクト URI はドメインから決まるため、**ドメイン（D-01）が決まってから**頼みます。

| 頼むもの | 頼む相手 | 伝えること | 使う場所 |
|---|---|---|---|
| Docker Engine と `docker compose` が動く Linux ホスト | サーバーの管理者 | 同時に動かすワークスペースの分のメモリ。1 つあたりの上限は `WS_MEMORY`（`.env.example` では `5g`、書かないと `1g`）で、管理者がワークスペースごとに上げることもある。人数ごとの目安は [AWS の費用で選ぶ](../choose.ja.md#aws-の費用で選ぶ) | 配備全体 |
| DNS の A / AAAA レコード | DNS の管理者 | Console の名前（D-01）を、ホストのアドレスに向ける。自前のプロキシを前に置くなら、そのプロキシに向ける | `PUBLIC_DOMAIN` |
| メンバーから届く 443 番と、インターネットから届く 80 番・443 番 | ネットワークの管理者 | メンバーはどの場合も HTTPS で Console に来る。同梱の Caddy と Let's Encrypt を使うなら、証明書を取るために、既定の手順では 80 番と 443 番もインターネットに開ける。`tls internal` や自前のプロキシ（D-02）なら、メンバーからの経路だけでよい | `Caddyfile` |
| サインインに使う IdP のクライアント | IdP の管理者 | リダイレクト URI `https://<Console の名前>/oauth2/callback`。IdP ごとにほかに伝えることは [サインインの方法を設定する](../signin/overview.ja.md) | `.env` の IdP の項目 |
| ホストから外への通信 | ネットワークの管理者 | イメージのレジストリ（既定は `ghcr.io`、またはミラー）と、エージェントが使うサービス。外へまったく出られないなら [閉じたネットワークにインストールする](../run/air-gapped.ja.md) | `REGISTRY` |
| ホストのアドレスの許可（相手側に許可リストがあるとき） | 社内のファイアウォールや SaaS の管理者 | ホストの外向きのアドレス（D-13） | 構築の前 |
| バックアップの置き場所 | ストレージの管理者 | 別のボリュームかリモートのストレージ。アーカイブにはメンバーの Claude のサインイン情報が平文で入るため、読める人を絞る（[アーカイブに入るもの](../run/backup-restore.ja.md#アーカイブに入るもの)） | `backup.sh` の `OUT_DIR` |
| キーの保管庫 | パスワード保管庫やシークレットマネージャーの担当者 | データやバックアップとは別の場所 | `AF_MASTER_KEY` |

## あとから変えられないもの

| もの | 変えるとどうなるか |
|---|---|
| `AF_MASTER_KEY`（D-09） | 失うと、そのキーで暗号化して保存した認証情報が読めなくなる。バックアップから戻すときも同じキーが要る |
| `DATA_DIR` の絶対パス（D-10） | Control Plane のコンテナの中と外で同じパスにし、`/tmp` の下には置かない。復元は最後のディレクトリ名に依存するため、動かすのは設定の変更ではなく手順になる（[あとから変更しにくい設定](../choose.ja.md#あとから変更しにくい設定)） |
| 上げたあとの版（D-14） | ダウングレードはない。戻すには、上げる前に取ったバックアップから復元する |

## 決めること

### ホスト

- [ ] ホストの大きさと、ワークスペース 1 つあたりのメモリの既定の上限（`WS_MEMORY`）。管理者がワークスペースごとに設定できる量に天井を付けるなら `AF_MAX_WORKSPACE_MEM`
- [ ] ホストの docker グループの `DOCKER_GID`（`getent group docker | cut -d: -f3`。ヘルパーが埋めます）。違うと、docker ソケットで permission denied になる
- [ ] ホストを操作できる人。Control Plane は Docker ソケットを通じてホストの root と同等になる（[compose のホストを守る](../secure/controls.ja.md#compose-のホストを守る)）

### 名前と入口

- [ ] D-01 Console の名前（`PUBLIC_DOMAIN` と、`https://<PUBLIC_DOMAIN>` にする `PUBLIC_BASE_URL`）
- [ ] D-02 証明書の取り方。Let's Encrypt（既定）、閉じたネットワークなら `tls internal`、または自前のプロキシで終端する（[`tls internal` を使うか](../install-decisions.ja.md#tls-internal-を使うか)）。自前のプロキシにすると `caddy` サービスを外すため、`backup.sh` は Control Plane だけを止める（[自前のプロキシを前に置いているとき](../run/backup-restore.ja.md#自前のプロキシを前に置いているとき)）
- [ ] D-12 プレビュー用サブドメインを使うか（`AF_PREVIEW_DOMAIN`）。ワイルドカードの DNS レコードと証明書に加えて、`*.<AF_PREVIEW_DOMAIN>` を受けて元の `Host` のまま Control Plane に渡す TLS の終端も自分で用意する。同梱の `Caddyfile` は Console の名前しか受けず、ワイルドカードの証明書も発行しない（[プレビュー用ドメインを別のドメインに置く](../secure/controls.ja.md#プレビュー用ドメインを別のドメインに置く)）

### サインイン

- [ ] D-03 `AUTH`。`oauth`（Control Plane がサインインさせる）か `proxy`（前段の認証ゲートウェイ）。既定はなく、`.env.example` には `oauth` が入っている。SAML しか話さない IdP は、ゲートウェイの後ろに置いて `proxy` にする。`proxy` では Control Plane がメールアドレスのヘッダー（`AUTH_EMAIL_HEADER`）を信じるため、ゲートウェイを唯一の経路にし、そのヘッダーをゲートウェイ自身が設定する。DNS はゲートウェイに向け、同梱の Caddy に外から届くままにしない
- [ ] D-04 使う IdP。Google（`GOOGLE_OAUTH_CLIENT_ID`・`_SECRET`）、OIDC の IdP（`AF_OIDC_PROVIDERS` と `AF_OIDC_<ID>_*`。いくつでも）、GitHub（`AF_GITHUB_ALLOWED_ORGS`・`GITHUB_OAUTH_CLIENT_ID`・`_SECRET`・`AF_GITHUB_ALLOWED_DOMAINS`）。項目は [インストールする](../install.ja.md#3-サインインの-idp-を設定する) の手順 3 にある
- [ ] D-05 サインインを許すアドレスとドメイン（`AF_OAUTH_ALLOWED_EMAILS`・`AF_OAUTH_ALLOWED_DOMAINS`・`AF_OAUTH_ALLOWED_EMAILS_FILE`）
- [ ] D-06 最初の配備管理者（`SUPER_ADMIN_EMAILS`）
- [ ] D-07 名簿にない人を入れるか（`AF_PROVISION`。`.env.example` には `invite` が入っている）
- [ ] D-08 テナントを分けるか（構築したあと、Console の **管理**で）

### データとキー

- [ ] D-09 `AF_MASTER_KEY` と `AF_COOKIE_SECRET`（それぞれ 32 バイト以上の乱数。ヘルパーが生成し、マスターキーを 1 度だけ表示します）。`AF_MASTER_KEY` を保管庫に入れる
- [ ] D-10 `DATA_DIR`（既定は `/srv/agent-fleet/data`）。持ち主は uid 1000（ヘルパーが作ります。`sudo` を使うのはこのディレクトリだけ）。データベース、メンバー全員のホーム、Caddy の証明書が入る
- [ ] D-11 `backup.sh` をいつ動かすか、どこに書くか（`OUT_DIR`）、何世代残すか（`KEEP`、既定は 7）。アーカイブを作るあいだ Control Plane が止まり、ホームが大きいほど長くなる。ワークスペースは動き続ける（[バックアップを取る](../run/backup-restore.ja.md#バックアップを取る)）

### 外向きの通信

- [ ] D-13 ワークスペースの外向きの通信を記録・制限するか。ワークスペースはホストのアドレスから出る。プロキシだけを出口にするなら柵を有効にする（`.env` に 4 行。既定は無効。[Docker Compose でワークスペースを柵で囲う](../secure/egress.ja.md#docker-compose-でワークスペースを柵で囲う)）

### イメージ

- [ ] D-14 公開イメージ（`REGISTRY`・`VERSION`・`WS_IMAGE` はリリースのバンドルのまま。ヘルパーが取得します）か、開発者向けにソースからビルドするか。レジストリに届かないなら tar で持ち込む（[閉じたネットワークにインストールする](../run/air-gapped.ja.md)）

## 構築した日にすること

1. ヘルパー（[公開リリースから始める](install.ja.md#1-公開リリースから始める)）か、[同じ手順を手作業で](install.ja.md#同じ手順を手作業で)実行します。終わると Control Plane が動いた状態で次に進めます。
2. ホストで `curl -s http://127.0.0.1:8099/healthz` が `ok` を返すこと、`https://<PUBLIC_DOMAIN>` に `SUPER_ADMIN_EMAILS` のアカウントでサインインできることを確かめます。
3. ワークスペースを 1 つ起動します。`WS_IMAGE` を先に `docker pull` しておくと、最初の人が数分待たずに済みます。
4. バックアップを cron に入れて一度動かし（自前のプロキシなら [自前のプロキシを前に置いているとき](../run/backup-restore.ja.md#自前のプロキシを前に置いているとき) のコマンドで）、[バックアップを確かめる](../run/backup-restore.ja.md#バックアップを確かめる) のとおりに確かめます。
5. `.env` の控えを、データとバックアップとは別の場所に置きます。ec2-single ではインスタンスの外に置きます（`.env` は、出荷時のように `DATA_DIR` の外にある限りバックアップに入りません）。中のシークレットは保管庫に入れます。
6. ホストの外向きのアドレスを調べ、許可リストを管理する人に渡します。

## EC2 1 台で立てるとき

ec2-single のスタックは、インスタンス、データボリューム、Elastic IP、Route 53 の A レコード、インスタンスロールを作ります。その上で同じ Docker Compose を動かします（[EC2 1 台に構築する](../aws-ec2-single.ja.md)）。CloudShell のインストーラは compose の質問を自分で尋ね、シークレットを生成して SSM に置きます。手で使うときは `.env` を自分で書きます。上の compose の項目に加えて、次を準備します。

| もの | 準備すること |
|---|---|
| 権限 | AWS CLI と、EC2・Route 53・IAM（インスタンスロール）・CloudFormation をデプロイし、AMI を示す SSM パラメータを読める IAM の権限。インストーラは SSM パラメータを書き、Run Command も送る。取り込んだキーペアを消すときも SSM の権限が要る（[キーペアが消えずに `DELETE_FAILED` になるとき](../aws-ec2-single.ja.md#キーペアが消えずに-deletefailed-になるとき)） |
| 既定の VPC | テンプレートは VPC を指定しないため、インスタンスはリージョンの既定の VPC に入る |
| SSH の鍵（`PublicKey`）、任意 | 自分のマシンで作る。スタックに入れるのは公開鍵だけ。無ければ Session Manager で入る |
| ゾーン（`HostedZoneName`） | `Fqdn` を含む既存の Route 53 のパブリックホストゾーン。末尾にドットを付ける（`example.com.`）。スタックはいつもここに A レコードを書く。ドメインの公開 DNS がほかに委任されているなら、実際に引かれるレコードもそちらに足す（[DNS の注意](../aws-ec2-single.ja.md#dns-の注意)） |
| ビルドするマシン（手で使うときだけ） | Docker が入った x86_64（amd64）のマシン。インスタンスは amd64 なので、Apple Silicon の Mac でビルドしたイメージは動かない |
| SSH できる人（`SSHLocation`） | 自分の `<IP>/32`。既定は `0.0.0.0/0` |
| 大きさ（`InstanceType`・`VolumeSizeGb`・`DataVolumeSizeGb`） | 既定は `t3.large`、30 GB のルートボリューム、50 GB のデータボリューム。`t3.medium` なら `WS_MEMORY` を下げる（例: `2g`。[メモリの小さいインスタンス](../aws-ec2-single.ja.md#メモリの小さいインスタンス)）。`DATA_DIR` はデータボリュームに置かれる |
| `Persistence` | `retain`（既定）ならインスタンスやスタックが消えてもデータボリュームを残す。`delete` なら一緒に消す |

ec2-single では、次もあとから変えられません。

- **スタックを消すとインスタンスも消えます。** `Persistence=delete` ならデータボリュームも消え、`retain` なら外れた状態で残ります。どちらでもバックアップはインスタンスの外に置きます（D-11）。Elastic IP もスタックと一緒に消えるため、作り直すと外向きのアドレスが変わります。
- **スタックを更新すると、インスタンスが置き換わることがあります。** 更新のたびに AMI を引き直し、新しい AMI ならインスタンスが置き換わるため、スタックポリシーがその更新を断ります。アップグレードはスタックを更新しないインストーラの再実行で行い、スタックを更新する前にはバックアップを取ります（[インスタンスのメタデータを守る](../aws-ec2-single.ja.md#インスタンスのメタデータを守る)）。

## 記入例

架空の値で埋めた例です。決めたことを、この形で書き残します。

| 番号・項目 | 場所 | 変数 | 例 |
|---|---|---|---|
| D-01 Console の名前 | `.env` | `PUBLIC_DOMAIN` / `PUBLIC_BASE_URL` | `af.example.com` / `https://af.example.com` |
| D-02 証明書 | `Caddyfile` | | Let's Encrypt（同梱のまま） |
| ホスト | `.env` | `DOCKER_GID` / `WS_MEMORY` | `<getent group docker の値>` / `5g`（既定） |
| D-03 サインイン | `.env` | `AUTH` | `oauth` |
| D-04 IdP | `.env` | `AF_OIDC_PROVIDERS` / `AF_OIDC_ENTRA_ISSUER` / `AF_OIDC_ENTRA_CLIENT_ID` / `AF_OIDC_ENTRA_TRUST` | `entra` / `https://login.microsoftonline.com/<テナントの GUID>/v2.0` / `<アプリケーション ID>` / `issuer` |
| D-05 許可 | `.env` | `AF_OAUTH_ALLOWED_DOMAINS` | `example.co.jp` |
| D-06 管理者 | `.env` | `SUPER_ADMIN_EMAILS` | `admin@example.co.jp` |
| D-07 入れ方 | `.env` | `AF_PROVISION` | `invite` |
| D-10 データ | `.env` | `DATA_DIR` | `/srv/agent-fleet/data`（既定） |
| D-11 バックアップ | cron | `OUT_DIR` / `KEEP` | `/mnt/backups` / `14` |
| D-12 プレビュー | `.env` | `AF_PREVIEW_DOMAIN` | 空（使わない） |
| D-13 柵 | `.env` | `AF_EGRESS_DOCKER_GATEWAY` | 空（無効） |
| D-14 版 | `.env` | `REGISTRY` / `VERSION` / `WS_IMAGE` | `ghcr.io/k-k1/agent-fleet` / `<リリースの版>` / `ghcr.io/k-k1/agent-fleet/workspace:<リリースの版>` |
| D-09 シークレット | `.env` | `AF_MASTER_KEY` / `AF_COOKIE_SECRET` / `AF_OIDC_ENTRA_CLIENT_SECRET` | 生成した値（このページには書かない）。控えを入れた保管庫: `<保管庫の名前>` |

## 関連

- [インストールする](../install.ja.md)
- [Docker Compose で構築する](install.ja.md)
- [EC2 1 台に構築する](../aws-ec2-single.ja.md)
- [配備で決めること](../../ref/deploy-decisions.ja.md)
- [デプロイ先を選ぶ](../choose.ja.md)
