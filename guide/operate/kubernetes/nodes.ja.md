---
audience: "Kubernetes ノードを管理する SRE（クラスターとクラウドの管理権限が必要）"
source_of_truth: "`deploy/kubernetes/` のマニフェストと CP の Kubernetes アダプター"
---

# ノードを交換してワークスペースを復旧する

[English](nodes.md) | 日本語

ワークスペースへの影響を抑えて Kubernetes ノードを計画的に交換します。応答しなくなったノードからワークスペースを復旧する手順と、破棄後に残ったリソースのクリーンアップ手順も説明します。

## 前提条件

[GKE に構築する](gke.ja.md#シェル変数)のシェル変数を設定し、`kubectl` のコンテキストが対象クラスターを指していることを確認してください。

Control Plane（CP）は Node に対する権限を持ちません。以下の手順で CP に Node の権限を付与する必要はありません。

## 計画的にノードを交換する

ノードの drain だけではワークスペースは停止しません。`replicas: 1` が維持されるため、StatefulSet は別のノードで Pod を直ちに再作成します。メンバーのセッションは切断されますが、ワークスペースは自動で復旧し、使用する容量への課金が続きます。次の手順で、drain の前にワークスペースを停止します。

1. ノードを **cordon**して、新しい Pod が置かれないようにします。
   ```bash
   kubectl cordon <node>
   ```
2. **CP からワークスペースを止めます。** 起動中のものも対象です。まず一覧を出します。
   ```bash
   kubectl -n "$PREFIX-ws" get pods -l agent-fleet.io/workspace --field-selector spec.nodeName=<node> \
     -o custom-columns=POD:.metadata.name,WORKSPACE:.metadata.labels.agent-fleet\\.io/workspace
   ```
   メンバーごとの詳細で「**ワークスペースを強制停止**」を使います（[ワークスペースを強制停止する](../../admin/resources/idle-stop.ja.md#ワークスペースを強制停止する)）。一覧が空になるまで待ちます。CP の停止操作は、Pod が消えてから完了します。
3. **drain**します。
   ```bash
   kubectl drain <node> --ignore-daemonsets --delete-emptydir-data
   ```
4. ノードをアップグレードするか置き換え、戻ってきたら **uncordon**します。
   ```bash
   kubectl uncordon <node>
   ```

- メンバーは、次に使うときにワークスペースを起動し直します。
- ワークスペースの Pod には `cluster-autoscaler.kubernetes.io/safe-to-evict: "false"` が付いているので、使用中のセッションが載っているノードをオートスケーラーが外すことはありません。プールはワークスペースが止まるにつれて縮みます。

### GKE の自動アップグレードを延期する

GKE は、メンテナンスの時間帯（`maintenance_window`）の中で自分でノードをアップグレードします。アップグレードを上の手順だけで行いたいときは、制御したい期間に、範囲が「マイナーとノードのアップグレードなし」のメンテナンスの除外を追加し、ノードのアップグレードを自分で実行します。

```bash
gcloud container clusters update "$PREFIX-gke" --location "$LOCATION" --project "$PROJECT" \
  --add-maintenance-exclusion-name hold-nodes \
  --add-maintenance-exclusion-start <start> --add-maintenance-exclusion-end <end> \
  --add-maintenance-exclusion-scope no_minor_or_node_upgrades
```

## 計画外の drain

計画外の自動アップグレード、ノードの自動修復、プリエンプションが発生すると、ノードの Pod が削除されます。

- 稼働中のワークスペースは切断後、別のノードで自動的に「起動中」から「実行中」へ移行します。CP の操作は不要です。
- メンバーのセッションは終了するため、再接続が必要です。
- ワークスペースが「起動中」のままの場合は、その Pod のイベントを確認してください。それ以外の場合は、運用担当者の対応は不要です。

## 応答しないノードから復旧する

Control Plane は、応答しないノード上のワークスペース Pod を置き換えません。同じホームディレクトリに複数のエージェントが書き込むのを防ぐためです。

- ワークスペースは「起動中」のままになるか、「停止」になっても Pod が残る場合があります。残った Pod は、起動、ホームのクリーンアップ、破棄を妨げます。
- 停止、作り直し、ホームのクリーンアップはエラーになります。

> [!WARNING]
> 復旧操作を開始する前に、古いプロセスが実行を継続できないことを運用担当者が Google Cloud 側で確認してください。

1. ノードに対応する VM を特定し、停止済みまたは削除済みであることを **Google Cloud 側で**確認します。Kubernetes の状態だけでは判定できません。
   ```bash
   gcloud compute instances describe <node> --zone <zone> --project "$PROJECT" --format='value(status)'
   # TERMINATED か "not found" なら確か。RUNNING か応答なしなら確かではない
   ```
   VM が動いているのに届かない（ネットワークの分断）、または状態を読めないときは、**何もしないでください**。エージェントがまだホームディレクトリに書いているかもしれません。
2. そのあとで、Node オブジェクトを消す（`kubectl delete node <node>`）か、ボリュームがデタッチされるようにサービス対象外（out-of-service）の taint を付けます。
   ```bash
   kubectl taint nodes <node> node.kubernetes.io/out-of-service=nodeshutdown:NoExecute
   ```
   Node オブジェクトを消しても VM は止まりませんが、taint はボリュームをデタッチします。だから手順 1 が先です。
3. StatefulSet が Pod をほかの場所（ボリュームのゾーン）で作り直します。ノードがなくなるか直ったら、taint を外します。

### GKE のノード自動修復

ノードプールの自動修復が有効な場合は、VM を手動操作する必要はありません。自動修復はデフォルトで有効です。GKE Standard では無効化できます。

- ノードが NotReady を約 10 分間報告すると、GKE は修復を開始します。drain を最大 1 時間待機し、同じ名前で VM を再作成します。[ノードの自動修復](https://docs.cloud.google.com/kubernetes-engine/docs/how-to/node-auto-repair)の「Repair criteria」と「Node repair process」を参照してください。
- 古いノードとともに Pod が削除されると、ワークスペースの停止が完了します。メンバーは次回の起動から通常どおり使用できます。
- 復旧を早める必要がある場合は、運用担当者がノードの VM を停止または削除できます。停止した VM では古いエージェントは動作しません。マネージドインスタンスグループのメンバーに `instances.stop` を実行すると、グループの修復によって VM が再作成され、その後 GKE が古い Node オブジェクトと Pod を削除します。[インスタンスグループの修復](https://docs.cloud.google.com/compute/docs/instance-groups/about-repair)の「Automatically repair a failed VM」を参照してください。

自動修復が無効または機能しない場合は、上の復旧手順に従います。VM が停止したことを確認してから taint を適用してください。

以下は GKE 1.35 で各ケースを 1 回ずつ検証した結果です。所要時間は環境により異なります。

| 操作 | 観測結果 |
|---|---|
| VM の停止 | 約 110 秒の ACPI シャットダウンにより、ノードの削除前に Pod が終了しました。 |
| ゲスト OS の電源断 | インスタンスグループは約 6 秒後に VM を再作成しました。 |
| kubelet を停止後、運用担当者が稼働中の VM を停止 | インスタンスグループの修復が数秒以内に始まりました。VM の削除と taint の適用が同じ秒に発生したため、どちらが Pod を解放したかは特定できませんでした。 |
| kubelet の停止後に待機 | NotReady から 11 分 15 秒後にノードの自動修復が始まり、2 分 44 秒後に完了しました。接続断から 14 分 37 秒後にワークスペース Pod が削除されました。 |

## 残存リソースをクリーンアップする

ワークスペースの破棄処理で削除を確認できなかったリソースは、監査ログに `workspace.destroy … NOT deleted: …` として記録されます。[監査ログの確認手順](alerts.ja.md#ワークスペース破棄後の監査ログ)で対象を特定し、リソースごとに次の対応を行います。

### PersistentVolumeClaim

`pvc:<namespace>/<name>` は `kubectl -n <namespace> get pvc <name>` で確認します。`Terminating` のままなら、Pod がまだ使用しています。`kubectl -n <namespace> get pods -l agent-fleet.io/workspace=<workspace>` で Pod を特定し、終了を待つか、対象ノードの復旧手順を実行します。

### PersistentVolume

`pv:<name>` は `kubectl get pv <name>` で確認します。ボリュームが存在する間は、対応するディスクも残っている可能性があります。ディスクは `kubectl get pv <name> -o jsonpath='{.spec.csi.volumeHandle}'` で特定します。

ボリュームがなくなったら、`gcloud compute disks list --project "$PROJECT" --filter="name~<pv name>"` でディスクも削除されたことを確認します。

### StatefulSet

`statefulset:<namespace>/<name>` は、削除を確認できなかった claim とボリュームをアノテーションに保持するために残されます。列挙されたリソースをすべて処理してから、`kubectl -n <namespace> delete statefulset <name>` で削除します。

### 定期点検

監査ログで見落としたリソースがないか、次を定期的に確認します。

- 未使用ディスク（`gcloud compute disks list --project "$PROJECT" --filter="-users:*"`）
- `Released` 状態のボリューム（`kubectl get pv | grep Released`）
- 対応するメンバーがいない、ワークスペースの Namespace 内の StatefulSet

## ノードのディスク

ワークスペースのノードのブートディスクが大きい（`workspace_boot_disk_gb`）のは、イメージ、コンテナのログ、各 Pod の `/tmp` とエフェメラルストレージを持つからです。

- コンテナのログには上限があります（50 MiB、3 ファイル）。
- kubelet は、空きが 15% を切ると Pod の退避（eviction）を始めます。
- Pod のエフェメラルストレージの上限は定期的に確かめられるだけで、書き込みのたびに強制されるわけではありません。書き込みの速い Pod は、退避される前にディスクを埋めることがあります。それに気づくための仕組みが [ディスクのアラート](alerts.ja.md#アラートの設定) です。

## 関連

- [アラートを設定する](alerts.ja.md)
- [Kubernetes デプロイメントの概要](overview.ja.md#マニフェスト変更時の制約)：ワークスペースの Pod を強制削除しない理由
- [ワークスペースを強制停止する](../../admin/resources/idle-stop.ja.md#ワークスペースを強制停止する)
