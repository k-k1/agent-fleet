---
audience: "すべての利用者"
source_of_truth: "能力の事実についてはこのセクション（軸はコードと突き合わせている）"
---

# リファレンス

[English](README.md) | 日本語

Agent Fleet の機能、設定、上限を確認できます。機能の対応状況は、機能、エージェント、リポジトリ種別、デプロイ形態の 4 つの観点から参照できます。

| ページ | 内容 |
|---|---|
| [機能カタログ](features.ja.md) | 機能一覧と利用できるロール |
| [エージェント](agents.ja.md) | エージェントごとの対応機能 |
| [リポジトリ種別](repos.ja.md) | リポジトリ種別ごとの対応機能 |
| [デプロイ形態](deploy-targets.ja.md) | デプロイ形態ごとの対応機能 |
| [デプロイ前の確認項目](deploy-decisions.ja.md) | 構築前の選択項目と形態ごとの設定先 |
| [ロール](roles.ja.md) | ロールごとの権限 |
| [設定](settings.ja.md) | 設定画面と環境変数 |
| [上限とデフォルト値](limits.ja.md) | 機能ごとの上限とデフォルト値 |
| [CLI コマンド](cli/README.ja.md) | `af-` コマンドの用途とオプション |
| [ワークスペースイメージ](workspace-image.ja.md) | 同梱ツール、バージョン、ライセンス |
| [Workspace SSH](workspace-ssh.ja.md) | Workspace SSH のルート、署名付きリクエスト、ステータスコード、監査アクション、上限、変数 |
| [SSH ヘルパー](ssh-helper.ja.md) | `af-ssh-helper` のコマンド、終了コード、`~/.ssh/config` のブロック、保存されるファイル |
| [MCP ツール](mcp/README.ja.md) | 各ツールの用途と利用元（セッション、アシスタント、外部クライアント） |
| [AWS プロファイル](aws-profiles.ja.md) | プロファイルの取り込み、共有サインイン、ロール |
| [SSM](aws-ssm.ja.md) | リージョンの解決、AWS からの検索、`~/.ssh/config` の取り込み |
| [Amazon Bedrock の経路](bedrock-route.ja.md) | AWS プロファイルを使った Claude Code と OpenCode の実行、呼び出しが拒否される条件 |
| [用語](glossary.ja.md) | 画面上の用語と実装上の対応 |
| [ブラウザペイン](browser-pane.ja.md) | 起動中の Web アプリの表示と共有 |
| [アイコン、バッジ、メニュー](console-ui.ja.md) | Console の状態表示とメニュー項目 |
| [更新履歴](../../deploy/release/notes/SUMMARY.ja.md) | 機能の追加や修正が含まれるバージョン |

## 表の読み方

ほかのガイドページからも参照される表です。機能の対応状況について、ほかのページの本文と表の記載が異なる場合は、表の内容を優先します。

- 計測されていない上限は、画面で確認するよう案内します。[上限とデフォルト値](limits.ja.md)を参照してください。
- [機能カタログ](features.ja.md)の「詳細」にある「—」は、手順を説明するページが未作成であることを示します。機能の利用条件と必要なロールは、該当する行を参照してください。
