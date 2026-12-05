---
audience: "AWS の ECS（`ecs` / `ecs-ec2`）に新しく配備を構築する配備管理者"
source_of_truth: "テンプレートは `deploy/aws/ecs/cfn/*.yaml`、スクリプトは `deploy/aws/ecs/release-ecr.sh` と `standup.sh`、パラメータの詳細は `deploy/aws/ecs/cfn/PARAMETERS.md`"
---

# ECS に構築する

[English](install.md) | 日本語

AWS の ECS に Agent Fleet を構築し、Control Plane を起動して、IdP でサインインできるところまで進めます。
スタックの構成と順番は [ECS 構成の全体像](overview.ja.md) にあります。前もって決めることと、ほかの人に頼むものは [ECS への配備を準備する](prepare.ja.md) にあります。

## 全体像

| あなたがやること | 起きること |
|---|---|
| アカウントごとに 1 回、サービスにリンクされたロールを作る。費用を分けるなら、そのアカウントで Cost Explorer が使えることも確かめる | ECS のクラスターを作れるようになる。Control Plane が費用を読めるようになる |
| `00-network`・`10-data`・`20-platform` をデプロイする | ネットワーク、EFS と RDS、ECR・クラスター・IAM ロールができる |
| イメージを ECR に push する | ECS がイメージを取れるようになる |
| 使うなら、`40-ec2-pool`・`50-tts`・`60-engines` をデプロイする | スロットプール・読み上げ・自前の推論エンジンができる |
| Control Plane のシークレットを SSM に入れ、IdP にリダイレクト URI を登録する | Control Plane がシークレットを読み、IdP がサインインを戻せるようになる |
| `30-ingress` をデプロイする | 証明書・ALB・DNS・Control Plane のサービスができ、Console にサインインできる |
| 費用を分けるなら、構築した日にワークスペースを 1 つ起動する | Control Plane がタグを書き、AWS がキーを見つけたあと（最大 24 時間）、Control Plane がコスト配分タグを有効にする |

コマンドは、リポジトリの `deploy/aws/ecs/` で実行します。`standup.sh` も同じ順番で構築します。既定では、`capture-env.sh` で取っておいた既存の配備のパラメータ（`params/30-ingress` など）から**再構築します**。そのパラメータがない新しい環境では、すぐに終了します。初めて構築するときは、次の 3 つの方法があります。値を尋ねる [AWS CloudShell のコマンド 1 つ](#aws-cloudshell-から構築する)で構築するか、[`deploy/aws/ecs/example/` を写して埋めたもの](#パラメータファイルから構築する)を `standup.sh` に渡すか、このページの手順でスタックを 1 つずつ実行するかです。

## AWS CloudShell から構築する

構築するアカウントとリージョンで CloudShell を開き、次を実行します。

```bash
curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-ecs.sh | bash
```

最初の質問は何を構築するかで、`ecs`（このページ。既定）か、Docker Compose を動かす EC2 1 台の `ec2-single`（[EC2 1 台に構築する](../aws-ec2-single.ja.md#aws-cloudshell-から構築する)）です。最新のリリースをダウンロードし（`AF_VERSION=<v>` で固定できます）、リリースの `SHA256SUMS` と照合して、`crane` を取ってきます。続いて、スタック名の接頭辞、Console の DNS 名、その Route 53 のゾーン（合う公開ゾーンを候補に出します）、管理者、サインインを許す人、IdP のクライアント、`Persistence`、EC2 スロットプールを使うかを尋ねます。答えから `~/agent-fleet-ecs/` の下に[パラメータのディレクトリ](#パラメータファイルから構築する)を書き、`standup.sh` に渡します。`standup.sh` が計画を表示し、あなたが確かめると構築が始まります。30 分ほどかかります。

| すること | 詳しく |
|---|---|
| シークレットを SSM に入れる | `cookie-secret` と `master-key` を生成し、IdP のクライアントシークレットを保存します。どれも SSM にないときだけで、鍵は上書きしません。生成したマスターキーは 1 度だけ端末に表示するので、パスワード保管庫に控えます。無人で実行したときは、代わりに読み出すコマンドを表示します。SSM にある IdP のクライアントシークレットはそのまま使います。異なる値を渡すと止まり、`AF_INSTALL_REPLACE_SECRET=1` を付けると置き換えます（対話で実行したときは尋ねます） |
| コンソールのセッションの認証情報を使う | リージョンだけを持つ `agent-fleet-cloudshell` というプロファイルを、`~/agent-fleet-ecs/aws/` の専用の設定ファイルに書きます。`~/.aws` にあるご自身のプロファイルは読みません。CloudShell の外では `AF_PROFILE=<profile>` を指定します |
| 続きから進める | CloudShell は使っていないセッションを終了しますが、スタックのデプロイは続きます。同じコマンドをもう一度実行すると、進行中のスタックを待ってから、書いたディレクトリの続きから進めます |
| 更新する | ingress のスタックがもうあるとき、新しい `AF_VERSION` で実行すると、確かめたあとでイメージを ECR にコピーして `update.sh` を実行します。途中で止まった更新は、同じコマンドをもう一度実行すると最後まで進みます。それ以外は、同じバージョンなら Console のアドレスをもう一度表示するだけです |
| 配備を記録する | 構築のあとで、[手順 4](#パラメータファイルから構築する) と同じく `capture-env.sh` を実行します |

- IdP にリダイレクト URI `https://<fqdn>/oauth2/callback` を登録します（[手順 2](#2-idp-にリダイレクト-uri-を登録する)）。最後にスクリプトが表示します。
- 1 つのリージョンに置ける配備は 1 つです。ECR のリポジトリの名前が決まっているためです。同じアカウントの 2 つ目の配備は、別のリージョンに、別のスタック名の接頭辞（既定は `af-ecs`。スタックは `<prefix>-network` から `<prefix>-ingress` になります）で作ります。IAM ロールの名前にはスタック名が入り、リージョンは入らないためです。リポジトリや同じ名前のロールがほかの配備のものなら、`standup.sh` は何も構築する前に止まります。
- 質問なしで構築するときは、答えをすべて `AF_INSTALL_*` の変数か、`AF_INSTALL_ANSWERS` で指定したファイルで渡し、`AF_INSTALL_YES=1` を付けます。変数の一覧は[スクリプトの冒頭](https://github.com/k-k1/agent-fleet/blob/main/deploy/release/dist-repo/install-ecs.sh)にあります。
- 質問にないパラメータを設定するときは、`deploy/aws/ecs/example/` の写しを埋めて、`AF_INSTALL_PARAMS_DIR=<dir>` で渡します。

## パラメータファイルから構築する

`deploy/aws/ecs/example/` に、初めて構築するときのパラメータがスタックごとに 1 ファイルずつあります。形式は `capture-env.sh` が書くものと同じです。これを写して埋め、`standup.sh` に渡すと、このページの順番でスタックを構築し、途中でイメージを ECR にコピーします。リポジトリにある値は架空のものです。あなたしか知らない値は `<fill-in: …>` と書いてあり、1 つでも残っていると `standup.sh` は構築を拒みます。

| ファイル | 中身 |
|---|---|
| `env` | ネットワーク・データ・プラットフォームのスタック名。すべて既定値です。ingress のスタックは `--stack` で名前を付けます |
| `params/00-network`・`10-data`・`20-platform` | よく変えるパラメータだけです。残りはテンプレートの既定値になります |
| `params/30-ingress` | Console の名前とゾーン、サインインを許す人、IdP。`<fill-in: …>` はここにあります |
| `optional/40-ec2-pool`・`50-tts`・`60-engines` | 使う層のファイルを `params/` に写します。ファイルがあることが依頼になります。プールを使うときは、`params/30-ingress` に `WsRuntime=ecs-ec2` も書きます |

1. [サービスにリンクされたロール](#はじめる前にアカウントごとに-1-回)を作り、[シークレットを SSM に入れ](#1-control-plane-のシークレットを-ssm-に入れる)ます（事前確認がそれらの有無を調べます）。`crane` も入れておきます。IdP にはリダイレクト URI を登録します（[手順 2](#2-idp-にリダイレクト-uri-を登録する)）。
2. リポジトリのルートで、ディレクトリをリポジトリの外へ写して埋めます。あなたのゾーンやアドレスが入るので、写しはリポジトリの外に置きます。

   ```bash
   cp -r deploy/aws/ecs/example ~/af-first-build
   $EDITOR ~/af-first-build/params/30-ingress
   ```

3. 計画を読んでから構築します（これもリポジトリのルートで実行します）。

   ```bash
   deploy/aws/ecs/standup.sh --profile <p> --region <r> --params-dir ~/af-first-build --image-tag <v>
   deploy/aws/ecs/standup.sh --profile <p> --region <r> --params-dir ~/af-first-build --image-tag <v> --yes
   ```

4. [動いたことを確かめ](#4-動いたことを確かめる)たら、撤去と再構築で使えるように、構築した内容を記録します。`deploy/aws/ecs/capture-env.sh --profile <p> --region <r>`（ingress のスタックに名前を付けたなら、同じ `--stack <name>` を付けます）

- `--image-tag` は必須です。初めての構築には記録したタグがありません。イメージを公開しているリリースのバージョンと同じ値です。
- このツールはディレクトリを読むだけで、何も書き込みません。あとで `--params-dir` なしに実行した `standup.sh` は、`capture-env.sh` が保存したものを読みます。
- ネットワーク・データ・プラットフォームのスタック名を変えるときは、`env` だけを変えます。`standup.sh` が、それらを取り込むスタックへ名前を渡します。ingress のスタックは `--stack` で名前を付けます。同じアカウントの 2 つ目の配備は、別のリージョンに置き（ECR のリポジトリの名前が決まっているため）、別のスタック名を付けます（IAM ロールの名前にはスタック名が入り、リージョンは入らないため）。ほかの配備がどちらかを持っていれば、`standup.sh` は止まります。
- `Persistence` は `params/10-data` のパラメータです。最初の構築の前にそこで決めます。
- 書かなかったパラメータは、テンプレートの既定値になります。パラメータはすべて [`cfn/PARAMETERS.md`](https://github.com/k-k1/agent-fleet/blob/main/deploy/aws/ecs/cfn/PARAMETERS.md) と各機能のページにあります。

## はじめる前に（アカウントごとに 1 回）

### サービスにリンクされたロールを作る

新しいアカウントには `AWSServiceRoleForECS` がなく、Service Connect の既定の名前空間を持つクラスターを作ると「ECS Service Linked Role is not ready」で失敗します。

自前の推論エンジン（`60-engines`）を動かすなら、`CreateFleet` の前に AWS が求める `AWSServiceRoleForEC2Fleet` も作っておきます。なくても呼び出しが通ったアカウントはありましたが、作っておく方が安全です。

`standup.sh` はこの 2 つを作ります。手で作るときは次のとおりです。何度実行しても結果は同じで、再実行したときの「has been taken」のエラーは無視して構いません。

```bash
aws iam create-service-linked-role --aws-service-name ecs.amazonaws.com || true
aws iam create-service-linked-role --aws-service-name ec2fleet.amazonaws.com || true
# `spot` の offer を宣言する配備では、次も:
aws iam create-service-linked-role --aws-service-name spot.amazonaws.com || true
```

`spot` のオファーを宣言する配備では、3 行目も実行します。

### Cost Explorer を使えるようにする（任意）

費用をメンバーごとに分けるなら、Control Plane は `CpTaskRole` として Cost Explorer の API（`ce:GetCostAndUsage`）で費用を読みます。その権限はテンプレートが付けます。呼び出しが通るかどうかは、ほかに次の設定でも決まります。どれもテンプレートでは設定できません。

| 設定 | 設定する人 | 補足 |
|---|---|---|
| Cost Explorer が有効になっている | 管理（支払い）アカウントで 1 回、Billing and Cost Management のコンソールで Cost Explorer を開き、**Launch Cost Explorer** を選ぶ。AWS はこの手順を管理アカウントのルートユーザーの操作として説明しています | API では有効にできません。管理アカウントで有効にすると、メンバーアカウントでも有効になります |
| メンバーアカウントが Cost Explorer を使える | 管理アカウントの Cost Management の設定（「Linked account access」） | 配備がメンバーアカウントにあるときだけ。すべてのメンバーアカウントに効くか、どれにも効かないかのどちらかで、AWS Billing Conductor の請求グループに入っているメンバーアカウントには効きません。メンバーアカウントから見えるのは、そのアカウントの費用だけです |
| サービスコントロールポリシーや権限の境界が `ce:` のアクションを締め出していない | 組織の管理者、またはロールに境界を付けた人 | 拒否や、`ce:` を含まない許可リストは、`CpTaskRole` のポリシーより優先されます。サービスコントロールポリシーが効くのはメンバーアカウントだけです |

Billing のコンソールの「IAM ユーザーとロールによる請求情報へのアクセス」は、このどれでもありません。IAM ユーザーやロール（SSO のロールも含む）が Billing and Cost Management のコンソールのページを開けるかどうかを決める設定で、Cost Explorer の API には効きません。オンにするのは、人がそのページを見る必要があるときだけです。

コスト配分タグの有効化は、構築したあとに行います（[費用をメンバーごとに分ける](#費用をメンバーごとに分ける任意)）。

## 土台のスタックをデプロイする

### スタックに必要な capabilities

| スタック | `--capabilities` | 理由 |
|---|---|---|
| `00-network` | `CAPABILITY_IAM` | egress ゲートウェイのインスタンスロールを宣言している |
| `10-data` | `CAPABILITY_AUTO_EXPAND CAPABILITY_IAM` | `Transform: AWS::LanguageExtensions` を宣言している。`Persistence=retain` では、AWS Backup が EFS のバックアップに使う、名前のない IAM ロールも作る |
| `20-platform` | `CAPABILITY_NAMED_IAM` | 名前付きの IAM ロールを作る |
| `40-ec2-pool`・`60-engines`・`30-ingress` | `CAPABILITY_NAMED_IAM` | Control Plane のタスクロールに、名前付きの管理ポリシーを付ける |

足りないと、変更セットは `InsufficientCapabilitiesException … Requires capabilities : [CAPABILITY_IAM]` などで拒否されます。

### 順番にデプロイする

1. `00-network` をデプロイします。

   ```bash
   aws cloudformation deploy --stack-name af-ecs-network --template-file cfn/00-network.yaml \
     --capabilities CAPABILITY_IAM \
     --profile af-sandbox --region ap-northeast-1
   ```

2. `10-data` をデプロイします。データを残す配備では `Persistence=retain` にします。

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

`Persistence` の既定は `delete` で、スタックを消すと EFS と RDS も消えます。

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

### 手で push する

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

イメージを push したあと、`30-ingress` の前に、使うものだけを `40-ec2-pool`（`ecs-ec2`）・`50-tts`（読み上げ）・`60-engines`（自前の推論）の順にデプロイします。

- `50-tts` と `60-engines` のサービスは、エンジンのイメージ（`af-voicevox`、`af-engine-tools`・`af-llamacpp`・`af-comfyui`）が ECR にないと起動できず、スタックが `CREATE_IN_PROGRESS` のまま進みません。スタックより**先に** ECR に入れます。
- 初めての `60-engines` では、`af-engine-tools` を `60-engines` の `EngineToolsImageTag` のタグで GHCR からコピーします。

  ```bash
  crane copy ghcr.io/k-k1/agent-fleet/engine-tools:<EngineToolsImageTag> <acct>.dkr.ecr.<region>.amazonaws.com/af-engine-tools:<EngineToolsImageTag>
  ```

- `standup.sh` はこの順番でイメージをコピーしてからデプロイしますが、取っておいたパラメータがあるときの再構築専用です。初めて構築するときは手でコピーします。読み上げの `af-voicevox` は [日本語の読み上げを足す](tts.ja.md#有効にする) の「有効にする」、推論エンジンの `af-llamacpp`・`af-comfyui` は [推論エンジンを足す](engines.ja.md#有効にする) の「有効にする」の手順 3 にあります。
- 各スタックのパラメータとイメージは、[EC2 スロットプールを使い始める](slot-pool.ja.md)・[日本語の読み上げを足す](tts.ja.md)・[推論エンジンを足す](engines.ja.md) にあります。

## Control Plane を起動する（`30-ingress`）

サインインは Control Plane 自身が行います（`AuthMode=oauth`）。Google、OIDC の IdP 1 つ（Entra ID・Okta・Keycloak・Auth0・Cognito・GitLab）、GitHub を、単独でも並べても使えます。ALB は TLS を終端するだけです。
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

- GitHub でのサインインには、`30-ingress` の `GithubAllowedOrgs`（ボタンを出す）と `GithubClientId` も使い、`GithubAllowedDomains` も入れることを勧めます（[`cfn/PARAMETERS.md` の `GithubAllowedOrgs`](https://github.com/k-k1/agent-fleet/blob/main/deploy/aws/ecs/cfn/PARAMETERS.md#githuballowedorgs)）。上のシークレットは既定の `GithubLoginSecret=off` のときのものです。サインイン専用のアプリを分けるなら、代わりに `github-login-client-secret` を使います（[GitHub sign-in extras](https://github.com/k-k1/agent-fleet/blob/main/deploy/aws/ecs/cfn/PARAMETERS.md#github-sign-in-extras)）。
- IdP のシークレットは、使う IdP の分だけ入れます。値は自分のターミナルで入力し、共有の画面には出さないでください。
- `master-key` を `aws/ssm` ではなく自前の KMS キーで暗号化するときは、その `put-parameter` に `--key-id <キーの ARN>` を足します。そのうえで、**先に** `20-platform` の `MasterKeyKmsKeyArn` を同じ ARN にしておきます。Control Plane のタスクが起動する前に、実行ロールに `kms:Decrypt` の権限が要るからです。詳しくは [保存時のキーを AWS KMS にする](../keys/kms.ja.md#afmasterkey-のパラメータを自前のキーで暗号化する) にあります。

連携（クローンやプルリクエスト）に使う GitHub と Bitbucket の OAuth アプリは、配備の設定ではありません。CloudFormation のパラメータも SSM の項目もなく、テナント管理者が Console で登録します（[連携に使う OAuth アプリを選ぶ](../../admin/access/oauth-apps.ja.md)）。

### 2. IdP にリダイレクト URI を登録する

IdP のクライアントで、許可するリダイレクト URI に `https://<your-fqdn>/oauth2/callback` を足します。有効にするすべての IdP で、この 1 つの URI を使います。
IdP ごとのクライアントの作りかたは [サインインの方法を設定する](../signin/overview.ja.md) にあります。

### 3. `30-ingress` をデプロイする

`30-ingress.yaml` のサイズは 51,200 バイトの上限のすぐ下で、上限を超えることも許容しています。将来のリリースで超えてもデプロイできなくならないよう、いつも `20-platform` が作った S3 Bucket を経由して渡します（[テンプレートのサイズの上限に気をつける](template-size.ja.md)）。

Google でサインインする配備では次のとおりです。

```bash
CFN_BUCKET=$(aws cloudformation describe-stacks --stack-name <platform stack> --query "Stacks[0].Outputs[?OutputKey=='CfnTemplatesBucket'].OutputValue" --output text --profile <p> --region <r>)
aws cloudformation deploy --stack-name af-ecs-ingress \
  --template-file cfn/30-ingress.yaml --s3-bucket "$CFN_BUCKET" --s3-prefix cfn --capabilities CAPABILITY_NAMED_IAM \
  --parameter-overrides GoogleClientId=<id> \
    Fqdn=af.example.com HostedZoneId=<your-zone-id> \
    AllowedEmails=you@example.com SuperAdminEmails=you@example.com \
  --profile af-sandbox --region $RG
```

Microsoft Entra ID（や Okta・Keycloak など）の配備では、`GoogleClientId` の代わりに `Oidc*` のパラメータを渡します。`GoogleClientId` が空なら、Google は選択肢に出ないだけです。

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
| `SuperAdminEmails` | 配備管理者（super_admin）になる人 |
| `OidcIssuer` | Entra ID ではテナントの GUID で固定します。`/common/` や `/organizations/` では世界中の Microsoft アカウントがサインインの画面まで進めてしまい、個人のアカウントは自分のメールアドレスを書き換えられます。そのため Control Plane は、`OidcAllowedTids` が設定されていないかぎり起動しません |
| `ImageTag` | リリースのイメージでは `ImageTag=<v>` を足します。既定の `dev` は、開発用に push した `:dev` に合わせたものです |

ACM の DNS 検証と Route 53 のエイリアスは自動で設定されます。最初にデプロイするときは、証明書の発行で数分長くかかります。

### 4. 動いたことを確かめる

1. `https://<your-fqdn>/readyz` が 200 を返すことを確かめます。`/healthz` はデータベースが落ちていても 200 を返すので、確かめるのは `/readyz` です。
2. Console を開き、`SuperAdminEmails` の人でサインインします。
3. 費用をメンバーごとに分けるなら、ここでワークスペースを 1 つ起動します（[費用をメンバーごとに分ける](#費用をメンバーごとに分ける任意)）。

## 費用をメンバーごとに分ける（任意）

任意です。使うなら構築した日に始めます。費用を分けられるのは、リソースにタグが付いていた日の分だけです。

**スタックをデプロイしただけでは何も起きません。** テンプレートが付けるのは `CpTaskRole` の `ce:GetCostAndUsage` の権限だけです。タグを書くのは動いている Control Plane で、コスト配分タグを有効にする CloudFormation のリソースはありません。順番は次のとおりです。

1. 構築する前に、Cost Explorer が使えることを確かめておきます（[Cost Explorer を使えるようにする](#cost-explorer-を使えるようにする任意)）。
2. スタックをデプロイし、Control Plane を起動します（このページの上の手順）。
3. **ワークスペースを 1 つ起動します。** Control Plane がリソースにタグを書きます。誰も使っていなくても、構築した日に起動してください。
4. AWS がタグのキーを見つけるのを待ちます（最大 24 時間）。
5. コスト配分タグを有効にします。**ふだんは Control Plane が自動で行います**（下を参照）。

| 要点 | 中身 |
|---|---|
| タグが付いていた日の分だけ | Control Plane がタグを書く前の日の費用は、誰の分かを後から分けられません。有効化は有効にした時点から数えるので、最初にタグが付いてから有効にするまで（待つ間も含む）の分は、バックフィルしたときだけ分けられます（下を参照） |
| キーごとにアカウントで 1 回 | 有効にするのはタグのキーだけで、値の区別はありません。テナントやメンバーが増えても、追加の作業はいりません |
| 支払いアカウントだけ | AWS Organizations では、管理（支払い）アカウントだけが有効にできます |
| 見たことのないキーは有効にできない | AWS がまだ実際のリソースで見ていないキーは `ValidationException: Tag keys not found` で拒否されます |
| `af-workspace` は有効にしない | 値がメンバーのメールアドレスから作られるので、有効にすると請求データ（CUR・Cost Explorer・請求書の CSV）にそのアドレスが載ります。Control Plane が費用の突き合わせに使うのは、ランダムな ID の `af-membership` です |

Control Plane は、AWS が各キーを見つけるまで、ポーリングのたびにタグの有効化をやり直します。`af-workspace` は飛ばし、人がオフにしたタグには触りません。

手で有効にするのは、`CpTaskRole` から `CostAllocationTagActivation` の文を外したときか、Console が有効にできなかったと伝えてきたときだけです。

```bash
aws ce update-cost-allocation-tags-status --region us-east-1 \
  --cost-allocation-tags-status '[{"TagKey":"af-membership","Status":"Active"},
    {"TagKey":"af-tenant","Status":"Active"},{"TagKey":"af-role","Status":"Active"},
    {"TagKey":"af-pool","Status":"Active"},{"TagKey":"af-slot-size","Status":"Active"}]'
```

AWS が何を見つけたかは `list-cost-allocation-tags` でわかります。`Inactive` で載っているキーはすぐ `Active` にでき、載っていないキーは、まだどのリソースにも書かれていません。待つのは、そのキーが初めて現れるときだけです。

最初にタグが付いてから有効にするまでの分を分けるには、管理アカウントでバックフィルします。**バックフィルは、Control Plane のキーだけでなく、アカウントのすべてのコスト配分タグの今の状態を過去に当てはめます。** あとでオフにしたキーがあれば、バックフィルした月からの過去の分も消えます。先に `list-cost-allocation-tags` で確かめてください。`YYYY-MM` は、その費用が入っているいちばん古い月に置き換えます（日付は必ずその月の 1 日です）。さかのぼれるのは 12 か月までです。AWS が受け付けるのは 24 時間に 1 回で、処理中の依頼があるあいだは受け付けません。

```bash
aws ce start-cost-allocation-tag-backfill --region us-east-1 --backfill-from "YYYY-MM-01T00:00:00Z"
aws ce list-cost-allocation-tag-backfill-history --region us-east-1
```

結果が Cost Explorer に出るのは、履歴でバックフィルが `SUCCEEDED` になったあとの、最初の日次の更新です。バックフィルした日が Console に入るのは、その更新のあとで Control Plane がその日を読み直したときだけです。Control Plane が毎回読み直すのは、既定では今日を含む直近の 7 日です（`AF_CLOUD_COST_WINDOW_DAYS`、[上限と既定値](../../ref/limits.ja.md)）。それまでにこの範囲から外れた日は、Control Plane が記録したままです。バックフィルは、キーが有効になったらすぐに行ってください。

## 関連

- [ECS への配備を準備する](prepare.ja.md)
- [ECS 構成の全体像](overview.ja.md)
- [データベースに届かないときのアラームを設定する](alarms.ja.md)：構築したら、続けて設定してください
- [パラメータで任意の機能をオンにする](options.ja.md)
- [デプロイに必要な IAM 権限](iam.ja.md)
- [ECS で困ったとき](troubleshooting.ja.md)
