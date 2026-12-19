---
audience: "メンバーに SSH ヘルパーを渡し、Agent Fleet が受け付けるヘルパーのバージョンを決めるデプロイメント管理者"
source_of_truth: "ヘルパーのリリースワークフローとインストーラー（`ssh-helper/`、`.github/workflows/ssh-helper-release.yml`）、および Control Plane のバージョンポリシー（`control-plane/ssh_helper.go`）"
---

# SSH ヘルパーを配布して更新する

[English](ssh-helper.md) | 日本語

メンバーは、自分のパソコンで動く小さなプログラム `af-ssh-helper` を使って、ワークスペースに SSH で接続します。ヘルパーは Control Plane とは別のスケジュールでリリースされます。このページでは、メンバーがヘルパーを入手する方法、更新される仕組み、Agent Fleet に受け付けるバージョンを伝える 2 つの設定を説明します。Workspace SSH のデプロイメント側は、[Workspace SSH を有効にする](../secure/workspace-ssh.ja.md)にあります。

## ヘルパーの入手元

- **プロジェクトのリリースチャンネル。** プロジェクトは、ヘルパーを公開の配布リポジトリ `k-k1/agent-fleet-dist` の GitHub リリースで公開します。タグ `ssh-helper-v<semver>` で、amd64 と arm64 向けの Linux、macOS、Windows のバイナリと署名付きマニフェストがビルドされます。最新の安定版は固定リリース `ssh-helper-channel` にもコピーされ、そのアドレスが**チャンネルアドレス**（以下の `<CHANNEL_URL>`）です。インストーラーとヘルパーの `update` が読むので、アドレスは変わりません。リリース候補は動かしません。
- **チャンネルのアドレス。** プロジェクト自身のリリースでは `https://github.com/k-k1/agent-fleet-dist/releases/download/ssh-helper-channel` です。ヘルパーに組み込まれた更新アドレスは、同じリリースの `manifest.json` です。自分の鍵でヘルパーを公開するテナントは、自分のチャンネルのアドレスを使います。
- **リリースがなければインストールできません。** チャンネルは、最初の安定版のヘルパーがそのタグで公開されて初めて存在します。それまでは、下のインストールコマンドが取得できるものはありません。それ以前にこの機能を試すには、ヘルパーをソースからビルドします（[SSH ヘルパーリファレンス](../../ref/ssh-helper.ja.md#インストール)）。ソースからのビルドは、自分では更新されません。
- **インストーラーが信頼するもの。** メンバーが実行するインストーラースクリプトに組み込まれた署名鍵が 1 つだけです。インストーラーは、その鍵が署名していないマニフェストと、署名済みマニフェストとサイズやチェックサムが違うファイルを拒否します。この検証の外にあるのは、スクリプト自体の最初のダウンロードだけです。初回のインストールでは、それを配信する HTTPS ホストが信頼の起点になります。

## メンバーにインストールコマンドを渡す

メンバーは、自分のパソコンで 1 つのコマンドを実行します。管理者権限は不要で、`~/.local/bin`（Windows では `%LOCALAPPDATA%\af-ssh-helper\bin`）にインストールされます。インストーラーは `ssh-keygen` で署名を検証するため、メンバーのパソコンには OpenSSH 8.1 以降が必要です。ない場合は、メッセージを出して止まります。`<CHANNEL_URL>` は、末尾のスラッシュなしのチャンネルアドレスに置き換えます。

macOS と Linux:

```sh
( t=$(mktemp) && trap 'rm -f "$t"' EXIT && curl -q --proto '=https' --proto-redir '=https' --tlsv1.2 -fsSL -o "$t" <CHANNEL_URL>/install.sh && [ -s "$t" ] && sh "$t" )
```

Windows（Windows PowerShell 5.1 と PowerShell 7）:

```powershell
& { $s = (curl.exe -q --proto '=https' --proto-redir '=https' --tlsv1.2 -fsSL <CHANNEL_URL>/install.ps1 | Out-String); if ($LASTEXITCODE -ne 0 -or -not $s.Trim()) { throw 'could not download the installer' }; & ([scriptblock]::Create($s)) }
```

Windows でインストール先をメンバーのユーザーの `PATH` にも追加するには、代わりに次の形式を使います。

```powershell
& { param([switch]$AddToPath) $s = (curl.exe -q --proto '=https' --proto-redir '=https' --tlsv1.2 -fsSL <CHANNEL_URL>/install.ps1 | Out-String); if ($LASTEXITCODE -ne 0 -or -not $s.Trim()) { throw 'could not download the installer' }; & ([scriptblock]::Create($s)) -AddToPath:$AddToPath } -AddToPath
```

どちらのコマンドも、リダイレクトを含めて HTTPS だけで取得します。コマンドをもう一度実行すると、ヘルパーが更新されます。署名が一致しないと表示された場合は、ちょうどリリースが公開されている最中かもしれません。1 分ほど待ってから、もう一度実行してください。

Console にはこれらのコマンドが表示されないため、管理者からメンバーに渡します。メンバーは、そのあと Agent Fleet のアドレスで `af-ssh-helper login https://af.example.com` を実行します（[SSH でワークスペースに接続する](../../user/workspace/ssh.ja.md)）。

## ファイルを自社でミラーするデプロイメント

プロキシの内側にあるデプロイメントは、リリースのファイルを変更せずに自社のサーバーへコピーできます。インストーラーには、メンバーの環境で 2 つの設定を渡します。

| 変数 | 意味 |
|---|---|
| `AF_SSH_HELPER_CHANNEL` | `manifest.json` と `manifest.json.sshsig` がある場所です。 |
| `AF_SSH_HELPER_FILES` | バイナリがある場所です。署名済みマニフェストが元のダウンロードアドレスを指しているため、必要です。 |

署名とチェックサムによって、すべてがプロジェクトの鍵に結び付けられたままです。

これはインストーラーのミラーだけです。インストール済みのヘルパーは、`AF_SSH_HELPER_UPDATE_URL`（`manifest.json` の HTTPS アドレス）から更新し、その隣の `manifest.json.sig` も読みます。バイナリは、署名済みマニフェストに書かれたアドレス、つまり元のアドレスからダウンロードします。そのため、`AF_SSH_HELPER_UPDATE_URL` を設定するだけでは、元のダウンロード先に接続せずに更新できるようにはなりません。閉じたネットワークでは、自社で署名したビルドが必要です。そのマニフェストには自社のサーバーが書かれます（次の段落）。

自分でビルドに署名するデプロイメントは、自分のフォークでリリースワークフローを実行するか、`ssh-helper/release` ツールを手で実行して、自分の鍵とチャンネルを組み込んだインストーラー（`release stamp`）をメンバーに渡します。鍵のローテーションも、プロジェクトと同じ手順で行います。

## ヘルパーが更新される仕組み

`af-ssh-helper update` は、メンバーが実行するコマンドです。チャンネルのマニフェストとその署名を読み、新しくないバージョンを拒否し、OS とアーキテクチャに合うファイルをダウンロードして、サイズと SHA-256 を確認し、プログラムを置き換えます。接続中には実行されません。ソースからビルドしたヘルパーにはリリース鍵がなく、更新しません。

新しい署名鍵は、新しいインストーラーとして公開されます。すでにインストールされたインストーラーとヘルパーは古い鍵を固定しているため、新しい鍵で署名されたマニフェストを拒否します。メンバーは、新しい鍵を含むインストールコマンドをもう一度実行します。

署名鍵が漏えいした場合、その鍵を入手した人は、古い鍵を信頼するインストーラーやヘルパーが受け付けるマニフェストに署名できます。`AF_SSH_HELPER_MIN` はこれを防ぎません。Agent Fleet が読むのはヘルパーが自己申告するバージョンだけで、署名鍵やビルドの出どころは確認しないからです。対処は、古い鍵を信頼するインストーラーとバイナリを置き換え、新しい鍵を公開し、メンバーが信頼できる配布元から再インストールすることです。そのうえで、メンバーに更新を促す運用上の条件として、最低バージョンを上げることはできますが、それ以上のものではありません。

## Agent Fleet が受け付けるヘルパーのバージョンを伝える

Control Plane の任意の設定が 2 つあります。どちらも `1.4.0` のようなセマンティックバージョンで、そうでない値はログに記録されて無視されます。

| 設定 | 動作 |
|---|---|
| `AF_SSH_HELPER_LATEST` | **案内だけです。** Agent Fleet はヘルパーへのすべての応答に付け、ヘルパーは 1 行の案内（`af-ssh-helper <version> is available (this is <version>); run: af-ssh-helper update`）を、コマンドの実行時に表示します。正常に動いている接続では表示しません。拒否にはなりません。 |
| `AF_SSH_HELPER_MIN` | このバージョンより古いヘルパーは、ほかの処理より先に `426 helper_too_old` で拒否されます（ヘルパーはメンバーに `update` を実行するよう伝えます）。サインインページには、「af-ssh-helper is too old」と表示されます。 |

`AF_SSH_HELPER_MIN` は未設定のままにしてください。未設定なら何も拒否されず、それが通常の状態です。古いヘルパーに脆弱性があるとき、または古いワイヤ形式をやめるときだけ上げます。その場合も、メンバーに告知してから、`af-ssh-helper update` が使える状態で行ってください。これは更新を促す手段で、セキュリティの境界ではありません。クライアントは、どんなバージョンでも名乗れるからです。上げると、更新していないメンバーはすべて接続できなくなります。

ワイヤの変更は追加だけで行います。追加でない変更では、古い形式を少なくとも 1 リリースは受け付け続けるため、古いヘルパーは署名エラーではなく `helper_too_old` で拒否されます。

設定する場所は、デプロイメントによって違います。どちらも、設定しない限り空で、どちらも設定しないデプロイメントは、これまでと同じように動きます。

| デプロイメント | 方法 |
|---|---|
| ECS | `30-ingress` スタックの `SshHelperMin` と `SshHelperLatest` パラメーターです（[Workspace SSH を有効にする](../aws-ecs/options.ja.md#workspace-ssh-を有効にする)）。空なら、タスクには何も加わりません。 |
| Docker Compose | `.env` の `AF_SSH_HELPER_MIN` または `AF_SSH_HELPER_LATEST` のコメントを外して値を入れ、`docker compose up -d` で Control Plane を再作成します。 |
| AWS EC2 single | インスタンス上の `.env`（`/srv/agent-fleet/current/.env`）に、Docker Compose と同様に書きます。テンプレートには、このためのパラメーターがありません。 |
| Kubernetes | オーバーレイの `cp.env` の該当行のコメントを外して値を入れ、Control Plane をロールアウトします。 |
| ネイティブパッケージ | `af` ランチャーの環境にエクスポートします。設定されていれば、ランチャーが Control Plane に渡します。 |

セマンティックバージョンでない値の扱いは、場所によって違います。Control Plane は警告をログに出して値を無視します（`AF_SSH_HELPER_MIN` なら最低バージョンを設けず、`AF_SSH_HELPER_LATEST` なら何も案内しません）。そのため、打ち間違えてもメンバーが拒否されることはありませんが、設定の効果もありません。書式を確認して、スタックの操作を拒否するのは ECS スタックだけです。ほかの場所では、設定したのに効果がないように見えるときは、再起動したあとの Control Plane のログを確認してください。書式が正しいだけで高すぎる `AF_SSH_HELPER_MIN` は、どこでも検出されず、それより古いメンバーをすべて拒否します（[Workspace SSH リファレンス](../../ref/workspace-ssh.ja.md#環境変数)）。
