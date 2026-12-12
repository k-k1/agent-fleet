---
audience: "Docker Compose でデプロイメントを構築する人（ホストのターミナルを扱う情シス / SRE）"
source_of_truth: "`deploy/compose/` の `docker-compose.yml`・`.env.example`・スクリプト（記述と実装が異なる場合は実装が正）"
---

# Docker Compose で構築する

[English](install.md) | 日本語

Linux ホスト 1 台に Agent Fleet を Docker Compose でデプロイし、最初の管理者としてサインインします。構成の決定事項は[インストールする](../install.ja.md)、事前準備は[Docker Compose のデプロイを準備する](prepare.ja.md)を参照してください。

`deploy/compose/` またはリリースバンドルの展開先でコマンドを実行します。`.env` にシークレット、`DOCKER_GID`、公開 URL、IdP を設定します。ワークスペースイメージを取得またはビルドすると、Control Plane が `docker run` でメンバーごとのワークスペースを起動できます。

`docker compose up -d` で Control Plane（`cp`）が起動します。同梱の Caddy で TLS を終端する場合は、`.env` の `COMPOSE_PROFILES=caddy` を使います。外部プロキシやトンネルで終端する場合は `COMPOSE_PROFILES=` にして、プロキシから Control Plane へ転送します。`SUPER_ADMIN_EMAILS` に記載されたアカウントでデプロイメント管理者としてサインインし、メンバーを追加できます。

## デプロイ用ファイル

| ファイル | 役割 |
|---|---|
| `docker-compose.yml` | `cp`（Control Plane）と `caddy`（TLS の自動取得）のサービス |
| `Caddyfile` | リバースプロキシと Let's Encrypt（ACME）。自己署名に切り替える `tls internal` もここにあります |
| `.env.example` | すべての設定。`.env` にコピーして使います |
| `backup.sh`・`restore.sh` | バックアップと復元（[バックアップして復元する](../run/backup-restore.ja.md)） |
| `load-images.sh` | レジストリに接続できないホスト向けに、ローカルの tar からイメージを読み込みます（[閉じたネットワークに入れる](../run/air-gapped.ja.md)） |
| `release.sh` | メンテナー向けのリリースバンドル作成スクリプト |
| `docker-compose.macos.yml` | Mac で動かすためのオーバーレイ（[Apple Silicon Mac で実行する](macos.ja.md)） |

リリースのイメージは GHCR に公開されています。

- `ghcr.io/k-k1/agent-fleet/control-plane:<版>` と `ghcr.io/k-k1/agent-fleet/workspace:<版>` です。
- `.env` の `REGISTRY` と `VERSION` で決まります。公開のパッケージなので、レジストリへのログインは不要です。
- 社内のミラーから取るときは、`REGISTRY` をそこに向けます。

## 前提条件

| 用意するもの | 補足 |
|---|---|
| Docker（Engine と `docker compose`）が動く Linux ホスト | Apple Silicon の Mac なら 1 人で使えます（[Apple Silicon Mac で実行する](macos.ja.md)） |
| Console の DNS 名 | 同梱の Caddy で Let's Encrypt を使う場合は、DNS の A / AAAA レコードをこのホストに向けます。社内だけなら `Caddyfile` の `tls internal` を使います。公開の名前がない自分用なら、代わりに Tailscale を使います（[自分用のデプロイメントに Tailscale 経由でアクセスする](remote-access.ja.md)） |
| サインイン用の IdP のクライアント | Google の OAuth 2.0 ウェブクライアント、または Entra ID・Okta・Keycloak・Auth0・Cognito・GitLab の OIDC アプリ。登録するリダイレクト URI は、いくつ使っても 1 つです |
| エージェントのシート | 各メンバーが最初の起動のあとに Console から自分のシートでログインします。個人の Pro / Max より、会社の Team / Enterprise のシートをおすすめします |
| （`agy` を使うなら）RDRAND を出す CPU | 下の「Antigravity CLI と RDRAND」 |

SAML しかない IdP（HENNGE One・TrustLogin・CloudGate など）は、oauth2-proxy か Keycloak を前に置いて `AUTH=proxy` で使います。

### Antigravity CLI と RDRAND

`agy`（Antigravity CLI）は FIPS のビルドで、CPU の RDRAND 命令がないと起動の時点で止まります。`grep -w rdrand /proc/cpuinfo` で確かめます。

- カーネルが RDRAND を公開していないホスト（RDRAND が定数を返す AMD Ryzen Embedded など）では、Agent が OpenSSL の CPU 検出から RDRAND を外して agy を動かします。このとき乱数は CPU ではなくカーネルから取り、Console の agy のカードにそう出ます。
- FIPS モジュール自身のエントロピー源を必須とするデプロイメントでは、`AF_AGY_RDRAND_MASK=0` を設定します。そのときは、エージェントの選択肢から `agy` が消えます。

## 1. 公開リリースから始める

公開リリースを使う場合、ビルドは不要です。Control Plane とワークスペースのイメージは GHCR から取得し、Compose ファイルはリリースバンドルに含まれます。オプションの Caddy サービスは `caddy:2-alpine` を使います。
[配布リポジトリ](https://github.com/k-k1/agent-fleet-dist) の `install-compose.sh` が、何もない状態から Console が動くところまで進めます。ホストで次を実行します。

```bash
curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-compose.sh | bash
```

| 段階 | することは |
|---|---|
| 取得 | 最新のバンドル（`AF_VERSION` を指定すればその版）をダウンロードし、リリースの `SHA256SUMS` で検証して、`./agent-fleet-<版>/` に展開します。 |
| 質問 | TLS の終端先などをターミナルで尋ねます。 |
| イメージの取得 | `cp` と、選んだ場合は `caddy` のイメージを取得します。ワークスペースイメージはインストーラーが個別に取得します。 |
| 準備 | コメントを残したまま、`.env.example` から権限 600 で `.env` を生成します。 `AF_MASTER_KEY` と `AF_COOKIE_SECRET` を生成し、`DOCKER_GID` をホストから埋め、`DATA_DIR` を UID と GID が 1000 のディレクトリとして作成します。`sudo` はこのディレクトリの作成時のみ使用します |
| 起動 | `docker compose up -d` の実行を確認し、ローカルの Control Plane の `/healthz` が `ok` を返すまで待機します。 |

起動後、ブラウザで `https://<PUBLIC_DOMAIN>` を開いてサインインします。TLS の経路と IdP からのコールバックも確認できます。外部プロキシやトンネルを使う場合は、転送先を `CP_ADDR`（デフォルトは `127.0.0.1:8099`）にし、経路上のプロキシの数を `AF_TRUSTED_PROXY_HOPS` に設定します。

入力項目と、対応する `.env` の変数を示します。

| 質問 | キー |
|---|---|
| Console の DNS 名 | `PUBLIC_DOMAIN`、`PUBLIC_BASE_URL` |
| HTTPS の終端 | 同梱の Caddy（デフォルト）なら `COMPOSE_PROFILES=caddy`、外部プロキシやトンネルなら `COMPOSE_PROFILES=` |
| サインインの提供元: `google`、`oidc`（Entra ID・Okta・Keycloak など）、`none`。続いてクライアント ID とシークレット（シークレットは画面に出さずに読む） | `GOOGLE_OAUTH_*`、または `AF_OIDC_PROVIDERS` と `AF_OIDC_<ID>_*` |
| 最初の管理者 | `SUPER_ADMIN_EMAILS` |
| サインインを許すアドレスかドメイン（デフォルトは管理者のアドレス） | `AF_OAUTH_ALLOWED_EMAILS`、`AF_OAUTH_ALLOWED_DOMAINS` |
| ほかの人を招待で入れるか、自動で入れるか（デフォルトは `invite`） | `AF_PROVISION` |
| データのディレクトリ（デフォルトは `.env.example` の値） | `DATA_DIR` |

- `AF_MASTER_KEY` は、生成したときに **1 度だけ**表示されます。パスワードマネージャーに控えるまでヘルパーは待ちます。`DATA_DIR` にもバックアップにも入りません（[デプロイメントのキーを扱う](../secure/deployment-keys.ja.md)）。
- **すでにある `.env` は上書きしません。** 設定済みのディレクトリで再実行しても、`.env` は何も変わりません。
- GitHub サインインやその他の変数は入力の対象外です。`none` を選ぶか、あとから `.env` を編集します。各変数の意味は `.env.example` に書いてあります。
- IdP に登録するのは `https://<PUBLIC_DOMAIN>/oauth2/callback` です（[手順 3](#3-サインインプロバイダーを設定する)）。インストーラーがプロバイダーの入力時に表示します。
- Mac ではヘルパーは取得だけを行います。Mac の構成には固有の値があるためです（[Apple Silicon の Mac で動かす](macos.ja.md)）。

### 非対話型インストール

EC2 インストーラーなど別のスクリプトから実行する場合は、`AF_INSTALL_*` 環境変数を設定するか、`AF_INSTALL_ANSWERS` に設定ファイルを指定します。ファイルには 1 行につき 1 つの `AF_INSTALL_*=値` を記述します。データとして 1 行ずつ読み込み、`source` では実行しません。CRLF 改行にも対応します。空の値を含め、設定済みの環境変数がファイルより優先されます。

- 回答を 1 つでも設定すると、空の値でも入力を求めずに実行します（`AF_INSTALL_HEALTH_TIMEOUT` だけの場合は除きます）。値がないか不正な場合や、必須の値が空の場合は、ネットワークアクセスやダウンロードの前に終了コード 2 で終了します。
- 空白、引用符、`$`、バックスラッシュを含む値は回答として指定できません。そのような値は `.env` に直接記述します。
- 入力値の検証では、管理者全員がサインイン許可リストに含まれている必要があります。`AF_MASTER_KEY` と `AF_COOKIE_SECRET` を指定する場合は、どちらも 32 バイト以上（Base64 で 43 文字以上、16 進数で 64 桁以上）が必要です。
- 固定した `AF_VERSION` の展開先に `.env` がある場合は、回答を使用しません。macOS または `AF_SKIP_CONFIG=1` の場合は、回答ファイルを読み込みません。

| 変数 | 入るキー | 備考 |
|---|---|---|
| `AF_INSTALL_DOMAIN` | `PUBLIC_DOMAIN`、`PUBLIC_BASE_URL` | 必須 |
| `AF_INSTALL_TLS` | `COMPOSE_PROFILES` | `caddy`（デフォルト）または `external`。後者には Caddy プロファイル付きのリリースバンドルが必要です。 |
| `AF_INSTALL_IDP` | | 必須: `google`、`oidc`、`none` |
| `AF_INSTALL_GOOGLE_CLIENT_ID`、`AF_INSTALL_GOOGLE_CLIENT_SECRET` | `GOOGLE_OAUTH_CLIENT_ID`、`_SECRET` | `google` のとき必須 |
| `AF_INSTALL_OIDC_ID`、`_ISSUER`、`_CLIENT_ID`、`_CLIENT_SECRET`、`_TRUST` | `AF_OIDC_PROVIDERS`、`AF_OIDC_<ID>_ISSUER`、`_CLIENT_ID`、`_CLIENT_SECRET`、`_TRUST` | `oidc` のとき必須。`_ID` は `entra` のような短い小文字の名前、`_TRUST` は `email_verified` か `issuer` |
| `AF_INSTALL_ADMIN` | `SUPER_ADMIN_EMAILS` | 必須。カンマ区切り |
| `AF_INSTALL_ALLOWED` | `AF_OAUTH_ALLOWED_EMAILS`、`_DOMAINS` | アドレス、またはドメイン（`example.com` か `@example.com`）。デフォルトは管理者のアドレス |
| `AF_INSTALL_PROVISION` | `AF_PROVISION` | `invite`（デフォルト）か `auto` |
| `AF_INSTALL_DATA_DIR` | `DATA_DIR` | 正規化された絶対パス（`..`・`:`・空の要素は不可）。`/tmp` の下や、シンボリックリンクで `/tmp` に解決されるパスは不可 |
| `AF_INSTALL_DOCKER_GID` | `DOCKER_GID` | デフォルトはホストの `docker` グループ。なければ `/var/run/docker.sock` のグループ |
| `AF_INSTALL_MASTER_KEY`、`AF_INSTALL_COOKIE_SECRET` | `AF_MASTER_KEY`、`AF_COOKIE_SECRET` | デフォルトではキーを生成します。生成したマスターキーは標準エラーに 1 回だけ表示し、確認を待たずに続行します。指定された値は表示しません。 |
| `AF_INSTALL_UP` | | `1` なら `docker compose up -d` を実行し、`/healthz` を待ちます。待機時間は `AF_INSTALL_HEALTH_TIMEOUT` で 1〜3600 秒、デフォルトは 120 秒です。デフォルトは `0`。`AF_INSTALL_IDP=none`（まだサインインできない）、`DATA_DIR` を作れなかったとき、`.env` がすでにあるときは実行しません。起動や待機に失敗すると終了コード 1 で終了します。 |

`AF_VERSION`・`AF_DEST`・`AF_SKIP_PULL=1`・`AF_SKIP_CONFIG=1`（取得だけ行い、`.env` を書かない）はこれまでどおりです。答えもターミナルもないときは、従来どおり取得だけを行い、手作業の手順を表示します。

```bash
AF_INSTALL_ANSWERS=./answers.env AF_INSTALL_UP=1 \
  bash <(curl -fsSL https://raw.githubusercontent.com/k-k1/agent-fleet-dist/main/install-compose.sh)
```

### 手動インストール

ヘルパーを使わないとき、またはヘルパーが書いた値を変えるときは、展開したディレクトリで次を行います。

`DATA_DIR` は、Control Plane が動くユーザー（uid 1000、`docker-compose.yml` の `user: "1000:1000"`）が書けるようにして作ります。デフォルトの `/srv/agent-fleet/data` はふつうのユーザーには作れないので、下の 4) のとおり `sudo` で作って所有者を 1000:1000 にします。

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
#    外部プロキシやトンネルで TLS を終端する場合は COMPOSE_PROFILES を空にする。
# 4) DATA_DIR を作り、CP を動かすユーザー uid 1000 の持ち物にする（既定の
#    /srv/agent-fleet/data には sudo が要る）:
DATA_DIR="$(grep -E '^DATA_DIR=' .env | cut -d= -f2)"
sudo mkdir -p "$DATA_DIR" && sudo chown 1000:1000 "$DATA_DIR"

# 5) イメージを取る（REGISTRY・VERSION・WS_IMAGE はバンドルに入っている値のままにする）:
docker compose pull                                        # cp、Caddy を有効にした場合は caddy も
docker pull "$(grep -E '^WS_IMAGE=' .env | cut -d= -f2)"   # ワークスペース（下を参照）

docker compose up -d
docker compose logs -f cp
```

- `AF_MASTER_KEY` は、作ったその場でパスワードマネージャーに控えます。`DATA_DIR` にもバックアップにも入りません（[デプロイメントのキーを扱う](../secure/deployment-keys.ja.md)）。
- `DOCKER_GID` を間違えると、docker のソケットで permission denied になります。
- 各変数の意味は `.env.example` 自体に書いてあります。何を選ぶかは [インストールする](../install.ja.md) の手順 1〜4 です。

ワークスペースのイメージは **compose のサービスではありません**。Control Plane がメンバーごとに `docker run` で起動するので、`docker compose pull` では取れません。

- 先に取っておかなくても、最初のワークスペースの起動で取得されます。
- 先に取っておくと、最初に「起動」を押した人が数分待たずに済みます。

## 2. ソースからビルドする（開発者向け）

リポジトリのチェックアウトから、イメージを取らずにビルドします。`deploy/compose/` で作業し、[手作業の手順](#手動インストール)の 1) から 4)（`cp .env.example .env`、シークレット、`DOCKER_GID`、各値、`DATA_DIR`）を行います。テンプレートの `VERSION=dev` と `WS_IMAGE=agent-fleet/workspace:dev` はそのままにします。そのうえで次を実行します。

```bash
# compose がビルドするのは CP だけ。CP は WS_IMAGE からワークスペースを起動する。
docker build -t agent-fleet/workspace:dev ../../workspace

docker compose up -d --build
docker compose logs -f cp
```

## 3. サインインプロバイダーを設定する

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

- `SUPER_ADMIN_EMAILS` は起動のときに 1 回だけ読まれ、デプロイメント管理者を決めるのはこの値だけです。リストから外して再起動すると、その人のデプロイメント管理者のロールも外れます。
- テナント・メンバー・テナント専用のサインインページ（`<PUBLIC_BASE_URL>/login/<slug>`）の決め方は [テナントとプロビジョニングの方式を決める](../install-decisions.ja.md) にあります。
- 人を外す方法は [アクセスを取り消す・super_admin を引き継ぐ](../secure/offboarding.ja.md) にあります。

## 5. 最初のメンバーを追加する

新規インストールのデフォルトは招待制（`AF_PROVISION=invite`）です。起動時に作られる `default` テナントを使います。

1. Console のアカウントメニューから **テナント設定**を開きます。テナントの選択欄がある場合は **Default**（slug は `default`）を選びます。
2. **運用**の **メンバー**を開き、名簿の下にある **メンバー追加**までスクロールします。
3. **email** 欄に本人がサインインに使うメールアドレスを入力し、ロールが `member` であることを確認して **追加**を押します。

追加したメンバーに Console の URL を伝えます。デプロイメント共通のサインイン方法では、デプロイメントやプロバイダーのメールアドレス・ドメインの許可リストに載っていなくても、そのアドレスでサインインできます。GitHub の組織への所属や Entra のテナント制限などは引き続き適用されます。

招待のルールやトラブルシューティングは [メンバーを追加する](../../admin/members/add.ja.md) を参照してください。

## トラブルシューティング

| 症状 | 確認項目 |
|---|---|
| Control Plane が起動しない | `docker compose logs cp`。`curl -s http://127.0.0.1:8099/healthz` が `ok` を返すか |
| docker のソケットで permission denied | `DOCKER_GID` が `getent group docker` と同じか |
| サインインがいつも拒否される | 許可リストがすべて空で、まだ誰も招待していない（[サインインの問題を診断する](../diagnose/cannot-login.ja.md)） |
| ワークスペースから公開 URL に届かない | [ワークスペースから Control Plane への接続を復旧する](workspace-listener.ja.md) |

ほかの症状は [デプロイメントの問題を診断する](../diagnose/checklist.ja.md) にあります。

## 関連

- [Docker Compose のデプロイを準備する](prepare.ja.md)
- [インストールする](../install.ja.md)
- [Apple Silicon Mac で実行する](macos.ja.md)
- [ワークスペースから Control Plane への接続を復旧する](workspace-listener.ja.md)
- [バックアップして復元する](../run/backup-restore.ja.md)・[アップグレードする](../run/upgrade.ja.md)
- [EC2 1 台に構築する](../aws-ec2-single.ja.md)
