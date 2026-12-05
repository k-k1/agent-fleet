---
audience: "Google ログインのあるアプリをプレビュー URL やローカル PC で検証したい人"
source_of_truth: "Console の ⚙設定「プレビュー用サブドメイン」の「開発用 OIDC IdP」と、Control Plane の開発用 IdP"
---

# プレビューで Google ログインを試す

[English](dev-signin.md) | 日本語

Google OAuth クライアントは事前登録されたリダイレクト URI のみを受け付けますが、プレビュー URL はデフォルトでは起動のたびに変わります（「**URL を固定する**」がオフの場合）。開発中に限り、Control Plane が Google に代わってサインインを処理する開発用 IdP を提供します。アプリ側の設定（`issuer`、`client id`、`client secret`）を差し替えるだけで動作し、コード変更や Google Cloud コンソールへの URI 登録は不要です。

ワークスペースを起動すると、次の環境変数が自動的に渡されます。

| 環境変数 | 内容 |
|---|---|
| `AF_DEV_IDP_ISSUER` | issuer の URL |
| `AF_DEV_IDP_WELL_KNOWN` | discovery URL |
| `AF_DEV_IDP_CLIENT_ID` | このワークスペース専用の client id |
| `AF_DEV_IDP_CLIENT_SECRET` | client secret |

## 利用可否の確認

**⚙設定** →「**プレビュー用サブドメイン**」に「**開発用 OIDC IdP（Google ログインの代役）**」が表示されていれば利用できます。ワークスペースごとのオン・オフ切り替えはありません。

![「開発用 OIDC IdP（Google ログインの代役）」。Issuer、Discovery URL、Client ID とそれぞれの「コピー」、Client secret の欄に「新しい secret を発行…」](../../assets/preview-devidp-ja-light.webp)

- プレビュー用サブドメインを発行するデプロイメントで、管理者が「**開発用 OIDC IdP を提供する**」を無効にしていない場合に利用できます（デフォルトではオンです）。
- `client secret` は画面には表示されません。コンテナ内で環境変数 `AF_DEV_IDP_CLIENT_SECRET` を参照してください。
- `client id` と `client secret` はワークスペースを再起動しても変わりません。

## アプリの設定

「**アプリの設定例**」から、Spring Boot、Auth.js、Go、Better Auth、および環境変数のみの設定例を生成できます。

| 設定項目 | 指定する内容 |
|---|---|
| 「**形式**」 | Spring Boot の場合は「dev プロファイル（推奨）」「デフォルト値付き 1 ファイル」「環境変数だけ」、Auth.js の場合は「Auth.js v5」または「next-auth v4」などを選択します。 |
| 「**ポート**」 | 公開するポート一覧から選択します。 |
| 「**プレビュー用の設定も含める**」 | プレビュー URL 向けの設定を含めるかどうかを選択します。 |
| 「**値**」 | 環境変数を参照するか、固定値を埋め込むかを選択します（`client secret` は常に環境変数参照になります）。 |

基本方針は「開発用 IdP の環境変数が存在する場合のみ開発用 issuer を使用する」設定にすることです。

**Auth.js（NextAuth）v5**

```ts
// auth.ts
import NextAuth from "next-auth"
import Google from "next-auth/providers/google"

export const { handlers, auth } = NextAuth({
  providers: [
    Google(
      process.env.AF_DEV_IDP_ISSUER
        ? {
            issuer: process.env.AF_DEV_IDP_ISSUER,
            clientId: process.env.AF_DEV_IDP_CLIENT_ID,
            clientSecret: process.env.AF_DEV_IDP_CLIENT_SECRET,
          }
        : {},
    ),
  ],
})
```

v4 の場合は `GoogleProvider({ wellKnown: process.env.AF_DEV_IDP_WELL_KNOWN, clientId, clientSecret })` を使用します。汎用の OIDC プロバイダーに同じ値を渡しても動作します。

**Spring Boot**（登録名 `google` はそのままにし、プロバイダー側のみを切り替えます）

```yaml
# application-devidp.yml  (activate with SPRING_PROFILES_ACTIVE=devidp, in the workspace only)
spring:
  security:
    oauth2:
      client:
        registration:
          google:
            client-id: ${AF_DEV_IDP_CLIENT_ID}
            client-secret: ${AF_DEV_IDP_CLIENT_SECRET}
            scope: openid,email,profile
        provider:
          google:
            issuer-uri: ${AF_DEV_IDP_ISSUER}
      resourceserver:
        jwt:
          issuer-uri: ${AF_DEV_IDP_ISSUER}   # only for a backend that verifies the ID token itself
```

`server.forward-headers-strategy=framework` を設定しておくと、Spring はプレビューのホスト名からコールバック URL を組み立てます。

> [!WARNING]
> **本番環境の設定ではこの issuer を決して信頼しないでください。** Console にサインインできるすべてのユーザーが認証を通過できてしまいます。
> 設定は専用プロファイルまたはワークスペース内にのみ存在する環境変数に限定してください。発行されるすべてのトークンには `af_dev: true` クレームが含まれるため、バックエンド側で拒否することもできます。

## サインイン

アプリ側でサインインを実行すると、現在 Console にサインインしている本人としてサインインします。パスワード入力は不要です。

| Console へのサインイン方法 | アプリに渡される情報 |
|---|---|
| Google でサインインしている場合 | 本物の Google の `sub` とメールアドレス（アプリ内の既存ユーザーと一致します）。 |
| その他の方法でサインインしている場合 | Console のメールアドレスと、`af-…` 形式の固定 `sub` が渡されます。 |

共有したプレビュー（[プレビュー用のサブドメインを使う](subdomains.ja.md#人に見せる)）を開いた同僚は、その同僚自身としてサインインします。

サインイン後にリダイレクトできる先は、次のいずれかのみです。それ以外（「**URL を固定する**」がオフの環境における再起動前の URL を含む）を指定するとエラーページが表示され、リダイレクトされません。

- 現在のプレビュー URL のうち、公開ポート一覧に含まれるポート
- 一覧に追加せず自分専用に一時公開しているポート（公開が継続している間、本人によるサインインのみ）
- `http://localhost:<ポート>` および `http://127.0.0.1:<ポート>`（ブラウザペインでも利用可能）

アプリ自身の公開 URL（`AUTH_URL` など）は `AF_PREVIEW_URL_<ポート>` から設定し、アプリが送信するコールバック URL と一致させてください。

## テスト用ペルソナでの検証

`admin` や `viewer` などの権限の出し分けを検証する場合は、「**テスト用ペルソナ**」で仮想 ID を追加します。

1. 「**ハンドル**」と、必要に応じて「**表示名**」を入力し、「**追加**」を押します。
2. アプリでサインインを実行すると選択画面が表示されるため、本人またはペルソナを選択します。

- ペルソナのメールアドレスは `<ハンドル>@example.test`、`sub` は `persona:` で始まるため、実在のメンバーと衝突しません。
- ワークスペースごとに最大 20 個まで作成できます。ハンドルは英小文字、数字、`.`、`_`、`-` からなる 1〜32 文字で、先頭は英小文字または数字にする必要があります。
- 選択画面は 5 分間有効で、1 回のみ応答できます。「キャンセル」を押すとアプリへ `access_denied` エラーが返ります。
- `prompt=none` のサインインは選択画面を出さず、本人として通過します。ペルソナが登録されていないワークスペースでも選択画面は表示されません。

## 自分の PC のアプリから使う

ローカル PC 上の `http://localhost:<ポート>` で動作するアプリからも同じ IdP でサインインできます。ワークスペースが停止中でも利用可能です。

1. ワークスペースのターミナルで 3 つの環境変数を取得します：`printenv AF_DEV_IDP_ISSUER AF_DEV_IDP_CLIENT_ID AF_DEV_IDP_CLIENT_SECRET`（`secret` はコンテナ内にのみ存在するため、確認時のみワークスペースを起動してください）。
2. 取得した 3 つの値をローカル PC の環境変数に設定します。
3. アプリのコールバック URL を `http://localhost:<ポート>/<コールバックパス>` に設定します（`127.0.0.1` や任意のポートも利用できます）。
4. ローカル PC のブラウザで Console にサインインした状態を維持します。追加のログインは不要です。

- `client secret` はパスワードと同様に扱い、Git、チャット、スクリーンショットに含めないでください。
- ワークスペース停止中に許可されるリダイレクト先は `localhost` と `127.0.0.1` のみです。プレビュー URL へのリダイレクトはワークスペース稼働中のみ有効です。
- ローカル PC とワークスペースで同一の設定を使うには、「アプリの設定例」で環境変数を参照する形式を選択します。Spring Boot では本番設定へ開発用 issuer が混入しないよう、`devidp` プロファイル（`SPRING_PROFILES_ACTIVE=devidp`）へ分離することを推奨します。

## secret の再発行

「**新しい secret を発行…**」を押すと、`client id` と `client secret` の両方が新しく生成されます。

- 古いペアは即座に無効になり、ローカル PC に設定していたコピーも使えなくなります。
- 新しいペアは次回のコンテナ起動時に反映されるため、ワークスペースを停止してから起動し直してください。ローカル PC の環境変数も両方更新します。

## 仕様と制限

- 置き換えられるのはサインイン処理のみです。Google API（Calendar、Drive など）のアクセストークンは発行されず、`picture` クレームも含まれません。
- トークンの有効期間は 10 分、認可コードの有効期間は 60 秒です。
- サインインリクエストでは、`prompt` は省略または `none`、`response_mode` は省略または `query` のみ受け付け、`max_age` は指定できません（`max_age=0` を含め、値を問わず `invalid_request` エラーになります）。Google 向けサンプルに含まれる `prompt: "consent"` は削除してください。
- 署名鍵は 30 日ごとにローテーションされ、旧鍵も 24 時間は JWKS に残ります。鍵を固定せず、ライブラリ側で discovery URL から取得するようにしてください。

## トラブルシューティング

### 「開発用 OIDC IdP」が表示されない、または issuer が 404 を返す

デプロイメントで開発用 IdP が無効になっているか、プレビュー用ドメインが構成されていない環境です。管理者に確認してください。

### サインイン後にエラーページが表示される

リダイレクト先の URL が許可されていません。状況に応じて次を確認してください。

- **稼働中に「いま捨てて発行し直す」を実行した直後の場合**: コンテナ内の `AF_PREVIEW_URL_<ポート>` は次回起動まで古い値のままになります。**⚙設定** →「**プレビュー用サブドメイン**」（または「**プレビュー**」）に表示されている現在の URL を使うか、ワークスペースを再起動してから環境変数を読み直してください。
- **通常の場合**: 「**URL を固定する**」がオフの環境で再起動前の古い URL や、公開ポート一覧にないポートを使用していないか確認し、アプリの公開 URL を `AF_PREVIEW_URL_<ポート>` から再設定してください。

## 関連

- [プレビュー用のサブドメインを使う](subdomains.ja.md)：プレビュー URL と公開ポートの設定
- [起動した Web アプリを見る](browser-pane.ja.md)：ブラウザペインでの確認方法
