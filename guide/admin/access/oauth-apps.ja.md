---
audience: "メンバーが GitHub・Bitbucket・Jira・Microsoft Teams を OAuth で接続できるようにしたいテナント管理者"
source_of_truth: "Console のテナント設定 >「連携 › 連携アプリの OAuth」"
---

# 連携に使う OAuth アプリを選ぶ

[English](oauth-apps.md) | 日本語

GitHub、Bitbucket、Jira について、メンバーが「**OAuth で接続**」を選んだときに使うアプリを設定します。OAuth を使う場合、メンバーがアクセストークンを発行する必要はありません。Microsoft Teams のアプリも、同じ画面で登録します。

## 設定の適用範囲

- GitHub に使用するアプリを選択します。Bitbucket、Jira、Microsoft Teams には個別のアプリを作成して登録します。
- 設定は承認不要で、保存後すぐに適用されます。メンバーが「**OAuth で接続**」から認可すると、Agent Fleet はトークンをそのメンバーのワークスペースに保存します。
- アプリが未登録の場合も、メンバーはトークンを貼り付けて接続できます。ただし Microsoft Teams には、トークンを貼り付ける方式がありません。
- 設定はプロバイダーとテナントの組み合わせごとに適用されます。接続時に利用できる操作は、アプリのスコープとプロバイダー側のメンバー権限で決まります。

## GitHub で使うアプリを選ぶ

**テナント設定 → 連携 → 連携アプリの OAuth**の GitHub のカードで、**メンバーが接続に使う GitHub のアプリ**を選びます。

![GitHub のカード。「メンバーが接続に使う GitHub のアプリ」に、組み込みの OAuth App・組み込みの GitHub App・自前のアプリ・使わないの 4 つの選択肢が並ぶ](../../assets/admin-oauth-github-ja-light.webp)

| 選択肢 | メンバーの操作 | 用途 |
|---|---|---|
| 組み込みの OAuth App | メンバーが 1 回認可します。トークンは `repo` と `workflow` のスコープで、メンバーがアクセス可能なすべてのリポジトリを読み書きできます。 | デプロイメントの最初のテナントでのデフォルトです。個人や小規模チームに適しています。 |
| 組み込みの GitHub App | メンバーがアカウントまたは組織にアプリをインストールし、リポジトリを選択して認可します。 | リポジトリごとに権限を制限する場合に使用します。組織へのインストールはオーナーのみ実行できます。 |
| 自前のアプリ | メンバーが登録済みの OAuth App または GitHub App 経由で接続します。 | 組織が管理するアプリを使用する場合に選択します。 |
| 「使わない」 | 「OAuth で接続」は表示されません。メンバーはアクセストークンを貼り付けて接続します。 | |

- 組み込みアプリの登録は不要です。GitHub のデバイスフローではクライアントシークレットを使用しません。トークンは該当メンバーのワークスペースにのみ保存され、ほかのメンバーは参照できません。
- デプロイメント管理者が組み込みアプリを無効にしている場合は、カードにその旨が表示されます。
- 「**デフォルトに戻す**」を選択すると、保存済みの選択が解除されます。

### 自前のアプリを使う

1. GitHub の組織にアプリを登録し、**Enable Device Flow**にチェックを入れます。保存にはデバイスフローの有効化が必要です。
2. **自前のアプリ**を選び、クライアント ID を入力します。
3. GitHub App のときは、**インストールページ（GitHub App のみ）** にアプリのページ（`https://github.com/apps/<アプリ名>`）を入れます。OAuth App なら空のままにします。
4. **保存**を押します。

- Agent Fleet は保存時に GitHub にアプリの種類を問い合わせ、「判別結果」に表示します。GitHub に接続できない場合はクライアント ID の形式から推定し、最初のメンバー接続時に確定します。
- GitHub App は、インストールされたリポジトリにのみアクセスできます。メンバーにはインストールページが案内されます。インストール先がない場合は、接続後に警告が表示されます。
- GitHub App では **Expire user authorization tokens**をオンのままにできます。Agent Fleet がクライアントシークレットなしでトークンを更新します。認可が取り消されたり、refresh token が約 6 か月間未使用で失効したメンバーには、接続し直すよう案内が出ます。

## Bitbucket と Jira のアプリを登録する

1. プロバイダー側で組織の OAuth アプリを作成します。登録ページはカードの「アプリの登録先:」に表示されます。
2. カードに出ている **コールバック URL**を、そのアプリに設定します。URL が完全に一致しない場合は、認可時にプロバイダーがエラーを返します。
3. client_id と client_secret をカードに貼ります。Bitbucket では Key と Secret と呼ばれています。
4. **保存**を押します。

- client_secret は保存時に暗号化され、二度と表示されません。あとで編集するとき、空のままにすれば保存済みの値を使います。変えるときだけ入れてください。
- **登録を削除**すると「OAuth で接続」が消えます。トークンで接続しているメンバーには影響しません。

### OAuth アプリ登録のトラブルシューティング

カードにデプロイメントの公開アドレスが未設定と表示された場合、コールバック URL を発行できません。カードに表示された項目を設定するよう、デプロイメント管理者に依頼してください。

Bitbucket または Jira のトークン交換に失敗すると、Control Plane は `oauth token exchange failed: provider=… tenant=…` で始まるログを 1 件出力します。ログには次のいずれかが続きます。

- ステータスとプロバイダーの `error` および `error_description` が記録されます。
- ステータスとレスポンス本文を読み取れなかった理由が記録されます。
- 通信エラーが記録されます。

該当ログをデプロイメント管理者に依頼してください。クライアントシークレットやコールバック URL の不一致など、通常は `error` で原因を確認できます。

### Bitbucket の権限

Bitbucket は認可 URL にスコープを載せないので、コンシューマの Permissions がそのまま全メンバーのトークンの権限になります。

| Permissions | 用途 |
|---|---|
| Account: Read、Repositories: Read と Write | clone と push |
| Pull requests: Read と Write | セッションの `bkt pr create`、コメント、課題管理の一覧 |
| Pipelines: Read | `bkt pipeline` とビルド結果 |
| Pipelines: Write | パイプラインの開始と停止もするとき |

- 足りないと、読み取りは通るのに、それらのコマンドが `403 Forbidden: Your credentials lack one or more required privilege scopes` で失敗します。
- あとから足したときは、接続済みのメンバーに Bitbucket を接続し直してもらいます。古い権限がトークンに残っているためです。

### Jira アプリの設定

Jira は Atlassian の 3LO アプリで、Bitbucket のコンシューマとは別に登録します。

- アプリを作るときの Access type は、Resource-level を勧めます。認可したサイト 1 つだけに権限が絞られます。
- Permissions に Jira API を足し、`read:jira-work`・`read:jira-user`・`write:jira-work` を許可します。`offline_access` は Agent Fleet が認可 URL に付けるので、個別の設定は不要です。
- **Distribution で Sharing を有効にします。** 有効にするまでアプリは「開発中」で、作った本人しか認可できません。

> [!WARNING]
> Sharing を有効にしないと、自分で試すと通るのに、ほかのメンバーは Atlassian の「You don't have access to this app」で止まります。
> この画面は認可より手前なので Agent Fleet には何も返らず、エラーも出ないまま接続されません。

- Sharing の有効化には Vendor name、Contact link、Privacy policy URL が必要です。これらは認可画面でメンバーに表示されます。個人名や私用のアドレスではなく、会社名と問い合わせ窓口を入れてください。
- Atlassian Marketplace には載りません。メンバーには「Atlassian の審査を受けていない」旨の注意が出ますが、自分で登録したアプリなら正常です。

### Jira のボード・スプリント・エピックを使えるようにする

Jira CLI でボード、スプリント、エピックを扱うには、Jira Software のスコープが必要です。Atlassian 側でスコープを付与してから、Agent Fleet で有効にします。

1. Developer Console で、アプリの **Permissions → Jira API → Configure → Granular scopes → Edit Scopes**を開き、下の 8 つを選びます。クラシックスコープはそのまま残します。
2. そのあとで、Jira のカードの「このアプリに Jira Software のスコープ（ボード・スプリント・エピック）も許可済み」にチェックを入れて **保存**を押します。
3. 接続済みのメンバーに、Jira を接続し直してもらいます。

| 画面での名前 | コード |
|---|---|
| View boards, backlogs, and related items | `read:board-scope:jira-software` |
| View sprints | `read:sprint:jira-software` |
| Update and delete sprints | `write:sprint:jira-software` |
| View epics and related issues | `read:epic:jira-software` |
| Update epics | `write:epic:jira-software` |
| View projects | `read:project:jira` |
| View issue details | `read:issue-details:jira` |
| View JQL | `read:jql:jira` |

- コード列でスコープを照合してください。View board configuration（`read:board-scope.admin:jira-software`）は一覧の最初の項目と名前が似ていますが、異なる権限を付与するため、この設定では不要です。
- 先にチェックを入れると、全メンバーが接続できなくなります。Atlassian が未付与のスコープを含む認可リクエストを拒否し、エラー画面には Agent Fleet に戻るリンクが表示されません。
- メンバーの Jira のカードに「ボード・スプリント・エピック: 利用できません」と出ていれば、そのメンバーはこれらのスコープなしで接続しています。

### Confluence を使えるようにする

メンバーのセッションの `confluence` は、Jira と同じ Atlassian の認可を使います。順番は Jira Software と同じです。

1. Developer Console で、アプリの **Permissions → Confluence API → Configure → Edit Scopes**を開き、下の 15 個を選びます。
2. そのあとで、Jira のカードの「このアプリに Confluence のスコープ（confluence CLI 用）も許可済み」にチェックを入れて **保存**を押します。
3. 接続済みのメンバーに、Jira を接続し直してもらいます。

| 種類 | スコープ |
|---|---|
| クラシック | `read:confluence-content.all`、`read:confluence-content.summary`、`read:confluence-space.summary`、`search:confluence`、`write:confluence-content`、`readonly:content.attachment:confluence`、`write:confluence-file` |
| 細粒度（granular） | `read:page:confluence`、`write:page:confluence`、`read:space:confluence`、`read:content.metadata:confluence`、`read:blogpost:confluence`、`read:folder:confluence`、`write:folder:confluence`、`read:hierarchical-content:confluence` |

- 細粒度のスコープは、Confluence Cloud の現行 API でページを操作するために必要です。未付与の場合は HTTP 401「scope does not match」になります。削除のスコープは求めないので、エージェントはページを削除できません。
- **Confluence を設定済みのアプリには、これらを要求するバージョンへ Agent Fleet を上げる前に、新しい細粒度スコープを足しておいてください。** 足さないと、Jira を接続・再接続するメンバーが Atlassian の同意画面で拒否されます。既存の接続は引き続き利用できます。
- メンバーが接続し直すまで、カードには「Confluence: 検索は使えますが…」と出て、ページの操作は 1 行の案内を出します。
- チェックを入れていないテナントでは、メンバーは引き続き Jira を利用できますが、`confluence` は利用できません。
- メンバーの Jira のカードに「Confluence: 利用できません」と出ていれば、そのメンバーはこれらのスコープなしで接続しています。

## Microsoft Teams のアプリを登録する

チャネルのメッセージを読むには管理者の同意が必要なため、Microsoft 365 の組織の管理者が作業します。

1. [Microsoft Entra 管理センター](https://entra.microsoft.com)で**アプリの登録**を開き、**この組織ディレクトリのみに含まれるアカウント**（シングルテナント）のアプリを作ります。
2. 種類が「Web」のリダイレクト URI に、Microsoft Teams のカードに出ているコールバック URL を、そのまま設定します。
3. **API のアクセス許可**で、次の Microsoft Graph の**委任されたアクセス許可**を追加し、**管理者の同意を与えます**を押します。
4. **証明書とシークレット**でクライアントシークレットを作り、その**値**（ID ではありません）を控えます。表示されるのは 1 回だけです。
5. カードの「**アプリケーション（クライアント）ID**」と「**ディレクトリ（テナント）ID**」にアプリの概要にある 2 つの ID、「**クライアント シークレット（値）**」にシークレットの値を入れて、「**保存**」を押します。

| アクセス許可 | 用途 |
|---|---|
| `Team.ReadBasic.All` | メンバーのチームの一覧 |
| `Channel.ReadBasic.All` | チームのチャネルの一覧 |
| `ChannelMessage.Read.All` | チャネルのメッセージと返信の読み取り |
| `ChannelMessage.Send` | 投稿と返信。投稿を許可する場合だけ追加します |
| `Files.ReadWrite.All` | 投稿へのファイルの添付。添付を許可する場合だけ追加します |
| `Chat.Read` | メンションの検索。検索を許可する場合だけ追加します |

- どれも委任されたアクセス許可なので、エージェントにできるのは、メンバー本人の Teams アカウントでできることまでです。チャットのアクセス許可を要求するのは、メンションの検索を許可した場合だけです。
- クライアントシークレットは、Entra で選んだ日に期限が切れます。その前に新しいシークレットを作り、カードに入れてください。期限が切れると、メンバーは新しく接続できず、接続済みのサインインも更新されなくなります。
- メンバーは [Microsoft Teams を使う](../../user/integrations/teams.ja.md) の手順で接続します。
- デプロイメントが外部への通信を制限している場合は、`graph.microsoft.com` を許可するよう、デプロイメント管理者に頼んでください（[外向きの通信を制御する](../../operate/secure/egress.ja.md)）。

### Teams への投稿を許可する

投稿についての 2 つの設定は、どちらもデフォルトでオフです。

| 設定 | 動作 |
|---|---|
| 「**メンバー本人としてチャネルに投稿することを許可する**」 | セッションが投稿を頼めるようになります。メンバーは Console で 1 件ごとに承認します。オンにする前に、アプリに `ChannelMessage.Send` を追加して同意を与えてください。接続済みのメンバーはサインインし直します |
| 「**定時実行が確認なしで投稿することを、メンバーが許可できるようにする**」 | メンバーが、スケジュール 1 つに、チャネルまたはスレッド 1 つへの自動投稿を許可できます。1 回の実行で投稿できる件数と、90 日以内の終了日を決めます。上の設定も必要です |

- 2 つ目の設定をオフにするか、アプリを削除・変更すると、メンバーが出した許可は削除されます。オンに戻しても元には戻りません。
- 監査ログには、カードへの回答と、カードなしの投稿が 1 件ずつ残ります。残るのは、誰が、どのツールで、どこに投稿したかで、文章は残りません。
- エージェントが読んだ内容に、投稿の文章が左右されることがあります。自動投稿では、送る前に文章を読む人はいません。メンバーのスケジュールが読むデータに、誰が書き込めるかを考えて決めてください。

> [!WARNING]
> これらの設定が守るのは、Agent Fleet のツールです。メンバーのワークスペースで意図的に作られたプログラムを動かせば、サインインの情報を取り出し、アプリに許可した操作を直接実行できます。投稿についてそれを受け入れられない場合は、投稿をオフのままにし、Entra でも `ChannelMessage.Send` を取り消してください。アプリのアクセス許可と、すでに与えた同意（**エンタープライズ アプリケーション** → 対象のアプリ → **アクセス許可**）の両方が対象です。発行済みのアクセストークンは、60〜90 分ほど使えることがあります。

### 投稿へのファイルの添付を許可する

「**投稿に、ワークスペースのファイルを添付することを許可する**」は、デフォルトでオフです。投稿の許可も必要です。

- ファイルはチャネルの「ファイル」に置かれ、投稿に添付されます。メンバーは承認の前に、カードでファイルを確認し、開けます。確認なしで投稿する定時実行は、ファイルを添付できません。
- Microsoft は、チャネルにファイルを置くために `Files.ReadWrite.All` を必須にしています。対象は、メンバー本人が SharePoint と OneDrive で開けるすべてのファイルで、変更と削除も含みます。Agent Fleet のツールが行うのは、ファイルの追加だけです。
- オンにする前に、アプリに `Files.ReadWrite.All` を追加して同意を与えてください。接続済みのメンバーはサインインし直します。
- 上の警告は、この設定にも当てはまります。メンバーのワークスペースで意図的に作られたプログラムを動かせば、サインインの情報を使って、それらのファイルを読み取り・変更・削除できます。それを受け入れられない場合は、オフのままにしてください。あとからオフにする場合は、Entra でも `Files.ReadWrite.All` を取り消してください。

### メンションの検索を許可する

「**自分宛てのメンションを、チャネルから検索することを許可する**」は、デフォルトでオフです。オフのままでも、チャネルやスレッドを指定して読んでもらうことはできます。

- Microsoft は、チャネルだけを探す場合も、メッセージの検索に `Chat.Read` を必須にしています。対象はメンバー本人が参加しているチャットで、ほかの人が書いた内容も含みます。本人が参加していないチャットは読めません。
- Agent Fleet が渡すのは、チャネルでのメンションだけです。チャットでのメンションは件数だけを数え、内容はセッションに渡しません。
- オンにする前に、アプリに `Chat.Read` を追加して同意を与えてください。接続済みのメンバーはサインインし直します。
- 上の警告は、この設定にも当てはまります。メンバーのワークスペースで意図的に作られたプログラムを動かせば、サインインの情報を使って、そのメンバーのチャットを読めます。それを受け入れられない場合は、オフのままにしてください。あとからオフにする場合は、Entra でも `Chat.Read` を取り消してください。

## 関連

- [Git のサービスを接続する](../../user/code/connect-git.ja.md)
- [課題管理サービスを接続する](../../user/integrations/issue-tracker.ja.md)
- [Jira を使う](../../user/integrations/jira.ja.md)
- [Confluence を使う](../../user/integrations/confluence.ja.md)
- [Microsoft Teams を使う](../../user/integrations/teams.ja.md)
