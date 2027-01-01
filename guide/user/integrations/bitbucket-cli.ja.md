---
audience: "エージェントに Bitbucket のプルリクエストやパイプラインを扱ってもらいたい人"
source_of_truth: "セッションの bkt コマンド（Agent Fleet のラッパー）と、Console の設定 > 接続 >「Bitbucket」"
---

# Bitbucket の CLI を使う

[English](bitbucket-cli.md) | 日本語

Bitbucket Cloud を接続しておくと、エージェントが `bkt`（[Bitbucket CLI](https://github.com/avivsinai/bitbucket-cli)）を使用してプルリクエストの作成、参照、コメント、およびパイプラインの確認を行えます。セッション内で `bkt auth login` を実行する必要はありません。

`bkt` は呼び出しのたびに保存済みの接続を読み取ります。有効期限のあるトークンは git と同様に利用時に更新され、権限が不足している場合、エージェントはその旨を報告して停止します。エージェントは初期状態で `bkt` の使い方を認識しているため、コマンドを教える必要はありません。

## 前提条件

**⚙設定** → 接続 →「**Bitbucket**」で Bitbucket Cloud（bitbucket.org）を接続します。git の clone や push と共通の接続です。手順は [Git のサービスを接続する](../code/connect-git.ja.md#bitbucket-を接続する)を参照してください。

- Bitbucket Data Center は設定画面から接続できないため、[自分の設定で使う](#自分の設定で使う)の手順で設定します。
- 「**アプリトークンで接続**」を使用する場合は、`bkt` が必要とするスコープもトークンに付与しておきます（[スコープ](#スコープ)）。

## エージェントに頼む

通常どおりプロンプトで依頼します。

> この変更でプルリクエストを作って。説明は日本語で

> PR 123 のレビューコメントを読んで、直して push して

> main のパイプラインが落ちている理由を調べて

エージェントは主に次の操作を実行できます。

| 操作 | コマンド例 |
|---|---|
| プルリクエストの作成 | `bkt pr create` |
| プルリクエストの一覧と参照 | `bkt pr list`、`bkt pr view 123` |
| コメントの参照 | `bkt pr comments 123` |
| プルリクエストのマージ（指示した場合） | `bkt pr merge 123`（`--close-source=false` を指定しない限りソースブランチを閉じます） |
| パイプラインの確認 | `bkt pipeline` |

- **書き込みはユーザーの名前で記録されます。** 実行できる操作は、ユーザーのアカウントと接続に許可された範囲に限られます。
- **エージェントは MCP サーバーより `bkt` を優先します。** CLI は呼び出しのたびに接続を読み取るため、ログイン切れによってセッションを再起動する必要がありません。

## スコープ

`bkt` は接続に付与された権限の範囲内でのみ動作します。接続自体に必要な権限（OAuth の場合は Account: Read と Repositories: Read/Write、API トークンの場合は `read:account`、`read:workspace:bitbucket`、`read:repository:bitbucket`）だけでは、プルリクエストやパイプラインは操作できません。

| 操作 | OAuth で接続した場合 | API トークンで接続した場合 |
|---|---|---|
| プルリクエスト（作成、コメント、マージ） | Pull requests: Read and Write | `read:pullrequest:bitbucket`、`write:pullrequest:bitbucket` |
| パイプラインの参照 | Pipelines: Read | `read:pipeline:bitbucket` |
| パイプラインの開始と停止 | Pipelines: Write | `write:pipeline:bitbucket` |

- **OAuth の権限はテナント管理者が設定します。** Bitbucket の OAuth コンシューマーに権限を追加したあと、Bitbucket を再接続すると新しい権限が反映されます。
- **API トークンのスコープはトークン作成時に付与します。** write は read を含みません。権限が不足している場合は、必要なスコープを付けた新しいトークンを貼り直してください。
- 同じ権限があれば、「課題管理」の詳細から Bitbucket のプルリクエストに「**作業の報告をコメントする**」ボタンが表示されます。このボタンは、接続にプルリクエストの書き込み権限があると確認できている場合のみ表示されます。
- マージには、ユーザーのアカウントがマージ先ブランチへマージする権限も必要です。同じ権限があれば、詳細画面から Bitbucket のプルリクエストを「**マージ**」できます（[マージする](../sessions/from-issues.ja.md#マージする)）。

## 自分の設定で使う

自身で設定ファイルや環境変数を構成している場合、`bkt` はそちらを使用します。

| 設定条件 | 動作 |
|---|---|
| `bkt auth login` を実行済み、または `BKT_HOST`・`BKT_TOKEN` を設定している場合 | `bkt` はユーザー自身の設定を使用し、Agent Fleet の接続は使用しません。 |

- `bkt` の設定は、Data Center のホスト向けに設定したつもりでも bitbucket.org にも適用されます。bitbucket.org で Agent Fleet の接続を使用する場合は、設定ファイル（`~/.config/bkt/config.yml`）を削除してください。

## トラブルシューティング

### `bkt` が「lacks a scope for this command」と出力する

接続にそのコマンドを実行する権限がありません。エラーメッセージに不足している権限名が表示されます。

- **OAuth 接続の場合**：テナント管理者に権限の追加を依頼し、**⚙設定** → 接続 →「**Bitbucket**」で Bitbucket を再接続します。
- **API トークン接続の場合**：必要なスコープを付けた新しいトークンを作成し、貼り直します。

別の認証情報でやり直しても解決しません。プルリクエストのスコープがないトークンでは、リポジトリの一覧は取得できても `bkt pr list` が `403 Forbidden` になります。

### `bkt` がログインしていないと表示する

接続が存在しないか、利用できなくなっています。**⚙設定** → 接続 →「**Bitbucket**」で Bitbucket のカードが「**接続済み**」になっているか確認してください。

- メールアドレスではないユーザー名（従来のアプリパスワード）で接続している場合は、git は動作しても `bkt` は動作しません。「**アプリトークンで接続**」で再接続してください。
- [自分の設定](#自分の設定で使う)が残っている間は、Agent Fleet の接続は使用されません。

### 「作業の報告をコメントする」が表示されない

接続にプルリクエストの書き込み権限があることを確認できていません。[スコープ](#スコープ)に従って権限を追加し、Bitbucket を再接続してください。なお、Bitbucket の課題（issue）は一覧に表示されないため、コメントできるのはプルリクエストのみです。

## 関連

- [GitHub の CLI を使う](github-cli.ja.md)：GitHub での同様の操作
- [Git のサービスを接続する](../code/connect-git.ja.md)：Bitbucket の接続、clone、push
- [課題管理サービスを接続する](issue-tracker.ja.md)：プルリクエストを「課題管理」ビューに表示する
- [コマンド](../../ref/cli/README.ja.md#cli-の認証)：接続を使用する CLI の一覧
