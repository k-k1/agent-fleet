---
audience: "メンバーのスマートフォンにプッシュ通知を届けたいデプロイメント管理者"
source_of_truth: "Control Plane の Web Push サービス（`control-plane/internal/pushsrv`、`control-plane/internal/webpush`）とその環境変数"
---

# Web Push を有効にする

[English](web-push.md) | 日本語

Web Push を有効にすると、セッションの質問、承認依頼、ターン完了を、Console を閉じているメンバーのスマートフォンやパソコンに通知できます。Control Plane で機能を有効にし、ブラウザのプッシュサービスへの外向き HTTPS 通信を許可します。

プッシュ通知はデプロイメント固有の VAPID 鍵ペアを使います。Control Plane が通知に署名し、ブラウザが指定したプッシュサービス（Google、Mozilla、Apple、Microsoft）に直接送信します。

## Web Push を構成する

1. 32 バイトの乱数をパディングなしの base64url 形式にエンコードして、秘密鍵を生成します。

   ```
   openssl rand -base64 32 | tr '+/' '-_' | tr -d '=\n'
   ```

2. Control Plane に次の環境変数を設定し、再起動します。デプロイ形態ごとに設定先が異なります。

   - Docker Compose では `.env` を編集します。`docker compose restart` は `.env` を再読み込みしないため、`docker compose up -d` で Control Plane コンテナを再作成します。
   - Kubernetes ではオーバーレイの `cp.env` を編集します。秘密鍵は Secret `af-cp-secrets` に設定します。
   - ネイティブ実行では `af start` の環境か、systemd ユニットの `Environment=` で設定します。
   - AWS ECS では、[ECS で使う](#ecs-で使う)に記載のスタックパラメータを使用します。

   | 変数 | 意味 |
   |---|---|
   | `AF_WEB_PUSH=true` | Web Push を有効にします。未設定の場合やほかの値の場合は無効です。送信処理と購読 API は起動せず、Console に設定項目は表示されません。 |
   | `AF_WEB_PUSH_VAPID_PRIVATE_KEY` | 手順 1 で生成した秘密鍵を指定します。必須項目であり、ほかのデプロイメントシークレットと同様に保護します。公開鍵はこの値から導出します。 |
   | `AF_WEB_PUSH_SUBJECT` | プッシュサービスの連絡先を `mailto:you@example.com` または `https://` URL で指定します。必須項目です。形式が異なる場合は警告をログに記録し、Web Push は無効のままです。 |
   | `AF_WEB_PUSH_ENDPOINT_HOSTS` | 追加のプッシュサービスホストをカンマ区切りで指定します。省略可能です。先頭のドットはすべてのサブドメインを表します（`.push.example.com`）。 |
   | `AF_NOTIFICATION_DRAIN_INTERVAL` | 稼働中のワークスペースから Control Plane が通知を収集する間隔を指定します。省略可能で、デフォルトは `15s` です。この処理は Web Push が有効な場合に実行され、Console を開いていない場合でも質問がスマートフォンに届きます。 |

3. ログに `web push enabled` が記録されていることを確認します。送信処理と購読 API が有効になります。メンバーとして設定 →「通知」を開き、「**この端末へのプッシュ通知**」を有効にします（[通知を受け取る](../../user/settings/notifications.ja.md#スマートフォンにプッシュ通知を受け取る)）。

`AF_WEB_PUSH=true` なのに鍵や連絡先がない・形が違うときは、Control Plane はログに警告を出し、Web Push をオフにして動き続けます。止まりはしません。

## ECS で使う

AWS の ECS デプロイメント（`ecs` と `ecs-ec2`）では、Control Plane の環境は `30-ingress` スタックなので、Web Push はそのパラメータで設定します。タスク定義に手で足した変数は、新しいタスク定義を登録する更新（新しいイメージタグなど）で元に戻ります。

1. 手順 1 と同じ方法で鍵を作り、Web Push をオンにする**前に** SSM に SecureString として入れます。存在しないパラメータを指すスイッチはタスクを起動できなくし、`standup.sh` も鍵がなければ止まります。

   ```bash
   aws ssm put-parameter --profile <profile> --region <region> --type SecureString \
     --name <SsmPrefix>/web-push-vapid-key \
     --value "$(openssl rand -base64 32 | tr '+/' '-_' | tr -d '=\n')"
   ```

   `<SsmPrefix>` は `30-ingress` のパラメータで、デフォルトは `/af-cp` です。実行ロールはすでに読めます。デフォルトのままにしてください。`/af-cp/` と `/af-ws/` の外にすると、実行ロールの `ssm-read` ポリシーを広げる必要があります。値は自分の端末で生成し、控えをシークレットの保管場所に残してください。鍵をなくす・替えると、メンバーの購読はすべて無効になります。

2. スイッチと連絡先を付けて `30-ingress` をデプロイします。

   ```bash
   cd deploy/aws/ecs
   aws cloudformation deploy --profile <profile> --region <region> \
     --stack-name <ingress stack> --template-file cfn/30-ingress.yaml --s3-bucket "$CFN_BUCKET" --s3-prefix cfn \
     --capabilities CAPABILITY_NAMED_IAM \
     --parameter-overrides WebPush=on WebPushSubject=mailto:you@example.com
   ```

   | パラメータ | 意味 |
   |---|---|
   | `WebPush` | `on` で `AF_WEB_PUSH=true` にし、鍵を `<SsmPrefix>/web-push-vapid-key` から読む。`off`（デフォルト）は Web Push をオフのままにする |
   | `WebPushSubject` | `AF_WEB_PUSH_SUBJECT`。`mailto:` か `https://`。`WebPush=on` では必須で、空のままだとデプロイが拒否される |
   | `WebPushEndpointHosts` | 任意。`AF_WEB_PUSH_ENDPOINT_HOSTS` |
   | `NotificationDrainInterval` | 任意。`AF_NOTIFICATION_DRAIN_INTERVAL` |

   手順 1 と同じ `--profile` と `--region` を使います。`CFN_BUCKET` は `20-platform` の出力 `CfnTemplatesBucket` です（[ECS に構築する](../aws-ecs/install.ja.md#3-30-ingress-をデプロイする)）。`WebPush` 以外の 3 つのパラメータは、スイッチがオンのときだけ読まれます。`update.sh` はこれらを設定も消去もしないので、次の更新でも値は残ります。
3. 手順 3 と同じように、ログの `web push enabled` と、設定 →「通知」を確かめます。

鍵は変えないでください。オフに戻すときは `WebPush=off` をデプロイします。SSM のパラメータは残しておくと、再びオンにしても端末の購読は無効になりません。`teardown.sh --purge-secrets` は、デフォルトの `/af-cp/` の下にあるほかのシークレットと一緒にこれも消します。フラグがなければ残ります。

ECS では外向きの許可は不要です。デフォルトの `SsmPrefix` と AWS 管理の `aws/ssm` キーなら、IAM の変更も不要です。Control Plane のタスクは、ワークスペースの egress ゲートウェイではなく VPC の NAT ゲートウェイから出るので、下のホストにはそのまま届きます。パラメータの一覧は [`cfn/PARAMETERS.md`](https://github.com/k-k1/agent-fleet/blob/main/deploy/aws/ecs/cfn/PARAMETERS.md#web-push)、ほかのオプションは[タイマー・GitHub サインイン・外部のエンジンを設定する](../aws-ecs/options.ja.md#タイマーgithub-サインイン外部のエンジンを設定する)にあります。

## 外向き HTTPS 通信を許可する

Control Plane は、メンバーのブラウザが登録した宛先へ、プッシュごとに POST します。Control Plane から次のホストへの外向きの HTTPS（443 番）を許可してください。

| プッシュサービス | ホスト |
|---|---|
| Chrome・Edge などの Chromium 系、Android | `fcm.googleapis.com` |
| Firefox | `updates.push.services.mozilla.com` と `*.push.services.mozilla.com` |
| Safari、iPhone・iPad のホーム画面アプリ | `*.push.apple.com` |
| Windows の通知サービス | `*.notify.windows.com` |

- これ以外のホストを宛先にした購読は、登録の時点で拒否します。メンバーが Control Plane を内部アドレスへ向けられないようにするためです。ホストを足すときは `AF_WEB_PUSH_ENDPOINT_HOSTS` に入れ、ファイアウォールやプロキシでも同じホストを開けます。
- 管理 → Egress が制御するのはワークスペースの通信で、Control Plane 自身の外向き通信ではありません。Control Plane が動くネットワークで、これらのホストを開けてください。
- メンバーのブラウザがプッシュサービスに届くのは、ブラウザ自身の通信です。内向きに開けるものはありません。

## 通知イベント

- 質問、プランの承認待ち、権限の許可待ち、ターンの完了、自動実行のターンの失敗をプッシュ通知します。その他の通知は通知センターに残ります。
- 載せるのは、セッション名、種類、テナント、セッションの起動元、内部のアカウント ID です。ブラウザが別のアカウント宛てだと判定できた場合は、セッションの詳細を含まない通知を表示します。古いサービスワーカーが動いている場合や照合できるアカウント情報がない場合は、詳細が表示されることがあります。
- 質問の文面は、テナント管理者がテナントの「上限・自動停止」で許可したときだけ、短く切って載せます。この設定は Web Push がオフでも保存されますが、スイッチが Console に出るのはオンにしてからなので、オンにした後で設定します。
- 同じメンバーの別の Console で画面に出ているセッションにはプッシュしません。種類ごとのオフはメンバーが選べます。送信時に無効と確認できたメンバーにはプッシュしません。メンバーの状態を取得できない場合は、質問の文面を省いて、そのメンバーの登録端末に送ることがあります。
- 1 時間たっても届けられないプッシュは捨てます。1 人が登録できる端末は 20 台までです。
### 通知キューと破棄条件

通知は容量に上限のある 2 つのキューを通ります。前段では通知ごとにメンバー、設定、端末の読み取りを待機します。後段では端末ごとの送信処理が、32 個の送信ワーカーの空きを待機します。

どちらかのキューが満杯の場合、または後段のキューに入ってから送信ワーカーの待機時間が 30 秒を超えた場合は、通知を破棄します。破棄は `web push: ... dropped` としてログに記録します。

## トラブルシューティング

| 症状 | 原因と対処方法 |
|---|---|
| 設定項目の非表示 | Web Push がオフか、設定が不正です。`AF_WEB_PUSH`、鍵、連絡先と、起動時のログを確かめます。 |
| 登録済み端末への通知不達 | プッシュのホストへの外向き HTTPS が塞がれています。Control Plane のネットワークから試します。iPhone では、ホーム画面のアイコンから Console を開いている必要があります。 |
| 全端末での「プッシュ用の鍵が変わる前に設定されています」の表示 | 秘密鍵を入れ替えました。購読はすべて無効になる仕様で、メンバーが端末ごとにオフ・オンし直します。鍵は変えないでください。 |
| 全ブラウザでの「このブラウザはプッシュ通知を受け取れません」の表示 | Console が HTTPS で配信されていません。ブラウザは安全なオリジンでしかプッシュを使わせないので、`PUBLIC_BASE_URL` を `https://` にします。 |
| 追加のプッシュサービスを使用する端末への通知不達 | そのホストを `AF_WEB_PUSH_ENDPOINT_HOSTS` に足します。購読は消さずに残してあるので、許可すれば届きます。 |

## 関連

- [通知を受け取る](../../user/settings/notifications.ja.md)：メンバーの設定
- [スマートフォンで使う](../../user/start/phone.ja.md)：Console をホーム画面に追加する
- [外向きの通信を制御する](../secure/egress.ja.md)：ワークスペースの通信の制御
