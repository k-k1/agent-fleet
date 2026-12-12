---
audience: "デプロイメントに IdP をつなぐデプロイメント管理者（ホストのターミナルと `.env` を扱う人）"
source_of_truth: "`.env` の読み込みは Control Plane のサインイン設定（記述がコードと食い違ったら、このページのバグ）"
---

# Google でサインインする

[English](google.md) | 日本語

Google アカウントでこのデプロイメントにサインインできるようにします。Google Cloud Console で OAuth クライアントを作成し、
2 つの値を `.env` に設定します。

## 全体像

| デプロイメント管理者の操作 | Control Plane の動作 |
|---|---|
| Google Cloud Console で OAuth クライアントを作成する。 | |
| クライアント ID とシークレットを `.env` に書き、再起動する。 | 2 つがそろっていれば、Google のボタンをサインイン画面の先頭に表示する。 |
| 許可リストで、サインインできる人を定義する。 | Google が確認済みとしたメールアドレスだけを受け入れ、許可リストと照合する。 |

## Google Cloud Console でクライアントを作る

1. クライアントを配置するプロジェクトを選択します（なければ作成します）。
2. そのプロジェクトの **OAuth 同意画面**を設定します。
   - Google Workspace を使っていて、自社のドメイン以外にこの画面を表示したくない場合は**内部**、それ以外は**外部**を選択します。
   - この設定は、同意画面まで到達できる人の範囲を決めます。サインインできる人は、Agent Fleet の許可リストで決まります。
   - ほかの人もサインインするデプロイメントでは、**Personal mode**を使わないでください。サインインできるのはプロジェクトを Personal mode に設定したアカウントだけで、あとから変えられません。1 人で使うデプロイメントに向いています（[自分用のデプロイメントに Tailscale 経由でアクセスする](../compose/remote-access.ja.md)）。
3. **認証情報 → 認証情報を作成 → OAuth クライアント ID**を選択し、種類を**ウェブ アプリケーション**にします。
4. **承認済みのリダイレクト URI**に `https://<PUBLIC_DOMAIN>/oauth2/callback` を追加します（[リダイレクト URI を登録する](overview.ja.md#リダイレクト-uri-を登録する)）。**承認済みの JavaScript 生成元**は不要です。
5. 作成後、**クライアント ID**と**クライアント シークレット**をその場で控えます。

## .env に書く

```sh
GOOGLE_OAUTH_CLIENT_ID=<client-id>.apps.googleusercontent.com
GOOGLE_OAUTH_CLIENT_SECRET=<client-secret>
```

- 設定するのはこの 2 つだけです。両方を設定すると Google のボタンが有効になり、IdP の ID は `google` になります。
- `AF_OIDC_PROVIDERS` に `google` を追加する必要はありません。`AF_OIDC_GOOGLE_*` というキーもありません。
- issuer、エンドポイント、信頼の規則は組み込みで、変更できません。受け入れるのは Google が `email_verified` を付けたアドレスだけで、要求するスコープは `openid email` です。
- 個人の `gmail.com` のアドレスも、Google の確認は通ります。自社のユーザーだけに絞るには `AF_OAUTH_ALLOWED_DOMAINS` を使います。

書き終えたら Control Plane を再起動し、[動いたことを確かめる](overview.ja.md#動いたことを確かめる)の手順で確認します。

## トラブルシューティング

### Google の画面に redirect_uri_mismatch と出る

クライアントに登録した URI が `<PUBLIC_BASE_URL>/oauth2/callback` と完全に一致していません。Google は文字列全体で比べます。

### ボタンが出ない

2 つのキーの片方しか設定されていません。Control Plane のログに次の行が出力されます。

```
WARNING: google login disabled — set both GOOGLE_OAUTH_CLIENT_ID and GOOGLE_OAUTH_CLIENT_SECRET
```

### テストユーザーしか通れない

同意画面が**外部**でテスト中の状態です。テストユーザーに登録したアカウント以外は、Control Plane に届く前に Google が拒否します。

### Google は通るのに Agent Fleet が拒否する

Google ではなく、許可リストによる拒否です。[Agent Fleet にサインインできない](../diagnose/cannot-login.ja.md)を参照してください。

## 関連

- [サインインの方法を設定する](overview.ja.md)
- [Agent Fleet にサインインできない](../diagnose/cannot-login.ja.md)
