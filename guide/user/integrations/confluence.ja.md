---
audience: "エージェントに Confluence のページを扱ってもらいたい人"
source_of_truth: "セッションの confluence コマンド（Agent Fleet のラッパー）と、Console の設定 > 接続 >「Jira / Confluence」"
---

# Confluence を使う

[English](confluence.md) | 日本語

Jira を接続しておくと、同じ Atlassian の接続を使用して、エージェントが `confluence` コマンドで Confluence のページの検索、参照、作成、および更新を行えます。Confluence 個別の設定やログインは不要です。

`confluence` はすべての種類のエージェントのセッションで利用できます。OAuth トークンは呼び出しのたびに確認され、有効期限が近づくと自動更新されるため、トークン更新のためにセッションを再起動する必要はありません。

## 前提条件

**⚙設定** → 接続 →「**Jira / Confluence**」で Jira を接続します。手順は [課題管理サービスを接続する](issue-tracker.ja.md#jira-を接続する)を参照してください。

- API トークンで接続している場合、追加の準備は不要です。
- OAuth で接続している場合は、テナントの Atlassian アプリに Confluence のスコープが必要です。不足していると Jira のカードに警告が表示されます。

| Jira のカードの表示 | 利用できない操作 |
|---|---|
| Confluence: 利用できません。 | `confluence` のすべてのコマンド |
| Confluence: 検索は使えますが… | `info`、`create-child`、`copy-tree` などのページ操作（401 エラーになります） |

いずれの場合も、テナント管理者がアプリにスコープを追加したあとで Jira を再接続すると利用できるようになります。

## エージェントに頼む

通常どおりプロンプトで依頼します。

> Confluence で「リリース手順」のページを探して、要点をまとめて

> この設計メモを DEV スペースに新しいページとして書いて

> ページ 123456 の「既知の問題」の節に、今回の不具合を書き足して

エージェントは主に次のようなコマンドを使用します。

| 操作 | コマンド例 |
|---|---|
| ページの検索 | `confluence search "リリースノート"` |
| ページの参照 | `confluence read PAGE_ID --format markdown` |
| スペースの照会 | `confluence space-lookup KEY` |
| ページの作成 | `confluence create "タイトル" SPACE --content "…"` |
| ページの更新 | `confluence update PAGE_ID …` |

- **書き込みはユーザーの名前で記録されます。** 実行できる操作は、ユーザーの Atlassian アカウントに許可された範囲に限られます。
- **Markdown で読み書きできます。** 日本語、絵文字、表、リスト、および日本語の隣の `code` や **太字**もそのまま保持されます。
- **他者の編集を上書きしません。** 読み取り後にほかのユーザーが同じページを更新していた場合、更新は拒否されます。エージェントはページを読み直してから再度更新します。

## 自分で使う

ターミナルからも同じコマンドを実行できます。`confluence init` は不要です。

```sh
confluence search "リリースノート"
confluence --help
```

## トラブルシューティング

### 「Reconnect Jira in Settings」と出る

接続の有効期限が切れたか、取り消されているか、Confluence のスコープが不足しています。**⚙設定** → 接続 →「**Jira / Confluence**」の Jira カードを確認し、Jira を再接続してください。

### 「may or may not have been …」と出る

リクエスト送信後に通信が切れ、ページが書き込まれたかどうか判別できない状態です。書き込みは自動で再実行されません。同じタイトルで検索するかページを読み直して確認してから、必要に応じて再実行してください。

### 「410」「401」「403」で失敗するコマンドがある

ページ操作は Atlassian の新しい API へ自動で切り替わりますが、次のコマンドはエラーになります。

- **「410」（Atlassian が廃止した API を使用しているコマンド）**：コメントの一覧、フッターコメントの追加、`--inline-properties`、`--inline-original-selection`、`--inline-marker-ref` を使用するインラインコメントの追加、添付ファイル、ページバージョン、プロパティ（front matter）。`export` を使用する場合は `--skip-attachments` を付けてください。
- **OAuth 接続での「401」「403」（権限を意図的に要求していないコマンド）**：`delete`、コメントへの返信（`--parent`）、`--inline-selection` のみを指定したインラインコメント、`comment-resolve`。API トークン接続の場合は、トークンに付与された権限に従います。

`info` や `create-child` などが 401 になり、`confluence` が新しいスコープに関する案内を 1 行出力する場合は、スコープ追加前の古い接続です。[前提条件](#前提条件)の Jira カードの表を参照して再接続してください。

### 「--jq is not available」と出る

保存済みの接続では `confluence api --jq` を使用できません。`confluence api … | jq '…'` のようにパイプで渡してください。

### Confluence Data Center を使う

設定画面からは接続できません。`confluence init`、`--profile`、または `CONFLUENCE_DOMAIN` や `CONFLUENCE_API_TOKEN` などの環境変数で自身で設定してください。その場合、`confluence` は保存済みの接続を使用せず、ユーザー自身の設定で動作します。

## 関連

- [課題管理サービスを接続する](issue-tracker.ja.md)：Jira の接続（Confluence でも同じ接続を使用）
- [Jira を使う](jira.ja.md)：同じ接続での Jira 課題操作
