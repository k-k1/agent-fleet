---
audience: "Kubernetes（GKE Standard、またはほかのクラスター）で配備を新しく立てる配備管理者と、その人から頼まれて準備する人（Google Cloud・DNS・IdP の担当者）"
search_keywords: "事前準備, チェックリスト, チェックシート, 必要なもの, 前提条件, 記入例, terraform.tfvars, cp.env"
source_of_truth: "`deploy/gcp/gke/variables.tf`、`deploy/gcp/gke/terraform.tfvars.example`、`deploy/kubernetes/overlays/gke/`（食い違ったら、このページの誤り）"
---

# Kubernetes への配備を準備する

[English](prepare.md) | 日本語

GKE に構築する前に、ほかの人に頼むもの、あとから変えられないもの、決めることを 1 ページで確かめます。
すべて埋まったら、[GKE に構築する](gke.ja.md) の手順に進みます。ほかのクラスターなら、下の [ほかのクラスターで立てるとき](#ほかのクラスターで立てるとき) を読みます。

## 全体像

| やること | 起きること |
|---|---|
| ドメインを決め、ほかの人に準備を頼む | 構築の日までに、プロジェクト・DNS のゾーン・ディスクの割り当て・IdP のクライアントがそろう |
| あとから変えられないものを先に決める | 作り直しが要らなくなる |
| チェックリストを埋める | `terraform.tfvars`、オーバーレイの `cp.env`、Secret に入れる値がそろう |
| 構築した日にしかできないことを、その日にする | Control Plane のディスクのバックアップが動き、外向きのアドレスが許可リストの担当者に届く |

項目の番号（D-01 など）は [配備で決めること](../../ref/deploy-decisions.ja.md) の番号です。選び方はそこからたどれます。

## 先に頼んでおくもの

ほかの人の作業が要り、時間がかかるものです。DNS のレコード、証明書、リダイレクト URI はドメインから決まるため、**ドメイン（D-01）が決まってから**頼みます。

| 頼むもの | 頼む相手 | 伝えること | 使う場所 |
|---|---|---|---|
| この配備専用の Google Cloud プロジェクトと、その管理者の権限 | Google Cloud の管理者 | 有効にする API は [GKE に構築する](gke.ja.md#1-プロジェクトを準備する最初の-1-回) の手順 1 | `project_id`、`region` |
| そのプロジェクトの Cloud DNS のマネージドゾーン | DNS の管理者 | Console の名前（D-01）を含むゾーンを、親ドメインから委任してもらう。プレビュー用サブドメイン（D-12）もこの中に置く | `dns_zone` |
| リージョンの Persistent Disk SSD の割り当ての引き上げ | Google Cloud の管理者 | 新しいプロジェクトの 500 GB では、既定のままだと 2 台目のワークスペース用ノードが入らない。見積もりは [ディスクの割り当て（GKE）](overview.ja.md#ディスクの割り当てgke) | 最初の `apply` の前 |
| Terraform の状態を置くバケット | Google Cloud の管理者 | バージョニングを有効にする | `terraform init` |
| サインインに使う IdP のクライアント | IdP の管理者 | リダイレクト URI `https://<Console の名前>/oauth2/callback`。IdP ごとにほかに伝えることは [サインインの方法を設定する](../signin/overview.ja.md) | `cp.env` の ID と、Secret `af-cp-secrets` のシークレット |
| 外向きのアドレスの許可（相手側に許可リストがあるとき） | 社内のファイアウォールや SaaS の管理者 | Terraform が作る Cloud NAT のアドレス（D-13）。`apply` のあとでないとわからない | 構築した日 |
| キーの保管庫 | パスワード保管庫やシークレットマネージャーの担当者 | データベースやそのバックアップとは別の場所（P14） | `AF_MASTER_KEY` |

## あとから変えられないもの

| もの | 変えるとどうなるか |
|---|---|
| プロジェクトとリージョン | 別の配備になる。データを移す必要がある |
| `name_prefix` | すべてのリソースと 2 つの名前空間（`<prefix>-cp`、`<prefix>-ws`）の名前になる。3〜16 文字で、英小文字・数字・`-`、先頭は英字。1 つのプロジェクトに 2 つの配備を置くなら、別々の接頭辞にする（P8） |
| `node_cidr`、`pod_cidr`、`service_cidr`、`control_plane_cidr`、`private_service_access_cidr` | クラスターを作ったあとは変えられない。最初の 4 つは RFC 1918 か `100.64.0.0/10` の中に置き（P15）、5 つ目もそこに置く。社内のレンジや、VPN・ピアリングでつなぐ先と重ならないか、最初の `apply` の前に確かめる |
| `zonal_cluster` | 変えるとクラスターが作り直される。動いている配備を移すのは作り直しになる（[試用向けの小さな構成](gke.ja.md#試用向けの小さな構成)） |
| `AF_MASTER_KEY`（D-09） | 失うと、そのキーで暗号化して保存した認証情報が読めなくなる。復元するときも、クラスターを作り直すときも同じキーが要る |

## 決めること

### 形と大きさ

- [ ] 既定の構成（リージョンのクラスター、2 つのゾーンのノード、Cloud SQL の `REGIONAL`）か、高可用性をあきらめる試用向けの小さな構成か（[試用向けの小さな構成](gke.ja.md#試用向けの小さな構成)）
- [ ] ワークスペース用のノード（`workspace_machine_type`、`workspace_max_nodes`、`workspace_boot_disk_gb`）。ワークスペースの Pod の上限が 1 台のノードに収まること
- [ ] 新しいワークスペースのディスクの既定の大きさ（`cp.env` の `AF_K8S_HOME_GIB`、`AF_K8S_STATE_GIB`。書かないと 50 GiB と 5 GiB）。上の割り当てを使う
- [ ] GKE がノードを上げてよい時間帯（`maintenance_window`）。上げると、動いているワークスペースが切れる（[ノードを入れ替える・止まったノードに対処する](nodes.ja.md)）
- [ ] ここではワークスペースのブラウザ機能が使えないことを知っておく（[ブラウザ機能はない](overview.ja.md#ブラウザ機能はない)）

### 名前と入口

- [ ] D-01 Console の名前（Terraform の `fqdn`、`cp.env` の `PUBLIC_DOMAIN`・`PUBLIC_BASE_URL`）と、それを置くゾーン（`dns_zone`）
- [ ] D-12 プレビュー用サブドメインを使うか（Terraform の `preview_domain` と `cp.env` の `AF_PREVIEW_DOMAIN`。`dns_zone` の中に置く）。同梱の `cp.env` には例の値が入っているので、使わないなら空にする
- [ ] クラスターのコントロールプレーンのエンドポイントに届く場所（`authorized_networks`、または `enable_private_endpoint`）。`terraform apply` はそこから動かす

### サインイン

- [ ] D-03 `cp.env` の `AUTH`（同梱のままなら `oauth`）
- [ ] D-04 使う IdP。クライアントの ID は `cp.env` に、クライアントシークレットは Secret `af-cp-secrets` に入れる
- [ ] D-05 サインインを許すアドレスとドメイン（`cp.env` の `AF_OAUTH_ALLOWED_*`）
- [ ] D-06 最初の配備管理者（`cp.env` の `SUPER_ADMIN_EMAILS`）
- [ ] D-07 名簿にない人を入れるか。同梱の `cp.env` には `AF_PROVISION` がなく、書かないと既定の `auto` になる。追加した人だけを入れるなら `AF_PROVISION=invite` を足す（[`AF_PROVISION` を `invite` にするか `auto` にするか](../install-decisions.ja.md#afprovision-を-invite-にするか-auto-にするか)）
- [ ] D-08 テナントを分けるか（構築したあと、Console の **管理** で）

### データとキー

- [ ] D-09 `AF_MASTER_KEY` と `AF_COOKIE_SECRET` を作って Secret `af-cp-secrets` に入れ、`AF_MASTER_KEY` を保管庫に入れる
- [ ] D-10 データベース（Cloud SQL。`sql_tier`、`sql_availability_type`）と、Control Plane のディスク `af-cp-data`（20 GiB）。ディスクはどれも Terraform が作る StorageClass が `reclaimPolicy: Delete` で作るため、クレームを消すとディスクも消える（[撤去する](teardown.ja.md)）
- [ ] D-11 データベースのバックアップを何日残すか（`sql_backup_retention_days`、既定は 7）と、最初に起動したあとの `af-cp-data` のスナップショットの予定。メンバーのホームはバックアップされない（[残すべきもの](backup.ja.md#残すべきもの)）

### 外向きの通信

- [ ] D-13 ワークスペースは Cloud NAT の固定アドレスから出る。外向きの通信は記録でき、許可リストも育てられるが、GKE では制限を強制できない（[縛れる範囲](../secure/egress.ja.md#縛れる範囲)）。記録を Cloud Storage に保存するか（`egress_archive`。[外向き通信のイベントを保存する](gke.ja.md#外向き通信のイベントを保存する任意)）

### イメージ

- [ ] D-14 版。Control Plane はオーバーレイの `kustomization.yaml` の `images:`、ワークスペースは `workspace_image`。公開レジストリからか、自前の Artifact Registry のリポジトリからか（`artifact_registry_repository`）

## 構築した日にすること

1. 証明書が `ACTIVE` になり、`https://<fqdn>` が開き、`SUPER_ADMIN_EMAILS` のアカウントでサインインできることを確かめます。そのあと [GKE に構築する](gke.ja.md#8-確かめる) の手順 8 を通します
2. `terraform.tfvars` とオーバーレイのコピーを、このリポジトリのクローンではなく、自分のリポジトリか保管庫に置きます（[クローンの外に置く](gke.ja.md#クローンの外に置く)）
3. `af-cp-data` にスナップショットの予定を入れます（[スナップショットの予定を入れる](backup.ja.md#スナップショットの予定を入れる)）
4. 外向きのアドレス（`terraform output nat_address`）を調べ、許可リストを管理する人に渡します

## ほかのクラスターで立てるとき

Terraform を使わないため、GKE で Terraform がしていることを自分でします（[ほかのクラスターに構築する](other-clusters.ja.md)）。

- [前提条件](overview.ja.md#前提条件) の P1〜P15 はすべて自分で満たし、確かめる仕組みもありません。1 つでも欠けたクラスターでも動きますが、ワークスペースは隔離されません
- Postgres（P12）、DNS のゾーンと証明書、Control Plane の前に置く入口、StorageClass も自分で用意します
- 上の決めることはそのまま当てはまります。設定先は `terraform.tfvars` ではなく、オーバーレイの `cp.env` と `deployment.yaml` になります

## 記入例

架空の値で埋めた例です。決めたことを、この形で書き残します。

| 番号・項目 | 場所 | 設定 | 例 |
|---|---|---|---|
| プロジェクトとリージョン | `terraform.tfvars` | `project_id` / `region` | `<プロジェクト ID>` / `asia-northeast1` |
| 接頭辞 | `terraform.tfvars` | `name_prefix` | `af-prod` |
| レンジ | `terraform.tfvars` | `node_cidr` / `pod_cidr` / `service_cidr` | `10.10.0.0/20` / `10.20.0.0/14` / `10.24.0.0/20`（既定） |
| 形 | `terraform.tfvars` | `zonal_cluster` / `sql_availability_type` | `false` / `REGIONAL`（既定） |
| D-01 Console の名前 | `terraform.tfvars`、`cp.env` | `fqdn` / `dns_zone` / `PUBLIC_DOMAIN` / `PUBLIC_BASE_URL` | `af.example.com` / `<ゾーンの名前>` / `af.example.com` / `https://af.example.com` |
| D-12 プレビュー | `terraform.tfvars`、`cp.env` | `preview_domain` / `AF_PREVIEW_DOMAIN` | 空 / 空（使わない） |
| D-04 IdP | `cp.env` | `AF_OIDC_PROVIDERS` / `AF_OIDC_ENTRA_ISSUER` / `AF_OIDC_ENTRA_CLIENT_ID` / `AF_OIDC_ENTRA_TRUST` | `entra` / `https://login.microsoftonline.com/<テナントの GUID>/v2.0` / `<アプリケーション ID>` / `issuer` |
| D-05 許可 | `cp.env` | `AF_OAUTH_ALLOWED_DOMAINS` | `example.co.jp` |
| D-06 管理者 | `cp.env` | `SUPER_ADMIN_EMAILS` | `admin@example.co.jp` |
| D-07 入れ方 | `cp.env` | `AF_PROVISION` | `invite`（足した） |
| D-11 データベースのバックアップ | `terraform.tfvars` | `sql_backup_retention_days` | `7`（既定） |
| D-14 版 | `kustomization.yaml`、`terraform.tfvars` | `newTag` / `workspace_image` | `<リリースの版>` / `ghcr.io/k-k1/agent-fleet/workspace:<リリースの版>` |
| D-09 シークレット | Secret `af-cp-secrets` | `AF_MASTER_KEY` / `AF_COOKIE_SECRET` / `AF_OIDC_ENTRA_CLIENT_SECRET` | 生成した値（このページには書かない）。控えを入れた保管庫: `<保管庫の名前>` |

## 関連

- [GKE に構築する](gke.ja.md)
- [Kubernetes 構成の全体像](overview.ja.md)
- [ほかのクラスターに構築する](other-clusters.ja.md)
- [配備で決めること](../../ref/deploy-decisions.ja.md)
- [デプロイ先を選ぶ](../choose.ja.md)
