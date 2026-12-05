---
audience: "AWS の EC2 1 台に、Docker Compose の配備を構築する人"
source_of_truth: "`deploy/aws/ec2-single/cfn.yaml`・`deploy/release/dist-repo/install-ecs.sh`・`deploy/compose/release.sh`（食い違ったらこのページのバグ）"
---

# EC2 1 台に構築する

[English](aws-ec2-single.md) | 日本語

CloudFormation で EC2 インスタンスを 1 台構築し、その上で Docker Compose の配備を動かします。
要るのは AWS CLI だけで、Terraform は使いません。片付けもコマンド 1 つです。
やり方は 2 つあります。値を尋ねてリリースを入れ、あとでアップグレードもする [AWS CloudShell の 1 コマンド](#aws-cloudshell-から構築する) と、自分で作ったバンドルを送る [テンプレートを手で使う方法](#1-スタックを構築する) です。
前もって準備し、決めておくことは [Docker Compose での配備を準備する](compose/prepare.ja.md#ec2-1-台で立てるとき) にあります。

## 全体像

| あなたがやること | 起きること |
|---|---|
| CloudShell でインストーラを実行するか、自分でスタックをデプロイする | Ubuntu 24.04 のインスタンス（cloud-init で Docker 入り）、`/srv/agent-fleet` の独立したデータボリューム、Elastic IP、Route 53 の A レコード、Systems Manager 用のインスタンスロールができる。インストーラなら、初回の起動でリリースも入る |
| 手で使うとき: 手元でリリースのバンドルとイメージを作って送り、`.env` を書いて `docker compose up -d` する | インスタンスで git をクローンせずに、バンドルだけで配備を構築できる |
| 初回の起動を待つ | Caddy が Let's Encrypt の証明書を取り、Console が `https://<Fqdn>` で開く |
| いらなくなったらスタックを消す | スタックの中のものがすべて消える |

ECS の配備ではなく、1 台の VM の上の Docker Compose です。ECS は [デプロイ先を選ぶ](choose.ja.md) で比べます。

## 始める前に

| 用意するもの | 補足 |
|---|---|
| AWS CLI と、デプロイに使う IAM 権限 | EC2・Route 53・CloudFormation・IAM。スタックはインスタンスロールを作り（`CAPABILITY_IAM`）、`AWS::LanguageExtensions` 変換を使います（`CAPABILITY_AUTO_EXPAND`）。インストーラは SSM Parameter Store にシークレットを書き（`/agent-fleet/*` への `ssm:PutParameter` と `ssm:GetParameter`）、Run Command も送ります（`ssm:SendCommand`・`ssm:GetCommandInvocation`・`ssm:DescribeInstanceInformation`）。CloudShell には AWS CLI が入っています |
| Route 53 のパブリックホストゾーン | ドメインがそのゾーンに委任されていないときは、下の [DNS の注意](#dns-の注意) |
| 手で使うときだけ: x86_64（amd64）のマシンの Docker | リリースのバンドルとイメージを作ります。インスタンスは amd64 なので、Apple Silicon などの arm64 のマシンで作ったイメージは動きません。インストーラはリリースをダウンロードします |
| サインイン用の IdP のクライアント | [サインインの方法を設定する](signin/overview.ja.md) |

## AWS CloudShell から構築する

構築するアカウントとリージョンで CloudShell を開き、ECS のインストーラを実行します。最初の質問が何を構築するかで、`ec2-single` と答えます。

```bash
curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-ecs.sh | bash
```

最新のリリースをダウンロードし（`AF_VERSION=<v>` で固定できます）、リリースの `SHA256SUMS` と照らします。続いて、スタック名（既定は `af-single`）、Console の DNS 名、その Route 53 のゾーン（合うパブリックゾーンを候補に出します）、管理者、サインインできる人、IdP のクライアント、`Persistence`、インスタンスタイプを尋ね、計画を見せ、確認のあと構築します。何かを書く前に、インスタンス上の `install-compose.sh` と同じ基準で答えを確かめます（空白・引用符・`$` を含むシークレットは断り、管理者はサインインできる人に含まれていなければなりません）。スタックは数分でできます。そのあと初回の起動で Docker を入れ、イメージを取り、証明書を取ります。スクリプトは `https://<fqdn>/healthz` が `ok` と応えるまで待ちます。全部で 5〜15 分です。入れられるのはリリースの版（`x.y.z`）だけです。`update.sh` はそれ以外を更新しません。

| すること | 中身 |
|---|---|
| シークレットを SSM に置く | `/agent-fleet/<stack>/master-key` と `cookie-secret` を、SSM に無いときだけ生成します。IdP のクライアントシークレット（`google-client-secret` か `oidc-client-secret`）も置きます。保存済みのものと置き換えるシークレットは、スタックを作る前に、このビルド専用の名前（`google-client-secret.b<時刻>`）に書き、スタックはその名前を読みます。作成の直後に実行が切れても、そのシークレットで構築され、スタック名の取り合いに負けた実行は何も変えません。生成したマスターキーは端末に 1 度だけ表示します。パスワード保管庫に控えてください。インスタンスロールが読めるのはこの接頭辞の下だけです（すべてのパラメータを読める `AmazonSSMManagedInstanceCore` は付けません）。スタックのパラメータにもユーザーデータにも、秘密は入りません |
| 初回の起動でリリースを入れる | ユーザーデータは `agent-fleet-boot.service` を書いて起動するだけです。このサービスが、データボリュームが空なら初期化して `/srv/agent-fleet` にマウントし、Docker を入れ、シークレットを読み、`install-compose.sh` を質問なしで実行します。compose のディレクトリは `/srv/agent-fleet/agent-fleet-<version>`（`/srv/agent-fleet/current` からリンク）、`DATA_DIR` は `/srv/agent-fleet/data` です。ログは `sudo journalctl -u agent-fleet-boot` で読めます。サービスは起動のたびに動くので、失敗した手順（パッケージの取得や SSM の読み取り）は再起動かインストーラの再実行でやり直されます。ボリューム上の配備は、Control Plane を起動したときの compose ファイルで起動します（自分のオーバーレイを常に使うなら `.env` に `COMPOSE_FILE` を書きます）。Docker はボリュームがマウントされるまで起動しません |
| 使われている名前を断る | ゾーンにその名前のレコードがもうあるとき、別の実行がその間にスタックを作ったときは止まります（スタックは作るだけで、更新はしません） |
| データを守る | データボリュームは独立したリソースで、スタックには [`stack-policy.json`](https://github.com/k-k1/agent-fleet/blob/main/deploy/aws/ec2-single/stack-policy.json) を付けます。インスタンスやボリュームを置き換える更新は断られます |
| アップグレードする | スタックができていれば、新しい `AF_VERSION` での実行はインスタンスに入っている版を読み、確認のあと、そのリリースの `update.sh` を Systems Manager の Run Command でインスタンス上で実行します（SSH は使いません）。まず試し実行、次にアップグレードで、アップグレードは何かを変える前にバックアップを取ります（[アップグレードする](run/upgrade.ja.md)）。リリースが `docker-compose.yml`・`Caddyfile` を変えたり `.env.example` にキーを足したりしているときは、何も変えずに止まり、2 つのリリースの間の差分を表示します。インスタンス自身のファイルとの差分はファイル名だけを示し、出力の全体はインスタンスに残します（`/var/lib/agent-fleet/logs/`、root だけが読めます）。そこでのあなたの編集に秘密が含まれることがあるからです。読んだら `AF_INSTALL_BUNDLE_REVIEWED=1` を付けてもう一度実行します（対話の実行なら尋ねます）。dry run とアップグレードの間に、入っている版・インスタンス上の compose ファイル・リリースが変わったら、何も変えずに止まります。古い版には戻しません。インスタンスで同時に動くコマンドは 1 つだけです。スタック自体は更新しません |
| 続きをする | 同じ版なら、Control Plane がその版で動き、Console がホスト上と公開の名前の両方で応えていれば、Console のアドレスを表示し直すだけです。そうでなければ続きをします。終わらなかった初回の起動はやり直し、アップグレードが止めたままの Control Plane やプロキシは起動します（そのアップグレードが取ったバックアップは残ります）。CloudShell のセッションが切れたら、同じコマンドをもう一度実行します。Run Command の ID は送るときに表示し、`~/agent-fleet-ecs/state/` に残します |

- リダイレクト URI `https://<fqdn>/oauth2/callback` を IdP に登録します。スクリプトが最後に表示します。
- インスタンスのシェルに SSH の鍵は要りません。`aws ssm start-session --target <instance-id>`（出力の `SessionCommand`）で入れます。`PublicKey` を空にすれば 22 番は閉じたままです。
- 質問なしで構築するときは、答えをすべて `AF_INSTALL_*` の変数（`AF_INSTALL_TARGET=ec2-single`・`AF_INSTALL_FQDN`・`AF_INSTALL_ADMIN`・IdP のクライアントなど）か、`AF_INSTALL_ANSWERS` で指定したファイルで渡し、`AF_INSTALL_YES=1` を付けます。答えを 1 つでもそうして渡すと、何も尋ねず、足りない答えがあれば止まります。変数の一覧は[スクリプトの冒頭](https://github.com/k-k1/agent-fleet/blob/main/deploy/release/dist-repo/install-ecs.sh)にあります。
- **アップグレードのためにスタックを更新しないでください。** インストーラを実行し直します。スタックを更新すると AMI を引き直し、新しければインスタンスが置き換わります。スタックポリシーがその更新を断ります。
- 再実行で `AF_INSTALL_FQDN` を渡すなら、そのスタックの名前と同じでなければなりません。同じスタック名で別の名前を渡すと、ほかの人の配備を更新せずに止まります。

### データボリュームのスナップショットから復元する

1. データボリューム（出力の `DataVolumeId`）のスナップショットを取り、`completed` になるまで待ちます: `aws ec2 create-snapshot --volume-id <id>`
2. 古いスタックを消すか、別のスタック名と FQDN にします。DNS の名前は空いていなければなりません。
3. `AF_INSTALL_DATA_SNAPSHOT=snap-…` を付けて構築します（手で使うときは `DataSnapshotId` と、スナップショット以上の `DataVolumeSizeGb`、空の `Version`。インストーラは両方を自分で合わせます）。シークレットは書かず、新しくインストールもしません。配備は自分の `.env` を使い続けます。
4. 初回の起動は `/srv/agent-fleet/current` の配備を、版にかかわらずそのまま起動します。新しい `AF_VERSION` でインストーラを実行し直せばアップグレードします。`current` の無いボリューム（リンクを作らなかった手作業のインストール）は何も起動せず、インストーラは止まります。シェルを開き、`sudo ln -sfn /srv/agent-fleet/agent-fleet-<version> /srv/agent-fleet/current` と `sudo systemctl restart agent-fleet-boot` を実行してから、インストーラをもう一度実行します。
5. 別の FQDN で復元すると、復元した `.env` は古い名前のままなので、インストーラはそこで止まります。シェルで `/srv/agent-fleet/current/.env` の `PUBLIC_DOMAIN=<新しい fqdn>` と `PUBLIC_BASE_URL=https://<新しい fqdn>` を書き換え（`sudo`）、`sudo systemctl restart agent-fleet-boot` を実行し、`https://<新しい fqdn>/oauth2/callback` を IdP のクライアントに登録してから、インストーラをもう一度実行します。

## 1. スタックを構築する

ここから [3. インスタンスで起動する](#3-インスタンスで起動する) までが手で使う方法です。`Version` を空にすると、初回の起動は Docker を入れてデータボリュームをマウントするだけです。最初のデプロイの直後にスタックポリシーを付けます。`cloudformation deploy` では付けられません。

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

| パラメータ | 既定 | 意味 |
|---|---|---|
| `HostedZoneName` | 空 | 既存の Route 53 のパブリックホストゾーン。末尾のドットを付けます（`example.com.`）。これか `HostedZoneId` を渡します |
| `HostedZoneId` | 空 | ゾーンの ID。名前より優先します。同じ名前のプライベートゾーンがあるときに要ります |
| `Fqdn` | （必須） | Console のホスト名。TLS と OAuth のリダイレクトに使います |
| `SSHLocation` | `0.0.0.0/0` | SSH を許す CIDR。自分の `<ip>/32` にして絞ります |
| `PublicKey` | 空 | 取り込む SSH の公開鍵（`*.pub` の中身）。空ならキーペアも 22 番も作らず、Session Manager で入ります |
| `InstanceType` | `t3.large` | `t3.medium`・`t3.large`・`t3.xlarge`・`t3.2xlarge`。`t3.medium`（4 GB）なら下の [メモリの小さいインスタンス](#メモリの小さいインスタンス) |
| `VolumeSizeGb` | `30` | ルートボリューム（OS・Docker・イメージ）のサイズ。インスタンスと一緒に消えます |
| `AvailabilityZone` | リージョンの最初のゾーン | インスタンスとデータボリュームのゾーン。ボリュームを動かさずに済むよう固定します |
| `DataVolumeSizeGb` | `50` | `/srv/agent-fleet` にマウントする、暗号化したデータボリューム。`DATA_DIR` と compose のディレクトリをここに置きます |
| `Persistence` | `retain` | `retain`: データボリュームはスタックより長く残ります。`delete`: 一緒に消えます |
| `DataSnapshotId` | 空 | このスナップショットからデータボリュームを作ります（[スナップショットから復元する](#データボリュームのスナップショットから復元する)） |
| `Version`・`SsmPrefix`・`AdminEmails` ほか | 空 | インストーラが初回の起動のインストールに渡す値。手で使うときは空のままにします |
| `LatestUbuntuAmi` | Canonical の SSM パラメータ | 最新の Ubuntu 24.04 の AMI。そのままにします。どのリージョンでも使えます |

出力には `PublicIp`・`InstanceId`・`DataVolumeId`・`Fqdn`・`ConsoleUrl`・`OAuthRedirectUri`・`SessionCommand` と、鍵があれば `SshCommand` が出ます。セキュリティグループは 80 番と 443 番を全体に、`PublicKey` があれば 22 番を `SSHLocation` に開きます。

### DNS の注意

Route 53 の A レコードが効くのは、ドメインがそのホストゾーンに委任されているときだけです（レジストラの NS レコードが、ゾーンの `awsdns-*` のサーバーを指している状態）。
ドメインをほかの DNS で管理しているときは、次のどちらかにします。

- その DNS に A レコードを足します。
- DNS を使わず、Elastic IP の **sslip.io** を使います。`Fqdn`・`PUBLIC_DOMAIN` を `<ダッシュ区切りの IP>.sslip.io`（例: `203-0-113-7.sslip.io`）にすると、設定なしでその IP に解決され、本物の Let's Encrypt の証明書も取れます。

## 2. バンドルをインスタンスに送る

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
> **x86_64（amd64）のマシンで実行してください。** `--save` は、実行したマシンのアーキテクチャのイメージだけを書き出します（複数のアーキテクチャを指定すると、`--save` は実行を拒否します）。テンプレートの AMI は amd64 の Ubuntu なので、arm64 のマシンで作ったイメージはインスタンスで動きません。

## 3. インスタンスで起動する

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
sudo mkdir -p /srv/agent-fleet/data && sudo chown 1000:1000 /srv/agent-fleet/data
# agent-fleet-boot.service は起動のたびに current の先を起動する
sudo ln -sfn /srv/agent-fleet/agent-fleet-0.1.0 /srv/agent-fleet/current
docker compose up -d
docker compose logs -f caddy cp
```

- `.env` の各値の意味とシークレットの作り方は [Docker Compose で構築する](compose/install.ja.md#同じ手順を手作業で) と同じです。
- 80 番と 443 番が開いているので、Caddy が `<Fqdn>` の本物の Let's Encrypt の証明書を取ります。
- IdP のクライアントに `https://<Fqdn>/oauth2/callback` を登録します。有効にするどの IdP でも、この 1 つで足ります。
- `https://<Fqdn>` を開いてサインインします。

最初の管理者については次のとおりです。

- 最初の管理者を通すのは `AF_OAUTH_ALLOWED_DOMAINS` です。そのあとは、管理パネルでテナントに招待した人は、そこに入っていなくてもサインインできます。
- テナント専用のサインインページは `https://<Fqdn>/login/<slug>` です。
- `SUPER_ADMIN_EMAILS` は起動のときに 1 回だけ読まれ、配備管理者を決めるのはこの値だけです。アドレスを外して再起動すると、データベース上のロールも外れます。

### メモリの小さいインスタンス

`t3.medium`（4 GB）では、ワークスペースを起動する前に `.env` の `WS_MEMORY` を下げます（例: `2g`）。下げないと、Claude のインストールの途中でインスタンスがメモリ不足になります。

## インスタンスのメタデータを守る

インスタンスは、ホップ数 1 の IMDSv2 を必須にしています（`cfn.yaml` の `MetadataOptions`）。

- インスタンスプロファイル（Systems Manager と、スタックのシークレットの読み取り）は、ホストとホストネットワークで動く Control Plane（1 ホップ）からは届き、docker ブリッジ上のワークスペース（2 ホップ）からは届きません。
- ワークスペースは `AWS_EC2_METADATA_DISABLED=true` 付きで起動します。Control Plane に `AF_WS_WORKLOAD_AWS=1` があるときは付けませんが、ホップ数の制限は外れないので、どちらでもインスタンスプロファイルには届きません。
- このテンプレートは、配備が費用を払う Bedrock のルート（provided routes）を提供しません。Control Plane がルート用のロールを引き受けるための AWS の ID がないからです。代わりに ECS のスタックの `ProvidedRoutes=on` を使います。

この設定より前に作ったスタックには、スタックを更新するのではなく、動いているインスタンスに直接適用します。`LatestUbuntuAmi` は更新のたびに解決し直され、新しい AMI ならインスタンスが作り直されるからです。データボリュームが独立する前のテンプレートで作ったスタックは、データをインスタンス自身のボリュームに置いています。このテンプレートで更新しないでください（インスタンスが置き換わります）。新しいスタックを作り、バックアップを復元します。

```bash
aws ec2 modify-instance-metadata-options --instance-id <id> \
  --http-tokens required --http-put-response-hop-limit 1 --http-endpoint enabled
```

動いていたワークスペースは、Console で停止して起動するまで、古いコンテナと環境のままです（`docker compose up -d` では作り直されません）。停止して起動したあと、ワークスペースのシェルで確かめます。

| 確かめること | `AF_WS_WORKLOAD_AWS` がオフ（既定） | `AF_WS_WORKLOAD_AWS=1` |
|---|---|---|
| `echo ${AWS_EC2_METADATA_DISABLED:-unset}` | `true` と出る | `unset`（意図どおり） |
| プロファイルなしの `aws sts get-caller-identity` | 「Unable to locate credentials」で失敗する | — |
| 下のトークンリクエスト | `200` が出ない | `200` が出ない |

```bash
curl -s -o /dev/null -m 3 -w '%{http_code}' -X PUT -H 'X-aws-ec2-metadata-token-ttl-seconds: 60' http://169.254.169.254/latest/api/token
```

ほかの形態の扱いは [そのほかの運用上の制御](secure/controls.ja.md#ワークスペースにホストのクラウドの-id-を渡さない) にあります。

## 4. 片付ける

スタックの中のものは、すべて消えます。

```bash
aws cloudformation delete-stack --stack-name agent-fleet-test
aws cloudformation wait stack-delete-complete --stack-name agent-fleet-test
```

Elastic IP・セキュリティグループ・インスタンス・インスタンスロール・Route 53 のレコード・キーペアが、スタックと一緒に消えます。

- `Persistence=retain`（既定）なら、データボリュームは外れた状態で残り、費用もかかり続けます。`Name` タグ `agent-fleet-<stack>-data` で探し、データが要るならスナップショットを取ってから消します: `aws ec2 delete-volume --volume-id <id>`
- インストーラのシークレットはスタックの外にあります。そのスタックをもう作らないなら消します（`ssm:GetParametersByPath` と `ssm:DeleteParameters` が要ります。1 回で消せるのは 10 個までです）: `aws ssm get-parameters-by-path --path /agent-fleet/<stack> --query 'Parameters[].Name' --output text | tr '\t' '\n' | xargs -n 10 aws ssm delete-parameters --names`。ボリュームから復元した配備は、シークレットを自分の `.env` に持っています。それでもマスターキーは保管庫に控えておきます。
試験に使った **サインインの IdP のクライアント**（Google Cloud Console の OAuth クライアントや、Entra・Okta などのアプリの登録）も消します。そのシークレットは試験のあいだ使われていました。

### キーペアが消えずに `DELETE_FAILED` になるとき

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
