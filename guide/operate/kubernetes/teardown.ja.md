---
audience: "GKE デプロイメントを撤去する SRE（Google Cloud プロジェクトとクラスターの管理権限が必要）"
source_of_truth: "`deploy/gcp/gke/` の Terraform と `deploy/kubernetes/` のマニフェスト"
---

# GKE デプロイメントを撤去する

[English](teardown.md) | 日本語

GKE のデプロイメント、データベース、クラスター、ネットワークを削除し、残存リソースをクリーンアップします。

## 前提条件

[GKE に構築する](gke.ja.md#シェル変数)のシェル変数を設定し、`kubectl` のコンテキストが対象クラスターを指していることを確認してください。

> [!WARNING]
> 撤去すると、ワークスペースと Control Plane（CP）のディスク、Cloud SQL インスタンスとそのデータが削除されます。保持するデータは事前にバックアップしてください。Cloud SQL、クラスター、KMS キーには削除保護が設定されています。

## 撤去手順

1. Console で、すべてのメンバーに対して「**ワークスペースを破棄**」を実行します。ディスクも claim とともに削除されます。
2. 保持するデータがある場合は、[CP のアップグレード手順 2](upgrade.ja.md#アップグレードする)に従ってバックアップします。オーバーレイを削除すると claim `af-cp-data` が削除されます。回収ポリシーは `Delete` のため、対応するディスクも削除されます。
3. オーバーレイを削除する前に、[CP のディスクを探す](backup.ja.md#cp-のディスクを探す)に従ってディスク名を記録します。StorageClass が作成したディスクには claim `af-cp-data` の名前ではなく、ボリュームの名前が付きます。削除後は、記録した名前でディスクが残っていないことを確認します。

   オーバーレイを削除して、Namespace、CP、ディスクを撤去します。残存ボリュームやディスクがないことを確認します。途中で中断した復元の `Retain` ボリュームは、`$PREFIX-cp-data-…` というディスクを保持します。残っていれば削除してください。
   ```bash
   # 先に「CP のディスクを探す」のブロックで PV・HANDLE・ZONE・DISK を読む
   kubectl delete -k "$OVERLAY"
   kubectl get pv | grep "$PREFIX-cp"
   gcloud compute disks describe "$DISK" --zone "$ZONE" --project "$PROJECT"   # "not found" と出るはず
   gcloud compute disks list --project "$PROJECT" --filter="name~$PREFIX-cp-data"   # 復元やリハーサルのディスク
   ```
4. Terraform が設定した削除保護をすべて外し、適用してから destroy します。

| リソース | 外すもの |
|---|---|
| クラスター | `deletion_protection = false` |
| Cloud SQL のインスタンス | `deletion_protection = false`（Terraform 自身の保護）と `settings.deletion_protection_enabled = false`（Cloud SQL API の保護。これだけでも削除を拒む）の**両方** |
| KMS キー | `prevent_destroy` を消す |

```bash
$TF apply
$TF destroy
```

## Terraform の削除設定

Terraform は次の削除ポリシーを使用します。

| リソース | 設定 | 理由 |
|---|---|---|
| `google_sql_database.agentfleet`、`google_sql_user.cp` | `deletion_policy = "ABANDON"` | CP のデータベースユーザーは初回起動時に作成したデータベースを所有します。Terraform はこれらを直接削除できないため、削除処理を省略します。Cloud SQL インスタンスの削除時に両方とも削除されます。 |
| `google_service_networking_connection.private_service_access` | `deletion_policy = "REMOVE_PEERING"` | Service Networking はインスタンスの削除後も、長時間にわたって接続を使用中と報告します。この設定では VPC ピアリングを解除して VPC を削除できます。`ABANDON` ではピアリングが残り、VPC を削除できません。 |

`ABANDON` は、全体の destroy に限らず、Terraform がそのリソースを消すときにはいつも API の呼び出しを省きます。

- インスタンスを残したままデータベースやユーザーを設定から消す、それだけを destroy する、または名前を変える（置き換えになる）と、古いデータベースとそのデータ、古い IAM データベースユーザーが、Terraform の管理から外れて Cloud SQL に残ります。
- 意図して消すときは、オーナーと依存関係を解消し、`deletion_policy = "DELETE"` にして先に適用するか、手で片付けます（また管理するなら `terraform import`）。

これらの設定より前に作ったデプロイメントは、`$TF destroy` の前に上の `$TF apply` で設定をステートに記録します。それでもピアリングのせいで VPC の削除が拒まれたら、手で消して destroy し直します。

```bash
gcloud compute networks peerings delete servicenetworking-googleapis-com --network "$PREFIX-vpc" --project "$PROJECT"
```

## 削除時に確認された動作

小規模構成のゾーンクラスターで確認した結果です。

| 項目 | 観測結果と対処 |
|---|---|
| Cloud SQL とネットワーク | 上記の削除ポリシーを適用すると、データベースとユーザーの削除処理は省略されました（0 秒）。Cloud SQL インスタンスは約 2.5 分で削除されました。Service Networking 接続、アドレス範囲、サブネット、VPC は、長時間の待機や手動のピアリング削除なしで削除されました。 |
| 証明書マップ | Gateway コントローラーはクラスター削除後にターゲット HTTPS プロキシを非同期で削除します。最初の `$TF destroy` が `google_certificate_manager_certificate_map` で "already being used by" を返した場合は、約 1 分待って再試行します。3 回の検証のうち 1 回で再試行が必要でした。 |
| プロバイダーのダウンロード | `terraform init` が "connection reset by peer" で失敗した場合は再実行します。 |
| 削除済みの Namespace | ワークスペースの Namespace を先に削除していると、`kubectl delete -k` がその NetworkPolicy について `NotFound` を返し、終了コード 1 で終了します。対象リソースは残りません。 |

Cloud KMS はキーリングを削除できません。キーのバージョンはデフォルトで 30 日後の破棄がスケジュールされます。`kms.tf` は `destroy_scheduled_duration` を設定しません。

そのため、撤去後に同じ `name_prefix` で再構築すると、`kms.tf` は "already exists" を返します。別の接頭辞を使用するか、キーリングとキーを新しい Terraform ステートにインポートします。

## 手動で削除するリソース

- KMS キーは Google Cloud が消さず、バージョンの破棄がスケジュールされるだけです。
- CP のディスクのスナップショットとスナップショットスケジュールは、destroy のあとも残ります。不要になったら `gcloud compute snapshots delete` と `gcloud compute resource-policies delete` で消します。

データベースとユーザーは Cloud SQL インスタンスとともに削除されます。Private Service Access の予約アドレス範囲は `terraform destroy` で削除されます。

## 関連

- [GKE デプロイメントを一時停止する](pause.ja.md)：データを残したまま費用を下げる
- [バックアップ・復元する](backup.ja.md)
- [アイドル停止と強制停止を使う](../run/idle-stop.ja.md)
