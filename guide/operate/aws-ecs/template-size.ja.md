---
audience: "AWS の ECS（`ecs` / `ecs-ec2`）のスタックを手でデプロイするデプロイメント管理者"
source_of_truth: "`deploy/aws/ecs/env.sh` の `af_cfn_deploy`、`cfn/20-platform.yaml` の `CfnTemplatesBucket`"
---

# テンプレートのサイズの上限に気をつける

[English](template-size.md) | 日本語

CloudFormation は 51,200 バイトまでのテンプレート本文を直接受け付けます。このページでは、それより大きいテンプレートを S3 経由でデプロイする方法と、サイズに関するエラーの対処方法を説明します。

`30-ingress.yaml` はこの上限を超えています。常に S3 経由でデプロイします。ほかのテンプレートは上限以内に保っているため、直接渡せます。

## 手動でデプロイする

`30-ingress` を `aws cloudformation deploy` でデプロイするときは、いつも `--s3-bucket` と `--s3-prefix` を付けます。

```bash
CFN_BUCKET=$(aws cloudformation describe-stacks --stack-name <platform stack> --query "Stacks[0].Outputs[?OutputKey=='CfnTemplatesBucket'].OutputValue" --output text)
aws cloudformation deploy --stack-name <ingress stack> --template-file cfn/30-ingress.yaml --s3-bucket "$CFN_BUCKET" --s3-prefix cfn \
  --capabilities CAPABILITY_NAMED_IAM --parameter-overrides ...
```

- `CFN_BUCKET` は、`20-platform` の出力 `CfnTemplatesBucket` です。
- 上の S3 Bucket は `20-platform` が作ります。`30-ingress` はいつも `20-platform` のあとにデプロイするので、S3 Bucket はすでにあります。
- S3 Bucket に置いたテンプレートは、7 日で消えます。
- デプロイメント管理者には、この S3 Bucket への `s3:PutObject` と `s3:GetObject` が必要です（[デプロイに必要な IAM 権限](iam.ja.md)）。

## スクリプトの動作

| スクリプト | 動作 |
|---|---|
| `env.sh` の `af_cfn_deploy` | `cloudformation deploy` を呼ぶ唯一の入り口です。呼ぶたびにファイルのサイズを測り、51,200 バイトを超えれば S3 経由にします。S3 Bucket は環境変数 `AF_CFN_BUCKET`、なければ `20-platform` の出力 `CfnTemplatesBucket` から決めます。 |
| `standup.sh`、`update.sh` | `af_cfn_deploy` を通してデプロイします。 |
| `teardown.sh` | `20-platform` を削除する前に S3 Bucket を空にします。CloudFormation は空でない S3 Bucket を削除できないためです。 |

どのテンプレートが大きいかを名前で覚えるのではなく、毎回測ります。そのため、今後ほかのテンプレートが大きくなっても同じように動きます。

## テンプレートの説明を短く保つ

上限はテンプレートの本文全体にかかります。パラメータの `Description:` も YAML のコメントも、同じように数に入ります。

- そのため、テンプレートの `Description:` は 1〜2 行だけにしています。
- 測った値・トレードオフ・落とし穴は [`cfn/PARAMETERS.md`](https://github.com/k-k1/agent-fleet/blob/main/deploy/aws/ecs/cfn/PARAMETERS.md) にあります。

## トラブルシューティング

| 症状 | 原因と対処 |
|---|---|
| `aws cloudformation deploy` が、テンプレートが大きすぎるというエラーで終わります。スタックのイベントには何もありません。 | テンプレートが上限を超えていて、AWS CLI が API を呼ぶ前に、サイズを理由に拒否しました。`--s3-bucket "$CFN_BUCKET" --s3-prefix cfn` を付けてやり直します。 |
| `af_cfn_deploy` が「needs to go via S3, but no hand-off bucket can be resolved」で止まります。 | `20-platform` がまだないか、出力 `CfnTemplatesBucket` を読めません。先に `20-platform` をデプロイするか、`AF_CFN_BUCKET` で S3 Bucket を指定します。 |
| `teardown.sh` で `20-platform` の削除が失敗します。 | S3 Bucket が空になっていません。その直前に、S3 Bucket を空にする手順が表示したエラーを確認します。 |

## 関連

- [ECS に構築する](install.ja.md)
- [アップグレードする](upgrade.ja.md)
- [ECS 構成の全体像](overview.ja.md)
