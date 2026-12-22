---
audience: "Kubernetes の Control Plane を更新する SRE（クラスターとクラウドの管理権限が必要）"
source_of_truth: "`deploy/kubernetes/` のマニフェストと CP のホームディレクトリ移行処理"
---

# CP をアップグレードする

[English](upgrade.md) | 日本語

Kubernetes デプロイメントの Control Plane（CP）をアップグレードします。以前のバージョンに戻す場合は、以前のイメージとデータベースおよびディスクの両方のバックアップを使用します。

## 前提条件

- [GKE に構築する](gke.ja.md#シェル変数)のシェル変数を設定し、`kubectl` が対象クラスターを指していることを確認してください。
- リリースノートやバックアップなどの一般的な注意事項は[アップグレードする](../run/upgrade.ja.md)を参照してください。

Deployment の更新戦略は `Recreate` です。同じデータベースに対して 2 つの CP が同時に稼働することはありません。アップグレード時は CP の Pod が完全に停止して書き込みがなくなってからバックアップを取得します。

> [!WARNING]
> CP は起動時にデータベースをマイグレーションします。ダウングレードするには、アップグレード前のバックアップから復元してください。

## アップグレードする

1. CP を止め、**Pod が消えるまで待ちます**（スケールは非同期です）。
   ```bash
   kubectl -n "$PREFIX-cp" scale deployment/af-cp --replicas=0
   kubectl -n "$PREFIX-cp" wait --for=delete pod -l app.kubernetes.io/name=af-cp --timeout=300s
   ```
2. 両方のバックアップを取り、それぞれ終わるのを待ちます。`DISK` と `ZONE` は [CP のディスクを探す](backup.ja.md#cp-のディスクを探す) の方法で取得します。
   ```bash
   gcloud sql backups create --instance "$PREFIX-pg" --project "$PROJECT" --description "before <version>"
   gcloud compute snapshots create "$PREFIX-cp-data-before-<version>" --project "$PROJECT" \
     --source-disk "$DISK" --source-disk-zone "$ZONE"
   ```
3. オーバーレイの `images:` に新しいタグを設定して適用します。`kubectl apply` がレプリカを 1 に戻します。
   ```bash
   kubectl apply -k "$OVERLAY"
   kubectl -n "$PREFIX-cp" rollout status deployment/af-cp
   ```

ワークスペースのイメージは、`deployment.yaml` の `workspaceImage` に従います。

- 動いているワークスペースは、起動したときのイメージのままです。
- 次の起動で、そのタグの今のダイジェストに固定されます。
- 古いイメージのままのワークスペースには、Console が古いことを示します。現在の固定を確かめない Agent が動いているワークスペースは、MCP カタログから固定した定義を守らないので、頼る前に停止して起動し直します（[MCP カタログから配布した定義に頼る前に](../run/upgrade.ja.md#mcp-カタログから配布した定義に頼る前に)）。

## バックアップからロールバックする

以前のイメージとアップグレード手順 2 のバックアップを組み合わせて復元します。移行済みのデータベースに以前のイメージを接続すると、安全にロールバックできません。

1. アップグレード手順 1 と同様に CP を停止し、Pod の終了を待ちます。動作中の CP が復元中のデータベースに書き込まないよう、Pod が終了してから復元を開始します。
2. データベースを復元します。
   ```bash
   gcloud sql backups list --instance "$PREFIX-pg" --project "$PROJECT"
   gcloud sql backups restore <backup-id> --restore-instance "$PREFIX-pg" --project "$PROJECT"
   ```
   v0.60.0 より新しいバージョンに戻す場合は、手順 4 で CP を起動する前に、復元された Microsoft Teams への投稿の許可を停止します（[別の方法でデータベースを復元したあと](../run/backup-restore.ja.md#別の方法でデータベースを復元したあと)）。
3. スナップショット取得後に内部 Git プロバイダーを使用した場合は、CP のディスクを復元します。使用していない場合は、claim `af-cp-data` を現在のディスクにバインドしたまま手順 4 に進みます。

   現在のディスクを保持したまま、[スナップショットからディスクとボリュームを作成する](backup.ja.md#スナップショットからディスクとボリュームを作成する)の手順で新しいディスクを作成します。新しいディスクを作成できた場合にのみ claim の参照先を切り替えます。ディスクの作成に失敗した場合、既存のディスクと claim は変更されません。
   ```bash
   OLD_PV="$PV" OLD_DISK="$DISK"                      # 「CP のディスクを探す」から
   NAME="$PREFIX-cp-data-restore-$(date +%Y%m%d%H%M)" CLAIM=af-cp-data SNAP="$PREFIX-cp-data-before-<version>"
   # ……「スナップショットからディスクとボリュームを作る」のディスクの部分……
   kubectl patch pv "$OLD_PV" -p '{"spec":{"persistentVolumeReclaimPolicy":"Retain"}}'   # 古いディスクを残す
   kubectl -n "$PREFIX-cp" delete pvc af-cp-data
   # ……「スナップショットからディスクとボリュームを作る」のボリュームの部分……
   ```
   手順 4 の前にやめるときは、新しいボリュームを消し、古いボリュームにバインドされた claim を作り直します（`kubectl patch pv "$OLD_PV" -p '{"spec":{"claimRef":null}}'` のあと、`volumeName: $OLD_PV` の claim `af-cp-data`）。
4. オーバーレイを以前のタグに戻し、`kubectl apply -k` で適用します。手順 3 を実行した場合は、再作成された claim が復元したボリュームにバインドされます。手順 3 を省略した場合は、claim は元のボリュームにバインドされたままです。

   claim のバインド先と、CP がディスクと同じゾーンで稼働することを確認します。
   ```bash
   kubectl -n "$PREFIX-cp" get pvc af-cp-data          # Bound。VOLUME は手順 3 を実行したなら $NAME、飛ばしたなら元のボリューム
   kubectl -n "$PREFIX-cp" rollout status deployment/af-cp
   kubectl -n "$PREFIX-cp" get pods -o wide -l app.kubernetes.io/name=af-cp   # $ZONE のノード
   ```
5. **手順 3 を実行した場合のみ**、復元後にサインインとリポジトリのクローンを確認し、次の後処理を行います。
   - 古いディスクを削除します。
   - 復元したボリュームの回収ポリシーを StorageClass の `Delete` に戻し、破棄や撤去で削除されるようにします。
   - 新しいディスクにスナップショットスケジュールを移します。

   ```bash
   echo "old: $OLD_PV $OLD_DISK  new: $NAME"          # 3 つとも、このシェルの手順 3 で設定したもの。空なら止める
   kubectl delete pv "$OLD_PV"
   gcloud compute disks delete "$OLD_DISK" --zone "$ZONE" --project "$PROJECT"
   kubectl patch pv "$NAME" -p '{"spec":{"persistentVolumeReclaimPolicy":"Delete"}}'
   # 「CP のディスクを探す」のブロックで PV・HANDLE・ZONE・DISK を読み直してから:
   gcloud compute disks add-resource-policies "$DISK" --zone "$ZONE" --project "$PROJECT" \
     --resource-policies "$PREFIX-cp-data"
   ```

   手順 3 を省略した場合は、元のディスクとスナップショットスケジュールをそのまま使用します。

## ホームディレクトリの配置より前のバージョンに戻す

現在のレイアウトでは、ワークスペースのホームディレクトリはホーム用 claim の `.af-home` にあります。このレイアウトで最初に起動すると既存のホームを移動し、状態用 claim に記録します。

> [!WARNING]
> 以前の CP は `.af-home` レイアウトに対応していません。このレイアウトで起動したワークスペースがある場合は、ホームディレクトリを元に戻してから以前の CP で操作します。

| 以前の CP での操作 | 影響 |
|---|---|
| ワークスペースの起動 | Pod は claim のルートをホームディレクトリとしてマウントします。ファイルは `.af-home` に残りますが、メンバーにはほぼ空のホームディレクトリが表示されます。 |
| メンバーの「**クリーンアップ**」または管理者の「**ホームのクリーンアップ**」 | `.af-home` ごと削除するため、移行済みのホームディレクトリとログイン状態が失われます。 |
| 「**作り直す**」 | claim のルートの `repos` のみ削除します。移行された `~/repos` は `.af-home` 内に残り、メンバーには表示されません。 |

1. すべてのワークスペースを停止します。ホームを元に戻すまで、以前の CP で起動、作り直し、ホームのクリーンアップを実行しないでください。
2. ワークスペースを 1 つずつ復元します。ホーム用ディスクのスナップショットを取得し、対象ワークスペースを停止したままワークスペースイメージから Pod を起動します。

   ワークスペース Pod と同じセキュリティコンテキスト（`dev` ユーザー）を使用し、ホーム用 claim を `/v`、状態用 claim を `/s` にマウントします。Pod 内で次のスクリプトを `sh -s` で実行します。
   ```bash
   V=/v R=/s/wipe/layout
   set -eu
   cd "$V"
   # Stopped after the last move: only the record is left to remove.
   if [ "$(cat -- "$R" 2>/dev/null)" = reverting ] && [ ! -e .af-home ] && [ ! -L .af-home ]; then rm -f -- "$R"; exit 0; fi
   [ -d .af-home ] && [ ! -L .af-home ] || { echo ".af-home is missing or not a directory"; exit 1; }
   [ -f "$R" ] && [ ! -L "$R" ] || { echo "no layout record at $R"; exit 1; }
   st=$(cat -- "$R")
   case "$st" in
     done)
       for e in .[!.]* ..?* *; do
         [ -e "$e" ] || [ -L "$e" ] || continue
         case "$e" in .af-home|lost+found) ;; *) echo "the root holds $e besides the home: see step 3"; exit 1;; esac
       done ;;
     reverting) ;;  # a run stopped halfway: carry on
     *) echo "the layout record is not done or reverting"; exit 1 ;;
   esac
   for e in .af-home/.[!.]* .af-home/..?* .af-home/*; do
     [ -e "$e" ] || [ -L "$e" ] || continue
     n=${e#.af-home/}
     case "$n" in .af-home|lost+found) echo "the home holds $n, a name the root keeps"; exit 1;; esac
     if [ -e "$n" ] || [ -L "$n" ]; then echo "$n is both in the home and on the root"; exit 1; fi
   done
   # Only now, with every check passed, mark the move; replaced whole, never truncated.
   if [ "$st" = done ]; then
     if [ -e "$R.tmp" ] || [ -L "$R.tmp" ]; then echo "$R.tmp is in the way"; exit 1; fi
     { echo reverting > "$R.tmp" && mv -fT -- "$R.tmp" "$R"; } || { echo "cannot mark $R"; exit 1; }
   fi
   for e in .af-home/.[!.]* .af-home/..?* .af-home/*; do
     [ -e "$e" ] || [ -L "$e" ] || continue
     n=${e#.af-home/}; ro=
     # Moving a directory rewrites its "..", which needs write permission on it.
     if [ -d "$e" ] && [ ! -L "$e" ] && [ ! -w "$e" ]; then chmod u+w -- "$e"; ro=1; fi
     mv -T -- "$e" "$n"
     [ -z "$ro" ] || chmod u-w -- "$n"
   done
   rmdir .af-home
   rm -f -- "$R"
   ```
   - スクリプトは、記録や移動をする前にすべてを確かめます。既存の名前を上書きする移動はしません。
   - 途中で止まると、記録は `reverting` になります。表示されたことを直してもう一度実行すると、続きから進みます。
   - 終わるまで、そのワークスペースはどちらの CP でも起動しないでください。今のバージョンは `reverting` の記録を拒み、前のバージョンは半分移したルートをマウントします。
   - 移す途中で止まった読み取り専用のディレクトリは、書き込める状態で残ることがあります。
   - 記録が消えたあと、今のバージョンでの次の起動がホームディレクトリをもう一度移します。
3. それでも前の CP でワークスペースが動いてしまったら、今のバージョンはそれを起動し直すのを拒否します。`kubectl logs <pod> -c home-layout` に、claim のルートにホームディレクトリ以外のものがあると出ます。
   - ルートには前の CP のセッションが書いたもの、`.af-home` には移したホームディレクトリがあります。
   - ワークスペースを止めてディスクのスナップショットを取り、同じような Pod の中で、項目ごとにどちらのコピーを残すか決めます。ルートに `.af-home` と `lost+found` だけが残るようにします。または手順 2 のとおりにホームディレクトリを戻します。

## 関連

- [アップグレードする](../run/upgrade.ja.md)
- [バックアップ・復元する](backup.ja.md)
- [Kubernetes デプロイメントの概要](overview.ja.md)
