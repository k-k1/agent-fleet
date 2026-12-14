---
audience: "エージェントに GitLab のマージリクエストや Gitea / Forgejo のプルリクエストを扱ってもらいたい人"
source_of_truth: "セッションの glab・tea コマンド（Agent Fleet のラッパー）と、Console の設定 >「Git ホスティング」"
---

# GitLab と Gitea の CLI を使う

[English](gitlab-gitea-cli.md) | 日本語

GitLab、Gitea、Forgejo のサーバーを接続しておくと、エージェントが `glab`（[GitLab CLI](https://gitlab.com/gitlab-org/cli)）と `tea`（[Gitea CLI](https://gitea.com/gitea/tea)。Forgejo にも使えます）で、マージリクエスト、プルリクエスト、Issue、パイプラインを扱えます。セッション内で `glab auth login` や `tea login add` を実行する必要はありません。

呼び出しのたびに保存済みの接続を読み取るため、設定でトークンを入れ替えると、セッションを再起動しなくても次の呼び出しから使われます。エージェントは初期状態で両方の使い方を認識しています。

## 前提条件

**⚙ 設定 →「Git ホスティング」** でサーバーを接続します（[GitLab・Gitea・Forgejo を接続する](../code/connect-git.ja.md#gitlabgiteaforgejo-を接続する)）。git がクローンと push に使う接続をそのまま使います。サブパスで公開されたサーバーや、[信頼した証明書](../code/connect-git.ja.md#独自の証明書を使うサーバー)にも対応します。

- `glab` は **GitLab**の接続を、`tea` は **Gitea / Forgejo**の接続を使います。
- コマンドは、対象のリポジトリがあるサーバーに送られます。`-R` / `--repo`（glab）や `--remote` / `--repo`（tea）で指定したもの、なければ作業コピーの `origin` です。そうしたリポジトリの外では、その種類で接続している唯一のサーバーを使います。2 つ以上あるときは、リポジトリの中で実行するか、リポジトリを指定します。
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

git 用の接続に必要な権限（[GitLab・Gitea・Forgejo を接続する](../code/connect-git.ja.md#gitlabgiteaforgejo-を接続する)）で、CLI は読み取りができます。作成、コメント、マージには追加の権限が必要です。

| サーバー | 読み取り（接続の権限） | 作成、コメント、マージ |
|---|---|---|
| GitLab | `read_api` | `api` |
| Gitea / Forgejo | `write:repository`（プルリクエスト） | Issue とコメントには `write:issue` |

権限を足すには、その権限を持つトークンを新しく作り、**切断**してから、そのトークンで接続し直します。

## 自分の設定で使う

CLI を自分で設定したときは、接続ではなくその設定を使います。

| CLI | 自分の設定 |
|---|---|
| `glab` | そのサーバーに `glab auth login` した、または `GITLAB_TOKEN`、`GITLAB_HOST`、`GLAB_CONFIG_DIR` を設定した |
| `tea` | そのサーバーに `tea login add` した、`--login` を付けた、または `GITEA_TOKEN`、`GITEA_INSTANCE_URL` を設定した |

`glab auth`、`glab config`、`tea login`、`tea logout` は常にそのまま実行されます。

## トラブルシューティング

### `glab` がホストに対応する git リモートがないと表示する

リポジトリが、接続したものとは別のサーバーにあります。`origin` を確かめるか、`-R` でリポジトリを指定します。

### `403` や「insufficient scope」が出る

トークンにそのコマンドの権限がありません。[トークンの権限](#トークンの権限)を参照してください。

### CLI がログインを求める

リポジトリに合う種類の接続がないか、その種類のサーバーを 2 つ接続していてリポジトリの外で実行しました。リポジトリの中で実行するか、`-R`（glab）や `--remote`（tea）で指定します。

## 関連

- [Git のサービスを接続する](../code/connect-git.ja.md)：サーバーの接続、クローン、push
- [GitHub の CLI を使う](github-cli.ja.md)：GitHub での同様の操作
- [Bitbucket の CLI を使う](bitbucket-cli.ja.md)：Bitbucket Cloud での同様の操作
- [コマンド](../../ref/cli/README.ja.md#cli-の認証)：保存済みの接続を使う CLI の一覧
