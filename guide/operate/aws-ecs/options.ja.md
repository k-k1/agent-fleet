---
audience: "AWS の ECS（`ecs` / `ecs-ec2`）のデプロイメントで、デフォルトではオフの機能を使いたいデプロイメント管理者"
source_of_truth: "パラメータは `deploy/aws/ecs/cfn/30-ingress.yaml` と `10-data.yaml`、詳細は `deploy/aws/ecs/cfn/PARAMETERS.md`"
---

# パラメータで任意の機能をオンにする

[English](options.md) | 日本語

ECS デプロイメントの任意機能をスタックパラメータで有効にします。対象はプレビュー用サブドメイン、保存データの KMS 暗号化、リモート MCP、提供ルート、タイマー、外部エンジン、AWS WAF です。
これらの機能はデフォルトではオフです。デフォルト値のままでは、既存のスタックにリソースは追加されません。

## 機能別パラメータ

`30-ingress` を個別にデプロイすると、Control Plane サービスが置き換わり、指定したパラメータだけが変更されます。`update.sh` でリリースを更新しても、これらの任意機能の設定は維持されます。

| パラメータ | スタック | 機能 |
|---|---|---|
| `PreviewDomain` | `30-ingress` | ワークスペースのサービスを、起動ごとのサブドメインのルートで見せる |
| `CustodianKmsKey` / `CustodianKmsKeyArn` | `10-data` / `30-ingress` | Control Plane が保存するシークレットを KMS キーで守る |
| `WorkspaceDekRandom` | `30-ingress` | ホームごとに別のキーを持たせる（KMS のときだけ） |
| `McpEnabled` / `McpOAuth` | `30-ingress` | `/mcp` を公開し、外のクライアントを OAuth でサインインさせる |
| `Ssh` | `30-ingress` | デプロイメントで Workspace SSH を有効にする（テナントごとの有効化も必要） |
| `SshHelperMin` / `SshHelperLatest` | `30-ingress` | ヘルパーのバージョンの任意設定。これより古いヘルパーを拒否する、最新のバージョンを案内する（どちらも通常は空） |
| `McpCatalog` | `30-ingress` | MCP カタログを無効にする（`off`。デフォルトは有効）。更新のときに `update.sh --mcp-catalog off` で設定する（[MCP カタログ](../secure/mcp.ja.md#mcp-カタログ)） |
| `ProvidedRoutes` | `30-ingress` | デプロイメントが費用を持つ Bedrock を、予算の中でメンバーに使わせる（受け入れの確認用） |
| タイマー、GitHub サインイン、外部のエンジン | `30-ingress` | Control Plane の時間の設定、GitHub でのサインインの追加の設定、LAN や別のデプロイメントのエンジン |
| `WafRateLimitPer5Min` / `WafIpReputation` | `30-ingress` | ALB の前に AWS WAF を置く |

## スタックパラメータを更新する

`update.sh` が上書きするのは、`ImageTag` と、ほかのスタックから読む値（`EfsBackup`、`WorkspaceSubnets`、`EgressProxyAddr`、`EgressTokenSecretArn`、`EgressArchiveBucket`）だけです。

- ほかのパラメータは前の値のままです。
- スタックにまだないパラメータは、テンプレートのデフォルト値になります。新しいパラメータを足したリリースに上げても、何もオンになりません。

そのため、ここの機能は `30-ingress` を個別にデプロイしてオンにします。

```bash
aws cloudformation deploy --stack-name <ingress stack> --template-file cfn/30-ingress.yaml --s3-bucket "$CFN_BUCKET" --s3-prefix cfn \
  --capabilities CAPABILITY_NAMED_IAM --parameter-overrides McpEnabled=on McpOAuth=on
```

- `CFN_BUCKET` は `20-platform` の出力 `CfnTemplatesBucket` です（[ECS に構築する](install.ja.md#3-30-ingress-をデプロイする)）。
- `--parameter-overrides` には、変えたいパラメータだけを書きます。
- 値を空に戻すときは、`--parameter-overrides Key=` では空になりません。`clear-params.sh` を使います（[パラメータを空に戻す](upgrade.ja.md#パラメータを空に戻す)）。

## プレビュー用のサブドメインを使う

メンバーがワークスペースで動かすサービスを、起動ごとの URL で見せます。

```bash
--parameter-overrides PreviewDomain=pv.example.com ...
```

- 起動のたびにランダムなラベルができ、許可したポート（デフォルトは `3000, 8080`）が `https://{slug}-{port}.pv.example.com/` で届きます。
- **ルートで届く**ので、React、Next.js、Spring Boot の組み合わせのように、サブパスの `/preview/{port}` では動かないアプリも見せられます。
- 空（デフォルト）なら何も作らず、プレビューはサブパスだけです。

| リソース | 構成 |
|---|---|
| ACM の証明書 | `*.{PreviewDomain}` |
| `ListenerCertificate` | その証明書を、今の 443 のリスナーに SNI で付ける |
| Route 53 | ワイルドカードのエイリアス 1 つ |
| Control Plane の環境 | プレビュー用のドメイン |

今の証明書には触りません。SAN を足すと証明書が作り直されるので、プレビュー用に別の証明書を作ります。
ワークスペースごとに DNS に書くものはありません。1 つのワイルドカードと 1 つの証明書が、すべてのワークスペースとポートに使われるので、URL を発行するたびに API を呼んだり、DNS の反映を待ったりすることもありません。

### ドメインとゾーンを決める

| 置き場所 | 例 | `PreviewHostedZoneId` |
|---|---|---|
| Console のゾーンの中 | `pv.af.example.com` | 空のまま。DNS の作業はない |
| Console の兄弟で、Console と同じゾーン | `pv.example.com`（ゾーンが `example.com`） | 空のまま |
| Console の兄弟で、Console の名前だけが委任されたゾーン | `pv.example.com`（ゾーンが `af.example.com`） | 兄弟のための別のホストゾーンを作り、親から `NS` で委任して、そのゾーンの ID を渡す |

```bash
# 兄弟で、委任されたゾーン
--parameter-overrides PreviewDomain=pv.example.com PreviewHostedZoneId=<pv zone id> ...
# Console のゾーンの子。委任は要らない
--parameter-overrides PreviewDomain=pv.af.example.com ...
```

- 使うゾーンは、`PreviewDomain` を**含む**必要があります。含まないと ACM の DNS 検証が終わらず、スタックは失敗せずに止まったままになります。
- Console の FQDN の子（`*.af.example.com`）ではなく、**兄弟**（`af.example.com` の隣の `pv.example.com`）にしてください。プレビューのアプリはメンバー自身のコードで、子に置くと、そのアプリが `.af.example.com` の cookie を書けてしまいます。
- 兄弟でも、登録可能ドメインが同じなら、`.example.com` の cookie は書けます。完全に分けるには、別の登録ドメインを使います（[そのほかの運用上の制御](../secure/controls.ja.md#プレビュー用ドメインを別のドメインに置く)）。

どのポートを見せるか、URL を起動をまたいで同じにするか、サインインなしで見せるか（デフォルトはオフで、起動のたびにオフに戻ります）は、メンバーが決めます。

## 保存データの KMS 暗号化を設定する

Control Plane が暗号化して保存するシークレットを、`AF_MASTER_KEY` から導出した鍵ではなく KMS キーで守ります。何が変わり、何に気をつけるかは [保存時のキーを AWS KMS にする](../keys/kms.ja.md) にあります。ここではパラメータだけを書きます。

```bash
# 10-data: キーを作る（RDS と同じく Persistence に従う）
--parameter-overrides CustodianKmsKey=create ...
# 30-ingress: 10-data の出力 CustodianKmsKeyArn のキーを CP に渡す
--parameter-overrides CustodianKmsKeyArn=arn:aws:kms:<region>:<account>:key/<key-id> ...
```

1. `10-data` を `CustodianKmsKey=create` でデプロイします。キーは RDS と同じく `Persistence` に従います。
2. `10-data` の出力 `CustodianKmsKeyArn` を、`30-ingress` の `CustodianKmsKeyArn` に渡します。

### ホームごとにキーを分ける

```bash
# 30-ingress。上の CustodianKmsKeyArn と一緒に
--parameter-overrides CustodianKmsKeyArn=arn:aws:kms:<region>:<account>:key/<key-id> WorkspaceDekRandom=on ...
```

- `CustodianKmsKeyArn` なしで `WorkspaceDekRandom=on` にすると、テンプレートのルールがスタックの操作を失敗させ、ロールバックします。変更セットは作れて、失敗はスタックのイベントに出ます。
- オンにする前に確かめることと、オフに戻したときに起きることは、[ホームごとにキーを分ける](../keys/home-keys.ja.md) にあります。
- ワークスペースごとの SSM パラメータ `secret-key-next` は `/af-ws/*` の下にあり、Control Plane のロールとワークスペースの実行ロールがすでに読めます。

### Control Plane のデータベースに対して `af-cp` を実行する

`af-cp rewrap-keys`（KMS に切り替える前の値を暗号化し直す）と `af-cp home-dek-status`（ホームごとのキーをカウント、一覧表示、削除を行う）は、Control Plane と同じ環境で動かします。同じ `AF_MASTER_KEY`、`AF_KMS_KEY_ID`、データベース設定、タスクロールが必要です。

ECS では、Control Plane のタスク定義を使い、コマンドだけを差し替えた単発のタスクとして、Control Plane のサブネットとセキュリティグループで動かします。まず `--dry-run` で実行します。

```bash
aws ecs run-task --cluster <cluster> --launch-type FARGATE \
  --task-definition <the Control Plane task definition> \
  --network-configuration 'awsvpcConfiguration={subnets=[<private subnet>],securityGroups=[<Control Plane security group>]}' \
  --overrides '{"containerOverrides":[{"name":"cp","command":["rewrap-keys","--dry-run"]}]}'
```

出力は Control Plane のロググループに出ます。各コマンドが何をし、いつ実行するかは、[保存時のキーを AWS KMS にする](../keys/kms.ja.md#切り替える前に保存された値を暗号化し直す) と [ホームごとにキーを分ける](../keys/home-keys.ja.md) にあります。

## リモートの MCP を公開する

```bash
# 30-ingress: /mcp を公開し、（任意で）ホスト型の MCP クライアントが OAuth でサインインできるようにする
aws cloudformation deploy --stack-name <ingress stack> --template-file cfn/30-ingress.yaml --s3-bucket "$CFN_BUCKET" --s3-prefix cfn \
  --capabilities CAPABILITY_NAMED_IAM --parameter-overrides McpEnabled=on McpOAuth=on
```

| パラメータ | 中身 |
|---|---|
| `McpEnabled=on` | `/mcp` を公開します。 |
| `McpOAuth=on` | ホスト型 MCP クライアントの OAuth サインインを有効にします。`McpEnabled=on` が必要です。設定しないとテンプレートの検証に失敗します。 |
| `McpOAuthTrustedHosts` | 予備の信頼済みクライアントホストをカンマ区切りで指定します。空の場合は Control Plane のデフォルトを使用します。 |

3 つともデフォルトはオフ（空）です。何を公開し、どのホストを信頼するかは [MCP と外部接続のサインインを運用する](../secure/mcp.ja.md) にあります。

## Workspace SSH を有効にする

```bash
# 30-ingress: Workspace SSH の運用者側スイッチ
aws cloudformation deploy --stack-name <ingress stack> --template-file cfn/30-ingress.yaml --s3-bucket "$CFN_BUCKET" --s3-prefix cfn \
  --capabilities CAPABILITY_NAMED_IAM --parameter-overrides Ssh=on
```

`Ssh=on` は Control Plane のタスクに `AF_SSH=1` を足すだけで、ほかは変わりません。オフ（デフォルト）なら何も変わりません。サインイン、デバイス登録、リレーが使えるようになりますが、テナントが Console の自分のスイッチで有効にするまで、誰も接続できません。このスタックの公開 URL は常に `https` で、SSH が必要とする条件を満たすため、ほかの設定は不要です。Workspace 側も設定は不要です。Control Plane が Workspace ごとに設定します。パラメータの詳細は `deploy/aws/ecs/cfn/PARAMETERS.md` にあります。

任意のパラメータが 2 つあり、`1.4.0` のようなセマンティックバージョンを指定します。デフォルトは空で、空ならタスクには何も加わりません。`SshHelperLatest` は、最新のヘルパーのバージョンをメンバーに案内するだけです（ヒントであり、拒否はしません）。`SshHelperMin` は、そのバージョンより古いヘルパーを Control Plane にすべて拒否させます。空のままにしてください。上げるのは、古いヘルパーに脆弱性があるときか、古いワイヤ形式をやめるときだけで、メンバーに告知してから、`af-ssh-helper update` が使える状態で行います。Control Plane のバージョンとは連動しません。構文がセマンティックバージョンでない値は、CloudFormation が拒否します。前後の空白も拒否します（Control Plane は空白を取り除いて受け付けます）。確認するのは構文だけで、書式が正しいだけで高すぎる最低バージョンは見分けられません。また、主・副・パッチのどれかが符号なし 64 ビット整数に収まらない値はスタックを通り、そのあと Control Plane が警告を出して、その変数だけを無視します。詳しくは[Agent Fleet が受け付けるヘルパーのバージョンを伝える](../run/ssh-helper.ja.md#agent-fleet-が受け付けるヘルパーのバージョンを伝える)にあります。

## 提供ルートを使う

デプロイメントが費用を持つ Bedrock を、管理者が決めた予算の中でメンバーに使わせます。受け入れの確認のためのスイッチです。

```bash
# 30-ingress: 配備が料金を払う Bedrock（受け入れの確認用だけ）
aws cloudformation deploy --stack-name <ingress stack> --template-file cfn/30-ingress.yaml --s3-bucket "$CFN_BUCKET" --s3-prefix cfn \
  --capabilities CAPABILITY_NAMED_IAM --parameter-overrides ProvidedRoutes=on
```

`ProvidedRoutes=on` は 4 つのことをします。

| 処理 | 動作 |
|---|---|
| Control Plane のスイッチ | 提供ルートをオンにする |
| ルートのロールを作る | Bedrock のモデルを呼ぶことだけができ、メンバーのセッションタグを付けた Control Plane のタスクロールだけが引き受けられる |
| Control Plane に権限を与える | タスクロールが、そのロールを引き受けられる |
| 内部の経路を開く | エージェントからのモデル呼び出しが通る、Service Connect の `af-cp-internal:8098`。タイムアウトは 15 分の期限より長く、60 秒の ALB は経由しない |

オンにしたら、次のことをします。

1. スタックの出力 `DeploymentRouteRoleArn` を、`PUT /api/admin/provided-routes/deployment` で登録します。
2. テナントに許可を与え、予算を REST で設定します。テナントに上限を付けて許可し、メンバーに予算を設定するまで、誰も使えません。
3. 動いているワークスペースを停止して起動し直します。起動したときの環境のままなので、そのままではルートを使えません。

オフなら何も足しません。予算の設定方法と、登録のリクエスト本文は、[`cfn/PARAMETERS.md` の「Provided routes」](https://github.com/k-k1/agent-fleet/blob/main/deploy/aws/ecs/cfn/PARAMETERS.md#provided-routes) にあります。

## 更新をまたいで Claude のテレメトリ関連の変数を保つ

claude の `DISABLE_TELEMETRY` と `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC` をデフォルトで外すリリースから、これらを保ちたいデプロイメントは `ClaudeKeepTelemetryGates=1` が必要です。このパラメーターはそのリリースの `30-ingress.yaml` にしかなく、`update.sh` は**空のまま**導入するので、更新の前に設定します。

1. 新しいリリースのチェックアウトで、稼働中の `ImageTag` を読みます: `aws cloudformation describe-stacks --stack-name <ingress スタック> --query "Stacks[0].Parameters[?ParameterKey=='ImageTag'].ParameterValue" --output text`
2. 新しいテンプレートを同じタグのまま、オプトアウト付きでデプロイします。イメージタグは変わりませんが、新しいテンプレートがほかのリソースを変えることはあるので、先に変更セットを確認します（`--no-execute-changeset` を付けて内容を読み、付けずにもう一度実行します）。

```bash
aws cloudformation deploy --stack-name <ingress スタック> --template-file cfn/30-ingress.yaml --s3-bucket "$CFN_BUCKET" --s3-prefix cfn \
  --capabilities CAPABILITY_NAMED_IAM \
  --parameter-overrides ImageTag=<手順 1 のタグ> ClaudeKeepTelemetryGates=1
```

3. いつもどおり `update.sh` を実行します。`update.sh` はこのパラメーターに触れないので、値は残ります。
4. ワークスペースを停止して開始します。ワークスペースは起動時の環境を保ちます。

`describe-stacks` でパラメーターが `1` になっていることを確かめます。

**手順 2 が失敗したら、更新を保留します。** 先に `update.sh` を実行してはいけません。定時実行やキューのものを含め、ワークスペースがオプトアウトなしで起動し、そこから送られた利用状況テレメトリは、再起動しても取り消せません。エラーを読み、リリースがデフォルト値のないパラメーターを追加していたら、同じ `--parameter-overrides` にそれを加えて再実行します。値が `1` になるまでは、ワークスペースを起動させないでください（スケジュールとキューを止め、停止中のワークスペースは停止したままにします）。この通信を許容できるデプロイメントは、先に更新してから `ImageTag=<VERSION>` で同じデプロイを適用し、その間に起動したワークスペースをすべて停止して開始する方法も取れます。

## タイマー、GitHub サインイン、外部のエンジンを設定する

```bash
aws cloudformation deploy --stack-name <ingress stack> --template-file cfn/30-ingress.yaml --s3-bucket "$CFN_BUCKET" --s3-prefix cfn \
  --capabilities CAPABILITY_NAMED_IAM \
  --parameter-overrides WsIdleTimeout=4h ComfyUrl=http://10.0.0.5:8188 ComfyApiKey=on
```

運用のガイドが設定できるとしている Control Plane の変数には、それぞれパラメータがあります。空（デフォルト）なら環境に何も足しません。`update.sh` も、これらを設定したり消したりしません。

| 種類 | パラメータ |
|---|---|
| タイマー | `SessionIdleTimeout`、`InteractionIdleTimeout`、`WsIdleTimeout`、`PresenceIdleTimeout`、`BackgroundHoldMax`、`WorkspaceStartDeadline`、`UsageSampleInterval`、`AgentSilentStopAfter` |
| GitHub でのサインイン | `GithubLoginClientId`、`GithubLabelJa`、`GithubLabelEn`、`GithubMembershipTtl`、`GithubMembershipGrace` |
| Claude のテレメトリ関連の変数 | `ClaudeKeepTelemetryGates`（`1` で claude の `DISABLE_TELEMETRY` と `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC` を設定したままにする。[Claude のテレメトリ関連の変数を設定したままにする](../secure/controls.ja.md#claude-のテレメトリ関連の変数を設定したままにする)） |
| 外部のエンジン | `LlmUrl`、`ComfyUrl`、`RemoteEngineUrl`、`RemoteEngineKeys` |
| Web Push | `WebPush`、`WebPushSubject`、`WebPushEndpointHosts`、`NotificationDrainInterval`（[Web Push をオンにする](../run/web-push.ja.md#ecs-で使う)） |

タイマーの意味とデフォルト値は [アイドル停止と強制停止を使う](../run/idle-stop.ja.md) と [上限とデフォルト値](../../ref/limits.ja.md) にあります。

### 任意のシークレット用 SSM パラメータ

4 つのシークレットは、それぞれのスイッチを `on` にしたときだけ、SSM の SecureString から読みます。**先に SSM パラメータを作ってから**スイッチをオンにします。存在しないパラメータを指していると、タスクが起動しません。

| スイッチ（デフォルトは `off`） | 読む SSM パラメータ |
|---|---|
| `GithubLoginSecret` | `<SsmPrefix>/github-login-client-secret` |
| `ComfyApiKey` | `<SsmPrefix>/comfy-api-key` |
| `RemoteEngineToken` | `<SsmPrefix>/remote-engine-token` |
| `WebPush` | `<SsmPrefix>/web-push-vapid-key` |

- `SsmPrefix` のデフォルトは `/af-cp` で、実行ロールはすでにこの下を読めます。`/af-cp/` と `/af-ws/` の外に変えたときは、実行ロールの `ssm-read` ポリシーをそのプレフィックスに広げます。
- LAN のエンジンには、VPC からの経路（VPN、ピアリング、Transit Gateway）が必要です。スタックは作りません。
- `WS_ENV` はあえて公開していません。タスク定義に平文でシークレットが入るのを避けるためです。

詳細は [`cfn/PARAMETERS.md` の「Control Plane timers, GitHub sign-in extras and LAN / borrowed engines」](https://github.com/k-k1/agent-fleet/blob/main/deploy/aws/ecs/cfn/PARAMETERS.md#control-plane-timers-github-sign-in-extras-and-lan--borrowed-engines) にあります。

## AWS WAF を設定する

`30-ingress` は、ALB の前に AWS WAF の Web ACL を置けます。設定はあえて 2 つだけです。

```bash
--parameter-overrides WafRateLimitPer5Min=3000 WafIpReputation=on ...
```

| パラメータ | 中身 |
|---|---|
| `WafRateLimitPer5Min` | 1 つの IP から 5 分間に何回のリクエストでブロックするか。`0`（デフォルト）なら Web ACL を作らない。Console のポーリングも含めて数えるので、1 つの NAT の裏にいるオフィス全体が出す量よりずっと上にする |
| `WafIpReputation` | AWS が管理する IP の評価リスト。本文ではなく送信元で判定する。`WafRateLimitPer5Min` が 0 より大きいときだけ使える |

- 上限を 100 にして 150 回のリクエストを送ると、約 45 秒で `403` になりました。上限を上げると、次の評価でその IP のブロックが解除されます。
- IP の評価リストは、オンにして数分で、`/.env` などを探るスキャナーを止めました。

### 対象外のシグネチャルール

Core rule set、SQLi、XSS、LFI のルールは、あえて用意していません。

- この製品では、チャットのメッセージ、ファイルの書き込み、ターミナルの入力など、ふつうのリクエストの本文にソースコードやシェルのコマンドが入ります。`'; DROP TABLE`、`../../etc/passwd`、`<script>` は正しい通信です。
- これらのルールは、実際の作業をランダムに 403 で拒否します。誰かが WAF を疑うより先に、製品の不具合に見えてしまいます。
- WAF はデフォルトで本文の先頭 8 KB しか見ないので、シグネチャのルールは見た目ほどの効果がありません。

閉じたデプロイメントでは、上流で絞る方が安く確実です。`00-network` の `AlbIngressCidr` を自社の範囲にすれば、通信は ALB に届きません。

WAF の費用は、Web ACL が月に約 5 ドル、ルール 1 つにつき月 1 ドル、100 万リクエストにつき 0.60 ドルです。

## 関連

- [ECS に構築する](install.ja.md)
- [データベースに届かないときのアラームを設定する](alarms.ja.md)
- [アップグレードする](upgrade.ja.md)
- [`cfn/PARAMETERS.md`](https://github.com/k-k1/agent-fleet/blob/main/deploy/aws/ecs/cfn/PARAMETERS.md)
