---
audience: "AWS の ECS（`ecs` / `ecs-ec2`）に新しくデプロイメントを構築するデプロイメント管理者"
source_of_truth: "テンプレートは `deploy/aws/ecs/cfn/*.yaml`、スクリプトは `deploy/aws/ecs/release-ecr.sh` と `standup.sh`、パラメータの詳細は `deploy/aws/ecs/cfn/PARAMETERS.md`"
---

# ECS に構築する

[English](install.md) | 日本語

AWS の ECS に Agent Fleet を構築し、Control Plane を起動して、IdP でサインインできるところまで進めます。
スタックの構成と順番は [ECS デプロイメントの構成](overview.ja.md) にあります。前もって決めることと、ほかの人に頼むものは [ECS デプロイメントを準備する](prepare.ja.md) にあります。

## デプロイの順序

1. ECS クラスターの作成に必要なサービスリンクロールをアカウントごとに 1 回作成します。メンバー別に費用を集計する場合は、Control Plane が費用を取得できるように Cost Explorer へのアクセスも確認します。
2. `00-network`、`10-data`、`20-platform` をデプロイし、ネットワーク、EFS と RDS、ECR、ECS クラスター、IAM ロールを作成します。
3. ECS がイメージを取得できるように、ECR にイメージを push します。
4. 使用する機能に応じて EC2 スロットプール（`40-ec2-pool`）、読み上げ（`50-tts`）、セルフホスト推論（`60-engines`）のスタックをデプロイします。
5. Control Plane のシークレットを SSM に登録し、サインインのコールバック用に IdP にリダイレクト URI を登録します。
6. `30-ingress` をデプロイし、証明書、ALB、DNS、Control Plane サービスを作成します。Console にサインインできることを確認します。
7. メンバー別に費用を集計する場合は、デプロイ当日にワークスペースを 1 つ起動します。Control Plane はタグを付与し、AWS がキーを検出したあとにコスト配分タグを有効にします。キーの検出には最大 24 時間かかります。

コマンドはリポジトリの `deploy/aws/ecs/` で実行します。`standup.sh` は上記の順序で実行します。デフォルトでは、`capture-env.sh` が保存したパラメータ（`params/30-ingress` など）を使って既存のデプロイメントを再構築します。保存済みパラメータがない場合は、すぐに終了します。

初回構築では、[AWS CloudShell](#aws-cloudshell-から構築する) でパラメータを対話形式で入力するか、[パラメータディレクトリを `standup.sh` に渡す](#パラメータファイルから構築する)か、以下の手順に沿って各スタックを手動でデプロイします。

## AWS CloudShell から構築する

構築するアカウントとリージョンで CloudShell を開き、次を実行します。

```bash
curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-ecs.sh | bash
```

最初に `ecs`（デフォルト）または `ec2-single` を選択します。後者では EC2 インスタンス 1 台で Docker Compose を実行します。手順は [EC2 1 台に構築する](../aws-ec2-single.ja.md#aws-cloudshell-から構築する)を参照してください。インストーラーは最新のリリースをダウンロードしてリリースの `SHA256SUMS` と照合し、`crane` をダウンロードします。リリースを固定するには `AF_VERSION=<v>` を設定します。

スタック名プレフィックス、Console の DNS 名、Route 53 ゾーン、管理者、サインイン許可リスト、IdP クライアント、`Persistence`、EC2 スロットプールの利用有無を入力します。Route 53 ゾーンの選択時には、該当するパブリックゾーンが候補に表示されます。

インストーラーは `~/agent-fleet-ecs/` の下に[パラメータディレクトリ](#パラメータファイルから構築する)を作成し、`standup.sh` を実行します。計画を確認して構築を開始します。所要時間は約 30 分です。

| 処理 | 動作 |
|---|---|
| SSM シークレットの登録 | `cookie-secret` と `master-key` を生成し、IdP のクライアントシークレットを保存します。どれも SSM にないときだけで、鍵は上書きしません。生成したマスターキーは 1 度だけ端末に表示するので、パスワード保管庫に控えます。無人で実行したときは、代わりに読み出すコマンドを表示します。SSM にある IdP のクライアントシークレットはそのまま使います。異なる値を指定すると処理が停止します。`AF_INSTALL_REPLACE_SECRET=1` で置き換えます。対話実行では置き換えを確認します。 |
| CloudShell セッションの認証情報 | リージョンだけを持つ `agent-fleet-cloudshell` というプロファイルを、`~/agent-fleet-ecs/aws/` の専用の設定ファイルに書きます。`~/.aws` にあるご自身のプロファイルは読みません。CloudShell の外では `AF_PROFILE=<profile>` を指定します。 |
| 中断後の再開 | CloudShell は使っていないセッションを終了しますが、スタックのデプロイは続きます。同じコマンドをもう一度実行すると、進行中のスタックを待ってから、保存済みのディレクトリを使って再開します。 |
| アップグレード | ingress のスタックがもうあるとき、新しい `AF_VERSION` で実行すると、確かめたあとでイメージを ECR にコピーして `update.sh` を実行します。途中で止まった更新は、同じコマンドをもう一度実行すると最後まで進みます。それ以外は、同じバージョンなら Console のアドレスを再表示します。`AF_INSTALL_MCP_CATALOG=off` を付けると、MCP カタログを無効のままにします（[MCP カタログ](../secure/mcp.ja.md#mcp-カタログ)）。実行するコマンドに付け加えてください。端末から実行すると、これまでどおり更新の前に確認されます。確認なしで実行する場合は、これまでどおり `AF_INSTALL_YES=1` と必要な回答を指定します。更新では `update.sh --mcp-catalog off` として渡し、最初の構築ではパラメータに書き込みます。保存済みの回答から構築を続ける場合や `AF_INSTALL_PARAMS_DIR` を使う場合に、`params/30-ingress` の `McpCatalog` と値が違うと、変更するファイルを示して止まります。すでにそのバージョンで動いているデプロイメントは更新されないため、切り替える `update.sh` のコマンドを表示して止まります。 |
| デプロイメント設定の記録 | 構築のあとで、[手順 4](#パラメータファイルから構築する) と同じように `capture-env.sh` を実行します。 |
| 一時停止、再開、撤去 | `bash -s -- pause`、`resume`、`teardown` で、バンドルの `pause.sh` と `teardown.sh` を同じプロファイルで実行します。[AWS CloudShell から一時停止、再開、撤去する](lifecycle.ja.md#aws-cloudshell-から一時停止再開撤去する)を参照してください。 |

- IdP にリダイレクト URI `https://<fqdn>/oauth2/callback` を登録します（[手順 2](#2-idp-にリダイレクト-uri-を登録する)）。最後にスクリプトが表示します。そのあと、[最初のメンバーを追加します](#最初のメンバーを追加する)。
- ECR リポジトリ名が固定されているため、各 AWS アカウントで構築できるデプロイメントは、リージョンごとに 1 つです。
  - 同じアカウントで 2 つ目を構築する場合は、別のリージョンとスタック名プレフィックスを指定します。デフォルトのプレフィックスは `af-ecs` で、スタック名は `<prefix>-network` から `<prefix>-ingress` です。IAM ロール名にはスタック名が入り、リージョンは入りません。
  - リポジトリまたは同名の IAM ロールを別のデプロイメントが所有している場合、`standup.sh` はリソースを作成する前に終了します。
- 質問なしで構築するときは、答えをすべて `AF_INSTALL_*` の変数か、`AF_INSTALL_ANSWERS` で指定したファイルで渡し、`AF_INSTALL_YES=1` を付けます。変数の一覧は[スクリプトの冒頭](https://github.com/k-k1/agent-fleet/blob/main/deploy/release/dist-repo/install-ecs.sh)にあります。
- 質問にないパラメータを設定するときは、`deploy/aws/ecs/example/` の写しを埋めて、`AF_INSTALL_PARAMS_DIR=<dir>` で渡します。

## パラメータファイルから構築する

`deploy/aws/ecs/example/` に、初めて構築するときのパラメータがスタックごとに 1 ファイルずつあります。形式は `capture-env.sh` が書くものと同じです。これを写して埋め、`standup.sh` に渡すと、このページの順番でスタックを構築し、途中でイメージを ECR にコピーします。リポジトリにある値は架空のものです。環境固有の値は `<fill-in: …>` と書いてあり、1 つでも残っていると `standup.sh` は構築を拒みます。

| ファイル | 中身 |
|---|---|
| `env` | ネットワーク、データ、プラットフォームのスタック名。すべてデフォルト値です。ingress のスタックは `--stack` で名前を付けます |
| `params/00-network`、`10-data`、`20-platform` | よく変えるパラメータだけです。残りはテンプレートのデフォルト値になります |
| `params/30-ingress` | Console の名前とゾーン、サインインを許す人、IdP。`<fill-in: …>` はここにあります |
| `optional/40-ec2-pool`、`50-tts`、`60-engines` | 使う層のファイルを `params/` に写します。ファイルがあることが依頼になります。プールを使うときは、`params/30-ingress` に `WsRuntime=ecs-ec2` も書きます |

1. [サービスリンクロール](#アカウントの前提条件)を作り、[シークレットを SSM に入れ](#1-control-plane-のシークレットを-ssm-に入れる)ます（事前確認がそれらの有無を調べます）。`crane` も入れておきます。IdP にはリダイレクト URI を登録します（[手順 2](#2-idp-にリダイレクト-uri-を登録する)）。
2. リポジトリのルートで、ディレクトリをリポジトリの外へ写して埋めます。ゾーンやアドレスが含まれるため、写しはリポジトリの外に置きます。

   ```bash
   cp -r deploy/aws/ecs/example ~/af-first-build
   $EDITOR ~/af-first-build/params/30-ingress
   ```

3. 計画を読んでから構築します（これもリポジトリのルートで実行します）。

   ```bash
   deploy/aws/ecs/standup.sh --profile <p> --region <r> --params-dir ~/af-first-build --image-tag <v>
   deploy/aws/ecs/standup.sh --profile <p> --region <r> --params-dir ~/af-first-build --image-tag <v> --yes
   ```

4. [動いたことを確かめ](#4-デプロイメントを確認する)たら、撤去と再構築で使えるように、構築した内容を記録します。`deploy/aws/ecs/capture-env.sh --profile <p> --region <r>`（ingress のスタックに名前を付けたなら、同じ `--stack <name>` を付けます）

- `--image-tag` は必須です。初めての構築には記録したタグがありません。イメージを公開しているリリースのバージョンと同じ値です。
- このツールはディレクトリを読むだけで、何も書き込みません。あとで `--params-dir` なしに実行した `standup.sh` は、`capture-env.sh` が保存したものを読みます。
- ネットワーク、データ、プラットフォームのスタック名を変えるときは、`env` だけを変えます。`standup.sh` が、それらを取り込むスタックへ名前を渡します。ingress のスタックは `--stack` で名前を付けます。同じアカウントの 2 つ目のデプロイメントは、別のリージョンに置き（ECR のリポジトリの名前が決まっているため）、別のスタック名を付けます（IAM ロールの名前にはスタック名が入り、リージョンは入らないため）。ほかのデプロイメントがどちらかを持っていれば、`standup.sh` は止まります。
- `Persistence` は `params/10-data` のパラメータです。最初の構築の前にそこで決めます。
- 書かなかったパラメータは、テンプレートのデフォルト値になります。パラメータはすべて [`cfn/PARAMETERS.md`](https://github.com/k-k1/agent-fleet/blob/main/deploy/aws/ecs/cfn/PARAMETERS.md) と各機能のページにあります。

## アカウントの前提条件

### サービスリンクロールを作る

新しいアカウントには `AWSServiceRoleForECS` がなく、Service Connect のデフォルトの名前空間を持つクラスターを作ると「ECS Service Linked Role is not ready」で失敗します。

自前の推論エンジン（`60-engines`）を動かすなら、`CreateFleet` の前に AWS が求める `AWSServiceRoleForEC2Fleet` も作っておきます。なくても呼び出しが通ったアカウントはありましたが、作っておく方が安全です。

`standup.sh` はこの 2 つを作ります。手で作るときは次のとおりです。何度実行しても結果は同じで、再実行したときの「has been taken」のエラーは無視して構いません。

```bash
aws iam create-service-linked-role --aws-service-name ecs.amazonaws.com || true
aws iam create-service-linked-role --aws-service-name ec2fleet.amazonaws.com || true
# `spot` の offer を宣言する配備では、次も:
aws iam create-service-linked-role --aws-service-name spot.amazonaws.com || true
```

`spot` のオファーを宣言するデプロイメントでは、3 行目も実行します。

### Cost Explorer を使えるようにする（任意）

費用をメンバーごとに分けるなら、Control Plane は `CpTaskRole` として Cost Explorer の API（`ce:GetCostAndUsage`）で費用を読みます。その権限はテンプレートが付けます。呼び出しが通るかどうかは、ほかに次の設定でも決まります。どれもテンプレートでは設定できません。

| 設定 | 設定する人 | 補足 |
|---|---|---|
| Cost Explorer の有効化 | 管理（支払い）アカウントで 1 回、Billing and Cost Management のコンソールで Cost Explorer を開き、**Launch Cost Explorer**を選択します。AWS はこの手順を管理アカウントのルートユーザーの操作として説明しています。 | API では有効にできません。管理アカウントで有効にすると、メンバーアカウントでも有効になります。 |
| メンバーアカウントの Cost Explorer アクセス | 管理アカウントの Cost Management の設定（「Linked account access」） | デプロイメントがメンバーアカウントにある場合に適用します。すべてのメンバーアカウントに効くか、どれにも効かないかのどちらかで、AWS Billing Conductor の請求グループに入っているメンバーアカウントには効きません。メンバーアカウントから見えるのは、そのアカウントの費用だけです。 |
| SCP と権限境界による `ce:` アクションの許可 | 組織の管理者、またはロールに境界を付けた人 | 拒否や、`ce:` を含まない許可リストは、`CpTaskRole` のポリシーより優先されます。サービスコントロールポリシーが効くのはメンバーアカウントだけです。 |

Billing のコンソールの「IAM ユーザーとロールによる請求情報へのアクセス」は、このどれでもありません。IAM ユーザーやロール（SSO のロールも含む）が Billing and Cost Management のコンソールのページを開けるかどうかを決める設定で、Cost Explorer の API には効きません。オンにするのは、人がそのページを見る必要があるときだけです。

コスト配分タグの有効化は、構築したあとに行います（[費用をメンバーごとに分ける](#メンバー別のコスト配分を有効にする)）。

## 土台のスタックをデプロイする

### スタックに必要な capabilities

| スタック | `--capabilities` | 理由 |
|---|---|---|
| `00-network` | `CAPABILITY_IAM` | egress ゲートウェイのインスタンスロールを宣言している |
| `10-data` | `CAPABILITY_AUTO_EXPAND CAPABILITY_IAM` | `Transform: AWS::LanguageExtensions` を宣言している。`Persistence=retain` では、AWS Backup が EFS のバックアップに使う、名前のない IAM ロールも作る |
| `20-platform` | `CAPABILITY_NAMED_IAM` | 名前付きの IAM ロールを作る |
| `40-ec2-pool`、`60-engines`、`30-ingress` | `CAPABILITY_NAMED_IAM` | Control Plane のタスクロールに、名前付きの管理ポリシーを付ける |

足りないと、変更セットは `InsufficientCapabilitiesException … Requires capabilities : [CAPABILITY_IAM]` などで拒否されます。

### 順番にデプロイする

1. `00-network` をデプロイします。

   ```bash
   aws cloudformation deploy --stack-name af-ecs-network --template-file cfn/00-network.yaml \
     --capabilities CAPABILITY_IAM \
     --profile af-sandbox --region ap-northeast-1
   ```

2. `10-data` をデプロイします。データを残すデプロイメントでは `Persistence=retain` にします。

   ```bash
   aws cloudformation deploy --stack-name af-ecs-data \
     --template-file cfn/10-data.yaml --capabilities CAPABILITY_AUTO_EXPAND CAPABILITY_IAM \
     --parameter-overrides Persistence=retain \
     --profile af-sandbox --region ap-northeast-1
   ```

3. `20-platform` をデプロイします。

   ```bash
   aws cloudformation deploy --stack-name af-ecs-platform \
     --template-file cfn/20-platform.yaml --capabilities CAPABILITY_NAMED_IAM \
     --profile af-sandbox --region ap-northeast-1
   ```

`Persistence` のデフォルトは `delete` で、スタックを消すと EFS と RDS も消えます。

## イメージを ECR に push する

ECR のリポジトリは `20-platform` が持っています。先に `20-platform` をデプロイしてください。スタックの外でリポジトリを先に作ると、あとで `20-platform` をデプロイすると AlreadyExists で失敗します。

`release-ecr.sh` はリポジトリがあることを確かめるだけで、作りません。

```bash
# イメージがこのマシンにあるとき（deploy/release/build.sh でビルドしたもの）:
VERSION=<v> ./release-ecr.sh --profile af-sandbox --region <region>
# ビルドしたマシンが別のときは、オフライン用のイメージの tar（B）から:
VERSION=<v> ./release-ecr.sh --profile af-sandbox --region <region> \
    --images-tar agent-fleet-images-<v>.tar.gz
```

- 1 行目は、`deploy/release/build.sh` でビルドしたイメージがこのマシンにあるとき、2 行目は別のマシンで作ったイメージの tar から push するときです。
- `release-ecr.sh` が `af-engine-tools` を ECR に入れるのは、`60-engines` のスタックが**すでにある**ときだけです（アップグレード）。初めて `60-engines` を構築するときは、次の [任意のスタックをデプロイする](#任意のスタックをデプロイする) で自分で入れます。
- `af-engine-tools` は GHCR にしかなく、ローカルでビルドも配布もしないので、タグを付けて push するのではなく、レジストリ間で `crane copy` します。ECR にも GHCR にもそのタグがないと、スクリプトは止まります。先に `engine-tools-image.yml` をそのタグで実行してください。
- 公開リリースには ECS 用の `workspace:<tag>-ecs` があります。Go と Rust は必要なメンバーが設定画面からインストールします。Control Plane と同じタグで起動するため、ECR には `af-workspace:<tag>` としてコピーします。`PUBLISH_ECS_WORKSPACE=1` を付けて `deploy/compose/release.sh` を実行すると、ローカルでも作成でき、`--save` のアーカイブにも収録できます。

### イメージを手動で push する

スクリプトは次のコマンドを並べたものです。

```bash
aws ecr get-login-password --region <region> | docker login --username AWS \
    --password-stdin <acct>.dkr.ecr.<region>.amazonaws.com
# ローカル用にビルド済みのイメージにタグを付けて push する（ここで重いビルドはしない）:
docker tag agent-fleet/control-plane:<tag> <acct>.dkr.ecr.<region>.amazonaws.com/af-control-plane:<tag>
docker tag agent-fleet/workspace:<tag>     <acct>.dkr.ecr.<region>.amazonaws.com/af-workspace:<tag>
docker push <acct>.dkr.ecr.<region>.amazonaws.com/af-control-plane:<tag>
docker push <acct>.dkr.ecr.<region>.amazonaws.com/af-workspace:<tag>
```

## 任意のスタックをデプロイする

イメージを push したあと、`30-ingress` の前に、使うものだけを `40-ec2-pool`（`ecs-ec2`）、`50-tts`（読み上げ）、`60-engines`（自前の推論）の順にデプロイします。

- `50-tts` と `60-engines` のサービスは、エンジンのイメージ（`af-voicevox`、`af-engine-tools`、`af-llamacpp`、`af-comfyui`）が ECR にないと起動できず、スタックが `CREATE_IN_PROGRESS` のまま進みません。スタックより**先に** ECR に入れます。
- 初めての `60-engines` では、`af-engine-tools` を `60-engines` の `EngineToolsImageTag` のタグで GHCR からコピーします。

  ```bash
  crane copy ghcr.io/k-k1/agent-fleet/engine-tools:<EngineToolsImageTag> <acct>.dkr.ecr.<region>.amazonaws.com/af-engine-tools:<EngineToolsImageTag>
  ```

- `standup.sh` はこの順番でイメージをコピーしてからデプロイしますが、取っておいたパラメータがあるときの再構築専用です。初めて構築するときは手でコピーします。読み上げの `af-voicevox` は [日本語の読み上げを足す](tts.ja.md#有効にする) の「有効にする」、推論エンジンの `af-llamacpp`・`af-comfyui` は [推論エンジンの前提条件](engines.ja.md#前提条件)の手順 4 にあります。
- 各スタックのパラメータとイメージは、[EC2 スロットプールを使い始める](slot-pool.ja.md)、[日本語の読み上げを足す](tts.ja.md)、[推論エンジンを追加する](engines.ja.md) にあります。

## Control Plane を起動する（`30-ingress`）

サインインは Control Plane 自身が行います（`AuthMode=oauth`）。Google、OIDC の IdP 1 つ（Entra ID、Okta、Keycloak、Auth0、Cognito、GitLab）、GitHub を、単独でも並べても使えます。ALB は TLS を終端するだけです。
Control Plane の状態は RDS の Postgres に、ワークスペースのホームは EFS に置きます。どちらも `10-data` のエクスポートを参照して設定されるので、先に `10-data` をデプロイしておく必要があります。

### 1. Control Plane のシークレットを SSM に入れる

シークレットは SSM の SecureString に置き、実行ロールが読みます。平文の環境変数には入れません。

```bash
RG=ap-northeast-1
aws ssm put-parameter --profile af-sandbox --region $RG --type SecureString \
  --name /af-cp/cookie-secret       --value "$(openssl rand -hex 32)"
aws ssm put-parameter --profile af-sandbox --region $RG --type SecureString \
  --name /af-cp/master-key          --value "$(openssl rand -hex 32)"
# 有効にした IdP の分だけ使われる
aws ssm put-parameter --profile af-sandbox --region $RG --type SecureString \
  --name /af-cp/google-client-secret --value "<GOOGLE_OAUTH_CLIENT_SECRET>"   # 自分のターミナルで。共有しない
aws ssm put-parameter --profile af-sandbox --region $RG --type SecureString \
  --name /af-cp/oidc-client-secret   --value "<AF_OIDC_<ID>_CLIENT_SECRET>"
aws ssm put-parameter --profile af-sandbox --region $RG --type SecureString \
  --name /af-cp/github-client-secret --value "<GITHUB_OAUTH_CLIENT_SECRET>"
```

- GitHub でのサインインには、`30-ingress` の `GithubAllowedOrgs`（ボタンを出す）と `GithubClientId` も使い、`GithubAllowedDomains` も入れることを勧めます（[`cfn/PARAMETERS.md` の `GithubAllowedOrgs`](https://github.com/k-k1/agent-fleet/blob/main/deploy/aws/ecs/cfn/PARAMETERS.md#githuballowedorgs)）。上のシークレットはデフォルトの `GithubLoginSecret=off` のときのものです。サインイン専用のアプリを分けるなら、代わりに `github-login-client-secret` を使います（[GitHub sign-in extras](https://github.com/k-k1/agent-fleet/blob/main/deploy/aws/ecs/cfn/PARAMETERS.md#github-sign-in-extras)）。
- IdP のシークレットは、使う IdP の分だけ入れます。値は自分のターミナルで入力し、共有の画面には出さないでください。
- `master-key` を `aws/ssm` ではなく自前の KMS キーで暗号化するときは、その `put-parameter` に `--key-id <キーの ARN>` を足します。そのうえで、**先に** `20-platform` の `MasterKeyKmsKeyArn` を同じ ARN にしておきます。Control Plane のタスクが起動する前に、実行ロールに `kms:Decrypt` の権限が必要だからです。詳しくは [保存時のキーを AWS KMS にする](../keys/kms.ja.md#afmasterkey-のパラメータを自前のキーで暗号化する) にあります。

連携（クローンやプルリクエスト）に使う GitHub と Bitbucket の OAuth アプリは、デプロイメントの設定ではありません。CloudFormation のパラメータも SSM の項目もなく、テナント管理者が Console で登録します（[連携に使う OAuth アプリを選ぶ](../../admin/access/oauth-apps.ja.md)）。

### 2. IdP にリダイレクト URI を登録する

IdP のクライアントで、許可するリダイレクト URI に `https://<your-fqdn>/oauth2/callback` を足します。有効にするすべての IdP で、この 1 つの URI を使います。
IdP ごとのクライアント作成手順は [サインインの方法を設定する](../signin/overview.ja.md) にあります。

### 3. `30-ingress` をデプロイする

`30-ingress.yaml` のサイズは 51,200 バイトの上限のすぐ下で、上限を超えることも許容しています。将来のリリースで超えてもデプロイできなくならないよう、いつも `20-platform` が作った S3 Bucket を経由して渡します（[テンプレートのサイズの上限に気をつける](template-size.ja.md)）。

Google でサインインするデプロイメントでは次のとおりです。

```bash
CFN_BUCKET=$(aws cloudformation describe-stacks --stack-name <platform stack> --query "Stacks[0].Outputs[?OutputKey=='CfnTemplatesBucket'].OutputValue" --output text --profile <p> --region <r>)
aws cloudformation deploy --stack-name af-ecs-ingress \
  --template-file cfn/30-ingress.yaml --s3-bucket "$CFN_BUCKET" --s3-prefix cfn --capabilities CAPABILITY_NAMED_IAM \
  --parameter-overrides GoogleClientId=<id> \
    Fqdn=af.example.com HostedZoneId=<your-zone-id> \
    AllowedEmails=you@example.com SuperAdminEmails=you@example.com \
  --profile af-sandbox --region $RG
```

Microsoft Entra ID（や Okta・Keycloak など）のデプロイメントでは、`GoogleClientId` の代わりに `Oidc*` のパラメータを渡します。`GoogleClientId` が空なら、Google は選択肢に出ないだけです。

```bash
  --parameter-overrides OidcProviderId=ENTRA \
    OidcIssuer=https://login.microsoftonline.com/<tenant-guid>/v2.0 \
    OidcClientId=<application-client-id> OidcTrust=issuer \
    OidcLabelJa="Microsoft でサインイン" OidcLabelEn="Sign in with Microsoft" \
    Fqdn=af.example.com HostedZoneId=<your-zone-id> \
    AllowedDomains=example.co.jp SuperAdminEmails=you@example.co.jp
```

| パラメータ | 中身 |
|---|---|
| `Fqdn` / `HostedZoneId` | Console の名前と、それを含む Route 53 のホストゾーン。ゾーンはこのアカウントにある必要があります |
| `AllowedEmails` / `AllowedDomains` | サインインを許すメールアドレスとドメイン |
| `SuperAdminEmails` | デプロイメント管理者（super_admin）になる人 |
| `OidcIssuer` | Entra ID ではテナントの GUID で固定します。`/common/` や `/organizations/` では世界中の Microsoft アカウントがサインインの画面まで進めてしまい、個人のアカウントは自分のメールアドレスを書き換えられます。そのため Control Plane は、`OidcAllowedTids` が設定されていないかぎり起動しません |
| `ImageTag` | リリースのイメージでは `ImageTag=<v>` を足します。デフォルトの `dev` は、開発用に push した `:dev` に合わせたものです |

ACM の DNS 検証と Route 53 のエイリアスは自動で設定されます。最初にデプロイするときは、証明書の発行で数分長くかかります。

### 4. デプロイメントを確認する

1. `https://<your-fqdn>/readyz` が 200 を返すことを確かめます。`/healthz` はデータベースが落ちていても 200 を返すので、確かめるのは `/readyz` です。
2. Console を開き、`SuperAdminEmails` の人でサインインします。
3. [最初のメンバーを追加します](#最初のメンバーを追加する)。費用をメンバーごとに分けるなら、メンバーにワークスペースを 1 つ起動してもらい、[コスト配分を確認します](#メンバー別のコスト配分を有効にする)。

## 最初のメンバーを追加する

Console の URL を開き、`SuperAdminEmails` に書いたアカウントでサインインします。新規インストールのデフォルトは招待制（`AfProvision=invite`）です。起動時に作られる `default` テナントを使います。

1. Console のアカウントメニューから **テナント設定**を開きます。テナントの選択欄がある場合は **Default**（slug は `default`）を選びます。
2. **運用**の **メンバー**を開き、名簿の下にある **メンバー追加**までスクロールします。
3. **email** 欄に本人がサインインに使うメールアドレスを入力し、ロールが `member` であることを確認して **追加**を押します。

追加したメンバーに Console の URL を伝えます。デプロイメント共通のサインイン方法では、デプロイメントやプロバイダーのメールアドレス・ドメインの許可リストに載っていなくても、そのアドレスでサインインできます。 デプロイメントの許可リストは `AllowedEmails` と `AllowedDomains` です。GitHub の組織への所属や Entra のテナント制限などは引き続き適用されます。

招待のルールやトラブルシューティングは [メンバーを追加する](../../admin/members/add.ja.md) を参照してください。

## メンバー別のコスト配分を有効にする

任意です。使うなら構築した日に始めます。費用を分けられるのは、リソースにタグが付いていた日の分だけです。

**スタックをデプロイしただけでは何も起きません。** テンプレートが付けるのは `CpTaskRole` の `ce:GetCostAndUsage` の権限だけです。タグを書くのは動いている Control Plane で、コスト配分タグを有効にする CloudFormation のリソースはありません。順番は次のとおりです。

1. 構築する前に、Cost Explorer が使えることを確かめておきます（[Cost Explorer を使えるようにする](#cost-explorer-を使えるようにする任意)）。
2. スタックをデプロイし、Control Plane を起動します（このページの上の手順）。
3. **ワークスペースを 1 つ起動します。** Control Plane がリソースにタグを書きます。誰も使っていなくても、構築した日に起動してください。
4. AWS がタグのキーを見つけるのを待ちます（最大 24 時間）。
5. コスト配分タグを有効にします。単独のアカウントか管理アカウントに置いた場合は、**通常は Control Plane が自動で行います**。AWS Organizations のメンバーアカウントに置いた場合は、**管理アカウントで手作業で有効にします**（下を参照）。

| 要点 | 中身 |
|---|---|
| タグが付いていた日の分だけ | Control Plane がタグを書く前の日の費用は、誰の分かを後から分けられません。有効化は有効にした時点から数えるので、最初にタグが付いてから有効にするまで（待つ間も含む）の分は、バックフィルしたときだけ分けられます（下を参照）。 |
| キーごとにアカウントで 1 回 | 有効にするのはタグのキーだけで、値の区別はありません。テナントやメンバーが増えても、追加の作業は不要です。 |
| 支払いアカウントだけ | AWS Organizations では、管理（支払い）アカウントだけがコスト配分タグを参照し、有効にできます。メンバーアカウントのデプロイメントからはできません。そこで `ce:ListCostAllocationTags` を呼ぶと `Linked account doesn't have access to cost allocation tags` が返ります。 |
| キーの検出 | AWS がまだ実際のリソースで見ていないキーは `ValidationException: Tag keys not found` で拒否されます。 |
| `af-workspace` の除外 | このキーは有効にしないでください。値がメンバーのメールアドレスから作られるので、有効にすると請求データ（CUR、Cost Explorer、請求書の CSV）にそのアドレスが載ります。Control Plane が費用の突き合わせに使うのは、ランダムな ID の `af-membership` です。 |

Control Plane は、AWS が各キーを見つけるまで、ポーリングのたびにタグの有効化をやり直します。`af-workspace` は飛ばし、人がオフにしたタグには触りません。

手で有効にするのは、デプロイメントが AWS Organizations のメンバーアカウントにあるとき、`CpTaskRole` から `CostAllocationTagActivation` の文を外したとき、または Console が有効にできなかったと伝えてきたときです。Organizations では、次のコマンドは管理アカウントで実行します。

```bash
aws ce update-cost-allocation-tags-status --region us-east-1 \
  --cost-allocation-tags-status '[{"TagKey":"af-membership","Status":"Active"},
    {"TagKey":"af-tenant","Status":"Active"},{"TagKey":"af-role","Status":"Active"},
    {"TagKey":"af-pool","Status":"Active"},{"TagKey":"af-slot-size","Status":"Active"}]'
```

**Bedrock の提供ルートには、もう 1 組のタグが必要です。** [提供ルート](options.ja.md#提供ルートを使う)の呼び出しは、`af-membership` と `af-tenant` をセッションタグに持つルートロールのセッションに請求されます。管理アカウントの Billing and Cost Management のコンソールでは、これは上のリソースのタグとは別の、タイプが **IAM プリンシパル**のコスト配分タグです。AWS がキーを表示するのは、タグ付きの Bedrock の呼び出しがあったあとで、最大 24 時間かかります。呼び出しを 1 回行い、待ってから、コスト配分タグのページをこのタイプで絞り込んで、2 つのキーを有効にします。有効化は遡及しません（[AWS: IAM principal attribution](https://docs.aws.amazon.com/bedrock/latest/userguide/cost-mgmt-iam-principal-tracking.html)）。

AWS が何を見つけたかは `list-cost-allocation-tags` でわかります。`Inactive` で載っているキーはすぐ `Active` にでき、載っていないキーは、まだどのリソースにも書かれていません。待つのは、そのキーが初めて現れるときだけです。

最初にタグが付いてから有効にするまでの分を分けるには、管理アカウントでバックフィルします。**バックフィルは、Control Plane のキーだけでなく、アカウントのすべてのコスト配分タグの今の状態を過去に当てはめます。** あとでオフにしたキーがあれば、バックフィルした月からの過去の分も消えます。先に `list-cost-allocation-tags` で確かめてください。`YYYY-MM` は、その費用が入っているいちばん古い月に置き換えます（日付は必ずその月の 1 日です）。さかのぼれるのは 12 か月までです。AWS が受け付けるのは 24 時間に 1 回で、処理中の依頼があるあいだは受け付けません。

```bash
aws ce start-cost-allocation-tag-backfill --region us-east-1 --backfill-from "YYYY-MM-01T00:00:00Z"
aws ce list-cost-allocation-tag-backfill-history --region us-east-1
```

結果が Cost Explorer に出るのは、履歴でバックフィルが `SUCCEEDED` になったあとの、最初の日次の更新です。バックフィルした日が Console に入るのは、その更新のあとで Control Plane がその日を読み直したときだけです。Control Plane が毎回読み直すのは、デフォルトでは今日を含む直近の 7 日です（`AF_CLOUD_COST_WINDOW_DAYS`、[上限とデフォルト値](../../ref/limits.ja.md)）。それまでにこの範囲から外れた日は、Control Plane が記録したままです。バックフィルは、キーが有効になったらすぐに行ってください。

## 関連

- [ECS デプロイメントを準備する](prepare.ja.md)
- [ECS デプロイメントの構成](overview.ja.md)
- [データベースに届かないときのアラームを設定する](alarms.ja.md)：構築したら、続けて設定してください
- [パラメータで任意の機能をオンにする](options.ja.md)
- [デプロイに必要な IAM 権限](iam.ja.md)
- [ECS で困ったとき](troubleshooting.ja.md)
