---
audience: "af-db のサブコマンド・オプション・接続 URL・終了コードを調べたい人"
source_of_truth: "af-db の使用方法の表示（ワークスペースの workspace-agent に入っているもの）"
---

# af-db

[English](af-db.md) | 日本語

`af-db` はワークスペース内で PostgreSQL と MySQL を実行し、接続 URL を表示します。初回利用時にサーバーをインストールして起動し、作業ディレクトリごとにデータベースを用意します。テストと Console での利用方法は
[データベースを使うテストを動かす](../../user/workspace/databases.ja.md) にあります。

## 書式

```sh
af-db up       [engine] [--major N] [--durable | --no-durable] [--ephemeral]
af-db url      [engine] [--major N] [--db=NAME] [--tcp] [--format=go-dsn]
af-db env      [engine] [--major N] [--db=NAME] [--tcp]
af-db connect  [engine] [--major N] [--db=NAME]
af-db create   [engine] [--major N] --db=NAME
af-db drop     [engine] [--major N] --db=NAME
af-db reset    [engine] [--major N] [--db=NAME]
af-db down     [engine] [--major N] [--purge]
af-db status   [engine] [--major N] [--json]
```

引数なしで実行したときと、未対応のサブコマンド（`--help` を含む）を渡したときは、使用方法を表示して終了コード 2 で終わります。

| 引数 | 値 |
|---|---|
| `engine` | `postgres`（デフォルト）か `mysql` |
| `--major N`（`--major=N`） | PostgreSQL は `16`、`17`（デフォルト）、`18`。MySQL は `8.4`（デフォルトで、これだけ） |

エンジンとメジャーバージョンの組ごとに、別のサーバーと別のデータになります。`af-db up --major 16` と `af-db up` を実行すると、
PostgreSQL のサーバーが 2 つ並んで動きます。

## サブコマンド

| サブコマンド | 動作 | サーバーの起動 |
|---|---|---|
| `up` | 必要ならエンジンをインストールして起動します。`<engine>-<major> running on port <ポート>` を出します。 | あり |
| `url` | 必要ならデータベースを作り、接続 URL を出します。 | あり |
| `env` | 必要ならデータベースを作成し、`export` 文を表示します。 | あり |
| `connect` | 必要ならデータベースを作り、そこにつないだ `psql` / `mysql` に置き換わります。 | あり |
| `create` | `--db` で名前を付けたデータベースを作ります。すでにあればそのままにして、成功として扱います。 | なし（停止中は終了コード 5） |
| `drop` | `--db` で指定したデータベースを、中身ごと削除します。PostgreSQL では、つないだままの接続を切ります。 | なし（停止中は終了コード 5） |
| `reset` | データベースを削除して作り直し、空にします。 | なし（停止中は終了コード 5） |
| `down` | サーバーを止めます。`--purge` ではデータディレクトリも消します。 | — |
| `status` | 状態、ポート、ソケット、データベースを出します。`engine` を省くと、af-db が知っているサーバーすべてを出します。 | — |

## オプション

| オプション | 使えるサブコマンド | 動作 |
|---|---|---|
| `--db=NAME` | `url`、`env`、`connect`、`create`、`drop`、`reset` | 作業ディレクトリのデータベースの代わりに `NAME` を使います。`create` と `drop` では必須です。 |
| `--tcp` | `url`、`env` | Unix ソケットの代わりに、`127.0.0.1` の TCP でつなぐ URL を出します。 |
| `--format=go-dsn` | `url` | `go-sql-driver/mysql` の形で出します。PostgreSQL では同じ URL になります。 |
| `--durable` | `up` | コミットのたびにディスクへ書き切ります（PostgreSQL は `fsync`、MySQL はコミットごとのフラッシュ）。PostgreSQL ではこれがデフォルトです（前に `--no-durable` か `--ephemeral` を付けた場合を除きます）。 |
| `--no-durable` | `up` | PostgreSQL の `fsync` をオフにします。どちらのエンジンでも `--durable` を取り消します。書き込みは速くなりますが、ワークスペースやホストが落ちると、PostgreSQL の**サーバーが起動できなくなり、その中のデータベースをすべて失う**ことがあります。 |
| `--ephemeral` | `up` | データディレクトリを作業ディスクに置きます。速い代わりに、**ワークスペースを停止すると消えます**。作業ディスクがなければ、そう表示して無視し、データはホームディレクトリに置きます。 |
| `--purge` | `down` | データディレクトリを消します。**そのエンジンとメジャーバージョンのデータベースすべて**が消えます。 |
| `--json` | `status` | テキストの代わりに JSON を出します。 |

- `--durable`、`--no-durable`、`--ephemeral` が効くのは、サーバーを起動するときだけです。サーバーがすでに動いていると、何も表示せずに
  無視されます。先に `af-db down` で止めてください。
- これらの設定はサーバーに保存され、以降はフラグを省略して起動しても有効です。`--durable` と `--no-durable` は
  互いを取り消し、同時に指定するとエラーになります。`--ephemeral` を解除する `af-db` オプションはありません。
- `--ephemeral` で作業ディスクに置いた PostgreSQL は、`--durable` を付けないかぎり `fsync` なしで動きます。
- `--ephemeral` は、いまのデータを移しません。作業ディスクのデータディレクトリでサーバーを起動します。前の
  `--ephemeral` の起動で残っていればそれを、なければ新しい空のものを使います。ホームディレクトリのデータは元の場所に残り、
  使われなくなります。作業ディスクがなければ、ホームディレクトリのまま使います。
- `--persist` は、そう表示したうえで `--durable` として扱います。

## データベースの選択

`--db` を付けないときは、作業ディレクトリのデータベースを使います。名前は `af_<ディレクトリ名>_<16 進 6 桁>` で、たとえば
`af_webshop_3f9a1c` です。対象ディレクトリは次の優先順で決まります。

1. コマンドを実行したセッションの作業ディレクトリ
2. 現在のディレクトリを含む Git リポジトリのルート
3. 現在のディレクトリ

同じ作業ディレクトリを使用するセッションは、データベースを共有します。

### データベースのクリーンアップ

作業ディレクトリがなくなると、`af-db` は、次にサーバーが起動中に `up`、`url`、`env`、`connect`、`status` のいずれかを実行した際に対応するデータベースの削除を試みます。`engine` を省略した `status --json` は対象外です。PostgreSQL で接続が残っている場合など、削除に失敗すると警告を表示し、次の機会に再試行します。

`create --db` や `url --db` で作ったデータベースは作業ディレクトリにひも付かないため、このクリーンアップの対象外です。データベース名がディレクトリのデフォルト名と一致する場合は、そのディレクトリで `--db` なしの `url`、`env`、`connect` のいずれかを実行するか、`connect --db=<名前>` を実行すると再びひも付きます。その後は、ディレクトリがなくなると削除の対象になります。

### データベース名

`--db` の名前は `^[a-z_][a-z0-9_]{0,62}$` に一致する必要があります。英小文字、数字、`_` だけを使い、数字で始めず、63 文字までです。
それ以外の名前は終了コード 2 で終わります。

## 接続 URL

デフォルトの URL は Unix ソケットでつなぎます。ユーザーは PostgreSQL が `postgres`、MySQL が `root` です。パスワードは
サーバーごとに生成され、ワークスペースの中に保存されます。

| エンジン | 形式 | 例 |
|---|---|---|
| PostgreSQL | ソケット（デフォルト） | `postgres://postgres:<パスワード>@/<db>?host=<ソケットのディレクトリ>&port=5432&sslmode=disable` |
| PostgreSQL | `--tcp` | `postgres://postgres:<パスワード>@127.0.0.1:5432/<db>?sslmode=disable` |
| MySQL | ソケット（デフォルト） | `mysql://root:<パスワード>@localhost/<db>?socket=<ソケットのディレクトリ>/mysql.sock` |
| MySQL | `--tcp` | `mysql://root:<パスワード>@127.0.0.1:3306/<db>` |
| MySQL | `--format=go-dsn` | `root:<パスワード>@unix(<ソケットのディレクトリ>/mysql.sock)/<db>` |
| MySQL | `--format=go-dsn --tcp` | `root:<パスワード>@tcp(127.0.0.1:3306)/<db>` |

`env` は `eval` 用に 2 行を出します。

```sh
$ af-db env
export AF_DB_URL_POSTGRES="postgres://postgres:…@/af_webshop_3f9a1c?host=…&port=5432&sslmode=disable"
export DATABASE_URL="postgres://postgres:…@/af_webshop_3f9a1c?host=…&port=5432&sslmode=disable"
```

`mysql` を付けると、1 行目は `AF_DB_URL_MYSQL` になります。

### ポート

サーバーは `127.0.0.1` だけで待ち受けます。af-db はまずエンジンの通常のポート（PostgreSQL は 5432、MySQL は 3306）を、
次にその上のポートを基準 + 63 まで試し、どれも使われていれば空いている任意のポートを使います。一度取ったポートは、空いている限り
再起動しても同じです。ポートは決め打ちせず、`af-db status` か URL で確かめてください。

### セッションの環境変数

サーバーが動いている間に始めたセッションには、クライアント用の変数が入ります。`psql` と `mysql` は引数なしでつながります。

| エンジン | 変数 |
|---|---|
| PostgreSQL | `PGHOST`、`PGPORT`、`PGUSER`、`PGPASSWORD`。作業ディレクトリにデータベースがあれば `PGDATABASE` と `AF_DB_URL_POSTGRES` も入ります。 |
| MySQL | `MYSQL_UNIX_PORT`、`MYSQL_TCP_PORT`、`MYSQL_PWD`。データベースを指す変数はないので、`mysql <db>` で開きます。 |

サーバーを起動する前に開いたシェルには、どれも入っていません。`af-db connect` はどのシェルからでも使えます。

## ステータス出力

```
$ af-db status
mysql-8.4: stopped
postgres-17: running  port=5432  sock=/home/dev/.local/state/af-db/run/postgres-17  pid=4121
  db: af_webshop_3f9a1c  dir=/home/dev/repos/webshop
  db: scratch (shared)
```

`(shared)` は `--db` で名前を付けたデータベースです。まだ何も用意していなければ `af-db: no instances configured` と出ます。

`--json` に engine を付けると、一度も起動していないエンジンでは `{"state":"not-configured"}` だけを出します。それ以外では
`engine`、`major`、`state`（`running` か `stopped`）、`pid`、`port`、
`sockdir`、`datadir`、`databases`（名前 → 作業ディレクトリ。名前を付けたものは空）、`lastUsedAt` を出し、動いている間は
`version` と `rssBytes` も出します。engine を省くと `instances` を出し、サーバーごとの行に `engine`、`major`、`state`、
`port`、`datadir` が入り、動いている間は `version` と `rssBytes` も入ります。この形では、なくなった作業ディレクトリの
データベースは削除しません。

## ファイルの保存先

| 項目 | 保存先 |
|---|---|
| データ | `~/.local/state/af-db/`（停止しても作り直しても残ります）。`--ephemeral` では作業ディスクの `af-db/` |
| ソケット | `~/.local/state/af-db/run/<engine>-<major>/` |
| サーバーのバイナリ | `~/.local/share/agent-fleet/<engine>/<major>/` |
| クライアント | `psql`、または `mysql` と `mysqldump`。サーバーを起動したときに `~/.local/bin` に入ります |

初回の起動ではサーバーをダウンロードするので、数分かかることがあります。接続のない状態が 30 分続いたサーバーは、
ワークスペースが止めます。設定 → **データベース**で **ワークスペース起動時に開始**をオンにすると、ワークスペースと同時にサーバーを起動します。

## 環境変数

| 変数 | 効果 |
|---|---|
| `AF_DB_MEM_GATE=0` | MySQL を起動する前のメモリの確認（後述）をスキップします。 |

## 終了コード

| 値 | 意味 |
|---|---|
| 0 | 完了 |
| 1 | その他のエラー（例として、接続中の PostgreSQL データベースに対する `reset` でサーバーが SQL を拒否した場合） |
| 2 | 使用方法の誤り。未対応のサブコマンドやオプション、`--db` の指定漏れ、使えない名前 |
| 3 | インストール失敗（未対応の `--major` を含む） |
| 4 | サーバーの起動失敗 |
| 5 | サーバー停止中の `create`、`drop`、`reset`（事前に `af-db up` が必要） |
| 6 | メモリ不足（MySQL にはワークスペースのメモリ上限が 1 GiB 以上必要） |

エラーは標準エラー出力に `af-db: <メッセージ>` で出ます。

## 関連

- [データベースを使うテストを動かす](../../user/workspace/databases.ja.md)
- [af-scratch](af-scratch.ja.md)：`--ephemeral` が使う作業ディスク
