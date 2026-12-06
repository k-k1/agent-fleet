---
audience: "デプロイメントに IdP をつなぐデプロイメント管理者（ホストのターミナルと `.env` を扱う人）"
source_of_truth: "`.env` の読み込みは Control Plane のサインイン設定（記述がコードと食い違ったら、このページのバグ）"
---

# サインインの方法を設定する

[English](overview.md) | 日本語

Google、Microsoft Entra ID、GitHub、そのほかの OIDC の IdP をデプロイメントにつなぎ、サインイン画面にボタンを表示します。
このページでは、どの IdP でも共通の準備と、動作の確認方法を説明します。

## 全体像

| デプロイメント管理者の操作 | Control Plane の動作 |
|---|---|
| IdP 側でアプリ（クライアント）を作り、リダイレクト URI を 1 つ登録する。 | |
| 控えた値を `.env` に書き、Control Plane を再起動する。 | 起動時に設定を読み、使える IdP ごとにボタンを組み立てる。 |
| | 設定に不備のある IdP だけを除外し、理由をログに出す。 |
| テナントが登録した IdP を承認する。 | 承認された IdP のボタンを、そのテナント専用のサインイン画面に表示する。 |

サインインの流れ（OAuth / OIDC）は Control Plane 自身が実行します。`.env` の `AUTH=oauth` がこのモードで、`AUTH` にデフォルト値はありません。

## 前提条件

- 有効にする IdP ごとに、client secret を持つ**機密クライアント**が必要です。
- 複数の IdP を同時に有効にできます。ボタンの順序は、Google が先頭、次に `AF_OIDC_PROVIDERS` に並べた順の OIDC、GitHub が最後です。
- 設定に不備のある IdP は、その IdP だけが無効になります。Control Plane が起動を止めるのは、使えるサインイン方法が 1 つもないときと、Entra の issuer が複数テナント向けのエンドポイントのとき（[Microsoft Entra ID でサインインする](entra.ja.md)）だけです。
- `.env` の変更は、次に Control Plane を起動したときに反映されます。テナントが Console から登録する IdP は、承認した時点で反映されます。

> [!NOTE]
> SAML のみに対応した IdP（HENNGE One、TrustLogin、CloudGate など）と LDAP は、Control Plane では扱えません。oauth2-proxy や Keycloak を前段に置き、`AUTH=proxy` を設定して、そのゲートウェイが付けるメールアドレスを信頼させます。このモードでは、この章のページは適用されません。

## リダイレクト URI を登録する

どの IdP にも、**承認済みリダイレクト URI**（GitHub では *Authorization callback URL*）として次の URI を 1 つだけ登録します。

```
https://<PUBLIC_DOMAIN>/oauth2/callback
```

- `<PUBLIC_BASE_URL>/oauth2/callback` と**完全に一致**させます。スキームとホストは同じにし、末尾のスラッシュは付けません。`PUBLIC_BASE_URL` にポートがない場合は、ポートも付けません。
- 有効にする IdP の数にかかわらず、この URI は 1 つです。どの IdP から戻ってきたかは署名付きの Cookie で運ぶため、URL には含まれません。
- テナントが自社の IdP に登録するのも、この同じ URI です。テナント側の URL ではなく、**このデプロイメントの** URL です。
- `PUBLIC_BASE_URL` を変更するときは、同じ作業の中ですべての IdP の URI も修正します。修正しないと、全員が IdP のエラー画面で止まります。

リダイレクト URI の不一致は、構築時に最も多い失敗です。

## どの設定をどこに書くか

サインイン方法には 2 種類あり、同じ設定でも書く場所が異なります。

- **デプロイメント共通の方法**：デプロイメント管理者が `.env` に書きます。すべてのサインイン画面に表示されます。
- **テナントが登録する方法**：テナント管理者が Console から登録し、デプロイメント管理者が承認すると有効になります。そのテナント専用のサインイン画面にだけ表示されます（[テナント独自のサインインを承認する](tenant-idp.ja.md)）。

| 設定項目 | デプロイメント共通（`.env`） | テナントが登録する方法（Console） |
|---|---|---|
| アプリの登録 | デプロイメント管理者が IdP 側で作成する。 | テナントが自社の IdP で作成する。 |
| リダイレクト URI | `https://<PUBLIC_DOMAIN>/oauth2/callback` | 同じ URI を 1 つ使う。 |
| どの方法があるか | `AF_OIDC_PROVIDERS`（Google と GitHub は専用のキー）。 | **サインイン方法**の項目 1 つが 1 つの方法。 |
| client_id と client_secret | `.env` | 入力フィールド。`AF_MASTER_KEY` で暗号化して保存し、画面には表示しない。 |
| issuer | `AF_OIDC_<ID>_ISSUER` | **issuer（発行者 URL）** |
| メールアドレスを信頼する理由 | `AF_OIDC_<ID>_TRUST`（デフォルト値なし）。 | **email の信頼方法** |
| 入れる人 | `AF_OAUTH_ALLOWED_EMAILS`、`_DOMAINS`、`_EMAILS_FILE`、または IdP ごとの `AF_OIDC_<ID>_ALLOWED_*`。 | **受け入れるメールドメイン**（必須。デプロイメント共通の許可リストは使わない）。 |
| GitHub の組織 | `AF_GITHUB_ALLOWED_ORGS` | **許可する GitHub 組織** |
| Entra の tenant id | `AF_OIDC_<ID>_ALLOWED_TIDS` | **許可する tenant id（Entra の tid・任意）** |
| ボタンの文言 | `AF_OIDC_<ID>_LABEL_JA`、`_LABEL_EN` | **ボタンの文言（日本語）**、**ボタンの文言（英語）** |
| 別のアプリ登録をまたいで同じ人と見なす設定 | `AF_OIDC_<ID>_LINK_CLAIM`（任意のクレーム）。 | **同一アカウントの見分け方**（`oid` のみ）。 |
| 反映されるタイミング | 次に Control Plane を起動したとき。 | 承認したとき。 |
| ボタンが表示される場所 | `/login` とすべての `/login/<slug>`。 | `/login/<slug>` のみ。 |
| テナントの一覧での表示 | 「**デプロイメント共通**」のバッジが付き、テナントは編集できない。 | テナントが作成した項目で、テナントが編集できる。 |

次の項目には、設定する場所がありません。

- Google のエンドポイントと信頼の規則
- GitHub の `github.com` と `api.github.com`
- Google と GitHub に要求するスコープ（OIDC の IdP は `AF_OIDC_<ID>_SCOPES` で変更できますが、通常は不要です）

## IdP ごとに設定する

| IdP | ページ |
|---|---|
| Google | [Google でサインインする](google.ja.md) |
| Microsoft Entra ID | [Microsoft Entra ID でサインインする](entra.ja.md) |
| GitHub の組織 | [GitHub でサインインする](github.ja.md) |
| Okta、Keycloak、Auth0、Cognito、GitLab など | [そのほかの OIDC でサインインする](oidc.ja.md) |
| テナントが自分で登録した IdP | [テナント独自のサインインを承認する](tenant-idp.ja.md) |

## 動いたことを確かめる

上から順に確認します。各手順は、前の手順が完了していることを前提にしています。コマンドは Docker Compose の例です。ほかのデプロイ形態では、Control Plane のログを
そのデプロイ形態の runbook（[デプロイメントを運用する](../README.ja.md)から開けます）の方法で確認します。

1. **どの方法が組み立てられたか**を確認します。有効なデプロイメント共通の IdP の ID が、ボタンの順に 1 行で出力されます。ここにない ID は組み立てられていないため、サインイン画面を見ても理由はわかりません。

   ```sh
   docker compose logs cp | grep "login providers:"
   ```

2. **除外された IdP の理由**を確認します。`WARNING: login provider "…" disabled — …` の行に、不足している設定や不正な設定の名前が出力されます。最も多いのは、デフォルト値のない `AF_OIDC_<ID>_TRUST` です。Google と GitHub は専用の行を出力します。

   ```sh
   docker compose logs cp | grep -i "login provider"
   ```

3. **Control Plane が起動しない**場合、原因は次の 2 つだけです。
   - Entra の issuer が複数テナント向けのエンドポイントになっています（[Microsoft Entra ID でサインインする](entra.ja.md#トラブルシューティング)）。
   - `AUTH=oauth requires AF_COOKIE_SECRET, PUBLIC_BASE_URL and at least one login provider …`：使える方法が 1 つも設定されていません。

4. **`https://<PUBLIC_DOMAIN>/login` を開き**、ボタンの数を数えます。手順 1 の ID の数だけ、Google が先頭、GitHub が最後に並びます。
   - 「サインイン方法が設定されていません。管理者に連絡してください。」と表示される場合、手順 1 で何も組み立てられていません。
   - デフォルトテナント（`default`）で「**ボタンに出す**」を外した方法は、ここにも表示されません。このページはデフォルトテナントのページとして描画されるためです。数が合わない場合は、まずデフォルトテナントのサインイン方法の一覧を確認します。
   - デフォルトテナントの「**受け入れる**」による絞り込みは、このページには適用されません。どのテナントにも属していない人の唯一の入口であり、ボタンが 0 個になる状態を避けるためです。

5. **`https://<PUBLIC_DOMAIN>/login/<slug>` を開きます**。そのテナントが受け入れるデプロイメント共通のボタン（「ボタンに出す」を外したものを除く）の後に、そのテナント自身の承認済みの方法が並びます。承認済みなのにボタンがない場合は、理由がログに出力されます。

   ```sh
   docker compose logs cp | grep -i "tenant login provider"
   ```

   - すべてのボタンを隠す指定は無視されるため、この画面が空になることはありません。
   - 存在しない slug でもエラーにはならず、通常のサインイン画面が表示されます。これは意図した動作であり、追跡する必要はありません。

6. **GitHub の場合のみ**、拒否の原因を判断する前に `docker compose logs cp | grep "returned 403"` を確認します（[GitHub でサインインする](github.ja.md#組織による承認が必要)）。

7. **サインインできるはずのアカウントで、通しで 1 回サインインします**。
   - 「新しいワークスペースを作成しました」という画面が表示された場合、そのメールアドレスはこのデプロイメントにとって初めてのアドレスです。誤った場所で作業を始める前に気づけるように、この画面を表示しています。
   - メールアドレスの異なるアカウント同士を、あとから統合することはできません。両方のアカウントを持つユーザーは、**設定 → 個人設定 → アカウント**の「**サインイン方法を追加**」から自分で追加できます。追加できるのは同じメールアドレスを名乗る方法だけで、その方法の組織やドメインの条件も満たす必要があります。

それでもサインインできない場合は、[Agent Fleet にサインインできない](../diagnose/cannot-login.ja.md)を参照してください。

## 関連

- [テナント独自のサインインを承認する](tenant-idp.ja.md)
- [Agent Fleet にサインインできない](../diagnose/cannot-login.ja.md)
- [サインインの方法を決める](../../admin/access/signin-methods.ja.md)（テナント管理者の手順）
- [ロール — 誰が何をできるか](../../ref/roles.ja.md)
