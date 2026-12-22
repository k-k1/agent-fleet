---
audience: "ワークスペースへの SSH 接続に使うプログラム `af-ssh-helper` を使うメンバー、管理者、スクリプト"
source_of_truth: "`af-ssh-helper` 自体（`ssh-helper/`）。引数なしで実行すると使い方が表示されます"
---

# SSH ヘルパーリファレンス

[English](ssh-helper.md) | 日本語

`af-ssh-helper` は、メンバー自身のパソコンで動きます。メンバーをサインインさせ、端末の鍵とワークスペースのホストキーを保管し、SSH のバイト列を Control Plane 経由で運ぶ OpenSSH の `ProxyCommand` になります。SSH そのものは実装しません。使い方は[SSH でワークスペースに接続する](../user/workspace/ssh.ja.md)に、ワイヤの契約は [Workspace SSH リファレンス](workspace-ssh.ja.md)にあります。

## コマンド

`origin` は、`https://af.example.com` のような Agent Fleet のアドレスで、パスのないオリジンです。受け付けるのは `https` だけで、`http` は `127.0.0.1` のようなループバックの IP アドレスに限ります（`localhost` という名前は拒否されます）。`login` と `connect` には、いつも必要です。`trust`、`config`、`logout` は、パソコンに端末がちょうど 1 台あるあいだは省略できます。複数のデプロイメントやテナントにサインインしているおそれがあるときは、明示してください。`slug` はテナントの slug（小文字の英数字とハイフン、40 文字まで）で、サインインアドレス `/login/<slug>` にある名前です。パソコンには、アドレスのテナントごとに端末が 1 台あります。

| コマンド | 動作 |
|---|---|
| `login <origin> [--tenant <slug>]` | 鍵を作り、ブラウザーで承認ページを開きます。そのページのアドレスは毎回 1 回表示します（ブラウザーを起動できても、画面のないシェルなどでは何も表示されないことがあります。承認は `127.0.0.1` に戻ってくるので、ページは同じパソコンで開く必要があります）。ループバックのポートで 1 回限りのコードを受け取って端末を登録します。Agent Fleet がすでにホストキーを記録していれば、それも固定します。最初に固定する鍵は Agent Fleet の HTTPS の応答から受け取り、すでにある固定を `login` が変えることはありません。ブラウザーが承認を送り返すのを、「許可する」を押したかどうかにかかわらず、最大 5 分待ちます。環境に `SSH_CONNECTION` か `SSH_TTY` が設定されているときは、リモートのシェルで動いていることと、手元のパソコンで実行する `ssh -L 127.0.0.1:<port>:127.0.0.1:<port> <user>@<this host>` のコマンドも表示します（[リモートのシェルからサインインする](../user/workspace/ssh.ja.md#リモートのシェルからサインインする)）。そのオリジン（`--tenant` があればそのテナントも）の端末がパソコンに残っているあいだは、サーバー側で期限が切れていても拒否されます。`--tenant` なしのときは、別のテナントの追加方法がメッセージに出ます。`--tenant` はそのテナントだけの承認ページを開き、端末のテナントを答えるサーバーが必要です。保存した端末は答えと照合し、保存できなかった端末は再び失効させます。アドレスの最初のテナントはアドレスのフォルダを使い、ほかのテナントは `tenants/` に入ります。 |
| `trust [origin] [--tenant <slug>] [--replace <fingerprint>]` | Agent Fleet にワークスペースのホストキーを尋ね、何も固定されていなければ固定します。ワークスペースが起動したばかりで、Agent Fleet がまだ鍵を確認していない間は、サーバーが示す間隔（1〜10 秒）で、リクエストのたびに署名し直しながら、リクエストの時間も含めて合計 30 秒まで待ちます。それでも確認できなければ、コード 3 で終わります。`login` の最後の固定も同じように待ち、`login` 自体はコード 0 で終わります。Ctrl-C で、待機中でもいつでも中断できます。別の鍵が固定されている場合は、両方の指紋を表示して何も変更しません。`--replace` は、提示された指紋を指定し、固定が表示されたときのままである場合に限り、固定を置き換えます。 |
| `config [origin] [--tenant <slug>] [--name <alias>] [--write [--yes]]` | OpenSSH の `Host` ブロックを表示します。`--write` は、ブロックを表示し、ターミナルで確認を求め（`--yes` で省略）、`~/.ssh/config` の先頭に書き込みます。同じ名前のブロックは置き換えます。名前のデフォルトは、アドレスの最初のテナントでは `af-workspace`、ほかのテナントでは `af-workspace-<slug>` です。別のアドレスやテナントを `ProxyCommand` で指すブロック、または読み取れないブロックを置き換えるときは、先に警告します。`--yes` でも書き込みます。 |
| `connect <origin> [--tenant <slug> --membership <id>]` | `ProxyCommand` です。`config` がラベルのある端末のために書く 2 つのオプションは、署名に使う端末を指します。何かに署名する前に、ローカルのストアと照合します。オプションのないブロックは、アドレスの最初のテナントを指します。確認の質問はしません。実行するのは OpenSSH で、手で入力するものではありません。正常に動いているときは、stderr に何も出しません。ローカルの状態を読み、`known_hosts` には書き込みません。書き込むのは端末の鍵のファイルだけで、ヘルパー 0.1.0 が作った鍵を 1 回だけ変換するときに限ります（失敗したときは stderr に表示します）。ホストキーが固定されていなければ拒否します。 |
| `logout [origin] [--tenant <slug> \| --fingerprint <fp>] [--local]` | サーバーでこの端末を失効させてから、鍵を削除します。サーバーの確認が取れないときは、鍵を残して `--local` を案内します。`--local` は、サーバーに尋ねずに鍵を削除します。 `--fingerprint` は鍵で端末を指します。端末の記録がない鍵（途中で止まったサインイン）は、サーバーに問い合わせずに削除します。有効な記録がある隔離された端末は、ほかの端末と同じく、先にサーバーで失効させ、確認できたときだけ削除します。壊れた記録は `--local` のときだけ削除します。同じ指紋のフォルダが 2 つあるときは、自動では何も削除しません。テナントのフォルダ、`slot.json`、固定、所有者の行、アドレスの要求（claim）は残ります。 |
| `update [--check]` | プログラムを、チャンネルの最新リリースに置き換えます。`--check` は、新しいリリースがあるかを知らせるだけです。 |
| `uninstall [--keep-known-hosts]` | 最初にストアの epoch トークンを置き換え（ブラウザーで待っているサインインは、安全側で失敗します）、到達できるすべてのアドレスとテナントの端末を失効させ、ヘルパーのファイル、`config --write` が追加したブロック、プログラムを削除します。確認できなかった失効は報告され、削除は続行されます。`login` や `logout` が動いているときは途中で止まり、ssh の設定の削除やプログラムの削除に失敗したときは警告します。 |
| `version [--json]` | `af-ssh-helper <version> (<os>/<arch>)` を表示します。`--json` は、組み込まれた値を `{"version","releaseKey","updateURL"}` の 1 行で表示します。 |

`--flag` は、origin の前にも後にも置けます。`trust`、`config`、`logout` は、候補が複数（テナントやアドレスが複数）あって指定がないとき、ターミナルでは尋ね（番号で選び、空のまま Enter か `q` で取り消し、終了コードは 2）、ターミナルがなければ候補を `<origin> --tenant <slug>`（または `<origin> --fingerprint <fp>`）の行で表示して、終了コード 2 で止まります。該当する端末がないときは、終了コード 3 で、このパソコンの端末だけを一覧にします。

## 終了コード

| コード | 意味 |
|---|---|
| 0 | 完了しました。 |
| 1 | 上記以外の理由で失敗しました。 |
| 2 | 使い方が正しくありません。 |
| 3 | サインインしていない、何も固定されていない、端末の鍵を使えない、または（`trust` で）待ったあともワークスペースのホストキーが確認中です。 |
| 4 | サーバーが応答し、拒否しました。 |
| 5 | ヘルパーが、サーバーの受け付ける最低バージョンより古いです。 |
| 6 | サーバーに接続できませんでした。`update` は、4 回試してもだめだったときにも 6 を返します。サーバーが 503 などのエラーを返しただけの場合も同じです（[更新](#更新)を参照）。 |

## 出力

- Agent Fleet が新しいヘルパーを案内しているとき、コマンドは 1 行の案内を表示します。`af-ssh-helper <version> is available (this is <version>); run: af-ssh-helper update` です。`connect` は、接続が正常に動いているときは表示しません。一部のクライアントが stderr を転送路に混ぜるためです。
- 署名付きリクエストの拒否では、401、403、404、429 は文で表示し、それ以外は HTTP ステータスと、本文に既知のエラーコードがあればそれを表示します。応答の本文は表示しません。
- `Could not confirm the revocation` のメッセージは、Console の端末の一覧を案内しています。パソコンを紛失したときは、そこで端末を失効させます（[Console で端末を失効させる](../user/workspace/ssh-devices.ja.md#console-で端末を失効させる)）。
- メッセージごとの対処は、[失敗する Workspace SSH の接続を直す](../user/troubleshooting/ssh.ja.md)にあります。

## `~/.ssh/config` のブロック

`config --write` は、次のブロックを、マーカーのコメントではさんで、ファイルの先頭に追加します。先にある `Host *` の後ろに置くと、`ssh` は最初に見つけた値を使うため、そちらが優先されてしまいます。パスはパソコンごとに異なり、この例は Linux のものです。

```
# >>> af-ssh-helper af-workspace >>>
Host af-workspace
  User dev
  ProxyCommand '/home/me/.local/bin/af-ssh-helper' connect 'https://af.example.com' --tenant 'team-a' --membership 'mem_1'
  IdentityFile "/home/me/.config/af-ssh-helper/origins/<host>-<hash>/key"
  IdentitiesOnly yes
  HostKeyAlias af-ssh-af.example.com-<hash>
  UserKnownHostsFile "/home/me/.config/af-ssh-helper/known_hosts"
  GlobalKnownHostsFile "/home/me/.config/af-ssh-helper/known_hosts"
  StrictHostKeyChecking yes
  UpdateHostKeys no
  VerifyHostKeyDNS no
  CheckHostIP no
  KnownHostsCommand none
Host *
# <<< af-ssh-helper af-workspace <<<
```

- `ProxyCommand` の `--tenant` と `--membership` は、ラベルのある端末のブロックに入ります。ヘルパー 0.1.x が書いたブロックにはどちらもなく、そのまま動き、アドレスの最初のテナントを指します。同じアドレスのほかのテナントの `Host` 名、`IdentityFile`、`HostKeyAlias` は、`af-workspace-<slug>`、そのテナント自身の鍵、そのテナント自身のエイリアス（`af-ssht-…`）です。
- ヘルパー専用の `known_hosts` を、ユーザー用とグローバル用の両方に指定するため、ほかのホストキーの取得元は参照されません。最後の `Host *` はブロックを閉じる役目で、最初の `Host` より前にあった行が、すべてのホストに適用され続けます。
- `KnownHostsCommand none` を使うには、パソコンの OpenSSH が 8.5 以降である必要があります。古い `ssh` はこのオプションを拒否し、そのファイルを読むすべてのホストで失敗します。
- ヘルパーの `known_hosts` に置けるのは、`<name> ssh-ed25519 <key>` 形式の行（とコメント）だけです。それ以外の行がある、またはファイルが 1 MiB を超えると、ヘルパーは固定を拒否します。
- `config --write` は、`~/.ssh/config` のほかの行には触れません。`uninstall` は、追加したブロックを削除します。

## 保存されるファイル

すべて、ユーザー設定ディレクトリ（Linux は `~/.config`、macOS は `~/Library/Application Support`、Windows は `%AppData%`）の `af-ssh-helper/` にあります。

| パス | 内容 |
|---|---|
| `known_hosts` | 固定したホストキーです。 |
| `origins/<host>-<hash>/key` | 端末の ed25519 秘密鍵で、暗号化していない OpenSSH 形式です（`ssh` が `IdentityFile` として読むファイル）。ユーザーだけが読めます（Windows ではアクセス制御リスト）。それより広い権限の鍵は、ヘルパーが拒否します。ヘルパー 0.1.0 が書いた PKCS #8 のファイルも読め、コマンドが鍵を最初に読み込むときに、この形式へ書き直します。書き直したファイルは、ヘルパー 0.1.0 では読めません。 |
| `origins/<host>-<hash>/device.json` | 端末 ID、名前、指紋、`HostKeyAlias` です。ラベルのある端末では、メンバーシップ ID、テナントの slug、スロットも入ります。 |
| `origins/<host>-<hash>/origin.json` | claim: アドレスのフォルダとエイリアスを使う端末が、どのテナントのものかを表します。`login`、`trust`、`config` だけが書きます。 |
| `origins/<host>-<hash>/tenants/<slug>-<hash>/` | アドレスのほかのテナントごとの `key`、`device.json`、`slot.json`（origin、メンバーシップ、slug）です。 |
| `epoch` | ランダムなトークンで、削除されません。`login` はブラウザーの前後で比べ、`uninstall` は何かを削除する前に置き換えます。 |

テナントごとに、端末と固定が 1 つずつあります。`HostKeyAlias` は、アドレスの最初のテナントでは `af-ssh-<host>-<オリジンのハッシュ>`、ほかのテナントでは `af-ssht-<host>-<slug>-<ハッシュ>` です。`known_hosts` の所有者の行（`# af-ssh-helper owner <alias> <origin> <メンバーシップ ID>`）は、固定した鍵がどのテナントのものかを記録します。ロックファイルは、意図的に `uninstall` の後も残ります。

## 更新

リリース版は、ビルド時にリリース用の公開鍵とチャンネルのアドレスを組み込んでいます。`update` は `manifest.json` と `manifest.json.sig` を取得し、`af-ssh-helper-release/v1`、改行、マニフェストのバイト列そのものに対する ed25519 署名を検証します。新しくないバージョンは拒否し、OS とアーキテクチャに合うファイルをダウンロードして、サイズと SHA-256 を確認し、プログラムを置き換えます。Unix では新しいファイルを名前変更して置き、Windows では実行中のファイルを `.old` に名前変更して、次の起動時に削除します。

`update` は、接続が切れたとき、時間切れになったとき、本文が途中で止まったとき、サーバーが 408・429・5xx（500〜599）を返したときに、リクエスト（マニフェスト、その署名、ファイル）ごとにやり直します。インストーラーと同じく、全部で最大 4 回、間に 2 秒、4 秒、6 秒待ちます（`AF_SSH_HELPER_RETRY_DELAY` は最初の待ち時間の秒数で、0 以上の整数（3 桁まで）です）。やり直すのは通信の失敗だけです。それ以外の答え（404 などの 4xx）、信頼できない証明書、`https` ではない、またはたどれないリダイレクト、圧縮されて返ってきた本文、確認の失敗（サイズ、SHA-256、署名、バージョン）は、やり直さずにそこで終わります。ヘルパーは取得先に非圧縮の応答を要求するので、それを無視して圧縮するミラーからは更新できません。ダウンロードをやり直すときは、新しいファイルに最初から書き直すので、サイズと SHA-256 の確認を通った完全なファイルだけがインストールされます。リクエストごとに制限時間があります（マニフェストとその署名は 30 秒、ファイルは 10 分）。デフォルトの間隔なら、ダウンロードと再試行の待ち時間は合計で約 45 分までです。`AF_SSH_HELPER_RETRY_DELAY` を大きくすると、延びるのは待ち時間だけです（999 にすると、1 つのリクエストの最後の試行までの 3 回の待ちで約 100 分です）。Ctrl-C を押すと、ダウンロードと再試行の待ちを中断できます。別の更新が持っているロックを待つ時間（最長 1 分）は、Ctrl-C では短くなりません。回数を使い切ると終了コードは 6 で、メッセージは何が起きたかを普通の言葉で伝えます。たとえば `cannot fetch the release manifest: the release host closed the connection (4 attempts); running update again usually works` です。通信の失敗のときは、システムが返した文を 2 行目（`details: …`）に出します。IP アドレス、ポート付きのホスト名、問い合わせた名前は省きます。`the release host answered 503` のように HTTP の答えだけが理由の失敗には、2 行目はありません。

`AF_SSH_HELPER_UPDATE_URL` は、チャンネル（`manifest.json` の `https` アドレス）を上書きします。リリース鍵のないビルドと開発用ビルドは更新しません。`update` は、プロセスの開始時と比べてインストール済みのファイルが変わっていれば、拒否します。

リリースのマニフェストは `{"version","released","files":[{"os","arch","name","url","sha256","size"}]}` です。`os` は `linux`、`darwin`、`windows` のいずれか、`arch` は `amd64`、`arm64` のいずれかで、Windows のファイル名の末尾には `.exe` が付きます。

### ダウングレード

0.2.0 以降のヘルパーは、テナントごとに 1 台の端末を、アドレスのフォルダの `tenants/` に置きます。0.1.x はそのフォルダを見られません。複数のテナントでサインインしている間は、0.1.x を上書きインストールしないでください。古い `uninstall` は、それらの鍵を失効させずにディスクに残し、`--keep-known-hosts` を付けないと、共有の `known_hosts`（全テナントのピンと所有者の行）と、`config --write` のブロックをすべて削除します。先に `logout --tenant <slug>` で、追加したテナントからサインアウトしてください。

## インストール

インストールコマンド、チャンネル、ファイルのミラーの方法は、[SSH ヘルパーを配布して更新する](../operate/run/ssh-helper.ja.md)にあります。インストーラーは、プログラムを `~/.local/bin`（Windows では `%LOCALAPPDATA%\af-ssh-helper\bin`）に置き、署名の検証に OpenSSH 8.1 以降を必要とし、管理者権限なしでインストールします。ソースからビルドしたヘルパー（`ssh-helper/` で `go build`）は、サインインと `connect` には使えますが、更新はしません。
