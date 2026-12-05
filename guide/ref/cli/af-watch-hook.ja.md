---
audience: "af-watch-hook のオプション・出力・細かい動きを調べたい人"
source_of_truth: "af-watch-hook --help（ワークスペースの workspace-agent に入っているもの）"
---

# af-watch-hook

[English](af-watch-hook.md) | 日本語

`af-watch-hook` は、GitHub または Bitbucket Cloud のプライベートリポジトリに Webhook を登録し、プルリクエストのウォッチへ即時に通知します。
詳細は [Webhook 通知](../../user/fleet/pr-feedback.ja.md#webhook-通知) にあります。

## 書式

```sh
af-watch-hook add github|bitbucket <owner/name>
af-watch-hook list
af-watch-hook rm <id>
af-watch-hook --help
```

## コマンド

| コマンド | 動作 |
|---|---|
| `add` | Control Plane にフックを作成し、メンバーの接続でリポジトリに登録します。登録が拒否された場合は Control Plane のフックを削除します。 |
| `list` | メンバーのフックについて、ID、種別、リポジトリ、作成時刻を表示します。 |
| `rm` | リポジトリの Webhook を削除した後、Control Plane のフックを無効化します。 |

## Webhook の設定

| 設定 | GitHub | Bitbucket Cloud |
|---|---|---|
| 本文 | JSON | JSON |
| 署名 | `X-Hub-Signature-256`（フックのシークレットによる HMAC-SHA256） | `X-Hub-Signature`（フックのシークレットによる HMAC-SHA256） |
| イベント | `pull_request`、`pull_request_review`、`pull_request_review_comment`、`pull_request_review_thread`、`issue_comment`、`check_run`、`check_suite`、`workflow_run` | `pullrequest:*`（作成、更新、承認、マージ、却下、コメント、変更依頼） |
| 接続 | GitHub の接続 | Bitbucket の接続（OAuth または API トークン） |

## 動作

- Control Plane はシークレットを一度だけ返します。コマンドはリポジトリの Webhook 設定にのみ渡し、画面には表示しません。
- リポジトリの管理者権限が必要です。Bitbucket Cloud では、`add` に `read:webhook:bitbucket` と `write:webhook:bitbucket`、`rm` に `delete:webhook:bitbucket` のトークンスコープが必要です。
- スコープが不足する場合、`add` は必要なスコープを表示して終了コード 1 で終わります。Control Plane にフックは残りません。
- 同じリポジトリで再度 `add` を実行すると、フックを変更せずに既存の ID を表示します。
- `rm` は、トークンや管理者権限の不足でリポジトリ側の削除に失敗した場合も、Control Plane のフックを無効化します。この場合、警告に手動削除用の URL が表示されます。手動で削除するまでの間も、残った Webhook からの通知は検証で拒否されます。
- メンバー 1 人あたり最大 20 件のフックを登録できます。

## 終了コード

| コード | 意味 |
|---|---|
| 0 | 成功（登録済みの場合を含む） |
| 1 | 失敗（メッセージに理由を表示） |
| 2 | 使用方法の誤り |
