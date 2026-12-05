---
audience: "デプロイメントに IdP をつなぐデプロイメント管理者（ホストのターミナルと `.env` を扱う人）"
source_of_truth: "`.env` の読み込みは Control Plane のサインイン設定（記述がコードと食い違ったら、このページのバグ）"
---

# GitHub でサインインする

[English](github.md) | 日本語

指定した GitHub の組織のメンバーが、GitHub アカウントでこのデプロイメントにサインインできるようにします。
サインインの条件は、その組織のアクティブなメンバーであることです。GitHub アカウントを持っているだけではサインインできません。

## 全体像

| デプロイメント管理者の操作 | Control Plane の動作 |
|---|---|
| GitHub で OAuth App を作成する。 | |
| 組織のオーナーに、その OAuth App を承認してもらう。 | |
| 許可する組織と OAuth App の値を `.env` に書き、再起動する。 | `AF_GITHUB_ALLOWED_ORGS` が設定されていれば、GitHub のボタンをサインイン画面の最後に表示する。 |
| | サインインのたびに組織のメンバーかどうかを GitHub に問い合わせ、結果を一定時間メモリに保持する。 |

GitHub にはユーザーのサインインに使う OIDC がないため、専用の設定を使います。

## GitHub で OAuth App を作る

1. **OAuth App**を作成します（GitHub App ではありません）。**Settings → Developer settings → OAuth Apps → New OAuth App**から作成します。個人ではなく組織の所有にする場合は、組織側で作成します。
2. **Authorization callback URL**に `https://<PUBLIC_DOMAIN>/oauth2/callback` を入力します（[リダイレクト URI を登録する](overview.ja.md#リダイレクト-uri-を登録する)）。**Homepage URL**は Console の URL で問題ありません。
3. **client secret**を作成して控えます（一度しか表示されません）。
4. 組織がサードパーティの OAuth App を制限している場合は、組織のオーナーがこの OAuth App を承認します（組織の設定にある、サードパーティ アプリケーションのアクセス ポリシーで行います）。承認されるまでは、設定がすべて正しくても全員が拒否されます。

### git 接続用の OAuth App を再利用する

Console の GitHub の**接続**が使う OAuth App（`GITHUB_OAUTH_CLIENT_ID`）を、そのまま再利用できます。コールバック URL を追加するだけです。
スコープは認可のたびに渡すため、1 つのアプリで git の接続（`repo`）とサインイン（`read:org user:email`）の両方に使えます。
組織の承認を 1 回で両方に適用させたくない場合は、別のアプリを使います。

## .env に書く

```sh
AF_GITHUB_ALLOWED_ORGS=acme,acme-labs      # 必須。これがボタンを有効にする
GITHUB_OAUTH_CLIENT_ID=<client-id>
GITHUB_OAUTH_CLIENT_SECRET=<client-secret>
AF_GITHUB_ALLOWED_DOMAINS=example.com      # 強くすすめます
```

| キー | 設定値 |
|---|---|
| `AF_GITHUB_ALLOWED_ORGS` | サインインを認める組織（カンマ区切り）。いずれかの組織のアクティブなメンバーであれば通ります。 |
| `GITHUB_OAUTH_CLIENT_ID`、`_SECRET` | OAuth App の値。 |
| `AF_GITHUB_LOGIN_CLIENT_ID`、`_SECRET` | サインイン専用の OAuth App を使う場合のみ。`GITHUB_OAUTH_*` より優先されます。 |
| `AF_GITHUB_ALLOWED_DOMAINS` | 受け入れるメールアドレスのドメイン。 |

- ボタンを有効にするのは `AF_GITHUB_ALLOWED_ORGS` で、client ID ではありません。git の接続のためだけに `GITHUB_OAUTH_CLIENT_ID` を使っているデプロイメントは、そのまま動作します。
- メールアドレスの一覧をどこにも設定しない場合、組織だけがサインインの条件になります。Control Plane は起動時にそのことをログに出力します。

> [!WARNING]
> `AF_GITHUB_ALLOWED_DOMAINS` も設定します。GitHub が渡すのは、アカウントの主アドレスのうち確認済みの 1 件で、個人用のアドレスであることがよくあります。アドレスが異なれば別の人として扱われるため、その人はいつものワークスペースではなく**新しい空のワークスペース**に入ります。サインインの時点で拒否するほうが適切です。

書き終えたら Control Plane を再起動し、[動いたことを確かめる](overview.ja.md#動いたことを確かめる)の手順で確認します。

### 通常は変更不要な設定

| キー | デフォルト | 設定値 |
|---|---|---|
| `AF_GITHUB_ALLOWED_EMAILS` | なし | 受け入れるメールアドレス。 |
| `AF_GITHUB_LABEL_JA`、`_LABEL_EN` | 組み込みの文言 | ボタンの文言。 |
| `AF_GITHUB_MEMBERSHIP_TTL` | `10m` | 組織のメンバーかどうかの結果を保持する時間。 |
| `AF_GITHUB_MEMBERSHIP_GRACE` | `1h` | GitHub に接続できないとき、最後の結果でサインインを維持する時間。過ぎると拒否します。 |
| `AF_GITHUB_PKCE` | 有効 | `off` にすると PKCE を送信しません。 |

## 注意事項

### 組織による承認が必要

サードパーティの OAuth App を制限している組織は、承認していないアプリに対してメンバーかどうかを公開しません。
Control Plane からは「メンバーでない」と「参照する権限がない」を区別できないため、全員が拒否されます。ログには次の行が出力されます。

```
WARNING: github: org "acme" returned 403 for a membership check — if the org restricts
third-party OAuth apps, an org owner must approve this OAuth app before anyone can sign in
```

### Control Plane を起動し直すと、もう一度サインインを求められる

組織のメンバーかどうかの結果と、それを更新するためのトークンは、メモリ上にのみ保持されます。再起動すると再確認に使う情報がなくなるため、
「許可されていません」ではなく「もう一度サインインしてください」と表示されます。GitHub 側のセッションが続いていれば、多くの場合は操作なしで元どおり使えます。
故障ではありません。

### GitHub のユーザー名を変えても、アカウントは変わらない

手放したユーザー名はほかの人が取得できるため、Agent Fleet は GitHub の数値のアカウント ID で人を識別します。

## トラブルシューティング

### 設定は正しく見えるのに、全員が拒否される

組織が OAuth App をまだ承認していません（[組織による承認が必要](#組織による承認が必要)）。`docker compose logs cp | grep "returned 403"` で確かめます。

### 特定の人だけ拒否される

- その人の GitHub の主アドレス（確認済み）が `AF_GITHUB_ALLOWED_DOMAINS` の範囲外です。会社のアドレスを GitHub で確認して主アドレスに設定してもらうか、別のボタンでサインインしてもらいます。
- 組織のメンバーシップが招待中（pending）のままです。招待を承諾してもらいます。

### the GitHub account has no primary verified email address と出る

そのアカウントに、提供できる確認済みの主アドレスがありません。GitHub でアドレスを確認し、主アドレスに設定してもらいます。

### ボタンが出ない

ログに `github login disabled — …` の行が出ます。`AF_GITHUB_ALLOWED_ORGS` が空か、client ID と secret の片方しか設定されていません。

## 関連

- [サインインの方法を設定する](overview.ja.md)
- [テナント独自のサインインを承認する](tenant-idp.ja.md)（テナントが GitHub の組織を登録したとき）
- [Agent Fleet にサインインできない](../diagnose/cannot-login.ja.md)
