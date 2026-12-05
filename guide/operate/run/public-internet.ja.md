---
audience: "Control Plane を公開のホスト名で出す人"
source_of_truth: "Control Plane の認証の外にある経路（`control-plane/routes.go` ほか）、`deploy/aws/ecs/cfn/PARAMETERS.md`"
---

# Control Plane をインターネットに公開する

[English](public-internet.md) | 日本語

Control Plane を公開ホスト名で運用すると、数時間以内に脆弱性スキャナーからリクエストが届く場合があります。セッションなしでアクセス可能なエンドポイントと、アクセスログの確認方法および接続元の制限方法を説明します。

## セッションを必要としないエンドポイント

セッションのないリクエストには、次のエンドポイントを除き HTTP 401 を返します。

| エンドポイントの種類 | パスと動作 |
|---|---|
| サインインとヘルスチェック | `/healthz`、`/readyz`、`/login`、`/login/<テナント>`、`/oauth2/*`、`/brand/*` |
| 独自に認証するエンドポイント | `/internal/*`、`/mcp`、`/git/*` など。それぞれが自分で認証し、有効にしていなければ 404 を返します。 |

## アクセスログを確認する

アクセスログの HTTP ステータスコードで、リクエストの結果を確認できます。たとえば、`GET /actuator/heapdump 401 0s` は認証されなかったリクエストを示します。探索リクエストを集計するには、`401` で絞り込みます。

## 接続元を制限する

社内利用に限定する場合は、接続元の制限が最も効果的です。AWS では `00-network` の `AlbIngressCidr` に組織の IP アドレス範囲を指定します。範囲外のリクエストは ALB に到達しません。この設定に追加料金はかかりません。

送信元 IP アドレスごとの分析とブロックは Control Plane の外部で行います。Control Plane は認証前に送信元 IP アドレスごとのブロックを行いません。

| 目的 | ツールと動作 |
|---|---|
| 送信元ごとの分析 | ALB アクセスログを使用します。 |
| リクエストのブロック | `30-ingress` の AWS WAF を使用します。デフォルトでは無効です。 |

AWS の WAF で選べるのは 2 つだけです。

| パラメータ | 効果 |
|---|---|
| `WafRateLimitPer5Min` | 1 つの IP からの 5 分あたりのリクエスト数の上限。超えると止めます。Console のポーリングも数えるので、1 つの NAT の後ろにいるオフィス全体より十分大きくします。 |
| `WafIpReputation` | AWS が管理する IP の評価リスト（既知のスキャナやボットネット）を足します。`WafRateLimitPer5Min` が 0 より大きいときだけ有効です。送信元で判断するので、正当な通信を壊しません。 |

> [!WARNING]
> Agent Fleet の AWS WAF 設定には、シグネチャ型のルール（Core rule set、SQLi、XSS）は含まれません。チャット、ファイル書き込み、ターミナル入力にはコードやシェルコマンドが含まれます。
> たとえば、正当なリクエストにも `'; DROP TABLE` や `../../etc/passwd` が含まれるため、これらのルールを適用すると正常な操作が HTTP 403 になり、WAF によるブロックの特定が難しくなります。

## 関連

- [脅威モデルと残るリスクを知る](../secure/threat-model.ja.md)
- [外向きの通信を制御する](../secure/egress.ja.md)
- [AWS WAF を設定する](../aws-ecs/options.ja.md#aws-waf-を設定する)
