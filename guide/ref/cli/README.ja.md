---
audience: "ワークスペースに入っている af- コマンドを調べたい人"
source_of_truth: "各コマンドの使用方法の表示"
---

# コマンド

[English](README.md) | 日本語

Agent Fleet のコマンドは、ワークスペース内のターミナルからユーザーとエージェントの両方が利用できます。各リファレンスでコマンドの書式を確認できます。ほとんどのコマンドは `--help` で使用方法を表示します。

| コマンド | 用途 |
|---|---|
| [af-arch-repair](af-arch-repair.ja.md) | CPU アーキテクチャ変更後の、ユーザーがインストールした pip、uv、npm パッケージの同一バージョンでの再インストール |
| [af-aws-exec](af-aws-exec.ja.md) | AWS プロファイルの権限による単一コマンドの実行 |
| [af-clean](af-clean.ja.md) | Console の容量不足時クリーンアップと同じ、再生成可能なビルド成果物とキャッシュの一覧表示と削除 |
| [af-db](af-db.ja.md) | ワークスペース内の PostgreSQL と MySQL の起動、接続 URL の表示 |
| [af-gcloud-exec](af-gcloud-exec.ja.md) | Google Cloud プロファイルのトークンによる単一コマンドの実行 |
| [af-memory](af-memory.ja.md) | ターミナルでの Agent Fleet メモリの変更一覧の表示、インポート、書き戻し、リント |
| [af-ssm](af-ssm.ja.md) | 登録した SSM ホストの一覧表示と、ターミナルからの Session Manager シェルの起動 |
| [af-scratch](af-scratch.ja.md) | 作業ディスクがあるデプロイメントでのビルド成果物の移動 |
| [af-watch-hook](af-watch-hook.ja.md) | ウォッチに通知するためのプライベートリポジトリへの Webhook の登録 |

## CLI の認証

次のコマンドは、設定で登録した接続を使用します。セッションとターミナルの両方で、すべてのエージェントが同じ接続を利用できます。CLI は使用時に有効期限が近いトークンを更新します。サービスへの接続は設定で登録してください。AWS と Google Cloud ではプロファイルへのログインも必要です。サービスの CLI に対する個別のターミナルログインは不要です。

| コマンド | 接続 | ガイド |
|---|---|---|
| `git` | **Git ホスティング**（GitHub、Bitbucket、GitLab、Gitea / Forgejo） | [Git のサービスを接続する](../../user/code/connect-git.ja.md) |
| `gh` | **Git ホスティング**の GitHub | [GitHub の CLI を使う](../../user/integrations/github-cli.ja.md) |
| `bkt` | **Git ホスティング**の Bitbucket Cloud（bitbucket.org） | [Bitbucket の CLI を使う](../../user/integrations/bitbucket-cli.ja.md) |
| `glab` | **Git ホスティング**の GitLab | [GitLab と Gitea の CLI を使う](../../user/integrations/gitlab-gitea-cli.ja.md) |
| `tea` | **Git ホスティング**の Gitea / Forgejo | [GitLab と Gitea の CLI を使う](../../user/integrations/gitlab-gitea-cli.ja.md) |
| `jira` | **課題管理**の Jira | [Jira を使う](../../user/integrations/jira.ja.md) |
| `confluence` | **課題管理**の Jira（同じ Atlassian 接続） | [Confluence を使う](../../user/integrations/confluence.ja.md) |
| `af-aws-exec --profile <名前> -- <コマンド>` | **AWS プロファイル/SSM**（プロファイルへのログイン後） | [af-aws-exec](af-aws-exec.ja.md) |
| `af-gcloud-exec --profile <名前> -- <コマンド>` | **Google Cloud**（プロファイルへのログイン後） | [af-gcloud-exec](af-gcloud-exec.ja.md) |

エージェントへの指示では、Bitbucket に `bkt`、Jira にデフォルトで `jira` を指定します。これらの CLI は呼び出しのたびに保存済みの接続を読み込みます。設定で接続を再認証した場合は、セッションを再起動せずに次の CLI 呼び出しから利用できます。MCP コネクタはログインの有効期限が切れるとセッションの再起動が必要です。
Jira で Atlassian の MCP ツールを優先させたいときは、[Jira を使う](../../user/integrations/jira.ja.md#atlassian-の-mcp-ツールを使わせたいとき)を見てください。

ワークスペースに入っているほかのツールと、そのバージョンやライセンスは、[ワークスペースに入っているもの](../workspace-image.ja.md)にあります。
