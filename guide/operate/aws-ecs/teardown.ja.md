---
audience: "AWS の ECS デプロイメントをすべて消すデプロイメント管理者"
source_of_truth: "`deploy/aws/ecs/teardown.sh`（この手順を実行するスクリプト）"
---

# 撤去する

[English](teardown.md) | 日本語

ECS のデプロイメントを、途中で止まらない順番ですべて消します。
通常は `./teardown.sh --profile <p> --region <r>` を使います。スクリプトでエラーが発生した場合は、以下の手順を参照して撤去を続けます。

## 削除オプション

AWS CloudShell からは、`curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-ecs.sh | bash -s -- teardown` で計画を表示し、`... | bash -s -- teardown --yes` で削除します。リリースのバンドルにあるスクリプトを実行し、FQDN の確認と記録の作成は、インストーラーが引き受けます（[AWS CloudShell から一時停止、再開、撤去する](lifecycle.ja.md#aws-cloudshell-から一時停止再開撤去する)）。

再構築に備える場合は、`capture-env.sh` でデプロイメントのパラメータを保存します。`teardown.sh` で対象リソースと実行計画を確認できます。`--yes` を指定すると、手順 1〜11 を順に実行します。

保持されたデータリソースを削除するには `--purge-retained`、Control Plane のシークレット（デフォルトでは `/af-cp/*`）を削除するには `--purge-secrets` を指定します。NAT ゲートウェイの Elastic IP は、解放しない限り残ります。端末があれば `--yes` を付けたときに残すかどうかを尋ねられ（`n` で解放）、`--keep-nat-eip` と `--release-nat-eip` を付けると尋ねずに決まります。端末がないときの `--yes` は残します。撤去を完了するには、スクリプトの終了後にほかの保持された Elastic IP を解放し、S3 Bucket を手動で削除します。

## 削除順序と依存関係

デプロイメントが持つものの多くは、スタックの中に**ありません**。Control Plane が動きながら作ります。

- ワークスペースのサービス、EFS のアクセスポイント、SSM のパラメータ
- `WsRuntime=ecs-ec2` では、スロットのインスタンス、ホームの EBS ボリューム、ゴールデンスナップショット

先にスタックを消すと、これらが残り、それらが持つ依存関係のせいで**削除が止まります**。下の順番は、`Persistence=delete` と `=retain` の実際の `ecs-ec2` のデプロイメント 2 つで最初から最後まで試し、どちらのアカウントでも残りを数える点検の結果がすべて 0 になったものです。

## 手順

### 1. Control Plane を先に止める

手順 2〜7 で消すものは、すべて Control Plane が管理しているものです。Control Plane は必要に応じてスロットを起動するので、稼働中は削除済みのリソースを再作成することがあります。

```bash
CL=af-af-ecs-platform      # クラスター = af-<platform のスタック名>
CP=af-af-ecs-ingress-cp
# 停止を始めたタスクは RUNNING ではなく STOPPED の一覧に出ます
TASKS=$(for st in RUNNING STOPPED; do
  aws ecs list-tasks --cluster $CL --service-name $CP --desired-status $st --query 'taskArns' --output text
done | tr '\t' '\n' | grep '^arn:' | tr '\n' ' ')
aws ecs update-service --cluster $CL --service $CP --desired-count 0
[ -z "$TASKS" ] || aws ecs wait tasks-stopped --cluster $CL --tasks $TASKS
```

タスクが停止するまで待ってから次に進んでください。`aws ecs wait tasks-stopped` が（10 分ほどで）打ち切られたら、上のコマンドをもう一度実行してください。サービスの実行中の数はタスクが停止を始めた時点で 0 になりますが、Control Plane はコンテナが終了するまで動き続け、その間にスロットを起動したり、ワークスペースのサービスを起動したりすることがあります。スロットを数えたあとで起動されたスロットが残ると、プールのスタックを削除できません。`teardown.sh` は、サービスのすべてのタスクが停止するまで待ちます。停止を確かめられなかったときは、そのまま続けたうえでエラーで終わります。もう一度実行すると、Control Plane が起動したものを片付けます。

`teardown.sh` は、このあと読み上げのエンジンと推論エンジンのサービスも 0 台にします。

### 2. ワークスペースのサービスを消す

名前は `af-ws-*` で、ワークスペースを起動したことのあるメンバーごとに 1 つあります。`delete-service --force` はサービスの Cloud Map のエントリも消すので、それを手動で削除しないでください（`ServiceNotFound` になります）。

```bash
for s in $(aws ecs list-services --cluster $CL --query 'serviceArns[]' --output text | tr '\t' '\n' | grep /af-ws-); do
  aws ecs update-service --cluster $CL --service "$s" --desired-count 0 >/dev/null
  aws ecs delete-service --cluster $CL --service "$s" --force >/dev/null
done
```

### 3. プールのインスタンスとホームディレクトリのボリュームを消す

スロットを終了するとルートボリュームは消えますが、**ホームのボリュームは消えません**。ホームのボリュームは意図的にデタッチして残す設計なので、消すまで料金がかかり続けます。

```bash
F="Name=tag:af-pool,Values=$CL"     # この配備のプールだけ（スロットとエンジンのインスタンス）
aws ec2 describe-instances --filters "$F" Name=instance-state-name,Values=pending,running,stopping,stopped \
  --query 'Reservations[].Instances[].[InstanceId,State.Name,Tags[?Key==`af-role`]|[0].Value]' --output table
IDS=$(aws ec2 describe-instances --filters "$F" Name=instance-state-name,Values=pending,running,stopping,stopped \
  --query 'Reservations[].Instances[].InstanceId' --output text)
# 表にこの配備のインスタンスだけが並ぶことを確かめてから:
[ -n "$IDS" ] && aws ec2 terminate-instances --instance-ids $IDS && aws ec2 wait instance-terminated --instance-ids $IDS
aws ec2 describe-volumes --filters "$F" --query 'Volumes[].[VolumeId,State,Size]' --output table
# 並んだホームのボリュームを確かめてから:
for v in $(aws ec2 describe-volumes --filters "$F" --query 'Volumes[].VolumeId' --output text); do
  aws ec2 delete-volume --volume-id "$v"
done
```

絞り込みは `af-pool` のタグで、その値はこのデプロイメントのクラスター（手順 1 の `$CL`）です。同じリージョンのほかのデプロイメントのものは出ません。`teardown.sh` と同じく、スロット（`ecs-ec2`）と、Control Plane が調達した推論エンジンのインスタンスが対象です。`Name` のタグ（`af-slot-*`）だけで絞ると、ほかのデプロイメントのスロットまで拾います。

### 4. 残存するコンテナインスタンスの登録を解除する

EC2 のインスタンスが消えたあとも、クラスターがそれを一覧に残すことがあります（あるアカウントでは 4 台中 3 台）。そのままだと、プラットフォームのスタックがクラスターを消せずに失敗します。1 台ずつ `aws ecs deregister-container-instance --cluster $CL --container-instance <arn> --force` を実行します。

### 5. EFS のアクセスポイントを消す

`describe-access-points --file-system-id <efs>` で一覧し、1 つずつ消します。

- **これを忘れると、`delete-stack af-ecs-data` が止まります**。
- ファイルシステムの ID は `af-ecs-data` の出力 `EfsId` です。`FileSystemId` ではありません。間違った名前で ID を引く点検のスクリプトは、エラーを出さずに何も消さないまま終わります。

### 6. SSM の `/af-ws/*` を消す

ワークスペースごとの DEK とトークンです。`/af-cp/*` は、`30-ingress` の前に自分で作った Control Plane のシークレットです。同じアカウントに再構築するなら残し、前提の準備から通しで試し直すなら消します。

シークレットは `30-ingress` の `SsmPrefix`（デフォルトは `/af-cp`）の下にあります。これが `/af-ws/` の中にあるときは、シークレットを消すつもりでない限り、その下をこの手順から外します。`teardown.sh` は `--purge-secrets` がなければ外します。`SsmPrefix=/af-ws` そのものなら、エンジンのアクティブセットも含めて `/af-ws/*` がすべて残ります。

### 7. ゴールデンスナップショットを消す

`describe-snapshots --owner-ids self` で一覧し、1 つずつ消します。ビルドしたホームごとに 50 GiB で、イメージのタグごとに 1 つあります。`teardown.sh` は、休止とバックアップのスナップショットも消します。

### 8. スタックを逆の順に 1 つずつ消す

`Persistence=retain` では、このループの**前に**データベースの削除保護を外します。外さないとデータスタックの削除が失敗し、ループがそこで止まります。`teardown.sh` も、スタックを消す直前に外します。

```bash
aws rds modify-db-instance --db-instance-identifier <db> --no-deletion-protection --apply-immediately
```

ループの前に、`20-platform` のテンプレート置き場の S3 Bucket（`CfnTemplatesBucket`）も空にします。CloudFormation は中身のある S3 Bucket を消せないので、空にしないと `20-platform` が `DELETE_FAILED` で止まり、ループもそこで止まります。バージョニングはないので、`s3 rm --recursive` で足ります。

```bash
CFN_BUCKET=$(aws cloudformation describe-stacks --stack-name af-ecs-platform \
  --query "Stacks[0].Outputs[?OutputKey=='CfnTemplatesBucket'].OutputValue" --output text)
aws s3 rm "s3://$CFN_BUCKET" --recursive
```

それでも `20-platform` が `DELETE_FAILED` になったら、スタックのイベントで理由を読み、S3 Bucket をもう一度空にしてから、ループをもう一度実行します。削除済みのスタックは飛ばします。

```bash
for s in af-ecs-ingress af-ecs-engines af-ecs-tts af-ecs-pool af-ecs-platform af-ecs-data af-ecs-network; do
  if ! err=$(aws cloudformation describe-stacks --stack-name $s 2>&1 >/dev/null); then
    case "$err" in *"does not exist"*) echo "skip $s (not deployed)"; continue ;; esac
    echo "$err" >&2; break                     # 認証情報・権限・通信のエラー: ここで止める
  fi
  aws cloudformation delete-stack --stack-name $s
  aws cloudformation wait stack-delete-complete --stack-name $s || break   # 最初の失敗で止める
done
```

> [!WARNING]
> **1 つずつ消して、待ちます。** CloudFormation は、export しているスタックの削除を、import しているスタックが残っているあいだは**取り消します**（`Cannot delete export … as it is in use by …`）。まとめて消すと、最後のほうは何も起きず、待つループだけが、もう取り消された削除を待ち続けます。

- 順番は `teardown.sh` と同じです。ingress → 推論エンジン（`60-engines`）→ 読み上げ（`50-tts`）→ スロットのプール（`40-ec2-pool`）→ platform → data → network
- 推論エンジン・読み上げ・プールのスタックは任意です。`af-ecs-engines` は推論エンジンを足したときだけ、`af-ecs-tts` は読み上げを有効にしたときだけ、`af-ecs-pool` は `ecs-ec2` のときだけあります。ループが飛ばすのは、CloudFormation が存在しないと答えたスタック（`does not exist`）だけです。それ以外の `describe-stacks` のエラー（認証情報の期限切れ・権限不足・通信の障害）は表示して止まるので、確認していないスタックを「飛ばした」と報告することはありません。
- 上の名前はデフォルトの例です。実際のスタック名（`60-engines.yaml` / `50-tts.yaml` / `40-ec2-pool.yaml` などをデプロイしたときの名前）に置き換えます。`teardown.sh` は名前をデプロイメントから読みます。
- `50-tts` を消す前に、エンジンのサービスを 0 台にしておきます。タスクが登録されているあいだは Cloud Map のサービスを消せず、停止処理中のタスクもまだ登録されている扱いです。
- かかる時間は、`delete` で約 10 分、`retain` で約 16 分（RDS のスナップショットを取るため）です。

### 9. `retain` のデプロイメントで残ったものを消す

`Persistence=retain` では、データスタックを消しても 3 つのものが残ります。`af-ecs-data` が消えてから消します（削除保護は手順 8 で解除しています）。

```bash
# af-ecs-data が消えたあとで:
aws rds delete-db-snapshot --db-snapshot-identifier af-ecs-data-snapshot-db-<suffix>  # DeletionPolicy: Snapshot で 1 つ残る
aws efs delete-file-system --file-system-id <efs>                                     # DeletionPolicy: Retain で残る
# 同じ名前のデータスタックを過去に削除したときに残った EFS は、現在のスタックの出力に含まれないので、タグで探す:
aws efs describe-file-systems --query "FileSystems[?Tags[?Key=='aws:cloudformation:stack-name'&&Value=='af-ecs-data']&&Tags[?Key=='aws:cloudformation:logical-id'&&(Value=='FileSystem'||Value=='CpDataFileSystem')]].FileSystemId"
# EFS のバックアップボールト（DeletionPolicy: Retain）は、中の復旧ポイントを消すまで消せない:
aws backup list-backup-vaults --query "BackupVaultList[?starts_with(BackupVaultName,'af-ecs-data-efs-')].BackupVaultName"
for rp in $(aws backup list-recovery-points-by-backup-vault --backup-vault-name <vault> \
    --query 'RecoveryPoints[].RecoveryPointArn' --output text); do
  aws backup delete-recovery-point --backup-vault-name <vault> --recovery-point-arn "$rp"
done
aws backup delete-backup-vault --backup-vault-name <vault>                            # 復旧ポイントが消えてから
```

`teardown.sh` は手順 8 の前に削除保護を外しますが、最後のスナップショット・EFS・バックアップのボールトは、`--purge-retained` を付けたときだけ消します。消す EFS は、現在のスタックのものと、`aws:cloudformation:stack-name` タグがこのデータスタック名と完全に一致し、`aws:cloudformation:logical-id` タグが `FileSystem` か `CpDataFileSystem` のものすべてで、同じ名前で前に片付けたときに残ったものも含みます。同じスタック名でも論理 ID が違うもの（同じスタック名を昔使った別のアプリのもの）には手を付けません。最後の確認の集計も同じ範囲で数えます。`Name` タグだけでは削除対象を選びません。EFS の一覧を読めないときは、`--purge-retained` は何も消す前に止まり、集計も 0 とは表示せず `unknown` と示します。いまのデプロイが `Persistence=delete` のときは `--purge-retained` の対象外です。計画に過去の `retain` の期間に残った EFS が表示されるので、上のコマンドで ID を確かめてから手で消します。付けなければ、ボールトの復旧ポイントは `EfsBackupRetentionDays` のとおりに自然に期限切れになります。

### 10. タスク定義を消す

料金はかかりませんが、どのスタックよりも長く残ります。

- `list-task-definitions --family-prefix af-ws` は、ACTIVE のリビジョンが 9 つあるのに 0 と答えたことがあります。接頭辞なしで一覧して数えます。
- ACTIVE のリビジョンをすべて登録解除し、そのあと INACTIVE のものを 10 個ずつ `delete-task-definitions` で消します。
- `--max-items` を `--output text` と使うと、ページ送りのトークン（`None`）が 1 行として付きます。それを `delete-task-definitions` に渡すと、まとめて失敗します。`grep '^arn:'` で絞ります。

### 11. ACM の検証用 CNAME を消す

`30-ingress` は証明書と ALB のエイリアスのレコードを消しますが、`_<hash>.<fqdn>` はホストゾーンにずっと残ります。

- 害はありません。ただ、残すと次のデプロイメントの証明書が、自分で作っていないレコードで検証されてしまい、発行の不具合に気づけません。
- `change-resource-record-sets` で消します。DELETE には**正確な** TTL と値が必要です。TTL は 300 です。

## 保持されるリソース

デフォルトでは、以下のリソースを保持します。

| リソース | 保持する理由 |
|---|---|
| ホストゾーン | デプロイメントのものではない |
| `/af-cp/*` のシークレット（残したとき） | 同じアカウントに再構築するため。`--purge-secrets` で消える |
| **NAT ゲートウェイの Elastic IP** | 再構築しても同じアドレスから外へ出られるようにするため。ただし、撤去で残し、取得結果が残っているときだけ（[外向きの IP アドレスを固定する](egress-ip.ja.md)）。`--release-nat-eip`（または質問への `n`）はネットワークスタックの削除後に解放するので、使われないまま課金されるアドレスは残らないが、再構築では新しいアドレスになる。解放するのは `00-network` 自身が割り当てたアドレスだけ |
| **egress ゲートウェイの Elastic IP**（`GatewayEip`、`EgressRoute=gateway` でスタックが割り当てたとき） | 同上（[外向きの通信をゲートウェイで制御する](egress-gateway.ja.md#elastic-ip-の保持)） |
| **通信の記録の S3 Bucket**（`EgressArchiveBucket`、`EgressArchive=create` のとき） | 中身をスタックより長く残すため |
| `60-engines` のモデルの S3 Bucket | 同上。大きなモデルを Hugging Face から取り直すと時間が読めない |

- 保持対象のスタックリソースには `Retain` が設定されています。スクリプトはこれらのリソースとホストゾーンを削除しません。例外は NAT ゲートウェイの Elastic IP で、求められたときだけ、`00-network` が割り当てたものに限って解放します。Control Plane のシークレットは `--purge-secrets` を指定した場合のみ削除します。
- 付いていない EIP は、解放するまで 1 つあたり月 $3.6 ほどかかります。S3 Bucket は中身の分がかかります。
- デプロイメントを完全にやめるときは、アドレスと S3 Bucket ごとに 1 手順ずつ足します。

  ```bash
  aws ec2 release-address --allocation-id eipalloc-...   # EIP ごとに
  aws s3 rb s3://<bucket> --force                        # S3 Bucket ごとに、空にしてから消す
  ```

- 残りがないことを点検します: EC2 のインスタンス・ボリューム・スナップショット・AMI・EIP、ECS のクラスターとタスク定義、EFS、RDS のインスタンスと手動のスナップショット、ALB、ACM、NAT、ECR、Cloud Map の名前空間、`/af` のロググループ、`af-*` の IAM ロールとインスタンスプロファイル、デフォルトでない VPC

> [!WARNING]
> **ECR は残せません。** `af-control-plane` と `af-workspace` は `20-platform` のリソースで、`EmptyOnDelete: true` です。スタックを消すと、リポジトリと**その中のすべてのイメージ**が消えます。再構築するときは、`release-ecr.sh` か `crane copy` からやり直します。

## 関連

- [スクリプトで構築・一時停止・撤去する](lifecycle.ja.md)
- [EFS をバックアップ・復元する](backup.ja.md)
- [アイドル停止と強制停止を使う](../run/idle-stop.ja.md)：一時停止と削除の比べ方
