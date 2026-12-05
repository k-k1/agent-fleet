---
audience: "AWS の ECS 配備で、メンバーのホームと Claude の状態を EFS のバックアップから戻す配備管理者"
source_of_truth: "`deploy/aws/ecs/cfn/10-data.yaml`（`EfsBackup*`）、`deploy/aws/ecs/update.sh`・`efs-backup-check.sh`、AWS Backup のドキュメント"
---

# EFS をバックアップ・復元する

[English](backup.md) | 日本語

ECS の配備で、EFS に置いたメンバーのデータを毎日バックアップし、消したり壊したりしたときに戻します。
`Persistence=retain` の配備だけの作業です。

## 全体像

| あなたがやること | 起きること |
|---|---|
| `Persistence=retain` で構築する | `10-data` が、EFS 用のバックアップボールトと、毎日実行するバックアッププランを作る |
| 既存の配備では、変更セットで `10-data` を更新する | `EfsBackup*` の 4 つのリソースが追加される（Control Plane のファイルシステムより古いスタックでは、`CpData*` の 5 つも） |
| アップグレードの前などに、その場でバックアップを取る | 復旧ポイントが 1 つ増える |
| 復旧ポイントから 1 人分を戻す | AWS Backup が、同じファイルシステムの別のディレクトリに復元する。元の場所へは自分で戻す |

## 何を守るのか

`Retain` は、スタックを消してもファイルシステムが残る、という意味だけです。**動いている**ファイルシステムの中で消したり上書きしたりしたものは、その瞬間に失われます。

| 形態 | EFS にあるもの |
|---|---|
| `ecs` | 全員のホームディレクトリ（`/home/<membership>`）と Claude の状態（`/claude-config/<membership>`） |
| `ecs-ec2` | Claude の状態と、残すドットファイル（`/home-keep/<membership>`）。ホームそのものは EBS にある |
| どちらも | 専用のファイルシステム（`CpDataFileSystem`）に、Control Plane のデータルート。内部 git のリポジトリと、その LFS オブジェクト。メンバーがそこにだけ push したものは、これが唯一のコピー |

そのため、`Persistence=retain` では `10-data` が次も作ります。

| リソース | 中身 |
|---|---|
| `EfsBackupVault` | ボールト `<data stack>-efs-<stack id の 16 進 8 桁>`（例: `af-ecs-data-efs-1a2b3c4d`、スタックの出力 `EfsBackupVaultName`）。`DeletionPolicy: Retain` で、復旧ポイントが残っているボールトは AWS が削除を拒否する。ボールトの名前は 50 文字までなので、`retain` ではデータスタックの名前は 37 文字まで（`standup.sh` が確かめる） |
| `EfsBackupPlan` | ルールは 1 つ。毎日 17:00 UTC（02:00 JST）で、各ポイントを `EfsBackupRetentionDays`（既定は **7**、RDS と同じ）日残す |
| `EfsBackupSelection` + `EfsBackupRole` | 対象はメンバーのファイルシステムと、Control Plane のファイルシステム（`CpDataFileSystem`）。AWS 管理のバックアップ用・復元用のポリシーを使う |

- `Persistence=delete` では、どれも作りません
- バックアップは、最初に全体をコピーし、そのあとは増分です。ワークスペースが動いたまま取るので、クラッシュ整合性のバックアップになります
- **自動で復元することはありません。** 復元はいつも、下の手順のどれかです

### スタックが消えてもボールトは残る

- `teardown.sh` は `--purge-retained` なしではボールトを残します。スタックを `retain` から `delete` に切り替えても残ります
- 名前にスタックの ID が入るので、あとで同じスタック名で構築しても衝突しません。`teardown.sh` は、`Persistence` の値に関係なく、すべての `<data stack>-efs-*` のボールトを計画と点検の対象に挙げます
- 1 つだけ衝突する場合があります。**同じ**スタックを `retain` → `delete` → `retain` と切り替えたとき（スタックの ID が変わらない）です。残っているボールトを先に消します（[撤去する](teardown.ja.md#9-retain-の配備で残ったものを消す)）

## 動いている配備でバックアップを有効にする

`update.sh` は `10-data` を触りません。そのため、バックアップはこのスタックを手で更新したときにだけ有効になります。`--parameter-overrides` を付けなければ、パラメータはすべて今の値のままです。変更セットをまず実行せずに作り、中身を確かめてから実行します。

```bash
aws cloudformation deploy --stack-name af-ecs-data --template-file cfn/10-data.yaml \
  --capabilities CAPABILITY_AUTO_EXPAND CAPABILITY_IAM --no-execute-changeset \
  --profile <p> --region <r>
# 変更セットの ARN が表示される
aws cloudformation describe-change-set --change-set-name <arn> \
  --query 'Changes[].ResourceChange.[Action,LogicalResourceId,Replacement]' --output table \
  --profile <p> --region <r>
aws cloudformation execute-change-set --change-set-name <arn> --profile <p> --region <r>
aws backup list-backup-plans --query "BackupPlansList[].BackupPlanName" \
  --profile <p> --region <r>   # af-ecs-data-efs-daily
```

> [!WARNING]
> 変更セットが次のどれかの形で、それ以外を含まないときだけ実行します。特に `FileSystem` と `Db` の `Modify` や `Replacement` があってはいけません。
>
> - ボールトがまだない（`no-vault`）: `EfsBackup*` の 4 つのリソースの *Add*
> - プランがすべてのファイルシステムを選んでいない（`no-plan`）: `EfsBackupSelection` の *Modify*（置き換えになることもあります。復旧ポイントはボールトに残ります）
> - どちらの場合も、Control Plane のファイルシステムより古いデータスタックでは `CpData*` の 5 つのリソースの *Add* も出ます。そのアップグレードの前に、読めるリポジトリを外へ写してください（[Control Plane のデータルート](upgrade.ja.md#control-plane-のデータルート)）
>
> スタックを更新すると、動いているファイルシステムのスループットモードが `EfsThroughputMode` の値に変わります（`10-data.yaml` の警告を参照）。`FileSystem` に `Replacement` があれば、新しい空のファイルシステムに置き換わります。

### 管理画面の通知

`update.sh` と `standup.sh` は、データスタックの状態を `30-ingress` の `EfsBackup` パラメータに書きます。

| 値 | 意味 |
|---|---|
| `present` | バックアップがある |
| `missing` | `retain` なのにバックアップがない。`ecs` / `ecs-ec2` では、super_admin が見る管理画面のすべてのセクションに通知が出る |
| `off` | `retain` ではない |
| 空 | 一度も書かれていない。何も表示しない |

- Control Plane は `AF_EFS_BACKUP` として受け取ります。環境変数を読むだけで、CloudFormation や AWS Backup は読まないので、権限は要りません
- 通知は、最後に `update.sh` を実行した時点の状態を表します。上の変更セットを実行したあと、`update.sh` をもう一度実行すると通知が消えます
- データスタックを読めないときは、パラメータは前の値のまま変わりません

## その場でバックアップを取る

アップグレードの前や、だれかのホームを手で触る前に取ります。Control Plane のリポジトリは、`EfsId` の代わりに `CpDataEfsId` で同じジョブを実行します。

```bash
EFS=$(aws cloudformation describe-stacks --stack-name af-ecs-data \
  --query "Stacks[0].Outputs[?OutputKey=='EfsId'].OutputValue" --output text)
ROLE=$(aws cloudformation describe-stack-resource --stack-name af-ecs-data \
  --logical-resource-id EfsBackupRole --query StackResourceDetail.PhysicalResourceId --output text)
VAULT=$(aws cloudformation describe-stacks --stack-name af-ecs-data \
  --query "Stacks[0].Outputs[?OutputKey=='EfsBackupVaultName'].OutputValue" --output text)
ACCT=$(aws sts get-caller-identity --query Account --output text)
aws backup start-backup-job --backup-vault-name "$VAULT" \
  --resource-arn "arn:aws:elasticfilesystem:<r>:$ACCT:file-system/$EFS" \
  --iam-role-arn "arn:aws:iam::$ACCT:role/$ROLE" --lifecycle DeleteAfterDays=7
```

## 復旧ポイントを選ぶ

新しいものほど後ろに表示されます。

```bash
aws backup list-recovery-points-by-backup-vault --backup-vault-name "$VAULT" \
  --query 'sort_by(RecoveryPoints,&CreationDate)[].[CreationDate,Status,RecoveryPointArn]' --output text
```

## 1 人分のディレクトリを戻す

この節と次の節は、メンバーのファイルシステム（`EfsId`）のためのものです。Control Plane のリポジトリは戻しかたが違います（[Control Plane のリポジトリを戻す](#control-plane-のリポジトリを戻す)）。

AWS Backup は、動いているデータの上には復元しません。同じファイルシステムに復元すると、元のディレクトリと並ぶ新しい最上位ディレクトリ `/aws-backup-restore_<timestamp>/` の下に、元のパスのまま置かれます。1 つのジョブで指定できるパスは 5 つまでです。

戻すパスはランタイムで違います（[何を守るのか](#何を守るのか)）。`ecs-ec2` では `/claude-config/<membership>` と `/home-keep/<membership>`、`ecs` では `/claude-config/<membership>` と `/home/<membership>` です。

```bash
aws backup start-restore-job --recovery-point-arn <rp-arn> \
  --iam-role-arn "arn:aws:iam::$ACCT:role/$ROLE" --resource-type EFS \
  --metadata '{"file-system-id":"<efs-id>","newFileSystem":"false","Encrypted":"true",
    "PerformanceMode":"generalPurpose",
    "ItemsToRestore":"[\"/claude-config/<membership>\",\"/home-keep/<membership>\"]"}'
aws backup describe-restore-job --restore-job-id <id>    # COMPLETED になるまで待つ
```

復元したコピーはどのアクセスポイントの範囲にも入らないので、どのワークスペースからも見えません。元の場所に戻すにはファイルシステムのルートをマウントする必要があります。テンプレートがそのために用意しているロールは 1 つで、Home タスクのロール（`10-data` の出力 `HomeOpsEfsRoleArn`）です。ファイルシステムポリシーは、このロールが IAM 認可と TLS を使ってルートをマウントするのを許します。EFS クライアントの権限を自分では持たないタスクロールでは、マウントに失敗します。

そこで、Home タスクのタスク定義 `af-<ingress スタック>-home-ops` をもとにした使い捨ての Fargate タスクで戻します。この定義には、そのロールとボリューム（ルート `/` を `/mnt/efs` に、転送中の暗号化と IAM 認可をオン）がすでにあります。ただしタスク定義は別に作る必要があります。イメージのエントリポイントは Control Plane で、`--overrides` はコマンドを置き換えられてもエントリポイントは置き換えられないからです。イメージの `sh` は dash なので、スクリプトは POSIX の `sh` で書きます（`<(…)` や配列は使えません）。`TD` には、ここで登録したリビジョンそのものを持たせます。こうすると、`runops` と片付けが、ほかの配備やほかの回のタスク定義を拾うことはありません。

```bash
INGRESS=<ingress スタック>
aws ecs describe-task-definition --task-definition "af-$INGRESS-home-ops" --query taskDefinition \
  | jq --arg f "af-$INGRESS-restore" '{family: $f, taskRoleArn, executionRoleArn, networkMode,
         requiresCompatibilities, cpu, memory, runtimePlatform, volumes,
         containerDefinitions: [.containerDefinitions[0]
           | {name: "ops", image, essential, user, mountPoints, logConfiguration,
              entryPoint: ["sh", "-c"]}]}' > restore-td.json
TD=$(aws ecs register-task-definition --cli-input-json file://restore-td.json \
  --query 'taskDefinition.taskDefinitionArn' --output text); echo "$TD"
```

復元の入力は、同じシェルで一度だけ設定します。`runops` はこれを確かめてから、シェルのコードとしてではなく環境変数としてタスクに渡します。そのため、下のスクリプトはどちらのランタイムでもそのまま使えます。

```bash
M=<membership>; TS=<ts>                  # 復元先は /aws-backup-restore_<ts>
DIRS="claude-config home-keep"           # ecs: DIRS="claude-config home"
```

`runops` は、スクリプトファイルをタスクの中で root として実行し、タスクが止まるまで待ちます。タスクはプライベートサブネット（`00-network` の出力 `PrivateSubnets`）で、Home タスクのセキュリティグループ（`10-data` の出力 `HomeOpsSgId`）を付けて動きます。`EfsWorkspaceIngress=deny` にしたあとは、ワークスペースのセキュリティグループからはファイルシステムに届きません。クラスターは `20-platform` の出力 `ClusterName` です。スクリプトの出力は、ロググループ `/af/<ingress スタック>/ws` のストリーム `home-ops/ops/<タスク ID>` に出ます。

```bash
runops() {
  [ -r "$1" ] && s=$(cat "$1") && [ -n "$s" ] || { echo "cannot read $1: no task started"; return 2; }
  case "$M" in ''|[!A-Za-z0-9]*|*[!A-Za-z0-9_-]*) echo "bad M: no task started"; return 2 ;; esac
  case "$TS" in ''|*[!A-Za-z0-9-]*) echo "bad TS: no task started"; return 2 ;; esac
  case "$DIRS" in "claude-config home-keep"|"claude-config home") ;; *) echo "bad DIRS: no task started"; return 2 ;; esac
  T=$(aws ecs run-task --cluster <cluster> --launch-type FARGATE --task-definition "$TD" \
    --network-configuration 'awsvpcConfiguration={subnets=[<subnet-a>,<subnet-b>],securityGroups=[<home-ops sg>],assignPublicIp=DISABLED}' \
    --overrides "$(jq -n --arg s "$s" --arg m "$M" --arg ts "$TS" --arg d "$DIRS" \
      '{containerOverrides: [{name: "ops", command: [$s], environment: [
         {name: "M", value: $m}, {name: "TS", value: $ts}, {name: "DIRS", value: $d}]}]}')" \
    --query 'tasks[0].taskArn' --output text) && [ -n "$T" ] && [ "$T" != None ] \
    || { echo "run-task failed: no task started"; return 2; }
  echo "task ${T##*/}, log stream home-ops/ops/${T##*/}"
  opswait
}
# opswait: $T のタスクを待つ。3 が返ったらもう一度実行する。これ自身は何も起動しない
opswait() {
  aws ecs wait tasks-stopped --cluster <cluster> --tasks "$T" \
    || { echo "task ${T##*/} has not stopped yet: run opswait again"; return 3; }
  rc=$(aws ecs describe-tasks --cluster <cluster> --tasks "$T" --query 'tasks[0].containers[0].exitCode' --output text)
  echo "task ${T##*/} exit $rc"
  case "$rc" in 0) return 0 ;; 4) return 4 ;; ''|None) return 2 ;; *) return 1 ;; esac
}
```

`runops`（と `opswait`）が返す値:

| 値 | 意味 | すること |
|---|---|---|
| 0 | スクリプトが最後まで終わった | 次へ進みます |
| 1 | スクリプトが途中で失敗した | `swap.sh` なら元に戻します（手順 3）。ほかのスクリプトなら、ログを読んでからもう一度実行します |
| 2 | 何も実行されていない。`run-task` の前に入力かスクリプトが拒まれたか、コンテナが起動しなかった | メッセージかタスクの `stoppedReason` を読み、直してからもう一度実行します |
| 3 | タスクがまだ止まっていない（waiter は 10 分で待つのをやめる） | ほかの値が返るまで `opswait` を繰り返します。それまでは、これらのディレクトリに対してほかに何も実行せず、ワークスペースも起動しません |
| 4 | `swap.sh` が、何も変えないうちに断った | 何も変わっていません。元に戻してはいけません。手順 2 を見てください |

`swap.sh` は、何かを変える前に、ディレクトリごとにその隣に記録 `<membership>.restore-state` を書きます。メンバーにそのディレクトリがあったなら `had`、なかったなら `none` です。`rollback.sh` はこの記録を読みます。そのため、入れ替えがどこまで進んでいても、すべてのディレクトリを元の状態に戻せます。退避した元のディレクトリは戻し、入れ替えで作ったディレクトリは消します。記録は、ほかのものと一緒に `clean.sh` が消します。

1. そのメンバーのワークスペースを止め、起動しないよう頼みます。置き換えるあいだに、だれもディレクトリに書かないようにします
2. ディレクトリを入れ替えます。スクリプトは、何かを変える前にすべてのディレクトリを確かめ、動いているディレクトリを動かす前にすべてをコピーします。1 が返ったら元に戻し（手順 3）、原因を直してからもう一度実行します。4 なら何も変わっていません。復元したコピーが見つからなかったか、前の復元が残した記録か `.before-restore` があったということです。このときは元に戻してはいけません。その記録は前の復元のもので、メンバーがその後に書き込んでいるかもしれないからです。ディレクトリを見てから、前の復元を片付けるか（手順 4）、元に戻すか（手順 3）を自分で決めて行い、そのあとでもう一度入れ替えます。所有者はバックアップしたときのまま、つまりアクセスポイントの uid/gid で戻ります

   ```bash
   cat > swap.sh <<'EOF'
   set -eu
   R="/mnt/efs/aws-backup-restore_$TS"
   cd /mnt/efs
   for d in $DIRS; do
     [ -d "$R/$d/$M" ] || { echo "no restored copy at $R/$d/$M"; exit 4; }
     if [ -e "$d/$M.restore-state" ] || [ -e "$d/$M.before-restore" ]; then
       echo "$d/$M: an earlier restore is not rolled back or cleaned up"; exit 4
     fi
   done
   for d in $DIRS; do
     if [ -e "$d/$M" ]; then echo had > "$d/$M.restore-state"; else echo none > "$d/$M.restore-state"; fi
   done
   for d in $DIRS; do rm -rf "$d/$M.restoring"; cp -a "$R/$d/$M" "$d/$M.restoring"; done
   for d in $DIRS; do
     if [ -e "$d/$M" ]; then mv "$d/$M" "$d/$M.before-restore"; fi
     mv "$d/$M.restoring" "$d/$M"
   done
   for d in $DIRS; do echo "$d/$M: $(cat "$d/$M.restore-state")"; ls -lnd "$d/$M"; done
   EOF
   runops swap.sh
   ```

3. ワークスペースを起動し、メンバーに確かめてもらいます。おかしければ、ワークスペースをもう一度止めて停止したと表示されるまで待ち、元に戻します。起動するのは `runops` が 0 を返してからです

   ```bash
   cat > rollback.sh <<'EOF'
   set -eu
   cd /mnt/efs
   for d in $DIRS; do
     [ -e "$d/$M.restore-state" ] || continue
     rm -rf "$d/$M.restoring"
     case "$(cat "$d/$M.restore-state")" in
       had)  if [ -e "$d/$M.before-restore" ]; then rm -rf "$d/$M"; mv "$d/$M.before-restore" "$d/$M"; fi ;;
       none) rm -rf "$d/$M" ;;
       *)    echo "$d/$M.restore-state: unknown"; exit 1 ;;
     esac
     rm -f "$d/$M.restore-state"
     if [ -e "$d/$M" ]; then ls -lnd "$d/$M"; else echo "$d/$M: absent, as before"; fi
   done
   EOF
   runops rollback.sh
   ```

4. メンバーが確かめたら片付けます。退避したディレクトリと復元したコピーには、消すまで EFS の料金がかかります

   ```bash
   cat > clean.sh <<'EOF'
   set -eu
   cd /mnt/efs
   for d in $DIRS; do rm -rf "$d/$M.before-restore" "$d/$M.restoring" "$d/$M.restore-state"; done
   rm -rf "aws-backup-restore_$TS"
   EOF
   runops clean.sh
   aws ecs deregister-task-definition --task-definition "$TD"
   aws ecs delete-task-definitions --task-definitions "$TD"
   ```

`ecs-ec2` の配備で測った結果: 1 人分の復元ジョブは約 90 秒で終わり、入れ替えたディレクトリは種類・所有者・権限・サイズ・パスのすべてが元と一致しました。

## ファイルシステム全体を戻す

- `ItemsToRestore` なしの同じコマンドで、すべてを動いているファイルシステムの `/aws-backup-restore_<timestamp>/` に復元します。ワークスペースを止めてから、必要なものを同じ使い捨てのタスクで戻します
- 新しいファイルシステムへの復元（`"newFileSystem":"true"`、`file-system-id` なし）は、動いているファイルシステムそのものがなくなったときだけ使います
- 配備を新しいファイルシステムに移すことは、テンプレートの変更だけではできません。`EfsId` は上位のスタックに export されていて、Control Plane は古い ID の上にアクセスポイントを作っています。新しいファイルシステムに復元した場合も、スタックが指しているファイルシステムへディレクトリをコピーします

## Control Plane のリポジトリを戻す

内部 git のリポジトリは `CpDataFileSystem` の `/cp-data/git/<tenant slug>/<repo>.git` にあり、各リポジトリの LFS オブジェクトはその中（`lfs/objects/`）にあります。上のメンバー向けの手順では届きません。このファイルシステムのマウントターゲットは Control Plane のセキュリティグループからの NFS しか受けず、マウントは必ずアクセスポイントを通す必要があり、Control Plane 自身の許可はそのアクセスポイント（`/cp-data`）だけに限られるからです。復元先の `/aws-backup-restore_<timestamp>/` はそのアクセスポイントの外なので、Control Plane からも見えません。

**復元したファイルを Control Plane のパスへ直接コピーしてはいけません。** リポジトリの一部は RDS にあります。行、既定ブランチ、そして LFS オブジェクトをテナントの上限に数える台帳です。リポジトリが一覧に残っていても、台帳の行が消えていることがあります（git の GC は、消した LFS オブジェクトの台帳の行も消します）。そのため、ファイルをそのまま写すと、二度と数えられないオブジェクトがディスクに置かれることがあります。復元したリポジトリは、必ず Control Plane を通した push で戻します。push なら台帳が書かれます。

1. **同じファイルシステムに復元する。** `"file-system-id"` はデータスタックの出力 `CpDataEfsId`、`ItemsToRestore` は `["/cp-data/git/<slug>/<repo>.git"]` のように必要なリポジトリ（または `["/cp-data/git"]`）を指定します。`aws backup describe-restore-job --restore-job-id <id> --query Status --profile <p> --region <r>` が `COMPLETED` になるまで待ちます。Control Plane のパスには何も触れないので、Control Plane は動かしたままで構いません
2. **コピーに届くようにする。** `CpDataFileSystem` に、ルートディレクトリ `/aws-backup-restore_<ts>/cp-data`、POSIX ユーザー `0:0` の一時的なアクセスポイントを作ります。あわせて、そのファイルシステムへの `elasticfilesystem:ClientMount` と `ClientRootAccess`、それに自分で決めた S3 の場所への `s3:PutObject` を許す一時的なタスクロールを作ります
3. **使い捨ての Fargate タスクで書き出す。** そのロールを使い、Control Plane のセキュリティグループ（`CpSgId`）とプライベートサブネットで、`tar` と AWS CLI のあるイメージを動かします。EFS ボリュームは 1 つで、転送中の暗号化と IAM 認可をオンにし、一時的なアクセスポイントを `/restore` にマウントします。リポジトリごとに `tar -C /restore/git/<slug> -czf - <repo>.git` をその S3 の場所へ書き出します
4. **それぞれの tar を、そのテナントの管理者のワークスペースに入れ**、ホームの下の専用のディレクトリに展開します（下の `rescue` と `putback` は今のディレクトリの `<repo>.git` と `<repo>.refs` を使うので、復元したコピーと `rescue` のコピーを同じディレクトリに置かないでください）。そこでは git が内部 git に認証できるよう設定済みです
5. **Control Plane を通して戻す。** そのリポジトリがまだ一覧にあって応答するなら、先に [ECS でのアップグレード](upgrade.ja.md#v045x-以前から上げる) の `rescue`（手順 3）で写しておきます。復元すると、今の中身は置き換わるからです。次に Console で削除し、同じ名前で作り直して、復元したコピーを push します。Console で作ったリポジトリは `main` から始まります。元の既定ブランチが別だったなら、メンバーに伝えてください

   ```bash
   cd <tar を展開したディレクトリ>
   git -C <repo>.git for-each-ref --format='%(objectname)%09%(refname)' | sort > <repo>.refs
   putback <repo> <clone URL>    # アップグレードのページの手順 7 の関数
   ```

   `putback` は LFS オブジェクトを先に、ref をその後に push し、push のあとに Control Plane が返す ref が復元したものと一致しなければ止まります。LFS オブジェクトは、`git-lfs` がベアリポジトリで期待する場所（`lfs/objects/`）にあるので、1 つずつアップロードされ、台帳に数えられます

6. **片付ける。** 一時的なアクセスポイントの下に復元したファイル、そのアクセスポイント、タスク定義、ロール、S3 のオブジェクトを消します。消すまでは、復元したコピーに EFS の料金がかかります

- 新しいファイルシステムへの復元（`"newFileSystem":"true"`）は、`CpDataFileSystem` そのものを失ったときのためのものです。新しいファイルシステムに一時的なアクセスポイントを作り、同じように書き出します。スタックの export を別のファイルシステムに向けることはできません

## 費用

| 項目 | 料金（ap-northeast-1） |
|---|---|
| ウォームのバックアップストレージ | $0.06/GB 月 |
| 復元 | $0.024/GB と、項目単位の復元ジョブ 1 回あたり $0.60 |

- 変更の少ないファイルシステムなら、7 日分の復旧ポイントの費用は、全体のコピー 1 つと 1 週間分の変更の分ほどです。20 GB のファイルシステムで月 $1.2〜2 ほどです
- スタックを消したあとも、すでに取ったポイントはそれぞれの予定で期限切れになります。`teardown.sh --purge-retained` は、ポイントとボールトをまとめて消します

## 関連

- [バックアップして復元する](../run/backup-restore.ja.md)：ほかの形態のバックアップ
- [費用を抑える](cost.ja.md#データを残すかを決める)：`Persistence` の選び方
- [撤去する](teardown.ja.md)
