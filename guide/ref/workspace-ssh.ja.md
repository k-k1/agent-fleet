---
audience: "Workspace SSH の正確なワイヤ契約、監査アクション、上限、変数を知りたい運用者、ヘルパーの作成者、監査担当者"
source_of_truth: "Control Plane の SSH ルート（`control-plane/ssh_relay.go`、`ssh_helper.go`、`ssh_signin.go`）、ヘルパーのリクエスト署名（`ssh-helper/sign.go`）、Agent の SSH エンドポイント（`workspace/agent/internal/sshx`）"
---

# Workspace SSH リファレンス

[English](workspace-ssh.md) | 日本語

Workspace SSH は制限付きのプレビュー機能です。このページは、Control Plane のクライアントが守るべき契約です。メンバーが使うヘルパーは[SSH ヘルパーリファレンス](ssh-helper.ja.md)に、作業手順のページは[SSH でワークスペースに接続する](../user/workspace/ssh.ja.md)、[テナントで Workspace SSH を許可する](../admin/access/workspace-ssh.ja.md)、[Workspace SSH を有効にする](../operate/secure/workspace-ssh.ja.md)にあります。

## ルート

デプロイメントが SSH を提供しない場合（`AF_SSH` が `1` でない、または公開 URL が `https` のオリジンでない）、どのルートも 404 を返します（メソッドが違えば 405）。404 と 405 には、以下のヘッダーは付きません。

| メソッドとパス | 呼び出し元 | 認証 |
|---|---|---|
| `GET /ssh/login` | メンバーのブラウザー（`af-ssh-helper login` が開く） | Console のセッション |
| `POST /ssh/login/allow` | 承認ページ | Console のセッション、1 回限りのチケット、同一オリジン |
| `POST /ssh/login/exchange` | ヘルパー | 新しい端末の鍵によるサインインコードへの署名 |
| `GET /ssh/stream` | ヘルパーの `connect` | 署名付きのリクエストヘッダー |
| `POST /ssh/logout` | ヘルパーの `logout` | 署名付きのリクエストヘッダー |
| `GET /ssh/hostkey` | ヘルパーの `trust` | 署名付きのリクエストヘッダー |
| `GET /api/ssh/devices`、`DELETE /api/ssh/devices/{id}` | Console（これを使う画面はまだありません） | Console のセッション |

ストリームでは、ほかの資格情報は受け付けません。パーソナルアクセストークン、MCP トークン、Console の Cookie は使えません。

## サインイン

1. ヘルパーは、ed25519 の鍵を作り、特権のないポートで `127.0.0.1` を待ち受けて、`GET /ssh/login` を開きます。クエリは、`pubkey`（`ssh-ed25519 <base64>`）、`state`（ランダム、1 回の試行用）、`callback`（ちょうど `http://127.0.0.1:<port>/callback`、ポートは 1024〜65535）、`name`、`os`、`version` です。`name`、`os`、`version` は自己申告で、端末のラベルにだけ使われます。
2. ページには、アカウント、テナント、端末、鍵の指紋が表示されます。複数のオプトイン済みテナントに所属するメンバーは、1 つを選びます。許可を押すと `POST /ssh/login/allow` が送られ、ブラウザーは 1 回限りの `code` と `state` を付けてコールバックに移動します。コードは 30 秒間、1 回だけ有効です。承認チケットは 5 分間有効です。
3. ヘルパーは `state` を確認し、JSON 本文 `{"code","public_key","signature"}` で `POST /ssh/login/exchange` を呼びます。署名は、`af-ssh-signin/v1`、コード、オリジンを改行でつないだものへの、ed25519 署名の base64（標準）です。コードの引き換えと端末の登録は、1 つのトランザクションです。
4. `200 {"device_id","name","fingerprint"}` が返ります。本文や署名が不正なら `400 {"error":"invalid_request"}`、コードが不明・使用済み・期限切れ・別の鍵のものなら `400 {"error":"invalid_code"}`、テナントのスイッチ、メンバーシップ、接続元の規則が拒否したら `403 {"error":"forbidden"}`、`426 helper_too_old`（本文は[ヘルパーのバージョンポリシー](#ヘルパーのバージョンポリシー)のとおり）、`429 {"error":"rate_limited"}`、`500 {"error":"unavailable"}` です。サインインのページはサインイン方法と接続元アドレスを確認し、署名付きのルートは接続元アドレスだけを確認します。

   使用済みのコードは、単に拒否されるだけではありません。署名が正しくても再提示されると、最初の引き換えで作られた端末が失効します。

端末は 1 つのメンバーシップ、つまり 1 つのテナントに属します。最後に使ってから 30 日後、サインインから 90 日後に終了します。新しい鍵には、新しい承認が必要です。

## 署名付きリクエスト

`GET /ssh/stream`、`POST /ssh/logout`、`GET /ssh/hostkey` には、本文もトークンもありません。端末がリクエスト自体に署名し、4 つのヘッダーを送ります。

| ヘッダー | 値 |
|---|---|
| `X-AF-SSH-Device` | 端末 ID（64 文字以内）。 |
| `X-AF-SSH-Nonce` | URL に使える 22〜64 文字（`A-Z a-z 0-9 _ -`）。ヘルパーは 128 ビットの乱数を送ります。 |
| `X-AF-SSH-Expires` | Unix 秒。 |
| `X-AF-SSH-Signature` | 下のメッセージへの ed25519 署名の base64（標準）。 |

署名するメッセージは、次の 6 つを `\n` でつないだもので、末尾に改行はありません。目的の文字列、オリジン、`METHOD path`、端末 ID、ノンス、有効期限です。

| ルート | 目的の文字列 | メソッドとパスの行 |
|---|---|---|
| ストリーム | `af-ssh-connect/v1` | `GET /ssh/stream` |
| ログアウト | `af-ssh-logout/v1` | `POST /ssh/logout` |
| ホストキー | `af-ssh-trust/v1` | `GET /ssh/hostkey` |

リクエストが受け付けられるのは、有効期限がサーバーの現在時刻より後で、かつ現在時刻より 60 秒以内に収まるときです。過去側の余裕はありません。ヘルパーは、有効期限を 20 秒先に設定します。これらのルートがハンドラーまで進んだ拒否の応答には `X-AF-Server-Time`（Unix 秒）が付きます。成功した `101` には付きません。ヘルパーは、自分の時刻と 2 秒以上ずれている `401` のときだけこれを使い、時計を補正して 1 回だけ再試行します。ノンスは、端末と組み合わせて一意制約の下に記録されるため、リクエストはどのレプリカでも 1 回だけ有効です。

ヘルパーは、すべてのリクエストに `X-AF-SSH-Helper: af-ssh-helper/<semver> (<os>/<arch>)` を付けます。不明な端末、不正な署名、再送、不正な形式のリクエストは、すべて同じ `401 {"error":"invalid_request"}` を返します。

## ストリーム

`Upgrade: websocket` を付けた `GET /ssh/stream` です。フレームはバイナリで、SSH のバイト列を運びます。双方が 20 秒ごとに ping を送り、読み取りの上限は WebSocket の 1 メッセージあたり 1 MiB です。1 つの端末が同時に持てるストリームは 8 本で、Control Plane のインスタンスごとに別々に数えます。同じ端末のストリームが別のインスタンスに振り分けられても、合算されません。

| ステータスとコード | 原因 |
|---|---|
| `101` | ストリームが開きました。デプロイメントが設定していれば `X-AF-SSH-Helper-Latest` が付きます。 |
| `401 invalid_request` | 端末が不明、失効、期限切れ。署名、時間枠、ヘッダー、ノンスの不正。再送。 |
| `403 forbidden` | テナントのスイッチが無効、メンバーシップが無効、または接続元の規則が拒否。`ssh.stream.deny` として記録されます。 |
| `409 workspace_not_running` | メンバーに、SSH 向けに開いているワークスペースがありません。停止中、SSH が有効になる前から起動、または停止で受け付けが閉じられました。 |
| `426 helper_too_old` | ヘルパーが `AF_SSH_HELPER_MIN` より古いです。本文は `{"error":"helper_too_old","min":"…","latest":"…"}` です。 |
| `429 too_many_streams`、`429 rate_limited` | 端末のストリームがすでに 8 本開いているか、リクエストの回数制限に達しました。 |
| `502 workspace_unavailable`、`503 workspace_unavailable` | Control Plane がワークスペースのアドレスを使えなかったか、Agent が発行したものと別のインカネーションを報告しました。 |
| `503 host_key_changed` | ホストキーが承認なしに変わり、保留されています。`ssh.stream.deny` として記録されます。 |
| `503 unavailable` | データベースが応答しないか、ストリームに署名できませんでした。 |
| そのほかのステータス | Agent 自身の拒否は、ステータスと本文がそのまま渡されます（SSH なしで動くワークスペースの `404 ssh_disabled` など）。Control Plane が Agent にまったく接続できないときは、JSON ではなくプレーンテキストの `502` です。 |

Control Plane 自身の拒否の本文は `{"error":"<code>"}` です。例外は、`426`（`min` が加わり、設定されていれば `latest` も付きます）、Agent 自身の応答、プレーンテキストの `502` です。

**受け付け**は 1 つの判断です。端末、メンバーシップ、テナントのスイッチ、接続元の規則、インカネーションを確認し、ノンスを記録します。これは、停止と失効に対して、レプリカをまたいで直列化されます。受け付けられたリクエストは、停止や失効が閉じなければならないストリームの 1 つになります。**再確認：** ストリームを保持しているレプリカは、端末、メンバーシップ、テナントのスイッチ、接続元の規則、インカネーションを 20 秒ごとに読み直します。拒否する読み取りがあれば、すぐに閉じます。そうでなければ、最後に許可した読み取りの開始から 60 秒後に終了します。Agent は、Control Plane から最後にフレームを受け取ってから 60 秒後にストリームを終了します。

## ログアウト

`POST /ssh/logout` です。有効な端末にも、すでに失効した端末にも `200 {"revoked":true}` を返すため、新しいノンスで繰り返しても安全です。再送、不明な端末、不正な署名は `401 invalid_request` を返します。テナントのスイッチ、メンバーシップ、接続元の規則は参照されないため、端末はいつでも離脱できます。処理した Control Plane インスタンスは、コミット後に端末のストリームを閉じ、ほかのインスタンスは次の再確認で閉じます。`ssh.device.revoke` として記録されます。

## ホストキー

`GET /ssh/hostkey` は、Control Plane がメンバーのワークスペースについて記録している鍵を尋ねます。有効な端末、有効なメンバー、有効なテナントのスイッチ、満たされた接続元の規則が必要です。ワークスペースが起動している必要はなく、端末のアイドル期限も動きません。

| 応答 | 意味 |
|---|---|
| `200 {"state":"trusted","host_key":"ssh-ed25519 AAAA…"}` | 記録されている鍵です。 |
| `200 {"state":"held"}` | 変わった鍵が承認待ちです。応答に鍵は含まれません。 |
| `409 {"error":"workspace_never_started"}` | まだ鍵が記録されていません。 |
| `Retry-After` 付きの `503 {"error":"host_key_unverified"}` | ワークスペースは動いていますが、Control Plane が引き継いだ鍵をまだ確認していません。同じリクエストが、あとで通ります。ノンスは消費されません。 |
| `403 {"error":"forbidden"}` | テナントのスイッチが無効、メンバーが削除された、または接続元の規則が拒否。`ssh.hostkey.deny` として記録されます。 |

## ヘルパーのバージョンポリシー

- `X-AF-SSH-Helper-Latest` は、`AF_SSH_HELPER_LATEST` が設定されていれば、ヘルパー向けルートのすべての応答（`401` を含む）と `101` に付きます。
- `AF_SSH_HELPER_MIN` より古いヘルパーのリクエストは、最初に `426 helper_too_old` で拒否されます。`X-AF-SSH-Helper` がない、または読めない場合は、最低バージョンが設定されているときだけ、古いヘルパーとみなされます。`/ssh/login` のページは、HTML で 426 を返し、バージョンを `version` クエリの値から読みます。
- どちらかの変数の値が厳密なセマンティックバージョンでない場合は、ログに記録されて無視されます。
- 追加でないワイヤの変更では、目的の文字列を変え（`…/v2`）、古いものを少なくとも 1 リリースは受け付け続けます。

## 上限

| 項目 | 値 |
|---|---|
| 端末あたりのストリーム | 8 |
| ストリームの再確認 | 20 秒ごとに確認し、最後に許可した読み取りの 60 秒後に閉じます |
| アイドル停止の保持 | インカネーションの最初のストリームから 8 時間。キープアライブと再接続では動きません |
| サインインコード | 30 秒、1 回限り |
| 承認チケット | 5 分 |
| 端末 | 未使用 30 日、絶対 90 日。終了した端末は 7 日間保持 |
| リクエストの回数制限 | ストリーム: 署名の前に接続元アドレスごとに 1 時間あたり 120、署名の後に端末ごとに 1 時間あたり 600。ログアウトとホストキーの参照は 1 つの制限を共有し、接続元ごとに 1 時間あたり 60、端末ごとに 1 時間あたり 30（ストリームとは別）。回数は Control Plane のインスタンスごとに別々に数えます。`429 rate_limited` はノンスを消費しません。 |
| Workspace の SSH 設定 | あらゆる転送を拒否（TCP、Unix ソケット、エージェント、X11）。公開鍵のみ、Agent 自身のユーザーのみ。接続あたり 10 セッション |

## 監査アクション

`tenant.ssh` を除くすべてのアクションで、対象は端末です。実行者はメンバーですが、テナントのスイッチ、メンバーの削除、再提示されたコードによる失効は、システムが書き込みます。拒否のすべてが監査されるわけではなく、表にあるものだけです。認証情報とストリームの内容は記録されません。

| アクション | 書き込まれるとき | 詳細 |
|---|---|---|
| `tenant.ssh` | テナントのスイッチが保存されたとき | `enabled=true` または `enabled=false` |
| `ssh.device.register` | ヘルパーが承認コードを引き換えたとき（「許可する」を押したときではありません） | 鍵の指紋 |
| `ssh.device.revoke` | ログアウト、テナントのスイッチの無効化、メンバーの削除、再提示された承認コードで端末が失効したとき | 理由とメンバーシップ |
| `ssh.stream.open` | ストリームが受け付けられたとき | `workspace <id> from <address>`（ワークスペースが出るのは open と close だけです） |
| `ssh.stream.close` | ストリームが終わったとき | `workspace <id> after <duration>: <reason>` |
| `ssh.stream.deny` | スイッチ、メンバーシップ、規則、保留中のホストキーのいずれかでストリームが拒否されたとき | `refused: <reason>`、または `host key changed: held until approved` |
| `ssh.hostkey.deny` | ホストキーの参照が拒否されたとき | `refused: <reason>` |

## 環境変数

| 変数 | 場所 | 意味 |
|---|---|---|
| `AF_SSH` | Control Plane | ちょうど `1` で、サインイン、端末、中継、テナントのスイッチを提供します。`https` の `PUBLIC_BASE_URL` が必要で、満たさないと何も提供せず、Control Plane が理由をログに出します。ECS では `30-ingress` スタックの `Ssh` パラメーターです（`Ssh=on`、[Workspace SSH を有効にする](../operate/aws-ecs/options.ja.md#workspace-ssh-を有効にする)）。Compose と Kubernetes では `.env.example` と `cp.env` にコメントアウトされた行があり、ネイティブランチャーは値をそのまま渡します。 |
| `AF_SSH_HELPER_MIN` | Control Plane | 受け付けるヘルパーの最低バージョンです。通常は未設定で、何も拒否されません。 |
| `AF_SSH_HELPER_LATEST` | Control Plane | 最新のヘルパーのバージョンで、案内として伝えます。拒否はしません。 |
| `AF_MEMBER_ORIGIN_KEY_VERSION` | Control Plane | メンバー発信の署名鍵のバージョンです。`0` で署名が無効になり、SSH はすべてのストリームを拒否します。未設定なら `1` です。 |
| `AF_WS_SSH`、`AF_WS_INCARNATION` | ワークスペース | Control Plane が、起動する各ワークスペースに、どのランタイムでも設定します。`AF_WS_SSH=1` で Agent が SSH エンドポイントを提供します。設定しないでください。 |
| `AF_WS_SSHD`、`AF_WS_SSH_DIR` | ワークスペース | `sshd` のバイナリと状態フォルダーの Agent のデフォルトです。設定しないでください。 |
| `AF_SSH_HELPER_UPDATE_URL` | メンバーのパソコン | 組み込みのチャンネルの代わりに `update` が読む `manifest.json` の HTTPS アドレスです。 |
| `AF_SSH_HELPER_CHANNEL`、`AF_SSH_HELPER_FILES`、`AF_SSH_HELPER_DIR`、`AF_SSH_HELPER_ALLOW_PRERELEASE`、`AF_SSH_HELPER_ALLOW_DOWNGRADE`、`AF_SSH_HELPER_ADD_TO_PATH` | メンバーのパソコン | インストーラーが読みます。マニフェストとファイルの場所、インストール先、リリース候補や古いバージョンを受け入れるか、Windows で `PATH` に追加するかを指定します。 |

`AF_SSH_HELPER_MIN` と `AF_SSH_HELPER_LATEST` は、ECS スタックやネイティブランチャーのパラメーターではありません。当面は Control Plane の通常の変数で、Compose の `.env` と Kubernetes の `cp.env` が Control Plane に渡します（#6564 で追跡）。

## 未実装

- Console には端末の一覧がなく、1 台ずつの失効もありません。ルートはあります。`GET /api/ssh/devices` は、サインインしているメンバー自身の端末（ID、名前、OS、ヘルパーのバージョン、指紋、作成、最後の使用、最後のアドレス、2 つの期限、`revoked` フラグ）を `{"devices":[…]}` で返します。`DELETE /api/ssh/devices/{id}` は `204` を返し、メンバー自身の失効済みの端末でも `204` です。不明な端末や他人の端末は `404` です。Console の画面は #6546 と #6578 で追跡しています。
- 保留中のワークスペースのホストキーを承認またはローテーションする Console の操作と、アイドル停止を防ぐ上限の表示ラベルはありません（#6579）。
- ヘルパーのリリースは、ヘルパーの最初のタグ付きリリースに依存します（#6561）。
- ポートフォワードと VS Code Remote - SSH はステージ 2 です。
