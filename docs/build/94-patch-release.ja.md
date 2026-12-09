---
audience: "リリースを切るメンテナと、脆弱性トラッキング issue を読む人"
source_of_truth: ".github/workflows/image-vuln-scan.yml、.github/workflows/release-gate.yml、deploy/release/vuln-accepted.tsv、deploy/local/vuln-scan-report.py、deploy/local/vuln-scan-issue.sh、.github/workflows/publish-dist.yml"
---

# 94. イメージの脆弱性スキャンと、必要なときのパッチリリース

[English](94-patch-release.md) | 日本語

配布イメージは浮動ベースタグ（`debian:trixie-slim`・`node:24-trixie-slim`）と、パッチ版まで固定した Go のビルド段
（`golang:${GO_VERSION}-trixie`）からビルドされ、Go のバイナリは新しいピンで再ビルドされるまで新しい標準ライブラリを取り込まない。
そのためリリースにはビルド当日の状態が入り、次のリリースまで何も動かない。ホスト側は別の仕組み
（Fargate・SSM 解決の AMI）で足りている。本書はイメージ側、つまり未適用の修正を**検知**する方法と、
検知から**パッチリリース**までの安い経路を扱う。定期的なパッチリリースは採用していない。出すかどうかは
issue を見てメンテナが決める。決定の記録: [#3320](https://github.com/k-k1/agent-fleet/issues/3320)。

## 94.1 検知: `image-vuln-scan.yml`

毎週月曜、`publish-dist` が成功するたび、手動実行
（`gh workflow run image-vuln-scan.yml [-f version=0.40.0]`）で走る。

| 対象 | 取り方 | スキャナ |
|---|---|---|
| `control-plane` イメージ | `ghcr.io/k-k1/agent-fleet/control-plane:<version>`（`deploy/compose/release.sh` が push するタグ。`v` は付かない） | Trivy |
| `workspace` イメージ | `ghcr.io/k-k1/agent-fleet/workspace:<version>` | Trivy |
| native rootfs | dist リリース `v<version>` の `agent-fleet-rootfs-*-linux-<arch>.tar.zst` を展開 | Trivy |
| CP バイナリ | `agent-fleet-native-<version>-linux-<arch>.tar.gz` の `bin/af-cp` | `govulncheck -mode=binary` |
| Agent バイナリ | 上記 rootfs の `usr/local/bin/workspace-agent` | `govulncheck -mode=binary` |

`<version>` は dist repo の draft / prerelease でない `vX.Y.Z` のうち最大のもの。各対象は amd64 と、そのバージョンが
公開していれば arm64 もスキャンする（`publish-dist` は arm64 を依頼されたときだけビルドするので、イメージは
index の arm64 エントリ、native パッケージは `linux-arm64` アセットの有無で確かめ、rootfs はパッケージ自身の `rootfs.json` が指す先（過去のリリースが公開したものの場合がある）を解決して sha256 を検証する）。何も実行しない
ので両方とも同じランナーで走る: Trivy は arm64 のレイヤを読み、`govulncheck` は arm64 バイナリのビルド情報を読む。
公開されていない側は飛ばし、確認自体が失敗したら飛ばさず赤にする。アーキテクチャは 1 つの `scan` ジョブの
matrix で、Issue を書くのは両者をまとめる `report` ジョブ 1 つだけ。両方にある finding は 1 行で、**Arch** 列に
どのアーキテクチャにあるかを出す。

**対象になるもの:** Trivy は HIGH か CRITICAL で、かつ修正版があるもの。Go の脆弱性 DB には深刻度が
ないので、`govulncheck` は修正版のある finding をすべて数える（binary モードはバイナリに実在する
シンボルだけを報告する）。

**issue を持つのは最新リリースだけ。** 古い `version` を指定した dispatch もスキャンは行う（実行サマリと artifact）が、issue には触れない。issue を触る直前に最新をもう一度確認するので、スキャン中に出た新リリースの issue を古い結果で閉じたり上書きしたりしない。ダウンロードしたパッケージと rootfs はデータとして扱い、中身は実行しない。rootfs は `vuln-scan-extract.py` が、ディレクトリの外に出るパスやリンクを拒否して展開する。

**issue は 1 件・冪等。** ラベル `image-vuln-scan`、ワークフローが起票したものだけが対象。指摘があって
issue がない: 起票。あって issue もある: 本文が変わるときだけ書き換えてコメント（本文に時刻や実行 URL を
入れないのはこのため）。指摘がなく issue がある: コメントして close。どちらもない: 何もしない。

**スキャンできなかった実行は赤で、clean ではない。** Trivy は固定した sha256 で検証し、`govulncheck` は
固定版を入れ、`vuln-scan-report.py` は欠落・空・スキャナ出力でないファイルを exit 2 にする。赤い実行は
issue をそのままにする。

各行の **Remedy**:

- `rebuild`: Dockerfile でピンしていない OS パッケージ。ベースイメージを新しくして
  再ビルドすれば直るので、パッチリリースの対象。control-plane と workspace のイメージ（と、workspace の Dockerfile から作るネイティブ rootfs）は
  `apt-get upgrade` を走らせるので、ベースのタグが更新される前でも再ビルドで Debian の修正が入る。ただし
  そのレイヤが実際に再実行されるビルドに限る。リリースのビルドはレイヤキャッシュを使わないが、`dev-image.yml`
  のビルドはベースが変わっていなければキャッシュ済みのレイヤを使い回し、upgrade を飛ばすことがある。
- `bump`: Dockerfile が版を固定している Debian パッケージ（`CHROMIUM_VERSION` の `chromium`・`chromium-common`・`chromium-sandbox`。新しいベースでも同じビルドが入り直る）、Go モジュール、`af-cp` / `workspace-agent` 内の Go 標準ライブラリ（Go のビルド段は `GO_VERSION` で固定なので、再ビルドしても同じ Go のまま）、npm パッケージ、焼き込んだツール（古い toolchain でビルドされたツール自身のピン）。
  再ビルドでは動かない。通常の PR で `main` に入れ、次のリリースに載せる。待てない場合はパッチリリースにも
  その bump を載せる（下記）。

テスト: `deploy/local/vuln-scan-report-test.sh`（fixture と偽 `gh`。`ci.yml` で実行）。スケジュール実行は
執筆時点で GitHub 上では未観測で、スキャナのコマンドは公開済みの 0.40.0 に対して手元で実行した（arm64 の `af-cp` への `govulncheck` と、arm64 の control-plane イメージへの Trivy を含む）。

## 94.2 公開前: release-gate のスキャン（gate m）

上の公開後スキャンは、修正の抜けをリリースが出てから見つける。`release-gate.yml`（毎回の publish の前に
リリース準備ブランチで dispatch する）は同じイメージを先にスキャンする。`compose-gate` ジョブが `publish-dist`
と同じ作り方（lean の workspace、ガイドだけを載せた control plane）でイメージをビルドし、最後のステップで
両イメージに Trivy を、そこから取り出した `af-cp` と `workspace-agent` に `govulncheck -mode=binary` をかける。
スキャナは同じ固定版（両ワークフローが共有する `.github/actions/install-vuln-scanners`）で、
`vuln-scan-report.py` が同じ数え方と同じ remedy の判定をする。

| finding | 判定 | ゲートを落とすか |
|---|---|---|
| 受け入れリストにあり、`review_by` が今日以降 | `accepted` | 落とさない |
| 受け入れリストにあり、`review_by` を過ぎた | `expired` | **落とす** |
| リストになく、remedy が `rebuild`（ピンしていない Debian パッケージ） | `rebuild` | 落とさない |
| リストになく、それ以外の remedy | `new` | **落とす** |

全行をジョブサマリに表で出し（落とす行が先。GitHub は 1 MiB を超えるサマリを表示しないので、約 900 kB を超えたらそこで切る。全体は実行の `release-gate-vuln-scan` artifact の `summary.md` にある）、続けてどの finding にも当たらなかったリストの行を出す
（finding が消えたら行を消す。ただしこのゲートは native rootfs と arm64 を見ないので、先に公開後スキャンの
issue を確かめる）。走らなかったスキャナ、スキャナの出力でないファイル、無いか形の崩れた受け入れリストは
ゲートを落とす（exit 2）。通すことはない。

対象外にしたものと理由: native rootfs は同じ `workspace/Dockerfile` から `BAKE_OPTIONAL_TOOLS=0` で作り、
これはツールを抜くだけなので、その finding は workspace イメージの finding の部分集合になる。arm64 側は
このジョブではビルドしない。どちらも公開後スキャンが見る。`default-image-gate` の焼き込みイメージも
スキャンしない。その中のエージェント CLI は配布されない。

**受け入れリスト**は [`deploy/release/vuln-accepted.tsv`](../../deploy/release/vuln-accepted.tsv)。
タブ区切りで `id`・`package`・`where`・`reason`・`issue`・`review_by`。

- `id`: スキャナの ID。`govulncheck` の finding は `GO-` の ID とどの別名（サマリの **Aliases** 列）でも
  受け入れられるが、1 行だけで。同じ finding に当たる行が 2 つあるとゲートは落ちる（exit 2）。
- `package`: スキャナが出すパッケージ名・Go モジュール（`stdlib`、`golang.org/x/crypto`、`tar`）。
- `where`: 言語パッケージは、Trivy がパッケージ自身のパスを出すときはそれ（npm のコピー:
  `usr/local/lib/node_modules/npm/node_modules/tar/package.json`。どのコピーもターゲットは `Node.js` で共通なので）、
  出さないときは Trivy のターゲット（`usr/local/bin/gitleaks`）。Debian パッケージなら `os`、`govulncheck` の
  finding ならバイナリ（`af-cp`、`workspace-agent`）。行はその場所だけを受け入れるので、同じ CVE が別の場所に
  出たらそれは new になる。
- `reason`: それでも出荷する理由を、レビューする人が確かめられる言葉で。`issue`: 修正を追う issue（`#N`）。
- `review_by`: `YYYY-MM-DD`。その翌日から受け入れない。誰かが finding を直すか、見直して PR で日付を
  動かすまでゲートは落ちる。1 年先ではなく数週間先にする。

**finding を受け入れるには**、リストに 1 行足す PR を出す。行はサマリのページからではなく、実行の
`release-gate-vuln-scan` artifact にある `accept-rows.tsv` から取る。そこには new の finding ごとに `id`・`package`・
`where` がゲートの照合どおりに入っている（表示されたページは文字を書き換えることがある）。後ろに続く
`REASON`・`#ISSUE`・`YYYY-MM-DD` はリストが受け付けない仮の値なので、理由・修正を追う issue・見直し日に置き換える。
それからゲートを再実行する。受け入れるのは、このリリースで直せないもの
（修正版の出ていない上流バイナリ、ベンダー CLI の中のコピー）だけ。自分たちで直せる `bump` は通常の PR で直す。

テスト: `deploy/local/vuln-scan-report-test.sh` の `G` のケース（accepted・new・expired・`review_by` の境目・
rebuild・同じ CVE の npm コピー 2 つ・Markdown が書き換えるキーの `accept-rows.tsv` 経由の往復・別名・形の崩れたリスト・形の違うスキャナ JSON）。コミット済みのリストもそこで読めることを確かめる。

## 94.3 必要なときのパッチリリース

issue に `rebuild` の行があり、通常のリリースがすぐには出ないときに使う。**最後のリリースタグ**から
`0.x.y+1` を作るので、`main` の未リリースの作業は入らない。

制約:

- パッチを当てるのは**最新**の公開版だけ。それより新しい版があるなら `main` からリリースする。GitHub は
  *最後に作られた*リリースを latest とみなし、インストーラと `af update` はそれを辿るので、古い系統を
  最後に公開すると逆向きを指してしまう。
- タグやイメージの再 push はしない。公開済みのタグとダイジェストは不変で、修正は新しい版で出す。
- リリースのイメージはクリーンなランナーでレイヤキャッシュなしにビルドされる（リリースでは
  `CP_CACHE_REF` / `WS_CACHE_REF` は空）ので、浮動ベースタグは*ビルド時点*のものに
  解決される。これと、control-plane・workspace のランタイム段の `apt-get upgrade` が更新のすべてである。
  古いタグでは、片方または両方のランタイム段にこの upgrade が無いことがある（v0.51.0 は control-plane の段にだけある）。
  手順 2 で確かめて持ち込む。Go のビルド段は固定（`GO_VERSION`）なので、Go
  標準ライブラリの修正はパッチ版でもマイナー版でも再ビルドでは入らない。通常の PR で Dockerfile
  （`workspace/Dockerfile`・`control-plane/Dockerfile`・`deploy/release/native/Dockerfile.afcp`）の `GO_VERSION` と全 `go.mod` の `go` ディレクティブをまとめて上げる。

手順（自分のシェルで。例は `0.40.0` → `0.40.1`）:

```bash
# 1) 最後のタグから release ブランチを切る。publish-dist.yml も Dockerfile もタグ時点のもの（それが狙い）。
git fetch origin --tags
git switch -c release/0.40.1 v0.40.0

# 2) Debian パッケージのピン。publish の preflight は trixie-security がもう配らないピンで落ちる。
#    古いタグではまさにそれが起きる。
deploy/local/apt-pin-check.sh        # exit 0 は「ピンがまだ配られている」だけを意味する
#    exit 0 でも足りない: 古いビルドが trixie/main に残り、修正版が security にだけある場合がある。
#    issue に出ているピン済みパッケージ（remedy `bump`）ごとに、workspace/Dockerfile のピンと
#    issue の "Fixed in" を比べ、ピンが古ければ main の apt-pin-bump の ARG 値を持ち込むか
#    deploy/local/apt-pin-bump.sh を実行し、commit する（"build(workspace): ..."）。
#    続いてランタイム段の upgrade: Debian の `rebuild` 行があるイメージごとに（ネイティブ rootfs は
#    workspace/Dockerfile が対象）、タグのランタイム段が `apt-get update --error-on=any` と
#    `apt-get upgrade` の両方を走らせているか確かめ、どちらかが欠けていれば main のランタイム段の
#    apt ブロックを持ち込み、commit する（"build(images): ..."）。upgrade が無いと同じベースから同じ
#    脆弱なパッケージを作り直すだけになり、--error-on=any が無いと trixie-security の取得失敗のまま
#    修正なしで公開できてしまう。
git grep -n -e 'apt-get update' -e 'apt-get upgrade' HEAD -- workspace/Dockerfile control-plane/Dockerfile

# 3) リリースノートは通常どおり（deploy/release/notes/README.md）: 0.40.1.md と 0.40.1.ja.md、
#    SUMMARY.md / SUMMARY.ja.md の節、index.tsv 末尾に `pending` 行、deploy/release/gen-changelog.sh。
#    ノートは利用者に何が届くかだけ書く:
#    「ベースイメージを更新し、セキュリティ修正を取り込みました。対応は不要です。」
git commit -m "docs(release): draft 0.40.1 notes, ledger row and SUMMARY"
git push origin release/0.40.1

# 4) ブランチの先頭で release-gate を回し、既存の流れでそのブランチから publish する。
#    publish-dist は green な release-gate の実行が無い commit を拒否する。main の実行はブランチの
#    commit には効かない。（この確認が入る前のタグから切ったブランチの publish-dist.yml は確認しない。
#    その場合もゲートは回す。）
gh workflow run release-gate.yml --ref release/0.40.1
#    その commit の実行が green になるまで待ってから:
gh workflow run publish-dist.yml --ref release/0.40.1 -f version=0.40.1
#    ブランチでゲートを回せず、かつそのブランチの publish-dist.yml がこの入力を宣言している時だけ
#    -f skip_release_gate_check=true を足す（宣言の無い入力を付けた dispatch は拒否される。警告に残る）。

# 5) ビルド元 commit を記録してタグを打ち push する（通常のリリースと同じ 2 手順。[deploy/release/notes](../../deploy/release/notes/README.md)）。
#    index.tsv の `pending` を、その実行がビルドした commit に置き換える。
git tag -a v0.40.1 <build commit> -m "agent-fleet 0.40.1" && git push origin v0.40.1

# 6) ノート・SUMMARY・台帳の行・CHANGELOG を PR で main に持ち込み、main の台帳を欠けなくする
#    （release-gate は台帳の全行に SUMMARY の節があることを検査する）。
```

ブランチからの `publish-dist.yml` 実行が通るのは、ワークフローのファイルが default branch と対象 ref の
両方にあるから。それ以外（スクリプト・Dockerfile）は ref から読まれる。実行が成功すると
`image-vuln-scan` が自動で走り、直せるものが残っていなければ issue を close する。close されないなら、
残りは `bump` の行か、ビルドで直らなかった `rebuild` の行である。Debian パッケージなら、Dockerfile が
`apt-get upgrade` を走らせたか（手順 2）と、修正版がすでに trixie-security か trixie-updates に出ているかを
確かめる。Go の `stdlib` の行なら、バイナリをビルドした Go の版を "Fixed in" と比べる。修正が
再ビルド対象のタグの Dockerfile の `GO_VERSION` より新しい Go リリースにあれば、上記の toolchain の引き上げが要る。

デプロイ側にとってパッチ版は普通の新しい `ImageTag` で、特別な展開手順はない。通常の publish 手順は
[deploy/release/notes](../../deploy/release/notes/README.md#publishing-a-version) にある。
