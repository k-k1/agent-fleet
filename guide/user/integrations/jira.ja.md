---
audience: "エージェントに Jira の課題を扱ってもらいたい人"
source_of_truth: "セッションの jira コマンド（Agent Fleet のラッパー）と、Console の設定 > 接続 >「Jira / Confluence」"
---

# Jira を使う

[English](jira.md) | 日本語

Jira を接続しておくと、エージェントが `jira` コマンドを使用して課題の参照、起票、コメント、およびステータスの更新を行えます。どのエージェントでもセッション内でログインする必要はありません。

`jira` は接続した Jira アカウントの権限で動作します。エージェントは初期状態で使い方を認識しているため、コマンドを教える必要はありません。OAuth トークンは呼び出しのたびに確認され、有効期限が近づくと自動更新されるため、トークン更新のためにセッションを再起動する必要はありません。

## 前提条件

**⚙設定** → 接続 →「**Jira / Confluence**」で Jira を接続します。手順は [課題管理サービスを接続する](issue-tracker.ja.md#jira-を接続する)を参照してください。

- 接続には OAuth と API トークンのどちらも使用できます。API トークンは classic トークン（「Create API token」）を使用してください。スコープ付きトークンは拒否されます。
- 設定画面から接続できるのは Jira Cloud（`….atlassian.net`）のみです。Jira Data Center は [Jira Data Center を使う](#jira-data-center-を使う)の手順で設定します。

## エージェントに頼む

通常どおりプロンプトで依頼します。

> PROJ-123 を読んで、直し方の案をコメントして

> 今の作業内容で PROJ に課題を起票して。親は PROJ-100 で

> PROJ-123 を「In Progress」に進めて、担当を自分にして

エージェントは主に次の操作を実行できます。

| 操作 | コマンド例 |
|---|---|
| 課題の参照・検索 | `jira issue view PROJ-1`、`jira issue list -p PROJ` |
| 課題の作成 | `jira issue create -p PROJ`（親指定は `-P PROJ-100`） |
| コメントの追加 | `jira issue comment add PROJ-1 "…"` |
| コメントの編集・削除 | `jira issue comment edit PROJ-1 10001 -b "…"`、`jira issue comment delete PROJ-1 10001` |
| ファイルの添付、添付の一覧、ダウンロード、削除 | `jira issue attachment add PROJ-1 shot.png`、`jira issue attachment list PROJ-1`、`jira issue attachment download PROJ-1 10010`、`jira issue attachment delete PROJ-1 10010` |
| ステータスの変更 | `jira issue move PROJ-1 "In Progress"` |
| 担当者の設定 | `jira issue assign PROJ-1 <ユーザー>` |

- **書き込みはユーザーの名前で記録されます。** 実行できる操作は、ユーザーの Jira アカウントに許可された範囲に限られます。
- **コメントや説明文は Markdown で記述できます。** 日本語の隣の `code` や **太字**、リスト、表も記述どおりに Jira に表示されます。
- **コメント ID**は `jira issue view PROJ-1 --raw` の `.fields.comment.comments[].id` で確認できます。
- **編集・削除できるコメントは制限されています。** エージェントには、そのセッション内で自身が投稿したコメントか、ユーザーが明示したコメントのみを編集・削除するよう指示が組み込まれています。
- **添付ファイルは課題に直接添付されます。** 画像は課題の添付ファイルとして追加され、コメントや説明文の本文には埋め込まれません。エージェントには、そのセッション内で自身が追加した添付か、ユーザーが明示した添付のみを削除するよう指示が組み込まれています。
- **親を指定して作成した課題は結果を確認してください。** 親を指定して課題を作成すると、Agent Fleet は親が送信されるよう調整しますが、対応できない場合（`-c` を指定した場合など）は `jira` が警告を出力します。警告が出た場合は作成された課題の親を確認してください。

## ボード・スプリント・エピックを使う

ボード、スプリント、エピックを扱う場合は、プロジェクトとボードを一度設定します。エージェントに依頼すると実行できます。

```sh
jira init --project PROJ --board "PROJ board"
```

- 正確なボード名は `jira board list -p PROJ` で確認できます。
- 設定をやり直す場合は `--force` を付けます。
- この設定を行わない場合でも、コマンドごとに `-p PROJ` を指定すれば課題の操作は行えます。

2 つ目のボードを使用する場合は、専用の設定ファイルを作成します。保存済みの接続が適用されるのは `~/.config/agent-fleet/jira/` 内の設定ファイルに限られます。

```sh
jira init -c ~/.config/agent-fleet/jira/other-board.yml --project PROJ --board "Other board"
jira -c ~/.config/agent-fleet/jira/other-board.yml sprint list
```

> [!NOTE]
> OAuth で接続している場合、テナントの Atlassian アプリに Jira Software のスコープが必要です。スコープが不足していると、設定 → 接続 →「Jira / Confluence」に「**ボード・スプリント・エピック: 利用できません。**」と表示され、関連コマンドおよび `jira init` が失敗します。テナント管理者に追加を依頼したあと、Jira を再接続してください。

## Atlassian の MCP ツールを使わせたいとき

エージェントは通常 `jira` を使用し、`jira` が対応していない操作に限って MCP ツールを使用します。MCP ツールを優先させたい場合は、**⚙設定** →「**エージェントへの指示**」に次のように記載します。

> Jira は `jira` CLI ではなく Atlassian MCP ツールを使うこと。

コネクタを持つエージェントはこの指示に従い、持たないエージェントは引き続き `jira` を使用します。MCP コネクタはエージェントごとに設定する必要があり、ログインが切れた場合はセッションを再起動する必要があります。

## 自分で使う

ターミナルからも同じコマンドを実行できます。

```sh
jira issue list -p PROJ
jira issue view PROJ-1 --comments 5
```

- `jira init` の実行時にトークンの入力を求められることはありません。
- `--debug` を付けた実行では保存済みの接続を使用しません（デバッグ出力に認証情報が出力されるのを防ぐためです）。

## トラブルシューティング

### 「the Jira connection is unusable」と出る

接続の有効期限が切れたか、取り消されています。**⚙設定** → 接続 →「**Jira / Confluence**」で Jira を再接続してください。

### 課題を作ったら終了コード 3 で終わった

課題自体は作成されており、説明文のみ設定に失敗しています。**課題を作り直さないでください。** 説明文は `jira issue edit PROJ-1 --no-input -b "…"` で設定します。`issue edit -b` が終了コード 3 で終了した場合も同様に、ほかの変更は適用されています。

### 書き込みが終了コード 124 で終わった

Jira からの応答がなくタイムアウトで中断されました。ターミナルを持たない実行環境（エージェントの実行など）では、書き込みは約 2 分で中断されます。課題やコメントがすでに作成されている可能性があるため、Jira 上で確認してから再実行してください。

- `issue create` の場合は、直近 15 分以内に同じ件名で作成した課題が「possible matches」として出力されます。
- 読み取りコマンドは通信断の際に自動で最大 2 回再試行されますが、書き込みコマンドは自動再試行されません。

### 「this config has no issue types」と出る

`jira issue create` に必要なプロジェクトの課題タイプを `jira` が取得できていません。一緒に出力される案内に従って `jira init` を実行してください。

### 担当者を指定するとプロジェクトを聞かれる

担当者の検索にはプロジェクトの指定が必要です。`-p PROJ` を付けるか、`jira init --project PROJ --board "PROJ board"` を実行してください。`jira issue assign PROJ-1 <ユーザー>` は課題キーからプロジェクトを補完します。

### ボード・スプリント・エピックが認可エラーになる

OAuth 接続に Jira Software のスコープがありません。[上記の注意事項](#ボードスプリントエピックを使う)のとおり、テナント管理者に設定を依頼してください。この状態では `jira` が出力するリンクもサイトではなく `api.atlassian.com` を指します。

### Jira Data Center を使う

設定画面からは接続できません。自身の `--server` を指定した `jira init`、自分で用意した設定ファイル、または `JIRA_API_TOKEN` で設定してください。その場合、`jira` は保存済みの接続を使用せず、ユーザー自身の設定で動作します。

## 関連

- [課題管理サービスを接続する](issue-tracker.ja.md)：Jira の接続と「課題管理」ビューの一覧
- [Confluence を使う](confluence.ja.md)：同じ接続での Confluence ページ操作
