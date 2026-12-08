# 0150. 公式 MCP Registry を読む MCP カタログと、別のオープンなプロジェクトが公開する根拠をもとに、af が自分で確かめられる結び付きから計算する「公式」バッジ

[English](0150-mcp-catalog.md) | 日本語

- Status: **提案**（2026-12-05。mcporigin の公開後、2026-12-08 に改訂）。af 側は何も実装していない。
  Registry に関する事実は 2026-12-05 に MCP Registry のドキュメントとリポジトリから読んだもの。サーバーに
  関する事実は同じ日に、ワークスペースから認証なしのリクエストで測ったもの。mcporigin から引いた数字は、
  2026-12-08 の公開データによる（Notes 参照）。
- 関連: [0031](0031-mcp-registry.ja.md)（af 自身のサーバーレジストリとテナント配布。このカタログの書き込み先）/
  [0119](0119-mcp-client-oauth.ja.md)（登録済みサーバーの OAuth。この ADR が判定する認可サーバーを、その
  probe が報告する）/ [0146](0146-google-workspace-mcp.ja.md)（Workspace プリセット。これまで唯一の、
  コードに書かれたカタログ項目。issuer ごとの表はコードに残す）/
  [0122](0122-egress-gateway.ja.md)（egress の許可リスト。これが引き続きセキュリティ境界）/
  [0149](0149-mcp-call-metering.ja.md)（同じリレーでの計測）

以下で「af のレジストリ」は ADR 0031 のメンバー単位・テナント単位の一覧を指す。「Registry」は
`registry.modelcontextprotocol.io` の公式 MCP Registry を指す。「mcporigin」は決定 3 の別のオープンな
プロジェクトで、https://github.com/k-k1/mcporigin にあり、https://mcporigin.dev で公開している（コードは
Apache-2.0、データは CC0-1.0）。事実の定義はその `SPEC.md` が正本で、この ADR は af が頼る部分を挙げる。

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
ものの大半は誰も探さない小さなサービス（決定 4）。メンバーに要るのは 2 つで、最初から目当てのサービスが
並んでいることと、それ以外を探せる検索。

- **おすすめ。** 検索の前に並べる項目は、mcporigin の shortlist（`/v0/shortlist.json`、決定 3）の固定
  スナップショットで決め、リリースに同梱する。スナップショットが決めるのは、何を先に、どの順で並べるかだけ。
  各項目の Registry のデータは Registry から読み、バッジは af が計算する。
- **検索。** Console の検索は、Control Plane が Registry の `GET /v0/servers?search=…&version=latest` に
  渡し、結果を短い時間だけキャッシュする。見せるのは `type: streamable-http` のリモートだけで、旧 HTTP+SSE の
  リモートは捨てる。
- **出どころ。** 既定は公式の Registry。配備ごとに差し替えられ、テナントは同じ API を話す自前の
  サブレジストリを足せる（決定 7）。egress のない配備はカタログを切る。そのときはおすすめも出さない。
  おすすめにも Registry が要るから。
- **ガード。** どの取得にも CIMD の取得と同じガードを付ける（公開アドレスにだけ接続し、リダイレクトに
  従わない）。
- **観測。** 画面に出す項目について、mcporigin の lookup（`/v0/lookup?name=`、または静的な
  `/v0/by-name/<shard>.json`）を同じガードで取得し、名前とバージョンで突き合わせる。使うのはその観測だけ
  （決定 3）。届かないときもカタログは動き、R は Agent が probe するまで不明のまま。
- **カタログから作った定義** だけが、Control Plane が持ち続ける Registry のデータ。1 日 1 回、`catalog_ref`
  （決定 5）ごとに `GET /v0/servers/{name}/versions/{version}` を読み、新しいバージョンに気づくために
  `versions/latest` も読む。
- **カタログは追加するだけで、保守はしない。** カタログから作った定義は出どころを記録する（`catalog_ref`:
  レジストリ、名前、バージョン、追加時に判定した URL と issuer）。Registry に新しいバージョンが出ても、
  定義は変わらない。Console は新しいバージョンがあることを示し、それが別のホストへ移るならそう言う。

### 2. 「公式」は af が確かめる結び付きであって、読み取る主張ではない

af が項目を公式と呼ぶのは、次の 3 つを同じ 1 者が握っていると、af 自身で確かめられたときだけ:

1. 公開された名前
2. メンバーのリクエストが向かうホスト
3. メンバーのトークンの発行元

説明文の言葉、掲載者が書いた `_meta` のフラグ、Registry に載っていること自体は、どれも根拠にしない。

リモートごとに計算する事実（ホストに変数があるときは、値を入れたあと）:

| 事実 | 成り立つ条件 | 計算する場所 |
|---|---|---|
| **N** 名前空間 | 名前の名前空間が逆 DNS であること。そのドメイン D は名前空間を逆にしたもの（`com.figma.mcp` なら `mcp.figma.com`）。`io.github.*` の名前空間は GitHub アカウントを証明するだけで、D を持たない。 | CP、表示時 |
| **H** ホストの結び付き | URL が `https` で、ホストが IP リテラルではなく、ホストが D そのものか D のサブドメインであること。ただし、ホストがプラットフォームのアカウント（`workers.dev` や `vercel.app` のような private セクションの public suffix の下の名前、または overlay が載せた共有プラットフォームの下の名前）なら結び付かない。その名前空間が証明するのは、どのアカウントが出しているかだけだから。 | CP、表示時 |
| **R** 登録可能ドメインの一致 | ホストの登録可能ドメイン（Public Suffix List による eTLD+1、private セクションも含む）が、認可サーバーの issuer のそれと等しいこと。overlay（決定 3）に載った委任先 IdP の上にあることも成立とみなし、そうと表示する。R が対象外になるのは、トークンなしで 2xx を返したときだけ。届かないリモートや、エラーを返すリモートを「OAuth なし」とはみなさない。 | Agent の probe、追加時と毎回のサインイン時。一覧では mcporigin が観測した issuer から |
| **O** 組織 | 名前空間・ホスト・issuer のすべてが、af が固定した overlay のスナップショット（決定 3）にある 1 つの組織に属すること。 | CP（名前空間、ホスト）、Agent の probe（issuer） |
| **C** ブランドの主張 | タイトル・名前・説明・`websiteUrl` が overlay の組織のブランド語かドメインに触れているのに、ホストがその組織の外にあること。 | CP、表示時 |
| **L** 紛らわしさ | D またはホストの登録可能ドメインが、組織のものではないのに、その骨格（紛らわしい文字を畳み、IDN を復号したもの）が組織のブランド語と紛らわしいこと。具体的には、骨格が同じ、6 文字以上の語との編集距離が 1、別の登録可能ドメインのラベルに語がまるごとの部分として入っている、または 5 文字以上の語が接頭辞か接尾辞として入っている（`notion-mcp.com`）。overlay が一般語と印を付けた語は、まるごとの部分か偽装のときだけ数える。mcporigin で Registry 全件に対して調整済み（その `SPEC.md` の Calibration）。 | CP、表示時 |
| **S** 状態 | そのバージョンの Registry 上の status。 | CP、表示時 |
| **V** 検証済み | af の `verified.json`（決定 3）にその名前の項目があり、URL と issuer が固定値と等しいこと。 | CP、表示時（URL）、Agent の probe（issuer） |

登録可能ドメインが効くのは、Public Suffix List の private セクションがあるから。`stripecheckup.vercel.app` の
`app.vercel.stripecheckup` は、それ自身の登録可能ドメインの上にあり、決して Vercel のものではない。そのうえ、
これは結び付きもしない。名前空間の証明はそのアカウント名でファイルを置くことで済み、それはどの Vercel
アカウントにもできる。だから証明できるのは、`io.github.*` の名前空間と同じく、どのアカウントが出しているか
だけで、誰が握っているかではない。そうしたアカウントでサーバーを動かす組織は、overlay にそのアカウントを
載せ、O で結び付く。mcporigin は 2026-12-08 に、プラットフォームのアカウント上のリモートを 719 件数えた。
`golang.org/x/net/publicsuffix` はすでに Control Plane の依存にある。

### 3. 根拠は別のオープンなプロジェクト mcporigin が公開し、af はどのバッジも自分で計算し直す

Registry の雑音は誰にとっても問題で、決定 2 には秘密情報がひとつも要らない。Registry のデータと、認証なしで
読める PRM と AS のメタデータだけで足りる。そこで汎用の部分は、どのクライアントでも使える別のオープンな
プロジェクト mcporigin に置く。af は af 自身のものだけを持つ。これは Registry のドキュメントが勧めている形で、
下流の aggregator は、その aggregator を名乗る `_meta` のキーの下に自分のメタデータを足す。

**mcporigin が公開するもの。** 毎日のジョブが静的なファイルを作り、Cloudflare Pages で配る。いくつかの
Pages Function は、問い合わせをそのファイルに振り向けるだけ。

- **overlay。**
  - **組織。** 組織ごとに、表示名、登録可能ドメイン、GitHub の名前空間、ブランド語、既知の issuer を持つ。
    たとえば GitHub は `github.com` と `githubcopilot.com` に `io.github.github`、Google は `google.com` と
    `googleapis.com`。GitHub 自身のサーバーや、`accounts.google.com` でサインインする Google の Workspace
    サーバーを公式と呼べるのは、この方法だけ。
  - **委任先 IdP。** ベンダーの代わりにトークンを発行する IdP のホスト。それを使うベンダーを実測できた
    ときにだけ足す。
  - **共有プラットフォーム。** Public Suffix List に載っていないのに、無関係な人々にサブドメインを配る
    ドメイン（`chatgpt.site`、`sslip.io`）。その下の名前はプラットフォームのアカウント（決定 2 の H）。

  変更は根拠付きの pull request で受けてレビューする。サーバーごとのページから開ける Issue のフォームで、
  ベンダーは誤った判定を報告したり、組織の追加を頼んだりできる。
- **リモートごとの観測。** Registry の読めるリモートすべてについて、1 回の実行で 1 ホストあたり 20 件まで、
  同時に 1 件ずつ、プロジェクト名を名乗る User-Agent で読む。組織のリモートは毎日、それ以外の first-party の
  候補は毎週、残りは毎月読み直す:
  - PRM の `resource` と認可サーバー
  - 選んだ issuer
  - その issuer が S256・DCR・CIMD を提供しているか
  - それぞれを読んだ時刻
- **事実と判定。** N・H・R・O・C・L・S と段、運営者未確認のリモートにはその理由 1 つ（`unconfirmedBy`:
  `not-read`、`github-namespace`、`platform-account`、`issuer-unknown`、`host-not-in-namespace`、
  `status-not-active`）を、すべて `_meta["dev.mcporigin/origin"]` の下に置く。フィードの形は、決定 7 が
  テナントのレジストリとして読める Registry の汎用 API（ページ送りと、名前ごとの `versions/latest`）、
  名前とリモートの URL での lookup（`/v0/lookup?name=|url=` と、それぞれ 256 個の静的なシャード）、
  分割した平らなカタログ。
- **shortlist。** `/v0/shortlist.json` は、最初に並べる価値のあるリモートの一覧。overlay の組織に対して
  first-party のものと、[Tranco](https://tranco-list.eu) の一覧で上位 10,000 に入るドメインに対して
  first-party のもの。どちらも active で、30 日以内に読めてまともな応答があり、OAuth なら S256 に対応して
  いること。共有プラットフォームは順位を持たない。2026-12-08 には 102 サーバー、131 リモート、68 KB だった。
  人気が決めるのは選ぶことと並べることだけで、事実も段も変えない。人気は信頼の根拠にならない（ドメイン
  売買の会社が Tranco の上位 1,000 に入っている）から。順位そのものは再配布せず、ファイルは固定した一覧の
  ID を示す。
- **言葉。** 外向けには判定を **first-party**（運営元一致）と呼び、決して「official（公式）」とは呼ばない。
  第三者が「公式」と言うと、ベンダーや MCP プロジェクトのお墨付きに読めてしまう。

**af がそれをどう使うか:**

- **overlay の固定スナップショット**（`control-plane/internal/mcpcatalog/origin-overlay.json`）をリリースに同梱し、
  実行時に取りに行くことはない。スクリプトが mcporigin のタグ付きリリースから作り直し、手では編集しない。
  更新は、追加・削除・変更された組織をすべて見せる pull request として届く。これらのドメインを変えられる者が、
  メンバーのトークンの行き先を選べてしまうので、コードの変更と同じレビューを通す。
- **shortlist の固定スナップショット**（`control-plane/internal/mcpcatalog/featured.json`）を、同じスクリプトが
  同じリリースから作る。中身は名前・バージョン・リモートの番号だけで、並びは mcporigin のまま。これが決定 1 の
  おすすめになる。決めるのは何を先に並べるかだけで、ほかには何も決めない。おすすめのリモートにも af 自身の
  バッジが付くので、shortlist に誤った項目があれば、そのとおりに見える。
- **使うのは観測だけで、判定は使わない。** af はすべての事実と段を、自分のスナップショットで自分で計算する。
  フィードから取るのは、mcporigin が観測した issuer だけで、それを一覧の R の入力にし、日付とともに表示する。
  mcporigin 自身の判定は読まない。だからフィードが乗っ取られても、一覧の項目に古いか偽の issuer を
  貸せるだけ。追加とサインインには必ず Agent 自身の probe を使い（決定 5）、それが観測と食い違えば
  その項目は要注意になる。
- **af 自身の項目** は `control-plane/internal/mcpcatalog/verified.json` に残す。af に依存していて、
  ほかのクライアントには意味がないから。Registry の名前ごとに、次を持つ:
  - 固定した URL と issuer
  - scope の束
  - 共有サインインのグループ名（ADR 0146）
  - af での実機確認の日付とエージェントの種類

どちらのファイルも認可パラメーターを持たない。ADR 0146 決定 2 は、issuer ごとの振る舞いをコードの表に置いている。
`prompt` や `access_type` を足せるデータは、カタログのデータを振る舞いに変えてしまう。

### 4. リモートごとにバッジは 1 つ。決まった順に選び、必ず「誰の」を書く

条件が最初に成り立った段がバッジになる:

| 段 | 条件 | バッジが示すもの |
|---|---|---|
| **要注意** | L、または S が `deleted`、または委任先 IdP ではない issuer に対して R が成り立たない、または URL が `https` でないかホストが IP リテラル | 理由 |
| **第三者** | C | ブランドと実際の運営者:「Notion 用・運営は insightfulmcp.com」 |
| **検証済み・公式** | V かつ S が `active` | 組織と、実機確認の日付 |
| **公式** | S が `active` かつ O | 組織:「公式: Notion」 |
| **掲載者自身のドメイン** | S が `active`、N と H と R、かつホストがプラットフォームのアカウントではない | D:「掲載者自身のドメイン notion-helper.example で運営」 |
| **運営者未確認** | それ以外 | 掲載者の名前空間、その理由（mcporigin の `unconfirmedBy` と同じ値を af が計算）、Registry は URL を確かめないという事実 |

- **公式には組織が要る。** 2026-12-08 の mcporigin のフィードでは、自分のドメインに対して first-party の
  リモートが 29,434 件、overlay の組織に対して first-party のものが 64 件あった。N と H と R が示すのは、名前を
  出した者がホストも動かし、トークンも出していること。見せる価値はあるが、29,000 の小さなサービスを
  「公式」と呼べば、メンバーが探している 64 件が埋もれる。だからこの言葉は、overlay が根拠付きで載せた組織か、
  af 自身の検証にだけ使う。
- `deprecated` は、公式・検証済み・公式・掲載者自身のドメインを運営者未確認に下げる。`statusMessage` を表示する。
- Agent が probe する前は、R を mcporigin の最新の観測から取り、バッジにはその日付とともにそう書く。
  観測がなければ、一覧では N と H を満たす項目、または issuer なしで分かる範囲で O を満たす項目を
  「トークン発行元は追加時に確認」と表示する。OAuth が要らないサーバーには issuer がないので、R は関係しない。リクエストの
  行き先を決めるのは URL だけ。
- どのバッジも、何に対するものかを示すドメインか組織なしには出さない。
- どのバッジも、根拠になった事実を開ける。事実ごとに、成立・不成立・未確認のどれかを付ける。たとえば
  「掲載者は notion.com を証明済み（Registry）」「mcp.notion.com は notion.com の中」「トークンの発行元
  mcp.notion.com は notion.com の中」。
- 測った行に当てはめると:
  - Notion、Linear、Atlassian、Figma、Stripe、Vercel は **公式**。どれも overlay に載っている。overlay が
    なければ **掲載者自身のドメイン** になる。
  - GitHub は O を通ってだけ **公式**。名前空間が GitHub アカウントで、ホストが `githubcopilot.com` だから。
  - `com.insightfulpipe/notion` は、overlay が Notion のブランドを載せたあと **第三者**。
  - `io.github.pipeworx-io/notion_connect` も **第三者**。
  - overlay がなければ、その 2 つは運営者未確認になる。どちらも公式には決してならない。

### 5. サインインのたびに確かめ直し、追加したときの判定を信じ続けない

段は表示するたびに、その入力から計算する。保存するのは入力だけ。

- **サインインのたびに**、`catalog_ref` を持つ定義では、Agent の probe がいま選んだ issuer を報告する（今も
  している）。それが追加時に記録した issuer と違えば、ブラウザーをどこかへ送る前にサインインを止める。
  Console は新しい段を見せ、メンバー（テナントの定義なら admin）に確認を求める。
- **Registry があるバージョンを `deleted` にしたとき**、そこから作った定義には `statusMessage` 付きの要注意
  バッジが付き、テナントの admin に通知が行く。勝手には何も消さない。ADR 0031 は、遠くの信号で MCP が
  消えることを却下している。
- **URL が変わった新しいバージョン** は、それ自身の段で表示する。取り込むのは人の編集で、ADR 0119 では
  どの URL 変更とも同じく、その編集でサインインが終わる。

### 6. バッジが止めること、止められないこと

- **メンバー向けのテナントポリシー。** 「メンバーがカタログから追加できるもの: 検証済みのみ / 公式と検証済み /
  掲載者自身のドメインも / 要注意以外すべて」。既定は公式と検証済み（未決事項 1）。要注意の項目は、メンバーはカタログから一切追加できない。
- **テナント配布。** admin は `deleted` 以外のどの項目も配布できる。第三者か要注意の項目には、理由を繰り返す
  確認が要る。監査行には、確認した時点の段を記録する。
- **egress。** 項目を追加すると、その URL のホストと認可サーバーのホストを、許可リストの `proposed` 行として
  申請する（ADR 0031 の Results、ADR 0122）。承認はしない。
- **境界ではない。** メンバーは今もふつうのフォームに URL を打てるし、ターミナルで CLI 自身の `mcp add` を
  実行できる。バッジは情報を伝え、Console の操作を誘導するだけ。リクエストを止めるのは egress の許可リスト。
  「公式のみ」を強制と読む人がいないよう、メンバー向けガイドにそう書く。

### 7. ほかのレジストリ

テナントは、同じ API を話すレジストリの URL（社内のサブレジストリなど）を足せる。

- その項目も同じ規則で判定するが、名前空間の証明は前提にしない（N は「未確認」）。そのため overlay や
  テナントの固定値がなければ、運営者未確認のまま。
- admin はそのレジストリを「テナント管理」と指定できる。その項目には、そのレジストリ名を書いた
  **テナント承認** バッジが付く。このバッジは公式と同じ段に並ぶが、決して「公式」とは呼ばない。
- テナントのレジストリは、Control Plane が Registry と同じガードで取得する。admin 専用で、読むのは
  リモートの項目だけ（ADR 0031 決定 2）。

### 8. 固定値は見張る。正しいままだとは信じない

mcporigin の毎日の観測がすべてのリモートを覆う。af のスナップショットのスクリプトが、それを `verified.json` の
固定値と比べ、合わなくなったら Issue を立てる。リリースのゲートにはしない。ベンダーが issuer を移したことで af のリリースが止まってはならず、その間のメンバーは決定 5 の
サインイン時の確認がすでに守っている。

## 却下した案

- **Registry に載っていることを「公式」とする。** Registry 自身が URL を確かめないと言い、利用側に URL から
  所有を推測しないよう求めている。
- **`publisher-provided` のメタデータを読む**（`verifiedPublisher`、`authentication`、カテゴリ）。掲載者自身の
  文章だから。
- **名前空間とホストを登録可能ドメインだけで比べる。** そうすると `app.vercel.x` と `x.vercel.app` が Vercel に
  結び付いてしまう。ホストが D に含まれることを条件にし、issuer で「同じ当事者」を決めるのは Public Suffix
  List に任せるのが、測ったベンダーをすべて通すなかで最も狭い確認。
- **本文中のブランド名で判定する。** 本文こそ第三者が自由に書けるもの。ブランド語は警告（C、L）にだけ使い、
  何かを認める根拠にはしない。
- **カタログ全体を持つ別プロジェクト**（Registry に取って代わる、models.dev 的なサーバーの一覧）。すべての
  サーバーを正しく保つ場所が 2 つに増えるし、サーバーの一覧はすでに Registry にある。mcporigin は Registry に
  根拠を足すもので、取って代わるものではない。
- **mcporigin の判定を信じる。** af のレビューの外にいる当事者がもう 1 者、トークンの行き先を決められるように
  なってしまう。af は観測を読み、判定は自分で計算する（決定 3）。
- **mcpservers.org などの人が選んだ一覧を出どころにする。** 機械で読めるデータも認証の欄もなく、
  有料の掲載が順位の一部になっている。
- **mcporigin の overlay を実行時に取りに行く。** それを書き換えられる者が、トークンの行き先を選べてしまう。
  代わりに固定してレビューする（決定 3）。
- **新しいバージョンの URL に自動で追従する。** それこそ、Registry のバージョンが変更できないことでは防げない
  すり替え（rug pull）。
- **Registry をまるごと Control Plane に写す**（この ADR が最初に決めた、`updated_since` での 1 時間ごとの
  同期と保存）。どの配備のデータベースにも約 61,000 のサーバーを持たせることになる。それで得たいのは、
  先に並べる 100 件と、残りの検索だけで、検索は Registry 自身の `search` でできる。見張りが要るのは
  カタログから作った定義だけで、それは少ない。
- **first-party のリモートをすべて「公式」と呼ぶ。** 2026-12-08 には N と H と R が 29,434 件で成り立ち、
  この言葉ではメンバーの目当てのサービスを選び出せなくなる（決定 4）。
- **人気の順位を根拠に使う。** 順位は買えるし操作もでき、ドメイン売買の会社が上位 1,000 に入っている。人気は
  おすすめを選ぶのにだけ使う（決定 1 と 3）。
- **`io.github.*` の名前空間を `<user>.github.io` や、ホストに含まれるユーザー名で結び付ける。** mcporigin が
  2026-12-06 に測ったところ、そうしたリモート 21,786 件のうち `github.io` のホストは数えるほどで、ユーザー名を
  含む 1,704 のホストは、誰でもサブドメインを選べる共有プラットフォームの上にあった。そうしたリモートが
  結び付く道は、overlay の GitHub アカウント（O）だけ。

## 未決事項

1. テナントが何も選んでいないときのメンバーの既定: 公式と検証済みか、検証済みのみか。
2. テナントポリシーで、今はどの URL でも受け付けるふつうのフォームも制限するか。
3. 検索結果のうち運営者未確認のものを既定で出すか、「すべて表示」の切り替えの奥に置くか。`search=github` の
   サンプルからすると、結果の大半がそうした項目になりそう。
4. mcporigin で、af のメンテナー以外に overlay の変更を承認できる人。

2026-12-05 以降に決まったこと: L のしきい値は mcporigin で Registry 全件に対して調整した（31 件の不成立の
うち誤検知 21 件が、14 件のうち誤検知 3 件、いずれも許容、になった。正解データはそのリポジトリにある）。
ライセンスはコードが Apache-2.0、データが CC0-1.0 で、データは Registry のデータと同じ。置き場所は
Cloudflare Pages。検索の前におすすめ以外の項目を出すかどうかは決定 1 が答えた。出さない。

## 影響

- **mcporigin**（このリポジトリの外にある別のリポジトリ）:
  - フィードのスキーマと、事実の仕様
  - overlay とそのレビューの規則
  - 定期実行の観測
  - `mcporigin.dev` での公開（shortlist を含む）

  2026-12-06 から公開している（フェーズ 1）。事実は文章とテストで仕様にする。af はそれを Go で実装し直し、mcporigin のコードは取り込まない。af の判定が、
  そのリポジトリの出すものに左右されないようにするため。
- **Control Plane:**
  - `mcpcatalog` パッケージ（純粋な判定関数、固定した overlay とおすすめのスナップショットと `verified.json`、
    その読み込み）
  - Registry のクライアント（検索、`versions/latest`、1 バージョン）と観測の取得。どちらも短いキャッシュ付き
  - `catalog_ref` を持つ定義の、毎日の状態確認
  - カタログの API
  - テナントの定義の `catalog_ref`
  - テナントのポリシーとレジストリ
  - egress の申請
  - 配布確認の監査
- **Agent:**
  - ユーザーの定義の `catalog_ref`
  - サインイン開始時の issuer の比較（選んだ issuer は probe がすでに報告している）
  - OAuth の状態に入れる段の入力
- **Console:**
  - カタログの画面
  - バッジと根拠の表示
  - probe を走らせる追加の流れ
  - 「issuer が変わった」の確認
  - 新しいバージョンと削除の知らせ
  - ポリシーとレジストリの設定
- **CI:** スナップショット（overlay とおすすめ）のスクリプトと、固定値の比較（決定 3 と 8）。
- **ガイド:**
  - member: バッジの意味と、意味しないこと
  - admin: ポリシー、テナントのレジストリ、配布の確認
  - operate: カタログの egress と、切り方
- **のちほど:** Workspace プリセット（ADR 0146 決定 3）を、`verified.json` の項目と組織 Google に移す。
  テナントのクライアントも受け取るので、フォーム自体は残る。
- **フェーズ:**
  1. mcporigin のスキーマ、overlay の最初の組織、毎日の観測（済み: https://mcporigin.dev）
  2. af の判定とスナップショット、Registry のクライアント。上の測った行と mcporigin の調整用データを
     テーブルテストにする
  3. メンバーのカタログと追加の流れ
  4. テナント配布とポリシー
  5. テナントのレジストリ
  6. 固定値の比較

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

  決定 2 はどれにも依存しない。H は、どの証明方法で覆われたかにかかわらず、ホストが名前空間自身の
  ドメインの中にあることを求める。
- **2026-12-05 にワークスペースから、認証なしで測ったもの:** `GET /v0/servers?limit=100` と、上に挙げた
  `search` の結果。表のサーバーごとに、`tools/list` の POST、それが示した PRM、その issuer の RFC 8414 の文書。
  「登録経路」は、その文書に `registration_endpoint`（DCR）と `client_id_metadata_document_supported`（CIMD）が
  あるかどうか。どのサーバーにもサインインはしていない。
- **名前。** `mcporigin.dev` は 2026-12-05 には空いていて、同じ週にこのプロジェクトのために登録した。
  リポジトリとサイトは 2026-12-07 から公開している。
