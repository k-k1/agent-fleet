---
audience: "ワークスペースへの SSH 接続、または設定の手順が失敗するメンバー"
source_of_truth: "`af-ssh-helper` と `ssh` が表示するメッセージ、および Console の Workspace SSH の設定"
---

# 失敗する Workspace SSH の接続を直す

[English](ssh.md) | 日本語

出力の中から該当する行を探し、横に読んで原因と対処を確認してください。`ssh` 自身は、接続が閉じたことしか表示しません。理由は、その直前に出る `af-ssh-helper:` の行にあります。拒否の表示は、よくある状態（401、403、404、429）では文になり、それ以外は HTTP ステータスと、本文にあった既知のエラーコードです。設定の手順は、[SSH でワークスペースに接続する](../workspace/ssh.ja.md)にあります。

## サインイン

| 表示 | 原因 | 対処 |
|---|---|---|
| `not signed in; run: af-ssh-helper login <https://your-agent-fleet>` | このパソコンが端末として登録されていないか、サインアウト済みです。 | 自分のアドレスで `af-ssh-helper login https://af.example.com` を実行します。`login` と `connect` には、いつもアドレスが必要です。 |
| `already signed in to … ; run: af-ssh-helper logout … (or logout --local) first` | このパソコンに、このアドレスの端末の記録が残っています。サーバー側で終了していても（期限切れや失効）、記録は残ります。 | まだ使えるなら、そのまま使います。そうでなければ `af-ssh-helper logout <アドレス>` でサインアウトします。サーバーがその端末をもう受け付けないときは `logout --local <アドレス>` を使い、そのあと `login <アドレス>` を実行します。 |
| `already signed in to … ; run: af-ssh-helper logout … (or logout --local) first` に続いて `To add another tenant, name it: af-ssh-helper login … --tenant <slug>` | このパソコンにそのアドレスの端末があり、どのテナントにするかを指定していません。 | 別のテナントを追加するときは、表示されたコマンドをそのテナントの slug で実行します。端末を作り直すときは、先にサインアウトします。 |
| `already signed in to … as tenant … ; run: af-ssh-helper logout … --tenant … first` | このパソコンに、そのテナントの端末がすでにあります。 | その端末を使うか、先にサインアウトします。 |
| `This Agent Fleet does not support --tenant` | サーバーがヘルパーより古く、端末のテナントを答えません。 | 管理者に Agent Fleet の更新を頼みます。それまでは、アドレスごとに端末は 1 台です。 |
| `another sign-in to … finished while the approval was open; nothing was registered`、または `… was reset while the approval was open (uninstall); nothing was registered` | 承認ページを開いている間に、同じアドレスへの別の `login` が終わったか、`uninstall` が実行されました。承認した端末は保存されず、再び失効されます。 | もう一度 `login` を実行します。別のテナントなら `--tenant <slug>` を付けます。 |
| `the approval was for tenant …, not …; the new device was removed` | `--tenant` で指定したのとは別のテナントで、承認ページを承認しました。 | `login --tenant <slug>` をやり直し、そのテナントを承認します。 |
| `"…" is not an Agent Fleet address` または `http:// is only allowed to this machine; use https://` | アドレスが、Agent Fleet の `https://` だけのアドレスではありません。 | `https://af.example.com` のように、パスのないオリジンだけを指定します。 |
| `Could not open a browser (…).` | ヘルパーがブラウザーを起動できませんでした。承認ページのアドレスは、毎回の実行と同じく表示されています。 | 表示されたアドレスを、5 分以内に、同じパソコンのブラウザーで開きます。 |
| 承認ページの `Cannot allow this`（日本語表示では「許可できません」。SSH がテナントで有効でないか、接続元から使えない）の表示 | テナント管理者が Workspace SSH を有効にしていないか、テナントの接続元の制限またはサインイン方法の規則が、そのアドレスまたはサインインに使った方法を拒否しています。 | テナント管理者に連絡します。 |
| 承認ページの `This page cannot be used`（日本語表示では「この画面は使えません」）の表示 | ページの期限が切れたか、すでに使われています。 | もう一度 `af-ssh-helper login` を実行します。 |
| 「Allow」を押したあとの、`http://127.0.0.1:<port>/callback?code=…` でのブラウザーの「Unable to connect」（接続できません）の表示 | そのアドレスで待っているヘルパーが、リモートのシェル、コンテナー、クラウド上のデスクトップなど、別のマシンで動いています。承認は `login` を実行したマシンの `127.0.0.1` にだけ戻る仕様です。コードがヘルパーに渡っていないので、端末は登録されません。 | 手元のパソコンで `login` を実行します。リモートのシェルしかないときは、手元のパソコンから `ssh -L 127.0.0.1:<port>:127.0.0.1:<port> <user>@<remote host>` でポートを転送し、自分のブラウザーで承認します（自分だけがログインするリモートのマシンに限ります）（[リモートのシェルからサインインする](../workspace/ssh.ja.md#リモートのシェルからサインインする)）。5 分が過ぎていたら、先に `login` をやり直します。やり直すとポートが変わります。 |
| `timed out waiting for the approval; run login again` | ヘルパーが 5 分以内に承認を受け取れませんでした。「Allow」を押さなかった、ブラウザーが開かず、表示されたアドレスも開かれなかった（たとえばデスクトップのない Linux のパソコンや、リモートのシェル）、ブラウザーが別のパソコンにある、またはローカルのポートが何かに遮られている、のいずれかです。端末は登録されていません。 | ブラウザーのあるパソコンのデスクトップ上のターミナル（リモートのシェルではないもの）から `login` をやり直します。ページが開かなければ表示されたアドレスをそこで開き、すぐに「Allow」を押します。リモートのシェルでは、上の行を見てください。 |
| `the approval was not accepted (it lives 30 seconds and works once); run login again` | 承認のあとに発行されるコードが、期限切れか使用済みです。 | `login` をもう一度実行します。 |
| 承認ページの `af-ssh-helper is too old`（日本語表示では「af-ssh-helper が古すぎます」）、または `this helper (…) is older than the server accepts` の表示 | Agent Fleet が、このバージョンのヘルパーをもう受け付けません。 | `af-ssh-helper update` を実行してから、もう一度試します。 |
| 「expired or not yet valid」などの証明書のメッセージを伴う `cannot reach https://… : …` | パソコンの時計が大きくずれていて、証明書を検証できません。 | パソコンの日付と時刻を直します。 |
| それ以外の `cannot reach https://… : …` | ネットワークがないか、プロキシやファイアウォールがアドレスを遮断しています。 | このパソコンから Console を開けるか確認します。接続自体には、システムのプロキシ設定（`HTTPS_PROXY`）が使われます。 |

## 端末を選ぶ

| 表示 | 原因 | 対処 |
|---|---|---|
| `Several devices match:` と番号付きの一覧。ターミナルがないときは、同じ候補が `<アドレス> --tenant <slug>` の行で表示され、終了コードは 2 | このパソコンに端末が複数あり、コマンドでどれかを指定していません。何も変更していません。 | `--tenant <slug>`（記録のない鍵は `--fingerprint <fp>`）で指定します。ターミナルでは番号で答えます。空のまま Enter か `q` で取り消します。 |
| `no device on this computer is signed in as tenant …`（終了コード 3） | その slug の端末は、このパソコンにありません。一覧に出るのは、このパソコンの端末だけです。 | ヘルパーが表示する一覧で slug を確かめるか、`login --tenant` でサインインします。 |
| `changed while you were choosing; run it again`、または `the device changed while it was being checked; run the command again` | 一覧を出してから操作するまでの間に、別のヘルパーのコマンドが同じ端末を変更しました。 | コマンドをもう一度実行します。 |
| `the server says this device belongs to another membership than the one it was signed in under; nothing was changed`（`login` と `trust` は終了コード 1 で終わります） | Agent Fleet が、承認されたものとは別のメンバーシップをこの端末のものだと答えました。何も固定せず、ラベルも付けていません。`login` が登録した端末は残ります。 | 手でホストキーを固定してはいけません。管理者にデプロイメントの確認を頼み、`af-ssh-helper logout <アドレス> --tenant <slug>` でサインアウトして、サインインし直します。 |
| `connect` が終了コード 3 で終わり、`the alias has no owner line for this device; run: af-ssh-helper trust …`（または `the address has no claim for this device yet`）と表示されます | 端末は保存されていますが、固定したホストキーがその端末のものだと確かめられません。ヘルパーの `known_hosts` に所有者の行がないためです。途中で止まったサインインや、古いヘルパーが残した固定が原因です。 | `af-ssh-helper trust <アドレス> [--tenant <slug>]` を実行します。固定済みと違う鍵が表示されたら、[ホストキーが変わったとき](../workspace/ssh-devices.ja.md#ホストキーが変わったとき)と同じように確かめてから、`trust --replace` を使います。 |
| `a device without a label next to a claim for another device (made by an older helper); log out of it`、または `this device is not the one the address's claim names; log out of it` | 別のテナントがアドレスの記録を取った後に、古いヘルパーが作った端末で、隔離されています。使われることはありません。 | `af-ssh-helper logout <アドレス>` で、このパソコンから削除します。 |

## Windows へのインストール

| 表示 | 原因 | 対処 |
|---|---|---|
| `af-ssh-helper version` が `Program 'af-ssh-helper.exe' failed to run: Access is denied` で失敗します。またはインストーラーが `the file was installed but could not be started` と表示して終わります。Windows セキュリティの保護の履歴には、「Use advanced protection against ransomware」ルールによる `powershell.exe` のブロックが記録され、対象の項目は `%LOCALAPPDATA%\af-ssh-helper\bin` の `af-ssh-helper.exe` です（Windows が日本語表示のときは、ルール名も日本語で表示されます）。 | この攻撃面の縮小（ASR）ルールは、実績の確立していない実行ファイルをブロックします。ヘルパーにはまだ Windows のコード署名証明書（Authenticode）による署名がなく、公開したばかりのファイルには利用実績もないため、新しいバージョンは毎回、実績ができるまでブロックされる可能性があります。インストーラーは、検証済みのファイルを書き込み、そのまま残しています。 | 自分で管理しているパソコンでは、インストール先のフォルダ（`%LOCALAPPDATA%\af-ssh-helper\bin`、または自分で指定したフォルダ）を除外に追加します。Windows セキュリティの「ウイルスと脅威の防止」→「設定の管理」→「除外」で、フォルダを追加してください。管理者権限の PowerShell で次を実行する方法もあります。こちらは Windows 11 のパソコンで確認した形です。`Add-MpPreference -AttackSurfaceReductionOnlyExclusions "$env:LOCALAPPDATA\af-ssh-helper\bin"`。そのあと `af-ssh-helper version` をもう一度実行すると、バージョンの行が表示されるはずです。組織が管理しているパソコン（Microsoft Entra、Intune）では、パソコン側で設定した除外が組織のポリシーで上書きされることがあります。ポリシーの ASR の除外にフォルダを追加するよう、管理者に依頼してください（[ヘルパーをブロックする Windows パソコン](../../admin/access/workspace-ssh.ja.md#ヘルパーをブロックする-windows-パソコン)）。Windows 版のヘルパーの署名はまだ行っていないため、除外が唯一の対処です。 |

## ホストキーの固定

| 表示 | 原因 | 対処 |
|---|---|---|
| `Next: start your Workspace once if it has never run, then run: af-ssh-helper trust …` | `login` が鍵を固定できませんでした。ワークスペースが一度も起動していない、鍵が承認待ちで保留されている、または一時的に取得に失敗した、のいずれかです。 | `af-ssh-helper trust <アドレス>` を実行し、その答えに従います（ワークスペースを一度起動する、Console で鍵を承認する、もう一度実行する）。 |
| `the Workspace has never started, so there is no host key to pin; start it once from the Console, then run: …` | 同じ状態を `trust` が知らせています。 | ワークスペースを 1 回起動してから、もう一度 `trust` を実行します。 |
| `The Workspace is still starting and its host key is being checked; waiting up to 30 seconds.`、その後に `the Workspace is still starting and its host key is being checked; wait a little, then run: af-ssh-helper trust …`| ワークスペースが起動したばかりで、Agent Fleet がまだホストキーを確認していません。`trust`（と `login` の最後の固定）は、合計で最長 30 秒、待ってから問い合わせ直します。それでも確認できないと、`trust` は終了コード 3 で終わります。`login` はサインイン自体が完了しているので終了コード 0 で終わり、同じ行を表示します。 | 1 分ほど待ってから、もう一度 `af-ssh-helper trust <アドレス>` を実行します。 |
| `the Workspace's host key has changed and is held: it has to be approved in the Console … before it can be pinned` | 別の鍵が現れ、まだ承認していません。 | 設定 → 外部からのアクセス → Workspace SSH で新しい鍵を確認し、承認します。[ホストキーが変わったとき](../workspace/ssh-devices.ja.md#ホストキーが変わったとき)を参照してください。 |
| `A different host key is already pinned.` と、`pinned:`・`offered:` の指紋 | 記録されている鍵が、固定した鍵と違います。 | 提示された指紋を、設定 → 外部からのアクセス → Workspace SSH に表示される指紋と見比べてから、ヘルパーが表示した `trust … --replace <fingerprint>` を実行します。 |
| `no host key is pinned for …; run: af-ssh-helper trust …` | 鍵を固定する前に `ssh` を実行しました。 | `af-ssh-helper trust` を実行します。 |

## 接続

| 表示 | 原因 | 対処 |
|---|---|---|
| `the Workspace is not running; start it in the Console and try again` | ワークスペースが停止しているか、デプロイメントで SSH が有効になる前から起動していました。 | Console で起動します。すでに動いているなら、いったん停止してから起動し直します。 |
| `connect: not allowed (Workspace SSH is off for your tenant, or your network or sign-in provider is not permitted)` | テナントのスイッチが無効か、テナントから削除されたか、テナントの接続元の制限がそのアドレスを拒否しています（メッセージにはサインイン方法も出ますが、接続が確認するのはアドレスだけです）。 | テナント管理者に連絡します。VPN を使っているなら、許可されたネットワークから試します。 |
| `connect: the server does not accept this device (revoked, expired, or the clock is far off); run: af-ssh-helper logout --local, then login again` | 端末が失効した（自分でサインアウトした、管理者が Workspace SSH を無効にした、メンバーから削除された）か、期限が切れました（30 日間未使用、またはサインインから 90 日）。パソコンの時計が大きくずれている場合も同じ表示になりますが、ヘルパーは 1 回だけ自分で補正します。 | まずパソコンの日付と時刻を確認して、もう一度試します。時計の問題で鍵を削除すると、まだ有効な端末を捨てることになります。時計が合っているなら、`af-ssh-helper logout <アドレス>` を実行します。`logout` も `the server does not accept this device` と答えたら、時刻とアドレスをもう一度確認して、もう一度試してください。サーバーがリクエストを検証できないときも同じ答えになるため、端末がなくなった証拠にはなりません。それでも拒否され、サインインし直すつもりのときだけ、`logout --local <アドレス>` を使います。サーバー側の端末は有効のままかもしれません。`logout` のほかの失敗（古すぎる、リクエストが多すぎる、サーバーのエラー）では、先に更新する、待つ、やり直す、のいずれかにしてください。`--local` は鍵を削除するだけで、サーバーに有効な端末が残るからです。そのあとで `af-ssh-helper login <アドレス>` を実行します。承認ページに `Cannot allow this` と出たら、テナントのスイッチ、接続元の制限、またはサインイン方法の規則が自分を拒否しています。 |
| `connect: this Agent Fleet does not serve Workspace SSH` | アドレスは正しいものの、デプロイメントで SSH が無効です。 | デプロイメント管理者に確認します。 |
| `the Workspace's host key changed and is held; an administrator has to approve it in the Console` | ワークスペースが、記録されている鍵と違う鍵を示しました。 | 管理者に連絡します。 |
| `connect: the server answered 503 workspace_unavailable`、または `connect: the server answered 502` | ワークスペースが起動中か、その SSH エンドポイントが応答していません。プレーンな `502` は、Agent Fleet がワークスペースにまったく接続できなかったことを表します。 | 1 分ほど待ってから、もう一度試します。続くようなら、ワークスペースを再起動します。 |
| `connect: the server answered 503 unavailable` | Agent Fleet が、必要な情報を読み出せませんでした。 | しばらくしてからもう一度試します。続くようなら、デプロイメント管理者に伝えます。 |
| `connect: too many requests; wait a moment and try again` | 端末の接続が、同じ Control Plane のインスタンスにすでに 8 本開いているか、短時間にリクエストを送りすぎました。 | 使っていない接続を閉じ、少し待ってからもう一度試します。 |
| `this helper (…) is older than the server accepts (minimum …, latest …); run: af-ssh-helper update` | ヘルパーが、Agent Fleet が求める最低バージョンより古いです。 | `af-ssh-helper update` を実行します。 |
| `cannot fetch the release manifest: …`、`cannot fetch the manifest signature: …`、`cannot download the update: …` のあとに、`the release host closed the connection`、`the release host did not answer in time`、`the release host answered 503`（ほかの 408・429・5xx のこともあります）、`(4 attempts); running update again usually works` と続く表示（2 行目に `details: …` が付くこともあります） | `update` が、ヘルパーのリリースを置いているサーバー（デプロイでミラーしていなければ GitHub）に、2 秒、4 秒、6 秒の間隔をあけて 4 回つなぎましたが、どれも失敗しました。接続を切られたか、時間切れになったか、サーバーが「あとでもう一度」と答えたためです。2 行目は、システムが返した内容で、アドレスは省いてあります。パソコンの中は何も変わっていません。ダウンロードしたファイルは全部そろってから確認し、やり直すときは最初からやり直します。 | `af-ssh-helper update` をもう一度実行してください。多くの場合はうまくいきます。何度やっても失敗するときは、このパソコンから `https://github.com` を開けるか、プロキシやファイアウォールが接続を切っていないかを確かめます。`the update server answered 404` のような答えは、やり直しても変わらないので再試行しません。チャンネルのアドレス（`AF_SSH_HELPER_UPDATE_URL`）を確かめてください。署名やチェックサムについてのメッセージも、再試行しません。 |
| `refusing to use the device key: …` | 鍵ファイルが壊れているか、ほかのユーザーが読める状態です。 | `af-ssh-helper logout --local` を実行して、サインインし直します。 |
| Windows での、`ssh` の `Load key "…": invalid format` と、それに続く `Permission denied (publickey)` の表示 | ヘルパー 0.1.0 は、端末の鍵を、Windows 標準の OpenSSH が読めない形式（PKCS #8）で保存していました。ヘルパー 0.1.1 は OpenSSH 自身の形式で保存し、0.1.0 が作った鍵ファイルも、最初に使うときに同じ鍵のまま変換します。端末の登録はそのまま残ります。 | `af-ssh-helper update` を実行してから、もう一度 `ssh` を実行します。`ssh` は鍵を読む前にヘルパーを起動し、新しいヘルパーは鍵を読み込むとき（`connect`、`trust`、`logout`、`uninstall`）に最初の 1 回だけファイルを変換するので、サインインし直す必要はありません。接続が同時に何本も始まると、そのうちの 1 本が古いファイルを読んで同じエラーを出すことがあります。少し待ってから、もう一度 `ssh` を実行してください。`logout --local` は鍵を削除するだけで、変換はしません。変換したあとで、ヘルパー 0.1.0 に戻してはいけません。0.1.0 は変換後の鍵を読めず、その `logout` も実行できません。戻したいときは、先に新しいヘルパーでサインアウトします（`af-ssh-helper logout <アドレス>`）。すでに戻してしまったときは、Console で端末を失効させ（設定 → 外部からのアクセス → Workspace SSH の「**SSH 接続用の端末**」で「**失効**」）、`af-ssh-helper logout --local <アドレス>` でパソコン側の記録を消してから、サインインし直します。 |
| `af-ssh-helper: could not convert the device key to the OpenSSH format; the old file is left as it was: …` | ヘルパーが古い鍵ファイルを置き換えられませんでした。ほかのプログラムがファイルを開いたまま、ファイルが読み取り専用、フォルダーに書き込めない、または鍵のほかにも内容がある（前後の文字列、別のブロック）可能性があります。古いファイルはそのまま残り、ヘルパー自身は引き続き使えますが、Windows の `ssh` は読めません。 | ファイルを開いているプログラムを閉じて、もう一度試します。それでも失敗するときは、`af-ssh-helper logout --local` を実行して、サインインし直します。`af-ssh-helper: the device key was converted to the OpenSSH format, but its folder could not be flushed to disk: …` の行は、変換は済んでいて、電源断のあとに残るかどうかだけが未確認という意味です。対処は不要です。 |
| `ssh` の `WARNING: REMOTE HOST IDENTIFICATION HAS CHANGED!` または `Host key verification failed.` の表示 | ワークスペースが、固定した鍵と違う鍵を示しました。 | [ホストキーが変わったとき](../workspace/ssh-devices.ja.md#ホストキーが変わったとき)に従います。`known_hosts` を編集して受け入れてはいけません。 |
| `af-workspace` のブロックに対する、`ssh` の `Bad configuration option: knownhostscommand` の表示 | OpenSSH が 8.5 より古いです。 | OpenSSH 8.5 以降を入れます。それまでは、そのファイルを読むすべてのホストで ssh が失敗します。 |
| `connection lost: nothing received from the server for too long` | ネットワークが 90 秒間途切れたか、止まりました。 | もう一度接続します。 |
| 開いていた接続の突然の終了 | ワークスペースが停止した、自分や管理者が端末を失効させた、またはテナントのスイッチが無効になりました。失効後、接続は 60 秒以内に閉じます。 | ワークスペースを起動するか、サインインし直します。 |

## `af-workspace` のエントリ

| 表示 | 原因 | 対処 |
|---|---|---|
| `not writing without confirmation; run it in a terminal, or add --yes` | 確認を尋ねるターミナルがない状態で `config --write` を実行しました。 | ターミナルで実行するか、`--yes` を付けます。 |
| `--name must be a plain host alias (letters, digits, . _ -)` | 名前に使えない文字が含まれています。 | 文字・数字・`.`・`_`・`-` だけの名前にします。 |
| `Could not confirm the revocation: …` に続く `The device was NOT confirmed revoked` | `logout` が確認を得られませんでした。`Could not confirm the revocation:` の後ろの文が理由を示します（接続できない、サーバーのエラー、`too many requests`、`older than the server accepts` など）。メッセージは Console の端末の一覧を案内しています。 | その文のとおりに直し（オンラインにする、待つ、`af-ssh-helper update` を実行する）、`logout` をやり直します。できないとき、またはパソコンを紛失したときは、設定 → 外部からのアクセス → Workspace SSH の「**SSH 接続用の端末**」で「**失効**」を押して失効させます（[Console で端末を失効させる](../workspace/ssh-devices.ja.md#console-で端末を失効させる)）。`af-ssh-helper logout --local` は、手元にあるパソコンの鍵を削除するためだけに使います。サーバー側の端末は有効のまま残ります。テナントのすべての端末を一度に終了するには、テナント管理者が Workspace SSH を無効にします（[テナントで Workspace SSH を許可する](../../admin/access/workspace-ssh.ja.md#無効にする)）。 |
