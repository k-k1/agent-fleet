# 0154. Microsoft Teams: 本人として動く組み込み MCP サーバー。投稿は本人が確認した内容だけ

[English](0154-microsoft-teams.md) | 日本語

- 状態: **提案中**（2026-12-21）
- Follow-ups: #6766
- 関連: [0061](0061-work-item-inbox.ja.md)（メンバーのトークンは本人のワークスペースに置く） /
  [0052](0052-tenant-git-oauth.ja.md)（テナント自身の OAuth アプリ） /
  [0031](0031-mcp-registry.ja.md)（レジストリの組み込みサーバー） /
  [0113](0113-member-origin-mark.ja.md)（リクエストが本人から来たことの証明） /
  [0119](0119-mcp-client-oauth.ja.md)（登録した MCP サーバーの OAuth） /
  [0122](0122-egress-gateway.ja.md)（外向き通信の許可リスト） /
  [0146](0146-google-workspace-mcp.ja.md)（確認カード）

## 背景

要望は、セッションから Teams のスレッドを読み、要約し、投稿や返信をすること。既存のチャット連携は
Discord と Slack である。

チャネルのスレッドについて Microsoft Graph `v1.0` が提供するもの（Microsoft の資料、2026-12-21 に確認）:

| 操作 | 委任権限 | 管理者の同意 |
|---|---|---|
| チャネルのメッセージと返信を読む | `ChannelMessage.Read.All` | 必要 |
| メッセージを投稿する、返信する | `ChannelMessage.Send` | 不要 |
| 本人のチームの一覧、チャネルの一覧 | `Team.ReadBasic.All`、`Channel.ReadBasic.All` | 不要 |

- チャネルのメッセージ API は個人用 Microsoft アカウントに対応していない。
- アプリケーション権限での投稿はメッセージの移行用（`Teamwork.Migrate.All`）だけなので、通常の投稿は
  サインインした人として行う。
- 返信は 1 ページ最大 50 件で返る。
- メッセージ検索はチャネルに加えて本人のチャットも対象にし、チャネルに絞る方法は資料に無い。必要な権限は
  Microsoft のページ同士で食い違う。検索の概要は `ChannelMessage.Read.All` を `Chat.Read` と並べて挙げ、
  API のページは挙げていない。
- Entra は更新トークンを使っても失効させない。更新トークンが返るのは `offline_access` を要求したときだけ。
  Web アプリはコードの交換と更新にクライアントシークレットが要る。

Agent Fleet に既にあるもの:

- **自分で提供する組み込み MCP サーバー。** `mcp-run zabbix` は `workspace-agent` のバイナリ内で stdio に応答し、
  Zabbix を接続したメンバーにだけ渡る。
- **テナント自身のアプリによるメンバーのサインイン。** Jira では Control Plane がクライアントシークレットと
  コールバックを持ち、メンバーのトークンは本人のワークスペースに置く。
- **人にしか答えられない確認。** ADR 0146 のカードは、Control Plane が本人のものとして署名したリクエストだけを
  受け付ける経路で答える。保留中の呼び出しの一覧は Agent のプロセス内にあり、現在そこに登録するのは
  HTTP の中継だけである。

Microsoft のリモート MCP サーバーである Work IQ は、認可サーバーとして
`https://login.microsoftonline.com/organizations/v2.0` を案内する。そのメタデータの issuer は
`https://login.microsoftonline.com/{tenantid}/v2.0` で、ADR 0119 の検出はこの不一致を拒否する
（2026-12-21 に認証なしで実測）。

## 決定

### 1. 組み込みサーバー `mcp-run teams`

Teams は Zabbix と同じ組み込みとする。`workspace-agent` 内の stdio MCP サーバーで、レジストリに載り、接続した
メンバーのセッションとアシスタントに渡る。要約はモデルが行い、サーバーは取得と投稿だけを行う。

### 2. チャネルのスレッドだけ

初版はチャネルのメッセージを読み書きする。`Chat.*` と `ChatMessage.*` の権限は決して要求しない。セッションが何を
求めても、ダイレクトメッセージとグループチャットには届かない。

| ツール | 内容 |
|---|---|
| `list_teams`、`list_channels` | 宛先を名前で探す |
| `list_messages` | 1 つのチャネルの最近のスレッド |
| `get_thread` | 親メッセージと返信。Teams のリンクか ID で指定する |
| `post_message`、`reply_to_thread` | 決定 5 |

- `get_thread` は全ページをたどる。サイズの上限で止めたときは、そのことと返した返信の件数を伝える。最後の返信を
  落とした要約は、覆った決定をそのまま報告しうるため。
- 返信へのリンクは親メッセージに解決する（`parentMessageId`）。
- 各メッセージに自身のリンクを付け、要約が根拠を示せるようにする。
- **検索は実測を待つ。** `ChannelMessage.Read.All` だけで動き、チャットのメッセージを返さないことを実際のテナントで
  確かめられた場合だけ加える。そうでなければ作らない。

### 3. テナントが Entra アプリを登録し、投稿の可否を選ぶ

アプリはシングルテナントの Web 型とする。テナントの Jira アプリと同じように保存し、Entra のディレクトリ ID を
加える。サインイン先は `common` ではなく、そのディレクトリのエンドポイントにする。投稿は任意の権限グループで、
既定はオフ。オフのときは `ChannelMessage.Send` を要求せず、投稿のツールも一覧に出さない。

### 4. メンバーがサインインし、トークンは本人のワークスペースに置く

流れは Jira と同じである。Control Plane が開始し、コールバックを受け、コードを交換し、トークンを保存せずに Agent へ
渡す。Agent は Control Plane を通して更新し、クライアントシークレットは Control Plane が付ける。チームとチャネルへの
アクセスは Graph が本人の権限で判定し、Agent Fleet が独自に広げることはない。接続を解除すると保存したトークンを
削除する。Entra 側の同意は取り消されず、ガイドにそう書く。

### 5. 本人が確認したあと、Agent が投稿する

`mcp-run teams` は投稿できない。呼び出しを Agent のプロセスに渡し、Agent が次を行う。

1. チームとチャネルの名前、返信なら親メッセージを、呼び出しの引数からではなく自分で Graph から読む。
2. 呼び出しを ADR 0146 の一覧に保留し、Console が宛先と本文をそのまま表示する。
3. 承認されたら、その同じ本文を 1 回だけ送る。

- 拒否、カードを閉じる、時間切れ、承認の前に CLI が諦めた場合は、何も投稿しない。
- 「常に許可」は設けない。どの権限モードでも、投稿ごとに確認する。
- 確認を求めるのは CLI ではなく Agent なので、CLI の elicitation 対応に依存しない。ADR 0146 の実測では Codex は
  対応していなかった。
- 本文はプレーンテキストで送り、メンションと添付は付けない。
- 結果が分からない送信は繰り返さない。投稿された可能性があることを返し、先にスレッドを読むようエージェントに
  伝える。
- 時間の上限は各 CLI のツール呼び出しの上限に収める。Codex は定義で変えない限り 300 秒で打ち切る。ほかの種別は
  この部分を作るときに測る。

### 6. 監査には行為を残し、本文は残さない

確認すると ADR 0146 の監査行を書く。誰が、どのサーバーの、どのツールに、どう答えたか、そして Agent が検証できた
場合はセッションを残す。Teams ではチームとチャネルの ID、投稿後はメッセージの ID も加える。メッセージの本文は
決して残さない。読み取りは、ほかの組み込みと同じく 1 件ごとには監査しない。

### 7. 外向き通信の許可リストは既定では広げない

ワークスペースには `graph.microsoft.com` が要る。このホストはファイルのアップロードも受け付け、既定のリストは汎用の
アップロード先を管理者の判断に任せている。外向き通信のゲートウェイに拒否されたときは、接続画面がホスト名を示す。
トークンの交換は Control Plane で行うので、ワークスペースに `login.microsoftonline.com` は要らない。

## 受け入れる限界

- **確認が守るのはツールであり、トークンではない。** セッションは Agent と同じユーザーで動くので、保存先から
  トークンを取り出したプロセスは、カードを通さずに Graph を呼びうる。これを受け入れられない管理者は投稿をオフの
  ままにする。その場合、どのトークンも `ChannelMessage.Send` では投稿できない。
- **スレッドの内容は信頼できない入力である。** メッセージにはエージェント向けの指示を仕込める。確認が及ぶのは
  Teams への投稿であり、読んだ内容を使ってエージェントが別の場所で行うことには及ばない。
- **読んだ内容はセッションの記録に残る。** 同じ論点が Google Workspace でも未決である（#5177）。

## 却下した案

- **Work IQ。** 上のとおり検出で拒否される。Copilot の従量課金と管理者の設定が要り、Teams よりはるかに広い範囲に
  届く。
- **第三者がホストする Teams の MCP。** 組織のメッセージが別の会社を経由する。
- **別に運用する MCP サーバー。** 動かすサービスと、トークンを持つ場所が 1 つずつ増える。
- **Agent Fleet が所有する Entra アプリ。** すべての顧客のメッセージに対して同意と発行元が 1 つになる。ADR 0146 が
  Google について却下したのと同じ理由による。
- **アプリケーション権限またはボット。** ボットは自分の名義で投稿し、公開エンドポイントが要る。メンションに反応する
  ための方法であり、別の機能である。
- **CLI に確認を求めさせる。** 対応は種別ごとに違い、確認を省くモードでは誰にも尋ねない。

## 影響

- **Control Plane:** テナントの OAuth アプリに 4 つ目のプロバイダー、ディレクトリ ID のためのマイグレーション、
  サインイン・コールバック・更新の経路、監査項目の追加。
- **Agent:** 接続、Graph クライアント、stdio サーバー、保留一覧への 2 つ目の入口。現在の経路は中継の HTTP 呼び出し
  向けに書かれている。
- **Console:** テナントのアプリのフォーム、メンバーの接続、引数の表ではなく宛先とメッセージを見せるカード。
- **検証:** 開発は偽の Graph サーバーに対して行う。実機確認には Teams と管理者のいる Microsoft 365 テナントが要り、
  法人向けプランの 1 か月の試用で足りる。返信の件数が Teams と一致すること、返信が親メッセージの下に入ること、
  決定 2 の検索の疑問を確かめる。

## 出典

Microsoft Learn、2026-12-21 に確認:

- [権限のリファレンス](https://learn.microsoft.com/en-us/graph/permissions-reference)
- [返信の一覧](https://learn.microsoft.com/en-us/graph/api/chatmessage-list-replies?view=graph-rest-1.0)、
  [メッセージの投稿](https://learn.microsoft.com/en-us/graph/api/channel-post-messages?view=graph-rest-1.0)、
  [返信](https://learn.microsoft.com/en-us/graph/api/chatmessage-post-replies?view=graph-rest-1.0)
- [検索の概要](https://learn.microsoft.com/en-us/graph/api/resources/search-api-overview?view=graph-rest-1.0)、
  [検索クエリ](https://learn.microsoft.com/en-us/graph/api/search-query?view=graph-rest-1.0)、
  [Teams メッセージの検索](https://learn.microsoft.com/en-us/graph/search-concept-chat-messages)
- [ディープリンク](https://learn.microsoft.com/en-us/microsoftteams/platform/concepts/build-and-test/deep-link-teams)
- [認可コードフロー](https://learn.microsoft.com/en-us/entra/identity-platform/v2-oauth2-auth-code-flow)、
  [更新トークン](https://learn.microsoft.com/en-us/entra/identity-platform/refresh-tokens)
