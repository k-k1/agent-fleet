---
audience: "Kubernetes（GKE）デプロイメントのバックアップを管理する SRE（クラスターとクラウドの管理権限が必要）"
source_of_truth: "`deploy/kubernetes/` のマニフェストと `deploy/gcp/gke/` の Terraform"
---

# バックアップ・復元する

[English](backup.md) | 日本語

GKE デプロイメントで、Control Plane（CP）のディスクに定期スナップショットを設定します。稼働中のデータベースとディスクに影響を与えずに復元を検証できます。

## 前提条件

[GKE に構築する](gke.ja.md#シェル変数)のシェル変数を設定し、`kubectl` のコンテキストが対象クラスターを指していることを確認してください。

## バックアップ対象

データベースと CP のディスクを一組として保護します。

| リソース | バックアップ対象 |
|---|---|
| データベース（Cloud SQL） | すべての行 |
| CP のディスク（claim `af-cp-data`、`WS_DATA` の `/var/lib/af-cp`） | 内部 Git プロバイダーのベアリポジトリと LFS オブジェクト、Git トークンのキー |

リポジトリと LFS オブジェクトが失われると、データベース内のリポジトリ一覧だけでは復元できません。Git トークンのキーを変更すると、発行済みトークンがすべて無効になります。

Terraform は Cloud SQL の自動バックアップとポイントインタイムリカバリを有効にします。`sql_backup_retention_days` のデフォルトは 7 日です。`AF_MASTER_KEY` は別途シークレットストアに保管します（P14）。

> [!WARNING]
> データベースとディスクの両方で整合したバックアップを取得するには、先に CP を停止します。定期バックアップは異なる時刻に実行されるため、その間にプッシュされたリポジトリが片方にしか含まれない場合があります。
> このバージョンではワークスペースのホームディレクトリはバックアップされません。ディスクを失うと、ホームディレクトリも失います。

### CP のディスクを探す

復元によってディスクが置き換わるため、復元後はディスク名とゾーンを再確認します。

```bash
PV="$(kubectl -n "$PREFIX-cp" get pvc af-cp-data -o jsonpath='{.spec.volumeName}')"
HANDLE="$(kubectl get pv "$PV" -o jsonpath='{.spec.csi.volumeHandle}')"   # projects/<p>/zones/<z>/disks/<name>
ZONE="$(echo "$HANDLE" | cut -d/ -f4)"; DISK="${HANDLE##*/}"
```

## スナップショットをスケジュールする

CP の初回起動後と、復元でディスクを置き換えた後に設定します。スケジュールは claim ではなくディスクに関連付けられます。

```bash
gcloud compute resource-policies create snapshot-schedule "$PREFIX-cp-data" --project "$PROJECT" \
  --region "$REGION" --daily-schedule --start-time 02:00 --max-retention-days 14   # 1 回だけ。UTC で、ちょうどの時刻
gcloud compute disks add-resource-policies "$DISK" --zone "$ZONE" --project "$PROJECT" \
  --resource-policies "$PREFIX-cp-data"
```

毎日取得するスナップショットは、元のディスクが存在する間は 14 日で失効します。復元や撤去によって元のディスクを削除しても、`--on-source-disk-delete` のデフォルトが `keep-auto-snapshots` であるため、手動で削除するまでは復元に使用できます。

以下のリハーサルやアップグレードで手動取得したスナップショットも、自動では削除されません。不要になったら `gcloud compute snapshots delete <name> --project "$PROJECT"` で削除します。

## スナップショットからディスクとボリュームを作成する

ディスクの復元リハーサルと[アップグレード時のロールバック](upgrade.ja.md#バックアップからロールバックする)では、スナップショットからディスクを作成し、事前プロビジョニングした PersistentVolume として Kubernetes に登録します。

- StorageClass が動的に作成するボリュームと異なり、この PersistentVolume にはゾーンを明示する必要があります。
- `nodeAffinity` を指定しないと、Pod がシステムプールの別のゾーンに配置される場合があります。そのゾーンではディスクをアタッチできず、Pod は起動しません。

`ZONE` は[CP のディスクを探す](#cp-のディスクを探す)で取得した値を使用します。

| 変数 | 値 |
|---|---|
| `NAME` | 新しいディスクとボリュームの名前。以前の復元で使用したディスクとの競合を避けるため、復元ごとに一意の名前を指定します。 |
| `CLAIM` | ボリュームを使用する claim の名前です。 |
| `SNAP` | スナップショットの名前です。 |

既存のリソースを変更する前に、最初のコマンドでディスクを作成します。

```bash
gcloud compute disks create "$NAME" --zone "$ZONE" --project "$PROJECT" \
  --source-snapshot "$SNAP" --type pd-balanced
SIZE="$(gcloud compute disks describe "$NAME" --zone "$ZONE" --project "$PROJECT" --format='value(sizeGb)')"
```

次に、claim `$CLAIM` 用の PersistentVolume を作成します。

```bash
kubectl apply -f - <<YAML
apiVersion: v1
kind: PersistentVolume
metadata:
  name: $NAME
spec:
  capacity: { storage: ${SIZE}Gi }
  accessModes: ["ReadWriteOnce"]
  persistentVolumeReclaimPolicy: Retain      # 確かめ終わるまで。それぞれの手順を参照
  storageClassName: $PREFIX-workspace
  claimRef: { namespace: $PREFIX-cp, name: $CLAIM }
  csi:
    driver: pd.csi.storage.gke.io
    volumeHandle: projects/$PROJECT/zones/$ZONE/disks/$NAME
    fsType: ext4
  nodeAffinity:
    required:
      nodeSelectorTerms:
        - matchExpressions:
            - { key: topology.gke.io/zone, operator: In, values: ["$ZONE"] }
YAML
```

## データベースの復元をリハーサルする

構築後と、データベースの設定を変更するたびに実施します。本番インスタンスは変更しません。

```bash
gcloud sql instances clone "$PREFIX-pg" "$PREFIX-pg-rehearsal" --project "$PROJECT" \
  --point-in-time "$(date -u -d '-15 min' +%Y-%m-%dT%H:%M:%SZ)"
# gcloud は 10 分ほどで待つのをやめることがある（"taking longer than expected"）が、複製は続いている。
# 表示されたオペレーションの終わりか、複製の状態が RUNNABLE になるまで待つ:
#   gcloud beta sql operations wait --project "$PROJECT" --timeout unlimited <operation>
#   gcloud sql instances describe "$PREFIX-pg-rehearsal" --project "$PROJECT" --format='value(state)'
# 「4. データベースの権限を付ける（最初の 1 回）」と同じ方法で複製に接続し、データがあることを確かめる:
#   SELECT count(*) FROM identity;  SELECT max(at) FROM audit_log;
gcloud sql instances patch "$PREFIX-pg-rehearsal" --project "$PROJECT" --no-deletion-protection
gcloud sql instances delete "$PREFIX-pg-rehearsal" --project "$PROJECT"
```

- 複製への接続には、[GKE のデータベース権限設定](gke.ja.md#4-データベース権限を付与する初回のみ)と同じ psql Pod の手順を使用します。
- 複製は本番インスタンスの削除保護を継承します。削除保護を解除しないと、削除コマンドは "The instance is protected" で失敗します。
- 削除保護を解除するのは**複製（`$PREFIX-pg-rehearsal`）だけ**です。Terraform が本番の `$PREFIX-pg` に設定した削除保護は、誤削除を防ぐために維持します。

## ディスクの復元をリハーサルする

スナップショットを別のディスクに復元し、データを読み取って検証してから削除します。ディスクの作成が成功しても、データが復元できたことは確認できません。

スナップショットを取得する前に、次の手順で検証データを用意します。

1. 内部 Git プロバイダー経由でテスト用リポジトリに検証用コミットをプッシュし、コミット ID を記録します。
2. LFS を使用する場合は、そのコミットでファイルを 1 つ LFS で追跡し、OID とサイズを記録します。OID は `git lfs ls-files -l`、サイズは `wc -c` で確認します。

既存の LFS オブジェクトだけを検査すると、LFS オブジェクトが 1 つもないスナップショットも検査に合格します。

本番の claim を変更せずに、次を実行します。

```bash
NAME="$PREFIX-cp-data-rehearsal-$(date +%Y%m%d%H%M)" CLAIM=af-cp-data-rehearsal SNAP=<snapshot>
SENT_REPO="git/<tenant slug>/<test repo>.git" SENT_REF=refs/heads/<branch> SENT_COMMIT=<commit id>
LFS_OID=<oid, or empty without LFS> LFS_SIZE=<bytes, or empty>
LFS_PATH=""; [ -n "$LFS_OID" ] && LFS_PATH="$SENT_REPO/lfs/objects/${LFS_OID:0:2}/${LFS_OID:2:2}/$LFS_OID"
# ……「スナップショットからディスクとボリュームを作る」の両方の部分……
IMAGE="$(kubectl -n "$PREFIX-cp" get deployment af-cp -o jsonpath='{.spec.template.spec.containers[?(@.name=="cp")].image}')"
kubectl apply -f - <<YAML
apiVersion: v1
kind: PersistentVolumeClaim
metadata: { name: $CLAIM, namespace: $PREFIX-cp }
spec:
  accessModes: ["ReadWriteOnce"]
  storageClassName: $PREFIX-workspace
  volumeName: $NAME
  resources: { requests: { storage: ${SIZE}Gi } }
---
apiVersion: v1
kind: Pod
metadata: { name: af-cp-data-rehearsal, namespace: $PREFIX-cp }
spec:
  restartPolicy: Never
  nodeSelector: { agent-fleet.io/pool: system }
  securityContext:
    runAsNonRoot: true
    runAsUser: 1000
    runAsGroup: 1000
    seccompProfile: { type: RuntimeDefault }
  containers:
    - name: check
      image: $IMAGE
      command: ["sh", "-c"]
      args:
        - |
          set -e; cd /data; ls -la
          test -d git || { echo "FAIL: no git/"; exit 1; }
          for r in git/*/*.git; do git --git-dir="\$r" fsck --no-dangling >/dev/null; echo "fsck ok \$r"; done
          test "\$(git --git-dir="$SENT_REPO" rev-parse "$SENT_REF")" = "$SENT_COMMIT" \
            || { echo "FAIL: sentinel commit"; exit 1; }
          echo "sentinel commit ok"
          if [ -n "$LFS_PATH" ]; then
            test -f "$LFS_PATH" || { echo "FAIL: sentinel LFS object missing"; exit 1; }
            test "\$(wc -c < "$LFS_PATH")" -eq "$LFS_SIZE" || { echo "FAIL: sentinel LFS size"; exit 1; }
            test "\$(sha256sum "$LFS_PATH" | cut -c1-64)" = "$LFS_OID" || { echo "FAIL: sentinel LFS hash"; exit 1; }
            echo "sentinel lfs ok"
          fi
          find git -path '*/lfs/objects/*' -type f > /tmp/lfs; n=0
          while read -r f; do
            test "\$(sha256sum "\$f" | cut -c1-64)" = "\$(basename "\$f")" || { echo "FAIL: \$f"; exit 1; }
            n=\$((n + 1))
          done < /tmp/lfs
          echo "lfs objects present and intact: \$n"
      env: [{ name: HOME, value: /tmp }]
      securityContext:
        allowPrivilegeEscalation: false
        readOnlyRootFilesystem: true
        capabilities: { drop: ["ALL"] }
      volumeMounts:
        - { name: data, mountPath: /data, readOnly: true }
        - { name: tmp, mountPath: /tmp }
  volumes:
    - name: data
      persistentVolumeClaim: { claimName: $CLAIM, readOnly: true }
    - name: tmp
      emptyDir: {}
YAML
kubectl -n "$PREFIX-cp" get pvc "$CLAIM"                 # Bound で、相手は $NAME
kubectl -n "$PREFIX-cp" wait --for=jsonpath='{.status.phase}'=Succeeded pod/af-cp-data-rehearsal --timeout=600s
kubectl -n "$PREFIX-cp" logs af-cp-data-rehearsal       # リポジトリごとの "fsck ok"、"sentinel commit ok"、"sentinel lfs ok"
kubectl -n "$PREFIX-cp" get pod af-cp-data-rehearsal -o wide   # ノードが $ZONE にある
```

### 合格基準

次の条件をすべて確認します。

- claim がバインドされています。
- Pod がディスクのゾーンで UID 1000 として実行され、`Succeeded` で終了しています。
- すべてのリポジトリが `fsck` に合格しています。
- 検証用コミットが記録した ID と一致しています。
- LFS を使用する場合は、検証用オブジェクトが期待するパスにあり、記録したサイズとハッシュに一致しています。他のオブジェクトも、それぞれのハッシュがファイル名と一致しています。

初回は検証が失敗することも確認します。以下の変更を 1 つずつ試し、毎回 Pod を削除してから再適用します。いずれの場合も `FAIL:` の行を出力し、`Failed` で終了することを確認します。

- `SENT_COMMIT` を 1 文字変更します。
- `LFS_OID` を 1 文字変更して、対象オブジェクトが存在しない状態にします。
- `LFS_SIZE` に異なる値を設定します。

### クリーンアップ

検証用リソースをすべて削除します。ボリュームの回収ポリシーは `Retain` のため、ディスクは明示的に削除するまで残ります。

```bash
kubectl -n "$PREFIX-cp" delete pod af-cp-data-rehearsal
kubectl -n "$PREFIX-cp" delete pvc "$CLAIM"
kubectl delete pv "$NAME"
gcloud compute disks delete "$NAME" --zone "$ZONE" --project "$PROJECT"
```

## 復元時間を記録する

各リハーサルの日付と所要時間を記録し、復旧時間の見積もりに使用します。

以下はデータがほとんどない環境での測定例です。実データでは各作業にさらに時間がかかります。

| 作業 | かかった時間 |
|---|---|
| データベースの複製 | 約 10 分 |
| ディスクのスナップショット | 61 秒 |
| スナップショットからのディスク | 26 秒 |
| 確認用の Pod | 48 秒 |

## 関連

- [CP をアップグレードする](upgrade.ja.md)：アップグレード前のバックアップと復元手順
- [バックアップして復元する](../run/backup-restore.ja.md)：ほかの形態
- [GKE デプロイメントを撤去する](teardown.ja.md)：撤去のあとに残るスナップショット
