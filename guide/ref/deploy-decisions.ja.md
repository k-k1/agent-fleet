---
audience: "新しいデプロイメントを準備する運用担当者、デプロイメント管理者、作業協力者"
search_keywords: "準備, 事前準備, チェックリスト, チェックシート, 必要なもの, 前提条件"
source_of_truth: "設定先の名前は `deploy/compose/.env.example`、`deploy/aws/ecs/cfn/*.yaml`、`deploy/gcp/gke/variables.tf` と `deploy/kubernetes/overlays/gke/cp.env`"
---

# デプロイメントの決定事項

[English](deploy-decisions.md) | 日本語

新しいデプロイメントの構成を決めるためのチェックリストです。[Docker Compose](../operate/compose/prepare.ja.md)、[ECS](../operate/aws-ecs/prepare.ja.md)、[Kubernetes](../operate/kubernetes/prepare.ja.md) の準備ガイドも共通の項目番号（D-01〜D-14）を使用します。選定の詳細は表の「参照先」で確認できます。

## 変更時の影響

| 記号 | 意味 |
|---|---|
| ○ | 変更できます。IdP など、連携先での作業が必要な場合があります。 |
| △ | 変更できます。メンバーへの通知やコンポーネントの再構築などの追加作業が必要です。 |
| × | 変更にはデプロイメントの再構築が必要です。失うと復元できない値も含みます。 |

## デプロイメントのチェックリスト

| 番号 | 決定項目 | 選択肢とデフォルト | 変更時の影響 | 参照先 |
|---|---|---|:--:|---|
| D-01 | Console ドメイン、DNS 管理先 | 公開 DNS で名前解決できる名前を 1 つ指定します。閉域の Compose で `tls internal` を利用する場合は内部 DNS で名前解決できます。 | △ | 「[インストールする](../operate/install.ja.md)」、「[リダイレクト URI を登録する](../operate/signin/overview.ja.md#リダイレクト-uri-を登録する)」 |
| D-02 | TLS 証明書の取得方法 | デフォルトでは公開 CA から自動取得します。Compose では自己署名（`tls internal`、公開 DNS は不要）と前段プロキシでの TLS 終端も選択できます。 | ○ | [TLS 証明書の選択肢](../operate/install-decisions.ja.md#tls-証明書の選択肢) |
| D-03 | 認証を処理するコンポーネント | Control Plane（`oauth`）を推奨します。Compose では前段の認証ゲートウェイ（`proxy`）も選択できます。 | ○ | 「[インストールする](../operate/install.ja.md)」 |
| D-04 | IdP、クライアント登録の担当者 | Google、OIDC（Entra ID、Okta、Keycloak、Auth0、Cognito、GitLab）、GitHub から任意の数を選択できます。 | ○ | 「[サインインの方法を設定する](../operate/signin/overview.ja.md)」 |
| D-05 | サインインを許可するメールアドレスとドメイン | 最初のデプロイメント管理者が、選んだ方法でサインインできるよう設定します。メールの許可リストがすべて空で招待がない場合、Google と OIDC では最初の管理者もサインインできません。GitHub は許可する組織で判定します。 | ○ | 「[インストールする](../operate/install.ja.md)」 |
| D-06 | 最初のデプロイメント管理者 | メールアドレスを指定します。 | ○ | 「[インストールする](../operate/install.ja.md)」 |
| D-07 | メンバー一覧にもテナントの自動参加ドメインにも該当しないユーザーのアクセス | `invite` はアクセスを拒否します。`auto` は許可リストを通過したユーザーをデフォルトテナントに追加します。 | ○ | [プロビジョニングモード](../operate/install-decisions.ja.md#プロビジョニングモード) |
| D-08 | テナント数 | 1 つ（デフォルト）または複数のテナントを利用できます。 | ○ | [テナントの分離](../operate/install-decisions.ja.md#テナントの分離) |
| D-09 | `AF_MASTER_KEY` の生成、バックアップ先 | キーを生成し、控えをデータとは別のパスワード保管庫やシークレットマネージャーに格納します。保管先は変更できます。キーの値は固定で、紛失しても復元できません。 | × | 「[デプロイメントのキーを管理する](../operate/secure/deployment-keys.ja.md)」 |
| D-10 | データの配置、デプロイメント削除後の保持 | 選択肢はデプロイ形態によって異なります。 | 形態別 | [デプロイ形態ごとの設定先](#デプロイ形態ごとの設定先) |
| D-11 | バックアップ方法 | 選択肢はデプロイ形態によって異なります。 | ○ | [デプロイ形態ごとの設定先](#デプロイ形態ごとの設定先) |
| D-12 | プレビュー用サブドメインの使用、配置先 | デフォルトでは無効です。Console とは別の登録可能ドメイン（推奨）か、Console と同階層のドメインを指定します。 | △ | 「[プレビュー用ドメインを別のドメインに置く](../operate/secure/controls.ja.md#プレビュー用ドメインを別のドメインに置く)」 |
| D-13 | 外向き通信の送信元 IP アドレス、記録、制限 | 選択肢はデプロイ形態によって異なります。 | △ | 「[外向きの通信を制御する](../operate/secure/egress.ja.md)」 |
| D-14 | イメージのレジストリ、バージョン | 公開レジストリまたは独自のレジストリを使用します。新しいバージョンへはアップグレードします。以前のバージョンへの復旧には、アップグレード前のバックアップを使用します。 | △ | 「[アップグレードする](../operate/run/upgrade.ja.md)」 |

### ドメインとキーの要件

- D-01 を確定したあと、IdP の管理者に `https://<ドメイン>/oauth2/callback` の登録を依頼します。ドメイン変更時はリダイレクト URI、証明書、DNS、メンバーに通知した URL（テナント別の `/login/<slug>` を含む）を更新します。
- D-09 のキーはバックアップからの復元にも使用します。キーを紛失すると、そのキーで暗号化した認証情報は復元できません。

## デプロイ形態ごとの設定先

Docker Compose と `ec2-single` では同じ `.env` 変数を使用します。`ec2-single` では、D-01 に対応するスタックの `Fqdn` も設定します。Kubernetes の設定は GKE 向けです。Terraform 変数とオーバーレイの `cp.env` を使用します。

| 番号 | Docker Compose | ECS | Kubernetes（GKE） |
|---|---|---|---|
| D-01 | `PUBLIC_DOMAIN` と `PUBLIC_BASE_URL` を設定します。A、AAAA レコードは任意の DNS で管理できます。ec2-single スタックには `Fqdn` と `HostedZoneName` を設定します。 | `30-ingress` の `Fqdn` と `HostedZoneId` を設定します（同じアカウントの Route 53）。 | Terraform の `fqdn` と `dns_zone`（同じプロジェクトの Cloud DNS）、`cp.env` の `PUBLIC_DOMAIN` と `PUBLIC_BASE_URL` を設定します。 |
| D-02 | `COMPOSE_PROFILES` で同梱の Caddy を有効にし、`Caddyfile` を設定します。標準手順ではポート 80 と 443 を外部からアクセス可能にします。 | ACM が DNS 検証で発行します。発行元の選択は不要です。 | Certificate Manager が発行します。発行元の選択は不要です。 |
| D-03 | `AUTH` を設定します。 | `AuthMode` は `oauth` のみ対応しています。 | `cp.env` の `AUTH` を設定します。 |
| D-04 | Google には `GOOGLE_OAUTH_CLIENT_ID` と `GOOGLE_OAUTH_CLIENT_SECRET` を設定します。必要に応じて `AF_OIDC_*`、`AF_GITHUB_*`、`GITHUB_OAUTH_*` を設定します。 | 必要に応じて `GoogleClientId`、`Oidc*`（OIDC の IdP は 1 つまで）、`Github*` を設定します。クライアントシークレットは SSM（`/af-cp/…`）に格納します。 | ID は `cp.env`、クライアントシークレットは Secret `af-cp-secrets` に設定します。 |
| D-05 | 必要に応じて `AF_OAUTH_ALLOWED_EMAILS`、`AF_OAUTH_ALLOWED_DOMAINS`、`AF_OAUTH_ALLOWED_EMAILS_FILE` を設定します。 | 必要に応じて `AllowedEmails` と `AllowedDomains` を設定します。 | `cp.env` の `AF_OAUTH_ALLOWED_*` を設定します。 |
| D-06 | `SUPER_ADMIN_EMAILS` を設定します。 | `SuperAdminEmails` を設定します。 | `cp.env` の `SUPER_ADMIN_EMAILS` を設定します。 |
| D-07 | `AF_PROVISION` を設定します。 | `AfProvision` を設定します（デフォルトは `invite`）。 | `cp.env` に `AF_PROVISION` を追加します。同梱のファイルには含まれず、そのままの場合は `auto` が適用されます。 |
| D-08 | Console の **管理**を使用します。 | Console の **管理**を使用します。 | Console の **管理**を使用します。 |
| D-09 | `.env` の `AF_MASTER_KEY` を設定し、控えを保管庫に格納します。 | SSM の `/af-cp/master-key` を設定し、控えを保管庫に格納します。 | Secret `af-cp-secrets` にキーを設定し、控えを保管庫に格納します。 |
| D-10 | `DATA_DIR` を設定します。絶対パスの変更には[移行手順](../operate/choose.ja.md#あとから変更しにくい設定)が必要です。 | `10-data` の `Persistence` を設定します。[データ保持](../operate/aws-ecs/cost.ja.md#データ保持)を参照してください。 | [デプロイメントの準備](../operate/kubernetes/prepare.ja.md)で `project_id`、`region`、`node_zones`、`name_prefix` を決めます。データは Cloud SQL と Control Plane のディスク（`af-cp-data`）に保存されます。クラスターは Terraform で管理する StorageClass（`reclaimPolicy: Delete`）からメンバーごとのボリュームを作成します。 |
| D-11 | `backup.sh` の定期実行を設定します。[バックアップして復元する](../operate/run/backup-restore.ja.md)を参照してください。 | `Persistence=retain` で EFS と RDS をバックアップします。[EFS をバックアップ・復元する](../operate/aws-ecs/backup.ja.md)を参照してください。 | Terraform の `sql_backup_retention_days` と、`af-cp-data` のスナップショットスケジュールを別々に設定します。メンバーのホームは[バックアップ対象](../operate/kubernetes/backup.ja.md#バックアップ対象)外です。 |
| D-12 | `AF_PREVIEW_DOMAIN` を設定し、ワイルドカード DNS レコードと証明書を用意します。 | `PreviewDomain` と `PreviewHostedZoneId` を設定します。 | Terraform の `preview_domain`（`dns_zone` 内）と、`cp.env` の `AF_PREVIEW_DOMAIN` を設定します。 |
| D-13 | 外向き通信にはホストの IP アドレスを使用します。記録と制限は[Docker Compose の通信を制限する](../operate/secure/egress.ja.md#docker-compose-の通信を制限する)を参照してください。 | `00-network` の `EgressRoute` と `NatEipAllocationId` を設定します。ゲートウェイには `GatewayEipAllocationId` と `GatewayEipAddress` を設定します。 | Terraform が作成する Cloud NAT の固定 IP アドレスを使用します。通信の記録は可能ですが、制限の強制には対応していません。[デプロイ形態ごとの制御範囲](../operate/secure/egress.ja.md#デプロイ形態ごとの制御範囲)を参照してください。 |
| D-14 | `REGISTRY` と `VERSION`、ワークスペース用の `WS_IMAGE` を設定します。 | Control Plane とワークスペースで共通の `ImageTag` を設定し、イメージを ECR にプッシュします。 | Control Plane は `kustomization.yaml` の `images:`、ワークスペースは Terraform の `workspace_image` を設定します。独自のレジストリには `artifact_registry_repository` を使用します。 |

ネイティブパッケージと WSL または Mac の個人利用では、1 人が `127.0.0.1` で利用するため、この表の設定の多くは不要です。

## 関連

- [設定リファレンス](settings.ja.md)
- [デプロイ形態](deploy-targets.ja.md)
- [デプロイ先を選ぶ](../operate/choose.ja.md)
