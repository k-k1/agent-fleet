---
audience: "デプロイメントをはじめて構築する人"
source_of_truth: "各変数の意味は deploy/compose/.env.example（記述と実装が異なる場合は実装が正）"
---

# インストールする

[English](install.md) | 日本語

Docker Compose のデプロイメントを設定して起動し、最初の管理者としてサインインしてメンバーを追加します。事前準備は[Docker Compose のデプロイを準備する](compose/prepare.ja.md)、コマンドは[Docker Compose で構築する](compose/install.ja.md)を参照してください。

作業ディレクトリは `deploy/compose/` です。以下の変数は Compose の `.env` で設定します。他の形態については、[デプロイ先を選ぶ](choose.ja.md)、[ECS デプロイの準備手順](aws-ecs/prepare.ja.md)、[Kubernetes デプロイの準備手順](kubernetes/prepare.ja.md)、[デプロイメントの決定事項](../ref/deploy-decisions.ja.md)を参照してください。

Control Plane は `AF_MASTER_KEY` で保存する認証情報を暗号化します。サインインページには有効な方法が表示され、メンバーがサインインすると Control Plane がワークスペースを準備します。TLS には、同梱の Caddy を有効にするか、自前のプロキシやトンネルを使います。[TLS 証明書の選択肢](install-decisions.ja.md#tls-証明書の選択肢)を参照してください。

## 前提条件

| 用意するもの | 補足 |
|---|---|
| Docker Engine と `docker compose` が動く Linux ホスト | 1 台で足ります |
| Console の DNS 名と TLS の終端先 | 同梱の Caddy と Let's Encrypt を使う場合は、DNS の A または AAAA レコードをこのホストに向けます。公開 DNS がない自分用の構成は [Tailscale 経由のアクセス](compose/remote-access.ja.md)を参照してください。 |
| サインイン用の IdP のクライアント | 手順 3 で作ります。Google の OAuth 2.0 ウェブクライアント、または Entra ID・Okta・Keycloak・Auth0・Cognito・GitLab の OIDC アプリ |
| シート | 各メンバーがあとから持ち込むので、いまは不要です |

## 1. 設定ファイルを用意する

`deploy/compose/.env.example` を `.env` にコピーして編集します。

- `.env` は git の管理外で、設定はすべてここに書きます。
- 各変数の意味と作り方は、`.env.example` 自体に書いてあります。

最初に必ず埋めるのは次のものです。

| 変数 | 設定値 |
|---|---|
| `PUBLIC_DOMAIN`・`PUBLIC_BASE_URL` | 公開する URL |
| IdP のクライアント ID とシークレット | 手順 3 |
| `AF_OAUTH_ALLOWED_DOMAINS` など | サインインの許可リスト |
| `SUPER_ADMIN_EMAILS` | 最初のデプロイメント管理者のアドレス |
| `DATA_DIR` | データを置くディレクトリ。絶対パスはあとから変えにくいので、ここで決めます |
| `AF_MASTER_KEY`・`AF_COOKIE_SECRET` | 手順 2 |
| `DOCKER_GID` | ホストの docker グループの GID。求め方は [Docker Compose で構築する](compose/install.ja.md#手動インストール) にあります |

`DOCKER_GID` を間違えると、起動したあとに docker のソケットで permission denied になります（[デプロイメントの問題を診断する](diagnose/checklist.ja.md#docker-ホストの要件)）。

## 2. シークレットを作る

`.env` には、自分で作るシークレットが 2 つあります。

| シークレット | 役割 |
|---|---|
| `AF_MASTER_KEY` | 認証情報の暗号化に使う、すべてのキーのルートキー |
| `AF_COOKIE_SECRET` | サインインのセッションの cookie に署名するキー |

どちらも **ランダムな 32 バイト以上**にします。パスフレーズは使わないでください。

```
head -c 32 /dev/urandom | base64
```

- これより短い値や、同じパターンを繰り返しただけの値でも起動はしますが、ログに `WARNING` が出て、管理画面に警告のバナーが出ます。今後のリリースでは、その値での起動を拒否します。
- 要件と、キー変更時の影響は [デプロイメントのキーを扱う](secure/deployment-keys.ja.md) にあります。

> [!IMPORTANT]
> **`AF_MASTER_KEY` は、作ったその場でパスワードマネージャかシークレットマネージャに控え、データとは別に保管してください。**
> このキーは `DATA_DIR` にもバックアップにも入りません。なくすと、保存した認証情報とすべてのバックアップが二度と復号できなくなります。
> 復元には同じキーが必要です。

## 3. サインインの IdP を設定する

IdP ごとの作り方・入れる値・確かめ方は [サインインの方法を設定する](signin/overview.ja.md) にあります。そちらを終えてから、手順 4 に進んでください。

IdP の **承認済みのリダイレクト URI**には、次の 1 つだけを登録します。有効にする IdP がいくつあっても同じです。

```
https://<PUBLIC_DOMAIN>/oauth2/callback
```

`<PUBLIC_BASE_URL>/oauth2/callback` と完全に一致しないと、サインインのときに「redirect URI mismatch」になります。

IdP ごとに、`.env` で埋めるキーが違います。

| IdP | `.env` のキー |
|---|---|
| Google | `GOOGLE_OAUTH_CLIENT_ID`・`GOOGLE_OAUTH_CLIENT_SECRET`。`AF_OIDC_PROVIDERS` には書きません |
| Entra ID・Okta・Keycloak・Auth0・Cognito・GitLab | `AF_OIDC_PROVIDERS=<id>` と、`AF_OIDC_<ID>_ISSUER`・`_CLIENT_ID`・`_CLIENT_SECRET`・`_TRUST` |
| GitHub | `AF_GITHUB_ALLOWED_ORGS`（必須で、ボタンを出す合図にもなります）、`GITHUB_OAUTH_CLIENT_ID`・`_SECRET`、`AF_GITHUB_ALLOWED_DOMAINS` |

うまくいくかどうかは、次の 3 点で決まります。

- **`AF_OIDC_<ID>_TRUST` にはデフォルト値がありません。** その IdP のメールアドレスを信頼してよい理由を書く設定で、書いていない IdP は起動のときに無効になります。Entra ID は `email_verified` を返さないので、`issuer` を指定します。
- **Entra ID の issuer は、自社テナントの GUID に固定します。** `/common/` や `/organizations/` のエンドポイントでは、受け入れるテナントを `AF_OIDC_<ID>_ALLOWED_TIDS` に挙げない限り、Control Plane は起動を拒否します。
- **GitHub の組織がサードパーティのアプリを制限していると、その組織による OAuth App の承認も必要です。** 承認されるまでは、設定が正しく見えても全員が拒否されます。

複数の IdP を有効にしたとき:

- `AF_OIDC_PROVIDERS=entra,okta` のように並べると、サインイン画面にボタンが並びます。
- 設定が足りない IdP は、ログに警告を出して無効になるだけです。1 つの設定ミスで全員が締め出されないためです。
- Control Plane が起動を止めるのは、有効な IdP が 1 つもないときだけです。

### 前段の認証ゲートウェイを使うとき

- サインインは、Control Plane 自身が OAuth / OIDC で行うのがおすすめです（`AUTH=oauth`）。`AUTH` にはデフォルト値がないので、必ず書きます。
- oauth2-proxy や ALB の OIDC など、すでに認証ゲートウェイがあるなら `AUTH=proxy` を選べます。ゲートウェイが付けるヘッダーのメールアドレスで、人を見分けます。
- SAML しかない IdP（HENNGE One・TrustLogin・CloudGate など）も、oauth2-proxy や Keycloak でつないで `AUTH=proxy` で使います。

### 連携用 OAuth アプリ

リポジトリをクローンするための、GitHub・Bitbucket の「OAuth で接続」のアプリは、デプロイメントではなくテナントごとに、テナント管理者が Console で登録します。

- `.env` の `GITHUB_OAUTH_CLIENT_ID` は、サインイン用のアプリのことです。
- `BITBUCKET_OAUTH_KEY`・`_SECRET` は読まれません。
- なくてもトークンを貼り付ければ動くので、インストールのときは省けます。手順は [連携に使う OAuth アプリを選ぶ](../admin/access/oauth-apps.ja.md) にあります。

## 4. テナントとプロビジョニングの方式を決める

起動する前に、次の 3 つを決めます。選び方は [テナントとプロビジョニングの方式を決める](install-decisions.ja.md) にあります。

- `tls internal` を使うか
- `AF_PROVISION` を `invite` にするか `auto` にするか
- テナントを 1 つにするか、分けるか

## 5. Agent Fleet を起動する

1. `DATA_DIR` を作ります。
2. `docker compose up -d` で起動します。ビルド済みのイメージを使わずにローカルでビルドするなら `--build` を付けます。
3. Control Plane のログを追い、ループバックのポートの `/healthz` が `ok` を返すことを確かめます。

コマンドは [Docker Compose で構築する](compose/install.ja.md) にあります。

## 6. 最初の管理者としてサインインする

ブラウザで `https://<PUBLIC_DOMAIN>` を開き、`SUPER_ADMIN_EMAILS` に書いたアカウントでサインインします。

- このアドレスは、初回のサインインでデプロイメント管理者（`super_admin`）になります。
- デプロイメント管理者には、Console に盾のアイコンの **管理**が出ます。デプロイメント全体はここから管理します。
- `SUPER_ADMIN_EMAILS` のアカウントは、どのテナントのメンバーでなくても **管理**に入れます。`AF_PROVISION=invite` で始めても困りません。

> [!WARNING]
> **許可リストを少なくとも 1 つは埋めてください。**
> `AF_OAUTH_ALLOWED_EMAILS`・`_DOMAINS`・`_EMAILS_FILE` がすべて空で、まだ誰もテナントに招待されていないと、すべてのサインインを拒否します。
> インストールした直後は誰も招待されていないので、最初の管理者も入れません。

## 7. メンバーを追加する

起動時に `default` テナントが作られます。新規インストールのデフォルトは招待制（`AF_PROVISION=invite`）です。

1. Console のアカウントメニューから **テナント設定**を開きます。テナントの選択欄がある場合は **Default**（slug は `default`）を選びます。
2. **運用**の **メンバー**を開き、名簿の下にある **メンバー追加**までスクロールします。
3. **email** 欄に本人がサインインに使うメールアドレスを入力し、ロールが `member` であることを確認して **追加**を押します。

追加したメンバーに Console の URL を伝えます。デプロイメント共通のサインイン方法では、デプロイメントやプロバイダーのメールアドレス・ドメインの許可リストに載っていなくても、そのアドレスでサインインできます。GitHub の組織への所属や Entra のテナント制限などは引き続き適用されます。

- `AF_PROVISION=auto` なら、許可リストに入っている人はサインインするだけで `default` テナントに参加できます。
- 各メンバーは、自分のワークスペースを起動したあと、Console で **自分のシートでログイン**します。運用担当者がメンバーの認証情報を代わりに設定することはありません。
- 招待のルールやトラブルシューティングは [メンバーを追加する](../admin/members/add.ja.md) を参照してください。

### テナントの slug に使えない名前

テナントのディレクトリと、デフォルトテナントのメンバーのホームディレクトリは、データのディレクトリ（`WS_DATA`）の直下に、Control Plane 自身のファイルと並んで置かれます。そのため、名前がぶつかるテナントやメンバーは作れません。

| 作ろうとしたもの | ぶつかる名前 | エラー |
|---|---|---|
| テナント | デプロイメントが使う名前（`git`・`shared`・`caddy`・`drawio-stencils`・`guide-staged`、データベースとキーのファイル） | `tenant_slug_reserved` |
| テナント | デフォルトテナントのメンバーのユーザーキー（メールアドレスを整えたもの。例: `alice-example-com`） | `tenant_slug_conflict` |
| デフォルトテナントのメンバー | デプロイメントが使う名前 | `user_key_reserved` |
| デフォルトテナントのメンバー | テナントの slug | `user_key_conflict` |

- デフォルトテナントに追加できない人は、別のテナントに招待してください。
- この確認より前に保存された名前はそのまま残り、Control Plane の起動のときにログに `data root name collision` と出ます。

## テナントを削除する

**管理** → テナントを開く →「上限・自動停止」の下の **テナントを削除**を押します。デプロイメント管理者だけが削除できます。

削除できるのは、**すでに空になったテナントだけ**です。次の順に片付けてください。

1. 内部 git リポジトリを削除する
2. メンバーを外す
3. そのワークスペースを破棄する
4. テナントを削除する

- メンバー・ワークスペース・内部 git リポジトリが 1 つでも残っていると、削除を拒否します。データベースの行が、ホームディレクトリや EBS ボリューム、リポジトリへの唯一の手がかりのことがあるからです。先に消すと、実体だけが課金され続け、誰もたどれなくなります。
- 内部 git リポジトリは、メンバーが名簿に残っているうちに削除してください。削除する画面にはメンバーとしてしか入れないので、最後の 1 人を外すと誰もたどり着けなくなります。
- 監査ログ・クラウドの費用・稼働時間は残ります。テナントの欄が空になるだけです。
- `golden snapshot (system)` というテナントは一覧に出ず、削除もできません。デプロイメント自身のもので、自動で作り直されます。

## トラブルシューティング

| 症状 | 確認項目 |
|---|---|
| サインインで「redirect URI mismatch」 | IdP に登録した URI が `<PUBLIC_BASE_URL>/oauth2/callback` と完全に一致しているか（手順 3） |
| サインインがいつも拒否される | 許可リストがすべて空ではないか（設定は手順 1、理由は手順 6 の警告） |
| 起動後、docker のソケットで permission denied | `DOCKER_GID`（手順 1） |
| `/healthz` が `ok` を返さない、Control Plane が上がらない | [デプロイメントの問題を診断する](diagnose/checklist.ja.md#症状) の「CP が起動しない」 |

## 関連

- [テナントとプロビジョニングの方式を決める](install-decisions.ja.md)
- [サインインの方法を設定する](signin/overview.ja.md)
- [バックアップして復元する](run/backup-restore.ja.md)・[アップグレードする](run/upgrade.ja.md)・[アイドル停止と強制停止を使う](run/idle-stop.ja.md)
- [脅威モデルと残るリスクを知る](secure/threat-model.ja.md)
