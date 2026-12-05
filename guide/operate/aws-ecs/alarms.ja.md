---
audience: "AWS の ECS（`ecs` / `ecs-ec2`）のデプロイメントを見守るデプロイメント管理者"
source_of_truth: "`deploy/aws/ecs/cfn/30-ingress.yaml` の `CpDbUnavailableFilter` / `CpDbUnavailableAlarm` と `CpAlarmEmail`、`20-platform.yaml` の `CpTaskRole`"
---

# データベースに届かないときのアラームを設定する

[English](alarms.md) | 日本語

Control Plane がデータベースにつながらなくなったとき、メールで通知が届くようにします。
デプロイ直後に必ず設定してください。

## アラームの動作

Control Plane は、メール通知が無効でも `DB_UNAVAILABLE` ログから CloudWatch メトリクス `AgentFleet/<stack>/DbUnavailable` を発行します。`30-ingress` で `CpAlarmEmail` を指定すると、SNS トピックとアラームが作成されます。受信者が購読を承認すると、SNS がアラーム通知を送信します。

## ヘルスチェックとパスワードのローテーション

データベースに接続できない場合でも、インフラストラクチャのヘルスチェックは正常と判定されることがあります。

- `/healthz` はデータベースに問い合わせないため、`ok` を返し続けます。
- そのため ALB のターゲットは正常、ECS のサービスは安定、CloudFormation にもドリフトはありません。
- RDS は管理するマスターパスワードを定期的に入れ替えます。ECS はタスク定義の `secrets` を**タスクの起動時に 1 回だけ**解決するので、動き続けている Control Plane は古いパスワードを使い続けます。

Control Plane は、Postgres に拒否されるとシークレットを読み直します。再取得でデータベースへの接続が回復しない場合にアラームが通知します。

## アラームを設定する

1. `30-ingress` に `CpAlarmEmail` を設定してデプロイします（[スタックパラメータを更新する](options.ja.md#スタックパラメータを更新する)）。

   ```bash
   --parameter-overrides CpAlarmEmail=oncall@example.com ...
   ```

2. 届いた SNS の確認メールで、購読を承認します。**購読の承認が済むまで、メール通知は無効です**。
3. `20-platform` をデプロイし直します（下を参照）。

`CpAlarmEmail` のデフォルトは空です。その場合、メトリクスはあっても誰にも通知されません。

### `20-platform` もデプロイし直す

`30-ingress` だけでは足りません。パスワードの読み直しは `CpTaskRole` で動き、そのロールに `secretsmanager:GetSecretValue` の権限が必要です。

- 実行ロールにある同じ権限は、起動時に変数を入れるためだけのものです。
- タスクロールの権限がなくても、Control Plane は起動時に渡されたパスワードで問題なく動きます。ただし、それも次の入れ替えまでです。

次のコマンドでパスワードの再取得に失敗したログを検索します。出力が空の場合、該当するイベントはありません。

```bash
aws logs filter-log-events --log-group-name "/af/<ingress-stack>/cp" \
  --filter-pattern DB_SECRET_REFRESH_FAILED
```

## トラブルシューティング

1. 上のコマンドで `DB_SECRET_REFRESH_FAILED` を探します。出ていれば、`CpTaskRole` の `secretsmanager:GetSecretValue` がない可能性が高いので、`20-platform` をデプロイし直します。
2. それでも戻らないときの最後の手段は、Control Plane のサービスを新しくデプロイし直すことです。ブルー/グリーンなので止まらず、約 4 分で終わります。

   ```bash
   aws ecs update-service --cluster <cluster> --service <cp-service> --force-new-deployment
   ```

デプロイメントの外部からデータベースへの接続を確認するには、`/readyz` を使用します。`/readyz` はデータベースに問い合わせ、接続できない場合は `503` を返します。

## 関連

- [ECS に構築する](install.ja.md)
- [ECS で困ったとき](troubleshooting.ja.md)
- [症状から原因を探す](../diagnose/checklist.ja.md)
