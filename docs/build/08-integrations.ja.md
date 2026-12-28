---
audience: "外部プロバイダや CLI エージェントを足す人"
source_of_truth: "コード（本書は方式と設計意図の地図）"
---

# 08. 外部システム連携

[English](08-integrations.md) | 日本語

外部プロバイダとの連携を 1 本に集約する。**横断で効く共通パターンは 2 つ**で、どちらに
当たるかで設計の大半が決まる:

- **(a) コールバック不要方式** — device flow、コード貼り戻し、トークン貼付、またはワーク
  スペースから外向きに張りっぱなしにする接続。エッジに何があっても成立する。
- **(b) CP 所有コールバック方式** — CP が到達可能な公開 URL（`PUBLIC_BASE_URL`）を持ち、
  リダイレクト URI をプロバイダに完全一致で登録する必要がある。

**新プロバイダを検討するときは、まず (a) が使えないかを探すのが本リポジトリの定石。**
いまあるコールバックは 3 つだけ: Console サインイン（`/oauth2/callback`）、Bitbucket
（`/api/oauth/bitbucket/callback`）、Jira（`/api/oauth/jira/callback`）。エージェント CLI は
すべて (a) に収まる。

## 8.1 連携一覧

| 相手 | 用途 | 方式 | コールバック | 資格の保存先 |
|---|---|---|---|---|
| Google・GitHub・任意の OIDC プロバイダ | L1 Console サインイン | OAuth Auth Code / OIDC（CP ネイティブ）| CP | 署名 cookie。アプリの client secret は CP の環境変数か封緘したテナントの行（§8.2）|
| GitHub | git 認証 | トークン貼付 / **Device Flow（CP 実行・テナントのアプリ）** | 不要 | 暗号化ストア |
| Bitbucket | git 認証 | email + トークン貼付 / **Auth Code（CP 所有 callback・テナントのアプリ）** | CP | 暗号化ストア。refresh は CP 経由（§8.4.1）|
| Jira | 作業項目インボックス | email + API トークン貼付 / **Atlassian OAuth（3LO、CP 所有 callback・テナントのアプリ）** | CP | 暗号化ストア（§8.4.2）|
| SVN サーバ | チェックアウト | ユーザー名 + パスワード貼付 | 不要 | 暗号化ストア（ラッパーが `svn` に渡す）|
| 内部 git | git ホスティング | per-membership HMAC トークン | — | CP が都度導出し CP には保存しない。Agent のストアへ seed（[91](91-internal-git.ja.md)）|
| エージェント CLI（claude・codex・opencode・cursor・kiro・agy・muse・copilot）| L2 エージェント認証 | Agent が駆動する CLI 自身のログイン、貼付キー、または別の接続（§8.5・§8.6）| 不要 | CLI 自身の資格ファイル、または暗号化ストア（§8.5・§8.6）|
| 外部 MCP クライアント | フリートの操作 | Bearer PAT | — | ハッシュのみ DB（[06](06-data.ja.md)）|
| 利用者・テナントが足す MCP サーバ | エージェントのツール | サーバの求めるもの（各 CLI の設定に書き込む）| — | 各 CLI 自身の設定ファイル。利用者ごとのヘッダ秘密は暗号化ストア（§8.7）|
| AWS（利用者のアカウント）| SSM セッション・`af-aws-exec` | SSO device code（Console から開始）| 不要 | SSO キャッシュは**ワークスペース内。CP は見ない**（§8.8）|
| AWS（配備自身のアカウント）| ECS ランタイム・エンジン・コスト・音声 | CP の IAM ロールで SDK | — | 何も保存しない（§8.8）|
| エンジン（自配備・外部・別配備）| ローカル LLM・画像生成 | Agent が CP から買うゲートウェイトークン（セッション単位かワークスペース単位）。上流の資格は CP が足す | 不要 | 上流キーは CP の環境変数か SSM。借用トークンは CP の環境変数。メンバー自身の llama.cpp サーバは暗号化ストア（§8.9）|
| Hugging Face・Civitai | モデル取り込み | API トークン | 不要 | 封緘した配備全体の設定（§8.9）|
| Discord・Slack | チャットブリッジ | ボットトークン（Slack はアプリレベルトークンも）、外向き WebSocket | 不要 | 暗号化ストア（§8.10）|
| PagerDuty・Grafana | 運用ツールの MCP サーバ | API トークン | 不要 | 暗号化ストア（§8.10）|
| models.dev | モデル単価 | 匿名 GET（1 日 1 回）| 不要 | — |
| Caddy / ALB / Tailscale Funnel | 入口と TLS | コード外のインフラ | — | —（[09 §9.3](09-deploy.ja.md)）|

「暗号化ストア」はメンバーシップごとの Agent の `secrets.enc`（[04 §4.8](04-agent.ja.md)）。

Connections の設計原則: **メンバーの秘密は CP を素通りするだけで、CP は保持も解釈も
しない**（[07 §7.6](07-security.ja.md)）。CP が保持するのは配備とテナント自身のアプリの
資格——OAuth の client secret、モデル取り込みのトークン——で、マスター鍵で封緘する。
接続状態は `GET /api/connections` に集約する。これは Agent への中継なので、ワークスペース
停止中は 502 を返す。表示専用のプロバイダ API（アカウント名）は**接続ごとに 1 回だけ**
叩いてストアにキャッシュし、ポーリングで都度叩かない。

## 8.2 Console サインイン（L1）

CP ネイティブ実装。フロー・許可リスト・プロバイダ・authGate の防御は
[07 §7.3](07-security.ja.md) が正。ここで押さえる点:

- `AUTH=oauth` は `AF_COOKIE_SECRET`・`PUBLIC_BASE_URL`・プロバイダ 1 つ以上が無いと起動を
  拒む。プロバイダは Google（`GOOGLE_OAUTH_CLIENT_ID` / `_SECRET`）、任意の OIDC 発行者
  （`AF_OIDC_PROVIDERS` と `AF_OIDC_<ID>_{ISSUER,CLIENT_ID,CLIENT_SECRET,TRUST}`）、GitHub
  （`AF_GITHUB_LOGIN_CLIENT_ID` / `_SECRET`。無ければ `GITHUB_OAUTH_CLIENT_*` にフォール
  バックし、`AF_GITHUB_ALLOWED_ORGS` があるときだけ有効）。テナントは独自の IdP を行として
  足せ、その secret は封緘される（[07 §7.3.1](07-security.ja.md)）。
- リダイレクト URI は全プロバイダ共通の `<PUBLIC_BASE_URL>/oauth2/callback` で、プロバイダに
  **完全一致**で登録する。
- サインイン後にプロバイダの資格は残さない。例外は 1 つで、GitHub アダプタは org 所属の
  再確認のため利用者のアクセストークンを**メモリ上に**持つ。
- GitHub の**サインイン**用アプリは、§8.3 の GitHub **git** 用アプリとは無関係。

## 8.3 GitHub

- **トークン貼付**: `PUT /api/connections/git/github.com`。cred helper が git に
  `x-access-token` + トークンで供給する。
- **Device Flow**（主経路）: `POST /api/connections/git/github/oauth/{start,poll}`。CP が
  **テナントの行**の client id で回す（§8.4.1）。secret は不要で、**アプリ設定で device flow
  の有効化が前提**。利用者はブラウザでコードを承認し、Console が CP をポーリングして、その
  1 回ごとに CP が GitHub へトークン要求を 1 回出す。scope は `repo workflow`
  （`ghDeviceScope`）で、以前に発行されたトークンは当時の scope のまま。得たトークンは
  貼付と同じ入口で Agent へ渡す。コールバック不要なので**どんなエッジ構成でも成立する**。
- フローは CP のメモリ上（`ghDeviceFlows`）にあり、開始した本人しか poll できず、開始した
  CP インスタンスで完了させる必要がある。
- リモートのリポジトリ列挙は REST（`/user/repos`、更新の新しい順）、ブランチ列挙は GraphQL
  （コミットの新しい順）。
- 接続が受け付けるホストは `github.com` と `bitbucket.org` だけで、それ以外は `bad_host`。
  **GitHub Enterprise と GitLab の接続は無い。**

### `gh` を別ログインなしで動かす

`gh` は git の credential helper を参照せず、`GH_TOKEN` / `GITHUB_TOKEN` か自分の設定しか
見ない。放置すると、Connections でトークンを保存済みの利用者でも `gh auth login` が別途
必要になる。

これを避けるため、イメージは `/usr/local/bin/gh` を**薄いラッパー**
（`workspace/gh-auth-wrapper.sh`）にし、実体を `/usr/local/libexec/gh` へ退避している。
ラッパーは呼び出しのたびに `github.com` について `git credential fill` を実行し——**git と
同じヘルパー** `workspace-agent cred`——トークンを `GH_TOKEN` に入れてから実 `gh` を exec
する。全員が追加ログインなしに `gh` を使え、**git と同じ鮮度**で、都度取得するので
ローテーションにも自己修復する。

**知っておくべき制約:**

- **スコープ**: トークンの scope は device flow のもの。`gh` の大半は動くが、`gh pr edit` は PR を GraphQL で
  読み込むため `read:org` が無く失敗する（個人リポジトリでも。上流 cli/cli#13575）。`read:org` が要る項目を読む呼び出しは失敗し得る。
  回避策は `gh api -X PATCH repos/<owner>/<repo>/pulls/<N> -F body=@<file>`。広げる設定は無く、必要な人は scope の広いトークンを貼る。
- **GitHub Enterprise 非対応** — ラッパーは github.com のトークンだけを注入する。
- **`gh auth token --user <login>`** は、接続自身のアカウントならラッパーが答える。gh は
  名前指定のアカウントを自分の設定からしか引かず `GH_TOKEN` を見ないが、Copilot の Terminal
  セッションはまさにこの呼び出しでサインインする。先に gh が答え、接続を使うのは gh が
  stderr の 1 行だけで「no oauth token found」と言ったときだけ（ログイン名は `gh api user`、
  5 秒で TERM、さらに 2 秒で KILL）。ほかの結果やアカウントは gh のまま。対応する構文は、先頭が `auth token`、後ろは
  `-h`/`--hostname` と `-u`/`--user`（値は別引数）、`--hostname=`、`--user=`、`-u=` だけで、
  ほかの綴りは素通しする。`auth token` では資格情報ヘルパーを 40 秒で打ち切る
  （ヘルパー自身の 30 秒より長い）。gh 自身の参照に同じ上限が付くのは、接続へのフォールバックを
  試す場合（注入したトークン・名前指定・対応する構文）だけで、ほかの呼び出しは上限なしで
  gh を exec する。
- **明示トークン優先**: `GH_TOKEN` か `GITHUB_TOKEN` が既にあればラッパーは上書きしない。
- **5xx のヒント**: GitHub の API を呼ぶコマンド（`pr`・`run`・`api` など。一覧はラッパーにある）は、
  stderr が端末でなければ `workspace-agent gh-run`（`internal/ghrun`）の下で動かす。これが `gh` の親として残り、
  stderr をそのまま中継し、github.com の 5xx で失敗したときに `status` ウォッチを案内する 1 行を足す（ADR 0133）。
  捕捉できるシグナル・ファイル記述子・終了状態はそのまま通す。exec した `gh` との違いとして残るもの：`2>&1` では、
  stderr の直後に書いた stdout が先に出ることがある。`gh` が残したプロセスは、`gh` の終了で stderr を失う。ラッパーだけに
  送った SIGSTOP では `gh` は止まらない。プロセスグループ全体へのシグナルは `gh` に 2 回届く（gh 2.107.0 では結果は変わらない）。
- **コスト**: `gh` 呼び出しごとにヘルパーを 1 回起動する（git の push / fetch と同程度）。上のコマンドでは
  さらに短いプロセス起動が 1 回（約 60 ms）増え、`gh` が動いている間そのプロセスが残る。
- **home の影**: 利用者自身の `~/.local/bin` に実体の `gh` があると PATH で先に当たって
  ラッパーを隠すので、entrypoint が起動時にシンボリックリンク以外のそれを除去する。
- **rootfs にも入る**: ラッパーは Workspace イメージの一部で、native の rootfs も同じ
  Dockerfile から作る。ラッパーが無いのは、その rootfs を使わずホストの `gh` を使う native
  実行だけ。

## 8.4 Bitbucket

- **貼付**: Atlassian の email + API トークン（REST API は Basic 認証）。git では email の
  ユーザー名を `x-bitbucket-api-token-auth` に書き換え、アプリパスワードのアカウント名は
  そのまま渡す。
- **OAuth**: `GET /api/connections/git/bitbucket/oauth/start` が authorize URL を返し、
  プロバイダは `GET /api/oauth/bitbucket/callback` へリダイレクトする。consumer の key と
  secret は**テナントの行**から読む
  （[decisions/0052](../decisions/0052-tenant-git-oauth.ja.md)）。`PUBLIC_BASE_URL` が無いと
  start は `no_public_base_url` で失敗する。ブラウザ自身の CP セッションでゲートを通るので
  **除外設定は不要**。トークンは key・secret 抜きで Agent へ渡す
  （`PUT /connections/git/bitbucket/oauth`）。
  **テナントは state と一緒に運ぶ。** コールバックはプロバイダからの素のリダイレクトで
  テナントヘッダを持たないため、CP は利用者とテナントを state をキーにメモリ上に持つ
  （`bbFlows`）。他の方法でテナントを解決すると**別テナントのアプリ**で code を交換しうる。
- **refresh**: アクセストークンは失効するので、cred helper が残り 2 分を切ったら保存済みの
  refresh token で更新し、`x-token-auth` + トークンを出す。ヘルパーは全ホスト共通の
  `workspace-agent cred` 1 つで、`bitbucket-cred` は古い git 設定のための別名として残るだけ。
- リモート列挙は `GET /2.0/user/workspaces` → 各 workspace のリポジトリ（上限 500、更新の
  新しい順）。旧 `?role=member` の列挙は 410 を返す。

### `bkt` を別ログインなしで動かす

`bkt`（Bitbucket CLI、[avivsinai/bitbucket-cli](https://github.com/avivsinai/bitbucket-cli)）は
`gh` の Bitbucket 版で、同じ形でラップしている。実体は `/usr/local/libexec/bkt`、
`/usr/local/bin/bkt` は `workspace/bkt-auth-wrapper.sh`。コンテナにはログイン先の keychain が
ないが、`bkt` は環境変数 `BKT_TOKEN` / `BKT_HOST` / `BKT_AUTH_METHOD` / `BKT_USERNAME` を
読むので、ラッパーが実 `bkt` を exec する 1 回分だけそれを埋める:

- **OAuth 接続**: `bitbucket.org` について `git credential fill` を実行する（有効期限まで
  2 分を切っていればヘルパーが更新済み）。`x-token-auth` + アクセストークンが返るので、
  `BKT_AUTH_METHOD=bearer` で渡す。
- **貼付の API トークン**: これは git では運べない——ヘルパーは Atlassian の email を
  `x-bitbucket-api-token-auth` に書き換えるが、REST API は email + トークンの Basic しか
  受け付けない。ヘルパーがそのユーザー名を返したときだけ、ラッパーは
  `workspace-agent bkt-cred`（`workspace/agent/bkt_cred.go`）に尋ねる。これは `bitbucket.org` の
  API トークン接続の email とトークンだけを出力し（OAuth 接続・他ホスト・アプリパスワードでは
  何も出さない）、`BKT_AUTH_METHOD=basic` と `BKT_USERNAME` で渡す。
- **フェイルクローズ**: どちらかのヘルパーが失敗・無応答なら、認証を注入せずに `bkt` を
  実行する。トークンは引数にならず、ファイルにも書かれず、その 1 回の `bkt` プロセスの
  環境にだけ存在する。
- **5xx のヒント**: stderr が端末でなければ、ラッパーは `bkt` の親として残り、stderr をフィルターに通す。
  スコープ不足の 1 行と、API を呼ぶコマンド（`pr`・`pipeline`・`repo` など。一覧はラッパーにある）が 5xx で
  失敗したときに `status` ウォッチを案内する 1 行を足すため（ADR 0133）。見るのは `bkt` 自身が `Error:` 行で
  報告したステータスだけで、API のメッセージや `bkt` のローカルなエラーに含まれるものは数えない。`bkt` は別ホストへの
  リダイレクトを追い、応答したホストを示さないので、`api` と `pipeline logs` には付けない。利用者自身の設定では
  `bkt` を exec し、どちらの行も付かない。

**知っておくべき制約:**

- **スコープ**: トークンの権限はテナントの OAuth consumer（または貼付した API トークン）に
  付与されたもので、`bkt` は広げられない。`bkt pr` と `bkt pipeline` を使うには、OAuth
  consumer に `repository`、`pullrequest:write`（作成・マージ用。`pullrequest` は読み取りのみ）、
  `pipeline`（読み取り）と `account` が要り、パイプラインの開始・停止にはさらに `pipeline:write` が要る。貼付の API トークンには同等の細粒度
  スコープ（`read:repository:bitbucket`、`read:pullrequest:bitbucket` /
  `write:pullrequest:bitbucket`、`read:pipeline:bitbucket`、`read:user:bitbucket`、パイプラインの開始・停止には `write:pipeline:bitbucket`。write は read を含まない）が要る。
  PR のスコープが無いトークンはリポジトリやブランチの一覧は取れても `bkt pr list` が 403 になる。
- **Data Center などの他ホストは利用者自身の設定**（GitHub Enterprise と同じ）。接続が
  受け付けるのは `bitbucket.org` だけなので、それ以外には何も注入しない。`BKT_HOST` を
  注入すると利用者の context を上書きしてしまうため、`BKT_TOKEN` か `BKT_HOST` が既にある、
  **または** bkt 自身の `config.yml` がある（`bkt auth login`、`bkt context create`）ときは
  ラッパーは何もせずに実行する。
- **Cloud のみ**: 注入先は `https://bitbucket.org`。
- **未検証**: Bitbucket Cloud が*ユーザーの* OAuth アクセストークンを bearer として
  ユーザー系コマンドに受け付けるかは（`bkt` の README は resource access token の例しか
  示さない）、実際の OAuth 接続では確かめていない。API トークン経路は確認済み。
- **ピン**: Dockerfile の `BKT_VERSION` と `BKT_COMMIT`。バイナリは `bktbuild` ステージで、そのタグを
  固定の Go で、上流の ldflags のまま、モジュールは上げずにビルドする（上流は Go 1.26 系の最新でビルドする。
  0.42.8 は go1.26.11 だった。#6417）。タグのコミットが `BKT_COMMIT` でなければステージが失敗する。
  マニフェストの `pr-gated` の行で、ピン更新 PR が両方の pin を動かす。イメージスモーク
  （`deploy/local/e2e-smoke.sh`）がピンの版を確認する。

### `glab` と `tea` を別ログインなしで動かす

GitLab の接続（`glab`、gitlab-org/cli）と Gitea / Forgejo の接続（`tea`、gitea/tea）も同じ形。
実体は `/usr/local/libexec/{glab,tea}`、`/usr/local/bin/{glab,tea}` は
`workspace/glab-auth-wrapper.sh` と `tea-auth-wrapper.sh`。どちらの CLI も git の credential helper
を読まないので、ラッパーは `workspace-agent forge-cred <glab|tea>`（`internal/gitx/forge_cli.go`）に
コマンドの対象サーバーを尋ね、答えを exec する 1 回分のプロセスの環境に入れる:

- **どのサーバーか**: コマンドが指定したリポジトリ（glab の `-R`。`HOST/…` 形式は glab と同じく 3 要素
  以上で数え、glab がパス全体をプロジェクトとして扱うのでホストだけ照合する。tea の `--remote` か設定の
  既定 remote、またはローカルパスの `--repo`。このとき `--remote` はそのディレクトリの remote）、なければ
  ディレクトリの remote。glab は `git remote -v` が解決したものを読み、`origin` を優先する。tea には tea 0.16 が選ぶ
  remote（main / master / trunk が追跡する remote。判定は `remote` / `merge` キーだけ。次に upstream、
  origin、なければ任意の 1 つで、そのときは全部がそろう必要がある）を、生の URL（`git config --get-all`。
  insteadOf は適用しない。すべて 1 つの forge にそろうこと）で使い、その remote が未接続で別の remote が
  接続済み forge にあれば何も渡さない。tea のラッパーは urfave/cli と同じく Go の `unicode.IsSpace` の
  文字で引数の前後を除き、次の引数で渡された値は除かずに使う。照合はセッション行の
  チップと同じ規則（`forgeOriginMatchIn`）で、30 秒を上限に 1 回読んだストアのスナップショットに対して
  行う。接続済みの forge に remote がなければ、CLI の種類の接続が 1 つだけのときそれを使い、2 つ以上なら
  使わない。接続でないホストのリポジトリを指定したコマンドには何も渡さない。
- **glab**: `GITLAB_TOKEN`、`GITLAB_HOST=<host[:port]>`、そして常に `GLAB_CONFIG_DIR`。後者は
  `AgentStateDir/forge-glab/<host>` にある、そのホストだけを記したトークンなしの `config.yml`（サブパスの
  ときは glab に変数のない `api_host: <host>/<path>` も）。glab は環境変数のトークンを既定ホストと設定に
  記されたすべてのホストへ送るので、利用者自身の設定（既定で gitlab.com を記す）を使わせない。
  ディレクトリはベース URL ごとに分け、接続のパスが変わっても一方のトークンと他方の設定が組み合わない
  ようにする。`[A-Za-z0-9._~/-]` 以外を含むベースパスは拒否する（glab は文字列として URL に連結する
  ため、`%3F` がクエリになる）。完全な URL、`--hostname`、`--placeholder`、文字列のプレースホルダー
  （`:fullpath`、`:repo`、`:branch` など。glab は展開後のどこかに `://` があれば完全な URL とみなし、
  その値は `:` を残す）を付けた `glab api` は自分でトークン付きのリクエストを組み立てるため、ラッパーは触らない。
  `glab alias`、`--` を含む呼び出し、glab のサーバー、API、TLS、資格情報を動かす変数があるときも同じ。
- **tea**: 環境変数ログイン `GITEA_INSTANCE_URL=<ベース URL>` と `GITEA_TOKEN`。tea はその URL にだけ
  送る。`GITEA_INSTANCE_INSECURE` は消す。触らないもの: `clone`、`pulls checkout`、`pulls clean`、
  `pulls create --agit`（git バックエンドがトークンを git の argv に `-c http.extraHeader=…` で渡し、
  git が失敗するとその argv を表示する）、ログインを表示する `--debug` / `--vvv`、ホストしか確かめない
  完全な URL 付きの `api`、OWNER/NAME をエスケープせずにエンドポイントへ入れる `--repo` 付きの
  `api`、`/` で始まらないエンドポイントに `{owner}` / `{repo}` / `{branch}` を含む `api`（tea はエスケープ
  せずに埋めてから、`http(s)://` で始まるかで完全な URL とみなす）、それに `--` を含む呼び出し
  （urfave/cli は 1 階層分のフラグをそこで終え、残りを子コマンドが解析し直す）。引数は urfave/cli と
  同じく前後の空白を除いて読む。
- **固定した CA**: `SSL_CERT_FILE` に `AgentStateDir/forge-ca/<host>.bundle.pem`（システムのルートと
  接続の証明書を連結したもの。Go はこのファイルで信頼リスト全体を置き換えるため）。
- **利用者自身の設定が優先**: 明示の変数や tea の `--login` があればヘルパーを呼ばない。glab が読み得る
  いずれかの設定に資格情報（トークン、ジョブトークン、OAuth のトークン、`valueFromCommand` / `valueFromEnv`、キーリング、
  カスタムヘッダー）
  がある、または tea の設定にログインがあれば、ホストを問わず forge-cred は何も返さない。設定は YAML と
  して読み、読めないファイルはログインありとみなす。glab は初回に既定の
  設定ファイルを書くので、ファイルの有無では判断しない。`glab auth` / `glab config` と
  `tea login` / `logout` はそのまま実行する。
- **扱わないもの**: 接続先のサーバー自身が返す別ホストへのリダイレクトやページ送りの `Link` には、
  glab の `PRIVATE-TOKEN` が付く（glab が別ホストへのリダイレクトを拒むのは成果物用のクライアントだけ）。
  送り先を決めているのはトークンの持ち主のサーバーで、ラッパーからはリクエストが見えない。
- **フェイルクローズ**で、トークンは引数にもファイルにも出さない。ほかと同じく最初に `set +x`。
- **ピン**: `GLAB_VERSION`（tarball をリリースの `checksums.txt` で確認。マニフェストの `pr-gated` の行）と、
  `TEA_VERSION` および `TEA_COMMIT`。tea は `teabuild` ステージで、そのタグを固定の Go と更新した
  `x/net` でビルドする（上流の最新リリース 0.16.0 は go1.26.6 でビルドされている。#6417）。タグの
  コミットが `TEA_COMMIT` でなければステージが失敗する。tea は監視のみの `gittags` 行で、更新は手で行う
  （両方の pin を直し、成果物に `govulncheck -mode=binary` をかける）。イメージスモークが版を確認する。`workspace/forge-cli-wrappers-test.sh` が両ラッパーのスタブテスト。

### 8.4.1 OAuth アプリの持ち主は**テナント**

アプリは `tenant_git_oauth` の行——`github`・`bitbucket`・`jira` に 1 つずつ——で、テナント
管理者が Console から登録する（`/api/admin/tenants/{slug}/git-oauth`）。secret は書き込み
専用でマスター鍵で封緘する。**環境変数は読まない**: `GITHUB_OAUTH_CLIENT_ID` は以降
**サインイン**専用（§8.2）で、`BITBUCKET_OAUTH_KEY` / `_SECRET` はどこからも参照されない。

- **GitHub の device flow は CP が回す。** 以前は Agent がコンテナ環境の client id で回して
  いたが、**その環境はコンテナ起動時に固まり、ランタイム実装が 4 つある**ため、テナント
  ごとにすると変更の反映に全員のワークスペース再起動が要った。
- **ボタンを出すかどうかは CP ネイティブのエンドポイント** `GET /api/git-oauth` が答える。
  `GET /api/connections` は Agent への中継でワークスペース停止中は失敗するので、それには
  使えない。得たトークンの保存には、やはり起動中のワークスペースが要る。
- **refresh も CP が回す**: `POST /internal/git-oauth/bitbucket/refresh` と
  `POST /internal/git-oauth/jira/refresh`（`git_oauth_bridge.go`）。認証は per-membership の
  `AF_GIT_OAUTH_TOKEN` で、テナントはリクエストでなくトークンから決まる。以前は key と
  secret を Agent に渡していたため、**テナントの client secret が全メンバーの暗号化ストアに
  複製**されていた。今は Agent が refresh token を送り、CP が secret を足す。
  **refresh token は動かさない** — ワークスペースに残り、CP は保存しない（「CP は秘密を
  素通しさせるだけで保持しない」を保つ）。key と secret の古い写しは**ブリッジが一度成功
  した時点で破棄**し、それまではフォールバックとして残す。テナントのアプリを削除すると、
  次の refresh は `not_configured` で失敗する。
  ブリッジの座標は環境変数でなく暗号化ストア（`GitOAuthBridge`）に置く。cred helper は git が
  起動する別プロセスで、その環境は保証できないため。

### 8.4.2 Jira

Jira は git でなく作業項目インボックス
（[decisions/0061](../decisions/0061-work-item-inbox.ja.md)）のためにあるが、上の仕組みを
共有する。

- **貼付**: `PUT /api/connections/jira` に email と API トークン。
- **OAuth（3LO）**: `POST /api/connections/jira/oauth/start` → プロバイダ →
  `GET /api/oauth/jira/callback`（`internal/connectsrv/jira.go`）。scope に `offline_access` を含み、refresh
  token はローテーションし、refresh は CP のブリッジを通る。Bitbucket とは別の Atlassian
  アプリ。
- API は `api.atlassian.com/ex/jira/{cloudId}` 経由で、`PUT /api/connections/jira/site` が
  サイトを選ぶ。

インボックスは **Agent が既に持つ資格**——GitHub のトークン、Bitbucket の接続、Jira の
接続——で、CP が駆動する周期で取得する。CP は機密でないメタデータ（`work_item_cache`）だけを
持ち、webhook はどこにも無い。

#### `jira` を別ログインなしで動かす

`jira`（[ankitpokhrel/jira-cli](https://github.com/ankitpokhrel/jira-cli)）は、どのエージェント
種別にも `gh` / `bkt` と同じ形で Jira 操作を渡すためのもの。課題の表示・一覧・作成・編集・
コメント・遷移に加えて、ボード・スプリント・エピックも扱える。実体は `/usr/local/libexec/jira`、
`/usr/local/bin/jira` は `workspace/jira-auth-wrapper.sh`。
バイナリは Dockerfile の `jirabuild` ステージで、固定したタグを固定の Go と更新した
`x/net` / `x/text` / `goldmark` でビルドしたもの（上流の最新リリース 1.7.0 は go1.24.1 製で、
#3339 の指摘を抱えている）。`JIRA_CLI_COMMIT` でタグのコミットを固定する。jira-cli はトークンを
`JIRA_API_TOKEN` から読み、設定ファイルの値は環境変数（`JIRA_SERVER` / `JIRA_LOGIN` /
`JIRA_AUTH_TYPE` / `JIRA_INSTALLATION`）がキーごとに上書きする。ラッパーは実行のたびに
`workspace-agent jira-cred`（`workspace/agent/internal/jirax/jira_cred.go`）に尋ね、実 jira を exec する
1 回分だけそれらを埋める:

- **API トークン接続**: `auth_type` は basic、サーバーはサイト、ログインは保存済みの email。
- **OAuth 接続**: `api.atlassian.com/ex/jira/{cloudId}` に対して `auth_type` は bearer
  （サイト自身のホストは 3LO トークンを受け付けない）。`jira-cred` は残り 5 分を切った
  トークンを先に更新してから渡す。1 回のリクエストではなく jira の実行 1 回分もたせる必要が
  あるため。ログインは接続時に `/myself` が返した email（`JiraCreds.Login`）。アカウントが
  email を非公開にしていると空になり、`jira me` は何も出さない。
- **更新はプロセスをまたいで直列化する。** Agent とすべての `jira-cred` が同じローテーション
  式の refresh token を持つので、`jiraRefreshNow` は `jira-refresh` のストアロックを取り
  （GitHub の更新と同じ形）、その中でストアを読み直す。使用済みの refresh token を 2 度
  出すと、認可ごと取り消されることがある。
- **設定ファイルは中身ではなく置き場所で判断する**: 設定の `server` の書き方はシェルで
  解釈しきれないほどある（キーの引用・コメント・別の形式）。推測を誤ると、この接続のトークンが
  別の Jira に渡ってしまう。そこで、資格を渡すのは `~/.config/agent-fleet/jira/`（管理
  ディレクトリ）の下の設定か、ラッパーが作った設定だけにする:
  - ラッパー経由の `jira init --project KEY --board NAME [--force]`（別名の `configure`・
    `config`・`setup`・`initialize` も同じ）は `~/.config/agent-fleet/jira/config.yml` に書き、
    `--installation` / `--server` / `--login` / `--auth-type` を接続から受け取るので対話なしで
    終わる。別のボードは `jira init -c ~/.config/agent-fleet/jira/<ボード>.yml …` で作り、
    `jira -c` でそのファイルを指定する。どのファイルにも秘密は入らない。
  - 設定を指定しないときは管理ディレクトリの `config.yml` を使い、なければ
    `JIRA_CONFIG_FILE` を `~/.cache/agent-fleet/jira/config.yml`（中身は
    `installation: Cloud` だけ）に向ける。`issue view` や `issue list -p KEY` はこれで動く。
    `sprint list`・エピック系は、`jira init` だけが書くボード・エピック用フィールドが要る。
  - **`jira init` なしの `issue create`**: jira-cli は `issue.types` を設定からしか読まず
    （v1.7.0 の `setIssueTypes`）、唯一の書き手である `jira init` は最初に Agile のボード API を
    呼ぶ（Jira Software スコープのない OAuth では 401）。そこで `issue create` のとき、実効の設定が
    生成されたものか管理ディレクトリのもの（`-c` で指定したものは環境変数より優先されるので除く）
    で `types:` キーを持たなければ、ラッパーが `workspace-agent jira-issue-types KEY` を実行する
    （KEY は `-p` のどの書き方でも、なければ設定の `project.key`）。ヘルパーは自分が持つトークンで
    `/rest/api/2/issue/createmeta?projectKeys=KEY`（クラシックの `read:jira-work`）を呼び、
    秘密を含まない `issue.types` のブロックだけを出力する。ラッパーはそれを
    `~/.cache/agent-fleet/jira/derived/issue-types-<サーバーのハッシュ>-KEY.yml` に保存し（同じ接続の
    次回の取得失敗時だけ再利用）、`derived/config-KEY-<内容のハッシュ>.yml`（元の設定にそのブロックを
    足したもの）を `JIRA_CONFIG_FILE` に指定する。名前は内容で決まるので、別の元設定での並行実行が
    ファイルを共有することはない。元の設定を丸ごとコピーするため、ディレクトリは 0700、ファイルは
    0600 にする。すでに `types:` がある設定は触らない。単純な block 形式でない設定（先頭行が 0 桁目、
    0 桁目の行はすべて引用符なしの `key:`、`issue` キーなし、`---` / `...` なし）も、追記では
    結合できないので触らない。失敗したときは、その
    設定のまま jira を動かし、標準エラーに `jira init` を促す 1 行のヒントを出す（401 の原因が
    Jira Software スコープの不足のこともあると添える）。課題タイプと単純な `project.key` を持つ管理設定は
    そのプロジェクト専用として扱う。`issue create -p B` の B がそのキーと異なる（大文字小文字を
    区別しない、`-c` なし）ときは、同じ仕組み（キャッシュ・命名・権限・GC）で `config-B-<ハッシュ>.yml`
    を作る。ただし元設定の 0 桁目の `issue:` ブロックを先に取り除いてから B の課題タイプを足す。
    このブロックには jira-cli が create で送る `fields.custom` も含まれ、A のカスタムフィールドを
    B に送ってはならないので、B では捨てる（ボードやエピックなど他のキーは残す）。取り除くのは、
    裸の `issue:` 行（大文字小文字は問わない）がちょうど 1 つで、YAML のアンカー・エイリアス・`<<` を含まずときだけ（取り除くとエイリアスが未定義になりうる）。`--parent` / `-P` があっても取り除く（親課題は下の手順が `project.type` を上書きする）。そうでないとき、または取得に
    失敗してキャッシュもないときは、元の設定のまま jira を動かし、
    `jira init -c ~/.config/agent-fleet/jira/<名前>.yml --project B --board "<名前>"` を案内する
    ヒントを出す。`project.key` を単純に読めない設定や `-p` なしの実行は、そのまま使う。
- **`issue create -P KEY` / `--parent`**（#2812）: jira-cli v1.7.0 は `project.type: next-gen`（またはサブタスク型）
  のときだけ `fields.parent` を送る。それ以外は `epic.link` が指すエピックリンクのカスタムフィールドに入れ、
  `epic.link` が空だとリクエストから黙って落ち、親なしで課題が作られたうえ成功と表示される。当方の設定には
  `epic.link` がない。そこで親を伴う create は、実効の設定（当方のもの）に `project.type: next-gen` を設定した
  派生コピー（`config-nextgen-<ハッシュ>.yml`、キャッシュと権限は同じ）で動かす（`classic` は置換、なければ追加、
  `project:` ブロックがなければブロックごと追加）。元のファイルは変更せず、利用者自身の設定、管理ディレクトリ外の
  `-c`、`JIRA_SERVER` / `JIRA_API_TOKEN` の実行にも触れない。管理ディレクトリ内の `-c` や安全に編集できない
  書式（フロースタイル・アンカー・`project` キーが複数）は、親が落ちうると標準エラーに警告してそのまま動かす。
  対象は `issue create` のみ。jira-cli v1.7.0 で `project.type` を読む他の処理（`epic list|create|add|remove`、
  `issue clone`）は派生コピーではなく元の設定を読むので従来どおり。`issue edit -P` もあるが対応不要: edit は `project.type` に関係なく常に `fields.parent` を送る（pkg/jira/edit.go）ので、型が効くのは create だけ。派生コピーのモードは元ファイルの所有者権限を 0600 でマスクしたもの（0400 の元なら 0400。モードはファイル名に含まれるので、キャッシュが元より広くなることはない）。親の判定はラッパーのフラグ走査で行い（他のフラグの値、`--`、`-hPKEY` のような pflag の結合は pflag と同じに読む）、`project` ブロックは、素直な `key: scalar` 行だけで `type` キーが高々 1 つのときに限って編集する。
  実機（チーム管理・会社管理プロジェクト）では未検証: Jira Cloud は両方で fields.parent を受け付ける想定。
- **`issue comment edit|delete KEY ID`**（jira-cli にあるのは `comment add` だけ）: 当方の設定なら、
  ラッパーは資格情報を取りに行く前に、自分の argv のまま `workspace-agent jira-comment` へ `exec`
  する。トークンがシェルを通ることはない。ヘルパーは `/rest/api/3/issue/KEY/comment/ID` に
  `PUT` / `DELETE` を送り（`write:jira-work`）、本文は Markdown を ADF に変換して送る
  （`internal/jirax/jira_adf.go`、goldmark）。jira-cli の wiki 変換は通さない（#2476）ので、編集で崩れたコメントを
  直せる。`--debug` の実行は断る。利用者自身の設定（次の項目）はそのまま `exec` し、jira が
  「そのコマンドはない」と答える。
- **`issue attachment add|list|download|delete`**（#3945。jira-cli 1.7.0 には添付のコマンドがない）:
  同じ形で `workspace-agent jira-attachment`（`internal/jirax/jira_attachment.go`）へ渡す。標準入力は閉じ、
  `--debug` では断る。`-` で始まる `--name` / `-o` の値は断る（単独の `-` は除く）。ラッパーは自分の argv の読みで
  資格情報を選び、そこでは `--` がフラグの終わりなので、断らないと `--name -- --config other.yml` がこの接続の
  Jira に添付してしまう。`add` はファイルごとに 1 回、`/rest/api/3/issue/KEY/attachments` へ
  `multipart/form-data` を POST する（`X-Atlassian-Token: no-check`、正確な `Content-Length` 付き。
  チャンク転送はしない）。OAuth の 401 を受けて更新した後の 1 回（Jira が断ったので何も保存されていない）を除き
  再送はせず、最初の失敗で止まって送っていないファイルを示す。通信の失敗と 5xx のときは、そのファイルが添付済みの
  可能性があると伝える。リダイレクトは追わない（資格情報が一緒に付いていくため）。`list` は
  `?fields=attachment` を読む。`download` と `delete` は ID がその課題のものかを先に確かめてから、
  `GET /rest/api/3/attachment/content/ID?redirect=false`（資格情報の宛先のホストへの 1 回の要求。一時ファイルに
  書いて改名し、名前は添付名のベース名だけ。`--force` が無ければ既存のファイルを上書きしない。公開は link(2) なので、転送中に現れたファイルも残る。ラッパーの
  期限による TERM では転送を取り消して一時ファイルを消す）か
  `DELETE /rest/api/3/attachment/ID` を送る。スコープは `write:jira-work` / `read:jira-work`。アップロードと
  ダウンロードは専用の HTTP クライアントを使う（20 秒の方では大きいファイルを運べない）。ラッパーの既定の上限は
  `add` / `download` が 600 秒（`AF_JIRA_TIMEOUT` で上書きできる）、それ以外が 120 秒。実際の Jira ではまだ
  動かしていない（日本語のファイル名、サイトのサイズ上限）: #3945。
- **本文を ADF で送る（`comment add`、`issue create -b/-T`、`issue edit -b`）**（#2809）: jira-cli は
  これらを v2 の wiki 記法で送る。wiki 記法の `{{code}}` と `*bold*` は単語の区切りでしか効かず、
  日本語の文字や全角の括弧は区切りにならない。当方の設定なら、コマンドラインの本文・`-T`・端末でない
  標準入力のどれかがあり、jira-cli が確認を出さない（標準入力が端末でない、`-T -`、または有効な `--no-input`）
  `comment add` は `workspace-agent jira-comment` へ渡す（`/rest/api/3/issue/KEY/comment` に POST。
  `--internal` は `sd.public.comment` プロパティ。POST は再送しない。知らないフラグや pflag が受け付けない
  真偽値は、送る前に拒否する）。本文があり、プロンプトが出ない（標準入力が端末でないか、有効な `--no-input`）
  `create` / `edit` は、まず本文を読む。この読み取りも書き込みと同じ時間制限の下で行い、閉じないパイプなら
  何も送らずに 124 で終える。次に `-b` / `-T` を抜き、標準入力を `/dev/null` にして jira-cli を動かし、そのあと本文を
  `workspace-agent jira-description KEY [--skip-notify]` に渡す（`fields.description` を PUT。時間制限と
  シグナルの転送は同じ）。create のキーは jira-cli の `/browse/KEY` 行か `--raw` の JSON から読む。読めないときや
  PUT が失敗したときは、課題はあると伝えて終了コード 3（時間切れなら 124）で終わり、create は決して再実行しない。
  create の前に `workspace-agent jira-description-required PROJECT TYPE` が createmeta（ページ分割された
  `/issue/createmeta/{project}/issuetypes[/{id}]`）を読み、説明文が必須なら本文を create に付けて jira-cli 自身の
  変換で送る（本文は標準入力から渡し、argv は変えない）。それでも `- description:` で拒否された create は再送しない。jira-cli は
  フィールドのエラーを HTTP ステータスなしで出すので、「拒否されて未作成」と「作成後の失敗」を区別できないため。
  代わりに、3 つの ADF 経路をすべて止める `AF_JIRA_ADF=0` を案内する。本文の読み取りエラーでは何も送らずに止める。
  本文だけを変える edit は jira-cli を動かさない。フラグは pflag と同じ規則で読む（最後の値が勝つ、`-h=v`、
  `-hpAB` のような短縮フラグのまとまり。知らない短縮フラグがあれば jira-cli に任せる）。ヘルプ、有効な `--web`、数字だけのキー（jira-cli が設定から補う）、`edit -T` は
  jira-cli に任せる。Markdown の解析は CommonMark の flanking 規則に CJK 向けの修正を加えたもの
  （`goldmark-cjk-friendly`）なので、`**「x」**です` も太字になる。
- **利用者自身の設定が勝つ**: 明示の `JIRA_API_TOKEN` か `JIRA_SERVER`、自分で `--server` /
  `--login` / `--installation` / `--auth-type` を渡した `jira init`、または管理ディレクトリの
  外の設定（どの書き方の `-c` でも、`JIRA_CONFIG_FILE` でも、jira 自身の既定の
  `~/.config/.jira/.config.yml` でも）があると、ラッパーは jira をそのまま exec する。引数を
  読み誤っても、設定が他人のものに見えるだけで、jira はトークンなしで動く。
- **デバッグ実行には資格を渡さない**: `jira --debug` は Authorization ヘッダーを含むリクエストを
  すべて出力する。そのため `--debug` か `JIRA_DEBUG` があると、トークンなしで jira を動かし、
  理由を標準エラーに出す。設定ファイル自身の `debug:` は確実には読めない（YAML のタグ・
  flow 形式・JSON）ので、資格を渡す実行ではいつも `JIRA_DEBUG=false` を設定する。jira は
  これを設定ファイルより優先する。
- **失敗したら認証なしに倒す**: `jira-cred` がエラーになるかトークンを返さなければ、jira は
  認証を注入せずに動く。トークンは引数にもファイルにも出ず、その jira プロセス 1 つの環境に
  だけ存在する（ラッパーはトークンを持つ前に、引き継いだ xtrace と allexport を切る）。`jira version` はヘルパーを呼ばないので、Toolchains の確認でストアのロックは
  取られない。
- **5xx のヒント**: Jira Cloud のサイト（`watch.JiraCloudHost` の判定で `atlassian.net` の下のホスト）が
  5xx を返したときは、エラーの後に `status` ウォッチを案内する 1 行を足す（ADR 0133）。jira-cli では
  読み取り専用のコマンド（`readonly_cmd`）は、標準出力と標準エラーが端末でないときに、ラッパーが
  再実行のために捕まえる stderr（最後の試行）を見る。端末の無いほかの jira-cli の実行（書き込みと、
  `readonly_cmd` が知らないコマンド）は、時間の上限の有無にかかわらず stderr をパイプでプロセス置換の
  中継（`relay_5xx`。`tee` で同じ規則に流す）に通し、中継は来たバイトをそのまま渡す。`coproc` は
  意図して使わない（bash 5.3 は、終わりかけのコプロセスを抱えたまま終了すると異常終了することが
  ある。#6844）。起動前の確認では中継の `tee` 自体が動くことは保証できないので、中継のシェルは
  `tee` から最初の 1 バイトが届くまで jira のパイプを持ち、1 バイトも渡さずに `tee` が終わった
  ときはそのシェルが `cat` になって jira の stderr を呼び出し側へ写す（ヒントは付けない。#6875）。説明文の経路の
  create は、もともと溜めている stderr を読む。開始時か今、端末がある実行には付けない。数えるのは jira-cli 1.7.0 の `ExitIfError` の形（空行の後に Jira の
  エラー本文か、本文が無ければステータス行が来て、「Received unexpected response '<status>'」とその定型の 1 行で終わる）だけで、Jira の
  メッセージや jira-cli 自身のエラーに含まれるステータスは数えない。Agent の `jira-comment`・
  `jira-attachment`・`jira-description` は自分でこの行を足す。

**知っておくべき制限:**

- **OAuth のスコープ**: ボード・スプリント・エピックと `jira init` は `/rest/agile/1.0` を
  呼び、そこはクラシックスコープを受け付けない（`issue create` は不要。上記）。テナントの Jira アプリに
  read:board-scope:jira-software / read:project:jira / read・write:sprint:jira-software /
  read・write:epic:jira-software / read:issue-details:jira / read:jql:jira の許可が必要。
  そのうえで管理者がアプリの `jira_software` スコープグループ（`tenant_git_oauth.scope_groups`）
  にチェックを入れて初めて、認可 URL がそれらを求める。アプリにないスコープを求める認可は
  Atlassian に拒否されるため。実測（2026-10-19）: この拒否は Atlassian 側の「Something went
  wrong」の行き止まりページで、callback へのリダイレクトがない。af が捕まえて Software スコープ
  抜きでやり直せる `error=invalid_scope` は返らないので、テナントのオプションは外せない。
  接続済みのメンバーは接続し直すと受け取れる。API トークン接続は
  アカウントができることを何でもできる。
  不足を見えるようにする: Agent は現在のサイトについて accessible-resources が返すスコープを
  保持し（`JiraSite.Scopes`）、`softwareScopes`（`granted` / `missing`、不明なら省略: API トークン、
  または取得失敗）を導く。この項目より前のストアは、次の `jira-cred` か Jira 取得のときに
  accessible-resources から補完する（時間制限と間隔制限があり、スコープ未記録のサイトにだけ書く）
  ので、警告を見るために再接続する必要はない。設定の Jira カードは `missing` で「ボード・スプリント・
  エピック: 利用できません」を出し、`workspace-agent jira-cred` は `software=missing` を出力する。
  wrapper はこれを受けて `board`・`sprint`・`epic`・`init` で同じ 1 行を stderr に書き、そのまま
  jira を実行する。
- **OAuth のリンク**: jira-cli はブラウザ用 URL をサーバーから組み立てるので、OAuth では
  サイトではなく `api.atlassian.com/ex/jira/...` を指す。
- **版の固定**: Dockerfile の `JIRA_CLI_VERSION` と `JIRA_CLI_COMMIT`（v1.7.0、最新リリース）。
  `jirabuild` ステージがそのタグを clone し、HEAD が `JIRA_CLI_COMMIT` と一致しなければ失敗し、
  `x/net` / `x/text` / `goldmark` を更新して固定した `GO_VERSION` でビルドする（リリース tarball は
  go1.24.1 製で #3339 の指摘を抱える）。スタブで実測したところ、v1.7.0 がマルチバイト文字を
  化かすのは Data Center の経路（`/rest/api/2`、wiki 記法）だけで、Cloud の経路
  （`/rest/api/3`、ADF）は日本語を正しく表示した。接続が Cloud 専用である限り、`main` を
  ソースからビルドする理由はない。イメージのスモークが固定した版を確認する。

### 8.4.3 Confluence

`confluence`（[pchuri/confluence-cli](https://github.com/pchuri/confluence-cli)、MIT、npm）は、
すべてのエージェント種別に Confluence ページの閲覧・検索・作成・更新を提供する。Jira の接続に
相乗りする: 1 つの Atlassian 3LO 認可が両方の製品を覆うので、増える接続も、増える更新処理もない。
パッケージは `/usr/local/lib/confluence-cli` に入り、`/usr/local/libexec/confluence` がその bin への
リンク、`/usr/local/bin/confluence` が `workspace/confluence-auth-wrapper.sh`。CLI は環境変数
`CONFLUENCE_DOMAIN` / `CONFLUENCE_API_PATH` / `CONFLUENCE_AUTH_TYPE` / `CONFLUENCE_API_TOKEN` /
`CONFLUENCE_EMAIL` を読み、これらがあると設定ファイルを丸ごと無視する。ラッパーは実行のたびに
`workspace-agent confluence-cred`（`workspace/agent/internal/jirax/confluence_cred.go`）に尋ね、
1 回の `exec` のために埋める:

- **OAuth 接続**: `api.atlassian.com` に対して `bearer`、パスは
  `/ex/confluence/{cloudId}/wiki/rest/api`。サイト自身のホストは 3LO トークンを拒否する。
  `CONFLUENCE_SITE_URL` はサイトなので、ページのリンクはサイトを指す。固定した版の CLI をスタブ
  サーバーに向けて実測: ちょうどそのパスへ `Authorization: Bearer …` を送る。
- **API トークン接続**: 保存済みのメールで `basic`、サイトのホストと `/wiki/rest/api` に対して。
- **更新は 1 回、ロックは 1 つ。** `confluence-cred` と `jira-cred` は `freshConnection` を共有するので、
  更新は同じ `jira-refresh` ストアロックを取り、ロックの中でストアを読み直す。jira・confluence・
  Agent のどれが期限切れに気づいても、回転する refresh token は 1 回しか交換されない
  （`TestConfluenceAndJiraCredShareOneRefreshExchange`）。
- **スコープは Jira Software と同じ opt-in のグループ。** アプリに与えていないスコープを求める認可は
  Atlassian に拒否されるので、Confluence のスコープ（`control-plane/internal/connectsrv/jira.go` の
  `confluenceScopes`）は、管理者がアプリへ追加したあとテナントの Jira カードの *Confluence* グループに
  チェックを入れたとき（`scope_groups: ["confluence"]`）だけ求める。何もしないテナントは、これまでどおり
  Jira のスコープだけで接続できる。スコープなしで作った接続には、`confluence-cred` が `unusable=` の理由
  （記録済みのスコープに `confluence` を含むものがない）を返し、ラッパーは素の 401 に当たらせる代わりに
  Jira を接続し直すよう 1 行で伝える。スコープが不明（古いストア、取得失敗）の場合は拒否しない。判定は、サイトの id を持つ accessible-resources の全行（Jira と Confluence の行は同じ id）のスコープの和集合で行う。
  設定画面も同じ判定を出す（接続状態の `confluenceScopes: "missing"`）。
- **v2 は CLI 自身で（2.31.2、#3274）。** 現行の Cloud サイトは v1 の `/content`・`/space` を廃止している
  （410）。confluence-cli は 2.31.1 から v1 が 410 を返した時点でそのコマンドを `/wiki/api/v2` に切り替え
  （Cloud と判定したホストに限る。`api.atlassian.com` のゲートウェイは常に Cloud と判定される）、2.31.2 で
  Markdown の変換が CJK 対応の強調になった（pchuri/confluence-cli#300）ので、サブコマンドはすべて CLI に渡す。
  2026-11-03 からそのリリースまでは Agent 側の v2 shim がページ操作を受けていた（#3266）が、CLI が両方を
  満たした時点で撤去した。グループの細粒度スコープは CLI の README の表に従い、ページ・スペース・祖先
  （`read:content.metadata`: `info`・`create-child`・`copy-tree`・`export`）・ブログ記事・フォルダ（フォルダの
  子一覧の `read:hierarchical-content` を含む）。あえて要求しないもの: `delete:*`（エージェントはページを
  削除しない）と v2 のコメント用スコープ（返信、`--inline-selection` だけのインラインコメント、
  `comment-resolve`）で、これらは 401/403 になる。コメントの一覧、ほかのコメント追加、添付・バージョン・
  プロパティは CLI でもまだ v1 で、Atlassian が廃止したサイトでは 410 になる。細粒度スコープ
  （`jirax.confluenceRequiredScopes`）のどれかが欠けた認可は `confluenceScopes: "outdated"`: 設定画面は
  再接続を案内し、`confluence-cred` は接続を渡したまま（検索は動く）`outdated=` 行を添え、ラッパーは v2 に
  移るコマンドの前に 1 度だけ表示する。`workspace/confluence-convert-golden-test.sh`（CI が固定版の CLI を
  入れて実行）が日本語と韓国語のゴールデンで Markdown↔storage を固定するので、CJK の強調が後退する
  バージョンへの更新は出荷前に落ちる。
- **読み取りのリトライ**: ラッパーの `readonly_cmd` に挙げたサブコマンド（`attachments` は
  `-d`/`--download`/`--dest` なしのときだけ）は、CLI 自身のエラー行から読んだ通信エラー（ECONNRESET・
  ETIMEDOUT など。HTTP ステータスは対象外）のあと最大 2 回やり直し、最後の実行だけを出す。stdout と
  stderr が端末でないときに限る。1 回の上限は `AF_CONFLUENCE_TIMEOUT`（既定 60 秒、0 = 無制限）で、
  `timeout(1)` でなくシェルの監視で切るので、トークンを受け継ぐ補助プロセスが無い。知らない語は書き込みと
  みなして 1 回だけ走らせる。
- **ページの書き込み**（`create`・`create-child`・`update`・`move`。`run_write`）は再送しない。端末が
  なければ同じ上限で 1 回だけ走らせ（CLI はリクエストに期限を設けないため）、端末があれば上限は付けず、
  stderr をそのまま表示しつつ控えを取る（`tee`。トークンは渡らない）。どちらでも期限切れや通信エラーの
  ときは「may or may not have been written」の 1 行を足す。CLI はソケットのエラーしか出さないため。
  `--file` の本文は `iconv -f UTF-8 -t UTF-32LE` で検査し（UTF-8 への変換では U+10FFFF 超や 5 バイト列が
  通る）、不正なら拒否する。CLI は置換文字で読み込み、化けた本文を終了コード 0 で書き込むため。通常の
  ファイルでない `--file`（`/dev/stdin`、パイプ）は一度だけ専用の一時ファイルに読み込み、検査してから
  そのパスを渡す。CLI には stdin を渡さないため。引数は commander と同じ規則で読む（値を取るオプションは
  次の語を取る、`--` 以降はオプションでない、`--file` が複数なら最後が効く）ので、CLI が実際に使う `--file`
  だけを検査・コピーし、`--file=…` に見えるだけの本文には触れない。端末ありのときの tee は `exec {fd}>` で
  開き、写しを読む前に終了を待つ。
- **利用者自身の設定が勝つ。中身は読まず、何があるかで決める**: ホスト・身元・認証情報を選ぶ
  `CONFLUENCE_*` 変数、`--profile` フラグ、`CONFLUENCE_CONFIG_DIR`（なければ
  `$XDG_CONFIG_HOME/confluence-cli` と `~/.confluence-cli`）の `config.json` のどれかがあれば、CLI は
  そのまま走る。`init` / `profile` / `stats` / `help` / `--version` / `--help` は Agent に尋ねないので、
  Toolchains のプローブがストアロックに触れることもない。
- **フェイルクローズ**: ヘルパーのエラーは認証を注入せずに CLI を走らせる（設定画面と
  `confluence init` を示す 1 行のヒントつき）。止めるのは `unusable=` の返答だけ。トークンは
  ラッパーの変数と、最後に CLI を走らせる 1 コマンドへの前置代入としてだけ渡され、argv にも、ファイルにも、出力にも出ない
  （`workspace/confluence-auth-wrapper-test.sh` が CI で、スタブ相手にそれぞれを確かめる）。
  `CONFLUENCE_CLI_ANALYTICS=false` で、CLI が設定ディレクトリに利用回数ファイルを書くのを止める。
- **5xx のヒント**: Confluence Cloud が 5xx を返したときは、エラーの後に `status` ウォッチを案内する
  1 行を足す（ADR 0133）。Cloud とは、接続のサイトが `atlassian.net` の下にあり（`watch.JiraCloudHost` の
  規則）、API のホストがそのサイトか `api.atlassian.com` であること。付けるのは、ラッパーがもともと stderr を
  持っている実行だけ：標準出力と標準エラーが端末でないときの読み取り専用のコマンド（`readonly_cmd`、
  最後の試行）と、端末の有無にかかわらずページの書き込み（`create`・`create-child`・`update`・`move`）。
  数えるのは confluence-cli 2.31 自身のエラー処理の形だけ：stderr が `Error: Request failed with status
  code 5xx`（axios のメッセージ）で始まり、その 1 行だけか `API response:` が続くもの。Confluence の応答本文に
  あるステータス、コマンド自身のメッセージに包まれたエラー、前に別の行（非推奨や front matter の警告）が
  あるものにはヒントを付けず、`confluence api`（本文だけを出す）と `--json`（stderr は 1 つの JSON
  オブジェクトで、後ろに行を足すとそれを解析する読み手が壊れる）にも付けない。`https_proxy`・`HTTPS_PROXY`・
  `all_proxy`・`ALL_PROXY` のどれかがあるときも付けない。axios はプロキシの CONNECT の失敗ステータスを
  サーバの応答のように返すため。ステータスはサイトのものとみなす。これは前提で、axios は別ホストへの
  リダイレクトをそれと示さずに追う。これらのコマンドがサイトの外へリダイレクトされることは知られていないが、
  そうなった先の 5xx は Confluence のものとして伝わる。ヒントの行は上限つきの `timeout --foreground printf` で
  書くので、stderr の読み手が閉じても止まっても、ラッパーが終わったり止まったりせず、書き手は端末の前景グループに
  残る（そうでないと `stty tostop` で止められる）。`PATH` に `timeout` が無ければ行を書かない。無人の実行
  では、判定中のシグナルでも 130 で終わる。
- **版の固定**: Dockerfile の `CONFLUENCE_CLI_VERSION`。パッケージは `npm-shrinkwrap.json` を
  同梱するので、依存ツリーも一緒に固定される。Dockerfile は `--version` が固定した版を出すことを確かめる。
- **エンドツーエンドでは未検証**: イメージのビルドと、全スコープを持つ実際の認可は実行していない
  （どちらも開発用ワークスペースからは届かない）。スコープ一覧は CLI の README が書くコマンドに
  沿っている。

## 8.5 Claude 認証・オンボーディング（L2 の本丸）

**方式**: CLI 自身のサブスクリプションサインイン `claude auth login --claudeai`。Agent が
PTY を駆動して authorize URL を抽出し、Console が表示し、利用者が自分のブラウザで承認して
コードを貼り戻すと、**CLI 自身が資格ファイルを書く**（`$CLAUDE_CONFIG_DIR/.credentials.json`、
refresh token 付き）。エンドポイントは `POST /api/connections/claude/{start,complete}` と
`DELETE /api/connections/claude`。状態は `claude auth status`、切断は `claude auth logout`。
端末で手動の `/login` も引き続き使える。

- **検証で確定した土台**: サブスクのフローのリダイレクト URI は**ホストされたコード表示
  ページで、localhost コールバックに一切依存しない**。ヘッドレス・リモートで無条件に成立する。
- **「ログイン方式の選択が出る」は認証でなくオンボーディングの問題。** `claude auth status` が
  ログイン済みでも `hasCompletedOnboarding` が無いと対話 TUI はウィザードを再実行し、その
  先頭がログイン方式の選択なので**未認証に見える**。対策はセッション起動ごとに
  `hasCompletedOnboarding` とフォルダの `hasTrustDialogAccepted` を seed すること
  （`ensureFolderTrusted`）。**権限スキップでもこれらは飛ばせない**。
  `CLAUDE_CONFIG_DIR` を設定していると **`.claude.json` もその配下から読む** — home 側を
  書いても効かない。
- **失効は見える。** `CredentialExpiry` が資格ファイルの期限を読み、状態に
  `expires_at` / `days_left` / `expired` が載る。失効したセッションは `auth` 状態になり、
  送信は `auth_expired` で拒否される。再認証は切断して同じフローをやり直す。Agent 自身の
  環境にあるトークン（`CLAUDE_CODE_OAUTH_TOKEN`・`ANTHROPIC_API_KEY`）はファイルより優先
  される。
- **`claude auth status` は遅い**（実測 21〜28 秒）ので、状態の問い合わせはリクエスト経路の
  外で専用の予算で回す。
- **教訓（繰り返さないために残す）:**
  1. setup token を `CLAUDE_CODE_OAUTH_TOKEN` で注入 → **ヘッドレス専用で、対話 TUI は
     読まない**。
  2. refresh token の無い合成資格ファイル → 対話 TUI が**拒否**する。
  3. `ANTHROPIC_AUTH_TOKEN` → 認証は通るが API 利用として課金され、サブスク機能を殺しうる。
  - **判定の教訓**: 状態コマンドもバナーも認証が効くことを証明しない。**実プロンプトと
    実応答だけが証明する。** そして **auth と onboarding は別物**
    （[decisions/0002](../decisions/0002-claude-auth-onboarding.ja.md)）。

## 8.6 その他のエージェント CLI

どの kind がログインでき、メンバーが Console からどうするかは
[ref/agents](../../guide/ref/agents.ja.md#サインイン方法)。この節はその下の契約だけを
書く。**どの kind も CP のコールバックを要さない。** kind に資格が届く道は 3 つ:

- **CLI 自身のログインを Agent が駆動**し、その後 CLI が自分の資格を書く: codex・cursor・
  kiro・agy・muse、および opencode のアカウントサインイン。
- **メンバーが貼るキー**: opencode のプロバイダキーは暗号化ストアに置いて環境に注入する。
  codex と muse の API キーは CLI に渡し、CLI が自分のファイルを書く。
- **別の接続**: copilot は GitHub の接続（§8.3）に乗る。lcpp は配備のエンジン（§8.9）か
  メンバー自身の llama.cpp サーバを使う。

| kind | エンドポイント（`/api/connections/` 配下）| 資格の所在 |
|---|---|---|
| codex | `codex/api-key`・`codex/device/{start,poll}`・`DELETE codex` | `~/.codex/auth.json`（CLI 所有）|
| opencode | `PUT opencode`・`DELETE opencode/{env}`・`opencode/oauth/{start,poll,cancel}`・`DELETE opencode/oauth`・`opencode/serve/restart` | キーは暗号化ストア。アカウントは opencode 自身の DB |
| cursor | `cursor/{start,poll}`・`DELETE cursor` | `~/.config/cursor/auth.json`（CLI 所有）|
| kiro | `kiro/{start,poll}`・`DELETE kiro`・`kiro/install` | CLI 自身の DB |
| agy | `agy/{start,complete}`・`DELETE agy` | CLI 自身のトークンファイル |
| muse | `muse/{start,poll,api-key}`・`DELETE muse`・`muse/install` | `~/.config/muse/auth.json`（CLI 所有）|
| copilot | —（状態は `GET /api/connections` の 1 フィールド）| GitHub の接続。Managed の子には `COPILOT_GITHUB_TOKEN` として渡す |
| lcpp | `PUT lcpp`・`DELETE lcpp`・`lcpp/check` | メンバー自身のサーバは暗号化ストア。配備のエンジントークンは保存しない |

ログインの駆動方法（壊れるのはここ）:

- ログインの状態は Agent のメモリにしか無いので、CP はこれらのフローを `restLoginFlow` で
  中継し、ワークスペースが収束しきる前は、退役するタスクにフローを失わせる代わりに断る。
- codex（`--device-auth`）・cursor・kiro・agy は PTY で動かし、Agent が画面から URL（と
  コード）をスクレイプする。agy にはヘッドレスのログインが無く、Agent が対話 TUI を
  オンボーディングまで辿る。muse は **PTY でなくパイプ**で動かす（PTY だと Enter を待って
  止まる）。opencode のアカウントのフローは画面でなく `opencode serve` 自身の HTTP API を通る。
- **codex**: 環境変数での資格注入は効かない（`codex login status` がログアウトのまま）ので、
  両経路とも CLI 自身にファイルを書かせる。OpenAI 側のポーリングは CLI が自分で行う。
  ChatGPT アカウントで device code ログインが無効だと、start は `no_url` で失敗する。接続済み
  カードは `auth.json` の `auth_mode` と id token の claim から email とプランを読む。
- **opencode**: 環境変数名は `^[A-Z][A-Z0-9_]{1,63}$` に一致する必要がある。**キーは
  コマンドラインに載せない**: ターミナル（CLI）のセッションは `tmux new-session -e` で、
  Managed のセッションは共有 `opencode serve` デーモンの環境で受け取る。キーを変えたら
  `serve/restart` が要るのはこのため。平文の auth ファイルは作らない
  （[04 §4.3](04-agent.ja.md)）。
- **muse**: アカウントでサインイン中は、API キーの保存を `account_login_present` で拒否する。

## 8.7 MCP — 対外契約

| 面 | 接続する側 | 認証 | スコープ |
|---|---|---|---|
| CP の `/mcp` | 外部の Claude クライアント | Bearer PAT（ログインゲートの除外パス）| member ツール + admin の read/write ツール（**role は呼び出しごとに live 再解決**）|
| Agent の `mcp-stdio`（アシスタント面）| コンテナ内のアシスタントチャット | 同じコンテナの Agent 自身のトークン | 既定は read-only。`--write` でフリート操作を広告 |
| Agent の `mcp-stdio`（セッション面）| セッション内の全エージェント CLI | Agent 自身のトークンを子に転送 | 下記の狭い集合 |
| 利用者・テナントが足す MCP サーバ | 全エージェント CLI | サーバの求めるもの | — |

**CP のエンドポイント**は `AF_MCP_ENABLED=true` のときだけ存在する。POST のみの JSON-RPC を
JSON で返し（SSE なし）、両方のプロトコル世代を話す
（[decisions/0032](../decisions/0032-mcp-2026-07-28.ja.md)）。PAT はハッシュで保存し
（`GET|POST /api/pat`・`DELETE /api/pat/{id}`）、scope は role の上限に切り詰める。テナントは
常にトークンから決まる。member ツールは自分のセッションの駆動・起動・掃除・計量とメモの
管理。admin ツールはワークスペース・使用量・egress・監査ログを読み、書き込みはワーク
スペースやセッションの停止・クォータ設定・許可リスト変更の**提案**だけで、書き込みは
PAT を主体として監査に残る。危険な段（鍵ローテーション・ワークスペース再作成・一括停止）は
予定しない（[decisions/0006](../decisions/0006-mcp-unified.ja.md)）。クライアント設定は:

```json
{"mcpServers":{"agent-fleet":{"type":"http","url":"<PUBLIC_BASE_URL>/mcp","headers":{"Authorization":"Bearer <PAT>"}}}}
```

**セッション面**は組み込みサーバ（`mcpreg` の `BuiltinAF`）で、起動ごとの名前 `af_<8 hex>` で
登録するため、リポジトリ独自の `af` に隠されない。claude・opencode・codex・cursor・kiro・
agy・copilot にはネイティブ設定へ書き込み、muse にはワイヤで送り、lcpp はプロセス内で呼ぶ。
codex は MCP の子を空の環境で起動するので、`AGENT_TOKEN`・`AGENT_ADDR`・`AF_SESSION_NAME`・
`AF_CP_BASE_URL`・`AF_MEMO_TOKEN` を明示的に転送する。広告する集合は `mcpStdioToolList` が
組み立てる:

| 群 | 条件 |
|---|---|
| 引き継ぎ・`af_report`・`af_stop_after_turn`、セッションの状態と使用量、メモ（一覧・追加・更新）、`branch_name`（ブランチ名リゾルバー、ADR 0103）| 常に |
| Chromium Attach のツール | `--chromium-attach` 付きで起動したとき。組み込みの登録は常にこれを渡す（`mcp-stdio --self-report --chromium-attach`）|
| `list_peer_sessions`・`send_to_peer_session`・`peek_session_output`（読み取りのみ） | 利用者のピアメッセージ設定 |
| `search_sessions`（過去セッションの会話の全文検索。読み取りのみ、ADR 0110） | 利用者の過去セッション検索の設定（既定でオン） |
| `memory_index`・`memory_search`・`memory_read`・`memory_save`・`memory_forget`（全種別で共有する AF のメモリ、ADR 0108） | 利用者の Agent Fleet のメモリの設定（既定でオフ） |
| セッションの起動と操縦（`create_session` …）。操縦は呼び出し元自身の子にだけ届く | 利用者のセッション起動設定 |
| `generate_image` | 利用者の画像生成設定、その上で `tools/list` ごとに判定 |
| 画像スタジオのツール | セッションがスタジオに結び付いているとき |

広告していないものは**呼び出しでも拒否**する（最後の `tools/list` と照合）。集合が変われば
監視役が `notifications/tools/list_changed` を送る。メモやセッションの削除はここには出さない。

**利用者・テナントが足すサーバ**（[decisions/0031](../decisions/0031-mcp-registry.ja.md)）は
各 CLI 自身のグローバル設定に書き込み、Agent は自分が書いた名前だけを消す。テナントの
サーバは `GET /internal/mcp-servers`（`AF_MCP_TOKEN`）から取り、CP に届かないときは最後の
写しを使い続ける。組み込みの運用サーバ（PagerDuty・Grafana・CloudWatch・AWS）は
`workspace-agent mcp-run <id>` として動き、起動時に保存済みの資格を注入する。

## 8.8 AWS

AWS と話すものは無関係に 2 つあり、混同してはいけない: 配備自身のアカウントを使う CP と、
自分のアカウントを使うメンバー。

**配備自身のアカウント**（CP の IAM ロール。何も保存しない）。本番は `ecs-ec2` で動いている。
ランタイムはタスク定義の登録・サービスの upsert・EFS アクセスポイントの作成・SSM
SecureString パラメータとしての秘密の注入を行い、`ecs-ec2` はユーザーごとの永続 EBS home・
EC2 スロットプール・スナップショット・SSM `SendCommand` を足す（[09 §9.5](09-deploy.ja.md)）。
CP はエンジン用インスタンスを EC2 Fleet でも買い（`engineFleetAPI`、
[decisions/0077](../decisions/0077-engine-boxes-bought-by-cp.ja.md)）、Cloud Map・Cost
Explorer・Polly・S3・Secrets Manager・CloudWatch Logs も呼ぶ。SDK クライアントはそれぞれ
インターフェース（`ecsAPI`・`ec2API`・`engineFleetAPI` …）の裏にありテストできる。CP は
Bedrock を呼ばない。

**メンバーのアカウント**（パターン (a)。**AWS の秘密は CP に保存も到達もしない**）:

- プロファイルは CP の行（`ssm_profile`、SSM の接続先は `ssm_host`。[06 §6.2](06-data.ja.md)）。
  ワークスペースは `GET /internal/aws-profiles`（`AF_AWS_PROFILES_TOKEN`）で取得し、
  `~/.aws/config` に管理ブロックとして書く。
- プロファイルには種類があり、`sso` か `assume_role`（issue #1109）。後者はロール ARN、引き受け元の `sso` プロファイルの id、任意の
  外部 ID・セッション名・有効期間を持ち、ポータルは持たない。管理ブロックには、その元が書き出されている間だけ `role_arn` +
  `source_profile` として書く。ブリッジのワイヤはこれらの行にだけ `kind`・`roleArn`・`sourceProfile`・`externalId`・`sessionName`・
  `durationSeconds` を載せ、`sso` の行には載せないので、`sso` プロファイルの書き出しは変わらない。ストアは、同じメンバーの `sso`
  プロファイルでない元を拒み、連鎖を宙に浮かせる削除と種類の変更も拒む。
- **SSM セッション**はワークスペース内で `aws sso login --use-device-code --no-browser`、続けて
  `aws ssm start-session` を実行する。Console は device code を
  `GET /api/sessions/{name}/ssm-login` でポーリングする。
- **`af-aws-exec`** は自分でログインを始めず Console に頼む
  （[decisions/0102](../decisions/0102-aws-login-through-the-console.ja.md)）: device code は
  メンバーがボタンを押したときだけ始まる（`/api/aws-login/…`）。コードと URL は CP を
  通ってブラウザへ届き監査に残るが、トークンは通らない。子プロセスはコンテナと
  インスタンスメタデータの資格を外した環境で動くので、ワークロードロールにフォールバック
  できない。
- SSO キャッシュはワークスペース内の `~/.aws/sso/cache/` にある。

鍵の custodian は AWS KMS にできる（`AF_KEY_CUSTODIAN=kms`。`KeyCustodian`、[07 §7.6](07-security.ja.md)）。

## 8.9 エンジン

エンジンは配備が提供するモデルサーバ——llama.cpp、ComfyUI、OpenAI 互換の画像 API。
**ワークスペースは配備のエンジン表にあるエンジンと直接話さず**、上流の資格も持たない:

- CP はワークスペース起動時に per-membership の発行用トークン `AF_ENGINE_ISSUE_TOKEN` を
  注入する。Agent はそれで `POST /internal/engine/token` から、membership とエンジンの
  キー 1 つに縛られ、呼び出し側が session を指定したときはその 1 セッションにも縛られる
  ゲートウェイトークンを買う。指定しない経路（opencode の共有 Managed デーモン・画像生成・
  起動時の問い合わせ）はワークスペース全体に効く。`engineToken` は寿命の半分までキャッシュする。
  opencode はトークンを `AF_ENGINE_TOKEN` として受け取り、Agent の中で動く lcpp と画像生成はそのまま使う。
  どちらも呼び先はログインゲートの除外パスである CP のゲートウェイ `/engine/{key}/v1/…`。上流の資格は CP が足す: 外部の行なら CP 環境の
  `AF_ENGINE_API_KEY_<KEY>`、CP が管理する行なら SSM SecureString
  （[decisions/0083](../decisions/0083-openai-compat-image-provider.ja.md)）。
- **メンバー自身の llama.cpp サーバ**（§8.6 の lcpp）は例外で、Agent がその URL へ暗号化
  ストアの任意の API キーを付けて直接アクセスし、CP は関わらない。設定されていれば配備の
  エンジンより優先される。
- **別配備のエンジンの借用**は CP から CP への外向きだけ
  （[decisions/0079](../decisions/0079-remote-engine-from-another-deployment.ja.md)）。借りる
  側は `AF_REMOTE_ENGINE_URL`・`AF_REMOTE_ENGINE_TOKEN`（貸す側の super_admin が
  `POST /api/admin/engines/issue-token` で発行）・任意で `AF_REMOTE_ENGINE_KEYS` を設定する。
  発行トークンをエンジントークンに交換してメモリ上だけに持ち、貸す側の
  `GET /internal/engine/catalog` をポーリングする。貸す側は新たに何も保存しない。手順は
  [operate/engines/borrow](../../guide/operate/engines/borrow.ja.md)。
- **モデル取り込み**は Hugging Face と Civitai から配備全体のトークンで取得する。super_admin が
  設定し、設定の行に封緘する。AWS では取り込みタスクのためにスタックの Secrets Manager の
  シークレットにも写すが、CP はそこに書くだけで読まない。
- codex や agy での画像生成は、その CLI 自身のサインインを使う（§8.6）。キーは関わらない
  （[decisions/0069](../decisions/0069-image-generation-providers.ja.md)）。

## 8.10 チャットブリッジと運用ツール

- **Discord と Slack**（[decisions/0020](../decisions/0020-chat-bridge.ja.md)）: 各利用者が
  自分のボットを登録し、CP でなく **Agent** が外向きの WebSocket を張りっぱなしにする。
  Discord はボットトークンで Gateway、Slack はボットトークンとアプリレベルトークンで Socket
  Mode。webhook も公開 URL も無いので、ブリッジはワークスペースが動いている間だけ生きる。
  CP は `PUT|DELETE /api/connections/{discord,slack}` と点検用エンドポイントを中継する。送信
  専用の Teams 枠は設計だけで実装は無い。
- **PagerDuty と Grafana**: 貼付した API トークンを暗号化ストアに置き
  （`PUT /api/connections/{pagerduty,grafana}`）、§8.7 の運用 MCP サーバが使う。CloudWatch と
  AWS はプロファイル名だけを保存し、メンバーの AWS プロファイル（§8.8）を使う。
