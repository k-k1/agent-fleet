---
audience: "公開の DNS 名を持たないマシンで、自分用の Docker Compose デプロイメントを動かし、ほかの端末から開きたい人"
source_of_truth: "Control Plane 側は `deploy/compose/docker-compose.yml` と `.env.example`。Tailscale 側は Serve と Funnel のドキュメント、Google 側は Google Auth Platform の Personal mode のページ"
---

# 自分用のデプロイメントに Tailscale 経由でアクセスする

[English](remote-access.md) | 日本語

自宅のサーバーや余っている PC で Docker Compose のデプロイメントを動かし、外出先のスマートフォンやノート PC から Console を開きます。
公開の DNS レコード、開放するポート、自前の証明書は不要です。
Tailscale がホストに HTTPS の名前を付け、Personal mode の Google OAuth クライアントが、自分の Google アカウントだけをサインインさせます。

> [!WARNING]
> **[ネイティブパッケージ](../native/install.ja.md)、[WSL](../wsl.ja.md)、`AUTH=dev` で動いているものには、Serve も Funnel も絶対に使わないでください。** このモードにはサインインがなく、
> どのリクエストもデプロイメント管理者として扱われます。ネイティブと WSL では、ワークスペースがコンテナで隔離されず、自分の OS ユーザーのまま動きます。
> Funnel を通すと、インターネットの誰でもマシンのシェルを取れてしまいます。このページは、Docker Compose で `AUTH=oauth` を使う場合だけが対象です。

## 全体の流れ

| すること | 起きること |
|---|---|
| ホストを tailnet に入れ、Serve（または Funnel）を有効にします | Tailscale が自分の証明書で `https://<machine>.<tailnet>.ts.net` を提供し、リクエストを `127.0.0.1:8099` の Control Plane に渡します |
| Personal mode で Google OAuth クライアントを作ります | Google は、プロジェクトを Personal mode に設定したアカウントだけをサインインで通します |
| その名前とクライアントを `.env` に書きます | Control Plane が Google でサインインさせ、アドレスを許可リストと照らし合わせます |

同梱の Caddy は止めておきます。Caddy の仕事は公開の名前の TLS だけで、ここでは Tailscale が TLS を終端するためです。Console の待ち受けは今までどおりループバックだけです。ワークスペース用には、docker0 のアドレスに 2 つ目の待ち受けを作ります（手順 2）。

## Serve と Funnel の選び方

| | Serve | Funnel |
|---|---|---|
| Console に届く相手 | tailnet の端末（とマシンを共有したユーザー） | インターネットの誰でも |
| 守っているもの | tailnet、その次に Google のサインイン | Google のサインインだけ |
| 使う場面 | 自分の端末から Console を開くとき。**まずはこちら** | tailnet の外から届く必要があるとき。例：ホスト型のアシスタントからリモート MCP クライアントが `/mcp` を呼ぶ |
| ポート | どれでも | 443、8443、10000 のどれか |

どちらも同じ名前を使うので、`.env` も OAuth クライアントも変えずに、あとから切り替えられます。

## 始める前に

- rootful の Docker Engine 20.10 以降と `docker compose` が入った Linux ホストを用意します。条件は [Docker Compose で構築する](install.ja.md#前提条件) の前提条件と同じですが、公開の DNS レコードは不要です。
- **このマシンの Tailscale の名前のポート 443 を空けておきます。** `tailscale serve status` で、そこに何もないことを確かめます。Funnel はポート全体を公開するので、そこで非公開に提供していたものも公開されます。あとで Console の公開をやめるときも、ポート上のすべてが外れます。
- ホストと、Console を開く各端末に Tailscale を入れ、自分の tailnet にログインします。
- Tailscale の管理画面で **MagicDNS**と **HTTPS certificates**を有効にします。Funnel を使うなら、tailnet のポリシーでホストに Funnel を許可します。許可されていなければ `tailscale funnel` が知らせます。
- `sudo` なしで `tailscale serve` を実行するには、一度だけ `sudo tailscale set --operator=$USER` を実行します。

## 1. Google OAuth クライアントを作る

1. Google Auth Platform の Personal mode のオンボーディング `https://console.cloud.google.com/auth/overview/personal` を開きます。
2. **Agent Fleet にサインインするときの Google アカウント**でサインインします。プロジェクトを選ぶか作ります（デフォルトでは `personal-mode-app` という名前で作られます）。
3. **Web application**を選び、**Authorized redirect URIs**に `https://<machine>.<tailnet>.ts.net/oauth2/callback` を追加します。
4. 利用規約に同意して **Continue**を押します。その場で **client ID**と **client secret**をコピーします。シークレットは二度と表示されません。

Personal mode の意味は次のとおりです。

- 同意画面の設定、アプリの審査、テストユーザーの 7 日での失効がありません。
- **サインインできるのは、プロジェクトを Personal mode に設定したアカウントだけです。** ほかのアカウントは、プロジェクトのオーナーであっても、Google が `client_user_mismatch` で拒否します。あとで同じプロジェクトにクライアントを追加しても、通れるのはそのアカウントだけです。
- **この選択は変えられません。** Personal mode のプロジェクトは Internal や External のアプリにできません。あとでほかの人にもサインインさせたくなったら、別のプロジェクトで通常のクライアントを作ります（[Google でサインインする](../signin/google.ja.md)）。
- Google Workspace のアカウントは、組織のポリシーで止められることがあります。個人の Google アカウントがいちばん簡単です。

最初からほかの人も使うデプロイメントなら、Personal mode は使わず、同じリダイレクト URI で [Google でサインインする](../signin/google.ja.md) の手順に従います。

## 2. デプロイメントを準備する

[公開リリースから始める](install.ja.md#1-公開リリースから始める) の手順に、次のように答えます。**最後の起動の提案には「いいえ」と答えます。** 下の override を置く前に起動すると、Caddy も一緒に起動するためです。

| 質問 | 答え |
|---|---|
| Console の DNS 名 | `<machine>.<tailnet>.ts.net` |
| サインインプロバイダー | `google`。クライアント ID とシークレットは手順 1 のもの |
| 最初の管理者と、サインインできる人 | 自分のアドレス（手順 1 のアカウント） |

[手動インストール](install.ja.md#手動インストール) なら、その 1〜5 を行い、`docker compose up -d` の前で止めます。どちらの場合も、インストーラーが作るキー（`AF_MASTER_KEY`、`AF_COOKIE_SECRET`、`DOCKER_GID`、`DATA_DIR`）は生成されたまま使います。

デプロイ用のディレクトリ（`docker-compose.yml` と同じ場所）に `docker-compose.override.yml` を作り、Caddy が名前を指定したときだけ起動するようにします。

```yaml
services:
  caddy:
    profiles: ["caddy"]
```

Compose はこのファイルを自動で読むので、ふつうの `docker compose up -d` でも、リリース後の `update.sh` でも Caddy は起動しません。`COMPOSE_FILE` を設定しているなら、そこにも override を加えます。

- override はバックアップに含まれません。別のホストに復元するときは、最初に起動する前に、そこへコピーするか作り直します。
- Caddy を動かしていた既存のデプロイメントを移すときは、`docker compose rm -sf caddy` で Caddy のコンテナを削除します。`backup.sh` は、残っている Caddy のコンテナを profile に関係なく再起動するためです。

続けて、`.env` の次のキーを確かめます。

```sh
PUBLIC_DOMAIN=<machine>.<tailnet>.ts.net
PUBLIC_BASE_URL=https://<machine>.<tailnet>.ts.net
AUTH=oauth
GOOGLE_OAUTH_CLIENT_ID=<client-id>.apps.googleusercontent.com
GOOGLE_OAUTH_CLIENT_SECRET=<client-secret>
AF_OAUTH_ALLOWED_EMAILS=<you>@gmail.com
AF_OAUTH_ALLOWED_DOMAINS=
SUPER_ADMIN_EMAILS=<you>@gmail.com
AF_TRUSTED_PROXY_HOPS=1
AF_CP_INTERNAL_LISTEN=172.17.0.1:8098
AF_CP_INTERNAL_URL=http://host.docker.internal:8098
```

- 2 つのメールアドレスのキーには同じアドレスを書きます。
- `AF_OAUTH_ALLOWED_DOMAINS` は空にします。ここにドメインがあると、そのドメインのアドレスがすべて許可リストを通ります。
- `AF_TRUSTED_PROXY_HOPS=1` で合っています。Control Plane の前にあるプロキシは Tailscale 1 つで、クライアントが送った `X-Forwarded-For` を置き換えます。
- 2 つの `AF_CP_INTERNAL_*` キーで、ワークスペースは Tailscale を通らず、ホスト上で Control Plane を呼びます。Tailscale は Docker のブリッジからの通信を受け付けないことがあるためです。アドレスは `host-gateway` が指すもの、つまり docker0 のゲートウェイ（`docker network inspect bridge -f '{{(index .IPAM.Config 0).Gateway}}'`）か、デーモンに `host-gateway-ip` があればそのアドレスにします。`0.0.0.0` にはしません（[ワークスペースから Control Plane への接続を復旧する](workspace-listener.ja.md)）。
- `AF_PREVIEW_DOMAIN` は設定しません。Tailscale がホストに付ける名前は 1 つで、プレビューのサブドメインにはワイルドカードの名前と証明書が必要です。Console 自身のプレビューのパスは使えます。

## 3. Control Plane と Tailscale を起動する

override が読まれていることを確かめます。表示されるのが `cp` だけで、`caddy` がないことを確認します。`caddy` が出たら、先に進む前に override（または `COMPOSE_PROFILES`）を直します。

```sh
docker compose config --services
```

続けて、デプロイメントを起動します。起動するのは Control Plane だけです。

```sh
docker compose up -d
```

続けて、tailnet に公開します。

```sh
tailscale serve --bg http://127.0.0.1:8099
tailscale serve status
```

Funnel を使う場合は、代わりに `tailscale funnel --bg http://127.0.0.1:8099` を実行します。

## 4. 動作を確認する

1. tailnet の端末で `https://<machine>.<tailnet>.ts.net` を開きます。
2. 手順 1 のアカウントで Google にサインインします。デプロイメント管理者として Console が開きます。
3. [最初のメンバーを追加する](install.ja.md#5-最初のメンバーを追加する) のとおり、自分のアドレスを `default` テナントのメンバーに追加します。招待制では、追加するまで自分でもワークスペースを起動できません。
4. ワークスペースとセッションを起動します。セッションのターミナルで `curl -s -o /dev/null -w '%{http_code}\n' http://host.docker.internal:8098/internal/docs` が `401` を表示すれば、ワークスペースは内部リスナーに届いています。トークンがないので拒否されるだけです。
5. Funnel なら、tailnet の外の端末（Tailscale を切ってモバイル回線にしたスマートフォンなど）でも名前を開き、Google のサインインまで届くことを確かめます。

Funnel 経由でリモートの MCP クライアントに `/mcp` を呼ばせるには、[リモートの MCP クライアントを OAuth でサインインさせる](../secure/mcp.ja.md#リモートの-mcp-クライアントを-oauth-でサインインさせる) の設定も必要です。

## うまくいかないとき

### Google が `client_user_mismatch` を表示する

Personal mode のプロジェクトを設定したのとは別の Google アカウントでサインインしています。そのアカウントを使うか、使いたいアカウントでサインインして新しいプロジェクトを Personal mode に設定します。

### Google が `redirect_uri_mismatch` を表示する

クライアントに登録した URI が `<PUBLIC_BASE_URL>/oauth2/callback` と違います。Google は tailnet の名前まで含めて、文字列全体を比べます。

### ある端末だけ名前が開けない

Serve では、端末は tailnet を通してしか Console に届きません。その端末で Tailscale が動いてログインしているか、MagicDNS が使われているか（名前が `100.x.y.z` のアドレスになるか）を確かめます。
Funnel では、同じ端末でも Console は開けますが、インターネット経由になります。MagicDNS が使われていないと、Funnel の公開アドレスが名前に答えるためです。

### ワークスペースが Control Plane に届かない

手順 2 の 2 つの `AF_CP_INTERNAL_*` キーが設定されているか、設定したあとでワークスペースを停止・起動したかを確かめます（[ワークスペースから Control Plane への接続を復旧する](workspace-listener.ja.md)）。

## 公開をやめる

```sh
tailscale serve --https=443 off     # with Funnel: tailscale funnel --https=443 off
```

これで、このマシンの Tailscale の名前のポート 443 で提供しているものがすべて外れます。始める前にポートを空けておいたのはこのためです。デプロイメント自体をやめるときは、Google Auth Platform → **Clients**で OAuth クライアントも削除します。

## 関連ページ

- [Docker Compose で構築する](install.ja.md)
- [Google でサインインする](../signin/google.ja.md)
- [サインインの方法を設定する](../signin/overview.ja.md)
- [ワークスペースから Control Plane への接続を復旧する](workspace-listener.ja.md)
