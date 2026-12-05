---
audience: "エージェントに GitHub のプルリクエストを扱ってもらいたい人"
source_of_truth: "セッションの gh コマンド（Agent Fleet のラッパー）と、Console の設定 >「Git ホスティング」"
---

# GitHub の CLI を使う

[English](github-cli.md) | 日本語

GitHub を接続しておくと、エージェントが `gh`（[GitHub CLI](https://cli.github.com/)）を使用してプルリクエストの作成、参照、コメント、および CI の確認を行えます。セッション内で `gh auth login` を実行する必要はありません。

`gh` は呼び出しのたびに保存済みの接続を読み取ります。有効期限のあるトークンは git と同様に利用時に更新され、権限が不足している場合、エージェントはその旨を報告して停止します。エージェントは初期状態で `gh` の使い方を認識しているため、コマンドを教える必要はありません。

## 前提条件

**⚙設定** →「**Git ホスティング**」で GitHub（github.com）を接続します。git の clone や push と共通の接続です。手順は [Git のサービスを接続する](../code/connect-git.ja.md#github-を接続する)を参照してください。

- GitHub Enterprise は設定画面から接続できないため、[自分の設定で使う](#自分の設定で使う)の手順で設定します。

## エージェントに頼む

通常どおりプロンプトで依頼します。

> この変更でプルリクエストを作って。説明は日本語で

> PR 123 のレビューコメントを読んで、直して push して

> main の CI が落ちている理由を調べて

エージェントは主に次の操作を実行できます。

| 操作 | コマンド例 |
|---|---|
| プルリクエストの作成 | `gh pr create` |
| プルリクエストの一覧と参照 | `gh pr list`、`gh pr view 123` |
| コメントの参照 | `gh pr view 123 --comments` |
| CI の確認 | `gh run list`、`gh pr checks 123` |
| そのほかの API 呼び出し | `gh api …` |

- **書き込みはユーザーの名前で記録されます。** 実行できる操作は、ユーザーのアカウントと接続に許可された範囲に限られます。

## プルリクエストの説明を直す

テナントが組み込みの GitHub OAuth アプリで接続している場合、トークンのスコープは `repo` と `workflow` のみです。このトークンでは、個人リポジトリであっても `gh pr edit` が次のエラーで失敗することがあります。

```text
GraphQL: … The 'login' field requires one of the following scopes: ['read:org']
```

エージェントにはこの場合に REST API で更新するよう指示が組み込まれています。自身で修正する場合も同じコマンドを使用します。

```sh
gh api -X PATCH repos/<owner>/<repo>/pulls/<N> -F body=@<ファイル>
gh api -X PATCH repos/<owner>/<repo>/pulls/<N> -f title="新しいタイトル"
```

- エラーメッセージ内のリンク（トークン設定ページ）は、この OAuth トークンには該当しません。
- `read:org` スコープを付与したアクセストークンを自身で登録している場合、このエラーは発生しません。
- `gh pr edit` は、チームのレビュアーを参照できない場合など、別の理由で失敗することもあります。

## 自分の設定で使う

自身で環境変数や認証を設定している場合、`gh` はそちらを優先します。

| 設定条件 | 動作 |
|---|---|
| `GH_TOKEN` または `GITHUB_TOKEN` を設定している場合 | `gh` はそのトークンを使用し、Agent Fleet の接続は使用しません。 |
| GitHub Enterprise ホストに対して `gh auth login` を実行している場合 | そのホストでは `gh auth login` で認証したアカウントが使用されます。 |

- github.com に対して `gh auth login` を実行していても、Console で GitHub を接続している場合は接続のトークンが使用されます。

## トラブルシューティング

### `gh` がログインしていないと表示される

接続が存在しないか、利用できなくなっています。**⚙設定** →「**Git ホスティング**」で GitHub のカードが「**接続済み**」になっているか確認してください。

- カードに「GitHub の接続を更新できませんでした。…」と表示されている場合は、切断してから再接続してください。
- `GH_TOKEN` または `GITHUB_TOKEN` が設定されたままだと、Agent Fleet の接続は使用されません。

## 関連

- [Bitbucket の CLI を使う](bitbucket-cli.ja.md)：Bitbucket Cloud での同様の操作
- [Git のサービスを接続する](../code/connect-git.ja.md)：GitHub の接続、clone、push
- [課題管理サービスを接続する](issue-tracker.ja.md)：プルリクエストや Issue を「課題管理」ビューに表示する
- [コマンド](../../ref/cli/README.ja.md#サインイン済みの-cli)：接続を使用する CLI の一覧
