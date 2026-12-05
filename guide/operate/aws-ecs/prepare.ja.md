---
audience: "AWS の ECS（`ecs` / `ecs-ec2`）に新しくデプロイメントを立てるデプロイメント管理者と、その人から準備を頼まれる人（AWS、DNS・IdP の担当者）"
search_keywords: "事前準備, チェックリスト, チェックシート, 必要なもの, 前提条件, 記入例, パラメータシート"
source_of_truth: "`deploy/aws/ecs/cfn/*.yaml` のパラメータとデフォルト値、`deploy/aws/ecs/cfn/PARAMETERS.md`（食い違ったら、このページの誤り）"
---

# ECS デプロイメントを準備する

[English](prepare.md) | 日本語

ECS デプロイメントの構築前に必要な依頼事項と設定を確認します。
準備が完了したら、[ECS に構築する](install.ja.md)の手順に進みます。最も短い手順は [AWS CloudShell のコマンド 1 つ](install.ja.md#aws-cloudshell-から構築する)で、入力した値を使ってスタックをデプロイします。

## 準備の流れ

1. Fargate（`ecs`）または EC2 スロットプール（`ecs-ec2`）を選び、必要なスタックと設定を特定します。
2. ドメインを決め、構築前に IdP クライアント、DNS ゾーン、必要に応じて Cost Explorer へのアクセスを依頼します。
3. 変更時にデプロイメントの再構築が必要な設定を先に確定します。
4. チェックリストに沿って、各スタックのパラメータをそろえます。
5. 費用の配分とアラーム通知が運用開始時から機能するように、構築当日に設定を完了します。

各項目の番号（D-01 など）は [デプロイに関する決定事項](../../ref/deploy-decisions.ja.md) の番号です。選び方の理由はそちらからたどれます。

## 前提条件

以下の準備には、担当者への依頼と作業時間が必要です。**ドメイン（D-01）を決めてから**頼みます。リダイレクト URI がドメインで決まるためです。

| 必要なもの | 担当者 | 依頼内容 | 使用箇所 |
|---|---|---|---|
| デプロイメント専用の AWS アカウント | AWS の管理者 | 1 つのデプロイメントに 1 つのアカウント（[脅威モデルと残るリスクを知る](../secure/threat-model.ja.md)） | すべてのスタック |
| デプロイする人（または CI）の IAM 権限 | AWS の管理者 | [デプロイに必要な IAM 権限](iam.ja.md) | すべてのスタック |
| Route 53 の公開ホストゾーン | DNS の担当者 | Console の名前（D-01）を含むゾーンを**このアカウントに**作り、親ドメインから委任する | `30-ingress` の `HostedZoneId` |
| サインインの IdP のクライアント | IdP の管理者 | リダイレクト URI `https://<Console の名前>/oauth2/callback`。IdP ごとに伝えることは [サインインの方法を設定する](../signin/overview.ja.md) | `30-ingress` のサインインのパラメータ、SSM のクライアントシークレット |
| Cost Explorer へのアクセス（費用をメンバーごとに分けるとき） | 管理（支払い）アカウントの管理者 | [Cost Explorer を使えるようにする](install.ja.md#cost-explorer-を使えるようにする任意) | Control Plane が費用を読む |
| 外向き IP アドレスの許可（相手に許可リストがあるとき） | 社内のファイアウォールや SaaS の管理者 | 経路（D-13）によって 1 つか 2 つのアドレス。前もって割り当てておけば、構築の前に登録を頼める（[外向きの IP アドレスを固定する](egress-ip.ja.md)） | 構築の前、または構築した日 |
| アラームの送り先 | 運用チーム | 受け取るメールアドレス | `30-ingress` の `CpAlarmEmail` |

## 変更時に再構築が必要な設定

| 何を | 変えるとどうなるか |
|---|---|
| AWS アカウントとリージョン | 別のデプロイメントになる。データを移すことになる |
| スタック名 | ほかのスタックが名前で参照している（`NetworkStackName` など）。`30-ingress` は 29 文字まで（ALB の名前 `af-<スタック名>` の上限による）。`Persistence=retain` では、データのスタック名は 37 文字まで（EFS のバックアップボールトの名前の上限による）。`10-data` で `EgressArchive=create` にするなら、さらにバケット名 `af-<スタック名>-egress-archive-<アカウント ID>-<リージョン>` が 63 文字に収まる長さまで（`ap-northeast-1` なら 17 文字）。バケット名に使うため、大文字も使えない |
| VPC の範囲 | デフォルトは `VpcCidr` の `10.20.0.0/16`。サブネットは 6 つで、公開・非公開の 4 つは `00-network.yaml` の `Mappings` の `Subnets` に、ワークスペース用の 2 つは `WorkspaceSubnet0Cidr`・`WorkspaceSubnet1Cidr` にあり、どれも `10.20.x` で固定されている。社内の範囲や、VPN・ピアリングでつなぐ先と重なるなら、最初の構築の前に `VpcCidr`・テンプレートの 4 つ・パラメータの 2 つをそろえて変える（6 つが重ならずに VPC の中に収まること）。構築したあと、VPC と公開・非公開のサブネットは、ほかのスタックが読み込んでいるため、ふつうのスタックの更新では変えられない。ワークスペース用の 2 つは変えられ、新しいサブネットは `update.sh` が `30-ingress` に渡す |
| `10-data` の `DbName`・`DbUsername` | `30-ingress` がデフォルトの `agentfleet`・`afadmin` で接続する。変えない |
| `AF_MASTER_KEY`（D-09） | 失うと、このキーで暗号化して保存した認証情報が読めなくなる。復元するときも同じキーが必要 |
| 費用の按分を始める日 | タグが付いていなかった期間の費用は、メンバーに割り当てられない。按分するなら、構築した日に始める（[費用をメンバーごとに分ける](install.ja.md#メンバー別のコスト配分を有効にする)） |

## 設定チェックリスト

### デプロイ形態と容量

- [ ] **Fargate か EC2 スロットプールか**（`30-ingress` の `WsRuntime`。[デプロイ先を選ぶ](../choose.ja.md#fargate-の起動は-nat-で課金される)）。値は 1 つで戻せるが、ホームの置き場所が違い（Fargate は EFS、`ecs-ec2` は EBS）、中身はどちらの向きにも移らない（[プールを構築する](slot-pool.ja.md#プールを構築する)）
- [ ] Fargate なら、ワークスペースのデフォルトのサイズ（`WsTaskCpu`・`WsTaskMemory`・`WsDiskGiB`。[ワークスペースのサイズを決める](workspace-size.ja.md)）
- [ ] `ecs-ec2` なら、`40-ec2-pool` の出力 `SlotLaunchTemplateId` を `30-ingress` の `Ec2SlotLaunchTemplate` に渡す（空だと Control Plane が起動しない）。スロットの種類と上限の数（`Ec2SlotTypes`・`Ec2MaxSlots`）、ホームの大きさ（`Ec2HomeGiB`）も決める（[EC2 スロットプールを使い始める](slot-pool.ja.md)）
- [ ] `ecs-ec2` なら、ホームの EBS が AZ を出られないことを知っておく（[複数の AZ で使う前に](slot-pool.ja.md#複数の-az-で使う前に)）
- [ ] 読み上げ（`50-tts`）や自前の推論エンジン（`60-engines`）を使うか（[日本語の読み上げを足す](tts.ja.md)、[推論エンジンを追加する](engines.ja.md)）

### ドメインと受信アクセス

- [ ] D-01 Console の名前（`Fqdn`）と、それを含むゾーン（`HostedZoneId`）
- [ ] D-12 プレビュー用サブドメインを使うか（`PreviewDomain`、ゾーンが違えば `PreviewHostedZoneId`。[ドメインとゾーンを決める](options.ja.md#ドメインとゾーンを決める)）
- [ ] ALB に届いてよい範囲（`00-network` の `AlbIngressCidr`。デフォルトはどこからでも）と、WAF を置くか（[AWS WAF を設定する](options.ja.md#aws-waf-を設定する)）

### サインイン

- [ ] D-04 IdP を設定
  - Google は `GoogleClientId` を設定します。
  - OIDC は `OidcProviderId`、`OidcIssuer`、`OidcClientId`、`OidcTrust` を設定します。
  - GitHub は `GithubAllowedOrgs`、`GithubClientId`、`GithubAllowedDomains` を設定します。シークレットは SSM の `<SsmPrefix>/github-client-secret` に保存します。詳細は [`cfn/PARAMETERS.md` の `GithubAllowedOrgs`](https://github.com/k-k1/agent-fleet/blob/main/deploy/aws/ecs/cfn/PARAMETERS.md#githuballowedorgs)を参照してください。

  ECS では Google、OIDC の IdP 1 つ、GitHub を併用できます。サインインは Control Plane が処理します（`AuthMode=oauth`）。
- [ ] D-05 サインインを許すアドレスとドメイン（`AllowedEmails`・`AllowedDomains`）
- [ ] D-06 最初のデプロイメント管理者（`SuperAdminEmails`）
- [ ] D-07 名簿にない人を入れるか（`AfProvision`。デフォルトは `invite`）
- [ ] D-08 テナントを分けるか（構築したあと、Console の **管理**で）

### データとキー

- [ ] D-10 `10-data` の `Persistence` で[データ保持](cost.ja.md#データ保持)を設定（本番は `retain`）

  `retain` では、スタック削除時に EFS を保持し、RDS の最終スナップショットを作成します。日次バックアップの対象は EFS と RDS です。`ecs-ec2` の EBS 上のホームは対象外です。ホームの予備コピーについては、[ホームの休止と予備のコピーを設定する](slot-homes.ja.md)を参照してください。
- [ ] D-11 EFS のバックアップを残す日数（`EfsBackupRetentionDays`。デフォルト 7。[EFS をバックアップ・復元する](backup.ja.md)）
- [ ] D-09 `AF_MASTER_KEY` と Cookie のシークレットを生成し、SSM（`SsmPrefix` のデフォルトでは `/af-cp/master-key`・`/af-cp/cookie-secret`）と保管庫に入れる
- [ ] 保存時のキーを KMS にするか（[保存時のキーを AWS KMS にする](../keys/kms.ja.md)）。`AF_MASTER_KEY` のパラメータを自前のキーで暗号化するなら、`20-platform` の `MasterKeyKmsKeyArn` を**先に**設定する

### 外向きの通信

- [ ] D-13 ワークスペースの外向きの経路（`00-network` の `EgressRoute`。[AWS の外向きの経路を選ぶ](../choose.ja.md#aws-の外向きの経路を選ぶ)）。ゲートウェイ（`gateway`）では、相手に登録してもらうアドレスが 2 つになる（[アドレスを 2 つ登録する](egress-gateway.ja.md#アドレスを-2-つ登録する)）
- [ ] 作り直しても外向き IP アドレスを変えたくないか（`NatEipAllocationId`、ゲートウェイなら `GatewayEipAllocationId` と `GatewayEipAddress` も。[外向きの IP アドレスを固定する](egress-ip.ja.md)）

### イメージ

- [ ] D-14 使う版（`30-ingress` の `ImageTag`。Control Plane とワークスペースで同じ版）。ECR へは `20-platform` のあとに push する

## 構築当日の確認

1. `https://<Console の名前>/readyz` が 200 を返し、`SuperAdminEmails` のアカウントでサインインできることを確認します。
2. 再構築と撤去に備えて、各スタックに渡したパラメータを [`capture-env.sh`](lifecycle.ja.md#最初に-capture-envsh-を実行する)で記録します。パラメータは稼働中のデプロイメントから取得します。CloudShell インストーラーは自動で記録します。
3. SNS の確認メールでアラーム通知の購読を承認します（[データベースに届かないときのアラームを設定する](alarms.ja.md)）。
4. 費用をメンバー別に集計する場合は、ワークスペースを 1 つ起動します。
5. [外向きの Elastic IP アドレスを確認](egress-ip.ja.md#elastic-ip-アドレスを確認する)し、許可リストの担当者に渡します。egress ゲートウェイを利用する場合は、[アドレスを 2 つ登録します](egress-gateway.ja.md#アドレスを-2-つ登録する)。

## 設定例

同じ決めごとを、初めて構築するときのパラメータファイルに書きます。`deploy/aws/ecs/example/` を写して埋め、`standup.sh` に渡します（[パラメータファイルから構築する](install.ja.md#パラメータファイルから構築する)）。表は書き留めるためのシートで、ツールが読むのはファイルです。

架空の値で埋めた例です。決めた値を、この形で書き留めておきます。

| 番号・項目 | スタック | パラメータ | 値の例 |
|---|---|---|---|
| 形 | `30-ingress` | `WsRuntime` | `ecs` |
| ワークスペースのデフォルト | `30-ingress` | `WsTaskCpu` / `WsTaskMemory` / `WsDiskGiB` | `1024` / `2048` / `50` |
| アカウント・リージョン | すべて | `--profile` / `--region` | `<AWS CLI のプロファイル>` / `ap-northeast-1` |
| スタック名 | すべて | | `af-ecs-network` / `af-ecs-data` / `af-ecs-platform` / `af-ecs-ingress` |
| VPC の範囲 | `00-network` | `VpcCidr` | `10.20.0.0/16`（デフォルト） |
| D-13 外向きの経路 | `00-network` | `EgressRoute` | `nat-gateway`（デフォルト） |
| D-10 データを残す | `10-data` | `Persistence` | `retain` |
| D-11 EFS のバックアップの日数 | `10-data` | `EfsBackupRetentionDays` | `7` |
| D-01 Console の名前 | `30-ingress` | `Fqdn` / `HostedZoneId` | `af.example.com` / `<af.example.com のゾーン ID>` |
| D-12 プレビュー | `30-ingress` | `PreviewDomain` | 空（使わない） |
| D-04 IdP | `30-ingress` | `OidcProviderId` / `OidcIssuer` / `OidcClientId` / `OidcTrust` | `ENTRA` / `https://login.microsoftonline.com/<テナント GUID>/v2.0` / `<アプリケーション ID>` / `issuer` |
| D-05 許可 | `30-ingress` | `AllowedDomains` | `example.co.jp` |
| D-06 管理者 | `30-ingress` | `SuperAdminEmails` | `admin@example.co.jp` |
| D-07 受け入れ | `30-ingress` | `AfProvision` | `invite`（デフォルト） |
| アラーム | `30-ingress` | `CpAlarmEmail` | `oncall@example.co.jp` |
| D-14 版 | `30-ingress` | `ImageTag` | `<リリースの版>` |
| D-09 シークレット | SSM | `/af-cp/master-key` / `/af-cp/cookie-secret` / `/af-cp/oidc-client-secret` | 生成した値（このページには書かない）。控えの保管庫：`<保管庫の名前>` |

## 関連

- [ECS に構築する](install.ja.md)
- [ECS デプロイメントの構成](overview.ja.md)
- [パラメータで任意の機能をオンにする](options.ja.md)
- [デプロイに関する決定事項](../../ref/deploy-decisions.ja.md)
- [デプロイ先を選ぶ](../choose.ja.md)
