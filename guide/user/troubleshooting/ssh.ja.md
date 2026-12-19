---
audience: "ワークスペースへの SSH 接続、または設定の手順が失敗するメンバー"
source_of_truth: "`af-ssh-helper` と `ssh` が表示するメッセージ、および Console の Workspace SSH の設定"
---

# 失敗する Workspace SSH の接続を直す

[English](ssh.md) | 日本語

出力の中から該当する行を探し、横に読んで原因と対処を確認してください。`ssh` 自身は、接続が閉じたことしか表示しません。理由は、その直前に出る `af-ssh-helper:` の行にあります。設定の手順は、[SSH でワークスペースに接続する](../workspace/ssh.ja.md)にあります。

## サインイン

| 表示 | 原因 | 対処 |
|---|---|---|
| `not signed in; run: af-ssh-helper login <https://your-agent-fleet>` | このコンピューターに端末がないか、サインアウト済みです。 | 自分のアドレスで `af-ssh-helper login https://af.example.com` を実行します。 |
| `already signed in to … ; run: af-ssh-helper logout … (or logout --local) first` | このアドレスの端末がすでにあります。 | そのまま使うか、先に `af-ssh-helper logout` でサインアウトします。 |
| `"…" is not an Agent Fleet address` または `http:// is only allowed to this machine; use https://` | アドレスが、Agent Fleet の `https://` だけのアドレスではありません。 | `https://af.example.com` のように、パスのないオリジンだけを指定します。 |
| `Could not open a browser (…). Open this address on this machine, within a few minutes:` | ヘルパーが起動できるブラウザーがありません。 | 表示されたアドレスを、同じコンピューターのブラウザーで開きます。 |
| 承認ページの `Cannot allow this`（SSH がテナントで有効でないか、接続元から使えない）の表示 | テナント管理者が Workspace SSH を有効にしていないか、テナントの接続元やサインイン方法の規則で、いまの場所が拒否されています。 | テナント管理者に確認します（[テナントで Workspace SSH を許可する](../../admin/access/workspace-ssh.ja.md)）。 |
| 承認ページの `This page cannot be used` の表示 | ページの期限が切れたか、すでに使われています。 | もう一度 `af-ssh-helper login` を実行します。 |
| `timed out waiting for the approval; run login again` | 5 分以内に「Allow」を押さなかったためです。 | `login` をもう一度実行し、すぐに「Allow」を押します。 |
| `the approval was not accepted (it lives 30 seconds and works once); run login again` | 承認のあとに発行されるコードが、期限切れか使用済みです。 | `login` をもう一度実行します。 |
| 承認ページの `af-ssh-helper is too old`、または `this helper (…) is older than the server accepts` の表示 | Agent Fleet が、このバージョンのヘルパーをもう受け付けません。 | `af-ssh-helper update` を実行してから、もう一度試します。 |
| 「expired or not yet valid」などの証明書のメッセージを伴う `cannot reach https://… : …` | コンピューターの時計が大きくずれていて、証明書を検証できません。 | コンピューターの日付と時刻を直します。 |
| それ以外の `cannot reach https://… : …` | ネットワークがないか、プロキシやファイアウォールがアドレスを遮断しています。 | このコンピューターから Console を開けるか確認します。接続自体には、システムのプロキシ設定（`HTTPS_PROXY`）が使われます。 |

## ホストキーの固定

| 表示 | 原因 | 対処 |
|---|---|---|
| `Next: start your Workspace once if it has never run, then run: af-ssh-helper trust …` | ワークスペースのホストキーがまだ記録されていません。 | Console でワークスペースを起動して実行中になるまで待ち、`af-ssh-helper trust` を実行します。 |
| `the Workspace has never started, so there is no host key to pin; start it once from the Console, then run: …` | 同じ状態を `trust` が知らせています。 | ワークスペースを 1 回起動してから、もう一度 `trust` を実行します。 |
| `the Workspace's host key has changed and is held: it has to be approved in the Console … before it can be pinned` | 別の鍵が現れ、まだ承認されていません。 | 管理者に連絡します。[ホストキーが変わったとき](../workspace/ssh-devices.ja.md#ホストキーが変わったとき)を参照してください。 |
| `A different host key is already pinned.` と、`pinned:`・`offered:` の指紋 | 記録されている鍵が、固定した鍵と違います。 | 提示された指紋を管理者に確認してから、ヘルパーが表示した `trust … --replace <fingerprint>` を実行します。 |
| `no host key is pinned for …; run: af-ssh-helper trust …` | 鍵を固定する前に `ssh` を実行しました。 | `af-ssh-helper trust` を実行します。 |

## 接続

| 表示 | 原因 | 対処 |
|---|---|---|
| `the Workspace is not running; start it in the Console and try again` | ワークスペースが停止しているか、デプロイメントで SSH が有効になる前から起動していました。 | Console で起動します。すでに動いているなら、いったん停止してから起動し直します。 |
| `connect: not allowed (Workspace SSH is off for your tenant, or your network or sign-in provider is not permitted)` | テナントのスイッチが無効か、テナントから削除されたか、テナントの接続元の制限が接続元のアドレスを拒否しています。 | テナント管理者に確認します。VPN を使っている場合は、許可されたネットワークから試します。 |
| `connect: the server does not accept this device (revoked, expired, or the clock is far off); run: af-ssh-helper logout --local, then login again` | 端末が失効した（自分でサインアウトした、管理者が SSH を無効にした、テナントから削除された）か、期限が切れました（30 日間未使用、またはサインインから 90 日）。時計が大きくずれている場合も同じ表示になりますが、ヘルパーは 1 回だけ自動で補正します。 | `af-ssh-helper logout --local` を実行してから、`af-ssh-helper login` を実行します。そこで承認ページに `Cannot allow this` と出たら、テナントで Workspace SSH が無効です。 |
| `connect: this Agent Fleet does not serve Workspace SSH` | アドレスは正しいものの、デプロイメントで SSH が無効です。 | デプロイメント管理者に確認します。 |
| `the Workspace's host key changed and is held; an administrator has to approve it in the Console` | ワークスペースが、記録されている鍵と違う鍵を示しました。 | 管理者に連絡します。 |
| `connect: the server answered 503 workspace_unavailable` | ワークスペースが起動中か、その SSH エンドポイントが応答していません。 | 1 分ほど待ってから、もう一度試します。続くようなら、ワークスペースを再起動します。 |
| `connect: the server answered 503 unavailable` | Agent Fleet が、必要な情報を読み出せませんでした。 | しばらくしてからもう一度試します。続くようなら、デプロイメント管理者に伝えます。 |
| `connect: too many requests; wait a moment and try again` | 端末の接続がすでに 8 本開いているか、短時間にリクエストを送りすぎました。 | 使っていない接続を閉じ、少し待ってからもう一度試します。 |
| `this helper (…) is older than the server accepts (minimum …, latest …); run: af-ssh-helper update` | ヘルパーが、Agent Fleet が求める最低バージョンより古いです。 | `af-ssh-helper update` を実行します。 |
| `refusing to use the device key: …` | 鍵ファイルが壊れているか、ほかのユーザーが読める状態です。 | `af-ssh-helper logout --local` を実行して、サインインし直します。 |
| `ssh` の `WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED!` または `Host key verification failed.` の表示 | ワークスペースが、固定した鍵と違う鍵を示しました。 | [ホストキーが変わったとき](../workspace/ssh-devices.ja.md#ホストキーが変わったとき)に従います。`known_hosts` を編集して受け入れてはいけません。 |
| `af-workspace` のブロックに対する、`ssh` の `Bad configuration option: knownhostscommand` の表示 | OpenSSH が 8.5 より古いです。 | OpenSSH 8.5 以降を入れます。それまでは、そのファイルを読むすべてのホストで ssh が失敗します。 |
| `connection lost: nothing received from the server for too long` | ネットワークが 90 秒間途切れたか、止まりました。 | もう一度接続します。 |
| 開いていた接続の突然の終了 | ワークスペースが停止した、自分や管理者が端末を失効させた、またはテナントのスイッチが無効になりました。失効後、接続は 60 秒以内に閉じます。 | ワークスペースを起動するか、サインインし直します。 |

## `af-workspace` のエントリ

| 表示 | 原因 | 対処 |
|---|---|---|
| `not writing without confirmation; run it in a terminal, or add --yes` | 確認を尋ねるターミナルがない状態で `config --write` を実行しました。 | ターミナルで実行するか、`--yes` を付けます。 |
| `--name must be a plain host alias (letters, digits, . _ -)` | 名前に使えない文字が含まれています。 | 文字・数字・`.`・`_`・`-` だけの名前にします。 |
| `Could not confirm the revocation: …` に続く `The device was NOT confirmed revoked` | `logout` が Agent Fleet に届きませんでした。 | オンラインのときにもう一度試します。それでも鍵を削除するには `af-ssh-helper logout --local` を実行します。鍵がコピーされた可能性があるときは、テナント管理者に Workspace SSH をいったん無効にして有効に戻してもらいます。テナントのすべての端末が失効します。 |
