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
| Personal mode で Google OAuth クライアントを作ります | Google は、クライアントを作ったアカウントだけをサインインで通します |
| その名前とクライアントを `.env` に書きます | Control Plane が Google でサインインさせ、アドレスを許可リストと照らし合わせます |

同梱の Caddy は使いません。TLS は Tailscale が終端します。Control Plane は今までどおりループバックだけで待ち受けます。

## Serve と Funnel の選び方

| | Serve | Funnel |
|---|---|---|
| Console に届く相手 | tailnet の端末（とマシンを共有したユーザー） | インターネットの誰でも |
| 守っているもの | tailnet、その次に Google のサインイン | Google のサインインだけ |
| 使う場面 | 自分の端末から Console を開くとき。**まずはこちら** | tailnet の外から届く必要があるとき。例：ホスト型のアシスタントからリモート MCP クライアントが `/mcp` を呼ぶ |
| ポート | どれでも | 443、8443、10000 のどれか |

どちらも同じ名前を使うので、`.env` も OAuth クライアントも変えずに、あとから切り替えられます。

## 始める前に

- Docker Compose のデプロイメントを動かす Linux ホストを用意します（[Docker Compose で構築する](install.ja.md)）。その手順 3 まで進めたら、ここに戻ります。
- ホストと、Console を開く各端末に Tailscale を入れ、自分の tailnet にログインします。
- Tailscale の管理画面で **MagicDNS**と **HTTPS certificates**を有効にします。Funnel を使うなら、tailnet のポリシーでホストに Funnel を許可します。許可されていなければ `tailscale funnel` が知らせます。
- `sudo` なしで `tailscale serve` を実行するには、一度だけ `sudo tailscale set --operator=$USER` を実行します。

## 1. Google OAuth クライアントを作る

1. Google Auth Platform の Personal mode のオンボーディング `https://console.cloud.google.com/auth/overview/personal` を開きます。
2. **Agent Fleet にサインインするときの Google アカウント**でサインインします。プロジェクトを選ぶか作ります（デフォルトでは `personal-mode-app` という名前で作られます）。
3. **Web application**を選び、**Authorized redirect URIs**に `https://<machine>.<tailnet>.ts.net/oauth2/callback` を追加します。
4. 作成し、その場で **client ID**と **client secret**をコピーします。シークレットは二度と表示されません。

Personal mode の意味は次のとおりです。

- 同意画面の設定、アプリの審査、テストユーザーの 7 日での失効がありません。
- **サインインできるのは、クライアントを作ったアカウントだけです。** ほかのアカウントは、プロジェクトのオーナーであっても、Google が `client_user_mismatch` で拒否します。
- **この選択は変えられません。** Personal mode のプロジェクトは Internal や External のアプリにできません。あとでほかの人にもサインインさせたくなったら、別のプロジェクトで通常のクライアントを作ります（[Google でサインインする](../signin/google.ja.md)）。
- Google Workspace のアカウントは、組織のポリシーで止められることがあります。個人の Google アカウントがいちばん簡単です。

最初からほかの人も使うデプロイメントなら、Personal mode は使わず、同じリダイレクト URI で [Google でサインインする](../signin/google.ja.md) の手順に従います。

## 2. `.env` を書く

```sh
PUBLIC_DOMAIN=<machine>.<tailnet>.ts.net
PUBLIC_BASE_URL=https://<machine>.<tailnet>.ts.net
AUTH=oauth
GOOGLE_OAUTH_CLIENT_ID=<client-id>.apps.googleusercontent.com
GOOGLE_OAUTH_CLIENT_SECRET=<client-secret>
AF_OAUTH_ALLOWED_EMAILS=<you>@gmail.com
SUPER_ADMIN_EMAILS=<you>@gmail.com
AF_TRUSTED_PROXY_HOPS=1
```

- 2 つのメールアドレスのキーには同じアドレスを書き、クライアントを作ったアカウントにします。
- `.env.example` に入っている `AF_OAUTH_ALLOWED_DOMAINS` は空にします。ここにドメインがあると、そのドメインのアドレスがすべて許可リストを通ります。
- `AF_TRUSTED_PROXY_HOPS=1` で合っています。Control Plane の前にあるプロキシは Tailscale 1 つで、クライアントが送った `X-Forwarded-For` を置き換えます。
- `AF_PREVIEW_DOMAIN` は設定しません。Tailscale がホストに付ける名前は 1 つで、プレビューのサブドメインにはワイルドカードの名前と証明書が必要です。Console 自身のプレビューのパスは使えます。

## 3. Control Plane と Tailscale を起動する

同梱の Caddy は起動せず、Control Plane だけを起動します。

```sh
docker compose up -d cp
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
3. ワークスペースとセッションを起動し、ワークスペースが同じ名前で Control Plane に届くことを確かめます。

続きは、[Docker Compose で構築する](install.ja.md#4-最初の管理者としてサインインする) の手順 4 から進めます。

## うまくいかないとき

### Google が `client_user_mismatch` を表示する

Personal mode のクライアントを作ったのとは別の Google アカウントでサインインしています。作ったアカウントを使うか、使いたいアカウントでサインインし直してクライアントを作り直します。

### Google が `redirect_uri_mismatch` を表示する

クライアントに登録した URI が `<PUBLIC_BASE_URL>/oauth2/callback` と違います。Google は tailnet の名前まで含めて、文字列全体を比べます。

### ある端末だけ名前が開けない

Serve では、端末は tailnet を通してしか Console に届きません。その端末で Tailscale が動いてログインしているか、MagicDNS が使われているか（名前が `100.x.y.z` のアドレスになるか）を確かめます。
Funnel では、同じ端末でも Console は開けますが、インターネット経由になります。MagicDNS が使われていないと、Funnel の公開アドレスが名前に答えるためです。

### ワークスペースが Control Plane に届かない

ワークスペースは、ホストの Tailscale を通して `PUBLIC_BASE_URL` の Control Plane を呼びます。ブラウザーからは Console が使えるのにワークスペースが失敗するときは、[ワークスペースから Control Plane への接続を復旧する](workspace-listener.ja.md) を使います。

## 公開をやめる

```sh
tailscale serve reset     # clears Funnel too
```

デプロイメント自体をやめるときは、Google Auth Platform → **Clients**で OAuth クライアントも削除します。

## 関連ページ

- [Docker Compose で構築する](install.ja.md)
- [Google でサインインする](../signin/google.ja.md)
- [サインインの方法を設定する](../signin/overview.ja.md)
- [ワークスペースから Control Plane への接続を復旧する](workspace-listener.ja.md)
