---
audience: "Docker Compose で配備を構築する人（ホストのターミナルを扱う情シス / SRE）"
source_of_truth: "`deploy/compose/` の `docker-compose.yml`・`.env.example`・スクリプト（食い違ったらこのページのバグ）"
---

# Docker Compose で構築する

[English](install.md) | 日本語

1 台の Linux ホストに Docker Compose で Agent Fleet を構築し、最初の管理者がサインインできるところまでのコマンドをまとめます。
各手順で何を決めるかは [インストールする](../install.ja.md) に、前もって準備することは [Docker Compose での配備を準備する](prepare.ja.md) にあります。このページは、その手順を実際に打つときに開きます。

## 全体像

| あなたがやること | 起きること |
|---|---|
| `.env` を作り、シークレット・`DOCKER_GID`・公開 URL・IdP を書く | Control Plane がこの値で起動する |
| ワークスペースのイメージを用意する（取得するか、ソースからビルドする） | Control Plane がメンバーごとに `docker run` でワークスペースを起動できる |
| `docker compose up -d` で起動する | Control Plane（`cp`）と Caddy が動き、Caddy が TLS の証明書を取る |
| `SUPER_ADMIN_EMAILS` のアカウントでサインインする | そのアカウントが配備管理者になり、ワークスペースを起動できる |

作業するディレクトリは `deploy/compose/` です（リリースのバンドルなら、展開したディレクトリ）。

## このディレクトリにあるもの

| ファイル | 役目 |
|---|---|
| `docker-compose.yml` | `cp`（Control Plane）と `caddy`（TLS の自動取得）のサービス |
| `Caddyfile` | リバースプロキシと Let's Encrypt（ACME）。自己署名に切り替える `tls internal` もここにあります |
| `.env.example` | すべての設定。`.env` にコピーして使います |
| `backup.sh`・`restore.sh` | バックアップと復元（[バックアップして復元する](../run/backup-restore.ja.md)） |
| `load-images.sh` | ローカルの tar からイメージを読み込む。レジストリに届かないホスト専用です（[閉じたネットワークに入れる](../run/air-gapped.ja.md)） |
| `release.sh` | バージョンの付いたリリースのバンドルを作る。メンテナー向けです |
| `docker-compose.macos.yml` | Mac で動かすためのオーバーレイ（[macOS（Apple Silicon）で動かす](macos.ja.md)） |

リリースのイメージは GHCR に公開されています。

- `ghcr.io/k-k1/agent-fleet/control-plane:<版>` と `ghcr.io/k-k1/agent-fleet/workspace:<版>` です。
- `.env` の `REGISTRY` と `VERSION` で決まります。公開のパッケージなので、レジストリへのログインはいりません。
- 社内のミラーから取るときは、`REGISTRY` をそこに向けます。

## 始める前に

| 用意するもの | 補足 |
|---|---|
| Docker（Engine と `docker compose`）が動く Linux ホスト | Apple Silicon の Mac なら 1 人で使えます（[macOS（Apple Silicon）で動かす](macos.ja.md)） |
| 公開ドメインと、このホストを指す DNS の A / AAAA レコード | TLS に使います。社内だけなら `Caddyfile` の `tls internal` を使います |
| サインイン用の IdP のクライアント | Google の OAuth 2.0 ウェブクライアント、または Entra ID・Okta・Keycloak・Auth0・Cognito・GitLab の OIDC アプリ。登録するリダイレクト URI は、いくつ使っても 1 つです |
| エージェントのシート | 各メンバーが最初の起動のあとに Console から自分のシートでログインします。個人の Pro / Max より、会社の Team / Enterprise のシートをおすすめします |
| （`agy` を使うなら）RDRAND を出す CPU | 下の「Antigravity CLI と RDRAND」 |

SAML しかない IdP（HENNGE One・TrustLogin・CloudGate など）は、oauth2-proxy か Keycloak を前に置いて `AUTH=proxy` で使います。

### Antigravity CLI と RDRAND

`agy`（Antigravity CLI）は FIPS のビルドで、CPU の RDRAND 命令がないと起動の時点で止まります。`grep -w rdrand /proc/cpuinfo` で確かめます。

- カーネルが命令を取り下げているホスト（RDRAND が定数を返す AMD Ryzen Embedded など）では、Agent が OpenSSL の CPU 検出から RDRAND を外して agy を動かします。このとき乱数は CPU ではなくカーネルから取り、Console の agy のカードにそう出ます。
- FIPS モジュール自身のエントロピー源を必須とする配備では、`AF_AGY_RDRAND_MASK=0` を設定します。そのときは、エージェントの選択肢から `agy` が消えます。

## 1. 公開リリースから始める

公開リリースにビルドは要りません。Control Plane・Caddy・ワークスペースのイメージは GHCR から取り、compose のファイルはリリースのバンドルに入っています。
[配布リポジトリ](https://github.com/k-k1/agent-fleet-dist) の `install-compose.sh` が、何もない状態から Console が動くところまで進めます。ホストで次を実行します。

```bash
curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-compose.sh | bash
```

| 段階 | することは |
|---|---|
| 取得 | 最新のバンドル（`AF_VERSION` を指定すればその版）をダウンロードし、リリースの `SHA256SUMS` で検証して、`./agent-fleet-<版>/` に展開する |
| イメージの取得 | `cp` と `caddy` のイメージ、それにワークスペースのイメージを取る（ワークスペースは `docker compose pull` では取れないので、ヘルパーが別に取る） |
| 質問 | 下の質問をターミナルでたずね、`.env.example` から `.env` を書く（権限 600。コメントはそのまま残る） |
| 準備 | `AF_MASTER_KEY` と `AF_COOKIE_SECRET` を生成し、`DOCKER_GID` をホストから埋め、`DATA_DIR` を 1000:1000 の持ち物として作る。`sudo` を使うのはこのディレクトリだけ |
| 起動 | `docker compose up -d` を実行するかをたずね、`/healthz` が `ok` を返すまで待つ |

たずねることと、答えが入る `.env` のキーは次のとおりです。

| 質問 | キー |
|---|---|
| Console の DNS 名 | `PUBLIC_DOMAIN`、`PUBLIC_BASE_URL` |
| サインインの提供元: `google`、`oidc`（Entra ID・Okta・Keycloak など）、`none`。続いてクライアント ID とシークレット（シークレットは画面に出さずに読む） | `GOOGLE_OAUTH_*`、または `AF_OIDC_PROVIDERS` と `AF_OIDC_<ID>_*` |
| 最初の管理者 | `SUPER_ADMIN_EMAILS` |
| サインインを許すアドレスかドメイン（既定は管理者のアドレス） | `AF_OAUTH_ALLOWED_EMAILS`、`AF_OAUTH_ALLOWED_DOMAINS` |
| ほかの人を招待で入れるか、自動で入れるか（既定は `invite`） | `AF_PROVISION` |
| データのディレクトリ（既定は `.env.example` の値） | `DATA_DIR` |

- `AF_MASTER_KEY` は、生成したときに **1 度だけ**表示されます。パスワードマネージャーに控えるまでヘルパーは待ちます。`DATA_DIR` にもバックアップにも入りません（[配備のキーを扱う](../secure/deployment-keys.ja.md)）。
- **すでにある `.env` は上書きしません。** 設定済みのディレクトリで再実行しても、`.env` は何も変わりません。
- サインインの提供元としての GitHub と、ほかのキーはたずねません。`none` を選ぶか、あとから `.env` を編集します。各変数の意味は `.env.example` に書いてあります。
- IdP に登録するのは `https://<PUBLIC_DOMAIN>/oauth2/callback` です（[手順 3](#3-サインインの-idp-を書く)）。提供元をたずねるときにヘルパーが表示します。
- Mac ではヘルパーは取得だけを行います。Mac の構成には固有の値があるためです（[Apple Silicon の Mac で動かす](macos.ja.md)）。

### ターミナルなしで実行する

別のスクリプト（たとえば ec2-single のインストーラー）は、答えを変数で、または `AF_INSTALL_ANSWERS` で指す `AF_INSTALL_*=値` の行のファイルで渡せます（1 行ずつ読み、`source` はしません。設定済みの変数はファイルより優先されます）。答えを 1 つでも渡すと、ヘルパーは一切たずねません。答えはネットワークに触れる前に検査します。足りない答えや不正な答えがあると、何もダウンロードせずに終了コード 2 で止まります。空白・引用符・`$`・バックスラッシュを含む値は受け付けないので、そのような値は `.env` に手で書きます。管理者は全員、サインインの許可リストに含まれている必要があります（含まれないとサインインできません）。渡す `AF_MASTER_KEY` と `AF_COOKIE_SECRET` は 32 バイト以上（base64 なら 43 文字以上、16 進なら 64 桁以上）です。`AF_VERSION` を指定し、その展開先にすでに `.env` があるときは、答えを一切見ません。ファイルは CRLF 改行でもかまいません。設定されている変数は、空であってもファイルより優先されます。`AF_SKIP_CONFIG=1` と macOS ではファイルを読みません。

| 変数 | 入るキー | 備考 |
|---|---|---|
| `AF_INSTALL_DOMAIN` | `PUBLIC_DOMAIN`、`PUBLIC_BASE_URL` | 必須 |
| `AF_INSTALL_IDP` | | 必須: `google`、`oidc`、`none` |
| `AF_INSTALL_GOOGLE_CLIENT_ID`、`AF_INSTALL_GOOGLE_CLIENT_SECRET` | `GOOGLE_OAUTH_CLIENT_ID`、`_SECRET` | `google` のとき必須 |
| `AF_INSTALL_OIDC_ID`、`_ISSUER`、`_CLIENT_ID`、`_CLIENT_SECRET`、`_TRUST` | `AF_OIDC_PROVIDERS`、`AF_OIDC_<ID>_ISSUER`、`_CLIENT_ID`、`_CLIENT_SECRET`、`_TRUST` | `oidc` のとき必須。`_ID` は `entra` のような短い小文字の名前、`_TRUST` は `email_verified` か `issuer` |
| `AF_INSTALL_ADMIN` | `SUPER_ADMIN_EMAILS` | 必須。カンマ区切り |
| `AF_INSTALL_ALLOWED` | `AF_OAUTH_ALLOWED_EMAILS`、`_DOMAINS` | アドレス、またはドメイン（`example.com` か `@example.com`）。既定は管理者のアドレス |
| `AF_INSTALL_PROVISION` | `AF_PROVISION` | `invite`（既定）か `auto` |
| `AF_INSTALL_DATA_DIR` | `DATA_DIR` | 素直な絶対パス（`..`・`:`・空の要素は不可）。`/tmp` の下や、シンボリックリンクで `/tmp` に解決されるパスは不可 |
| `AF_INSTALL_DOCKER_GID` | `DOCKER_GID` | 既定はホストの `docker` グループ。なければ `/var/run/docker.sock` のグループ |
| `AF_INSTALL_MASTER_KEY`、`AF_INSTALL_COOKIE_SECRET` | `AF_MASTER_KEY`、`AF_COOKIE_SECRET` | 既定は生成。生成したマスターキーは標準エラーに 1 度だけ表示し、待たずに続行する。渡した値は表示しない |
| `AF_INSTALL_UP` | | `1` なら `docker compose up -d` を実行し、`/healthz` を待つ（待つ秒数は `AF_INSTALL_HEALTH_TIMEOUT`、1〜3600、既定 120）。既定は `0`。`AF_INSTALL_IDP=none`（まだサインインできない）、`DATA_DIR` を作れなかったとき、`.env` がすでにあるときは実行しません。起動や待機に失敗すると終了コード 1 です |

`AF_VERSION`・`AF_DEST`・`AF_SKIP_PULL=1`・`AF_SKIP_CONFIG=1`（取得だけ行い、`.env` を書かない）はこれまでどおりです。答えもターミナルもないときは、従来どおり取得だけを行い、手作業の手順を表示します。

```bash
AF_INSTALL_ANSWERS=./answers.env AF_INSTALL_UP=1 \
  bash <(curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-compose.sh)
```

### 同じ手順を手作業で

ヘルパーを使わないとき、またはヘルパーが書いた値を変えるときは、展開したディレクトリで次を行います。

`DATA_DIR` は、Control Plane が動くユーザー（uid 1000、`docker-compose.yml` の `user: "1000:1000"`）が書けるようにして作ります。既定の `/srv/agent-fleet/data` はふつうのユーザーには作れないので、下の 4) のとおり `sudo` で作って所有者を 1000:1000 にします。

```bash
cd agent-fleet-<版>
cp .env.example .env
# 1) シークレットを作って .env に書く:
head -c 32 /dev/urandom | base64   # -> AF_MASTER_KEY   （控えをパスワードマネージャーに残す）
head -c 32 /dev/urandom | base64   # -> AF_COOKIE_SECRET
# 2) DOCKER_GID にホストの docker グループを入れる:
getent group docker | cut -d: -f3  # -> DOCKER_GID
# 3) .env に PUBLIC_DOMAIN / PUBLIC_BASE_URL / IdP（GOOGLE_OAUTH_* と
#    AF_OIDC_* のどちらか、または両方）/ AF_OAUTH_ALLOWED_DOMAINS / SUPER_ADMIN_EMAILS / DATA_DIR を書く
# 4) DATA_DIR を作り、CP を動かすユーザー uid 1000 の持ち物にする（既定の
#    /srv/agent-fleet/data には sudo が要る）:
DATA_DIR="$(grep -E '^DATA_DIR=' .env | cut -d= -f2)"
sudo mkdir -p "$DATA_DIR" && sudo chown 1000:1000 "$DATA_DIR"

# 5) イメージを取る（REGISTRY・VERSION・WS_IMAGE はバンドルに入っている値のままにする）:
docker compose pull                                        # cp + caddy
docker pull "$(grep -E '^WS_IMAGE=' .env | cut -d= -f2)"   # ワークスペース（下を参照）

docker compose up -d
docker compose logs -f cp
```

- `AF_MASTER_KEY` は、作ったその場でパスワードマネージャーに控えます。`DATA_DIR` にもバックアップにも入りません（[配備のキーを扱う](../secure/deployment-keys.ja.md)）。
- `DOCKER_GID` を間違えると、docker のソケットで permission denied になります。
- 各変数の意味は `.env.example` 自体に書いてあります。何を選ぶかは [インストールする](../install.ja.md) の手順 1〜4 です。

ワークスペースのイメージは **compose のサービスではありません**。Control Plane がメンバーごとに `docker run` で起動するので、`docker compose pull` では取れません。

- 先に取っておかなくても、最初のワークスペースの起動で取得されます。
- 先に取っておくと、最初に「起動」を押した人が数分待たずに済みます。

## 2. ソースからビルドする（開発者向け）

リポジトリのチェックアウトから、イメージを取らずにビルドします。`deploy/compose/` で作業し、[手作業の手順](#同じ手順を手作業で)の 1) から 4)（`cp .env.example .env`、シークレット、`DOCKER_GID`、各値、`DATA_DIR`）を行います。テンプレートの `VERSION=dev` と `WS_IMAGE=agent-fleet/workspace:dev` はそのままにします。そのうえで次を実行します。

```bash
# compose がビルドするのは CP だけ。CP は WS_IMAGE からワークスペースを起動する。
docker build -t agent-fleet/workspace:dev ../../workspace

docker compose up -d --build
docker compose logs -f cp
```

## 3. サインインの IdP を書く

`.env` に書くキーと、IdP の側で作るものは IdP ごとのページにあります。

| IdP | ページ |
|---|---|
| Google | [Google でサインインする](../signin/google.ja.md) |
| Microsoft Entra ID | [Microsoft Entra ID でサインインする](../signin/entra.ja.md) |
| GitHub | [GitHub でサインインする](../signin/github.ja.md) |
| Okta・Keycloak・Auth0・Cognito・GitLab | [そのほかの OIDC でサインインする](../signin/oidc.ja.md) |

どの IdP でも、登録するリダイレクト URI は次の 1 つです。

```
https://<PUBLIC_DOMAIN>/oauth2/callback
```

リポジトリをクローンするための GitHub・Bitbucket の「OAuth で接続」は、`.env` ではなく、テナント管理者が Console で登録します（[連携に使う OAuth アプリを選ぶ](../../admin/access/oauth-apps.ja.md)）。

## 4. 最初の管理者としてサインインする

1. `https://<PUBLIC_DOMAIN>` を開きます。
2. `SUPER_ADMIN_EMAILS` に書いたアカウントでサインインします。
3. ワークスペースを起動します。

- `SUPER_ADMIN_EMAILS` は起動のときに 1 回だけ読まれ、配備管理者を決めるのはこの値だけです。リストから外して再起動すると、その人の配備管理者のロールも外れます。
- `.env.example` は `AF_PROVISION=invite` で始まります。管理者が追加するまで、ほかの人にはワークスペースができません。追加された人は、`AF_OAUTH_ALLOWED_*` に入っていなくてもサインインできます。
- テナント・メンバー・テナント専用のサインインページ（`<PUBLIC_BASE_URL>/login/<slug>`）の決め方は [テナントとプロビジョニングの方式を決める](../install-decisions.ja.md) にあります。
- 人を外す方法は [アクセスを取り消す・super_admin を引き継ぐ](../secure/offboarding.ja.md) にあります。

## うまくいかないとき

| 症状 | 見るところ |
|---|---|
| Control Plane が起動しない | `docker compose logs cp`。`curl -s http://127.0.0.1:8099/healthz` が `ok` を返すか |
| docker のソケットで permission denied | `DOCKER_GID` が `getent group docker` と同じか |
| サインインがいつも拒否される | 許可リストがすべて空で、まだ誰も招待していない（[Agent Fleet にサインインできない](../diagnose/cannot-login.ja.md)） |
| ワークスペースから公開 URL に届かない | [ワークスペースから CP に届かないとき](workspace-listener.ja.md) |

ほかの症状は [症状から原因を探す](../diagnose/checklist.ja.md) にあります。

## 関連

- [Docker Compose での配備を準備する](prepare.ja.md)
- [インストールする](../install.ja.md)
- [macOS（Apple Silicon）で動かす](macos.ja.md)
- [ワークスペースから CP に届かないとき](workspace-listener.ja.md)
- [バックアップして復元する](../run/backup-restore.ja.md)・[アップグレードする](../run/upgrade.ja.md)
- [EC2 1 台に構築する](../aws-ec2-single.ja.md)
