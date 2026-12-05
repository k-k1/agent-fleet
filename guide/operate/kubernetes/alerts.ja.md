---
audience: "Google Cloud の監視を設定する GKE デプロイメントの運用担当者"
source_of_truth: "`deploy/kubernetes/` のマニフェストと CP の監査ログ"
---

# アラートを設定する

[English](alerts.md) | 日本語

GKE デプロイメントで Control Plane（CP）の応答停止、ワークスペースの起動失敗、ノードのディスク不足を検知します。ログは Cloud Logging に送信されます。通知を受け取るには Cloud Monitoring でアラートを設定します。

## アラートの設定

| アラート | 設定方法 |
|---|---|
| CP またはデータベースの準備未完了 | `https://<fqdn>/readyz` の稼働時間チェックを設定します。 |
| 証明書の有効期限の接近 | 同じ稼働時間チェックで SSL 証明書の検証と有効期限のアラートを有効にします。 |
| ワークスペースが `Pending` のまま | ワークスペースの Namespace の `FailedScheduling` イベントからログベースの指標を作成し、10 分継続したら通知します。起動ダイアログにも同じ理由が表示されます。 |
| クォータによる起動失敗 | ワークスペースの Namespace で、メッセージに `exceeded quota` を含むイベントからログベースの指標を作成します。 |
| ワークスペースノードのディスク不足 | ワークスペース用プールのノード状態 `DiskPressure` を監視するか、`kubernetes.io/node/ephemeral_storage/allocatable_bytes` と使用量を比較します。 |

## ワークスペース破棄後の監査ログ

ワークスペースの破棄処理で削除を確認できなかったリソースは、データベース内の監査ログに記録されます。この監査ログは Cloud Logging に含まれません。メンバーを削除した後に、次のクエリで確認します。

```sql
SELECT at, target, detail FROM audit_log WHERE action = 'workspace.destroy' AND detail LIKE '%NOT deleted:%'
```

削除を確認できなかったリソースについては、[残存リソースをクリーンアップする](nodes.ja.md#残存リソースをクリーンアップする)を参照してください。

## 関連

- [ノードを交換してワークスペースを復旧する](nodes.ja.md)：ノードのディスクが足りなくなる理由
- [Kubernetes デプロイメントの概要](overview.ja.md#ディスククォータgke)：GKE のディスクの割り当て
