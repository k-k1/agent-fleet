---
audience: "配備を新しく立てる人（運用担当・配備管理者）と、その人から頼まれて準備する人"
search_keywords: "準備, 事前準備, チェックリスト, チェックシート, 必要なもの, 前提条件"
source_of_truth: "設定先の名前は `deploy/compose/.env.example`、`deploy/aws/ecs/cfn/*.yaml`、`deploy/gcp/gke/variables.tf` と `deploy/kubernetes/overlays/gke/cp.env`（食い違ったら、このページの誤り）"
---

# 配備で決めること — どの形態でも共通の一覧

[English](deploy-decisions.md) | 日本語

配備を立てる前に決めることを、どの形態にも共通の番号（D-01 など）で並べた表です。
形態ごとの準備のページ（[Docker Compose での配備を準備する](../operate/compose/prepare.ja.md)、[ECS への配備を準備する](../operate/aws-ecs/prepare.ja.md)、[Kubernetes への配備を準備する](../operate/kubernetes/prepare.ja.md)）は、この番号で項目を指します。
選び方の理由は各行の「詳しく」のページにあり、この表には書きません。

## あとから変えられるか

| 印 | 意味 |
|---|---|
| ○ | あとから変えられる（IdP など、相手側の作業が要ることはある） |
| △ | 変えられるが、ほかの人への連絡や作り直しが付いてくる |
| × | 変えられない。変えるなら配備を作り直す。失うと取り戻せないものもここ |

## 決めること

| 番号 | 決めること | 選択肢と既定 | あとから | 詳しく |
|---|---|---|:--:|---|
| D-01 | Console のドメインと、その DNS をどこで管理するか | 名前 1 つ。公開 DNS で引ける名前（閉域の compose で `tls internal` なら社内の DNS でよい） | △ | [インストールする](../operate/install.ja.md)、[サインインの方法を設定する](../operate/signin/overview.ja.md#リダイレクト-uri-を登録する) |
| D-02 | 証明書をどう取るか | 公開 CA から自動（既定）。compose では自己署名（`tls internal`、公開 DNS は要らない）や前段のプロキシで終端も選べる | ○ | [`tls internal` を使うか](../operate/install-decisions.ja.md#tls-internal-を使うか) |
| D-03 | サインインを誰がするか | Control Plane 自身（`oauth`、推奨）。compose では前段の認証ゲートウェイ（`proxy`）も選べる | ○ | [インストールする](../operate/install.ja.md) |
| D-04 | どの IdP を使うか、そのクライアントを誰が作るか | Google、OIDC（Entra ID・Okta・Keycloak・Auth0・Cognito・GitLab）、GitHub。いくつでも | ○ | [サインインの方法を設定する](../operate/signin/overview.ja.md) |
| D-05 | サインインを許すメールアドレスとドメイン | 新しい配備で、最初の配備管理者が使うサインインの方法で、その人が通ること。メールの許可リストが全部空で誰も招待されていなければ、Google と OIDC では最初の配備管理者も入れない（GitHub は許可した組織で決まる） | ○ | [インストールする](../operate/install.ja.md) |
| D-06 | 最初の配備管理者 | メールアドレス | ○ | [インストールする](../operate/install.ja.md) |
| D-07 | 名簿にもテナントの自動参加ドメインにもない人を入れるか | `invite`（入れない）、`auto`（許可リストを通れば既定のテナントに入る） | ○ | [`AF_PROVISION` を `invite` にするか `auto` にするか](../operate/install-decisions.ja.md#afprovision-を-invite-にするか-auto-にするか) |
| D-08 | テナントを分けるか | 1 つ（既定）、複数 | ○ | [テナントを 1 つにするか、分けるか](../operate/install-decisions.ja.md#テナントを-1-つにするか分けるか) |
| D-09 | `AF_MASTER_KEY` を生成し、控えをどこに保管するか | データとは別の保管庫（パスワード保管庫・シークレットマネージャー）。保管庫は移せるが、キーの値は変えられず、失うと戻らない | × | [配備のキーを扱う](../operate/secure/deployment-keys.ja.md) |
| D-10 | データをどこに置き、配備を消したときに残すか | 形態ごとに違う（下の表） | 形態による | 下の表の各欄 |
| D-11 | バックアップをどう取るか | 形態ごとに違う（下の表） | ○ | 下の表の各欄 |
| D-12 | プレビュー用サブドメインを使うか、どのドメインに置くか | 使わない（既定）、Console とは別の登録ドメイン（推奨）、Console の兄弟 | △ | [プレビュー用ドメインを別のドメインに置く](../operate/secure/controls.ja.md#プレビュー用ドメインを別のドメインに置く) |
| D-13 | 外向きの通信をどのアドレスから出すか、記録・制限するか | 形態ごとに違う（下の表） | △ | [外向きの通信を制御する](../operate/secure/egress.ja.md) |
| D-14 | イメージをどこから取り、どの版にするか | 公開レジストリ、自前のレジストリ。新しい版へは上げられるが、前の版に戻すには上げる前のバックアップから復元する | △ | [アップグレードする](../operate/run/upgrade.ja.md) |

- D-01 が決まると、IdP に登録するリダイレクト URI（`https://<ドメイン>/oauth2/callback`）が決まります。IdP の担当者に頼むのは、そのあとです。
- D-01 は設定を変えるだけでは済みません。IdP のリダイレクト URI、証明書と DNS、メンバーに配った URL（テナント専用の `/login/<slug>` を含む）を作り直すことになります。
- D-09 のキーを失うと、そのキーで暗号化して保存した認証情報が二度と読めなくなります。バックアップから戻すときも同じキーが要ります。

## 形態ごとの設定先

compose の列は、`.env` に書く変数です。EC2 1 台（ec2-single）も同じ `.env` を使い、D-01 はスタックの `Fqdn` にも入れます。
Kubernetes の列は GKE のもので、Terraform の変数と、オーバーレイの `cp.env` があります。

| 番号 | compose | ECS | Kubernetes（GKE） |
|---|---|---|---|
| D-01 | `PUBLIC_DOMAIN`、`PUBLIC_BASE_URL`。DNS の A / AAAA はどこで管理してもよい。ec2-single のスタックは `Fqdn` と `HostedZoneName` | `30-ingress` の `Fqdn`、`HostedZoneId`（同じアカウントの Route 53） | Terraform の `fqdn`、`dns_zone`（同じプロジェクトの Cloud DNS）。`cp.env` の `PUBLIC_DOMAIN`、`PUBLIC_BASE_URL` |
| D-02 | `Caddyfile`。既定の手順では 80 と 443 を外から届くようにする | ACM が DNS 検証で発行する（決めることはない） | Certificate Manager が発行する（決めることはない） |
| D-03 | `AUTH` | `AuthMode`（`oauth` だけ） | `cp.env` の `AUTH` |
| D-04 | `GOOGLE_OAUTH_*`、`AF_OIDC_*`、`AF_GITHUB_*`、`GITHUB_OAUTH_*` | `GoogleClientId`、`Oidc*`（OIDC の IdP は 1 つまで）、`Github*`。クライアントシークレットは SSM（`/af-cp/…`） | `cp.env` に ID、Secret `af-cp-secrets` にクライアントシークレット |
| D-05 | `AF_OAUTH_ALLOWED_EMAILS`、`AF_OAUTH_ALLOWED_DOMAINS`、`AF_OAUTH_ALLOWED_EMAILS_FILE` | `AllowedEmails`、`AllowedDomains` | `cp.env` の `AF_OAUTH_ALLOWED_*` |
| D-06 | `SUPER_ADMIN_EMAILS` | `SuperAdminEmails` | `cp.env` の `SUPER_ADMIN_EMAILS` |
| D-07 | `AF_PROVISION` | `AfProvision`（既定 `invite`） | `cp.env` に `AF_PROVISION` を足す（同梱の `cp.env` にはなく、書かないと `auto`） |
| D-08 | Console の **管理** | Console の **管理** | Console の **管理** |
| D-09 | `.env` の `AF_MASTER_KEY`。控えを保管庫に | SSM の `/af-cp/master-key`。控えを保管庫に | Secret `af-cp-secrets`。控えを保管庫に |
| D-10 | `DATA_DIR`（絶対パスを変えるには移す手順が要る。[あとから変更しにくい設定](../operate/choose.ja.md#あとから変更しにくい設定)） | `10-data` の `Persistence`（[データを残すかを決める](../operate/aws-ecs/cost.ja.md#データを残すかを決める)） | Terraform が作る Cloud SQL と、Control Plane のディスク（`af-cp-data`）。メンバーごとのボリュームは、Terraform が作る StorageClass に従ってクラスターが作る（`reclaimPolicy: Delete`） |
| D-11 | `backup.sh` を定期的に動かす（[バックアップして復元する](../operate/run/backup-restore.ja.md)） | `Persistence=retain` で EFS と RDS のバックアップ（[EFS をバックアップ・復元する](../operate/aws-ecs/backup.ja.md)） | Terraform の `sql_backup_retention_days`。Control Plane のディスク（`af-cp-data`）には別にスナップショットの予定を入れる。ホームはバックアップされない（[バックアップ・復元する](../operate/kubernetes/backup.ja.md#バックアップ対象)） |
| D-12 | `AF_PREVIEW_DOMAIN`。ワイルドカードの DNS と証明書は自分で用意する | `PreviewDomain`、`PreviewHostedZoneId` | Terraform の `preview_domain`（`dns_zone` の中に置く）、`cp.env` の `AF_PREVIEW_DOMAIN` |
| D-13 | ホストのアドレス。記録と制限は [Docker Compose でワークスペースを柵で囲う](../operate/secure/egress.ja.md#docker-compose-でワークスペースを柵で囲う) | `00-network` の `EgressRoute`、`NatEipAllocationId`、ゲートウェイなら `GatewayEipAllocationId` と `GatewayEipAddress` | Terraform が作る Cloud NAT の固定アドレス。記録はできるが、制限は強制できない（[縛れる範囲](../operate/secure/egress.ja.md#縛れる範囲)） |
| D-14 | `REGISTRY`・`VERSION`、ワークスペースは `WS_IMAGE` | `ImageTag`（Control Plane とワークスペースで同じ版）。ECR に push する | Control Plane は `kustomization.yaml` の `images:`、ワークスペースは Terraform の `workspace_image`。自前のレジストリなら `artifact_registry_repository` |

ネイティブパッケージと WSL・Mac での個人用の利用は、1 人で `127.0.0.1` を使うため、この表の多くが当てはまりません。

## 関連

- [設定 — どこで設定するか](settings.ja.md): 変数そのものの意味
- [配備形態](deploy-targets.ja.md): 形態ごとにできること
- [デプロイ先を選ぶ](../operate/choose.ja.md)
