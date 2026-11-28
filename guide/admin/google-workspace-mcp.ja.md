---
audience: "Google Workspace をメンバーに配り、AI ツールに関する Google の規約を満たす必要があるテナント管理者"
source_of_truth: "Google の Workspace AI ツール追加規約と Google の Workspace MCP 設定ページ（現行の文面）、Console のテナント設定「運用」→「MCP 配布」→「Google Workspace プリセット」"
---

# Google Workspace をエージェントに使わせる：Google があなたに求めること

[English](google-workspace-mcp.md) | 日本語

Google は、AI エージェントが Workspace のデータに触れる経路を、Google の MCP サーバーまたはコマンドラインツールに限り、その利用に条件を付けています。
このページは、テナントが Google Workspace をメンバーに配るときにそれが何を意味し、何を設定し、何を決めるかを説明します。
配る手順は [全員に MCP サーバーを配る](mcp-distribute.ja.md#google-workspace-を配る)にあります。

> [!IMPORTANT]
> このページは、Google の規約についての Agent Fleet の理解です。法的助言ではなく、確定した解釈でもありません。
> 条項を拠りどころにする前に、現行の文面を自分で読んでください。
> [Workspace AI ツール追加規約](https://workspace.google.com/terms/ai-tools/)（このページを書いた時点では「Last modified: November 24, 2026」と表示されていました）。

## 仕組み

| 誰が | 義務を負うもの |
|---|---|
| Google Cloud プロジェクトと、そのエージェント用に印を付けた OAuth クライアントを持つテナント | 追加規約の「you」。Google の API 規約のもとで Google の API を使う当事者です。プリセットの場合はテナントです。メンバーが自分のクライアントで登録したサーバーの場合は、そのメンバーです |
| Agent Fleet | 追加規約の「AI Harness」。エージェントを動かし、ツールを呼び出し、作業をまとめるソフトウェア層です。Agent Fleet はこのガイドを用意し、自分の保存先をきれいに保ちます。保持期間や消去の仕組みは持ちません |
| メンバー | 自分が頼んだ作業の記録として、自分のトランスクリプトを持ちます |

追加規約の第 4 条は、第三者のツール（第三者の AI Harness 経由で動かすものを含む）のリスクを、Google ではなく利用者が負うとしています。

## Google Cloud プロジェクトを用意する

手順は [Google の Workspace MCP 設定ガイド](https://developers.google.com/workspace/guides/configure-mcp-servers)に沿います。最新の一覧はそのページで確認してください。

1. **配る各サービスの MCP サービスを有効にします**。たとえば `gmailmcp.googleapis.com`、`drivemcp.googleapis.com`、`docsmcp.googleapis.com`、`sheetsmcp.googleapis.com`、`slidesmcp.googleapis.com`、`calendarmcp.googleapis.com`、`chatmcp.googleapis.com`、`tasksmcp.googleapis.com` です。People は `people.googleapis.com` を使います
2. **製品自身の API も、Google が挙げているものは有効にします**（`gmail.googleapis.com`、`drive.googleapis.com` など）。**スライドには `slides.googleapis.com` が必要です**。実機の確認では、ドキュメント・スプレッドシート・Chat・ToDo リストは MCP サービスだけで動き、スライドは動きませんでした
3. **ウェブ アプリケーション用の OAuth クライアントを作り、「このクライアントを AI エージェントに使用する」を選びます**。非エージェントの機能にも使っている既存のクライアントは使い回さず、別に作ります
4. **外部通信を制限しているときは、ホストを許可します**。各サービスのホストと `accounts.google.com` です。[全員に MCP サーバーを配る](mcp-distribute.ja.md#google-workspace-を配る)と同じです

> [!WARNING]
> **Google API が有効になっていないサービスは、そう教えてくれません。** 実機の確認では、サインインは接続済みと表示され、接続テストも通りましたが、エージェント側には「Needs authentication」と出るか、ツールが出ませんでした。サインインしてもツールが出ないサービスは、まずその API を確かめてください。

## アプリの公開方法を決める

プリセットが求める Gmail のスコープ（たとえば `gmail.readonly` と `gmail.compose`）は、[Google の Gmail スコープ一覧](https://developers.google.com/workspace/gmail/api/auth/scopes)で**制限付きスコープ**です。
Google の[制限付きスコープの審査](https://developers.google.com/identity/protocols/oauth2/production-readiness/restricted-scope-verification)のページによると、それを求めるアプリには Google の審査が必要で、第三者のサーバー経由でデータに届く場合はセキュリティ評価も必要です。評価は少なくとも 12 か月ごとにやり直します。

| OAuth アプリの種類 | Google の求めること |
|---|---|
| **内部**（ユーザーの種類が内部。Workspace または Cloud Identity の組織の中の人だけが使う） | 審査の例外になります。ドメイン全体のインストールは別で、審査が必要です |
| **テスト** | 審査は要りませんが、追加したテストユーザー（100 人まで）だけが使え、[認可は 7 日で失効する](https://support.google.com/cloud/answer/15549945)ので、メンバーは毎週サインインし直します |
| **組織の外に公開** | 審査とセキュリティ評価が必要です |

メンバー全員が 1 つの Workspace 組織にいるテナントは、1 つ目を選びます。決めるときは上のページを確かめてください。Google が変えることがあります。

## 各条項は Agent Fleet で何になるか

この表は、追加規約の各条項と、それがあなたに求めることについての Agent Fleet の読み方です。網羅したものではなく、規約の文面の代わりにもなりません。

| 条項 | 要点 | Agent Fleet では |
|---|---|---|
| 1 | エージェントは Google の MCP を使う | プリセットは Google の MCP サーバーを登録します。エージェントに REST API を直接使わせたり、REST を呼ぶコミュニティ製の MCP サーバーを使わせたりしないでください |
| 2(a) | ユーザーのデータは、ユーザーが認めた作業のためにだけ保存する | トランスクリプトは、メンバーが頼んだ作業のメンバー自身の履歴です。要らなくなったら[アーカイブして削除](#切断したあとトランスクリプトを消す)します |
| 2(b)、2(c) | 「Google Technical Information」は 30 日まで、その作業のためにだけ保持する | 追加規約は、Google への呼び出しから得た情報（「vector embeddings, memory indexes, user profiles, organizational graphs, and findings」を含む）で、ユーザーのデータではないものと定義しています。エージェントメモリがこれに当たる保存先です。[Workspace の内容を入れない](#workspace-の内容をエージェントメモリに入れない)ようにします |
| 2(d) | 切断や取り消しのあとは何も保持しない | いちばん厳しい条項です。アーカイブしたトランスクリプトは、誰かが削除するまで残ります。[消し方](#切断したあとトランスクリプトを消す) |
| 2(e) | スクレイピングや、作業を超える探りをしない | Agent Fleet はサーバーを自動で総ざらいしません。接続テストは人が押したときに動きます。メールボックスやドライブを総ざらいするような指示をエージェントに出さないでください |
| 2(f) | ユーザーのデータや Google Technical Information で学習させない | [学習に使わない提供元のエージェントにだけ配ります](#サーバーを渡すエージェントを絞る) |
| 3 | 条項に反したと Google が考えれば、アクセスを制限・停止できる | Google は、エージェント用に印を付けたクライアント、MCP の利用、呼び出しの様子を見られます。あなたの保存内容は見られません |
| 4 | 第三者のツールのリスクは利用者が負う | あなたが負います。データの学習利用、不正アクセス、認証情報の漏えいです |

## すること

### Workspace の内容をエージェントメモリに入れない

エージェントメモリ（**⚙設定 →「エージェントメモリ」**）と、各エージェントが自分で持つメモリには、セッションより長く残るメモが入ります。追加規約の定義では Google Technical Information に当たりえて、30 日の上限が及びます。
メール・ファイル・予定の内容をそこに保存しないよう、メンバーに伝えてください。Agent Fleet は内容をフィルターしないので、どのエージェントも読む指示に書きます。メンバーが **⚙設定 →「エージェントへの指示」** に書きます（[働き方を一度だけ書いておく](../user/agents/instructions.ja.md)）。たとえば次のようにします。

> Google Workspace のメール・ドキュメント・スプレッドシート・チャット・予定の内容を、メモリに保存しないでください。作業についてのメモで、その内容を含まないものは構いません。

どのメモリがあるかは[エージェントが使うメモリを選ぶ](../user/memory/which-memory.ja.md)にあります。

### サーバーを渡すエージェントを絞る

条項 2(f) はデータでの学習を禁じています。モデルの提供元が入力で学習するかどうかは、メンバーが使うプランで変わります。許可するプランごとに、提供元の現行の規約を読んでください。

- Google Workspace のサーバーは、確かめたエージェントにだけ渡します。サーバーの行を開き、「**詳細設定**」の「**対象エージェント**」を設定します（[全員に MCP サーバーを配る](mcp-distribute.ja.md)）。空のままにすると、すべてのエージェントに渡ります
- メンバーが使えるモデルの経路は、[メンバーが使えるモデルを決める](access/model-access.ja.md)で絞ります。認証情報の種類と、プロンプトの送り先です

### 切断したあとトランスクリプトを消す

メンバーのサインインを切断すると、保存した認可は削除されます。エージェントが読んだ内容は消えません。セッションのトランスクリプトに残り、アーカイブしたセッションは削除されるまで残ります。

1. メンバーはセッションを開き、必要ならアーカイブして、削除します。[終わったセッションを片付ける](../user/sessions/cleanup.ja.md)を参照してください
2. そのあと、「**ごみ箱（復元）**」タブで「**完全に削除**」します
3. claude 以外の種類では、完全に削除したあとも、会話のファイルはエージェント自身の保存先に残ります（同じページに表があります）。条項に照らして消す必要があるときは、そのエージェント自身のツールで消します

テナント全体でこれを行う設定は Agent Fleet にありません。Workspace サーバーを呼んだセッションへの印、保持期間、切断時の消去は、必要とするお客様が出たときに検討します。

## 日付

| 日付 | 変わること | 出典 |
|---|---|---|
| 2027-02-01 | 技術的な強制が始まります。AI エージェントは REST API ではなく、Workspace の MCP サーバーまたは Workspace CLI を使う必要があります。追加規約もこの日から適用されると報道されています。追加規約のページ自体には最終更新日しかありません | [Google Workspace Updates](https://workspaceupdates.googleblog.com/2026/11/mcp-servers-cli-standardized-usage-tiers-now-available.html) |
| 2027-04-01 | Gmail・カレンダー・ドライブの API と、Workspace CLI・MCP サーバーで、Scaled ティアの課金が始まります。課金は Cloud プロジェクト、つまりテナントに付きます。投稿は、1 日の無料枠を超えた分だけが課金されると述べるだけで、無料枠の大きさは示していません | 同じ投稿 |

外部の AI ツールの管理とエージェントの監査ログは、Google 管理コンソールの **Security → API Controls** にあります（同じ投稿）。

## Claude Code との比べ方

Claude Code は、ローカルのトランスクリプトを既定で 30 日後に削除し（`cleanupPeriodDays`、[設定リファレンス](https://code.claude.com/docs/en/settings-reference.md#cleanupperioddays)）、メモリには期限がありません。
条項 2(d) にも対応していません。Agent Fleet は今のところこれより厳しくはなく、トランスクリプトは人が削除するまで残します。

## 関連

- [全員に MCP サーバーを配る](mcp-distribute.ja.md)：Google Workspace を配る手順
- [Google Workspace にサインインする](../user/integrations/mcp-servers.ja.md#google-workspace-にサインインする)：メンバーがすること
- [メンバーが使えるモデルを決める](access/model-access.ja.md)
