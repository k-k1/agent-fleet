# 0150. 公式 MCP Registry を読む MCP カタログ。バッジは別のオープンなプロジェクト mcporigin の判定で、トークンの行き先は af が自分で確かめる

[English](0150-mcp-catalog.md) | 日本語

- Status: **採用**（2026-12-05 に提案。mcporigin の公開後、2026-12-08 に改訂。2026-12-09 に、mcporigin の
  判定を計算し直さずに表示し、shortlist を各テナントが取り込む形に改訂）。フェーズ 1 は mcporigin
  側のもので、フェーズ 2 と 3 は af に実装済み（#6090、#6092、#6104、#6105、#6106、#6115。Notes 参照）。
  フェーズ 4 も実装済み（#6081、パート 1〜6。Notes 参照）。フェーズ 5 は #6081 に残る。
  Registry に関する事実は 2026-12-05 に MCP Registry のドキュメントとリポジトリから読んだもの。サーバーに
  関する事実は同じ日に、ワークスペースから認証なしのリクエストで測ったもの。mcporigin から引いた数字は、
  2026-12-08 の公開データによる（Notes 参照）。
- Follow-ups: #6081（フェーズ 5）、#6117
- 関連: [0031](0031-mcp-registry.ja.md)（af 自身のサーバーレジストリとテナント配布。このカタログの書き込み先）/
  [0119](0119-mcp-client-oauth.ja.md)（登録済みサーバーの OAuth。af がホストを確かめる認可サーバーを、その
  probe が報告する）/ [0146](0146-google-workspace-mcp.ja.md)（Workspace プリセット。これまで唯一の、
  コードに書かれたカタログ項目。issuer ごとの表はコードに残す）/
  [0122](0122-egress-gateway.ja.md)（egress の許可リスト。これが引き続きセキュリティ境界）/
  [0149](0149-mcp-call-metering.ja.md)（同じリレーでの計測）

以下で「af のレジストリ」は ADR 0031 のメンバー単位・テナント単位の一覧を指す。「Registry」は
`registry.modelcontextprotocol.io` の公式 MCP Registry を指す。「mcporigin」は決定 3 の別のオープンな
プロジェクトで、https://github.com/k-k1/mcporigin にあり、https://mcporigin.dev で公開している（コードは
Apache-2.0、データは CC0-1.0）。事実と判定はその `SPEC.md` が正本で、この ADR は af が頼る部分を挙げる。

## 背景

### サーバーを足すには URL が要る

ADR 0119 以降、メンバーは OAuth しか話さないリモートサーバーを登録し、Console から一度サインインすれば、
どのエージェントの種類からでも使える。できないのは、サーバーを見つけること。フォームは URL を受け取るので、
`https://mcp.linear.app/mcp` を最初から知らないメンバーは始められない。唯一の例外が Google Workspace
プリセット（`control-plane/internal/mcpsrv/mcp_workspace_preset.go`）で、これは URL と scope の一覧をコードに
書いたもの。

### カタログの出どころの候補

- **Registry** はオープンソースで、REST API がある（`GET /v0/servers`、カーソルでのページング、`search`、
  `version=latest`、`updated_since`）。リモートはどれも `server.remotes[]` として、`type`、`url`、任意の
  `headers` と `variables` で返る。2026-12-05 に読んだ最初の 100 件のうち、96 件にリモートがあった。同じ API を
  非公開のサブレジストリが提供することも想定されている。
- **人が選んだ一覧**（mcpservers.org、`awesome-remote-mcp-servers`）は、機械で読めるデータを持たない。
  mcpservers.org の掲載申請フォームには URL・transport・認証の欄がなく、有料の審査を払うとバッジと検索の
  優先表示が付く。
- **製品のカタログ**（Docker MCP Catalog、ゲートウェイ各社）は、オープンなデータではない。

使えるのは Registry だけ。Registry は認証について何も言わないが、af はそれを Registry から得る必要がない。
af の probe が、保護リソースメタデータ、認可サーバー、S256、登録経路を実行時にすでに見つけている
（`workspace/agent/internal/mcpreg/probe_oauth.go`）。

### Registry が証明すること、証明しないと自ら言っていること

Registry のドキュメントより（2026-12-05 に読んだ）:

- 名前を公開するには、その名前空間を証明する必要がある。`io.github.<user>/*` は GitHub のログインで証明する
  （組織の名前空間には、その組織のオーナーが要る）。`com.example/*` のような逆 DNS の名前空間は、apex の
  DNS TXT レコードか `https://example.com/.well-known/mcp-registry-auth` に公開した鍵で証明する。
  ドキュメントはその範囲を `com.example.*/*` と書いている。HTTP での証明がサブドメインにも及ぶかは書かれていない。
- **リモート URL は確かめない**: "It does not verify that you control the remote URL, regardless of
  authentication method"、"the Registry does not check that the remote URL is on `example.com`"、
  "Do not merge configurations or infer publisher ownership or endorsement from a shared URL."
- Registry が付けるメタデータは `_meta["io.modelcontextprotocol.registry/official"]` だけ:
  `status`（`active`、`deprecated`、`deleted`）、`statusMessage`、`statusChangedAt`、`publishedAt`、
  `updatedAt`、`isLatest`。名前空間をどの方法で証明したかは出てこない。
  `io.modelcontextprotocol.registry/publisher-provided` の下はすべて掲載者自身の文章で、そこにある
  `verifiedPublisher: true` には何の意味もない。
- モデレーションは "quite permissive"。スパム・マルウェア・違法なもの・動かないサーバーは削除される
  （status `deleted`、メタデータは残る）。なりすましは利用規約の問題で、手続きは書かれていない。
- 公開したバージョンは変更できないが、新しいバージョンで別の URL を指すことはできる。

つまり Registry が答えるのは **この名前を誰が公開したか** だけ。**この URL を誰が運営しているか** にも、
**名乗っているサービスのものなのか** にも答えない。

### サーバーの実態

2026-12-05 に測ったもの（認証なしの `tools/list`、続けて PRM と AS のメタデータ）:

| Registry の名前 | リモート URL | 認可サーバー（PRM） | 登録経路 |
|---|---|---|---|
| `com.notion/mcp` | `https://mcp.notion.com/mcp` | `https://mcp.notion.com` | DCR、CIMD |
| `app.linear/linear` | `https://mcp.linear.app/mcp` | `https://mcp.linear.app` | DCR、CIMD |
| `com.atlassian/atlassian-mcp-server` | `https://mcp.atlassian.com/v2/mcp` | `https://auth.atlassian.com/<id>` | DCR、CIMD |
| `com.figma.mcp/mcp` | `https://mcp.figma.com/mcp` | `https://api.figma.com` | DCR |
| `com.stripe/mcp` | `https://mcp.stripe.com` | `https://access.stripe.com/mcp` | DCR |
| `com.vercel/vercel-mcp` | `https://mcp.vercel.com` | `https://vercel.com` | DCR、CIMD |
| `io.github.github/github-mcp-server` | `https://api.githubcopilot.com/mcp/` | `https://github.com/login/oauth` | どちらもなし（事前登録のみ） |
| `com.insightfulpipe/notion` | `https://notion.insightfulmcp.com/` | 自分自身 | 読んでいない |
| `io.github.pipeworx-io/notion_connect` | `https://gateway.pipeworx.io/notion_connect/mcp` | なし（トークンなしで 200） | — |

同じ調査でわかった、ほかの事実:

- `search=notion` は 21 件で、うちリモートは 6 件。`search=github` は 100 件で、うちリモートは 49 件。
  ほとんどは、そのサービス自身のものではない。
- Google は `com.googleapis.<service>/mcp` を `https://<service>.googleapis.com/mcp` で公開している。
  Workspace のサーバーは `accounts.google.com` でサインインする（ADR 0146）。これは別の登録可能ドメイン。
- 変数はパスだけでなく（`…/tenants/{tenant_id}/servers/…`）、ホストにも入る
  （`https://esrp-mcp-server-{env}.azurewebsites.net/mcp`）。
- 1 つの項目が多数のリモートを並べることがある。`com.cloudflare.mcp/mcp` は 30 個並べていて、その半分は
  ADR 0031 が対応しない旧 HTTP+SSE。

行ごとに事情が違う。

- ベンダーの行はきれいに結び付く。名前空間のドメインがホストを含み、ホストとトークン発行元が同じ登録可能
  ドメインにある。
- GitHub の行は GitHub 自身のサーバーなのに、どの結び付きも成り立たない。名前空間はドメインではなく
  GitHub アカウントで、ホストは `githubcopilot.com`。
- 第三者の行は、それ自体としては完全に辻褄が合っている。そしてデータのどこにも、Notion のものではないとは
  書かれていない。

## 決定

### 1. カタログは Registry を読む。セッションが使うのは af のレジストリだけのまま

Control Plane が Registry を読み、Console にカタログとして出す。項目を選ぶと、ふつうのユーザーまたは
テナントの定義（ADR 0031）が埋まる。Workspace プリセットがすでにそうしているのと同じ。af のレジストリより
下流は、カタログの存在を知らない。

Control Plane は Registry を**写し取らない**。Registry には約 61,000 のサーバーがあり、first-party の
項目のほとんどは、shortlist の 100 件ほどの外にある（決定 2 と 3）。メンバーに要るのは 2 つで、最初から目当てのサービスが
並んでいることと、それ以外を探せる検索。

- **おすすめ。** 検索の前に並べる項目は、テナントが mcporigin の shortlist から取り込んだおすすめの一覧
  （決定 4）。その一覧とともにテナントが受け入れた判定を、そうと分かるように日付付きで表示する。lookup
  から得たより新しい判定を横に出してもよい。
- **検索。** Console の検索は、Control Plane が Registry の `GET /v0/servers?search=…&version=latest` に
  渡し、結果を 5 分だけキャッシュする。見せるのは `type: streamable-http` のリモートだけで、旧 HTTP+SSE の
  リモートは捨てる。運営者未確認と判定なしの結果は、件数を示したうえで「すべて表示」の切り替えの後ろに
  置く。`search=github` のような検索では、結果の大半がそうした項目になる。キャッシュした結果は表示にだけ
  使い、追加の根拠には決してしない。
- **判定。** 検索結果については、mcporigin の lookup（`/v0/lookup?name=`、または静的な
  `/v0/by-name/<shard>.json`）を取得する。lookup は `{info, servers: [entry]}`、シャードは
  `{info, servers: {<name>: entry}}` を返し、どちらも entry は最新のバージョンだけの `{server, _meta}`。その
  リモートを名前・バージョン・リモートの番号で突き合わせる。その判定がバッジになる（決定 2）。届かないときや、
  そのバージョン（古いバージョンを含む）の判定がないときは **判定なし** で、カタログは動く。
- **出どころ。** 既定は公式の Registry。配備ごとに差し替えられ、テナントは同じ API を話す自前の
  サブレジストリを足せる（決定 7）。mcporigin が判定するのは公式の Registry の項目なので、その判定を
  突き合わせるのはその項目にだけ。ほかの出どころの項目は、どんな名前を名乗っていても判定を得ない。
  egress のない配備はカタログを切る。
- **ガード。** どの取得にも CIMD の取得と同じガードを付ける。`https` だけ、接続する時点でアドレスが公開の
  ものかを確かめ、リダイレクトに従わない。パスとクエリーは URL エンコードして組み立て、名前・カーソル・
  検索語を URL に貼り付けることはしない。リクエストごとに期限と応答サイズの上限を設け、ページ送りと
  同時実行の数も絞る。カタログのクライアントが取りに行くのは Registry と mcporigin 自身のエンドポイント
  だけで、そのデータの中にある URL は決して取りに行かない。リモートの URL を読むのは Agent の probe だけ。
- **追加するときは確かめ直す。** 定義を保存する前に、Control Plane はそのバージョンを Registry からもう
  一度読み、その mcporigin の判定もあらためて取り、Agent がリモートを probe する。テナントポリシー（決定 6）
  は、その判定と probe の結果（決定 5）に当て、一覧に出ていたものには当てない。おすすめの項目も同じで、
  admin がおすすめの一覧を確かめることで決まるのは何を並べるかで、何を追加してよいかではない。ポリシーを
  満たさなくなっていれば、追加を断る。
  - Registry の今の status は、それだけで確かめる。`deleted` か、見つからないバージョンは、判定が何で
    あれ誰にも追加させない。`deprecated`、または Registry がこれまで使っていない status か status なしの
    ものは、公式とも掲載者自身のドメインとも決して認めない。
  - 判定が得られないか、今の status と矛盾する（Registry がもう `active` としていないバージョンに
    `first-party` の判定がある）ときは、判定なしとして扱う。判定が公開された時刻（`info.generatedAt`）を
    定義とともに記録する。
  - そのバージョンを Registry から読めなければ追加を断り、Console は Registry を利用できないと示す。
- **カタログから作った定義** だけが、Control Plane が持ち続ける Registry のデータ。1 日 1 回、`catalog_ref`
  （決定 5）ごとに `GET /v0/servers/{name}/versions/{version}` を読み、新しいバージョンに気づくために
  `versions/latest` も読む。読めなければ、間隔を空けて決まった回数だけ再試行する。最後に読めた status は、
  確かめた時刻とともに残す。48 時間確かめられなければ、Console はその status を今のものとしては見せず、
  いつから確かめられていないかを見せる。確認の失敗や古さで、定義そのものに手を入れることはない。
- **カタログは追加するだけで、保守はしない。** カタログから作った定義は出どころを記録する（`catalog_ref`:
  レジストリ、名前、バージョン、リモートの番号、追加時に Agent の probe が見つけた URL と issuer 全体）。
  Registry に新しいバージョンが出ても、定義は変わらない。Console は新しいバージョンがあることを示し、それが
  別のホストへ移るならそう言う。

### 2. バッジは mcporigin の判定。af は運営者を判定し直さない

mcporigin（決定 3）は Registry のリモートごとに、公開された名前・ホスト・トークンの発行元を同じ 1 者が
握っているかを判定し、その根拠の事実とともに公開する。正本はその `SPEC.md`。af はその判定を表示する。
事実を実装し直すことも、mcporigin の overlay の写しを持つことも、af 独自の検証済みサーバーの一覧を
持つこともしない。

それで十分に安全だと言える理由は 2 つ:

- **mcporigin は af のメンテナー自身が保守している。** 公開の場で、overlay の変更はどれも根拠付きで
  レビューする。af に 2 つ目の実装を置いても、同じ規則の写しをもう 1 つ揃え続けることになるだけで、
  別の意見にはならない。
- **バッジは境界ではない**（決定 6）。情報を伝え、Console の操作を誘導するだけ。リクエストを止めるのは
  egress の許可リスト（ADR 0122）。古いか誤った判定が誤らせうる唯一のこと、つまりメンバーのトークンがいま
  どこへ行くかは、af が追加時とサインインのたびに自分で確かめる（決定 5）。mcporigin はリモートを何日か
  おきに読む。その瞬間を見られるのは Agent だけ。

バッジは mcporigin の段から決める:

| mcporigin | バッジ | バッジが示すもの |
|---|---|---|
| `warning` | **要注意** | 事実から分かる理由 |
| `third-party` | **第三者** | ブランドと実際の運営者:「Notion 用・運営は insightfulmcp.com」 |
| `first-party`、`relativeTo.organisation` | **公式** | 組織:「公式: Notion」 |
| `first-party`、`relativeTo.domain` | **掲載者自身のドメイン** | D:「掲載者自身のドメイン notion-helper.example で運営」 |
| `unconfirmed` | **運営者未確認** | その理由（`unconfirmedBy`）と、Registry は URL を確かめないという事実 |
| なし（判定がない、またはほかのレジストリ） | **判定なし** | 判定が見つからなかったこと |

- **公式には組織が要る。** 2026-12-08 の mcporigin のフィードでは、自分のドメインに対して first-party の
  リモートが 29,434 件、overlay の組織に対して first-party のものが 64 件あった。29,000 の小さなサービスを
  「公式」と呼べば、メンバーが探している 64 件が埋もれる。だからこの言葉は、overlay が根拠付きで載せた組織に
  だけ使う。mcporigin 自身は外に向けて「公式」とは言わない（決定 3）。af は mcporigin の根拠をもとに、
  自分のメンバーへの af 自身の主張としてそう言う。
- `active` でないバージョンは、mcporigin では決して `first-party` にならない。`deleted` なら `warning`、
  `deprecated` なら、いつもの順で `warning`・`third-party`・`unconfirmed` のどれか。
- mcporigin からのバッジは、2 つの時刻を取り違えずに示す。判定が公開された時刻（`info.generatedAt`）と、
  リモートを読んだ時刻（`readAt`。なければ「未読」）。mcporigin のそのサーバーのページ
  （`https://mcporigin.dev/server/?name=<name>`）へのリンクを付け、そこで事実を 1 つずつ見られる。判定なしと
  テナント承認は af 自身のラベルで、判定もそのページもない。
- 測った行に当てはめると（mcporigin、2026-12-08）: Notion、Linear、Atlassian、Figma、Stripe、Vercel、GitHub は
  **公式**。GitHub は組織を通してだけで、名前空間が GitHub アカウントで、ホストが `githubcopilot.com` だから。
  `com.insightfulpipe/notion` と `io.github.pipeworx-io/notion_connect` は **第三者**。

### 3. 別のオープンなプロジェクト mcporigin が、根拠と判定を公開する

Registry の雑音は誰にとっても問題で、その判定には秘密情報がひとつも要らない。Registry のデータと、認証なしで
読める PRM と AS のメタデータだけで足りる。そこで、どのクライアントでも使える別のオープンなプロジェクト
mcporigin に置く。これは Registry のドキュメントが勧めている形で、下流の aggregator は、その aggregator を
名乗る `_meta` のキーの下に自分のメタデータを足す。

毎日のジョブが静的なファイルを作り、Cloudflare Pages で配る。いくつかの Pages Function は、問い合わせを
そのファイルに振り向けるだけ。公開するもの:

- **overlay。** 組織（表示名、登録可能ドメイン、GitHub の名前空間、ブランド語、既知の issuer）、委任先 IdP、
  Public Suffix List に載らずにサブドメインを配る共有プラットフォーム。GitHub 自身のサーバーや、
  `accounts.google.com` でサインインする Google の Workspace サーバーが、組織に対して first-party になれる
  のは、この方法だけ。変更は根拠付きの pull request で受ける。サーバーごとのページから開ける Issue の
  フォームで、ベンダーは誤った判定を報告したり、組織の追加を頼んだりできる。変更は誰でも提案できるが、
  承認するのは当面 mcporigin のメンテナーだけ。af は mcporigin の判定を表示するので、その承認が af のどの
  項目を公式とするかも決める。
- **観測。** 読むのは、サーバーが `active` で、種類が `streamable-http`、URL が `https` で変数を含まない
  リモート。1 回の実行で最大 12,000 件、1 ホストあたり 20 件まで、同時に 1 件ずつ、認証なしで、プロジェクト
  名を名乗る User-Agent で読む。読み直しの時期は種類で決まり、組織のリモートは毎日、それ以外の first-party の
  候補は毎週、残りは毎月。ただし時期が来ても読まれる保証はなく、観測は遅れることも、ないこともある。
  フィードはリモートごとに、`auth.kind`、OAuth なら選んだ issuer（伏せ字）、読んだものには `readAt` と
  その結果を公開する。
- **事実と段。** N・H・R・O・C・L・S、段（`warning`、`third-party`、`first-party`、`unconfirmed`）、
  first-party のリモートには `relativeTo`、運営者未確認のものには `unconfirmedBy` を、
  `_meta["dev.mcporigin/origin"]` の下に置く。フィードの形は Registry の汎用 API で、名前とリモートの URL での
  lookup（`/v0/lookup?name=|url=` と、それぞれ 256 個の静的なシャード）と、分割した平らなカタログもある。
- **shortlist。** `/v0/shortlist.json` は、最初に並べる価値のあるリモートを判定付きで並べた一覧。overlay の
  組織に対して first-party のものと、[Tranco](https://tranco-list.eu) の一覧で上位 10,000 に入るドメインに
  対して first-party のもの。どちらも active で、30 日以内に読めてまともな応答があり、OAuth なら S256 に
  対応していること。2026-12-08 には 102 サーバー、131 リモート、68 KB だった。人気が決めるのは選ぶことと
  並べることだけで、事実も段も変えない。人気は信頼の根拠にならない（ドメイン売買の会社が Tranco の上位
  1,000 に入っている）から。
- **言葉。** 外向けには判定を **first-party**（運営元一致）と呼び、決して「official（公式）」とは呼ばない。
  第三者が「公式」と言うと、ベンダーや MCP プロジェクトのお墨付きに読めてしまう。

### 4. shortlist は各テナントが取り込む

おすすめの一覧は af のリリースに同梱しない。各テナントが mcporigin の shortlist を取り込む。そうすれば
リリースを待たずに mcporigin に追いつき、admin は何が変わるかを見られる。

- **毎日取得し、検証する。** Control Plane は 1 日 1 回、決定 1 のガードのもとで `/v0/shortlist.json` を
  取得する。何かを取り込み待ちにする前に、`info.schemaVersion`、`info.source` が公式の Registry であること、
  `info.generatedAt` がテナントの持つ一覧より新しいこと、名前・バージョン・リモートの番号が重複しないこと、
  どの段と `relativeTo` も SPEC が定めるものであることを確かめる。形の崩れた公開や古い公開は退ける。取得の
  失敗や、shortlist がないこと（mcporigin は使える人気の一覧がないときは公開しない）は「利用できない」で
  あって、決して空の一覧ではない。
- **差分はリモートごと。** リモートは名前とリモートの番号で見分ける。差分には、増えたリモートと消えた
  リモート、そのほかのリモートのバージョン・URL・段・`relativeTo`・並び順の変化を示す。URL の変化は、パスとクエリーの
  キーも含めて、伏せ字の URL の前後を示す。伏せ字のせいで 2 つの URL が等しいか分からないとき（両方で部分や
  クエリーの値が置き換わっている）は、「URL が変わったかもしれない」と示し、変化なしとは決して示さない。
- **既定では確かめてから反映する。** テナントの admin が差分を見て反映する。承認はその公開と、差分を計算した
  もとの一覧に結び付き、反映は一度に一覧を置き換える。そのあいだにテナントの一覧が変わっていれば、差分を
  計算し直す。テナントは自動で反映するよう設定することもでき、そのときも同じく検証済みの公開を反映する。
  最初の一覧は admin が求めたときに取り込む。それまでテナントにおすすめはなく、検索は使える。失敗しても、
  反映済みの一覧も、確認待ちの差分も、そのまま残る。
- **テナントごとに持つ。** リモートごとに、名前・バージョン・リモートの番号と、バッジと差分に要る mcporigin の
  根拠（mcporigin が公開する伏せ字の URL、`tier`、名前かドメインを含む `relativeTo`、`unconfirmedBy`、issuer の
  ホスト、なければ欠ける `readAt`）。伏せ字のない URL は保存しない。一覧ごとに、`info.generatedAt`、`prominence.list`、テナントが反映した時刻。Console は 3 つの
  時刻を分けて示す。リモートを読んだ時刻、判定が公開された時刻、テナントが取り込んだ時刻。それ以外の事実は
  mcporigin のページにあり、届かないときは Console がそう示す。URL は shortlist からではなく Registry から
  読む。shortlist は URL を伏せ字で公開するから。
- **そのバージョンそのものから表示する。** Control Plane は項目ごとに、そのバージョンそのものと、その番号の
  リモートを Registry から読む。バージョンが消えた、`deleted` になった、またはその番号のリモートが
  `streamable-http` でない項目は並べず、読めなかった項目は利用できないと表示する。別のバージョンや番号に
  繰り上げることは決してしない。新しいバージョンは、のちの shortlist で届く。
- **mcporigin に届かないときは、** 最後に取り込んだ一覧を、その日付とともに使い続け、Console は最後の取得が
  いつ、なぜ失敗したかを示す。

### 5. トークンの行き先は、追加時とサインインのたびに af が確かめる

段は mcporigin の判定から表示する。トークンの行き先は Agent 自身が確かめる。mcporigin の観測と、メンバーが
サインインする瞬間とのあいだに変わりうるのは、これだけだから。

- **追加時に**、Agent の probe がリモートの PRM を読み、今と同じく issuer を選ぶ。mcporigin が issuer を
  観測していて、probe の issuer が別のホストにあれば（小文字と ASCII の形にして比べる。公開される issuer は
  伏せ字なので、比べるのはホストだけ）、判定にかかわらずその項目は **要注意**（「トークンの発行元が、
  mcporigin が <日付> に観測したものと違う」）。probe が見つけた issuer 全体を `catalog_ref` に記録する。
- **比べる相手がないとき**（観測がない、issuer のない観測、ほかのレジストリの項目）は、Console がバッジの横に
  「issuer は mcporigin と比べていない」と示し、ホストを確かめたかのようには決して見せない。
- **失敗した、または決め手のない probe** は issuer を記録せず、probe が成功するまで追加は待つ。
  `catalog_ref` に「OAuth なし」と記録するのは、リモートがトークンなしで 2xx を返し、PRM を公開していない
  ときだけ。そうしたリモートがあとでトークンを求めたら、そのサインインはほかと同じく issuer の変更で、
  確認のために止まる。
- **サインインのたびに**、`catalog_ref` を持つ定義では、probe がいま選んだ issuer を報告する。それが記録した
  issuer と違えば、ブラウザーをどこかへ送る前にサインインを止める。Console は新しい issuer を mcporigin の
  今の判定とともに見せ、メンバー（テナントの定義なら admin）に確認を求める。
- **Registry があるバージョンを `deleted` にしたとき**、そこから作った定義には `statusMessage` 付きの要注意
  バッジが付き、テナントの admin に通知が行く。勝手には何も消さない。ADR 0031 は、遠くの信号で MCP が
  消えることを却下している。
- **URL が変わった新しいバージョン** は、それ自身の判定で表示する。取り込むのは人の編集で、ADR 0119 では
  どの URL 変更とも同じく、その編集でサインインが終わる。

### 6. バッジが止めること、止められないこと

- **メンバー向けのテナントポリシー。** 「メンバーがカタログから追加できるもの: 公式のみ / 掲載者自身の
  ドメインも / 要注意以外すべて」。まだ選んでいないテナントの既定は「公式のみ」。いちばん狭い段階で、
  admin が広げられるし、ほかのサーバーが要るメンバーは今まで通り URL を打てる。
  テナント承認（決定 7）は、公式を認めるところで認める。要注意の項目は、メンバーはカタログから一切追加
  できない。
- **テナント配布。** admin は `deleted` 以外のどの項目も配布できる。第三者・要注意・判定なしの項目には、
  理由を繰り返す確認が要る。監査行には、確認した時点のバッジ、mcporigin の `readAt`、probe の issuer を
  記録する。
- **egress。** 項目を追加すると、その URL のホストと認可サーバーのホストを、許可リストの `proposed` 行として
  申請する（ADR 0031 の Results、ADR 0122）。承認はしない。
- **境界ではない。** メンバーは今もふつうのフォームに URL を打てるし、ターミナルで CLI 自身の `mcp add` を
  実行できる。ポリシーはふつうのフォームを制限しない。制限しても `mcp add` は止められず、Console を境界の
  ように見せるだけだから。バッジは情報を伝え、Console の操作を誘導するだけ。リクエストを止めるのは egress の許可リスト。
  「公式のみ」を強制と読む人がいないよう、メンバー向けガイドにそう書く。

### 7. ほかのレジストリ

テナントは、同じ API を話すレジストリの URL（社内のサブレジストリなど）を足せる。

- その名前は公式の Registry のものではなく、mcporigin も判定しない。公式の Registry の名前と同じ名前が
  あっても何の証明にもならず、一致したからといって判定を得ることはない。その項目は **判定なし**。
- admin はそのレジストリを「テナント管理」と指定できる。その項目には、そのレジストリ名を書いた
  **テナント承認** バッジが付く。決して「公式」とは呼ばない。
- 決定 5 のトークンの確認は、サインインのたびにほかの項目と同じく当てはまる。追加時には比べる観測が
  ないので、Console がそう示す（決定 5）。
- テナントのレジストリは、Control Plane が Registry と同じガードで取得する。admin 専用で、読むのは
  リモートの項目だけ（ADR 0031 決定 2）。

## 却下した案

- **Registry に載っていることを「公式」とする。** Registry 自身が URL を確かめないと言い、利用側に URL から
  所有を推測しないよう求めている。
- **`publisher-provided` のメタデータを読む**（`verifiedPublisher`、`authentication`、カテゴリ）。掲載者自身の
  文章だから。
- **すべての事実と段を af で計算し直す**（この ADR の 2026-12-08 の改訂。事実の Go での実装、overlay の固定
  スナップショット、af 独自の `verified.json` と、その固定値を見張る CI）。同じメンテナーが保つ mcporigin の
  `SPEC.md` の 2 つ目の実装になり、守る対象はバッジが担っていない境界。af でなければならない唯一の確認、
  つまりトークンがいまどこへ行くかは af に残す（決定 5）。
- **shortlist を af のリリースに同梱する。** おすすめがリリースと同じだけ古くなり、更新のたびに af への
  pull request が要る。テナントが取り込む形（決定 4）なら mcporigin に追いつき、admin は変更を 1 つずつ見られる。
- **カタログ全体を持つ別プロジェクト**（Registry に取って代わる、models.dev 的なサーバーの一覧）。すべての
  サーバーを正しく保つ場所が 2 つに増えるし、サーバーの一覧はすでに Registry にある。mcporigin は Registry に
  根拠を足すもので、取って代わるものではない。
- **mcpservers.org などの人が選んだ一覧を出どころにする。** 機械で読めるデータも認証の欄もなく、
  有料の掲載が順位の一部になっている。
- **新しいバージョンの URL に自動で追従する。** それこそ、Registry のバージョンが変更できないことでは防げない
  すり替え（rug pull）。
- **Registry をまるごと Control Plane に写す**（この ADR が最初に決めた、`updated_since` での 1 時間ごとの
  同期と保存）。どの配備のデータベースにも約 61,000 のサーバーを持たせることになる。それで得たいのは、
  先に並べる 100 件と、残りの検索だけで、検索は Registry 自身の `search` でできる。見張りが要るのは
  カタログから作った定義だけで、それは少ない。
- **first-party のリモートをすべて「公式」と呼ぶ。** 2026-12-08 には 29,434 件のリモートが自分の
  ドメインに対して first-party で、この言葉ではメンバーの目当てのサービスを選び出せなくなる（決定 2）。
- **人気の順位を根拠に使う。** 順位は買えるし操作もでき、ドメイン売買の会社が上位 1,000 に入っている。人気は
  おすすめを選ぶのにだけ使う（決定 3 と 4）。

## 未決事項

なし。2026-12-09 に決着した（#6082）: メンバーの既定は公式のみ（決定 6）。ポリシーはふつうの URL フォームを
制限しない（決定 6）。運営者未確認と判定なしの検索結果は「すべて表示」の切り替えの後ろに置く（決定 1）。
overlay の変更を承認するのは、当面 mcporigin のメンテナーだけ（決定 3）。

それ以前に決着したこと: L の閾値は mcporigin で Registry 全件に対して調整した（不成立 31 件、うち誤り
21 件が、14 件、うち誤り 3 件になり、それを受け入れた。正解データはそのリポジトリにある）。ライセンスはコードが
Apache-2.0、データが Registry のデータと同じ CC0-1.0 で、置き場所は Cloudflare Pages。おすすめ以外の項目を
検索の前に出すかは決定 1 が答えている。出さない。

## 影響

- **mcporigin**（このリポジトリの外の別リポジトリ）: フィードのスキーマと事実・段の仕様、overlay とその
  レビューの規則、定期的な観測、shortlist を含む `mcporigin.dev` での公開。2026-12-06 から構築済みで公開中
  （フェーズ 1）。
- **Control Plane:**
  - Registry のクライアント（検索、`versions/latest`、1 バージョン）と mcporigin のクライアント（lookup、
    shortlist）。どちらもガード付きで、短いキャッシュを持つ
  - テナントのおすすめの一覧: 毎日の取得、差分、確認後または自動での反映
  - `catalog_ref` を持つ定義の、毎日の status の確認
  - カタログの API と、mcporigin の段からバッジへの対応
  - テナントの定義の `catalog_ref`
  - テナントポリシーとレジストリ
  - egress の申請
  - 配布の確認の監査
- **Agent:**
  - ユーザーの定義の `catalog_ref`
  - 追加時の issuer のホストの比較と、サインイン開始時の issuer の比較（probe はすでに選んだ issuer を報告する）
- **Console:**
  - カタログの画面
  - mcporigin のページへのリンク付きのバッジ
  - probe を走らせる追加の流れ
  - 「issuer が変わった」の確認
  - admin 向けの、おすすめの一覧の差分
  - 新しいバージョンの表示と、削除されたバージョンの通知（通知はこれだけ。Notes の M を参照）
  - ポリシーとレジストリの設定
- **ガイド:**
  - メンバー向け: バッジの意味、誰が判定しているか、バッジがしないこと
  - admin 向け: ポリシー、おすすめの一覧、テナントのレジストリ、配布の確認
  - 運用向け: カタログの egress（Registry と `mcporigin.dev`）と、それを切る方法
- **変わらないもの:** Workspace プリセット（ADR 0146）は自前のフォームのまま。テナントのクライアントも受け取る
  から。
- **フェーズ:**
  1. mcporigin のスキーマ、overlay、毎日の観測（済み: https://mcporigin.dev）
  2. Registry と mcporigin のクライアントとバッジの対応。上の測った行を、記録した応答に対する表のテストにする
  3. メンバー向けカタログ、追加の流れ、それを制限するテナントポリシー、サインイン時の確認
  4. テナントのおすすめの一覧と配布
  5. テナントのレジストリ

## Notes

- **2026-12-05 に読んだ資料:**
  - modelcontextprotocol.io/registry: about、authentication、remote-servers、moderation-policy、
    registry-aggregators、versioning、faq、terms-of-service
  - github.com/modelcontextprotocol/registry: README、`docs/reference/api/openapi.yaml`、
    `generic-registry-api.md`、`official-registry-api.md`、`official-registry-requirements.md`、
    `internal/auth/blocks.go`
- **mcporigin の 2026-12-08T10:37:36Z の公開データ**（スキーマ 3、仕様 0.13-draft）: 60,873 サーバー、
  62,348 リモート。`notable.json` には、ドメインに対して first-party のリモートが 29,434 件、組織に対して
  first-party のものが 64 件あった。shortlist は 102 サーバー、131 リモート（うち 62 件は 25 の組織から、
  69 件は人気から）で、Tranco の一覧 `648YX` を使っていた。ほかに mcporigin から引いた数字は、測った実行と
  ともにその `SPEC.md` にある。
- **それらの資料で確認できなかったこと:**
  - HTTP で `example.com` を証明すると `com.example.sub/*` まで及ぶか
  - API の `limit` の上限
  - 名前を譲渡できるか

  どれも mcporigin の判定を変えない。その H は、どの証明方法で覆われたかにかかわらず、ホストが名前空間
  自身のドメインの中にあることを求める。
- **2026-12-05 にワークスペースから、認証なしで測ったもの:** `GET /v0/servers?limit=100` と、上に挙げた
  `search` の結果。表のサーバーごとに、`tools/list` の POST、それが示した PRM、その issuer の RFC 8414 の文書。
  「登録経路」は、その文書に `registration_endpoint`（DCR）と `client_id_metadata_document_supported`（CIMD）が
  あるかどうか。どのサーバーにもサインインはしていない。
- **名前。** `mcporigin.dev` は 2026-12-05 には空いていて、同じ週にこのプロジェクトのために登録した。
  リポジトリとサイトは 2026-12-07 から公開している。
- **2026-12-10 にフェーズ 3 で決めたこと**（#6081、パート 1〜5）。上の決定が選択の余地を残していた点は、
  フェーズ 3 で次のようにした。
  - A. 毎日の確認（決定 1）では、メンバーの定義を列挙できない。定義はメンバーのワークスペースにあり、
    停止中は届かないため。代わりに Control Plane は、レジストリ・名前・バージョンをキーにした、メンバーに
    依存しない状態表を持つ。追加のたびにその根拠を記録し、Console の状態の問い合わせが、追加の根拠のある
    メンバーの定義のバージョンについて、そのメンバーの claim を更新する。確認するのは claim のある
    バージョンだけ。
  - B. テナントの定義には、まだ `catalog_ref` 列を付けない。フェーズ 3 にはカタログからテナントの定義を
    追加する経路がないため。列、変わった発行者を管理者が確認すること、削除されたバージョンの管理者への
    通知は、カタログからの配布（フェーズ 4）と一緒に入れる。
  - C. 「OAuth なし」（決定 5）は確定したプローブの結果で、サーバーがサインインを求めずに応答したことを
    いう。protected resource の取得がタイムアウトした場合は判断できないとして、追加を止める。
  - D. 追加のときに外向きの許可リストへ申請するホスト（決定 6）は、ワークスペースが接続するものとする。
    リモート、その protected resource metadata、発行者、トークンと登録のエンドポイント。認可
    エンドポイントは含めない。開くのはメンバーのブラウザーだけのため。
  - E. 追加では mcporigin の伏せ字にした観測とホストを比べる（決定 5）。サインインでは、追加のときに
    記録した発行者の全体と完全一致で比べる（ルートの末尾の `/` は除く）。
  - F. ポリシー（決定 6）は、Control Plane が追加のときに新しく読んだバッジへ、Agent がテストする前に
    1 回だけ適用する。mcporigin が観測したものと別のホストの発行者は、Agent が独自に拒否する。2 回目の
    ポリシーの読み取りはなく、Agent の応答にバッジは含まない。
  - G. 追加と確認では、サーバー名ごとの mcporigin の lookup を読み、そのすべてのリモートの判定を受け取る。
    shard（1 つ約 300 KiB）は読まない。
  - H. 変わった発行者を確認することは追加ではないので、テナントのポリシーは適用しない。メンバーは URL を
    入力しても同じことができるため。確認には mcporigin のいまの判定を、警告も含めて表示する。
  - スイッチ: `AF_MCP_CATALOG` が未設定・空・`1`・`true`・`on`・`yes` なら有効、`0`・`false`・`off`・`no`
    なら無効、それ以外の値は警告を出して無効（値の前後の空白と大文字・小文字は区別しない）。変数を設定せずに
    更新したデプロイメントでは有効になる。URL に変数を持つリモートは表示するが、カタログからは追加できない。mcporigin
    もそれを読まない。検索には、共有の同時実行数の上限と 5 分のキャッシュのほかに、メンバーごとの制限は
    設けない。
- **2026-12-12 にフェーズ 4 で決めたこと**（#6081、パート 1〜6: #6119、#6127、#6128、#6131、#6135、
  #6140、#6142、#6143、#6148、#6151、#6160、#6165、#6166）。決定 4 と 5 が選択の余地を残していた点は、
  フェーズ 4 で次のようにした。
  - I. カタログから配布したテナントの定義は `catalog_ref` を持つ。配布したときのレジストリ・名前・
    バージョン・リモートの番号・URL・発行者である。通常の保存では、URL、サインインの種類、OAuth の
    発行者（固定と同じクライアントの発行者、または空にするのは可）、認証情報を入れる人（`user_secret`）
    を変えられず、ストアが 409 `mcp_catalog_pinned` を返す。メタデータの編集と登録済みクライアントの
    削除はできる。bearer とヘッダーの欄は Console でだけ固定する。ヘッダーは毎回新しい nonce で暗号化
    されストアでは比べられず、カタログはヘッダー付きのリモートを配布しないため。固定された定義を変える
    方法は、別のバージョンの採用、新しい発行者の確認、URL による通常の定義のどれかである。
  - J. ワークスペースは、トークンの交換・更新・取り消しの前に Control Plane で現在の固定を確かめ、
    ほかでは確かめない。手元のアクセストークンの提示は確かめない。行き先はサーバーの URL で、発行者が
    動いただけでは変わらないため。そのため変更のあとまだポーリングしていないワークスペースは、次に
    ポーリングが成功するまで（およそ 5 分。失敗が続けば延びる）手元のトークンを提示できる。そのポーリングで
    期限のないトークンも終わる。失敗が続く間に早く終わらせられるのはトークン自身の有効期限だけである。
    現在の固定の応答は 1 リクエストぶんで、その間に確定した確認をまたいで 1 リクエストが通ることがある。
    オーナーが受け入れた。プロキシも確認応答のプロトコルも作らない。固定の世代を最初に届けるポーリングは、
    古い Agent が世代なしで記録した grant を終わらせる。
  - K. 現在の固定の確認（#6142）より古い Agent は拒否せず受け入れる。固定を受け取らない Agent
    （v0.56.0 までのすべてのリリース）は、固定された行を通常のテナントの定義として扱う。固定を読むが現在の
    確認を持たない Agent（#6128 はあるが #6142 はない）は、取得した固定を使う（別の発行者の grant を除き、
    変わった定義のサインインの完了を拒む）が、交換や更新のときに Control Plane に確かめないので、変更を
    取得するまでは古い発行者で更新できる。前者は古い発行者で更新を続けられる。これはアップグレードガイドに書くもので、保証ではない。固定をすでに
    持っている Agent は、ロールバックした Control Plane が固定を送らなくなっても、同じ URL の定義については
    固定を保ち、現在の固定を返す経路が 404 の間は、固定された定義の交換と更新をすべて拒否する
    （Control Plane より新しい Agent も同じ）。
  - L. 確認待ちの発行者を設定するのは、固定された OAuth の定義への、拒否されたサインインだけである。
    メンバーの Agent が出会った発行者を報告し、最初の報告が、管理者が発行者を確認するかバージョンを
    採用して消すまで残る。消えると新しい報告を受け付ける。テナントの有効なメンバーなら誰でも置ける。
    参考情報であり、決めるのは確認のときの管理者自身の接続テストである。
  - M. 知らせるのは、固定したバージョンの消失だけである。Registry の `deleted`、またはその正確な
    バージョンの 404。それを持つ有効なテナントの有効なテナント管理者それぞれに、消失ごとに 1 回
    （受信者をキーにした配信台帳）。変わった発行者、新しいバージョン、変わったバッジは、状態の表示に
    任せる。毎日の確認が追うテナントの定義のバージョンは、デプロイメント全体で異なるもの 10,000 件までで、
    レジストリ・名前・バージョンの組ごとに 1 件（固定しているテナントの数によらない）、古い定義から順である。
  - N. おすすめリストは Control Plane が取得する。起動時と 10 分ごとに時期を確かめ、デプロイメント全体の
    lease のもとでおよそ 1 日 1 回取得し、掲載された正確なバージョンを Registry から読む。掲載は、
    公式の Registry がいま返すリモートを表しているときだけメンバーに見せる。バッジは、適用した公開版に
    保存した mcporigin の判定と、Registry でのいまのバージョンの状態を組み合わせたもので、掲載にはその
    公開版の日付を付ける。オーナーの判断で、専用のスイッチ `AF_MCP_CATALOG_FEATURED` を設けた（デフォルトは有効で、
    `AF_MCP_CATALOG` と同じように読む。ECS ではパラメータ `McpCatalogFeatured`）。無効にすると、候補リストを
    取得せず、掲載バージョンを先読みせず、自動適用もしないが、カタログのほかの機能はそのまま動く。
    `AF_MCP_CATALOG=off` が優先する。配布・確認・毎日の確認は、フェーズ 3 からある
    Registry と mcporigin の読み取りを使う。フェーズ 4 で新しく加わる取得経路は、候補リストと掲載バージョンの
    読み取りだけである。カタログは引き続きデフォルトで有効で、デフォルトを変えるものはない。
