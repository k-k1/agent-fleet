---
audience: "エージェントに GitLab のマージリクエストや Gitea / Forgejo のプルリクエストを扱ってもらいたい人"
source_of_truth: "セッションの glab・tea コマンド（Agent Fleet のラッパー）と、Console の設定 > 接続 >「GitLab / Gitea / Forgejo」"
---

# GitLab と Gitea の CLI を使う

[English](gitlab-gitea-cli.md) | 日本語

GitLab、Gitea、Forgejo のサーバーを接続しておくと、エージェントが `glab`（[GitLab CLI](https://gitlab.com/gitlab-org/cli)）と `tea`（[Gitea CLI](https://gitea.com/gitea/tea)。Forgejo にも使えます）で、マージリクエスト、プルリクエスト、Issue、パイプラインを扱えます。セッション内で `glab auth login` や `tea login add` を実行する必要はありません。

呼び出しのたびに保存済みの接続を読み取るため、設定でトークンを入れ替えると、セッションを再起動しなくても次の呼び出しから使われます。エージェントは初期状態で両方の使い方を認識しています。

## 前提条件

**⚙ 設定 → 接続 →「GitLab / Gitea / Forgejo」** でサーバーを接続します（[GitLab・Gitea・Forgejo を接続する](../code/connect-git.ja.md#gitlabgiteaforgejo-を接続する)）。git がクローンと push に使う接続をそのまま使います。サブパスで公開されたサーバーや、[信頼した証明書](../code/connect-git.ja.md#独自の証明書を使うサーバー)にも対応します。

- `glab` は **GitLab**の接続を、`tea` は **Gitea / Forgejo**の接続を使います。
- コマンドは、対象のリポジトリがあるサーバーに送られます。`-R` / `--repo`（glab）や `--remote` / `--repo`（tea）で指定したもの、なければ作業コピーの remote です。glab は `origin` を優先します。
- tea は tea 自身が選ぶ remote を使います（`--remote` で指定したもの、なければ tea の設定のデフォルトの remote、なければ `main`、`master`、`trunk` が追跡する remote、なければ `upstream`、なければ `origin`）。remote の URL は git の `insteadOf` で書き換える前のものを読みます。その remote が接続していないサーバーにあり、別の remote が接続先のサーバーにあるときは、tea は接続を使わずに動きます。`--remote` で remote を指定します。
- そうしたリポジトリの外では、その種類で接続している唯一のサーバーを使います。2 つ以上あるときは、リポジトリの中で実行するか、リポジトリを指定します。
- トークンがほかのサーバーに送られることはありません。接続していないサーバーのリポジトリについてのコマンドは、トークンなしで実行されます。

## エージェントに頼む

> このブランチのマージリクエストを作って

> !42 のレビューコメントを読んで直して push して

> このリポジトリの開いているプルリクエストを一覧にして

| 作業 | GitLab | Gitea / Forgejo |
|---|---|---|
| 作成 | `glab mr create` | `tea pr create` |
| 一覧と参照 | `glab mr list`、`glab mr view 42` | `tea pr list`、`tea pr 7` |
| Issue | `glab issue list` | `tea issue list` |
| パイプラインと CI | `glab ci status` | `tea actions runs list` |
| 任意の API 呼び出し | `glab api projects/:id` | `tea api /repos/{owner}/{repo}` |

操作は自分のアカウントで記録され、トークンが許す範囲に限られます。

## トークンの権限

CLI はトークンが許す操作だけを行えます。git 用の接続に必要な権限（[GitLab・Gitea・Forgejo を接続する](../code/connect-git.ja.md#gitlabgiteaforgejo-を接続する)）で足りるのは一部です。

| サーバー | 操作 | トークンの権限 |
|---|---|---|
| GitLab | マージリクエスト、Issue、パイプラインの参照 | `read_api`（接続の権限に含まれる） |
| GitLab | 作成、コメント、マージ | `api` |
| Gitea / Forgejo | プルリクエストの参照、作成、マージ | `write:repository`（接続の権限に含まれる） |
| Gitea / Forgejo | Issue の参照 | `read:issue` |
| Gitea / Forgejo | Issue の作成、Issue とプルリクエストへのコメント | `write:issue` |

権限を足すには、その権限を持つトークンを新しく作り、**切断**してから、そのトークンで接続し直します。

## 自分の設定で使う

CLI を自分で設定したときは、どのサーバーに対しても接続ではなくその設定を使います。

| CLI | 自分の設定 |
|---|---|
| `glab` | glab の設定にログインかカスタムヘッダーがある（どのサーバーでも `glab auth login` した）、または glab のサーバー、API、TLS、トークンを決める変数（`GITLAB_TOKEN`、`GITLAB_HOST`、`GITLAB_REPO`、`GITLAB_API_HOST`、`GLAB_CONFIG_DIR` など）を設定した |
| `tea` | tea の設定にログインがある（`tea login add` した）、`--login` を付けた、または `GITEA_TOKEN`、`GITEA_INSTANCE_URL` を設定した |

`glab auth`、`glab config`、`glab alias`、`tea login`、`tea logout` は常にそのまま実行されます。接続を使う状態に戻すには、自分のログインを削除します（`glab auth logout`、`tea logout`）。

## 接続を使わずに実行されるコマンド

トークンが接続先のサーバー以外に送られたり、読める場所に書かれたりするコマンドは、接続を使わずに実行されます。

| コマンド | 理由 |
|---|---|
| 完全な URL、`--hostname`、`--placeholder`、または `:id` 以外のプレースホルダー（`:fullpath`、`:repo` など）を付けた `glab api` | URL の指す先にトークンが送られるため |
| 完全な URL か `--repo` を付けた `tea api`、または `/` で始まらないエンドポイントに `{owner}`、`{repo}`、`{branch}` を含む `tea api` | `http://` の URL や同じホストの別のパスにもトークンが付くため |
| `tea clone`、`tea pr checkout`、`tea pr clean`、`tea pr create --agit` | tea が git のコマンドライン引数でトークンを渡すため |
| `--debug` を付けた `tea` | デバッグ出力にトークンが表示されるため |
| `--` を含む `glab` と `tea` のコマンド | その後ろの引数がどのコマンドのものかを安全に判断できないため |

これらの操作には git を直接使う（git は接続で認証されます）、`glab api` / `tea api` には URL ではなく `projects/:id` のようなパスを渡す、または CLI を自分で設定します。

glab が接続を使うときは、接続先のサーバーだけを記した専用の設定で動くため、その呼び出しには自分の glab のエイリアスや設定は適用されません。URL のパスに英数字と `. _ ~ / -` 以外の文字を含む接続は glab にこの形で渡せないため、glab は接続を使わずに動きます。

## トラブルシューティング

### `glab` がホストに対応する git リモートがないと表示する

リポジトリが、接続したものとは別のサーバーにあります。`origin` を確かめるか、`-R` でリポジトリを指定します。

### `403` や「insufficient scope」が出る

トークンにそのコマンドの権限がありません。[トークンの権限](#トークンの権限)を参照してください。

### CLI がログインを求める

リポジトリに合う種類の接続がないか、その種類のサーバーを 2 つ接続していてリポジトリの外で実行しました。リポジトリの中で実行するか、`-R`（glab）や `--remote`（tea）で指定します。[接続を使わずに実行されるコマンド](#接続を使わずに実行されるコマンド)である場合や、[自分の設定](#自分の設定で使う)がある場合もあります。

## 関連

- [Git のサービスを接続する](../code/connect-git.ja.md)：サーバーの接続、クローン、push
- [GitHub の CLI を使う](github-cli.ja.md)：GitHub での同様の操作
- [Bitbucket の CLI を使う](bitbucket-cli.ja.md)：Bitbucket Cloud での同様の操作
- [コマンド](../../ref/cli/README.ja.md#cli-の認証)：保存済みの接続を使う CLI の一覧
