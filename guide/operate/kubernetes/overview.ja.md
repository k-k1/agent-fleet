---
audience: "Kubernetes に Agent Fleet を構築して運用する SRE（クラスターとクラウドの管理権限が必要）"
source_of_truth: "`deploy/kubernetes/` のマニフェストと `deploy/gcp/gke/` の Terraform"
---

# Kubernetes デプロイメントの概要

[English](overview.md) | 日本語

Kubernetes デプロイメントの構成、ワークスペースの隔離要件、GKE のディスククォータを説明します。Control Plane（CP）は Deployment として稼働し、各ワークスペースはレプリカ数 0 または 1 の StatefulSet と 2 個の PersistentVolumeClaim（claim）で構成されます。

> [!WARNING]
> Kubernetes ランタイムはプレビューです。GKE Standard で動作を確認しています。本番利用はまだサポートしていません。既知の制約は[ブラウザ機能](#ブラウザ機能の制約)と [GKE のディスククォータ](#ディスククォータgke)を参照してください。

## デプロイメントの構成

| 作成元 | リソース |
|---|---|
| `deploy/gcp/gke` の Terraform（GKE） | VPC、サブネット、固定アドレスの Cloud NAT、クラスター、ノードプール 2 個、Secret 暗号化用の KMS キー、Cloud SQL、ロードバランサーのアドレス、証明書と DNS レコード、StorageClass、IAM 権限 |
| `kubectl apply -k` で適用するオーバーレイ | Namespace 2 個、CP と関連 Service、CP のディスク（`af-cp-data`）、RBAC、NetworkPolicy、クォータ、Gateway と関連ポリシー |
| Console でのワークスペース起動 | ワークスペースごとの StatefulSet、Service、Secret、claim 2 個、必要に応じて一度限りの消去用 Pod（すべてに `agent-fleet.io/workspace=<名前>` ラベル） |

## マニフェストと Terraform の構成

| パス | 用途 |
|---|---|
| `deploy/kubernetes/base/` | 共通マニフェスト。2 つの Namespace、CP の Deployment、Service、サービスアカウントと RBAC、ワークスペースの NetworkPolicy、ResourceQuota と LimitRange の例です。 |
| `deploy/kubernetes/components/params/` | オーバーレイの `deployment.yaml` から Namespace、アドレス範囲、StorageClass、イメージをマニフェストに反映します。 |
| `deploy/kubernetes/components/gke/` | Cloud SQL Auth Proxy サイドカー、Workload Identity、ワークスペース用ノードプール、グローバル外部アプリケーションロードバランサー（Gateway API）、CP の受信ポリシーを追加します。 |
| `deploy/kubernetes/overlays/gke/` | GKE デプロイメント用のオーバーレイです。 |
| `deploy/kubernetes/overlays/generic/` | GKE 以外のクラスター用のオーバーレイです。 |
| `deploy/gcp/gke/` | GKE クラスターと関連リソースを作成する Terraform 構成です。 |

## ブラウザ機能の制約

ワークスペース Pod は Pod Security の `restricted` を使用します。この制限では Chromium のサンドボックスを起動できず、Agent Fleet はサンドボックスなしの起動にも対応しません。

- CP はすべてのワークスペースに `AF_BROWSER_UNAVAILABLE` を設定します。
- Console のブラウザペインは無効になり、理由が表示されます。Agent のブラウザ機能と af のブラウザツールは `browser_unavailable` を返します。
- `workspace-agent browser-smoke` は Chromium の EOF の代わりに、ブラウザ機能が利用できない理由を表示して失敗します。
- 軽量プレビューは使用できます。

クラスターの追加設定は不要です。回避策として seccomp プロファイルや capability を追加しないでください。

## 前提条件

CP は前提条件を検証しません。条件を満たさないクラスターでも起動できますが、ワークスペースの隔離は確保されません。GKE では以下の条件を Terraform が満たします。

| ID | 前提条件 | 理由 |
|---|---|---|
| P1 | Kubernetes **1.33 以降**を使用します。Terraform はリリースチャンネルのデフォルトバージョンでクラスターを作成し、`plan` ごとに下限（`min_master_version`）を確認します。 | 破棄処理が使用する PersistentVolume の削除保護 finalizer は 1.33 から安定版です。 |
| P2 | **NetworkPolicy を強制する** CNI を使用します。GKE では Dataplane V2 を使用します。 | CNI が強制しない場合、ポリシーが受理されても通信は制限されません。 |
| P3 | `volumeBindingMode: WaitForFirstConsumer`、`allowVolumeExpansion: true`、`reclaimPolicy: Delete` を設定し、**ブロックストレージ**を使用する StorageClass を指定します。NFS や Filestore は使用しません。 | `Retain` では破棄後もディスクとその課金が残ります。 |
| P4 | **Secret をアプリケーション層で暗号化**します。GKE では Cloud KMS を使用します。 | Secret にはワークスペースごとの DEK とトークンが含まれます。 |
| P5 | コントロールプレーンのエンドポイントを**非公開にするか、Pod のアドレス範囲を含まない承認済みネットワークに制限**します。制限のない公開エンドポイントはサポートしていません。 | 制限がない場合、ワークスペースから API サーバーに接続できます。 |
| P6 | kubelet の**読み取り専用ポートを閉じ**、ワークスペースノード上の **`hostNetwork` サービスを無効**にします。読み取り専用ポートは GKE のデフォルトと Terraform の両方で無効です。 | Pod は常に自分のノードに接続できます。 |
| P7 | GKE では、ワークスペースを実行できるノードプールすべてで `GKE_METADATA` を使用し、`AF_K8S_NODE_SELECTOR` で配置先をそれらのプールに制限します。 | 制限しない場合、ワークスペースからノードの認証情報にアクセスできます。 |
| P8 | ワークスペースの Namespace やサービスアカウントに対する IAM 権限を、直接にも `principalSet` 経由でも付与しません。Namespace 名には、デプロイメント固有の接頭辞を付けます。 | Workload Identity は、プロジェクト内のどのクラスターでも同じ名前を同一の ID として扱います。 |
| P9 | メンバーにワークスペースの Namespace への Kubernetes API アクセスを許可しません。 | そこで Pod を作成できるメンバーは、全メンバーのホームディレクトリと Secret を読み取れます。 |
| P10 | クラスターは **IPv4 シングルスタック**にします。 | 外向き NetworkPolicy は `::/0` を許可しないため、IPv6 の外向き通信は拒否されます。 |
| P11 | **NodeLocal DNSCache を無効化**するか、そのアドレス宛てのポリシーを追加します。GKE は新規クラスターで有効にしますが、Terraform は無効にします。 | DNS ポリシーは `kube-dns` Pod だけを許可し、`169.254.0.0/16` は拒否します。ポリシーを追加せずキャッシュを有効にすると、ワークスペースの名前解決がすべて失敗します。 |
| P12 | デプロイメント用に **Postgres**を用意します。GKE では Cloud SQL を使用します。 | CP がデータベースとして使用します。 |
| P13 | 運用担当者が、Console の名前用の **DNS ゾーン**と Terraform の**ステートバケット**を用意します。 | Terraform が証明書とステートの管理に使用します。 |
| P14 | `AF_MASTER_KEY` を生成し、**データベースとそのバックアップの外部**に保管します。 | 他のデプロイ形態と同様、キーを失うと暗号化したデータを復号できなくなります。 |
| P15 | **ノード、Pod、Service、コントロールプレーンの範囲を RFC 1918 または `100.64.0.0/10` 内**に設定します。Terraform は `plan` ごとに検証します。 | ワークスペースからノードへの接続を制限します。詳細は以下のとおりです。 |

### ノードとクラスターのアドレス範囲（P15）

- 外向き NetworkPolicy は、上記のプライベート範囲と `169.254.0.0/16` の外にあるアドレスを、`except` を使用しない固定ブロックとして許可します。`deploy/kubernetes/egress-blocks.py` がブロックを生成します。
- Dataplane V2 では、ノードのアドレスを含むブロックを 1 つでも許可すると、ワークスペースは自分のノードと他のノードに接続できます。`except` を指定しても防げません。
- 内部で公開アドレスを使用するクラスターや、GKE のデフォルトの Service 範囲 `34.118.224.0/20` を使用するクラスターでは、その範囲を許可ブロックから除外します。

### 既存クラスターの DNSCache 設定（P11）

既存クラスターで設定を変更すると約 10 分かかり、GKE のバージョンによってはノードが再作成されます。GKE 1.35 の検証では `node-local-dns` Pod のみが削除され、ノードの再作成やワークスペースの再起動は発生しませんでした。

## ディスククォータ（GKE）

各ノードのブートディスクと各 claim は `pd-balanced` のディスクです。`pd-balanced` は、リージョンの **Persistent Disk SSD クォータ**（`SSD_TOTAL_GB`）を使います。新しいプロジェクトでは、リージョンあたり 500 GB です。

使い切ると、オートスケーラーはノードを足せません。スケールアップは `QUOTA_EXCEEDED` で失敗し、ワークスペースの Pod は `Pending` のままになります。

定常状態でデプロイメントが使いうる量を、Terraform の変数（`deploy/gcp/gke/variables.tf`）、CP の claim のサイズ、デフォルトの `pd-balanced` から見積もると次のようになります。

```
zones x (system_node_count x 100 + workspace_max_nodes x workspace_boot_disk_gb)
  + 20                                    the CP's disk (af-cp-data)
  + workspaces x (AF_K8S_HOME_GIB + AF_K8S_STATE_GIB)    50 + 5 by default, more after a resize
  + 20 during a disk rehearsal            the restored copy of the CP's disk
```

- システムプールの 100 GB は GKE のデフォルトのブートディスクで、Terraform は変えません。
- デフォルト値で 2 ゾーン（`system_node_count = 1`、ゾーンあたり `workspace_max_nodes = 4`、`workspace_boot_disk_gb = 200`）なら、ノードだけで 2 x (100 + 4 x 200) = 1800 GB に届きます。
- 新しいプロジェクトの 500 GB は、システムノード 2 台、ワークスペースノード 1 台、ワークスペース 1 つ（2 x 100 + 200 + 20 + 55 = 475 GB）でほぼ使い切ります。2 台目のワークスペースノードは追加されません。

構築前にクォータを引き上げるか、`workspace_max_nodes` と `workspace_boot_disk_gb` を引き下げます。合計に対して余裕を確保するため、次のリソースも計算に含めてください。

| 項目 | クォータへの影響 |
|---|---|
| ノードのアップグレード | 両方のプールが自動アップグレードされます。サージアップグレード時は、GKE のデフォルトでゾーンごとに 1 台とそのブートディスクが追加されます。容量が不足すると `QUOTA_EXCEEDED` で失敗します。 |
| 同じリージョンのディスク | 他のデプロイメントや VM のディスクも同じクォータを使用します。 |
| 停止中のワークスペース | 停止中も claim が残ります。稼働中と停止中の両方を計算に含めます。 |

`storage_class_disk_type` をほかの種類にすると、claim はその種類の割り当てを使います（たとえば `pd-standard` なら `DISKS_TOTAL_GB`）。

割り当てを確かめます。

```bash
gcloud compute regions list --project <project> --flatten=quotas \
  --filter='name=<region> AND quotas.metric=SSD_TOTAL_GB' \
  --format='table(name,quotas.metric,quotas.usage,quotas.limit)'
```

引き上げは、Cloud Console の割り当てのページ（IAM と管理 > 割り当てとシステム上限、そのリージョンの「Persistent Disk SSD (GB)」）か、Cloud Quotas API で行います。

```bash
gcloud services enable cloudquotas.googleapis.com --project <project>
gcloud beta quotas preferences create --project <project> --service compute.googleapis.com \
  --quota-id SSD-TOTAL-GB-per-project-region --dimensions region=<region> \
  --preferred-value <GB> --preference-id <prefix>-ssd-total-gb \
  --justification "Agent Fleet on GKE: node boot disks and workspace volumes"
gcloud beta quotas preferences describe <prefix>-ssd-total-gb --project <project>   # 認められた値
```

2000 GB への引き上げが 1 分ほどで承認された例がありますが、約束ではありません。大きな要求は審査に回ることがあります。

## 必要なツール

| ツール | 用途 |
|---|---|
| `gcloud` と `gke-gcloud-auth-plugin` コンポーネント | GKE に対する `kubectl` の認証（`gcloud components install gke-gcloud-auth-plugin`） |
| `terraform` 1.6 以降 | `deploy/gcp/gke` の適用 |
| `kubectl` | マニフェストの適用（組み込みの Kustomize を使用） |
| `psql` | 初回のみ行うデータベース権限の付与 |

## マニフェスト変更時の制約

- **ワークスペースの Namespace に、同梱のポリシーより広い NetworkPolicy を追加しないでください。** 許可は加算されるため、全 Pod を対象に通信を広げるポリシーは隔離を損ないます。LAN の推論エンジンや社内 Git ホストなどが必要な場合は、宛先ごとにワークスペース Pod を選択し、許可するアドレスとポートを指定します。
- **CP の Role や ClusterRole を拡張しないでください。** Namespace や NetworkPolicy への権限も付与しないでください。CP が侵害されると、付与したロールの範囲にアクセスされます。
- **メインポート（8099）を `af-cp-internal` に追加しないでください。** この内部 Service は、ワークスペースから CP のワークスペース専用リスナーへの接続に使用します。
- **ワークスペース Namespace の Pod Security レベルを下げないでください。** Chromium サンドボックスの `SYS_ADMIN` など、`restricted` を超える権限が必要な機能は提供されません。
- **ワークスペース Pod を強制削除しないでください**（`--force --grace-period=0`）。プロセスの終了を確認せずに Pod 名を解放すると、複数のエージェントが同じホームディレクトリにアクセスできます。[応答しないノードから復旧する](nodes.ja.md#応答しないノードから復旧する)を参照してください。

## Kubernetes 運用ガイド

運用ページのコマンドは、GKE のページで設定するシェル変数（`PROJECT`、`REGION`、`LOCATION`、`PREFIX`、`TF`、`OVERLAY`）を使用します。実行前に `kubectl config current-context` で対象クラスターを確認してください（[GKE に構築する](gke.ja.md#3-kubectl-のコンテキストを設定する)）。

| ページ | 内容 |
|---|---|
| [Kubernetes へのデプロイを準備する](prepare.ja.md) | デプロイメントの前提条件、変更できない設定、構成チェックリスト |
| [GKE に構築する](gke.ja.md) | GKE での Terraform の適用とロードバランサーの検証 |
| [GKE 以外のクラスターにデプロイする](other-clusters.ja.md) | 汎用オーバーレイを使用したデプロイ |
| [CP をアップグレードする](upgrade.ja.md) | バックアップ、アップグレード、ロールバック |
| [バックアップ・復元する](backup.ja.md) | バックアップ対象、スナップショットスケジュール、復元の検証 |
| [アラートを設定する](alerts.ja.md) | Cloud Monitoring のアラート設定 |
| [ノードを交換してワークスペースを復旧する](nodes.ja.md) | 計画的なノード交換、応答しないノードからの復旧、残存リソースのクリーンアップ |
| [GKE デプロイメントを一時停止する](pause.ja.md) | データを保持した一時停止と費用の内訳 |
| [GKE デプロイメントを撤去する](teardown.ja.md) | デプロイメントの撤去と残存リソースのクリーンアップ |

## 関連

- [デプロイ先を選ぶ](../choose.ja.md)
- [デプロイ形態](../../ref/deploy-targets.ja.md)
- [デプロイメントのキーを扱う](../secure/deployment-keys.ja.md)
