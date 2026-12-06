---
audience: "Kubernetes デプロイメントを準備するデプロイメント管理者と Google Cloud、DNS、IdP の担当者"
search_keywords: "事前準備, チェックリスト, チェックシート, 必要なもの, 前提条件, 記入例, terraform.tfvars, cp.env"
source_of_truth: "`deploy/gcp/gke/variables.tf`、`deploy/gcp/gke/terraform.tfvars.example`、`deploy/kubernetes/overlays/gke/`"
---

# Kubernetes へのデプロイを準備する

[English](prepare.md) | 日本語

Kubernetes デプロイメントを構築する前に、関係する管理者への依頼、構築後に変更できない設定、構成値を確認します。
準備が完了したら [GKE に構築する](gke.ja.md)に進みます。GKE 以外の場合は[GKE 以外のクラスターの準備](#gke-以外のクラスターの準備)を参照してください。

> [!WARNING]
> **Kubernetes の構成はプレビューです。** GKE Standard で受け入れを確かめていますが、本番での利用はまだサポートしていません（[Kubernetes デプロイメントの概要](overview.ja.md)）。

## 構築チェックリスト

1. ドメインを決め、Google Cloud プロジェクト、DNS ゾーン、ディスククォータ、IdP クライアントを準備します。
2. 再構築が必要になる設定を先に確定します。
3. `terraform.tfvars`、オーバーレイの `cp.env`、Secret の設定値を記入します。
4. 構築当日に Control Plane のディスクバックアップを設定し、外向き IP アドレスを許可リストの管理者に伝えます。

項目の番号（D-01 など）は [デプロイに関する決定事項](../../ref/deploy-decisions.ja.md) の番号です。選び方はそこからたどれます。

## 事前に用意するリソース

DNS レコード、証明書、リダイレクト URI はドメインから決まります。関連する管理者の作業時間を見込んで、ドメイン（D-01）の確定後に早めに準備を依頼します。

| リソース | 担当者 | 依頼内容 | 使用箇所 |
|---|---|---|---|
| デプロイメント専用の Google Cloud プロジェクトと管理者権限 | Google Cloud 管理者 | プロジェクトの請求を有効にし、管理者権限を付与します。有効にする API は [GKE のプロジェクト準備手順](gke.ja.md#1-プロジェクトを準備する最初の-1-回)を参照してください。 | `project_id`、`region` |
| プロジェクト内の公開 Cloud DNS マネージドゾーン | DNS 管理者 | Console の名前（D-01）を含むゾーンを親ドメインから委任し、証明書の認証レコードを公開 DNS で解決できるようにします。プレビュー用サブドメイン（D-12）もこのゾーンに配置します。 | `dns_zone` |
| リージョンの Persistent Disk SSD クォータの引き上げ | Google Cloud 管理者 | 新規プロジェクトの 500 GB では、デフォルト構成の 2 台目のワークスペースノードを追加できません。[ディスククォータ（GKE）](overview.ja.md#ディスククォータgke)に従って見積もります。 | 初回の `apply` 前 |
| Terraform ステートバケット | Google Cloud 管理者 | バージョニングを有効にします。実行者がステートのロックを作成、削除できるよう、そのバケットに `roles/storage.objectAdmin` を付与します。 | `terraform init` |
| Artifact Registry リポジトリ（公開イメージを使用しない場合） | Google Cloud 管理者 | リリースに対応する `control-plane` と `workspace` のイメージをプッシュします。 | `artifact_registry_repository` |
| サインイン用 IdP クライアント | IdP 管理者 | リダイレクト URI に `https://<Console の名前>/oauth2/callback` を設定します。[サインイン設定](../signin/overview.ja.md)で IdP ごとの追加設定を確認します。 | `cp.env` の ID、`af-cp-secrets` のクライアントシークレット |
| 外向き IP アドレスの許可（宛先側で許可リストを使用する場合） | 社内ファイアウォールまたは SaaS の管理者 | Terraform が作成する Cloud NAT のアドレス（D-13）を許可します。アドレスは `apply` 後に確認できます。 | `apply` 後、許可リスト付きサービスへの接続を確認する前 |
| キー保管先 | シークレットストアの管理者 | データベースとバックアップから独立した場所を用意します（P14）。 | `AF_MASTER_KEY` |

## 構築後に変更できない設定

| 設定 | 変更時の影響と条件 |
|---|---|
| Google Cloud プロジェクトとリージョン | 別のデプロイメントを作成し、データを移行します。 |
| `name_prefix` | すべてのリソースと 2 つの Namespace（`<prefix>-cp`、`<prefix>-ws`）の名前に使用されます。英小文字、数字、`-` の 3〜16 文字を指定します。先頭は英小文字、末尾は英小文字または数字です。同じプロジェクト内のデプロイメントごとに一意の接頭辞が必要です（P8）。 |
| `node_cidr`、`pod_cidr`、`service_cidr`、`control_plane_cidr`、`private_service_access_cidr` | クラスターの作成後は変更できません。すべて RFC 1918 または `100.64.0.0/10` の範囲内に配置します。最初の 4 つは P15 の対象です。社内ネットワークや VPN またはピアリングの接続先と重複しないことを、最初の `apply` の前に確認します。 |
| `zonal_cluster` | 変更するとクラスターが置き換わります。稼働中のデプロイメントの移行には再構築が必要です。[試用向けの小規模構成](gke.ja.md#試用向けの小規模構成)を参照してください。 |
| `AF_MASTER_KEY`（D-09） | 紛失すると、保存済みの認証情報を復号できなくなります。復元時やクラスターの再作成時も同じキーが必要です。 |

## 構成項目

### 構成とリソースサイズ

- [ ] デフォルトの構成（リージョンのクラスター、2 つのゾーンのノード、Cloud SQL の `REGIONAL`）か、高可用性をあきらめる試用向けの小規模構成か（[試用向けの小規模構成](gke.ja.md#試用向けの小規模構成)）
- [ ] そのリージョンのゾーン（`node_zones`、必須）。ゾーンのクラスターなら 1 つだけ。`workspace_max_nodes` はゾーンごとの上限
- [ ] ワークスペース用のノード（`workspace_machine_type`、`workspace_max_nodes`、`workspace_boot_disk_gb`）。ワークスペースの Pod の上限が 1 台のノードに収まること
- [ ] 新しいワークスペースのディスクのデフォルトの大きさ（`cp.env` の `AF_K8S_HOME_GIB`、`AF_K8S_STATE_GIB`。書かないと 50 GiB と 5 GiB）。上の割り当てを使う
- [ ] GKE がノードを上げてよい時間帯（`maintenance_window`）。上げると、動いているワークスペースが切れる（[ノードを交換してワークスペースを復旧する](nodes.ja.md)）
- [ ] ここではワークスペースのブラウザ機能が使えないことを知っておく（[ブラウザ機能の制約](overview.ja.md#ブラウザ機能の制約)）

### ドメインと公開設定

- [ ] D-01 Console の名前（Terraform の `fqdn`、`cp.env` の `PUBLIC_DOMAIN`・`PUBLIC_BASE_URL`）と、それを置くゾーン（`dns_zone`）。`fqdn` の末尾にドットは付けない
- [ ] D-02 決めることはない。Certificate Manager が `dns_zone` での DNS 認証で証明書を発行する
- [ ] D-12 プレビュー用サブドメインを使用するかを決定
- [ ] `terraform.tfvars` の `preview_domain` と `cp.env` の `AF_PREVIEW_DOMAIN` を同じ値（末尾のドットなし）にするか、両方を空に設定
- [ ] `terraform apply` と `kubectl` を実行するネットワークを決定

同梱の設定例ではプレビュー用の値が両方に設定されています。標準の Terraform は同じ `dns_zone` を使用します。隔離を強化するために別の登録ドメインを使う場合は、2 つ目の DNS ゾーンに対応するよう Terraform を変更します。

最初の `terraform apply` は、VPC を作成してから同じ実行でクラスターのエンドポイントに接続します。1 回の `apply` で構築するこの手順では、公開エンドポイントを使用し、実行元アドレスを `authorized_networks` に指定します。デフォルトは空で、アクセスは許可されません。Pod のアドレス範囲は含めないでください。

初回から `enable_private_endpoint` を使う場合は、VPC とその接続経路を先に作成します。1 回の `apply` では準備できません。

### サインイン

- [ ] D-03 `cp.env` の `AUTH`（同梱のままなら `oauth`）
- [ ] D-04 使う IdP。クライアントの ID は `cp.env` に、クライアントシークレットは Secret `af-cp-secrets` に入れる
- [ ] D-05 サインインを許すアドレスとドメイン（`cp.env` の `AF_OAUTH_ALLOWED_*`）。新しいデプロイメントでは、最初のデプロイメント管理者が、使うサインインの方法で通ること。GitHub は `AF_GITHUB_ALLOWED_ORGS` があって初めて有効になる（[サインインの方法を設定する](../signin/overview.ja.md)）
- [ ] D-06 最初のデプロイメント管理者（`cp.env` の `SUPER_ADMIN_EMAILS`）
- [ ] D-07 名簿にもテナントの自動参加ドメインにもない人を入れるか。同梱の `cp.env` には `AF_PROVISION` がなく、書かないとデフォルトの `auto` になる。そういう人を入れないなら `AF_PROVISION=invite` を足す（[`AF_PROVISION` を `invite` にするか `auto` にするか](../install-decisions.ja.md#プロビジョニングモード)）
- [ ] D-08 テナントを分けるか（構築したあと、Console の **管理**で）

### データとキー

- [ ] D-09 `AF_MASTER_KEY` と `AF_COOKIE_SECRET` を作って Secret `af-cp-secrets` に入れ、`AF_MASTER_KEY` を保管庫に入れる
- [ ] D-10 データベース（Cloud SQL。`sql_tier`、`sql_availability_type`）と、Control Plane のディスク `af-cp-data`（20 GiB）。ディスクはどれも Terraform が作る StorageClass が `reclaimPolicy: Delete` で作るため、クレームを消すとディスクも消える（[GKE デプロイメントを撤去する](teardown.ja.md)）
- [ ] D-11 データベースのバックアップとポイントインタイムリカバリを何日残すか（`sql_backup_retention_days`、1〜7、デフォルトは 7）と、最初に起動したあとの `af-cp-data` のスナップショットスケジュール。2 つは別々の時刻に動くため、両方でそろったバックアップは Control Plane を止めて取る。メンバーのホームはバックアップされない（[バックアップ対象](backup.ja.md#バックアップ対象)）

### 外向き通信

- [ ] D-13 Cloud NAT の固定アドレスをワークスペースの送信元として確認
- [ ] 保存が必要な場合は `egress_archive` を有効にし、Terraform の `egress_archive_env` を `cp.env` に設定

GKE で記録できる範囲は[外向き通信の制約](../secure/egress.ja.md#デプロイ形態ごとの制御範囲)を参照してください。GKE では外向き通信の制限を強制できません。

[Cloud Storage への保存](gke.ja.md#外向き通信のイベントを保存する任意)は別の設定です。Control Plane が受信した接続単位のイベントを保存します。標準の GKE 構成にはイベント送信元がないため、保存設定を有効にするだけでは接続は記録されません。

### イメージ

- [ ] D-14 Control Plane のイメージバージョンをオーバーレイの `kustomization.yaml` の `images:` に設定
- [ ] ワークスペースのイメージバージョンを `workspace_image` に設定

同梱の例は両方のイメージに Artifact Registry を指定しています。

| 取得元 | 設定 |
|---|---|
| 公開イメージ | `newName` を削除します。`workspace_image` を `ghcr.io/k-k1/agent-fleet/workspace:<リリースの版>` に設定し、`artifact_registry_repository` を `null` にします。 |
| 管理者が用意したリポジトリ | `newName`、`workspace_image`、`artifact_registry_repository` をそのリポジトリに合わせて設定します。 |

## 構築当日の作業

1. `apply` の直後に外向きのアドレス（`$TF output -raw nat_address`。`TF` は [GKE に構築する](gke.ja.md#シェル変数) のもの）を調べ、許可リストを管理する人に渡します。許可リストの奥のサービス（IdP を含む）は、許可が入ってから確かめます。
2. 証明書が `ACTIVE` になり、`https://<fqdn>` が開き、`SUPER_ADMIN_EMAILS` のアカウントでサインインできることを確かめます。[GKE に構築する](gke.ja.md#8-デプロイメントを検証する) の手順 8 でワークスペースを起動するため、先にそのアカウントをテナントに追加します。
3. `terraform.tfvars` とオーバーレイのコピーを、このリポジトリのクローンではなく、自分のリポジトリか保管庫に置きます（[リポジトリ外にオーバーレイを保存する](gke.ja.md#リポジトリ外にオーバーレイを保存する)）。
4. `af-cp-data` にスナップショットスケジュールを入れます（[スナップショットスケジュールを入れる](backup.ja.md#スナップショットをスケジュールする)）。

## GKE 以外のクラスターの準備

GKE 以外では、GKE 用の Terraform が作成するリソースを手動で準備します。[GKE 以外のクラスターにデプロイする](other-clusters.ja.md)を参照してください。

- 適用される[クラスターの前提条件](overview.ja.md#前提条件)を確認します。P7 と P13 のステートバケットは GKE 固有です。
- Postgres とそのバックアップ、DNS ゾーンと証明書、Control Plane の ingress、StorageClass、外向き通信経路を用意します。データベースの DSN は `af-cp-secrets` の `AF_DATABASE_URL` に設定します。
- ベースマニフェストに Control Plane の受信ポリシーは含まれません。初回適用前に、[デプロイ手順](other-clusters.ja.md#デプロイ手順)の手順 3 で受信を制限します。

前提条件が欠けると Control Plane が起動または動作しない場合と、稼働していてもワークスペースが隔離されない場合があります。ワークスペースの隔離は別途確認してください。

このページの構成項目は GKE 以外にも適用されます。`terraform.tfvars` は使用しません。サインイン、キー、メンバーの参加設定は `cp.env` と Secret に、Control Plane のイメージは `kustomization.yaml` に、ワークスペースのイメージは `deployment.yaml` の `workspaceImage` に設定します。

## 設定の記入例

架空の値で埋めた例です。決めたことを、この形で書き残します。

| 番号・項目 | 場所 | 設定 | 例 |
|---|---|---|---|
| プロジェクトとリージョン | `terraform.tfvars` | `project_id` / `region` | `<プロジェクト ID>` / `asia-northeast1` |
| 接頭辞 | `terraform.tfvars` | `name_prefix` | `af-trial` |
| レンジ | `terraform.tfvars` | `node_cidr` / `pod_cidr` / `service_cidr` | `10.10.0.0/20` / `10.20.0.0/14` / `10.24.0.0/20`（デフォルト） |
| 形 | `terraform.tfvars` | `node_zones` / `zonal_cluster` / `sql_availability_type` | `["asia-northeast1-a", "asia-northeast1-b"]` / `false` / `REGIONAL`（デフォルト） |
| D-01 Console の名前 | `terraform.tfvars`、`cp.env` | `fqdn` / `dns_zone` / `PUBLIC_DOMAIN` / `PUBLIC_BASE_URL` | `af.example.com` / `<ゾーンの名前>` / `af.example.com` / `https://af.example.com` |
| D-12 プレビュー | `terraform.tfvars`、`cp.env` | `preview_domain` / `AF_PREVIEW_DOMAIN` | 空 / 空（使わない） |
| D-04 IdP | `cp.env` | `AF_OIDC_PROVIDERS` / `AF_OIDC_ENTRA_ISSUER` / `AF_OIDC_ENTRA_CLIENT_ID` / `AF_OIDC_ENTRA_TRUST` | `entra` / `https://login.microsoftonline.com/<テナントの GUID>/v2.0` / `<アプリケーション ID>` / `issuer` |
| D-05 許可 | `cp.env` | `AF_OAUTH_ALLOWED_DOMAINS` | `example.co.jp` |
| D-06 管理者 | `cp.env` | `SUPER_ADMIN_EMAILS` | `admin@example.co.jp` |
| D-07 入れ方 | `cp.env` | `AF_PROVISION` | `invite`（足した） |
| D-11 データベースのバックアップ | `terraform.tfvars` | `sql_backup_retention_days` | `7`（デフォルト） |
| D-14 版 | `kustomization.yaml`、`terraform.tfvars` | `newTag`（`newName` の行は消す） / `artifact_registry_repository` / `workspace_image` | `<リリースの版>` / `null` / `ghcr.io/k-k1/agent-fleet/workspace:<リリースの版>` |
| D-09 シークレット | Secret `af-cp-secrets` | `AF_MASTER_KEY` / `AF_COOKIE_SECRET` / `AF_OIDC_ENTRA_CLIENT_SECRET` | 生成した値（このページには書かない）。控えを入れた保管庫: `<保管庫の名前>` |

## 関連

- [GKE に構築する](gke.ja.md)
- [Kubernetes デプロイメントの概要](overview.ja.md)
- [GKE 以外のクラスターにデプロイする](other-clusters.ja.md)
- [デプロイに関する決定事項](../../ref/deploy-decisions.ja.md)
- [デプロイ先を選ぶ](../choose.ja.md)
