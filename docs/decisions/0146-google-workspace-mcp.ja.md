# 0146. Google Workspace の MCP サーバー：テナントが配布する OAuth MCP として扱い、サインインは 1 回、確認には Console で人が答える

[English](0146-google-workspace-mcp.md) | 日本語

- Status: **採用**（2026-11-25）。#5173、#5174、#5175 で実装し、2026-11-28 に本物の Google のサーバーで確かめた
  （#5178、備考を参照）。背景の事実は 2026-11-25 に Google の公開メタデータと認証なしの `tools/list` に対して測ったもの。
- Tracking: #5179
- Follow-ups: #5173, #5175, #5174, #5177, #5176, #5178, #5445, #5446, #5447, #5448, #5449
- Related: [0119](0119-mcp-client-oauth.ja.md)（この記録の土台となる、登録 MCP サーバーの OAuth と中継。
  その決定 6「中継は MCP を解釈しない」を狭める）/
  [0031](0031-mcp-registry.ja.md)（レジストリとテナント配布）/
  [0032](0032-mcp-2026-07-28.ja.md)（Google のサーバーが話すプロトコル版）/
  [0015](0015-agent-managed-driver.ja.md)（Managed ドライバーの対話チャネル）/
  [0107](0107-google-cloud-profiles.ja.md)（決定 8 が借りるラッパーの形）/
  [0122](0122-egress-gateway.ja.md)（egress の許可リスト）

## 背景

2026-11-25、Google は Workspace 専用のリモート MCP サーバーと Workspace CLI `gwscli` を一般提供した。MCP
サーバーは Gmail、ドライブ、ドキュメント、スプレッドシート、スライド、カレンダー、Chat、People、Tasks、
Classroom、ユニバーサル検索に用意されている。

- **2027-02-01** から、AI エージェントは Workspace の REST API ではなくこれらを使うよう技術的に強制される。
  通常のアプリは REST API を使い続けられる。
- 利用枠の課金は **2027-04-01** に始まり、OAuth クライアントを持つ Cloud プロジェクトに請求される。
- Workspace AI Tools Addendum は、生データの恒久保存、派生データの長期保持、モデル学習、一括取得を禁じている。

Google がクライアントに求めること：

- **agent フラグ付きの OAuth クライアント。** 「Use this client for an AI-powered agent」は通常のクライアント
  ID に付くチェックボックスで、Workspace のサーバーはそれ以外のクライアントで認可された呼び出しを拒否する。
  ホスト型の MCP クライアントには、設定ガイドは **Web アプリケーション** を指定している。
- **form elicitation。**
  - 対象は、メール送信、共有設定の変更、ゴミ箱への移動、一括編集の前（と管理ポリシーが足すもの）。
    `tools/call` が `resultType: "input_required"` と form の `elicitation/create` を返す。
  - クライアントは、不透明な `requestState` と `inputResponses` を付けて同じ呼び出しを再送する。
  - 選択肢は `ALLOW_ONCE` / `DENY_ONCE`、ポリシーが許せば `ALLOW_TOOL_ALWAYS` も出る。
  - `elicitation.form` を宣言しないクライアントには JSON-RPC の `-32021` が返る。
  - 各サーバーは、elicitation を持たないホスト向けに、常に承認が要るツールを省いた `/mcp/v1self` も出している。
- **プロトコル。** ステートレスな Streamable HTTP、POST のみ、MCP 2026-07-28。

af にすでにあるもの（ADR 0119）：

- `auth: oauth` の定義とテナント配布
- テナントが事前登録する confidential クライアント（secret は CP に留まる）
- CP のコールバック `{PUBLIC_BASE_URL}/oauth2/mcp/callback`
- トークンを差し込んでバイトを素通しする Workspace 内の中継

測った不足（2026-11-25）：

1. `https://gmailmcp.googleapis.com/.well-known/oauth-protected-resource/mcp/v1` の PRM は
   `https://accounts.google.com/` を指している。一方、OIDC メタデータは `issuer: https://accounts.google.com`。
   `probe_oauth.go` はこのバイト列の不一致を拒否する。
2. 認証なしの `tools/list` は 200 でツール一覧を全部返す。スコープを示す 401 チャレンジが来ないので、
   `selectScope` は PRM の `scopes_supported` を全部要求する。`https://mail.google.com/`、`gmail.send`、
   `gmail.settings.*` なども入る。
3. Google のメタデータに `offline_access` はない。リフレッシュトークンには `access_type=offline` が要り、
   以前に同意した利用者には `prompt=consent` も要る。なければ grant は 1 時間で切れる。
4. grant はサーバーごとに 1 つ。サービスが 10 あればサインインも 10 回。
5. elicitation を扱うコードがどこにもない。
   - 中継はトランスポートの素通しだけ。
   - codex の Managed ドライバーは知らないサーバーリクエストに答えず放置する。
   - ACP ドライバーは `-32601` を返す。
   - `mcpc` は capability を空で宣言する。
   - どの CLI が自前で `input_required` に答えるかは測っていない。
6. ホストは `gmailmcp.googleapis.com`、`drivemcp.googleapis.com`… で、People は `people.googleapis.com`。
   ドット始まりのサフィックス規則では覆えない。`.googleapis.com` は意図して許可リストから外してある
   （`egress_policy.go`）。

## 決定

### 1. Workspace MCP はテナントが配布する OAuth MCP サーバーとし、クライアントはテナント自身のもの

af は Google の OAuth クライアントを同梱しない。テナント管理者は、自分の Cloud プロジェクトに agent フラグ付きの
Web アプリケーションクライアントを作る。リダイレクトは `{PUBLIC_BASE_URL}/oauth2/mcp/callback` にし、
ADR 0119 のテナント事前登録 confidential クライアントとして入力する。同意画面、Google のアプリ審査、
Addendum、利用枠の請求は、どれもそのプロジェクトに属する。Google がそこに置いているからである。メンバーが
自分のクライアントで自分用にサーバーを登録する道も残す（0119 決定 3.1）。

### 2. OAuth の互換（#5173）

- **issuer の同一視。** パスがちょうど `/` の issuer は、パスが空の同じ issuer と等しいとみなす
  （RFC 3986 §6.2.3、スキームに基づく正規化）。ほかは正規化しない。認可応答の `iss` は、AS メタデータが
  名乗る issuer と比べる。この許容でだけ一致した AS は、PRM の先頭の有効な AS を選ぶとき（0119）に完全一致の
  AS より後に回す。既に使えていた PRM は同じ AS につなぎ続ける。
- **定義側のスコープ。** 定義はスコープの一覧を明示的に持てる。持つときは、チャレンジと `scopes_supported`
  の代わりにそれを使う。Workspace の定義は必ず持つ。
- **issuer ごとの認可パラメータ。** `https://accounts.google.com` 向けの認可要求には `access_type=offline`
  と `prompt=consent` を足す。同意は保存済みの grant にリフレッシュトークンが無いときに限らず、毎回のサインインで
  求める。Google は同意を経た認可にしかリフレッシュトークンを返さず、サインイン（ステップアップや再接続）は保存済みの
  grant を置き換えるので、同意なしのサインインは 1 時間で切れる grant を残すため。これは issuer をキーにした
  表であって、管理者が自由に書ける欄ではない。
- **probe。** 200 の probe でも PRM が見つかれば OAuth の所見を報告する。ツール一覧が公開されているサーバーにも、
  フォームが OAuth を出せるようにするため。

### 3. テナントの MCP 設定に Workspace のプリセット（#5175）

1 つのフォームで、クライアント（id、secret）、提供するサービス、スコープの束を受け取る。そこからサービスごとに
1 つずつ配布定義を書く。

- **読み取り専用：** `*.readonly`、`drive.readonly`、`calendar.events.readonly`…
- **標準：** 読み取り専用に `gmail.compose`、`drive.file`、`documents`、`spreadsheets`、`presentations`、
  `calendar.events`、`chat.messages.create` を足す。

`https://mail.google.com/`、`gmail.send`、`drive`（全権）はどの束にも入れない。プリセットは普通の定義を書く
だけで、下流はプリセットの存在を知らない。

### 4. grant はクライアントと issuer ごとに 1 つ

同じ issuer で同じ事前登録クライアントを使う定義は、grant を共有する。どれか 1 つでサインインするとスコープの
和集合を要求し、その全部がつながる。トークンを grant が名指す URL にだけ送るという中継の検査（0119 P3 の備考）は、
「grant の集合に含まれる URL」に変わる。集合に定義が増えたとき、または 1 つにスコープが増えたときは、黙って
2 回目のサインインを求めるのではなく、「追加の権限が必要」（0119 のステップアップ状態）を出す。

### 5. 決定 6 が出るまでは `/mcp/v1self`

中継が elicitation に答えられない間、プリセットは `/mcp/v1self` の URL を書く。常に承認が要るツールは、
`-32021` で失敗する代わりに、最初から現れなくなる。決定 6 が出たら、プリセットは URL を `/mcp/v1` に書き換える。
これは URL の変更なので 0119 ではサインインが終わるが、ここでは決定 4 の集合の変更として grant を引き継ぐ。

追記（#5552）: 決定 6 の出荷後もプリセットは対応サービスでは `/mcp/v1self` を使い続け（People API と Google Classroom は `/mcp/v1` のまま）、すべての定義に `elicitation: relay` を付けて作る。Google は v1self でも外部ユーザーのコンテンツを読む前に確認を求めるため。`/mcp/v1` への切り替えは別の判断として残る。

### 6. elicitation には中継が答え、「はい」と言えるのは人だけ（#5174）

`elicitation: relay` の印が付いた定義（プリセットが付ける）では、中継が JSON-RPC を解釈する。

- 各リクエストの `_meta["io.modelcontextprotocol/clientCapabilities"]` に `elicitation.form` を足す。
- `tools/call` の結果が `input_required` なら、中継は CLI のリクエストを開いたまま保留する。そして Agent に
  承認を登録する。中身は、サーバー、ツール、引数（サーバーが実行するとおりのもの）、フォームの選択肢。
  Console はそれを、Managed でも Terminal（CLI）でも、そのセッションのペインに承認カードとして出し、通知もする。
- メンバーの選択は、変えていない `requestState` と一緒に `inputResponses` として送り返す。最終的な結果を CLI
  に渡す。
- 拒否、カードを閉じた場合、時間切れは `decline` として送る。サーバーは「Action canceled」を返し、エージェント
  はそれを見る。
- `ALLOW_TOOL_ALWAYS` は、サーバーが出したときにだけ出す。
- 中継が自分で答えることはない。CLI が何を宣言していても、CLI も答えない。CLI が見る結果は常に `complete` である。
  だから bypass モードのエージェントが自分の操作を自分で確認することはできない。それが Google の確認の目的である。
- 各回答は監査行 `mcp.elicitation`（サーバー、ツール、選択、誰が）になる。引数と内容は載せない。

これで、0119 が却下した「メッセージを解釈する完全な MCP プロキシ」の範囲を、印の付いた定義だけ狭める。固定
ヘッダーの定義と、ほかの OAuth 定義は素通しのまま。時間切れの長さは CLI のツール呼び出しタイムアウトに収まる
必要がある。これが #5174 の最初の計測である。

### 7. ガイドと方針（#5177）

- **管理者ガイド：** クライアントの作り方、`*mcp.googleapis.com` のサービスの有効化、egress に足す正確なホスト、
  2027-04-01 から誰が払うか。
- **メンバーガイド：** 1 回のサインインと、承認カードの意味。
- **告知：** 2027-02-01 から、エージェントとして Workspace の REST API を呼ぶものは動かなくなる。REST で作られた
  コミュニティの MCP サーバーや、`af-gcloud-exec` 越しの REST 呼び出しも含む。
- **Addendum と保存データ：** セッションの記録とエージェントのメモリーには、メールやファイルの中身が残り得る。
  それらに af が保存期間の設定を持つべきかは、#5177 が持つ問いである。

### 8. Workspace CLI は後で（#5176）

`gwscli` のサインインはループバックへのリダイレクトで、Workspace の中ではメンバーのブラウザーから届かない。
確認は stdin を待ち、トークンのフラグはプロセス一覧に見える。MCP が使われ、CLI を必要とする人が出たときに、
オンデマンドのインストールと `af-gcloud-exec` の形のラッパーを用意する。

## 却下したもの

- **各 CLI 自身の elicitation。** 対応は測っておらず、種類ごとに違う。bypass モードでは問われるのはエージェント
  であり、エージェントが自分で出せる確認は、Google が求める人による確認ではない。
- **全配備で共有する af 所有の Google クライアント。** 全顧客のデータについて、審査も利用枠も Addendum の当事者も
  1 つになる。そして af にはそれを持つ Cloud プロジェクトがない。
- **ずっと `/mcp/v1self` だけ。** 見直した下書きを送るのは中心的な用途で、v1self はそれを省く。
- **0119 のとおり `scopes_supported` を要求する。** スレッドを 1 つ読むために、全メンバーにメールボックスの全権を
  求めることになる。
- **af から Google Cloud の Agent Gateway や Model Armor を前に置く。** それは顧客の Cloud の統制である。ホストは
  af の egress ゲートウェイがすでに覆い、中継が af のリクエスト経路である。

## 影響

- **Agent（`mcpreg`）：** issuer の同一視、定義側のスコープ、issuer ごとのパラメータ表、probe の報告、grant の集合、
  承認付きで解釈する中継の経路。
- **CP：** 定義の項目（スコープ、`elicitation`）、プリセットの API、`mcp.elicitation` の監査。
- **Console：** プリセットのフォーム、中継の承認につながる承認カード、grant の集合の行の状態。
- **`mcpc`**（lcpp、muse）は中継を通るので、自前の elicitation のコードは要らない。
- **実機確認：** #5178。

## 備考

- **2026-11-25 に読んだ資料：**
  - Google Cloud Blog「Deploying agents safely in your enterprise」
  - developers.google.com/workspace/guides/configure-mcp-servers、…/mcp-elicitation、…/workspace-cli
  - support.google.com/cloud/answer/15549257（agent 用クライアント）
- **2026-11-25 に測ったこと：**
  - Gmail とドライブの PRM はパス挿入の well-known URL にある。ルートの形は 404。
  - `accounts.google.com` の `oauth-authorization-server` 文書は 404。OIDC 文書は 200 で、`S256`、
    `authorization_response_iss_parameter_supported: true` を持ち、`registration_endpoint` と CIMD はない。
  - `Mcp-Method` 付きの認証なし `tools/list` は 200。`Mcp-Method` がないと `-32020`「Header mismatch」。
- **2026-11-26 に測ったこと（#5174）：** ループバックの Streamable HTTP サーバーに、各 CLI を非対話で向けた。
  - claude 2.1.332 と opencode 2.4.1 は 2026-07-28 で話し、`elicitation: {form, url}` を宣言する。どちらも
    `input_required` に自分で、すぐに `action: "cancel"` を返した。人には尋ねなかった。codex 0.172.0 は
    2025-06-18 だけで話し、呼び出しは失敗した（「Unexpected response type」）。
  - HTTP でのツール呼び出しの上限：claude は `notifications/progress` が届かないと 60 秒で打ち切る（進捗で
    延びる。進捗付きなら 660 秒を通した）。codex は進捗の有無にかかわらず 300 秒。opencode は進捗なしでも 330 秒を
    通した。そのため中継は保留中に進捗を流し、10 分で辞退する。
- **保留中の呼び出しへの回答（#5174 part 2）：** Console は `GET /api/mcp-elicitations` で一覧を読み、
  `POST /api/mcp-elicitations/answer` で答える（呼び出しの id は本文に入れる）。回答にはメンバー由来の印
  （ADR 0113）が要るので、セッションが自分の `AGENT_TOKEN` で自分の呼び出しを承認することはできない。署名する中継の
  パスは固定文字列でなければならないため、id をパスに入れていない。監査行の対象はサーバー id とツール、詳細は選択と
  セッション。保留中の呼び出しは、CLI のソケットを持つプロセスの環境変数 `AF_SESSION_NAME` が名指すセッションに
  帰属させる。この名前はカードをどこに出すかを決めるだけで、どのセッションでも設定でき、回答の可否は決めない。
  共有デーモンはプロセスの環境変数にセッション名を持たない。
- **カード（#5174 part 3）：** 保留した呼び出しは outbox の通知 `mcp-elicitation` を出す。ペイロードは呼び出しの
  id だけ（outbox はどのエージェントも書ける）。宛先は帰属したセッション、無ければワークスペース。Console は、
  そのセッションのペインが画面にある間はコンポーザーの上にカードを出す。表示されているカードがなければ、通常の
  コンソールに消えないトーストを出す。別ウィンドウに切り離したペインでカードが表示されるとトーストは消え、切り離した
  タブが非表示になるか閉じられ、ほかのペインにもカードが見えていなければトーストが戻る（#5330）。トーストを閉じると
  辞退になる。カードはサーバーのラベル
  （どのセッションでも変えられる）の横に接続先のオリジンを出す。一覧は引数を元の文字列のまま送り、カードはそれを
  解析せずに整形して表示する。同じ名前のメンバーが二度ある場合や長い数値も、サーバーが読むとおりに見える。引数が
  UTF-8 でない呼び出しは一覧で運べないので保留せず、エラーで終える。方向制御文字などの見えない文字は、引数では
  エスケープで、それ以外では印で示す。ラベルが同じに見える選択肢は値も添え、それでも同じに見えれば番号を振る
  （#5282）。残り時間は Agent からミリ秒で受け取り、ブラウザーが読み取りを送った時点から数えるので、ブラウザーの時計が
  ずれていてもカードは消えない。
- **共有デーモン（#5174 part 5、2026-11-27 実測）：** OpenCode 2.4.2 の単一の `serve` プロセス上の
  2 セッションから、ループバックの MCP サーバーにツールを呼び出した。ツールを直接公開する設定と既定の Code Mode の
  両方で、2 セッションとも呼び出しが完了した。4 件の `tools/call` はすべて MCP 2026-07-28 を使い、
  `params._meta["ai.opencode/sessionID"]` は呼び出し元のセッション ID と一致した。ローカルの模擬モデルで
  呼び出しを起こし、それぞれのセッションに結果が戻ることを確認した。
  [OpenCode の MCP コンテキストの説明](https://opencode.ai/docs/mcp-servers/#context)にもこの項目がある。
  保留した呼び出しのプロセスにセッション名がなければ、Agent は呼び出し元が共有 OpenCode デーモンであることを確かめ、
  その ID に対応する、アーカイブされていない単一のマネージドまたはターミナルのセッションを探す。照合に失敗した場合や、
  対応するセッションがない場合、候補が複数ある場合は、通知の宛先はワークスペースになる。帰属はカードの表示先だけを決める。
  Codex 0.172.0 の単一の `app-server` で 2 つのスレッドから `mcpServer/tool/call` を呼ぶと、
  `params._meta.threadId` はそれぞれのスレッド ID と一致し、MCP 2025-06-18 が使われた。中継が呼び出しを保留するには
  新しいプロトコルのメタデータが要る（#5282）。
- **実機での確認（2026-11-28、#5178）：** #5351 より後の `main` を載せた環境で確かめた。Google アカウントは 1 つ
  （Workspace テナントではない個人アカウント）。クライアントは AI エージェント用の Web クライアント 1 つで、プリセットの
  `/mcp/v1self` の定義 8 つ（Calendar、Chat、Docs、Drive、Gmail、Sheets、Slides、Tasks）を使った。
  - 1 回のサインインで 8 つともつながった。Google は `resource` を 8 つ並べて、スコープをまとめた要求を受け付け、
    配布した 18 個のスコープだけを許可した。サインインし直さずに 21 時間更新が続いた。1 行で切断すると 8 つとも切れた。
  - Muse 以外のすべての実行方式で、8 サーバーのツールが見え、読み取り系の呼び出しが通った。Claude Code、Codex、
    OpenCode、Copilot、Kiro、agy、Cursor。Muse は利用上限に当たって確かめていない。
  - Cloud プロジェクトでは、製品ごとの MCP サービス（`chatmcp.googleapis.com` など）を有効にする必要がある。Slides は
    `slides.googleapis.com` も要る。Docs、Sheets、Chat、Tasks は MCP サービスだけで動いた。サービスが無効でも、
    そうとは見えなかった。許可は「接続済み」のままで、認証なしの接続テストも通る。一方 CLI では「Needs
    authentication」やツール 0 個になった（#5445）。
  - Google は `/mcp/v1self` でも読み取りの確認を求める。外部の人のコンテンツを読むとき（Calendar の
    `list_calendars`、Gmail の `get_message`）に、組織のポリシーで確認が入る。Gmail サーバーに送信のツールはなく、
    下書きだけ。Gmail の定義で `elicitation` を有効にすると、Console のカードに Google の 4 つの選択肢（`Allow once`、
    `Always allow for this email`、`Always allow this tool`、`Don't allow`）が出た。辞退も 1 回だけ許可もエージェントに届き、
    どちらもセッション名の入った `mcp.elicitation` の監査行が 1 行ずつ残った。1 つの OpenCode デーモン上の
    マネージドとターミナルの 2 セッション（直接の呼び出しと Code Mode の呼び出し）でも同じだった。この設定が
    オフだと CLI 自身のフォームが出る。Claude Code のフォームは、選択肢を選ばないと Accept が効かない。サーバーの
    英語の文面は翻訳されずに表示される（#5449）。
  - 配布したスコープの外にあるツール（`gmail.readonly` と `gmail.compose` での `trash_message`）は
    `insufficient_scope` で、`https://mail.google.com/` を含む 11 個のスコープを求められた。それが共有の許可に
    記録され、8 行すべてが「追加の権限が必要」になった（#5447）。サインインを共有する行どうしは、設定画面で
    お互いの表示を更新しなかった（#5448）。OpenCode の Code Mode の `execute` が、保留もないまま 1 回止まった（#5446）。
- **確かめていないこと：** Google が RFC 8707 の `resource` に従うのか無視するのか（8 つ並べても拒まれず、トークンは
  8 つすべてで使えた）。設定ガイドにある「Developer Preview Program が必要」という一文（上の製品はこのプロジェクトで
  動いた。People、Classroom、Universal Search は試していない）。

## 注記 2026-11-29（#5447）：追加の権限の要求は 1 つのサーバーのもの

決定 4 の共有の許可は、グループ全体の追加の権限の要求を持たなくなった。ツールの `insufficient_scope` は、求めた
サーバーについて、そのときの許可に記録され、切断すると、または 30 日たつと消える。スコープ（`scopes`）を明示した
テナントの定義では、その外のスコープはどこにも記録されない。サーバーの行に「このツールにはテナントが配っていない権限が
必要」と出るだけで、サインインは提示しない。メンバーが登録したサーバーと、スコープのないテナントの定義では、追加の権限の
要求はそのサーバーの行にだけ出す。状態に公開するのは Agent が保証できるスコープ名だけで、残りは許可の中に置き、そのサーバー
からの次の開始で足す。

## 注記 2026-11-29（#5178）：実機での確認に Muse を加えた

実機での確認のうち、実行方式ごとの確認に Muse も加わった。同じ環境の Muse のセッション（`muse-ember-1.0`）で、
8 つのサーバーがすべて見え、Tasks の `list_task_lists`、Drive の `search_files`、Gmail の `list_labels`、Calendar の
`list_calendars` がエラーなく通った。2026-11-28 の記録にある実行方式と合わせて、MCP を使うすべての実行方式を確かめた。

## 注記 2026-11-29（#5474）：共有のサインインに表示名をつけた

テナントの定義は、任意の `group_label`（Agent には `groupLabel` として配る）を持つ。表示だけに使い、グループ分けは
これまでどおり Agent の `grantGroup` で決まるので、この文字列がサインインを共有するかどうかを左右することはない。
プリセットは「Google Workspace」を書き込み、管理画面のフォームでは OAuth の定義についてこれを編集できる。Agent の OAuth の
状態は、表示するグループの有効なメンバーすべてが同じ空でない名前を持つときだけ `groupLabel` を返し、そうでなければ返さない。
そのため、途中までしか適用されていない、あるいは編集中の定義の集まりでは、これまでのメンバーの一覧だけが出る。Console は
それをグループのカードの見出しとして、メンバーの行の上に置く。プリセットが以前に書いた定義に同じサービスでもう一度適用すると、
名前だけが補われてほかは変わらない。選択が一部だけ違うときは、これまでどおり名前の衝突になる。この項目はグループの鍵、URL、
スコープのどれにも入らないので、権限の集合の変更とは見なされず、既存のサインインには触れない。

## 注記 2026-11-29（#5315 項目 1）：回答の監査はブラウザーより長く生きる

監査の行は Agent の 2xx の応答のあとにだけ書く。Agent は回答を読むとすぐ、待機中の呼び出しに渡す。その間にブラウザーが
去ると、Control Plane が 2xx を読む処理が取り消され、呼び出しは進むのに `mcp.elicitation` の行が残らなかった。回答の
中継は、Agent との往復を、ブラウザーが取り消せないコンテキストで 30 秒を上限に行うようにした。対象はこのルートだけで、
回答を待って監査を書く行を持たない他のルートは変えていない。メンバーの削除は今までどおりこの往復を取り消す。行の内容は同じで、往復が失敗したときは今までどおり何も
書かない。Agent 側には独自の記録がないので、往復の途中で Control Plane が止まった場合と、Agent が上限内に答えなかった
場合は、行が残らない。

## 注記 2026-11-29（#5486）：旧世代クライアントの、確認が要る呼び出しはすぐ終わらせる

観測したこと（#5486）：agy のセッションで、Google の確認が要る Gmail の呼び出しが agy の 3 分のタイムアウトまで待たされ、
カードも保留中の呼び出しも監査行も出なかった。同じ呼び出しで Codex（2025-06-18）は Google の即時の拒否を受けた（#5282）。
観測していないこと：Google が agy に何を送ったか、agy がそれに答えたか。開発用ホストでは agy をヘッドレスで動かせない。

仮説（リレーのコードと一致する）：リレーが保留するのは 2026-07-28 世代のツール呼び出しだけで、それ以外はバイトのまま通す。
そのため、elicitation を宣言するクライアントを見たサーバーは呼び出しのストリームに `elicitation/create` の要求を返しうる。
それに答えないクライアント（ループバックの試験では kiro と muse が同じく止まる。#5282）は答えないまま待つ。何も保留して
いないので、一覧にも何も出ない。

変更：確認の保留を設定した定義では、保留しなかった `tools/call` のストリームをイベント 1 つ分ずつ通す。ID を持つ JSON-RPC
要求 `elicitation/create` は CLI に書かず、呼び出し自身の ID で標準形のエラー結果（`content`、`isError`）を返して終わらせ、
上流の接続を切る。上流には何も答えない。この呼び出しは上流に非圧縮のストリームを求め、未完のイベントは生のバイトで 4 MiB まで保持する。どちらかの限度を超えたら、ガードのない待ちを残さずエラーで終わらせる。意図して fail closed にしてある：この定義では、要求に自分で答えられる旧世代のクライアント
でも答えられなくなり、確認するのは Console の持ち主である。拾わないもの：単独の GET ストリームや再開したストリーム上の要求
（呼び出しと結び付けられない）。そうした呼び出しを保留してカードに出すこと（リレーが上流に対して 2026-07-28 のクライアント
として振る舞う）は、#5282 の未決の判断のまま。

## 追記 2026-11-29 (#5498)：無効なサービスは 200 の応答でも返る

Cloud プロジェクトで Docs MCP サービスを無効にして実機で確かめたところ、Google は `tools/call` に #5445 の 403 ではなく、
HTTP 200 の JSON-RPC 結果 `isError: true`（本文は「<製品> MCP API has not been used in project … or it is disabled.
Enable it by visiting …/apis/api/<service>/overview…」）を返した。リレーは何も記録せず、行の「<service> を有効にする」
ヒントが出なかった。

変更：Google の API ホストにあるサーバでは、キーの付く要求への応答（200、JSON でもイベントストリームでも）を読み、
Google の `ErrorInfo`（`SERVICE_DISABLED` / `API_DISABLED`、ドメイン `googleapis.com`）か上の文を持つ JSON-RPC エラー、
またはその文を本文とする `isError` 結果を `service_disabled` として記録する。本文から取るのはサービスのホストだけで、
`*.googleapis.com` の形を検査する。ホストが無い文でも種別は記録する。CLI に渡すバイトは変えない。解消は 403 と同じで、
同じ要求（メソッド、`tools/call` ではツールも）の次の成功で消す。接続テストの認証付き `tools/list` も同じ形を読む。

新しいセッションが `tools/list` でサーバを落とす件：実際の原因は未確認（initialize やクライアント自身の一覧処理は
除外していない。その要求への Google の返事もオフラインでは再現できない）。`tools/list` もキーの付く要求なので、Google が
上のいずれかの形で答えれば、同じ読み取りでそこでも記録される。文は先頭から全体で照合し、サービスは「Enable it by
visiting」に続くコンソール URL からだけ取る。対象外：403 以外の 200 でない応答。

## 追記 2026-11-29（#5508）：同じ応答がエラーステータスで来る場合

実機で、Docs MCP サービスを無効にすると Claude Code が「Error POSTing to endpoint」と `isError` の JSON-RPC 本文を表示した。
これは 2xx 以外のステータスでしか出ないため、上の追記の「200 だけ読む」処理には届いていなかった。変更：Google
サーバでは、ステータス 400 以上で答えたキーの付く要求も同じ厳密さで読む（JSON でもイベントストリームでも）。エラーステータスの
下では「無効化」の読み取りだけが働き、既存の refusal を消すことはない。403 で本文が REST の拒否形でないものも同じ読み取りに
届くので、403 と 400 は同じに扱われる。記録したときは、ステータスをログに残す（本文もトークンも出さない）。CLI に渡すバイトは
変えないが、Google の `ErrorInfo` を持つ 403 の JSON は従来どおり拒否経路の文言で返る。403 のイベントストリームは先読みせず
流しながら読む。上限（4 MiB）を超えた JSON 本文は先頭だけでは判定しない。上流が実際に使うステータスはライブで要確認
（Issue の Live check）。
