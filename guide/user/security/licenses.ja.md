---
audience: "Agent Fleet が同梱するもののライセンス表示を探すメンバーと管理者"
source_of_truth: "Console は console/scripts/afLicenses.js、イメージは workspace/Dockerfile と NOTICE"
---

# ライセンスの置き場所

[English](licenses.md) | 日本語

Agent Fleet にはオープンソースのソフトウェアが含まれています。多くのライセンスは、著作権表示とライセンス文を、受け取ったコピーに添えることを求めています。このページは、それらの置き場所を示します。法的助言ではありません。

## Console

Console は Web アプリで、npm の依存パッケージはバンドルの中に入ってブラウザーに届きます。ビルド時に、バンドルに実際に入ったパッケージごとに、名前、バージョン、ライセンス ID、著作権表示、ライセンス全文を集めます。多くのパッケージで共通の全文は 1 回だけ載せます。

- **⚙ 設定** →「**このアプリについて**」→「**ライセンス表示を開く**」で、Markdown ペインに開きます。
- 同じ内容を、Console のアドレスの直下に `third-party-licenses.md` と、プレーンテキストの `third-party-licenses.txt` として配信します。ブラウザーが `.md` をダウンロードしてしまう場合は `.txt` を使います。
- GPL・AGPL のパッケージが入る場合は、ビルドが失敗します。ただし、受け取る側が別のライセンスを選べる場合（例: `MIT OR GPL-3.0` は MIT として扱います）は除きます。
- 次のものは、失敗にはせず、人が確認できるようビルドログに一覧します。既知の例外つきの GPL、LGPL・MPL・EPL などの弱いコピーレフト、ライセンスが不明なもの、読み取れないライセンス式です。読み取れなくても GPL・AGPL を含む式は、ビルドを失敗させます。PDF.js が埋め込みフォントのない PDF に使う Liberation Sans は、フォント例外つきの GPL-2.0 なので、この一覧に入っています。

npm からではなくリポジトリに取り込んだもの（draw.io ビューアーや一部のアイコンなど）は、ソースツリー直下の `NOTICE` に記載しています。

## ワークスペースイメージとネイティブ rootfs

- イメージに入っているツールとそのライセンスは、[ワークスペースイメージ](../../ref/workspace-image.ja.md)に一覧しています。
- 自前のライセンスファイルを持つツールには、`/usr/local/share/doc/<ツール名>/` というディレクトリがあります。コンテナーイメージとネイティブ rootfs は同じ Dockerfile から作るので、配置も同じです。rootfs は軽量版（オプションのツールも、焼き込みのエージェント CLI もなし）なので、下のダウンロード版のうち入っているのは `gh` と `glab` だけです。`rtk` は `BAKE_AGENT_CLIS=1` で作ったイメージに入ります。
- リリースアーカイブをダウンロードして入れるツール（`gh`、`glab`、`mcp-grafana`、`rtk`、AWS CLI、Session Manager plugin、Go と Rust のツールチェーン）では、アーカイブに入っている `LICENSE`、`NOTICE`、`COPYING` などをそのまま置いています。
  - ツールの中に含まれるモジュールのライセンス表示は、各ツールの配布元の管理です。AWS CLI のアーカイブには自前のライセンスファイルがないため、プロジェクトの `LICENSE.txt` と Apache License 2.0 の全文を置き、出所を書いた `SOURCE` ファイルを添えています。
- ソースからビルドする Go 製ツール（`bkt`、`tea`、`jira`、`gitleaks`）と `workspace-agent` には、`/usr/local/share/doc/<ツール名>/licenses/` もあります。バイナリーにリンクされた Go モジュールのライセンスと `NOTICE` の全文、それを一覧にした `modules.tsv` が入っています。`bkt` と `tea` の `LICENSE` は `/usr/local/share/doc/<ツール名>/copyright` にも置いています。
- 自分でビルドするイメージに `BAKE_AGENT_CLIS=1` を指定したときだけ入るエージェント CLI（Antigravity、Cursor、Grok、Kiro、Muse）は、提供元の条件に従うソフトウェアです。アーカイブにライセンスファイルがないため、それらの分は置いていません。配布している Docker イメージには入っていません。
- ソースツリー直下の `NOTICE` に、Agent Fleet が同梱するコンポーネントと、その全文の場所を記載しています。

Debian のパッケージのライセンスは、Debian が置く場所の `/usr/share/doc/<パッケージ名>/copyright` にあります。

コントロールプレーン: `af-cp` にリンクされた Go モジュールのライセンス表示は、コントロールプレーンのイメージでは `/usr/local/share/doc/af-cp/licenses/`、ネイティブパッケージでは `share/doc/af-cp/licenses/` にあります。
