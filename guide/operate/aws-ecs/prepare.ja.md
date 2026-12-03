---
audience: "AWS の ECS（`ecs` / `ecs-ec2`）に新しく配備を立てる配備管理者と、その人から準備を頼まれる人（AWS・DNS・IdP の担当者）"
source_of_truth: "`deploy/aws/ecs/cfn/*.yaml` のパラメータと既定値、`deploy/aws/ecs/cfn/PARAMETERS.md`（食い違ったら、このページの誤り）"
---

# ECS への配備を準備する

[English](prepare.md) | 日本語

ECS に構築を始める前に、ほかの人に頼むもの、あとから変えられないこと、決めることを 1 ページで確かめます。
すべて埋まったら、[ECS に構築する](install.ja.md) の手順に進みます。

## 全体像

| あなたがやること | 起きること |
|---|---|
| Fargate（`ecs`）か EC2 スロットプール（`ecs-ec2`）かを選ぶ | 必要なスタックと、決めることの範囲が決まる |
| ドメインを決め、ほかの人に準備を頼む | IdP のクライアント、DNS のゾーン、請求情報へのアクセスが、構築の日までにそろう |
| あとから変えられないことを先に決める | 作り直しにならない |
| チェックリストを埋める | 各スタックに渡すパラメータがそろう |
| 構築した日に、その日しかできないことをする | 費用の按分とアラームが最初から動く |

各項目の番号（D-01 など）は [配備で決めること](../../ref/deploy-decisions.ja.md) の番号です。選び方の理由はそちらからたどれます。

## 先に頼んでおくもの

ほかの人の作業が要り、時間のかかるものです。**ドメイン（D-01）を決めてから**頼みます。リダイレクト URI がドメインで決まるためです。

| 頼むもの | 誰に | 伝えること | 使う場所 |
|---|---|---|---|
| 配備専用の AWS アカウント | AWS の管理者 | 1 つの配備に 1 つのアカウント。会社ごとの分離は、アカウントを分けて初めて成り立つ（[脅威モデルと残るリスクを知る](../secure/threat-model.ja.md)） | すべてのスタック |
| デプロイする人（または CI）の IAM 権限 | AWS の管理者 | [デプロイに必要な IAM 権限](iam.ja.md) | すべてのスタック |
| Route 53 の公開ホストゾーン | DNS の担当者 | Console の名前（D-01）を含むゾーンを、**このアカウントに**作る。親ドメインから `NS` で委任する | `30-ingress` の `HostedZoneId` |
| サインインの IdP のクライアント | IdP の管理者 | リダイレクト URI `https://<Console の名前>/oauth2/callback`。Entra ID なら issuer を自社のテナント GUID に固定する（[サインインの方法を設定する](../signin/overview.ja.md)） | `30-ingress` の `GoogleClientId` または `Oidc*`、SSM のクライアントシークレット |
| 請求情報へのアクセス（費用をメンバーごとに分けるとき） | 支払いアカウント（payer）の管理者 | Billing コンソールで「IAM ユーザーとロールによる請求情報へのアクセス」をオンにする（[請求情報へのアクセスをオンにする](install.ja.md#請求情報へのアクセスをオンにする任意)） | Control Plane が費用を読む |
| 外向き IP アドレスの許可（相手に許可リストがあるとき） | 社内のファイアウォールや SaaS の管理者 | 構築したあとに決まる NAT ゲートウェイのアドレス。ゲートウェイ経由（`EgressRoute=gateway`）なら 2 つ（[外向きの IP アドレスを固定する](egress-ip.ja.md)） | 構築した日 |
| アラームの送り先 | 運用チーム | 受け取るメールアドレス | `30-ingress` の `CpAlarmEmail` |

## あとから変えられないこと

| 何を | 変えるとどうなるか |
|---|---|
| AWS アカウントとリージョン | 別の配備になる。データを移すことになる |
| スタック名 | ほかのスタックが名前で参照している（`NetworkStackName` など）。`Persistence=retain` では、データのスタック名は 37 文字まで（EFS のバックアップボールトの名前の上限による） |
| `00-network` の `VpcCidr` とサブネットの範囲 | VPC を作り直すことになる。LAN の推論エンジンなどに VPN やピアリングでつなぐ予定があれば、社内の範囲と重ならないように選ぶ |
| `10-data` の `DbName`・`DbUsername` | データベースを作り直すことになる。既定のままでよい |
| `AF_MASTER_KEY`（D-09） | 失うと、保存した認証情報とバックアップが二度と読めない。生成したらすぐ、データとは別の保管庫に控える |
| 費用の按分を始める日 | 遡れない。按分するなら、構築した日に始める（[費用をメンバーごとに分ける](install.ja.md#費用をメンバーごとに分ける任意)） |

## 決めること

### 形と規模

- [ ] **Fargate か EC2 スロットプールか**（`30-ingress` の `WsRuntime`）。起動の頻度、ディスクの性能、NAT を通るイメージの取得で選ぶ（[デプロイ先を選ぶ](../choose.ja.md#fargate-の起動は-nat-で課金される)）。あとから `WsRuntime` を変えて戻せる
- [ ] ワークスペースの既定のサイズ（`WsTaskCpu`・`WsTaskMemory`・`WsDiskGiB`。[ワークスペースのサイズを決める](workspace-size.ja.md)）
- [ ] `ecs-ec2` なら、スロットの種類、上限の数、使う AZ（`Ec2SlotTypes`・`Ec2MaxSlots`。ホームの EBS は AZ を出られない。[複数の AZ で使う前に](slot-pool.ja.md#複数の-az-で使う前に)）
- [ ] 読み上げ（`50-tts`）や自前の推論エンジン（`60-engines`）を使うか（[日本語の読み上げを足す](tts.ja.md)、[推論エンジンを足す](engines.ja.md)）

### 名前と入口

- [ ] D-01 Console の名前（`Fqdn`）と、それを含むゾーン（`HostedZoneId`）
- [ ] D-12 プレビュー用サブドメインを使うか（`PreviewDomain`、ゾーンが違えば `PreviewHostedZoneId`。[ドメインとゾーンを決める](options.ja.md#ドメインとゾーンを決める)）
- [ ] ALB に届いてよい範囲（`00-network` の `AlbIngressCidr`。既定はどこからでも）と、WAF を置くか（[WAF を置く](options.ja.md#waf-を置く)）

### サインイン

- [ ] D-04 使う IdP（`GoogleClientId` か `OidcProviderId`・`OidcIssuer`・`OidcClientId`・`OidcTrust`）。ECS では、サインインは Control Plane 自身がする（`AuthMode=oauth`）
- [ ] D-05 サインインを許すアドレスとドメイン（`AllowedEmails`・`AllowedDomains`）
- [ ] D-06 最初の配備管理者（`SuperAdminEmails`）
- [ ] D-07 名簿にない人を入れるか（`AfProvision`。既定は `invite`）
- [ ] D-08 テナントを分けるか（構築したあと、Console の **管理** で）

### データとキー

- [ ] D-10 データを残すか（`10-data` の `Persistence`）。**本番は `retain`**。既定の `delete` では、スタックを消すと EFS と RDS が消え、バックアップもない（[データを残すかを決める](cost.ja.md#データを残すかを決める)）
- [ ] D-11 バックアップを残す日数（`EfsBackupRetentionDays`。既定 7。[EFS をバックアップ・復元する](backup.ja.md)）
- [ ] D-09 `AF_MASTER_KEY` と Cookie のシークレットを生成し、SSM（`/af-cp/master-key`・`/af-cp/cookie-secret`）と保管庫に入れる
- [ ] 保存時のキーを KMS にするか（`10-data` の `CustodianKmsKey`、`30-ingress` の `CustodianKmsKeyArn`。[保存時のキーを AWS KMS にする](../keys/kms.ja.md)）。`AF_MASTER_KEY` のパラメータを自前のキーで暗号化するなら、`20-platform` の `MasterKeyKmsKeyArn` を**先に**設定する

### 外向きの通信

- [ ] D-13 ワークスペースの外向きの経路（`00-network` の `EgressRoute`。NAT ゲートウェイか、記録と制限のできるゲートウェイか。[AWS の外向きの経路を選ぶ](../choose.ja.md#aws-の外向きの経路を選ぶ)）
- [ ] 作り直しても外向き IP アドレスを変えたくないか（`NatEipAllocationId`。[外向きの IP アドレスを固定する](egress-ip.ja.md)）

### イメージ

- [ ] D-14 使う版（`30-ingress` の `ImageTag`）。ECR へは `20-platform` のあとに push する

## 構築した日にやること

1. `https://<Console の名前>/readyz` が 200 を返し、`SuperAdminEmails` のアカウントでサインインできることを確かめる
2. `capture-env.sh` で、各スタックに渡したパラメータを記録する（値は配備の中にしかなく、再構築と撤去で使います。[最初に `capture-env.sh` を実行する](lifecycle.ja.md#最初に-capture-envsh-を実行する)）
3. アラームの SNS の確認メールで購読を承認する（[データベースに届かないときのアラームを設定する](alarms.ja.md)）
4. 費用を按分するなら、ワークスペースを 1 つ起動する
5. NAT ゲートウェイのアドレスを調べ、許可リストの担当者に渡す（[アドレスを調べる](egress-ip.ja.md#アドレスを調べる)）

## 記入例

架空の値で埋めた例です。決めた値を、この形で書き留めておきます。

| 番号・項目 | スタック | パラメータ | 値の例 |
|---|---|---|---|
| 形 | `30-ingress` | `WsRuntime` | `ecs` |
| ワークスペースの既定 | `30-ingress` | `WsTaskCpu` / `WsTaskMemory` / `WsDiskGiB` | `1024` / `2048` / `50` |
| アカウント・リージョン | すべて | `--profile` / `--region` | `af-prod` / `ap-northeast-1` |
| スタック名 | すべて | | `af-ecs-network` / `af-ecs-data` / `af-ecs-platform` / `af-ecs-ingress` |
| VPC の範囲 | `00-network` | `VpcCidr` | `10.20.0.0/16`（既定） |
| D-13 外向きの経路 | `00-network` | `EgressRoute` | `nat-gateway`（既定） |
| D-10 データを残す | `10-data` | `Persistence` | `retain` |
| D-11 バックアップの日数 | `10-data` | `EfsBackupRetentionDays` | `7` |
| D-01 Console の名前 | `30-ingress` | `Fqdn` / `HostedZoneId` | `af.example.com` / `<af.example.com のゾーン ID>` |
| D-12 プレビュー | `30-ingress` | `PreviewDomain` | 空（使わない） |
| D-04 IdP | `30-ingress` | `OidcProviderId` / `OidcIssuer` / `OidcClientId` / `OidcTrust` | `ENTRA` / `https://login.microsoftonline.com/<テナント GUID>/v2.0` / `<アプリケーション ID>` / `issuer` |
| D-05 許可 | `30-ingress` | `AllowedDomains` | `example.co.jp` |
| D-06 管理者 | `30-ingress` | `SuperAdminEmails` | `admin@example.co.jp` |
| D-07 受け入れ | `30-ingress` | `AfProvision` | `invite`（既定） |
| アラーム | `30-ingress` | `CpAlarmEmail` | `oncall@example.co.jp` |
| D-14 版 | `30-ingress` | `ImageTag` | `<リリースの版>` |
| D-09 シークレット | SSM | `/af-cp/master-key` / `/af-cp/cookie-secret` / `/af-cp/oidc-client-secret` | 生成した値（このページには書かない）。控えの保管庫：`<保管庫の名前>` |

## 関連

- [ECS に構築する](install.ja.md)
- [ECS 構成の全体像](overview.ja.md)
- [パラメータで任意の機能をオンにする](options.ja.md)
- [配備で決めること](../../ref/deploy-decisions.ja.md)
- [デプロイ先を選ぶ](../choose.ja.md)
