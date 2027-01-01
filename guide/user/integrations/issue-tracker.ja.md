---
audience: "Jira の課題や GitHub の Issue から作業を始めたい人"
source_of_truth: "Console の設定 > 接続 >「Jira / Confluence」と、「課題管理」ビューの「保存したクエリ」"
---

# 課題管理サービスを接続する

[English](issue-tracker.md) | 日本語

Jira を接続してクエリを保存すると、左ペインの「**課題管理**」ビューに課題やプルリクエストが一覧表示され、項目から直接セッションを開始できます。同じ接続を使用して、エージェントが `jira` と `confluence` の CLI を利用できるようになります。

一覧の取得は Agent Fleet が実行します。エージェントが一覧を直接参照することはありません。

| 取得元 | 接続設定の場所 |
|---|---|
| Jira | **⚙設定** → 接続 →「**Jira / Confluence**」 |
| GitHub の Issue とプルリクエスト | **⚙設定** → 接続 →「**GitHub**」の GitHub 接続を共用します。 |
| Bitbucket のプルリクエスト | **⚙設定** → 接続 →「**Bitbucket**」の Bitbucket 接続を共用します。 |
| GitLab の Issue とマージリクエスト、Gitea / Forgejo の Issue とプルリクエスト | **⚙設定** → 接続 →「**GitLab / Gitea / Forgejo**」の各サーバーの接続を共用します（[GitLab・Gitea・Forgejo を接続する](../code/connect-git.ja.md#gitlabgiteaforgejo-を接続する)）。Gitea / Forgejo では、トークンに `read:issue` も必要です。 |

## Jira を接続する

**⚙設定** → 接続 →「**Jira / Confluence**」を開きます。ワークスペースが停止している場合は、先に「**ワークスペースを起動**」を押します（接続情報はワークスペース内に保存されます）。

![設定の Jira / Confluence のページ。Jira は未接続で、「つなぎ方」に「OAuth で接続」と「API トークンで接続」のボタンがある](../../assets/tracker-settings-ja-light.webp)

接続方法は 2 種類あります。

| ボタン | 操作内容 |
|---|---|
| OAuth で接続 | 別のタブで Atlassian の承認画面が開きます。承認すると、カードが**接続済み**に変わります。 |
| API トークンで接続 | サイトの URL（`https://….atlassian.net`）、Atlassian アカウントのメールアドレス、API トークンを入力して「**接続**」を押します。 |

- API トークンは、Atlassian のアカウント設定で「Create API token」から発行します。「Create API token with scopes」で作成したトークンは「Jira rejected the credentials」で拒否されます（Agent Fleet はサイトの URL に接続しますが、サイトの URL は classic トークンのみ受け付けます）。
- 「**OAuth で接続**」が押せない場合は、テナントに Jira の OAuth アプリが登録されていません。テナント管理者に登録を依頼するか、API トークンで接続してください。
- 1 回の承認で複数のサイトにアクセスできる場合は、「**この接続の設定**」の「**対象のサイト**」から課題を取得するサイトを選択します。
- 接続を解除する場合は、カードの「**切断**」を押します。保存された認証情報はワークスペースから削除されます。

### カードに注意が出たとき

OAuth 接続では、Atlassian アプリに許可されたスコープに応じてカードに警告が表示されることがあります。いずれもテナント管理者がアプリ設定を修正したあと、**Jira を再接続**すると解消します。

| カードの表示 | 利用できない操作 |
|---|---|
| ボード・スプリント・エピック: 利用できません。 | `jira` のボード、スプリント、エピックのコマンドと `jira init` |
| Confluence: 利用できません。 | `confluence` のすべてのコマンド |
| Confluence: 検索は使えますが… | `confluence` の `info`、`create-child`、`copy-tree` などのページ操作 |

テナント管理者の設定手順は [連携に使う OAuth アプリを選ぶ](../../admin/access/oauth-apps.ja.md#bitbucket-と-jira-のアプリを登録する)を参照してください。

## 一覧に出すものを決める

「**課題管理**」ビューの見出しにある「**保存したクエリ**」を押し、「**クエリを追加**」から取得元、表示名、検索クエリを入力します。

- **クエリを保存するまでデータは取得されません。** 一覧に表示されるのはクエリに一致した項目のみで、全件が取り込まれるわけではありません。
- 検索クエリは各取得元の構文をそのまま記述します。

| 取得元 | 構文 | 入力例 |
|---|---|---|
| Jira | JQL | `assignee = currentUser() AND statusCategory != Done` |
| GitHub | GitHub 検索構文 | `is:open (is:issue OR is:pull-request) involves:@me` |
| Bitbucket | 接続済みリポジトリの選択または手入力 | 「何を出すか」で「レビュー待ち」などを選び、対象リポジトリ（自身が作成した PR の場合はワークスペース）を選択します。 |
| GitLab、Gitea / Forgejo | 接続済みサーバーの選択または手入力 | 「何を出すか」で「自分の Issue」「レビュー待ち」など出したいものにチェックを入れます。サーバーを複数接続している場合はサーバーを、「リポジトリの…」ではリポジトリも選択します。 |

### GitHub のクエリのコツ

- `assignee:@me` だけではプルリクエストが表示されません。GitHub ではプルリクエストの作成者が自動的に担当者にならないためです。
- 種別（`is:issue` または `is:pull-request`）を必ず指定してください。指定がないと検索が拒否されるアカウントがあります。
- デフォルトの `involves:@me` は、自身が作成、担当、メンション、コメントした項目を対象とします。**自身へのレビュー依頼は含まれない**ため、`is:open review-requested:@me` を別のクエリとして追加してください。両方に一致した項目は 1 つの項目に統合されます。

### GitLab や Gitea / Forgejo のクエリを自分で書く

選択肢にない絞り込みを使うには「**クエリを自分で書く**」を押します。クエリは、サーバー、一覧の種類、`?` に続く絞り込みの順に書きます。

| クエリ | 一覧に出るもの |
|---|---|
| `gitlab.com issues?scope=assigned_to_me&labels=bug` | 自分が担当で `bug` ラベルの付いた、GitLab の open な Issue |
| `gitlab.com/acme/web merge_requests?target_branch=main` | 1 つのプロジェクトの、`main` に向けた open なマージリクエスト |
| `git.example.com pulls?review_requested=true` | 自分のレビューを待っている Gitea / Forgejo のプルリクエスト |
| `git.example.com/acme/web issues?labels=bug&assigned_by=@me` | 1 つのリポジトリで、自分が担当で `bug` ラベルの付いた open な Issue |

- 絞り込みの名前は、サーバー自身の API と同じです。Agent Fleet が知らない名前は拒否され、使える名前の一覧が表示されます。
- `state` を書かなければ open な項目だけが出ます（`state=all`・`state=closed`、GitLab のマージリクエストでは `state=merged` も指定できます）。
- GitLab のサーバー全体では、`scope=assigned_to_me` か `scope=all` を付けないと、自分が作成した項目だけになります。GitLab.com は Issue の `scope=all` を受け付けないため（マージリクエストは可）、代わりにプロジェクトを指定してください。
- Gitea / Forgejo のラベル名とマイルストーン名は、大文字と小文字が区別されます。
- リポジトリの名前や場所が変わった場合は、新しいパスでクエリを保存し直してください。
- `@me` は接続したときのアカウント名です。サーバー側でアカウント名を変えた場合は、接続し直してください。

### ブランチ名を決める

「保存したクエリ」の「**ブランチ名テンプレート**」で、課題一覧から開始したセッションのブランチ名規則を設定できます。

- 空欄の場合は `{prefix}{ref}-{slug}` になります（`feature/45-empty-list`、`fix/PROJ-123` など）。
- 使用できるプレースホルダは `{ref}`、`{num}`、`{key}`、`{project}`、`{type}`、`{prefix}`、`{slug}` です。フィールドの下に生成例のプレビューが表示されます。
- リポジトリに独自の規則（git-flow など）がある場合は、そちらが優先されます。

## 一覧からセッションを始める

GitLab や Gitea / Forgejo の項目からセッションを開始するには、その項目のリポジトリをワークスペースにクローンしておきます（[GitLab、Gitea、Forgejo の項目](../sessions/from-issues.ja.md#gitlabgiteaforgejo-の項目)）。

一覧の見方と項目からセッションを開始する手順は [Issue やチケットから始める](../sessions/from-issues.ja.md)を参照してください。最初のプロンプトには課題のキー、タイトル、URL が含まれ、エージェントは本文とコメントを `jira`、`gh`、`bkt`、`glab`、`tea` で読み取ります。

## トラブルシューティング

### 一覧に何も表示されない

- クエリが保存されているか確認してください。保存するまでデータは取得されません。
- 「…の取得に失敗しました」と表示される場合は、クエリの構文を確認してください。GitHub、GitLab、Gitea / Forgejo のクエリが拒否された場合は、その理由が表示されます。
- Gitea / Forgejo で `read:issue` が必要と表示された場合は、そのスコープを付けたトークンを作り、サーバーを接続し直してください。プルリクエストの一覧にも必要です。

### 「OAuth で接続」を押しても接続済みにならない

- 別タブで開いた Atlassian の画面で承認を完了したか確認してください。約 5 分経過しても変化がない場合、「承認を確認できませんでした。もう一度お試しください。」と表示されます。
- 接続はボタンを押した本人の Console でのみ完了します。Console に別アカウントでサインインしている場合や、Console のサインインが切れている場合は保存されません。本人としてサインインし直してから再接続してください。

## 関連

- [Jira を使う](jira.ja.md)：エージェントに Jira の課題を扱わせる
- [Confluence を使う](confluence.ja.md)：エージェントに Confluence のページを扱わせる
- [Issue やチケットから始める](../sessions/from-issues.ja.md)：一覧の見方とセッション開始手順
