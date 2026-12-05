---
audience: "デプロイメントに IdP をつなぐデプロイメント管理者（ホストのターミナルと `.env` を扱う人）"
source_of_truth: "`.env` の読み込みは Control Plane のサインイン設定（記述がコードと食い違ったら、このページのバグ）"
---

# そのほかの OIDC でサインインする

[English](oidc.md) | 日本語

Okta、Keycloak、Auth0、Cognito、GitLab など、OIDC に対応した IdP でこのデプロイメントにサインインできるようにします。
どの IdP も同じ仕組みで扱うため、IdP にアプリを登録し、`.env` に 5 行書きます。

## 全体像

| デプロイメント管理者の操作 | Control Plane の動作 |
|---|---|
| IdP に機密クライアントの Web アプリを登録する。 | |
| issuer、クライアント ID、シークレット、信頼の規則を `.env` に書き、再起動する。 | 設定がそろった IdP ごとにボタンを表示する。 |
| | 最初にボタンが押されたとき、issuer の discovery ドキュメントを読み、報告された issuer が一致するか確認する。 |

## IdP にアプリを登録する

IdP の管理画面で、**機密クライアント**（client secret を持つ Web アプリ）を登録します。

- リダイレクト URI は `https://<PUBLIC_DOMAIN>/oauth2/callback` です（[リダイレクト URI を登録する](overview.ja.md#リダイレクト-uri-を登録する)）。
- client ID と client secret を控えます。

issuer は、IdP ごとに次の形式です。管理画面で探すときの目安にします。

| IdP | issuer の形 |
|---|---|
| Okta | `https://<org>.okta.com`。カスタム認可サーバーなら `https://<org>.okta.com/oauth2/<authorization-server-id>` |
| Keycloak | `https://kc.example.com/realms/<realm>` |
| Auth0 | `https://<tenant>.<region>.auth0.com/` |
| Cognito | `https://cognito-idp.<region>.amazonaws.com/<user-pool-id>` |
| GitLab | `https://gitlab.com`、またはセルフホストの GitLab のベース URL |

## .env に書く

```sh
AF_OIDC_PROVIDERS=okta
AF_OIDC_OKTA_ISSUER=https://<your-org>.okta.com
AF_OIDC_OKTA_CLIENT_ID=<client-id>
AF_OIDC_OKTA_CLIENT_SECRET=<client-secret>
AF_OIDC_OKTA_TRUST=email_verified
```

### issuer

issuer は、ブラウザのアドレス欄ではなく discovery ドキュメントからコピーします。Control Plane は issuer に `/.well-known/openid-configuration` を付加して読み込み、その中の `issuer` が同じ値であることを確認します。末尾のスラッシュの有無は、不一致とみなしません。

issuer には `https` を使います。`http` が許可されるのは、ローカルの Keycloak や Dex で開発する場合の `localhost`、`127.0.0.1`、`::1` だけで、その場合 Control Plane は警告を出力します。

### 信頼の規則

`_TRUST` は、メールアドレスを信頼する理由を示します。デフォルト値はありません。

| 値 | 使う場面 |
|---|---|
| `email_verified` | IdP が `email_verified` を出力する場合（Okta、Keycloak、Auth0 は多くの場合出力します）。 |
| `issuer` | IdP が `email_verified` を出力しないが、issuer が 1 つのディレクトリに固定されている場合。 |

迷った場合は `email_verified` から始めます。選択が誤っていても、拒否されて理由がログに残るだけで、サインインできないはずの人がサインインできることはありません。

### そのほかの設定

- ID を並べると、ボタンも増えます（`AF_OIDC_PROVIDERS=entra,okta` など）。
- ID の規則、通常は変更不要な設定（スコープ、PKCE、IdP ごとの許可リスト）、別のアプリ登録をまたいで同じ人と見なす設定は、Entra と同じです（[Microsoft Entra ID でサインインする](entra.ja.md)）。

書き終えたら Control Plane を再起動し、[動いたことを確かめる](overview.ja.md#動いたことを確かめる)の手順で確認します。

## トラブルシューティング

### ボタンが出ない

ログの `WARNING: login provider "…" disabled — …` に、不足している設定の名前が出力されます。多い原因は、`_TRUST` の設定漏れと、`https` でない issuer です。

### ログに discovery …: issuer mismatch と出る

設定した issuer が、discovery ドキュメントの `issuer` と異なっています。ドキュメントの値をそのままコピーします。

### `_TRUST=email_verified` にしたら全員が拒否される

その IdP が `email_verified` を出力していないため、どのアドレスも未確認として扱われます。issuer が 1 つのディレクトリに固定されている場合は、`_TRUST=issuer` にします。

## 関連

- [サインインの方法を設定する](overview.ja.md)
- [Microsoft Entra ID でサインインする](entra.ja.md)
- [Agent Fleet にサインインできない](../diagnose/cannot-login.ja.md)
