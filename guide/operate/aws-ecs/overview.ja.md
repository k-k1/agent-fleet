---
audience: "AWS の ECS（`ecs` / `ecs-ec2`）にデプロイメントを構築して運用するデプロイメント管理者"
source_of_truth: "テンプレートは `deploy/aws/ecs/cfn/*.yaml`、パラメータの詳細は `deploy/aws/ecs/cfn/PARAMETERS.md`"
---

# ECS デプロイメントの構成

[English](overview.md) | 日本語

AWS ECS を使用するデプロイメント（`ecs` / `ecs-ec2`）のスタック構成とデプロイの順序を説明します。
各ワークスペースは単一の ECS サービスとして動作します。ワークスペースを停止すると `desiredCount` が 0 になります（スケールトゥゼロ）。Control Plane とワークスペースは Service Connect で接続します。

AWS でシンプルなセルフホスト構成が必要な場合は、EC2 1 台で動作する compose を選択してください。比較については [デプロイ先を選ぶ](../choose.ja.md) にあります。

## リソースのライフサイクル

CloudFormation はデプロイメントごとに VPC、EFS、RDS、ECR、ECS クラスター、ALB、Control Plane サービスを 1 回作成します。メンバーがワークスペースを起動すると、Control Plane は ECS サービス、タスク定義、EFS アクセスポイント、SSM SecureString パラメータを規則に従った名前で作成します。CloudFormation スタックは変更されません。

アップグレードするには、新しい `ImageTag` を指定して `30-ingress` だけを再デプロイします（[アップグレードする](upgrade.ja.md)）。スタックの削除には `delete-stack` を使用します。

必要なのは AWS CLI だけです。Terraform や CDK は使いません。コマンドは、リポジトリの `deploy/aws/ecs/` で実行します。

## リソースの作成元

| レイヤー | 作成元 | リソース |
|---|---|---|
| 静的な土台 | CloudFormation（`deploy/aws/ecs/cfn/`） | VPC、サブネット、NAT、セキュリティグループ、EFS ファイルシステム、RDS、ECR、ECS クラスター、Service Connect の名前空間、IAM ロール、ALB（ACM、TLS の終端だけ）、Control Plane と Console のサービス |
| ワークスペースごと | 動いている Control Plane | ECS サービス、タスク定義、EFS アクセスポイント、SSM の SecureString パラメータ |

- Control Plane はワークスペースのリソースを、決まった名前とタグで見つけます。それらについての状態を自分では持ちません。
- スタックはデプロイメントごとに 1 回デプロイするだけです。ワークスペースが増えても減っても、スタックは変わりません。

## スタックの構成

作り直すのに時間がかかるネットワークを長く残し、よく変えるところだけを更新できるように、スタックを層に分けています。

| テンプレート | デプロイ条件 | リソース |
|---|---|---|
| `cfn/00-network.yaml` | いつも | VPC、2 つの AZ のパブリック・プライベートサブネット、インターネットゲートウェイ、NAT、基本のセキュリティグループ（`alb` / `cp` / `ws`） |
| `cfn/10-data.yaml` | いつも | EFS ファイルシステムとマウントターゲット、Control Plane だけがマウントする 2 つ目の EFS ファイルシステム（データルート。内部 git のリポジトリを置く）、RDS（Postgres、シングル AZ、デフォルトは db.t4g.micro、マスターパスワードは RDS が管理）。`CustodianKmsKey=create` なら、Control Plane のキーに使う KMS キーも |
| `cfn/20-platform.yaml` | いつも | ECR（Control Plane とワークスペース、任意のエンジン用の `af-voicevox`、`af-llamacpp`、`af-comfyui`、`af-engine-tools`）、ECS クラスター、Service Connect の名前空間（`af.internal`）、IAM ロール（`cp-task` / `exec` / `ws-task`） |
| `cfn/40-ec2-pool.yaml` | `WsRuntime=ecs-ec2` のときだけ | ワークスペースのスロットの起動テンプレート、スロットのインスタンスロールとセキュリティグループ。インスタンスは作らず、Control Plane が必要なときに起動する |
| `cfn/50-tts.yaml` | 日本語の読み上げを使うときだけ | VOICEVOX のエンジン（通常はゼロにしておく Fargate のサービス）、Cloud Map の名前、専用のセキュリティグループ |
| `cfn/60-engines.yaml` | 自前の推論エンジンを使うときだけ | llama.cpp（`llm`）と ComfyUI（`image`）の GPU のサービス、Control Plane が EC2 Fleet で起動するインスタンスの起動テンプレート、モデルを置く S3 Bucket、取り込みのタスク |
| `cfn/30-ingress.yaml` | いつも | ACM の証明書（DNS 検証）、ALB、Control Plane と Console の Fargate のサービス、Route 53 のエイリアス |

### デプロイの順序

各スタックは、前のスタックのエクスポートを読みます。次の順番でデプロイしてください。括弧内は、各スタックが必要になる条件です。

```
00 → 10 → 20 → (40: ecs-ec2 only) → (50: speech only) → (60: self-hosted inference only) → 30
```

`50-tts` と `60-engines` が `30-ingress` より先なのは、`30-ingress` がその出力を受け取るからです。

### パラメータの詳細

デプロイメントで調整するパラメータのほとんどは `30-ingress.yaml` にあります。テンプレートの `Description:` は 1〜2 行だけで、計測値、トレードオフ、注意事項は [`cfn/PARAMETERS.md`](https://github.com/k-k1/agent-fleet/blob/main/deploy/aws/ecs/cfn/PARAMETERS.md) にあります。`60-engines` のパラメータは [`cfn/PARAMETERS-60-engines.md`](https://github.com/k-k1/agent-fleet/blob/main/deploy/aws/ecs/cfn/PARAMETERS-60-engines.md) です。
説明をテンプレートの外に置く理由は [テンプレートのサイズの上限に気をつける](template-size.ja.md) にあります。

## 命名規則

すべてのリソースの名前は `af-` で始まります。ほかの作業と共有するアカウントでも、`af-` で探せばデプロイメントのリソースだけを見つけて消せます。

## 関連

- [ECS に構築する](install.ja.md)
- [パラメータで任意の機能をオンにする](options.ja.md)
- [デプロイに必要な IAM 権限](iam.ja.md)
- [ECS で困ったとき](troubleshooting.ja.md)
- [デプロイ形態](../../ref/deploy-targets.ja.md)
