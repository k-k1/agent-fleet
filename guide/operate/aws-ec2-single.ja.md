---
audience: "AWS の EC2 1 台に、Docker Compose のデプロイメントを構築する人"
source_of_truth: "`deploy/aws/ec2-single/cfn.yaml`・`deploy/release/dist-repo/install-ecs.sh`・`deploy/compose/release.sh`（記述と実装が異なる場合は実装が正）"
---

# EC2 1 台に構築する

[English](aws-ec2-single.md) | 日本語

CloudFormation と AWS CLI を使用し、EC2 インスタンス 1 台に Agent Fleet を Docker Compose でデプロイします。[AWS CloudShell インストーラー](#aws-cloudshell-から構築する)で対話形式の設定と更新を行うか、ビルドしたバンドルを転送して[テンプレートを手動でデプロイ](#1-スタックを構築する)します。

## 構成

スタックは Ubuntu 24.04 インスタンス、`/srv/agent-fleet` にマウントする独立したデータボリューム、Elastic IP、Route 53 の A レコード、Systems Manager 用のインスタンスロールを作成します。Docker は cloud-init がインストールします。インストーラーを利用した場合は初回起動時にリリースもインストールされます。

手動デプロイに必要なファイルはリリースバンドルとイメージに含まれます。インスタンスに転送し、`.env` を設定して `docker compose up -d` を実行します。インスタンスでの Git クローンは不要です。初回起動時に Caddy が Let's Encrypt 証明書を取得し、Console が `https://<Fqdn>` で利用可能になります。

スタックの作成と削除には AWS CLI を使用します。Terraform は不要です。保持できるリソースは削除手順を参照してください。事前の決定事項は[EC2 の準備](compose/prepare.ja.md#ec2-1-台にデプロイする場合の要件)、ECS との比較は[デプロイ先を選ぶ](choose.ja.md)を参照してください。

## 前提条件

| 前提条件 | 補足 |
|---|---|
| AWS CLI と、デプロイに使う IAM 権限 | EC2・Route 53・CloudFormation・IAM。スタックはインスタンスロールを作り（`CAPABILITY_IAM`）、`AWS::LanguageExtensions` 変換を使います（`CAPABILITY_AUTO_EXPAND`）。また、Canonical の公開パラメータ `/aws/service/canonical/*` への `ssm:GetParameters` も必要です（CloudFormation は、どのスタックでも x86_64 と arm64 の両方の AMI パラメータを読みます）。インストーラは SSM Parameter Store にシークレットを書き（`/agent-fleet/*` への `ssm:PutParameter` と `ssm:GetParameter`）、Run Command も送ります（`ssm:SendCommand`・`ssm:GetCommandInvocation`・`ssm:DescribeInstanceInformation`）。CloudShell には AWS CLI が入っています |
| Route 53 のパブリックホストゾーン | ドメインがそのゾーンに委任されていないときは、下の [DNS の注意](#dns-の委任) |
| そのリージョンのデフォルト VPC | インスタンスとセキュリティグループは、そのリージョンのデフォルト VPC に作られます。インストーラーは、Console 名・サインイン・インスタンスについて質問する前に `ec2:DescribeVpcs` で確認します。AWS Control Tower の管理下などでデフォルト VPC がないときは、`aws ec2 create-default-vpc --region <リージョン>` で作成するか、デフォルト VPC があるリージョンを選ぶか、独自の VPC を作る [ECS](aws-ecs/install.ja.md) を使います。 |
| 手で使うときだけ: インスタンスと同じアーキテクチャのマシンの Docker | リリースのバンドルとイメージを作ります。`t3` なら x86_64（amd64）、`t4g` なら arm64（Apple Silicon の Mac など）です。インストーラはリリースをダウンロードします |
| サインイン用の IdP のクライアント | [サインインの設定手順](signin/overview.ja.md)を参照してください。 |

## AWS CloudShell から構築する

構築するアカウントとリージョンで CloudShell を開き、ECS のインストーラを実行します。最初の質問が何を構築するかで、`ec2-single` と答えます。

```bash
curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-ecs.sh | bash
```

インストーラーは最新リリース、または `AF_VERSION=<v>` で指定したリリースをダウンロードし、リリースの `SHA256SUMS` で検証します。対応するバージョン形式は `x.y.z` です。`update.sh` もリリース版のみを更新します。

| 入力項目 | 設定内容 |
|---|---|
| スタック名 | デフォルトは `af-single` |
| Console | DNS 名と Route 53 ホストゾーン（該当するパブリックゾーンを候補として表示） |
| サインイン | 管理者、許可するユーザー、IdP クライアント |
| EC2 | `Persistence` とインスタンスタイプ。`t3`（x86_64）か `t4g`（[Graviton](#graviton-インスタンス)） |

インストーラーは、インスタンス上の `install-compose.sh` と同じ条件で事前に入力値を検証します。シークレットに空白、引用符、`$` を含めることはできません。管理者はサインイン許可リストに含めてください。計画を確認すると構築が開始されます。

スタック作成には数分かかります。初回起動時に Docker をインストールし、イメージと証明書を取得します。`https://<fqdn>/healthz` が `ok` を返すまで、処理全体で 5〜15 分かかります。

インストーラーに Console の URL が表示されたら、[最初のメンバーを追加します](#最初のメンバーを追加する)。

### シークレットの保存

Systems Manager Parameter Store の `/agent-fleet/<stack>/` に `master-key`、`cookie-secret` と IdP クライアントシークレット（`google-client-secret` または `oidc-client-secret`）を保存します。マスターキーと Cookie シークレットは、SSM に存在しない場合にのみ生成します。生成したマスターキーは端末に 1 回だけ表示されるため、シークレット保管庫に保管してください。

IdP クライアントシークレットを差し替える場合は、スタック作成前にビルド固有の名前（例: `google-client-secret.b<time>`）で保存し、スタックから参照します。作成直後に実行が中断しても、その値で構築を継続できます。他の実行が先にスタックを作成した場合も、先行するスタックのシークレットは変わりません。

インスタンスロールが読み取れるのはこのプレフィックスに限られます。すべてのパラメータを読み取れる `AmazonSSMManagedInstanceCore` は付与されません。スタックパラメータとユーザーデータにはシークレットを含めません。

### インスタンスの初回起動

ユーザーデータは `agent-fleet-boot.service` を作成して起動します。サービスは空のデータボリュームをフォーマットして `/srv/agent-fleet` にマウントし、Docker をインストールします。続いてシークレットを読み取り、`install-compose.sh` を非対話モードで実行します。

Compose ディレクトリは `/srv/agent-fleet/agent-fleet-<version>` で、`/srv/agent-fleet/current` がそこを指します。`DATA_DIR` は `/srv/agent-fleet/data` です。ログは `sudo journalctl -u agent-fleet-boot` で確認できます。Docker はデータボリュームがマウントされている場合のみ起動します。

`current` はリンクです。インスタンス上で `docker compose` を実行する前に、`cd -P /srv/agent-fleet/current` でリンク先のディレクトリに移動してください。Compose はプロジェクト名をディレクトリ名から決めるため、リンク経由の `docker compose` は `current` という別のプロジェクトを指すことがあります。このプロジェクトからは稼働中の Control Plane が見えず、そこで `docker compose up -d` を実行すると、2 組目のコンテナを作ろうとします。`backup.sh`・`restore.sh`・`update.sh` はリンクを自分で処理します。この修正を含まないリリースのスクリプトでは、同じように `cd -P` が必要です。`current` プロジェクトがすでに本来のプロジェクトと並んで稼働している場合は、`docker compose -p current down` で削除してください。

サービスは起動のたびに実行されます。パッケージ取得や SSM の読み取りに失敗した場合は、再起動またはインストーラーの再実行で再試行できます。Control Plane を起動した Compose ファイルで再起動します。独自のオーバーレイを保持するには、`.env` に `COMPOSE_FILE` を設定します。

### 名前の競合とスタックポリシー

`example.com` のようなホストゾーン自体の名前も Console 名に使えます。指定した名前に既存の A または CNAME レコードがある場合や、そのサブドメインを別のゾーンへ委任する NS レコードがある場合、インストーラーは停止します。ゾーン自体の NS・SOA レコードと TXT・MX・AAAA レコードは、新しい A レコードと共存できます。

別の実行が先にスタックを作成した場合も、インストーラーは停止します。データボリュームは独立したリソースで、[`stack-policy.json`](https://github.com/k-k1/agent-fleet/blob/main/deploy/aws/ec2-single/stack-policy.json) がインスタンスまたはデータボリュームを置き換える更新を拒否します。

### インストーラーで更新する

CloudFormation スタックが作成済みの場合は、新しい `AF_VERSION` でインストーラーを再実行し、Agent Fleet のリリースを更新します。インストーラーがインストール済みのバージョンを確認し、承認後に Systems Manager Run Command 経由で新しいリリースの `update.sh` を実行します。SSH は不要です。ドライランの後に更新し、変更前にバックアップを取得します。[アップグレードする](run/upgrade.ja.md)を参照してください。

リリースで `docker-compose.yml` または `Caddyfile` が変更された場合や、`.env.example` にキーが追加された場合は、デプロイメントを変更せずに停止し、リリース間の差分を表示します。インスタンスのファイルとの差分は、機密情報の表示を避けるためファイル名のみを表示します。完全な出力はインスタンス上の `/var/lib/agent-fleet/logs/` にあり、root のみが読めます。差分の確認後に `AF_INSTALL_BUNDLE_REVIEWED=1` を指定して再実行します。対話実行では確認が表示されます。

Caddy プロファイルを含む Compose バンドルに移行するときは、Session Manager でインスタンスに入り、Compose ファイルの変更を反映し、新しい `backup.sh` を `/srv/agent-fleet/current` にコピーしてから続行します。Caddy で TLS を終端している場合は、`COMPOSE_PROFILES` に `caddy` を含め、起動したままにします。新しい `update.sh` はインストーラーが実行します。[リリースバンドルの変更](run/upgrade.ja.md#リリースバンドルの変更)を参照してください。

ドライランと更新の間にインストール済みバージョン、インスタンス上の Compose ファイル、または対象リリースが変わると、更新せずに停止します。ダウングレードには対応しません。インスタンス上で同時に実行できるコマンドは 1 つです。

> [!WARNING]
> リリースの更新にはインストーラーを使用してください。CloudFormation スタックを更新するたびに AMI が再解決され、新しい AMI があるとインスタンスの置き換えが必要になります。スタックポリシーは置き換えを拒否します。

### 中断した処理を再開する

同じバージョンで再実行した場合、Control Plane がそのバージョンで動作し、ホストと公開名の両方で Console が応答していれば、Console の URL を再表示します。それ以外の場合は、未完了の初回起動を再試行するか、更新中に停止した Control Plane やプロキシを起動します。更新時のバックアップは保持されます。

CloudShell セッションが終了した場合は、同じコマンドを再実行してください。Run Command の ID は送信時に表示され、`~/agent-fleet-ecs/state/` に保存されます。再実行時に `AF_INSTALL_FQDN` を指定する場合は、既存スタックの FQDN と一致させます。異なる場合は誤更新を防ぐため停止します。

### AWS CloudShell から一時停止・再開・撤去する

スタックを構築したインストーラーで、一時停止、再開、撤去もできます（`ec2-single/pause.sh` を含むリリースから。それ以前のリリースは拒否します）。同じリリースをダウンロードし、バンドルの `ec2-single/pause.sh` と `ec2-single/teardown.sh` を実行します。何かを変更する前にアカウントとリージョンを表示します。対象は `AF_INSTALL_TARGET=ec2-single` と `AF_INSTALL_STACK_PREFIX=<stack>`（デフォルトは `af-single`）で指定します。

```bash
export AF_INSTALL_TARGET=ec2-single
curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-ecs.sh | bash -s -- pause --yes
curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-ecs.sh | bash -s -- resume
curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-ecs.sh | bash -s -- teardown --yes
```

`--yes` がなければ、`pause` と `teardown` は計画を表示するだけで、何も変更しません。

| コマンド | 動作 |
|---|---|
| `pause` | Run Command でインスタンス上の Docker Compose を止め、続いてインスタンスを停止して `stopped` になるまで待ちます。スタックは変更しません。 |
| `resume` | インスタンスを起動し、`https://<fqdn>/healthz` が `ok` を返すまで待ちます。起動時サービスがデータボリューム上のデプロイメントを開始します。 |
| `teardown` | インスタンスを停止し、データボリュームのスナップショットを取って完了を待ってから、スタックを削除します。スナップショット ID と、そこから再構築するコマンドを表示します。 |

- **一時停止で節約できるのはインスタンスの計算料金だけです。** ルートボリューム、データボリューム、Elastic IP（パブリック IPv4）の料金は続きます。Console は同じアドレスで戻ります。これらも不要なら撤去してください。
- **撤去するとスタックの Elastic IP も削除されます。** 再構築では新しいアドレスになり、DNS レコードも書き直されます。スナップショットが再構築の元です。`AF_INSTALL_DATA_SNAPSHOT=snap-…` を指定して構築します（[データボリュームのスナップショットから復元する](#データボリュームのスナップショットから復元する)）。`--no-snapshot` で省略できますが、`Persistence=delete` ではデータが失われます。計画にもそう表示されます。
- `--purge-retained` は、`Persistence=retain` が残したデータボリュームも削除します。スナップショットは残り、削除するコマンドを表示します。唯一のコピーを消すことになるので、`--no-snapshot` との併用は拒否されます。`--purge-secrets` は、撤去を始めた時点で `/agent-fleet/<stack>/` 配下にあった SSM パラメーターを削除します。`SsmPrefix` がそれ以外のスタックは拒否されます。指定しなければ残るので、同じアカウントでの再構築はマスターキーを再利用します。
- 端末がある撤去は、FQDN の入力を求めます。端末がなければ `--yes` だけで確定します。表示したスタックだけを（スタック ID で）削除し、このテンプレートから作ったスタックだけが対象です。同じ名前で作り直されたスタックや、間違えて指定した ECS のスタックは拒否されます。
- AWS の ID には、構築に必要な権限に加えて、`ssm:SendCommand`、`ssm:GetCommandInvocation`、`ec2:StopInstances`、`ec2:StartInstances`、`ec2:DescribeVolumes`、`ec2:CreateSnapshot`、`ec2:DescribeSnapshots`、スナップショットへの `ec2:CreateTags`、`cloudformation:DeleteStack` が必要です。
- `--purge-retained` には `ec2:DeleteVolume`、`--purge-secrets` には `ssm:GetParametersByPath` と `ssm:DeleteParameters` も必要です。
- CloudShell のセッションが切れたら、同じコマンドをもう一度実行します。どちらのスクリプトも AWS の現在の状態を読んで続きから進みます。撤去は、完了するまで記録（スタック ID、ボリューム、スナップショット、パラメーター名）を `~/.config/agent-fleet/deploy/` に、インストーラーは目印を `~/agent-fleet-ecs/state/` に残します。同じ名前の別のデプロイメントの記録があれば実行は止まります。スタックの削除を始める前に取ったスナップショットは再利用せず、取り直します。
- スタックが消えた後に CloudShell のホームが回収された場合、残るのは `--purge-retained` と `--purge-secrets` の手作業だけです（[保持されたデータとシークレットを削除する](#保持したデータボリュームとシークレットを削除する)）。
- ライフサイクルのコマンドは 1 度に 1 つだけ実行します。一時停止中にアップグレードしないでください。同じ名前のスタックは、撤去が終わるまで構築しないでください。`--purge-secrets` が新しいビルドのパラメーターを削除します。
- `--purge-retained` を使うときは、スナップショットを始めてからボリュームを削除するまでの間、データボリュームを別のインスタンスに接続したり、書き込んだりしないでください。削除の直前にボリュームとスナップショットをもう一度確認しますが、その間の短い接続と取り外しは検出できません。
- `pause --fast`、`--keep-db`、`--keep-nat` と NAT の Elastic IP のオプションは ECS 用で、ここでは拒否されます。

### 接続と非対話型インストール

- インストーラーの最後に表示される `https://<fqdn>/oauth2/callback` を IdP に登録します。
- インスタンスのシェルに接続するには、出力の `SessionCommand` にある `aws ssm start-session --target <instance-id>` を使用します。`PublicKey` を空にすると、SSH キーを使わず、ポート 22 は閉じたままです。
- 非対話型インストールでは、`AF_INSTALL_TARGET=ec2-single`、`AF_INSTALL_FQDN`、`AF_INSTALL_ADMIN`、IdP クライアントなど、必要な値を環境変数または `AF_INSTALL_ANSWERS` で指定するファイルで渡します。`AF_INSTALL_YES=1` も設定します。
- 1 つでも回答を指定すると、入力確認は行われません。必須項目が不足すると停止します。変数一覧は[スクリプトのヘッダー](https://github.com/k-k1/agent-fleet/blob/main/deploy/release/dist-repo/install-ecs.sh)を参照してください。

### データボリュームのスナップショットから復元する

1. データボリューム（出力の `DataVolumeId`）のスナップショットを取り、`completed` になるまで待ちます: `aws ec2 create-snapshot --volume-id <id>`。古いスタックがあるうちに、その `InstanceType` も控えます。
2. 古いスタックを消すか、別のスタック名と FQDN にします。DNS の名前は空いていなければなりません。
3. `AF_INSTALL_DATA_SNAPSHOT=snap-…` を付けて構築します（手で使うときは `DataSnapshotId` と、スナップショット以上の `DataVolumeSizeGb`、空の `Version`。インストーラは両方を自分で合わせます）。控えたインスタンスタイプ（`AF_INSTALL_INSTANCE_TYPE`、手で使うときは `InstanceType`）も指定します。デフォルトは `t3.large` なので、指定を忘れると `t4g` のデプロイのデータが別のアーキテクチャに移ります。シークレットは書かず、新しくインストールもしません。デプロイメントは自分の `.env` を使い続けます。
4. 初回の起動は `/srv/agent-fleet/current` のデプロイメントを、版にかかわらずそのまま起動します。新しい `AF_VERSION` でインストーラを実行し直せばアップグレードします。`current` のないボリューム（リンクを作らなかった手作業のインストール）は何も起動せず、インストーラは止まります。シェルを開き、`sudo ln -sfn /srv/agent-fleet/agent-fleet-<version> /srv/agent-fleet/current` と `sudo systemctl restart agent-fleet-boot` を実行してから、インストーラをもう一度実行します。
5. 別の FQDN で復元すると、復元した `.env` は古い名前のままなので、インストーラはそこで止まります。シェルで `/srv/agent-fleet/current/.env` の `PUBLIC_DOMAIN=<新しい fqdn>` と `PUBLIC_BASE_URL=https://<新しい fqdn>` を書き換え（`sudo`）、`sudo systemctl restart agent-fleet-boot` を実行し、`https://<新しい fqdn>/oauth2/callback` を IdP のクライアントに登録してから、インストーラをもう一度実行します。

## 1. スタックを構築する

ここから [3. インスタンスで起動する](#3-インスタンスで-agent-fleet-を起動する) までが手で使う方法です。`Version` を空にすると、初回の起動は Docker を入れてデータボリュームをマウントするだけです。最初のデプロイの直後にスタックポリシーを付けます。`cloudformation deploy` では付けられません。

SSH のキーは手元で作ります。秘密鍵は手元から出ません。取り込むのは公開鍵だけです。

```bash
ssh-keygen -t ed25519 -N '' -f agent-fleet-test-key      # -> agent-fleet-test-key(.pub)

aws cloudformation deploy \
  --stack-name agent-fleet-test \
  --template-file cfn.yaml \
  --capabilities CAPABILITY_IAM CAPABILITY_AUTO_EXPAND \
  --parameter-overrides \
      HostedZoneName=example.com. \
      Fqdn=af.example.com \
      SSHLocation=<your-ip>/32 \
      PublicKey="$(cat agent-fleet-test-key.pub)"
aws cloudformation set-stack-policy --stack-name agent-fleet-test --stack-policy-body file://stack-policy.json

# 出力（パブリック IP・FQDN・ssh のコマンド）を読む
aws cloudformation describe-stacks --stack-name agent-fleet-test \
  --query 'Stacks[0].Outputs' --output table
```

コマンドは `deploy/aws/ec2-single/` で実行します。

| パラメータ | デフォルト | 意味 |
|---|---|---|
| `HostedZoneName` | 空 | 既存の Route 53 のパブリックホストゾーン。末尾のドットを付けます（`example.com.`）。これか `HostedZoneId` を渡します |
| `HostedZoneId` | 空 | ゾーンの ID。名前より優先します。同名のプライベートゾーンがある場合に必要です。 |
| `Fqdn` | （必須） | Console のホスト名。TLS と OAuth のリダイレクトに使います |
| `SSHLocation` | `0.0.0.0/0` | SSH を許す CIDR。自分の `<ip>/32` にして絞ります |
| `PublicKey` | 空 | 取り込む SSH の公開鍵（`*.pub` の中身）。空ならキーペアも 22 番も作らず、Session Manager で入ります |
| `InstanceType` | `t3.large` | `t3`（x86_64）か `t4g`（[Graviton](#graviton-インスタンス)、arm64）の `medium`・`large`・`xlarge`・`2xlarge`。`medium`（4 GB）なら下の [メモリの小さいインスタンス](#メモリ容量が小さいインスタンス) |
| `VolumeSizeGb` | `30` | ルートボリューム（OS・Docker・イメージ）のサイズ。インスタンスと一緒に消えます |
| `AvailabilityZone` | リージョンの最初のゾーン | インスタンスとデータボリュームのゾーン。ボリュームを動かさずに済むよう固定します |
| `DataVolumeSizeGb` | `50` | `/srv/agent-fleet` にマウントする、暗号化したデータボリューム。`DATA_DIR` と compose のディレクトリをここに置きます |
| `Persistence` | `retain` | `retain`: データボリュームはスタックより長く残ります。`delete`: 一緒に消えます |
| `DataSnapshotId` | 空 | このスナップショットからデータボリュームを作ります（[スナップショットから復元する](#データボリュームのスナップショットから復元する)） |
| `Version`・`SsmPrefix`・`AdminEmails` ほか | 空 | インストーラが初回の起動のインストールに渡す値。手で使うときは空のままにします |
| `LatestUbuntuAmi`・`LatestUbuntuArm64Ami` | Canonical の SSM パラメータ | x86_64 用と arm64 用の最新の Ubuntu 24.04 AMI です。どちらを使うかはインスタンスタイプで決まります。そのままにします。どのリージョンでも使えます |

出力には `PublicIp`・`InstanceId`・`DataVolumeId`・`Fqdn`・`ConsoleUrl`・`OAuthRedirectUri`・`SessionCommand` と、鍵があれば `SshCommand` が出ます。セキュリティグループは 80 番と 443 番を全体に、`PublicKey` があれば 22 番を `SSHLocation` に開きます。

### DNS の委任

Route 53 の A レコードが効くのは、ドメインがそのホストゾーンに委任されているときだけです（レジストラの NS レコードが、ゾーンの `awsdns-*` のサーバーを指している状態）。
ドメインをほかの DNS で管理しているときは、次のどちらかにします。

- その DNS に A レコードを足します。
- DNS を使わず、Elastic IP の **sslip.io**を使います。`Fqdn`・`PUBLIC_DOMAIN` を `<ダッシュ区切りの IP>.sslip.io`（例: `203-0-113-7.sslip.io`）にすると、設定なしでその IP に解決され、本物の Let's Encrypt の証明書も取れます。

## 2. バンドルをインスタンスに転送する

手元でイメージとバンドルを作り、インスタンスにコピーします。インスタンスでは git をクローンしません。

```bash
cd ../../..                                  # リポジトリのルート
VERSION=0.1.0 deploy/compose/release.sh --save
scp -i deploy/aws/ec2-single/agent-fleet-test-key \
    deploy/compose/dist/agent-fleet-images-0.1.0.tar.gz \
    deploy/compose/dist/agent-fleet-0.1.0.tar.gz \
    ubuntu@<public-ip>:~
```

`0.1.0` は例です。作るバージョンに置き換えます。`--save` を付けると、バンドル（`agent-fleet-<版>.tar.gz`）に加えて、イメージを `docker save` した tar（`agent-fleet-images-<版>.tar.gz`）もできます。

> [!IMPORTANT]
> **インスタンスと同じアーキテクチャのマシンで実行してください**（`t3` なら x86_64、`t4g` なら arm64）。`--save` は、実行したマシンのアーキテクチャのイメージだけを書き出します（複数のアーキテクチャを指定すると、`--save` は実行を拒否します）。違うアーキテクチャのイメージはインスタンスで動きません。

## 3. インスタンスで Agent Fleet を起動する

```bash
ssh -i deploy/aws/ec2-single/agent-fleet-test-key ubuntu@<public-ip>
# VM で: compose のディレクトリは DATA_DIR と同じデータボリュームに置く
sudo chown ubuntu: /srv/agent-fleet
tar xzf ~/agent-fleet-0.1.0.tar.gz -C /srv/agent-fleet && cd /srv/agent-fleet/agent-fleet-0.1.0
./load-images.sh ~/agent-fleet-images-0.1.0.tar.gz    # または gunzip|docker load
cp .env.example .env
#   次を設定する: DATA_DIR=/srv/agent-fleet/data、DOCKER_GID=$(getent group docker|cut -d: -f3)、
#   PUBLIC_DOMAIN / PUBLIC_BASE_URL=https://<Fqdn>、サインインの IdP（GOOGLE_OAUTH_*、
#   AF_OIDC_PROVIDERS + AF_OIDC_<ID>_*、AF_GITHUB_ALLOWED_ORGS +
#   GITHUB_OAUTH_CLIENT_ID/_SECRET のどれか、または複数）、AF_COOKIE_SECRET、
#   AF_MASTER_KEY（新しく作る）、AF_OAUTH_ALLOWED_DOMAINS、SUPER_ADMIN_EMAILS
# Keep COMPOSE_PROFILES=caddy for the bundled TLS proxy.
sudo mkdir -p /srv/agent-fleet/data && sudo chown 1000:1000 /srv/agent-fleet/data
# agent-fleet-boot.service は起動のたびに current の先を起動する
sudo ln -sfn /srv/agent-fleet/agent-fleet-0.1.0 /srv/agent-fleet/current
docker compose up -d
docker compose logs -f caddy cp
```

- `.env` の各値の意味とシークレットの作り方は [Docker Compose で構築する](compose/install.ja.md#手動インストール) と同じです。
- 80 番と 443 番が開いているので、Caddy が `<Fqdn>` の本物の Let's Encrypt の証明書を取ります。
- IdP のクライアントに `https://<Fqdn>/oauth2/callback` を登録します。有効にするどの IdP でも、この 1 つで足ります。
- `https://<Fqdn>` を開いてサインインします。

最初の管理者については次のとおりです。

- 最初の管理者がデプロイメントのサインイン許可リストの対象であることを確認してください。
- テナント専用のサインインページは `https://<Fqdn>/login/<slug>` です。
- `SUPER_ADMIN_EMAILS` は起動のときに 1 回だけ読まれ、デプロイメント管理者を決めるのはこの値だけです。アドレスを外して再起動すると、データベース上のロールも外れます。

### メモリ容量が小さいインスタンス

`t3.medium` や `t4g.medium`（4 GB）では、ワークスペースを起動する前に `.env` の `WS_MEMORY` を下げます（例: `2g`）。下げないと、Claude のインストールの途中でインスタンスがメモリ不足になります。

### Graviton インスタンス

`t4g` のタイプを選ぶと、デプロイは Graviton（arm64）で動きます。インスタンスタイプの質問で答えるか、`AF_INSTALL_INSTANCE_TYPE=t4g.large` を設定します。テンプレートは arm64 の Ubuntu AMI を選びます。リリースのイメージは、公開する側が arm64 を無効にしない限り、両方のアーキテクチャで公開されます。amd64 のイメージしか持たないミラーやフォークは、`t4g` では起動しません。

- テンプレートに `t4g` があるリリースが必要です。それより前の `AF_VERSION` では、インストーラは、シークレットの書き込みとスタックの作成をする前に止まります。
- アーキテクチャはスタックを作るときに決まります。既存のスタックを `t3` と `t4g` の間で変えるとインスタンスの置き換えになり、スタックポリシーが拒否します。撤収して作り直してください。
- そのタイプは、インストーラが構築するリージョンの最初のアベイラビリティゾーンで提供されている必要があります。手で作る場合は `AvailabilityZone` を指定できます。
- 撤収は、作り直しの設定の中にインスタンスタイプも表示します。指定を忘れると `t3.large` で作り直されます。
- データのスナップショットから作り直すと、データは残り、保存されている `.env` で起動します。そのため、そこに書かれたイメージが新しいアーキテクチャ向けにも存在する必要があります。ワークスペースは、次の起動時に npm・pip・uv のパッケージを可能な範囲で入れ直します。メンバーが入れたそれ以外のプログラムは、入れ直してください。

## 最初のメンバーを追加する

Console の URL を開き、`SUPER_ADMIN_EMAILS` に書いたアカウントでサインインします。新規インストールのデフォルトは招待制（`AF_PROVISION=invite`）です。起動時に作られる `default` テナントを使います。

1. Console のアカウントメニューから **テナント設定**を開きます。テナントの選択欄がある場合は **Default**（slug は `default`）を選びます。
2. **運用**の **メンバー**を開き、名簿の下にある **メンバー追加**までスクロールします。
3. **email** 欄に本人がサインインに使うメールアドレスを入力し、ロールが `member` であることを確認して **追加**を押します。

追加したメンバーに Console の URL を伝えます。デプロイメント共通のサインイン方法では、デプロイメントやプロバイダーのメールアドレス・ドメインの許可リストに載っていなくても、そのアドレスでサインインできます。GitHub の組織への所属や Entra のテナント制限などは引き続き適用されます。

招待のルールやトラブルシューティングは [メンバーを追加する](../admin/members/add.ja.md) を参照してください。

## インスタンスのメタデータを守る

インスタンスは、ホップ数 1 の IMDSv2 を必須にしています（`cfn.yaml` の `MetadataOptions`）。

- インスタンスプロファイル（Systems Manager と、スタックのシークレットの読み取り）は、ホストとホストネットワークで動く Control Plane（1 ホップ）からは届き、docker ブリッジ上のワークスペース（2 ホップ）からは届きません。
- ワークスペースは `AWS_EC2_METADATA_DISABLED=true` 付きで起動します。Control Plane に `AF_WS_WORKLOAD_AWS=1` があるときは付けませんが、ホップ数の制限は外れないので、どちらでもインスタンスプロファイルには届きません。
- このテンプレートは、デプロイメントが費用を払う Bedrock のルート（provided routes）を提供しません。Control Plane がルート用のロールを引き受けるための AWS の ID がないからです。代わりに ECS のスタックの `ProvidedRoutes=on` を使います。

この設定より前に作ったスタックには、スタックを更新するのではなく、動いているインスタンスに直接適用します。`LatestUbuntuAmi` は更新のたびに解決し直され、新しい AMI ならインスタンスが作り直されるからです。データボリュームが独立する前のテンプレートで作ったスタックは、データをインスタンス自身のボリュームに置いています。このテンプレートで更新しないでください（インスタンスが置き換わります）。新しいスタックを作り、バックアップを復元します。

```bash
aws ec2 modify-instance-metadata-options --instance-id <id> \
  --http-tokens required --http-put-response-hop-limit 1 --http-endpoint enabled
```

動いていたワークスペースは、Console で停止して起動するまで、古いコンテナと環境のままです（`docker compose up -d` では作り直されません）。停止して起動したあと、ワークスペースのシェルで確かめます。

| 確かめること | `AF_WS_WORKLOAD_AWS` がオフ（デフォルト） | `AF_WS_WORKLOAD_AWS=1` |
|---|---|---|
| `echo ${AWS_EC2_METADATA_DISABLED:-unset}` | `true` と出る | `unset`（意図どおり） |
| プロファイルなしの `aws sts get-caller-identity` | 「Unable to locate credentials」で失敗する | — |
| 下のトークンリクエスト | `200` が出ない | `200` が出ない |

```bash
curl -s -o /dev/null -m 3 -w '%{http_code}' -X PUT -H 'X-aws-ec2-metadata-token-ttl-seconds: 60' http://169.254.169.254/latest/api/token
```

ほかの形態の扱いは [そのほかの運用上の制御](secure/controls.ja.md#ホストのクラウド認証情報へのアクセスを制限する) にあります。

## 4. スタックを削除する

CloudFormation スタックを削除し、必要に応じて保持されたリソースを削除します。

```bash
aws cloudformation delete-stack --stack-name agent-fleet-test
aws cloudformation wait stack-delete-complete --stack-name agent-fleet-test
```

Elastic IP・セキュリティグループ・インスタンス・インスタンスロール・Route 53 のレコード・キーペアが、スタックと一緒に消えます。

### 保持したデータボリュームとシークレットを削除する

`Persistence=retain`（デフォルト）ではデータボリュームが切り離された状態で残り、課金が継続します。`Name` タグ `agent-fleet-<stack>-data` で検索し、必要ならスナップショットを作成してから削除します。

```bash
aws ec2 delete-volume --volume-id <id>
```

インストーラーが作成したシークレットはスタックの外部にあります。同じスタックを再作成しない場合は削除します。`ssm:GetParametersByPath` と `ssm:DeleteParameters` が必要です。1 回の呼び出しで削除できるパラメータは最大 10 件です。

```bash
aws ssm get-parameters-by-path --path /agent-fleet/<stack> --query 'Parameters[].Name' --output text | tr '\t' '\n' | xargs -n 10 aws ssm delete-parameters --names
```

データボリュームから復元したデプロイメントでは、シークレットがそのデプロイメントの `.env` に保存されます。マスターキーは別途シークレット保管庫に保存してください。

検証に使用したサインイン IdP クライアントも削除してください。対象には Google Cloud Console の OAuth クライアントや、Entra、Okta などのアプリ登録が含まれます。クライアントシークレットは検証時に使用されています。

### インポートしたキーペアの `DELETE_FAILED` を解消する

`AWS::EC2::KeyPair` のハンドラーは、取り込んだキーでも SSM の Parameter Store に触れます。デプロイしたユーザーに `ssm:*` がない（`AmazonSSMReadOnlyAccess` だけなど）と、キーペアが `InternalFailure` で消えず、スタックが `DELETE_FAILED` になります。
そのリソースだけ残してスタックを消し、キーペアを直接消します。

```bash
aws cloudformation delete-stack --stack-name agent-fleet-test --retain-resources KeyPair
aws cloudformation wait stack-delete-complete --stack-name agent-fleet-test
aws ec2 delete-key-pair --key-name agent-fleet-test-key
```

デプロイするユーザーに `/ec2/keypair/*` の `ssm:PutParameter`・`ssm:DeleteParameter` を与えておけば、この問題は起きません。

## 関連

- [Docker Compose で構築する](compose/install.ja.md)
- [ECS に構築する](aws-ecs/install.ja.md)（同じインストーラの `AF_INSTALL_TARGET=ecs`）
- [インストールする](install.ja.md)
- [バックアップして復元する](run/backup-restore.ja.md)・[アップグレードする](run/upgrade.ja.md)
