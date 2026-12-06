---
audience: "デプロイメントに IdP をつなぐデプロイメント管理者（ホストのターミナルと `.env` を扱う人）"
source_of_truth: "`.env` の読み込みは Control Plane のサインイン設定（記述がコードと食い違ったら、このページのバグ）"
---

# Microsoft Entra ID でサインインする

[English](entra.md) | 日本語

Microsoft Entra ID のアカウントでこのデプロイメントにサインインできるようにします。Entra でアプリを登録し、
issuer を自社のディレクトリに固定して `.env` に設定します。

## 全体像

| デプロイメント管理者の操作 | Control Plane の動作 |
|---|---|
| Entra 管理センターでアプリを登録し、シークレットを作成する。 | |
| issuer、クライアント ID、シークレットを `.env` に書き、再起動する。 | issuer が複数テナント向けのエンドポイントで、受け入れるテナントの指定がなければ起動を止める。 |
| | 最初にボタンが押されたとき、issuer の discovery ドキュメントを読む（24 時間キャッシュする）。 |
| シークレットの有効期限を管理する。 | |

## Entra 管理センターでアプリを登録する

**Microsoft Entra ID → アプリの登録 → 新規登録**で、次の手順を実施します。

1. 名前を入力します（同意画面に表示されます）。**サポートされているアカウントの種類**では、**この組織ディレクトリのみに含まれるアカウント**（シングルテナント）を選択します。複数テナントを選択すると、Control Plane が起動しなくなります。
2. リダイレクト URI を **Web**プラットフォームで追加し、`https://<PUBLIC_DOMAIN>/oauth2/callback` を入力します（[リダイレクト URI を登録する](overview.ja.md#リダイレクト-uri-を登録する)）。
   - **シングルページ アプリケーション**で登録すると、client secret でのコード交換ができません。失敗が判明するのは、最初にサインインしたときです。
3. **証明書とシークレット → 新しいクライアント シークレット**で作成し、表示された**値**をその場で控えます。
   - 値は一度しか表示されません。隣の**シークレット ID**はシークレットそのものではありません。
   - 有効期限をカレンダーなどに記録しておきます。期限が切れると、Agent Fleet 側の表示は変わらないまま、このボタンからのサインインは全員、トークン交換で失敗します。
4. 概要から**ディレクトリ (テナント) ID**と**アプリケーション (クライアント) ID**を控えます。
5. アクセス許可は、標準の OIDC のもの（`openid`、`email`、`profile`）で十分です。ユーザーの同意を無効にしているディレクトリでは、管理者が一度同意します。

## .env に書く

```sh
AF_OIDC_PROVIDERS=entra
AF_OIDC_ENTRA_ISSUER=https://login.microsoftonline.com/<directory-tenant-id>/v2.0
AF_OIDC_ENTRA_CLIENT_ID=<application-client-id>
AF_OIDC_ENTRA_CLIENT_SECRET=<手順 3 の「値」>
AF_OIDC_ENTRA_TRUST=issuer
AF_OIDC_ENTRA_LABEL_JA=Microsoft でサインイン
AF_OIDC_ENTRA_LABEL_EN=Sign in with Microsoft
```

| キー | 設定値 |
|---|---|
| `AF_OIDC_PROVIDERS` | IdP の ID の一覧。ID がほかのキーの名前を決めます（`entra` なら `AF_OIDC_ENTRA_*`）。 |
| `AF_OIDC_<ID>_ISSUER` | 自社のディレクトリの GUID を含む issuer。 |
| `AF_OIDC_<ID>_TRUST` | メールアドレスを信頼する理由。Entra では `issuer`。 |
| `AF_OIDC_<ID>_LABEL_JA`、`_LABEL_EN` | ボタンの文言。 |

### IdP の ID

ID に使える文字は `a-z 0-9 - _` で、32 文字以内、先頭は英数字です。キー名では `-` が `_` になります（`entra-id` なら `AF_OIDC_ENTRA_ID_*`）。テナントのサインイン方法の一覧にもこの ID が表示されるため、短く変わらない値にします。

### 信頼の規則

`_TRUST` にデフォルト値はありません。許可リストはメールアドレスで書くため、「その IdP のアドレスをなぜ信頼してよいか」を明示する必要があるためです。未設定の IdP は推測せず、起動時に除外します。

| 値 | 意味 |
|---|---|
| `email_verified` | IdP 自身が確認済みとしたアドレスだけを受け入れます。 |
| `issuer` | issuer が 1 つのディレクトリに固定されているため、そのディレクトリのアドレスを正しいものとして扱います。 |

> [!WARNING]
> Entra は `email_verified` を出力しません。`email_verified` を指定すると、Entra からのサインインはすべて「未確認」として拒否されます。

### issuer

issuer は自社のディレクトリの GUID に固定します。`/common/`、`/organizations/`、`/consumers/` の issuer では、Microsoft アカウントを持つ誰もがサインイン画面まで進めます。個人の Microsoft アカウントは自分でメールアドレスを変更できるため、許可リストも意味がなくなります。

これらの issuer を使う場合は、受け入れるディレクトリの GUID を `AF_OIDC_<ID>_ALLOWED_TIDS` に並べます。指定しないと、Control Plane は起動を拒否します。

書き終えたら Control Plane を再起動し、[動いたことを確かめる](overview.ja.md#動いたことを確かめる)の手順で確認します。
issuer の誤りは起動時には検出されず、最初にボタンが押されたときにエラーとして表示されます。

### 通常は変更不要な設定

| キー | デフォルト | 使う場面 |
|---|---|---|
| `AF_OIDC_<ID>_SCOPES` | `openid email profile` | 要求するスコープを変更するとき。 |
| `AF_OIDC_<ID>_PROMPT` | `select_account` | `none` にすると、このパラメーターを送信しません。受け付けない IdP に使います。 |
| `AF_OIDC_<ID>_ALLOWED_EMAILS`、`_ALLOWED_DOMAINS` | なし | この IdP だけの許可リスト。設定すると、デプロイメント共通の許可リストに追加されるのではなく、置き換わります。 |
| `AF_OIDC_<ID>_PKCE` | 有効 | `off` にすると PKCE を送信しません。更新後、認可の段階でサインインが失敗するときだけ使います。 |

## 同じディレクトリを 2 つのアプリ登録で使う

同じ Entra のディレクトリを 2 つのアプリ登録で使う場合があります（デプロイメント共通のボタンと、テナントが登録したボタンなど）。
Entra の `sub` はアプリ登録ごとに異なる値です。何も設定しないと、同じ人でも押したボタンによって別のアカウント、別のワークスペースになります。

```sh
AF_OIDC_ENTRA_LINK_CLAIM=oid
```

- `oid` は、そのディレクトリでのその人のオブジェクト ID です。どのアプリ登録でも同じ値で、本人には変更できません。
- 本人が名乗れる値（`email`、`upn`、`preferred_username` など）を指定すると、同じ issuer を使う別の方法がその値を名乗るだけで、既存のアカウントに入れてしまいます。`oid` 以外を指定する前に、この点を確認します。
- テナント側で同じディレクトリを登録する場合に必要な設定は、[テナント独自のサインインを承認する](tenant-idp.ja.md#同じ-idp-をデプロイメントでも使っているとき)を参照してください。

## トラブルシューティング

### 起動時に、複数テナント向けのエンドポイントを理由に Control Plane が終了する

issuer が `/common/`、`/organizations/`、`/consumers/` のいずれかで、`AF_OIDC_<ID>_ALLOWED_TIDS` が空です。issuer を
`https://login.microsoftonline.com/<directory-tenant-id>/v2.0` に固定するか、受け入れるディレクトリを並べます。

### Entra の画面に AADSTS で始まるコードが出る

原因は多くの場合、次の 2 つのどちらかで、どちらも Entra 側の設定です。`.env` を変更しても解消しません。

- client secret が無効です。**値**ではなく**シークレット ID**を貼り付けた、または期限が切れています。
- リダイレクト URI が一致しません。プラットフォームの種類が違う、または 1 文字違っています。

### ログに no email claim from id_token or userinfo と出る

そのアカウントにディレクトリ上のメールアドレスがなく、`preferred_username`・`upn` もメールアドレスの形をしていません。
アプリ登録で ID トークンに `email` のオプション クレームを追加するか、アカウントにメールアドレスを設定します。

### ログに discovery …: issuer mismatch と出る

設定した issuer が、IdP が報告する issuer と異なっています。手入力せず、discovery ドキュメントからコピーします。

### 何か月も動いていたのに全員が拒否される

client secret の期限が切れています。新しいシークレットを作成し、`AF_OIDC_<ID>_CLIENT_SECRET` を書き換えて再起動します。

## 関連

- [サインインの方法を設定する](overview.ja.md)
- [そのほかの OIDC でサインインする](oidc.ja.md)
- [Agent Fleet にサインインできない](../diagnose/cannot-login.ja.md)
