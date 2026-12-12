---
audience: "Apple Silicon の Mac で Agent Fleet を 1 人で動かす人"
source_of_truth: "`deploy/compose/docker-compose.macos.yml` と `deploy/macos/acceptance.sh` の確認項目（記述と実装が異なる場合は実装が正）"
---

# Apple Silicon Mac で実行する

[English](macos.md) | 日本語

Apple Silicon Mac で Agent Fleet をシングルユーザー構成で実行します。macOS 用オーバーレイを適用した Docker、または Linux VM 内のネイティブパッケージを使用できます。

## 対応環境

| 環境 | 対応状況 |
|---|---|
| Apple Silicon Mac | `AUTH=dev` でシングルユーザー構成を使用します。Intel Mac はサポート対象外です。 |
| Colima、OrbStack、Docker Desktop | `docker-compose.macos.yml` を使用します。Control Plane はブリッジネットワークで動作し、`host.docker.internal` を経由してワークスペースと通信します。 |
| Lima または OrbStack の Linux VM | ネイティブパッケージを使用します。 |
| Apple の `container` ツール | Control Plane が必要とする Docker デーモンがないため、サポート対象外です。 |

Mac のブラウザから `http://127.0.0.1:8099` を開くと、Console でワークスペースを起動できます。この構成は 1 人でのローカル利用が対象です。チーム利用や一般公開に必要な Caddy と IdP は動作しません。

## Docker で実行する

イメージは `linux/arm64` でも公開されていて、Mac は合うほうを取ります。Linux と違うのは、コンテナから Docker を動かすときの配線です。

colima・OrbStack・Docker Desktop のそれぞれで、ワークスペースの起動、`linux/arm64`、共有ディレクトリの home の所有者と権限、headless Chromium、停止→起動で home が残ることを確かめてあります。

- colima は `colima start --vm-type vz --mount-type virtiofs` で起動したものです。
- OrbStack と Docker Desktop は、Mac にログインした画面から 1 回起動しておく必要があります。そのあとは、どのターミナルからでも下のコマンドが動きます。

### 1. `.env` を設定する

`AUTH=dev` のデプロイメントを Tailscale Funnel などの公開トンネルで公開しないでください。Control Plane は、公開経由と判定したリクエストを拒否します。

[Docker Compose で構築する](install.ja.md#手動インストール) のシークレットに加えて、次を書きます。

```bash
AUTH=dev                                  # one fixed user, no IdP
AF_ALLOW_INSECURE_DEV_AUTH=1              # required: the CP refuses AUTH=dev on Docker without it
AF_PROVISION=auto                         # the template's `invite` leaves that user in no tenant
PUBLIC_BASE_URL=http://127.0.0.1:8099
COMPOSE_PROFILES=
AF_TRUSTED_PROXY_HOPS=0                   # no Caddy in front; the template's 1 assumes one
VERSION=<version>                         # the template's `dev` is not a published CP tag
WS_IMAGE=ghcr.io/k-k1/agent-fleet/workspace:<version>
# (B) a directory the engine shares with its VM — under your home works for all three
DATA_DIR=/Users/<you>/agent-fleet/data
# (C) the socket's group as the engine reports it, not a host `docker` group
#     (measured: 991 on colima, 0 on OrbStack and Docker Desktop):
#   docker run --rm -v /var/run/docker.sock:/var/run/docker.sock alpine stat -c %g /var/run/docker.sock
DOCKER_GID=<that number>
```

| 値 | 理由 |
|---|---|
| `DATA_DIR` | エンジンが VM と共有するディレクトリに置きます。ホームディレクトリの下なら 3 つのエンジンのどれでも共有されます |
| `DOCKER_GID` | ホストの `docker` グループではなく、エンジンが見せるソケットのグループです。colima では 991、OrbStack と Docker Desktop では 0 でした。エンジンごとに測り直します |

### 2. オーバーレイを足して起動する

```bash
docker compose -f docker-compose.yml -f docker-compose.macos.yml up -d
```

Mac のブラウザで `http://127.0.0.1:8099` を開きます。

### オーバーレイの動作

[コンテナから Docker を動かす 3 つの制約](../diagnose/checklist.ja.md#docker-ホストの要件) のうち、Mac で変わるところです。

| 制約 | Mac での扱い |
|---|---|
| A. ホストのネットワーク | Mac ではデーモンが Linux の VM の中で動くので、「ホスト」は VM です。オーバーレイは Control Plane をブリッジネットワークに置き、`host.docker.internal`（`WS_AGENT_HOST`）でワークスペースに届きます。ワークスペースの中の `127.0.0.1` はワークスペース自身を指すので、ワークスペースには同じ名前で [ワークスペース専用のリスナー](workspace-listener.ja.md) を渡します。2 つのポートは Mac のループバックにだけ公開されます |
| B. `DATA_DIR` の絶対パス | home は、エンジンが VM と共有するディレクトリに置かれます。colima と virtiofs では、ファイルは uid 1000 と権限（`~/.ssh` は 700、新しいファイルは 600）を保ち、書き込みもコンテナ自身のディスクより遅くありませんでした。ほかのエンジンのファイル共有は振る舞いが違うことがあります |
| C. ユーザーと docker グループ | 上の `DOCKER_GID` |

Docker Desktop 4.34 以降では **Settings → Resources → Network**でホストネットワークを有効にできます。OrbStack は `network_mode: host` に対応しています。これらの設定で標準の `docker-compose.yml` を使用する構成は、動作確認の対象外です。

## Linux の VM でネイティブパッケージを動かす

macOS には bubblewrap も Linux のユーザー名前空間もなく、ワークスペースの rootfs は Linux です。そのため macOS 用のパッケージはなく、`install.sh` は macOS で実行するとエラーで終了します。

1. Linux の VM を用意します（Lima、OrbStack のマシン（`orb create ubuntu`）など）。
2. VM の中で `linux-arm64` のパッケージを入れ、`af start` します（[ネイティブパッケージを入れる](../native/install.ja.md)）。
3. Mac のブラウザから、VM のポートフォワードで `http://localhost:8099` を開きます。

- Lima の Ubuntu LTS のテンプレートと、OrbStack のマシンで、インストール・起動・ワークスペースの起動・停止→起動を確かめてあります。OrbStack のマシンのポートは、Mac の `localhost` にも届きます。
- Ubuntu の VM は、ほかの Ubuntu 23.10 以降と同じく、特権のないユーザー名前空間を制限しています。先に [AppArmor の設定](../native/install.ja.md#ubuntu-2310-以降で-apparmor-が止めるとき) をしておきます。

## トラブルシューティング

| 症状 | 確認項目 |
|---|---|
| `AUTH=dev` による Control Plane の起動エラー | `AF_ALLOW_INSECURE_DEV_AUTH=1` を設定します。 |
| サインイン後にテナントへの所属なし | `AF_PROVISION=auto` を設定します。 |
| docker のソケットで permission denied | 使用中のエンジンで `DOCKER_GID` を測定して設定します。 |
| エンジン切り替え後のデータ混在またはポート競合 | エンジンごとに `DATA_DIR` を分け、前のエンジンを止めてから `docker context use <名前>` で切り替えます。 |

## 関連

- [Docker Compose で構築する](install.ja.md)
- [ワークスペースから Control Plane への接続を復旧する](workspace-listener.ja.md)
- [ネイティブパッケージを入れる](../native/install.ja.md)
