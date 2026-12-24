---
audience: "GitHub Copilot CLI をセッションで使いたい人"
source_of_truth: "Console の設定 >「モデルの認証情報」の GitHub Copilot カードと、設定 >「エージェント」の動作設定"
---

# GitHub Copilot を接続する

[English](copilot.md) | 日本語

GitHub を接続すると、GitHub Copilot CLI（copilot）をセッションで動かせます。
Copilot 専用のログインは不要です。

## 接続する

![GitHub を連携したあとの GitHub Copilot カード。「接続済み」と出ていて、ログインのボタンはない](../../assets/agents-copilot-ja-light.webp)

1. **⚙設定** →「**Git ホスティング**」で GitHub を接続します（[GitHub の CLI を使う](../integrations/github-cli.ja.md)）。
2. **⚙設定** →「**モデルの認証情報**」の **GitHub Copilot** カードが「**接続済み**」になっていることを確かめます。

GitHub をまだ接続していないときは、カードに「**先に GitHub を連携してください。**」と「**Git ホスティングを開く**」が出ます。

GitHub アカウントには、Free プランを含む **Copilot のサブスクリプション**が必要です。未契約の場合は、最初の指示でエラーになります。

接続すると、新規セッションの種類に GitHub Copilot が表示されます。GitHub を切断すると、Copilot も切断されます。

## `/login` は使わない

ワークスペースでは `/login` や `copilot login` を実行しないでください。ワークスペースにはシステムのキーチェーンがないため、CLI はトークンを `~/.copilot/` 配下の平文ファイルに保存してよいか尋ねます。尋ねられても、保存しないでください。

CLI の画面には、`Please use /login to sign in to use Copilot` や `Use /login to re-authenticate.` のように `/login` を勧める表示が出ることがあります。その場合は、GitHub 接続とアカウントの Copilot プランを確認してから、セッションを停止して再開してください。

## 動作設定

**⚙設定** →「**エージェント**」の **GitHub Copilot** カードの「**動作設定**」の項目は、[ほかのエージェントと共通](choose.ja.md#動作設定を選ぶ)です。設定は、変更後に起動したセッションから適用されます。

- **RTK**は、すべてのシェルコマンドを rtk 経由で実行するように書き換えます（[料金と使用量を確かめる](usage.ja.md#rtk-でトークンを節約する)）。

## 注意事項

- Free プランで選べるモデルは Copilot が自動選択する「Auto」のみです。有料プランでは、アカウントで利用可能なモデルが表示されます。
- Free プランの月間利用枠は少量です。使用量は GitHub の設定画面とワークスペース操作バーの使用量チップで確認できます（[料金と使用量を確かめる](usage.ja.md)）。

## トラブルシューティング

### 最初の指示でエラーになる

その GitHub アカウントに Copilot のサブスクリプションがあるか確かめてください。

### カードに「このコンテナイメージでは利用できません」と出る

ワークスペースのイメージに copilot が入っていません。管理者に相談してください。

## 関連

- [エージェントを選ぶ](choose.ja.md)
- [エージェントのリファレンス](../../ref/agents.ja.md)
- [GitHub の CLI を使う](../integrations/github-cli.ja.md)
